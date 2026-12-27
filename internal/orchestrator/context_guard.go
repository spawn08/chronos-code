package orchestrator

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/spawn08/chronos-code/internal/modelsdev"
	"github.com/spawn08/chronos-code/internal/tokencache"
	"github.com/spawn08/chronos/engine/hooks"
	"github.com/spawn08/chronos/engine/model"
	"github.com/spawn08/chronos/sdk/agent"
	"github.com/spawn08/chronos/storage"
)

// contextGuardHook prevents token-explosion failures by trimming the request
// messages before every model call when they exceed the model's context limit.
// Unlike the SDK's enforceContextBudget (which runs once at session start),
// this guard fires on every model call — including follow-up rounds in the
// tool-calling loop where large tool results accumulate without any budget
// check.
type contextGuardHook struct {
	modelID string
	options contextGuardOptions
	tokens  tokencache.Cache

	// trims holds the last trimmed history per conversation (session and
	// invocation, see contextTrimKey) so later calls send
	// the same prefix. Providers with prompt caching (Anthropic) reuse a
	// cached prompt only when everything before the new messages is
	// byte-identical; recomputing the trim from the full history on every
	// call changes old messages each time and rewrites the whole cache.
	mu    sync.Mutex
	trims map[string]*contextTrim
	clock uint64
	// scale maps a model ID to provider-reported prompt tokens per locally
	// counted token. The local counter (o200k) undercounts newer Claude and
	// other non-OpenAI tokenizers by 20-30%, so the uncalibrated budget would
	// let requests run past the configured ceiling.
	scale map[string]float64
}

// contextTrim is a trimmed copy of the first baseLen request messages. A later
// request whose first baseLen messages hash to base reuses trimmed and appends
// only its newer messages.
type contextTrim struct {
	used    uint64 // recency stamp for eviction
	modelID string
	baseLen int
	base    [sha256.Size]byte
	trimmed []model.Message
	dropped []ContextSourceKind
}

// contextGuardHeadroom is the share of the budget left free after a trim, so
// the trimmed prefix can be reused for many calls before it must be rebuilt.
const contextGuardHeadroom = 0.2

// Calibration bounds and smoothing: one odd response (an unusual attachment)
// must not swing the budget. Calibration only ever shrinks the budget:
// providers differ in what their prompt count covers (Ollama and llama.cpp
// omit KV-cached tokens, for example), and an under-report must never let a
// request grow past the model's window.
const (
	minTokenScale       = 1.0
	maxTokenScale       = 2.0
	tokenScaleWeight    = 0.3
	minCalibrationCount = 4000
)

// guardEstimateMetadataKey carries the request's local token estimate from
// Before to After for calibration.
const guardBudgetMetadataKey = "chronos_code.context_guard_budget"

const guardEstimateMetadataKey = "chronos_code.context_guard_estimate"

type guardEstimate struct {
	modelID string
	tokens  int
}

// maxContextTrims bounds remembered conversations; the least recently used
// is forgotten first (finished subagent runs), which costs only a rebuild.
const maxContextTrims = 256

// contextGuardOptions accepts a configured context ceiling, clamped to the live
// model's known SDK window. Unknown deployments use the configured value;
// zero uses the SDK's known window or its default for unknown models.
// MaxOutputTokens is used only when the request does not specify MaxTokens.
type contextGuardOptions struct {
	ContextLimit    int
	MaxOutputTokens int
	Store           storage.Storage
}

const contextGuardMargin = 0.15

// The legacy tool count is intentionally ignored: definitions are measured on
// every call, including tools registered after hook construction.
func newContextGuardHook(modelID string, _ int, options ...contextGuardOptions) *contextGuardHook {
	h := &contextGuardHook{modelID: modelID}
	if len(options) > 0 {
		h.options = options[0]
	}
	return h
}

// ContextBudgetOverflowError means preflight could not fit a request without
// deleting the current task or tool progress. Recovery must change the budget
// or input; retrying the same request cannot help.
type ContextBudgetOverflowError struct {
	ModelID       string
	MessageTokens int
	BudgetTokens  int
	ContextLimit  int
	SchemaTokens  int
	OutputTokens  int
}

