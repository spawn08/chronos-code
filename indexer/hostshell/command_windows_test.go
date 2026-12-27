package hostshell

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestWindowsShells(t *testing.T) {
	first := ""
	for _, name := range []string{"pwsh", "powershell", "cmd"} {
		path, err := exec.LookPath(name + ".exe")
		if err != nil {
			if name == "cmd" {
				t.Fatal(err)
			}
			continue
		}
		if !directExecutable(path) {
			if name == "cmd" {
				t.Fatalf("expected a direct cmd executable, got %q", path)
			}
			continue
		}
		if first == "" {
			first = name
		}
		s := shell{name, path}
		t.Run(name, func(t *testing.T) {
			if name == "cmd" {
				checkResult(t, s, `echo "héllo & 世界" & echo denied >&2 & exit /b 17`, `"héllo & 世界"`, "denied", 17)
				t.Setenv("CHRONOS_TEST_TEXT", "héllo")
				checkResult(t, s, `echo %CHRONOS_TEST_TEXT% ^& !CHRONOS_TEST_TEXT! & echo 世界 >&2`, `héllo & !CHRONOS_TEST_TEXT!`, "世界", 0)
			} else {
				checkResult(t, s, `[Console]::WriteLine('héllo & "世界" $HOME'); [Console]::Error.WriteLine('denied'); exit 17`, `héllo & "世界" $HOME`, "denied", 17)
				checkResult(t, s, `cmd.exe /d /c exit 23`, "", "", 23)
				checkResult(t, s, `cmd.exe /d /c exit 23; Write-Output 'ok'`, "ok", "", 0)
				cmd := s.command(`Write-Error 'failed'`)
				var exit *exec.ExitError
				if err := cmd.Run(t.Context()); !errors.As(err, &exit) || exit.ExitCode() == 0 {
					t.Fatalf("cmdlet failure: %v", err)
				}
			}
		})
	}
	if Name() != first || !strings.Contains(strings.ToLower(Guidance()), first) {
		t.Fatalf("first=%s name=%s guidance=%q", first, Name(), Guidance())
	}
}

func checkResult(t *testing.T, s shell, script, wantOut, wantErr string, code int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := s.command(script)
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	err := cmd.Run(ctx)
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code || (err == nil) != (code == 0) ||
		strings.TrimSpace(out.String()) != wantOut || strings.TrimSpace(stderr.String()) != wantErr {
		t.Fatalf("%s: stdout=%q stderr=%q exit=%v err=%v", script, out.String(), stderr.String(), cmd.ProcessState, err)
	}
}

func TestWindowsJobChild(t *testing.T) {
	if file := os.Getenv("CHRONOS_TEST_CHILD_PID"); file != "" {
		if err := os.WriteFile(file, []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(30 * time.Second)
	}
}

func TestWindowsCancellationStopsDescendants(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "child.pid")
	t.Setenv("CHRONOS_TEST_CHILD_PID", file)
	t.Setenv("CHRONOS_TEST_EXE", exe)
	script := `& $env:CHRONOS_TEST_EXE '-test.run=^TestWindowsJobChild$'`
	if Name() == "cmd" {
		script = `"%CHRONOS_TEST_EXE%" -test.run=TestWindowsJobChild`
	}
	cmd := Command(script)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- cmd.Run(ctx) }()
	for {
		select {
		case err := <-done:
			t.Fatalf("shell exited before child started: %v", err)
		case <-time.After(25 * time.Millisecond):
		}
		data, _ := os.ReadFile(file)
		pid, err := strconv.Atoi(string(data))
		if err != nil {
			continue
		}
		child, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, uint32(pid))
		if err != nil {
			t.Fatal(err)
		}
		defer windows.CloseHandle(child)
		cancel()
		if result, err := windows.WaitForSingleObject(child, 5000); err != nil || result != windows.WAIT_OBJECT_0 {
			_ = windows.TerminateProcess(child, 1)
			t.Fatalf("child %d survived cancellation: %v, %v", pid, result, err)
		}
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("expected cancellation, got %v", err)
		}
		return
	}
}
