package orchestrator

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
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

func noteFile(t *testing.T, o *Orchestrator, ctx context.Context, scope memory.Scope) (string, string) {
	t.Helper()
	user, project := o.runtimeMemory.noteDirs(ctx, o.ActiveAgent())
	dir := user
	if scope == memory.ScopeProject {
		dir = project
	}
	path, text, err := memory.ReadMemoryFile(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	return path, text
}

func TestManagedNotesFirstRequest(t *testing.T) {
	for _, mode := range []ExecutionMode{ExecutionBlocking, ExecutionStreaming} {
		t.Run(fmt.Sprint(mode), func(t *testing.T) {
			cfg := managedTestConfig(t)
			ctx := storage.WithTenant(t.Context(), "tenant-a")
			first := newLayerTestOrchestrator(t, cfg)
			for _, n := range []memory.Note{
				{Scope: memory.ScopeUser, Markdown: "- obsolete preference"},
				{Scope: memory.ScopeUser, Markdown: "- Prefer short diffs"},
				{Scope: memory.ScopeProject, Markdown: "- Test fixtures use cents"},
			} {
				if _, err := first.ExecuteTool(noteTestSession(t), "memory_write", map[string]any{"scope": string(n.Scope), "markdown": n.Markdown}); err != nil {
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
			local := t.Context()
			result, err := o.Execute(local, ExecutionRequest{Message: "Hello", SessionID: "fresh", Mode: mode})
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
			for _, want := range []string{"Prefer short diffs", "Test fixtures use cents", "memory_write", "<user_memory", "<project_memory", "MEMORY.md"} {
				if !strings.Contains(text, want) || strings.Contains(text, "obsolete preference") {
					t.Fatalf("wrong first request (%s): %s", want, text)
				}
			}
			if strings.Contains(strings.Join(systemContents(provider.request(0)), "\n"), "Prefer short diffs") && !strings.Contains(text, "<memory>") {
				t.Fatal("notes outside the memory block")
			}
			if _, err := o.store.GetSession(local, "fresh"); err != nil {
				t.Fatalf("session not saved: %v", err)
			}
			if _, err := o.Execute(ctx, ExecutionRequest{Message: "Hello", SessionID: "separate"}); err != nil {
				t.Fatal(err)
			}
			second := strings.Join(messageContents(provider.request(1).Messages), "\n")
			if strings.Contains(second, "short diffs") || strings.Contains(second, "fixtures use cents") || !strings.Contains(second, noteGuidance) {
				t.Fatal("tenant leak or missing empty-note guidance")
			}
			r := o.runtimeMemory
			records, err := r.store.Recall(local, r.options, memory.LayerQuery{Scope: memory.ScopeProject})
			if err != nil || len(records) > 0 {
				t.Fatalf("unexpected episodes: %v, %v", records, err)
			}
		})
	}
}

func TestManagedNotesLiveInDataDirectory(t *testing.T) {
	cfg := managedTestConfig(t)
	o := newLayerTestOrchestrator(t, cfg)
	ctx := noteTestSession(t)
	for _, text := range []string{"- first", "- second"} {
		if _, err := o.ExecuteTool(ctx, "memory_write", map[string]any{"scope": "project", "markdown": text}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := o.ExecuteTool(ctx, "memory_write", map[string]any{"scope": "project", "file": "build.md", "markdown": "# Build\n- make build"}); err != nil {
		t.Fatal(err)
	}
	path, text := noteFile(t, o, ctx, memory.ScopeProject)
	home := os.Getenv("CHRONOS_CODE_DATA_HOME")
	if text != "- second\n" || !strings.HasPrefix(path, filepath.Join(home, "memory", "projects")+string(filepath.Separator)) || filepath.Base(path) != "MEMORY.md" {
		t.Fatalf("unexpected note file %s: %q", path, text)
	}
	if strings.HasPrefix(path, o.runtimeMemory.root+string(filepath.Separator)) {
		t.Fatal("notes written into the repository")
	}
	got, err := o.ExecuteTool(ctx, "memory_read", map[string]any{"scope": "project", "revision": 1})
	if err != nil || !strings.Contains(fmt.Sprint(got), "- first") {
		t.Fatalf("earlier version not kept: %v %v", got, err)
	}
	pins := o.runtimeMemory.notePins(ctx, o.ActiveAgent(), nil)
	if len(pins) != 1 || !strings.Contains(pins[0].Content, "build.md (") || !strings.Contains(pins[0].Content, ": Build") {
		t.Fatalf("detail file not named: %+v", pins)
	}
	notes, err := o.CurrentNotes(ctx)
	if err != nil || len(notes) != 2 || notes[1].Path != path || !strings.Contains(strings.Join(notes[1].Files, ","), "build.md") {
		t.Fatalf("bad /memory view: %+v %v", notes, err)
	}
}

func TestManagedNotesImportEarlierNotesOnce(t *testing.T) {
	o := newLayerTestOrchestrator(t, managedTestConfig(t))
	a, r, ctx := o.ActiveAgent(), o.runtimeMemory, noteTestSession(t)
	if err := r.store.WriteNote(ctx, r.optionsFor(ctx, a.UserID), memory.Note{Scope: memory.ScopeUser, Markdown: "- Kept from SQLite"}); err != nil {
		t.Fatal(err)
	}
	if pins := r.notePins(ctx, a, nil); len(pins) != 1 || !strings.Contains(pins[0].Content, "Kept from SQLite") {
		t.Fatalf("earlier note not imported: %+v", pins)
	}
	path, text := noteFile(t, o, ctx, memory.ScopeUser)
	if text != "- Kept from SQLite\n" {
		t.Fatalf("import wrote %q", text)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if pins := r.notePins(ctx, a, nil); strings.Contains(pins[0].Content, "Kept from SQLite") {
		t.Fatal("deleted notes came back")
	}
}

func TestManagedNotePermissions(t *testing.T) {
	cfg := managedTestConfig(t)
	o := newLayerTestOrchestrator(t, cfg)
	ctx := noteTestSession(t)
	args := map[string]any{"scope": "project", "markdown": "- Fixtures use cents"}
	asked := false
	o.SetApprovalHandler(func(_ context.Context, name string, _ map[string]any) (bool, error) {
		asked = asked || name == "memory_write"
		return false, nil
	})
	if _, err := o.ExecuteTool(ctx, "memory_write", args); err != nil || asked {
		t.Fatalf("notes are the agent's own files: %v asked=%t", err, asked)
	}
	o.runtimeMemory.confirmWrites = true
	if _, err := o.ExecuteTool(ctx, "memory_write", args); err == nil || !asked {
		t.Fatalf("confirm_writes ignored: %v", err)
	}
	o.runtimeMemory.confirmWrites = false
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
		{"scope": "project"}, {"scope": "team", "markdown": "x"},
		{"scope": "project", "markdown": "injected", "tenant_id": "b"},
		{"scope": "project", "markdown": "token=private"},
		{"scope": "project", "file": "../escape.md", "markdown": "x"},
		{"scope": "project", "file": ".hidden", "markdown": "x"},
		{"scope": "project", "file": "a/b.md", "markdown": "x"},
		{"scope": "project", "markdown": "bell\a"},
	} {
		if _, err := o.ExecuteTool(ctx, "memory_write", bad); err == nil {
			t.Fatalf("invalid arguments accepted: %+v", bad)
		}
	}
	if _, err := o.ExecuteTool(ctx, "memory_read", map[string]any{"scope": "project", "revision": 0.5}); err == nil {
		t.Fatal("fractional revision")
	}
	if _, err := o.ExecuteTool(ctx, "call_tool", map[string]any{"name": "memory_write", "arguments": args}); err != nil {
		t.Fatal(err)
	}
	if _, text := noteFile(t, o, ctx, memory.ScopeProject); text != "- Fixtures use cents\n" {
		t.Fatalf("unexpected note %q", text)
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

func TestManagedNotesPinBoundsAndDenials(t *testing.T) {
	o := newLayerTestOrchestrator(t, managedTestConfig(t))
	a, r, ctx := o.ActiveAgent(), o.runtimeMemory, noteTestSession(t)
	long := strings.Repeat("- a note that is long enough to matter\n", 200)
	for scope, text := range map[string]string{"user": "- terse", "project": long} {
		if _, err := o.ExecuteTool(ctx, "memory_write", map[string]any{"scope": scope, "markdown": text}); err != nil {
			t.Fatal(err)
		}
	}
	pins := r.notePins(ctx, a, nil)
	if len(pins) != 1 || !pins[0].TurnScoped || len(pins[0].Content) > notePinMaxBytes || !strings.Contains(pins[0].Content, "- terse") {
		t.Fatalf("unbounded pin: %+v", pins)
	}
	if !strings.Contains(pins[0].Content, "the rest is only in the file") || !strings.Contains(pins[0].Content, "tidy it") {
		t.Fatal("long notes not cut or not flagged for tidying")
	}
	readOnly := r.notePins(tool.WithEffectGrant(ctx, tool.EffectRead), a, nil)
	if len(readOnly) != 1 || strings.Contains(readOnly[0].Content, "tidy it") || !strings.HasPrefix(readOnly[0].Content, "<memory>\n"+noteReadGuidance) {
		t.Fatalf("maintenance prompted in a read-only turn: %+v", readOnly)
	}
	if lean := fitNotePin(ctx, pins[0].Content, 1200); len(lean) > 1200 || !strings.Contains(lean, "memory_read") || !strings.Contains(lean, "- terse") {
		t.Fatalf("bad refit: %s", lean)
	}
	if fitNotePin(ctx, pins[0].Content, 100) != "" {
		t.Fatal("tiny budget kept a fragment")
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
		resp.ToolCalls = []model.ToolCall{{ID: "save", Name: "call_tool", Arguments: `{"name":"memory_write","arguments":{"scope":"user","markdown":"- Prefer concise responses"}}`}}
	}
	return resp, err
}

func TestManagedNotesAgentWrite(t *testing.T) {
	o := newLayerTestOrchestrator(t, managedTestConfig(t))
	ctx := storage.WithTenant(t.Context(), "local")
	p := &noteWriteProvider{}
	o.ActiveAgent().Model = p
	o.SetApprovalHandler(func(_ context.Context, name string, _ map[string]any) (bool, error) {
		return name != "memory_write", nil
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
	if _, text := noteFile(t, o, ctx, memory.ScopeUser); text != "- Prefer concise responses\n" {
		t.Fatalf("model edit not persisted: %q", text)
	}
}

func TestManagedNotesReadOnlyGuidance(t *testing.T) {
	o := newLayerTestOrchestrator(t, managedTestConfig(t))
	a, r, ctx := o.ActiveAgent(), o.runtimeMemory, noteTestSession(t)
	if _, err := o.ExecuteTool(ctx, "memory_write", map[string]any{"scope": "user", "markdown": "- Short replies"}); err != nil {
		t.Fatal(err)
	}
	check := func(ctx context.Context) {
		t.Helper()
		pins := r.notePins(ctx, a, nil)
		if len(pins) != 1 || !pins[0].TurnScoped || !strings.HasPrefix(pins[0].Content, "<memory>\n"+noteReadGuidance+"\n") || !strings.Contains(pins[0].Content, "Short replies") {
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