func (e *ContextBudgetOverflowError) Error() string {
	return fmt.Sprintf("context guard: messages (%d tokens) exceed safe model budget (%d tokens after schema/output reserve) for %s; compact history or reduce attachments", e.MessageTokens, e.BudgetTokens, e.ModelID)
}

func (e *ContextBudgetOverflowError) ContextBudgetExceeded() bool { return true }

func (h *contextGuardHook) Before(ctx context.Context, evt *hooks.Event) error {
	if evt == nil || evt.Type != hooks.EventModelCallBefore {
		return nil
	}
	req, ok := evt.Input.(*model.ChatRequest)
	if !ok || req == nil {
		return nil
	}

	modelID := req.Model
	if provider, ok := evt.Metadata["provider"].(model.Provider); modelID == "" && ok && provider != nil {
		modelID = provider.Model()
	}
	if modelID == "" {
		modelID = h.modelID
	}
	limits := modelsdev.LimitsFor(modelID)
	contextLimit := limits.Context
	if contextLimit == 0 {
		contextLimit, _ = model.KnownContextLimit(modelID)
	}
	if configured := h.options.ContextLimit; configured > 0 && (contextLimit == 0 || configured < contextLimit) {
		contextLimit = configured
	}
	// A reported deployment window beats a guessed default, but cannot
	// enlarge a configured or known model window.
	if provider, ok := evt.Metadata["provider"].(model.Provider); ok && provider != nil {
		if served, ok := model.ServedContextLimit(ctx, provider); ok && (contextLimit == 0 || served < contextLimit) {
			contextLimit = served
		}
	}
	if contextLimit == 0 {
		contextLimit = model.ContextLimit(modelID, 0)
	}

	baseCounter := h.tokens.ForModel(modelID)
	if evt.Metadata == nil {
		evt.Metadata = make(map[string]any)
	}
	evt.Metadata[tokenCounterMetadataKey] = requestTokenCounter{modelID: modelID, counter: baseCounter}
	counter := guardTokenCounter{baseCounter}
	schemaTokens := 0
	if len(req.Tools) > 0 {
		data, err := json.Marshal(req.Tools)
		if err != nil {
			return fmt.Errorf("context guard: encode tool schemas: %w", err)
		}
		schemaTokens += counter.CountString(string(data))
	}
	if req.ResponseFormat == "json_schema" && req.Metadata["json_schema"] != nil {
		data, err := json.Marshal(req.Metadata["json_schema"])
		if err != nil {
			return fmt.Errorf("context guard: encode output schema: %w", err)
		}
		schemaTokens += counter.CountString(string(data))
	}

	total := counter.CountTokens(req.Messages)
	scale := h.tokenScale(modelID)
	margin := contextLimit - int(float64(contextLimit)*(1-contextGuardMargin))
	isSummary := summaryRequest(req)
	if isSummary {
		// The SDK's summary allowance can be spent entirely on hidden
		// reasoning. Use spare room without squeezing out the source prompt.
		cap := capOutputTokens(modelID, min(16384, contextLimit/2), limits.Output)
		headroom := contextLimit - margin - int(math.Ceil(float64(total+schemaTokens)*scale))
		if headroom < 256 || cap < 256 {
			return fmt.Errorf("compaction has insufficient context space for a summary; original history was kept")
		}
		req.MaxTokens = min(cap, headroom)
	}
	outputTokens := req.MaxTokens
	if outputTokens <= 0 {
		outputTokens = capOutputTokens(modelID, h.options.MaxOutputTokens, limits.Output)
	}
	// Keep at least the existing safety margin for provider framing/tokenizer
	// differences, but never under-reserve an explicit output allowance.
	outputTokens = max(outputTokens, margin)
	// The ceiling is in provider tokens; convert it to local counter units.
	promptLimit := contextLimit - outputTokens
	if limits.Input > 0 {
		promptLimit = min(promptLimit, limits.Input)
	}
	effectiveLimit := int(float64(promptLimit)/scale) - schemaTokens
	pinnedTokens := 0
	for _, msg := range req.Messages {
		if msg.Role == model.RoleSystem && !msg.Uncached {
			pinnedTokens += messageTokens(counter, msg)
		}
	}
	evt.Metadata[guardBudgetMetadataKey] = map[string]any{"context_limit": contextLimit, "schema_tokens": schemaTokens, "output_reserve_tokens": outputTokens, "token_scale": scale, "message_budget_tokens": effectiveLimit, "pinned_tokens": pinnedTokens, "original_message_tokens": total}
	if effectiveLimit <= 0 || (isSummary && total > effectiveLimit) {
		return &ContextBudgetOverflowError{ModelID: modelID, MessageTokens: total, BudgetTokens: effectiveLimit, ContextLimit: contextLimit, SchemaTokens: schemaTokens, OutputTokens: outputTokens}
	}
	if isSummary {
		evt.Metadata[guardEstimateMetadataKey] = guardEstimate{modelID: modelID, tokens: total + schemaTokens}
		evt.Metadata["chronos_code.context_guard_trim"] = "none"
		return nil
	}
	trimKey := contextTrimKey(ctx)
	if trimmed, dropped, ok := h.reuseTrim(trimKey, modelID, effectiveLimit, counter, req.Messages); ok {
		for _, source := range dropped {
			contextSourceOmitted(ctx, source, ContextOmittedBudget)
		}
		req.Messages = trimmed
		evt.Metadata[guardEstimateMetadataKey] = guardEstimate{modelID: modelID, tokens: counter.CountTokens(trimmed) + schemaTokens}
		evt.Metadata["chronos_code.context_guard_trim"] = "reused"
		return nil
	}
	if total <= effectiveLimit {
		evt.Metadata[guardEstimateMetadataKey] = guardEstimate{modelID: modelID, tokens: total + schemaTokens}
		evt.Metadata["chronos_code.context_guard_trim"] = "none"
		return nil
	}
	protectedPrefix := 0
	for protectedPrefix < len(req.Messages) && req.Messages[protectedPrefix].Role == model.RoleSystem {
		protectedPrefix++
	}
	recoverable, err := recoverToolMessages(ctx, h.options.Store, req.Messages)
	if err != nil {
		return err
	}
	trimmed, droppedSources := trimMessages(counter, recoverable, protectedPrefix, effectiveLimit)
	if model.AnthropicThinkingBoundToConversation(modelID) {
		// Trimming edits earlier turns, so thinking kept from before it no
		// longer verifies. Later blocks bind to this remembered, append-only
		// history and stay valid.
		trimmed = model.StripAnthropicThinking(trimmed)
	}
	for _, source := range droppedSources {
		contextSourceOmitted(ctx, source, ContextOmittedBudget)
	}
	tokens := counter.CountTokens(trimmed)
	if tokens > effectiveLimit {
		return &ContextBudgetOverflowError{ModelID: modelID, MessageTokens: tokens,
			BudgetTokens: effectiveLimit, ContextLimit: contextLimit,
			SchemaTokens: schemaTokens, OutputTokens: outputTokens}
	}
	h.rememberTrim(trimKey, modelID, req.Messages, trimmed, droppedSources)
	evt.Metadata["chronos_code.context_guard_trim"] = "rebuilt"
	req.Messages = trimmed
	evt.Metadata[guardEstimateMetadataKey] = guardEstimate{modelID: modelID, tokens: tokens + schemaTokens}
	return nil
}

