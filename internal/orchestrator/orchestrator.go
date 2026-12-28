package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	guardrails "github.com/spawn08/chronos/engine/guardrails"
	"github.com/spawn08/chronos/engine/hooks"
	"github.com/spawn08/chronos/engine/mcp"
	"github.com/spawn08/chronos/engine/model"
	chronosstream "github.com/spawn08/chronos/engine/stream"
	"github.com/spawn08/chronos/engine/tool"
	"github.com/spawn08/chronos/engine/tool/builtins"
	chronostrace "github.com/spawn08/chronos/os/trace"
	"github.com/spawn08/chronos/sdk/agent"
	"github.com/spawn08/chronos/sdk/harness"
	"github.com/spawn08/chronos/storage"
	"github.com/spawn08/chronos/storage/adapters/sqlite"

	"github.com/spawn08/chronos-code/indexer"
	"github.com/spawn08/chronos-code/internal/activation"
	"github.com/spawn08/chronos-code/internal/apierror"
	"github.com/spawn08/chronos-code/internal/attention"
	"github.com/spawn08/chronos-code/internal/auth"
	"github.com/spawn08/chronos-code/internal/authorization"
	"github.com/spawn08/chronos-code/internal/budget"
	"github.com/spawn08/chronos-code/internal/config"
	"github.com/spawn08/chronos-code/internal/defaults"
	"github.com/spawn08/chronos-code/internal/execution"
	"github.com/spawn08/chronos-code/internal/graph"
	"github.com/spawn08/chronos-code/internal/guardrail"
	"github.com/spawn08/chronos-code/internal/incctx"
	"github.com/spawn08/chronos-code/internal/learning"
	"github.com/spawn08/chronos-code/internal/lsp"
	"github.com/spawn08/chronos-code/internal/mcpdiscover"
	"github.com/spawn08/chronos-code/internal/memory"
	"github.com/spawn08/chronos-code/internal/modelinfo"
	"github.com/spawn08/chronos-code/internal/projectdocs"
	"github.com/spawn08/chronos-code/internal/retention"
	"github.com/spawn08/chronos-code/internal/router"
	"github.com/spawn08/chronos-code/internal/security"
	"github.com/spawn08/chronos-code/internal/session"
	"github.com/spawn08/chronos-code/internal/skills"
	"github.com/spawn08/chronos-code/internal/teambuilder"
	"github.com/spawn08/chronos-code/internal/toolcompress"
	"github.com/spawn08/chronos-code/internal/verification"
	"github.com/spawn08/chronos-code/internal/workspace"

	"github.com/spawn08/chronos/sdk/team"
)

type Orchestrator struct {
	agents map[string]*agent.Agent
	// historyProjectOnly keeps earlier-session reads to this project;
	// historyHints maps a session found in another project to its database.
	historyProjectOnly atomic.Bool
	historyHints       sync.Map
	order              []string
	active             string
	primary            string
	store              storage.Storage
	cfg                *config.Config
	graphStore         graph.Backend
	graphScope         *graph.IndexScope

	sessionMgr           *session.Manager
	sessions             map[string]string // agentID -> current sessionID
	sessionMu            sync.RWMutex
	cacheStats           cacheStatsTracker
	sessionUsageMu       sync.RWMutex
	sessionUsageContexts map[string]RequestContext
	usageFiles           session.UsageFiles
	writeUsageFiles      bool
	// taskPlans backs the update_plan tool and the end-of-turn completion gate.
	taskPlans *taskPlanStore

	router             *router.Router
	routingConfig      *router.Config
	routingMu          sync.Mutex
	adaptiveThinking   bool // guarded by routingMu
	modelOverrides     map[string]bool
	roleModels         *roleModelRegistry
	buildProvider      func(agent.ModelConfig) (model.Provider, error)
	routedProvidersMu  sync.Mutex
	routedProviders    map[routedProviderKey]routedProviderEntry
	budget             *budget.Tracker
	budgetMu           sync.RWMutex
	usdBudget          *budget.Tracker
	memory             *memory.Store
	workspace          *workspace.Info
	actBuf             *activation.Buffer
	teams              map[string]*team.Team
	projectDocsWatcher *projectdocs.Watcher
	backgroundShells   *security.BackgroundShells
	toolSupervisor     *toolSupervisor
	projectDocsNotice  *ProjectDocsNotice
	skillCatalog       []*skills.Skill
	permissionChecker  *security.PermissionChecker
	permissionYolo     atomic.Bool
	permissionSkip     atomic.Bool
	hookRunner         *security.HookRunner
	hookActivity       *hookActivityTracker
	learningStore      *learning.SQLStore
	telemetryRecorders []*learning.TelemetryRecorder
	runtimeMemory      *runtimeMemory
	planMode           atomic.Bool
	userQuestionMu     sync.RWMutex
	userQuestion       UserQuestionFunc
	planApprovalMu     sync.Mutex
	planApproval       PlanApprovalFunc
	approvedPlan       string
	hasApprovedPlan    bool
	editsMu            sync.Mutex
	edits              []fileCheckpoint
	lastExecMu         sync.Mutex
	lastExecRoute      router.Classification
	lastExecAgent      string
	lastExecModels     map[string]resolvedModel
	operationalMu      sync.RWMutex
	operationalActive  map[string]*operationalExecution
	operationalLast    ExecutionSnapshot
	lspManager         interface{ Close() error }
	broker             *chronosstream.Broker
	policy             *security.Policy
	mcpFactory         mcpdiscover.ClientFactory
	mcpTimeout         time.Duration
	mcpRuntimes        []*mcpdiscover.Runtime
	mcpWatcher         *mcpdiscover.Watcher
	mcpMu              sync.Mutex
	mcpClosed          bool
	capabilities       RuntimeCapabilityManifest
	closeOnce          sync.Once
	closeErr           error
}

type SkillInfo struct {
	Name        string
	Description string
	Source      string
}

type ExecutionMode uint8

const (
	ExecutionBlocking ExecutionMode = iota
	ExecutionStreaming
)

// ExecutionRequest describes one orchestrated user task. RequestedAgent and
// SessionID preserve explicit caller selections; otherwise the executor
// chooses the route and that agent's current session.
type ExecutionRequest struct {
	Message        string
	Mode           ExecutionMode
	RequestedAgent string
	SessionID      string
	TaskID         string
	// Contract supplies trusted request-local completion guidance, not tool authorization.
	Contract *TaskContract
	// PPD supplies optional complexity and recursion metadata. Task kind and
	// classifier-derived risk are always calculated from Message.
	PPD           *router.PPDRequest
	PolicyContext map[string]any
	// VerificationMode applies policy to runtime-derived obligations and events.
	// Supplied values are retained as explicitly trusted adapter input.
	VerificationMode        verification.Mode
	VerificationObligations []verification.Obligation
	VerificationEvents      []execution.Event
	// BoundedContext prevents ambient prompt augmentation for durable plan nodes.
	BoundedContext bool
	// PendingInput, when set, lets the caller add user input to the running
	// task; the selected agent's tool loop drains it between tool rounds.
	PendingInput agent.PendingInput
	// MaxTurns, when positive, is a hard cap on model turns (tool-loop
	// rounds) for the primary agent; reaching it ends the run with
	// execution.StopMaxTurns.
	MaxTurns int
	// DisableRepair supports controlled evaluations; verification remains reported.
	DisableRepair bool
}

// ExecutionResult carries the common identity and either a blocking response
// or a streaming response channel, according to the request mode.
type ExecutionResult struct {
	AgentID          string
	SessionID        string
	TaskID           string
	PPDDecision      *router.PPDDecision
	MemoryIntent     *memory.IntentResult
	ContextReport    ContextReport
	Response         *model.ChatResponse
	Stream           <-chan *model.ChatResponse
	Verification     verification.Decision
	Completion       <-chan ExecutionCompletion
	Budget           execution.BudgetSnapshot
	StopReason       execution.StopReason
	ChangedPaths     []string
	EvidenceIDs      []execution.EvidenceID
	Usage            model.Usage
	CostMicrodollars int64
}

type ExecutionCompletion struct {
	Verification     verification.Decision
	Budget           execution.BudgetSnapshot
	StopReason       execution.StopReason
	ChangedPaths     []string
	EvidenceIDs      []execution.EvidenceID
	Usage            model.Usage
	CostMicrodollars int64
	Err              error
}

type taskIDKey struct{}
type executionPolicyContextKey struct{}

// TaskIDFromContext returns the task identity assigned by Execute.
func TaskIDFromContext(ctx context.Context) string {
	id, _ := ctx.Value(taskIDKey{}).(string)
	return id
}

// ExecutionPolicyContext returns the policy data assigned by Execute.
func ExecutionPolicyContext(ctx context.Context) map[string]any {
	policy, _ := ctx.Value(executionPolicyContextKey{}).(map[string]any)
	return policy
}

const (
	userHookPromptContextTokens = 1000
	DefaultPrimaryAgentID       = "chronos-code"
)

// OpenStorageForCLI opens the same storage.Storage backend New would (per
// cfg.Defaults.Storage), without building any agents. It lets lightweight CLI
// subcommands (e.g. `session list/delete/export`) operate on session/event/
// checkpoint data directly, without the cost (and API-key requirements) of
// spinning up a full Orchestrator.
func OpenStorageForCLI(cfg *config.Config) (storage.Storage, string, error) {
	store, dsn, _, _, err := openStorage(cfg)
	return store, dsn, err
}

// New builds an Orchestrator: it loads/builds every configured agent, wires
// storage, the code graph, workspace/memory/guardrail/security/budget/router
// support, and establishes each agent's persistent session id. If
// resumeSessionID is non-empty, it is used verbatim as the session id for
// every agent (bypassing cfg.Session.AutoResume's "reuse the most recent
// session" heuristic) — this is how the CLI's `--resume <id>` flag resumes a
// specific prior session rather than just "the latest one."
func New(ctx context.Context, cfg *config.Config, resumeSessionID string) (_ *Orchestrator, err error) {
	if cfg == nil {
		cfg = &config.Config{}
	}
	paths, err := cfg.ResolveProjectPaths("")
	if err != nil {
		return nil, fmt.Errorf("resolve runtime paths: %w", err)
	}
	if err := retention.Recover(paths.Dir, 100); err != nil {
		return nil, fmt.Errorf("recover interrupted cleanup: %w", err)
	}
	// Keep caller configuration (including embedded-path provenance) intact.
	runtimeConfig := *cfg
	runtimeConfig.Workspace.Root = paths.Root
	cfg = &runtimeConfig
	store, dsn, usageFiles, writeUsageFiles, err := openStorage(cfg)
	if err != nil {
		return nil, fmt.Errorf("open storage: %w", err)
	}
	if err := writeProjectMetadata(paths); err != nil {
		fmt.Fprintf(os.Stderr, "warning: write project data metadata: %v\n", err)
	}
	var learningStore *learning.SQLStore
	var languageServerManager *lsp.Manager
	var mcpRuntimes []*mcpdiscover.Runtime
	orch := &Orchestrator{store: store, cfg: cfg, usageFiles: usageFiles, writeUsageFiles: writeUsageFiles}
	defer func() {
		if err == nil {
			return
		}
		err = errors.Join(err, orch.Close())
	}()

	buildConfig := *cfg
	buildConfig.Agents = append([]agent.AgentConfig(nil), cfg.Agents...)
	if cfg.Defaults != nil {
		defaultsCopy := *cfg.Defaults
		buildConfig.Defaults = &defaultsCopy
	}
	applyStoredCredentials(ctx, &buildConfig)
	applyPrimaryModelDefaults(&buildConfig)

	agents, err := agent.BuildAllWithOptions(ctx, &buildConfig.FileConfig, agent.BuildAllOptions{DefaultStorage: store})
	if err != nil {
		return nil, fmt.Errorf("build agents: %w", err)
	}
	orch.agents = agents

	order := make([]string, 0, len(agents))
	for _, ac := range cfg.Agents {
		if _, ok := agents[ac.ID]; ok {
			order = append(order, ac.ID)
		}
	}
	sort.Strings(order)

	setupTracing(store, agents)

	_, userDir, discoverErr := config.Discover()
	if discoverErr != nil {
		fmt.Fprintf(os.Stderr, "warning: discover project config dir: %v (falling back to embedded defaults)\n", discoverErr)
	}
	projectDir := paths.LegacyDir

	sessionMgr := session.NewManager(store, dsn).WithUsageFiles(orch.usageFiles)
	active := selectPrimaryAgent(agents, order)
	sessions := setupSessions(ctx, cfg, sessionMgr, agents, active, resumeSessionID)

	graphStore, graphScope := setupGraph(ctx, cfg, paths.Dir, projectDir, userDir, agents)
	orch.graphStore, orch.graphScope = graphStore, graphScope

	root := cfg.Workspace.Root
	if root == "" {
		root = config.WorkspaceRoot()
	}
	if !cfg.Ephemeral {
		learningStore, err = setupLearningTelemetry(ctx, cfg, root, agents, paths)
		if err != nil {
			// Telemetry is optional: an unopenable database (for example one
			// a newer chronos-code migrated) must not stop the agent.
			fmt.Fprintf(os.Stderr, "warning: learning telemetry disabled for this session: %v\n", err)
			learningStore = nil
		}
	}
	orch.learningStore = learningStore
	for _, a := range agents {
		for _, hook := range a.Hooks {
			if recorder, ok := hook.(*learning.TelemetryRecorder); ok {
				orch.telemetryRecorders = append(orch.telemetryRecorders, recorder)
			}
		}
	}
	wsInfo := setupWorkspace(root, agents)

	if cfg.Session.RecallPriorSummariesEnabled() {
		setupSessionSummaries(sessionMgr, agents)
	}
	memStore := setupMemory(cfg, agents)
	if !cfg.Ephemeral {
		orch.runtimeMemory, err = setupRuntimeMemory(ctx, cfg, paths, agents)
		if err != nil {
			return nil, fmt.Errorf("configure layered memory: %w", err)
		}
	}
	if cfg.Learning.PatternInjectionEnabled() && !cfg.Ephemeral {
		setupLearnedPatterns(ctx, cfg, root, agents)
	}

	skillCatalog := setupSkills(cfg, root, agents)
	languageServerManager = setupLSP(root, wsInfo, agents)
	orch.lspManager = languageServerManager

	rt, routingConfig := setupRouter(ctx, cfg, projectDir, active)
	setupPricing(projectDir, userDir)

	policy, err := setupSecurity(projectDir, userDir, root, store, agents, cfg.PolicyFiles...)
	if err != nil {
		return nil, fmt.Errorf("configure security: %w", err)
	}
	orch.backgroundShells = security.NewBackgroundShells(filepath.Join(paths.Dir, "terminals"))
	if cfg.Tools.YieldMilliseconds > 0 && cfg.Tools.MaxBackgroundTools > 0 {
		orch.toolSupervisor = &toolSupervisor{runs: map[string]*supervisedTool{}, active: map[string]string{}, gate: make(chan struct{}, cfg.Tools.MaxBackgroundTools), yield: time.Duration(cfg.Tools.YieldMilliseconds) * time.Millisecond, store: store}
	}
	installWorkspaceShells(agents, root, time.Duration(policy.MaxExecSeconds)*time.Second, policy, orch.backgroundShells)
	setupWebSearch(cfg, agents, nil)
	if cfg.Server.DeliveryHTTP.RequestURL != "" || cfg.Server.DeliveryHTTP.ObservationURL != "" {
		observedHTTP, err := newDeliveryHTTPTool(cfg.Server.DeliveryHTTP)
		if err != nil {
			return nil, fmt.Errorf("configure delivery HTTP destination: %w", err)
		}
		for _, a := range agents {
			a.Tools.Register(observedHTTP)
		}
	}
	grCfg := setupGuardrails(cfg, projectDir, agents, policy.SecretPatterns)

	maxTokens, _ := grCfg.TokenBudget()
	tracker := budget.NewTracker(maxTokens, cfg.Tools.CompressionThresholdTokens)
	attBudget := attention.NewBudgeter(100)
	for _, a := range agents {
		a.Hooks = append(a.Hooks, attBudget)
		a.ContextCfg.PersistToolRounds = cfg.LongRunning.ToolRoundsPersisted()
	}

	actBuf := activation.NewBuffer(50)
	broker := chronosstream.NewBroker(chronosstream.WithBufferSize(256))
	orch.actBuf, orch.broker = actBuf, broker
	for _, a := range agents {
		a.Broker = broker
	}
	orch.taskPlans = newDurableTaskPlanStore(builtins.NewStoragePlanStore(store))
	installTaskPlan(agents, orch.taskPlans, broker)
	installExitPlanMode(agents, orch)
	installUserQuestion(agents, orch)
	roleModels := newRoleModelRegistry(agents)
	if err := setupSubAgentsWithModels(agents, roleModels); err != nil {
		return nil, fmt.Errorf("configure subagent delegation: %w", err)
	}
	var hookRunner *security.HookRunner
	hookActivity := &hookActivityTracker{}
	if len(cfg.Hooks.PreToolCall)+len(cfg.Hooks.PostToolCall)+len(cfg.Hooks.UserPromptSubmit) > 0 {
		if err := security.AdmitHooks(cfg.Hooks, policy); err != nil {
			return nil, fmt.Errorf("admit user hooks: %w", err)
		}
		hookRunner, err = security.NewHookRunner(root)
		if err != nil {
			return nil, fmt.Errorf("configure user hooks: %w", err)
		}
	}
	var discovered mcpdiscover.Snapshot
	callerServers, err := loadCallerMCPServers(cfg.MCP.CallerConfigs, policy)
	if err != nil {
		return nil, &execution.TerminalError{Reason: execution.StopInvalidRequest, Err: err}
	}
	if cfg.MCP.DiscoveryEnabled() && !cfg.MCP.Strict {
		discovered = mcpdiscover.Load(root)
		if discovered.Err != nil {
			fmt.Fprintln(os.Stderr, "warning: one or more MCP discovery sources failed; healthy sources remain available")
		}
	}
	mcpPool := mcpdiscover.NewSharedClientFactory(nil)
	mcpRuntimes = setupMCPRuntimesWithCaller(ctx, agents, callerServers, discovered.Servers, policy, mcpdiscover.DefaultConnectTimeout, mcpPool.NewClient)
	orch.mcpRuntimes = mcpRuntimes
	for _, a := range agents {
		// Finish logical implementations before adding cross-cutting wrappers:
		// outlines, ranges, grep and cache hits all enter the same pipeline.
		incctx.Wrap(a, root)
		incctx.WrapGrep(a, root, policy.PathDenied)
		incctx.WrapGlob(a, root, policy.PathDenied)
		orch.installArtifacts(a)
		orch.installFreshEdits(a, root)
		if graphStore != nil {
			activation.Wrap(a, graphStore, actBuf)
		}
		orch.installDeferredTools(a)
		wrapToolPipeline(a, tracker, cfg.Hooks, hookRunner, hookActivity)
		orch.installToolSupervision(a)
	}

	teams := setupTeams(cfg, agents)

	normalizeToolPermissions(agents)
	capabilityManifest, capabilityWarnings, err := validateRuntimeCapabilities(cfg, agents, graphStore != nil)
	if err != nil {
		return nil, err
	}
	for _, warning := range capabilityWarnings {
		fmt.Fprintf(os.Stderr, "warning: %s\n", warning)
	}
	// Project-document compression can invoke a model. Keep it behind the
	// capability contract so invalid runtime prompts fail before any model call.
	pdWatcher, pdNotice := setupProjectDocs(ctx, cfg, root, paths.Dir, agents)
	orch.projectDocsWatcher = pdWatcher
	setupConversationPins(store, agents)

	*orch = Orchestrator{
		agents:             agents,
		order:              order,
		active:             active,
		primary:            active,
		store:              store,
		cfg:                cfg,
		graphStore:         graphStore,
		graphScope:         graphScope,
		sessionMgr:         sessionMgr,
		usageFiles:         orch.usageFiles,
		writeUsageFiles:    orch.writeUsageFiles,
		sessions:           sessions,
		router:             rt,
		routingConfig:      routingConfig,
		modelOverrides:     make(map[string]bool),
		roleModels:         roleModels,
		budget:             tracker,
		usdBudget:          budget.NewTrackerWithUSDCap(0, 0, 0),
		memory:             memStore,
		workspace:          wsInfo,
		actBuf:             actBuf,
		teams:              teams,
		projectDocsWatcher: pdWatcher,
		projectDocsNotice:  pdNotice,
		skillCatalog:       skillCatalog,
		permissionChecker:  security.NewPermissionChecker(policy, root),
		hookRunner:         hookRunner,
		hookActivity:       hookActivity,
		learningStore:      learningStore,
		telemetryRecorders: orch.telemetryRecorders,
		runtimeMemory:      orch.runtimeMemory,
		backgroundShells:   orch.backgroundShells,
		toolSupervisor:     orch.toolSupervisor,
		lspManager:         languageServerManager,
		broker:             broker,
		policy:             policy,
		mcpFactory:         mcpPool.NewClient,
		mcpTimeout:         mcpdiscover.DefaultConnectTimeout,
		mcpRuntimes:        mcpRuntimes,
		capabilities:       capabilityManifest,
	}
	if cfg.PrimaryModelSelected() || cfg.AgentModelPinned(active) {
		for id := range agents {
			orch.modelOverrides[id] = true
		}
	}
	roleModels.setRoute(orch.routeSubagent)
	for i, id := range sortedAgentIDs(agents) {
		if i < len(orch.mcpRuntimes) {
			orch.mcpRuntimes[i].SetAgent(id)
			orch.mcpRuntimes[i].SetDiscoveryMetadata(discovered, orch.mcpToolTransform(agents[id]))
		}
	}
	orch.SetApprovalHandler(nil)
	for _, a := range agents {
		// Context guard runs before budget: it trims messages that would exceed
		// the model's context window, preventing 413/400 token-limit errors that
		// the SDK's tool-calling loop doesn't guard against.
		if err := orch.installModelProfiles(a); err != nil {
			return nil, err
		}
		if cfg.Tools.LeanContext {
			a.Hooks = append(a.Hooks, &scopedRulesHook{root: root, paths: map[string][]string{}})
		}
		a.Hooks = append(a.Hooks, thinkingPolicyHook{agentID: a.ID})
		orch.installWorkingContext(a)
		a.Hooks = append(a.Hooks, sessionUXHook{orchestrator: orch})
		// Set the output allowance before the guard reserves room for it.
		a.Hooks = append(a.Hooks, outputTokensHook{unaryTokens: cfg.Tools.UnaryOutputTokens})
		if cfg.Tools.Journal {
			a.Hooks = append(a.Hooks, &interactiveJournal{a: a, root: root})
		}
		a.Hooks = append(a.Hooks, newContextGuardHook(a.Model.Model(), len(a.Tools.List()), contextGuardOptions{
			ContextLimit:    a.ContextCfg.MaxContextTokens,
			MaxOutputTokens: cfg.Tools.UnaryOutputTokens,
			Store:           store,
		}))
		a.Hooks = append(a.Hooks, requestMetricsHook{store: store, stats: &orch.cacheStats})
		// Admit both session and durable delivery budgets as one final hook.
		// If the second reservation fails before the provider call, undo the first.
		a.Hooks = append(a.Hooks, deliveryBudgetHook{session: budgetHook{tracker: tracker, orchestrator: orch, agentID: a.ID}})
	}
	if cfg.MCP.DiscoveryEnabled() && !cfg.MCP.Strict {
		orch.mcpWatcher, err = mcpdiscover.Watch(ctx, root, orch.reloadMCPDiscovery)
		if err != nil {
			fmt.Fprintf(os.Stderr, "warning: watch MCP discovery sources: %v\n", err)
		}
	}
	if err := orch.restoreSessionUsage(ctx, orch.CurrentSessionID()); err != nil {
		return nil, err
	}
	return orch, nil
}

