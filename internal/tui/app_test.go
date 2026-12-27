package tui

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/spawn08/chronos/engine/model"
	chronosstream "github.com/spawn08/chronos/engine/stream"
	"github.com/spawn08/chronos/engine/tool"
	"github.com/spawn08/chronos/sdk/agent"

	"github.com/spawn08/chronos-code/internal/budget"
	"github.com/spawn08/chronos-code/internal/config"
	"github.com/spawn08/chronos-code/internal/execution"
	"github.com/spawn08/chronos-code/internal/memory"
	"github.com/spawn08/chronos-code/internal/modelinfo"
	"github.com/spawn08/chronos-code/internal/orchestrator"
	"github.com/spawn08/chronos-code/internal/verification"
)

type approvalInstallerStub struct {
	handler tool.ApprovalFunc
	calls   int
}

func (s *approvalInstallerStub) SetApprovalHandler(handler tool.ApprovalFunc) {
	s.handler = handler
	s.calls++
}

func newTestAppModel(t testing.TB) *appModel {
	t.Helper()
	return newTestAppModelWith(t, nil)
}

// newTestAppModelWith lets a test adjust the config before the orchestrator
// is built.
func newTestAppModelWith(t testing.TB, configure func(*config.Config)) *appModel {
	t.Helper()
	root := t.TempDir()
	// auth.NewStore() and the provider-env precedence chain (see
	// internal/auth/resolve.go) read $HOME and real provider env vars, not
	// this test's config. Isolate both so signedIn()/AuthorizedProviders()
	// don't pick up whatever the machine running the test happens to have
	// stored (a real keychain entry or exported API key), which would make
	// status-bar-dependent assertions pass or fail based on host state.
	t.Setenv("HOME", root)
	for _, env := range []string{
		"ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN",
		"CODEX_ACCESS_TOKEN", "OPENAI_API_KEY",
		// modelinfo.LiveProviders() env vars: without clearing these, a
		// developer machine with e.g. AZURE_OPENAI_API_KEY exported in its
		// shell would leak into AuthorizedProviders and make Ctrl+M model
		// picker tests fire real live network requests (fetchModelPickerLiveCmd).
		"GEMINI_API_KEY", "GOOGLE_API_KEY", "MISTRAL_API_KEY", "AZURE_OPENAI_API_KEY",
		"AZURE_OPENAI_ENDPOINT", "AZURE_OPENAI_DEPLOYMENT", "AZURE_OPENAI_API_VERSION",
		"GROQ_API_KEY", "TOGETHER_API_KEY", "DEEPSEEK_API_KEY", "OPENROUTER_API_KEY",
		"FIREWORKS_API_KEY", "PERPLEXITY_API_KEY", "ANYSCALE_API_KEY",
	} {
		t.Setenv(env, "")
	}
	indexOnStart := false
	cfg := &config.Config{
		FileConfig: agent.FileConfig{
			Defaults: &agent.AgentConfig{Storage: agent.StorageConfig{
				Backend: "sqlite",
				DSN:     filepath.Join(root, "sessions.db"),
			}},
			Agents: []agent.AgentConfig{{
				ID:   "coder",
				Name: "Coder",
				// No APIKey: AuthorizedProviders must not see this agent's
				// config-based key as a credential — the env vars are cleared
				// above and this agent is never called in TUI unit tests.
				Model: agent.ModelConfig{
					Provider: "openai",
					Model:    "gpt-4o-mini",
				},
			}},
		},
		Workspace: config.WorkspaceConfig{Root: root, IndexOnStart: &indexOnStart},
	}
	if configure != nil {
		configure(cfg)
	}
	orch, err := orchestrator.New(context.Background(), cfg, "")
	if err != nil {
		t.Fatalf("orchestrator.New() error = %v", err)
	}
	t.Cleanup(func() {
		if err := orch.Close(); err != nil {
			t.Errorf("orchestrator.Close() error = %v", err)
		}
	})

	ta := newComposer()
	// Startup announcements have dedicated tests; keep component fixtures empty.
	return &appModel{
		orch:             orch,
		ctx:              context.Background(),
		cancel:           func() {},
		input:            ta,
		history:          NewHistory(),
		announcedSession: orch.CurrentSessionID(),
		clipboardRead:    func() (string, error) { return "", fmt.Errorf("unexpected clipboard read") },
		clipboardWrite:   func(string) error { return fmt.Errorf("unexpected clipboard write") },
		mouseCapture:     true,
	}
}

func TestFrameTiming_Stats_Empty(t *testing.T) {
	var ft frameTiming
	got := ft.stats()
	if !strings.Contains(got, "no frame timing data") {
		t.Errorf("empty frameTiming.stats() = %q, want 'no frame timing data' message", got)
	}
}

func TestExecutionControlsAreTypedAndNeverReuseOriginalRequest(t *testing.T) {
	if !controlEligible(controlRetry, execution.StopProviderRetryable) || !controlEligible(controlRetry, execution.StopTimeout) {
		t.Fatal("transient stop reasons must permit retry")
	}
	if controlEligible(controlRetry, execution.StopVerificationFailed) || controlEligible(controlResume, execution.StopPolicyDenied) {
		t.Fatal("unsafe stop reasons permitted an automatic control")
	}
	control := executionControl{Kind: controlResume, TaskID: "task-7", StopReason: execution.StopVerificationFailed}
	prompt := control.prompt()
	if !strings.Contains(prompt, "task-7") || !strings.Contains(prompt, "Do not repeat completed tool calls or committed side effects") {
		t.Fatalf("safe resume prompt = %q", prompt)
	}
}

func TestOperationalStatusBoundsSpecialists(t *testing.T) {
	m := &appModel{width: 120, operational: orchestrator.OperationalSnapshot{
		PermissionMode: "prompt", VerificationMode: verification.ModeEnforce,
		ActiveSpecialists: []orchestrator.SpecialistSnapshot{{AgentID: "one"}, {AgentID: "two"}, {AgentID: "three"}, {AgentID: "four"}},
	}}
	got := m.renderOperationalBar()
	if strings.Contains(got, "@four") || !strings.Contains(got, "+1") {
		t.Fatalf("operational status was not bounded: %q", got)
	}
}

func TestVerificationBlockedCompletionIsAnError(t *testing.T) {
	err := completionError(orchestrator.ExecutionCompletion{
		StopReason:   execution.StopSuccess,
		Verification: verification.Decision{Allowed: false, Disagreement: true},
	})
	if err == nil || !strings.Contains(err.Error(), string(execution.StopVerificationFailed)) {
		t.Fatalf("completionError() = %v", err)
	}
}

func TestFrameTiming_Stats_WithSamples(t *testing.T) {
	var ft frameTiming
	for i := 0; i < 10; i++ {
		ft.samples[i] = time.Duration(i+1) * time.Millisecond
		ft.sampleIdx = (i + 1) % frameTimingSamples
		ft.sampleCount = i + 1
	}
	got := ft.stats()
	if !strings.Contains(got, "10 samples") {
		t.Errorf("frameTiming.stats() = %q, want '10 samples'", got)
	}
	if !strings.Contains(got, "p50=") || !strings.Contains(got, "p95=") || !strings.Contains(got, "p99=") {
		t.Errorf("frameTiming.stats() = %q, want p50/p95/p99 labels", got)
	}
}

func TestFrameTiming_RecordCycle(t *testing.T) {
	var ft frameTiming
	ft.recordUpdateStart()
	time.Sleep(time.Microsecond)
	ft.recordViewEnd()
	if ft.sampleCount != 1 {
		t.Fatalf("sampleCount = %d, want 1", ft.sampleCount)
	}
	if ft.samples[0] <= 0 {
		t.Errorf("samples[0] = %v, want > 0", ft.samples[0])
	}
}

func TestFrameTiming_RecordViewEnd_NoStart(t *testing.T) {
	var ft frameTiming
	ft.recordViewEnd()
	if ft.sampleCount != 0 {
		t.Errorf("sampleCount = %d after recordViewEnd with no start, want 0", ft.sampleCount)
	}
}

func TestFrameTiming_Wraps(t *testing.T) {
	var ft frameTiming
	for i := 0; i < frameTimingSamples+20; i++ {
		ft.recordUpdateStart()
		ft.recordViewEnd()
	}
	if ft.sampleCount != frameTimingSamples {
		t.Errorf("sampleCount = %d after %d cycles, want %d", ft.sampleCount, frameTimingSamples+20, frameTimingSamples)
	}
}

func TestRenderTranscript_CachesBlocks(t *testing.T) {
	m := &appModel{}
	m.appendBlock("block-A")
	m.appendBlock("block-B")

	first := m.renderTranscript()
	if m.finalizedDirty || m.finalizedText == "" {
		t.Fatal("renderTranscript() did not cache finalized transcript")
	}

	m.appendBlock("block-C")
	got := m.renderTranscript()
	if got == first || !strings.Contains(got, "block-A") || !strings.Contains(got, "block-C") {
		t.Errorf("renderTranscript() = %q, want all blocks present", got)
	}
}

func TestRenderTurnItems_CachesMarkdownByWidth(t *testing.T) {
	m := &appModel{activeTurnItems: []turnItem{{kind: turnItemText, content: "hello"}}}
	_ = m.renderTurnItems()
	if m.activeTurnItems[0].rendered != "hello" {
		t.Fatalf("rendered text = %q, want hello", m.activeTurnItems[0].rendered)
	}
	m.invalidateRenderCache()
	if m.activeTurnItems[0].rendered != "" {
		t.Fatal("width invalidation retained active markdown cache")
	}
}

func TestLiveStreamDefersMarkdownUntilFinalize(t *testing.T) {
	m := newTestAppModel(t)
	_, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m.sending = true
	m.appendTurnText("use **bold** now")
	if live := m.renderTurnItems(); !strings.Contains(live, "**bold**") {
		t.Fatalf("live stream applied markdown early: %q", live)
	}

	m.sending = false
	m.activeTurnItems[0].rendered = ""
	settled := m.renderTurnItems()
	if strings.Contains(settled, "**bold**") {
		t.Fatalf("finalized turn kept markdown markers: %q", settled)
	}
	if !strings.Contains(settled, "bold") {
		t.Fatalf("finalized turn lost text: %q", settled)
	}
}

func TestAppendWrappedTextRewrapsOnlyTheLastLine(t *testing.T) {
	const width = 20
	base := "hello world this is a wrapping line of text"
	existing := wrapText(base, width)
	got := appendWrappedText(existing, " more", width)
	want := wrapText(base+" more", width)
	if got != want {
		t.Fatalf("incremental wrap diverged:\ngot  %q\nwant %q", got, want)
	}
}

func TestViewReusesTranscriptWhileTyping(t *testing.T) {
	m := newTestAppModel(t)
	_, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m.appendBlock("stable history")
	m.refreshViewport()
	_ = m.View()
	if !m.viewportViewValid {
		t.Fatal("View did not cache the transcript pane")
	}
	m.input.SetValue("typing does not rebuild history")
	m.resizeViewport()
	if !m.viewportViewValid {
		t.Fatal("composer input invalidated the transcript pane")
	}
}

func TestInvalidateRenderCache(t *testing.T) {
	m := &appModel{}
	m.appendBlock("a")
	m.appendBlock("b")
	_ = m.renderTranscript()
	if m.finalizedText == "" {
		t.Fatal("finalized transcript was not cached")
	}
	m.invalidateRenderCache()
	if m.finalizedText != "" || !m.finalizedDirty {
		t.Errorf("finalized cache was not invalidated: text=%q dirty=%v", m.finalizedText, m.finalizedDirty)
	}
}

