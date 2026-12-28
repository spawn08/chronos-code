package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/spawn08/chronos-code/internal/defaults"
	"github.com/spawn08/chronos-code/internal/verification"
	"github.com/spawn08/chronos/sdk/agent"
)

// InteractiveProgress belongs to the bundled persona, not custom system prompts.
type InteractiveProgress struct {
	Prompt   string `yaml:"prompt"`
	Reminder string `yaml:"reminder"`
}

type Config struct {
	agent.FileConfig    `yaml:",inline"`
	InteractiveProgress InteractiveProgress `yaml:"-" json:"-"`

	// Ephemeral is a per-process setting (run --ephemeral or
	// CHRONOS_CODE_EPHEMERAL=1), never read from YAML. It turns off
	// cross-project memory, learning and telemetry writes; session
	// persistence stays on so --resume works.
	Ephemeral bool `yaml:"-"`

	// SessionsDBOverride points session storage at an existing SQLite file
	// (run --resume found the session in another project of the same data
	// home). Per-process only, never read from YAML.
	SessionsDBOverride string `yaml:"-"`

	// SkillSources limits skill discovery to a comma list of project, user
	// and bundled (run --skill-sources or CHRONOS_CODE_SKILL_SOURCES).
	// Empty means every source. Per-process only, never read from YAML.
	SkillSources string `yaml:"-"`

	// ProjectDocsBudget is the token budget for merged project docs (run
	// --project-docs-budget). Zero means the default. Never read from YAML.
	ProjectDocsBudget int `yaml:"-"`

	// PolicyFiles are operator security.yaml overlays (run --policy-file),
	// applied after the user and project overlays. They can only narrow the
	// policy. Never read from YAML.
	PolicyFiles []string `yaml:"-"`

	Router       RouterConfig                `yaml:"router,omitempty"`
	Security     SecurityConfig              `yaml:"security,omitempty"`
	Memory       MemoryConfig                `yaml:"memory,omitempty"`
	Session      SessionConfig               `yaml:"session,omitempty"`
	MCP          MCPConfig                   `yaml:"mcp,omitempty"`
	Workspace    WorkspaceConfig             `yaml:"workspace,omitempty"`
	WebSearch    WebSearchConfig             `yaml:"web_search,omitempty"`
	Tools        ToolsConfig                 `yaml:"tools,omitempty"`
	Learning     LearningConfig              `yaml:"learning,omitempty"`
	Verification VerificationConfig          `yaml:"verification,omitempty"`
	Repair       RepairConfig                `yaml:"repair,omitempty"`
	LongRunning  LongRunningConfig           `yaml:"long_running,omitempty"`
	Ledger       LedgerConfig                `yaml:"ledger,omitempty"`
	Claims       ClaimsConfig                `yaml:"claims,omitempty"`
	RuntimeCaps  CapabilityManifest          `yaml:"runtime_capabilities,omitempty"`
	Server       ServerConfig                `yaml:"server,omitempty"`
	Retention    RetentionConfig             `yaml:"retention,omitempty"`
	Hooks        HooksConfig                 `yaml:"hooks,omitempty"`
	Providers    map[string]ProviderOverride `yaml:"providers,omitempty"`
	Models       ModelsCatalogConfig         `yaml:"models_catalog,omitempty"`

	set               map[string]struct{}
	sources           map[string]string
	agentModelSources map[string]map[string]string
	// agentModelPinned marks agents whose provider or model a user or
	// project overlay sets explicitly.
	agentModelPinned     map[string]bool
	primaryModelSelected bool

	// Warnings are non-fatal problems found while loading, shown at startup.
	Warnings []string `yaml:"-"`
	// agentFiles maps a lowercase agent ID to the agent file it was last
	// loaded from, for messages that point at the file to edit.
	agentFiles map[string]string
}

// EffectiveConfig is a safe representation of the resolved configuration.
// Sources maps YAML paths to the layer that supplied their current value.
type EffectiveConfig struct {
	Values  map[string]any    `yaml:"values"`
	Sources map[string]string `yaml:"sources"`
}

func (c *Config) UnmarshalYAML(node *yaml.Node) error {
	type raw Config
	var decoded raw
	if err := node.Decode(&decoded); err != nil {
		return err
	}
	*c = Config(decoded)
	c.set = yamlPaths(node, "")
	return nil
}

// EffectiveConfig returns the resolved configuration without credential values.
func (c *Config) EffectiveConfig() (EffectiveConfig, error) {
	data, err := yaml.Marshal(c)
	if err != nil {
		return EffectiveConfig{}, fmt.Errorf("marshal effective config: %w", err)
	}
	values := make(map[string]any)
	if err := yaml.Unmarshal(data, &values); err != nil {
		return EffectiveConfig{}, fmt.Errorf("unmarshal effective config: %w", err)
	}
	redactValues(values)
	sources := make(map[string]string, len(c.sources))
	for path, source := range c.sources {
		sources[path] = source
	}
	return EffectiveConfig{Values: values, Sources: sources}, nil
}

func yamlPaths(node *yaml.Node, prefix string) map[string]struct{} {
	paths := make(map[string]struct{})
	var visit func(*yaml.Node, string)
	visit = func(n *yaml.Node, path string) {
		if n.Kind != yaml.MappingNode {
			return
		}
		for i := 0; i < len(n.Content); i += 2 {
			key := n.Content[i].Value
			childPath := key
			if path != "" {
				childPath = path + "." + key
			}
			paths[childPath] = struct{}{}
			visit(n.Content[i+1], childPath)
		}
	}
	visit(node, prefix)
	return paths
}

func redactValues(value any) {
	switch value := value.(type) {
	case map[string]any:
		for key, child := range value {
			if isCredentialKey(key) {
				value[key] = "[REDACTED]"
				continue
			}
			redactValues(child)
		}
	case []any:
		for _, child := range value {
			redactValues(child)
		}
	}
}

func isCredentialKey(key string) bool {
	key = strings.ToLower(strings.ReplaceAll(key, "-", "_"))
	return strings.Contains(key, "password") || strings.Contains(key, "secret") ||
		strings.Contains(key, "token") || strings.Contains(key, "credential") ||
		key == "api_key" || key == "apikey"
}

const maxHookTimeoutMs = 300_000

var hookNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

type HookDef struct {
	Name      string `yaml:"name"`
	Command   string `yaml:"command"`
	TimeoutMs int    `yaml:"timeout_ms"`
	Source    string `yaml:"-"`
	Digest    string `yaml:"-"`
}