// tokenScale returns the calibrated provider/local token ratio for modelID,
// or 1 before any usage has been observed.
func (h *contextGuardHook) tokenScale(modelID string) float64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	if scale, ok := h.scale[modelID]; ok {
		return scale
	}
	return 1
}

// calibrate folds one call's provider-reported prompt size into modelID's
// scale. Small requests are skipped: fixed provider framing dominates them.
func (h *contextGuardHook) calibrate(modelID string, estimated, actual int) {
	if estimated < minCalibrationCount || actual <= 0 {
		return
	}
	observed := min(max(float64(actual)/float64(estimated), minTokenScale), maxTokenScale)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.scale == nil {
		h.scale = make(map[string]float64)
	}
	previous, ok := h.scale[modelID]
	if !ok {
		previous = 1
	}
	h.scale[modelID] = previous + tokenScaleWeight*(observed-previous)
}

// contextTrimKey identifies one conversation. Every top-level run (each user
// turn) gets a fresh invocation, so a top-level agent is keyed by session and
// role to keep its trim across turns. Subagents inherit the parent's session
// but are separate conversations, so a child run is keyed by its invocation;
// keying by session alone would let concurrent agents evict each other.
func contextTrimKey(ctx context.Context) string {
	identity, _ := agent.RunIdentityFromContext(ctx)
	session := storage.SessionFromContext(ctx)
	if identity.ParentInvocationID != "" {
		return storage.TenantFromContext(ctx) + "\x00" + session + "\x00child\x00" + identity.InvocationID
	}
	return storage.TenantFromContext(ctx) + "\x00" + session + "\x00role\x00" + identity.RoleID
}

