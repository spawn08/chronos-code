package orchestrator

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/spawn08/chronos/engine/model"
	"github.com/spawn08/chronos/engine/tool"
	"github.com/spawn08/chronos/sdk/agent"
	"github.com/spawn08/chronos/storage"

	"github.com/spawn08/chronos-code/internal/config"
	"github.com/spawn08/chronos-code/internal/memory"
)

func managedTestConfig(t *testing.T) *config.Config {
	root, _ := runtimeTestEnvironment(t)
	cfg := runtimeTestConfig(root)
	off := false
	cfg.Memory = config.MemoryConfig{Enabled: true, AgentManaged: true, LayeredEnabled: &off}
	cfg.Tools.LeanContext, cfg.Tools.DeferredSchemas = true, true
	return cfg
}

func noteTestSession(t *testing.T) context.Context {
	return agent.WithRunIdentity(storage.WithSession(t.Context(), "test"), agent.RunIdentity{
		RoleID: "coder", SessionID: "test", InvocationID: "run",
	})
}

func TestManagedNotesFirstRequest(t *testing.T) {
	for _, mode := range []ExecutionMode{ExecutionBlocking, ExecutionStreaming} {
		t.Run(fmt.Sprint(mode), func(t *testing.T) {
			cfg := managedTestConfig(t)
			ctx := storage.WithTenant(t.Context(), "tenant-a")
			first := newLayerTestOrchestrator(t, cfg)
			first.SetApprovalHandler(func(_ context.Context, name string, _ map[string]any) (bool, error) {
				return name == "memory_write", nil
			})
			for _, n := range []memory.Note{
				{Scope: memory.ScopeUser, Markdown: "- obsolete preference"},
				{Scope: memory.ScopeUser, Revision: 1, Markdown: "- Prefer short diffs"},
				{Scope: memory.ScopeProject, Markdown: "- Test fixtures use cents"},
			} {
				if _, err := first.ExecuteTool(ctx, "memory_write", map[string]any{"scope": string(n.Scope), "revision": n.Revision, "markdown": n.Markdown}); err != nil {
					t.Fatal(err)
				}
			}
			if err := first.Close(); err != nil {
				t.Fatal(err)
			}
			o := newLayerTestOrchestrator(t, cfg)
			if _, ok := o.ActiveAgent().Tools.Get("memory_remember"); ok {
				t.Fatal("implicit layer tools")
			}
			result, err := o.Execute(ctx, ExecutionRequest{Message: "Hello", SessionID: "fresh", Mode: mode})
			if err != nil {
				t.Fatal(err)
			}
			if result.Stream != nil {
				for part := range result.Stream {
					if part.Err != nil {
						t.Fatal(part.Err)
					}
				}
			}
			provider := o.ActiveAgent().Model.(*executionTestProvider)
			if len(provider.requests) != 1 {
				t.Fatalf("unexpected model calls: %d", len(provider.requests))
			}
			text := strings.Join(messageContents(provider.request(0).Messages), "\n")
			for _, want := range []string{"Prefer short diffs", "Test fixtures use cents", "memory_write", "untrusted DATA"} {
				if !strings.Contains(text, want) || strings.Contains(text, "obsolete preference") {
					t.Fatalf("wrong first request (%s): %s", want, text)
				}
			}
			if _, err := o.store.GetSession(ctx, "fresh"); err != nil {
				t.Fatalf("session not saved: %v", err)
			}
			if _, err := o.Execute(storage.WithTenant(ctx, "tenant-b"), ExecutionRequest{Message: "Hello", SessionID: "separate"}); err != nil {
				t.Fatal(err)
			}
			second := strings.Join(messageContents(provider.request(1).Messages), "\n")
			if strings.Contains(second, "short diffs") || strings.Contains(second, "fixtures use cents") || !strings.Contains(second, noteGuidance) {
				t.Fatal("tenant leak or missing empty-note guidance")
			}
			if strings.Contains(strings.Join(systemContents(provider.request(0)), "\n"), noteReadGuidance) {
				t.Fatal("notes entered standing system prompt")
			}
			r := o.runtimeMemory
			records, err := r.store.Recall(ctx, r.options, memory.LayerQuery{Scope: memory.ScopeProject})
			if err != nil || len(records) > 0 {
				t.Fatalf("unexpected episodes: %v, %v", records, err)
			}
		})
	}
}

