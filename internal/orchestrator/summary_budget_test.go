package orchestrator

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/spawn08/chronos/engine/hooks"
	"github.com/spawn08/chronos/engine/model"
	"github.com/spawn08/chronos/storage"
)

type reasoningSummaryProvider struct {
	executionTestProvider
	hiddenTokens int
}

func (p *reasoningSummaryProvider) Chat(ctx context.Context, req *model.ChatRequest) (*model.ChatResponse, error) {
	p.record(ctx, req)
	if req.MaxTokens <= p.hiddenTokens {
		return &model.ChatResponse{StopReason: model.StopReasonMaxTokens}, nil
	}
	return &model.ChatResponse{Content: "Goal: finish the task.", StopReason: model.StopReasonEnd}, nil
}

func TestCompactionAllowsForReasoningWithoutLosingHistory(t *testing.T) {
	for _, hidden := range []int{6000, 20000} {
		t.Run(fmt.Sprint(hidden), func(t *testing.T) {
			a := pipelineAgent(t)
			p := &reasoningSummaryProvider{executionTestProvider: executionTestProvider{modelID: "gpt-4o"}, hiddenTokens: hidden}
			a.Model = p
			a.ContextCfg.PreserveRecentTurns = 1
			o := &Orchestrator{store: a.Storage}
			o.installWorkingContext(a)
			a.Hooks = append(a.Hooks, newContextGuardHook(p.Model(), 0))
			ctx := storage.WithSession(context.Background(), "reasoning-summary")
			for i, role := range []string{"user", "assistant", "user", "assistant"} {
				if err := a.Storage.AppendEvent(ctx, &storage.Event{ID: fmt.Sprint(i), SessionID: "reasoning-summary", SeqNum: int64(i + 1), Type: "chat_message", Payload: map[string]any{"role": role, "content": "original transcript"}}); err != nil {
					t.Fatal(err)
				}
			}
			err := a.CompactSession(ctx, "reasoning-summary")
			events, readErr := a.Storage.ListEvents(ctx, "reasoning-summary", 0)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if hidden == 6000 {
				if err != nil || len(events) <= 4 || len(p.requests) != 1 {
					t.Fatalf("expected one summary call and a checkpoint: calls=%d events=%d err=%v", len(p.requests), len(events), err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "original history was kept") || len(events) != 4 || len(p.requests) != 1 {
				t.Fatalf("expected an actionable failure and original history: calls=%d events=%d err=%v", len(p.requests), len(events), err)
			}
		})
	}
}

type partialDocsProvider struct{ executionTestProvider }

func (*partialDocsProvider) Chat(context.Context, *model.ChatRequest) (*model.ChatResponse, error) {
	return &model.ChatResponse{Content: "Some of the project rules", StopReason: model.StopReasonMaxTokens}, nil
}

func TestProjectDocsRejectsPartialSummary(t *testing.T) {
	if summary, err := summarizeProjectDocs(context.Background(), &partialDocsProvider{}, "Project rules"); summary != "" || err == nil {
		t.Fatalf("expected no cacheable summary, got %q, %v", summary, err)
	}
}

func TestCompactionOutputBudgetRespectsModelAndPromptLimits(t *testing.T) {
	for _, tc := range []struct {
		name, modelID       string
		window, words, want int
	}{
		{"roomy", "fixture-model", 128000, 3500, 16384},
		{"small", "fixture-model", 8192, 100, 4096},
		{"small with long prompt", "fixture-model", 8192, 3500, 3444},
		{"less than SDK allowance fits", "fixture-model", 8192, 6000, 944},
		{"claude cap", "claude-3-5-sonnet", 128000, 3500, 8192},
		{"no space for output", "fixture-model", 8192, 7000, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prompt := strings.Repeat("history ", tc.words)
			req := &model.ChatRequest{Model: tc.modelID, MaxTokens: 2048, Messages: []model.Message{{Role: model.RoleSystem, Content: "You are a conversation summarizer."}, {Role: model.RoleUser, Content: prompt}}}
			evt := &hooks.Event{Type: hooks.EventModelCallBefore, Input: req}
			guard := newContextGuardHook(req.Model, 0, contextGuardOptions{ContextLimit: tc.window})
			err := guard.Before(context.Background(), evt)
			if tc.want == 0 {
				if err == nil || !strings.Contains(err.Error(), "insufficient context space") {
					t.Fatalf("expected compaction to fail without dropping its source, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if req.MaxTokens != tc.want || len(req.Messages) != 2 || req.Messages[1].Content != prompt {
				t.Fatalf("allowance=%d, want %d; messages=%d", req.MaxTokens, tc.want, len(req.Messages))
			}
		})
	}
}
