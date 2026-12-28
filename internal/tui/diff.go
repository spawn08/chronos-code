package tui

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
)

type diffOutput struct {
	text      strings.Builder
	truncated bool
}

func (out *diffOutput) Write(p []byte) (int, error) {
	n := len(p)
	const limit = maxInspectionBytes - 2048
	if remaining := limit - out.text.Len(); remaining > 0 {
		out.text.Write(p[:min(n, remaining)])
	}
	if out.text.Len() >= limit {
		out.truncated = true
	}
	return n, nil
}

func runGitDiff(ctx context.Context, dir string, out *diffOutput, args ...string) error {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Stdout = out
	var stderr diffOutput
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.text.String()))
	}
	return nil
}
