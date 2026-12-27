package orchestrator

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/spawn08/chronos-code/internal/config"
	"github.com/spawn08/chronos/engine/model"
	"github.com/spawn08/chronos/sdk/agent"
)

// Drive the default tool menu from model responses, not ExecuteTool or slash
// commands. A dynamic child must work even when no named roles are configured.
func TestModelDrivenJobs(t *testing.T) {
	root, _ := runtimeTestEnvironment(t)
	t.Chdir(root)
	cfg, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	cfg.MCP.Strict = true
	for i := range cfg.Agents {
		cfg.Agents[i].Model = runtimeTestConfig(root).Agents[0].Model
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	o, err := New(ctx, cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	defer o.Close()
	o.SetSkipPermissions(true)
	round := 0
	provider := resourceProvider{chat: func(ctx context.Context, req *model.ChatRequest) (*model.ChatResponse, error) {
		if ctx.Value(childContextKey{}) != nil {
			if len(req.Tools) != 1 || req.Tools[0].Function.Name != "file_read" {
				return nil, fmt.Errorf("unexpected child grants: %v", req.Tools)
			}
			return resourceReply("independent-finding"), nil
		}
		round++
		call := func(name, args string) (*model.ChatResponse, error) {
			return &model.ChatResponse{Role: model.RoleAssistant, StopReason: model.StopReasonToolCall, ToolCalls: []model.ToolCall{{ID: fmt.Sprintf("call-%d", round), Name: name, Arguments: args}}}, nil
		}
		var outputs strings.Builder
		for _, msg := range req.Messages {
			if msg.Role == model.RoleTool {
				outputs.WriteString(msg.Content)
			}
		}
		text := outputs.String()
		switch round {
		case 1:
			return call("discover_tools", `{"name":"spawn_subagent"}`)
		case 2:
			if !strings.Contains(text, "system_prompt") {
				return nil, fmt.Errorf("missing worker schema: %s", text)
			}
			return call("call_tool", `{"name":"spawn_subagent","arguments":{"task":"inspect layout","system_prompt":"Report evidence only.","tools":["file_read"]}}`)
		case 3:
			return call("shell", `{"command":"echo check-passed","run_in_background":true}`)
		case 4:
			id := regexp.MustCompile(`run-[A-Za-z0-9]{10,}`).FindString(text)
			if id == "" {
				return nil, fmt.Errorf("no run receipt: %s", text)
			}
			return call("call_tool", fmt.Sprintf(`{"name":"await_tool","arguments":{"tool_run_id":%q}}`, id))
		case 5:
			if !strings.Contains(text, "independent-finding") {
				return nil, fmt.Errorf("child not collected: %s", text)
			}
			id := regexp.MustCompile(`sh-[A-Za-z0-9]{10,}`).FindString(text)
			if id == "" {
				return nil, fmt.Errorf("no shell receipt: %s", text)
			}
			if !strings.Contains(text, "exit_code") {
				return call("call_tool", fmt.Sprintf(`{"name":"await_shell","arguments":{"shell_id":%q}}`, id))
			}
			fallthrough
		default:
			if !strings.Contains(text, "check-passed") || !strings.Contains(text, "exit_code") {
				return nil, fmt.Errorf("no shell output: %s", text)
			}
			return resourceReply("verified"), nil
		}
	}}
	if _, err = o.Execute(agent.WithModelProvider(ctx, provider), ExecutionRequest{Message: "Inspect layout and verify the workspace."}); err != nil || round < 5 {
		t.Fatalf("round %d: %v", round, err)
	}
}
