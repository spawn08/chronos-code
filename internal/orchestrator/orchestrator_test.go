package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	guardrails "github.com/spawn08/chronos/engine/guardrails"
	"github.com/spawn08/chronos/engine/hooks"
	"github.com/spawn08/chronos/engine/mcp"
	"github.com/spawn08/chronos/engine/model"
	"github.com/spawn08/chronos/engine/tool"
	"github.com/spawn08/chronos/sdk/agent"
	"github.com/spawn08/chronos/sdk/harness"
	"github.com/spawn08/chronos/storage"
	storagememory "github.com/spawn08/chronos/storage/adapters/memory"
	storagesqlite "github.com/spawn08/chronos/storage/adapters/sqlite"

	"github.com/spawn08/chronos-code/internal/budget"
	"github.com/spawn08/chronos-code/internal/config"
	"github.com/spawn08/chronos-code/internal/learning"
	"github.com/spawn08/chronos-code/internal/mcpdiscover"
	"github.com/spawn08/chronos-code/internal/memory"
	"github.com/spawn08/chronos-code/internal/router"
	"github.com/spawn08/chronos-code/internal/security"
	"github.com/spawn08/chronos-code/internal/session"
	"github.com/spawn08/chronos-code/internal/toolcompress"
)

func TestSetupSessionsStartupSelection(t *testing.T) {
	ctx := context.Background()
	store, err := storagesqlite.New(":memory:")
	if err != nil {
		t.Fatalf("sqlite.New(:memory:) error = %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}
	mgr := session.NewManager(store, "")
	now := time.Now()
	if err := store.CreateSession(ctx, &storage.Session{ID: "existing-session", AgentID: "coder", Status: "running", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("CreateSession(existing session) error = %v", err)
	}
	agents := map[string]*agent.Agent{"coder": {ID: "coder"}}

	t.Run("ordinary startup creates fresh session", func(t *testing.T) {
		got := setupSessions(ctx, &config.Config{}, mgr, agents, "coder", "")["coder"]
		if got == "" || got == "existing-session" {
			t.Fatalf("session = %q, want a fresh session", got)
		}
	})

	t.Run("explicit resume wins", func(t *testing.T) {
		got := setupSessions(ctx, &config.Config{}, mgr, agents, "coder", "existing-session")["coder"]
		if got != "existing-session" {
			t.Fatalf("session = %q, want explicit existing-session", got)
		}
	})

	t.Run("auto resume remains opt in", func(t *testing.T) {
		latest, err := mgr.Latest(ctx, "coder")
		if err != nil || latest == nil {
			t.Fatalf("Latest() = %+v, %v", latest, err)
		}
		got := setupSessions(ctx, &config.Config{Session: config.SessionConfig{AutoResume: true}}, mgr, agents, "coder", "")["coder"]
		if got != latest.ID {
			t.Fatalf("session = %q, want latest %q", got, latest.ID)
		}
	})
}

type routingTestProvider struct {
	provider string
	model    string
}

type closeTrackingStorage struct {
	storage.Storage
	mu     sync.Mutex
	closes int
	err    error
}

type failingSummaryStorage struct {
	storage.Storage
}

func (s failingSummaryStorage) ListSessions(context.Context, string, int, int) ([]*storage.Session, error) {
	return nil, errors.New("history unavailable")
}

type closeTrackingLSP struct {
	mu     sync.Mutex
	closes int
}

func (m *closeTrackingLSP) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closes++
	return nil
}

func (m *closeTrackingLSP) closeCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closes
}

func (s *closeTrackingStorage) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closes++
	return s.err
}

func (s *closeTrackingStorage) closeCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closes
}

func (p *routingTestProvider) Chat(context.Context, *model.ChatRequest) (*model.ChatResponse, error) {
	return nil, nil
}

func (p *routingTestProvider) StreamChat(context.Context, *model.ChatRequest) (<-chan *model.ChatResponse, error) {
	return nil, nil
}

func (p *routingTestProvider) Name() string  { return p.provider }
func (p *routingTestProvider) Model() string { return p.model }

type skillContextTestProvider struct {
	mu       sync.Mutex
	requests []*model.ChatRequest
}

type budgetTestProvider struct {
	mu       sync.Mutex
	calls    int
	modelID  string
	response *model.ChatResponse
	err      error
}

type subagentTestProvider struct {
	name     string
	modelID  string
	response string
	mu       sync.Mutex
	requests []*model.ChatRequest
}

type recoverableDenialProvider struct {
	calls    int
	requests []*model.ChatRequest
}

func (p *recoverableDenialProvider) Chat(_ context.Context, req *model.ChatRequest) (*model.ChatResponse, error) {
	p.calls++
	p.requests = append(p.requests, req)
	if p.calls == 1 {
		return &model.ChatResponse{
			StopReason: model.StopReasonToolCall,
			ToolCalls:  []model.ToolCall{{ID: "denied-1", Name: "file_read", Arguments: `{"path":".env"}`}},
		}, nil
	}
	return &model.ChatResponse{Role: model.RoleAssistant, Content: "recovered", StopReason: model.StopReasonEnd}, nil
}

func (*recoverableDenialProvider) StreamChat(context.Context, *model.ChatRequest) (<-chan *model.ChatResponse, error) {
	return nil, errors.New("unexpected streaming call")
}

func (*recoverableDenialProvider) Name() string  { return "recoverable-denial" }
func (*recoverableDenialProvider) Model() string { return "test-model" }

func (p *subagentTestProvider) Chat(_ context.Context, req *model.ChatRequest) (*model.ChatResponse, error) {
	p.mu.Lock()
	p.requests = append(p.requests, req)
	p.mu.Unlock()
	return &model.ChatResponse{Role: model.RoleAssistant, Content: p.response, StopReason: model.StopReasonEnd}, nil
}

func (p *subagentTestProvider) StreamChat(context.Context, *model.ChatRequest) (<-chan *model.ChatResponse, error) {
	return nil, errors.New("unexpected streaming call")
}

func (p *subagentTestProvider) Name() string  { return p.name }
func (p *subagentTestProvider) Model() string { return p.modelID }

func (p *budgetTestProvider) Chat(context.Context, *model.ChatRequest) (*model.ChatResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	return p.response, p.err
}

func (p *budgetTestProvider) StreamChat(context.Context, *model.ChatRequest) (<-chan *model.ChatResponse, error) {
	return nil, errors.New("unexpected streaming call")
}

func (p *budgetTestProvider) Name() string  { return "test" }
func (p *budgetTestProvider) Model() string { return p.modelID }

func (p *budgetTestProvider) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func newBudgetTestOrchestrator(provider model.Provider) *Orchestrator {
	a := &agent.Agent{
		ID:         "coder",
		Model:      provider,
		Tools:      tool.NewRegistry(),
		Guardrails: guardrails.NewEngine(),
	}
	orch := &Orchestrator{
		agents:   map[string]*agent.Agent{"coder": a},
		active:   "coder",
		sessions: map[string]string{"coder": "session-1"},
		budget:   budget.NewTracker(0, 500),
	}
	a.Hooks = append(a.Hooks, budgetHook{tracker: orch.budget, orchestrator: orch, agentID: a.ID})
	return orch
}

func TestSetupSubAgentsExecutesConfiguredWorker(t *testing.T) {
	parentProvider := &subagentTestProvider{name: "parent-provider", modelID: "parent", response: "parent"}
	workerProvider := &subagentTestProvider{name: "worker-provider", modelID: "worker", response: "worker analysis"}
	reviewerProvider := &subagentTestProvider{name: "reviewer-provider", modelID: "reviewer", response: "review findings"}
	parent, err := agent.New("coder", "Coder").WithModel(parentProvider).Build()
	if err != nil {
		t.Fatal(err)
	}
	worker, err := agent.New("researcher", "Researcher").WithModel(workerProvider).Build()
	if err != nil {
		t.Fatal(err)
	}
	reviewer, err := agent.New("reviewer", "Reviewer").WithModel(reviewerProvider).Build()
	if err != nil {
		t.Fatal(err)
	}
	parent.SubAgents = []*agent.Agent{worker, reviewer}
	agents := map[string]*agent.Agent{"coder": parent, "researcher": worker, "reviewer": reviewer}

	if err := setupSubAgents(agents); err != nil {
		t.Fatalf("setupSubAgents() error = %v", err)
	}
	definition, ok := parent.Tools.Get("spawn_subagent")
	if !ok {
		t.Fatal("primary agent has no spawn_subagent tool")
	}
	if !strings.Contains(definition.Description, "researcher") || !strings.Contains(definition.Description, "reviewer") {
		t.Errorf("spawn_subagent description = %q, want configured workers", definition.Description)
	}
	result, err := parent.Tools.Execute(context.Background(), "spawn_subagent", map[string]any{
		"agent": "researcher",
		"task":  "analyze the project",
	})
	if err != nil {
		t.Fatalf("spawn_subagent execution error = %v", err)
	}
	resultMap, ok := result.(map[string]any)
	if !ok || resultMap["agent"] != "researcher" || resultMap["result"] != "worker analysis" {
		t.Errorf("spawn_subagent result = %#v", result)
	}
	orch := &Orchestrator{agents: agents, active: "coder", sessions: map[string]string{"coder": "session-1"}}
	direct, err := orch.RunSubagent(context.Background(), map[string]any{
		"agent": "researcher",
		"task":  "inspect directly",
	})
	if err != nil || direct != "worker analysis" {
		t.Fatalf("RunSubagent() = %q, %v", direct, err)
	}
	workerProvider.mu.Lock()
	defer workerProvider.mu.Unlock()
	if len(workerProvider.requests) != 2 {
		t.Fatalf("worker requests = %d, want 2", len(workerProvider.requests))
	}
	last := workerProvider.requests[1].Messages[len(workerProvider.requests[1].Messages)-1]
	if last.Content != "inspect directly" {
		t.Errorf("worker task = %q, want inspect directly", last.Content)
	}

	reviewResult, err := parent.Tools.Execute(context.Background(), "spawn_subagent", map[string]any{
		"agent": "reviewer",
		"task":  "review the project",
	})
	if err != nil {
		t.Fatalf("second spawn_subagent execution error = %v", err)
	}
	if got := reviewResult.(map[string]any)["result"]; got != "review findings" {
		t.Errorf("reviewer result = %#v, want review findings", got)
	}
}

func TestConfiguredSubagentUsesConfiguredProvider(t *testing.T) {
	for _, test := range []struct {
		name        string
		parentModel string
		childModel  string
	}{
		{name: "frontier parent cheap child", parentModel: "frontier", childModel: "cheap"},
		{name: "cheap parent frontier child", parentModel: "cheap", childModel: "frontier"},
	} {
		t.Run(test.name, func(t *testing.T) {
			parentProvider := &subagentTestProvider{name: "parent-provider", modelID: test.parentModel, response: "parent"}
			childProvider := &subagentTestProvider{name: "child-provider", modelID: test.childModel, response: "child"}
			child, err := agent.New("specialist", "Specialist").WithModel(childProvider).Build()
			if err != nil {
				t.Fatal(err)
			}
			runner := &configuredAgentRunner{agents: map[string]*agent.Agent{"specialist": child}}
			result, err := runner.Run(agent.WithModelProvider(context.Background(), parentProvider), harness.SubAgentSpec{Name: "specialist"}, "inspect")
			if err != nil {
				t.Fatal(err)
			}
			if result != "child" {
				t.Fatalf("result = %q, want child provider response", result)
			}
			parentProvider.mu.Lock()
			parentCalls := len(parentProvider.requests)
			parentProvider.mu.Unlock()
			if parentCalls != 0 {
				t.Fatalf("parent provider calls = %d, want 0", parentCalls)
			}
			childProvider.mu.Lock()
			defer childProvider.mu.Unlock()
			if len(childProvider.requests) != 1 {
				t.Fatalf("child provider calls = %d, want 1", len(childProvider.requests))
			}
			if got := childProvider.requests[0].Model; got != test.childModel {
				t.Fatalf("request model = %q, want %q", got, test.childModel)
			}
		})
	}
}

func TestConfiguredAgentRunnerRejectsDelegationCycle(t *testing.T) {
	runner := configuredAgentRunner{}
	ctx := context.WithValue(context.Background(), subagentPathKey{}, []string{"coder", "researcher"})
	_, err := runner.Run(ctx, harness.SubAgentSpec{Name: "researcher"}, "recurse")
	if err == nil || !strings.Contains(err.Error(), "delegation cycle") {
		t.Fatalf("cyclic Run() error = %v", err)
	}
}

func TestConfiguredAgentRunnerDoesNotCapIndependentDelegations(t *testing.T) {
	provider := &subagentTestProvider{name: "worker-provider", modelID: "worker", response: "done"}
	worker, err := agent.New("researcher", "Researcher").WithModel(provider).Build()
	if err != nil {
		t.Fatal(err)
	}
	runner := configuredAgentRunner{agents: map[string]*agent.Agent{"researcher": worker}}
	ctx := withSubagentTurnState(context.Background(), 0, "coder")
	spec := harness.SubAgentSpec{Name: "researcher"}
	for i := 0; i < 6; i++ {
		if _, err := runner.Run(ctx, spec, "bounded task"); err != nil {
			t.Fatalf("Run() %d error = %v", i+1, err)
		}
	}
}

func TestTurnModelCallLimit(t *testing.T) {
	ctx := withSubagentTurnState(context.Background(), 2, "coder")
	if err := claimTurnModelCall(ctx); err != nil {
		t.Fatalf("first model call rejected: %v", err)
	}
	if err := claimTurnModelCall(ctx); err != nil {
		t.Fatalf("second model call rejected: %v", err)
	}
	if err := claimTurnModelCall(ctx); err == nil || !strings.Contains(err.Error(), "model call limit exceeded") {
		t.Fatalf("third model call error = %v", err)
	}
}

func TestBudgetRejectsBeforeProviderInvocation(t *testing.T) {
	provider := &budgetTestProvider{modelID: "claude-haiku-4-5"}
	orch := newBudgetTestOrchestrator(provider)
	orch.SetUSDCap(1)

	_, err := orch.Chat(context.Background(), "hello")
	if !errors.Is(err, budget.ErrUSDBudgetExceeded) {
		t.Fatalf("Chat() error = %v, want ErrUSDBudgetExceeded", err)
	}
	if got := provider.callCount(); got != 0 {
		t.Fatalf("provider calls = %d, want 0", got)
	}
	if got := orch.SessionCost(); got != (budget.SessionCost{}) {
		t.Fatalf("SessionCost() = %+v, want no spend or reservation", got)
	}
}

func TestCompactActiveSession_NoActiveAgent(t *testing.T) {
	orch := &Orchestrator{agents: map[string]*agent.Agent{}, active: "missing"}
	if err := orch.CompactActiveSession(context.Background()); err == nil {
		t.Fatal("expected error for missing active agent")
	}
}

func TestCompactActiveSession_PropagatesAgentError(t *testing.T) {
	// newBudgetTestOrchestrator's agent has no Storage, so the underlying
	// agent.CompactSession call itself errors; CompactActiveSession must
	// surface that rather than silently succeeding.
	orch := newBudgetTestOrchestrator(&budgetTestProvider{modelID: "claude-haiku-4-5"})
	err := orch.CompactActiveSession(context.Background())
	if err == nil || !strings.Contains(err.Error(), "compact session") {
		t.Fatalf("CompactActiveSession() error = %v, want a wrapped compact session error", err)
	}
}

