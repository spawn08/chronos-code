package orchestrator

import (
	"fmt"
	"testing"

	"github.com/spawn08/chronos-code/internal/config"
	"github.com/spawn08/chronos/engine/model"
	"github.com/spawn08/chronos/sdk/agent"
	storagememory "github.com/spawn08/chronos/storage/adapters/memory"
)

func TestAgentLedSuppressesSpecialistHint(t *testing.T) {
	o := &Orchestrator{cfg: &config.Config{Router: config.RouterConfig{AgentLed: true}}}
	if hint := o.workflowHint("chronos-code", "debug", "debugger", true); hint != "" {
		t.Fatalf("agent-led workflow hint = %q, want none", hint)
	}
}

func TestAgentLedDoesNotExecuteQuotedFollowup(t *testing.T) {
	for _, mode := range []ExecutionMode{ExecutionBlocking, ExecutionStreaming} {
		t.Run(fmt.Sprint(mode), func(t *testing.T) {
			provider := &outputLimitedProvider{responses: []*model.ChatResponse{{Role: model.RoleAssistant, Content: `The dialog now reads "Should I proceed?"`, StopReason: model.StopReasonEnd}}}
			a := newExecutionTestAgent("coder", provider)
			a.Storage = storagememory.New()
			o := &Orchestrator{cfg: &config.Config{Router: config.RouterConfig{AgentLed: true}}, agents: map[string]*agent.Agent{"coder": a}, active: "coder", taskPlans: newTaskPlanStore()}
			t.Cleanup(func() { _ = o.Close() })
			_, err := executeTestTurn(t.Context(), o, ExecutionRequest{Message: "Update the dialog text", SessionID: "dialog", Mode: mode})
			if err != nil || provider.calls != 1 {
				t.Fatalf("calls=%d err=%v", provider.calls, err)
			}
		})
	}
}
