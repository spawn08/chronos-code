package tui

import (
	"context"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	chronosstream "github.com/spawn08/chronos/engine/stream"
	"github.com/spawn08/chronos/engine/tool"
	"github.com/spawn08/chronos/sdk/agent"
	"github.com/spawn08/chronos/storage"

	"github.com/spawn08/chronos-code/internal/config"
	"github.com/spawn08/chronos-code/internal/orchestrator"
	"github.com/spawn08/chronos-code/internal/security"
)

func TestJobsDuringTurn(t *testing.T) {
	m := newTestAppModel(t)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	m.sending = true
	for _, name := range []string{"reviewer", "finished"} {
		m.handleActivity(activityMsg{event: chronosstream.Event{
			Type: chronosstream.EventToolCall,
			Data: map[string]any{"id": name, "tool": "spawn_subagent", "args": map[string]any{"agent": name}},
		}})
	}
	m.handleActivity(activityMsg{event: chronosstream.Event{
		Type: chronosstream.EventToolResult,
		Data: map[string]any{"id": "finished", "tool": "spawn_subagent"},
	}})
	m.operational.ActiveSpecialists = []orchestrator.SpecialistSnapshot{{AgentID: "coder", TaskID: "task-1"}}
	m.orch.ActiveAgent().Tools.Register(&tool.Definition{
		Name: "list_shells", Permission: tool.PermAllow, Effects: []tool.Effect{tool.EffectRead},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			if storage.SessionFromContext(ctx) != m.orch.CurrentSessionID() {
				t.Fatal("wrong session")
			}
			start := time.Now().Add(-time.Minute)
			return map[string]any{"jobs": []security.ShellSnapshot{
				{ID: "sh-abc", Command: "echo\x1b[31m hi\x1b[m\n\a", StartedAt: start},
				{ID: "sh-xyz", Command: "test", StartedAt: start, CompletedAt: start.Add(time.Second), Exited: true, ExitCode: 2},
			}}, nil
		},
	})
	m.input.SetValue("/jobs")
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil || !m.sending || len(m.queuedMessages) > 0 {
		t.Fatal("jobs queued or interrupted the turn")
	}
	m.Update(cmd())
	got := m.inspection.content
	for _, want := range []string{"sh-abc", "running", "echo hi", "sh-xyz", "exited 2 · 1s", "@reviewer", "@coder(task-1)"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
	if strings.Contains(got, "@finished") || strings.ContainsAny(got, "\x1b\a") || len(m.blocks) > 0 {
		t.Fatalf("stale, unsafe or persisted snapshot: %q", got)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	m.sending, m.shellPending = false, 1
	m.input.SetValue("/jobs list")
	_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil || len(m.queuedMessages) > 0 {
		t.Fatal("jobs queued while shell was running")
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	m.Update(cmd())
	if m.inspection != nil {
		t.Fatal("stale result reopened dismissed inspection")
	}
}

func TestJobsValidatesIDsAndBoundsOutput(t *testing.T) {
	m := newTestAppModel(t)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	for _, arg := range []string{"stop", "stop 123", "stop run-../foo", "stop sh-x;rm", "stop sh-x extra", "output ../x"} {
		if cmd := m.openJobs(arg); cmd != nil || !strings.Contains(m.inspection.content, "Usage:") {
			t.Fatalf("accepted %q", arg)
		}
	}
	m.orch.ActiveAgent().Tools.Register(&tool.Definition{
		Name: "list_shells", Permission: tool.PermAllow, Effects: []tool.Effect{tool.EffectRead},
		Handler: func(_ context.Context, args map[string]any) (any, error) {
			if args["shell_id"] != "sh-test" {
				t.Fatalf("wrong preview: %v", args)
			}
			out := strings.Repeat("old\n", 100) + strings.Repeat("界", 4000) + "\x1b[2J\x00\u202eEND"
			return map[string]any{"jobs": []security.ShellSnapshot{{ID: "sh-test", StartedAt: time.Now()}}, "output": out, "output_bytes": len(out)}, nil
		},
	})
	m.Update(m.openJobs("sh-test")())
	got := m.inspection.content
	if strings.ContainsAny(got, "\x1b\x00\u202e") || !utf8.ValidString(got) || !strings.HasSuffix(got, "END") || len(got) > 9000 || !strings.Contains(got, "omitted") {
		t.Fatalf("bad preview: length=%d, suffix=%q", len(got), got[max(0, len(got)-40):])
	}
}

func TestJobsStopSessionShell(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX sleep")
	}
	m := newTestAppModelWith(t, func(cfg *config.Config) {
		cfg.Agents[0].Tools = []agent.ToolConfig{{Name: "shell"}}
	})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	m.orch.SetApprovalHandler(func(context.Context, string, map[string]any) (bool, error) { return true, nil })
	result, err := m.orch.ExecuteTool(m.ctx, "shell", map[string]any{"command": "sleep 30", "run_in_background": true})
	if err != nil {
		t.Fatal(err)
	}
	id := result.(map[string]any)["shell_id"].(string)
	m.orch.SetPlanMode(true)
	m.Update(m.openJobs("stop " + id)())
	if !strings.Contains(m.inspection.content, "Shell jobs:") {
		t.Fatalf("stop bypassed plan mode: %s", m.inspection.content)
	}
	m.Update(m.openJobs("output " + id)())
	if !strings.Contains(m.inspection.content, id) || !strings.Contains(m.inspection.content, "Recent output") {
		t.Fatalf("preview failed: %s", m.inspection.content)
	}
	m.orch.SetPlanMode(false)
	m.Update(m.openJobs("stop " + id)())
	if !strings.Contains(m.inspection.content, "Stopped "+id) {
		t.Fatalf("stop failed: %s", m.inspection.content)
	}
	m.Update(m.openJobs("")())
	if !strings.Contains(m.inspection.content, "No background shells") {
		t.Fatalf("shell still listed: %s", m.inspection.content)
	}
}

func TestJobsCollectSpecialistRun(t *testing.T) {
	m := newTestAppModel(t)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	for _, tt := range []struct{ op, tool string }{{"output", "await_tool"}, {"stop", "cancel_tool"}} {
		m.orch.ActiveAgent().Tools.Register(&tool.Definition{Name: tt.tool, Permission: tool.PermAllow, Effects: []tool.Effect{tool.EffectRead}, Handler: func(_ context.Context, args map[string]any) (any, error) {
			if args["tool_run_id"] != "run-123" || args["timeout_ms"] != 0 {
				t.Fatalf("%v", args)
			}
			return map[string]any{"tool_run_id": "run-123", "tool": "spawn_subagent", "status": "completed", "arguments": "secret", "result": map[string]any{"result": "found bug"}}, nil
		}})
		m.Update(m.openJobs(tt.op + " run-123")())
		if got := m.inspection.content; !strings.Contains(got, "found bug") || strings.Contains(got, "secret") {
			t.Fatal(got)
		}
	}
}

func TestJobsSend(t *testing.T) {
	m := newTestAppModel(t)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	m.orch.ActiveAgent().Tools.Register(&tool.Definition{Name: "message_tool", Permission: tool.PermAllow, Effects: []tool.Effect{tool.EffectRead}, Handler: func(_ context.Context, args map[string]any) (any, error) {
		if args["tool_run_id"] != "run-123" || args["message"] != "check  spaces" {
			t.Fatalf("%v", args)
		}
		return map[string]any{"tool_run_id": "run-123", "status": "message_queued"}, nil
	}})
	m.Update(m.openJobs("send run-123 check  spaces")())
	if got := m.inspection.content; !strings.Contains(got, "queued") {
		t.Fatal(got)
	}
}

func TestBackgroundCommandUsesRegisteredShell(t *testing.T) {
	m := newTestAppModel(t)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	m.orch.ActiveAgent().Tools.Register(&tool.Definition{Name: "shell", Permission: tool.PermAllow, Effects: []tool.Effect{tool.EffectProcessExecution}, Handler: func(_ context.Context, args map[string]any) (any, error) {
		if args["command"] != "go test ./..." || args["run_in_background"] != true || args["block_until_ms"] != nil {
			t.Fatalf("%v", args)
		}
		return map[string]any{"status": "running", "shell_id": "sh-abc"}, nil
	}})
	_, cmd := m.handleSubmit("/bg go test ./...")
	if cmd == nil {
		t.Fatal("missing command")
	}
	deliverShellCommand(m, cmd)
	if m.shellPending != 0 || m.sending || !strings.Contains(m.viewport.GetContent(), "sh-abc") {
		t.Fatal(m.viewport.GetContent())
	}
}