func TestCompactActiveSession_ResetsBudgetOnSuccess(t *testing.T) {
	store := storagememory.New()
	provider := &subagentTestProvider{name: "p", modelID: "test-model", response: "ok"}
	a, err := agent.New("coder", "Coder").WithModel(provider).WithStorage(store).Build()
	if err != nil {
		t.Fatalf("agent.New().Build() error = %v", err)
	}

	tracker := budget.NewTracker(1000, 500)
	orch := &Orchestrator{
		agents:   map[string]*agent.Agent{"coder": a},
		active:   "coder",
		sessions: map[string]string{"coder": "session-1"},
		budget:   tracker,
	}

	// Simulate prior usage accumulated against this session, so resetting
	// it afterward is actually observable.
	if err := tracker.After(context.Background(), &hooks.Event{
		Type:   hooks.EventModelCallAfter,
		Name:   "session-1",
		Output: &model.ChatResponse{Usage: model.Usage{PromptTokens: 100}},
	}); err != nil {
		t.Fatalf("seed tracker usage: %v", err)
	}
	if got := tracker.Used("session-1"); got != 100 {
		t.Fatalf("Used(session-1) before compaction = %d, want 100", got)
	}

	// The session has no persisted events, so agent.CompactSession is a
	// no-op success (nothing to summarize) — this test is about
	// CompactActiveSession's own budget-reset wiring, not the SDK's
	// summarization logic (covered separately in the chronos repo).
	if err := orch.CompactActiveSession(context.Background()); err != nil {
		t.Fatalf("CompactActiveSession() error = %v", err)
	}
	if got := tracker.Used("session-1"); got != 0 {
		t.Fatalf("Used(session-1) after compaction = %d, want 0", got)
	}
}

func TestBudgetHookDoesNotAbortWhenSessionCapExceeded(t *testing.T) {
	provider := &budgetTestProvider{modelID: "claude-haiku-4-5", response: &model.ChatResponse{Content: "ok"}}
	orch := newBudgetTestOrchestrator(provider)
	tracker := budget.NewTracker(100, 50)
	orch.budget = tracker
	hook := budgetHook{tracker: tracker, orchestrator: orch, agentID: "coder"}
	orch.agents["coder"].Hooks = []hooks.Hook{hook}

	ctx := storage.WithSession(context.Background(), "session-1")
	if err := tracker.After(ctx, &hooks.Event{
		Type:   hooks.EventModelCallAfter,
		Output: &model.ChatResponse{Usage: model.Usage{PromptTokens: 100}},
	}); err != nil {
		t.Fatalf("seed usage: %v", err)
	}

	err := hook.Before(ctx, &hooks.Event{
		Type:  hooks.EventModelCallBefore,
		Input: &model.ChatRequest{Model: "claude-haiku-4-5"},
	})
	if err != nil {
		t.Fatalf("Before() error = %v, want recovery instead of a hard stop", err)
	}
	if got := tracker.Used("session-1"); got != 0 {
		t.Fatalf("Used() after recovery = %d, want 0", got)
	}
}

func TestLearningTelemetryEnabledCreatesStoreAndIsolatesAgents(t *testing.T) {
	root := t.TempDir()
	agents := map[string]*agent.Agent{
		"coder":    {ID: "coder"},
		"reviewer": {ID: "reviewer"},
	}
	store, err := setupLearningTelemetry(context.Background(), &config.Config{
		Learning: config.LearningConfig{Enabled: true},
	}, root, agents)
	if err != nil {
		t.Fatalf("setupLearningTelemetry() error = %v", err)
	}
	if store == nil {
		t.Fatal("setupLearningTelemetry() store = nil, want SQL store")
	}
	t.Cleanup(func() { _ = store.Close(context.Background()) })

	dbPath := filepath.Join(root, config.ConfigDirName, "memory.db")
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("Stat(%q) error = %v", dbPath, err)
	}
	if len(agents["coder"].Hooks) != 1 || len(agents["reviewer"].Hooks) != 1 {
		t.Fatalf("agent hooks = (%#v, %#v), want one telemetry recorder each", agents["coder"].Hooks, agents["reviewer"].Hooks)
	}
	coderRecorder, coderOK := agents["coder"].Hooks[0].(*learning.TelemetryRecorder)
	reviewerRecorder, reviewerOK := agents["reviewer"].Hooks[0].(*learning.TelemetryRecorder)
	if !coderOK || !reviewerOK {
		t.Fatalf("agent hooks = (%#v, %#v), want telemetry recorders", agents["coder"].Hooks, agents["reviewer"].Hooks)
	}
	if coderRecorder == reviewerRecorder {
		t.Fatal("agents share one telemetry recorder, want isolated recorders")
	}
	evt := &hooks.Event{Type: hooks.EventModelCallBefore, Name: "test-model"}
	if err := coderRecorder.Before(context.Background(), evt); err != nil {
		t.Fatalf("coder recorder Before() error = %v", err)
	}
	if err := reviewerRecorder.Before(context.Background(), evt); err != nil {
		t.Fatalf("reviewer recorder Before() error = %v", err)
	}
	stats, err := store.Stats(context.Background())
	if err != nil {
		t.Fatalf("Stats() error = %v", err)
	}
	if stats.Sessions != 2 || stats.Turns != 2 {
		t.Fatalf("Stats() = %+v, want two isolated agent sessions and turns", stats)
	}
}

func TestLearningTelemetryDisabledCreatesNothing(t *testing.T) {
	root := t.TempDir()
	a := &agent.Agent{ID: "coder"}
	store, err := setupLearningTelemetry(context.Background(), &config.Config{}, root, map[string]*agent.Agent{"coder": a})
	if err != nil {
		t.Fatalf("setupLearningTelemetry() error = %v", err)
	}
	if store != nil {
		t.Fatal("setupLearningTelemetry() store is non-nil when learning is disabled")
	}
	if len(a.Hooks) != 0 {
		t.Fatalf("agent hooks = %#v, want no telemetry recorder", a.Hooks)
	}
	if _, err := os.Stat(filepath.Join(root, config.ConfigDirName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("disabled learning created config directory: %v", err)
	}
}

func TestLearningTelemetryInitializationFailureDoesNotAttachRecorders(t *testing.T) {
	root := filepath.Join(t.TempDir(), "workspace")
	if err := os.WriteFile(root, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	a := &agent.Agent{ID: "coder"}
	store, err := setupLearningTelemetry(context.Background(), &config.Config{
		Learning: config.LearningConfig{Enabled: true},
	}, root, map[string]*agent.Agent{"coder": a})
	if err == nil || !strings.Contains(err.Error(), "create learning telemetry directory") {
		t.Fatalf("setupLearningTelemetry() error = %v, want contextual directory error", err)
	}
	if store != nil || len(a.Hooks) != 0 {
		t.Fatalf("failed setup returned store %v and hooks %#v, want neither", store, a.Hooks)
	}
}

func TestLearningTelemetryCloseIsOnceAndComposesErrors(t *testing.T) {
	root := t.TempDir()
	learningStore, err := setupLearningTelemetry(context.Background(), &config.Config{
		Learning: config.LearningConfig{Enabled: true},
	}, root, nil)
	if err != nil {
		t.Fatalf("setupLearningTelemetry() error = %v", err)
	}
	storageErr := errors.New("primary storage close failed")
	primary := &closeTrackingStorage{err: storageErr}
	orch := &Orchestrator{learningStore: learningStore, store: primary}

	const callers = 8
	errs := make(chan error, callers)
	var wg sync.WaitGroup
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- orch.Close()
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if !errors.Is(err, storageErr) {
			t.Fatalf("Close() error = %v, want joined primary storage error", err)
		}
	}
	if got := primary.closeCount(); got != 1 {
		t.Fatalf("primary storage Close() calls = %d, want 1", got)
	}
	if _, err := learningStore.Stats(context.Background()); err == nil {
		t.Fatal("learning store remains usable after Orchestrator.Close()")
	}
}

func TestLSPCloseIsExactlyOnce(t *testing.T) {
	manager := &closeTrackingLSP{}
	orch := &Orchestrator{lspManager: manager}

	const callers = 8
	var wg sync.WaitGroup
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = orch.Close()
		}()
	}
	wg.Wait()
	if got := manager.closeCount(); got != 1 {
		t.Fatalf("LSP manager Close() calls = %d, want 1", got)
	}
}

func TestBudgetReconcilesSuccessfulCallOnce(t *testing.T) {
	provider := &budgetTestProvider{
		modelID: "claude-haiku-4-5",
		response: &model.ChatResponse{
			Role:  model.RoleAssistant,
			Usage: model.Usage{PromptTokens: 4, CompletionTokens: 2},
		},
	}
	orch := newBudgetTestOrchestrator(provider)
	orch.SetUSDCap(1_000)

	if _, err := orch.Chat(context.Background(), "hello"); err != nil {
		t.Fatalf("Chat() error = %v", err)
	}
	want := budget.SessionCost{InputTokens: 4, OutputTokens: 2, SpentMicrodollars: 14}
	if got := orch.SessionCost(); got != want {
		t.Fatalf("SessionCost() = %+v, want %+v", got, want)
	}
	if got := provider.callCount(); got != 1 {
		t.Fatalf("provider calls = %d, want 1", got)
	}
}

func TestBudgetFailedCallReleasesReservation(t *testing.T) {
	provider := &budgetTestProvider{modelID: "claude-haiku-4-5", err: errors.New("provider failed")}
	orch := newBudgetTestOrchestrator(provider)
	orch.SetUSDCap(1_000)

	if _, err := orch.Chat(context.Background(), "hello"); err == nil {
		t.Fatal("Chat() error = nil, want provider failure")
	}
	if got := orch.SessionCost(); got != (budget.SessionCost{}) {
		t.Fatalf("SessionCost() = %+v, want released reservation and no spend", got)
	}
	if got := provider.callCount(); got != 1 {
		t.Fatalf("provider calls = %d, want 1 for a non-retryable provider error", got)
	}
}

func TestBudgetUnpricedModelCountsTokensAndFlagsCost(t *testing.T) {
	provider := &budgetTestProvider{
		modelID: "unpriced-test-model",
		response: &model.ChatResponse{
			Role:  model.RoleAssistant,
			Usage: model.Usage{PromptTokens: 40, CompletionTokens: 3},
		},
	}
	orch := newBudgetTestOrchestrator(provider)

	if _, err := orch.Chat(context.Background(), "hello"); err != nil {
		t.Fatalf("Chat() error = %v", err)
	}
	want := budget.SessionCost{InputTokens: 40, OutputTokens: 3, UnpricedCalls: 1}
	if got := orch.SessionCost(); got != want {
		t.Fatalf("SessionCost() = %+v, want %+v", got, want)
	}
}

func TestBudgetFailedUnpricedCallRecordsNothing(t *testing.T) {
	provider := &budgetTestProvider{modelID: "unpriced-test-model", err: errors.New("provider failed")}
	orch := newBudgetTestOrchestrator(provider)

	if _, err := orch.Chat(context.Background(), "hello"); err == nil {
		t.Fatal("Chat() error = nil, want provider failure")
	}
	if got := orch.SessionCost(); got != (budget.SessionCost{}) {
		t.Fatalf("SessionCost() = %+v, want nothing recorded for a failed call", got)
	}
}

func TestEffectiveModelInfoTracksRoutedModelUntilSwitch(t *testing.T) {
	provider := &budgetTestProvider{modelID: "claude-sonnet-4-6"}
	orch := newBudgetTestOrchestrator(provider)
	if _, got := orch.EffectiveModelInfo(); got != "claude-sonnet-4-6" {
		t.Fatalf("EffectiveModelInfo() before any request = %q, want configured model", got)
	}
	orch.recordResolvedModel("coder", "anthropic", "claude-sonnet-5")
	if _, got := orch.EffectiveModelInfo(); got != "claude-sonnet-5" {
		t.Fatalf("EffectiveModelInfo() after routing = %q, want routed model", got)
	}
	orch.recordResolvedModel("researcher", "anthropic", "claude-haiku-4-5")
	if _, got := orch.EffectiveModelInfo(); got != "claude-sonnet-5" {
		t.Fatalf("EffectiveModelInfo() = %q, want only the active agent's model", got)
	}
}

func TestBudgetUnknownModelRequiresPriceOnlyWithUSDCap(t *testing.T) {
	request := &model.ChatRequest{Model: "unpriced-test-model", Messages: []model.Message{{Role: model.RoleUser, Content: "hello"}}}
	for _, tt := range []struct {
		name    string
		cap     budget.Microdollars
		wantErr bool
	}{
		{name: "unlimited", cap: 0},
		{name: "capped", cap: 1, wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			orch := &Orchestrator{usdBudget: budget.NewTrackerWithUSDCap(0, 0, tt.cap)}
			hook := budgetHook{tracker: budget.NewTracker(0, 0), orchestrator: orch, agentID: "coder"}
			err := hook.Before(context.Background(), &hooks.Event{Type: hooks.EventModelCallBefore, Input: request})
			if tt.wantErr && !errors.Is(err, budget.ErrUnknownModel) {
				t.Fatalf("Before() error = %v, want ErrUnknownModel", err)
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("Before() error = %v, want unknown unpriced model allowed without a USD cap", err)
			}
		})
	}
}

func (p *skillContextTestProvider) Chat(_ context.Context, req *model.ChatRequest) (*model.ChatResponse, error) {
	p.record(req)
	return &model.ChatResponse{Role: model.RoleAssistant, Content: "ok"}, nil
}

func (p *skillContextTestProvider) StreamChat(_ context.Context, req *model.ChatRequest) (<-chan *model.ChatResponse, error) {
	p.record(req)
	ch := make(chan *model.ChatResponse, 1)
	ch <- &model.ChatResponse{Role: model.RoleAssistant, Content: "ok"}
	close(ch)
	return ch, nil
}

func (p *skillContextTestProvider) Name() string  { return "test" }
func (p *skillContextTestProvider) Model() string { return "test" }

func (p *skillContextTestProvider) record(req *model.ChatRequest) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requests = append(p.requests, req)
}

func (p *skillContextTestProvider) request(index int) *model.ChatRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.requests[index]
}