func (h HookDef) IdentityDigest() string {
	hash := sha256.New()
	for _, value := range []string{"chronos-code/hook/v1", h.Source, h.Name, h.Command} {
		var size [8]byte
		binary.BigEndian.PutUint64(size[:], uint64(len(value)))
		_, _ = hash.Write(size[:])
		_, _ = hash.Write([]byte(value))
	}
	var timeout [8]byte
	binary.BigEndian.PutUint64(timeout[:], uint64(h.TimeoutMs))
	_, _ = hash.Write(timeout[:])
	return fmt.Sprintf("%x", hash.Sum(nil))
}

type HooksConfig struct {
	PreToolCall      []HookDef `yaml:"pre_tool_call,omitempty"`
	PostToolCall     []HookDef `yaml:"post_tool_call,omitempty"`
	UserPromptSubmit []HookDef `yaml:"user_prompt_submit,omitempty"`

	preToolCallSet      bool
	postToolCallSet     bool
	userPromptSubmitSet bool
}

func (c *HooksConfig) UnmarshalYAML(node *yaml.Node) error {
	type hooksConfig HooksConfig
	var decoded hooksConfig
	if err := node.Decode(&decoded); err != nil {
		return err
	}

	if node.Kind == yaml.MappingNode {
		for i := 0; i < len(node.Content); i += 2 {
			switch node.Content[i].Value {
			case "pre_tool_call":
				decoded.preToolCallSet = true
			case "post_tool_call":
				decoded.postToolCallSet = true
			case "user_prompt_submit":
				decoded.userPromptSubmitSet = true
			default:
				return fmt.Errorf("hooks.%s: unsupported hook point", node.Content[i].Value)
			}
		}
	}

	*c = HooksConfig(decoded)
	return c.validate()
}

func (c HooksConfig) validate() error {
	points := []struct {
		name  string
		hooks []HookDef
	}{
		{name: "pre_tool_call", hooks: c.PreToolCall},
		{name: "post_tool_call", hooks: c.PostToolCall},
		{name: "user_prompt_submit", hooks: c.UserPromptSubmit},
	}

	for _, point := range points {
		seen := make(map[string]struct{}, len(point.hooks))
		for i, hook := range point.hooks {
			field := fmt.Sprintf("hooks.%s[%d]", point.name, i)
			if !hookNamePattern.MatchString(hook.Name) {
				return fmt.Errorf("%s.name: must start with an alphanumeric character and contain only alphanumeric characters, '.', '_', or '-'", field)
			}
			if _, ok := seen[hook.Name]; ok {
				return fmt.Errorf("%s.name: duplicate name %q", field, hook.Name)
			}
			seen[hook.Name] = struct{}{}
			if strings.TrimSpace(hook.Command) == "" {
				return fmt.Errorf("%s.command: must not be empty", field)
			}
			if hook.TimeoutMs <= 0 || hook.TimeoutMs > maxHookTimeoutMs {
				return fmt.Errorf("%s.timeout_ms: must be between 1 and %d", field, maxHookTimeoutMs)
			}
		}
	}
	return nil
}

// ProviderOverride holds per-provider settings that apply regardless of
// which agent or model is in use, such as routing model calls to an
// enterprise gateway/proxy instead of the provider's default endpoint.
type ProviderOverride struct {
	BaseURL string `yaml:"base_url,omitempty"`
}

// ServerConfig controls the HTTP server mode (PRD P3-004).
type ServerConfig struct {
	Enabled           bool     `yaml:"enabled,omitempty"`
	Listen            string   `yaml:"listen,omitempty"`
	AuthType          string   `yaml:"auth_type,omitempty"`
	APIKey            string   `yaml:"api_key,omitempty"`
	TenantID          string   `yaml:"tenant_id,omitempty"`
	RepositoryID      string   `yaml:"repository_id,omitempty"`
	OIDCIssuer        string   `yaml:"oidc_issuer,omitempty"`
	OIDCClientID      string   `yaml:"oidc_client_id,omitempty"`
	CORSOrigins       string   `yaml:"cors_origins,omitempty"`
	MaxConcurrent     int      `yaml:"max_concurrent,omitempty"`
	RateLimitPerMin   int      `yaml:"rate_limit_per_min,omitempty"`
	RequestTimeoutSec int      `yaml:"request_timeout_sec,omitempty"`
	InstanceID        string   `yaml:"instance_id,omitempty"`
	FleetInstances    []string `yaml:"fleet_instances,omitempty"`

	DeliverySandbox DeliverySandboxConfig `yaml:"delivery_sandbox,omitempty"`
	DeliveryHTTP    DeliveryHTTPConfig    `yaml:"delivery_http,omitempty"`
}

// DeliveryHTTPConfig binds one mutation tool to a host-owned downstream API.
// The observation endpoint must return the exact response saved for the
// Idempotency-Key; unconfigured HTTP mutations have no replay observer.
type DeliveryHTTPConfig struct {
	RequestURL     string `yaml:"request_url"`
	ObservationURL string `yaml:"observation_url"`
}

// DeliverySandboxConfig is the host-owned sandbox admission profile. The image
// must be pinned; mutable tags and remote Docker endpoints are not accepted.
type DeliverySandboxConfig struct {
	Image        string `yaml:"image"`
	SocketPath   string `yaml:"socket_path,omitempty"`
	AllowNetwork bool   `yaml:"allow_network,omitempty"`
}

func (s *DeliverySandboxConfig) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("server.delivery_sandbox: expected mapping")
	}
	for i := 0; i < len(node.Content); i += 2 {
		switch node.Content[i].Value {
		case "image", "socket_path", "allow_network":
		default:
			return fmt.Errorf("server.delivery_sandbox: unsupported field %q", node.Content[i].Value)
		}
	}
	type raw DeliverySandboxConfig
	var value raw
	if err := node.Decode(&value); err != nil {
		return fmt.Errorf("decode delivery sandbox: %w", err)
	}
	marker := strings.LastIndex(value.Image, "@sha256:")
	if marker <= 0 || len(value.Image[marker+len("@sha256:"):]) != 64 {
		return fmt.Errorf("server.delivery_sandbox.image must be pinned to a sha256 digest")
	}
	if _, err := hex.DecodeString(value.Image[marker+len("@sha256:"):]); err != nil {
		return fmt.Errorf("server.delivery_sandbox.image digest: %w", err)
	}
	if value.SocketPath != "" && !filepath.IsAbs(value.SocketPath) {
		return fmt.Errorf("server.delivery_sandbox.socket_path must be an absolute Unix socket path")
	}
	*s = DeliverySandboxConfig(value)
	return nil
}

