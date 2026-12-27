//go:build slim

package indexer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSlimExtraction(t *testing.T) {
	root := t.TempDir()
	e := &Engine{opts: Options{Root: root}, packs: newPackExtractor()}
	for rel, src := range map[string]string{"x.go": "package x\nfunc Example() {}", "x.py": "def example(): pass"} {
		path := filepath.Join(root, rel)
		if err := os.WriteFile(path, []byte(src), 0600); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		f := e.extract(rel, info, nil)
		if f.Hash == 0 || f.Lang == "" || (rel == "x.go" && f.ParseErr != "") || (rel == "x.py" && !strings.Contains(f.ParseErr, "slim")) {
			t.Fatalf("%s: %+v", rel, f)
		}
	}
}