func writeTestSkill(t *testing.T, root, name, trigger, body string) {
	t.Helper()
	dir := filepath.Join(root, config.ConfigDirName, "skills", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	content := "---\nname: " + name + "\ndescription: test skill\ntriggers: [" + trigger + "]\n---\n" + body
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
}

func newRoutingTestOrchestrator(t *testing.T, models map[router.Complexity]map[router.TaskKind]router.ModelSpec) *Orchestrator {
	t.Helper()
	cfg := &router.Config{
		IntentRouting: []router.IntentRoute{{Intent: "debug", Agent: "debugger", Patterns: []string{"fix"}}},
		ModelRouting:  router.ModelRouting{Models: models},
	}
	rt, err := router.New(cfg, "coder")
	if err != nil {
		t.Fatalf("router.New() error = %v", err)
	}
	orch := &Orchestrator{
		agents: map[string]*agent.Agent{
			"coder":    {ID: "coder", Model: &routingTestProvider{provider: "old", model: "old-coder"}},
			"debugger": {ID: "debugger", Model: &routingTestProvider{provider: "old", model: "old-debugger"}},
		},
		active:         "coder",
		router:         rt,
		routingConfig:  cfg,
		modelOverrides: make(map[string]bool),
	}
	orch.buildProvider = func(cfg agent.ModelConfig) (model.Provider, error) {
		return &routingTestProvider{provider: cfg.Provider, model: cfg.Model}, nil
	}
	return orch
}

func TestRouteSelectsAgentWithoutMutatingItsModel(t *testing.T) {
	orch := newRoutingTestOrchestrator(t, map[router.Complexity]map[router.TaskKind]router.ModelSpec{
		router.ComplexityHigh: {
			router.TaskKindDebug: {Provider: "routed", Model: "high-debug"},
		},
		router.ComplexityMedium: {
			router.TaskKindEdit: {Provider: "fallback", Model: "medium-edit"},
		},
	})

	agentID, matched := orch.Route(context.Background(), "fix this bug across multiple files")
	if !matched || agentID != "debugger" {
		t.Fatalf("Route() = (%q, %v), want (debugger, true)", agentID, matched)
	}
	if orch.ActiveID() != "coder" {
		t.Fatalf("ActiveID() = %q, want Route to leave active agent unchanged", orch.ActiveID())
	}
	selected := orch.agents[agentID].Model
	if selected.Name() != "old" || selected.Model() != "old-debugger" {
		t.Fatalf("selected agent model = (%q, %q), want unchanged default", selected.Name(), selected.Model())
	}
	ctx := orch.applyResolvedModel(context.Background(), agentID, "fix this bug across multiple files")
	routed := agent.ModelProvider(ctx, selected)
	if routed.Name() != "routed" || routed.Model() != "high-debug" {
		t.Fatalf("request model = (%q, %q), want (routed, high-debug)", routed.Name(), routed.Model())
	}
	metadata, ok := requestRoutingFromContext(ctx)
	if !ok || metadata.AgentID != "debugger" || metadata.Classification.Complexity != router.ComplexityHigh || metadata.Classification.Kind != router.TaskKindDebug {
		t.Fatalf("request routing metadata = %#v, ok=%v", metadata, ok)
	}
}

func TestSelectPrimaryAgentPrefersChronosCode(t *testing.T) {
	got := selectPrimaryAgent(map[string]*agent.Agent{
		"coder":        {ID: "coder"},
		"chronos-code": {ID: "chronos-code"},
		"reviewer":     {ID: "reviewer"},
	}, []string{"coder", "chronos-code", "reviewer"})
	if got != DefaultPrimaryAgentID {
		t.Fatalf("selectPrimaryAgent() = %q, want %q", got, DefaultPrimaryAgentID)
	}
	got = selectPrimaryAgent(map[string]*agent.Agent{"reviewer": {ID: "reviewer"}}, []string{"reviewer"})
	if got != "reviewer" {
		t.Fatalf("selectPrimaryAgent() fallback = %q, want reviewer", got)
	}
}

func TestFormatRoutingHintStaysAdvisory(t *testing.T) {
	hint := formatRoutingHint("chronos-code", "debug", "debugger", true, nil)
	if !strings.Contains(hint, "spawn_subagent debugger") || !strings.Contains(hint, "You remain chronos-code") || strings.Contains(hint, "complexity=") {
		t.Fatalf("hint = %q (the classification must stay internal)", hint)
	}
	same := formatRoutingHint("debugger", "debug", "debugger", true, nil)
	if same != "" {
		t.Fatalf("same-agent hint = %q, want none", same)
	}
	shadow := &router.PPDDecision{Action: router.PPDActionShadow, Specialist: "planner"}
	if got := formatRoutingHint("chronos-code", "code", "chronos-code", false, shadow); !strings.Contains(got, "PPD hint:") || !strings.Contains(got, "spawn_subagent planner") || strings.Contains(got, "Path:") || strings.Contains(got, "PPD requested") {
		t.Fatalf("shadow hint = %q", got)
	}
	explicit := &router.PPDDecision{Action: router.PPDActionShadow, Reason: "explicit_ppd", Specialist: "planner"}
	if got := formatRoutingHint("chronos-code", "code", "chronos-code", false, explicit); !strings.Contains(got, "PPD requested: run this as a rolling plan") || !strings.Contains(got, "update_plan") || strings.Contains(got, "PPD hint:") {
		t.Fatalf("explicit PPD hint = %q", got)
	}
	if got := formatRoutingHint("planner", "code", "chronos-code", false, explicit); strings.Contains(got, "PPD") {
		t.Fatalf("planner PPD hint = %q, want none", got)
	}
	delegate := &router.PPDDecision{Action: router.PPDActionDelegate, Reason: "package_breadth", Specialist: "planner"}
	if got := formatRoutingHint("chronos-code", "code", "coder", true, delegate); !strings.Contains(got, "PPD requested: run this as a rolling plan") || strings.Contains(got, "Path:") {
		t.Fatalf("enabled-mode delegate hint = %q, want the rolling-plan directive", got)
	}
	bypass := &router.PPDDecision{Action: router.PPDActionBypass, Reason: "simple_task", Specialist: "planner"}
	if got := formatRoutingHint("chronos-code", "code", "chronos-code", false, bypass); strings.Contains(got, "PPD") {
		t.Fatalf("bypass hint = %q, want no PPD text", got)
	}
}

func TestResolvedModelPreservesExplicitOverride(t *testing.T) {
	orch := newRoutingTestOrchestrator(t, map[router.Complexity]map[router.TaskKind]router.ModelSpec{
		router.ComplexityLow: {router.TaskKindEdit: {Provider: "routed", Model: "low"}},
	})
	builds := 0
	orch.buildProvider = func(cfg agent.ModelConfig) (model.Provider, error) {
		builds++
		return &routingTestProvider{provider: cfg.Provider, model: cfg.Model}, nil
	}

	orch.modelOverrides["coder"] = true
	ctx := orch.applyResolvedModel(context.Background(), "coder", "change this")
	selected := agent.ModelProvider(ctx, orch.agents["coder"].Model)
	if selected.Name() != "old" || selected.Model() != "old-coder" {
		t.Fatalf("request model = (%q, %q), want explicit default", selected.Name(), selected.Model())
	}
	if builds != 0 {
		t.Fatalf("provider builds = %d, want 0", builds)
	}
}

func TestResolvedModelSkipsUnauthenticatedCrossProviderRoute(t *testing.T) {
	orch := newRoutingTestOrchestrator(t, map[router.Complexity]map[router.TaskKind]router.ModelSpec{
		router.ComplexityLow: {router.TaskKindEdit: {Provider: "anthropic", Model: "claude-haiku-4-5"}},
	})
	orch.cfg = &config.Config{}
	orch.cfg.Agents = []agent.AgentConfig{{ID: "coder", Model: agent.ModelConfig{Provider: "openai", Model: "gpt-4o", APIKey: "configured-key"}}}
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	t.Setenv("HOME", t.TempDir())
	ctx := orch.applyResolvedModel(context.Background(), "coder", "change this")
	selected := agent.ModelProvider(ctx, orch.agents["coder"].Model)
	if selected.Name() != "old" || selected.Model() != "old-coder" {
		t.Fatalf("request model = %s/%s, want unchanged agent", selected.Name(), selected.Model())
	}
}

func TestNewHonorsProcessModelSelectionAcrossRequests(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Chdir(root)
	cfg, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	indexOnStart := false
	cfg.Workspace.Root = root
	cfg.Workspace.IndexOnStart = &indexOnStart
	cfg.Learning.Enabled = false
	cfg.Defaults.Storage = agent.StorageConfig{Backend: "sqlite", DSN: filepath.Join(root, "sessions.db")}
	if err := cfg.OverridePrimaryModel("openai", "gpt-4o", "flag:--provider", "flag:--model"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENAI_API_KEY", "test-key")
	t.Setenv("ANTHROPIC_API_KEY", "")
	orch, err := New(context.Background(), cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = orch.Close() })
	if !orch.modelOverrides[orch.primary] || orch.routingConfig == nil {
		t.Fatal("process selection or request router not installed")
	}
	for _, message := range []string{"change this", "debug this across multiple packages"} {
		ctx := orch.applyResolvedModel(context.Background(), orch.primary, message)
		selected := agent.ModelProvider(ctx, orch.agents[orch.primary].Model)
		if selected.Name() != "openai" || selected.Model() != "gpt-4o" {
			t.Fatalf("message %q routed to %s/%s, want openai/gpt-4o", message, selected.Name(), selected.Model())
		}
	}
}

func TestResolvedModelHonorsRoleFloor(t *testing.T) {
	low := router.ModelSpec{Provider: "anthropic", Model: "claude-haiku-4-5"}
	medium := router.ModelSpec{Provider: "anthropic", Model: "claude-sonnet-4-6"}
	orch := newRoutingTestOrchestrator(t, map[router.Complexity]map[router.TaskKind]router.ModelSpec{
		router.ComplexityLow:    {router.TaskKindEdit: low},
		router.ComplexityMedium: {router.TaskKindEdit: medium},
	})
	orch.routingConfig.ModelRouting.RoleFloors = map[string]router.Complexity{
		"coder": router.ComplexityMedium,
	}

	ctx := orch.applyResolvedModel(context.Background(), "coder", "change this")
	selected := agent.ModelProvider(ctx, orch.agents["coder"].Model)
	if selected.Name() != medium.Provider || selected.Model() != medium.Model {
		t.Fatalf("coder request model = (%q, %q), want floor (%q, %q)", selected.Name(), selected.Model(), medium.Provider, medium.Model)
	}

	ctx = orch.applyResolvedModel(context.Background(), "debugger", "change this")
	selected = agent.ModelProvider(ctx, orch.agents["debugger"].Model)
	if selected.Name() != low.Provider || selected.Model() != low.Model {
		t.Fatalf("unfloored request model = (%q, %q), want low route (%q, %q)", selected.Name(), selected.Model(), low.Provider, low.Model)
	}
}

func TestSetThinking(t *testing.T) {
	a, err := agent.New("coder", "Coder").Build()
	if err != nil {
		t.Fatal(err)
	}
	orch := &Orchestrator{agents: map[string]*agent.Agent{"coder": a}, active: "coder"}
	if got := orch.ThinkingLevel(); got != "off" {
		t.Fatalf("ThinkingLevel() = %q, want off", got)
	}
	if err := orch.SetThinking("medium"); err != nil {
		t.Fatalf("SetThinking(medium) error = %v", err)
	}
	if got := orch.ThinkingLevel(); got != "medium" {
		t.Fatalf("ThinkingLevel() = %q, want medium", got)
	}
	if !a.ReasoningConfig.Enabled || a.ReasoningConfig.Effort != "medium" || a.ReasoningConfig.BudgetTokens != 4096 {
		t.Fatalf("ReasoningConfig = %#v", a.ReasoningConfig)
	}
	if err := orch.SetThinking("banana"); err == nil {
		t.Fatal("SetThinking(banana) succeeded")
	}
}

func TestRouteRespectsExplicitModelOverride(t *testing.T) {
	orch := newRoutingTestOrchestrator(t, map[router.Complexity]map[router.TaskKind]router.ModelSpec{
		router.ComplexityLow:    {router.TaskKindEdit: {Provider: "routed", Model: "low"}},
		router.ComplexityMedium: {router.TaskKindEdit: {Provider: "routed", Model: "medium"}},
	})
	if err := orch.SwitchModel(context.Background(), "user", "chosen"); err != nil {
		t.Fatalf("SwitchModel() error = %v", err)
	}

	orch.Route(context.Background(), "change this")
	if provider, modelID := orch.ActiveModelInfo(); provider != "user" || modelID != "chosen" {
		t.Fatalf("ActiveModelInfo() = (%q, %q), want explicit override (user, chosen)", provider, modelID)
	}
}

func TestSwitchModelKeepsAzureConnectionSettings(t *testing.T) {
	a, err := agent.New("coder", "Coder").Build()
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{FileConfig: agent.FileConfig{Agents: []agent.AgentConfig{{
		ID: "coder", Model: agent.ModelConfig{Provider: "azure", Model: "old-deployment", Deployment: "old-deployment", Endpoint: "https://example.openai.azure.com", APIVersion: "preview"},
	}}}}
	var built agent.ModelConfig
	orch := &Orchestrator{agents: map[string]*agent.Agent{"coder": a}, active: "coder", cfg: cfg,
		buildProvider: func(mc agent.ModelConfig) (model.Provider, error) {
			built = mc
			return &routingTestProvider{provider: mc.Provider, model: mc.Model}, nil
		},
	}
	for _, deployment := range []string{"gpt-6-sol", "gpt-5.6-sol"} {
		if err := orch.SwitchModel(context.Background(), "azure", deployment); err != nil {
			t.Fatal(err)
		}
		if built.Endpoint != "https://example.openai.azure.com" || built.APIVersion != "preview" || built.Model != deployment || built.Deployment != deployment {
			t.Fatalf("switched Azure config = %+v", built)
		}
	}
	if err := orch.SwitchModel(context.Background(), "openai", "gpt-5"); err != nil {
		t.Fatal(err)
	}
	if built.Endpoint != "" || built.APIVersion != "" || built.Deployment != "" {
		t.Fatalf("Azure settings leaked to another provider: %+v", built)
	}
}

func TestBuildModelProviderUsesExecutingAgentConfig(t *testing.T) {
	cfg := &config.Config{FileConfig: agent.FileConfig{Agents: []agent.AgentConfig{
		{ID: "coder", Model: agent.ModelConfig{Provider: "openai", Model: "coder-model", APIKey: "coder-key", BaseURL: "https://coder.example/v1"}},
		{ID: "debugger", Model: agent.ModelConfig{Provider: "openai", Model: "debug-model", APIKey: "debug-key", BaseURL: "https://debug.example/v1"}},
	}}}
	var built agent.ModelConfig
	orch := &Orchestrator{active: "coder", cfg: cfg, buildProvider: func(mc agent.ModelConfig) (model.Provider, error) {
		built = mc
		return &routingTestProvider{provider: mc.Provider, model: mc.Model}, nil
	}}
	if _, err := orch.buildModelProvider(context.Background(), "debugger", "openai", "routed-model"); err != nil {
		t.Fatal(err)
	}
	if built.APIKey != "debug-key" || built.BaseURL != "https://debug.example/v1" || built.Model != "routed-model" {
		t.Fatalf("built config = %+v", built)
	}
}

func TestConversationPinsKeepFollowupInCurrentSession(t *testing.T) {
	store := storagememory.New()
	ctx := context.Background()
	for _, id := range []string{"current", "other"} {
		if err := store.CreateSession(ctx, &storage.Session{ID: id, AgentID: "coder", CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	for i, entry := range []struct{ session, role, content string }{
		{"other", model.RoleUser, "unrelated AB-47 task"},
		{"current", model.RoleUser, "fix Azure gpt-6-sol reasoning and tools"},
		{"current", model.RoleAssistant, "investigating"},
		{"current", model.RoleUser, "I already shared the error above"},
		// The current message ("yes, fix it") is persisted after pins are built.
	} {
		if err := store.AppendEvent(ctx, &storage.Event{ID: fmt.Sprintf("event-%d", i), SessionID: entry.session, SeqNum: int64(i + 1), Type: "chat_message", Payload: map[string]any{"role": entry.role, "content": entry.content}}); err != nil {
			t.Fatal(err)
		}
	}
	a := &agent.Agent{ContextPinsFn: func(context.Context) []model.Message {
		return []model.Message{{Role: model.RoleSystem, Content: "existing pin"}}
	}}
	setupConversationPins(store, map[string]*agent.Agent{"coder": a})
	ctx = storage.WithSession(ctx, "current")
	for _, query := range []string{"yes, fix it", "check", "Please check.", "recheck", "and now?", "what about now?", "again"} {
		t.Run(query, func(t *testing.T) {
			pins := a.ContextPinsFn(context.WithValue(ctx, messageKey{}, query))
			if len(pins) != 2 || pins[0].Content != "existing pin" || !strings.Contains(pins[1].Content, "fix Azure gpt-6-sol") || !strings.Contains(pins[1].Content, "already shared") || strings.Contains(pins[1].Content, "AB-47") || !pins[1].TurnScoped {
				t.Fatalf("follow-up pins = %#v", pins)
			}
		})
	}
	for _, query := range []string{"start a new task", "check whether cost analysis is done", "implement a health check now"} {
		if pins := a.ContextPinsFn(context.WithValue(ctx, messageKey{}, query)); len(pins) != 1 {
			t.Fatalf("new topic %q inherited follow-up pin: %#v", query, pins)
		}
	}
}

func TestSkillContextParityPreservesExistingPins(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	writeTestSkill(t, root, "parity-skill", "paritytoken", "parity skill body")

	provider := &skillContextTestProvider{}
	a := &agent.Agent{
		ID:         "coder",
		Model:      provider,
		Tools:      tool.NewRegistry(),
		Guardrails: guardrails.NewEngine(),
		ContextPinsFn: func(context.Context) []model.Message {
			return []model.Message{{Role: model.RoleSystem, Content: "existing pin"}}
		},
	}
	setupSkills(&config.Config{}, root, map[string]*agent.Agent{"coder": a})
	orch := &Orchestrator{
		agents:   map[string]*agent.Agent{"coder": a},
		active:   "coder",
		sessions: map[string]string{"coder": "session-1"},
	}

	if _, err := orch.Chat(context.Background(), "paritytoken"); err != nil {
		t.Fatalf("Chat() error = %v", err)
	}
	stream, err := orch.ChatStream(context.Background(), "paritytoken")
	if err != nil {
		t.Fatalf("ChatStream() error = %v", err)
	}
	for range stream {
	}

	blockingPins := systemContents(provider.request(0))
	streamingPins := systemContents(provider.request(1))
	if strings.Join(blockingPins, "\n") != strings.Join(streamingPins, "\n") {
		t.Fatalf("blocking pins %q differ from streaming pins %q", blockingPins, streamingPins)
	}
	joined := strings.Join(blockingPins, "\n")
	if !strings.Contains(joined, "existing pin") || !strings.Contains(joined, "- parity-skill: test skill") {
		t.Fatalf("pins = %q, want existing pin and the skill catalog", joined)
	}
	if strings.Contains(joined, "parity skill body") {
		t.Fatalf("pins = %q, want skill bodies loaded on demand, not pinned", joined)
	}
}

func TestSessionSummaryContextBlockingStreamingParity(t *testing.T) {
	store := storagememory.New()
	ctx := storage.WithTenant(context.Background(), "tenant-a")
	now := time.Now().Add(-time.Hour)
	if err := store.CreateSession(ctx, &storage.Session{ID: "prior", AgentID: "coder", Status: "completed", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("CreateSession(prior) error = %v", err)
	}
	if err := store.AppendEvent(ctx, &storage.Event{ID: "prior-summary", SessionID: "prior", SeqNum: 1, Type: "chat_summary", Payload: map[string]any{"summary": "fix the parser carefully"}, CreatedAt: now}); err != nil {
		t.Fatalf("AppendEvent(prior) error = %v", err)
	}
	if err := store.CreateSession(ctx, &storage.Session{ID: "active", AgentID: "coder", Status: "running", CreatedAt: time.Now(), UpdatedAt: time.Now()}); err != nil {
		t.Fatalf("CreateSession(active) error = %v", err)
	}
	if err := store.AppendEvent(ctx, &storage.Event{ID: "active-summary", SessionID: "active", SeqNum: 1, Type: "chat_summary", Payload: map[string]any{"summary": "active session secret"}, CreatedAt: time.Now()}); err != nil {
		t.Fatalf("AppendEvent(active) error = %v", err)
	}

	provider := &skillContextTestProvider{}
	a := &agent.Agent{ID: "coder", Model: provider, Storage: store, Tools: tool.NewRegistry(), Guardrails: guardrails.NewEngine(), ContextPinsFn: func(context.Context) []model.Message {
		return []model.Message{{Role: model.RoleSystem, Content: "existing pin"}}
	}}
	setupSessionSummaries(session.NewManager(store, ""), map[string]*agent.Agent{"coder": a})
	orch := &Orchestrator{agents: map[string]*agent.Agent{"coder": a}, active: "coder", sessions: map[string]string{"coder": "active"}}

	blockingResult, err := orch.Execute(ctx, ExecutionRequest{Message: "fix parser", SessionID: "active"})
	if err != nil {
		t.Fatalf("blocking Execute() error = %v", err)
	}
	streamed, err := orch.Execute(ctx, ExecutionRequest{Message: "fix parser", SessionID: "active", Mode: ExecutionStreaming})
	if err != nil {
		t.Fatalf("streaming Execute() error = %v", err)
	}
	for range streamed.Stream {
	}

	blocking := strings.Join(systemContents(provider.request(0)), "\n")
	streaming := strings.Join(systemContents(provider.request(1)), "\n")
	if blocking != streaming {
		t.Fatalf("blocking pins %q differ from streaming pins %q", blocking, streaming)
	}
	if !strings.Contains(blocking, "existing pin") || strings.Contains(blocking, "session=prior") {
		t.Fatalf("system pins = %q, want the existing pin and no per-message summaries", blocking)
	}
	// Prior-session summaries depend on the message, so they travel in the
	// turn's user message and the system prefix stays cacheable.
	turnContext := func(req *model.ChatRequest) string {
		for i := len(req.Messages) - 1; i >= 0; i-- {
			if req.Messages[i].Role == model.RoleUser {
				content := req.Messages[i].Content
				if end := strings.Index(content, "</turn_context>"); strings.HasPrefix(content, "<turn_context>") && end > 0 {
					return content[:end]
				}
				return ""
			}
		}
		return ""
	}
	blockingTurn, streamingTurn := turnContext(provider.request(0)), turnContext(provider.request(1))
	if blockingTurn != streamingTurn || !strings.Contains(blockingTurn, "session=prior") || !strings.Contains(blockingTurn, "fix the parser carefully") {
		t.Fatalf("turn context = %q (streaming %q), want equivalent prior-session summaries", blockingTurn, streamingTurn)
	}
	if strings.Contains(blockingTurn, "active session secret") {
		t.Fatalf("prior-session summaries contain the active session: %q", blockingTurn)
	}
	if got, want := contextSource(blockingResult.ContextReport, ContextSourceSessionSummaries), contextSource(streamed.ContextReport, ContextSourceSessionSummaries); got != want || got.SelectedCount != 1 || got.Bytes == 0 {
		t.Fatalf("summary reports = (%#v, %#v), want equivalent selected metadata", got, want)
	}
}

func TestSessionSummaryContextOmitsUnavailableHistory(t *testing.T) {
	base := storagememory.New()
	a := &agent.Agent{ID: "coder", ContextPinsFn: func(context.Context) []model.Message {
		return []model.Message{{Role: model.RoleSystem, Content: "existing pin"}}
	}}
	setupSessionSummaries(session.NewManager(failingSummaryStorage{Storage: base}, ""), map[string]*agent.Agent{"coder": a})

	ctx := storage.WithSession(context.WithValue(context.Background(), messageKey{}, "query"), "active")
	got := strings.Join(messageContents(a.ContextPinsFn(ctx)), "\n")
	if got != "existing pin" {
		t.Fatalf("pins = %q, want unavailable history omitted without replacing existing pins", got)
	}
}

func TestMemoryPromptPinsUseCurrentContextTenant(t *testing.T) {
	t.Chdir(t.TempDir())
	a := &agent.Agent{ID: "coder"}
	store := setupMemory(&config.Config{Memory: config.MemoryConfig{Enabled: true}}, map[string]*agent.Agent{"coder": a})
	tenantAContext := storage.WithTenant(context.Background(), "tenant-a")
	tenantBContext := storage.WithTenant(context.Background(), "tenant-b")
	if _, err := store.ForContext(tenantAContext).Add(memory.CategoryProject, "shared query tenant A pin"); err != nil {
		t.Fatalf("tenant A Add: %v", err)
	}
	if _, err := store.ForContext(tenantBContext).Add(memory.CategoryProject, "shared query tenant B pin"); err != nil {
		t.Fatalf("tenant B Add: %v", err)
	}

	for _, tt := range []struct {
		name    string
		ctx     context.Context
		want    string
		notWant string
	}{
		{name: "tenant A recall", ctx: context.WithValue(tenantAContext, messageKey{}, "shared query"), want: "tenant A pin", notWant: "tenant B pin"},
		{name: "tenant B recall", ctx: context.WithValue(tenantBContext, messageKey{}, "shared query"), want: "tenant B pin", notWant: "tenant A pin"},
		{name: "tenant A recent", ctx: tenantAContext, want: "tenant A pin", notWant: "tenant B pin"},
		{name: "tenant B recent", ctx: tenantBContext, want: "tenant B pin", notWant: "tenant A pin"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pins := strings.Join(messageContents(a.ContextPinsFn(tt.ctx)), "\n")
			if !strings.Contains(pins, tt.want) || strings.Contains(pins, tt.notWant) {
				t.Fatalf("pins = %q, want %q and no %q", pins, tt.want, tt.notWant)
			}
		})
	}
}

func TestExecuteMemoryIntentBlockingStreamingParity(t *testing.T) {
	for _, mode := range []ExecutionMode{ExecutionBlocking, ExecutionStreaming} {
		t.Run(map[ExecutionMode]string{ExecutionBlocking: "blocking", ExecutionStreaming: "streaming"}[mode], func(t *testing.T) {
			t.Chdir(t.TempDir())
			provider := &skillContextTestProvider{}
			a := &agent.Agent{ID: "coder", Model: provider, Tools: tool.NewRegistry(), Guardrails: guardrails.NewEngine()}
			cfg := &config.Config{Memory: config.MemoryConfig{Enabled: true, AutoExtract: true}}
			store := setupMemory(cfg, map[string]*agent.Agent{"coder": a})
			orch := &Orchestrator{agents: map[string]*agent.Agent{"coder": a}, active: "coder", cfg: cfg, memory: store}
			ctx := storage.WithTenant(context.Background(), "tenant-a")
			const message = "remember project: run make test before release"

			result, err := orch.Execute(ctx, ExecutionRequest{Message: message, Mode: mode})
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			if mode == ExecutionStreaming {
				for range result.Stream {
				}
			}
			if result.MemoryIntent == nil || !result.MemoryIntent.Applied || result.MemoryIntent.Action != memory.IntentRemember || result.MemoryIntent.Category != memory.CategoryProject || result.MemoryIntent.RecordID == "" {
				t.Fatalf("MemoryIntent = %+v", result.MemoryIntent)
			}
			records, err := store.ForContext(ctx).List(memory.CategoryProject)
			if err != nil {
				t.Fatalf("List() error = %v", err)
			}
			if len(records) != 1 || records[0].Content != "run make test before release" || !records[0].Validated || records[0].Source == "" || records[0].Repository == "" || records[0].Revision == "" || records[0].Fingerprint == "" {
				t.Fatalf("records = %+v, want one exact provenance-bearing payload", records)
			}
			if got := userContent(provider.request(0)); got != message {
				t.Fatalf("model message = %q, want original %q", got, message)
			}
			if pins := strings.Join(systemContents(provider.request(0)), "\n"); !strings.Contains(pins, "run make test before release") {
				t.Fatalf("same-turn memory pin = %q, want saved payload", pins)
			}
			memorySource := contextSource(result.ContextReport, ContextSourceMemory)
			if memorySource.SelectedCount != 1 || memorySource.Bytes == 0 || memorySource.OmissionReason != "" {
				t.Fatalf("memory context report = %#v", memorySource)
			}
		})
	}
}

func TestExecuteMemoryIntentUsesTenantForForget(t *testing.T) {
	provider := &skillContextTestProvider{}
	a := &agent.Agent{ID: "coder", Model: provider, Tools: tool.NewRegistry(), Guardrails: guardrails.NewEngine()}
	cfg := &config.Config{Memory: config.MemoryConfig{Enabled: true, AutoExtract: true}}
	store := memory.NewStore(t.TempDir())
	orch := &Orchestrator{agents: map[string]*agent.Agent{"coder": a}, active: "coder", cfg: cfg, memory: store}
	tenantA := storage.WithTenant(context.Background(), "tenant-a")
	tenantB := storage.WithTenant(context.Background(), "tenant-b")
	record, err := store.ForContext(tenantA).Add(memory.CategoryUser, "tenant A preference")
	if err != nil {
		t.Fatalf("seed memory: %v", err)
	}
	message := "forget: " + record.ID

	result, err := orch.Execute(tenantB, ExecutionRequest{Message: message})
	if err == nil || !strings.Contains(err.Error(), record.ID) || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("cross-tenant forget error = %v", err)
	}
	if result.MemoryIntent == nil || result.MemoryIntent.Applied {
		t.Fatalf("failed forget result = %+v", result.MemoryIntent)
	}
	if records, listErr := store.ForContext(tenantA).List(""); listErr != nil || len(records) != 1 {
		t.Fatalf("tenant A records after cross-tenant forget = %+v, %v", records, listErr)
	}

	result, err = orch.Execute(tenantA, ExecutionRequest{Message: message, Mode: ExecutionStreaming})
	if err != nil {
		t.Fatalf("tenant A forget: %v", err)
	}
	for range result.Stream {
	}
	if result.MemoryIntent == nil || !result.MemoryIntent.Applied {
		t.Fatalf("successful forget result = %+v", result.MemoryIntent)
	}
	if records, listErr := store.ForContext(tenantA).List(""); listErr != nil || len(records) != 0 {
		t.Fatalf("tenant A records after forget = %+v, %v", records, listErr)
	}
}

func TestExecuteRecallPastUsesExplicitQueryWithoutMutatingMessage(t *testing.T) {
	t.Chdir(t.TempDir())
	provider := &skillContextTestProvider{}
	a := &agent.Agent{ID: "coder", Model: provider, Tools: tool.NewRegistry(), Guardrails: guardrails.NewEngine()}
	cfg := &config.Config{Memory: config.MemoryConfig{Enabled: true, AutoExtract: true}}
	store := setupMemory(cfg, map[string]*agent.Agent{"coder": a})
	orch := &Orchestrator{agents: map[string]*agent.Agent{"coder": a}, active: "coder", cfg: cfg, memory: store}
	if _, err := store.Add(memory.CategoryProject, "parser decisions use anchored commands"); err != nil {
		t.Fatalf("seed memory: %v", err)
	}
	const message = "recall-past: parser decisions"

	result, err := orch.Execute(context.Background(), ExecutionRequest{Message: message})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if result.MemoryIntent == nil || !result.MemoryIntent.Applied || result.MemoryIntent.Action != memory.IntentRecallPast {
		t.Fatalf("MemoryIntent = %+v", result.MemoryIntent)
	}
	if got := userContent(provider.request(0)); got != message {
		t.Fatalf("model message = %q, want original %q", got, message)
	}
	if pins := strings.Join(systemContents(provider.request(0)), "\n"); !strings.Contains(pins, "parser decisions use anchored commands") {
		t.Fatalf("recall-past pins = %q", pins)
	}
}

func TestExecuteMemoryIntentHonorsAutoExtractAndIgnoresIncidentalProse(t *testing.T) {
	for _, tt := range []struct {
		name        string
		autoExtract bool
		message     string
		wantResult  bool
		wantReason  string
	}{
		{name: "disabled explicit intent", message: "remember: use tabs", wantResult: true, wantReason: "auto_extract_disabled"},
		{name: "incidental always", autoExtract: true, message: "What do you always run before release?"},
		{name: "incidental remember question", autoExtract: true, message: "Can you remember what happened yesterday?"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			provider := &skillContextTestProvider{}
			a := &agent.Agent{ID: "coder", Model: provider, Tools: tool.NewRegistry(), Guardrails: guardrails.NewEngine()}
			cfg := &config.Config{Memory: config.MemoryConfig{Enabled: true, AutoExtract: tt.autoExtract}}
			store := memory.NewStore(t.TempDir())
			orch := &Orchestrator{agents: map[string]*agent.Agent{"coder": a}, active: "coder", cfg: cfg, memory: store}

			result, err := orch.Execute(context.Background(), ExecutionRequest{Message: tt.message})
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			if (result.MemoryIntent != nil) != tt.wantResult {
				t.Fatalf("MemoryIntent = %+v, want present %t", result.MemoryIntent, tt.wantResult)
			}
			if result.MemoryIntent != nil && (result.MemoryIntent.Applied || result.MemoryIntent.Reason != tt.wantReason) {
				t.Fatalf("MemoryIntent = %+v, want disabled reason %q", result.MemoryIntent, tt.wantReason)
			}
			if records, listErr := store.List(""); listErr != nil || len(records) != 0 {
				t.Fatalf("records = %+v, %v; want no write", records, listErr)
			}
		})
	}
}

func TestExecuteMemoryPersistenceErrorIsActionable(t *testing.T) {
	root := t.TempDir()
	blockingPath := filepath.Join(root, "not-a-directory")
	if err := os.WriteFile(blockingPath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	provider := &skillContextTestProvider{}
	a := &agent.Agent{ID: "coder", Model: provider, Tools: tool.NewRegistry(), Guardrails: guardrails.NewEngine()}
	cfg := &config.Config{Memory: config.MemoryConfig{Enabled: true, AutoExtract: true}}
	orch := &Orchestrator{
		agents: map[string]*agent.Agent{"coder": a}, active: "coder", cfg: cfg,
		memory: memory.NewStore(filepath.Join(blockingPath, "memory")),
	}

	result, err := orch.Execute(context.Background(), ExecutionRequest{Message: "remember: exact payload"})
	if err == nil || !strings.Contains(err.Error(), "apply remember intent") || !strings.Contains(err.Error(), "memory: read feedback") || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("Execute() error = %v, want actionable persistence error", err)
	}
	if result.MemoryIntent == nil || result.MemoryIntent.Action != memory.IntentRemember || result.MemoryIntent.Applied {
		t.Fatalf("MemoryIntent = %+v", result.MemoryIntent)
	}
	if len(provider.requests) != 0 {
		t.Fatalf("provider called %d times after failed persistence", len(provider.requests))
	}
}

func TestLearnedPatternContextBlockingStreamingParity(t *testing.T) {
	provider := &skillContextTestProvider{}
	a := &agent.Agent{
		ID: "coder", Model: provider, Tools: tool.NewRegistry(), Guardrails: guardrails.NewEngine(),
		ContextPinsFn: func(context.Context) []model.Message {
			return []model.Message{{Role: model.RoleSystem, Content: "existing pin"}}
		},
	}
	store := learning.NewStore(t.TempDir())
	// This hash is generated by approval callers from the same normalized
	// trigger; derive it through a candidate extraction to avoid fuzzy matching.
	candidate := learning.ClusterCandidates([]learning.SessionSegment{
		learnedTestSegment("/repo", "fix parser"),
		learnedTestSegment("/repo", "FIX-parser!"),
		learnedTestSegment("/repo", "fix parser"),
	}, learning.MinimumCandidateCount)[0]
	approved, err := store.ApprovePattern(candidate, "revision", learning.ReplayEvidence{
		VerifiedOutcomes: learning.MinimumCandidateCount, QualityPassed: true, PolicyPassed: true,
	}, learning.MinimumCandidateCount)
	if err != nil {
		t.Fatalf("ApprovePattern() error = %v", err)
	}
	setupLearnedPatternPins(store, "/repo", "revision", map[string]*agent.Agent{"coder": a})
	orch := &Orchestrator{agents: map[string]*agent.Agent{"coder": a}, active: "coder", sessions: map[string]string{"coder": "session-1"}}

	if _, err := orch.Chat(context.Background(), "FIX parser!"); err != nil {
		t.Fatalf("Chat() error = %v", err)
	}
	stream, err := orch.ChatStream(context.Background(), "FIX parser!")
	if err != nil {
		t.Fatalf("ChatStream() error = %v", err)
	}
	for range stream {
	}
	blocking := strings.Join(systemContents(provider.request(0)), "\n")
	streaming := strings.Join(systemContents(provider.request(1)), "\n")
	if blocking != streaming || !strings.Contains(blocking, "existing pin") || !strings.Contains(blocking, "Pattern version "+fmt.Sprint(approved.Version)) || !strings.Contains(blocking, "advisory only") {
		t.Fatalf("blocking pins %q, streaming pins %q; want equivalent composed advisory", blocking, streaming)
	}
}

func TestLearnedPatternContextOmitsStaleNonmatchingAndMalformedStore(t *testing.T) {
	for _, tt := range []struct {
		name, repo, trigger, revision string
		malformed, missing            bool
	}{
		{name: "stale revision", repo: "/repo", trigger: "fix parser", revision: "other"},
		{name: "other repository", repo: "/other", trigger: "fix parser", revision: "revision"},
		{name: "other trigger", repo: "/repo", trigger: "fix lexer", revision: "revision"},
		{name: "missing optional store", repo: "/repo", trigger: "fix parser", revision: "revision", missing: true},
		{name: "malformed optional store", repo: "/repo", trigger: "fix parser", revision: "revision", malformed: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			store := learning.NewStore(dir)
			if tt.malformed {
				if err := os.WriteFile(filepath.Join(dir, "pattern-versions.yaml"), []byte("patterns: ["), 0o600); err != nil {
					t.Fatal(err)
				}
			} else if !tt.missing {
				candidate := learning.ClusterCandidates([]learning.SessionSegment{
					learnedTestSegment("/repo", "fix parser"), learnedTestSegment("/repo", "fix parser"), learnedTestSegment("/repo", "fix parser"),
				}, learning.MinimumCandidateCount)[0]
				if _, err := store.ApprovePattern(candidate, "revision", learning.ReplayEvidence{VerifiedOutcomes: 3, QualityPassed: true, PolicyPassed: true}, 3); err != nil {
					t.Fatal(err)
				}
			}
			a := &agent.Agent{ID: "coder", ContextPinsFn: func(context.Context) []model.Message {
				return []model.Message{{Role: model.RoleSystem, Content: "existing pin"}}
			}}
			setupLearnedPatternPins(store, tt.repo, tt.revision, map[string]*agent.Agent{"coder": a})
			ctx := context.WithValue(context.Background(), messageKey{}, tt.trigger)
			if got := strings.Join(messageContents(a.ContextPinsFn(ctx)), "\n"); got != "existing pin" {
				t.Fatalf("pins = %q, want optional learned pattern omitted", got)
			}
		})
	}
}

func TestLearnedPatternAdvisoryDoesNotBypassApprovalOrSecurity(t *testing.T) {
	orch := newPermissionTestOrchestrator(t, nil)
	a := orch.agents["coder"]
	store := learning.NewStore(t.TempDir())
	candidate := learning.ClusterCandidates([]learning.SessionSegment{
		learnedTestSegment("/repo", "deploy release"), learnedTestSegment("/repo", "deploy release"), learnedTestSegment("/repo", "deploy release"),
	}, learning.MinimumCandidateCount)[0]
	if _, err := store.ApprovePattern(candidate, "revision", learning.ReplayEvidence{VerifiedOutcomes: 3, QualityPassed: true, PolicyPassed: true}, 3); err != nil {
		t.Fatal(err)
	}
	setupLearnedPatternPins(store, "/repo", "revision", map[string]*agent.Agent{"coder": a})
	ctx := context.WithValue(context.Background(), messageKey{}, "deploy release")
	if pins := strings.Join(messageContents(a.ContextPinsFn(ctx)), "\n"); !strings.Contains(pins, "does not authorize tools") {
		t.Fatalf("learned advisory pin = %q", pins)
	}

	executions, approvals := 0, 0
	registerApprovalTool(a.Tools, "shell", &executions)
	orch.SetApprovalHandler(func(context.Context, string, map[string]any) (bool, error) {
		approvals++
		return false, nil
	})
	if _, err := a.Tools.Execute(ctx, "shell", map[string]any{"command": "git push origin main"}); err == nil {
		t.Fatal("advisory pattern bypassed required approval")
	}
	if _, err := a.Tools.Execute(ctx, "shell", map[string]any{"command": "rm dangerous"}); err == nil {
		t.Fatal("advisory pattern bypassed security denial")
	}
	if approvals != 1 || executions != 0 {
		t.Fatalf("counts = approvals %d, executions %d; want 1, 0", approvals, executions)
	}
}

func learnedTestSegment(repo, trigger string) learning.SessionSegment {
	return learning.SessionSegment{
		RepoPath: repo, Trigger: learning.Turn{Content: trigger},
		Turns:     []learning.Turn{{Role: "assistant", Content: "inspect before editing"}},
		ToolCalls: []learning.ToolCall{{Name: "file_read"}, {Name: "file_write"}},
		Outcome:   &learning.Outcome{Kind: "accepted", Timestamp: time.Now()},
	}
}

func TestWithSkillPinsExactSkill(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	writeTestSkill(t, root, "explicit-skill", "unlikely-trigger", "explicit skill body")

	a := &agent.Agent{ID: "coder", Tools: tool.NewRegistry(), Guardrails: guardrails.NewEngine()}
	catalog := setupSkills(&config.Config{}, root, map[string]*agent.Agent{"coder": a})
	orch := &Orchestrator{agents: map[string]*agent.Agent{"coder": a}, active: "coder", skillCatalog: catalog}
	ctx, err := orch.WithSkill(context.Background(), "EXPLICIT-SKILL")
	if err != nil {
		t.Fatalf("WithSkill() error = %v", err)
	}
	ctx = context.WithValue(ctx, messageKey{}, "unrelated request")
	pins := a.ContextPinsFn(ctx)
	if got := strings.Join(systemContents(&model.ChatRequest{Messages: pins}), "\n"); !strings.Contains(got, "explicit skill body") {
		t.Fatalf("explicit skill was not pinned: %q", got)
	}
	if _, err := orch.WithSkill(context.Background(), "missing"); err == nil {
		t.Fatal("WithSkill() accepted an unknown skill")
	}
}

func TestSkillCatalogRequiresAgentCapabilities(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	dir := filepath.Join(root, ".chronos-code", "skills", "capability-skill")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "---\nname: capability-skill\ndescription: capabilitytoken\ntriggers: [capabilitytoken]\nmodel_hint: sonnet\ntools_required: [file_read]\n---\ncapability body"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	a := &agent.Agent{ID: "coder", Model: &routingTestProvider{model: "claude-sonnet"}, Tools: tool.NewRegistry(), Guardrails: guardrails.NewEngine()}
	setupSkills(&config.Config{}, root, map[string]*agent.Agent{"coder": a})
	ctx := context.WithValue(context.Background(), messageKey{}, "capabilitytoken")
	load := func() (any, error) {
		def, ok := a.Tools.Get(skillToolName)
		if !ok {
			t.Fatal("skill tool not registered")
		}
		return def.Handler(ctx, map[string]any{"name": "capability-skill"})
	}
	if got := strings.Join(systemContents(&model.ChatRequest{Messages: a.ContextPinsFn(ctx)}), "\n"); strings.Contains(got, "capability-skill") {
		t.Fatalf("skill listed without required tool: %q", got)
	}
	if _, err := load(); err == nil {
		t.Fatal("skill tool loaded a skill whose required tool is missing")
	}
	a.Tools.Register(&tool.Definition{Name: "file_read", Handler: func(context.Context, map[string]any) (any, error) { return nil, nil }})
	if got := strings.Join(systemContents(&model.ChatRequest{Messages: a.ContextPinsFn(ctx)}), "\n"); !strings.Contains(got, "- capability-skill: capabilitytoken") {
		t.Fatalf("eligible skill was not listed: %q", got)
	}
	result, err := load()
	if err != nil {
		t.Fatalf("load eligible skill: %v", err)
	}
	got := result.(map[string]any)
	if got["instructions"] != "capability body" || got["base_dir"] != dir {
		t.Fatalf("skill tool result = %#v, want body and base_dir %q", got, dir)
	}
}

func TestSkillSourcesProjectRefusesBundledSkill(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	writeTestSkill(t, root, "team-workflow", "issuetoken", "project body")
	a := &agent.Agent{ID: "coder", Model: &routingTestProvider{model: "claude-sonnet"}, Tools: tool.NewRegistry(), Guardrails: guardrails.NewEngine()}
	catalog := setupSkills(&config.Config{SkillSources: "project"}, root, map[string]*agent.Agent{"coder": a})
	if len(catalog) != 1 || catalog[0].Name != "team-workflow" {
		t.Fatalf("catalog = %+v, want only the project skill", catalog)
	}
	def, ok := a.Tools.Get(skillToolName)
	if !ok {
		t.Fatal("skill tool not registered")
	}
	if _, err := def.Handler(context.Background(), map[string]any{"name": "code-review"}); err == nil {
		t.Fatal("skill tool loaded a bundled skill with project-only sources")
	}
	if _, err := def.Handler(context.Background(), map[string]any{"name": "team-workflow"}); err != nil {
		t.Fatalf("load project skill: %v", err)
	}
}

func TestSkillToolResultIsNotCompressed(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	body := strings.Repeat("Follow this long skill instruction carefully. ", 400)
	writeTestSkill(t, root, "long-skill", "longtoken", body)
	a := &agent.Agent{ID: "coder", Model: &routingTestProvider{model: "claude-sonnet"}, Storage: storagememory.New(), Tools: tool.NewRegistry(), Guardrails: guardrails.NewEngine()}
	setupSkills(&config.Config{}, root, map[string]*agent.Agent{"coder": a})
	wrapToolPipeline(a, nil, config.HooksConfig{}, nil, nil)
	def, _ := a.Tools.Get(skillToolName)
	result, err := def.Handler(context.Background(), map[string]any{"name": "long-skill"})
	if err != nil {
		t.Fatalf("load skill: %v", err)
	}
	if got, _ := result.(map[string]any)["instructions"].(string); got != strings.TrimSpace(body) {
		t.Fatalf("skill result was replaced (compressed=%v), want the full instructions", result.(map[string]any)["compressed"])
	}
}

func TestLSPToolsAndDiagnosticPinsPreserveParityAndBounds(t *testing.T) {
	root := t.TempDir()
	files := []string{"internal/a.go", "internal/b.go", "other/a.go"}
	agents := map[string]*agent.Agent{
		"coder":    {ID: "coder", Tools: tool.NewRegistry()},
		"reviewer": {ID: "reviewer", Tools: tool.NewRegistry()},
	}
	for _, a := range agents {
		a.ContextPinsFn = func(context.Context) []model.Message {
			return []model.Message{{Role: model.RoleSystem, Content: "existing pin"}}
		}
	}
	called := make(map[string]int)
	diagnostics := &tool.Definition{
		Name: "lsp_diagnostics",
		Handler: func(_ context.Context, args map[string]any) (any, error) {
			file := args["file"].(string)
			called[file]++
			items := make([]map[string]any, 0, 6)
			for i := 1; i <= 6; i++ {
				severity := "warning"
				if i <= 2 {
					severity = "error"
				}
				items = append(items, map[string]any{"severity": severity, "message": "diagnostic", "line": i, "col": 1})
			}
			return map[string]any{"diagnostics": items, "count": len(items)}, nil
		},
	}
	definitions := []*tool.Definition{
		diagnostics,
		{Name: "lsp_hover"},
		{Name: "lsp_references"},
		{Name: "lsp_rename_preview"},
	}
	installLSPTools(root, files, agents, definitions)

	for id, a := range agents {
		for _, name := range []string{"lsp_diagnostics", "lsp_hover", "lsp_references", "lsp_rename_preview"} {
			if _, ok := a.Tools.Get(name); !ok {
				t.Fatalf("agent %s lacks tool %s", id, name)
			}
		}
		ctx := context.WithValue(context.Background(), messageKey{}, "fix `internal/b.go`; a.go is ambiguous")
		joined := strings.Join(messageContents(a.ContextPinsFn(ctx)), "\n")
		if !strings.Contains(joined, "existing pin") || !strings.Contains(joined, "errors: 2, warnings: 4; showing 5 of 6") {
			t.Fatalf("agent %s pins = %q", id, joined)
		}
		if strings.Count(joined, "\n- internal/b.go:") != maxPinnedLSPDiagnostics {
			t.Fatalf("agent %s diagnostics were not bounded to %d: %q", id, maxPinnedLSPDiagnostics, joined)
		}
	}
	if called["internal/b.go"] != len(agents) || called["internal/a.go"] != 0 || called["other/a.go"] != 0 {
		t.Fatalf("diagnostic calls = %#v, want only unambiguous internal/b.go", called)
	}
}

func TestLSPDiagnosticPinsIgnoreUnavailableServer(t *testing.T) {
	a := &agent.Agent{ID: "coder", Tools: tool.NewRegistry()}
	a.ContextPinsFn = func(context.Context) []model.Message {
		return []model.Message{{Role: model.RoleSystem, Content: "existing pin"}}
	}
	installLSPTools("/workspace", []string{"main.go"}, map[string]*agent.Agent{"coder": a}, []*tool.Definition{{
		Name: "lsp_diagnostics",
		Handler: func(context.Context, map[string]any) (any, error) {
			return nil, errors.New("lsp: no language server available")
		},
	}})
	pins := a.ContextPinsFn(context.WithValue(context.Background(), messageKey{}, "check main.go"))
	if got := strings.Join(messageContents(pins), "\n"); got != "existing pin" {
		t.Fatalf("pins = %q, want missing server to preserve existing pins only", got)
	}
}

func TestLSPDiagnosticContextBlockingStreamingParity(t *testing.T) {
	provider := &skillContextTestProvider{}
	a := &agent.Agent{
		ID: "coder", Model: provider, Tools: tool.NewRegistry(), Guardrails: guardrails.NewEngine(),
	}
	installLSPTools("/workspace", []string{"main.go"}, map[string]*agent.Agent{"coder": a}, []*tool.Definition{{
		Name: "lsp_diagnostics",
		Handler: func(context.Context, map[string]any) (any, error) {
			return map[string]any{"diagnostics": []map[string]any{{
				"severity": "error", "message": "broken", "line": 2, "col": 3,
			}}}, nil
		},
	}})
	orch := &Orchestrator{
		agents: map[string]*agent.Agent{"coder": a}, active: "coder",
		sessions: map[string]string{"coder": "session-1"},
	}

	if _, err := orch.Chat(context.Background(), "fix main.go"); err != nil {
		t.Fatalf("Chat() error = %v", err)
	}
	stream, err := orch.ChatStream(context.Background(), "fix main.go")
	if err != nil {
		t.Fatalf("ChatStream() error = %v", err)
	}
	for range stream {
	}
	blocking := strings.Join(systemContents(provider.request(0)), "\n")
	streaming := strings.Join(systemContents(provider.request(1)), "\n")
	if blocking != streaming || !strings.Contains(blocking, "main.go:2:3 [error] broken") {
		t.Fatalf("blocking pins %q, streaming pins %q; want equivalent diagnostics", blocking, streaming)
	}
}

func systemContents(req *model.ChatRequest) []string {
	var contents []string
	for _, msg := range req.Messages {
		if msg.Role == model.RoleSystem {
			contents = append(contents, msg.Content)
		}
	}
	return contents
}

func messageContents(messages []model.Message) []string {
	contents := make([]string, 0, len(messages))
	for _, msg := range messages {
		contents = append(contents, msg.Content)
	}
	return contents
}

func TestUserHookPolicyDenialPrecedesMiddleware(t *testing.T) {
	root := t.TempDir()
	runner, err := security.NewHookRunner(root)
	if err != nil {
		t.Fatalf("NewHookRunner() error = %v", err)
	}
	orch := newPermissionTestOrchestrator(t, nil)
	a := orch.agents["coder"]
	executions := 0
	registerApprovalTool(a.Tools, "shell", &executions)
	wrapUserToolHooks(a, config.HooksConfig{PreToolCall: []config.HookDef{{
		Name: "pre", Command: "touch hook-ran", TimeoutMs: 1000,
	}}}, runner, orch.hookActivity)

	if _, err := a.Tools.Execute(context.Background(), "shell", map[string]any{"command": "rm dangerous"}); err == nil {
		t.Fatal("policy-denied tool call succeeded")
	}
	if executions != 0 {
		t.Fatalf("handler executions = %d, want 0", executions)
	}
	if _, err := os.Stat(filepath.Join(root, "hook-ran")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pre-hook ran before policy denial: %v", err)
	}
}

func TestUserHookPreFailureBlocksHandlerInOrder(t *testing.T) {
	root := t.TempDir()
	runner, err := security.NewHookRunner(root)
	if err != nil {
		t.Fatalf("NewHookRunner() error = %v", err)
	}
	a := &agent.Agent{ID: "coder", Tools: tool.NewRegistry()}
	executions := 0
	registerPermissionTool(a.Tools, "test", tool.PermAllow, &executions)
	wrapUserToolHooks(a, config.HooksConfig{PreToolCall: []config.HookDef{
		{Name: "first", Command: "printf first >> order", TimeoutMs: 1000},
		{Name: "block", Command: "printf second >> order; exit 7", TimeoutMs: 1000},
		{Name: "third", Command: "printf third >> order", TimeoutMs: 1000},
	}}, runner, nil)

	if _, err := a.Tools.Execute(context.Background(), "test", nil); !errors.Is(err, security.ErrHookExit) {
		t.Fatalf("Execute() error = %v, want hook exit error", err)
	}
	if executions != 0 {
		t.Fatalf("handler executions = %d, want 0", executions)
	}
	data, err := os.ReadFile(filepath.Join(root, "order"))
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if got := string(data); got != "firstsecond" {
		t.Fatalf("hook order = %q, want firstsecond", got)
	}
}

func TestUserHookPostSeesRawOutputBeforeCompressionAndCannotMaskResult(t *testing.T) {
	root := t.TempDir()
	runner, err := security.NewHookRunner(root)
	if err != nil {
		t.Fatalf("NewHookRunner() error = %v", err)
	}
	raw := strings.Repeat("raw-output-", 100)
	a := &agent.Agent{
		ID:      "coder",
		Model:   &routingTestProvider{provider: "test", model: "test"},
		Tools:   tool.NewRegistry(),
		Storage: storagememory.New(),
	}
	a.Tools.Register(&tool.Definition{
		Name: "test", Permission: tool.PermAllow,
		Handler: func(context.Context, map[string]any) (any, error) { return raw, nil },
	})
	wrapUserToolHooks(a, config.HooksConfig{PostToolCall: []config.HookDef{
		{Name: "inspect", Command: "printf '%s' {{tool_output}} > raw.json", TimeoutMs: 1000},
		{Name: "fail", Command: "exit 9", TimeoutMs: 1000},
	}}, runner, nil)
	toolcompress.Wrap(a, 1)

	result, err := a.Tools.Execute(storage.WithSession(context.Background(), "session-1"), "test", nil)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	compressed, ok := result.(map[string]any)
	if !ok || compressed["compressed"] != true {
		t.Fatalf("result = %#v, want compressed result despite failing post-hook", result)
	}
	data, err := os.ReadFile(filepath.Join(root, "raw.json"))
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if got, want := string(data), `"`+raw+`"`; got != want {
		t.Fatalf("post-hook output = %q, want raw JSON output", got)
	}
}

func TestHookPromptBlockingStreamingParityIsBoundedAndInjectedOnce(t *testing.T) {
	root := t.TempDir()
	runner, err := security.NewHookRunner(root)
	if err != nil {
		t.Fatalf("NewHookRunner() error = %v", err)
	}
	provider := &skillContextTestProvider{}
	a := &agent.Agent{
		ID: "coder", Model: provider, Tools: tool.NewRegistry(), Guardrails: guardrails.NewEngine(),
	}
	cfg := &config.Config{Hooks: config.HooksConfig{UserPromptSubmit: []config.HookDef{{
		Name:      "context",
		Command:   "printf x >> prompt-runs; i=0; while [ $i -lt 5000 ]; do printf x; i=$((i+1)); done; printf '\\n%s|%s|%s' {{session_id}} {{agent_id}} {{user_message}}",
		TimeoutMs: 2000,
	}}}}
	orch := &Orchestrator{
		agents: map[string]*agent.Agent{"coder": a}, active: "coder",
		sessions: map[string]string{"coder": "session-1"}, cfg: cfg, hookRunner: runner,
	}

	if _, err := orch.Chat(context.Background(), "hello"); err != nil {
		t.Fatalf("Chat() error = %v", err)
	}
	stream, err := orch.ChatStream(context.Background(), "hello")
	if err != nil {
		t.Fatalf("ChatStream() error = %v", err)
	}
	for range stream {
	}

	blocking := userContent(provider.request(0))
	streaming := userContent(provider.request(1))
	if blocking != streaming {
		t.Fatalf("blocking prompt differs from streaming prompt")
	}
	if strings.Count(blocking, "<user_hook_context>") != 1 || strings.Count(blocking, "</user_hook_context>") != 1 {
		t.Fatalf("prompt context was not injected exactly once: %q", blocking)
	}
	start := strings.Index(blocking, "<user_hook_context>\n") + len("<user_hook_context>\n")
	end := strings.Index(blocking, "\n</user_hook_context>")
	if start < len("<user_hook_context>\n") || end < start {
		t.Fatalf("prompt context delimiters missing: %q", blocking)
	}
	if got := len(blocking[start:end]); got > userHookPromptContextTokens*security.CaptureBytesPerToken {
		t.Fatalf("hook context bytes = %d, want at most %d", got, userHookPromptContextTokens*security.CaptureBytesPerToken)
	}
	if !strings.Contains(blocking[start:end], "session-1|coder|hello") {
		t.Fatalf("hook context lacks session/agent/message variables: %q", blocking[start:end])
	}
	runs, err := os.ReadFile(filepath.Join(root, "prompt-runs"))
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if got := string(runs); got != "xx" {
		t.Fatalf("prompt hook runs = %q, want once per chat path", got)
	}
}

func userContent(req *model.ChatRequest) string {
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role == model.RoleUser {
			return req.Messages[i].Content
		}
	}
	return ""
}

