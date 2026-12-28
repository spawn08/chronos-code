package tui

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/spawn08/chronos-code/internal/config"
	"github.com/spawn08/chronos/storage"
)

func TestWorkspaceDocumentClickOpensTerminalLog(t *testing.T) {
	t.Setenv("CHRONOS_CODE_DATA_HOME", t.TempDir())
	m := newTestAppModel(t)
	m.Update(tea.WindowSizeMsg{Width: 96, Height: 24})
	paths, err := config.ResolveProjectPaths(m.workspaceRoot())
	if err != nil {
		t.Fatal(err)
	}
	makeLog := func(session, contents string) string {
		t.Helper()
		owner := fmt.Sprintf("%x", sha256.Sum256([]byte(storage.TenantFromContext(m.ctx)+"\x00"+session)))
		dir := filepath.Join(paths.Dir, "terminals", owner)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "sh-QLRCTJZYJ7BZQQWZHOD67KST2Y.log")
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
		return filepath.ToSlash(path)
	}
	target := makeLog(m.orch.CurrentSessionID(), "\ufeffterminal \x1b[31mlog output\x1b[0m\r\n")
	m.sending = true
	m.appendTurnText("[Full working-tree diff](<" + target + ">) — compared with HEAD.")
	m.finalizeTurn(nil)
	clicked := false
	for i, row := range strings.Split(ansi.Strip(m.transcriptView()), "\n") {
		if j := strings.Index(row, "‹"); j >= 0 {
			mouse := tea.Mouse{X: ansi.StringWidth(row[:j]) + 2, Y: i, Button: tea.MouseLeft}
			m.Update(tea.MouseClickMsg(mouse))
			_, cmd := m.Update(tea.MouseReleaseMsg(mouse))
			if cmd == nil {
				t.Fatal("wrapped terminal link did not resolve")
			}
			m.Update(cmd())
			clicked = true
			break
		}
	}
	if !clicked || m.document == nil || !strings.Contains(ansi.Strip(m.View().Content), "terminal log output") {
		t.Fatalf("log did not render in the preview: %s", m.statusMsg)
	}
	other := makeLog("other-session", "private output")
	result := m.requestDocument(other)().(documentLoadedMsg)
	if result.err == nil || result.text != "" {
		t.Fatal("preview disclosed a different session's log")
	}
	outside := filepath.Join(t.TempDir(), filepath.Base(target))
	if err := os.WriteFile(outside, []byte("outside workspace"), 0600); err != nil {
		t.Fatal(err)
	}
	result = m.requestDocument(outside)().(documentLoadedMsg)
	if result.err == nil || result.text != "" {
		t.Fatal("preview allowed a non-managed log outside the workspace")
	}
}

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
	if m.document == nil || m.viewport.Width() >= m.width || !strings.Contains(screen, "│ Setup guide") || !strings.Contains(screen, "│ First step") || strings.Contains(screen, "# Setup guide") || !strings.Contains(screen, "Setup notes") {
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

func TestTranscriptLinkDestinations(t *testing.T) {
	for _, tt := range []struct{ text, hit, want string }{
		{"界 [site](https://example.org/a_b_c?q=1#intro)", "a_b_c", "https://example.org/a_b_c?q=1#intro"},
		{"See [site](https://example.org)", "site", ""},
		{"界 (https://example.org/page_(one)).", "one", "https://example.org/page_(one)"},
		{"Read https://example.org/a_b_c and docs/file.go:27:2.", "file.go", "docs/file.go:27:2"},
		{"`cmd/main.go#L10-L12`", "main.go", "cmd/main.go#L10-L12"},
		{"[guide](<docs/a b.md>)", "a b", "docs/a b.md"},
		{"See http://example.org/docs.", ".", "http://example.org/docs"},
		{"bad file:///tmp/file.go", "tmp", ""},
		{"bad javascript:example.org", "example", ""},
	} {
		rendered := ansi.Strip(inlineStyle(tt.text))
		i := strings.Index(rendered, tt.hit)
		if i < 0 {
			t.Errorf("missing %q in %q", tt.hit, rendered)
			continue
		}
		if got := linkAtCell(rendered, ansi.StringWidth(rendered[:i])); got != tt.want {
			t.Errorf("%q: got %q, want %q", rendered, got, tt.want)
		}
	}
}

func TestWorkspaceSourceLinePreview(t *testing.T) {
	m := newTestAppModel(t)
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 20})
	if err := os.WriteFile(filepath.Join(m.workspaceRoot(), "main.go"), []byte(strings.Repeat("long line long line long line long line long line\n", 28)+"target\n"+strings.Repeat("after\n", 50)), 0600); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"main.go:29:4", "main.go#L29"} {
		m.Update(m.requestDocument(target)())
		if m.document == nil || !strings.HasPrefix(ansi.Strip(m.document.viewport.View()), "target") || !strings.Contains(ansi.Strip(m.View().Content), "main.go:29") {
			t.Fatalf("missing line for %q, %q", target, m.View().Content)
		}
	}
}

