package tui

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestTranscriptViewportBounds(t *testing.T) {
	var v transcriptViewport
	v.SetWidth(4)
	v.SetHeight(2)
	v.SetContentLines([]string{"\x1b[1m世界!\x1b[0m", "two", "3", "4"})
	if got := ansi.Strip(v.View()); got != "世界\ntwo" {
		t.Fatalf("wide cells: %q", got)
	}
	v.scrollWheel(tea.MouseWheelMsg{Button: tea.MouseWheelDown})
	if !v.AtBottom() || v.View() != "3\n4" {
		t.Fatalf("wheel: %q", v.View())
	}
	v.SetHeight(5)
	if !v.AtTop() || !v.AtBottom() {
		t.Fatal("resize did not clamp offset")
	}
	v.SetContentLines(nil)
	if got := v.View(); got != "\n\n\n\n" {
		t.Fatalf("blank frame: %q", got)
	}
}
