package tui

import (
	"strings"
	"testing"
)

func TestRenderUserTurnUsesTerminalDefaultsForText(t *testing.T) {
	const input = "\x1b[97;107mone two three\x1b[0m\n界 guide"
	got := transcriptMetadata.Replace(renderUserTurn(input, 11))
	want := strings.Join([]string{
		" " + styleUserPrefix.Render("❯") + " one two",
		"   three",
		"   界 guide",
	}, "\n")
	if got != want {
		t.Fatalf("rendered user turn = %q, want %q", got, want)
	}

	if got := renderUserTurn("\x1b[97;107mtext\x1b[0m", 4); got != "text" {
		t.Fatalf("narrow user turn = %q, want unstyled text", got)
	}
}
