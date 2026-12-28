//go:build !core

package cli

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spawn08/chronos-code/internal/eval"
)

func TestRunEvalTasksValidatesCheckedInManifest(t *testing.T) {
	var output bytes.Buffer
	err := runEvalTasksTo([]string{
		"--validate-only", "--manifest", filepath.Join("..", "..", "benchmark", "tasks", "manifest-v1.yaml"),
	}, &output)
	if err != nil {
		t.Fatalf("runEvalTasksTo: %v", err)
	}
	if !strings.Contains(output.String(), "validated 4 tasks") || !strings.Contains(output.String(), eval.TaskManifestVersion) {
		t.Fatalf("output = %q", output.String())
	}
}
