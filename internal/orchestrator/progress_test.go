package orchestrator

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/spawn08/chronos-code/internal/config"
	"github.com/spawn08/chronos/engine/hooks"
	"github.com/spawn08/chronos/engine/model"
	"github.com/spawn08/chronos/sdk/agent"
)

func TestProgressPacing(t *testing.T) {
	now := time.Now()
	p := turnProgress{since: now}
	silent := &model.ChatResponse{Content: "  ", Reasoning: "not a visible update", ToolCalls: []model.ToolCall{{ID: "a"}, {ID: "b"}}}
	if p.due(now.Add(time.Minute)) {
		t.Fatal("no tools yet")
	}
	for round := 1; round <= 20; round++ {
		p.observe(silent, now)
		if p.due(now) != (round == 5 || round == 10 || round == 15) {
			t.Fatalf("wrong reminder on round %d", round)
		}
	}
	p.observe(&model.ChatResponse{Content: "I found the failing case.", ToolCalls: silent.ToolCalls}, now)
	if p.due(now.Add(time.Minute)) {
		t.Fatal("visible update must reset silence")
	}
	p.observe(silent, now)
	if p.due(now.Add(59*time.Second)) || !p.due(now.Add(time.Minute)) || p.due(now.Add(2*time.Minute)) {
		t.Fatal("slow tool should prompt only once")
	}
}

// Simulate six read-only tool rounds. A reminder may change the next request,
// never the number of calls or the actual conversation returned to the user.
type progressProvider struct {
	skillContextTestProvider
	round int
}

func (p *progressProvider) StreamChat(_ context.Context, req *model.ChatRequest) (<-chan *model.ChatResponse, error) {
	p.record(req)
	p.round++
	reply := &model.ChatResponse{Role: model.RoleAssistant, Content: "I checked six capabilities.", StopReason: model.StopReasonEnd}
	if p.round <= 6 {
		name := []string{"file_read", "file_edit", "file_write", "shell", "file_list", "file_grep"}[p.round-1]
		reply.Content = ""
		reply.StopReason = model.StopReasonToolCall
		reply.ToolCalls = []model.ToolCall{{ID: fmt.Sprintf("cap-%d", p.round), Name: "discover_tools", Arguments: fmt.Sprintf(`{"name":%q}`, name)}}
	}
	ch := make(chan *model.ChatResponse, 1)
	ch <- reply
	close(ch)
	return ch, nil
}

func TestInteractiveProgressInToolLoop(t *testing.T) {
	root, _ := runtimeTestEnvironment(t)
	t.Chdir(root)
	cfg, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Agents[0].Model = runtimeTestConfig(root).Agents[0].Model
	cfg.MCP.Strict = true
	o, err := New(t.Context(), cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	defer o.Close()
	guidance := cfg.InteractiveProgress
	if guidance.Prompt == "" || guidance.Reminder == "" {
		t.Fatal("missing embedded interactive guidance")
	}
	for _, tc := range []struct {
		name        string
		optIn, want bool
	}{
		{"interactive", true, true}, {"headless", false, false}, {"operator override", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "operator override" {
				o.AppendSystemPrompt("Reply with the result only.")
			}
			p := new(progressProvider)
			ctx := agent.WithModelProvider(t.Context(), p)
			result, err := o.Execute(ctx, ExecutionRequest{Message: "Inspect the tool descriptions without editing files.", Mode: ExecutionStreaming, SessionID: tc.name, ProgressUpdates: tc.optIn})
			if err != nil {
				t.Fatal(err)
			}
			var answer strings.Builder
			for chunk := range result.Stream {
				if chunk.Err != nil {
					t.Fatal(chunk.Err)
				}
				answer.WriteString(chunk.Content)
			}
			done := <-result.Completion
			if done.Err != nil || answer.String() != "I checked six capabilities." || len(p.requests) != 7 {
				t.Fatalf("completion: err=%v text=%q calls=%d", done.Err, answer.String(), len(p.requests))
			}
			for i, req := range p.requests {
				prompts, reminders := 0, 0
				for _, msg := range req.Messages {
					n, m := strings.Count(msg.Content, guidance.Prompt), strings.Count(msg.Content, guidance.Reminder)
					if n+m > 0 && (msg.Name != workingContextName || !msg.TurnScoped || !msg.Uncached) {
						t.Fatal("guidance entered durable history")
					}
					prompts += n
					reminders += m
				}
				wantPrompts, wantReminders := 0, 0
				if tc.want {
					wantPrompts = 1
					if i == 5 {
						wantReminders = 1
					}
				}
				if prompts != wantPrompts || reminders != wantReminders {
					t.Fatalf("request %d: prompts=%d reminders=%d", i, prompts, reminders)
				}
			}
		})
	}
}

func TestProgressYieldsToLiveContext(t *testing.T) {
	p := &turnProgress{since: time.Now(), silent: 5}
	ctx := context.WithValue(t.Context(), turnPinsKey{}, &turnPins{progress: p})
	for _, id := range []agent.RunIdentity{{ParentInvocationID: "parent"}, {DeliveryID: "delivery"}} {
		if interactiveProgress(agent.WithRunIdentity(ctx, id)) != nil {
			t.Fatal("background work inherited the interactive loop")
		}
	}
	cfg := &config.Config{Tools: config.ToolsConfig{LeanContext: true}, InteractiveProgress: config.InteractiveProgress{Prompt: strings.Repeat("p", 400), Reminder: "reminder"}}
	hook := workingContextHook{o: &Orchestrator{cfg: cfg}}
	project := func(ctx context.Context) []model.Message {
		t.Helper()
		req := &model.ChatRequest{Messages: []model.Message{{Role: model.RoleUser, Content: "inspect"}, {Role: model.RoleUser, Uncached: true, Content: strings.Repeat("live", maxWorkingContextBytes)}}}
		if err := hook.Before(ctx, &hooks.Event{Type: hooks.EventModelCallBefore, Input: req}); err != nil {
			t.Fatal(err)
		}
		return req.Messages
	}
	if !reflect.DeepEqual(project(ctx), project(t.Context())) || p.reminders != 0 {
		t.Fatal("a progress hint displaced live task state or consumed the reminder allowance")
	}
}
