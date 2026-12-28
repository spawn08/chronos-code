package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestPreviewKeepsTranscriptAndComposerInTheirCells(t *testing.T) {
	for _, tc := range []struct{ path, content, visible string }{
		{"guide.MD", "# Preview body\n\n```txt\n\t" + strings.Repeat("界", 65) + "END\n```", "Preview body"},
		{"page.html", "<h1>Preview body</h1><pre>\t" + strings.Repeat("界", 65) + "END</pre>", "Preview body"},
		{"notes.txt", "Preview body\n\t" + strings.Repeat("界", 65) + "END", "Preview body"},
		{"LICENSE", "Preview body\n\t" + strings.Repeat("界", 65) + "END", "Preview body"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			m := newTestAppModel(t)
			m.Update(tea.WindowSizeMsg{Width: 112, Height: 28})
			m.appendUserTurn("USER MESSAGE")
			m.sending = true
			m.appendTurnText("AGENT MESSAGE")
			m.finalizeTurn(nil)
			m.input.SetValue("composer draft")
			m.resizeViewport()
			if err := os.WriteFile(filepath.Join(m.workspaceRoot(), tc.path), []byte(tc.content), 0600); err != nil {
				t.Fatal(err)
			}
			m.Update(m.requestDocument(tc.path)())
			if m.document == nil {
				t.Fatalf("preview did not open: %s", m.statusMsg)
			}
			for _, width := range []int{112, documentSplitWidth, documentSplitWidth - 1, 60, 112} {
				m.Update(tea.WindowSizeMsg{Width: width, Height: 28})
				screen := ansi.Strip(m.View().Content)
				rows := strings.Split(screen, "\n")
				if len(rows) != m.height {
					t.Fatalf("width %d: got %d screen rows; want %d", width, len(rows), m.height)
				}
				for i, row := range rows {
					if ansi.StringWidth(row) > width || strings.ContainsRune(row, '\t') {
						t.Fatalf("width %d: row %d overflows: %q", width, i, row)
					}
				}
				h := m.viewport.Height()
				if !strings.Contains(strings.Join(rows[h:], "\n"), "composer draft") {
					t.Fatalf("composer moved into the preview: %q", screen)
				}
				var chat, preview strings.Builder
				for _, row := range rows[:h] {
					if width >= documentSplitWidth {
						x := m.viewport.Width()
						if ansi.Cut(row, x, x+2) != "│ " {
							t.Fatalf("divider moved from column %d: %q", x, row)
						}
						chat.WriteString(ansi.Cut(row, 0, x))
					}
					preview.WriteString(ansi.Cut(row, m.documentStartCol(), width))
				}
				if !strings.Contains(preview.String(), tc.visible) || !strings.Contains(preview.String(), "END") || strings.Contains(preview.String(), "AGENT MESSAGE") || strings.Contains(preview.String(), "USER MESSAGE") {
					t.Fatalf("preview clipped or mixed with chat: %q", preview.String())
				}
				if width >= documentSplitWidth && (!strings.Contains(chat.String(), "USER MESSAGE") || !strings.Contains(chat.String(), "AGENT MESSAGE") || strings.Contains(chat.String(), tc.visible)) {
					t.Fatalf("transcript clipped or mixed with preview: %q", chat.String())
				}
			}
			m.openInspection("Inspector", "inspection body")
			m.Update(tea.WindowSizeMsg{Width: 100, Height: 28})
			if m.viewport.Width() != 100 || strings.Contains(ansi.Strip(m.View().Content), tc.visible) {
				t.Fatal("inspection did not suspend the split")
			}
			m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEsc}))
			if !m.documentVisible() || m.viewport.Width() >= 100 {
				t.Fatal("closing inspection did not restore the split")
			}
		})
	}
}