// RetentionConfig controls bounded cleanup. A zero max_age_days, max_count, or
// max_bytes independently disables that constraint. All-zero policies are off.
// A zero periodic_interval_minutes disables server periodic cleanup.
type RetentionConfig struct {
	Enabled                 bool                             `yaml:"enabled,omitempty"`
	BatchSize               int                              `yaml:"batch_size,omitempty"`
	PeriodicIntervalMinutes int                              `yaml:"periodic_interval_minutes,omitempty"`
	Policies                map[string]RetentionPolicyConfig `yaml:"policies,omitempty"`
}

type RetentionPolicyConfig struct {
	MaxAgeDays int   `yaml:"max_age_days,omitempty"`
	MaxCount   int   `yaml:"max_count,omitempty"`
	MaxBytes   int64 `yaml:"max_bytes,omitempty"`
}

func (c *RetentionConfig) UnmarshalYAML(node *yaml.Node) error {
	type raw RetentionConfig
	var decoded raw
	if err := node.Decode(&decoded); err != nil {
		return err
	}
	if decoded.BatchSize < 0 || decoded.PeriodicIntervalMinutes < 0 {
		return fmt.Errorf("retention batch size and periodic interval must be non-negative")
	}
	for scope, policy := range decoded.Policies {
		if policy.MaxAgeDays < 0 || policy.MaxCount < 0 || policy.MaxBytes < 0 {
			return fmt.Errorf("retention policy %q limits must be non-negative", scope)
		}
		if int64(policy.MaxAgeDays) > int64((1<<63-1)/(24*time.Hour)) {
			return fmt.Errorf("retention policy %q max_age_days is too large", scope)
		}
	}
	*c = RetentionConfig(decoded)
	return nil
}

// WorkspaceConfig controls project-root detection and the code graph indexer.
type WorkspaceConfig struct {
	Root         string        `yaml:"root,omitempty"`
	IndexOnStart *bool         `yaml:"index_on_start,omitempty"`
	Indexer      IndexerConfig `yaml:"indexer,omitempty"`
}

// DefaultPrefetchTokens is the per-turn repository context budget when
// workspace.indexer.prefetch_tokens is unset.
const DefaultPrefetchTokens = 1500

// IndexerConfig tunes the chronos code index.
type IndexerConfig struct {
	// PrefetchTokens bounds the task-ranked repository context added before
	// each turn's first model call; 0 disables it.
	PrefetchTokens *int `yaml:"prefetch_tokens,omitempty"`
	// Federation lists other repositories the graph tools also answer
	// from: symbol lookup, search and call edges follow imports of their
	// modules and contracts (routes, RPCs, topics, tables) across them.
	// Each repository keeps its own index.
	Federation []FederatedRepo `yaml:"federation,omitempty"`
	// Precise enables the type-checked tier: when a Go toolchain is on
	// PATH, changed Go packages are type-checked in the background and
	// calls resolve type_checked. Default true.
	Precise *bool `yaml:"precise,omitempty"`
	// SCIP is the precise tier for other languages: SCIP indexes are
	// imported in the background and calls resolve type_checked while
	// their file is unchanged.
	SCIP SCIPConfig `yaml:"scip,omitempty"`
}

// PreciseOrDefault reports whether the type-checked tier is enabled.
func (c IndexerConfig) PreciseOrDefault() bool { return c.Precise == nil || *c.Precise }

// SCIPConfig configures SCIP index imports.
type SCIPConfig struct {
	// Enabled turns the imports on (default true). <root>/index.scip is
	// imported whenever it is present.
	Enabled *bool `yaml:"enabled,omitempty"`
	// Sources lists further indexes, optionally with the command that
	// writes them (run in the background after files change). A command
	// from the project config runs only when user policy trusts its
	// digest (security hooks.trusted_digests).
	Sources []SCIPSourceConfig `yaml:"sources,omitempty"`
}

// SCIPOrDefault reports whether SCIP imports are enabled.
func (c IndexerConfig) SCIPOrDefault() bool { return c.SCIP.Enabled == nil || *c.SCIP.Enabled }

// SCIPSourceConfig is one SCIP index.
type SCIPSourceConfig struct {
	Index   string `yaml:"index"`             // .scip file, relative to dir
	Dir     string `yaml:"dir,omitempty"`     // root-relative; the index's paths and command's directory
	Command string `yaml:"command,omitempty"` // run in the native workspace shell to write index
	Source  string `yaml:"-"`                 // config layer that supplied it
}

// IdentityDigest identifies a source's command for admission by user
// policy, like HookDef.IdentityDigest.
func (s SCIPSourceConfig) IdentityDigest() string {
	hash := sha256.New()
	for _, value := range []string{"chronos-code/scip/v1", s.Source, s.Index, s.Dir, s.Command} {
		var size [8]byte
		binary.BigEndian.PutUint64(size[:], uint64(len(value)))
		_, _ = hash.Write(size[:])
		_, _ = hash.Write([]byte(value))
	}
	return fmt.Sprintf("%x", hash.Sum(nil))
}

// SCIPSources returns workspace.indexer.scip.sources, each with the config
// layer that supplied the list.
func (c *Config) SCIPSources() []SCIPSourceConfig {
	source := c.sources["workspace.indexer.scip.sources"]
	out := make([]SCIPSourceConfig, len(c.Workspace.Indexer.SCIP.Sources))
	for i, s := range c.Workspace.Indexer.SCIP.Sources {
		s.Source = source
		out[i] = s
	}
	return out
}

// FederationRoots returns workspace.indexer.federation with relative
// roots resolved against the workspace root.
func (c IndexerConfig) FederationRoots(root string) []FederatedRepo {
	out := make([]FederatedRepo, 0, len(c.Federation))
	for _, r := range c.Federation {
		if r.Root != "" && !filepath.IsAbs(r.Root) {
			r.Root = filepath.Join(root, r.Root)
		}
		out = append(out, r)
	}
	return out
}

// FederatedRepo is one repository of workspace.indexer.federation.
type FederatedRepo struct {
	// Name identifies the repository in tool results; defaults to the
	// root directory's name.
	Name string `yaml:"name,omitempty"`
	// Root is the repository's directory: absolute, or relative to the
	// workspace root.
	Root string `yaml:"root"`
}

// PrefetchTokensOrDefault returns the configured prefetch budget.
func (c IndexerConfig) PrefetchTokensOrDefault() int {
	if c.PrefetchTokens == nil {
		return DefaultPrefetchTokens
	}
	return max(0, *c.PrefetchTokens)
}

// WebSearchConfig selects a fixed, opt-in provider and optional search model.
// It does not accept credentials or endpoints.
type WebSearchConfig struct {
	Provider string `yaml:"provider,omitempty"`
	Model    string `yaml:"model,omitempty"`
}

