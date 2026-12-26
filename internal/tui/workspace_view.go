package tui

import (
	"os"
	"strings"
	"unicode"

	"github.com/charmbracelet/x/ansi"
)

// Workspace labels are untrusted filesystem data, not terminal markup.
func workspaceLabel(value string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf) {
			return -1
		}
		return r
	}, ansi.Strip(value))
}

// Keep the project end of a path on screen, including on Windows. This runs
// only when the workspace row's cache key changes, never on spinner ticks.
func fitWorkspace(dir string, width int) string {
	if width < 1 {
		return ""
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if dir == home || strings.HasPrefix(dir, home+string(os.PathSeparator)) {
			dir = "~" + dir[len(home):]
		}
	}
	dir = workspaceLabel(dir)
	if ansi.StringWidth(dir) <= width {
		return dir
	}
	for i, r := range dir {
		if (r == '/' || r == '\\') && ansi.StringWidth(dir[i:])+1 <= width {
			return "…" + dir[i:]
		}
	}
	return ansi.TruncateLeft(dir, ansi.StringWidth(dir)-width+1, "…")
}

// Below the composer, put the checkout first and keep session identity on
// the opposite edge. No synchronous Git calls on the rendering path.
func headerLine(width int, agent, dir, branch, sid string) string {
	if width <= 0 {
		return ""
	}
	branch = workspaceLabel(branch)
	prefix := "Branch: "
	switch branch {
	case "":
		prefix, branch = "", "No branch found"
	case "detached":
		prefix, branch = "", "detached HEAD"
	}
	if ansi.StringWidth(prefix+branch)+18 > width {
		prefix = ""
	}
	right := ""
	if sid != "" && width >= 40 {
		identity := "session " + workspaceLabel(sid)
		if width < 96 {
			identity = "session " + ansi.Truncate(strings.TrimPrefix(workspaceLabel(sid), "sess_"), 7, "…")
		}
		if width >= 80 {
			identity = workspaceLabel(agent) + "  ·  " + identity
		}
		right = styleDim.Render(ansi.Truncate(identity, width/2, "…") + " ")
	}
	room := width - ansi.StringWidth(right)
	if dir != "" && room >= 24 {
		branch = ansi.Truncate(branch, max(6, room-ansi.StringWidth(prefix)-20), "…")
	}
	left := styleDim.Render("  "+prefix) + styleAgentName.Render(branch)
	if spare := room - ansi.StringWidth(left) - 6; spare >= 4 && dir != "" {
		left += styleDim.Render("  ·  " + fitWorkspace(dir, spare))
	}
	return chromeRow(ansi.Truncate(left, room, "…"), right, width)
}

// The launch view is visual only. It never enters session history, copy,
// model input or a transcript containing actual work.
func (m *appModel) startView() string {
	if m.workInProgress() || m.viewportFrozen || m.picker != nil || m.approval != nil || m.wizard != nil || m.searching || len(m.blocks) != 1 || len(m.blockSources) != 1 || m.blockSources[0] == nil || m.announcedSession == "" || m.blockSources[0].system != sessionResumeHint(m.announcedSession) {
		return ""
	}
	w, h := m.viewport.Width(), m.viewport.Height()
	if w < 24 || h < 4 {
		return ""
	}
	mark := []string{" ╭───────╮ ", "╱    ╷    ╲", "│    └──  │", "╲         ╱", " ╰───────╯ "}
	title := styleBold.Render("Chronos Code")
	action, hint := "@file", "Add a file to your message"
	if !m.authSignedIn {
		action, hint = "/login", "Connect a model"
	}
	plan, planHint := "/plan on", "Review a plan before editing"
	if m.orch.PlanMode() {
		plan, planHint = "/plan off", "Leave plan mode"
	}
	lines := []string{title, ""}
	for _, row := range [][2]string{{action, hint}, {plan, planHint}, {"/session list", "Resume a conversation"}, {"!command", "Run in this workspace"}, {"ctrl+p", "Find a command"}} {
		lines = append(lines, styleAgentName.Render(row[0])+styleDim.Render(strings.Repeat(" ", 15-len(row[0]))+row[1]))
	}
	top := min(2, max(0, h-len(lines)))
	rows := make([]string, h)
	for i, line := range lines[:min(h, len(lines))] {
		prefix := "  "
		if w >= 64 && h >= len(mark) {
			glyph := strings.Repeat(" ", 11)
			if i < len(mark) {
				glyph = mark[i]
			}
			prefix += styleHeader.Render(glyph) + "    "
		}
		rows[top+i] = ansi.Truncate(prefix+line, w, "…")
	}
	return strings.Join(rows, "\n")
}
