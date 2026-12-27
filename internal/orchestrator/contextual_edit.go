package orchestrator

import (
	"context"
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/spawn08/chronos/engine/tool/builtins"
)

// Resolve existing targets inside the request workspace, including absolute
// paths rooted in the configured workspace when running in a worktree.
func existingEditPath(ctx context.Context, configured, path string) (string, error) {
	root, err := filepath.Abs(builtins.WorkspaceRoot(ctx, configured))
	if err != nil {
		return "", err
	}
	if path == "" {
		return "", fmt.Errorf("path is required")
	}
	candidate := path
	if !filepath.IsAbs(path) {
		candidate = filepath.Join(root, path)
	} else if !editPathWithin(root, path) && configured != "" {
		base, err := filepath.Abs(configured)
		if err == nil && editPathWithin(base, path) {
			rel, _ := filepath.Rel(base, path)
			candidate = filepath.Join(root, rel)
		}
	}
	outside := func() error { return fmt.Errorf("path %q is outside request workspace", path) }
	if !editPathWithin(root, candidate) {
		return "", outside()
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("resolve workspace: %v", err)
	}
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", err
	}
	if !editPathWithin(root, resolved) {
		return "", outside()
	}
	return resolved, nil
}

func editPathWithin(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func checkEditHash(tool, path, expected string, data []byte) error {
	if expected == "" {
		return fmt.Errorf("%s: missing content_hash for %s; read its current source and use content_hash as expected_hash", tool, path)
	}
	if expected != fmt.Sprintf("%x", sha256.Sum256(data)) {
		return fmt.Errorf("%s: stale content_hash for %s; reread current source before retrying", tool, path)
	}
	return nil
}

func cloneEditArgs(args map[string]any, old, next string) map[string]any {
	cloned := make(map[string]any, len(args))
	for k, v := range args {
		cloned[k] = v
	}
	cloned["old_content"], cloned["new_content"] = old, next
	return cloned
}

// Convert only newline tokens, never whitespace or indentation. A mixed-EOL
// file has no safe default, so require exact snippets there.
func contextualEdit(tool, content, old, next string, replaceAll bool) (string, string, error) {
	if old == "" {
		return "", "", fmt.Errorf("%s: old_content is empty; include existing context", tool)
	}
	if strings.Contains(old, "\n") || strings.Contains(next, "\n") {
		lf := strings.Count(content, "\n")
		crlf := strings.Count(content, "\r\n")
		if crlf == 0 || crlf == lf {
			convert := func(s string) string {
				if crlf == 0 {
					return strings.ReplaceAll(s, "\r\n", "\n")
				}
				if strings.Count(s, "\n") == strings.Count(s, "\r\n") {
					return s
				}
				return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\n", "\r\n")
			}
			old, next = convert(old), convert(next)
		}
	}
	if old == next {
		return "", "", fmt.Errorf("%s: old_content and new_content are identical; nothing to change", tool)
	}
	// Count overlapping matches as ambiguous too. An explicit replace_all
	// follows the underlying writer's non-overlapping replacement semantics.
	first := strings.Index(content, old)
	if first == -1 {
		return "", "", fmt.Errorf("%s: old_content not found; inspect the source range and use exact text including indentation", tool)
	}
	if !replaceAll && strings.Contains(content[first+1:], old) {
		return "", "", fmt.Errorf("%s: old_content is ambiguous; add surrounding context to match exactly once", tool)
	}
	return old, next, nil
}