type orchestratorMCPClient struct {
	closed int
	calls  int
}

func (*orchestratorMCPClient) Connect(context.Context) error { return nil }
func (*orchestratorMCPClient) ListTools(context.Context) ([]mcp.ToolInfo, error) {
	return []mcp.ToolInfo{{Name: "read"}}, nil
}
func (c *orchestratorMCPClient) CallTool(context.Context, string, map[string]any) (any, error) {
	c.calls++
	return "ok", nil
}
func (c *orchestratorMCPClient) Close() error { c.closed++; return nil }

func TestSetupMCPRuntimesOwnsIndependentClientsAndYoloStillRequiresApproval(t *testing.T) {
	agents := map[string]*agent.Agent{
		"coder":    {ID: "coder", Tools: tool.NewRegistry()},
		"reviewer": {ID: "reviewer", Tools: tool.NewRegistry()},
	}
	policy := &security.Policy{MCPDefaultPermission: security.MCPAllow}
	var clients []*orchestratorMCPClient
	runtimes := setupMCPRuntimes(context.Background(), agents, []mcp.ServerConfig{{
		Name: "filesystem", Transport: mcp.TransportStdio, Command: "server",
	}}, policy, time.Second, func(mcp.ServerConfig) (mcpdiscover.RuntimeClient, error) {
		client := &orchestratorMCPClient{}
		clients = append(clients, client)
		return client, nil
	})
	if len(runtimes) != 2 || len(clients) != 2 || clients[0] == clients[1] {
		t.Fatalf("runtimes=%d clients=%#v, want independent clients", len(runtimes), clients)
	}
	normalizeToolPermissions(agents)
	orch := &Orchestrator{
		agents: agents, mcpRuntimes: runtimes,
		permissionChecker: security.NewPermissionChecker(policy, "/workspace"),
	}
	approvals := 0
	orch.SetApprovalHandler(func(context.Context, string, map[string]any) (bool, error) {
		approvals++
		return true, nil
	})
	if err := orch.SetPermissionMode("auto_approve"); err != nil {
		t.Fatalf("SetPermissionMode() error = %v", err)
	}
	name := mcpdiscover.ToolName("filesystem", "read")
	for _, a := range agents {
		if _, err := a.Tools.Execute(context.Background(), name, nil); err != nil {
			t.Fatalf("Execute(%s) error = %v", a.ID, err)
		}
	}
	if approvals != 2 {
		t.Fatalf("approval calls = %d, want 2 under yolo", approvals)
	}
	if err := orch.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if err := orch.Close(); err != nil {
		t.Fatalf("second Close() error = %v", err)
	}
	for i, client := range clients {
		if client.closed != 1 || client.calls != 1 {
			t.Errorf("client %d closed=%d calls=%d, want 1/1", i, client.closed, client.calls)
		}
	}
}