func (c *WebSearchConfig) UnmarshalYAML(node *yaml.Node) error {
	var options map[string]string
	if err := node.Decode(&options); err != nil {
		return fmt.Errorf("web_search: expected a provider mapping")
	}
	for key := range options {
		if key != "provider" && key != "model" {
			return fmt.Errorf("web_search: only provider and model are supported")
		}
	}
	switch options["provider"] {
	case "", "brave", "openai", "azure", "azure-openai", "anthropic":
	case "gemini":
		return fmt.Errorf("web_search: Gemini requires Google Search suggestion display, which is not supported")
	default:
		return fmt.Errorf("web_search.provider must be brave, openai, azure, anthropic, or empty")
	}
	c.Provider = options["provider"]
	c.Model = options["model"]
	return nil
}

// ToolsConfig controls cross-cutting tool behavior.
type ToolsConfig struct {
	// CompressionThresholdTokens is the token size above which a tool result
	// is evicted to storage and replaced with a preview (PRD P1-006).
	CompressionThresholdTokens int      `yaml:"compression_threshold_tokens,omitempty"`
	DeferredSchemas            bool     `yaml:"deferred_schemas,omitempty"`
	ShellFirst                 bool     `yaml:"shell_first,omitempty"`
	CoreTools                  []string `yaml:"core_tools,omitempty"`
	Journal                    bool     `yaml:"journal,omitempty"`
	YieldMilliseconds          int      `yaml:"yield_ms,omitempty"`
	UnaryOutputTokens          int      `yaml:"unary_output_tokens,omitempty"`
	MaxBackgroundTools         int      `yaml:"max_background_tools,omitempty"`
	LeanContext                bool     `yaml:"lean_context,omitempty"`
	FreshEdits                 bool     `yaml:"fresh_edits,omitempty"`
	PostEditDiagnostics        bool     `yaml:"post_edit_diagnostics,omitempty"`
	ModelProfiles              bool     `yaml:"model_profiles,omitempty"`
}

func (c *ToolsConfig) UnmarshalYAML(node *yaml.Node) error {
	type plain ToolsConfig
	var decoded plain
	if err := node.Decode(&decoded); err != nil {
		return err
	}
	if decoded.CompressionThresholdTokens < 0 || decoded.YieldMilliseconds < 0 || decoded.UnaryOutputTokens < 0 || decoded.MaxBackgroundTools < 0 || decoded.MaxBackgroundTools > 64 {
		return fmt.Errorf("tools: invalid compression/yield/concurrency value")
	}
	*c = ToolsConfig(decoded)
	return nil
}

// VerificationConfig controls whether supplied or runtime-derived obligations
// are reported or enforced. It does not collect verification evidence.
type VerificationConfig struct {
	Mode verification.Mode `yaml:"mode,omitempty"`
}

// LedgerConfig controls durability of the per-task evidence ledger. When
// Persist is true, executions with an explicit task ID (durable plan nodes,
// resumed tasks) replay and extend the same ledger across turns and restarts.
type LedgerConfig struct {
	Persist bool `yaml:"persist,omitempty"`
}

// ClaimsConfig controls self-invalidating working memory. When Enabled is
// true, ranged file reads become content-anchored claims that are re-checked
// after writes, mutating shell commands, and when a task is continued; stale
// claims are reported to the model instead of silently trusted.
type ClaimsConfig struct {
	Enabled bool `yaml:"enabled,omitempty"`
}

// RepairConfig bounds verification-driven continuation across the complete
// task. Zero disables a dimension; negative values are invalid.
type RepairConfig struct {
	MaxAttempts         int   `yaml:"max_attempts,omitempty"`
	MaxModelCalls       int   `yaml:"max_model_calls,omitempty"`
	MaxToolCalls        int   `yaml:"max_tool_calls,omitempty"`
	WallTimeSec         int   `yaml:"wall_time_sec,omitempty"`
	MaxTokens           int64 `yaml:"max_tokens,omitempty"`
	MaxCostMicrodollars int64 `yaml:"max_cost_microdollars,omitempty"`
}

func (c *RepairConfig) UnmarshalYAML(node *yaml.Node) error {
	type raw RepairConfig
	var decoded raw
	if err := node.Decode(&decoded); err != nil {
		return err
	}
	if decoded.MaxAttempts < 0 || decoded.MaxModelCalls < 0 || decoded.MaxToolCalls < 0 || decoded.WallTimeSec < 0 || decoded.MaxTokens < 0 || decoded.MaxCostMicrodollars < 0 {
		return fmt.Errorf("repair limits must be non-negative")
	}
	*c = RepairConfig(decoded)
	return nil
}

// Long-running execution modes.
const (
	LongRunningRenew   = "renew"
	LongRunningBounded = "bounded"
)

// LongRunningConfig controls how interactive executions treat work limits.
// In renew mode (the embedded default) the window limits are renewable: when
// one fills, progress is checked and the run continues; it pauses only after
// NoProgressWindows consecutive windows without progress (0 = default 2).
// Bounded mode keeps repair.* model/tool/time/token limits terminal. Zero
// disables a window dimension; negative values are invalid.
type LongRunningConfig struct {
	Mode               string           `yaml:"mode,omitempty"`
	Window             WorkWindowConfig `yaml:"window,omitempty"`
	NoProgressWindows  int              `yaml:"no_progress_windows,omitempty"`
	SubagentTimeoutSec int              `yaml:"subagent_timeout_sec,omitempty"`
	PersistToolRounds  *bool            `yaml:"persist_tool_rounds,omitempty"`
}

// WorkWindowConfig sizes one renewable work window.
type WorkWindowConfig struct {
	ToolRounds int   `yaml:"tool_rounds,omitempty"`
	ToolCalls  int   `yaml:"tool_calls,omitempty"`
	Seconds    int   `yaml:"seconds,omitempty"`
	Tokens     int64 `yaml:"tokens,omitempty"`
}

// Renewing reports whether work limits renew instead of ending the run. The
// embedded defaults select renew; an unset mode (a programmatic zero-value
// config) keeps the legacy bounded behavior.
func (c LongRunningConfig) Renewing() bool {
	return c.Mode == LongRunningRenew
}

// ToolRoundsPersisted reports whether session chat keeps tool rounds. The
// embedded defaults enable it; unset keeps the legacy ledger.
func (c LongRunningConfig) ToolRoundsPersisted() bool {
	return c.PersistToolRounds != nil && *c.PersistToolRounds
}

func (c *LongRunningConfig) UnmarshalYAML(node *yaml.Node) error {
	type raw LongRunningConfig
	var decoded raw
	if err := node.Decode(&decoded); err != nil {
		return err
	}
	switch decoded.Mode {
	case "", LongRunningRenew, LongRunningBounded:
	default:
		return fmt.Errorf("long_running.mode must be %q or %q, got %q", LongRunningRenew, LongRunningBounded, decoded.Mode)
	}
	w := decoded.Window
	if w.ToolRounds < 0 || w.ToolCalls < 0 || w.Seconds < 0 || w.Tokens < 0 || decoded.NoProgressWindows < 0 || decoded.SubagentTimeoutSec < 0 {
		return fmt.Errorf("long_running limits must be non-negative")
	}
	*c = LongRunningConfig(decoded)
	return nil
}

