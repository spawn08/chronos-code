package security

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path"
	"path/filepath"
	"time"

	"github.com/spawn08/chronos-code/indexer/hostshell"
	"github.com/spawn08/chronos/engine/tool"
	"github.com/spawn08/chronos/engine/tool/builtins"
)

// NewWorkspaceShellTool executes through a shell rooted in workspace and
// terminates the complete process group when the context or timeout expires.
func NewWorkspaceShellTool(workspace string, timeout time.Duration) *tool.Definition {
	return NewWorkspaceShellToolWithPolicy(workspace, timeout, nil)
}

// NewWorkspaceShellToolWithPolicy is NewWorkspaceShellTool that also accepts
// working directories the user approved for this session on policy.
func NewWorkspaceShellToolWithPolicy(workspace string, timeout time.Duration, policy *Policy) *tool.Definition {
	return NewBackgroundShellTool(workspace, timeout, policy, nil)
}

// NewBackgroundShellTool is the workspace shell with background execution:
// with shells set, a command still running at its yield point (block_until_ms,
// at most timeout) keeps running and returns a shell_id instead of being
// killed. With shells nil the command is killed at timeout, as before.
func NewBackgroundShellTool(workspace string, timeout time.Duration, policy *Policy, shells *BackgroundShells) *tool.Definition {
	if timeout <= 0 {
		timeout = defaultSandboxTimeout
	}
	description := "Run noninteractive " + hostshell.Name() + " in working_dir or the workspace; cd does not persist. " + hostshell.Guidance()
	properties := map[string]any{
		"command":     map[string]any{"type": "string"},
		"working_dir": map[string]any{"type": "string"},
	}
	if shells != nil {
		description += " Set run_in_background for immediate return. Background jobs return shell_id: list_shells to inspect, await_shell to wait (optionally for a pattern), kill_shell to stop. Never poll with sleep. " +
			"Returns the last 30 KiB; full output in log_path."
		properties["run_in_background"] = map[string]any{"type": "boolean", "description": "Start in the background without waiting; overrides block_until_ms"}
		properties["block_until_ms"] = map[string]any{
			"type":        "integer",
			"minimum":     0,
			"maximum":     timeout.Milliseconds(),
			"description": "Wait in ms before yielding to background (default 30000; 0 for servers/watchers)",
		}
		properties["description"] = map[string]any{
			"type":        "string",
			"description": "5-10 words on what the command does, shown to the user",
		}
	} else {
		description += " Returns stdout, stderr and exit_code."
	}
	return &tool.Definition{
		Name:        "shell",
		Description: description,
		Permission:  tool.PermRequireApproval,
		Effects: []tool.Effect{
			tool.EffectRead, tool.EffectDeliveryWrite, tool.EffectProcessExecution,
			tool.EffectNetwork, tool.EffectExternalMutation,
		},
		Parameters: map[string]any{
			"type":       "object",
			"properties": properties,
			"required":   []string{"command"},
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			command, _ := args["command"].(string)
			if command == "" {
				return nil, fmt.Errorf("shell: 'command' argument is required")
			}
			dir, err := workspaceDirectoryWithPolicy(builtins.WorkspaceRoot(ctx, workspace), args["working_dir"], policy)
			if err != nil {
				return nil, err
			}
			detach, _ := args["run_in_background"].(bool)
			if policy, mandatory := mandatorySandbox(ctx); mandatory {
				if detach {
					return nil, fmt.Errorf("shell: run_in_background is unavailable in the mandatory container sandbox")
				}
				if _, err := workspaceDirectory(builtins.WorkspaceRoot(ctx, workspace), dir); err != nil {
					return nil, fmt.Errorf("shell: mandatory sandbox only mounts the workspace: %w", err)
				}
				sandbox, err := NewContainerShellSandbox(ctx, builtins.WorkspaceRoot(ctx, workspace), policy)
				if err != nil {
					return nil, fmt.Errorf("shell: mandatory sandbox: %w", err)
				}
				defer sandbox.Close()
				relative, err := filepath.Rel(sandbox.Workspace, dir)
				if err != nil {
					return nil, fmt.Errorf("shell: sandbox working directory: %w", err)
				}
				sandbox.Container.WorkingDir = path.Join("/workspace", filepath.ToSlash(relative))
				result, err := sandbox.Container.Execute(ctx, "/bin/sh", []string{"-c", command}, timeout)
				if err != nil {
					return nil, fmt.Errorf("shell: sandbox execution: %w", err)
				}
				return map[string]any{"stdout": result.Stdout, "stderr": result.Stderr, "exit_code": result.ExitCode}, nil
			}
			if shells != nil {
				if detach {
					return shells.start(ctx, command, dir, 0)
				}
				yield := min(defaultYield, timeout)
				if ms, ok := numberArg(args["block_until_ms"]); ok && ms >= 0 {
					yield = min(time.Duration(ms)*time.Millisecond, timeout)
				}
				return shells.start(ctx, command, dir, yield)
			}
			runCtx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			cmd := hostshell.Command(command)
			cmd.Dir = dir
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			waitErr := cmd.Run(runCtx)
			if waitErr != nil && cmd.Process == nil {
				return nil, fmt.Errorf("shell: %w", waitErr)
			}
			result := map[string]any{"stdout": stdout.String(), "stderr": stderr.String(), "exit_code": exitCode(waitErr)}
			var exitErr *exec.ExitError
			if waitErr != nil && !errors.As(waitErr, &exitErr) {
				return result, fmt.Errorf("shell: %w", waitErr)
			}
			return result, nil
		},
	}
}

// workspaceDirectoryWithPolicy resolves requested like workspaceDirectory but
// also accepts directories granted read/write for the session on policy.
func workspaceDirectoryWithPolicy(workspace string, requested any, policy *Policy) (string, error) {
	dir, err := workspaceDirectory(workspace, requested)
	if err == nil || policy == nil {
		return dir, err
	}
	resolved, resolveErr := resolveShellDir(workspace, requested)
	if resolveErr != nil {
		return "", err
	}
	if policy.sessionDirectoryAllows(resolved, DirectoryWrite) {
		return resolved, nil
	}
	return "", err
}

// resolveShellDir returns the canonical absolute working directory requested
// relative to workspace, without enforcing any boundary.
func resolveShellDir(workspace string, requested any) (string, error) {
	dir := workspace
	if value, ok := requested.(string); ok && value != "" {
		dir = value
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(workspace, dir)
		}
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(dir)
}

func workspaceDirectory(workspace string, requested any) (string, error) {
	dir := workspace
	if value, ok := requested.(string); ok && value != "" {
		dir = value
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(workspace, dir)
		}
	}
	root, err := canonicalWorkspace(workspace)
	if err != nil {
		return "", fmt.Errorf("shell: resolve workspace: %w", err)
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("shell: resolve working directory: %w", err)
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return "", fmt.Errorf("shell: resolve working directory symlinks: %w", err)
	}
	relative, err := filepath.Rel(root, dir)
	if err != nil || relative == ".." || filepath.IsAbs(relative) || len(relative) > 3 && relative[:3] == ".."+string(filepath.Separator) {
		return "", fmt.Errorf("shell: working directory is outside workspace")
	}
	return dir, nil
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}
