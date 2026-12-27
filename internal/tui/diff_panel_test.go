package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestWorkspaceDiffPanelLayoutAndFileNavigation(t *testing.T) {
	m := newTestAppModel(t)
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 24})
	m.appendUserTurn("Keep this transcript visible")
	patch := parseWorkspacePatch(diffSnapshotIntro + `diff --git a/first file b/first file
index 0000000..1111111 100644
--- a/first file
+++ b/first file
@@ -23,2 +41,2 @@ function
 untouched
-old text
+new text
` + strings.Repeat(" context row\n", 30) + `diff --git a/second b/second
--- a/second
+++ b/second
@@ -7,1 +7,1 @@
-old other
+new other
` + strings.Repeat(" more context\n", 30) + "[diff snapshot truncated; use git diff for the remainder]")
	m.Update(diffSnapshotMsg{id: m.diffRequestID, patch: patch})
	screen := ansi.Strip(m.View().Content)
	for _, want := range []string{"Changes · 2 files", "+2 −2", "› Modified  first file", "Modified  second", "Keep this transcript visible", "Alt+→ Open"} {
		if !strings.Contains(screen, want) {
			t.Errorf("missing %q in %q", want, screen)
		}
	}
	if strings.Contains(screen, "old text") {
		t.Fatal("raw patch appeared in the file list")
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyRight, Mod: tea.ModAlt}))
	opened := ansi.Strip(m.View().Content)
	for _, want := range []string{"1/2 Modified · first file", "Change 1 · line 41 · function", "Old   New │ Code", "23    41 │  untouched", "24       │ -old text", "42 │ +new text", "Alt+← Files"} {
		if !strings.Contains(opened, want) {
			t.Errorf("missing %q in %q", want, opened)
		}
	}
	if strings.Contains(opened, "@@") || strings.Contains(opened, "index 000") || strings.Contains(opened, "second") {
		t.Fatal("file patch included raw Git headers or another file")
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyLeft, Mod: tea.ModAlt}))
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyDown, Mod: tea.ModAlt}))
	if !strings.Contains(ansi.Strip(m.View().Content), "› Modified  second") {
		t.Fatal("selection did not move in the file list")
	}
	mouse := tea.Mouse{X: m.documentStartCol() + 2, Y: 2, Button: tea.MouseLeft}
	m.Update(tea.MouseClickMsg(mouse))
	m.Update(tea.MouseReleaseMsg(mouse))
	if screen := ansi.Strip(m.View().Content); !strings.Contains(screen, "2/2 Modified · second") || !strings.Contains(screen, "+new other") {
		t.Fatalf("file click did not open the right patch: %q", screen)
	}
	for _, width := range []int{120, 75} {
		m.Update(tea.WindowSizeMsg{Width: width, Height: 24})
		for _, line := range strings.Split(m.View().Content, "\n") {
			if ansi.StringWidth(line) > width {
				t.Fatalf("diff overflow at width %d: %q", width, line)
			}
		}
	}
	if !patch.truncated || !strings.Contains(ansi.Strip(m.View().Content), "Partial diff") {
		t.Fatal("truncated diff was not labeled")
	}
}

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