// installWorkspaceShells replaces each agent's shell tools with the workspace
// shell. With shells set, overrunning commands continue in the background
// (await_shell and kill_shell are registered alongside); the policy's
// execution limit becomes the longest a single call blocks, not a kill.
func installWorkspaceShells(agents map[string]*agent.Agent, root string, timeout time.Duration, policy *security.Policy, shells *security.BackgroundShells) {
	for _, a := range agents {
		if a == nil || a.Tools == nil {
			continue
		}
		installed := false
		for _, name := range []string{"shell", "shell_auto"} {
			current, ok := a.Tools.Get(name)
			if !ok {
				continue
			}
			installed = true
			replacement := security.NewBackgroundShellTool(root, timeout, policy, shells)
			replacement.Name = name
			replacement.Permission = current.Permission
			replacement.RequiresConfirmation = current.RequiresConfirmation
			replacement.RequiresUserInput = current.RequiresUserInput
			a.Tools.Register(replacement)
		}
		if installed && shells != nil {
			a.Tools.Register(security.NewListShellsTool(shells))
			a.Tools.Register(security.NewAwaitShellTool(shells))
			a.Tools.Register(security.NewKillShellTool(shells))
		}
	}
}

// applyStoredCredentials fills in ModelConfig.APIKey from each provider's
// full authentication precedence chain (ROADMAP.md §5.3: gateway/API-key env
// vars > chronos-code's own OAuth login > reuse of an existing Claude Code /
// Codex CLI login > chronos-code's own stored API key) for any agent (or the
// shared Defaults block) whose provider has no api_key already set in YAML —
// without this, `chronos-code auth login <provider> ...` stores a credential
// that nothing ever reads back, silently having no effect on actual model
// calls.
//
// CAVEAT: chronos's provider constructors send ModelConfig.APIKey as
// whatever bearer/key format that provider's SDK expects for a plain API
// key (e.g. Anthropic's x-api-key header). An OAuth access token resolved
// here (chronos-code's own OAuth login, or a reused Claude Code/Codex
// token) is passed through the same field; whether the provider's HTTP
// layer accepts it as-is depends on that provider's API — this is the same
// simplification called out in the prior version of this function, now
// widened to cover the full chain rather than just the keychain API-key
// case.
func applyStoredCredentials(ctx context.Context, cfg *config.Config) {
	store := auth.NewStore()
	if cfg.Defaults != nil {
		cfg.Defaults.Model = resolveModelConfig(ctx, cfg, store, "", cfg.Defaults.Model.Provider, cfg.Defaults.Model.Model)
	}
	for i := range cfg.Agents {
		mc := cfg.Agents[i].Model
		if auth.CanonicalProvider(mc.Provider) == "azure" && mc.Deployment != "" {
			mc.Model = mc.Deployment
		}
		cfg.Agents[i].Model = resolveModelConfig(ctx, cfg, store, cfg.Agents[i].ID, mc.Provider, mc.Model)
	}
}

// Explicit selections are a session default, not a credential fallback.
// Copy the whole resolved connection, including deployment and API version.
// Without a selection, retain the old fallback for uncredentialed roles.
func applyPrimaryModelDefaults(cfg *config.Config) {
	if cfg == nil {
		return
	}
	primaryID, primaryModel, _, _ := cfg.PrimaryAgentModel()
	// Bedrock usually authenticates through the AWS credential chain, with
	// no API key in the config.
	explicit := cfg.PrimaryModelSelected() || cfg.AgentModelPinned(primaryID)
	if primaryID == "" || !explicit && primaryModel.APIKey == "" && !ambientCredentialProvider(auth.CanonicalProvider(primaryModel.Provider)) {
		return
	}
	primaryProvider := auth.CanonicalProvider(primaryModel.Provider)
	for i := range cfg.Agents {
		a := &cfg.Agents[i]
		provider := auth.CanonicalProvider(a.Model.Provider)
		if a.ID == primaryID || cfg.AgentModelPinned(a.ID) {
			continue
		}
		if !explicit && (a.Model.APIKey != "" || provider == primaryProvider || !credentialedProvider(provider)) {
			continue
		}
		a.Model = primaryModel
	}
}

// ambientCredentialProvider reports whether provider can authenticate
// without a configured key (Bedrock: SigV4 with the AWS credential chain).
func ambientCredentialProvider(provider string) bool {
	return provider == "bedrock"
}

// anthropicMessagesProvider reports whether a provider speaks the Anthropic
// Messages API (first-party, or Bedrock's Messages endpoint).
func anthropicMessagesProvider(p model.Provider) bool {
	return p != nil && (p.Name() == "anthropic" || p.Name() == "bedrock")
}

// credentialedProvider reports whether provider always needs a resolved
// credential to make calls.
func credentialedProvider(provider string) bool {
	switch provider {
	case "anthropic", "openai", "azure":
		return true
	}
	return false
}

func resolveModelConfig(ctx context.Context, cfg *config.Config, store *auth.Store, agentID, provider, modelID string) agent.ModelConfig {
	provider = auth.CanonicalProvider(provider)
	mc := agent.ModelConfig{Provider: provider, Model: modelID}
	if cfg != nil {
		if cfg.Defaults != nil && auth.CanonicalProvider(cfg.Defaults.Model.Provider) == provider {
			mc = cfg.Defaults.Model
		}
		for _, configured := range cfg.Agents {
			if configured.ID == agentID && auth.CanonicalProvider(configured.Model.Provider) == provider {
				// Routed providers bypass the SDK's agent-default merge. Keep
				// the same cache policy without copying credentials across models.
				selected := configured.Model
				if selected.PromptCacheTTL == "" {
					selected.PromptCacheTTL = mc.PromptCacheTTL
				}
				if selected.PromptCacheTailTTL == "" {
					selected.PromptCacheTailTTL = mc.PromptCacheTailTTL
				}
				mc = selected
				break
			}
		}
	}
	mc.Provider = provider
	mc.Model = modelID
	if provider == "azure" {
		mc.Deployment = modelID
	}
	if mc.APIKey == "" {
		mc.APIKey = auth.Resolve(ctx, store, provider).Token
	}
	if cfg != nil {
		for name, override := range cfg.Providers {
			if auth.CanonicalProvider(name) == provider && override.BaseURL != "" {
				mc.BaseURL = override.BaseURL
				break
			}
		}
	}
	if provider == "anthropic" && mc.BaseURL == "" {
		mc.BaseURL = os.Getenv("ANTHROPIC_BASE_URL")
	}
	if provider == "azure" {
		applyStoredAzureSettings(&mc, store)
	}
	return mc
}

// applyStoredAzureSettings fills the endpoint and API version saved by
// /login for Azure when neither config nor the AZURE_OPENAI_* environment
// sets them, matching the stored key's precedence below AZURE_OPENAI_API_KEY.
func applyStoredAzureSettings(mc *agent.ModelConfig, store *auth.Store) {
	stored := auth.StoredAzureSettings(store)
	if mc.Endpoint == "" && mc.BaseURL == "" && os.Getenv("AZURE_OPENAI_ENDPOINT") == "" && os.Getenv("AZURE_OPENAI_BASE_URL") == "" {
		mc.Endpoint = stored.Endpoint
	}
	if mc.APIVersion == "" && os.Getenv("AZURE_OPENAI_API_VERSION") == "" {
		mc.APIVersion = stored.APIVersion
	}
}

// sessionOrAgentKey resolves the same per-conversation cache/tracking key
// toolcompress and incctx already use internally: the in-context session ID
// if present, falling back to the agent ID.
func sessionOrAgentKey(ctx context.Context, agentID string) string {
	if id := storage.SessionFromContext(ctx); id != "" {
		return id
	}
	return agentID
}

func wrapUserToolHooks(a *agent.Agent, configured config.HooksConfig, runner *security.HookRunner, activity *hookActivityTracker) {
	if runner == nil {
		return
	}
	for _, def := range a.Tools.List() {
		if def.Handler == nil {
			continue
		}
		wrapped := *def
		original := def.Handler
		toolName := def.Name
		// User hooks can mutate shared files even around a read-only tool.
		if len(configured.PreToolCall)+len(configured.PostToolCall) > 0 {
			wrapped.ParallelSafe = false
		}
		wrapped.Handler = func(ctx context.Context, args map[string]any) (any, error) {
			vars := map[string]any{
				"tool_name":  toolName,
				"tool_args":  args,
				"session_id": storage.SessionFromContext(ctx),
				"agent_id":   a.ID,
			}
			for _, hook := range configured.PreToolCall {
				_, err := runner.Run(ctx, hook, vars)
				activity.record("pre_tool_call", hook.Name, err != nil)
				if err != nil {
					return nil, fmt.Errorf("pre-tool hook %q: %w", hook.Name, err)
				}
			}

			result, handlerErr := original(ctx, args)
			vars["tool_output"] = result
			for _, hook := range configured.PostToolCall {
				_, err := runner.Run(ctx, hook, vars)
				activity.record("post_tool_call", hook.Name, err != nil)
			}
			return result, handlerErr
		}
		a.Tools.Register(&wrapped)
	}
}

// hookActivityTracker records the most recently fired user-configured hook
// (pre_tool_call, post_tool_call, or user_prompt_submit) so the TUI status
// bar can surface it live without polling security.HookRunner directly.
type hookActivityTracker struct {
	last atomic.Pointer[hookActivityRecord]
}

type hookActivityRecord struct {
	kind   string
	name   string
	at     time.Time
	failed bool
}

func (t *hookActivityTracker) record(kind, name string, failed bool) {
	if t == nil {
		return
	}
	t.last.Store(&hookActivityRecord{kind: kind, name: name, at: time.Now(), failed: failed})
}

// LastHookActivity reports the most recently fired user hook and how long
// ago it ran, for the status bar's "hook:" segment. ok is false if no
// configured hook has fired yet this session.
func (o *Orchestrator) LastHookActivity() (label string, age time.Duration, ok bool) {
	if o.hookActivity == nil {
		return "", 0, false
	}
	rec := o.hookActivity.last.Load()
	if rec == nil {
		return "", 0, false
	}
	label = rec.kind + ":" + rec.name
	if rec.failed {
		label += " ✗"
	}
	return label, time.Since(rec.at), true
}

// budgetHook adapts a single shared *budget.Tracker into a per-agent
// hooks.Hook: it forces agentID onto ctx as the session id (via
// storage.WithSession) whenever ctx doesn't already carry one, before
// delegating to the tracker. This keeps the tracker's fallback-key behavior
// consistent with sessionOrAgentKey above (agent ID, not the model name
// budget.Tracker would otherwise fall back to when it can't see which agent
// a *hooks.Event came from).
type budgetHook struct {
	tracker      *budget.Tracker
	orchestrator *Orchestrator
	agentID      string
}

const (
	budgetReservationMetadataKey = "chronos_code_budget_reservation"
	budgetUnpricedMetadataKey    = "chronos_code_budget_unpriced"
)

type budgetReservation struct {
	tracker *budget.Tracker
	id      budget.ReservationID
}

// budgetUnpriced marks a call to a model without a price entry so After can
// still account its tokens and flag the session cost as incomplete.
type budgetUnpriced struct {
	tracker   *budget.Tracker
	sessionID string
}

func (h budgetHook) withFallbackSession(ctx context.Context) context.Context {
	if storage.SessionFromContext(ctx) == "" {
		return storage.WithSession(ctx, h.agentID)
	}
	return ctx
}

func (h budgetHook) Before(ctx context.Context, evt *hooks.Event) error {
	ctx = h.withFallbackSession(ctx)
	if evt.Type == hooks.EventModelCallBefore {
		if _, durable := execution.OperationLeaseFromContext(ctx); durable {
			if err := h.tracker.Before(ctx, evt); err != nil {
				return fmt.Errorf("delivery model window: %w", err)
			}
		} else {
			h.recoverTokenBudget(ctx, evt)
		}
		if err := claimTurnModelCall(ctx); err != nil {
			return err
		}
	} else if err := h.tracker.Before(ctx, evt); err != nil {
		return err
	}
	if evt.Type != hooks.EventModelCallBefore || h.orchestrator == nil {
		return nil
	}
	req, ok := evt.Input.(*model.ChatRequest)
	if !ok || req == nil {
		return fmt.Errorf("reserve model cost: missing chat request")
	}
	modelID := req.Model
	if evt.Metadata != nil {
		if provider, ok := evt.Metadata["provider"].(model.Provider); modelID == "" && ok {
			modelID = provider.Model()
		}
	}
	sessionID := storage.SessionFromContext(ctx)
	if err := h.orchestrator.restoreSessionUsage(ctx, sessionID); err != nil {
		return err
	}
	tracker := h.orchestrator.currentUSDBudget()
	if req.MaxTokens == 0 && tracker.HasUSDCap() {
		req.MaxTokens = cappedOutputTokens
	}
	id, err := tracker.Reserve(sessionID, modelID, reservationInputTokens(evt, req, modelID), req.MaxTokens)
	if err != nil {
		if errors.Is(err, budget.ErrUnknownModel) && !tracker.HasUSDCap() {
			if runtime, ok := taskRuntimeFromContext(ctx); ok && runtime.budget.Snapshot().Limits.CostMicrodollars > 0 {
				return fmt.Errorf("reserve task model cost: %w", err)
			}
			if evt.Metadata == nil {
				evt.Metadata = make(map[string]any)
			}
			evt.Metadata[budgetUnpricedMetadataKey] = budgetUnpriced{tracker: tracker, sessionID: sessionID}
			return h.orchestrator.beginSessionUsage(ctx, evt)
		}
		return fmt.Errorf("reserve model cost: %w", err)
	}
	if evt.Metadata == nil {
		evt.Metadata = make(map[string]any)
	}
	if err := h.orchestrator.beginSessionUsage(ctx, evt); err != nil {
		return errors.Join(err, tracker.ReconcileUsage(id, model.Usage{}))
	}
	evt.Metadata[budgetReservationMetadataKey] = budgetReservation{tracker: tracker, id: id}
	return nil
}

// recoverTokenBudget clears a spent operational cap so the call can proceed.
// The tracker still records usage; hitting the cap compact/resets rather than
// aborting spawn_subagent and in-progress tool loops.
func (h budgetHook) recoverTokenBudget(ctx context.Context, evt *hooks.Event) {
	if h.tracker.Before(ctx, evt) == nil {
		return
	}
	if h.orchestrator != nil {
		_ = h.orchestrator.CompactActiveSession(ctx)
	}
	if h.tracker.Before(ctx, evt) == nil {
		return
	}
	sessionID := storage.SessionFromContext(ctx)
	if sessionID == "" {
		sessionID = h.agentID
	}
	h.tracker.ResetSession(sessionID)
}

func (h budgetHook) After(ctx context.Context, evt *hooks.Event) error {
	ctx = h.withFallbackSession(ctx)
	if err := h.tracker.After(ctx, evt); err != nil {
		return err
	}
	if evt.Type != hooks.EventModelCallAfter {
		return nil
	}
	if unpriced, ok := evt.Metadata[budgetUnpricedMetadataKey].(budgetUnpriced); ok {
		delete(evt.Metadata, budgetUnpricedMetadataKey)
		if resp, ok := evt.Output.(*model.ChatResponse); ok && budget.ReportedUsage(resp) {
			delta := unpriced.tracker.RecordUnpriced(unpriced.sessionID, resp.Usage)
			return h.orchestrator.recordSessionUsage(ctx, evt, resp.Usage, delta)
		}
		return h.orchestrator.finishUnsuccessfulSessionUsage(ctx, evt)
	}
	reservation, ok := evt.Metadata[budgetReservationMetadataKey].(budgetReservation)
	if !ok {
		return nil
	}
	delete(evt.Metadata, budgetReservationMetadataKey)
	resp, _ := evt.Output.(*model.ChatResponse)
	if !budget.ReportedUsage(resp) {
		return errors.Join(reservation.tracker.ReconcileUsage(reservation.id, model.Usage{}), h.orchestrator.finishUnsuccessfulSessionUsage(ctx, evt))
	}
	delta, err := reservation.tracker.SettleUsage(reservation.id, resp.Usage)
	if err != nil {
		return errors.Join(err, reservation.tracker.ReconcileUsage(reservation.id, model.Usage{}), h.orchestrator.finishSessionUsage(ctx, evt, sessionUsageRecord{Incomplete: true}))
	}
	return h.orchestrator.recordSessionUsage(ctx, evt, resp.Usage, delta)
}

// Bind IDs up front for tool and broker contexts, but only persist the primary
// session at startup. ChatWithSession and ChatStreamWithSession create a missing
// specialist session on first use. Explicit resume still binds the requested ID.
func setupSessions(ctx context.Context, cfg *config.Config, mgr *session.Manager, agents map[string]*agent.Agent, primary, resumeSessionID string) map[string]string {
	sessions := make(map[string]string, len(agents))
	for id, a := range agents {
		sid := resumeSessionID
		if sid == "" && cfg.Session.AutoResume {
			if latest, err := mgr.Latest(ctx, a.ID); err == nil && latest != nil {
				sid = latest.ID
			}
		}
		if sid == "" {
			sid = session.NewSessionID()
		}
		if id == primary {
			if err := mgr.Ensure(ctx, sid, a.ID); err != nil {
				fmt.Fprintf(os.Stderr, "warning: ensure session for %s: %v\n", a.ID, err)
			}
		}
		sessions[id] = sid
	}
	return sessions
}

func setupLearningTelemetry(ctx context.Context, cfg *config.Config, root string, agents map[string]*agent.Agent, resolved ...config.ProjectPaths) (*learning.SQLStore, error) {
	if !cfg.Learning.Enabled {
		return nil, nil
	}
	dir := filepath.Join(root, config.ConfigDirName)
	dbPath := filepath.Join(dir, "memory.db")
	if len(resolved) > 0 {
		dbPath = resolved[0].TelemetryDB
		dir = filepath.Dir(dbPath)
		if err := snapshotLegacyDatabase(ctx, filepath.Join(resolved[0].LegacyDir, "memory.db"), dbPath); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create learning telemetry directory %s: %w", dir, err)
	}
	store, err := learning.OpenSQLStore(ctx, dbPath)
	if err != nil {
		return nil, fmt.Errorf("open learning telemetry: %w", err)
	}
	for _, a := range agents {
		if len(resolved) > 0 {
			a.Hooks = append(a.Hooks, learning.NewAsyncTelemetryRecorder(store, root, a.ID, learning.TelemetryRecorderOptions{}))
		} else {
			// Compatibility for synchronous helper callers; New owns async workers.
			a.Hooks = append(a.Hooks, learning.NewTelemetryRecorder(store, root, a.ID))
		}
	}
	return store, nil
}