func TestAppendBlockBoundsTranscriptMemory(t *testing.T) {
	m := &appModel{}
	m.appendBlock(strings.Repeat("x", maxTranscriptBytes))
	m.appendBlock("latest")

	if len(m.blocks) != 1 || m.blocks[0] != "latest" {
		t.Fatalf("bounded blocks = %d, %q; want only latest", len(m.blocks), m.blocks[0])
	}
	if m.blockBytes != len("latest") || m.trimmedBlocks != 1 {
		t.Fatalf("block accounting = %d bytes, %d trimmed", m.blockBytes, m.trimmedBlocks)
	}
	if got := m.renderTranscript(); !strings.Contains(got, "older transcript blocks omitted") {
		t.Errorf("trimmed transcript has no omission marker: %q", got)
	}
}

// TestComposer_ShiftEnterInsertsNewlineWithoutRepeatingPrompt covers
// Shift+Enter as a newline key and verifies only the first composer line
// carries the "❯" prompt.
func TestComposer_ShiftEnterInsertsNewlineWithoutRepeatingPrompt(t *testing.T) {
	m := &appModel{input: newComposer()}
	m.input.Focus()
	m.input.SetWidth(40)
	m.input.SetValue("first")

	_, _ = m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModShift})
	m.input.InsertString("second")

	if got := m.input.Value(); got != "first\nsecond" {
		t.Fatalf("input.Value() = %q, want newline inserted by shift+enter", got)
	}
	view := ansi.Strip(m.input.View())
	if n := strings.Count(view, "❯"); n != 1 {
		t.Errorf("prompt appears %d times, want 1 (first line only):\n%s", n, view)
	}
}

// TestHandleKey_AltEnterQueuesWhileSending covers AC-2: Alt+Enter while a
// turn is streaming captures the input into queuedMessages instead of
// inserting a newline.
func TestHandleKey_AltEnterQueuesWhileSending(t *testing.T) {
	ta := textarea.New()
	ta.SetValue("follow-up message")
	m := &appModel{input: ta, sending: true}

	_, _ = m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModAlt})

	if got := m.queuedMessages; len(got) != 1 || got[0] != "follow-up message" {
		t.Errorf("queuedMessages = %q, want one follow-up", got)
	}
	if m.input.Value() != "" {
		t.Errorf("input.Value() = %q after queuing, want empty", m.input.Value())
	}
}

// TestHandleKey_AltEnterDoesNotQueueWhenIdle covers the negative case: with
// no turn streaming, Alt+Enter must not touch queuedMessages (it falls
// through to the textarea's own insert-newline binding instead).
func TestHandleKey_AltEnterDoesNotQueueWhenIdle(t *testing.T) {
	ta := textarea.New()
	ta.SetValue("still typing")
	m := &appModel{input: ta, sending: false}

	_, _ = m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModAlt})

	if len(m.queuedMessages) != 0 {
		t.Errorf("queuedMessages = %q, want empty when not sending", m.queuedMessages)
	}
}

func TestCtrlLOpensLoginWizard(t *testing.T) {
	m := newTestAppModel(t)
	_, cmd := m.Update(tea.KeyPressMsg{Code: 'l', Mod: tea.ModCtrl})
	if cmd != nil {
		t.Fatal("login shortcut returned a command")
	}
	if m.wizard == nil {
		t.Fatal("Ctrl+L did not open the login wizard")
	}
	view := m.wizard.View()
	if !strings.Contains(view, "ChatGPT / Codex") || !strings.Contains(view, "API key") {
		t.Fatalf("login wizard = %q, want Claude/Codex/API key options", view)
	}
}

func TestHandleKey_V2PickerShortcuts(t *testing.T) {
	tests := []struct {
		name        string
		msg         tea.KeyPressMsg
		wantHeading string
		// Ctrl+M also kicks off fetchModelPickerLiveCmd (a bounded,
		// asynchronous live model list fetch) so the picker opens instantly
		// with the static registry and upgrades in place once that lands —
		// see modelPickerLiveMsg. Ctrl+A/Ctrl+/ stay fully synchronous.
		wantCmd bool
	}{
		{name: "Ctrl+A", msg: tea.KeyPressMsg{Code: 'a', Mod: tea.ModCtrl}, wantHeading: "Switch agent:"},
		{name: "Ctrl+M", msg: tea.KeyPressMsg{Code: 'm', Mod: tea.ModCtrl}, wantHeading: "Switch model", wantCmd: true},
		{name: "Ctrl+/", msg: tea.KeyPressMsg{Code: '/', Mod: tea.ModCtrl}, wantHeading: "Commands:"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := newTestAppModel(t)
			_, cmd := m.Update(tt.msg)
			if (cmd != nil) != tt.wantCmd {
				t.Fatalf("picker shortcut returned a command = %v, want %v", cmd != nil, tt.wantCmd)
			}
			if m.picker == nil {
				t.Fatal("picker shortcut did not open a picker")
			}
			if !strings.Contains(m.picker.heading, tt.wantHeading) {
				t.Errorf("picker heading = %q, want it to contain %q", m.picker.heading, tt.wantHeading)
			}
		})
	}
}

func TestHandleKey_EnterSubmitsWithoutOpeningModelPicker(t *testing.T) {
	m := newTestAppModel(t)
	oldSessionID := m.orch.CurrentSessionID()
	m.blocks = []string{"clear me"}
	m.lastKnownUsage.PromptTokens = 10
	m.queuedMessages = []string{"stale follow-up"}
	m.input.SetValue("/clear")

	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})

	if cmd != nil {
		t.Fatal("/clear submission returned a command")
	}
	if m.picker != nil {
		t.Fatal("Enter opened a picker")
	}
	if len(m.blocks) != 0 {
		t.Errorf("Enter did not submit /clear; blocks = %v", m.blocks)
	}
	if got := m.orch.CurrentSessionID(); got == oldSessionID || got == "" {
		t.Errorf("/clear session ID = %q, want a new non-empty ID", got)
	}
	if m.lastKnownUsage.PromptTokens != 0 {
		t.Errorf("/clear retained last usage: %+v", m.lastKnownUsage)
	}
	if len(m.queuedMessages) != 0 {
		t.Errorf("/clear retained queued messages: %q", m.queuedMessages)
	}
}

func TestHandleModelCommand_InfersActiveProviderForUnknownLiveModel(t *testing.T) {
	m := newTestAppModel(t)

	m.handleModelCommand("new-live-model")

	provider, modelID := m.orch.ActiveModelInfo()
	if provider != "openai" || modelID != "new-live-model" {
		t.Errorf("active model = %s/%s, want openai/new-live-model", provider, modelID)
	}
}

func TestHandleThinkCommand(t *testing.T) {
	m := newTestAppModel(t)
	if got := m.orch.ThinkingLevel(); got != "off" {
		t.Fatalf("default thinking = %q, want off", got)
	}

	m.handleThinkCommand("high")
	if got := m.orch.ThinkingLevel(); got != "high" {
		t.Fatalf("thinking after /think high = %q, want high", got)
	}
	if !m.orch.ActiveAgent().ReasoningConfig.Enabled || m.orch.ActiveAgent().ReasoningConfig.BudgetTokens != 10000 {
		t.Fatalf("reasoning config = %#v", m.orch.ActiveAgent().ReasoningConfig)
	}

	m.handleThinkCommand("off")
	if got := m.orch.ThinkingLevel(); got != "off" {
		t.Fatalf("thinking after /think off = %q, want off", got)
	}

	m.handleThinkCommand("nope")
	got := strings.Join(m.blocks, "\n")
	if !strings.Contains(got, "invalid") {
		t.Fatalf("invalid /think should report an error, got %q", got)
	}
}

func TestContextUsageSegmentUsesFinalModelCall(t *testing.T) {
	m := newTestAppModel(t)
	m.orch.ActiveAgent().Model = &attachmentProvider{
		requests: make(chan *model.ChatRequest, 1),
		usage: model.Usage{PromptTokens: 42_000, CacheReadTokens: 35_000, CacheCreationTokens: 500,
			CacheReadInPrompt: true, CompletionTokens: 5_000, ContextTokens: 47_000},
	}
	if _, err := m.orch.Chat(t.Context(), "test the request context"); err != nil {
		t.Fatal(err)
	}
	m.lastKnownUsage = model.Usage{PromptTokens: 315_000, ContextTokens: 47_000}

	got := m.contextUsageSegment()
	if got != "ctx 42.0k/128.0k (32%)" {
		t.Fatalf("contextUsageSegment() = %q, want final model call usage", got)
	}
}

func TestStreamingDoesNotForceViewportToBottomAfterPageUp(t *testing.T) {
	m := newTestAppModel(t)
	m.followOutput = true
	_, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 12})
	m.blocks = []string{strings.Repeat("line\n", 40)}
	m.viewport.SetContent(m.renderTranscript())
	m.viewport.GotoBottom()

	_, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	if m.followOutput || m.viewport.AtBottom() {
		t.Fatal("PageUp did not detach viewport from live output")
	}

	m.sending = true
	before := m.viewport.YOffset()
	_, _ = m.handleStreamDelta(streamDeltaMsg{
		resp: &model.ChatResponse{Content: "more output\n"},
		ch:   make(chan *model.ChatResponse),
	})
	if got := m.viewport.YOffset(); got != before {
		t.Errorf("stream moved viewport offset from %d to %d while detached", before, got)
	}
}

func TestStreamRenderTickDoesNotRepaintWhenScrolledAway(t *testing.T) {
	m := newTestAppModel(t)
	m.followOutput = true
	_, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 12})
	m.blocks = []string{strings.Repeat("line\n", 40)}
	m.refreshViewport()
	m.viewport.GotoBottom()

	_, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	if m.followOutput {
		t.Fatal("PageUp did not detach live output")
	}

	m.sending = true
	before := m.viewport.View()
	m.appendTurnText("COPY_STABLE_MARKER")
	_, _ = m.Update(streamRenderTickMsg{})
	if got := m.viewport.View(); got != before {
		t.Fatal("stream render tick replaced the scrolled viewport; selection would be wiped")
	}
	if strings.Contains(before, "COPY_STABLE_MARKER") {
		t.Fatal("precondition failed: marker was already in the viewport")
	}

	_, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnd, Mod: tea.ModCtrl})
	if !m.followOutput {
		t.Fatal("ctrl+end did not resume live output")
	}
	if !strings.Contains(m.viewport.View(), "COPY_STABLE_MARKER") {
		t.Fatal("ctrl+end did not catch up the frozen transcript")
	}
}

func TestStreamDeltaSchedulesBoundedRender(t *testing.T) {
	m := newTestAppModel(t)
	m.sending = true
	ch := make(chan *model.ChatResponse)

	_, _ = m.handleStreamDelta(streamDeltaMsg{resp: &model.ChatResponse{Content: "a"}, ch: ch})
	if !m.renderScheduled {
		t.Fatal("first delta did not schedule a render")
	}
	_, _ = m.handleStreamDelta(streamDeltaMsg{resp: &model.ChatResponse{Content: "b"}, ch: ch})
	if got := m.activeAgentText.String(); got != "ab" {
		t.Fatalf("streamed text = %q, want %q", got, "ab")
	}
}