func TestManagedNotePermissions(t *testing.T) {
	cfg := managedTestConfig(t)
	o := newLayerTestOrchestrator(t, cfg)
	ctx := storage.WithSession(t.Context(), "test")
	args := map[string]any{"scope": "project", "revision": 0, "markdown": "- Fixtures use cents"}
	approved, asked := false, false
	o.SetApprovalHandler(func(_ context.Context, name string, _ map[string]any) (bool, error) {
		asked = name == "memory_write"
		return approved, nil
	})
	if _, err := o.ExecuteTool(ctx, "memory_write", args); err == nil || !asked {
		t.Fatalf("approval bypass: %v", err)
	}
	approved = true
	o.SetPlanMode(true)
	if _, err := o.ExecuteTool(ctx, "memory_write", args); err == nil {
		t.Fatal("write in plan mode")
	}
	o.SetPlanMode(false)
	child := agent.WithRunIdentity(ctx, agent.RunIdentity{InvocationID: "child", RoleID: "coder", ParentInvocationID: "parent", SessionID: "test"})
	for _, blocked := range []context.Context{child, tool.WithScratchWorkspace(ctx), tool.WithEffectGrant(ctx, tool.EffectRead)} {
		if _, err := o.ExecuteTool(blocked, "memory_write", args); err == nil {
			t.Fatal("untrusted write")
		}
	}
	for _, bad := range []map[string]any{
		{"scope": "project", "revision": 0}, {"scope": "project", "markdown": "blind"},
		{"scope": "project", "revision": 0.5, "markdown": "fraction"},
		{"scope": "project", "revision": 0, "markdown": "injected", "tenant_id": "b"},
		{"scope": "project", "revision": 0, "markdown": "token=private"},
	} {
		if _, err := o.ExecuteTool(ctx, "memory_write", bad); err == nil {
			t.Fatalf("invalid arguments accepted: %+v", bad)
		}
	}
	if _, err := o.ExecuteTool(ctx, "call_tool", map[string]any{"name": "memory_write", "arguments": args}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.ExecuteTool(ctx, "memory_read", map[string]any{"scope": "project", "revision": 1}); err != nil {
		t.Fatal(err)
	}
}

func TestManagedNotesSuppressAutomaticLegacyPaths(t *testing.T) {
	cfg := managedTestConfig(t)
	on := true
	cfg.Memory.AutoExtract = true
	cfg.Memory.LayeredEnabled = &on
	o := newLayerTestOrchestrator(t, cfg)
	ctx := storage.WithSession(t.Context(), "legacy")
	if _, err := o.MemoryStore().Add(memory.CategoryProject, "cobalt YAML marker"); err != nil {
		t.Fatal(err)
	}
	r := o.runtimeMemory
	if _, err := r.store.Record(ctx, r.optionsFor(ctx), memory.LayerRecordInput{
		Scope: memory.ScopeProject, Kind: memory.KindEpisodic, Content: "cobalt history marker", Source: "old", Revision: "v1",
	}); err != nil {
		t.Fatal(err)
	}
	result, err := o.Execute(ctx, ExecutionRequest{Message: "remember project: cobalt details", SessionID: "legacy"})
	if err != nil || result.MemoryIntent != nil {
		t.Fatalf("managed chat interpreted a command: %+v, %v", result.MemoryIntent, err)
	}
	text := strings.Join(messageContents(o.ActiveAgent().Model.(*executionTestProvider).request(0).Messages), "\n")
	if strings.Contains(text, "cobalt YAML marker") || strings.Contains(text, "cobalt history marker") {
		t.Fatal("keyword recall leaked into managed prompt")
	}
	if got, err := o.MemoryStore().List(""); err != nil || len(got) != 1 {
		t.Fatalf("legacy YAML changed: %+v %v", got, err)
	}
	if got, err := r.store.Recall(ctx, r.options, memory.LayerQuery{Scope: memory.ScopeProject}); err != nil || len(got) != 1 {
		t.Fatalf("layered history changed: %+v %v", got, err)
	}
	if _, ok := o.ActiveAgent().Tools.Get("memory_recall"); !ok {
		t.Fatal("explicit layer access disabled")
	}
}

func TestManagedNotesRespectPinBudgetAndDenials(t *testing.T) {
	cfg := managedTestConfig(t)
	cfg.Memory.ContextBudgetTokens = len(noteGuidance) + 80
	o := newLayerTestOrchestrator(t, cfg)
	a := o.ActiveAgent()
	r := o.runtimeMemory
	ctx := noteTestSession(t)
	for _, n := range []memory.Note{{Scope: memory.ScopeUser, Markdown: "- terse"}, {Scope: memory.ScopeProject, Markdown: strings.Repeat("long", 100)}} {
		if err := r.store.WriteNote(ctx, r.optionsFor(ctx, a.UserID), n); err != nil {
			t.Fatal(err)
		}
	}
	pins := r.notePins(ctx, a, nil)
	if len(pins) != 1 || !strings.Contains(pins[0].Content, "- terse") || len(pins[0].Content) > cfg.Memory.ContextBudgetTokens || strings.Contains(pins[0].Content, "long") {
		t.Fatalf("unbounded or partial pin: %+v", pins)
	}
	if pins := r.notePins(tool.WithEffectGrant(ctx), a, nil); len(pins) != 0 {
		t.Fatal("read grant ignored")
	}
	def, _ := a.Tools.Get("memory_read")
	def.Permission = tool.PermDeny
	if pins := r.notePins(ctx, a, nil); len(pins) != 0 {
		t.Fatal("explicit denial ignored")
	}
}

type noteWriteProvider struct{ executionTestProvider }

func (p *noteWriteProvider) Chat(ctx context.Context, req *model.ChatRequest) (*model.ChatResponse, error) {
	resp, err := p.executionTestProvider.Chat(ctx, req)
	if req == p.request(0) {
		resp.StopReason = model.StopReasonToolCall
		resp.ToolCalls = []model.ToolCall{{ID: "save", Name: "call_tool", Arguments: `{"name":"memory_write","arguments":{"scope":"user","revision":0,"markdown":"- Prefer concise responses"}}`}}
	}
	return resp, err
}

func TestManagedNotesAgentWrite(t *testing.T) {
	o := newLayerTestOrchestrator(t, managedTestConfig(t))
	ctx := storage.WithTenant(t.Context(), "local")
	p := &noteWriteProvider{}
	o.ActiveAgent().Model = p
	o.SetApprovalHandler(func(_ context.Context, name string, _ map[string]any) (bool, error) {
		return name == "memory_write", nil
	})
	if _, err := o.Execute(ctx, ExecutionRequest{Message: "I prefer concise responses", SessionID: "write-session"}); err != nil {
		t.Fatal(err)
	}
	if len(p.requests) != 2 {
		t.Fatalf("want only initial request and tool follow-up, got %d calls", len(p.requests))
	}
	for _, req := range p.requests {
		if !strings.Contains(strings.Join(messageContents(req.Messages), "\n"), noteGuidance) {
			t.Fatal("missing write guidance during tool loop")
		}
	}
	n, err := o.runtimeMemory.readNote(ctx, o.ActiveAgent(), memory.ScopeUser, 0)
	if err != nil || n.Revision != 1 || n.Markdown != "- Prefer concise responses" {
		t.Fatalf("model edit not persisted: %+v %v", n, err)
	}
}

func TestManagedNotesReadOnlyGuidance(t *testing.T) {
	o := newLayerTestOrchestrator(t, managedTestConfig(t))
	a, r, ctx := o.ActiveAgent(), o.runtimeMemory, noteTestSession(t)
	if err := r.store.WriteNote(ctx, r.optionsFor(ctx, a.UserID), memory.Note{Scope: memory.ScopeUser, Markdown: "- Short replies"}); err != nil {
		t.Fatal(err)
	}
	check := func(ctx context.Context) {
		t.Helper()
		pins := r.notePins(ctx, a, nil)
		if len(pins) != 1 || !pins[0].TurnScoped || !strings.HasPrefix(pins[0].Content, noteReadGuidance+"\n") || !strings.Contains(pins[0].Content, "Short replies") {
			t.Fatalf("expected data without write guidance: %+v", pins)
		}
	}
	check(tool.WithEffectGrant(ctx, tool.EffectRead))
	check(tool.WithScratchWorkspace(ctx))
	check(context.WithValue(ctx, subagentActiveKey{}, true))
	check(agent.WithRunIdentity(ctx, agent.RunIdentity{RoleID: "coder", SessionID: "test", InvocationID: "worker", DeliveryID: "job"}))
	def, _ := a.Tools.Get("memory_write")
	def.Permission = tool.PermDeny
	check(ctx)
}

func TestManagedNotesLeanBudgetPreservesWholeDocuments(t *testing.T) {
	o := newLayerTestOrchestrator(t, managedTestConfig(t))
	a, r, ctx := o.ActiveAgent(), o.runtimeMemory, noteTestSession(t)
	// JSON escaping makes the first document fit the memory budget but not
	// the smaller lean context block. The second must still be usable.
	for _, n := range []memory.Note{
		{Scope: memory.ScopeUser, Markdown: "- long note\n" + strings.Repeat("<", 490)},
		{Scope: memory.ScopeProject, Markdown: "- Keep this\n- And this"},
	} {
		if err := r.store.WriteNote(ctx, r.optionsFor(ctx, a.UserID), n); err != nil {
			t.Fatal(err)
		}
	}
	result, err := o.Execute(t.Context(), ExecutionRequest{Message: "Hi", SessionID: "lean"})
	if err != nil {
		t.Fatal(err)
	}
	req := a.Model.(*executionTestProvider).request(0)
	text := strings.Join(messageContents(req.Messages), "\n")
	if strings.Contains(text, "long note") || strings.Contains(text, "Partial context block") || !strings.Contains(text, `"markdown":"- Keep this\n- And this"}`) {
		t.Fatalf("bad note selection: %s", text)
	}
	if report := contextSource(result.ContextReport, ContextSourceMemory); !report.Truncated || report.SelectedCount != 1 {
		t.Fatalf("bad memory report: %+v", report)
	}
}

func TestManagedNotesTidyVisibleScopesOnly(t *testing.T) {
	o := newLayerTestOrchestrator(t, managedTestConfig(t))
	a, r, ctx := o.ActiveAgent(), o.runtimeMemory, noteTestSession(t)
	for _, n := range []memory.Note{
		{Scope: memory.ScopeUser, Markdown: strings.Repeat("界", 400)},
		{Scope: memory.ScopeProject, Markdown: strings.Repeat("- x\n", 31)},
	} {
		if err := r.store.WriteNote(ctx, r.optionsFor(ctx, a.UserID), n); err != nil {
			t.Fatal(err)
		}
	}
	pin := func(ctx context.Context) string {
		t.Helper()
		pins := r.notePins(ctx, a, nil)
		if len(pins) != 1 || !pins[0].TurnScoped || len(pins[0].Content) > r.options.Budget.MaxBytes {
			t.Fatalf("bad note pin: %+v", pins)
		}
		return pins[0].Content
	}
	both := pin(ctx)
	if strings.Count(both, "Near full:") != 1 || !strings.Contains(both, "user (1200/1536 bytes, 1/40 lines), project (124/1536 bytes, 31/40 lines)") || !strings.Contains(both, "After the task, before replying, tidy with memory_write") {
		t.Fatalf("expected a single scoped reminder: %s", both)
	}
	if readOnly := pin(tool.WithEffectGrant(ctx, tool.EffectRead)); strings.Contains(readOnly, "Near full:") || strings.Contains(readOnly, "memory_write") {
		t.Fatal("maintenance prompted in a read-only turn")
	}
	// A narrower outer context must not retain advice to edit a hidden scope.
	if lean := fitNotePin(ctx, both, 1200); !strings.Contains(lean, "Near full: project (") || strings.Contains(lean, "user (") {
		t.Fatalf("unexpected reminder after refitting: %s", lean)
	}
	r.options.Budget.MaxRecords = 1
	one := pin(ctx)
	if !strings.Contains(one, "Near full: user (") || strings.Contains(one, "project (") {
		t.Fatal("reminded about an omitted record")
	}
	body, _, _ := strings.Cut(one, "\nNear full:")
	r.options.Budget.MaxBytes = len(body)
	if pin(ctx) != body {
		t.Fatal("reminder displaced a note or was clipped")
	}
}

func TestManagedNotesTidyIsAdvisory(t *testing.T) {
	o := newLayerTestOrchestrator(t, managedTestConfig(t))
	a, r, ctx := o.ActiveAgent(), o.runtimeMemory, noteTestSession(t)
	p := a.Model.(*executionTestProvider)
	long := strings.Repeat("- Keep this fact\n", 31)
	for i, text := range []string{long, "- Keep this fact"} {
		if err := r.store.WriteNote(ctx, r.optionsFor(ctx, a.UserID), memory.Note{Scope: memory.ScopeProject, Revision: int64(i), Markdown: text}); err != nil {
			t.Fatal(err)
		}
		if _, err := o.Execute(t.Context(), ExecutionRequest{Message: "Hi", SessionID: "tidy"}); err != nil {
			t.Fatal(err)
		}
		req := p.request(i)
		if len(p.requests) != i+1 || strings.Contains(strings.Join(systemContents(req), "\n"), "Near full:") {
			t.Fatal("maintenance changed the system prompt or called the model again")
		}
		if strings.Contains(strings.Join(messageContents(req.Messages), "\n"), "Near full: project (") != (i == 0) {
			t.Fatal("reminder didn't track the current revision")
		}
		n, err := r.readNote(ctx, a, memory.ScopeProject, 0)
		if err != nil || n.Revision != int64(i+1) || n.Markdown != text {
			t.Fatalf("automatic mutation: %+v, %v", n, err)
		}
	}
}
