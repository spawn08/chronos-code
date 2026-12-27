package tui

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestWorkspaceDiffIncludesTrackedAndUntrackedEdits(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	git("init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "tracked.go"), []byte("old line\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "tracked.go")
	git("-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-qm", "initial")
	if err := os.WriteFile(filepath.Join(dir, "tracked.go"), []byte("new line\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "tracked.go")
	if err := os.WriteFile(filepath.Join(dir, "new file.go"), []byte("created line\n"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := workspaceDiff(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"tracked.go", "-old line", "+new line", "new file.go", "+created line", "includes existing"} {
		if !strings.Contains(got, want) {
			t.Fatalf("workspace diff missing %q: %s", want, got)
		}
	}
}

func TestWorkspaceDiffPlainLanguageOpensPanel(t *testing.T) {
	m := newTestAppModel(t)
	m.Update(tea.WindowSizeMsg{Width: 112, Height: 24})
	m.input.SetValue("show diff")
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil || m.sending || m.turnID != 0 || m.diffRequestID == 0 {
		t.Fatal("show diff did not schedule a local diff without starting an agent turn")
	}
	patch := parseWorkspacePatch("diff --git a/file.go b/file.go\n@@ -0,0 +1 @@\n+new line")
	m.Update(diffSnapshotMsg{id: m.diffRequestID, patch: patch})
	if m.document == nil || m.document.patch != patch || !strings.Contains(ansi.Strip(m.View().Content), "file.go") {
		t.Fatal("show diff did not render the changed-files panel")
	}

	m.sending = true
	m.shellPending = 1
	previousID := m.diffRequestID
	m.input.SetValue("Show   me the DIFF!")
	_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil || m.diffRequestID != previousID+1 || !m.sending || m.turnInterrupted || len(m.queuedMessages) != 0 {
		t.Fatal("plain-language diff was queued or disturbed the running turn")
	}
	for _, prompt := range []string{
		"show diff for file.go", "show diff and explain it", "don't show diff",
		"`show diff`", "show diff\nthen fix it", "show\ndiff",
	} {
		if isWorkspaceDiffRequest(prompt) || immediateUICommand(prompt) {
			t.Errorf("intercepted agent prompt %q", prompt)
		}
	}
}

func TestWorkspaceDiffCanBeInspectedDuringTurn(t *testing.T) {
	m := newTestAppModel(t)
	m.Update(tea.WindowSizeMsg{Width: 40, Height: 24})
	m.sending = true
	m.input.SetValue("/diff")
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil || !m.sending || m.turnInterrupted {
		t.Fatal("/diff interrupted active turn or blocked Update")
	}
	m.Update(diffSnapshotMsg{id: m.diffRequestID - 1, patch: parseWorkspacePatch("stale")})
	if m.document != nil {
		t.Fatal("stale diff replaced view")
	}
	m.Update(diffSnapshotMsg{id: m.diffRequestID, patch: parseWorkspacePatch("diff --git a/file b/file\n@@ -0,0 +1 @@\n+new line")})
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyRight, Mod: tea.ModAlt}))
	if m.document == nil || !strings.Contains(ansi.Strip(m.document.viewport.GetContent()), "+new line") || !m.sending {
		t.Fatal("workspace diff did not open as a live read-only snapshot")
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	m.openWorkspaceDiff()
	pendingID := m.diffRequestID
	m.inspectTurn("changes")
	m.Update(diffSnapshotMsg{id: pendingID, patch: parseWorkspacePatch("outdated diff")})
	if m.document != nil || m.inspection == nil {
		t.Fatal("in-flight diff replaced a newer inspection")
	}
}