// reuseTrim returns the remembered trimmed prefix plus the request's newer
// messages when the request still starts with the remembered history and the
// result fits the budget.
func (h *contextGuardHook) reuseTrim(key, modelID string, limit int, counter model.TokenCounter, messages []model.Message) ([]model.Message, []ContextSourceKind, bool) {
	h.mu.Lock()
	trim := h.trims[key]
	if trim != nil {
		h.clock++
		trim.used = h.clock
	}
	h.mu.Unlock()
	if trim == nil || trim.modelID != modelID || stableLen(messages) < trim.baseLen {
		return nil, nil, false
	}
	base, ok := hashMessages(messages[:trim.baseLen])
	if !ok || base != trim.base {
		return nil, nil, false
	}
	candidate := make([]model.Message, 0, len(trim.trimmed)+len(messages)-trim.baseLen)
	candidate = append(candidate, trim.trimmed...)
	// Opaque state is never fingerprinted or cached. Trimming removes whole
	// older turns, so retained assistant messages are a suffix of the originals.
	j := trim.baseLen
	for i := len(candidate) - 1; i >= 0; i-- {
		if candidate[i].Role != model.RoleAssistant {
			continue
		}
		for j > 0 && messages[j-1].Role != model.RoleAssistant {
			j--
		}
		if j == 0 {
			return nil, nil, false
		}
		j--
		candidate[i].ProviderState = messages[j].ProviderState
	}
	if model.AnthropicThinkingBoundToConversation(modelID) {
		candidate = model.StripAnthropicThinking(candidate)
	}
	candidate = append(candidate, messages[trim.baseLen:]...)
	if counter.CountTokens(candidate) > limit {
		return nil, nil, false
	}
	return candidate, trim.dropped, true
}

