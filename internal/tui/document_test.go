package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestWorkspaceDocumentClickOpensRenderedPane(t *testing.T) {
	m := newTestAppModel(t)
	m.Update(tea.WindowSizeMsg{Width: 124, Height: 24})
	root := m.workspaceRoot()
	target := "docs/guide_one_two.md"
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, target), []byte("# Setup guide\r\n\r\n**First step**\r\n"+strings.Repeat("more documentation\r\n", 40)), 0600); err != nil {
		t.Fatal(err)
	}
	m.sending = true
	m.appendTurnText("See [Setup notes](" + target + ") for details.")
	m.finalizeTurn(nil)
	v, top := m.selectionViewport()
	if v == nil {
		t.Fatal("missing selectable transcript")
	}
	row, col := -1, -1
	for i, line := range strings.Split(ansi.Strip(m.transcriptView()), "\n") {
		if j := strings.Index(line, "‹"+target+"›"); j >= 0 {
			row, col = top+i, ansi.StringWidth(line[:j])+1
			break
		}
	}
	if row < 0 {
		t.Fatalf("missing link: %q", ansi.Strip(m.transcriptView()))
	}
	mouse := tea.Mouse{X: col, Y: row, Button: tea.MouseLeft}
	m.Update(tea.MouseClickMsg(mouse))
	_, cmd := m.Update(tea.MouseReleaseMsg(mouse))
	if cmd == nil {
		t.Fatal("click did not open a document")
	}
	m.Update(cmd())
	screen := ansi.Strip(m.View().Content)
	if m.document == nil || m.viewport.Width() >= m.width || !strings.Contains(screen, "│Setup guide") || !strings.Contains(screen, "│First step") || strings.Contains(screen, "# Setup guide") || !strings.Contains(screen, "Setup notes") {
		t.Fatalf("expected transcript beside rendered markdown: %q", screen)
	}
	for _, line := range strings.Split(screen, "\n") {
		if ansi.StringWidth(line) > m.width {
			t.Fatalf("overwide row: %q", line)
		}
	}
	offset := m.viewport.YOffset()
	m.Update(tea.MouseWheelMsg(tea.Mouse{X: m.width - 2, Y: top + 1, Button: tea.MouseWheelDown}))
	if m.document.viewport.YOffset() == 0 || m.viewport.YOffset() != offset {
		t.Fatal("wheel did not scroll only the document")
	}
	m.Update(tea.WindowSizeMsg{Width: 70, Height: 22})
	if m.viewport.Width() != 70 || !m.documentVisible() {
		t.Fatal("missing narrow preview")
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEsc}))
	if m.document != nil || m.viewport.Width() != m.width {
		t.Fatal("escape did not restore transcript")
	}
}

func TestWorkspaceDocumentSessionResetCancelsPendingPreview(t *testing.T) {
	m := newTestAppModel(t)
	m.Update(tea.WindowSizeMsg{Width: 124, Height: 24})
	m.Update(documentLoadedMsg{path: "first.md", text: "first document"})
	if m.document == nil || m.viewport.Width() >= m.width {
		t.Fatal("expected a split preview")
	}
	_ = m.requestDocument("next.md")
	pending := m.documentRequest
	m.resetDisplayedSession()
	m.Update(documentLoadedMsg{id: pending, path: "next.md", text: "late document"})
	if m.document != nil || m.viewport.Width() != m.width {
		t.Fatal("preview from the previous session survived the reset")
	}
}

func TestWorkspaceDocumentConfinesReads(t *testing.T) {
	project, outside := t.TempDir(), t.TempDir()
	external := filepath.Join(outside, "external.md")
	if err := os.WriteFile(external, []byte("must not read"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "big.md"), make([]byte, maxDocumentBytes+1), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "safe.md"), []byte("# Title\r\n\x1b]52;c;bad\x07ok\u202e\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{external, "../external.md", "https://example.com/notes.md", "big.md", "nul.md"} {
		if _, _, err := readWorkspaceDocument(project, target); err == nil {
			t.Errorf("accepted %q", target)
		}
	}
	if err := os.Symlink(external, filepath.Join(project, "linked.md")); err == nil {
		if _, _, err := readWorkspaceDocument(project, "linked.md"); err == nil {
			t.Fatal("followed symlink out of workspace")
		}
	} else {
		t.Logf("symlink test unavailable: %v", err)
	}
	if _, text, err := readWorkspaceDocument(project, filepath.Join(project, "safe.md")); err != nil || text != "# Title\nok\n" {
		t.Fatalf("sanitized text: %q, %v", text, err)
	}
}