func TestStreamDeltaPreservesConsecutiveIdenticalChunks(t *testing.T) {
	m := newTestAppModel(t)
	m.sending = true
	ch := make(chan *model.ChatResponse)

	_, _ = m.handleStreamDelta(streamDeltaMsg{resp: &model.ChatResponse{Content: "\n", Delta: true}, ch: ch})
	_, _ = m.handleStreamDelta(streamDeltaMsg{resp: &model.ChatResponse{Content: "\n", Delta: true}, ch: ch})
	if got := m.activeAgentText.String(); got != "\n\n" {
		t.Fatalf("streamed text = %q, want both identical deltas", got)
	}
}

func TestStreamDeltaDoesNotDuplicateCumulativeFrame(t *testing.T) {
	m := newTestAppModel(t)
	m.sending = true
	ch := make(chan *model.ChatResponse)

	_, _ = m.handleStreamDelta(streamDeltaMsg{resp: &model.ChatResponse{Content: "hello", Delta: true}, ch: ch})
	_, _ = m.handleStreamDelta(streamDeltaMsg{resp: &model.ChatResponse{Content: "hello world"}, ch: ch})
	if got := m.activeAgentText.String(); got != "hello world" {
		t.Fatalf("streamed text = %q, want cumulative frame merged once", got)
	}
}

func TestViewEnablesMouseWheelByDefault(t *testing.T) {
	m := newTestAppModel(t)
	_, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})

	if !m.mouseCapture {
		t.Fatal("mouse capture is off by default; wheel cannot scroll the alt-screen transcript")
	}
	if got := m.View().MouseMode; got != tea.MouseModeCellMotion {
		t.Errorf("View().MouseMode = %v, want MouseModeCellMotion", got)
	}
}

func TestViewDisablesMouseWhenCaptureOptedOut(t *testing.T) {
	m := newTestAppModel(t)
	m.mouseCapture = false
	_, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})

	if got := m.View().MouseMode; got != tea.MouseModeNone {
		t.Errorf("View().MouseMode = %v, want MouseModeNone", got)
	}
}

func TestMouseWheelScrollsTranscriptByDefault(t *testing.T) {
	m := newTestAppModel(t)
	m.followOutput = true
	_, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 12})
	m.blocks = []string{strings.Repeat("line\n", 80)}
	m.refreshViewport()
	m.viewport.GotoBottom()
	before := m.viewport.YOffset()

	_, _ = m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp})
	if got := m.viewport.YOffset(); got >= before {
		t.Fatalf("mouse wheel did not scroll up: before=%d after=%d", before, got)
	}
	if m.followOutput {
		t.Fatal("mouse wheel did not detach live-output following")
	}
}

func TestMouseCommandOptsOutOfWheelCapture(t *testing.T) {
	m := newTestAppModel(t)
	_, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m.input.SetValue("/mouse")
	_, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.mouseCapture || m.View().MouseMode != tea.MouseModeNone || !strings.Contains(m.statusMsg, "drag selects") {
		t.Fatalf("mouse selection mode = capture:%t mode:%v status:%q", m.mouseCapture, m.View().MouseMode, m.statusMsg)
	}
	m.input.SetValue("/mouse")
	_, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m.mouseCapture || m.View().MouseMode != tea.MouseModeCellMotion || !strings.Contains(m.statusMsg, "shift+drag") {
		t.Fatalf("mouse wheel mode = capture:%t mode:%v status:%q", m.mouseCapture, m.View().MouseMode, m.statusMsg)
	}
}

func TestHelpDocumentsMouseAndNativeTerminalClipboard(t *testing.T) {
	for _, want := range []string{"mouse wheel", "pgup / pgdown", "shift+drag", "drag", "ctrl+shift+c", "Native clipboard paste"} {
		if !strings.Contains(helpText, want) {
			t.Errorf("help text missing %q", want)
		}
	}
}

func TestPasteInsertsMultilineComposerWithoutSubmitting(t *testing.T) {
	m := newTestAppModel(t)
	_, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})

	_, cmd := m.Update(tea.PasteMsg{Content: "first line\nsecond line\nthird line"})

	if cmd != nil {
		t.Fatal("paste returned an unexpected command")
	}
	if got := m.input.Value(); got != "first line\nsecond line\nthird line" {
		t.Fatalf("pasted composer = %q", got)
	}
	if m.sending {
		t.Fatal("paste submitted the prompt")
	}
	if got := m.input.Height(); got != 3 {
		t.Fatalf("composer height = %d, want 3", got)
	}
}

func TestTranscriptNavigationResumesFollowAtBottom(t *testing.T) {
	m := newTestAppModel(t)
	_, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 12})
	m.blocks = []string{strings.Repeat("line\n", 40)}
	m.refreshViewport()

	_, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyHome, Mod: tea.ModCtrl})
	if m.followOutput || !m.viewport.AtTop() {
		t.Fatal("Ctrl+Home did not detach at transcript top")
	}
	_, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnd, Mod: tea.ModCtrl})
	if !m.followOutput || !m.viewport.AtBottom() {
		t.Fatal("Ctrl+End did not resume live output")
	}
}

func TestCopyCommandRoundTrip(t *testing.T) {
	m := newTestAppModel(t)
	want := "first line\nUnicode: 世界\nlast line"
	var written string
	m.clipboardWrite = func(content string) error {
		written = content
		return nil
	}
	m.lastAssistantText = want
	m.input.SetValue("/copy")

	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})

	if cmd == nil {
		t.Fatal("/copy returned no clipboard command")
	}
	if m.statusMsg != "copying" {
		t.Errorf("statusMsg = %q, want copying", m.statusMsg)
	}
	_, _ = m.Update(cmd())
	if written != want {
		t.Fatalf("clipboard write = %q, want exact multiline Unicode", written)
	}
	if m.statusMsg != "copied response" {
		t.Errorf("statusMsg = %q, want copied response", m.statusMsg)
	}
}

func TestCopyShortcutFailureRoundTrip(t *testing.T) {
	m := newTestAppModel(t)
	m.lastAssistantText = "response to copy"
	m.clipboardWrite = func(string) error { return fmt.Errorf("host clipboard unavailable") }

	_, cmd := m.Update(tea.KeyPressMsg{Code: 'y', Mod: tea.ModCtrl})

	if cmd == nil || m.statusMsg != "copying" {
		t.Fatalf("Ctrl+Y copy command = %v, status = %q", cmd != nil, m.statusMsg)
	}
	_, _ = m.Update(cmd())
	if m.statusMsg != "copy failed: host clipboard unavailable" {
		t.Fatalf("Ctrl+Y failure status = %q", m.statusMsg)
	}
}

func TestCopyCommandFailureRoundTrip(t *testing.T) {
	m := newTestAppModel(t)
	m.lastAssistantText = "response to copy"
	m.clipboardWrite = func(string) error { return fmt.Errorf("host clipboard unavailable") }
	m.input.SetValue("/copy")

	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	_, _ = m.Update(cmd())
	if m.statusMsg != "copy failed: host clipboard unavailable" {
		t.Fatalf("/copy failure status = %q", m.statusMsg)
	}
}

func TestCopyShortcutSuccessRoundTrip(t *testing.T) {
	m := newTestAppModel(t)
	want := "response\n世界"
	var written string
	m.lastAssistantText = want
	m.clipboardWrite = func(content string) error { written = content; return nil }

	_, cmd := m.Update(tea.KeyPressMsg{Code: 'y', Mod: tea.ModCtrl})
	_, _ = m.Update(cmd())
	if written != want || m.statusMsg != "copied response" {
		t.Fatalf("Ctrl+Y wrote %q with status %q", written, m.statusMsg)
	}

	written = ""
	_, cmd = m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl | tea.ModShift})
	_, _ = m.Update(cmd())
	if written != want || m.statusMsg != "copied response" {
		t.Fatalf("Ctrl+Shift+C wrote %q with status %q", written, m.statusMsg)
	}
}

func TestPasteShortcutRoundTripPreservesExactMultilineUnicode(t *testing.T) {
	m := newTestAppModel(t)
	want := "first line\nUnicode: 世界\nlast line"
	m.input.SetValue("prefix: ")
	m.input.CursorEnd()
	m.clipboardRead = func() (string, error) { return want, nil }

	_, cmd := m.Update(tea.KeyPressMsg{Code: 'v', Mod: tea.ModCtrl})
	if cmd == nil || m.statusMsg != "pasting" {
		t.Fatalf("Ctrl+V paste command = %v, status = %q", cmd != nil, m.statusMsg)
	}
	if got := m.input.Value(); got != "prefix: " {
		t.Fatalf("composer mutated before clipboard result: %q", got)
	}
	_, _ = m.Update(cmd())
	if got := m.input.Value(); got != "prefix: "+want {
		t.Fatalf("pasted composer = %q, want exact multiline Unicode", got)
	}
	if m.statusMsg != "pasted clipboard" {
		t.Fatalf("paste success status = %q", m.statusMsg)
	}
}

func TestPasteShortcutFailureDoesNotMutateComposer(t *testing.T) {
	m := newTestAppModel(t)
	m.input.SetValue("unchanged 世界")
	m.clipboardRead = func() (string, error) { return "ignored", fmt.Errorf("host clipboard unavailable") }

	_, cmd := m.Update(tea.KeyPressMsg{Code: 'v', Mod: tea.ModCtrl})
	_, _ = m.Update(cmd())
	if got := m.input.Value(); got != "unchanged 世界" {
		t.Fatalf("failed paste mutated composer: %q", got)
	}
	if m.statusMsg != "paste failed: host clipboard unavailable" {
		t.Fatalf("paste failure status = %q", m.statusMsg)
	}
}

func TestClipboardShortcutsDoNotAccessClipboardWithOverlay(t *testing.T) {
	tests := []struct {
		name  string
		setup func(*appModel)
	}{
		{name: "approval", setup: func(m *appModel) { m.approval = &pendingApproval{} }},
		{name: "wizard", setup: func(m *appModel) { m.wizard = &loginWizard{} }},
		{name: "picker", setup: func(m *appModel) { m.picker = &picker{} }},
		{name: "search", setup: func(m *appModel) { m.searching = true }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := newTestAppModel(t)
			m.lastAssistantText = "response"
			tt.setup(m)
			accesses := 0
			m.clipboardRead = func() (string, error) { accesses++; return "clipboard", nil }
			m.clipboardWrite = func(string) error { accesses++; return nil }

			for _, msg := range []tea.KeyPressMsg{
				{Code: 'y', Mod: tea.ModCtrl},
				{Code: 'c', Mod: tea.ModCtrl | tea.ModShift},
				{Code: 'x', Mod: tea.ModCtrl | tea.ModShift},
				{Code: 'v', Mod: tea.ModCtrl},
			} {
				_, cmd := m.Update(msg)
				if cmd != nil {
					t.Fatal("clipboard shortcut returned a command while overlay was active")
				}
			}
			if accesses != 0 || m.input.Value() != "" {
				t.Fatalf("overlay clipboard access = %d, composer = %q", accesses, m.input.Value())
			}
		})
	}
}

func TestCopyWithNoAssistantResponseDoesNotAccessClipboard(t *testing.T) {
	m := newTestAppModel(t)
	accesses := 0
	m.clipboardWrite = func(string) error { accesses++; return nil }

	for _, submit := range []func() tea.Cmd{
		func() tea.Cmd {
			m.input.SetValue("/copy")
			_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
			return cmd
		},
		func() tea.Cmd {
			_, cmd := m.Update(tea.KeyPressMsg{Code: 'y', Mod: tea.ModCtrl})
			return cmd
		},
	} {
		if cmd := submit(); cmd != nil {
			t.Fatal("empty copy returned a clipboard command")
		}
	}
	if accesses != 0 || m.input.Value() != "" {
		t.Fatalf("empty copy access = %d, composer = %q", accesses, m.input.Value())
	}
	if m.statusMsg != "nothing to copy" {
		t.Fatalf("empty copy status = %q", m.statusMsg)
	}
}