// rememberTrim stores trimmed as the reusable form of original. Trailing
// Uncached messages change on every call, so they are excluded from both.
func (h *contextGuardHook) rememberTrim(key, modelID string, original, trimmed []model.Message, dropped []ContextSourceKind) {
	baseLen, trimmedLen := stableLen(original), stableLen(trimmed)
	if len(original)-baseLen != len(trimmed)-trimmedLen {
		return
	}
	base, ok := hashMessages(original[:baseLen])
	if !ok {
		return
	}
	trim := &contextTrim{modelID: modelID, baseLen: baseLen, base: base,
		trimmed: append([]model.Message(nil), trimmed[:trimmedLen]...),
		dropped: append([]ContextSourceKind(nil), dropped...)}
	for i := range trim.trimmed {
		trim.trimmed[i].ProviderState = nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.trims == nil {
		h.trims = make(map[string]*contextTrim)
	}
	if _, exists := h.trims[key]; !exists && len(h.trims) >= maxContextTrims {
		oldest := ""
		for k, t := range h.trims {
			if oldest == "" || t.used < h.trims[oldest].used {
				oldest = k
			}
		}
		delete(h.trims, oldest)
	}
	h.clock++
	trim.used = h.clock
	h.trims[key] = trim
}

// stableLen is the number of messages before any trailing Uncached ones.
func stableLen(messages []model.Message) int {
	n := len(messages)
	for n > 0 && messages[n-1].Uncached {
		n--
	}
	return n
}

// The SDK omits binary content and scope flags from JSON. Hash each
// attachment separately so even moving bytes between two parts invalidates
// the prefix. Opaque assistant state is supplied by the current request.
func hashMessages(messages []model.Message) ([sha256.Size]byte, bool) {
	var sum [sha256.Size]byte
	digest := sha256.New()
	if err := json.NewEncoder(digest).Encode(messages); err != nil {
		return sum, false
	}
	for i, m := range messages {
		if m.ProviderState != nil && m.Role != model.RoleAssistant {
			return sum, false
		}
		if m.Uncached || m.TurnScoped {
			fmt.Fprintf(digest, "%d:%t:%t;", i, m.Uncached, m.TurnScoped)
		}
		for _, part := range m.Parts {
			hash := sha256.Sum256(part.Data)
			digest.Write(hash[:])
		}
		for _, audio := range m.Audio {
			hash := sha256.Sum256(audio.Data)
			digest.Write(hash[:])
		}
	}
	copy(sum[:], digest.Sum(nil))
	return sum, true
}

func (h *contextGuardHook) After(_ context.Context, evt *hooks.Event) error {
	if evt == nil || evt.Type != hooks.EventModelCallAfter || evt.Error != nil {
		return nil
	}
	estimate, ok := evt.Metadata[guardEstimateMetadataKey].(guardEstimate)
	if !ok {
		return nil
	}
	delete(evt.Metadata, guardEstimateMetadataKey)
	if resp, ok := evt.Output.(*model.ChatResponse); ok && resp != nil && resp.UsageKnown {
		h.calibrate(estimate.modelID, estimate.tokens, resp.Usage.PromptWindowTokens())
	}
	return nil
}

const tokenCounterMetadataKey = "chronos_code.token_counter"

type requestTokenCounter struct {
	modelID string
	counter model.TokenCounter
}

// Reuse preflight counts in both budget hooks, while counting the actual current
// request (including any trimming or changes made by intervening hooks).
func tokenCounterForEvent(evt *hooks.Event, modelID string) model.TokenCounter {
	if cached, ok := evt.Metadata[tokenCounterMetadataKey].(requestTokenCounter); ok && cached.modelID == modelID {
		return cached.counter
	}
	return model.NewTokenCounter(modelID)
}

// guardTokenCounter includes attachment text/data and call IDs omitted by the
// SDK counter. Non-image binary data is estimated by encoded byte size;
// exact provider-specific media accounting still belongs in the SDK.
type guardTokenCounter struct{ model.TokenCounter }

func (c guardTokenCounter) CountTokens(messages []model.Message) int {
	total := c.TokenCounter.CountTokens(messages)
	for _, m := range messages {
		total += c.CountString(m.ToolCallID)
		for _, call := range m.ToolCalls {
			total += c.CountString(call.ID)
		}
		for _, part := range m.Parts {
			total += c.CountString(part.Text) + c.CountString(part.FileName)
			switch part.Type {
			case "image", "input_image", "image_url":
				// Providers tokenize the image, not its URL or base64 text.
				// Use a fixed estimate when dimensions and detail are unknown.
				total += 1200
			default:
				total += c.CountString(part.ImageURL) + (len(part.Data)+2)/3
			}
		}
		for _, audio := range m.Audio {
			total += c.CountString(audio.Transcript) + (len(audio.Data)+2)/3
		}
	}
	return total
}

// messageTokens is the marginal cost of one message. CountTokens includes
// conversation framing even for an empty slice; pay it only once per request.
func messageTokens(counter model.TokenCounter, msg model.Message) int {
	return counter.CountTokens([]model.Message{msg}) - counter.CountTokens(nil)
}

// trimMessages shrinks tool payloads first, then removes only complete older
// user turns. The latest user message and every subsequent call/result stay.
func trimMessages(counter model.TokenCounter, messages []model.Message, protectedPrefix, budget int) ([]model.Message, []ContextSourceKind) {
	if budget <= 0 || counter == nil || protectedPrefix < 0 {
		return messages, nil
	}
	// Work on a copy so we don't mutate the original slice.
	msgs := make([]model.Message, len(messages))
	copy(msgs, messages)

	// Rebuild each preview from the original, avoiding nested truncation
	// envelopes and preserving original full-result references.
	total := counter.CountTokens(msgs)
	if total <= budget {
		return msgs, nil
	}
	// Leave room for more rounds, but not at the cost of standing guidance.
	limit := budget - int(float64(budget)*contextGuardHeadroom)
	for capBytes := maxToolResultBytes; total > limit; capBytes = max(256, capBytes/2) {
		for i, m := range messages {
			if m.Role == model.RoleTool && len(m.Content) > capBytes {
				content := cappedToolContent(m.Content, capBytes)
				saving := counter.CountString(msgs[i].Content) - counter.CountString(content)
				if saving > 0 {
					msgs[i].Content = content
					total -= saving
				}
				if total <= limit {
					break
				}
			}
		}
		if capBytes <= 256 {
			break
		}
	}
	var dropped []ContextSourceKind
	dropSources := func(sources []ContextSourceKind, threshold int) {
		for _, source := range sources {
			for i := 0; total > threshold && i < len(msgs); i++ {
				if msgs[i].Role != model.RoleSystem || msgs[i].Name == pinnedProjectRules || contextSourceFromMessage(msgs[i]) != source {
					continue
				}
				total -= messageTokens(counter, msgs[i])
				msgs = append(msgs[:i], msgs[i+1:]...)
				dropped = append(dropped, source)
				i--
			}
		}
	}
	dropSources(droppableContextSources, limit)
	protectedPrefix = 0
	for protectedPrefix < len(msgs) && msgs[protectedPrefix].Role == model.RoleSystem {
		protectedPrefix++
	}
	// A brief follow-up often depends on the user's earlier request. Tool
	// output can exhaust the window and force whole turns out of the request;
	// retain a few small user prompts even when their assistant/tool turns go.
	keepUserPrompts := false
	for i := len(msgs) - 1; i >= protectedPrefix; i-- {
		if rawUserMessage(msgs[i]) {
			keepUserPrompts = len(msgs[i].Content) <= 256
			break
		}
	}
	var droppedUserPrompts []model.Message
	// Advance through old turns once; move the retained suffix only at the end.
	start := protectedPrefix
	for total > limit {
		nextUser := -1
		for i := start + 1; i < len(msgs); i++ {
			if rawUserMessage(msgs[i]) {
				nextUser = i
				break
			}
		}
		if nextUser < 0 {
			break
		}
		if keepUserPrompts {
			for _, m := range msgs[start:nextUser] {
				if rawUserMessage(m) && len(m.Content) <= 4096 {
					droppedUserPrompts = append(droppedUserPrompts, m)
					if len(droppedUserPrompts) > 4 {
						droppedUserPrompts = droppedUserPrompts[1:]
					}
				}
			}
		}
		for _, m := range msgs[start:nextUser] {
			if m.Role == model.RoleSystem {
				msgs[protectedPrefix] = m
				protectedPrefix++
			} else {
				total -= messageTokens(counter, m)
			}
		}
		start = nextUser
	}
	if start > protectedPrefix {
		msgs = append(msgs[:protectedPrefix], msgs[start:]...)
	}
	// Skills and project instructions sit in the provider's system prompt:
	// dropping one invalidates the cached prompt after it and loses standing
	// guidance, so they go only after every older turn is gone.
	before := len(msgs)
	dropSources(lastResortContextSources, budget)
	if len(msgs) != before {
		// Room freed by dropping standing guidance must not be refilled with
		// old prompts: that would trade the guidance for older turns.
		droppedUserPrompts = nil
	}
	if total <= limit && len(droppedUserPrompts) > 0 {
		// Do not trade the live task or tool progress for an old prompt.
		for i := len(droppedUserPrompts) - 1; i >= 0 && i >= len(droppedUserPrompts)-4; i-- {
			prompt := droppedUserPrompts[i]
			size := messageTokens(counter, prompt)
			if total+size > limit {
				continue
			}
			msgs = append(msgs[:protectedPrefix], append([]model.Message{prompt}, msgs[protectedPrefix:]...)...)
			total += size
		}
	}
	return msgs, dropped
}

// These headers identify context generated by Chronos Code at request time.
// Only this best-effort context may be dropped under pressure; static prompts,
// the current user task, attachments, and tool-call progress remain intact.
var droppableContextSources = []ContextSourceKind{
	ContextSourceDiagnostics,
	ContextSourceGraphPrediction,
	ContextSourceRepositoryContext,
	ContextSourceSessionSummaries,
	ContextSourceMemory,
	ContextSourceLearnedPattern,
	ContextSourceUserHook,
}

// lastResortContextSources are droppable request-time context that the guard
// removes only when trimming old turns was not enough.
var lastResortContextSources = []ContextSourceKind{
	ContextSourceSkills,
	ContextSourceProjectDocs,
}

func contextSourceFromMessage(message model.Message) ContextSourceKind {
	for _, candidate := range []struct {
		prefix string
		source ContextSourceKind
	}{
		{"Fresh LSP diagnostics for referenced files", ContextSourceDiagnostics},
		{"[Pre-loaded context]", ContextSourceGraphPrediction},
		{"[Repository context]", ContextSourceRepositoryContext},
		{"Relevant context from prior sessions:", ContextSourceSessionSummaries},
		{layerDataHeader, ContextSourceMemory},
		{"Known project/user/feedback notes", ContextSourceMemory},
		{"Learned pattern advisory only", ContextSourceLearnedPattern},
		{"<skill", ContextSourceSkills},
		{"<user_hook_context>", ContextSourceUserHook},
		{"<project_instructions", ContextSourceProjectDocs},
	} {
		if strings.HasPrefix(message.Content, candidate.prefix) {
			return candidate.source
		}
	}
	return ""
}

func hasUserOrAssistant(messages []model.Message, from int) bool {
	for i := from; i < len(messages); i++ {
		switch messages[i].Role {
		case model.RoleUser, model.RoleAssistant:
			return true
		}
	}
	return false
}

// maxToolResultBytes is the serialized size target for a tool result. Payloads
// exceeding this are truncated before they enter the message history; existing
// artifact references remain indivisible and subject to the request budget.
// This is a last-resort safety net — toolcompress should compress before
// this limit is reached, but some paths (MCP tools, incctx injections)
// can bypass compression.
const maxToolResultBytes = 100 << 10 // 100 KB

// wrapToolResultCap installs a size-limiting wrapper on every tool so that
// result payloads are bounded to maxToolResultBytes in the conversation.
// This runs after toolcompress (which evicts large results to
// storage) as a safety net for results that bypass compression.
func wrapToolResultCap(a *agent.Agent) {
	for _, def := range a.Tools.List() {
		if def.Handler == nil {
			continue
		}
		orig := def.Handler
		wrapped := *def
		wrapped.Handler = func(ctx context.Context, args map[string]any) (any, error) {
			result, err := orig(ctx, args)
			if result == nil {
				return result, err
			}
			recovered, recoveryErr := recoverAndCapToolResult(ctx, a.Storage, result)
			return recovered, errors.Join(err, recoveryErr)
		}
		a.Tools.Register(&wrapped)
	}
}

func capResult(result any) any {
	if s, ok := result.(string); ok {
		result = strings.ToValidUTF8(s, "\uFFFD")
	}
	data, err := json.Marshal(result)
	if err != nil {
		return map[string]any{"error": "tool result is not JSON serializable", "truncated": true}
	}
	if len(data) <= maxToolResultBytes {
		return result
	}
	if content, ok := result.(string); ok {
		data = []byte(content)
	}
	return cappedResult(data, maxToolResultBytes)
}

func cappedToolContent(content string, limit int) string {
	data, _ := json.Marshal(cappedResult([]byte(strings.ToValidUTF8(content, "\uFFFD")), limit))
	return string(data)
}

// cappedResult bounds the entire serialized envelope, including JSON escaping
// and metadata. It carries real reference fields forward, never inventing a
// storage key for content that has not actually been externalized.
func cappedResult(data []byte, limit int) map[string]any {
	out := map[string]any{"truncated": true, "total_bytes": len(data), "shown_bytes": 0, "preview": ""}
	var object map[string]any
	if json.Unmarshal(data, &object) == nil {
		for _, key := range []string{"artifact_refs", "storage_key", "artifact_id", "artifact_path", "artifact_uri", "full_content_ref", "full_size_bytes", "total_bytes"} {
			if value, ok := object[key]; ok {
				out[key] = value
			}
		}
	}
	if refs := resultReferences(object); len(refs) > 0 {
		out["artifact_refs"] = refs
	}
	// References are indivisible. If they alone exceed a request-time preview
	// target, keep them; the guard will reject the still-oversized request.
	preview := strings.ToValidUTF8(string(data), "\uFFFD")
	lo, hi := 0, min(len(preview), limit)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		out["preview"] = utf8Prefix(preview, mid)
		out["shown_bytes"] = len(out["preview"].(string))
		encoded, _ := json.Marshal(out)
		if len(encoded) <= limit {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	out["preview"] = utf8Prefix(preview, lo)
	out["shown_bytes"] = len(out["preview"].(string))
	return out
}

func utf8Prefix(s string, n int) string {
	if n >= len(s) {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

const summaryToolRecoveryBytes = 1000

// Keep real references before content in serialized tool messages: the SDK's
// summary renderer retains only the first 1,000 bytes of each result.
func resultReferences(object map[string]any) map[string]any {
	refs := map[string]any{}
	if nested, ok := object["artifact_refs"].(map[string]any); ok {
		for key, value := range nested {
			refs[key] = value
		}
	}
	for _, key := range []string{"artifact_id", "storage_key", "artifact_path", "artifact_uri", "full_content_ref"} {
		if value, ok := object[key]; ok {
			refs[key] = value
		}
	}
	return refs
}

func recoverAndCapToolResult(ctx context.Context, store storage.Storage, result any) (any, error) {
	data, err := json.Marshal(result)
	if err != nil || len(data) <= summaryToolRecoveryBytes {
		return capResult(result), nil
	}
	var object map[string]any
	if original, ok := result.(map[string]any); ok {
		object = make(map[string]any, len(original)+2)
		for key, value := range original {
			object[key] = value
		}
	} else if text, ok := result.(string); ok {
		_ = json.Unmarshal([]byte(text), &object)
	}
	refs := resultReferences(object)
	if len(refs) == 0 {
		if _, ok := store.(storage.SessionFileStore); ok && storage.SessionFromContext(ctx) != "" {
			id := fmt.Sprintf("tool:%x", sha256.Sum256(data))
			if err := saveArtifact(ctx, store, id, result); err != nil {
				return result, fmt.Errorf("persist tool result before reduction: %w", err)
			}
			refs["artifact_id"] = id
		}
	}
	if len(refs) == 0 {
		return capResult(result), nil
	}
	if object == nil {
		object = map[string]any{"content": result}
	}
	object["artifact_refs"] = refs
	if id, ok := refs["artifact_id"]; ok {
		object["artifact_id"] = id
	}
	return capResult(object), nil
}

func recoverToolMessages(ctx context.Context, store storage.Storage, messages []model.Message) ([]model.Message, error) {
	recovered := append([]model.Message(nil), messages...)
	for i, msg := range messages {
		if msg.Role != model.RoleTool || len(msg.Content) <= summaryToolRecoveryBytes {
			continue
		}
		value, err := recoverAndCapToolResult(ctx, store, msg.Content)
		if err != nil {
			return nil, err
		}
		if text, ok := value.(string); ok {
			recovered[i].Content = text
			continue
		}
		data, err := json.Marshal(value)
		if err != nil {
			return nil, fmt.Errorf("encode recoverable tool result: %w", err)
		}
		recovered[i].Content = string(data)
	}
	return recovered, nil
}
