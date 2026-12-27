package tui

import (
	"strings"
	"testing"
)

func TestForkTaskOnlyWholeConversationText(t *testing.T) {
	history := []*transcriptSource{
		{user: "old message"}, {user: strings.Repeat("界", 4000)},
		{user: "review this"}, nil, {system: "secret"},
		{items: []turnItem{{kind: turnItemText, content: "a reply"}, {kind: turnItemActivity, content: "secret"}, {kind: turnItemReceipt, content: "secret"}}},
		{interrupted: true, items: []turnItem{{kind: turnItemText, content: "secret"}}},
	}
	got := forkTask("check", history)
	if !strings.HasPrefix(got, "check\n") || !strings.Contains(got, "review this") || strings.Index(got, "review this") >= strings.Index(got, "a reply") || strings.Contains(got, "old message") || strings.Contains(got, "界") || strings.Contains(got, "secret") {
		t.Fatal(got)
	}
	if got := forkTask("check", nil); got != "check" {
		t.Fatal(got)
	}
}
