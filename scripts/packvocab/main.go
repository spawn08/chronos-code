// Command packvocab builds a temporary Go overlay for the tokenizer. Only the
// generated map literals change; the codec and model routing stay upstream.
package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

const module = "github.com/tiktoken-go/tokenizer"

func main() {
	if len(os.Args) != 2 {
		log.Fatal("usage: packvocab TEMP_DIR")
	}
	cmd := exec.Command("go", "list", "-f", "{{.Module.Version}} {{.Dir}}", module)
	cmd.Stderr = os.Stderr
	info, err := cmd.Output()
	if err != nil {
		log.Fatal(err)
	}
	version, src, ok := strings.Cut(strings.TrimSpace(string(info)), " ")
	if !ok || version != "v0.7.0" {
		log.Fatal("packvocab requires tokenizer v0.7.0; verify the vocabulary format before upgrading")
	}
	if err := overlay(version, src, os.Args[1]); err != nil {
		log.Fatal(err)
	}
}

func overlay(version, src, tmp string) error {
	// Go doesn't allow overlays inside GOMODCACHE. Give the pinned module
	// a virtual local path, pointing unchanged files back to the originals.
	// The local codec directory also gives go vet a real working directory.
	root := "./scripts/packvocab/tokenizer"
	mod, err := os.ReadFile("go.mod")
	if err != nil {
		return err
	}
	mod = fmt.Appendf(mod, "\nreplace %s %s => %s\n", module, version, root)
	files := map[string]string{
		"go.mod":               filepath.Join(tmp, "go.mod"),
		root + "/go.mod":       filepath.Join(src, "go.mod"),
		root + "/tokenizer.go": filepath.Join(src, "tokenizer.go"),
	}
	if err := os.WriteFile(files["go.mod"], mod, 0600); err != nil {
		return err
	}
	paths, err := filepath.Glob(filepath.Join(src, "codec", "*.go"))
	if err != nil {
		return err
	}
	for _, path := range paths {
		name := filepath.Base(path)
		if strings.HasSuffix(name, "_vocab.go") {
			data, err := pack(path)
			if err != nil {
				return fmt.Errorf("pack %s: %w", name, err)
			}
			path = filepath.Join(tmp, name)
			if err := os.WriteFile(path, data, 0600); err != nil {
				return err
			}
		}
		files[root+"/codec/"+name] = path
	}
	data, err := json.Marshal(map[string]map[string]string{"Replace": files})
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(tmp, "overlay.json"), data, 0600)
}

func pack(path string) ([]byte, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	fs := token.NewFileSet()
	f, err := parser.ParseFile(fs, path, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var table *ast.CompositeLit
	for n := range ast.Preorder(f) {
		if lit, ok := n.(*ast.CompositeLit); ok {
			if id, ok := lit.Type.(*ast.Ident); ok && id.Name == "vocab" {
				table = lit
				break
			}
		}
	}
	if table == nil || len(table.Elts) == 0 {
		return nil, fmt.Errorf("missing vocab literal")
	}
	// One byte of length per rank, then the raw bytes (not necessarily UTF-8).
	// Rank order makes integer values implicit. P50K skips rank 50256.
	var raw []byte
	next := 0
	for _, e := range table.Elts {
		kv, ok := e.(*ast.KeyValueExpr)
		if !ok {
			return nil, fmt.Errorf("expected token: rank")
		}
		key, k := kv.Key.(*ast.BasicLit)
		value, v := kv.Value.(*ast.BasicLit)
		if !k || !v {
			return nil, fmt.Errorf("expected literal token and rank")
		}
		s, err := strconv.Unquote(key.Value)
		if err != nil || len(s) == 0 || len(s) > 255 {
			return nil, fmt.Errorf("invalid token %s", key.Value)
		}
		rank, err := strconv.Atoi(value.Value)
		if err != nil || rank < next || rank > len(table.Elts) {
			return nil, fmt.Errorf("unexpected rank %s", value.Value)
		}
		raw = append(raw, make([]byte, rank-next)...)
		raw = append(raw, byte(len(s)))
		raw = append(raw, s...)
		next = rank + 1
	}
	start, end := fs.Position(table.Pos()).Offset, fs.Position(table.End()).Offset
	result := fmt.Appendf(src[:start:start], "Unpack(%q, %d)", raw, len(table.Elts))
	return append(result, src[end:]...), nil
}