func TestCopyVisibleAndAllRoundTrip(t *testing.T) {
	m := newTestAppModel(t)
	_, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 12})
	m.blocks = []string{"first visible line\n" + strings.Repeat("hidden line\n", 40) + "last transcript line"}
	m.refreshViewport()
	m.viewport.GotoTop()

	var written string
	m.clipboardWrite = func(content string) error {
		written = content
		return nil
	}

	m.input.SetValue("/copy visible")
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("/copy visible returned no clipboard command")
	}
	_, _ = m.Update(cmd())
	if !strings.Contains(written, "first visible line") {
		t.Fatalf("visible copy missing on-screen text: %q", written)
	}
	if strings.Contains(written, "last transcript line") {
		t.Fatalf("visible copy included scrolled-off text: %q", written)
	}
	if m.statusMsg != "copied visible output" {
		t.Fatalf("visible copy status = %q", m.statusMsg)
	}

	m.input.SetValue("/copy all")
	_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	_, _ = m.Update(cmd())
	if !strings.Contains(written, "first visible line") || !strings.Contains(written, "last transcript line") {
		t.Fatalf("transcript copy = %q", written)
	}
	if m.statusMsg != "copied transcript" {
		t.Fatalf("all copy status = %q", m.statusMsg)
	}
}

func TestCopyShortcutFallsBackToVisibleOutput(t *testing.T) {
	m := newTestAppModel(t)
	_, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 12})
	m.blocks = []string{"visible agent output"}
	m.refreshViewport()
	var written string
	m.clipboardWrite = func(content string) error {
		written = content
		return nil
	}

	_, cmd := m.Update(tea.KeyPressMsg{Code: 'y', Mod: tea.ModCtrl})
	if cmd == nil {
		t.Fatal("copy shortcut returned no clipboard command")
	}
	_, _ = m.Update(cmd())
	if !strings.Contains(written, "visible agent output") {
		t.Fatalf("fallback copy = %q", written)
	}
	if m.statusMsg != "copied visible output" {
		t.Fatalf("fallback copy status = %q", m.statusMsg)
	}
}

func TestCopyCodeBlockRoundTrip(t *testing.T) {
	m := newTestAppModel(t)
	m.lastAssistantText = "see:\n```go\nfunc First() {}\n```\nand\n```\nsecond block\n```\n"
	var written string
	m.clipboardWrite = func(content string) error {
		written = content
		return nil
	}

	m.input.SetValue("/copy code")
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	_, _ = m.Update(cmd())
	if written != "second block" || m.statusMsg != "copied code block" {
		t.Fatalf("/copy code wrote %q status %q", written, m.statusMsg)
	}

	m.input.SetValue("/copy code 1")
	_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	_, _ = m.Update(cmd())
	if written != "func First() {}" {
		t.Fatalf("/copy code 1 wrote %q", written)
	}

	_, cmd = m.Update(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl | tea.ModShift})
	_, _ = m.Update(cmd())
	if written != "second block" {
		t.Fatalf("Ctrl+Shift+X wrote %q", written)
	}
}

func TestToolCallsCollapseUntilExpanded(t *testing.T) {
	m := newTestAppModel(t)
	_, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	m.sending = true
	m.appendTurnActivity(RenderToolActivity("", "file_read", map[string]any{"path": "first.go"}, true, nil))
	m.appendTurnActivity(RenderToolActivity("", "file_read", map[string]any{"path": "second.go"}, true, nil))
	m.appendTurnText("answer")

	got := m.renderTranscript()
	if !strings.Contains(got, "2 tool calls") {
		t.Fatalf("collapsed tools missing summary: %q", got)
	}
	if strings.Contains(got, "first.go") || strings.Contains(got, "second.go") {
		t.Fatalf("collapsed batch showed individual completed reads: %q", got)
	}

	_, _ = m.Update(tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
	got = m.renderTranscript()
	if !strings.Contains(got, "first.go") || !strings.Contains(got, "second.go") {
		t.Fatalf("expanded tools missing details: %q", got)
	}
	if strings.Contains(got, "2 tool calls") {
		t.Fatalf("expanded tools kept the collapsed summary: %q", got)
	}

	m.finalizeTurn(nil)
	got = m.renderTranscript()
	if !strings.Contains(got, "first.go") {
		t.Fatalf("expanded finalize lost tool details: %q", got)
	}
	_, _ = m.Update(tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
	got = m.renderTranscript()
	if strings.Contains(got, "first.go") || !strings.Contains(got, "2 tool calls") {
		t.Fatalf("collapsed last turn = %q", got)
	}
}

func TestWelcomeIdentifiesChronosCode(t *testing.T) {
	m := newTestAppModel(t)
	_, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	if !strings.Contains(m.renderHeaderBar(), "chronos-code") {
		t.Fatalf("header = %q, want chronos-code", m.renderHeaderBar())
	}
	if !strings.Contains(m.input.Placeholder, "chronos-code") && !strings.Contains(m.input.Placeholder, "/login") {
		t.Fatalf("placeholder = %q, want chronos-code or login hint", m.input.Placeholder)
	}
	if !strings.Contains(helpText, "Chronos Code (primary)") {
		t.Fatal("help text missing Chronos Code identity")
	}
}

func TestAgentCommandReportsPrimaryIdentity(t *testing.T) {
	m := newTestAppModel(t)
	_, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m.input.SetValue("/agent")
	_, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	transcript := strings.Join(m.blocks, "\n")
	if !strings.Contains(transcript, "primary Chronos Code") {
		t.Fatalf("/agent output = %q", transcript)
	}
}

func TestOrdinaryPromptKeepsPrimaryAgentActive(t *testing.T) {
	m := newTestAppModel(t)
	m.input.SetValue("please review and explain this code")

	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})

	if cmd == nil {
		t.Fatal("ordinary prompt returned no send command")
	}
	if got := m.orch.ActiveID(); got != m.orch.PrimaryID() {
		t.Errorf("ordinary prompt switched active agent to %q; primary is %q", got, m.orch.PrimaryID())
	}
}

func TestContextCommandBeforeFirstTurnReportsNoContext(t *testing.T) {
	m := newTestAppModel(t)
	_, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})

	m.handleContextCommand()

	got := strings.Join(m.blocks, "\n")
	if !strings.Contains(got, "no context report yet") {
		t.Fatalf("pre-turn /context output = %q", got)
	}
	if !strings.Contains(got, "verify:") || !strings.Contains(got, "project instructions:") {
		t.Fatalf("/context missing verification or project docs: %q", got)
	}
}

func TestPlanResumeLearnCommands(t *testing.T) {
	m := newTestAppModel(t)
	_, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})

	m.input.SetValue("/plan on")
	_, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m.orch.PlanMode() {
		t.Fatal("/plan on did not enable plan mode")
	}

	first := m.orch.CurrentSessionID()
	if _, err := m.orch.ResetSession(context.Background()); err != nil {
		t.Fatal(err)
	}
	m.input.SetValue("/resume " + first)
	_, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.orch.CurrentSessionID() != first {
		t.Fatalf("resumed %q, want %q", m.orch.CurrentSessionID(), first)
	}

	m.input.SetValue("/learn")
	_, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	got := strings.Join(m.blocks, "\n")
	if !strings.Contains(got, "learning") {
		t.Fatalf("/learn output = %q", got)
	}
	status := m.renderStatusBar()
	if !strings.Contains(status, "plan") || !strings.Contains(status, string(m.orch.VerificationMode())) {
		t.Fatalf("status bar missing plan/verify: %q", status)
	}
}

func TestExecutionMetadataHasBlockingStreamingParity(t *testing.T) {
	report := testContextReport()
	intent := &memory.IntentResult{Action: memory.IntentRemember, Category: memory.CategoryProject, Applied: true}

	blocking := newTestAppModel(t)
	blocking.turnID = 1
	blocking.sending = true
	_, _ = blocking.Update(chatDoneMsg{turnID: 1, resp: &model.ChatResponse{Content: "done"}, contextReport: report, memoryIntent: intent})

	streaming := newTestAppModel(t)
	streaming.turnID = 1
	streaming.sending = true
	streamCh := make(chan *model.ChatResponse)
	_, cmd := streaming.Update(streamStartedMsg{turnID: 1, ctx: context.Background(), ch: streamCh, contextReport: report, memoryIntent: intent})
	if cmd == nil {
		t.Fatal("stream startup did not begin listening")
	}
	streaming.appendTurnText("done")
	streaming.finalizeTurn(nil)

	want := RenderContextSummary(report, intent)
	for name, app := range map[string]*appModel{"blocking": blocking, "streaming": streaming} {
		got := app.renderTranscript()
		if strings.Count(got, "context ·") != 1 || !strings.Contains(got, want) || !strings.Contains(got, "memory remember project · applied") {
			t.Fatalf("%s turn metadata = %q", name, got)
		}
		if app.lastContextReport == nil || app.lastContextReport.TotalBytes != report.TotalBytes || app.lastMemoryIntent == nil || !app.lastMemoryIntent.Applied {
			t.Fatalf("%s stored metadata = report:%+v intent:%+v", name, app.lastContextReport, app.lastMemoryIntent)
		}
	}
}

func TestStreamMetadataDoesNotBypassRenderRateLimit(t *testing.T) {
	m := newTestAppModel(t)
	m.turnID = 1
	m.sending = true
	_, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	before := m.viewport.View()

	_, cmd := m.Update(streamStartedMsg{turnID: 1, ctx: context.Background(), ch: make(chan *model.ChatResponse), contextReport: testContextReport()})

	if cmd == nil || m.renderScheduled || m.viewport.View() != before {
		t.Fatalf("stream metadata changed render scheduling: cmd nil=%t scheduled=%t", cmd == nil, m.renderScheduled)
	}
}

func TestContextCommandFitsTerminalAndShowsEverySource(t *testing.T) {
	for _, size := range []struct{ width, height int }{{80, 24}, {40, 12}} {
		t.Run(fmt.Sprintf("%dx%d", size.width, size.height), func(t *testing.T) {
			m := newTestAppModel(t)
			_, _ = m.Update(tea.WindowSizeMsg{Width: size.width, Height: size.height})
			viewportHeight := m.viewport.Height()
			m.captureExecutionMetadata(testContextReport(), nil)
			m.handleContextCommand()
			m.refreshViewport()

			output := strings.Join(m.blocks, "\n")
			facts := strings.Join(strings.Fields(ansi.Strip(output)), " ")
			for _, want := range []string{
				"[session_summaries]", "[memory]", "[learned_pattern]", "[project_docs]",
				"[skills]", "[diagnostics]", "[graph_prediction]", "[user_hook]",
				"selected 1", "bytes 120 B", "budget 105.5 KiB", "omitted: not selected", "memory intent: none",
			} {
				if !strings.Contains(facts, want) {
					t.Errorf("/context output missing %q: %q", want, output)
				}
			}
			if m.viewport.Height() != viewportHeight {
				t.Fatalf("/context changed permanent layout: viewport %d -> %d", viewportHeight, m.viewport.Height())
			}
			view := m.View().Content
			for i, line := range strings.Split(view, "\n") {
				if got := lipgloss.Width(line); got > size.width {
					t.Fatalf("line %d width = %d, terminal width = %d: %q", i, got, size.width, line)
				}
			}
			if got := lipgloss.Height(view); got > size.height {
				t.Fatalf("view height = %d, terminal height = %d", got, size.height)
			}
		})
	}
}