// setupTracing wires chronos's span-based execution tracer into every agent
// (PRD P3-001), persisting model_call/tool_call/approval spans via the same
// Storage backend sessions/memory/audit already use. Without this, every
// agent's Tracer field stays nil and chronos never writes to the traces
// table — internal/learning.Analyze (and hence `chronos-code learn
// suggest`, PRD P3-002) would have nothing to read. A single Collector is
// shared across all agents; it carries no per-agent state of its own.
func setupTracing(store storage.Storage, agents map[string]*agent.Agent) {
	tracer := chronostrace.NewCollector(store)
	for _, a := range agents {
		if a.Tracer == nil {
			a.Tracer = tracer
		}
	}
}

// setupWorkspace detects the project's language(s) and file index (PRD
// P2-005), registers the workspace_info T0 tool, and appends a short banner
// to every agent's system prompt. Failure is non-fatal (matches the graph
// setup's error-handling style): the harness still works, just without
// workspace context.
func setupWorkspace(root string, agents map[string]*agent.Agent) *workspace.Info {
	info, err := workspace.Detect(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: detect workspace: %v\n", err)
	}
	for _, a := range agents {
		if info != nil {
			a.Tools.Register(workspace.Tool(info))
		}
		previous := a.ContextPinsFn
		a.ContextPinsFn = func(ctx context.Context) []model.Message {
			var pins []model.Message
			if previous != nil {
				pins = append(pins, previous(ctx)...)
			}
			// Basic environment facts must survive failed indexing or detection.
			dir := builtins.WorkspaceRoot(ctx, root)
			var languages []string
			if selected, detectErr := workspace.ForContext(ctx, info); detectErr == nil {
				dir, languages = selected.Root, selected.Languages
			}
			content := environmentLine(ctx, dir, languages, time.Now()) + modelLine(requestModelProvider(ctx, a))
			return append(pins, model.Message{Role: model.RoleSystem, Name: "harness-environment", Content: content})
		}
	}
	return info
}

// modelLine tells the model which model serves this request (routing and
// /model can change it per turn), which it cannot otherwise know. A model
// change starts a new provider cache anyway, so this costs no cache reuse.
func modelLine(provider model.Provider) string {
	if provider == nil || provider.Model() == "" {
		return ""
	}
	return fmt.Sprintf("\nModel: this request is served by %s (provider %s); state this when asked which model you are.", provider.Model(), provider.Name())
}

const maxPinnedLSPDiagnostics = 5

const (
	maxPriorSessionSummaries    = 3
	maxPriorSessionSummaryBytes = 2000
)

func setupSessionSummaries(manager *session.Manager, agents map[string]*agent.Agent) {
	if manager == nil {
		return
	}
	for _, a := range agents {
		prev := a.ContextPinsFn
		agentID := a.ID
		a.ContextPinsFn = func(ctx context.Context) []model.Message {
			var messages []model.Message
			if prev != nil {
				messages = append(messages, prev(ctx)...)
			}
			// A delegated task is self-contained; prior-session context
			// belongs to the parent conversation and only costs tokens here.
			if delegated, _ := ctx.Value(subagentActiveKey{}).(bool); delegated {
				contextSourceOmitted(ctx, ContextSourceSessionSummaries, ContextOmittedNotSelected)
				return messages
			}
			query, _ := ctx.Value(messageKey{}).(string)
			summaries, err := manager.RecallSummaries(ctx, agentID, storage.SessionFromContext(ctx), query, maxPriorSessionSummaries, maxPriorSessionSummaryBytes)
			if err != nil {
				contextSourceOmitted(ctx, ContextSourceSessionSummaries, ContextOmittedSourceError)
				return messages
			}
			if len(summaries) == 0 {
				contextSourceOmitted(ctx, ContextSourceSessionSummaries, ContextOmittedNotSelected)
				return messages
			}
			var b strings.Builder
			truncated := false
			b.WriteString("Relevant context from prior sessions:")
			kept := 0
			for _, summary := range summaries {
				// Stored messages carry the turn context of their own turn;
				// replaying it nests prior-session context inside itself.
				text := strings.TrimSpace(stripHarnessContext(summary.Text))
				if text == "" {
					continue
				}
				kept++
				fmt.Fprintf(&b, "\n- [session=%s source=%s updated=%s] %s", summary.SessionID, summary.Source, summary.UpdatedAt.UTC().Format(time.RFC3339), text)
				truncated = truncated || summary.Truncated
			}
			if kept == 0 {
				contextSourceOmitted(ctx, ContextSourceSessionSummaries, ContextOmittedNotSelected)
				return messages
			}
			content := b.String()
			contextSourceSelected(ctx, ContextSourceSessionSummaries, len(summaries), len(content), truncated)
			return append(messages, model.Message{Role: model.RoleSystem, Content: content, TurnScoped: true})
		}
	}
}

// Keep short follow-ups grounded when the SDK compacts or trims old turns
// before the per-call context guard can see them. Only the current session's
// recent user requests are eligible; the latest one is already the live task.
func setupConversationPins(store storage.Storage, agents map[string]*agent.Agent) {
	for _, a := range agents {
		previous := a.ContextPinsFn
		a.ContextPinsFn = func(ctx context.Context) []model.Message {
			var pins []model.Message
			if previous != nil {
				pins = previous(ctx)
			}
			query, _ := ctx.Value(messageKey{}).(string)
			sessionID := storage.SessionFromContext(ctx)
			if len(query) == 0 || len(query) > 256 || sessionID == "" || !refersToPreviousTurn(query) {
				return pins
			}
			events, err := store.ListEvents(ctx, sessionID, 0)
			if err != nil {
				return pins
			}
			// Pins are built before the SDK persists the current message (it
			// carries its turn context), so every stored user message is prior.
			var recent []string
			for i := len(events) - 1; i >= 0 && len(recent) < 4; i-- {
				if events[i].Type != "chat_message" {
					continue
				}
				payload, ok := events[i].Payload.(map[string]any)
				if !ok || payload["role"] != model.RoleUser || payload["name"] == agent.HarnessNoteName {
					continue
				}
				text := userRequestText(payload["content"])
				if text != "" {
					recent = append(recent, boundedMemoryText(text, 2048))
				}
			}
			if len(recent) == 0 {
				return pins
			}
			var content strings.Builder
			content.WriteString("Recent user requests in this session (context only; follow the latest user request):")
			for i := len(recent) - 1; i >= 0; i-- {
				fmt.Fprintf(&content, "\n- %s", recent[i])
			}
			return append(pins, model.Message{Role: model.RoleSystem, Content: content.String(), TurnScoped: true})
		}
	}
}

// userRequestText returns what the user typed in a stored user message,
// without the turn context and routing preamble the harness prepended.
// Recalling the raw text nested earlier <turn_context> blocks inside new
// ones (14 levels deep in observed sessions) and replayed stale facts.
func userRequestText(content any) string {
	text, _ := content.(string)
	return strings.TrimSpace(stripHarnessContext(text))
}

func stripHarnessContext(text string) string {
	for {
		start := strings.Index(text, "<turn_context>")
		if start < 0 {
			break
		}
		end := strings.LastIndex(text, "</turn_context>")
		if end < start {
			text = text[:start]
			break
		}
		text = text[:start] + text[end+len("</turn_context>"):]
	}
	if i := strings.Index(text, agent.HarnessNotePrefix); i >= 0 {
		text = text[:i] // harness notes are appended after the user's text
	}
	var kept []string
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "Path: complexity=") || strings.HasPrefix(trimmed, "Routing hint: intent=") ||
			strings.HasPrefix(trimmed, "PPD hint:") || strings.HasPrefix(trimmed, "PPD requested:") {
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

func refersToPreviousTurn(query string) bool {
	switch strings.Trim(strings.Join(strings.Fields(strings.ToLower(query)), " "), "`'\"()[]{}<>,:;!?.") {
	case "check", "please check", "recheck", "now", "and now", "what about now":
		return true
	}
	for _, word := range strings.Fields(strings.ToLower(query)) {
		switch strings.Trim(word, "`'\"()[]{}<>,:;!?.") {
		case "this", "that", "it", "above", "previous", "same", "continue", "already", "again", "also", "aswell", "yes", "yea":
			return true
		}
	}
	return false
}

// setupLSP registers the build-tag-dependent tools before runtime wrappers are
// installed. The manager remains lazy, so missing server executables cannot
// prevent startup.
func setupLSP(root string, info *workspace.Info, agents map[string]*agent.Agent) *lsp.Manager {
	manager := lsp.NewManager(root)
	var files []string
	if info != nil {
		files = info.Files
	}
	installLSPTools(root, files, agents, lsp.Tools(manager, root))
	return manager
}

func installLSPTools(root string, files []string, agents map[string]*agent.Agent, definitions []*tool.Definition) {
	var diagnostics *tool.Definition
	for _, definition := range definitions {
		if definition.Name == "lsp_diagnostics" {
			diagnostics = definition
		}
		for _, a := range agents {
			a.Tools.Register(definition)
		}
	}
	if diagnostics == nil {
		return
	}

	for _, a := range agents {
		prev := a.ContextPinsFn
		a.ContextPinsFn = func(ctx context.Context) []model.Message {
			var messages []model.Message
			if prev != nil {
				messages = append(messages, prev(ctx)...)
			}
			message, _ := ctx.Value(messageKey{}).(string)
			pin, count, reason, truncated := lspDiagnosticPin(ctx, root, files, message, diagnostics)
			if pin != "" {
				contextSourceSelected(ctx, ContextSourceDiagnostics, count, len(pin), truncated)
				messages = append(messages, model.Message{Role: model.RoleSystem, Content: pin, TurnScoped: true})
			} else {
				contextSourceOmitted(ctx, ContextSourceDiagnostics, reason)
			}
			return messages
		}
	}
}

func lspDiagnosticPin(ctx context.Context, root string, files []string, message string, diagnostics *tool.Definition) (string, int, string, bool) {
	if message == "" || diagnostics == nil || diagnostics.Handler == nil {
		return "", 0, ContextOmittedNotSelected, false
	}

	type pinnedDiagnostic struct {
		file, severity, message string
		line, column            int
	}
	var pinned []pinnedDiagnostic
	var errorsCount, warningsCount, total int
	hadError := false
	for _, file := range referencedWorkspaceFiles(root, files, message) {
		result, err := diagnostics.Handler(ctx, map[string]any{"file": file})
		if err != nil {
			hadError = true
			continue
		}
		output, ok := result.(map[string]any)
		if !ok {
			continue
		}
		items, ok := output["diagnostics"].([]map[string]any)
		if !ok {
			continue
		}
		for _, item := range items {
			severity, _ := item["severity"].(string)
			switch severity {
			case "error":
				errorsCount++
			case "warning":
				warningsCount++
			}
			total++
			if len(pinned) == maxPinnedLSPDiagnostics {
				continue
			}
			text, _ := item["message"].(string)
			pinned = append(pinned, pinnedDiagnostic{
				file: file, severity: severity, message: text,
				line: numericValue(item["line"]), column: numericValue(item["col"]),
			})
		}
	}
	if total == 0 {
		if hadError {
			return "", 0, ContextOmittedSourceError, false
		}
		return "", 0, ContextOmittedNotSelected, false
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Fresh LSP diagnostics for referenced files (errors: %d, warnings: %d; showing %d of %d):", errorsCount, warningsCount, len(pinned), total)
	for _, diagnostic := range pinned {
		fmt.Fprintf(&b, "\n- %s:%d:%d [%s] %s", diagnostic.file, diagnostic.line, diagnostic.column, diagnostic.severity, diagnostic.message)
	}
	return b.String(), len(pinned), "", total > len(pinned)
}

func referencedWorkspaceFiles(root string, files []string, message string) []string {
	mentioned := make(map[string]bool)
	for _, field := range strings.Fields(message) {
		field = strings.Trim(field, "`'\"()[]{}<>,:;!?")
		field = filepath.ToSlash(filepath.Clean(field))
		mentioned[field] = true
	}

	baseCounts := make(map[string]int, len(files))
	for _, file := range files {
		baseCounts[filepath.Base(file)]++
	}
	var referenced []string
	for _, file := range files {
		rel := filepath.ToSlash(filepath.Clean(file))
		absolute := filepath.ToSlash(filepath.Join(root, file))
		base := filepath.Base(file)
		if mentioned[rel] || mentioned["./"+rel] || mentioned[absolute] || baseCounts[base] == 1 && mentioned[base] {
			referenced = append(referenced, file)
		}
	}
	return referenced
}

func numericValue(value any) int {
	switch value := value.(type) {
	case int:
		return value
	case int64:
		return int(value)
	case float64:
		return int(value)
	default:
		return 0
	}
}

// messageKey is a context key for the current user message, set by Chat so
// ContextPinsFn can use it for relevance-ranked memory recall (P3-009).
type messageKey struct{}
type explicitSkillKey struct{}

// setupMemory wires chronos-code's YAML-backed memory store (PRD P2-002)
// into every agent via ContextPinsFn, which chronos's sdk/agent evaluates
// fresh on every turn and injects as pinned (never-summarized) context.
// When the context carries a user message (set by Chat), memories are
// ranked by semantic relevance (PRD P3-009) instead of recency. A nil
// return (when memory is disabled in config) means callers must check before
// dereferencing.
func setupMemory(cfg *config.Config, agents map[string]*agent.Agent) *memory.Store {
	if !cfg.Memory.Enabled {
		return nil
	}
	root := cfg.Workspace.Root
	if root == "" {
		root = config.WorkspaceRoot()
	}
	dir := filepath.Join(root, config.ConfigDirName, "memory")
	store := memory.NewStore(dir)
	// Legacy records stay accessible without keyword injection.
	if cfg.Memory.AgentManaged {
		return store
	}
	for _, a := range agents {
		prev := a.ContextPinsFn
		a.ContextPinsFn = func(ctx context.Context) []model.Message {
			var messages []model.Message
			if prev != nil {
				messages = append(messages, prev(ctx)...)
			}
			if msg, ok := ctx.Value(messageKey{}).(string); ok && msg != "" {
				// Never substitute unrelated recent notes on a query miss,
				// including when the optional database layer is off.
				scored, err := store.ForContext(memory.WithRankedRecall(ctx)).Recall(msg, 5)
				if err != nil {
					contextSourceOmitted(ctx, ContextSourceMemory, ContextOmittedSourceError)
					return messages
				}
				if len(scored) == 0 {
					contextSourceOmitted(ctx, ContextSourceMemory, ContextOmittedNotSelected)
					return messages
				}
				content := formatScoredMemories(scored)
				truncated := false
				for _, item := range scored {
					truncated = truncated || len(item.Record.Content) > 120
				}
				contextSourceSelected(ctx, ContextSourceMemory, len(scored), len(content), truncated)
				return append(messages, model.Message{Role: model.RoleSystem, Content: content, TurnScoped: true})
			}
			block, err := store.ForContext(ctx).ContextBlock(5)
			if err != nil {
				contextSourceOmitted(ctx, ContextSourceMemory, ContextOmittedSourceError)
				return messages
			}
			if block == "" {
				contextSourceOmitted(ctx, ContextSourceMemory, ContextOmittedNotSelected)
				return messages
			}
			contextSourceSelected(ctx, ContextSourceMemory, strings.Count(block, "\n- "), len(block), len(block) >= 800)
			return append(messages, model.Message{Role: model.RoleSystem, Content: block, TurnScoped: true})
		}
	}
	return store
}

func formatScoredMemories(scored []memory.ScoredRecord) string {
	var b strings.Builder
	b.WriteString("Known project/user/feedback notes (relevance-ranked):")
	for _, sr := range scored {
		content := sr.Record.Content
		if len(content) > 120 {
			content = content[:120] + "..."
		}
		fmt.Fprintf(&b, "\n- [%s] %s", sr.Record.Category, content)
	}
	return b.String()
}

func setupLearnedPatterns(ctx context.Context, cfg *config.Config, root string, agents map[string]*agent.Agent) {
	if !cfg.Learning.Enabled {
		return
	}
	repoPath, sourceRevision, err := learning.RepositoryIdentity(ctx, root)
	if err != nil {
		return
	}
	outputDir := cfg.Learning.OutputDir
	if outputDir == "" {
		outputDir = filepath.Join(config.ConfigDirName, "learned")
	}
	if !filepath.IsAbs(outputDir) {
		outputDir = filepath.Join(repoPath, outputDir)
	}
	setupLearnedPatternPins(learning.NewStore(outputDir), repoPath, sourceRevision, agents)
}

func setupLearnedPatternPins(store *learning.Store, repoPath, sourceRevision string, agents map[string]*agent.Agent) {
	for _, a := range agents {
		prev := a.ContextPinsFn
		a.ContextPinsFn = func(ctx context.Context) []model.Message {
			var messages []model.Message
			if prev != nil {
				messages = append(messages, prev(ctx)...)
			}
			trigger, _ := ctx.Value(messageKey{}).(string)
			pattern, err := store.SelectPattern(repoPath, trigger, sourceRevision)
			if err != nil {
				contextSourceOmitted(ctx, ContextSourceLearnedPattern, ContextOmittedSourceError)
				return messages
			}
			if pattern == nil {
				contextSourceOmitted(ctx, ContextSourceLearnedPattern, ContextOmittedNotSelected)
				return messages
			}
			content := learning.RenderPattern(pattern)
			contextSourceSelected(ctx, ContextSourceLearnedPattern, 1, len(content), len(content) >= 1000)
			return append(messages, model.Message{Role: model.RoleSystem, Content: content, TurnScoped: true})
		}
	}
}

// setupProjectDocs discovers AGENTS.md/CLAUDE.md/AGENT.md/.cursorrules/
// .github/copilot-instructions.md from root down to the current directory
// (ROADMAP.md §5.4), renders them (summarizing or truncating if they exceed
// projectdocs.TokenBudget), and injects the result into every agent via
// ContextPinsFn — chained after any pin function setupMemory already
// installed, so neither clobbers the other. A background watcher
// re-renders on any candidate file change without requiring an agent
// rebuild, since the injected pins read a mutex-guarded pointer rather than
// a value baked in at startup. Returns nil if there are no instructions
// files to watch, or if the workspace root can't be established. The
// summary cache lives in dataDir, never in the workspace. The notice is
// non-nil when the startup render summarized or cut the docs.
func setupProjectDocs(ctx context.Context, cfg *config.Config, root, dataDir string, agents map[string]*agent.Agent) (*projectdocs.Watcher, *ProjectDocsNotice) {
	cwd, err := os.Getwd()
	if err != nil {
		cwd = root
	}
	if canonical, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = canonical
	}
	if rel, err := filepath.Rel(root, cwd); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		cwd = root
	}
	bundle, err := projectdocs.Load(root, cwd)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: load project instructions: %v\n", err)
		return nil, nil
	}
	if bundle.Empty() {
		return nil, nil
	}

	modelID := ""
	if cfg.Defaults != nil {
		modelID = cfg.Defaults.Model.Model
	}
	cachePath := filepath.Join(dataDir, "projectdocs-cache.json")
	summarize := projectDocsSummarizer(cfg)

	var mu sync.RWMutex
	var notice *ProjectDocsNotice
	render := func(b *projectdocs.Bundle) string {
		out, err := projectdocs.Render(ctx, b, modelID, cachePath, cfg.ProjectDocsBudget, summarize)
		if err != nil {
			fmt.Fprintf(os.Stderr, "warning: render project instructions: %v\n", err)
			return ""
		}
		if out.Action != projectdocs.ActionVerbatim {
			notice = &ProjectDocsNotice{Action: string(out.Action), Tokens: out.Tokens, Budget: out.Budget}
			fmt.Fprintf(os.Stderr, "warning: %s\n", notice.Message())
		}
		return out.Text
	}

	rendered := render(bundle)
	startup := notice
	get := func() string {
		mu.RLock()
		defer mu.RUnlock()
		return rendered
	}
	for _, a := range agents {
		prev := a.ContextPinsFn
		a.ContextPinsFn = func(ctx context.Context) []model.Message {
			var msgs []model.Message
			if prev != nil {
				msgs = append(msgs, prev(ctx)...)
			}
			if text := get(); text != "" {
				contextSourceSelected(ctx, ContextSourceProjectDocs, 1, len(text), strings.Contains(text, "[project instructions truncated:"))
				msgs = append(msgs, model.Message{Role: model.RoleSystem, Content: text})
			} else {
				contextSourceOmitted(ctx, ContextSourceProjectDocs, ContextOmittedNotSelected)
			}
			return msgs
		}
	}

	dirs, err := projectdocs.WatchDirs(root, cwd)
	if err != nil {
		return nil, startup
	}
	watcher, err := projectdocs.Watch(ctx, dirs, func() {
		b, err := projectdocs.Load(root, cwd)
		if err != nil {
			return
		}
		out := render(b)
		mu.Lock()
		rendered = out
		mu.Unlock()
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: watch project instructions: %v\n", err)
		return nil, startup
	}
	return watcher, startup
}

