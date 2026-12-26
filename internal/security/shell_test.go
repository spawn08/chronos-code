package security

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spawn08/chronos-code/indexer/hostshell"
	"github.com/spawn08/chronos/engine/tool/builtins"
)

func nativeTestCommand(posix, powerShell, cmd string) string {
	switch hostshell.Name() {
	case "sh":
		return posix
	case "cmd":
		return cmd
	default:
		return powerShell
	}
}

func testWorkingDirectory() string {
	return nativeTestCommand("pwd", "(Get-Location).Path", "cd")
}

func TestWorkspaceShellNativeOutput(t *testing.T) {
	root := t.TempDir()
	for _, bg := range []*BackgroundShells{nil, NewBackgroundShells(t.TempDir())} {
		if bg != nil {
			defer bg.Close()
		}
		def := NewBackgroundShellTool(root, 15*time.Second, nil, bg)
		if !strings.Contains(def.Description, hostshell.Name()) || !strings.Contains(def.Description, hostshell.Guidance()) {
			t.Errorf("description does not reflect host shell: %s", def.Description)
		}
		command := nativeTestCommand(`echo 'héllo 世界'; echo problem >&2; exit 9`,
			`Write-Output 'héllo 世界'; [Console]::Error.WriteLine('problem'); exit 9`,
			`echo héllo 世界 & echo problem >&2 & exit /b 9`)
		out, err := def.Handler(t.Context(), map[string]any{"command": command})
		if err != nil {
			t.Fatal(err)
		}
		r := out.(map[string]any)
		if r["exit_code"] != 9 {
			t.Fatalf("exit: %v", r)
		}
		if bg == nil {
			if strings.TrimSpace(r["stdout"].(string)) != "héllo 世界" || strings.TrimSpace(r["stderr"].(string)) != "problem" {
				t.Fatalf("foreground: %v", r)
			}
		} else if !strings.Contains(r["output"].(string), "héllo 世界") || !strings.Contains(r["output"].(string), "problem") {
			t.Fatalf("background: %v", r)
		}
	}
}

func TestWorkspaceShellUsesRequestedContainedDirectory(t *testing.T) {
	root := t.TempDir()
	subdir := filepath.Join(root, "subdir")
	if err := os.Mkdir(subdir, 0o755); err != nil {
		t.Fatal(err)
	}
	result, err := NewWorkspaceShellTool(root, 10*time.Second).Handler(context.Background(), map[string]any{"command": testWorkingDirectory(), "working_dir": "subdir"})
	if err != nil {
		t.Fatal(err)
	}
	values := result.(map[string]any)
	want := subdir
	if canonical, canonicalErr := filepath.EvalSymlinks(want); canonicalErr == nil {
		want = canonical
	}
	if filepath.Clean(strings.TrimSpace(values["stdout"].(string))) != want {
		t.Fatalf("pwd = %q, want %q", values["stdout"], want)
	}
}

func TestWorkspaceShellRejectsOutsideDirectory(t *testing.T) {
	root := t.TempDir()
	_, err := NewWorkspaceShellTool(root, 10*time.Second).Handler(context.Background(), map[string]any{"command": testWorkingDirectory(), "working_dir": filepath.Dir(root)})
	if err == nil {
		t.Fatal("outside working directory was accepted")
	}
}

func TestWorkspaceShellTimeoutReturnsContextError(t *testing.T) {
	_, err := NewWorkspaceShellTool(t.TempDir(), 10*time.Millisecond).Handler(context.Background(), map[string]any{"command": nativeTestCommand("sleep 10", "Start-Sleep 10", "ping -n 11 127.0.0.1 >nul")})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timed out shell returned %v", err)
	}
}

func TestWorkspaceShellUsesRequestScopedRoot(t *testing.T) {
	configured := t.TempDir()
	requestRoot := t.TempDir()
	result, err := NewWorkspaceShellTool(configured, 10*time.Second).Handler(
		builtins.WithWorkspaceRoot(context.Background(), requestRoot),
		map[string]any{"command": testWorkingDirectory()},
	)
	if err != nil {
		t.Fatal(err)
	}
	want := requestRoot
	if canonical, canonicalErr := filepath.EvalSymlinks(want); canonicalErr == nil {
		want = canonical
	}
	if got := filepath.Clean(strings.TrimSpace(result.(map[string]any)["stdout"].(string))); got != want {
		t.Fatalf("pwd = %q, want request root %q", got, want)
	}
}

func TestMandatorySandboxRefusesIncompleteReadIsolation(t *testing.T) {
	root := t.TempDir()
	ctx := WithMandatorySandbox(context.Background(), SandboxPolicy{})
	_, err := NewWorkspaceShellTool(root, 5*time.Second).Handler(ctx, map[string]any{"command": "touch should-not-exist"})
	if !errors.Is(err, ErrMandatorySandboxUnavailable) {
		t.Fatalf("mandatory execution error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "should-not-exist")); !os.IsNotExist(err) {
		t.Fatalf("mandatory execution ran an effect: %v", err)
	}
}
