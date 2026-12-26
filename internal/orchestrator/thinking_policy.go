package orchestrator

import (
	"context"
	"fmt"

	"github.com/spawn08/chronos-code/internal/router"
	"github.com/spawn08/chronos/engine/hooks"
	"github.com/spawn08/chronos/engine/model"
	"github.com/spawn08/chronos/sdk/agent"
)

type thinkingPolicyKey struct{}
type thinkingPolicy struct{ agentID, effort string }
type thinkingPolicyHook struct{ agentID string }

func (o *Orchestrator) validateThinkingPolicy() error {
	if o.cfg == nil {
		return fmt.Errorf("automatic thinking requires router.adaptive_effort")
	}
	for _, band := range []string{"low", "medium", "high"} {
		switch o.cfg.Router.AdaptiveEffort[band] {
		case "low", "medium", "high":
		default:
			return fmt.Errorf("router.adaptive_effort.%s must be low, medium or high", band)
		}
	}
	if a := o.ActiveAgent(); a != nil && nativeThinkingUnsupported(a) {
		return fmt.Errorf("automatic thinking is unsupported with Gemini tools")
	}
	return nil
}

// Pick once at the request boundary. A fixed level, including off, bypasses
// this path. Never mutate the shared agent to choose a per-turn effort.
func (o *Orchestrator) withThinkingPolicy(ctx context.Context, id, message string) context.Context {
	o.routingMu.Lock()
	enabled := o.adaptiveThinking
	o.routingMu.Unlock()
	if !enabled {
		return ctx
	}
	if provider := agent.ModelProvider(ctx, nil); provider != nil {
		switch provider.Name() {
		case "gemini", "google":
			return ctx
		}
	}
	route, ok := requestRoutingFromContext(ctx)
	class := route.Classification
	if !ok || route.AgentID != id {
		class = router.ClassifyTask(message)
	}
	band := class.Complexity
	// A brief request can still require design or a cross-file refactor.
	if class.Kind == router.TaskKindArchitect {
		band = router.ComplexityHigh
	} else if class.Kind == router.TaskKindRefactor && band == router.ComplexityLow {
		band = router.ComplexityMedium
	}
	return context.WithValue(ctx, thinkingPolicyKey{}, thinkingPolicy{id, o.cfg.Router.AdaptiveEffort[string(band)]})
}

func (h thinkingPolicyHook) Before(ctx context.Context, e *hooks.Event) error {
	if e == nil || e.Type != hooks.EventModelCallBefore {
		return nil
	}
	policy, ok := ctx.Value(thinkingPolicyKey{}).(thinkingPolicy)
	if !ok || policy.agentID != h.agentID || ctx.Value(childContextKey{}) != nil {
		return nil
	}
	req, ok := e.Input.(*model.ChatRequest)
	if !ok || req == nil || summaryRequest(req) {
		return nil
	}
	req.Reasoning = &model.ReasoningConfig{Enabled: true, Effort: policy.effort, BudgetTokens: thinkingBudgetForEffort(policy.effort)}
	return nil
}
func (thinkingPolicyHook) After(context.Context, *hooks.Event) error { return nil }