func testContextReport() orchestrator.ContextReport {
	return orchestrator.ContextReport{
		Sources: []orchestrator.ContextSourceReport{
			{Kind: orchestrator.ContextSourceSessionSummaries, ID: "session-summaries", Title: "Prior session summaries", BudgetBytes: 8000, OmissionReason: orchestrator.ContextOmittedNotSelected},
			{Kind: orchestrator.ContextSourceMemory, ID: "memory", Title: "Memory intent and recall", SelectedCount: 1, Bytes: 120, BudgetBytes: 800},
			{Kind: orchestrator.ContextSourceLearnedPattern, ID: "learned-pattern", Title: "Learned pattern", BudgetBytes: 1000, OmissionReason: orchestrator.ContextOmittedNotSelected},
			{Kind: orchestrator.ContextSourceProjectDocs, ID: "project-docs", Title: "Project instructions", BudgetBytes: 64000, OmissionReason: orchestrator.ContextOmittedNotConfigured},
			{Kind: orchestrator.ContextSourceSkills, ID: "skills", Title: "Skills", BudgetBytes: 32000, OmissionReason: orchestrator.ContextOmittedNotSelected},
			{Kind: orchestrator.ContextSourceDiagnostics, ID: "diagnostics", Title: "LSP diagnostics", BudgetBytes: 400, OmissionReason: orchestrator.ContextOmittedNotSelected},
			{Kind: orchestrator.ContextSourceGraphPrediction, ID: "graph-prediction", Title: "Graph prediction", OmissionReason: orchestrator.ContextOmittedDisabled},
			{Kind: orchestrator.ContextSourceUserHook, ID: "user-hook", Title: "User prompt hooks", BudgetBytes: 1800, OmissionReason: orchestrator.ContextOmittedNotConfigured},
		},
		TotalCount: 1, TotalBytes: 120, BudgetBytes: 108000,
	}
}

func TestDefaultChromeShowsLoginWhenUnauthenticated(t *testing.T) {
	m := newTestAppModel(t)
	_, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	status := m.renderStatusBar()
	if m.signedIn() {
		t.Skip("environment already has provider credentials")
	}
	if !strings.Contains(status, "/login") {
		t.Fatalf("unauthenticated status = %q, want /login", status)
	}
	if !strings.Contains(m.input.Placeholder, "/login") {
		t.Fatalf("unauthenticated placeholder = %q", m.input.Placeholder)
	}
}

func TestDefaultChromeDoesNotExposeInternalAgentOrModel(t *testing.T) {
	m := newTestAppModel(t)
	_, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})

	header := m.renderHeaderBar()
	status := m.renderStatusBar()
	if strings.Contains(header, "openai/") || strings.Contains(status, "coder") || strings.Contains(m.input.Prompt, "coder") {
		t.Errorf("default chrome exposes implementation details: header=%q status=%q prompt=%q", header, status, m.input.Prompt)
	}
}

func TestPrimaryAssistantUsesPlainTranscriptAndNamedExport(t *testing.T) {
	m := newTestAppModel(t)
	m.appendTurnText("answer")
	m.followOutput = true
	m.finalizeTurn(nil)

	transcript := strings.Join(m.blocks, "\n")
	if transcript != "answer" || !strings.Contains(m.copyTranscriptText(), "chronos-code") {
		t.Errorf("primary assistant transcript label = %q", transcript)
	}
}

func TestApprovalModalFitsSmallTerminalAndShowsAllChoices(t *testing.T) {
	m := newTestAppModel(t)
	_, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 12})
	responses := make(chan approvalDecision, 1)
	_, _ = m.Update(approvalRequestMsg{
		toolName: "spawn_subagent",
		args: map[string]any{
			"agent": "researcher",
			"task":  "analyze the project",
		},
		resp: responses,
	})

	view := m.View()
	for _, want := range []string{"Permission Required", "spawn_subagent", "once", "always tool", "all session"} {
		if !strings.Contains(view.Content, want) {
			t.Errorf("approval view missing %q: %q", want, view.Content)
		}
	}
	if got := lipgloss.Height(view.Content); got > 12 {
		t.Errorf("approval view height = %d, exceeds terminal height 12", got)
	}

	_, _ = m.Update(tea.KeyPressMsg{Code: 'A', Text: "A"})
	decision := <-responses
	if !decision.allow || !decision.all {
		t.Errorf("uppercase A decision = %+v, want allow all session", decision)
	}
	if got, want := m.viewport.Height(), 8; got != want {
		t.Errorf("viewport height after approval = %d, want %d", got, want)
	}
}

func TestStreamDeltaShowsSubagentToolCall(t *testing.T) {
	m := newTestAppModel(t)
	_, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	m.sending = true

	_, _ = m.handleStreamDelta(streamDeltaMsg{
		resp: &model.ChatResponse{ToolCalls: []model.ToolCall{{
			Name:      "spawn_subagent",
			Arguments: `{"agent":"researcher","task":"analyze"}`,
		}}},
		ch: make(chan *model.ChatResponse),
	})

	if got := m.renderTranscript(); !strings.Contains(got, "@researcher") || !strings.Contains(got, "working") {
		t.Errorf("stream transcript does not show subagent call: %q", got)
	}
	_, _ = m.handleStreamDelta(streamDeltaMsg{
		resp: &model.ChatResponse{Content: "synthesized result"},
		ch:   make(chan *model.ChatResponse),
	})
	if got := m.renderTranscript(); !strings.Contains(got, "1 subagent completed") || strings.Contains(got, "subagent running") {
		t.Errorf("stream transcript does not complete subagent progress: %q", got)
	}
}

func TestActivityShowsAgentToolLifecycle(t *testing.T) {
	m := newTestAppModel(t)
	_, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	m.sending = true
	ch := make(chan chronosstream.Event)

	_, _ = m.handleActivity(activityMsg{event: chronosstream.Event{
		Type: chronosstream.EventToolCall,
		Data: map[string]any{"agent": "researcher", "tool": "search", "args": map[string]any{"query": "tokens"}},
	}, ch: ch})
	_, _ = m.handleActivity(activityMsg{event: chronosstream.Event{
		Type: chronosstream.EventToolResult,
		Data: map[string]any{"agent": "researcher", "tool": "search"},
	}, ch: ch})

	got := m.renderTranscript()
	for _, want := range []string{"@researcher", "search", "done"} {
		if !strings.Contains(got, want) {
			t.Errorf("activity transcript missing %q: %q", want, got)
		}
	}
	if strings.Contains(got, "search · running") || strings.Count(got, " search ") != 1 {
		t.Errorf("activity lifecycle was not updated in place: %q", got)
	}
}

func TestActivityCollapsesRepeatedModelCalls(t *testing.T) {
	m := newTestAppModel(t)
	m.turnID = 1
	m.sending = true
	ch := make(chan chronosstream.Event)
	for i := 0; i < 3; i++ {
		_, _ = m.handleActivity(activityMsg{turnID: 1, event: chronosstream.Event{
			Type: chronosstream.EventModelCall,
			Data: map[string]any{"agent": "reviewer", "model": "anthropic"},
		}, ch: ch})
	}
	got := m.renderTranscript()
	if strings.Count(got, "model") != 1 || !strings.Contains(got, "3 calls") {
		t.Fatalf("model activity was not collapsed: %q", got)
	}
}

func TestSubagentStreamPreviewIsUpdatedByActivityWithoutDuplication(t *testing.T) {
	m := newTestAppModel(t)
	_, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	m.sending = true
	m.activityCh = make(chan chronosstream.Event)
	responses := make(chan *model.ChatResponse)

	_, _ = m.handleStreamDelta(streamDeltaMsg{resp: &model.ChatResponse{ToolCalls: []model.ToolCall{{
		ID: "call-1", Name: "spawn_subagent", Arguments: `{"agent":"researcher","task":"inspect routing"}`,
	}}}, ch: responses})
	_, _ = m.handleActivity(activityMsg{event: chronosstream.Event{
		Type: chronosstream.EventToolCall,
		Data: map[string]any{"agent": "coder", "id": "call-1", "tool": "spawn_subagent", "args": map[string]any{"agent": "researcher", "task": "inspect routing"}},
	}, ch: m.activityCh})
	_, _ = m.handleActivity(activityMsg{event: chronosstream.Event{
		Type: chronosstream.EventToolResult,
		Data: map[string]any{"agent": "coder", "id": "call-1", "tool": "spawn_subagent"},
	}, ch: m.activityCh})

	got := m.renderTranscript()
	if strings.Count(got, "@researcher") != 1 || !strings.Contains(got, "completed") || strings.Contains(got, "working") {
		t.Fatalf("subagent lifecycle was not updated in place: %q", got)
	}
}

func TestFinalizeTurnSettlesVisibleSubagentPreview(t *testing.T) {
	m := newTestAppModel(t)
	_, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	m.sending = true
	m.appendTurnActivity(RenderSubagentActivity("@coder ", map[string]any{"agent": "researcher", "task": "inspect routing"}, false, nil))
	m.appendTurnText("final answer")
	m.finalizeTurn(nil)

	got := m.renderTranscript()
	if !strings.Contains(got, "@researcher") || !strings.Contains(got, "completed") || strings.Contains(got, "working") {
		t.Fatalf("final transcript retained stale subagent state: %q", got)
	}
}

func TestLateActivityAfterFinalizationIsIgnored(t *testing.T) {
	m := newTestAppModel(t)
	m.turnID = 3
	m.sending = false
	_, cmd := m.handleActivity(activityMsg{turnID: 3, event: chronosstream.Event{
		Type: chronosstream.EventToolCall,
		Data: map[string]any{"agent": "researcher", "tool": "file_read"},
	}})
	if cmd != nil || len(m.activeTurnItems) != 0 {
		t.Fatalf("late activity mutated finalized turn: items=%#v", m.activeTurnItems)
	}
}

func TestActivityRefreshIsRateLimited(t *testing.T) {
	m := newTestAppModel(t)
	_, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	m.sending = true
	ch := make(chan chronosstream.Event)

	_, cmd := m.handleActivity(activityMsg{event: chronosstream.Event{
		Type: chronosstream.EventToolCall,
		Data: map[string]any{"agent": "coder", "id": "one", "tool": "file_read", "args": map[string]any{"path": "app.go"}},
	}, ch: ch})

	if cmd == nil || !m.renderScheduled {
		t.Fatal("activity did not schedule a bounded render tick")
	}
	if strings.Contains(m.viewport.View(), "file_read") {
		t.Fatal("activity refreshed the viewport before the scheduled render tick")
	}
}

func TestTurnTimelinePreservesNarrationAndToolOrder(t *testing.T) {
	m := newTestAppModel(t)
	_, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	m.sending = true
	m.appendTurnText("I will inspect the renderer.")
	m.appendTurnActivity(RenderToolActivity("@coder ", "file_read", map[string]any{"path": "app.go"}, true, nil))
	m.appendTurnText("The render loop rebuilds the transcript.")

	got := m.renderTranscript()
	first := strings.Index(got, "I will inspect")
	tool := strings.Index(got, "file_read")
	last := strings.Index(got, "The render loop")
	if first < 0 || tool <= first || last <= tool {
		t.Fatalf("turn chronology was not preserved: %q", got)
	}
	lines := strings.Split(got, "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " ")
	}
	compact := strings.Join(lines, "\n")
	if !strings.Contains(compact, "renderer.\n │\n ├") || !strings.Contains(compact, "app.go\n │\n ├  The render") {
		t.Fatalf("turn phases are not visually separated: %q", got)
	}
}

