package tui

import (
	"context"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestWorkspaceHeaderAndQuietStart(t *testing.T) {
	m := newTestAppModel(t)
	m.workDir = "/Users/dev/工作/billing"
	m.operational.Branch = "feat/demo"
	m.announcedSession = ""
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	if !strings.Contains(m.renderHeaderBar(), "feat/demo") {
		t.Fatal(m.renderHeaderBar())
	}
	m.operational.Branch = "main"
	if !strings.Contains(m.renderHeaderBar(), "main") {
		t.Fatal("branch label stale")
	}
	m.authSignedIn = true
	if !strings.Contains(m.startView(), "/plan on") || strings.Contains(m.copyTranscriptText(), "What would you like") {
		t.Fatalf("launch view or copied transcript incorrect: %q", m.startView())
	}
	for _, w := range []int{18, 35, 40, 50, 72, 100} {
		label := ansi.Strip(headerLine(w, "chronos-code", m.workDir, "main\n\x1b[31m", m.announcedSession))
		if strings.ContainsAny(label, "\n\r") || lipgloss.Width(label) > w {
			t.Errorf("header overflow at %d: %s", w, label)
		}
	}
	m.appendUserTurn("real task")
	if m.startView() != "" {
		t.Fatal("hid real work")
	}
}
func TestCommandPaletteSearchStageAndInterrupt(t *testing.T) {
	m := newTestAppModel(t)
	m.Update(tea.WindowSizeMsg{Width: 90, Height: 24})
	m.input.SetValue("unfinished task")
	m.handleKey(tea.KeyPressMsg{Code: 'p', Mod: tea.ModCtrl})
	if m.picker == nil {
		t.Fatal("palette shortcut not handled")
	}
	m.handleKey(tea.KeyPressMsg{Code: 'c', Text: "cache"})
	if len(m.picker.items) == 0 || m.picker.items[0].value != "/usage" {
		t.Fatal("descriptive match missing")
	}
	m.handleKey(tea.KeyPressMsg{Code: tea.KeyTab})
	if m.input.Value() != "unfinished task" {
		t.Fatal("lost draft")
	}
	m.input.Reset()
	m.handleKey(tea.KeyPressMsg{Code: tea.KeyTab})
	if m.picker != nil || m.input.Value() != "/usage " {
		t.Fatal("tab must stage, not dispatch")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	m.sending = true
	m.turnCancel = cancel
	m.viewportFrozen = true
	m.handleKey(tea.KeyPressMsg{Code: tea.KeyEsc})
	if m.viewportFrozen || ctx.Err() != nil {
		t.Fatal("first escape should return to live output")
	}
	m.handleKey(tea.KeyPressMsg{Code: tea.KeyEsc})
	if ctx.Err() == nil || m.quitting || m.input.Value() != "/usage " {
		t.Fatal("interrupt lost draft or quit")
	}
}

func TestFindSnapshotNavigatesAndPreservesDraft(t *testing.T) {
	m := newTestAppModel(t)
	m.Update(tea.WindowSizeMsg{Width: 65, Height: 12})
	m.input.SetValue("unfinished draft")
	m.appendSystem("first [a]." + strings.Repeat("\nmore lines", 20) + "\nlast [A].")
	m.refreshViewport()
	m.handleKey(tea.KeyPressMsg{Code: 'f', Mod: tea.ModCtrl})
	m.Update(tea.PasteMsg{Content: "[a]."})
	v := m.inspection
	if v == nil || v.matches != 2 || !strings.Contains(v.View(), "first") {
		t.Fatalf("initial match: %s", m.View().Content)
	}
	m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(v.View(), "last") {
		t.Fatal(v.View())
	}
	m.handleKey(tea.KeyPressMsg{Code: tea.KeyUp})
	if !strings.Contains(v.View(), "first") {
		t.Fatal(v.View())
	}
	m.Update(tea.WindowSizeMsg{Width: 42, Height: 11})
	if v.matches != 2 || lipgloss.Height(m.View().Content) > 11 {
		t.Fatal(v.View())
	}
	m.handleKey(tea.KeyPressMsg{Code: tea.KeyEsc})
	if m.inspection != nil || m.input.Value() != "unfinished draft" {
		t.Fatal("lost draft on close")
	}
}

func TestWorkspaceComposerAndMenuLayout(t *testing.T) {
	m := newTestAppModel(t)
	m.announcedSession = ""
	m.workDir = `C:\Users\dev\projects\工作\editor`
	m.operational.Branch = "feature/native-command-runner"
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
	screen := ansi.Strip(m.View().Content)
	rows := strings.Split(screen, "\n")
	if !strings.Contains(rows[len(rows)-2], "Branch:") || !strings.Contains(rows[len(rows)-2], "editor") || !strings.Contains(rows[len(rows)-1], "ctrl+/ commands") {
		t.Fatalf("expected checkout in header and command hint in footer:\n%s", screen)
	}
	m.input.SetValue("/mo")
	m.resizeViewport()
	if menu := ansi.Strip(m.bottomView); !strings.Contains(menu, "› /model") || !strings.Contains(menu, "switch the active model") {
		t.Fatal(menu)
	}
	m.input.SetValue("/")
	for h := 8; h <= 22; h++ {
		m.Update(tea.WindowSizeMsg{Width: 41, Height: h})
		m.handleKey(tea.KeyPressMsg{Code: tea.KeyUp})
		if view := m.View().Content; lipgloss.Width(view) > 41 || lipgloss.Height(view) > h || !strings.Contains(view, "›") {
			t.Fatalf("menu at height %d:\n%s", h, ansi.Strip(view))
		}
	}
}

func TestLaunchWordmarkResizesAsAUnit(t *testing.T) {
	m := newTestAppModel(t)
	m.announcedSession = ""
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	for _, size := range [][2]int{{80, 19}, {120, 25}, {64, 18}, {80, 9}, {32, 8}, {80, 19}} {
		w, h := size[0], size[1]
		m.viewport.SetWidth(w)
		m.viewport.SetHeight(h)
		screen := ansi.Strip(m.startView())
		if lipgloss.Width(screen) > w || lipgloss.Height(screen) != h || !strings.Contains(screen, "/plan on") {
			t.Fatalf("launch at %dx%d:\n%s", w, h, screen)
		}
		if w >= 80 && h >= 10 {
			for _, pair := range wordmark {
				expected := pair[0] + "   " + pair[1]
				if ansi.StringWidth(expected) != 67 || !strings.Contains(screen, strings.Repeat(" ", (w-67)/2)+expected) {
					t.Fatalf("uneven or clipped wordmark:\n%s", screen)
				}
			}
		} else if !strings.Contains(screen, ">_  Chronos Code") || strings.Contains(screen, "█") {
			t.Fatalf("missing compact mark:\n%s", screen)
		}
	}
	if strings.Contains(m.copyTranscriptText(), "█") {
		t.Fatal("wordmark leaked into copied conversation")
	}
}

func TestNoteApprovalReviewsWholeReplacementOnce(t *testing.T) {
	cache := newApprovalCache()
	cache.remember("s", "file_write", approvalDecision{allow: true, all: true})
	if cache.allowed("s", "memory_write") {
		t.Fatal("session grants must not silently change future sessions")
	}
	m := newTestAppModel(t)
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 14})
	resp := make(chan approvalDecision, 1)
	m.approval = &pendingApproval{toolName: "memory_write", args: map[string]any{"scope": "project", "revision": 2, "markdown": strings.Repeat("test\n", 9) + "last line"}, resp: resp}
	m.resizeViewport()
	if !strings.Contains(m.bottomView, "Replace project memory") || strings.Contains(m.bottomView, "last line") {
		t.Fatal(m.bottomView)
	}
	m.handleApprovalKey(tea.KeyPressMsg{Code: 'a', Text: "a"})
	m.handleApprovalKey(tea.KeyPressMsg{Code: tea.KeyDown})
	if !strings.Contains(m.bottomView, "last line") {
		t.Fatal(m.bottomView)
	}
	m.handleApprovalKey(tea.KeyPressMsg{Code: 'y', Text: "y"})
	if d := <-resp; !d.allow || d.always || d.all {
		t.Fatal(d)
	}
}
