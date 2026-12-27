package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestTranscriptDragRestoresLogicalLines(t *testing.T) {
	m := newTestAppModel(t)
	m.Update(tea.WindowSizeMsg{Width: 24, Height: 22})
	const prompt = "Read the 界 guide and follow up.\nKeep this second line."
	const answer = "Try the 界 guide then supercalifragilisticexpialidocious.\nDone."
	m.appendUserTurn(prompt)
	m.sending = true
	m.appendTurnText(answer)
	m.finalizeTurn(nil)
	v, top := m.selectionViewport()
	if v == nil {
		t.Fatal("missing transcript")
	}
	source := v.GetContent()
	if strings.ContainsAny(source, transcriptWrapSpace+transcriptWrapJoin+transcriptPrompt) {
		t.Fatal("render-only metadata reached the viewport")
	}
	lines := strings.Split(ansi.Strip(source), "\n")
	first, last := -1, -1
	for i, line := range lines {
		if strings.HasPrefix(line, " ❯ ") {
			first = i
		}
		if strings.HasSuffix(line, "Done.") {
			last = i
		}
	}
	if first < v.YOffset() || last < first || last-v.YOffset() >= v.Height() || len(m.transcriptWraps) < 3 {
		t.Fatalf("expected wrapped prompt and answer in viewport: %q", source)
	}
	var copied string
	m.clipboardWrite = func(text string) error { copied = text; return nil }
	from := tea.Mouse{Button: tea.MouseLeft, X: 3, Y: top + first - v.YOffset()}
	to := tea.Mouse{Button: tea.MouseLeft, X: ansi.StringWidth(lines[last]) - 1, Y: top + last - v.YOffset()}
	m.Update(tea.MouseClickMsg(from))
	_, cmd := m.Update(tea.MouseReleaseMsg(to))
	if cmd == nil {
		t.Fatal("release did not copy")
	}
	cmd()
	if want := prompt + "\n\n" + answer; copied != want {
		t.Fatalf("copied %q, want %q", copied, want)
	}
}

func TestWorkspaceDocumentClickOnWrappedDestination(t *testing.T) {
	m := newTestAppModel(t)
	m.Update(tea.WindowSizeMsg{Width: 40, Height: 22})
	target := "docs/" + strings.Repeat("long-directory/", 5) + "guide.md"
	m.sending = true
	m.appendTurnText("See [guide](" + target + ").")
	m.finalizeTurn(nil)
	v, top := m.selectionViewport()
	for i, line := range strings.Split(ansi.Strip(v.GetContent()), "\n") {
		if j := strings.Index(line, "›"); j >= 0 && !strings.Contains(line, "‹") {
			row, col := top+i-v.YOffset(), ansi.StringWidth(line[:j])
			m.pressTranscript(row, col)
			if got := m.clickedDocument(row, col); got != target {
				t.Fatalf("clicked %q, want %q", got, target)
			}
			return
		}
	}
	t.Fatalf("destination did not wrap: %q", v.GetContent())
}
