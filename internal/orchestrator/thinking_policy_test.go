package orchestrator

import (
	"testing"

	"github.com/spawn08/chronos-code/internal/config"
	"github.com/spawn08/chronos/sdk/agent"
)

func TestThinkingPolicyScopesLevelToEachRequest(t *testing.T) {
	root, _ := runtimeTestEnvironment(t)
	t.Chdir(root)
	cfg, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	for i := range cfg.Agents {
		cfg.Agents[i].Model = runtimeTestConfig(root).Agents[0].Model
	}
	cfg.MCP.Strict = true
	o, err := New(t.Context(), cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	defer o.Close()
	provider := &skillContextTestProvider{}
	ctx := agent.WithModelProvider(t.Context(), provider)
	for i, tc := range []struct{ setting, msg, level string }{{"auto", "Explain this file.", "low"}, {"auto", "Design a system architecture for distributed payments.", "high"}, {"high", "Explain this file.", "high"}, {"off", "Explain this file.", "off"}} {
		if err := o.SetThinking(tc.setting); err != nil {
			t.Fatal(err)
		}
		if o.ThinkingLevel() != tc.setting {
			t.Fatal(o.ThinkingLevel())
		}
		if _, err := o.Execute(ctx, ExecutionRequest{Message: tc.msg}); err != nil {
			t.Fatal(err)
		}
		req := provider.request(i)
		got := "off"
		if req.Reasoning != nil && req.Reasoning.Enabled {
			got = req.Reasoning.Effort
		}
		if got != tc.level {
			t.Errorf("%s: got %q, want %q", tc.msg, got, tc.level)
		}
	}
	cfg.Router.AdaptiveEffort["low"] = "invalid"
	if err := o.SetThinking("auto"); err == nil || o.ThinkingLevel() != "off" {
		t.Error("invalid policy changed the active level")
	}
}