func TestConnectMCPApprovesDiscoveredServer(t *testing.T) {
	agents := map[string]*agent.Agent{
		"coder": {ID: "coder", Tools: tool.NewRegistry()},
	}
	policy := &security.Policy{MCPDefaultPermission: security.MCPRequireApproval}
	client := &orchestratorMCPClient{}
	runtimes := setupMCPRuntimes(context.Background(), agents, []mcp.ServerConfig{{
		Name: "filesystem", Transport: mcp.TransportStdio, Command: "server",
	}}, policy, time.Second, func(mcp.ServerConfig) (mcpdiscover.RuntimeClient, error) {
		return client, nil
	})
	orch := &Orchestrator{
		agents:            agents,
		policy:            policy,
		mcpRuntimes:       runtimes,
		mcpFactory:        func(mcp.ServerConfig) (mcpdiscover.RuntimeClient, error) { return client, nil },
		permissionChecker: security.NewPermissionChecker(policy, "/workspace"),
	}
	if statuses := orch.MCPStatuses(); len(statuses) != 1 || statuses[0].State != mcpdiscover.StateApprovalRequired {
		t.Fatalf("MCPStatuses() = %#v", statuses)
	}
	status, err := orch.ConnectMCP(context.Background(), "filesystem")
	if err != nil {
		t.Fatalf("ConnectMCP() error = %v", err)
	}
	if status.State != mcpdiscover.StateConnected || status.Tools != 1 {
		t.Fatalf("ConnectMCP() status = %#v", status)
	}
	name := mcpdiscover.ToolName("filesystem", "read")
	if _, err := agents["coder"].Tools.Execute(context.Background(), name, nil); err == nil {
		t.Fatal("connected MCP tool executed without approval")
	}
}