// ProjectDocsNotice reports that the merged project docs did not fit the
// token budget and were summarized or truncated.
type ProjectDocsNotice struct {
	Action string
	Tokens int
	Budget int
}

func (n ProjectDocsNotice) Message() string {
	return fmt.Sprintf("project instructions (%d tokens) exceed the %d-token budget; %s", n.Tokens, n.Budget, n.Action)
}

// ProjectDocsNotice returns the startup project-docs notice, or nil when
// the docs fit the budget.
func (o *Orchestrator) ProjectDocsNotice() *ProjectDocsNotice {
	return o.projectDocsNotice
}

// projectDocsSummarizer builds a projectdocs.Summarizer from cfg.Router's
// model (the same cheap/fast model config setupRouter uses for T1
// classification) so an over-budget instructions bundle gets condensed
// instead of hard-truncated. Returns nil (meaning "hard-truncate instead")
// if no router model is configured or it fails to build.
func projectDocsSummarizer(cfg *config.Config) projectdocs.Summarizer {
	if cfg.Router.Model.Provider == "" {
		return nil
	}
	provider, err := agent.BuildProvider(cfg.Router.Model)
	if err != nil {
		return nil
	}
	return func(ctx context.Context, text string) (string, error) {
		return summarizeProjectDocs(ctx, provider, text)
	}
}

func summarizeProjectDocs(ctx context.Context, provider model.Provider, text string) (string, error) {
	resp, err := provider.Chat(ctx, &model.ChatRequest{
		Model:     provider.Model(),
		MaxTokens: 4000,
		Messages: []model.Message{
			{Role: model.RoleSystem, Content: "Condense the following project instructions to fit a much smaller token budget, preserving every concrete rule, convention, and constraint. Drop prose and examples, not obligations."},
			{Role: model.RoleUser, Content: text},
		},
	})
	if err != nil {
		return "", fmt.Errorf("summarize project instructions: %w", err)
	}
	if resp == nil || strings.TrimSpace(resp.Content) == "" || len(resp.ToolCalls) != 0 || (resp.StopReason != "" && resp.StopReason != model.StopReasonEnd) {
		return "", fmt.Errorf("summarize project instructions: no complete text summary")
	}
	return resp.Content, nil
}

// setupSkills discovers the merged native/provider skill catalog and, for
// every agent, chains in a
// ContextPinsFn that BM25-selects the top-K most relevant skills for the
// current user message and injects only those — never the whole catalog,
// which is the "load everything into context" anti-pattern §5.1 explicitly
// rejects. It reads the same messageKey{} context value setupMemory's
// message-aware branch already relies on, so it must run after (or in any
// order relative to) setupMemory — both only read that key at call time,
// never at setup time. A missing/unreadable bundled catalog is logged and
// skipped, not fatal: an agent with no skills selected behaves exactly as
// it did before this feature existed.
func setupSkills(cfg *config.Config, root string, agents map[string]*agent.Agent) []*skills.Skill {
	bundledData, err := defaults.ReadFile("skills/default-skills.yaml")
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: read bundled skill catalog: %v\n", err)
		return nil
	}
	bundledDiscovery, err := skills.LoadBundledYAMLReport(bundledData)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: parse bundled skill catalog: %v\n", err)
		return nil
	}
	for _, diagnostic := range bundledDiscovery.Diagnostics {
		fmt.Fprintf(os.Stderr, "warning: skill %s: %s\n", diagnostic.Source, diagnostic.Message)
	}
	sources, err := skills.ParseSources(cfg.SkillSources)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: skill sources: %v\n", err)
		return nil
	}
	discovery, err := skills.DiscoverSourcesReport(root, bundledDiscovery.Skills, sources)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: discover skills: %v\n", err)
		return nil
	}
	for _, diagnostic := range discovery.Diagnostics {
		fmt.Fprintf(os.Stderr, "warning: skill %s: %s\n", diagnostic.Source, diagnostic.Message)
	}
	catalog := discovery.Skills
	if len(catalog) == 0 {
		return nil
	}

	// Progressive disclosure: every turn lists the skills the agent can run
	// (name and description) and the model loads a body with the skill
	// tool; a skill pinned with WithSkill is injected in full.
	for _, a := range agents {
		if a.Tools != nil {
			a.Tools.Register(skillTool(a, catalog))
		}
		prev := a.ContextPinsFn
		a.ContextPinsFn = func(ctx context.Context) []model.Message {
			var msgs []model.Message
			if prev != nil {
				msgs = append(msgs, prev(ctx)...)
			}
			return append(msgs, skillPins(ctx, a, catalog)...)
		}
	}
	return catalog
}

func skillCapabilityManifest(a *agent.Agent) skills.CapabilityManifest {
	manifest := skills.CapabilityManifest{Tools: make(map[string]struct{})}
	if a == nil {
		return manifest
	}
	manifest.AgentID = a.ID
	if a.Model != nil {
		manifest.ModelID = a.Model.Model()
	}
	if a.Tools != nil {
		for _, definition := range a.Tools.List() {
			if definition != nil && definition.Handler != nil && definition.Permission != tool.PermDeny {
				manifest.Tools[definition.Name] = struct{}{}
			}
		}
	}
	return manifest
}

// setupRouter loads routing.yaml (project override at
// <projectDir>/routing.yaml, falling back to the embedded default) and builds
// the deterministic T0 intent classifier (PRD P2-006). A nil return means
// routing is disabled or the config failed to load/parse; callers must
// treat that as "route everything to whatever agent is already active."
//
// With router.llm_fallback enabled, attach a T1 fallback classifier: when
// the router's model is configured in routing.yaml, messages that match no
// T0 pattern are classified by that cheap model instead of always defaulting
// to the "code" intent. Failure to build the T1 provider (e.g. missing API
// key) is non-fatal — the router still works with T0-only matching.
func setupRouter(ctx context.Context, cfg *config.Config, projectDir string, defaultAgent string) (*router.Router, *router.Config) {
	if !cfg.Router.Enabled {
		return nil, nil
	}
	data, err := readOverridableFile(projectDir, "routing.yaml", "routing.yaml")
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: load routing.yaml: %v\n", err)
		return nil, nil
	}
	rcfg, err := router.Parse(data)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: parse routing.yaml: %v\n", err)
		return nil, nil
	}
	if defaultAgent == "" {
		defaultAgent = DefaultPrimaryAgentID
	}
	rt, err := router.New(rcfg, defaultAgent)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: build router: %v\n", err)
		return nil, nil
	}
	if cfg.Router.LLMFallback && rcfg.Router.Model.Provider != "" && rcfg.Router.Model.Model != "" {
		modelConfig := resolveModelConfig(ctx, cfg, auth.NewStore(), defaultAgent, rcfg.Router.Model.Provider, rcfg.Router.Model.Model)
		if modelConfig.APIKey != "" {
			provider, err := agent.BuildProvider(modelConfig)
			if err != nil {
				fmt.Fprintf(os.Stderr, "warning: build T1 router classifier: %v\n", err)
			} else if t1 := router.NewT1Classifier(provider, rcfg); t1 != nil {
				rt.SetT1(t1)
			}
		}
	}
	return rt, rcfg
}

// setupPricing merges user then project pricing.yaml overlays onto the
// embedded price table. Failures are warnings: cost reporting falls back to
// the bundled prices rather than blocking startup.
func setupPricing(projectDir, userDir string) {
	overlays := make([]budget.PricingOverlay, 0, 2)
	for _, candidate := range []struct{ source, dir string }{
		{source: "user", dir: userDir},
		{source: "project", dir: projectDir},
	} {
		if candidate.dir == "" {
			continue
		}
		path := filepath.Join(candidate.dir, "pricing.yaml")
		data, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "warning: read %s: %v\n", path, err)
			continue
		}
		overlays = append(overlays, budget.PricingOverlay{Source: path, Data: data})
	}
	if err := budget.LoadPricing(overlays...); err != nil {
		fmt.Fprintf(os.Stderr, "warning: %v (using bundled model prices)\n", err)
	}
}

// setupGuardrails loads the guardrail YAML config (project override at
// <projectDir>/guardrails/default.yaml, falling back to the embedded
// default), converts it into chronos guardrails.Rule values, and registers
// them on every agent's Guardrails engine (PRD P2-003) — which chronos's
// sdk/agent already invokes automatically via CheckInput/CheckOutput on
// every Chat/ChatWithSession call. Returns the parsed config (never nil; a
// zero-value *guardrail.Config on failure) so callers can still read its
// TokenBudget for the budget tracker.
func setupGuardrails(cfg *config.Config, projectDir string, agents map[string]*agent.Agent, secretPatterns []string) *guardrail.Config {
	data, err := readOverridableFile(projectDir, "guardrails/default.yaml", "guardrails/default.yaml")
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: load guardrails config: %v\n", err)
		return &guardrail.Config{}
	}
	grCfg, err := guardrail.ParseConfig(data)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: parse guardrails config: %v\n", err)
		return &guardrail.Config{}
	}

	rules, err := guardrail.BuildRules(grCfg, secretPatterns)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: build guardrail rules: %v\n", err)
		return grCfg
	}
	for _, a := range agents {
		if a.Guardrails == nil {
			a.Guardrails = guardrails.NewEngine()
		}
		for _, r := range rules {
			a.Guardrails.AddRule(r)
		}
	}
	return grCfg
}

// setupSecurity resolves the embedded security floor with optional user,
// project and operator overlays, then attaches the effective guard to every
// agent. Invalid or weakening overlays fail startup rather than dropping to
// an empty policy.
func setupSecurity(projectDir, userDir, root string, store storage.Storage, agents map[string]*agent.Agent, policyFiles ...string) (*security.Policy, error) {
	policy, err := ResolvePolicy(projectDir, userDir, policyFiles...)
	if err != nil {
		return nil, err
	}
	guard := security.NewGuard(policy, root, store)
	for _, a := range agents {
		a.Hooks = append(a.Hooks, guard)
	}
	return policy, nil
}

// ResolvePolicy resolves the embedded security floor with the optional
// user and project overlays (security.yaml in userDir and projectDir), then
// the operator policy files (run --policy-file). Like every overlay, an
// operator file can only narrow the policy; unlike the directory overlays,
// a missing file is an error.
func ResolvePolicy(projectDir, userDir string, policyFiles ...string) (*security.Policy, error) {
	floor, err := defaults.ReadFile("security.yaml")
	if err != nil {
		return nil, fmt.Errorf("read embedded security floor: %w", err)
	}
	overlays := make([]security.Overlay, 0, 2)
	for _, candidate := range []struct {
		source string
		dir    string
	}{
		{source: "user", dir: userDir},
		{source: "project", dir: projectDir},
	} {
		if candidate.dir == "" {
			continue
		}
		data, readErr := os.ReadFile(filepath.Join(candidate.dir, "security.yaml"))
		if os.IsNotExist(readErr) {
			continue
		}
		if readErr != nil {
			return nil, fmt.Errorf("read %s security overlay: %w", candidate.source, readErr)
		}
		overlays = append(overlays, security.Overlay{Source: candidate.source, Data: data})
	}
	for _, path := range policyFiles {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read operator policy file: %w", err)
		}
		overlays = append(overlays, security.Overlay{Source: "operator", Data: data})
	}
	return security.ResolvePolicy(floor, overlays...)
}

// IndexerSCIPSources returns workspace.indexer.scip.sources for the
// indexer. Commands from the project config that user policy does not
// admit are removed (their indexes are still imported) and reported
// through warn.
func IndexerSCIPSources(cfg *config.Config, projectDir, userDir string, warn func(string)) []indexer.SCIPSource {
	sources := cfg.SCIPSources()
	if len(sources) == 0 {
		return nil
	}
	policy, err := ResolvePolicy(projectDir, userDir)
	if err != nil {
		policy = nil // no trust granted; startup reports the policy error
	}
	admitted, refused := security.AdmitSCIPCommands(sources, policy)
	for _, msg := range refused {
		warn(msg)
	}
	out := make([]indexer.SCIPSource, 0, len(admitted))
	for _, s := range admitted {
		out = append(out, indexer.SCIPSource{Index: s.Index, Dir: s.Dir, Command: s.Command})
	}
	return out
}

// readOverridableFile prefers <projectDir>/<overridePath> when projectDir is
// non-empty and the file exists, falling back to the embedded default at
// embeddedName (via internal/defaults.ReadFile).
func readOverridableFile(projectDir, overridePath, embeddedName string) ([]byte, error) {
	if projectDir != "" {
		candidate := filepath.Join(projectDir, overridePath)
		if data, err := os.ReadFile(candidate); err == nil {
			return data, nil
		}
	}
	return defaults.ReadFile(embeddedName)
}

// repositoryContextTimeout bounds per-turn prefetch, so a turn never waits
// long for the index (for example while a first build is still running).
const repositoryContextTimeout = 250 * time.Millisecond

// setupGraph opens the chronos code index, registers the T0 graph tools on
// every agent, and (with workspace.index_on_start) reconciles the workspace
// and starts a watcher in the background. It never blocks on indexing and
// never type-checks: tools answer from the stored index while the first
// reconcile runs, and wait only when no index exists yet. Any failure is
// logged as a warning and treated as non-fatal — the harness still works
// without the graph, just without the T0 navigation tools.
// setupGraph opens the code index for the workspace; the index lives under
// the project data directory (dataDir/index).
func setupGraph(ctx context.Context, cfg *config.Config, dataDir, projectDir, userDir string, agents map[string]*agent.Agent) (graph.Backend, *graph.IndexScope) {
	// Evidence and intent guidance still applies when index startup fails.
	if err := installIndexGuidance(agents); err != nil {
		fmt.Fprintf(os.Stderr, "warning: configure code index guidance: %v\n", err)
	}
	root := cfg.Workspace.Root
	if root == "" {
		root = config.WorkspaceRoot()
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "warning: create graph data dir %s: %v\n", dataDir, err)
		return nil, nil
	}

	indexOnStart := cfg.Workspace.IndexOnStart == nil || *cfg.Workspace.IndexOnStart
	var federation []graph.FederatedRoot
	for _, r := range cfg.Workspace.Indexer.FederationRoots(root) {
		federation = append(federation, graph.FederatedRoot{Name: r.Name, Root: r.Root})
	}
	var scipSources []indexer.SCIPSource
	if cfg.Workspace.Indexer.SCIPOrDefault() {
		scipSources = IndexerSCIPSources(cfg, projectDir, userDir, func(msg string) {
			fmt.Fprintf(os.Stderr, "warning: %s\n", msg)
		})
	}
	scope, err := graph.NewIndexScope(ctx, graph.IndexScopeOptions{
		Root: root, DataDir: dataDir, IndexOnStart: indexOnStart, Watch: indexOnStart,
		Federation: federation, Precise: cfg.Workspace.Indexer.PreciseOrDefault(),
		SCIP: cfg.Workspace.Indexer.SCIPOrDefault(), SCIPSources: scipSources,
		// The standard logger goes to tui.log under the TUI, stderr otherwise.
		Logf: log.Printf,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: open code index: %v\n", err)
		return nil, nil
	}
	for _, a := range agents {
		for _, def := range scope.Tools() {
			a.Tools.Register(def)
		}
		for _, def := range scope.ImpactTools() {
			a.Tools.Register(def)
		}
	}
	return scope.Live(), scope
}

