package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/spawn08/chronos-code/indexer/hostshell"
)

// Fixed chrome must stay on one row even for provider errors and odd paths.
func chromeText(text string) string {
	return strings.Join(strings.Fields(ansi.Strip(text)), " ")
}

func chromeRow(left, right string, width int) string {
	gap := width - ansi.StringWidth(left) - ansi.StringWidth(right)
	return left + styleStatusFill.Render(strings.Repeat(" ", max(0, gap))) + right
}

// A window is per completed foreground request, not per turn.
type contextWindow struct{ used, limit int }

func (m *appModel) currentWindow() contextWindow {
	window := m.orch.LastRequestContext()
	if window.InputTokens > 0 {
		return contextWindow{window.InputTokens, window.Limit}
	}
	return contextWindow{}
}

func (w contextWindow) percent() int {
	return int(float64(w.used) / float64(w.limit) * 100)
}

func (w contextWindow) label() string {
	if w.used <= 0 {
		return ""
	}
	if w.limit <= 0 {
		return "ctx " + formatTokenCount(w.used)
	}
	return fmt.Sprintf("ctx %s/%s (%d%%)", formatTokenCount(w.used), formatTokenCount(w.limit), w.percent())
}

func (w contextWindow) compact() string {
	if w.used > 0 && w.limit > 0 {
		return fmt.Sprintf("ctx %d%%", w.percent())
	}
	return w.label()
}

// Keep the two measurements atomic. In particular don't truncate a price or
// drop the lower-bound marker when only some calls have known prices.
func usageRail(w contextWindow, cost string, width int) string {
	if width <= 0 || (w.used <= 0 && cost == "") {
		return ""
	}
	label := w.label()
	meter := ""
	style := styleStatusRight
	if w.used > 0 && w.limit > 0 {
		pct := w.percent()
		filled := min(8, pct*8/100)
		meter = "[" + strings.Repeat("#", filled) + strings.Repeat("-", 8-filled) + "] "
		if pct >= 95 {
			style = styleStatusHookFail
		} else if pct >= 80 {
			style = styleStatusWarning
		}
	}
	for _, ctx := range []string{meter + label, label, w.compact(), ""} {
		gap := ""
		if ctx != "" && cost != "" {
			gap = "  "
		}
		if remaining := width - ansi.StringWidth(ctx+gap+cost); remaining >= 0 && (cost != "" || ctx != "") {
			if cost != "" && remaining >= len("session ") {
				cost = "session " + cost
			}
			return style.Render(ctx) + styleHeaderBar.Render(gap+cost)
		}
	}
	if compact := w.compact(); ansi.StringWidth(compact) <= width {
		return style.Render(compact)
	}
	return ""
}

func (m *appModel) renderStatusBar() string {
	if m.width <= 0 {
		return ""
	}
	// Busy state, follow controls and explicit feedback take precedence over
	// telemetry. A normal completed turn is not a permanent notification.
	state := ""
	if (m.workInProgress() && !m.showActivityRow()) || m.approval != nil {
		state = m.activityStatus()
	}
	msg := chromeText(m.statusMsg)
	followHint := ""
	if !m.followOutput {
		followHint = "ctrl+end follow"
		if m.width >= 72 {
			followHint = fmt.Sprintf("scrolled %d%% · ctrl+end follow", int(m.viewport.ScrollPercent()*100))
			if m.viewportDirty {
				followHint = "new output · ctrl+end follow"
			}
		}
	}
	if m.orch.PlanMode() {
		state += "  plan"
	}
	if m.steering != nil {
		if n := len(m.steering.Pending()); n > 0 {
			state += fmt.Sprintf("  adding %d", n)
		}
	}
	if n := len(m.queuedMessages); n > 0 {
		state += fmt.Sprintf("  queued %d", n)
	}
	stateStyle := styleStatusLeft
	if m.approval != nil {
		stateStyle = styleStatusWarning
	}
	showMsg := msg != "" && !(m.sending && msg == chromeText(m.workLabel))
	stateBudget := m.width
	if showMsg {
		// Keep a short feedback prefix beside activity on narrow terminals.
		stateBudget -= min(14, max(0, m.width-17))
	}
	if followHint != "" {
		prefix := "  "
		if state == "" {
			prefix = " "
		}
		if ansi.StringWidth(state+prefix+followHint) <= stateBudget {
			state += prefix + followHint
		}
	}
	left := stateStyle.Render(ansi.Truncate(state, stateBudget, "…"))
	room := m.width - ansi.StringWidth(left) - 1
	if showMsg && room > 1 {
		left += styleHeaderBar.Render(" " + ansi.Truncate(msg, room-1, "…"))
		room = m.width - ansi.StringWidth(left) - 1
	}
	if room < 3 {
		return chromeRow(left, "", m.width)
	}
	_, modelID := m.orch.EffectiveModelInfo()
	modelID = chromeText(modelID)
	window, cost := m.currentWindow(), m.sessionCostSegment()
	// Reserve a short model name when it fits beside compact usage.
	budget := room - 2
	reserve := min(20, ansi.StringWidth(modelID)) + 2
	minimum := ansi.StringWidth(strings.TrimSpace(window.compact() + "  " + cost))
	if minimum+reserve <= budget {
		budget -= reserve
	}
	if m.width < 48 && window.used > 0 {
		budget = min(budget, minimum)
	}
	right := usageRail(window, cost, budget)
	if right != "" {
		right += styleStatusFill.Render(" ")
		room -= ansi.StringWidth(right) + 1
	}
	add := func(style terminalStyle, text string) {
		text = chromeText(text)
		n := ansi.StringWidth(text) + 2
		if text != "" && n <= room {
			left += style.Render("  " + text)
			room -= n
		}
	}
	if room >= 8 {
		add(styleStatusModel, ansi.Truncate(modelID, room-2, "…"))
	}
	if !showMsg && m.framedComposer() && !m.bottomModal && m.inspection == nil {
		add(styleDim, m.composerHints()[0])
	}
	if ident := m.sessionIdentitySegment(); ident != modelID {
		add(styleStatusRight, ident)
	}
	add(styleStatusSub, m.pendingSubagentSegment())
	if label, age, ok := m.orch.LastHookActivity(); ok && age < 30*time.Second {
		style := styleStatusHookOK
		if strings.Contains(label, "✗") {
			style = styleStatusHookFail
		}
		add(style, "hook:"+label)
	}
	if think := m.orch.ThinkingLevel(); think != "off" && think != "" {
		add(styleStatusRight, "think:"+think)
	}
	if m.orch.PlanMode() || m.height < 16 {
		add(styleStatusRight, string(m.orch.VerificationMode()))
	}
	if !m.stream {
		add(styleStatusRight, "batch")
	}
	return chromeRow(left, right, m.width)
}