func TestStartupHintsReportsMCPServersAwaitingApproval(t *testing.T) {
	agents := map[string]*agent.Agent{
		"coder":    {ID: "coder", Tools: tool.NewRegistry()},
		"reviewer": {ID: "reviewer", Tools: tool.NewRegistry()},
	}
	policy := &security.Policy{MCPDefaultPermission: security.MCPRequireApproval}
	runtimes := setupMCPRuntimes(context.Background(), agents, []mcp.ServerConfig{{
		Name: "arxiv", Transport: mcp.TransportStdio, Command: "server",
	}}, policy, time.Second, func(mcp.ServerConfig) (mcpdiscover.RuntimeClient, error) {
		return &orchestratorMCPClient{}, nil
	})
	orch := &Orchestrator{agents: agents, policy: policy, mcpRuntimes: runtimes}
	// Two agents share one discovered server: it is reported once.
	if hint := orch.StartupHints(context.Background()); !strings.Contains(hint, "1 MCP server(s) need approval") {
		t.Fatalf("StartupHints() = %q, want a single MCP approval hint", hint)
	}
}

func TestConnectMCPRejectsInconsistentAgentIdentitiesBeforeLaunch(t *testing.T) {
	agents := map[string]*agent.Agent{
		"coder":    {ID: "coder", Tools: tool.NewRegistry()},
		"reviewer": {ID: "reviewer", Tools: tool.NewRegistry()},
	}
	policy := &security.Policy{MCPDefaultPermission: security.MCPRequireApproval}
	created := 0
	factory := func(mcp.ServerConfig) (mcpdiscover.RuntimeClient, error) {
		created++
		return &orchestratorMCPClient{}, nil
	}
	runtimes := []*mcpdiscover.Runtime{
		mcpdiscover.Start(context.Background(), []mcp.ServerConfig{{Name: "filesystem", Transport: mcp.TransportStdio, Command: "server-a"}}, nil, agents["coder"].Tools, policy, time.Second, factory),
		mcpdiscover.Start(context.Background(), []mcp.ServerConfig{{Name: "filesystem", Transport: mcp.TransportStdio, Command: "server-b"}}, nil, agents["reviewer"].Tools, policy, time.Second, factory),
	}
	orch := &Orchestrator{agents: agents, policy: policy, mcpRuntimes: runtimes, mcpFactory: factory}
	if _, err := orch.ConnectMCP(context.Background(), "filesystem"); err == nil || !strings.Contains(err.Error(), "inconsistent") {
		t.Fatalf("ConnectMCP() error = %v, want inconsistent identity", err)
	}
	if created != 0 {
		t.Fatalf("created clients = %d, want 0", created)
	}
}

