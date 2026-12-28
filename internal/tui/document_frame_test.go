package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestPreviewFrameInvalidatesOnChatUpdateAndScroll(t *testing.T) {
	m := newTestAppModel(t)
	m.Update(tea.WindowSizeMsg{Width: 110, Height: 24})
	m.Update(documentLoadedMsg{path: "notes.txt", text: "initial preview line\n" + strings.Repeat("more lines\n", 40)})
	before := ansi.Strip(m.documentView("initial chat"))
	after := ansi.Strip(m.documentView("updated chat"))
	if !strings.Contains(before, "initial chat") || !strings.Contains(after, "updated chat") || !strings.Contains(after, "initial preview line") {
		t.Fatal("composed frame did not track transcript change")
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyDown, Mod: tea.ModAlt}))
	if scrolled := ansi.Strip(m.documentView("updated chat")); strings.Contains(scrolled, "initial preview line") || !strings.Contains(scrolled, "updated chat") {
		t.Fatal("cached preview did not move independently of the transcript")
	}
}
