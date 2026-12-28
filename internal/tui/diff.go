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

// Match only standalone requests for the workspace view. Prompts that add
// a scope or ask for analysis should still go to the agent.
func isWorkspaceDiffRequest(line string) bool {
	if strings.ContainsAny(line, "\r\n") {
		return false
	}
	phrase := strings.TrimRight(strings.TrimSpace(line), ".?!")
	switch strings.ToLower(strings.Join(strings.Fields(phrase), " ")) {
	case "show diff", "show the diff", "show me the diff", "show workspace diff", "show the workspace diff":
		return true
	default:
		return false
	}
}