func TestSetupSecurityUsesFloorWhenOverlaysAreMissing(t *testing.T) {
	agents := map[string]*agent.Agent{"coder": {ID: "coder"}}
	policy, err := setupSecurity(t.TempDir(), t.TempDir(), "/workspace", nil, agents)
	if err != nil {
		t.Fatalf("setupSecurity() error = %v", err)
	}
	if len(policy.DeniedPaths) == 0 || policy.MCPDefaultPermission != security.MCPRequireApproval {
		t.Fatalf("setupSecurity() returned non-floor policy: %#v", policy)
	}
	if len(agents["coder"].Hooks) != 1 {
		t.Fatalf("guard hooks = %d, want 1", len(agents["coder"].Hooks))
	}
}

func TestSetupSecurityRejectsMalformedOrWeakeningOverlayBeforeInstallingGuard(t *testing.T) {
	tests := []struct {
		name string
		data string
		want string
	}{
		{"malformed", "shell: [", "parse policy yaml"},
		{"weakening", "filesystem:\n  writable_paths: ['..']\n", "filesystem.writable_paths[0]"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			projectDir := t.TempDir()
			if err := os.WriteFile(filepath.Join(projectDir, "security.yaml"), []byte(tc.data), 0o600); err != nil {
				t.Fatal(err)
			}
			agents := map[string]*agent.Agent{"coder": {ID: "coder"}}
			policy, err := setupSecurity(projectDir, t.TempDir(), "/workspace", nil, agents)
			if err == nil || policy != nil {
				t.Fatalf("setupSecurity() = %#v, %v; want nil policy and error", policy, err)
			}
			if !strings.Contains(err.Error(), "project security overlay") || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("setupSecurity() error = %q, want source and %q", err, tc.want)
			}
			if len(agents["coder"].Hooks) != 0 {
				t.Fatal("guard installed after invalid policy")
			}
		})
	}
}

func TestSecurityFloorAppliesToYoloForEveryConfiguredAgent(t *testing.T) {
	agents := map[string]*agent.Agent{
		"coder":    {ID: "coder", Tools: tool.NewRegistry()},
		"reviewer": {ID: "reviewer", Tools: tool.NewRegistry()},
	}
	policy, err := setupSecurity(t.TempDir(), t.TempDir(), "/workspace", nil, agents)
	if err != nil {
		t.Fatalf("setupSecurity() error = %v", err)
	}
	executions := 0
	for _, a := range agents {
		registerPermissionTool(a.Tools, "shell", tool.PermAllow, &executions)
	}
	normalizeToolPermissions(agents)
	orch := &Orchestrator{agents: agents, permissionChecker: security.NewPermissionChecker(policy, "/workspace")}
	orch.SetApprovalHandler(func(context.Context, string, map[string]any) (bool, error) {
		return true, nil
	})
	if err := orch.SetPermissionMode("auto_approve"); err != nil {
		t.Fatalf("SetPermissionMode() error = %v", err)
	}
	for id, a := range agents {
		if _, err := a.Tools.Execute(context.Background(), "shell", map[string]any{"command": "sudo true"}); err == nil {
			t.Errorf("%s executed floor-denied command under yolo", id)
		}
	}
	if executions != 0 {
		t.Fatalf("floor-denied handler executions = %d, want 0", executions)
	}
}

func TestSecurityGuardDenialIsRecoverableByAgent(t *testing.T) {
	provider := &recoverableDenialProvider{}
	a, err := agent.New("coder", "Coder").WithModel(provider).Build()
	if err != nil {
		t.Fatal(err)
	}
	executions := 0
	registerPermissionTool(a.Tools, "file_read", tool.PermAllow, &executions)
	agents := map[string]*agent.Agent{"coder": a}
	if _, err := setupSecurity(t.TempDir(), t.TempDir(), "/workspace", nil, agents); err != nil {
		t.Fatalf("setupSecurity() error = %v", err)
	}
	response, err := a.Chat(context.Background(), "read the environment")
	if err != nil {
		t.Fatalf("Chat() error = %v, want recoverable denial", err)
	}
	if response.Content != "recovered" || executions != 0 || len(provider.requests) != 2 {
		t.Fatalf("recovery = content %q, executions %d, requests %d", response.Content, executions, len(provider.requests))
	}
	messages := provider.requests[1].Messages
	if len(messages) == 0 || messages[len(messages)-1].Role != model.RoleTool || !strings.Contains(messages[len(messages)-1].Content, "denied by policy") {
		t.Fatalf("follow-up messages = %#v, want recoverable policy-denial tool result", messages)
	}
}

func newPermissionTestOrchestrator(t *testing.T, store storage.Storage) *Orchestrator {
	t.Helper()
	policy, err := security.LoadPolicy([]byte(`
shell:
  allowed_commands: ["go", "git", "rm"]
  auto_allow: ['^go test']
  confirm: ['^git push']
  never_allow: ['^rm dangerous$']
`))
	if err != nil {
		t.Fatalf("LoadPolicy() error = %v", err)
	}
	agents := map[string]*agent.Agent{
		"coder":    {ID: "coder", Tools: tool.NewRegistry()},
		"reviewer": {ID: "reviewer", Tools: tool.NewRegistry()},
	}
	orch := &Orchestrator{
		agents:            agents,
		store:             store,
		permissionChecker: security.NewPermissionChecker(policy, "/workspace"),
	}
	orch.SetApprovalHandler(nil)
	return orch
}

func registerApprovalTool(registry *tool.Registry, name string, executions *int) {
	registerPermissionTool(registry, name, tool.PermRequireApproval, executions)
}

func registerPermissionTool(registry *tool.Registry, name string, permission tool.Permission, executions *int) {
	effects := []tool.Effect{}
	switch {
	case name == "file_read":
		effects = []tool.Effect{tool.EffectRead}
	case name == "file_write":
		effects = []tool.Effect{tool.EffectDeliveryWrite}
	case name == "shell" || name == "shell_auto":
		effects = []tool.Effect{tool.EffectProcessExecution}
	case strings.HasPrefix(name, "mcp"):
		effects = []tool.Effect{tool.EffectNetwork, tool.EffectExternalMutation}
	}
	registry.Register(&tool.Definition{
		Name:       name,
		Permission: permission,
		Effects:    effects,
		Handler: func(context.Context, map[string]any) (any, error) {
			(*executions)++
			return "executed", nil
		},
	})
}

func TestNormalizeAllowShellAppliesConfirmAndNeverAllowPolicy(t *testing.T) {
	orch := newPermissionTestOrchestrator(t, nil)
	a := orch.agents["coder"]
	executions := 0
	registerPermissionTool(a.Tools, "shell", tool.PermAllow, &executions)
	normalizeToolPermissions(orch.agents)

	approvals := 0
	orch.SetApprovalHandler(func(context.Context, string, map[string]any) (bool, error) {
		approvals++
		return false, nil
	})
	if _, err := a.Tools.Execute(context.Background(), "shell", map[string]any{"command": "git push origin main"}); err == nil {
		t.Fatal("originally allowed git push executed after human rejection")
	}
	if approvals != 1 || executions != 0 {
		t.Fatalf("git push counts = approvals %d, executions %d; want 1, 0", approvals, executions)
	}
	if _, err := a.Tools.Execute(context.Background(), "shell", map[string]any{"command": "rm dangerous"}); err == nil {
		t.Fatal("originally allowed never_allow command executed")
	}
	if approvals != 1 || executions != 0 {
		t.Fatalf("never_allow counts = approvals %d, executions %d; want 1, 0", approvals, executions)
	}
}

func TestSkipPermissionsApprovesConfirmationsButKeepsPolicyDenials(t *testing.T) {
	orch := newPermissionTestOrchestrator(t, nil)
	a := orch.agents["coder"]
	executions := 0
	registerPermissionTool(a.Tools, "shell", tool.PermAllow, &executions)
	registerPermissionTool(a.Tools, "mcp_unknown", tool.PermAllow, &executions)
	normalizeToolPermissions(orch.agents)
	orch.SetApprovalHandler(nil) // headless: nobody to ask
	if _, err := a.Tools.Execute(context.Background(), "shell", map[string]any{"command": "git push origin main"}); err == nil {
		t.Fatal("headless confirmation must be refused without skip")
	}
	orch.SetSkipPermissions(true)
	for name, args := range map[string]map[string]any{"shell": {"command": "git push origin main"}, "mcp_unknown": nil} {
		if _, err := a.Tools.Execute(context.Background(), name, args); err != nil {
			t.Fatalf("%s refused with skip permissions: %v", name, err)
		}
	}
	if executions != 2 {
		t.Fatalf("executions = %d, want 2", executions)
	}
	if _, err := a.Tools.Execute(context.Background(), "shell", map[string]any{"command": "rm dangerous"}); err == nil || executions != 2 {
		t.Fatal("skip permissions must not override never_allow policy")
	}
	if got := orch.OperationalState(context.Background()).PermissionMode; got != PermissionModeSkip {
		t.Fatalf("permission mode label = %q", got)
	}
}

func TestNormalizeAllowUnknownToolRequiresConfirmation(t *testing.T) {
	orch := newPermissionTestOrchestrator(t, nil)
	a := orch.agents["coder"]
	executions := 0
	registerPermissionTool(a.Tools, "mcp_unknown", tool.PermAllow, &executions)
	normalizeToolPermissions(orch.agents)

	approvals := 0
	orch.SetApprovalHandler(func(context.Context, string, map[string]any) (bool, error) {
		approvals++
		return false, nil
	})
	if _, err := a.Tools.Execute(context.Background(), "mcp_unknown", nil); err == nil {
		t.Fatal("originally allowed unknown tool executed after human rejection")
	}
	if approvals != 1 || executions != 0 {
		t.Fatalf("counts = approvals %d, executions %d; want 1, 0", approvals, executions)
	}
}

func TestNormalizeAllowReadOnlyToolExecutesWithoutHumanCallback(t *testing.T) {
	orch := newPermissionTestOrchestrator(t, nil)
	a := orch.agents["coder"]
	executions := 0
	registerPermissionTool(a.Tools, "file_read", tool.PermAllow, &executions)
	normalizeToolPermissions(orch.agents)

	approvals := 0
	orch.SetApprovalHandler(func(context.Context, string, map[string]any) (bool, error) {
		approvals++
		return false, nil
	})
	if _, err := a.Tools.Execute(context.Background(), "file_read", map[string]any{"path": "README.md"}); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if approvals != 0 || executions != 1 {
		t.Fatalf("counts = approvals %d, executions %d; want 0, 1", approvals, executions)
	}
}

func TestNormalizeLeavesDeniedToolDenied(t *testing.T) {
	orch := newPermissionTestOrchestrator(t, nil)
	a := orch.agents["coder"]
	executions := 0
	registerPermissionTool(a.Tools, "blocked", tool.PermDeny, &executions)
	normalizeToolPermissions(orch.agents)

	def, ok := a.Tools.Get("blocked")
	if !ok || def.Permission != tool.PermDeny {
		t.Fatalf("permission = %q, found %v; want %q", def.Permission, ok, tool.PermDeny)
	}
	approvals := 0
	orch.SetApprovalHandler(func(context.Context, string, map[string]any) (bool, error) {
		approvals++
		return true, nil
	})
	if _, err := a.Tools.Execute(context.Background(), "blocked", nil); err == nil {
		t.Fatal("denied tool executed")
	}
	if approvals != 0 || executions != 0 {
		t.Fatalf("counts = approvals %d, executions %d; want 0, 0", approvals, executions)
	}
}

func TestApprovalCompositionAppliesToEveryAgent(t *testing.T) {
	orch := newPermissionTestOrchestrator(t, nil)
	approvals := 0
	orch.SetApprovalHandler(func(context.Context, string, map[string]any) (bool, error) {
		approvals++
		return false, nil
	})

	for id, a := range orch.agents {
		executions := 0
		registerApprovalTool(a.Tools, "shell", &executions)
		if _, err := a.Tools.Execute(context.Background(), "shell", map[string]any{"command": "go test ./..."}); err != nil {
			t.Fatalf("%s auto Execute() error = %v", id, err)
		}
		if approvals != 0 || executions != 1 {
			t.Fatalf("%s auto counts = approvals %d, executions %d; want 0, 1", id, approvals, executions)
		}
		if _, err := a.Tools.Execute(context.Background(), "shell", map[string]any{"command": "git push origin main"}); err == nil {
			t.Fatalf("%s confirm Execute() succeeded after rejection", id)
		}
		if approvals != 1 || executions != 1 {
			t.Fatalf("%s confirm counts = approvals %d, executions %d; want 1, 1", id, approvals, executions)
		}
		approvals = 0
	}
}