func (m *appModel) framedComposer() bool { return m.height >= 14 }

func (m *appModel) showActivityRow() bool {
	return m.framedComposer() && m.workInProgress() && !m.bottomModal && m.inspection == nil
}

func (m *appModel) renderActivityRow() string {
	return styleStatusLeft.Render(ansi.Truncate(m.activityStatus(), m.width, "…"))
}

func (m *appModel) composerHints() []string {
	hints := []string{"ctrl+/ commands", "@ files", "! shell", "ctrl+r history"}
	value := strings.TrimSpace(m.input.Value())
	switch {
	case m.shellPending > 0:
		hints = []string{"ctrl+c stop", "enter queue", hostshell.Name()}
	case strings.HasPrefix(value, "!"):
		hints = []string{"! " + hostshell.Name(), "enter run", "output stays local"}
		if m.sending {
			hints = []string{"! " + hostshell.Name(), "enter queue"}
		}
	case m.sending:
		hints = []string{"ctrl+c stop", "alt+enter queue"}
		if m.steering != nil && !strings.HasPrefix(value, "/") && !strings.HasPrefix(value, "@") {
			hints = append([]string{"enter steer"}, hints...)
		}
		if len(m.activeTurnItems) > 0 {
			hints = append(hints, "ctrl+o tools")
		}
	case len(m.inputCompletions()) > 0:
		hints = []string{"tab complete", "up/down select", "enter submit"}
	case value != "":
		hints = []string{"enter send", "shift+enter newline", "ctrl+r history"}
	case m.hasLastTurn:
		copyHint := "drag to copy"
		if !m.mouseCapture {
			copyHint = "drag selects"
		}
		hints = []string{copyHint, "ctrl+o tools", "ctrl+f find", "ctrl+y copy"}
	}
	return hints
}

// Keep the input between two rules, with activity above it and shortcuts in
// the footer. On short terminals collapse the second rule to save a row.
func (m *appModel) renderComposer() string {
	if m.width <= 0 {
		return ""
	}
	rule := styleSeparator
	if m.shellPending > 0 || strings.HasPrefix(strings.TrimSpace(m.input.Value()), "!") {
		rule = styleStatusWarning
	}
	divider := rule.Render(strings.Repeat("─", m.width))
	body := truncateToWidth(indentLines(m.input.View(), " "), m.width)
	if m.framedComposer() {
		return joinLayout(divider, body, divider)
	}
	text := ""
	for _, hint := range m.composerHints() {
		next := hint
		if text != "" {
			next = text + "  ·  " + hint
		}
		if ansi.StringWidth(next)+6 > m.width {
			break
		}
		text = next
	}
	if text != "" {
		divider = rule.Render("──") + styleKeyHint.Render(" "+text+" ") + rule.Render(strings.Repeat("─", m.width-ansi.StringWidth(text)-4))
	}
	return joinLayout(divider, body)
}

// A stable vertical list leaves room for descriptions and does not move the
// selection horizontally as the user types. On tiny screens show one row.
func (m *appModel) renderCommandCompletions(choices []string) string {
	if len(choices) == 0 || m.width <= 0 {
		return ""
	}
	selected := max(0, min(m.completionIdx, len(choices)-1))
	reserved := workspaceHeight + statusHeight + 2 + m.input.Height()
	if m.framedComposer() {
		reserved++
	}
	if m.workInProgress() && m.framedComposer() {
		reserved++
	}
	n := min(len(choices), max(1, m.height-reserved))
	first := max(0, min(selected-n/2, len(choices)-n))
	hints := commandHints()
	rows := make([]string, n)
	for i, choice := range choices[first : first+n] {
		name := chromeText(choice)
		row := "    " + name
		if i+first == selected {
			row = styleAgentName.Render("  › " + name)
		}
		if hint := hints[name]; hint != "" && m.width >= 36 {
			row += styleDim.Render(strings.Repeat(" ", max(2, 20-ansi.StringWidth(row))) + hint)
		}
		rows[i] = ansi.Truncate(row, m.width, "…")
	}
	return strings.Join(rows, "\n")
}
