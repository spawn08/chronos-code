package tui

import (
	"context"
	"errors"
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

// A plain directory and a bare repository both have no working tree. Other
// failures (like a missing Git binary or an invalid .git file) remain errors.
func reviewWorktree(ctx context.Context, dir string) (bool, error) {
	cmd := exec.CommandContext(ctx, "git", "rev-parse", "--is-inside-work-tree")
	cmd.Dir = dir
	// Git shares exit code 128 across setup failures. Pin the diagnostic locale
	// so we can recognize the discovery failure, including at a mount boundary.
	cmd.Env = append(cmd.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	if err == nil {
		return strings.TrimSpace(string(out)) == "true", nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		detail := strings.TrimSpace(string(exit.Stderr))
		if exit.ExitCode() == 128 && strings.HasPrefix(detail, "fatal: not a git repository (") {
			return false, nil
		}
		if detail != "" {
			return false, fmt.Errorf("check Git working tree: %w: %s", err, detail)
		}
	}
	return false, fmt.Errorf("check Git working tree: %w", err)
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
