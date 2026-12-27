package security

import (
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
