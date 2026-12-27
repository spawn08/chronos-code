package orchestrator

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spawn08/chronos-code/internal/config"
	"github.com/spawn08/chronos/engine/hooks"
	"github.com/spawn08/chronos/engine/model"
	"github.com/spawn08/chronos/engine/tool/builtins"
	"github.com/spawn08/chronos/sdk/agent"
	"github.com/spawn08/chronos/storage"
)

func TestFreshEditsDeferredCRLFReceipt(t *testing.T) {
	t.Run("completed", func(t *testing.T) { checkDeferredCRLFEdit(t, false) })
	t.Run("interrupted outer receipt", func(t *testing.T) { checkDeferredCRLFEdit(t, true) })
}

func checkDeferredCRLFEdit(t *testing.T, interrupted bool) {
	t.Helper()
	root := t.TempDir()
	const before = "header\r\n\talpha\r\n\tbeta\r\nfooter \r\n"
	const after = "header\r\n\tone\r\n\ttwo\r\nfooter \r\n"
	path := filepath.Join(root, "source.txt")
	if err := os.WriteFile(path, []byte(before), 0600); err != nil {
		t.Fatal(err)
	}
	base := pipelineAgent(t)
	a := newExecutionTestAgent(base.ID, base.Model)
	a.Storage = base.Storage
	a.Tools.Register(builtins.NewFileReadTool(root))
	a.Tools.Register(builtins.NewFileWriteTool(root))
	ctx := agent.WithRunIdentity(storage.WithSession(context.Background(), "editing"), agent.RunIdentity{InvocationID: "one"})
	o := &Orchestrator{cfg: &config.Config{Tools: config.ToolsConfig{FreshEdits: true, DeferredSchemas: true}}}
	o.installFreshEdits(a, root)
	o.installDeferredTools(a)
	j := &interactiveJournal{a: a, root: root}
	a.Hooks = append(a.Hooks, j)
	source, err := a.Tools.Execute(ctx, "file_read", map[string]any{"path": "source.txt"})
	if err != nil {
		t.Fatal(err)
	}
	args, err := json.Marshal(map[string]any{"name": "file_edit", "arguments": map[string]any{"path": "source.txt", "expected_hash": source.(map[string]any)["content_hash"], "edits": []any{map[string]any{"old_content": "\talpha\n\tbeta", "new_content": "\tone\n\ttwo"}}}})
	if err != nil {
		t.Fatal(err)
	}
	a.Model = &parallelReadProvider{guardTestProvider: guardTestProvider{id: "gpt-4o"}, toolCalls: []model.ToolCall{{ID: "edit", Name: "call_tool", Arguments: string(args)}}}
	var approvedWrite bool
	a.Tools.SetApprovalHandler(func(_ context.Context, name string, args map[string]any) (bool, error) {
		if name == "file_write" {
			approvedWrite = args["content"] == after
		}
		return true, nil
	})
	if interrupted {
		a.Hooks = append(a.Hooks, interruptOuterReceipt{})
	}
	if _, err := a.Chat(ctx, "make the contextual edit"); interrupted {
		if err == nil || !strings.Contains(err.Error(), "simulated host interruption") {
			t.Fatalf("expected simulated interruption, got %v", err)
		}
	} else if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != after || !approvedWrite {
		t.Fatalf("contents=%q approved=%v err=%v", data, approvedWrite, err)
	}
	round, err := j.load(ctx)
	if err != nil || len(round.Calls) != 1 {
		t.Fatalf("journal=%+v err=%v", round, err)
	}
	names := []string{"call_tool", "file_edit", "file_write"}
	if interrupted {
		if round.Calls[0].State != "started" {
			t.Fatalf("outer receipt unexpectedly persisted: %+v", round.Calls[0])
		}
		names = names[1:]
	}
	for _, name := range names {
		receipt := round.Calls[0].dispatchFor(name)
		if receipt == nil || receipt.State != "completed" || receipt.Error != "" || !strings.Contains(string(receipt.Result), "content_hash") {
			t.Fatalf("%s receipt: %+v", name, receipt)
		}
	}
	if !interrupted {
		return
	}
	req := &model.ChatRequest{Messages: []model.Message{{Role: model.RoleUser, Content: "continue"}}}
	resumed := agent.WithRunIdentity(ctx, agent.RunIdentity{InvocationID: "two"})
	if err := j.Before(resumed, &hooks.Event{Type: hooks.EventModelCallBefore, Input: req}); err != nil {
		t.Fatal(err)
	}
	leaf := round.Calls[0].dispatchFor("file_write")
	var receipts int
	for _, msg := range req.Messages {
		if msg.Role == model.RoleTool {
			receipts++
			if msg.ToolCallID != "edit" || msg.Name != "call_tool" || msg.Content != string(leaf.Result) {
				t.Fatalf("invalid recovered receipt: %+v", msg)
			}
		}
	}
	if receipts != 1 {
		t.Fatalf("recovered %d receipts; want one", receipts)
	}
}
