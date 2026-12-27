package orchestrator

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/spawn08/chronos-code/internal/config"
	"github.com/spawn08/chronos/engine/hooks"
	"github.com/spawn08/chronos/engine/model"
	"github.com/spawn08/chronos/storage"
)

func TestAgentContextProjectionAndRecovery(t *testing.T) {
	a := pipelineAgent(t)
	o := &Orchestrator{store: a.Storage, cfg: &config.Config{Tools: config.ToolsConfig{LeanContext: true}}}
	o.installArtifacts(a)
	o.installWorkingContext(a)
	manage, _ := a.Tools.Get("manage_context")
	read, _ := a.Tools.Get("read_artifact")
	original := []model.Message{{Role: model.RoleSystem, Content: "rules"}, {Role: model.RoleUser, Content: "please help"}}
	for i := range 6 {
		id := fmt.Sprint(i)
		args := `{"path":"src.go"}`
		if i == 0 {
			args = `{"path":"AGENTS.md"}`
		}
		original = append(original, model.Message{Role: model.RoleAssistant, ToolCalls: []model.ToolCall{{ID: id, Name: "file_read", Arguments: args}}}, model.Message{Role: model.RoleTool, Name: "file_read", ToolCallID: id, Content: strings.Repeat("行", 1200) + "\nrecover this line\n" + strings.Repeat("終", 1200)})
	}
	render := func(ctx context.Context) []model.Message {
		req := &model.ChatRequest{Messages: original}
		if err := a.Hooks.Before(ctx, &hooks.Event{Type: hooks.EventModelCallBefore, Input: req}); err != nil {
			t.Fatal(err)
		}
		return req.Messages
	}
	ctx := withTurnInput(storage.WithSession(t.Context(), "one"), "please help")
	render(ctx)
	got, err := manage.Handler(ctx, map[string]any{"action": "preview"})
	if err != nil || len(got.(map[string]any)["eligible"].([]map[string]any)) != 2 {
		t.Fatal(got, err)
	}
	if _, err := manage.Handler(ctx, map[string]any{"action": "trim", "ids": []string{"0"}}); err == nil {
		t.Fatal("trimmed instructions")
	}
	if _, err := manage.Handler(ctx, map[string]any{"action": "trim", "ids": []any{"1"}}); err != nil {
		t.Fatal(err)
	}
	for _, run := range []context.Context{ctx, withTurnInput(ctx, "next")} {
		rows := render(run)
		for i, m := range original {
			if i == 5 {
				if !utf8.ValidString(rows[i].Content) || !strings.Contains(rows[i].Content, "read_artifact") || strings.Contains(rows[i].Content, "recover this line") {
					t.Fatal(rows[i])
				}
			} else if m.Content != rows[i].Content {
				t.Fatalf("unexpected edit at %d", i)
			}
		}
	}
	key := resultKey(original[5])
	data, err := read.Handler(ctx, map[string]any{"artifact_id": key, "offset": 2, "limit": 1})
	if err != nil || !strings.Contains(fmt.Sprint(data), "recover this line") {
		t.Fatal(data, err)
	}
	other := storage.WithSession(ctx, "two")
	if _, err := manage.Handler(other, map[string]any{"action": "trim"}); err == nil {
		t.Fatal("cross-session selection")
	}
	if _, err := read.Handler(other, map[string]any{"artifact_id": key}); err == nil {
		t.Fatal("cross-session artifact")
	}
	if _, err := manage.Handler(context.WithValue(ctx, childContextKey{}, &childContext{}), map[string]any{"action": "restore"}); err == nil {
		t.Fatal("child selected parent history")
	}
	if _, err := manage.Handler(ctx, map[string]any{"action": "restore"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(render(ctx)[5].Content, "recover this line") {
		t.Fatal("original history was mutated")
	}
}

func TestContextEditsRequirePairedResultsInSameBatch(t *testing.T) {
	ctx := storage.WithSession(t.Context(), "paired")
	large := strings.Repeat("x", 3000)
	messages := []model.Message{
		{Role: model.RoleAssistant, ToolCalls: []model.ToolCall{{ID: "duplicate", Name: "shell"}, {ID: "good", Name: "file_read"}, {ID: "wrong", Name: "file_read"}, {ID: "late", Name: "shell"}}},
		{Role: model.RoleTool, ToolCallID: "duplicate", Content: "short"},
		{Role: model.RoleTool, ToolCallID: "good", Content: large},
		{Role: model.RoleTool, ToolCallID: "duplicate", Content: large},
		{Role: model.RoleTool, ToolCallID: "wrong", Name: "file_write", Content: large},
		{Role: model.RoleUser, Content: "new turn"},
		{Role: model.RoleTool, ToolCallID: "late", Content: large},
	}
	for i := range 3 {
		messages = append(messages, guardToolRound(i, 1000)...)
	}
	var edits contextEdits
	edits.project(ctx, pipelineAgent(t).Storage.(storage.SessionFileStore), messages)
	if len(edits.candidates) != 1 || edits.candidates[0].ToolCallID != "good" || edits.bytes != len(large) {
		t.Fatalf("got %d candidates, %d bytes; want only the paired read", len(edits.candidates), edits.bytes)
	}
}