func (c *VerificationConfig) UnmarshalYAML(node *yaml.Node) error {
	type raw VerificationConfig
	var decoded raw
	if err := node.Decode(&decoded); err != nil {
		return err
	}
	if decoded.Mode != "" && decoded.Mode != verification.ModeReport && decoded.Mode != verification.ModeEnforce {
		return fmt.Errorf("verification.mode: must be %q or %q", verification.ModeReport, verification.ModeEnforce)
	}
	*c = VerificationConfig(decoded)
	return nil
}

type RouterConfig struct {
	// AgentLed leaves workflow choices and final wording to the active agent.
	AgentLed bool `yaml:"agent_led,omitempty"`
	// AdaptiveEffort maps request scope to a level only in explicit auto mode.
	AdaptiveEffort map[string]string `yaml:"adaptive_effort,omitempty"`
	LLMFallback    bool              `yaml:"llm_fallback,omitempty"`
	Enabled        bool              `yaml:"enabled,omitempty"`
	Model          agent.ModelConfig `yaml:"model,omitempty"`
	BudgetTokens   int               `yaml:"budget_tokens,omitempty"`
}

type SecurityConfig struct {
	DeniedPaths    []string `yaml:"denied_paths,omitempty"`
	ShellAllowList []string `yaml:"shell_allow_list,omitempty"`
	MaxExecTimeSec int      `yaml:"max_exec_time_sec,omitempty"`
}

type MemoryConfig struct {
	AgentManaged bool `yaml:"agent_managed,omitempty"`
	// ConfirmWrites asks before each memory_write. Off by default: the notes
	// are the agent's own files under the data directory, with backups.
	ConfirmWrites bool   `yaml:"confirm_writes,omitempty"`
	Enabled       bool   `yaml:"enabled,omitempty"`
	Backend       string `yaml:"backend,omitempty"`
	AutoExtract   bool   `yaml:"auto_extract,omitempty"`

	LayeredEnabled  *bool  `yaml:"layered_enabled,omitempty"`
	SemanticEnabled *bool  `yaml:"semantic_enabled,omitempty"`
	OrganizationID  string `yaml:"organization_id,omitempty"`
	// Zero leaves recall limits to the memory runtime's bounded defaults.
	ContextBudgetTokens int `yaml:"context_budget_tokens,omitempty"`
	MaxRecords          int `yaml:"max_records,omitempty"`
}

// LayeredMemoryEnabled preserves the legacy zero-value behavior for programmatic
// callers. The bundled YAML opts out; Enabled remains the master switch.
func (c MemoryConfig) LayeredMemoryEnabled() bool {
	return c.LayeredEnabled == nil || *c.LayeredEnabled
}

// SemanticMemoryEnabled requires explicit opt-in.
func (c MemoryConfig) SemanticMemoryEnabled() bool {
	return c.SemanticEnabled != nil && *c.SemanticEnabled
}

type SessionConfig struct {
	CostNoticeUSD        float64 `yaml:"cost_notice_usd"`
	UsageBackend         string  `yaml:"usage_backend,omitempty"` // auto (default), database, or files
	AutoResume           bool    `yaml:"auto_resume,omitempty"`
	MaxHistoryTurns      int     `yaml:"max_history_turns,omitempty"`
	MaxModelCallsPerTurn int     `yaml:"max_model_calls_per_turn,omitempty"`
	RecallPriorSummaries *bool   `yaml:"recall_prior_summaries,omitempty"`
	// HistoryScope is where search_sessions and read_history look for earlier
	// sessions: "all" projects of this data home (default) or "project".
	HistoryScope  string `yaml:"history_scope,omitempty"`
	ContextReport *bool  `yaml:"context_report,omitempty"`
}

func (c *SessionConfig) UnmarshalYAML(node *yaml.Node) error {
	type plain SessionConfig
	var decoded plain
	if err := node.Decode(&decoded); err != nil {
		return err
	}
	usd := decoded.CostNoticeUSD
	if math.IsNaN(usd) || usd*1_000_000 >= math.MaxInt64 || (usd != 0 && usd < 0.000001) {
		return fmt.Errorf("session.cost_notice_usd must be zero or a positive amount in range for microdollars")
	}
	switch decoded.HistoryScope {
	case "", "all", "project":
	default:
		return fmt.Errorf("session.history_scope must be all or project")
	}
	*c = SessionConfig(decoded)
	return nil
}

// RecallPriorSummariesEnabled preserves legacy programmatic callers. The bundled
// YAML requires an explicit opt-in to cross-session summaries.
func (c SessionConfig) RecallPriorSummariesEnabled() bool {
	return c.RecallPriorSummaries == nil || *c.RecallPriorSummaries
}

// ContextReportEnabled keeps transparent context metadata enabled unless an
// operator explicitly turns it off for rollback.
func (c SessionConfig) ContextReportEnabled() bool {
	return c.ContextReport == nil || *c.ContextReport
}

// DefaultModelsCatalogURL is the models.dev base URL; the catalog is fetched
// from <url>/api.json.
const DefaultModelsCatalogURL = "https://models.dev"

// ModelsCatalogConfig controls the models.dev catalog that supplies model
// prices, context windows, and /model picker entries.
type ModelsCatalogConfig struct {
	AutoRefresh *bool  `yaml:"auto_refresh,omitempty"`
	URL         string `yaml:"url,omitempty"`
}

// AutoRefreshEnabled keeps the background catalog refresh on unless an
// operator explicitly turns it off.
func (c ModelsCatalogConfig) AutoRefreshEnabled() bool {
	return c.AutoRefresh == nil || *c.AutoRefresh
}

// SourceURL returns the configured catalog base URL without a trailing slash.
func (c ModelsCatalogConfig) SourceURL() string {
	if url := strings.TrimRight(strings.TrimSpace(c.URL), "/"); url != "" {
		return url
	}
	return DefaultModelsCatalogURL
}

type MCPConfig struct {
	Discovery *bool `yaml:"discovery_enabled,omitempty"`

	// CallerConfigs and Strict are per-process settings from the run command
	// (--mcp-config, --strict-mcp-config); they are never read from YAML.
	// CallerConfigs servers are trusted without approval because the caller
	// supplied them. Strict skips project and user-scope MCP discovery.
	CallerConfigs []string `yaml:"-"`
	Strict        bool     `yaml:"-"`
}

