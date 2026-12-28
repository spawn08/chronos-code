package tui

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func gitRepo(t *testing.T) (string, func(...string)) {
	t.Helper()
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
	return dir, git
}

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCollectReviewIncludesTrackedUntrackedAndDeletedFiles(t *testing.T) {
	dir, git := gitRepo(t)
	writeFile(t, filepath.Join(dir, "tracked.go"), "old line\nsame\n")
	writeFile(t, filepath.Join(dir, "gone.txt"), "bye\n")
	writeFile(t, filepath.Join(dir, "sub", "keep.go"), "a\n")
	git("add", ".")
	git("-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-qm", "initial")
	writeFile(t, filepath.Join(dir, "tracked.go"), "new line\nsame\n")
	git("add", "tracked.go")
	writeFile(t, filepath.Join(dir, "sub", "keep.go"), "b\n")
	if err := os.Remove(filepath.Join(dir, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "new file é.go"), "created line\n")

	snap, err := collectReview(context.Background(), dir, "")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]reviewFile{}
	for _, f := range snap.files {
		got[f.path] = f
	}
	for path, want := range map[string]struct {
		status       byte
		added, minus int
	}{"tracked.go": {'M', 1, 1}, "gone.txt": {'D', 0, 1}, "sub/keep.go": {'M', 1, 1}, "new file é.go": {'A', 1, 0}} {
		f, ok := got[path]
		if !ok || f.status != want.status || f.added != want.added || f.deleted != want.minus {
			t.Fatalf("%s = %+v (ok %v), want %+v; all %+v", path, f, ok, want, snap.files)
		}
	}
	if !strings.Contains(got["tracked.go"].body, "+new line") {
		t.Fatalf("patch body missing: %q", got["tracked.go"].body)
	}

	snap, err = collectReview(context.Background(), dir, "sub")
	if err != nil || len(snap.files) != 1 || snap.files[0].path != "sub/keep.go" {
		t.Fatalf("filtered review = %+v, %v", snap.files, err)
	}
}

func TestCollectReviewCleanWorktree(t *testing.T) {
	dir, git := gitRepo(t)
	git("-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-qm", "initial")
	snap, err := collectReview(t.Context(), dir, "")
	if err != nil || len(snap.files) != 0 || snap.truncated || snap.noWorktree {
		t.Fatalf("clean worktree = %+v, %v", snap, err)
	}
	rows, _, _ := renderReview(snap, reviewFilesOnly, 48)
	if !strings.Contains(ansi.Strip(strings.Join(rows, "\n")), "No workspace changes.") {
		t.Fatalf("missing clean state: %q", rows)
	}
}

func TestCollectReviewOutsideWorktree(t *testing.T) {
	for _, kind := range []string{"plain", "bare"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			if kind == "bare" {
				cmd := exec.Command("git", "init", "--bare", "-q", dir)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git init --bare: %v: %s", err, out)
				}
			} else {
				t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(dir))
			}
			snap, err := collectReview(t.Context(), dir, "")
			if err != nil || !snap.noWorktree || len(snap.files) != 0 {
				t.Fatalf("review outside a worktree = %+v, %v", snap, err)
			}
		})
	}
}

func TestCollectReviewWithoutCommits(t *testing.T) {
	dir, git := gitRepo(t)
	writeFile(t, filepath.Join(dir, "staged.go"), "x\n")
	git("add", "staged.go")
	snap, err := collectReview(context.Background(), dir, "")
	if err != nil || len(snap.files) != 1 || snap.files[0].status != 'A' {
		t.Fatalf("review in a repository without commits = %+v, %v", snap.files, err)
	}
}

