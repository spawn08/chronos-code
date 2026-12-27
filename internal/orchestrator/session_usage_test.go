package orchestrator

import (
	"context"
	"errors"
	"testing"

	"github.com/spawn08/chronos-code/internal/budget"
	"github.com/spawn08/chronos/engine/hooks"
	"github.com/spawn08/chronos/engine/model"
	"github.com/spawn08/chronos/storage"
)

type failingUsageStore struct{ storage.Storage }

func (s failingUsageStore) InsertTrace(ctx context.Context, trace *storage.Trace) error {
	if trace.Kind == sessionUsageTrace && !trace.EndedAt.IsZero() {
		return errors.New("usage completion write failed")
	}
	return s.Storage.InsertTrace(ctx, trace)
}

func TestSessionUsageRestoresExactSpendAndForegroundWindow(t *testing.T) {
	o := newTestOrch(t)
	id := o.CurrentSessionID()
	ctx := storage.WithSession(t.Context(), id)
	h := budgetHook{tracker: o.budget, orchestrator: o}
	call := func(ctx context.Context, prompt int) {
		t.Helper()
		e := &hooks.Event{Type: hooks.EventModelCallBefore, Input: &model.ChatRequest{Model: "gpt-6.2-sol", MaxTokens: 100}, Metadata: map[string]any{guardBudgetMetadataKey: map[string]any{"context_limit": 128000}, "provider_attempts": 1}}
		if err := h.Before(ctx, e); err != nil {
			t.Fatal(err)
		}
		e.Type, e.Output = hooks.EventModelCallAfter, &model.ChatResponse{Usage: model.Usage{PromptTokens: prompt, CacheReadTokens: 25000, CacheReadInPrompt: true, CacheCreationTokens: 100, CompletionTokens: 20, ContextTokens: prompt + 20}}
		if err := h.After(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	call(ctx, 30118)
	call(context.WithValue(ctx, subagentActiveKey{}, true), 44000)
	call(context.WithValue(ctx, childContextKey{}, &childContext{}), 47000)
	want := RequestContext{30118, 128000}
	if got := o.LastRequestContext(); got != want {
		t.Fatalf("window = %+v, want %+v", got, want)
	}
	spent := o.SessionCost()
	if spent.SpentMicrodollars != 100486 || spent.ReservedMicrodollars != 0 || spent.HistoryIncomplete {
		t.Fatalf("cost = %+v", spent)
	}
	if err := o.store.AppendEvent(ctx, &storage.Event{ID: "finished", SessionID: id, SeqNum: 1, Type: "harness_execution_finished", Payload: map[string]any{"cost_microdollars": spent.SpentMicrodollars, "per_call_usage": true}}); err != nil {
		t.Fatal(err)
	}
	reopened := &Orchestrator{store: o.store, usageFiles: o.usageFiles, sessionMgr: o.sessionMgr, active: o.active, sessions: map[string]string{}}
	for range 2 {
		if _, err := reopened.ResumeSession(ctx, id); err != nil {
			t.Fatal(err)
		}
		if got := reopened.SessionCost(); got != spent {
			t.Fatalf("restored cost = %+v, want %+v", got, spent)
		}
		if got := reopened.LastRequestContext(); got != want {
			t.Fatalf("restored window = %+v, want %+v", got, want)
		}
	}
	if _, err := o.ResetSession(ctx); err != nil {
		t.Fatal(err)
	}
	if o.LastRequestContext() != (RequestContext{}) || o.SessionCost() != (budget.SessionCost{}) {
		t.Fatal("reset leaked prior session telemetry")
	}
}

func TestSessionUsageIncompleteAfterFailedCompletionWrite(t *testing.T) {
	o := newTestOrch(t)
	// This fixture injects a failure in the database compatibility path.
	o.writeUsageFiles = false
	store := o.store
	o.store = failingUsageStore{store}
	id := o.CurrentSessionID()
	ctx := storage.WithSession(t.Context(), id)
	h := budgetHook{tracker: o.budget, orchestrator: o}
	e := &hooks.Event{Type: hooks.EventModelCallBefore, Input: &model.ChatRequest{Model: "gpt-6.2-sol", MaxTokens: 200}}
	if err := h.Before(ctx, e); err != nil {
		t.Fatal(err)
	}
	defer func() { o.store = store }()
	restarted := &Orchestrator{store: store}
	if err := restarted.restoreSessionUsage(ctx, id); err != nil {
		t.Fatal(err)
	}
	if got := restarted.currentUSDBudget().Cost(id); !got.HistoryIncomplete || got.ReservedMicrodollars != 0 {
		t.Fatalf("interrupted usage = %+v", got)
	}
	e.Type, e.Output = hooks.EventModelCallAfter, &model.ChatResponse{Usage: model.Usage{CompletionTokens: 20}}
	if err := h.After(ctx, e); err == nil {
		t.Fatal("expected completion write failure")
	}
	if got := o.SessionCost(); !got.HistoryIncomplete || got.SpentMicrodollars != 200 || got.ReservedMicrodollars != 0 {
		t.Fatalf("live cost = %+v", got)
	}
	restarted = &Orchestrator{store: store}
	if err := restarted.restoreSessionUsage(ctx, id); err != nil {
		t.Fatal(err)
	}
	if got := restarted.currentUSDBudget().Cost(id); !got.HistoryIncomplete || got.SpentMicrodollars != 0 {
		t.Fatalf("unexpected recovered cost = %+v", got)
	}
}

func TestSessionUsageDistinguishesAbsentAndReportedUsage(t *testing.T) {
	for _, tc := range []struct {
		name       string
		attempts   int
		response   *model.ChatResponse
		failed     bool
		incomplete bool
		spent      budget.Microdollars
	}{
		{name: "canceled before provider"},
		{name: "missing report", attempts: 1, response: &model.ChatResponse{}, incomplete: true},
		{name: "cache convention without report", attempts: 1, response: &model.ChatResponse{Usage: model.Usage{CacheReadInPrompt: true}}, incomplete: true},
		{name: "reported zero", attempts: 1, response: &model.ChatResponse{UsageKnown: true}},
		{name: "failed but billed", attempts: 1, response: &model.ChatResponse{Usage: model.Usage{PromptTokens: 100, CompletionTokens: 20}}, failed: true, incomplete: true, spent: 400},
		{name: "retry then success", attempts: 2, response: &model.ChatResponse{Usage: model.Usage{CompletionTokens: 20}}, incomplete: true, spent: 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := newTestOrch(t)
			id := o.CurrentSessionID()
			ctx, cancel := context.WithCancel(storage.WithSession(t.Context(), id))
			defer cancel()
			h := budgetHook{tracker: o.budget, orchestrator: o}
			e := &hooks.Event{Type: hooks.EventModelCallBefore, Input: &model.ChatRequest{Model: "gpt-6.2-sol", MaxTokens: 100}}
			if err := h.Before(ctx, e); err != nil {
				t.Fatal(err)
			}
			e.Type, e.Output = hooks.EventModelCallAfter, tc.response
			e.Metadata["provider_attempts"] = tc.attempts
			if tc.failed || tc.attempts == 0 {
				cancel()
				e.Error = ctx.Err()
			}
			if err := h.After(ctx, e); err != nil {
				t.Fatal(err)
			}
			if got := o.SessionCost(); got.HistoryIncomplete != tc.incomplete || got.SpentMicrodollars != tc.spent || got.ReservedMicrodollars != 0 {
				t.Fatalf("unexpected live cost: %+v", got)
			}
			if got := o.LastRequestContext(); got != (RequestContext{}) {
				t.Fatalf("unexpected foreground window: %+v", got)
			}
			restarted := &Orchestrator{store: o.store, usageFiles: o.usageFiles}
			if err := restarted.restoreSessionUsage(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			if got, want := restarted.currentUSDBudget().Cost(id), o.SessionCost(); got != want {
				t.Fatalf("restored cost = %+v, want %+v", got, want)
			}
		})
	}
}
