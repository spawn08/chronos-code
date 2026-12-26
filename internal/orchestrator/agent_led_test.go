package orchestrator

import (
	"fmt"
	"strings"
	"testing"

	"github.com/spawn08/chronos-code/internal/config"
	"github.com/spawn08/chronos-code/internal/router"
	"github.com/spawn08/chronos/engine/model"
	"github.com/spawn08/chronos/sdk/agent"
	storagememory "github.com/spawn08/chronos/storage/adapters/memory"
)

func TestAgentLedKeepsExplicitPlanningOnly(t *testing.T) {
	o := &Orchestrator{cfg: &config.Config{Router: config.RouterConfig{AgentLed: true}}}
	for _, d := range []struct {
		action router.PPDAction
		reason string
		want   bool
	}{
		{router.PPDActionShadow, "package_breadth", false},
		{router.PPDActionShadow, "explicit_ppd", true},
		{router.PPDActionDelegate, "package_breadth", true},
	} {
		hint := o.workflowHint("chronos-code", "debug", "debugger", true, &router.PPDDecision{Action: d.action, Reason: d.reason})
		if strings.Contains(hint, "debugger") || strings.Contains(hint, "PPD requested:") != d.want || (!d.want && hint != "") {
			t.Fatalf("unexpected workflow hint: %q", hint)
		}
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