func TestWorkspaceDocumentHTMLIsPassiveAndFollowsVisibleLink(t *testing.T) {
	m := newTestAppModel(t)
	m.Update(tea.WindowSizeMsg{Width: 90, Height: 24})
	root := m.workspaceRoot()
	if err := os.Mkdir(filepath.Join(root, "docs"), 0700); err != nil {
		t.Fatal(err)
	}
	const target = "a-long-filename-that-wraps-across-preview-rows.txt"
	const source = `<html><head><title>head text</title><style>hidden css</style></head><body>` +
		`<h1>Guide &amp; help</h1><p>Start <em>here</em>.</p><script>hidden script</script>` +
		`<p hidden>hidden paragraph</p><img src="https://example.org/remote" alt="Example image">` +
		`<div><a href="javascript:bad()">Unsafe link</a></div><div><a href="` + target + `">Read more</a></div></body></html>`
	for name, text := range map[string]string{"page.html": source, target: "destination text"} {
		if err := os.WriteFile(filepath.Join(root, "docs", name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	m.Update(m.requestDocument("docs/page.html")())
	if m.document == nil {
		t.Fatalf("HTML preview did not open: %s", m.statusMsg)
	}
	preview := ansi.Strip(m.document.viewport.GetContent())
	for _, want := range []string{"Guide & help", "Start here.", "Example image", "Unsafe link", "Read more"} {
		if !strings.Contains(preview, want) {
			t.Errorf("missing %q in %q", want, preview)
		}
	}
	for _, unwanted := range []string{"<h1>", "head text", "hidden", "javascript:", "example.org"} {
		if strings.Contains(preview, unwanted) {
			t.Errorf("unexpected %q in %q", unwanted, preview)
		}
	}
	for i, row := range strings.Split(preview, "\n") {
		if j := strings.Index(row, ".txt›"); j >= 0 {
			mouse := tea.Mouse{X: m.documentStartCol() + ansi.StringWidth(row[:j]), Y: i + 1, Button: tea.MouseLeft}
			m.Update(tea.MouseClickMsg(mouse))
			_, cmd := m.Update(tea.MouseReleaseMsg(mouse))
			if cmd == nil {
				t.Fatalf("wrapped HTML link not clickable: %q", preview)
			}
			m.Update(cmd())
			if m.document.path != filepath.Join("docs", target) || !strings.Contains(m.document.viewport.GetContent(), "destination text") {
				t.Fatalf("wrong destination: %q (%s)", m.document.path, m.statusMsg)
			}
			return
		}
	}
	t.Fatalf("missing wrapped destination: %q", preview)
}

func TestWorkspaceDiffResizeKeepsSelectedPatchAndScroll(t *testing.T) {
	m := newTestAppModel(t)
	m.Update(tea.WindowSizeMsg{Width: 124, Height: 24})
	m.appendUserTurn("VISIBLE CHAT MARKER")
	m.input.SetValue("composer draft")
	m.resizeViewport()
	long := strings.Repeat("界", 39)
	files := parseReviewDiff("diff --git a/first b/first\n@@ -1 +1 @@\n-old\n+new\n" +
		"diff --git a/second b/second\n@@ -1,50 +1,51 @@\n" + strings.Repeat(" "+long+"\n", 50) + "+new")
	m.openReview("")
	m.Update(reviewLoadedMsg{id: m.reviewRequest, snap: reviewSnapshot{files: files}})
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyDown, Mod: tea.ModAlt}))
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyDown, Mod: tea.ModAlt}))
	p := m.review
	if p.selected != 1 {
		t.Fatal("did not open the second changed file")
	}
	p.scroll(38, m.reviewHeight())
	anchor := p.anchors[p.offset]
	check := func(width int, docked bool) {
		t.Helper()
		screen := ansi.Strip(m.View().Content)
		rows := strings.Split(screen, "\n")
		for _, row := range rows {
			if ansi.StringWidth(row) > width {
				t.Fatalf("width %d: row overflows: %q", width, row)
			}
		}
		if len(rows) != m.height || !strings.Contains(strings.Join(rows[m.viewport.Height():], "\n"), "composer draft") {
			t.Fatalf("width %d: panel changed the screen height or covered the composer", width)
		}
		if m.review != p || p.selected != 1 || p.anchors[p.offset] != anchor {
			t.Fatalf("width %d: resize lost the selected file or patch position", width)
		}
		if (m.reviewColumn() > 0) != docked || strings.Contains(screen, "VISIBLE CHAT MARKER") != docked {
			t.Fatalf("width %d: wrong transcript visibility (docked=%v)", width, docked)
		}
		if v, _ := m.selectionViewport(); (v != nil) != docked {
			t.Fatalf("width %d: transcript hit testing disagrees with visibility", width)
		}
	}
	clickButton := func(label string) {
		t.Helper()
		header, _, _ := strings.Cut(ansi.Strip(m.View().Content), "\n")
		x := strings.LastIndex(header, label)
		if x < 0 {
			t.Fatalf("missing %q in %q", label, header)
		}
		mouse := tea.Mouse{Button: tea.MouseLeft, X: ansi.StringWidth(header[:x]) + 1}
		m.Update(tea.MouseClickMsg(mouse))
		m.Update(tea.MouseReleaseMsg(mouse))
	}
	check(124, true)
	clickButton("Full F8")
	check(124, false)
	m.Update(tea.WindowSizeMsg{Width: 96, Height: 24})
	check(96, false)
	clickButton("Split F8")
	check(96, true)
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 24})
	check(60, false)
	m.Update(tea.WindowSizeMsg{Width: 50, Height: 24})
	check(50, false)
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 24})
	check(60, false)
	m.mouseCapture = false
	m.Update(tea.KeyPressMsg(tea.Key{Code: 'z', Mod: tea.ModAlt}))
	check(60, false)
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEsc}))
	if m.review != nil || m.viewport.Width() != 60 || m.input.Value() != "composer draft" {
		t.Fatal("Esc did not restore the transcript and preserve the draft")
	}
}