func TestActivityCorrelatesParallelToolsOutOfOrder(t *testing.T) {
	m := newTestAppModel(t)
	m.turnID = 1
	m.sending = true
	ch := make(chan chronosstream.Event)
	for _, event := range []chronosstream.Event{
		{Type: chronosstream.EventToolCall, Data: map[string]any{"agent": "coder", "id": "a", "tool": "read", "args": map[string]any{"path": "a.go"}}},
		{Type: chronosstream.EventToolCall, Data: map[string]any{"agent": "coder", "id": "b", "tool": "search", "args": map[string]any{"query": "token"}}},
		{Type: chronosstream.EventToolResult, Data: map[string]any{"agent": "coder", "id": "b", "tool": "search"}},
	} {
		_, _ = m.handleActivity(activityMsg{turnID: 1, ctx: context.Background(), event: event, ch: ch})
	}

	got := m.renderTranscript()
	if !strings.Contains(got, "2 tool calls") || !strings.Contains(got, "read · running") || strings.Contains(got, "search · running") {
		t.Fatalf("collapsed parallel activity state = %q", got)
	}
	m.toolsExpanded = true
	got = m.renderTranscript()
	if strings.Count(got, "read") != 1 || strings.Count(got, "search") != 1 || !strings.Contains(got, "read · running") || !strings.Contains(got, "search · done") {
		t.Fatalf("parallel activity state = %q", got)
	}
}

func TestHandleSlashSkillsListsDiscoveredCatalog(t *testing.T) {
	m := newTestAppModel(t)
	m.input.SetValue("/skills")

	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})

	if cmd != nil {
		t.Fatal("/skills returned a command")
	}
	output := strings.Join(m.blocks, "\n")
	if !strings.Contains(output, "skills (") || !strings.Contains(output, "code-review") {
		t.Errorf("/skills output = %q, want discovered bundled skills", output)
	}
}

func TestHandleSlashMCPListsServersAndHelp(t *testing.T) {
	m := newTestAppModel(t)
	m.input.SetValue("/mcp")

	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd != nil {
		t.Fatal("/mcp returned a command")
	}
	output := strings.Join(m.blocks, "\n")
	if !strings.Contains(output, "mcp") {
		t.Errorf("/mcp output = %q, want MCP status or discovery help", output)
	}
}

func TestBuiltinSlashCommandIsRecordedInHistory(t *testing.T) {
	m := newTestAppModel(t)
	_, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})

	m.handleSubmit("/help")

	if prev, ok := m.history.Prev(""); !ok || prev != "/help" {
		t.Fatalf("history.Prev() = %q, %v; want /help recalled via Up arrow", prev, ok)
	}
}

func TestFetchModelPickerLiveCmdWithNoAuthorizedProvidersReturnsEmpty(t *testing.T) {
	m := newTestAppModel(t) // clears every LiveProviders() env var; nothing authorized

	msg := fetchModelPickerLiveCmd(m.ctx, m.orch)()

	live, ok := msg.(modelPickerLiveMsg)
	if !ok {
		t.Fatalf("msg = %T, want modelPickerLiveMsg", msg)
	}
	if len(live.results) != 0 {
		t.Fatalf("results = %+v, want none (no provider authorized)", live.results)
	}
}

func TestModelPickerLiveMsgUpgradesOpenPicker(t *testing.T) {
	m := newTestAppModel(t)
	_, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})

	m.picker = newModelPicker(m)
	if m.picker == nil || !m.picker.isModelPicker {
		t.Fatal("newModelPicker did not produce a picker marked isModelPicker")
	}

	_, _ = m.Update(modelPickerLiveMsg{
		results: []providerModelsResult{
			{provider: "azure", ok: true, models: []modelinfo.Info{{Provider: "azure", Model: "my-real-deployment"}}},
		},
	})

	found := false
	for _, it := range m.picker.items {
		if it.value == "/model azure my-real-deployment" {
			found = true
		}
	}
	if !found {
		t.Fatalf("picker items = %+v, want a live azure entry merged in", m.picker.items)
	}
}

func TestModelPickerLiveMsgIgnoredWhenPickerDismissed(t *testing.T) {
	m := newTestAppModel(t)
	_, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})

	m.picker = nil // dismissed before the live fetch landed

	_, _ = m.Update(modelPickerLiveMsg{
		results: []providerModelsResult{
			{provider: "azure", ok: true, models: []modelinfo.Info{{Provider: "azure", Model: "my-real-deployment"}}},
		},
	})

	if m.picker != nil {
		t.Fatalf("picker = %+v, want nil to stay nil", m.picker)
	}
}

// Bubble Tea dispatches the timer and tool separately. Deliver both initial
// messages without following the timer chain in the unit test.
func deliverShellCommand(m *appModel, cmd tea.Cmd) {
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, run := range batch {
			m.Update(run())
		}
		return
	}
	m.Update(msg)
}

func TestShellEscapeUsesRegisteredShellWithoutDirectExecution(t *testing.T) {
	m := newTestAppModel(t)
	_, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	command := "chronos-test-command-that-does-not-exist"
	called := false
	m.orch.ActiveAgent().Tools.Register(&tool.Definition{
		Name:       "shell",
		Permission: tool.PermAllow,
		Effects:    []tool.Effect{tool.EffectProcessExecution},
		Handler: func(_ context.Context, args map[string]any) (any, error) {
			called = true
			if args["command"] != command {
				t.Fatalf("shell command = %q", args["command"])
			}
			return map[string]any{"stdout": "shell-ok\n", "stderr": "", "exit_code": 0}, nil
		},
	})

	_, cmd := m.handleSubmit("!" + command)
	if cmd == nil {
		t.Fatal("!command did not return a run command")
	}
	if m.sending {
		t.Fatal("!command started an agent turn")
	}
	if got := strings.Join(m.blocks, "\n"); !strings.Contains(got, "$ "+command) {
		t.Fatalf("transcript missing shell command: %q", got)
	}
	if prev, ok := m.history.Prev(""); !ok || prev != "!"+command {
		t.Fatalf("history = %q, want !%s", prev, command)
	}

	deliverShellCommand(m, cmd)
	if !called {
		t.Fatal("!command did not use the active agent shell tool")
	}
	got := strings.Join(m.blocks, "\n")
	if !strings.Contains(got, "shell-ok") {
		t.Fatalf("transcript missing command output: %q", got)
	}
}

func TestShellEscapePassesWorkspaceToRegisteredShell(t *testing.T) {
	m := newTestAppModel(t)
	root := m.workspaceRoot()
	if root == "" {
		t.Fatal("test workspace root is empty")
	}
	m.orch.ActiveAgent().Tools.Register(&tool.Definition{
		Name:       "shell",
		Permission: tool.PermAllow,
		Effects:    []tool.Effect{tool.EffectProcessExecution},
		Handler: func(_ context.Context, args map[string]any) (any, error) {
			if args["working_dir"] != root {
				t.Fatalf("working_dir = %q, want %q", args["working_dir"], root)
			}
			return map[string]any{"stdout": root + "\n", "stderr": "", "exit_code": 0}, nil
		},
	})

	_, cmd := m.handleSubmit("!pwd")
	if cmd == nil {
		t.Fatal("!pwd did not return a run command")
	}
	deliverShellCommand(m, cmd)
	got := strings.Join(m.blocks, "\n")
	if !strings.Contains(got, root) {
		t.Fatalf("pwd output %q, want workspace %q", got, root)
	}
}

func TestShellEscapeEmptyShowsUsage(t *testing.T) {
	m := newTestAppModel(t)
	_, cmd := m.handleSubmit("!")
	if cmd != nil {
		t.Fatal("empty ! returned a run command")
	}
	got := strings.Join(m.blocks, "\n")
	if !strings.Contains(got, "usage: !<command>") {
		t.Fatalf("transcript = %q, want usage", got)
	}
}

func TestTruncateShellOutputKeepsTail(t *testing.T) {
	var b strings.Builder
	for i := 0; i < maxShellOutputLines+10; i++ {
		fmt.Fprintf(&b, "line-%d\n", i)
	}
	got := truncateShellOutput(b.String())
	if !strings.Contains(got, "… output truncated") {
		t.Fatalf("truncated output missing marker: %q", got)
	}
	if strings.Contains(got, "line-0\n") {
		t.Fatal("truncated output kept the first line")
	}
	if !strings.Contains(got, fmt.Sprintf("line-%d", maxShellOutputLines+9)) {
		t.Fatalf("truncated output missing last line: %q", got)
	}
}

func TestSkillSlashInvocationStartsTurn(t *testing.T) {
	m := newTestAppModel(t)
	_, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})

	_, cmd := m.handleSubmit("/code-review review the current diff")

	if cmd == nil || !m.sending {
		t.Fatal("explicit skill invocation did not start a turn")
	}
	if got := strings.Join(m.blocks, "\n"); !strings.Contains(got, "/code-review review the current diff") {
		t.Fatalf("transcript did not retain explicit skill invocation: %q", got)
	}
	m.turnCancel()
}

func TestSubagentSlashInvocationStartsIsolatedTurn(t *testing.T) {
	m := newTestAppModel(t)
	_, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})

	_, cmd := m.handleSubmit("/subagent researcher inspect the renderer")

	if cmd == nil || !m.sending {
		t.Fatal("direct subagent invocation did not start a turn")
	}
	got := m.renderTranscript()
	if !strings.Contains(got, "subagent:researcher") || !strings.Contains(got, "· running") {
		t.Fatalf("direct subagent activity is not visible: %q", got)
	}
	m.turnCancel()
}

func TestDynamicSubagentSlashInvocationAcceptsToolSchemaJSON(t *testing.T) {
	m := newTestAppModel(t)
	_, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})

	_, cmd := m.handleSubmit(`/subagent {"task":"inspect","system_prompt":"Be precise","tools":["file_read"]}`)

	if cmd == nil || !m.sending {
		t.Fatal("dynamic subagent invocation did not start a turn")
	}
	args, ok := m.activityArgs["direct-subagent"].(map[string]any)
	if !ok || args["system_prompt"] != "Be precise" {
		t.Fatalf("dynamic subagent arguments = %#v", m.activityArgs["direct-subagent"])
	}
	m.turnCancel()
}

func TestHandleKey_TabCompletesModel(t *testing.T) {
	m := newTestAppModel(t)
	m.input.SetValue("/model clau")
	_, cmd := m.handleKey(tea.KeyPressMsg{Code: tea.KeyTab})
	if cmd != nil {
		t.Fatal("Tab completion returned a command")
	}
	if got := m.input.Value(); !strings.Contains(got, "claude") {
		t.Fatalf("completed input = %q, want a claude model", got)
	}
}

func TestHandleKey_TabCompletesSlashCommand(t *testing.T) {
	m := newTestAppModel(t)
	m.input.SetValue("/ag")

	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyTab})

	if cmd != nil {
		t.Fatal("Tab completion returned a command")
	}
	if got := m.input.Value(); got != "/agent" {
		t.Errorf("input after Tab = %q, want /agent", got)
	}
}