// Every change row has the same gutter, and wrapped text stays in the code
// column, for tabs, carriage returns, wide runes and long lines.
func TestReviewRowsStayAligned(t *testing.T) {
	long := strings.Repeat("abcdefghij", 12)
	patch := "diff --git a/w.go b/w.go\nindex 1..2 100644\n--- a/w.go\n+++ b/w.go\n" +
		"@@ -98,4 +98,5 @@ func wide()\n" +
		" \tif x {\r\n" +
		"-\t\treturn \"旧い値\"\r\n" +
		"+\t\treturn \"新しい値です\"\r\n" +
		"+" + long + "\n" +
		" \x1b[31mred\x1b[0m\t}\n" +
		"-gone 漢字漢字漢字漢字漢字漢字漢字漢字漢字漢字漢字漢字漢字漢字\n"
	files := parseReviewDiff(patch)
	if len(files) != 1 || files[0].added != 2 || files[0].deleted != 2 || files[0].maxLine != 102 {
		t.Fatalf("parsed %+v", files)
	}
	const width = 48
	rows, fileRows, _ := renderReview(reviewSnapshot{files: files}, 0, width)
	digits := reviewDigits(files)
	gutter := regexp.MustCompile(`^(?:[ 0-9]{` + itoa(digits) + `} [ 0-9]{` + itoa(digits) + `} [ +\-] |\s{` + itoa(2*digits+4) + `})`)
	start := fileRows[0] + 2 // summary row, then the hunk header
	if !strings.Contains(ansi.Strip(rows[start-1]), "func wide()") {
		t.Fatalf("hunk header row = %q", ansi.Strip(rows[start-1]))
	}
	changes := 0
	for _, row := range rows[start:] {
		plain := ansi.Strip(row)
		if plain == "" {
			continue
		}
		changes++
		if w := ansi.StringWidth(plain); w > width {
			t.Fatalf("row is %d cells, wider than %d: %q", w, width, plain)
		}
		if strings.ContainsAny(plain, "\t\r\x1b") {
			t.Fatalf("row keeps a control character: %q", plain)
		}
		if !gutter.MatchString(plain) {
			t.Fatalf("row does not start with a %d-digit gutter: %q", digits, plain)
		}
	}
	if changes < 8 {
		t.Fatalf("expected wrapped rows, got %d:\n%s", changes, ansi.Strip(strings.Join(rows, "\n")))
	}
	text := ansi.Strip(strings.Join(rows, "\n"))
	for _, want := range []string{" 98  98   ", " 99     - ", "    99 + ", "        return"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in\n%s", want, text)
		}
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

func reviewSnapshotOf(paths ...string) reviewSnapshot {
	var snap reviewSnapshot
	for _, p := range paths {
		snap.files = append(snap.files, reviewFile{path: p, status: 'M', added: 1, deleted: 1, maxLine: 1,
			body: "@@ -1 +1 @@\n-old " + p + "\n+new " + p + "\n"})
	}
	return snap
}

func TestReviewF5OutsideGitShowsEmptyState(t *testing.T) {
	m := newTestAppModel(t)
	root := m.workspaceRoot()
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(root))
	// A workspace may contain repositories without being one itself.
	child := filepath.Join(root, "project")
	if output, err := exec.Command("git", "init", "-q", child).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, output)
	}
	writeFile(t, filepath.Join(child, "child-change.go"), "child\n")
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
	m.input.SetValue("half-written draft")
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyF5})
	if cmd == nil {
		t.Fatal("F5 did not start a review")
	}
	m.Update(cmd())
	if m.review == nil {
		t.Fatal("the review closed instead of showing its empty state")
	}
	if m.review.err != "" || len(m.review.snap.files) != 0 {
		t.Fatalf("expected an empty, non-error review, got %d files and error %q", len(m.review.snap.files), m.review.err)
	}
	view := ansi.Strip(m.View().Content)
	if !strings.Contains(view, "Nothing to compare.") || !strings.Contains(view, "Git working tree") || strings.Contains(view, "vs HEAD") {
		t.Fatalf("expected the no-working-tree message, got:\n%s", view)
	}
	if m.input.Value() != "half-written draft" {
		t.Fatal("opening the review changed the draft")
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if m.review != nil {
		t.Fatal("Esc did not close the review")
	}
}

func TestCollectReviewReportsBrokenGitSetup(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, ".git"), "invalid gitfile\n")
	snap, err := collectReview(t.Context(), dir, "")
	if err == nil || !strings.Contains(err.Error(), "invalid gitfile") || snap.noWorktree {
		t.Fatalf("a broken Git setup must still report the real error: %+v, %v", snap, err)
	}
}