// DiscoveryEnabled keeps project MCP discovery enabled unless an operator
// explicitly turns it off for rollback. Explicit agent MCP configuration is
// unaffected.
func (c MCPConfig) DiscoveryEnabled() bool {
	return c.Discovery == nil || *c.Discovery
}

// LearningConfig controls the self-learning distillation loop (PRD G-009,
// P3-001/002/003). The distillation model and prompt themselves live in
// learning.yaml (mirroring how router.yaml's model/prompt sit alongside this
// config's leaner RouterConfig), loaded separately by internal/learning.
type LearningConfig struct {
	Enabled          bool  `yaml:"enabled,omitempty"`
	PatternInjection *bool `yaml:"pattern_injection,omitempty"`
	// AutoDistill is reserved for a future automatic-trigger mode. Today,
	// chronos-code only ever runs distillation from the explicit
	// `chronos-code learn suggest` command — never silently in the
	// background — so this flag currently has no effect. It's kept so
	// learning.yaml can already declare the intended default without a
	// breaking schema change later.
	AutoDistill bool `yaml:"auto_distill,omitempty"`
	// MinSessionsBeforeDistill is the minimum number of traced sessions for
	// an agent before `learn suggest` will call the distillation model.
	MinSessionsBeforeDistill int `yaml:"min_sessions_before_distill,omitempty"`
	// ReviewBeforeApply is always honored: suggestions are never wired into
	// the active agent set until `chronos-code learn accept` runs. Kept as a
	// config field for schema parity with the PRD; disabling it has no
	// effect.
	ReviewBeforeApply bool   `yaml:"review_before_apply,omitempty"`
	OutputDir         string `yaml:"output_dir,omitempty"`
}

// PatternInjectionEnabled keeps approved learned-pattern context enabled
// unless an operator explicitly turns it off for rollback.
func (c LearningConfig) PatternInjectionEnabled() bool {
	return c.PatternInjection == nil || *c.PatternInjection
}

func Load(configPath string) (*Config, error) {
	base, err := loadEmbeddedDefaults()
	if err != nil {
		return nil, fmt.Errorf("load embedded defaults: %w", err)
	}

	projectDir, userDir, err := Discover()
	if err != nil {
		return nil, fmt.Errorf("discover config: %w", err)
	}

	if userDir != "" {
		if overlay, err := loadFromDir(userDir); err == nil {
			mergeConfig(base, overlay, "user")
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("load user config: %w", err)
		}
		userAgents, err := loadAgentDir(filepath.Join(userDir, "agents"))
		recordAgentFiles(base, filepath.Join(userDir, "agents"), userAgents)
		if err != nil {
			return nil, fmt.Errorf("load user agents: %w", err)
		}
		base.Agents = mergeAgents(base.Agents, userAgents)
		setAgentModelSources(base, userAgents, "user")
	}

	if projectDir != "" {
		if overlay, err := loadFromDir(projectDir); err == nil {
			mergeConfig(base, overlay, "project")
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("load project config: %w", err)
		}
		projectAgents, err := loadAgentDir(filepath.Join(projectDir, "agents"))
		recordAgentFiles(base, filepath.Join(projectDir, "agents"), projectAgents)
		if err != nil {
			return nil, fmt.Errorf("load project agents: %w", err)
		}
		base.Agents = mergeAgents(base.Agents, projectAgents)
		setAgentModelSources(base, projectAgents, "project")
		if learned, err := loadLearnedAgents(filepath.Join(projectDir, "learned", "agents")); err == nil {
			base.Agents = mergeLearnedAgents(base.Agents, learned)
		}
	}

	if configPath != "" {
		overlay, err := loadFromFile(configPath)
		if err != nil {
			return nil, fmt.Errorf("load config %s: %w", configPath, err)
		}
		mergeConfig(base, overlay, "cli")
	}

	injectSystemPrompts(base)
	agent.NormalizeFileConfig(&base.FileConfig)
	pruneUnknownSubAgents(base)

	return base, nil
}

// agentFileHint names the file an agent was loaded from, when known.
func agentFileHint(cfg *Config, id string) string {
	if path := cfg.agentFiles[strings.ToLower(id)]; path != "" {
		return " in " + path
	}
	return ""
}

// pruneUnknownSubAgents warns and drops entries that name no configured agent.
// Older exported agent files can still list roles that are no longer bundled.
func pruneUnknownSubAgents(cfg *Config) {
	known := make(map[string]bool, len(cfg.Agents))
	for _, a := range cfg.Agents {
		known[a.ID] = true
	}
	for i := range cfg.Agents {
		a := &cfg.Agents[i]
		kept := a.SubAgents[:0]
		for _, sub := range a.SubAgents {
			if known[sub] {
				kept = append(kept, sub)
				continue
			}
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("agent %q lists sub-agent %q, which is not defined; ignoring it. Remove it from that agent's sub_agents%s.", a.ID, sub, agentFileHint(cfg, a.ID)))
		}
		a.SubAgents = kept
	}
}

// loadAgentDir reads immediate YAML children as complete agent definitions.
// Directory entries are sorted to make newly added agent ordering stable.
func loadAgentDir(dir string) ([]agent.AgentConfig, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	var out []agent.AgentConfig
	for _, entry := range entries {
		ext := strings.ToLower(filepath.Ext(entry.Name()))
		if entry.IsDir() || (ext != ".yaml" && ext != ".yml") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read agent %s: %w", path, err)
		}
		var cfg agent.AgentConfig
		if err := yaml.Unmarshal(data, &cfg); err != nil {
			return nil, fmt.Errorf("parse agent %s: %w", path, err)
		}
		if strings.TrimSpace(cfg.ID) == "" {
			return nil, fmt.Errorf("parse agent %s: missing id", path)
		}
		out = append(out, cfg)
	}
	return out, nil
}

// recordAgentFiles notes the file each agent in dir was loaded from; agent
// files are named after the agent ID as `init` writes them.
func recordAgentFiles(cfg *Config, dir string, agents []agent.AgentConfig) {
	if cfg.agentFiles == nil {
		cfg.agentFiles = make(map[string]string)
	}
	for _, a := range agents {
		for _, ext := range []string{".yaml", ".yml"} {
			path := filepath.Join(dir, a.ID+ext)
			if _, err := os.Stat(path); err == nil {
				cfg.agentFiles[strings.ToLower(a.ID)] = path
				break
			}
		}
	}
}