func TestWorkspaceMarkdownLinePreviewKeepsFormatting(t *testing.T) {
	m := newTestAppModel(t)
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 20})
	const target = "README.md"
	text := strings.Repeat("wrap this paragraph across the preview ", 12) + "\n" +
		"| Column |\n| --- |\n| A value |\n\n" +
		"# Install\n**First step**\n" + strings.Repeat("after\n", 30)
	if err := os.WriteFile(filepath.Join(m.workspaceRoot(), target), []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{":6", ":6:3", "#L6"} {
		m.Update(m.requestDocument(target + suffix)())
		for _, width := range []int{120, 68} {
			m.Update(tea.WindowSizeMsg{Width: width, Height: 20})
			if m.document == nil || m.document.kind() != "Markdown" {
				t.Fatalf("%s at width %d did not open formatted Markdown", suffix, width)
			}
			view := ansi.Strip(m.document.viewport.View())
			if !strings.HasPrefix(view, "Install\nFirst step") || !strings.Contains(ansi.Strip(m.View().Content), "README.md:6") {
				t.Fatalf("%s at width %d did not jump to the formatted heading: %q", suffix, width, view)
			}
		}
	}
	m.Update(m.requestDocument(target + ":5")())
	if view := ansi.Strip(m.document.viewport.View()); !strings.HasPrefix(view, "\nInstall\nFirst step") {
		t.Fatalf("blank line after table did not preserve the formatted heading below: %q", view)
	}
	m.Update(m.requestDocument(target + ":4")())
	if view := ansi.Strip(m.document.viewport.View()); !strings.HasPrefix(view, "┌") || !strings.Contains(view, "A value") {
		t.Fatalf("line inside table did not jump to its rendered block: %q", view)
	}
}

func TestTranscriptWebLinkAfterWrap(t *testing.T) {
	m := newTestAppModel(t)
	m.Update(tea.WindowSizeMsg{Width: 38, Height: 20})
	target := "https://example.org/this_is_a_very_long_path?param=hello&key=value"
	m.sending = true
	m.appendTurnText("See " + target + ".")
	m.finalizeTurn(nil)
	_, top := m.selectionViewport()
	for i, line := range strings.Split(ansi.Strip(m.transcriptView()), "\n") {
		if j := strings.Index(line, "value"); j >= 0 {
			x, y := ansi.StringWidth(line[:j]), i+top
			m.pressTranscript(y, x)
			if got := m.clickedDocument(y, x); got != target {
				t.Fatalf("got %q, rows %q", got, ansi.Strip(m.transcriptView()))
			}
			m.dragTranscript(y, x-1)
			if got := m.clickedDocument(y, x); got != "" {
				t.Fatalf("drag opened %q", got)
			}
			return
		}
	}
	t.Fatalf("missing link %q", ansi.Strip(m.transcriptView()))
}

func TestPreviewFollowsRelativeMarkdownLink(t *testing.T) {
	for _, width := range []int{60, 108} {
		m := newTestAppModel(t)
		m.Update(tea.WindowSizeMsg{Width: width, Height: 24})
		root := m.workspaceRoot()
		if err := os.Mkdir(filepath.Join(root, "docs"), 0700); err != nil {
			t.Fatal(err)
		}
		for name, text := range map[string]string{"docs/readme.md": "[implementation](../src.go:2)", "src.go": "package foo\nfunc main() {}"} {
			if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0600); err != nil {
				t.Fatal(err)
			}
		}
		m.Update(m.requestDocument("docs/readme.md")())
		x := m.documentStartCol() + ansi.StringWidth(strings.Split(ansi.Strip(m.document.viewport.rows[0]), "src.go")[0])
		m.Update(tea.MouseClickMsg{X: x, Y: 1, Button: tea.MouseLeft})
		_, cmd := m.Update(tea.MouseReleaseMsg{X: x, Y: 1, Button: tea.MouseLeft})
		if cmd == nil {
			t.Fatalf("no pane link: %q", m.document.viewport.rows)
		}
		m.Update(cmd())
		if m.document.path != "src.go" || m.document.line != 2 {
			t.Fatalf("got %s, %s", m.document.path, m.statusMsg)
		}
	}
}
