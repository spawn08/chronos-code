package orchestrator

import (
	"context"

	"github.com/spawn08/chronos/engine/hooks"
	"github.com/spawn08/chronos/engine/model"

	"github.com/spawn08/chronos-code/internal/execution"
	"github.com/spawn08/chronos-code/internal/modelsdev"
)

// outputTokensHook sets the configured finite allowance for unary replies and
// raises the per-reply output allowance for streaming
// Anthropic calls that leave MaxTokens unset. The provider otherwise sends
// max_tokens=4096, which truncates a single large file_write mid tool call;
// the truncated call is discarded and never executes.
//
// Only streaming calls are raised: unary calls run under the provider's total
// request timeout, where a longer reply would become a timeout instead of a
// recoverable output-limit stop. Cost-capped deliveries keep their own finite
// reservation (see deliveryBudgetHook).
type outputTokensHook struct{ unaryTokens int }

func (h outputTokensHook) Before(ctx context.Context, evt *hooks.Event) error {
	if evt == nil || evt.Type != hooks.EventModelCallBefore {
		return nil
	}
	req, ok := evt.Input.(*model.ChatRequest)
	if !ok || req == nil || req.MaxTokens > 0 {
		return nil
	}
	provider, _ := evt.Metadata["provider"].(model.Provider)
	modelID := req.Model
	if modelID == "" && provider != nil {
		modelID = provider.Model()
	}
	if streaming, _ := evt.Metadata["stream"].(bool); !streaming {
		if h.unaryTokens > 0 {
			req.MaxTokens = capOutputTokens(modelID, h.unaryTokens, modelsdev.LimitsFor(modelID).Output)
		}
		return nil
	}
	if provider == nil || !anthropicMessagesProvider(provider) {
		return nil
	}
	if lease, ok := execution.OperationLeaseFromContext(ctx); ok && lease.Lease.Delivery.MaxCostMicrodollars > 0 {
		return nil
	}
	req.MaxTokens = capOutputTokens(modelID, anthropicOutputTokens(modelID), modelsdev.LimitsFor(modelID).Output)
	return nil
}

func (outputTokensHook) After(context.Context, *hooks.Event) error { return nil }

// anthropicOutputTokens returns an output allowance every listed model
// family accepts, or 0 to keep the provider default.
func anthropicOutputTokens(modelID string) int { return model.AnthropicOutputTokens(modelID) }

// Clamp automatic allowances only. Explicit request limits are caller-owned.
func capOutputTokens(modelID string, tokens, catalogLimit int) int {
	if catalogLimit > 0 {
		tokens = min(tokens, catalogLimit)
	}
	if limit := model.KnownOutputLimit(modelID); limit > 0 {
		tokens = min(tokens, limit)
	}
	return tokens
}