// Execute prepares and runs one task through the selected agent. It is the
// shared path for blocking and streaming execution.
func (o *Orchestrator) Execute(ctx context.Context, request ExecutionRequest) (ExecutionResult, error) {
	intent, hasIntent, err := o.parseMemoryIntent(request.Message)
	if err != nil {
		return ExecutionResult{}, fmt.Errorf("parse memory intent: %w", err)
	}
	if request.VerificationMode == "" {
		request.VerificationMode = o.VerificationMode()
	}
	agentID := request.RequestedAgent
	var ppdDecision *router.PPDDecision
	var routeIntent, routeSpecialist string
	var routeMatched bool
	classification := router.ClassifyTask(request.Message)
	if agentID == "" {
		agentID = o.active
		o.recordRoute(classification, agentID)
		if o.router != nil && !o.agentLed() {
			routeIntent, routeSpecialist, routeMatched = o.router.ClassifyWithFallback(ctx, request.Message)
			if _, ok := o.agents[routeSpecialist]; !ok {
				routeMatched = false
				routeSpecialist = ""
			}
		}
		if o.routingConfig != nil {
			ppdRequest := router.PPDRequest{}
			if request.PPD != nil {
				ppdRequest = *request.PPD
			}
			ppdRequest.Kind = classification.Kind
			ppdRequest.ExplicitPPD = ppdRequest.ExplicitPPD || router.MentionsPPD(request.Message)
			if ppdRequest.FileCount == 0 && ppdRequest.PackageCount == 0 {
				ppdRequest.FileCount, ppdRequest.PackageCount = router.ReferenceBreadth(request.Message)
			}
			decision := router.NewPPDPolicy(o.routingConfig.PPD, nil).Decide(ppdRequest)
			ppdDecision = &decision
		}
	}
	a, ok := o.agents[agentID]
	if !ok || a == nil {
		return ExecutionResult{}, fmt.Errorf("agent %q not found", agentID)
	}
	contract, err := resolveTaskContract(request, agentID, o.PlanMode())
	if err != nil {
		return ExecutionResult{}, err
	}
	ctx = withTaskContract(ctx, contract)
	ctx = o.applyResolvedModel(ctx, agentID, request.Message)
	ctx = o.withThinkingPolicy(ctx, agentID, request.Message)
	if selected, _ := ctx.Value(explicitSkillKey{}).(*skills.Skill); selected != nil {
		if why := skills.CapabilityRejection(selected, effectiveCapabilityManifest(ctx, a)); why != "" {
			return ExecutionResult{}, fmt.Errorf("cannot run skill %q with agent %q: %s", selected.Name, agentID, why)
		}
	}
	sessionID := request.SessionID
	if sessionID == "" {
		sessionID = o.sessionID(agentID)
	}
	taskID := request.TaskID
	if taskID == "" {
		taskID = session.NewSessionID()
	}
	ctx = context.WithValue(ctx, taskIDKey{}, taskID)
	runIdentity := agent.RunIdentity{TaskID: taskID, RoleID: agentID, SessionID: sessionID, InvocationID: session.NewSessionID()}
	if parent, ok := agent.RunIdentityFromContext(ctx); ok {
		runIdentity.TenantID = parent.TenantID
		runIdentity.RepositoryID = parent.RepositoryID
		runIdentity.DeliveryID = parent.DeliveryID
		runIdentity.NodeID = parent.NodeID
		runIdentity.AttemptID = parent.AttemptID
		runIdentity.GoalRevision = parent.GoalRevision
		runIdentity.ArtifactSnapshot = parent.ArtifactSnapshot
		runIdentity.PolicyRevision = parent.PolicyRevision
		runIdentity.ParentInvocationID = parent.InvocationID
	}
	if authorized, ok := authorization.FromContext(ctx); ok {
		runIdentity.TenantID = authorized.TenantID
		runIdentity.RepositoryID = authorized.RepositoryID
	}
	ctx = agent.WithRunIdentity(ctx, runIdentity)
	workspaceRoot := ""
	if requestRoot, ok := builtins.WorkspaceRootFromContext(ctx); ok {
		workspaceRoot = requestRoot
	} else if o.workspace != nil {
		workspaceRoot = o.workspace.Root
	} else if o.cfg != nil {
		workspaceRoot = o.cfg.Workspace.Root
	}
	ctx = builtins.WithWorkspaceRoot(ctx, workspaceRoot)
	ctx = executionEffectContext(ctx, o.PlanMode())
	ctx = o.withRetryEvents(ctx, agentID, sessionID)
	taskRuntime, err := o.openTaskRuntime(taskID, request.TaskID != "", workspaceRoot)
	if err != nil {
		return ExecutionResult{}, err
	}
	taskRuntime.observationCtx = context.WithoutCancel(storage.WithSession(ctx, sessionID))
	taskRuntime.backgroundShells = o.backgroundShells
	longRunning, renewing := o.longRunningPolicy(ctx)
	var loopController agent.ToolLoopController
	if renewing {
		// Model/tool/time/token limits become renewable work windows owned by
		// the governor; only repair attempts and a cost ceiling stay terminal.
		taskRuntime.budget = execution.NewTaskBudget(renewableTaskLimits(taskLimits(o.cfg)), time.Now())
		ctx = withLongRunningPolicy(ctx, longRunning)
		loopController = newWindowGovernor(longRunning, taskRuntime, time.Now)
		// A new user turn authorizes another session budget window.
		if o.budget != nil && o.budget.Ratio(sessionID) >= 1 {
			o.budget.ResetSession(sessionID)
		}
	}
	ctx = withMaxTurns(ctx, agentID, request.MaxTurns, loopController)
	ctx = withTaskRuntime(ctx, taskRuntime)
	ctx = agent.WithPendingInput(ctx, agentID, request.PendingInput)
	if request.PolicyContext != nil {
		ctx = context.WithValue(ctx, executionPolicyContextKey{}, request.PolicyContext)
	}
	result := ExecutionResult{AgentID: agentID, SessionID: sessionID, TaskID: taskID, PPDDecision: ppdDecision}
	o.beginOperationalExecution(result, request.VerificationMode, taskRuntime)
	streamHandedOff := false
	defer func() {
		if !streamHandedOff {
			releaseScopedRuleState(storage.WithSession(ctx, sessionID), a)
			o.finishOperationalExecution(result, err)
		}
	}()
	collector := newContextReportCollector()
	ctx = withContextReportCollector(ctx, collector)
	result.ContextReport = o.contextReport(collector)
	if hasIntent {
		result.MemoryIntent, err = o.applyMemoryIntent(ctx, intent)
		if err != nil {
			contextSourceOmitted(ctx, ContextSourceMemory, ContextOmittedSourceError)
			result.ContextReport = o.contextReport(collector)
			return result, err
		}
		if result.MemoryIntent.Applied {
			contextSourceSelected(ctx, ContextSourceMemory, 1, 0, false)
		} else {
			contextSourceOmitted(ctx, ContextSourceMemory, result.MemoryIntent.Reason)
		}
	}
	message := request.Message
	if request.BoundedContext {
		ctx = o.turnContextFor(ctx, message, agentID, sessionID)
	} else {
		ctx, message, err = o.preparePrompt(ctx, message, agentID, sessionID)
		if err != nil {
			result.ContextReport = o.contextReport(collector)
			return result, err
		}
	}
	if !request.BoundedContext && !hasIntent {
		if hint := o.workflowHint(agentID, routeIntent, routeSpecialist, routeMatched, ppdDecision); hint != "" {
			if o.leanContext() {
				ctx = context.WithValue(ctx, routingContextKey{}, hint)
			} else {
				message = hint + "\n\n" + message
			}
		}
	}
	if !request.BoundedContext && !o.leanContext() {
		message = taskRuntime.withWorkingMemory(ctx, message)
	}
	if hasIntent && intent.Action == memory.IntentRecallPast && result.MemoryIntent.Applied {
		ctx = context.WithValue(ctx, messageKey{}, intent.Payload)
	}
	// Predictive context is part of preparation, not a blocking-only feature.
	// With the code index, task-ranked repository context replaces the older
	// symbol-summary prediction.
	prefetchTokens := 0
	if o.cfg != nil {
		prefetchTokens = o.cfg.Workspace.Indexer.PrefetchTokensOrDefault()
	}
	if tokens := prefetchTokens; !request.BoundedContext && o.graphScope != nil && tokens > 0 {
		prefetchCtx, cancel := context.WithTimeout(ctx, repositoryContextTimeout)
		preloaded, prefetchErr := o.graphScope.Prefetch(prefetchCtx, request.Message, tokens)
		cancel()
		if prefetchErr != nil {
			contextSourceOmitted(ctx, ContextSourceRepositoryContext, ContextOmittedSourceError)
		} else if preloaded != "" {
			contextSourceSelected(ctx, ContextSourceRepositoryContext, strings.Count(preloaded, "\n"), len(preloaded), false)
			if o.leanContext() {
				ctx = context.WithValue(ctx, repositoryContextKey{}, preloaded)
			} else {
				message += "\n\n" + preloaded
			}
		} else {
			contextSourceOmitted(ctx, ContextSourceRepositoryContext, ContextOmittedNotSelected)
		}
	} else if !request.BoundedContext && o.graphStore != nil && o.actBuf != nil {
		if preloaded := activation.PredictiveContext(ctx, o.graphStore, o.actBuf, message); preloaded != "" {
			contextSourceSelected(ctx, ContextSourceGraphPrediction, strings.Count(preloaded, "\n"), len(preloaded), false)
			if o.leanContext() {
				ctx = context.WithValue(ctx, repositoryContextKey{}, preloaded)
			} else {
				message += "\n\n" + preloaded
			}
		} else {
			contextSourceOmitted(ctx, ContextSourceGraphPrediction, ContextOmittedNotSelected)
		}
	}
	var taskCancel context.CancelFunc
	if o.cfg != nil && o.cfg.Repair.WallTimeSec > 0 && !renewing {
		ctx, taskCancel = context.WithTimeout(ctx, time.Duration(o.cfg.Repair.WallTimeSec)*time.Second)
	}
	if request.Mode == ExecutionStreaming {
		if o.runtimeMemory == nil {
			result.Stream, err = o.executeStreamWithRecovery(ctx, a, sessionID, message)
			if err == nil {
				result.Stream, result.Completion = o.assessStreamWithRepair(ctx, result.Stream, a, sessionID, request, classification, taskRuntime, taskCancel)
				result.Completion = o.observeOperationalCompletion(result, result.Completion)
				streamHandedOff = true
			} else if taskCancel != nil {
				taskCancel()
			}
			result.ContextReport = o.contextReport(collector)
			return result, err
		}
		streamCtx, cancel := context.WithCancel(ctx)
		result.Stream, err = o.executeStreamWithRecovery(streamCtx, a, sessionID, message)
		if err == nil {
			result.Stream, result.Completion = o.assessStreamWithRepair(streamCtx, result.Stream, a, sessionID, request, classification, taskRuntime, taskCancel)
			result.Completion = o.observeOperationalCompletion(result, result.Completion)
			streamHandedOff = true
			result.Stream = o.runtimeMemory.observeStream(streamCtx, result.Stream, request.Message, cancel)
		} else {
			cancel()
			if taskCancel != nil {
				taskCancel()
			}
			o.recordEpisode(ctx, request.Message, "", err)
		}
		result.ContextReport = o.contextReport(collector)
		return result, err
	}
	if taskCancel != nil {
		defer taskCancel()
	}
	result.Response, err = o.executeBlockingWithRecovery(ctx, a, sessionID, message)
	result.ContextReport = o.contextReport(collector)
	if err != nil {
		populateRuntimeResult(&result, taskRuntime)
		o.recordEpisode(ctx, request.Message, "", err)
		return result, err
	}
	result.Response, result.Verification, result.StopReason, err = o.repairBlocking(ctx, a, sessionID, request, classification, taskRuntime, result.Response)
	populateRuntimeResult(&result, taskRuntime)
	if err != nil {
		o.recordEpisode(ctx, request.Message, "", err)
		return result, err
	}
	decision := result.Verification
	result.Verification = decision
	if !decision.Allowed {
		if result.StopReason == execution.StopSuccess {
			result.StopReason = execution.StopVerificationFailed
		}
		err := &execution.TerminalError{Reason: result.StopReason, Err: fmt.Errorf("verification does not support successful completion")}
		o.recordEpisode(ctx, request.Message, "", err)
		return result, err
	}
	if result.Response != nil {
		o.recordEpisode(ctx, request.Message, result.Response.Content, result.Response.Err)
	}
	return result, nil
}

func (o *Orchestrator) contextReport(collector *contextReportCollector) ContextReport {
	if o.cfg != nil && !o.cfg.Session.ContextReportEnabled() {
		return ContextReport{}
	}
	return collector.report()
}

const (
	maxOutputSegments  = 3
	continuationPrompt = "Your previous response was cut off because it reached the output token limit. " +
		"If it was cut off inside a tool call, that call was discarded and never ran, so nothing from it was written: " +
		"issue it again with a smaller payload, for example by splitting large content across several smaller files that the main file imports. " +
		"Otherwise continue exactly where the text stopped without repeating it. Then continue the task until it is complete."
)

// Output-token exhaustion is a successful provider response, not a retryable
// request failure. Continue in the same durable session: the SDK has persisted
// the partial assistant message, so this neither re-submits the original user
// request nor replays committed tool calls. Bound follow-ups to prevent an
// unbounded loop when a model repeatedly exhausts its output limit.
func canContinueOutput(a *agent.Agent, sessionID string) bool {
	return a != nil && a.Storage != nil && sessionID != ""
}

func requestModelProvider(ctx context.Context, a *agent.Agent) model.Provider {
	if provider, ok := agent.ModelProviderFromContext(ctx); ok {
		return provider
	}
	return a.Model
}

// Recovery belongs to the SDK's model-request boundary. Resubmitting a chat
// would append the user message again and could repeat already committed tools.
func (o *Orchestrator) executeStreamWithRecovery(ctx context.Context, a *agent.Agent, sessionID, message string) (<-chan *model.ChatResponse, error) {
	if runtime, ok := taskRuntimeFromContext(ctx); ok {
		if err := runtime.beforeModelCall(); err != nil {
			return nil, err
		}
	}
	var stream <-chan *model.ChatResponse
	var err error
	if canContinueOutput(a, sessionID) {
		stream, err = a.ChatStreamWithSession(ctx, sessionID, message)
	} else {
		stream, err = a.ChatStream(ctx, message)
	}
	if err != nil {
		return nil, apierror.Classify(err)
	}
	if !canContinueOutput(a, sessionID) {
		return stream, nil
	}

	out := make(chan *model.ChatResponse, 64)
	go func() {
		defer close(out)
		for attempt := 0; ; attempt++ {
			maxTokens := false
			for response := range stream {
				if runtime, ok := taskRuntimeFromContext(ctx); ok && response != nil {
					if usageErr := runtime.recordModelUsage(requestModelProvider(ctx, a).Model(), response.Usage); usageErr != nil {
						out <- &model.ChatResponse{Err: usageErr}
						return
					}
				}
				isOutputLimit := response != nil && !response.Delta && response.StopReason == model.StopReasonMaxTokens
				if isOutputLimit {
					maxTokens = true
					// This terminal chunk is only terminal for the individual model
					// call. Suppress it while continuing so stream consumers do not
					// render a spurious incomplete-response error between segments.
					if attempt < maxOutputSegments-1 {
						continue
					}
				}
				select {
				case out <- response:
				case <-ctx.Done():
					return
				}
			}
			if !maxTokens || attempt >= maxOutputSegments-1 || ctx.Err() != nil {
				return
			}
			if runtime, ok := taskRuntimeFromContext(ctx); ok {
				if err := runtime.beforeModelCall(); err != nil {
					out <- &model.ChatResponse{Err: err}
					return
				}
			}
			stream, err = a.ChatStreamWithSession(ctx, sessionID, continuationPrompt)
			if err != nil {
				select {
				case out <- &model.ChatResponse{Err: apierror.Classify(err)}:
				case <-ctx.Done():
				}
				return
			}
		}
	}()
	return out, nil
}

func (o *Orchestrator) executeBlockingWithRecovery(ctx context.Context, a *agent.Agent, sessionID, message string) (*model.ChatResponse, error) {
	if runtime, ok := taskRuntimeFromContext(ctx); ok {
		if err := runtime.beforeModelCall(); err != nil {
			return nil, err
		}
	}
	var response *model.ChatResponse
	var err error
	if canContinueOutput(a, sessionID) {
		response, err = a.ChatWithSession(ctx, sessionID, message)
	} else {
		response, err = a.Chat(ctx, message)
	}
	if err != nil {
		return nil, apierror.Classify(err)
	}
	if runtime, ok := taskRuntimeFromContext(ctx); ok && response != nil {
		if err := runtime.recordModelUsage(requestModelProvider(ctx, a).Model(), response.Usage); err != nil {
			return response, err
		}
	}
	if !canContinueOutput(a, sessionID) {
		return response, nil
	}

	for attempt := 0; response != nil && response.StopReason == model.StopReasonMaxTokens && attempt < maxOutputSegments-1; attempt++ {
		partial := response.Content
		if runtime, ok := taskRuntimeFromContext(ctx); ok {
			if err := runtime.beforeModelCall(); err != nil {
				return response, err
			}
		}
		response, err = a.ChatWithSession(ctx, sessionID, continuationPrompt)
		if err != nil {
			return nil, apierror.Classify(err)
		}
		if response != nil {
			if runtime, ok := taskRuntimeFromContext(ctx); ok {
				if err := runtime.recordModelUsage(requestModelProvider(ctx, a).Model(), response.Usage); err != nil {
					return response, err
				}
			}
			response.Content = partial + response.Content
		}
	}
	return response, nil
}

func (o *Orchestrator) applyMemoryIntent(ctx context.Context, intent memory.Intent) (*memory.IntentResult, error) {
	result := &memory.IntentResult{Action: intent.Action, Category: intent.Category, RecordID: intent.RecordID}
	if o.cfg == nil || o.cfg.Memory.AgentManaged || !o.cfg.Memory.AutoExtract {
		result.Reason = "auto_extract_disabled"
		return result, nil
	}
	if o.memory == nil {
		result.Reason = "memory_disabled"
		return result, nil
	}

	tenantStore := o.memory.ForContext(ctx)
	switch intent.Action {
	case memory.IntentRemember:
		record, err := tenantStore.Add(intent.Category, intent.Payload)
		if err != nil {
			return result, fmt.Errorf("apply remember intent: %w", err)
		}
		result.RecordID = record.ID
	case memory.IntentForget:
		if err := tenantStore.Forget(intent.RecordID); err != nil {
			return result, fmt.Errorf("apply forget intent for %q: %w", intent.RecordID, err)
		}
	case memory.IntentRecallPast:
	default:
		return result, fmt.Errorf("apply memory intent: unsupported action %q", intent.Action)
	}
	result.Applied = true
	return result, nil
}

// VerificationMode returns the configured verification completion policy.
func (o *Orchestrator) VerificationMode() verification.Mode {
	if o.cfg == nil || o.cfg.Verification.Mode == "" {
		return verification.ModeReport
	}
	return o.cfg.Verification.Mode
}

// assessStreamWithRepair preserves streaming content across bounded repair
// continuations and publishes exactly one authoritative terminal completion.
func (o *Orchestrator) assessStreamWithRepair(ctx context.Context, stream <-chan *model.ChatResponse, a *agent.Agent, sessionID string, request ExecutionRequest, classification router.Classification, runtime *taskRuntime, cancel context.CancelFunc) (<-chan *model.ChatResponse, <-chan ExecutionCompletion) {
	assessed := make(chan *model.ChatResponse)
	completed := make(chan ExecutionCompletion, 1)
	go func() {
		defer close(assessed)
		defer close(completed)
		if cancel != nil {
			defer cancel()
		}
		seen := make(map[string]struct{})
		paused := false
		gate := &completionGate{}
		// finalText is the text after the last tool round: the message the
		// model ends its turn with. stop is the last terminal stop reason.
		var finalText strings.Builder
		var stop model.StopReason
		var held []*model.ChatResponse
		flushHeld := func() {
			for _, chunk := range held {
				select {
				case assessed <- chunk:
				case <-ctx.Done():
				}
			}
			held = nil
		}
		complete := func(decision verification.Decision, reason execution.StopReason, err error) {
			releaseScopedRuleState(storage.WithSession(ctx, sessionID), a)
			flushHeld()
			result := ExecutionResult{Verification: decision, StopReason: reason}
			populateRuntimeResult(&result, runtime)
			completed <- ExecutionCompletion{
				Verification: result.Verification, Budget: result.Budget, StopReason: result.StopReason,
				ChangedPaths: result.ChangedPaths, EvidenceIDs: result.EvidenceIDs,
				Usage: result.Usage, CostMicrodollars: result.CostMicrodollars, Err: err,
			}
		}
		reportNote := func(decision verification.Decision) {
			if decision.Allowed && decision.Disagreement {
				flushHeld()
				select {
				case assessed <- &model.ChatResponse{Role: model.RoleAssistant, Content: unverifiedCompletionNote(decision), Delta: true}:
				case <-ctx.Done():
				}
			}
		}
		for {
			select {
			case <-ctx.Done():
				complete(verification.Decision{}, execution.StopReasonForError(ctx.Err()), ctx.Err())
				return
			case response, ok := <-stream:
				if !ok {
					if stop == model.StopReasonFilter || paused {
						decision := assessRuntimeVerification(request, classification, runtime)
						reason := execution.StopContentFiltered
						if paused {
							reason = pausedStopReason(ctx)
						}
						complete(decision, reason, nil)
						return
					}
					if request.DisableRepair || !continuationAllowed(ctx, finalText.String()) {
						decision := assessRuntimeVerification(request, classification, runtime)
						if decision.Allowed {
							reportNote(decision)
							complete(decision, execution.StopSuccess, nil)
						} else {
							terminal := &execution.TerminalError{Reason: execution.StopVerificationFailed, Err: fmt.Errorf("verification does not support successful completion")}
							select {
							case assessed <- &model.ChatResponse{Err: terminal}:
							case <-ctx.Done():
							}
							complete(decision, execution.StopVerificationFailed, terminal)
						}
						return
					}
					if !paused {
						if nudge := o.completionNudge(ctx, a, sessionID, gate, stop, finalText.String(), runtime.toolCallCount()); nudge != "" {
							if o.leanContext() {
								held = nil
							}
							next, err := o.executeStreamWithRecovery(ctx, a, sessionID, nudge)
							if err != nil {
								assessed <- &model.ChatResponse{Err: err}
								complete(verification.Decision{}, execution.StopReasonForError(err), err)
								return
							}
							select {
							case assessed <- &model.ChatResponse{Role: model.RoleAssistant, Content: streamRepairSeparator(o.leanContext()), Delta: true}:
							case <-ctx.Done():
							}
							stream = next
							finalText.Reset()
							stop = ""
							continue
						}
					}
					decision := assessRuntimeVerification(request, classification, runtime)
					if stop == model.StopReasonFilter {
						// A refusal is not a completed task, whatever text
						// arrived before it.
						complete(decision, execution.StopContentFiltered, nil)
						return
					}
					if paused {
						// The governor paused for lack of progress; a repair
						// prompt would resume the loop the user must steer.
						complete(decision, pausedStopReason(ctx), nil)
						return
					}
					if !decision.Disagreement || o.reportOnlyPending(request, decision) {
						reportNote(decision)
						complete(decision, execution.StopSuccess, nil)
						return
					}
					fingerprint := verificationFailureFingerprint(decision)
					if _, repeated := seen[fingerprint]; repeated {
						if decision.Allowed {
							reportNote(decision)
							complete(decision, execution.StopSuccess, nil)
							return
						}
						reason := execution.StopRepeatedFailure
						completionErr := error(nil)
						if request.VerificationMode == verification.ModeEnforce {
							completionErr = &execution.TerminalError{Reason: reason, Err: fmt.Errorf("verification does not support successful completion")}
							assessed <- &model.ChatResponse{Err: completionErr}
						}
						complete(decision, reason, completionErr)
						return
					}
					seen[fingerprint] = struct{}{}
					if err := runtime.budget.ConsumeRepairAttempt(); err != nil {
						if request.VerificationMode != verification.ModeEnforce {
							flushHeld()
							// Report mode is advisory: finish with the gaps
							// listed instead of failing a completed turn.
							select {
							case assessed <- &model.ChatResponse{Role: model.RoleAssistant, Content: unverifiedCompletionNote(decision), Delta: true}:
							case <-ctx.Done():
							}
							complete(decision, execution.StopSuccess, nil)
							return
						}
						terminal := &execution.TerminalError{Reason: execution.StopBudgetExhausted, Err: err}
						assessed <- &model.ChatResponse{Err: terminal}
						complete(decision, execution.StopBudgetExhausted, terminal)
						return
					}
					var err error
					if o.leanContext() {
						held = nil
						finalText.Reset()
					}
					stream, err = o.executeStreamWithRecovery(ctx, a, sessionID, buildRepairPrompt(decision, runtime))
					if err != nil {
						assessed <- &model.ChatResponse{Err: err}
						complete(decision, execution.StopReasonForError(err), err)
						return
					}
					continue
				}
				if response != nil && response.Err != nil {
					classified := *response
					classified.Err = apierror.Classify(response.Err)
					response = &classified
				}
				if response != nil && !response.Delta && response.StopReason == model.StopReasonPaused {
					paused = true
				}
				if response != nil {
					switch {
					case len(response.ToolCalls) > 0:
						flushHeld()
						finalText.Reset()
					case response.Delta:
						finalText.WriteString(response.Content)
					default:
						stop = response.StopReason
					}
				}
				if o.leanContext() && response != nil && response.Err == nil && len(response.ToolCalls) == 0 {
					held = append(held, response)
					continue
				}
				select {
				case assessed <- response:
				case <-ctx.Done():
					return
				}
				if response != nil && response.Err != nil {
					complete(verification.Decision{}, execution.StopReasonForError(response.Err), response.Err)
					return
				}
			}
		}
	}()
	return assessed, completed
}

