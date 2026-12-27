package tui

import (
	"strings"
	"testing"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/spawn08/chronos/engine/model"
)

func TestUsageRailKeepsMeasurementsWhole(t *testing.T) {
	window := contextWindow{used: 96000, limit: 128000}
	const cost = "≥$0.0472"
	for width := 1; width <= 80; width++ {
		rail := ansi.Strip(usageRail(window, cost, width))
		if ansi.StringWidth(rail) > width || (strings.Contains(rail, "$") && !strings.Contains(rail, cost)) {
			t.Fatalf("partial or overflowing rail at %d: %q", width, rail)
		}
		if width >= 17 && (!strings.Contains(rail, cost) || !strings.Contains(rail, "75%")) {
			t.Fatalf("missing compact measurement at %d: %q", width, rail)
		}
	}
	if rail := ansi.Strip(usageRail(window, cost, 80)); !strings.Contains(rail, "[######--]") || !strings.Contains(rail, "96.0k/128.0k") {
		t.Fatalf("missing detailed usage: %q", rail)
	}
	if rail := ansi.Strip(usageRail(contextWindow{used: 5000}, "unpriced", 80)); rail != "ctx 5.0k  session unpriced" {
		t.Fatalf("invented model window or price: %q", rail)
	}
}

func TestFooterDoesNotTreatStreamSummaryAsRequestContext(t *testing.T) {
	m := newTestAppModel(t)
	m.followOutput = true
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m.sending = true
	m.handleStreamDelta(streamDeltaMsg{ctx: m.ctx, resp: &model.ChatResponse{Usage: model.Usage{PromptTokens: 96000, ContextTokens: 96004, CompletionTokens: 4}}})
	if bar := ansi.Strip(m.renderStatusBar()); strings.Contains(bar, "ctx ") {
		t.Fatalf("invented context from streamed summary: %s", bar)
	}
	m.finalizeTurn(nil)
	m.resetDisplayedSession()
	if m.currentWindow() != (contextWindow{}) || m.lastKnownUsage != (model.Usage{}) {
		t.Fatal("stream summary leaked into reset session")
	}
}

func TestComposerHintsFollowTurnInFooter(t *testing.T) {
	m := newTestAppModel(t)
	m.input.Focus()
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	check := func(hint string) {
		t.Helper()
		box := ansi.Strip(m.bottomView)
		footer := ansi.Strip(m.renderStatusBar())
		if !strings.Contains(footer, hint) || strings.Contains(box, hint) || lipgloss.Height(box) != 3 || lipgloss.Width(box) != m.width {
			t.Fatalf("expected %q in footer below the framed composer:\n%s\n%s", hint, box, footer)
		}
	}
	check("ctrl+/ commands")
	m.input.SetValue("explain this package")
	m.resizeViewport()
	check("enter send")
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	check("enter steer")
	m.appendTurnText("done")
	m.finalizeTurn(nil)
	check("drag to copy")
}

func TestUserTurnReflowsAndWorkspaceKeepsProjectName(t *testing.T) {
	m := newTestAppModel(t)
	m.workDir = "/home/person/long/path/to/工作/my-project"
	m.followOutput = true
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	const prompt = "Show me where this package is used."
	m.appendUserTurn(prompt)
	if got := strings.TrimRight(ansi.Strip(m.viewport.GetContent()), " "); got != " ❯ "+prompt {
		t.Fatalf("short turn not compact: %q", got)
	}
	for width := 20; width <= 100; width++ {
		m.Update(tea.WindowSizeMsg{Width: width, Height: 16})
		header := ansi.Strip(m.renderHeaderBar())
		if width >= 50 && !strings.Contains(header, "my-project") {
			t.Fatalf("lost project at %d: %q", width, header)
		}
		if view := m.View().Content; lipgloss.Width(view) > width || lipgloss.Height(view) > 16 {
			t.Fatalf("overflow at %d:\n%s", width, ansi.Strip(view))
		}
	}
	if got := strings.TrimRight(ansi.Strip(m.viewport.GetContent()), " "); got != " ❯ "+prompt || !strings.Contains(m.copyTranscriptText(), prompt) {
		t.Fatalf("reflow lost original text: %q", got)
	}
}

