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
