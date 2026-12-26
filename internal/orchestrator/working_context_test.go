package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spawn08/chronos-code/internal/config"
	"github.com/spawn08/chronos/engine/hooks"
	"github.com/spawn08/chronos/engine/model"
)

func TestWorkingContextKeepsRawUserSeparateAndRefreshesTail(t *testing.T) {
	a := pipelineAgent(t)
	current := "old recall"
	a.ContextPinsFn = func(context.Context) []model.Message {
		return []model.Message{{Role: model.RoleSystem, Content: "standing"}, {Role: model.RoleSystem, TurnScoped: true, Content: current}}
	}
	o := &Orchestrator{cfg: &config.Config{Tools: config.ToolsConfig{LeanContext: true}}}
	o.installWorkingContext(a)
	pins := a.ContextPinsFn(context.Background())
	if len(pins) != 1 || pins[0].Content != "standing" {
		t.Fatalf("transient recall entered persisted pins: %v", pins)
	}
	req := &model.ChatRequest{Messages: []model.Message{{Role: model.RoleUser, Content: "live request"}}}
	if err := a.Hooks.Before(context.Background(), &hooks.Event{Type: hooks.EventModelCallBefore, Input: req}); err != nil {
		t.Fatal(err)
	}
	current = "new recall"
	if err := a.Hooks.Before(context.Background(), &hooks.Event{Type: hooks.EventModelCallBefore, Input: req}); err != nil {
		t.Fatal(err)
	}
	if len(req.Messages) != 2 || req.Messages[0].Content != "live request" || strings.Contains(req.Messages[1].Content, "old recall") || !strings.Contains(req.Messages[1].Content, "new recall") {
		t.Fatalf("tail not refreshed: %v", req.Messages)
	}
}

func TestScopedRulesActivateForSourceSubdirectory(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "src"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".cursor", "rules"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "src", "AGENTS.md"), []byte("NESTED_RULE"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".cursor", "rules", "typescript.mdc"), []byte("---\nglobs: src/**/*.ts\nalwaysApply: false\n---\nTYPESCRIPT_RULE"), 0o600); err != nil {
		t.Fatal(err)
	}
	hook := &scopedRulesHook{root: root, paths: map[string][]string{}}
	ctx := scopedRulesContext(root, "nested")
	if err := hook.Before(ctx, &hooks.Event{Type: hooks.EventToolCallBefore, Name: "file_read", Input: map[string]any{"path": "src/main.ts"}}); !errors.Is(err, errScopedInstructionsNeeded) {
		t.Fatal(err)
	}
	req := &model.ChatRequest{Messages: []model.Message{{Role: model.RoleUser, Content: "task"}}}
	if err := hook.Before(ctx, &hooks.Event{Type: hooks.EventModelCallBefore, Input: req}); err != nil {
		t.Fatal(err)
	}
	if len(req.Messages) != 2 || !strings.Contains(req.Messages[1].Content, "NESTED_RULE") || !strings.Contains(req.Messages[1].Content, "TYPESCRIPT_RULE") {
		t.Fatalf("rules missing: %+v", req.Messages)
	}
}

func TestWorkingContextPreservesScopedInstructionBytes(t *testing.T) {
	a := pipelineAgent(t)
	o := &Orchestrator{cfg: &config.Config{Tools: config.ToolsConfig{LeanContext: true}}}
	o.installWorkingContext(a)
	rules := strings.Repeat("instruction ", 1200) + "CRITICAL_LAST_RESTRICTION"
	req := &model.ChatRequest{Messages: []model.Message{{Role: model.RoleUser, Content: "live request"}, {Role: model.RoleUser, Name: "harness-scoped-rules", TurnScoped: true, Uncached: true, Content: rules}}}
	if err := a.Hooks.Before(context.Background(), &hooks.Event{Type: hooks.EventModelCallBefore, Input: req}); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, message := range req.Messages {
		if message.Name == "harness-scoped-rules" {
			found = message.Content == rules
		}
	}
	if !found {
		t.Fatal("working context changed delivered rule bytes")
	}
	trimmed, _ := trimMessages(model.NewTokenCounter("gpt-4o"), req.Messages, 0, 1)
	found = false
	for _, message := range trimmed {
		if message.Name == "harness-scoped-rules" {
			found = message.Content == rules
		}
	}
	if !found {
		t.Fatal("context pressure silently removed delivered rules")
	}
}

func TestRecallSnapshotIsLocalToOneTurnAndNotTheLiveState(t *testing.T) {
	a := pipelineAgent(t)
	loads := 0
	a.ContextPinsFn = func(ctx context.Context) []model.Message {
		loads++
		return []model.Message{{Role: model.RoleSystem, Content: "standing"}, {Role: model.RoleSystem, TurnScoped: true, Content: ctx.Value(messageKey{}).(string)}}
	}
	o := &Orchestrator{cfg: &config.Config{Tools: config.ToolsConfig{LeanContext: true}}}
	o.installWorkingContext(a)
	run := func(ctx context.Context, query string) {
		t.Helper()
		if got := a.ContextPinsFn(ctx); len(got) != 1 || got[0].Content != "standing" {
			t.Fatal(got)
		}
		for _, state := range []string{"live-one", "live-two", "live-three"} {
			req := &model.ChatRequest{Messages: []model.Message{{Role: model.RoleUser, Content: "latest"}, {Role: model.RoleUser, Uncached: true, Content: state}}}
			if err := a.Hooks.Before(ctx, &hooks.Event{Type: hooks.EventModelCallBefore, Input: req}); err != nil {
				t.Fatal(err)
			}
			if len(req.Messages) != 2 || !strings.Contains(req.Messages[1].Content, query) || !strings.Contains(req.Messages[1].Content, state) {
				t.Fatalf("wrong recall or stale state: %v", req.Messages)
			}
		}
	}
	parent := o.turnContextFor(t.Context(), "parent topic", "parent", "session")
	run(parent, "parent topic")
	run(withTurnInput(parent, "child topic"), "child topic")
	run(parent, "parent topic")
	run(o.turnContextFor(parent, "next topic", "parent", "session"), "next topic")
	if loads != 3 {
		t.Fatalf("pin sources ran %d times for three invocations", loads)
	}
}