func assessRuntimeVerification(request ExecutionRequest, classification router.Classification, runtime *taskRuntime) verification.Decision {
	events := append([]execution.Event(nil), request.VerificationEvents...)
	for i := range events {
		if events[i].Provenance == "" {
			events[i].Provenance = execution.ProvenanceTrustedAdapter
		}
	}
	changedPaths := make([]string, 0)
	if runtime != nil {
		if state, err := runtime.snapshot(); err == nil {
			events = append(events, state.Events...)
			for _, write := range state.Writes {
				if len(write.Paths) == 0 {
					changedPaths = append(changedPaths, ".")
				} else {
					changedPaths = append(changedPaths, write.Paths...)
				}
			}
		} else {
			return verification.Decision{Allowed: request.VerificationMode == verification.ModeReport, Disagreement: true, Obligations: []verification.Obligation{{ID: "source-freshness-unavailable", Kind: verification.KindDiagnostics, Paths: []string{"."}, Status: verification.StatusFailed}}}
		}
	}
	obligations := append([]verification.Obligation(nil), request.VerificationObligations...)
	derived, err := scopedCheckObligations(runtime, string(classification.Kind), changedPaths)
	if err != nil {
		return verification.Decision{Allowed: request.VerificationMode == verification.ModeReport, Disagreement: true, Obligations: []verification.Obligation{{ID: "check-selection-unavailable", Kind: verification.KindDiagnostics, Paths: []string{"."}, Status: verification.StatusFailed}}}
	}
	obligations = append(obligations, derived...)
	if runtime != nil {
		obligations = append(obligations, runtime.pendingBackgroundObligations()...)
	}
	if runtime != nil && runtime.refusesShell != nil {
		// A check the security policy refuses can never produce evidence;
		// requiring it only sends the model into a refused command.
		obligations = slices.DeleteFunc(obligations, func(o verification.Obligation) bool {
			return obligationRefused(o, runtime.refusesShell)
		})
	}
	return verification.Assess(request.VerificationMode, true, obligations, events)
}

func gitRoot(root string) string {
	for dir := root; dir != ""; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	return ""
}

// Chat preserves the blocking public API while delegating to Execute.
func (o *Orchestrator) Chat(ctx context.Context, message string) (*model.ChatResponse, error) {
	result, err := o.Execute(ctx, ExecutionRequest{Message: message})
	if err != nil {
		return nil, err
	}
	return result.Response, nil
}

// ChatStream preserves the streaming public API while delegating to Execute.
func (o *Orchestrator) ChatStream(ctx context.Context, message string) (<-chan *model.ChatResponse, error) {
	result, err := o.Execute(ctx, ExecutionRequest{Message: message, Mode: ExecutionStreaming})
	if err != nil {
		return nil, err
	}
	return result.Stream, nil
}

func (o *Orchestrator) preparePrompt(ctx context.Context, message, agentID, sessionID string) (context.Context, string, error) {
	ctx = o.turnContextFor(ctx, message, agentID, sessionID)
	if o.PlanMode() {
		message = planModePrompt + "\n\n" + message
	}
	if o.hookRunner == nil || o.cfg == nil || len(o.cfg.Hooks.UserPromptSubmit) == 0 {
		return ctx, message, nil
	}

	var output []string
	vars := map[string]any{
		"user_message": message,
		"session_id":   storage.SessionFromContext(ctx),
		"agent_id":     agentID,
		"task_id":      TaskIDFromContext(ctx),
	}
	for _, hook := range o.cfg.Hooks.UserPromptSubmit {
		result, err := o.hookRunner.Run(ctx, hook, vars)
		o.hookActivity.record("user_prompt_submit", hook.Name, err != nil)
		if err != nil {
			contextSourceOmitted(ctx, ContextSourceUserHook, ContextOmittedSourceError)
			return ctx, message, fmt.Errorf("user-prompt hook %q: %w", hook.Name, err)
		}
		if text := strings.Join(result.Stdout.Lines, "\n"); text != "" {
			output = append(output, hook.Name+":\n"+text)
		}
	}
	contextBlock := security.Summarize(security.CapturedOutput{Lines: output}, userHookPromptContextTokens)
	if contextBlock != "" {
		contextSourceSelected(ctx, ContextSourceUserHook, len(output), len(contextBlock), len(strings.Join(output, "\n")) > len(contextBlock))
		message += "\n\n<user_hook_context>\n" + contextBlock + "\n</user_hook_context>"
	} else {
		contextSourceOmitted(ctx, ContextSourceUserHook, ContextOmittedNotSelected)
	}
	return ctx, message, nil
}

// turnContext gives every execution path the same per-turn inputs for dynamic
// context pins and session-scoped runtime features.
func (o *Orchestrator) turnContext(ctx context.Context, message string) context.Context {
	return o.turnContextFor(ctx, message, o.active, o.CurrentSessionID())
}

func (o *Orchestrator) turnContextFor(ctx context.Context, message, agentID, sessionID string) context.Context {
	ctx = withTurnInput(ctx, message)
	maxModelCalls := 0
	if o.cfg != nil {
		maxModelCalls = o.cfg.Session.MaxModelCallsPerTurn
	}
	ctx = withSubagentTurnState(ctx, maxModelCalls, agentID)
	if sessionID != "" {
		ctx = storage.WithSession(ctx, sessionID)
	}
	return ctx
}

func selectPrimaryAgent(agents map[string]*agent.Agent, order []string) string {
	for _, id := range []string{DefaultPrimaryAgentID, "coder"} {
		if _, ok := agents[id]; ok {
			return id
		}
	}
	if len(order) > 0 {
		return order[0]
	}
	return ""
}

func (o *Orchestrator) agentLed() bool {
	return o.cfg != nil && o.cfg.Router.AgentLed
}

// Shadow decisions remain observable, but a classifier or file count is not
// a request to delegate. Keep explicit and operator-enforced planning intact.
func (o *Orchestrator) workflowHint(agentID, intent, specialist string, matched bool, ppd *router.PPDDecision) string {
	if o.agentLed() {
		matched = false
		if ppd == nil || (ppd.Action != router.PPDActionDelegate && ppd.Reason != "explicit_ppd") {
			return ""
		}
	}
	if active := o.agents[agentID]; active != nil && matched {
		matched = false
		for _, child := range active.SubAgents {
			if child != nil && child.ID == specialist {
				matched = true
				break
			}
		}
	}
	return formatRoutingHint(agentID, intent, specialist, matched, ppd)
}

func formatRoutingHint(agentID, intent, specialist string, matched bool, ppd *router.PPDDecision) string {
	// The complexity classification and implementation path stay internal
	// (routing, model choice, telemetry). Shown to the model they anchored
	// effort: "complexity=low suggested_plan=skip" was attached to a
	// multi-system cloud migration as readily as to a yes/no question.
	var parts []string
	if matched && specialist != "" && specialist != agentID {
		parts = append(parts, fmt.Sprintf("Routing hint: intent=%s specialist=%s. You remain %s; spawn_subagent %s if that specialist loop is needed.", intent, specialist, agentID, specialist))
	}
	if ppd != nil && ppd.Action != router.PPDActionBypass && agentID != ppdPlannerAgent {
		if ppd.Action == router.PPDActionDelegate || ppd.Reason == "explicit_ppd" {
			parts = append(parts, ppdLoopDirective)
		} else {
			parts = append(parts, "PPD hint: this request spans several files or packages. If it needs a dependency-ordered plan, plan the next few verifiable steps (optionally delegate to a dynamic subagent) and track them with update_plan; retain ownership of implementation and verification.")
		}
	}
	return strings.Join(parts, "\n")
}

// ppdPlannerAgent plans PPD frontiers for the primary agent.
const ppdPlannerAgent = "planner"

// ppdLoopDirective turns a delegated or explicit PPD request into a rolling
// plan run by the primary agent: plan a short frontier, verify each item, then
// re-plan.
const ppdLoopDirective = "PPD requested: run this as a rolling plan. " +
	"1. Plan the next frontier only (optionally delegate a focused planning pass): at most 6 steps, each with target paths and one verification command with its expected result. " +
	"2. Record those steps with update_plan, putting each step's verification command in its item. " +
	"3. Work one item at a time; mark an item completed only after its verification command passed. Independent items with disjoint files may go to parallel task-specific subagents. " +
	"4. When the frontier is done, a verification fails three times, or evidence contradicts the plan, re-plan using the results and the remaining goal. " +
	"5. Finish only when the original request is satisfied and verified."

// Route classifies message via the T0 intent router, falling back to the T1
// cheap-model classifier when configured (PRD P2-006), and returns the
// specialist the classifier would pick. Execute keeps the active Chronos
// Code conversation unless the caller requested an agent or PPD delegates.
// Model routing is applied by Execute after the final agent is known; Route is
// classification-only and never mutates an agent's configured model.
func (o *Orchestrator) Route(ctx context.Context, message string) (agentID string, matched bool) {
	if o.router == nil {
		return o.active, false
	}
	_, agentID, matched = o.router.ClassifyWithFallback(ctx, message)
	if _, ok := o.agents[agentID]; !ok {
		return o.active, false
	}
	if !matched {
		agentID = o.active
	}
	return agentID, matched
}

type requestRouting struct {
	AgentID        string
	Classification router.Classification
	Provider       string
	Model          string
}

type requestRoutingKey struct{}

func requestRoutingFromContext(ctx context.Context) (requestRouting, bool) {
	routing, ok := ctx.Value(requestRoutingKey{}).(requestRouting)
	return routing, ok
}

func (o *Orchestrator) applyResolvedModel(ctx context.Context, agentID, message string) context.Context {
	if agent.ModelProvider(ctx, nil) != nil {
		return ctx
	}
	classification := router.ClassifyTask(message)
	o.routingMu.Lock()
	var selected model.Provider
	if a := o.agents[agentID]; a != nil {
		selected = a.Model
	}
	o.routingMu.Unlock()
	if routed := o.routedProvider(ctx, agentID, classification); routed != nil {
		selected = routed
	}
	if selected == nil {
		return ctx
	}
	o.recordResolvedModel(agentID, selected.Name(), selected.Model())
	ctx = agent.WithModelProvider(ctx, selected)
	return context.WithValue(ctx, requestRoutingKey{}, requestRouting{
		AgentID: agentID, Classification: classification, Provider: selected.Name(), Model: selected.Model(),
	})
}

// routedProvider returns the provider the routing table selects for agentID
// and classification, or nil to keep the agent's selected model: no routing,
// an explicit model override, or a route whose provider has no credential.
func (o *Orchestrator) routedProvider(ctx context.Context, agentID string, classification router.Classification) model.Provider {
	o.routingMu.Lock()
	routingConfig := o.routingConfig
	overridden := o.modelOverrides[agentID]
	var selected model.Provider
	if a := o.agents[agentID]; a != nil {
		selected = a.Model
	}
	o.routingMu.Unlock()
	if routingConfig == nil || overridden || o.cfg.AgentModelPinned(agentID) {
		return nil
	}
	spec, ok := routingConfig.ResolveModelForRole(agentID, classification.Complexity, classification.Kind)
	if !ok {
		return nil
	}
	// A bundled route must not send an authorized agent to a provider for
	// which no credential can be resolved.
	if o.cfg != nil && selected != nil && auth.CanonicalProvider(spec.Provider) != auth.CanonicalProvider(selected.Name()) &&
		resolveModelConfig(ctx, o.cfg, auth.NewStore(), agentID, spec.Provider, spec.Model).APIKey == "" {
		return nil
	}
	provider, err := o.cachedRoutedProvider(ctx, agentID, spec.Provider, spec.Model)
	if err != nil {
		return nil
	}
	return provider
}

type routedProviderKey struct {
	agentID, provider, model string
}

type routedProviderEntry struct {
	config   agent.ModelConfig
	provider model.Provider
}

// cachedRoutedProvider returns the provider built for an earlier routed
// request to the same agent, provider, and model, so each request does not
// open a new connection. An entry is reused only while its resolved config,
// credential included, is unchanged, so a refreshed token or edited setting
// rebuilds it; /login, /logout, and /model also clear the cache.
func (o *Orchestrator) cachedRoutedProvider(ctx context.Context, agentID, provider, modelID string) (model.Provider, error) {
	provider = auth.CanonicalProvider(provider)
	mc := resolveModelConfig(ctx, o.cfg, auth.NewStore(), agentID, provider, modelID)
	key := routedProviderKey{agentID: agentID, provider: provider, model: modelID}
	o.routedProvidersMu.Lock()
	defer o.routedProvidersMu.Unlock()
	if entry, ok := o.routedProviders[key]; ok && entry.config == mc {
		return entry.provider, nil
	}
	p, err := o.buildFromModelConfig(provider, modelID, mc)
	if err != nil {
		return nil, err
	}
	if o.routedProviders == nil {
		o.routedProviders = make(map[routedProviderKey]routedProviderEntry)
	}
	o.routedProviders[key] = routedProviderEntry{config: mc, provider: p}
	return p, nil
}

// clearRoutedProviders drops every cached routed provider after a credential
// or model change.
func (o *Orchestrator) clearRoutedProviders() {
	o.routedProvidersMu.Lock()
	o.routedProviders = nil
	o.routedProvidersMu.Unlock()
}

// routeSubagent selects a delegated role's model from its task, as the
// top-level agent's model is selected from the user's message. A role whose
// model the user or project configured explicitly keeps it.
func (o *Orchestrator) routeSubagent(ctx context.Context, roleID, task string) model.Provider {
	return o.routedProvider(ctx, roleID, router.ClassifyTask(task))
}

// SetDirectoryApprovalHandler installs the interactive handler asked when a
// tool call touches a directory outside the configured policy roots. Grants
// last for this process only; nil keeps such calls denied. Yolo mode does not
// bypass this prompt.
func (o *Orchestrator) SetDirectoryApprovalHandler(handler security.DirectoryApprovalFunc) {
	if o.policy != nil {
		o.policy.SetDirectoryApproval(handler)
	}
}

// AddSessionDirectory grants dir for the rest of this session (user-initiated,
// e.g. /add-dir). Denied paths still apply.
func (o *Orchestrator) AddSessionDirectory(dir string, access security.DirectoryAccess) (string, error) {
	if o.policy == nil {
		return "", fmt.Errorf("security policy is not configured")
	}
	return o.policy.AddSessionDirectory(dir, access)
}

// SessionDirectories lists directories granted for this session.
func (o *Orchestrator) SessionDirectories() []string {
	if o.policy == nil {
		return nil
	}
	return o.policy.SessionDirectories()
}

// SetApprovalHandler installs handler behind the policy checker on every agent
// registry. Replacing the human handler never replaces policy enforcement.
func (o *Orchestrator) SetApprovalHandler(handler tool.ApprovalFunc) {
	for _, a := range o.agents {
		a.Tools.SetApprovalHandler(func(ctx context.Context, toolName string, args map[string]any) (bool, error) {
			// Questions have no filesystem or external effects and handle input themselves.
			if toolName == AskUserQuestionToolName {
				return true, nil
			}
			// LayerTools are host-bound memory operations, not arbitrary file IO.
			// Preserve their allow policy after generic permission normalization;
			// the registry still enforces explicit denials and handlers enforce
			// scope isolation, semantic opt-in and explicit org publication.
			if o.runtimeMemory != nil && o.runtimeMemory.layers && isLayerMemoryTool(toolName) {
				return true, nil
			}
			switch o.permissionChecker.CheckContext(ctx, toolName, args, o.permissionYolo.Load()) {
			case security.Auto:
				return true, nil
			case security.Deny:
				o.auditPermissionDenial(ctx, toolName, args)
				return false, nil
			case security.Confirm:
				if o.permissionSkip.Load() {
					return true, nil
				}
				// Notes are the agent's own files outside the workspace; the
				// handler still refuses delegated, scratch and plan-mode writes.
				if o.runtimeMemory != nil && o.runtimeMemory.managed && (toolName == "memory_read" || toolName == "memory_write" && !o.runtimeMemory.confirmWrites) {
					return true, nil
				}
				if handler == nil {
					return false, nil
				}
				return handler(ctx, toolName, args)
			default:
				return false, nil
			}
		})
	}
}

// normalizeToolPermissions ensures every executable tool call reaches the
// policy-aware approval handler. It runs once at startup after registration.
func normalizeToolPermissions(agents map[string]*agent.Agent) {
	for _, a := range agents {
		for _, def := range a.Tools.List() {
			if def.Permission == tool.PermDeny {
				continue
			}
			normalized := *def
			normalized.Permission = tool.PermRequireApproval
			a.Tools.Register(&normalized)
		}
	}
}

func (o *Orchestrator) auditPermissionDenial(ctx context.Context, toolName string, args map[string]any) {
	if o.store == nil {
		return
	}
	_ = o.store.AppendAuditLog(ctx, &storage.AuditLog{
		ID:        session.NewSessionID(),
		SessionID: storage.SessionFromContext(ctx),
		Actor:     "permission-policy",
		Action:    "block",
		Resource:  toolName,
		Detail:    map[string]any{"args": args},
		CreatedAt: time.Now(),
	})
}

// SetPermissionMode applies mode to every agent registry. Auto-approve is
// implemented by the policy checker while registries remain in prompt mode,
// so hard denials and explicit confirmations cannot bypass the checker.
func (o *Orchestrator) SetPermissionMode(mode string) error {
	if mode == "" {
		return nil
	}
	parsed, err := tool.ParsePermissionMode(mode)
	if err != nil {
		return err
	}
	registryMode := parsed
	yolo := false
	if parsed == tool.PermissionModeAutoApprove {
		registryMode = tool.PermissionModePrompt
		yolo = true
	}
	o.permissionYolo.Store(yolo)
	for _, a := range o.agents {
		if err := a.Tools.SetPermissionMode(registryMode); err != nil {
			return fmt.Errorf("set permission mode for agent %q: %w", a.ID, err)
		}
	}
	return nil
}

// PermissionModeSkip labels a session started with
// --dangerously-skip-permissions.
const PermissionModeSkip = "skip_permissions"

// SetSkipPermissions approves every tool call that would otherwise ask for
// confirmation. Policy denials (never-allow commands, paths outside the
// workspace) and plan mode still apply.
func (o *Orchestrator) SetSkipPermissions(enabled bool) {
	o.permissionSkip.Store(enabled)
}

func (o *Orchestrator) SwitchAgent(id string) error {
	if _, ok := o.agents[id]; !ok {
		return fmt.Errorf("agent %q not found (available: %v)", id, o.order)
	}
	o.active = id
	return nil
}

func (o *Orchestrator) ActiveAgent() *agent.Agent {
	return o.agents[o.active]
}

// ActiveModelInfo returns the active agent's current provider name and
// model ID (model.Provider.Name()/Model()), for TUI display (e.g. the
// header bar and /model command) — it reflects whatever SwitchModel last
// set, not just the YAML the agent was originally built from.
func (o *Orchestrator) ActiveModelInfo() (provider, modelID string) {
	a := o.ActiveAgent()
	if a == nil || a.Model == nil {
		return "", ""
	}
	return a.Model.Name(), a.Model.Model()
}

type resolvedModel struct{ provider, model string }

func (o *Orchestrator) recordResolvedModel(agentID, provider, modelID string) {
	o.lastExecMu.Lock()
	defer o.lastExecMu.Unlock()
	if o.lastExecModels == nil {
		o.lastExecModels = make(map[string]resolvedModel)
	}
	o.lastExecModels[agentID] = resolvedModel{provider: provider, model: modelID}
}

// EffectiveModelInfo returns the provider/model that served the active
// agent's most recent request after request-time routing (routing.yaml may
// send it to a different model than the configured one). Before the first
// request, or after /model, it is the configured model.
func (o *Orchestrator) EffectiveModelInfo() (provider, modelID string) {
	o.lastExecMu.Lock()
	resolved, ok := o.lastExecModels[o.active]
	o.lastExecMu.Unlock()
	if ok {
		return resolved.provider, resolved.model
	}
	return o.ActiveModelInfo()
}

// AgentModelInfo returns the configured provider/model for a given agent ID
// (typically a pre-registered subagent spawned via spawn_subagent), for
// display alongside its activity in the status bar. ok is false if no such
// agent is registered or it has no model configured.
func (o *Orchestrator) AgentModelInfo(agentID string) (provider, modelID string, ok bool) {
	a, exists := o.agents[agentID]
	if !exists || a.Model == nil {
		return "", "", false
	}
	return a.Model.Name(), a.Model.Model(), true
}

