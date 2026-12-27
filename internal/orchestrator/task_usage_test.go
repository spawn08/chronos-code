package orchestrator

import (
	"context"
	"errors"
	"testing"

	"github.com/spawn08/chronos/engine/hooks"
	"github.com/spawn08/chronos/engine/model"
	"github.com/spawn08/chronos/storage"

	"github.com/spawn08/chronos-code/internal/budget"
	"github.com/spawn08/chronos-code/internal/execution"
)

func TestTaskPricesEachRoundAndDelegatedModelOnce(t *testing.T) {
	runtime, err := newTaskRuntime("task", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := storage.WithSession(withTaskRuntime(context.Background(), runtime), "session")
	orch := &Orchestrator{}
	hook := deliveryBudgetHook{session: budgetHook{orchestrator: orch, tracker: budget.NewTracker(0, 0)}}
	call := func(ctx context.Context, id string, usage model.Usage) {
		t.Helper()
		event := &hooks.Event{Type: hooks.EventModelCallBefore, Input: &model.ChatRequest{Model: id}}
		if err := hook.Before(ctx, event); err != nil {
			t.Fatal(err)
		}
		event.Type, event.Output = hooks.EventModelCallAfter, &model.ChatResponse{Usage: usage}
		if err := hook.After(ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	// Both 60k rounds are below the 100k tier. The SDK's 120k summary is not.
	const parent = "claude-haiku-5-5"
	round := model.Usage{PromptTokens: 800, CacheReadTokens: 59_000, CacheCreationTokens: 200, CacheCreation1hTokens: 100, CompletionTokens: 20}
	call(ctx, parent, round)
	child := context.WithValue(ctx, subagentActiveKey{}, true)
	call(child, "gpt-4o", model.Usage{PromptTokens: 1000, CacheReadTokens: 800, CacheReadInPrompt: true, CompletionTokens: 2})
	call(ctx, parent, round)
	summary := round
	summary.Add(round)
	if err := runtime.recordModelUsage(parent, summary); err != nil {
		t.Fatal(err)
	}
	// Parent rounds: 80 + 590 + 12.5 + 20 + 10 = 712.5 each, rounded
	// per call. Child: 500 + 1000 + 20 = 1520.
	want := budget.SessionCost{InputTokens: 1800, CacheReadTokens: 118800, CacheCreationTokens: 400, OutputTokens: 42, SpentMicrodollars: 2946}
	if got := orch.currentUSDBudget().Cost("session"); got != want {
		t.Fatalf("session cost = %+v, want %+v", got, want)
	}
	var result ExecutionResult
	populateRuntimeResult(&result, runtime)
	wantUsage := model.Usage{PromptTokens: 1800, CacheReadTokens: 118800, CacheCreationTokens: 400, CacheCreation1hTokens: 200, CompletionTokens: 42}
	if result.Usage != wantUsage || result.CostMicrodollars != 2946 {
		t.Fatalf("task usage = %+v, cost = %d", result.Usage, result.CostMicrodollars)
	}
	if got := runtime.budget.Snapshot(); got.Tokens != 2242 || got.CostMicrodollars != 2946 {
		t.Fatalf("task budget = %+v", got)
	}
}

func TestTaskCapStillReconcilesDelegatedSpend(t *testing.T) {
	runtime, err := newTaskRuntimeWithLimits("task", t.TempDir(), execution.TaskLimits{CostMicrodollars: 1})
	if err != nil {
		t.Fatal(err)
	}
	ctx := storage.WithSession(withTaskRuntime(context.Background(), runtime), "s")
	ctx = context.WithValue(ctx, subagentActiveKey{}, true)
	orch := &Orchestrator{}
	hook := deliveryBudgetHook{session: budgetHook{orchestrator: orch, tracker: budget.NewTracker(0, 0)}}
	event := &hooks.Event{Type: hooks.EventModelCallBefore, Input: &model.ChatRequest{Model: "gpt-4o", MaxTokens: 10}}
	if err := hook.Before(ctx, event); err != nil {
		t.Fatal(err)
	}
	event.Type, event.Output = hooks.EventModelCallAfter, &model.ChatResponse{Usage: model.Usage{CompletionTokens: 2}}
	if err := hook.After(ctx, event); !errors.Is(err, execution.ErrTaskBudgetExceeded) {
		t.Fatalf("delegated cost cap = %v", err)
	}
	if got := orch.currentUSDBudget().Cost("s"); got.ReservedMicrodollars != 0 || got.SpentMicrodollars != 20 {
		t.Fatalf("delegated session cost = %+v", got)
	}
}

func TestBilledSubagentFailureCountsAgainstTask(t *testing.T) {
	runtime, err := newTaskRuntime("task", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	o := newTestOrch(t)
	id := o.CurrentSessionID()
	ctx := storage.WithSession(withTaskRuntime(t.Context(), runtime), id)
	ctx = context.WithValue(ctx, subagentActiveKey{}, true)
	var observed []model.Usage
	ctx = WithModelUsageObserver(ctx, func(_ string, u model.Usage) { observed = append(observed, u) })
	h := deliveryBudgetHook{session: budgetHook{orchestrator: o, tracker: o.budget}}
	u := model.Usage{PromptTokens: 1000, CacheReadTokens: 800, CacheReadInPrompt: true, CompletionTokens: 20}
	e := &hooks.Event{Type: hooks.EventModelCallBefore, Input: &model.ChatRequest{Model: "gpt-4o"}}
	if err := h.Before(ctx, e); err != nil {
		t.Fatal(err)
	}
	e.Type, e.Error = hooks.EventModelCallAfter, context.Canceled
	e.Output = &model.ChatResponse{Usage: u, Reasoning: "already included in completion tokens"}
	if err := h.After(ctx, e); err != nil {
		t.Fatal(err)
	}
	var result ExecutionResult
	populateRuntimeResult(&result, runtime)
	// 200 * 2.5 + 800 * 1.25 + 20 * 10. Cache hits don't consume the operational token cap.
	if result.CostMicrodollars != 1700 || result.Budget.CostMicrodollars != 1700 || result.Budget.Tokens != 220 || result.Usage.PromptTokens != 200 {
		t.Fatalf("task usage = %+v, cost = %d, budget = %+v", result.Usage, result.CostMicrodollars, result.Budget)
	}
	if got := o.SessionCost(); got.SpentMicrodollars != 1700 || !got.HistoryIncomplete || got.ReservedMicrodollars != 0 {
		t.Fatalf("session cost = %+v", got)
	}
	if len(observed) != 1 || observed[0] != u {
		t.Fatalf("observed usage = %+v", observed)
	}
}

func TestUnpricedDelegationSurvivesCompletionAndResume(t *testing.T) {
	o := newTestOrch(t)
	id := o.CurrentSessionID()
	h := deliveryBudgetHook{session: budgetHook{orchestrator: o, tracker: o.budget}}
	for _, cap := range []int64{1, 0} {
		runtime, err := newTaskRuntimeWithLimits("task", t.TempDir(), execution.TaskLimits{CostMicrodollars: cap})
		if err != nil {
			t.Fatal(err)
		}
		ctx := storage.WithSession(withTaskRuntime(t.Context(), runtime), id)
		ctx = context.WithValue(ctx, subagentActiveKey{}, true)
		e := &hooks.Event{Type: hooks.EventModelCallBefore, Input: &model.ChatRequest{Model: "private-deployment"}}
		err = h.Before(ctx, e)
		if cap > 0 {
			if !errors.Is(err, budget.ErrUnknownModel) {
				t.Fatalf("task cap admitted unpriced child: %v", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		e.Type = hooks.EventModelCallAfter
		e.Output = &model.ChatResponse{Usage: model.Usage{PromptTokens: 1000, CacheReadInPrompt: true, CacheReadTokens: 800, CacheCreationTokens: 50, CompletionTokens: 10}}
		if err := h.After(ctx, e); err != nil {
			t.Fatal(err)
		}
		var result ExecutionResult
		populateRuntimeResult(&result, runtime)
		envelope := ExecutionEnvelope(result, nil, EnvelopeMetadata{})
		if envelope.UnpricedCalls != 1 || envelope.Usage.PromptTokens != 150 || result.Budget.Tokens != 210 {
			t.Fatalf("unpriced task: %+v, budget: %+v", envelope, result.Budget)
		}
	}
	reopened := &Orchestrator{store: o.store, usageFiles: o.usageFiles}
	if err := reopened.restoreSessionUsage(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	want := budget.SessionCost{InputTokens: 150, CacheReadTokens: 800, CacheCreationTokens: 50, OutputTokens: 10, UnpricedCalls: 1}
	if got := reopened.currentUSDBudget().Cost(id); got != want || got != o.SessionCost() {
		t.Fatalf("restored = %+v, live = %+v, want %+v", got, o.SessionCost(), want)
	}
}