func TestReviewOpensDuringTurnAndKeepsDraft(t *testing.T) {
	m := newTestAppModel(t)
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
	m.sending = true
	m.input.SetValue("half-written draft")
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyF5})
	if cmd == nil || m.review == nil || !m.sending || m.turnInterrupted {
		t.Fatal("F5 did not open the review without touching the turn")
	}
	m.Update(reviewLoadedMsg{id: m.reviewRequest - 1, snap: reviewSnapshotOf("stale.go")})
	if len(m.review.snap.files) != 0 {
		t.Fatal("a stale comparison replaced the review")
	}
	m.Update(reviewLoadedMsg{id: m.reviewRequest, snap: reviewSnapshotOf("only.go")})
	if m.review.selected != 0 {
		t.Fatal("one changed file should open immediately")
	}
	if x := m.reviewColumn(); x == 0 || m.viewport.Width() != x {
		t.Fatalf("wide terminal should split: column %d, transcript %d", x, m.viewport.Width())
	}
	view := m.View().Content
	for i, line := range strings.Split(view, "\n") {
		if w := ansi.StringWidth(line); w > 140 {
			t.Fatalf("line %d is %d cells wide", i, w)
		}
	}
	if !strings.Contains(ansi.Strip(view), "new only.go") || !strings.Contains(ansi.Strip(view), "↔") {
		t.Fatal("split view does not show the patch beside the conversation")
	}
	if handled, _ := m.handleReviewKey(tea.KeyPressMsg{Text: "!", Code: '!'}); handled || m.input.Value() != "half-written draft" {
		t.Fatalf("typing should pass through the review to the composer (handled %v, draft %q)", handled, m.input.Value())
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if m.review != nil || !m.sending || m.turnInterrupted || m.viewport.Width() != 140 {
		t.Fatal("esc should close the review first, without stopping the turn")
	}
}

func TestReviewBrowsingAndLayoutKeys(t *testing.T) {
	m := newTestAppModel(t)
	m.Update(tea.WindowSizeMsg{Width: 90, Height: 40})
	m.Update(tea.KeyPressMsg{Code: tea.KeyF5})
	m.Update(reviewLoadedMsg{id: m.reviewRequest, snap: reviewSnapshotOf("a/one.go", "b/two.go", "c/three.go")})
	r := m.review
	if r.selected != reviewFilesOnly || m.reviewColumn() != 0 {
		t.Fatalf("several files list first, full width below %d columns: selected %d column %d", reviewBeside, r.selected, m.reviewColumn())
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown, Mod: tea.ModAlt})
	if r.selected != 0 {
		t.Fatalf("alt+down selected %d", r.selected)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyUp, Mod: tea.ModAlt})
	if r.selected != 2 {
		t.Fatalf("alt+up should wrap to the last file, got %d", r.selected)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyF4})
	if r.selected != reviewAllFiles {
		t.Fatal("F4 should expand every file")
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyF4})
	if r.selected != reviewFilesOnly {
		t.Fatal("F4 again should collapse to the file list")
	}
	// Click the second file's summary row, then click it again to collapse.
	row := reviewChrome + r.fileRows[1] - r.offset
	m.Update(tea.MouseClickMsg{X: 4, Y: row, Button: tea.MouseLeft})
	if r.selected != 1 {
		t.Fatalf("click selected %d", r.selected)
	}
	row = reviewChrome + r.fileRows[1] - r.offset
	m.Update(tea.MouseClickMsg{X: 4, Y: row, Button: tea.MouseLeft})
	if r.selected != reviewFilesOnly {
		t.Fatal("second click should collapse the file")
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyF8})
	if m.reviewColumn() == 0 {
		t.Fatal("F8 should split a full-width review")
	}
	x := m.reviewColumn()
	m.Update(tea.KeyPressMsg{Code: tea.KeyF6})
	if m.reviewColumn() <= x {
		t.Fatal("F6 should shrink the panel")
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyF8})
	if m.reviewColumn() != 0 {
		t.Fatal("F8 should return to full width")
	}
	m.Update(tea.KeyPressMsg{Code: 'f', Mod: tea.ModCtrl})
	for _, r := range "three" {
		m.Update(tea.KeyPressMsg{Text: string(r), Code: r})
	}
	if !r.finding || len(r.matches) == 0 || m.input.Value() != "" {
		t.Fatalf("ctrl+f should search the panel: finding %v matches %d input %q", r.finding, len(r.matches), m.input.Value())
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if r.finding || m.review == nil {
		t.Fatal("esc should end the search before closing the review")
	}
}