// SwitchModel updates the shared session model, including registered and nested
// roles. A specialist with its own explicit YAML model remains independent.
func (o *Orchestrator) SwitchModel(ctx context.Context, provider, modelID string) error {
	id := o.active
	if o.agents[id] == nil {
		return fmt.Errorf("no active agent")
	}
	shared := id == o.primary || !o.cfg.AgentModelPinned(id)
	if shared && o.primary != "" {
		id = o.primary
	}
	p, err := o.buildModelProvider(ctx, id, provider, modelID)
	if err != nil {
		return err
	}
	o.clearRoutedProviders()
	o.routingMu.Lock()
	defer o.routingMu.Unlock()
	o.lastExecMu.Lock()
	defer o.lastExecMu.Unlock()
	if o.modelOverrides == nil {
		o.modelOverrides = make(map[string]bool)
	}
	for role, a := range o.agents {
		if a == nil || role != id && (!shared || o.cfg.AgentModelPinned(role)) {
			continue
		}
		a.Model = p
		o.roleModels.set(role, p)
		o.modelOverrides[role] = true
		delete(o.lastExecModels, role)
	}
	return nil
}

func (o *Orchestrator) buildModelProvider(ctx context.Context, agentID, provider, modelID string) (model.Provider, error) {
	provider = auth.CanonicalProvider(provider)
	return o.buildFromModelConfig(provider, modelID, resolveModelConfig(ctx, o.cfg, auth.NewStore(), agentID, provider, modelID))
}

func (o *Orchestrator) buildFromModelConfig(provider, modelID string, mc agent.ModelConfig) (model.Provider, error) {
	buildProvider := o.buildProvider
	if buildProvider == nil {
		buildProvider = agent.BuildProvider
	}
	p, err := buildProvider(mc)
	if err != nil {
		return nil, fmt.Errorf("build provider for %s/%s: %w", provider, modelID, err)
	}
	return p, nil
}

func thinkingBudgetForEffort(effort string) int {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "low":
		return 1024
	case "high":
		return 10000
	case "xhigh":
		return 16000
	case "max":
		return 32000
	default:
		return 4096
	}
}

func nativeThinkingUnsupported(a *agent.Agent) bool {
	if a == nil || a.Model == nil {
		return false
	}
	switch strings.ToLower(a.Model.Name()) {
	case "gemini", "google":
		return a.Tools != nil && len(a.Tools.List()) > 0
	default:
		return false
	}
}

// ThinkingLevel reports the active agent's native thinking effort
// ("off", "low", "medium", or "high").
func (o *Orchestrator) ThinkingLevel() string {
	o.routingMu.Lock()
	defer o.routingMu.Unlock()
	a := o.ActiveAgent()
	if o.adaptiveThinking && a != nil && !nativeThinkingUnsupported(a) {
		return "auto"
	}
	if a == nil || !a.ReasoningConfig.Enabled {
		return "off"
	}
	effort := strings.ToLower(strings.TrimSpace(a.ReasoningConfig.Effort))
	switch effort {
	case "low", "medium", "high", "xhigh", "max":
		return effort
	default:
		return "medium"
	}
}

// SetThinking enables or disables provider-native thinking on every loaded
// agent. level is auto, off, low, medium, high, xhigh, or max. off keeps each
// agent's current effort, which still bounds output on providers that apply
// effort without thinking (Anthropic). Gemini agents that have tools
// are skipped because Chronos cannot yet preserve their signed thought
// blocks across tool rounds.
func (o *Orchestrator) SetThinking(level string) error {
	o.routingMu.Lock()
	defer o.routingMu.Unlock()
	level = strings.ToLower(strings.TrimSpace(level))
	var cfg model.ReasoningConfig
	off := false
	switch level {
	case "auto":
		if err := o.validateThinkingPolicy(); err != nil {
			return err
		}
		o.adaptiveThinking = true
		return nil
	case "off", "none", "false", "0":
		off = true
	case "low", "medium", "high", "xhigh", "max":
		cfg = model.ReasoningConfig{
			Enabled:      true,
			Effort:       level,
			BudgetTokens: thinkingBudgetForEffort(level),
			Summary:      true,
		}
	default:
		return fmt.Errorf("thinking level %q is invalid (want auto, off, low, medium, high, xhigh, or max)", level)
	}

	o.adaptiveThinking = false
	skipped := 0
	for _, a := range o.agents {
		if a == nil {
			continue
		}
		if cfg.Enabled && nativeThinkingUnsupported(a) {
			skipped++
			continue
		}
		if off {
			a.ReasoningConfig = model.ReasoningConfig{Effort: a.ReasoningConfig.Effort}
			continue
		}
		a.ReasoningConfig = cfg
	}
	if cfg.Enabled && skipped > 0 && skipped == len(o.agents) {
		return fmt.Errorf("native thinking with tools is not supported for the loaded gemini agents")
	}
	return nil
}

// Login stores an API-key credential for provider and immediately rebuilds
// every loaded agent using that provider so the credential takes effect
// without restarting the session.
func (o *Orchestrator) Login(ctx context.Context, provider, apiKey string) error {
	provider = auth.CanonicalProvider(provider)
	if err := auth.LoginAPIKey(auth.NewStore(), provider, apiKey); err != nil {
		return err
	}
	return o.rebuildProviderAgents(ctx, provider)
}

// RememberAzureDeployment saves a TUI selection only for a login-managed
// resource. Never change a stored login for a YAML or environment endpoint.
func (o *Orchestrator) RememberAzureDeployment(deployment string) error {
	if o.cfg.AgentModelPinned(o.active) || o.cfg.AgentModelPinned(o.primary) || os.Getenv("AZURE_OPENAI_ENDPOINT") != "" || os.Getenv("AZURE_OPENAI_BASE_URL") != "" {
		return nil
	}
	return auth.RememberAzureDeployment(auth.NewStore(), deployment)
}

// LoginAzure stores an Azure OpenAI API key with its resource settings and
// rebuilds every loaded Azure agent. A non-empty deployment also becomes
// the active model, as if chosen with /model azure <deployment>.
func (o *Orchestrator) LoginAzure(ctx context.Context, apiKey string, settings auth.AzureSettings) error {
	if err := auth.LoginAzure(auth.NewStore(), apiKey, settings); err != nil {
		return err
	}
	if err := o.rebuildProviderAgents(ctx, "azure"); err != nil {
		return err
	}
	if settings.Deployment == "" {
		return nil
	}
	return o.SwitchModel(ctx, "azure", settings.Deployment)
}

func (o *Orchestrator) rebuildProviderAgents(ctx context.Context, provider string) error {
	o.clearRoutedProviders()
	for agentID, configured := range o.agents {
		if configured == nil || configured.Model == nil || auth.CanonicalProvider(configured.Model.Name()) != provider {
			continue
		}
		modelID := configured.Model.Model()
		source := agentID
		if o.primary != "" && !o.cfg.AgentModelPinned(agentID) {
			source = o.primary
		}
		p, err := o.buildModelProvider(ctx, source, provider, modelID)
		if err != nil {
			return err
		}
		o.routingMu.Lock()
		configured.Model = p
		o.roleModels.set(agentID, p)
		o.routingMu.Unlock()
	}
	return nil
}

// LoginOAuth runs a bring-your-own-IdP OAuth Authorization Code + PKCE flow
// (internal/auth.LoginPKCE). chronos-code has no built-in "Sign in with
// Anthropic/OpenAI" client of its own — every endpoint and client_id must
// be supplied by the caller, so this only works for an enterprise's own IdP
// app registration or one the user has already set up. onPromptURL is
// called with the authorization URL to show the user (e.g. print it in the
// TUI); LoginOAuth also always attempts to open it in the system browser.
func (o *Orchestrator) LoginOAuth(ctx context.Context, cfg auth.ProviderOAuthConfig, onPromptURL func(string)) error {
	if err := auth.LoginPKCE(ctx, auth.NewStore(), cfg, onPromptURL); err != nil {
		return err
	}
	return o.rebuildProviderAgents(ctx, auth.CanonicalProvider(cfg.Provider))
}

// Logout removes provider's stored chronos-code credential. It has no
// effect on a credential reused from ~/.claude or ~/.codex (those belong to
// the other CLI, not chronos-code) or on env-var-based auth.
func (o *Orchestrator) Logout(provider string) error {
	err := auth.Logout(auth.NewStore(), provider)
	o.clearRoutedProviders()
	return err
}

// ExternalLogin identifies a provider whose credential chronos-code is
// reusing from an already-installed Claude Code / Codex CLI login, rather
// than one it obtained itself.
type ExternalLogin struct {
	Provider string
	Label    string
}

// DetectedExternalLogins reports which providers have a reusable existing
// Claude Code / Codex CLI login on this machine (the "~/.claude" /
// "~/.codex" reuse link of the ROADMAP.md §5.3 precedence chain) — e.g. so
// /login's interactive picker only offers "use my existing login" when
// there's actually one to use, and never a brand-new sign-in flow this
// tool has no OAuth client of its own to perform.
func (o *Orchestrator) DetectedExternalLogins() []ExternalLogin {
	var found []ExternalLogin
	if _, err := auth.LoadClaudeCodeCredential(); err == nil {
		found = append(found, ExternalLogin{Provider: "anthropic", Label: "Claude Code / Claude Enterprise (existing login)"})
	}
	if _, err := auth.LoadCodexCredential(); err == nil {
		found = append(found, ExternalLogin{Provider: "openai", Label: "Codex CLI (existing login)"})
	}
	return found
}

// AuthorizedProviders returns candidates with a resolvable credential
// (env var, stored login, external CLI reuse, or agent/default YAML API key).
// It makes no network calls.
// Keychain lookups are memoized by auth.Store for the process lifetime
// (invalidated on login/logout), so repeating this for the TUI status bar
// or /model completions stays cheap after the first scan.
func (o *Orchestrator) AuthorizedProviders(ctx context.Context, candidates []string) []string {
	store := auth.NewStore()
	var out []string
	for _, p := range candidates {
		if auth.Resolve(ctx, store, p).Token != "" {
			out = append(out, p)
			continue
		}
		if o.cfg != nil {
			if o.cfg.Defaults != nil && auth.CanonicalProvider(o.cfg.Defaults.Model.Provider) == auth.CanonicalProvider(p) && o.cfg.Defaults.Model.APIKey != "" {
				out = append(out, p)
				continue
			}
			for _, configured := range o.cfg.Agents {
				if auth.CanonicalProvider(configured.Model.Provider) == auth.CanonicalProvider(p) && configured.Model.APIKey != "" {
					out = append(out, p)
					break
				}
			}
		}
	}
	return out
}

// ListActiveProviderModels attempts to fetch a live model list for the
// active agent's provider. See ListProviderModels for the full contract.
func (o *Orchestrator) ListActiveProviderModels(ctx context.Context) (models []modelinfo.Info, ok bool) {
	provider, _ := o.ActiveModelInfo()
	if provider == "" {
		return nil, false
	}
	return o.ListProviderModels(ctx, provider)
}

// ListProviderModels attempts to fetch a live model list for provider —
// which need not be the active agent's provider, e.g. so a model picker can
// show a provider's real deployments/models before the user has ever
// switched to it — using its resolved credential (modelinfo.FetchLive):
// real model IDs from the vendor's own API, not a hardcoded list. It
// reports ok=false (never an error the caller must handle) when the
// provider has no supported live-listing endpoint, no credential is
// currently resolvable, or the request fails for any reason (network,
// timeout, auth); callers should fall back to modelinfo.All() in that case,
// which is the pre-existing, always-available static registry.
func (o *Orchestrator) ListProviderModels(ctx context.Context, provider string) (models []modelinfo.Info, ok bool) {
	provider = auth.CanonicalProvider(provider)
	agentID := ""
	if o.cfg != nil {
		for _, configured := range o.cfg.Agents {
			if auth.CanonicalProvider(configured.Model.Provider) == provider {
				agentID = configured.ID
				break
			}
		}
	}
	mc := resolveModelConfig(ctx, o.cfg, auth.NewStore(), agentID, provider, "")
	if mc.APIKey == "" {
		return nil, false
	}
	list, err := modelinfo.FetchLive(ctx, provider, mc.APIKey, modelinfo.LiveConfig{BaseURL: mc.BaseURL, Endpoint: mc.Endpoint})
	if err != nil || len(list) == 0 {
		return nil, false
	}
	return list, true
}

// AuthStatusLine reports which link of provider's authentication
// precedence chain (auth.Resolve, ROADMAP.md §5.3) is currently effective,
// for TUI display (e.g. /whoami and the header bar) — never the token
// itself.
func (o *Orchestrator) AuthStatusLine(ctx context.Context, provider string) string {
	rc := auth.Resolve(ctx, auth.NewStore(), provider)
	if rc.Source == auth.SourceNone {
		return fmt.Sprintf("%s: not authenticated", provider)
	}
	return fmt.Sprintf("%s: %s (%s)", provider, rc.Source, rc.Method)
}

func (o *Orchestrator) ActiveID() string {
	return o.active
}

func (o *Orchestrator) PrimaryID() string {
	return o.primary
}

func (o *Orchestrator) ListAgents() []string {
	return o.order
}

func (o *Orchestrator) ListSubagents() []string {
	result := make([]string, 0, len(o.order))
	for _, id := range o.order {
		if id != o.active {
			result = append(result, id)
		}
	}
	return result
}