func TestCompactActivityStackPreservesActionableCalls(t *testing.T) {
	m := newTestAppModel(t)
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	items := []turnItem{
		{kind: turnItemActivity, activity: activityModel, content: "model"},
		{kind: turnItemActivity, content: "read · done"},
		{kind: turnItemActivity, content: "edit · writing"},
		{kind: turnItemActivity, content: "shell · failed"},
		{kind: turnItemActivity, content: "write · not run"},
		{kind: turnItemActivity, content: "grep · done"},
		{kind: turnItemText, content: "answer"},
	}
	got := ansi.Strip(m.renderItemList(items))
	want := " ├  model\n ├  5 tool calls\n ├  edit · writing\n ├  shell · failed\n ├  write · not run\n │\n ├  answer"
	if got != want {
		t.Fatalf("unexpected activity stack:\n%s", got)
	}
	if got := SummarizeArgs(strings.Repeat("界", 40)); !utf8.ValidString(got) || !strings.HasSuffix(got, "...") {
		t.Fatalf("broken unicode in tool summary: %q", got)
	}
}

func TestScreenSeparatesWorkspaceConversationAndControls(t *testing.T) {
	m := newTestAppModel(t)
	m.workDir = "/work/layout-demo"
	m.operational.PermissionMode = "allow"
	m.followOutput = true
	m.input.Focus()
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 18})
	m.appendUserTurn("Explain the layout")
	m.sending = true
	m.workLabel = "waiting for model"
	m.resizeViewport()
	m.refreshViewportNow()

	view := ansi.Strip(m.View().Content)
	rows := strings.Split(view, "\n")
	if len(rows) != 18 || !strings.Contains(rows[16], "layout-demo") || !strings.Contains(rows[15], "permissions allow") {
		t.Fatalf("workspace missing or screen height changed:\n%s", view)
	}
	composer := len(rows) - 6
	if !strings.Contains(strings.Join(rows[:composer-1], "\n"), "Explain the layout") ||
		!strings.Contains(rows[composer-1], "waiting for model") ||
		rows[composer] != strings.Repeat("─", 80) || rows[composer+2] != rows[composer] ||
		!strings.Contains(rows[len(rows)-1], "ctrl+c stop") ||
		strings.Count(view, "waiting for model") != 1 || strings.Contains(view, "thinking...") {
		t.Fatalf("conversation or controls in the wrong region:\n%s", view)
	}
}

func TestSelectedCompletionStaysVisibleOnNarrowScreens(t *testing.T) {
	choices := []string{"/agent", "/agents", "/model", "/memory", "/resume"}
	m := &appModel{width: 22}
	for i, command := range choices {
		m.completionIdx = i
		row := ansi.Strip(m.renderCommandCompletions(choices))
		if !strings.Contains(row, command) || ansi.StringWidth(row) > m.width {
			t.Fatalf("selection %q not visible within %d columns: %s", command, m.width, row)
		}
	}
}

func TestSystemBlocksReflowWithoutChangingCopy(t *testing.T) {
	m := newTestAppModel(t)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	const notice = "Resume: chronos-code --resume sess_0123456789abcdef"
	m.appendSystem(notice)
	m.Update(tea.WindowSizeMsg{Width: 32, Height: 12})
	if got := ansi.Strip(m.viewport.GetContent()); lipgloss.Width(got) > 32 || !strings.Contains(got, "sess_0123456789abcdef") {
		t.Fatalf("resume command clipped on resize: %q", got)
	}
	if got := m.copyTranscriptText(); !strings.Contains(got, notice) {
		t.Fatalf("copy included display line breaks: %q", got)
	}
}