func TestHandleKey_TabCompletesSkillAndAgent(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "skill", input: "/code-r", want: "/code-review"},
		{name: "agent mention", input: "@cod", want: "@coder "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := newTestAppModel(t)
			m.input.SetValue(tt.input)
			_, cmd := m.handleKey(tea.KeyPressMsg{Code: tea.KeyTab})
			if cmd != nil {
				t.Fatal("Tab completion returned a command")
			}
			if got := m.input.Value(); got != tt.want {
				t.Fatalf("completed input = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestHandleKey_DownSelectsNextSlashCompletion(t *testing.T) {
	m := newTestAppModel(t)
	m.input.SetValue("/ag")

	_, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	_, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyTab})

	if got := m.input.Value(); got != "/agents" {
		t.Errorf("input after Down+Tab = %q, want /agents", got)
	}
}

func TestView_ShowsSlashCommandCompletions(t *testing.T) {
	m := newTestAppModel(t)
	_, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.input.SetValue("/mod")
	m.resizeViewport()

	view := m.View()
	if !strings.Contains(view.Content, "tab complete") || !strings.Contains(view.Content, "/model") {
		t.Errorf("View() does not show slash completions: %q", view.Content)
	}
	if got, want := m.viewport.Height(), 24; got != want {
		t.Errorf("viewport height with completions = %d, want %d", got, want)
	}
}

func TestUpdate_KeyReleasesDoNotTriggerPressActions(t *testing.T) {
	tests := []struct {
		name string
		msg  tea.KeyReleaseMsg
	}{
		{name: "Enter", msg: tea.KeyReleaseMsg{Code: tea.KeyEnter}},
		{name: "Alt+Enter", msg: tea.KeyReleaseMsg{Code: tea.KeyEnter, Mod: tea.ModAlt}},
		{name: "Ctrl+A", msg: tea.KeyReleaseMsg{Code: 'a', Mod: tea.ModCtrl}},
		{name: "Ctrl+M", msg: tea.KeyReleaseMsg{Code: 'm', Mod: tea.ModCtrl}},
		{name: "Ctrl+/", msg: tea.KeyReleaseMsg{Code: '/', Mod: tea.ModCtrl}},
		{name: "Ctrl+C", msg: tea.KeyReleaseMsg{Code: 'c', Mod: tea.ModCtrl}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := &appModel{cancel: func() {}, queuedMessages: []string{"existing"}}
			_, cmd := m.Update(tt.msg)
			if cmd != nil {
				t.Fatal("key release returned a command")
			}
			if m.quitting || m.picker != nil || len(m.queuedMessages) != 1 || m.queuedMessages[0] != "existing" {
				t.Fatalf("key release changed action state: quitting=%v picker=%v queuedMessages=%q", m.quitting, m.picker != nil, m.queuedMessages)
			}
		})
	}
}

func TestFinalizeTurn_DispatchesQueuedFollowUp(t *testing.T) {
	m := newTestAppModel(t)
	m.sending = true
	m.queuedMessages = []string{"follow-up message"}
	m.appendTurnText("first response")

	cmd := m.finalizeTurn(nil)

	if cmd == nil {
		t.Fatal("finalizeTurn() did not return the queued message command")
	}
	if len(m.queuedMessages) != 0 {
		t.Errorf("queuedMessages = %q after finalizeTurn, want empty", m.queuedMessages)
	}
	if !m.sending {
		t.Fatal("queued follow-up was not dispatched")
	}
	if got, ok := m.history.Prev(""); !ok || got != "follow-up message" {
		t.Errorf("history.Prev() = %q, %v; want queued follow-up", got, ok)
	}
}

func TestFinalizeTurn_BudgetErrorStopsQueuedRetries(t *testing.T) {
	m := newTestAppModel(t)
	m.sending = true
	m.budgetRetried = true
	m.queuedMessages = []string{"do not retry yet"}
	m.appendTurnActivity(RenderToolActivity("@coder ", "file_read", map[string]any{"path": "app.go"}, true, nil))

	cmd := m.finalizeTurn(fmt.Errorf("agent stream: token budget exceeded for session %q: used 10 of 10 tokens", "session"))

	if cmd != nil {
		t.Fatal("budget exhaustion dispatched a queued request")
	}
	transcript := strings.Join(m.blocks, "\n")
	if !strings.Contains(transcript, "Use /clear to start a fresh session") {
		t.Fatalf("budget error did not explain recovery: %q", m.blocks)
	}
	if !strings.Contains(transcript, "file_read") {
		t.Fatalf("failed turn discarded its activity timeline: %q", transcript)
	}
	if m.statusMsg != "budget exhausted │ /compact to continue" {
		t.Fatalf("statusMsg = %q", m.statusMsg)
	}
}

func TestFinalizeTurn_BudgetErrorDoesNotReplayCompletedActions(t *testing.T) {
	m := newTestAppModel(t)
	m.sending = true
	m.activeRequest = "continue the task"
	m.lastKnownUsage.PromptTokens = 10
	oldSession := m.orch.CurrentSessionID()

	cmd := m.finalizeTurn(fmt.Errorf("token budget exceeded for session %q: used 10 of 10 tokens", oldSession))

	if cmd != nil || m.sending || m.budgetRetried {
		t.Fatal("budget exhaustion must not replay the task")
	}
	if got := m.orch.CurrentSessionID(); got != oldSession {
		t.Fatalf("failure must retain session: old=%q new=%q", oldSession, got)
	}
	if m.lastKnownUsage.PromptTokens != 10 {
		t.Fatalf("failure discarded usage: %+v", m.lastKnownUsage)
	}
	if got := m.renderTranscript(); !strings.Contains(got, "token") {
		t.Fatalf("failure not visible in transcript: %q", got)
	}
}

func TestEnterWhileSendingAddsPromptToRunningTask(t *testing.T) {
	m := newTestAppModel(t)
	canceled := false
	m.sending = true
	m.turnCancel = func() { canceled = true }
	m.steering = orchestrator.NewSteeringInbox()
	m.input.SetValue("also handle the nil case")

	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})

	if cmd != nil || canceled || m.turnInterrupted {
		t.Fatalf("Enter interrupted the running task: cmd=%v canceled=%v", cmd != nil, canceled)
	}
	if got := m.steering.Pending(); len(got) != 1 || got[0] != "also handle the nil case" {
		t.Fatalf("pending steering = %q", got)
	}
	if len(m.queuedMessages) != 0 || m.input.Value() != "" {
		t.Fatalf("queued = %q, input = %q", m.queuedMessages, m.input.Value())
	}
	if got := m.renderTranscript(); !strings.Contains(got, "waiting for the current step") || !strings.Contains(got, "also handle the nil case") {
		t.Fatalf("pending input not visible in the active turn: %q", got)
	}
	if got, ok := m.history.Prev(""); !ok || got != "also handle the nil case" {
		t.Fatalf("history.Prev() = %q, %v", got, ok)
	}
}

func TestEnterWhileSendingQueuesCommandsAndInputForUnsteerableTurns(t *testing.T) {
	m := newTestAppModel(t)
	canceled := false
	m.sending = true
	m.turnCancel = func() { canceled = true }
	m.steering = orchestrator.NewSteeringInbox()
	for _, line := range []string{"/usage", "!go test ./..."} {
		m.input.SetValue(line)
		_, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	}
	m.steering = nil // e.g. a direct /subagent run or maintenance
	m.input.SetValue("plain prompt")
	_, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})

	if got := strings.Join(m.queuedMessages, "|"); got != "/usage|!go test ./...|plain prompt" || canceled {
		t.Fatalf("queued = %q, canceled = %v", got, canceled)
	}
}

func TestEnterWhileSendingRefusesCommandsThatNeedAnIdleSession(t *testing.T) {
	m := newTestAppModel(t)
	canceled := false
	m.sending = true
	m.turnCancel = func() { canceled = true }
	m.steering = orchestrator.NewSteeringInbox()
	m.input.SetValue("/clear")

	_, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})

	if canceled || len(m.queuedMessages) != 0 || len(m.steering.Pending()) != 0 {
		t.Fatalf("canceled = %v, queued = %q, pending = %q", canceled, m.queuedMessages, m.steering.Pending())
	}
	if got := strings.Join(m.blocks, "\n"); !strings.Contains(got, "cannot clear context while a response is in progress") {
		t.Fatalf("refusal not shown: %q", got)
	}
}

func TestSteeringShowsWhenPickedUpAndLeftoverRunsNext(t *testing.T) {
	m := newTestAppModel(t)
	m.sending = true
	m.turnID = 4
	inbox := orchestrator.NewSteeringInbox()
	m.steering = inbox
	m.appendTurnText("working on it")
	inbox.Push("use the v2 endpoint")
	if drained := inbox.DrainPendingInput(context.Background()); len(drained) != 1 {
		t.Fatalf("drained = %q", drained)
	}
	inbox.Push("and update the changelog") // arrives after the last tool round

	_, cmd := m.Update(steeringDeliveredMsg{turnID: 4, ctx: context.Background(), inbox: inbox})
	if cmd == nil {
		t.Fatal("delivery listener was not re-armed")
	}
	last := m.activeTurnItems[len(m.activeTurnItems)-1]
	if last.kind != turnItemSteer || last.content != "use the v2 endpoint" {
		t.Fatalf("last active item = %+v, want the picked-up input", last)
	}

	m.queuedMessages = []string{"queued after"}
	if cmd := m.finalizeTurn(nil); cmd == nil || !m.sending {
		t.Fatal("undelivered input was not sent as the next prompt")
	}
	if got, ok := m.history.Prev(""); !ok || got != "and update the changelog" {
		t.Fatalf("next prompt = %q, %v", got, ok)
	}
	if got := strings.Join(m.queuedMessages, "|"); got != "queued after" {
		t.Fatalf("queue = %q, want Alt+Enter follow-ups after the leftover", got)
	}
	if got := strings.Join(m.blocks, "\n"); !strings.Contains(got, "added to task") || !strings.Contains(got, "use the v2 endpoint") {
		t.Fatalf("finished turn does not show the picked-up input: %q", got)
	}
	if inbox.Push("too late") {
		t.Fatal("the finished turn's inbox still accepts input")
	}
}

func TestStaleSteeringDeliveryIsIgnored(t *testing.T) {
	m := newTestAppModel(t)
	m.sending = true
	m.turnID = 2
	m.steering = orchestrator.NewSteeringInbox()
	old := orchestrator.NewSteeringInbox()

	if _, cmd := m.Update(steeringDeliveredMsg{turnID: 1, ctx: context.Background(), inbox: old}); cmd != nil || len(m.activeTurnItems) != 0 {
		t.Fatal("stale delivery changed the active turn")
	}
}

func TestQueueDoesNotStallOnEntriesThatStartNoTurn(t *testing.T) {
	m := newTestAppModel(t)
	m.sending = true
	m.queuedMessages = []string{"/help", "next prompt"}

	if cmd := m.finalizeTurn(nil); cmd == nil {
		t.Fatal("no queued command dispatched")
	}
	if !m.sending || len(m.queuedMessages) != 0 {
		t.Fatalf("sending = %v, queue = %q; the prompt after /help must start", m.sending, m.queuedMessages)
	}
	if got, ok := m.history.Prev(""); !ok || got != "next prompt" {
		t.Fatalf("history.Prev() = %q, %v", got, ok)
	}
}

func TestShellEscapeHoldsQueueUntilItFinishes(t *testing.T) {
	m := newTestAppModel(t)
	m.shellPending = 1
	m.queuedMessages = []string{"fix the failures"}

	if cmd := m.dispatchQueued(); cmd != nil || m.sending {
		t.Fatal("queued prompt started while a shell escape was running")
	}
	_, _ = m.Update(shellDoneMsg{output: "FAIL"})
	if m.shellPending != 0 || !m.sending || len(m.queuedMessages) != 0 {
		t.Fatalf("shellPending = %d, sending = %v, queue = %q", m.shellPending, m.sending, m.queuedMessages)
	}
}