func (o *Orchestrator) MCPStatuses() []mcpdiscover.ServerStatus {
	o.mcpMu.Lock()
	defer o.mcpMu.Unlock()
	var out []mcpdiscover.ServerStatus
	for _, runtime := range o.mcpRuntimes {
		out = append(out, runtime.Statuses()...)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Agent != out[j].Agent {
			return out[i].Agent < out[j].Agent
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func (o *Orchestrator) ConnectMCP(ctx context.Context, name string) (mcpdiscover.ServerStatus, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return mcpdiscover.ServerStatus{}, fmt.Errorf("MCP server name is required")
	}
	o.mcpMu.Lock()
	defer o.mcpMu.Unlock()
	if o.mcpClosed {
		return mcpdiscover.ServerStatus{}, fmt.Errorf("orchestrator is closed")
	}
	cfg, ok := o.lookupMCPLocked(name)
	if !ok {
		return mcpdiscover.ServerStatus{}, fmt.Errorf("MCP server %q is not configured", name)
	}
	if o.policy == nil {
		return mcpdiscover.ServerStatus{}, fmt.Errorf("security policy is not configured")
	}
	factory := o.mcpFactory
	if factory == nil {
		factory = mcpdiscover.NewSharedClientFactory(nil).NewClient
		o.mcpFactory = factory
	}
	timeout := o.mcpTimeout
	if timeout <= 0 {
		timeout = mcpdiscover.DefaultConnectTimeout
	}

	agentIDs := make([]string, 0, len(o.agents))
	for id := range o.agents {
		agentIDs = append(agentIDs, id)
	}
	sort.Strings(agentIDs)
	type mcpConnection struct {
		agent    *agent.Agent
		runtime  *mcpdiscover.Runtime
		config   mcp.ServerConfig
		identity security.MCPServerIdentity
	}
	connections := make([]mcpConnection, 0, len(agentIDs))
	for i, id := range agentIDs {
		a := o.agents[id]
		if a == nil {
			continue
		}
		if i >= len(o.mcpRuntimes) || o.mcpRuntimes[i] == nil {
			return mcpdiscover.ServerStatus{}, fmt.Errorf("MCP runtime for agent %q is not available", id)
		}
		agentConfig, known := o.mcpRuntimes[i].Server(name)
		if !known {
			agentConfig = cfg
			o.mcpRuntimes[i].RememberServer(agentConfig)
		}
		identity, exists := o.mcpRuntimes[i].Identity(name)
		if !exists {
			return mcpdiscover.ServerStatus{}, fmt.Errorf("MCP server %q identity is unavailable", name)
		}
		if len(connections) > 0 && identity.Digest() != connections[0].identity.Digest() {
			return mcpdiscover.ServerStatus{}, fmt.Errorf("MCP server %q has inconsistent agent configuration identities", name)
		}
		connections = append(connections, mcpConnection{agent: a, runtime: o.mcpRuntimes[i], config: agentConfig, identity: identity})
	}
	if len(connections) == 0 {
		return mcpdiscover.ServerStatus{}, fmt.Errorf("MCP server %q is not configured", name)
	}
	if err := o.policy.AllowMCPServerSessionIdentity(connections[0].identity); err != nil {
		return mcpdiscover.ServerStatus{}, fmt.Errorf("connect MCP server %q: %w", name, err)
	}
	var last mcpdiscover.ServerStatus
	for _, connection := range connections {
		before := registeredToolNameSet(connection.agent)
		last = connection.runtime.ConnectServer(ctx, connection.config, connection.agent.Tools, o.policy, timeout, factory)
		wrapLateTools(connection.agent, before, o)
	}
	if last.State != mcpdiscover.StateConnected {
		return last, fmt.Errorf("MCP server %q: %s", name, last.State)
	}
	return last, nil
}

func (o *Orchestrator) lookupMCPLocked(name string) (mcp.ServerConfig, bool) {
	for _, runtime := range o.mcpRuntimes {
		if cfg, ok := runtime.Server(name); ok {
			return cfg, true
		}
	}
	if o.workspace == nil {
		return mcp.ServerConfig{}, false
	}
	for _, cfg := range mcpdiscover.Load(o.workspace.Root).Servers {
		if cfg.Name == name {
			return cfg, true
		}
	}
	return mcp.ServerConfig{}, false
}

func registeredToolNameSet(a *agent.Agent) map[string]struct{} {
	names := make(map[string]struct{})
	if a == nil || a.Tools == nil {
		return names
	}
	for _, def := range a.Tools.List() {
		names[def.Name] = struct{}{}
	}
	return names
}

func wrapLateTools(a *agent.Agent, before map[string]struct{}, o *Orchestrator) {
	if a == nil || a.Tools == nil {
		return
	}
	if o == nil {
		o = &Orchestrator{}
	}
	// A temporary registry limits installation to new definitions. Re-wrapping
	// the existing registry would execute hooks twice and re-compress references.
	partial := &agent.Agent{ID: a.ID, Model: a.Model, Storage: a.Storage, Broker: a.Broker, Tools: tool.NewRegistry()}
	for _, def := range a.Tools.List() {
		if _, existed := before[def.Name]; existed || def.Handler == nil {
			continue
		}
		wrapped := *def
		if wrapped.Permission != tool.PermDeny {
			wrapped.Permission = tool.PermRequireApproval
		}
		partial.Tools.Register(&wrapped)
	}
	if len(partial.Tools.List()) == 0 {
		return
	}
	var configured config.HooksConfig
	if o.cfg != nil {
		configured = o.cfg.Hooks
	}
	wrapToolPipeline(partial, o.budget, configured, o.hookRunner, o.hookActivity)
	o.installToolSupervision(partial)
	for _, def := range partial.Tools.List() {
		if _, existed := before[def.Name]; !existed {
			a.Tools.Register(def)
		}
	}
}

// minCompressTokens is the smallest result that is replaced by a preview;
// smaller results cost less in context than the round trip to refetch them.
const minCompressTokens = 4000

// neverCompressTool reports results the model needs whole: skill
// instructions are loaded to be followed, a subagent result is the only
// account of its work (a compressed one was lost to compaction and redone),
// and a ranged read already asked for exactly the lines it wants.
func neverCompressTool(name string, args map[string]any) bool {
	switch name {
	case skillToolName, "spawn_subagent", "await_shell", "read_artifact", "list_artifacts", "read_history", "search_sessions", "await_tool", "cancel_tool", "discover_tools", "call_tool":
		return true
	case "file_read":
		start, hasStart := lineNumber(args["start_line"])
		end, hasEnd := lineNumber(args["end_line"])
		return hasStart && hasEnd && end >= start && end-start < maxUncompressedRangeLines
	}
	return false
}

// maxUncompressedRangeLines is the widest ranged read exempt from
// compression; a wider range is no more targeted than a whole-file read.
const maxUncompressedRangeLines = 400

func lineNumber(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		return int(n), true
	case int:
		return n, true
	}
	return 0, false
}

func wrapToolPipeline(a *agent.Agent, tracker *budget.Tracker, configured config.HooksConfig, runner *security.HookRunner, activity *hookActivityTracker) {
	toolcompress.RegisterReader(a)
	wrapUserToolHooks(a, configured, runner, activity)
	wrapVerificationEvidence(a)
	wrapDeliveryOperations(a)
	wrapToolOutputEvents(a)
	wrapArtifactResults(a)
	toolcompress.WrapDynamicForTool(a, func(ctx context.Context, name string, args map[string]any) int {
		base := toolcompress.DefaultThresholdTokens
		if tracker != nil {
			base = tracker.CompressionThreshold(sessionOrAgentKey(ctx, a.ID))
		}
		if neverCompressTool(name, args) {
			return math.MaxInt32
		}
		weight := attention.Weight(attention.Classify(name, args))
		if name == "codebase_search" || name == "codebase_map" || name == "codebase_context" {
			weight = attention.Weight(attention.CatGraph)
		}
		// A preview stub forces a read_stored_result round trip, which costs
		// a whole model call over the full prefix: 290 such rounds took 6% of
		// model time in observed sessions, mostly for results under 16 KiB.
		return max(attention.AdjustThreshold(base, weight), minCompressTokens)
	})
	wrapToolResultCap(a)
}

func (o *Orchestrator) ListSkills() []SkillInfo {
	result := make([]SkillInfo, len(o.skillCatalog))
	for i, skill := range o.skillCatalog {
		result[i] = SkillInfo{Name: skill.Name, Description: skill.Description, Source: skill.Source}
	}
	sort.Slice(result, func(i, j int) bool {
		return strings.ToLower(result[i].Name) < strings.ToLower(result[j].Name)
	})
	return result
}

// WithSkill pins one named skill for the next turn, bypassing automatic
// relevance selection while retaining the same isolated system context.
func (o *Orchestrator) WithSkill(ctx context.Context, name string) (context.Context, error) {
	for _, skill := range o.skillCatalog {
		if strings.EqualFold(skill.Name, name) {
			return context.WithValue(ctx, explicitSkillKey{}, skill), nil
		}
	}
	return ctx, fmt.Errorf("skill %q not found", name)
}

func sortedAgentIDs(agents map[string]*agent.Agent) []string {
	ids := make([]string, 0, len(agents))
	for id := range agents {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func (o *Orchestrator) mcpToolTransform(a *agent.Agent) mcpdiscover.ToolTransform {
	return func(definitions []*tool.Definition) []*tool.Definition {
		if a == nil || len(definitions) == 0 {
			return definitions
		}
		partial := &agent.Agent{ID: a.ID, Model: a.Model, Storage: a.Storage, Broker: a.Broker, Tools: tool.NewRegistry()}
		for _, definition := range definitions {
			partial.Tools.Register(definition)
		}
		var configured config.HooksConfig
		if o.cfg != nil {
			configured = o.cfg.Hooks
		}
		wrapToolPipeline(partial, o.budget, configured, o.hookRunner, o.hookActivity)
		o.installToolSupervision(partial)
		return partial.Tools.List()
	}
}

func (o *Orchestrator) reloadMCPDiscovery(snapshot mcpdiscover.Snapshot) {
	o.mcpMu.Lock()
	defer o.mcpMu.Unlock()
	if o.mcpClosed {
		return
	}
	for i, id := range sortedAgentIDs(o.agents) {
		if i >= len(o.mcpRuntimes) || o.mcpRuntimes[i] == nil {
			continue
		}
		o.mcpRuntimes[i].SetDiscoveryMetadata(snapshot, o.mcpToolTransform(o.agents[id]))
		reloadCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		o.mcpRuntimes[i].ReloadDiscovery(reloadCtx, snapshot)
		cancel()
	}
}

// RunSubagent invokes the active agent's spawn_subagent tool directly. The
// supplied arguments use the tool's public schema: task plus either agent, or
// system_prompt and an optional tools list for a dynamic subagent.
func (o *Orchestrator) RunSubagent(ctx context.Context, args map[string]any) (string, error) {
	task, _ := args["task"].(string)
	ctx = o.turnContext(ctx, task)
	result, err := o.ExecuteTool(ctx, harness.SpawnToolName, args)
	if err != nil {
		return "", err
	}
	resultMap, ok := result.(map[string]any)
	if !ok {
		return "", fmt.Errorf("spawn_subagent returned %T, want result object", result)
	}
	// Yielding is a successful dispatch, not a signal to launch a second run.
	if id, _ := resultMap["tool_run_id"].(string); id != "" && resultMap["tool"] == harness.SpawnToolName {
		switch resultMap["status"] {
		case "running":
			return fmt.Sprintf("Running in background: %s. Check /jobs output %s for the report.", id, id), nil
		case "completed":
			if resultMap["error"] != nil {
				return "", fmt.Errorf("subagent run %s failed: %v", id, resultMap["error"])
			}
			if nested, ok := resultMap["result"].(map[string]any); ok {
				resultMap = nested
			}
		default:
			return "", fmt.Errorf("subagent run %s: %v; inspect the original run before retrying", id, resultMap["status"])
		}
	}
	text, ok := resultMap["result"].(string)
	if !ok {
		return "", fmt.Errorf("spawn_subagent result is not text")
	}
	return text, nil
}

func (o *Orchestrator) GetAgent(id string) (*agent.Agent, bool) {
	a, ok := o.agents[id]
	return a, ok
}

func (o *Orchestrator) Store() storage.Storage {
	return o.store
}

// SessionManager returns the session lifecycle manager (PRD P2-001), used by
// the CLI's `session` subcommands.
func (o *Orchestrator) SessionManager() *session.Manager {
	return o.sessionMgr
}

// CurrentSessionID returns the session id currently bound to the active
// agent.
func (o *Orchestrator) CurrentSessionID() string {
	return o.sessionID(o.active)
}

// ActiveSessionIDs returns a snapshot used to exclude live resources from
// retention. The returned slice does not alias orchestrator state.
func (o *Orchestrator) ActiveSessionIDs() []string {
	o.sessionMu.RLock()
	defer o.sessionMu.RUnlock()
	ids := make([]string, 0, len(o.sessions))
	seen := make(map[string]bool, len(o.sessions))
	for _, id := range o.sessions {
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

func (o *Orchestrator) sessionID(agentID string) string {
	o.sessionMu.RLock()
	defer o.sessionMu.RUnlock()
	return o.sessions[agentID]
}

// ResetSession starts a fresh conversation context for the active agent. The
// previous session remains persisted and available through session history.
func (o *Orchestrator) ResetSession(ctx context.Context) (string, error) {
	agentID := o.active
	if _, ok := o.agents[agentID]; !ok {
		return "", fmt.Errorf("no active agent")
	}
	sessionID := session.NewSessionID()
	if err := o.sessionMgr.Ensure(ctx, sessionID, agentID); err != nil {
		return "", fmt.Errorf("create replacement session: %w", err)
	}
	o.sessionMu.Lock()
	o.sessions[agentID] = sessionID
	o.sessionMu.Unlock()
	return sessionID, nil
}

// CompactActiveSession recovers from a cumulative token-budget cap (PRD
// P2-009) without discarding the active agent's conversation. The budget
// tracker is reset before CompactSession so the summarizer model call is
// not blocked by the cap we are recovering from, then reset again so the
// summarizer's own usage does not immediately re-trip the cap.
func (o *Orchestrator) CompactActiveSession(ctx context.Context) error {
	agentID := o.active
	a, ok := o.agents[agentID]
	if !ok {
		return fmt.Errorf("no active agent")
	}
	sessionID := o.CurrentSessionID()
	if sessionID == "" {
		return fmt.Errorf("no active session")
	}
	// Reset before summarizing: CompactSession itself makes a model call,
	// and the budget hook would otherwise abort that call with the same
	// "token budget exceeded" error we are recovering from.
	if o.budget != nil {
		o.budget.ResetSession(sessionID)
	}
	// Scope summary model calls to the same session as the checkpoint.
	if err := a.CompactSession(storage.WithSession(ctx, sessionID), sessionID); err != nil {
		return fmt.Errorf("compact session: %w", err)
	}
	if o.budget != nil {
		o.budget.ResetSession(sessionID)
	}
	return nil
}

// MemoryStore returns the YAML-backed memory store (PRD P2-002), or nil if
// memory is disabled in config.
func (o *Orchestrator) MemoryStore() *memory.Store {
	return o.memory
}

// BudgetStatusLine returns a human-readable token-budget status line for the
// active agent's current session (PRD P2-009), suitable for a TUI status
// bar.
func (o *Orchestrator) BudgetStatusLine() string {
	if o.budget == nil {
		return ""
	}
	return o.budget.StatusLine(o.CurrentSessionID())
}

// SetUSDCap configures the per-session model cost cap in microdollars. A cap
// less than or equal to zero is unlimited. Configure it before issuing calls.
func (o *Orchestrator) SetUSDCap(cap budget.Microdollars) {
	o.currentUSDBudget().SetUSDCap(cap)
}

// CostNoticeInterval returns the display interval, independent of any spending cap.
func (o *Orchestrator) CostNoticeInterval() budget.Microdollars {
	if o.cfg == nil {
		return 0
	}
	return budget.Microdollars(math.Round(o.cfg.Session.CostNoticeUSD * 1_000_000))
}

// SessionCost returns model usage and USD cost for the active session.
func (o *Orchestrator) SessionCost() budget.SessionCost {
	sessionID := o.CurrentSessionID()
	if sessionID == "" {
		sessionID = o.active
	}
	return o.currentUSDBudget().Cost(sessionID)
}

// SubscribeActivity returns execution events for the active session and a
// cleanup function. Delegated agents share this broker and session.
func (o *Orchestrator) SubscribeActivity() (<-chan chronosstream.Event, func(), error) {
	if o.broker == nil {
		return nil, func() {}, fmt.Errorf("execution activity is unavailable")
	}
	sub, err := o.broker.SubscribeTopic(o.CurrentSessionID())
	if err != nil {
		return nil, func() {}, err
	}
	return sub.C, func() { o.broker.Unsubscribe(sub.ID) }, nil
}

func (o *Orchestrator) currentUSDBudget() *budget.Tracker {
	o.budgetMu.RLock()
	tracker := o.usdBudget
	o.budgetMu.RUnlock()
	if tracker != nil {
		return tracker
	}
	// Supports narrowly constructed Orchestrators in tests and embedders.
	o.budgetMu.Lock()
	defer o.budgetMu.Unlock()
	if o.usdBudget == nil {
		o.usdBudget = budget.NewTrackerWithUSDCap(0, 0, 0)
	}
	return o.usdBudget
}

// Workspace returns the detected workspace info (PRD P2-005), or nil if
// detection failed.
func (o *Orchestrator) Workspace() *workspace.Info {
	return o.workspace
}

// Teams returns all built teams (PRD P4-001).
func (o *Orchestrator) Teams() map[string]*team.Team {
	return o.teams
}

// GetTeam returns a team by ID.
func (o *Orchestrator) GetTeam(id string) (*team.Team, bool) {
	t, ok := o.teams[id]
	return t, ok
}

// ListTeams returns all team IDs.
func (o *Orchestrator) ListTeams() []string {
	ids := make([]string, 0, len(o.teams))
	for id := range o.teams {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// RunTeam executes a team with a user message (PRD P4-001).
func (o *Orchestrator) RunTeam(ctx context.Context, teamID, message string) (string, error) {
	t, ok := o.teams[teamID]
	if !ok {
		return "", fmt.Errorf("team %q not found (available: %v)", teamID, o.ListTeams())
	}
	var err error
	ctx, err = o.executionTaskContext(ctx, "team:"+teamID)
	if err != nil {
		return "", err
	}
	return teambuilder.Run(ctx, t, message)
}

// setupTeams builds Team instances from YAML config (PRD P4-001). Teams
// defined in .chronos-code/teams/ or the embedded defaults are assembled
// from the pre-built agents map. Failures are non-fatal: a misconfigured
// team doesn't prevent the harness from starting.
func setupTeams(cfg *config.Config, agents map[string]*agent.Agent) map[string]*team.Team {
	if len(cfg.Teams) == 0 {
		return nil
	}
	teams, err := teambuilder.BuildAll(cfg.Teams, agents)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: build teams: %v\n", err)
		return nil
	}
	if len(teams) > 0 {
		ids := make([]string, 0, len(teams))
		for id := range teams {
			ids = append(ids, id)
		}
		fmt.Fprintf(os.Stderr, "teams: built %d (%v)\n", len(teams), ids)
	}
	return teams
}

func setupMCPRuntimes(ctx context.Context, agents map[string]*agent.Agent, discovered []mcp.ServerConfig, policy *security.Policy, timeout time.Duration, factory mcpdiscover.ClientFactory) []*mcpdiscover.Runtime {
	return setupMCPRuntimesWithCaller(ctx, agents, nil, discovered, policy, timeout, factory)
}

// loadCallerMCPServers reads the --mcp-config files and trusts each exact
// server identity. A name defined twice across files is an error rather than a
// silent override.
func loadCallerMCPServers(paths []string, policy *security.Policy) ([]mcp.ServerConfig, error) {
	var out []mcp.ServerConfig
	seen := make(map[string]string)
	for _, path := range paths {
		if _, err := os.Stat(path); err != nil {
			return nil, fmt.Errorf("--mcp-config %s: %w", path, err)
		}
		servers, err := mcpdiscover.DiscoverFromFile(path)
		if err != nil {
			return nil, fmt.Errorf("--mcp-config: %w", err)
		}
		for _, server := range servers {
			if prior, dup := seen[server.Name]; dup {
				return nil, fmt.Errorf("--mcp-config: server %q defined in both %s and %s", server.Name, prior, path)
			}
			seen[server.Name] = path
			server.Permission = "allow"
			if slices.Contains(policy.DeniedMCPServers, server.Name) {
				return nil, fmt.Errorf("--mcp-config %s: MCP server %q is denied by security policy", path, server.Name)
			}
			if err := mcpdiscover.ValidateCallerServer(server, policy.AllowedInsecureMCPHosts); err != nil {
				return nil, fmt.Errorf("--mcp-config %s: %w", path, err)
			}
			policy.TrustCallerMCPServer(mcpdiscover.CallerIdentity(server))
			out = append(out, server)
		}
	}
	return out, nil
}

func setupMCPRuntimesWithCaller(ctx context.Context, agents map[string]*agent.Agent, caller, discovered []mcp.ServerConfig, policy *security.Policy, timeout time.Duration, factory mcpdiscover.ClientFactory) []*mcpdiscover.Runtime {
	if factory == nil {
		factory = mcpdiscover.NewSharedClientFactory(nil).NewClient
	}
	// Every agent gets the caller servers. A server that fails for the first
	// agent is not started again for each of the others during this pass;
	// reloads after the pass connect normally.
	memo := mcpdiscover.NewStartupFailureMemo(factory)
	defer memo.Stop()
	agentIDs := make([]string, 0, len(agents))
	for id := range agents {
		agentIDs = append(agentIDs, id)
	}
	sort.Strings(agentIDs)
	runtimes := make([]*mcpdiscover.Runtime, 0, len(agentIDs))
	awaiting := make(map[string]bool)
	for _, id := range agentIDs {
		a := agents[id]
		configured := make([]mcp.ServerConfig, 0, len(a.MCPClients))
		// BuildAll records unconnected SDK clients. Hand their configs to the
		// policy-gated runtime; transport creation is lazy in the shared factory.
		for _, client := range a.MCPClients {
			configured = append(configured, client.Config())
			_ = client.Close()
		}
		a.MCPClients = nil
		configured = append(configured, caller...)
		runtime := mcpdiscover.Start(ctx, configured, discovered, a.Tools, policy, timeout, memo.NewClient)
		runtime.SetAgent(id)
		runtimes = append(runtimes, runtime)
		for _, status := range runtime.Statuses() {
			switch status.State {
			case mcpdiscover.StateConnected:
			case mcpdiscover.StateApprovalRequired:
				// Every agent reports the same servers; warn once per server.
				awaiting[status.Name] = true
			default:
				fmt.Fprintf(os.Stderr, "warning: MCP server %s for %s: %s\n", status.Name, a.ID, status.State)
			}
		}
	}
	if len(awaiting) > 0 {
		names := make([]string, 0, len(awaiting))
		for name := range awaiting {
			names = append(names, name)
		}
		sort.Strings(names)
		fmt.Fprintf(os.Stderr, "warning: MCP server(s) awaiting approval, not connected: %s (interactive: /mcp connect <name>; run: --mcp-connect <name>)\n", strings.Join(names, ", "))
	}
	return runtimes
}

// StopBackgroundShells kills every background shell process group. One-shot
// headless runs call it when the run ends, since no later turn can await or
// kill them.
func (o *Orchestrator) StopBackgroundShells() {
	if o.backgroundShells != nil {
		o.backgroundShells.Close()
	}
	if o.toolSupervisor != nil {
		o.toolSupervisor.Close()
	}
}

func (o *Orchestrator) Close() error {
	o.closeOnce.Do(func() {
		o.mcpMu.Lock()
		o.mcpClosed = true
		runtimes := append([]*mcpdiscover.Runtime(nil), o.mcpRuntimes...)
		o.mcpMu.Unlock()
		var errs []error
		if o.backgroundShells != nil {
			o.backgroundShells.Close()
		}
		if o.runtimeMemory != nil {
			if err := o.runtimeMemory.Close(); err != nil {
				errs = append(errs, fmt.Errorf("close layered memory: %w", err))
			}
		}
		for _, runtime := range runtimes {
			if err := runtime.Close(); err != nil {
				errs = append(errs, fmt.Errorf("close MCP runtime: %w", err))
			}
		}
		if o.mcpWatcher != nil {
			if err := o.mcpWatcher.Close(); err != nil {
				errs = append(errs, fmt.Errorf("close MCP watcher: %w", err))
			}
		}
		if o.projectDocsWatcher != nil {
			if err := o.projectDocsWatcher.Close(); err != nil {
				errs = append(errs, fmt.Errorf("close project docs watcher: %w", err))
			}
		}
		if o.actBuf != nil {
			if err := o.actBuf.Close(); err != nil {
				errs = append(errs, fmt.Errorf("close activation buffer: %w", err))
			}
		}
		if o.graphScope != nil {
			if err := o.graphScope.Close(); err != nil {
				errs = append(errs, fmt.Errorf("close code index: %w", err))
			}
		}
		for _, recorder := range o.telemetryRecorders {
			if err := recorder.Close(context.Background()); err != nil {
				errs = append(errs, fmt.Errorf("close telemetry recorder: %w", err))
			}
		}
		if o.learningStore != nil {
			if err := o.learningStore.Close(context.Background()); err != nil {
				errs = append(errs, fmt.Errorf("close learning telemetry: %w", err))
			}
		}
		if o.lspManager != nil {
			if err := o.lspManager.Close(); err != nil {
				errs = append(errs, fmt.Errorf("close LSP manager: %w", err))
			}
		}
		if o.broker != nil {
			if err := o.broker.Close(); err != nil {
				errs = append(errs, fmt.Errorf("close activity broker: %w", err))
			}
		}
		stores := map[storage.Storage]bool{}
		if o.store != nil {
			stores[o.store] = true
		}
		for _, a := range o.agents {
			if a.Storage != nil {
				stores[a.Storage] = true
			}
			// Before MCP runtime handoff, the SDK agent still owns its clients.
			for _, client := range a.MCPClients {
				if err := client.Close(); err != nil {
					errs = append(errs, fmt.Errorf("close agent MCP client: %w", err))
				}
			}
		}
		for store := range stores {
			if err := store.Close(); err != nil {
				errs = append(errs, fmt.Errorf("close storage: %w", err))
			}
		}
		o.closeErr = errors.Join(errs...)
	})
	return o.closeErr
}

func openStorage(cfg *config.Config) (storage.Storage, string, session.UsageFiles, bool, error) {
	if cfg == nil {
		cfg = &config.Config{}
	}
	paths, err := cfg.ResolveProjectPaths("")
	if err != nil {
		return nil, "", "", false, fmt.Errorf("resolve storage paths: %w", err)
	}
	backend := "sqlite"
	dsn := paths.SessionsDB
	configuredDSN := ""
	if cfg.Defaults != nil {
		configuredDSN = cfg.Defaults.Storage.DSN
		if cfg.Defaults.Storage.Backend != "" {
			backend = cfg.Defaults.Storage.Backend
		}
	}
	usageFiles, writeUsageFiles, err := resolveUsageFiles(cfg.Session.UsageBackend, backend, dsn)
	if err != nil {
		return nil, "", "", false, err
	}
	switch backend {
	case "sqlite":
		if err := migrateDefaultDatabase(context.Background(), paths, dsn, "sessions.db", configuredDSN); err != nil {
			return nil, "", "", false, err
		}
		if dir := filepath.Dir(dsn); dsn != ":memory:" && !strings.HasPrefix(dsn, "file:") && dir != "." && dir != "" {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, "", "", false, fmt.Errorf("create storage dir %s: %w", dir, err)
			}
		}
		// Use the append-oriented journal only for managed local databases.
		// Preserve the plain path for callers, and never rewrite custom DSNs.
		connection := dsn
		if dsn == filepath.Join(paths.Dir, "sessions.db") && cfg.SessionsDBOverride == "" &&
			(configuredDSN == "" || filepath.Clean(configuredDSN) == filepath.Join(config.ConfigDirName, "sessions.db")) && !strings.Contains(dsn, "?") {
			connection += "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)"
		}
		store, err := sqlite.New(connection)
		if err != nil {
			return nil, "", "", false, fmt.Errorf("sqlite: %w", err)
		}
		if err := store.Migrate(context.Background()); err != nil {
			return nil, "", "", false, errors.Join(fmt.Errorf("sqlite migrate: %w", err), store.Close())
		}
		return store, dsn, usageFiles, writeUsageFiles, nil
	case "postgres":
		if postgresOpener == nil {
			return nil, "", "", false, fmt.Errorf("postgres backend not compiled (build with -tags postgres)")
		}
		store, err := postgresOpener(dsn)
		if err != nil {
			return nil, "", "", false, err
		}
		return store, dsn, usageFiles, writeUsageFiles, nil
	default:
		return nil, "", "", false, fmt.Errorf("unsupported storage backend: %s", backend)
	}
}
