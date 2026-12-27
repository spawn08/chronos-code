package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestWindowsClipboardEncoding(t *testing.T) {
	const want = "\xff\xfeA\x00\x4c\x75\x3d\xd8\x00\xde\n\x00"
	if got := encodeWindowsClipboard("A界😀\n"); got != want {
		t.Fatalf("clipboard bytes = % x, want % x", got, want)
	}
}

func TestTranscriptDragCopiesWithMouseScrollEnabled(t *testing.T) {
	m := newTestAppModel(t)
	m.followOutput = true
	m.Update(tea.WindowSizeMsg{Width: 72, Height: 16})
	m.appendSystem("alpha 界 beta\nsecond row")
	m.refreshViewportNow()
	v, top := m.selectionViewport()
	if v == nil {
		t.Fatal("expected selectable transcript")
	}
	var copied string
	m.clipboardWrite = func(text string) error { copied = text; return nil }
	// Drag backwards across two rendered lines, including a double-width cell.
	m.Update(tea.MouseClickMsg(tea.Mouse{Button: tea.MouseLeft, X: 5, Y: top + 1}))
	m.Update(tea.MouseMotionMsg(tea.Mouse{Button: tea.MouseLeft, X: 6, Y: top}))
	if view := m.View().Content; !strings.Contains(view, "\x1b[7m") || !strings.Contains(ansi.Strip(view), "alpha 界 beta") {
		t.Fatalf("selection not displayed without changing the text: %q", view)
	}
	_, cmd := m.Update(tea.MouseReleaseMsg(tea.Mouse{Button: tea.MouseLeft, X: 6, Y: top}))
	if cmd == nil {
		t.Fatal("release did not initiate copy")
	}
	m.Update(cmd())
	if copied != "界 beta\nsecond" || m.statusMsg != "copied selection" || m.View().MouseMode != tea.MouseModeCellMotion {
		t.Fatalf("copied %q, status %q, mouse %v", copied, m.statusMsg, m.View().MouseMode)
	}
}

func TestTranscriptDragUsesReleasePositionWithoutMotion(t *testing.T) {
	m := newTestAppModel(t)
	m.Update(tea.WindowSizeMsg{Width: 64, Height: 12})
	m.appendSystem("copy this")
	m.refreshViewportNow()
	v, top := m.selectionViewport()
	if v == nil {
		t.Fatal("expected selectable transcript")
	}
	var copied string
	m.clipboardWrite = func(text string) error { copied = text; return nil }
	m.Update(tea.MouseClickMsg(tea.Mouse{Button: tea.MouseLeft, X: 0, Y: top}))
	_, cmd := m.Update(tea.MouseReleaseMsg(tea.Mouse{Button: tea.MouseLeft, X: 3, Y: top}))
	if cmd == nil {
		t.Fatal("release did not initiate copy")
	}
	m.Update(cmd())
	if copied != "copy" {
		t.Fatalf("copied %q", copied)
	}
}

func TestTranscriptDragKeepsTextStableWhenTurnCompletes(t *testing.T) {
	m := newTestAppModel(t)
	m.followOutput = true
	m.Update(tea.WindowSizeMsg{Width: 72, Height: 18})
	m.appendSystem("earlier output")
	m.sending = true
	m.appendTurnText("stable text\n\nafter selection")
	m.resizeViewport()
	m.refreshViewportNow()
	v, top := m.selectionViewport()
	if v == nil {
		t.Fatal("expected selectable transcript")
	}
	var copied string
	m.clipboardWrite = func(text string) error { copied = text; return nil }
	lines := strings.Split(ansi.Strip(v.GetContent()), "\n")
	row, col := -1, 0
	for i, line := range lines {
		if j := strings.Index(line, "stable text"); j >= 0 {
			row, col = top+i-v.YOffset(), ansi.StringWidth(line[:j])
			break
		}
	}
	if row <= top || row >= top+v.Height()-1 {
		t.Fatalf("expected stable text inside the viewport; row %d", row)
	}
	m.pressTranscript(row, col)
	m.dragTranscript(row, col+len("stable text")-1)
	m.appendTurnText(" and new output")
	m.finalizeTurn(nil)
	if !m.viewportDirty || strings.Contains(v.GetContent(), "new output") {
		t.Fatal("turn completion replaced the selection source")
	}
	cmd := m.releaseTranscript()
	if cmd == nil {
		t.Fatal("turn completion cancelled drag copy")
	}
	m.Update(cmd())
	if copied != "stable text" || !strings.Contains(v.GetContent(), "new output") {
		t.Fatalf("copied %q, viewport %q", copied, ansi.Strip(v.GetContent()))
	}
}

func TestTranscriptSingleAndDoubleClick(t *testing.T) {
	m := newTestAppModel(t)
	m.Update(tea.WindowSizeMsg{Width: 64, Height: 12})
	m.appendSystem("Open src/界.go now")
	m.refreshViewportNow()
	v, top := m.selectionViewport()
	if v == nil {
		t.Fatal("expected selectable transcript")
	}
	var copied string
	m.clipboardWrite = func(text string) error { copied = text; return nil }
	m.pressTranscript(top, 10)
	if cmd := m.releaseTranscript(); cmd != nil {
		t.Fatal("single click copied text")
	}
	m.pressTranscript(top, 10)
	cmd := m.releaseTranscript()
	if cmd == nil {
		t.Fatal("double click did not copy a word")
	}
	cmd()
	if copied != "src/界.go" {
		t.Fatalf("copied %q", copied)
	}
	m.pressTranscript(top+v.Height()-1, 0) // empty viewport padding
	if cmd := m.releaseTranscript(); cmd != nil {
		t.Fatal("blank row copied text")
	}
}

func TestTranscriptDragAtTopScrollsWithoutLosingSelection(t *testing.T) {
	m := newTestAppModel(t)
	m.followOutput = true
	m.Update(tea.WindowSizeMsg{Width: 64, Height: 10})
	m.appendSystem(strings.Repeat("line of text\n", 30) + "last line")
	m.refreshViewportNow()
	v, top := m.selectionViewport()
	if v == nil || v.YOffset() == 0 {
		t.Fatal("expected scrollback below the top")
	}
	before := v.YOffset()
	m.pressTranscript(top+1, 8)
	m.dragTranscript(top, 1)
	if v.YOffset() != before-1 || m.followOutput || !strings.Contains(m.selection.text(), "line of text\nline of t") {
		t.Fatalf("edge drag did not extend into scrollback: offset=%d, selection=%q", v.YOffset(), m.selection.text())
	}
}