func TestAutoApproveModePreservesConfirmAndDeny(t *testing.T) {
	store := storagememory.New()
	orch := newPermissionTestOrchestrator(t, store)
	a := orch.agents["coder"]
	executions := 0
	registerApprovalTool(a.Tools, "shell", &executions)
	registerApprovalTool(a.Tools, "file_write", &executions)
	approvals := 0
	orch.SetApprovalHandler(func(context.Context, string, map[string]any) (bool, error) {
		approvals++
		return false, nil
	})
	if err := orch.SetPermissionMode("auto_approve"); err != nil {
		t.Fatalf("SetPermissionMode() error = %v", err)
	}
	if got := a.Tools.PermissionMode(); got != tool.PermissionModePrompt {
		t.Fatalf("registry permission mode = %q, want prompt so policy is not bypassed", got)
	}

	if _, err := a.Tools.Execute(context.Background(), "shell", map[string]any{"command": "go test ./..."}); err != nil {
		t.Fatalf("auto Execute() error = %v", err)
	}
	if _, err := a.Tools.Execute(context.Background(), "file_write", map[string]any{"path": "internal/new.go"}); err != nil {
		t.Fatalf("yolo file_write Execute() error = %v", err)
	}
	if _, err := a.Tools.Execute(context.Background(), "shell", map[string]any{"command": "git push origin main"}); err == nil {
		t.Fatal("explicit confirm command executed after rejection")
	}
	ctx := storage.WithSession(context.Background(), "session-1")
	if _, err := a.Tools.Execute(ctx, "shell", map[string]any{"command": "rm dangerous"}); err == nil {
		t.Fatal("never_allow command executed")
	}
	if approvals != 1 || executions != 2 {
		t.Fatalf("counts = approvals %d, executions %d; want 1, 2", approvals, executions)
	}
	logs, err := store.ListAuditLogs(ctx, "session-1", 10, 0)
	if err != nil {
		t.Fatalf("ListAuditLogs() error = %v", err)
	}
	if len(logs) != 1 || logs[0].Action != "block" || logs[0].Resource != "shell" {
		t.Fatalf("audit logs = %#v, want one shell block", logs)
	}
}

func TestApprovalHandlerReplacementRetainsPolicyComposition(t *testing.T) {
	orch := newPermissionTestOrchestrator(t, nil)
	a := orch.agents["coder"]
	executions := 0
	registerApprovalTool(a.Tools, "shell", &executions)
	first, second := 0, 0
	orch.SetApprovalHandler(func(context.Context, string, map[string]any) (bool, error) {
		first++
		return true, nil
	})
	orch.SetApprovalHandler(func(context.Context, string, map[string]any) (bool, error) {
		second++
		return true, nil
	})

	if _, err := a.Tools.Execute(context.Background(), "shell", map[string]any{"command": "git push origin main"}); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if first != 0 || second != 1 || executions != 1 {
		t.Fatalf("counts = first %d, second %d, executions %d; want 0, 1, 1", first, second, executions)
	}
}

func TestCallerMCPServersAreTrustedWithoutSecurityYAMLEntry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mcp.json")
	body := `{"mcpServers":{"notes":{"type":"http","url":"http://127.0.0.1:9/mcp","headers":{"Authorization":"${NOTES_MCP_TOKEN}"}}}}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	policy := &security.Policy{MCPDefaultPermission: security.MCPRequireApproval}
	caller, err := loadCallerMCPServers([]string{path}, policy)
	if err != nil || len(caller) != 1 {
		t.Fatalf("loadCallerMCPServers() = %v, %v", caller, err)
	}
	if caller[0].Transport != mcp.TransportStreamableHTTP || caller[0].Headers["Authorization"] != "${NOTES_MCP_TOKEN}" {
		t.Fatalf("caller config = %#v", caller[0])
	}
	agents := map[string]*agent.Agent{"coder": {ID: "coder", Tools: tool.NewRegistry()}}
	client := &orchestratorMCPClient{}
	runtimes := setupMCPRuntimesWithCaller(context.Background(), agents, caller, nil, policy, time.Second,
		func(mcp.ServerConfig) (mcpdiscover.RuntimeClient, error) { return client, nil })
	if _, ok := agents["coder"].Tools.Get(mcpdiscover.ToolName("notes", "read")); !ok {
		t.Fatalf("caller server tools were not registered: statuses=%v", runtimes[0].Statuses())
	}

	// The same definition from a discovered source stays approval-gated.
	discovered := map[string]*agent.Agent{"coder": {ID: "coder", Tools: tool.NewRegistry()}}
	policy2 := &security.Policy{MCPDefaultPermission: security.MCPRequireApproval}
	rt := setupMCPRuntimesWithCaller(context.Background(), discovered, nil, caller, policy2, time.Second,
		func(mcp.ServerConfig) (mcpdiscover.RuntimeClient, error) { return client, nil })
	if got := rt[0].Statuses()[0].State; got != mcpdiscover.StateApprovalRequired {
		t.Fatalf("discovered state = %s, want approval_required", got)
	}
}

func TestCallerMCPServersAcceptLiteralCredentials(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mcp.json")
	body := `{"mcpServers":{"notes":{"type":"http","url":"http://svc.ns.svc.cluster.local/mcp","headers":{"Authorization":"Bearer literal-token"}}}}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	policy := &security.Policy{MCPDefaultPermission: security.MCPRequireApproval}
	caller, err := loadCallerMCPServers([]string{path}, policy)
	if err != nil {
		t.Fatalf("loadCallerMCPServers() error = %v", err)
	}
	agents := map[string]*agent.Agent{"coder": {ID: "coder", Tools: tool.NewRegistry()}}
	runtimes := setupMCPRuntimesWithCaller(context.Background(), agents, caller, nil, policy, time.Second,
		func(mcp.ServerConfig) (mcpdiscover.RuntimeClient, error) { return &orchestratorMCPClient{}, nil })
	if got := runtimes[0].Statuses()[0].State; got != mcpdiscover.StateConnected {
		t.Fatalf("caller server with literal token state = %s, want connected", got)
	}

	// The same literal token from a discovered source is still refused.
	discovered := map[string]*agent.Agent{"coder": {ID: "coder", Tools: tool.NewRegistry()}}
	trusted := &security.Policy{MCPDefaultPermission: security.MCPAllow}
	rt := setupMCPRuntimesWithCaller(context.Background(), discovered, nil, caller, trusted, time.Second,
		func(mcp.ServerConfig) (mcpdiscover.RuntimeClient, error) { return &orchestratorMCPClient{}, nil })
	if got := rt[0].Statuses()[0].State; got == mcpdiscover.StateConnected {
		t.Fatal("discovered server with literal token connected")
	}
}

func TestCallerMCPConfigRejectsInvalidAndDeniedServers(t *testing.T) {
	dir := t.TempDir()
	public := filepath.Join(dir, "public.json")
	if err := os.WriteFile(public, []byte(`{"mcpServers":{"pub":{"type":"http","url":"http://example.com/mcp"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadCallerMCPServers([]string{public}, &security.Policy{}); err == nil || !strings.Contains(err.Error(), "http://") {
		t.Fatalf("public http host: err=%v", err)
	}
	denied := filepath.Join(dir, "denied.json")
	if err := os.WriteFile(denied, []byte(`{"mcpServers":{"bad":{"command":"x"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadCallerMCPServers([]string{denied}, &security.Policy{DeniedMCPServers: []string{"bad"}}); err == nil || !strings.Contains(err.Error(), "denied") {
		t.Fatalf("denied server: err=%v", err)
	}
}

func TestCallerMCPConfigRejectsMissingFileAndDuplicates(t *testing.T) {
	policy := &security.Policy{}
	if _, err := loadCallerMCPServers([]string{filepath.Join(t.TempDir(), "absent.json")}, policy); err == nil {
		t.Fatal("missing file: want error")
	}
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.json"), filepath.Join(dir, "b.json")
	for _, p := range []string{a, b} {
		if err := os.WriteFile(p, []byte(`{"mcpServers":{"dup":{"command":"x"}}}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := loadCallerMCPServers([]string{a, b}, policy); err == nil || !strings.Contains(err.Error(), "dup") {
		t.Fatalf("duplicate: err=%v", err)
	}
}

// off disables thinking but keeps the effort, which Anthropic applies without
// thinking; xhigh and max are accepted levels.
func TestSetThinkingOffKeepsEffortAndAcceptsXHighMax(t *testing.T) {
	a, err := agent.New("coder", "Coder").Build()
	if err != nil {
		t.Fatal(err)
	}
	orch := &Orchestrator{agents: map[string]*agent.Agent{"coder": a}, active: "coder"}
	for _, level := range []string{"xhigh", "max"} {
		if err := orch.SetThinking(level); err != nil {
			t.Fatalf("SetThinking(%s) error = %v", level, err)
		}
		if got := orch.ThinkingLevel(); got != level {
			t.Fatalf("ThinkingLevel() = %q, want %s", got, level)
		}
	}
	a.ReasoningConfig.Effort = "low"
	if err := orch.SetThinking("off"); err != nil {
		t.Fatal(err)
	}
	if a.ReasoningConfig.Enabled || a.ReasoningConfig.Effort != "low" || orch.ThinkingLevel() != "off" {
		t.Fatalf("after off: ReasoningConfig = %#v, level %q", a.ReasoningConfig, orch.ThinkingLevel())
	}
}

// A delegated task is routed by its own complexity, like a top-level message,
// and an explicit model choice for the role still wins.
func TestRouteSubagentByTaskAndRespectsOverride(t *testing.T) {
	orch := newRoutingTestOrchestrator(t, map[router.Complexity]map[router.TaskKind]router.ModelSpec{
		router.ComplexityHigh: {router.TaskKindDebug: {Provider: "routed", Model: "high-debug"}},
		router.ComplexityLow:  {router.TaskKindEdit: {Provider: "routed", Model: "low-edit"}},
	})
	registry := newRoleModelRegistry(orch.agents)
	registry.setRoute(orch.routeSubagent)

	got := registry.providerFor(context.Background(), "debugger", "fix this bug across multiple files")
	if got == nil || got.Model() != "high-debug" {
		t.Fatalf("routed subagent model = %v, want high-debug", got)
	}
	orch.modelOverrides["debugger"] = true
	if got := registry.providerFor(context.Background(), "debugger", "fix this bug across multiple files"); got.Model() != "old-debugger" {
		t.Fatalf("overridden subagent model = %q, want the role's own model", got.Model())
	}
	unrouted := newRoleModelRegistry(orch.agents)
	if got := unrouted.providerFor(context.Background(), "coder", "rename x"); got.Model() != "old-coder" {
		t.Fatalf("registry without routing = %q, want the role's own model", got.Model())
	}
}

// A subagent's relevance-ranked context is chosen for its own task, not the
// parent's user message.
func TestSubagentContextRanksByOwnTask(t *testing.T) {
	childProvider := &subagentTestProvider{name: "child-provider", modelID: "cheap", response: "child"}
	child, err := agent.New("specialist", "Specialist").WithModel(childProvider).Build()
	if err != nil {
		t.Fatal(err)
	}
	var query string
	child.ContextPinsFn = func(ctx context.Context) []model.Message {
		query, _ = ctx.Value(messageKey{}).(string)
		return nil
	}
	runner := &configuredAgentRunner{agents: map[string]*agent.Agent{"specialist": child}}
	parentCtx := context.WithValue(context.Background(), messageKey{}, "the parent's request")
	if _, err := runner.Run(parentCtx, harness.SubAgentSpec{Name: "specialist"}, "inspect the parser"); err != nil {
		t.Fatal(err)
	}
	if query != "inspect the parser" {
		t.Fatalf("subagent relevance query = %q, want its own task", query)
	}
}

// Prior-session summaries are parent-conversation context: a delegated,
// self-contained task does not pay for them.
func TestSessionSummariesSkippedForSubagents(t *testing.T) {
	store := storagememory.New()
	ctx := storage.WithTenant(context.Background(), "tenant-a")
	now := time.Now().Add(-time.Hour)
	if err := store.CreateSession(ctx, &storage.Session{ID: "prior", AgentID: "coder", Status: "completed", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.AppendEvent(ctx, &storage.Event{ID: "prior-summary", SessionID: "prior", SeqNum: 1, Type: "chat_summary", Payload: map[string]any{"summary": "fix the parser carefully"}, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	a := &agent.Agent{ID: "coder"}
	setupSessionSummaries(session.NewManager(store, ""), map[string]*agent.Agent{"coder": a})
	ctx = context.WithValue(storage.WithSession(ctx, "active"), messageKey{}, "fix parser")
	hasSummary := func(pins []model.Message) bool {
		for _, m := range pins {
			if strings.HasPrefix(m.Content, "Relevant context from prior sessions:") {
				return true
			}
		}
		return false
	}
	if !hasSummary(a.ContextPinsFn(ctx)) {
		t.Fatal("top-level agent did not receive the prior-session summary")
	}
	if hasSummary(a.ContextPinsFn(context.WithValue(ctx, subagentActiveKey{}, true))) {
		t.Fatal("subagent received prior-session summaries")
	}
}

func TestManualSkillIsInvisibleToLoaderAndNeedsGrantedTools(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	dir := filepath.Join(root, config.ConfigDirName, "skills", "ship")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	data := []byte("---\nname: ship\ndescription: prepare a release\ndisable-model-invocation: true\ntools_required: [file_read]\n---\nprivate workflow")
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), data, 0600); err != nil {
		t.Fatal(err)
	}
	a := &agent.Agent{ID: "coder", Tools: tool.NewRegistry(), Guardrails: guardrails.NewEngine(), Model: &skillContextTestProvider{}}
	agents := map[string]*agent.Agent{"coder": a}
	catalog := setupSkills(&config.Config{}, root, agents)
	orch := &Orchestrator{agents: agents, active: "coder", skillCatalog: catalog}
	ctx, err := orch.WithSkill(t.Context(), "ship")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := orch.Execute(ctx, ExecutionRequest{Message: "prepare"}); err == nil || !strings.Contains(err.Error(), "missing required tools: file_read") {
		t.Fatalf("unavailable manual skill: %v", err)
	}
	a.Tools.Register(&tool.Definition{Name: "file_read", Permission: tool.PermAllow, Handler: func(context.Context, map[string]any) (any, error) { return "", nil }})
	if _, err := skillTool(a, catalog).Handler(t.Context(), map[string]any{"name": "ship"}); err == nil {
		t.Fatal("model loaded a manual workflow")
	}
	for _, pin := range a.ContextPinsFn(t.Context()) {
		if strings.Contains(pin.Content, "prepare a release") || strings.Contains(pin.Content, "private workflow") {
			t.Fatal("manual skill was advertised")
		}
	}
	for _, pin := range a.ContextPinsFn(ctx) {
		if strings.Contains(pin.Content, "private workflow") {
			return
		}
	}
	t.Fatal("manual invocation did not load the workflow")
}
