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

// Keep checkout and session identity in the footer without synchronous Git calls.
func headerLine(width int, agent, dir, branch, sid string) string {
	return headerLineWith(width, agent, dir, branch, sid, false)
}

const (
	reviewShortcut      = "Review changes F5"
	reviewShortcutShort = "Review F5"
)

// headerLineWith adds the review shortcut beside the branch when the workspace
// has changes. It takes room from the branch and path before it is dropped.
func headerLineWith(width int, agent, dir, branch, sid string, review bool) string {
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
	label := ""
	if review && room >= 24 {
		label = "  ·  " + reviewShortcut
		if room < 64 {
			label = "  ·  " + reviewShortcutShort
		}
	}
	if dir != "" && room >= 24 {
		branch = ansi.Truncate(branch, max(6, room-ansi.StringWidth(prefix+label)-20), "…")
	} else if label != "" {
		branch = ansi.Truncate(branch, max(6, room-ansi.StringWidth(prefix+label)-2), "…")
	}
	left := styleDim.Render("  "+prefix) + styleAgentName.Render(branch)
	if label != "" {
		left += styleDim.Render("  ·  ") + styleReviewButton.Render(strings.TrimPrefix(label, "  ·  "))
	}
	if spare := room - ansi.StringWidth(left) - 6; spare >= 4 && dir != "" {
		left += styleDim.Render("  ·  " + fitWorkspace(dir, spare))
	}
	return chromeRow(ansi.Truncate(left, room, "…"), right, width)
}

// Six pixel rows in three terminal lines. Leave the first word in the
// terminal's own foreground so the lettering works on either background.
var wordmark = [][2]string{
	{"▄▀▀▀▀ █   █ █▀▀▀▄ ▄▀▀▀▄ █▄  █ ▄▀▀▀▄ ▄▀▀▀▀", "▄▀▀▀▀ ▄▀▀▀▄ █▀▀▀▄ █▀▀▀▀"},
	{"█     █▀▀▀█ █▄▄▄▀ █   █ █ ▀▄█ █   █ ▀▀▀▀▄", "█     █   █ █   █ █▀▀▀ "},
	{"▀▄▄▄▄ █   █ █  ▀▄ ▀▄▄▄▀ █   █ ▀▄▄▄▀ ▄▄▄▄▀", "▀▄▄▄▄ ▀▄▄▄▀ █▄▄▄▀ █▄▄▄▄"},
}

// Switch the whole mark at once: never wrap or ellipsize individual letters.
func launchTitle(width, height int) []string {
	const gap = "   "
	span := ansi.StringWidth(wordmark[0][0] + gap + wordmark[0][1])
	if width < span+4 || height < 10 {
		title := styleLogoAccent.Render(">_") + "  " + styleBold.Render("Chronos Code")
		return []string{strings.Repeat(" ", max(0, (width-ansi.StringWidth(title))/2)) + title}
	}
	indent := strings.Repeat(" ", (width-span)/2)
	rows := make([]string, len(wordmark))
	for i, pair := range wordmark {
		rows[i] = indent + pair[0] + gap + styleLogoAccent.Render(pair[1])
	}
	return rows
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
	lines := launchTitle(w, h)
	action, hint := "@file", "Add a file to your message"
	if !m.authSignedIn {
		action, hint = "/login", "Connect a model"
	}
	plan, planHint := "/plan on", "Review a plan before editing"
	if m.orch.PlanMode() {
		plan, planHint = "/plan off", "Leave plan mode"
	}
	lines = append(lines, "")
	if len(lines) > 2 {
		lines = append(lines, "")
	}
	shortcuts := [][2]string{{action, hint}, {plan, planHint}, {"/session list", "Resume a conversation"}, {"!command", "Run in this workspace"}, {"ctrl+p", "Find a command"}}
	const keyWidth = 13
	const gap = "   "
	maxHint := 0
	for _, row := range shortcuts {
		maxHint = max(maxHint, ansi.StringWidth(row[1]))
	}
	indent := strings.Repeat(" ", max(2, (w-keyWidth-len(gap)-maxHint)/2))
	for _, row := range shortcuts {
		key := strings.Repeat(" ", keyWidth-ansi.StringWidth(row[0])) + styleAgentName.Render(row[0])
		lines = append(lines, ansi.Truncate(indent+key+gap+styleDim.Render(row[1]), w-1, "…"))
	}
	rows := make([]string, h)
	copy(rows[max(0, (h-len(lines))/3):], lines)
	return strings.Join(rows, "\n")
}