// mergeAgents overlays complete agent definitions by case-insensitive ID.
// Replacements retain their original position; new agents append in source
// order so CLI and picker output remains deterministic.
func mergeAgents(base, overlay []agent.AgentConfig) []agent.AgentConfig {
	index := make(map[string]int, len(base))
	for i := range base {
		index[strings.ToLower(base[i].ID)] = i
	}
	for _, cfg := range overlay {
		key := strings.ToLower(cfg.ID)
		if i, ok := index[key]; ok {
			cfg.ID = base[i].ID
			base[i] = cfg
			continue
		}
		index[key] = len(base)
		base = append(base, cfg)
	}
	return base
}

func loadEmbeddedDefaults() (*Config, error) {
	data, err := defaults.ReadFile("config.yaml")
	if err != nil {
		return nil, fmt.Errorf("read embedded config.yaml: %w", err)
	}
	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse embedded config: %w", err)
	}
	setConfigSource(&cfg, "embedded")
	setAgentModelSources(&cfg, cfg.Agents, "embedded")
	return &cfg, nil
}

func loadFromDir(dir string) (*Config, error) {
	candidates := []string{
		filepath.Join(dir, "config.yaml"),
		filepath.Join(dir, "config.yml"),
		filepath.Join(dir, "agents.yaml"),
		filepath.Join(dir, "agents.yml"),
	}
	for _, path := range candidates {
		cfg, err := loadFromFile(path)
		if err == nil {
			return cfg, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	return nil, fmt.Errorf("no config found in %s: %w", dir, os.ErrNotExist)
}

func loadFromFile(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg Config
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return &cfg, nil
}

func injectSystemPrompts(cfg *Config) {
	for i := range cfg.Agents {
		if cfg.Agents[i].System != "" {
			continue
		}
		agentFile := fmt.Sprintf("agents/%s.yaml", cfg.Agents[i].ID)
		data, err := defaults.ReadFile(agentFile)
		if err != nil {
			continue
		}
		var agentDef struct {
			SystemPrompt string              `yaml:"system_prompt"`
			Progress     InteractiveProgress `yaml:"interactive_progress"`
			Instructions []string            `yaml:"instructions"`
		}
		if err := yaml.Unmarshal(data, &agentDef); err != nil {
			continue
		}
		cfg.Agents[i].System = agentDef.SystemPrompt
		if cfg.Agents[i].ID == "chronos-code" {
			cfg.InteractiveProgress = agentDef.Progress
		}
		if len(cfg.Agents[i].Instructions) == 0 && len(agentDef.Instructions) > 0 {
			cfg.Agents[i].Instructions = agentDef.Instructions
		}
	}
}

// loadLearnedAgents reads every *.yaml file under dir — each one a single
// agent.AgentConfig document written by `chronos-code learn accept` (PRD
// P3-002/003) — and returns them as a slice. A missing directory (no
// suggestions accepted yet) is not an error. Files that fail to parse, or
// parse without an id, are skipped rather than failing config load
// entirely: a malformed learned agent shouldn't block the whole harness from
// starting.
func loadLearnedAgents(dir string) ([]agent.AgentConfig, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []agent.AgentConfig
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".yaml") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var ac agent.AgentConfig
		if err := yaml.Unmarshal(data, &ac); err != nil || ac.ID == "" {
			continue
		}
		out = append(out, ac)
	}
	return out, nil
}

// mergeLearnedAgents appends learned agents whose ID isn't already present
// in existing, so a hand-authored agent of the same ID always wins over an
// accepted self-learning suggestion.
func mergeLearnedAgents(existing, learned []agent.AgentConfig) []agent.AgentConfig {
	seen := make(map[string]bool, len(existing))
	for _, a := range existing {
		seen[strings.ToLower(a.ID)] = true
	}
	for _, a := range learned {
		key := strings.ToLower(a.ID)
		if !seen[key] {
			existing = append(existing, a)
			seen[key] = true
		}
	}
	return existing
}

func mergeFileConfig(base, overlay *agent.FileConfig) {
	if len(overlay.Agents) > 0 {
		base.Agents = mergeAgents(base.Agents, overlay.Agents)
	}
	if len(overlay.Teams) > 0 {
		base.Teams = overlay.Teams
	}
	if overlay.SkillsDir != "" {
		base.SkillsDir = overlay.SkillsDir
	}
}

func mergeConfig(base, overlay *Config, source string) {
	mergeFileConfig(&base.FileConfig, &overlay.FileConfig)
	setAgentModelSources(base, overlay.Agents, source)
	if overlay.Defaults != nil {
		if base.Defaults == nil {
			base.Defaults = &agent.AgentConfig{}
		}
		mergeTypedSection(base.Defaults, *overlay.Defaults, overlay.set, "defaults")
	}
	mergeHooks(&base.Hooks, overlay.Hooks, source)
	base.Providers = mergeProviders(base.Providers, overlay.Providers)
	mergeTypedSection(&base.Router, overlay.Router, overlay.set, "router")
	mergeTypedSection(&base.Security, overlay.Security, overlay.set, "security")
	mergeTypedSection(&base.Memory, overlay.Memory, overlay.set, "memory")
	mergeTypedSection(&base.Session, overlay.Session, overlay.set, "session")
	mergeTypedSection(&base.Workspace, overlay.Workspace, overlay.set, "workspace")
	mergeTypedSection(&base.WebSearch, overlay.WebSearch, overlay.set, "web_search")
	mergeTypedSection(&base.Tools, overlay.Tools, overlay.set, "tools")
	mergeTypedSection(&base.Learning, overlay.Learning, overlay.set, "learning")
	mergeTypedSection(&base.Verification, overlay.Verification, overlay.set, "verification")
	mergeTypedSection(&base.Repair, overlay.Repair, overlay.set, "repair")
	mergeTypedSection(&base.LongRunning, overlay.LongRunning, overlay.set, "long_running")
	mergeTypedSection(&base.Ledger, overlay.Ledger, overlay.set, "ledger")
	mergeTypedSection(&base.Claims, overlay.Claims, overlay.set, "claims")
	mergeTypedSection(&base.RuntimeCaps, overlay.RuntimeCaps, overlay.set, "runtime_capabilities")
	mergeTypedSection(&base.Server, overlay.Server, overlay.set, "server")
	mergeTypedSection(&base.Retention, overlay.Retention, overlay.set, "retention")
	mergeTypedSection(&base.Models, overlay.Models, overlay.set, "models_catalog")
	if base.sources == nil {
		base.sources = make(map[string]string)
	}
	setConfigPaths(base.sources, overlay.set, source)
}

func setAgentModelSources(cfg *Config, agents []agent.AgentConfig, source string) {
	if cfg.agentModelSources == nil {
		cfg.agentModelSources = make(map[string]map[string]string)
	}
	for _, configured := range agents {
		id := strings.ToLower(configured.ID)
		if id == "" {
			continue
		}
		cfg.agentModelSources[id] = map[string]string{"provider": source, "model": source}
		if source != "embedded" && (configured.Model.Provider != "" || configured.Model.Model != "") {
			if cfg.agentModelPinned == nil {
				cfg.agentModelPinned = make(map[string]bool)
			}
			cfg.agentModelPinned[id] = true
		}
	}
}