func TestQueuedFollowUpsPreserveFIFOOrder(t *testing.T) {
	m := newTestAppModel(t)
	m.sending = true
	for _, prompt := range []string{"first", "second", "third"} {
		m.input.SetValue(prompt)
		_, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModAlt})
	}

	if got, want := strings.Join(m.queuedMessages, "|"), "first|second|third"; got != want {
		t.Fatalf("queued order = %q, want %q", got, want)
	}
}

func TestCtrlCInterruptsActiveTurnBeforeQuitting(t *testing.T) {
	m := newTestAppModel(t)
	canceled := false
	m.sending = true
	m.turnCancel = func() { canceled = true }

	_, cmd := m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})

	if cmd != nil || m.quitting {
		t.Fatal("Ctrl+C quit while a turn was active")
	}
	if !canceled || m.statusMsg != "interrupting..." {
		t.Fatalf("Ctrl+C cancellation = %v, status = %q", canceled, m.statusMsg)
	}
}

func TestStaleStreamDeltaDoesNotMutateActiveTurn(t *testing.T) {
	m := newTestAppModel(t)
	m.turnID = 2
	m.activeAgentText.WriteString("current")

	_, cmd := m.handleStreamDelta(streamDeltaMsg{
		turnID: 1,
		resp:   &model.ChatResponse{Content: "stale"},
	})

	if cmd != nil || m.activeAgentText.String() != "current" {
		t.Fatalf("stale stream mutated active text: %q", m.activeAgentText.String())
	}
}

func TestResponsiveChromeFitsTerminalWidth(t *testing.T) {
	for _, width := range []int{120, 80, 40, 20} {
		t.Run(fmt.Sprintf("width_%d", width), func(t *testing.T) {
			m := newTestAppModel(t)
			m.workDir = "/a/very/long/workspace/path/that/must/not/wrap/the/header"
			m.statusMsg = "a long status message that must degrade before wrapping"
			m.sending = true
			m.queuedMessages = []string{"one", "two"}
			_, _ = m.Update(tea.WindowSizeMsg{Width: width, Height: 24})

			for name, line := range map[string]string{
				"header": m.renderHeaderBar(),
				"status": m.renderStatusBar(),
			} {
				if got := lipgloss.Width(line); got > width {
					t.Fatalf("%s width = %d, terminal width = %d: %q", name, got, width, line)
				}
			}
		})
	}
}

func TestNarrowViewStaysWithinTerminalBounds(t *testing.T) {
	for _, size := range []struct{ width, height int }{{40, 10}, {20, 6}} {
		t.Run(fmt.Sprintf("%dx%d", size.width, size.height), func(t *testing.T) {
			m := newTestAppModel(t)
			_, _ = m.Update(tea.WindowSizeMsg{Width: size.width, Height: size.height})
			m.sending = true
			m.appendTurnActivity(RenderToolCall("very_long_tool_name", strings.Repeat("x", 100)))
			m.appendTurnText("A response that must wrap within a narrow terminal pane.")
			m.refreshViewport()

			view := m.View().Content
			for i, line := range strings.Split(view, "\n") {
				if got := lipgloss.Width(line); got > size.width {
					t.Fatalf("line %d width = %d, terminal width = %d: %q", i, got, size.width, line)
				}
			}
			if got := lipgloss.Height(view); got > size.height {
				t.Fatalf("view height = %d, terminal height = %d", got, size.height)
			}
		})
	}
}

func TestUnicodeBackspaceRemovesWholeRune(t *testing.T) {
	if got := removeLastRune("model界"); got != "model" {
		t.Fatalf("removeLastRune() = %q, want model", got)
	}
}

func TestUnsupportedKeyboardEnhancements_HasSlashModelFallback(t *testing.T) {
	m := newTestAppModel(t)
	m.input.SetValue("/model definitely-not-a-model")

	_, cmd := m.Update(tea.KeyboardEnhancementsMsg{})
	if cmd != nil {
		t.Fatal("unsupported keyboard enhancement state returned a command")
	}
	_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd != nil {
		t.Fatal("slash fallback returned a command")
	}
	if m.picker != nil {
		t.Fatal("slash fallback unexpectedly opened a picker")
	}
	if got := strings.Join(m.blocks, "\n"); !strings.Contains(got, "definitely-not-a-model") {
		t.Errorf("slash fallback was not handled; transcript = %q", got)
	}
	if !strings.Contains(helpText, "ctrl+l") || !strings.Contains(helpText, "ctrl+m") {
		t.Fatal("/help does not document login or model picker shortcuts")
	}
}

func TestRenderTranscript_EmptyBlocks(t *testing.T) {
	m := &appModel{}
	got := m.renderTranscript()
	if got != "" {
		t.Errorf("renderTranscript() with no blocks = %q, want empty", got)
	}
}

func TestInstallApprovalHandlersDelegatesToCompositionOwner(t *testing.T) {
	stub := &approvalInstallerStub{}
	wantCalled := false
	handler := func(context.Context, string, map[string]any) (bool, error) {
		wantCalled = true
		return true, nil
	}
	installApprovalHandlers(stub, handler)
	if stub.calls != 1 || stub.handler == nil {
		t.Fatalf("SetApprovalHandler calls = %d, handler nil = %v; want 1, false", stub.calls, stub.handler == nil)
	}
	if _, err := stub.handler(context.Background(), "shell", nil); err != nil {
		t.Fatalf("installed handler error = %v", err)
	}
	if !wantCalled {
		t.Fatal("installApprovalHandlers did not pass through the TUI handler")
	}
}

func TestUsageSummaryShowsCacheHits(t *testing.T) {
	m := newTestAppModel(t)
	m.lastTurnCost = budget.SessionCost{
		InputTokens:         400,
		OutputTokens:        20,
		CacheReadTokens:     12000,
		CacheCreationTokens: 80,
		SpentMicrodollars:   100,
	}
	m.lastModelCalls = 3
	m.lastToolCalls = 5

	summary := m.usageSummary()
	for _, want := range []string{
		"Last turn: total input 12480", "uncached 480 (incl. 80 cache-write tokens)", "cached 12000", "output 20", "reuse 96%",
		"3 model calls │ 5 tool calls", "Session: total input 0", "cached 0 │ reuse n/a", "0 model calls │ 0 tool calls",
		"locally observed changes, not provider evictions", "tool schemas 0", "system prompt 0", "project instructions 0", "other 0", "compactions 0",
	} {
		if !strings.Contains(summary, want) {
			t.Errorf("usageSummary() = %q, want substring %q", summary, want)
		}
	}
	if strings.Contains(summary, "context 12500") || strings.Contains(summary, "cache n/a") {
		t.Errorf("usageSummary() mislabels aggregate context or cache: %q", summary)
	}
	status := m.usageStatus()
	if !strings.Contains(status, "cache") {
		t.Errorf("usageStatus() = %q, want cache hits", status)
	}
}

func TestUsageSummaryInclusivePromptFallback(t *testing.T) {
	m := newTestAppModel(t)
	m.lastModelCalls = 1
	m.lastKnownUsage = model.Usage{PromptTokens: 100, CacheReadInPrompt: true, CacheReadTokens: 75, CacheCreationTokens: 10, CompletionTokens: 12}
	got := m.usageSummary()
	for _, want := range []string{"total input 100 │ output 12", "uncached 25 (incl. 10 cache-write tokens)", "cached 75 │ reuse 75%", "1 model call │ 0 tool calls"} {
		if !strings.Contains(got, want) {
			t.Errorf("usageSummary() = %q, want substring %q", got, want)
		}
	}
}

func TestFormatCostReportsUnpricedCalls(t *testing.T) {
	for _, tt := range []struct {
		cost     budget.Microdollars
		unpriced int64
		want     string
	}{
		{cost: 0, unpriced: 0, want: "$0.0000"},
		{cost: 12_345, unpriced: 0, want: "$0.0123"},
		{cost: 0, unpriced: 2, want: "unpriced"},
		{cost: 12_345, unpriced: 1, want: "≥$0.0123"},
	} {
		if got := formatCost(tt.cost, tt.unpriced); got != tt.want {
			t.Errorf("formatCost(%d, %d) = %q, want %q", tt.cost, tt.unpriced, got, tt.want)
		}
	}
}

func TestUsageShowsTurnCostAndUnpricedCalls(t *testing.T) {
	m := newTestAppModel(t)
	m.lastTurnCost = budget.SessionCost{InputTokens: 10, OutputTokens: 2, SpentMicrodollars: 45_000, UnpricedCalls: 1}
	m.lastModelCalls = 2
	if got := m.usageStatus(); !strings.HasSuffix(got, "· ≥$0.0450") {
		t.Errorf("usageStatus() = %q, want partial turn cost suffix", got)
	}
	if got := m.usageSummary(); !strings.Contains(got, "cost ≥$0.0450") {
		t.Errorf("usageSummary() = %q, want partial turn cost", got)
	}
}

func TestFinalizeTurnDoesNotKeepPreviousTurnUsage(t *testing.T) {
	m := newTestAppModel(t)
	m.lastTurnCost = budget.SessionCost{InputTokens: 900, OutputTokens: 90, SpentMicrodollars: 7_000}
	m.lastModelCalls = 4
	m.lastKnownUsage = model.Usage{PromptTokens: 900, CompletionTokens: 90}
	m.turnModelCalls = 0
	m.sending = true

	m.finalizeTurn(nil)

	if m.lastTurnCost != (budget.SessionCost{}) || m.lastModelCalls != 0 {
		t.Fatalf("lastTurnCost = %+v, lastModelCalls = %d; want this turn's (empty) usage", m.lastTurnCost, m.lastModelCalls)
	}
	if got := m.usageStatus(); strings.Contains(got, "900") || !strings.Contains(got, "· 0 calls ·") || !strings.HasSuffix(got, "$0.0000") {
		t.Fatalf("usageStatus() = %q, want zero usage for a turn without model calls", got)
	}
}

func TestStatusBarOmitsSessionCostBeforeAnyCall(t *testing.T) {
	m := newTestAppModel(t)
	if got := m.sessionCostSegment(); got != "" {
		t.Fatalf("sessionCostSegment() = %q, want empty before any model call", got)
	}
}

func TestLastNLinesKeepsTheTail(t *testing.T) {
	got := lastNLines("a\nb\nc\nd", 3)
	want := []string{"b", "c", "d"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("lastNLines = %q, want %q", got, want)
	}
	got = lastNLines("a\nb\nc\n", 3)
	want = []string{"b", "c", ""}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("lastNLines trailing newline = %q, want %q", got, want)
	}
	if got := lastNLines("", 10); got != nil {
		t.Fatalf("empty lastNLines = %q, want nil", got)
	}
}

func TestSignedInUsesCachedAuthIdentity(t *testing.T) {
	m := newTestAppModel(t)
	_ = m.signedIn()
	if m.authCheckedAt.IsZero() {
		t.Fatal("signedIn did not record auth identity")
	}
	m.authSignedIn = true
	m.authModelID = "cached-model"
	if !m.signedIn() {
		t.Fatal("cached signed-in identity was ignored")
	}
	if m.sessionIdentitySegment() != "cached-model" {
		t.Fatalf("sessionIdentitySegment = %q, want cached-model", m.sessionIdentitySegment())
	}
	m.invalidateAuthIdentity()
	if !m.authCheckedAt.IsZero() || m.authCatalog != nil {
		t.Fatal("invalidateAuthIdentity did not clear cache")
	}
}
