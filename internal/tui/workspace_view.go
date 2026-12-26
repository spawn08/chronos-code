package tui

import (
	"path/filepath"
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

// headerLine allocates room for the session first, then the project, then
// the branch. Long absolute paths belong in /workspace, not every frame.
func headerLine(width int, agent, dir, branch, sid string) string {
	if width <= 0 {
		return ""
	}
	title := " ◆ chronos-code"
	if agent != "chronos-code" {
		title = " ◆ " + workspaceLabel(agent)
	}
	session := ""
	if sid != "" && width >= 40 {
		session = "session " + workspaceLabel(sid)
		space := width - ansi.StringWidth(title) - 7
		reserve := min(max(0, space-11), ansi.StringWidth(filepath.Base(dir)), 20)
		session = ansi.Truncate(session, max(0, space-reserve), "…")
	}
	project := workspaceLabel(filepath.Base(dir))
	branch = workspaceLabel(branch)
	if dir != "" && project != "." && project != "/" {
		available := width - ansi.StringWidth(title) - ansi.StringWidth(session) - 7
		if available >= 6 {
			title += "  /  " + ansi.Truncate(project, available, "…")
			spare := width - ansi.StringWidth(title) - ansi.StringWidth(session) - 7
			if spare >= 8 && branch != "" {
				title += "  ⎇  " + ansi.Truncate(branch, spare, "…")
			}
		}
	}
	title = ansi.Truncate(title, width, "…")
	pad := max(0, width-ansi.StringWidth(title)-ansi.StringWidth(session)-1)
	return styleHeaderBar.Width(width).Render(title + strings.Repeat(" ", pad) + session)
}

// The launch view is visual only. It never enters session history, copy,
// model input or a transcript containing actual work.
func (m *appModel) startView() string {
	if m.sending || m.workInProgress() || m.viewportFrozen || m.picker != nil || m.approval != nil || m.wizard != nil || m.searching || len(m.blocks) != 1 || len(m.blockSources) != 1 || m.blockSources[0] == nil || m.announcedSession == "" || m.blockSources[0].system != sessionResumeHint(m.announcedSession) {
		return ""
	}
	w, h := m.viewport.Width(), m.viewport.Height()
	if w < 35 || h < 6 {
		return ""
	}
	actions := [][2]string{{"@", "Attach a file or mention an agent"}, {"/plan on", "Review a plan before editing"}, {"/session list", "Continue an earlier conversation"}, {"ctrl+p", "Find commands by name or purpose"}}
	title := "What would you like to build?"
	if !m.authSignedIn {
		title = "Connect a model to get started"
		actions[0] = [2]string{"/login", "Sign in or configure a provider"}
	} else if m.orch.PlanMode() {
		title = "Plan before editing"
		actions[1] = [2]string{"/plan off", "Leave plan mode"}
	}
	if w < 52 {
		actions[0][1] = "Mention a file"
		if !m.authSignedIn {
			actions[0][1] = "Connect a model"
		}
		actions[1][1] = "Review first"
		if m.orch.PlanMode() {
			actions[1] = [2]string{"/plan off", "Exit plan mode"}
		}
	}
	if w < 52 || h < 9 {
		actions = actions[:2]
	}
	indent := strings.Repeat(" ", min(4, max(1, (w-47)/2)))
	lines := []string{styleHeader.Render(title), ""}
	for _, a := range actions {
		lines = append(lines, styleAgentName.Render(a[0])+strings.Repeat(" ", 15-len(a[0]))+styleDim.Render(a[1]))
	}
	if h >= 12 && w >= 64 {
		lines = append(lines, "", styleDim.Render("Resume   chronos-code --resume "+m.announcedSession))
	}
	var b strings.Builder
	top := (h - len(lines)) / 3
	for row := 0; row < h; row++ {
		if row > 0 {
			b.WriteByte('\n')
		}
		i := row - top
		if i >= 0 && i < len(lines) && lines[i] != "" {
			b.WriteString(indent)
			b.WriteString(ansi.Truncate(lines[i], w-len(indent), "…"))
		}
	}
	return b.String()
}