// AgentModelPinned reports whether a user or project config explicitly sets
// the agent's provider or model, which automatic model routing must keep.
func (c *Config) AgentModelPinned(agentID string) bool {
	return c != nil && c.agentModelPinned[strings.ToLower(agentID)]
}

// PrimaryAgentModel returns the same primary-agent selection used by the
// orchestrator together with safe model provenance.
func (c *Config) PrimaryAgentModel() (id string, model agent.ModelConfig, providerSource, modelSource string) {
	if c == nil {
		return "", agent.ModelConfig{}, "unknown", "unknown"
	}
	index := -1
	for _, preferred := range []string{"chronos-code", "coder"} {
		for i := range c.Agents {
			if c.Agents[i].ID == preferred {
				index = i
				break
			}
		}
		if index >= 0 {
			break
		}
	}
	if index < 0 && len(c.Agents) > 0 {
		index = 0
	}
	if index < 0 {
		return "", agent.ModelConfig{}, "unknown", "unknown"
	}
	configured := c.Agents[index]
	sources := c.agentModelSources[strings.ToLower(configured.ID)]
	return configured.ID, configured.Model, firstSource(sources["provider"]), firstSource(sources["model"])
}

func firstSource(source string) string {
	if source == "" {
		return "unknown"
	}
	return source
}

// PrimaryModelSelected reports a process-local selection that should not be
// replaced by the bundled request-time model router.
func (c *Config) PrimaryModelSelected() bool { return c != nil && c.primaryModelSelected }

// OverridePrimaryModel applies process-local CLI/environment selection after
// YAML resolution and records the source shown by config show.
func (c *Config) OverridePrimaryModel(provider, model, providerSource, modelSource string) error {
	id, current, _, _ := c.PrimaryAgentModel()
	if id == "" {
		return fmt.Errorf("cannot override model: no primary agent is configured")
	}
	for i := range c.Agents {
		if c.Agents[i].ID != id {
			continue
		}
		if provider != "" && provider != current.Provider {
			current = agent.ModelConfig{Provider: provider}
			for _, configured := range c.Agents {
				if canonicalProvider(configured.Model.Provider) == canonicalProvider(provider) {
					current = configured.Model
					break
				}
			}
		}
		if provider != "" {
			current.Provider = provider
		}
		if model != "" {
			current.Model = model
			if current.Provider == "azure" {
				current.Deployment = model
			}
		}
		c.Agents[i].Model = current
		c.primaryModelSelected = true
		if c.agentModelSources == nil {
			c.agentModelSources = make(map[string]map[string]string)
		}
		sources := c.agentModelSources[strings.ToLower(id)]
		if sources == nil {
			sources = make(map[string]string)
			c.agentModelSources[strings.ToLower(id)] = sources
		}
		if providerSource != "" {
			sources["provider"] = providerSource
		}
		if modelSource != "" {
			sources["model"] = modelSource
		}
		return nil
	}
	return fmt.Errorf("cannot override model: primary agent %q is missing", id)
}

func canonicalProvider(provider string) string {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "claude":
		return "anthropic"
	case "codex":
		return "openai"
	case "azure-openai":
		return "azure"
	default:
		return strings.ToLower(strings.TrimSpace(provider))
	}
}

func setConfigSource(cfg *Config, source string) {
	cfg.sources = make(map[string]string, len(cfg.set))
	setConfigPaths(cfg.sources, cfg.set, source)
	setHookProvenance(&cfg.Hooks, source)
}

func setConfigPaths(sources map[string]string, set map[string]struct{}, source string) {
	for path := range set {
		isContainer := false
		for child := range set {
			if strings.HasPrefix(child, path+".") {
				isContainer = true
				break
			}
		}
		if !isContainer {
			sources[path] = source
		}
	}
}

// mergeTypedSection copies only YAML fields declared by the overlay. This
// keeps false, zero, empty strings, and empty collections distinct from omit.
func mergeTypedSection(base, overlay any, set map[string]struct{}, path string) {
	mergeTypedValue(reflect.ValueOf(base).Elem(), reflect.ValueOf(overlay), set, path)
}

func mergeTypedValue(base, overlay reflect.Value, set map[string]struct{}, path string) {
	for i := 0; i < base.NumField(); i++ {
		field := base.Type().Field(i)
		if !field.IsExported() {
			continue
		}
		name := strings.Split(field.Tag.Get("yaml"), ",")[0]
		if name == "" || name == "-" {
			continue
		}
		fieldPath := path + "." + name
		baseField := base.Field(i)
		overlayField := overlay.Field(i)
		if baseField.Kind() == reflect.Struct {
			mergeTypedValue(baseField, overlayField, set, fieldPath)
			continue
		}
		if _, ok := set[fieldPath]; ok {
			baseField.Set(overlayField)
		}
	}
}

func mergeHooks(base *HooksConfig, overlay HooksConfig, sources ...string) {
	source := ""
	if len(sources) > 0 {
		source = sources[0]
	}
	if source != "" {
		setHookProvenance(&overlay, source)
	}
	if overlay.preToolCallSet {
		base.PreToolCall = overlay.PreToolCall
		base.preToolCallSet = true
	}
	if overlay.postToolCallSet {
		base.PostToolCall = overlay.PostToolCall
		base.postToolCallSet = true
	}
	if overlay.userPromptSubmitSet {
		base.UserPromptSubmit = overlay.UserPromptSubmit
		base.userPromptSubmitSet = true
	}
}

func setHookProvenance(hooks *HooksConfig, source string) {
	for _, definitions := range [][]HookDef{hooks.PreToolCall, hooks.PostToolCall, hooks.UserPromptSubmit} {
		for i := range definitions {
			definitions[i].Source = source
			definitions[i].Digest = definitions[i].IdentityDigest()
		}
	}
}

// mergeProviders overlays provider-level overrides (currently just
// base_url) onto base, entry by entry, so a project config.yaml can
// override a single provider's base_url without needing to repeat every
// other provider the user config or embedded defaults already set.
func mergeProviders(base, overlay map[string]ProviderOverride) map[string]ProviderOverride {
	if len(overlay) == 0 {
		return base
	}
	if base == nil {
		base = make(map[string]ProviderOverride, len(overlay))
	}
	for name, ov := range overlay {
		if ov.BaseURL != "" {
			existing := base[name]
			existing.BaseURL = ov.BaseURL
			base[name] = existing
		}
	}
	return base
}
