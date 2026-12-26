package orchestrator

import (
	"context"
	"strconv"
	"sync"
	"testing"

	"github.com/spawn08/chronos/engine/hooks"
	"github.com/spawn08/chronos/engine/model"
	"github.com/spawn08/chronos/storage"
)

func TestCacheStatsObservedPrefixChanges(t *testing.T) {
	o := &Orchestrator{active: "main", sessions: map[string]string{"main": "s"}}
	ctx := storage.WithSession(context.Background(), "s")
	chain := hooks.Chain{&workingContextHook{o: o}, requestMetricsHook{stats: &o.cacheStats}}
	req := &model.ChatRequest{Model: "one", Messages: []model.Message{
		{Role: model.RoleSystem, Content: "system"},
		{Role: model.RoleSystem, Content: "<project_instructions>rules"},
		{Role: model.RoleSystem, Content: "<project_instructions>more"},
		{Role: model.RoleSystem, Content: "tail", Uncached: true},
	}}
	after := func(ctx context.Context, evt *hooks.Event) {
		t.Helper()
		if err := chain.After(ctx, evt); err != nil {
			t.Fatal(err)
		}
	}
	evt := &hooks.Event{Type: hooks.EventModelCallAfter, Input: req, Output: &model.ChatResponse{Content: "ok"}}
	after(ctx, evt)
	req.Messages[3].Content = "new tail"
	after(ctx, evt)
	req.Messages[0].Content = "updated"
	req.Messages[1].Content += "!"
	req.Messages = req.Messages[:2]
	req.Tools = []model.ToolDefinition{{Type: "function", Function: model.FunctionDef{Name: "read"}}}
	after(ctx, evt)
	req.Messages = append(req.Messages, model.Message{Role: model.RoleSystem, Content: "Previous conversation summary:\nnotes"})
	after(ctx, evt)
	after(ctx, &hooks.Event{Type: hooks.EventToolCallAfter})
	after(context.Background(), &hooks.Event{Type: hooks.EventSummarization, Name: "s"})
	after(ctx, &hooks.Event{Type: hooks.EventSummarization, Name: "s", Error: context.Canceled})
	want := CacheStats{ModelCalls: 4, ToolCalls: 1, ToolSchemas: 1, SystemPrompt: 1, ProjectInstructions: 1, Other: 1, Compactions: 1}
	if got := o.SessionCacheStats(ctx); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	other := storage.WithTenant(ctx, "second")
	req.Tools = nil
	after(other, evt)
	after(storage.WithSession(ctx, "different"), evt)
	if got := o.SessionCacheStats(other); got != (CacheStats{ModelCalls: 1}) {
		t.Fatalf("cross-tenant counts: %+v", got)
	}
	if got := o.SessionCacheStats(ctx); got != want {
		t.Fatalf("cross-session counts: %+v", got)
	}
}

func TestCacheStatsConcurrentAndBounded(t *testing.T) {
	o := &Orchestrator{active: "main", sessions: map[string]string{"main": "0"}}
	ctx := storage.WithSession(context.Background(), "0")
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 100 {
				o.cacheStats.observe(ctx, &hooks.Event{Type: hooks.EventToolCallAfter})
				_ = o.SessionCacheStats(ctx)
			}
		})
	}
	wg.Wait()
	if got := o.SessionCacheStats(ctx).ToolCalls; got != 800 {
		t.Fatalf("tool calls %d", got)
	}
	for i := 1; i <= maxCacheStatsSessions; i++ {
		o.cacheStats.observe(storage.WithSession(ctx, strconv.Itoa(i)), &hooks.Event{Type: hooks.EventToolCallAfter})
	}
	if len(o.cacheStats.sessions) != maxCacheStatsSessions || o.SessionCacheStats(ctx) != (CacheStats{}) {
		t.Fatal("oldest session was not dropped at capacity")
	}
}
