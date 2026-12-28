package security

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/spawn08/chronos/storage"
)

func TestExplicitBackgroundShellLifecycle(t *testing.T) {
	ctx := storage.WithSession(t.Context(), "owner")
	shells := NewBackgroundShells(t.TempDir())
	t.Cleanup(shells.Close)
	api := NewBackgroundShellTool(t.TempDir(), time.Minute, nil, shells)
	args := map[string]any{
		"command":           nativeTestCommand("printf 'ready\\n'; sleep 30", "Write-Output ready; Start-Sleep 30", "echo ready & ping -n 31 127.0.0.1 >nul"),
		"run_in_background": true, "block_until_ms": 60000,
	}
	if _, err := api.Handler(WithMandatorySandbox(ctx, SandboxPolicy{}), args); err == nil || !strings.Contains(err.Error(), "mandatory container sandbox") {
		t.Fatalf("explicit detach must be rejected in mandatory sandbox: %v", err)
	}
	if jobs := shells.Snapshots(ctx); len(jobs) != 0 {
		t.Fatalf("sandbox rejection started jobs: %v", jobs)
	}
	raw, err := api.Handler(ctx, args)
	if err != nil {
		t.Fatal(err)
	}
	started := raw.(map[string]any)
	if started["status"] != "running" {
		t.Fatalf("explicit detach did not return while running: %v", started)
	}
	id := started["shell_id"].(string)
	list := NewListShellsTool(shells)
	for _, owner := range []string{"owner", "other"} {
		result, err := list.Handler(storage.WithSession(ctx, owner), nil)
		if err != nil {
			t.Fatal(err)
		}
		jobs := result.(map[string]any)["jobs"].([]ShellSnapshot)
		if owner == "owner" && (len(jobs) != 1 || jobs[0].ID != id) || owner == "other" && len(jobs) != 0 {
			t.Fatalf("jobs for %s: %v", owner, jobs)
		}
	}
	result, err := NewAwaitShellTool(shells).Handler(ctx, map[string]any{"shell_id": id, "pattern": "ready", "timeout_ms": 3000})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(started["output"].(string)+result.(map[string]any)["output"].(string), "ready") {
		t.Fatalf("missing shell output: %v", result)
	}
	result, err = NewKillShellTool(shells).Handler(ctx, map[string]any{"shell_id": id})
	if err != nil || result.(map[string]any)["status"] != "exited" {
		t.Fatalf("kill result: %v, error: %v", result, err)
	}
	if jobs := shells.Snapshots(ctx); len(jobs) != 0 {
		t.Fatalf("kill did not collect job: %v", jobs)
	}
}

func TestShellStopWithoutConfirmedExitPreservesJob(t *testing.T) {
	ctx := storage.WithSession(t.Context(), "owner")
	shells := NewBackgroundShells(t.TempDir())
	sh := &backgroundShell{id: "sh-test", session: "owner", tenant: storage.TenantFromContext(ctx), done: make(chan struct{}), output: &shellOutput{}}
	sh.output.Write([]byte("pending output"))
	shells.shells[sh.id] = sh
	waitCtx, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer cancel()
	if result, err := shells.confirmStopped(waitCtx, sh); result != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unconfirmed stop = %v, %v", result, err)
	}
	if got, err := shells.get(ctx, sh.id); got != sh || err != nil {
		t.Fatalf("unconfirmed stop removed the job: %v", err)
	}
	close(sh.done)
	result, err := shells.await(ctx, sh.id, nil, time.Second)
	if err != nil || result["status"] != "exited" || result["output"] != "pending output" {
		t.Fatalf("await after unconfirmed stop = %v, %v", result, err)
	}
}

func TestShellPreviewPreservesUncollectedOutput(t *testing.T) {
	ctx := storage.WithTenant(storage.WithSession(t.Context(), "owner"), "tenant")
	shells := NewBackgroundShells(t.TempDir())
	sh := &backgroundShell{id: "sh-test", session: "owner", tenant: "tenant", output: &shellOutput{}, done: make(chan struct{})}
	shells.shells[sh.id] = sh
	sh.output.Write([]byte(strings.Repeat("x", shellBufferLimit+1)))
	sh.readCount = shellBufferLimit + 1
	sh.output.Write([]byte("unread"))
	close(sh.done)
	list := NewListShellsTool(shells)
	args := map[string]any{"shell_id": sh.id}
	for _, other := range []context.Context{storage.WithSession(ctx, "other"), storage.WithTenant(ctx, "other")} {
		if _, err := list.Handler(other, args); err == nil {
			t.Fatal("preview disclosed another owner's output")
		}
	}
	for range 2 {
		raw, err := list.Handler(ctx, args)
		if err != nil {
			t.Fatal(err)
		}
		result := raw.(map[string]any)
		output := result["output"].(string)
		if len(output) != shellOutputTail || !strings.HasSuffix(output, "unread") || result["output_truncated"] != true || !result["jobs"].([]ShellSnapshot)[0].Exited {
			t.Fatalf("bad preview: length=%d, truncated=%v", len(output), result["output_truncated"])
		}
	}
	if _, err := NewKillShellTool(shells).Handler(ctx, args); err == nil {
		t.Fatal("stopped a completed job")
	}
	result, err := NewAwaitShellTool(shells).Handler(ctx, args)
	if err != nil || result.(map[string]any)["output"] != "unread" {
		t.Fatalf("await after preview: %v, %v", result, err)
	}
}