func TestDockedPanelsKeepDividerAtTerminalColumnWhileScrolling(t *testing.T) {
	const cluster = "🏳️‍🌈"
	if ansi.WcWidth.StringWidth(cluster) == ansi.GraphemeWidth.StringWidth(cluster) {
		t.Fatal("fixture must have different widths in the two terminal modes")
	}
	for _, review := range []bool{false, true} {
		m := newTestAppModel(t)
		m.Update(tea.WindowSizeMsg{Width: 124, Height: 24})
		text := strings.Repeat(cluster+" PANEL ROW\n", 60)
		var column int
		var view func(string) string
		var offset func() int
		if review {
			files := parseReviewDiff("diff --git a/a b/a\n@@ -1,60 +1,60 @@\n" + strings.Repeat(" "+cluster+" PANEL ROW\n", 60))
			m.openReview("")
			m.Update(reviewLoadedMsg{id: m.reviewRequest, snap: reviewSnapshot{files: files}})
			column, view = m.reviewColumn(), m.reviewView
			offset = func() int { return m.review.offset }
		} else {
			writeFile(t, filepath.Join(m.workspaceRoot(), "preview.txt"), text)
			m.Update(m.requestDocument("preview.txt")())
			column, view = m.documentStartCol()-2, m.documentView
			offset = m.document.viewport.YOffset
		}
		body := strings.Repeat("CHAT "+strings.Repeat(cluster, 15)+"\n", m.viewport.Height())
		for _, method := range []ansi.Method{ansi.WcWidth, ansi.GraphemeWidth} {
			if method == ansi.GraphemeWidth {
				m.Update(tea.ModeReportMsg{Mode: ansi.ModeUnicodeCore, Value: ansi.ModeReset})
			}
			before := offset()
			m.Update(tea.MouseWheelMsg(tea.Mouse{X: column + 3, Y: 5, Button: tea.MouseWheelDown}))
			if offset() <= before {
				t.Fatalf("review=%v: wheel did not scroll the pane", review)
			}
			for _, row := range strings.Split(ansi.Strip(view(body)), "\n") {
				left, divider, ok := strings.Cut(row, "│")
				if review && !ok {
					left, divider, ok = strings.Cut(row, "↔")
				}
				if !ok || method.StringWidth(left) != column || method.StringWidth(row) > m.width || strings.Contains(divider, "CHAT") {
					t.Fatalf("review=%v method=%v: divider not at column %d: %q", review, method, column, row)
				}
			}
		}
	}
}

func TestPreviewHeaderButtons(t *testing.T) {
	for _, width := range []int{124, 90, 60} {
		m := newTestAppModel(t)
		m.Update(tea.WindowSizeMsg{Width: width, Height: 24})
		m.input.SetValue("unsent draft")
		m.resizeViewport()

		button := func(label string) tea.Mouse {
			t.Helper()
			row, _, _ := strings.Cut(ansi.Strip(m.View().Content), "\n")
			x := strings.LastIndex(row, label)
			if x < 0 || ansi.StringWidth(row) > width {
				t.Fatalf("width %d: missing button %q or overflowing header: %q", width, label, row)
			}
			return tea.Mouse{X: ansi.StringWidth(row[:x]) + 1, Button: tea.MouseLeft}
		}
		click := func(mouse tea.Mouse) {
			m.Update(tea.MouseClickMsg(mouse))
			m.Update(tea.MouseReleaseMsg(mouse))
		}

		m.Update(documentLoadedMsg{path: "世界-long-name.md", text: "# Sample"})
		closeButton := button("[×]")
		m.Update(tea.MouseClickMsg(closeButton))
		m.Update(tea.MouseMotionMsg(closeButton))
		m.Update(tea.MouseReleaseMsg(closeButton))
		if m.document == nil {
			t.Fatalf("width %d: dragging closed the preview", width)
		}
		click(closeButton)
		if m.document != nil || m.viewport.Width() != width || m.input.Value() != "unsent draft" {
			t.Fatalf("width %d: close did not restore the chat and draft", width)
		}

	}
}