func TestReviewFilterStaysInWorkspace(t *testing.T) {
	root := t.TempDir()
	for _, bad := range []string{"../x", filepath.Join(filepath.Dir(root), "elsewhere")} {
		if _, err := reviewFilter(root, bad); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
	if got, err := reviewFilter(root, filepath.Join(root, "internal", "tui")); err != nil || got != "internal/tui" {
		t.Fatalf("absolute path inside the workspace = %q, %v", got, err)
	}
}

func TestReviewHintOnceAfterChanges(t *testing.T) {
	if turnChangedFiles(nil, nil) || !turnChangedFiles([]turnItem{{editApplied: true}}, nil) || !turnChangedFiles(nil, []string{"a"}) {
		t.Fatal("turnChangedFiles")
	}
	for _, width := range []int{50, 70, 120} {
		line := ansi.Strip(headerLineWith(width, "chronos-code", "/tmp/project", "feature/a-very-long-branch-name", "sess_0123456789abcdef", true))
		if !strings.Contains(line, "Review") || ansi.StringWidth(line) > width {
			t.Fatalf("width %d: review shortcut missing or line too wide: %q", width, line)
		}
	}
}

func TestWorkspaceDiffPlainLanguageOpensPanel(t *testing.T) {
	m := newTestAppModel(t)
	m.Update(tea.WindowSizeMsg{Width: 112, Height: 24})
	m.input.SetValue("show diff")
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil || m.sending || m.turnID != 0 || m.reviewRequest == 0 {
		t.Fatal("show diff did not schedule a local diff without starting an agent turn")
	}
	snap := reviewSnapshotOf("file.go")
	m.Update(reviewLoadedMsg{id: m.reviewRequest, snap: snap})
	if m.review == nil || m.review.selected != 0 || !strings.Contains(ansi.Strip(m.View().Content), "file.go") {
		t.Fatal("show diff did not render the changed-files panel")
	}

	m.sending = true
	m.shellPending = 1
	previousID := m.reviewRequest
	m.input.SetValue("Show   me the DIFF!")
	_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil || m.reviewRequest != previousID+1 || !m.sending || m.turnInterrupted || len(m.queuedMessages) != 0 {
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

func TestReviewAndPreviewIgnoreSupersededLoads(t *testing.T) {
	m := newTestAppModel(t)
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 24})
	m.requestDocument("old.md")
	docID := m.documentRequest
	m.openReview("")
	reviewID := m.reviewRequest
	m.Update(documentLoadedMsg{id: docID, path: "old.md", text: "stale"})
	if m.review == nil || m.document != nil {
		t.Fatal("an older preview replaced the review")
	}
	m.inspectTurn("changes")
	m.Update(reviewLoadedMsg{id: reviewID, snap: reviewSnapshotOf("stale.go")})
	if m.review != nil || m.inspection == nil {
		t.Fatal("an in-flight review replaced the newer inspection")
	}
	m.inspection = nil
	m.openReview("")
	reviewID = m.reviewRequest
	m.requestDocument("new.md")
	m.Update(documentLoadedMsg{id: m.documentRequest, path: "new.md", text: "current"})
	m.Update(reviewLoadedMsg{id: reviewID, snap: reviewSnapshotOf("stale.go")})
	if m.review != nil || m.document == nil || m.document.path != "new.md" {
		t.Fatal("an older review replaced the newer preview")
	}
}
