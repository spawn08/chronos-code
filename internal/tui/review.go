package tui

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// reviewFile is one changed path of a workspace comparison. The patch body
// starts at the first hunk; headers are parsed once, when the snapshot loads.
type reviewFile struct {
	path           string
	status         byte // A added, M modified, D deleted
	added, deleted int
	binary, cut    bool
	maxLine        int
	body           string
}

type reviewSnapshot struct {
	files      []reviewFile
	filter     string
	truncated  bool
	noWorktree bool
}

const (
	reviewFilesOnly = -1
	reviewAllFiles  = -2
	// Bound rendered rows and per-line work so a minified file cannot stall a frame.
	reviewMaxRows     = 5000
	reviewMaxLineSize = 64 << 10
	reviewTabWidth    = 4
)

var (
	reviewHunk = regexp.MustCompile(`^@@ -([0-9]+)(?:,([0-9]+))? \+([0-9]+)(?:,([0-9]+))? @@`)

	styleReviewAddedEmph   = newTerminalStyle(lipgloss.NewStyle().Foreground(colorAdded).Reverse(true))
	styleReviewRemovedEmph = newTerminalStyle(lipgloss.NewStyle().Foreground(colorRemoved).Reverse(true))
	styleReviewModified    = newTerminalStyle(lipgloss.NewStyle().Foreground(lipgloss.Color("3")))
	styleReviewButton      = newTerminalStyle(lipgloss.NewStyle().Foreground(colorAccent))
	styleReviewActive      = newTerminalStyle(lipgloss.NewStyle().Bold(true).Underline(true).Foreground(colorAccent))
)

// emptyTree resolves the object ID of an empty tree in this repository's hash
// format, so a repository without commits still has a base to compare against.
func emptyTree(ctx context.Context, dir string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", "hash-object", "-t", "tree", "--stdin")
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader("")
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git hash-object: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// collectReview compares the working tree, including staged and untracked
// files, with HEAD. filter narrows it to a file or folder of the workspace.
func collectReview(ctx context.Context, dir, filter string) (reviewSnapshot, error) {
	snap := reviewSnapshot{filter: filter}
	// Only a worktree can have an unborn HEAD that we can review.
	worktree, err := reviewWorktree(ctx, dir)
	if err != nil {
		return snap, err
	}
	if !worktree {
		snap.noWorktree = true
		return snap, nil
	}
	base := "HEAD"
	verify := exec.CommandContext(ctx, "git", "rev-parse", "--verify", "-q", "HEAD^{commit}")
	verify.Dir = dir
	if err := verify.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			return snap, fmt.Errorf("verify Git HEAD: %w", err)
		}
		tree, err := emptyTree(ctx, dir)
		if err != nil {
			return snap, err
		}
		base = tree
	}
	pathspec := []string{"--"}
	if filter != "" {
		pathspec = append(pathspec, filter)
	}
	var out diffOutput
	args := append([]string{"--literal-pathspecs", "-c", "core.quotePath=false", "diff", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--src-prefix=a/", "--dst-prefix=b/", base}, pathspec...)
	if err := runGitDiff(ctx, dir, &out, args...); err != nil {
		return snap, err
	}
	snap.files = parseReviewDiff(out.text.String())
	snap.truncated = out.truncated
	if !out.truncated {
		var untracked diffOutput
		if err := runGitDiff(ctx, dir, &untracked, append([]string{"--literal-pathspecs", "ls-files", "--others", "--exclude-standard", "-z"}, pathspec...)...); err != nil {
			return snap, err
		}
		paths := strings.Split(untracked.text.String(), "\x00")
		if untracked.truncated {
			paths = paths[:len(paths)-1] // The last pathname may be incomplete.
			snap.truncated = true
		}
		for _, path := range paths {
			if path == "" {
				continue
			}
			if out.truncated || len(snap.files) >= indexRowsLimit {
				snap.truncated = true
				break
			}
			before := out.text.Len()
			cmd := exec.CommandContext(ctx, "git", "-c", "core.quotePath=false", "diff", "--no-ext-diff", "--no-textconv", "--no-color", "--src-prefix=a/", "--dst-prefix=b/", "--no-index", "--", "/dev/null", "./"+path)
			cmd.Dir = dir
			cmd.Stdout = &out
			var stderr diffOutput
			cmd.Stderr = &stderr
			if err := cmd.Run(); err != nil {
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 1 {
					return snap, fmt.Errorf("git diff untracked %s: %w: %s", path, err, strings.TrimSpace(stderr.text.String()))
				}
			}
			files := parseReviewDiff(out.text.String()[before:])
			if len(files) == 0 {
				files = []reviewFile{{}}
			}
			f := files[0]
			f.path, f.status = filepath.ToSlash(path), 'A'
			f.cut = f.cut || out.truncated
			snap.files = append(snap.files, f)
		}
	}
	if snap.truncated && len(snap.files) > 0 {
		snap.files[len(snap.files)-1].cut = true
	}
	return snap, nil
}

// indexRowsLimit bounds the number of files listed in one review.
const indexRowsLimit = 2000

// parseReviewDiff splits `git diff --no-renames` output into files. Paths come
// from the ---/+++ lines, which are unambiguous even with spaces in names.
func parseReviewDiff(text string) []reviewFile {
	var files []reviewFile
	for text != "" {
		var section string
		if i := strings.Index(text, "\ndiff --git "); i >= 0 {
			section, text = text[:i], text[i+1:]
		} else {
			section, text = text, ""
		}
		if !strings.HasPrefix(section, "diff --git ") {
			continue
		}
		header, body := section, ""
		if i := strings.Index(section, "\n@@ "); i >= 0 {
			header, body = section[:i], section[i+1:]
		}
		f := reviewFile{status: 'M', body: body}
		var oldPath, newPath string
		for _, line := range strings.Split(header, "\n") {
			switch {
			case strings.HasPrefix(line, "new file mode"):
				f.status = 'A'
			case strings.HasPrefix(line, "deleted file mode"):
				f.status = 'D'
			case strings.HasPrefix(line, "--- "):
				oldPath = headerPath(line[4:], "a/")
			case strings.HasPrefix(line, "+++ "):
				newPath = headerPath(line[4:], "b/")
			case strings.HasPrefix(line, "Binary files ") || line == "GIT binary patch":
				f.binary = true
			}
		}
		switch {
		case newPath != "":
			f.path = newPath
		case oldPath != "":
			f.path = oldPath
		default:
			// Binary and mode-only changes have no ---/+++ lines. Without
			// renames both halves of "a/X b/X" are the same path.
			rest := strings.TrimPrefix(strings.SplitN(section, "\n", 2)[0], "diff --git ")
			if n := (len(rest) - 5) / 2; n > 0 && len(rest) == 2*n+5 {
				f.path = headerPath(rest[:n+2], "a/")
			} else {
				f.path = rest
			}
		}
		f.path = strings.TrimPrefix(f.path, "./")
		for _, line := range strings.Split(body, "\n") {
			if line == "" {
				continue
			}
			switch line[0] {
			case '+':
				f.added++
			case '-':
				f.deleted++
			case '@':
				if m := reviewHunk.FindStringSubmatch(line); m != nil {
					f.maxLine = max(f.maxLine, hunkEnd(m[1], m[2]), hunkEnd(m[3], m[4]))
				}
			}
		}
		files = append(files, f)
	}
	return files
}

func hunkEnd(start, count string) int {
	s, _ := strconv.Atoi(start)
	n := 1
	if count != "" {
		n, _ = strconv.Atoi(count)
	}
	return s + max(n-1, 0)
}

// headerPath reads a ---/+++ name: Git appends a tab to names with spaces and
// quotes names with control characters even when core.quotePath is false.
func headerPath(name, prefix string) string {
	name = strings.TrimSuffix(name, "\t")
	if name == "/dev/null" {
		return ""
	}
	if strings.HasPrefix(name, `"`) {
		if unquoted, err := strconv.Unquote(name); err == nil {
			name = unquoted
		}
	}
	return strings.TrimPrefix(name, prefix)
}

// reviewText makes untrusted file content safe and measurable: tabs become
// spaces at real tab stops, and escapes, carriage returns and other controls
// are dropped so every cell the terminal draws is one we counted.
func reviewText(s string) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "�")
	}
	s = ansi.Strip(s)
	var b strings.Builder
	col := 0
	for _, r := range s {
		switch {
		case r == '\t':
			n := reviewTabWidth - col%reviewTabWidth
			b.WriteString(strings.Repeat(" ", n))
			col += n
		case unicode.IsControl(r) || unicode.In(r, unicode.Cf):
		default:
			b.WriteRune(r)
			col += ansi.StringWidth(string(r))
		}
	}
	return b.String()
}

// chopCells splits s into pieces of at most width cells. A wide rune that would
// straddle the edge moves to the next piece, so no row is wider than width.
func chopCells(s string, width int) []string {
	width = max(1, width)
	var parts []string
	var b strings.Builder
	cells := 0
	for _, r := range s {
		w := ansi.StringWidth(string(r))
		if cells+w > width && cells > 0 {
			parts = append(parts, b.String())
			b.Reset()
			cells = 0
		}
		b.WriteRune(r)
		cells += w
	}
	return append(parts, b.String())
}

func padCells(s string, width int) string {
	return s + strings.Repeat(" ", max(0, width-ansi.StringWidth(s)))
}

// fitStart keeps the end of a path, where the file name is.
func fitStart(s string, width int) string {
	if width < 1 {
		return ""
	}
	if n := ansi.StringWidth(s); n > width {
		return ansi.TruncateLeft(s, n-width+1, "…")
	}
	return s
}

// reviewDigits is the width of each line-number column. One width for the
// whole review keeps every gutter, and so every code column, aligned.
func reviewDigits(files []reviewFile) int {
	n := 0
	for _, f := range files {
		n = max(n, f.maxLine)
	}
	return max(3, len(strconv.Itoa(n)))
}

func reviewStatusStyle(status byte) terminalStyle {
	switch status {
	case 'A':
		return styleDiffAdded
	case 'D':
		return styleDiffRemoved
	}
	return styleReviewModified
}

type reviewAnchor struct{ file, line int }

// renderReview draws the snapshot at width. fileRows receives the row of each
// file's summary line, which is also what a click on that row toggles.
func renderReview(snap reviewSnapshot, selected, width int) (rows []string, fileRows []int, anchors []reviewAnchor) {
	width = max(1, width)
	if snap.noWorktree {
		message := "Nothing to compare.\nOpen Chronos Code in a Git working tree to review changes."
		return strings.Split(wrapText(styleDim.Render(message), width), "\n"), nil, nil
	}
	added, deleted := 0, 0
	for _, f := range snap.files {
		added += f.added
		deleted += f.deleted
	}
	plus, minus := fmt.Sprintf("+%d", added), fmt.Sprintf("−%d", deleted)
	total := styleDiffAdded.Render(plus) + "  " + styleDiffRemoved.Render(minus)
	title := "Workspace changes"
	if snap.filter != "" {
		title += " · " + workspaceLabel(filepath.ToSlash(snap.filter))
	}
	if room := width - ansi.StringWidth(plus+minus) - 4; room > 0 {
		rows = append(rows, styleHeader.Render(padCells(fitStart(title, room), room))+"  "+total)
	} else {
		rows = append(rows, total)
	}
	rows = append(rows, styleDim.Render(ansi.Truncate("Working tree vs HEAD: staged, unstaged and untracked", width, "…")), "")
	if len(snap.files) == 0 {
		rows = append(rows, styleDiffAdded.Render("No workspace changes."))
		return rows, nil, nil
	}
	heading := "  Click a file to expand"
	if selected == reviewAllFiles {
		heading = "  Click a file to focus"
	} else if selected >= 0 {
		heading = "  Click again to collapse"
	}
	if width >= 69 {
		heading += "   ·   A added   M modified   D deleted"
	}
	rows = append(rows, styleDim.Render(ansi.Truncate(heading, width, "…")))
	digits := reviewDigits(snap.files)
	shown := 0
	for i, f := range snap.files {
		open := selected == reviewAllFiles || selected == i
		fileRows = append(fileRows, len(rows))
		rows = append(rows, reviewSummaryRow(f, width, open))
		if !open {
			continue
		}
		if shown >= reviewMaxRows {
			rows = append(rows, styleDim.Render(ansi.Truncate("  Click to view this file separately", width, "…")))
			continue
		}
		start := len(rows)
		var lines []int
		rows, lines = appendReviewFile(rows, f, width, digits, reviewMaxRows-shown)
		if len(lines) > 0 {
			anchors = append(anchors, make([]reviewAnchor, start-len(anchors))...)
			for _, line := range lines {
				anchors = append(anchors, reviewAnchor{i, line})
			}
		}
		shown += len(rows) - start
		if i+1 < len(snap.files) {
			rows = append(rows, "")
		}
	}
	if snap.truncated {
		rows = append(rows, styleStatusWarning.Render(ansi.Truncate("Preview limited · /diff PATH to narrow the review", width, "…")))
	}
	return rows, fileRows, anchors
}

func reviewSummaryRow(f reviewFile, width int, open bool) string {
	plus, minus := fmt.Sprintf("+%d", f.added), fmt.Sprintf("−%d", f.deleted)
	stats := styleDiffAdded.Render(plus) + " " + styleDiffRemoved.Render(minus)
	statsWidth := ansi.StringWidth(plus + " " + minus)
	if f.binary {
		stats, statsWidth = styleDim.Render("binary"), 6
	}
	room := width - statsWidth - 6
	if n := f.added + f.deleted; !f.binary && n > 0 && room >= 32 {
		green := (f.added*6 + n/2) / n
		if f.added > 0 && f.deleted > 0 {
			green = max(1, min(5, green))
		}
		stats += " " + styleDiffAdded.Render(strings.Repeat("■", green)) + styleDiffRemoved.Render(strings.Repeat("■", 6-green))
		room -= 7
	}
	name := workspaceLabel(f.path)
	mark := "▸ "
	if open {
		mark = "▾ "
	}
	status := reviewStatusStyle(f.status)
	if room < 4 {
		return status.Render(ansi.Truncate(mark+string(f.status)+" "+name, width, "…"))
	}
	name = padCells(fitStart(name, room), room)
	dir := strings.LastIndexByte(name, '/') + 1
	base, leaf := name[:dir], name[dir:]
	if open {
		leaf = styleBold.Render(leaf)
	}
	return status.Render(mark+string(f.status)+" ") + styleDim.Render(base) + leaf + "  " + stats
}

func appendReviewFile(rows []string, f reviewFile, width, digits, budget int) ([]string, []int) {
	start := len(rows)
	var lines []int
	mark := func(line int) {
		for len(lines) < len(rows)-start {
			lines = append(lines, line)
		}
	}
	if name := workspaceLabel(f.path); ansi.StringWidth(name) > width-statsRoom(f) {
		for _, part := range chopCells(name, max(1, width-4)) {
			rows = append(rows, styleDim.Render("    "+part))
		}
	}
	if f.binary {
		return append(rows, styleTool.Render("    Binary file")), nil
	}
	if f.body == "" {
		return append(rows, styleDim.Render("    No text changes")), nil
	}
	mark(0)
	limit := len(rows) + budget
	cut := f.cut
	old, next := 0, 0
	previous := ""
	for patch, raw := f.body, 1; patch != ""; raw++ {
		line, rest, _ := strings.Cut(patch, "\n")
		patch = rest
		if len(rows) >= limit || len(line) > reviewMaxLineSize {
			cut = true
			break
		}
		if line == "" {
			continue
		}
		if m := reviewHunk.FindStringSubmatch(line); m != nil {
			old, _ = strconv.Atoi(m[1])
			next, _ = strconv.Atoi(m[3])
			rows = append(rows, reviewHunkRow(line, m[0], width, digits))
			mark(raw)
			continue
		}
		switch line[0] {
		case ' ', '+', '-':
			// Only pair an isolated replacement: in a larger block the
			// last removal need not correspond to the first insertion.
			if line[0] == '-' && !strings.HasPrefix(previous, "-") && strings.HasPrefix(patch, "+") {
				addedLine, after, _ := strings.Cut(patch, "\n")
				if len(addedLine) <= reviewMaxLineSize && !strings.HasPrefix(after, "+") {
					rows = appendReviewChange(rows, limit, width, digits, old, next, line, addedLine)
					mark(raw)
					rows = appendReviewChange(rows, limit, width, digits, old, next, addedLine, line)
					raw++
					mark(raw)
					old++
					next++
					patch, previous = after, addedLine
					continue
				}
			}
			previous = line
			rows = appendReviewChange(rows, limit, width, digits, old, next, line, "")
			if line[0] != '+' {
				old++
			}
			if line[0] != '-' {
				next++
			}
		case '\\':
			rows = append(rows, styleDim.Render(ansi.Truncate(reviewGutter(digits, "", "", ' ', width)+reviewText(strings.TrimPrefix(line, `\ `)), width, "…")))
		}
		mark(raw)
	}
	if cut || len(rows) >= limit {
		rows = append(rows, styleStatusWarning.Render(ansi.Truncate("Preview limited · /diff PATH to narrow the review", width, "…")))
	}
	return rows, lines
}

func statsRoom(f reviewFile) int {
	return ansi.StringWidth(fmt.Sprintf("+%d −%d", f.added, f.deleted)) + 6
}

// reviewGutter is the old/new line-number columns and the change sign. Its
// width depends only on digits, so code starts in the same column on every row.
func reviewGutter(digits int, left, right string, sign byte, width int) string {
	g := fmt.Sprintf("%*s %*s %c ", digits, left, digits, right, sign)
	if len(g)+8 > width {
		return string(sign) + " "
	}
	return g
}

func reviewHunkRow(line, header string, width, digits int) string {
	label := fmt.Sprintf("%*s %*s   ", digits, "old", digits, "new")
	if len(label)+8 > width {
		label = "  "
	}
	context := strings.TrimSpace(reviewText(line[len(header):]))
	if context == "" {
		context = header
	}
	return styleDim.Render(label) + styleHeader.Render(ansi.Truncate(context, max(1, width-len(label)), "…"))
}

func appendReviewChange(rows []string, limit, width, digits, old, next int, line, paired string) []string {
	left, right := strconv.Itoa(old), strconv.Itoa(next)
	body, sign, emph := styleDim, styleDim, styleBold
	body.Style = lipglossPlain
	switch line[0] {
	case '+':
		left = ""
		body, sign, emph = styleDiffAdded, styleDiffAdded, styleReviewAddedEmph
	case '-':
		right = ""
		body, sign, emph = styleDiffRemoved, styleDiffRemoved, styleReviewRemovedEmph
	}
	gutter := reviewGutter(digits, left, right, line[0], width)
	room := max(1, width-len(gutter))
	text := reviewText(line[1:])
	// Mark the changed middle of a one-line replacement in rune offsets.
	from, to := 0, 0
	if paired != "" {
		runes, other := []rune(text), []rune(reviewText(paired[1:]))
		for from < min(len(runes), len(other)) && runes[from] == other[from] {
			from++
		}
		to = len(runes)
		for j := len(other); j > from && to > from && runes[to-1] == other[j-1]; j-- {
			to--
		}
		if from == to || (from == 0 && to == len(runes)) {
			from, to = 0, 0
		}
	}
	blank := strings.Repeat(" ", len(gutter))
	for i, part := range chopCells(text, room) {
		if len(rows) >= limit {
			break
		}
		prefix := gutter
		if i > 0 {
			prefix = blank
		}
		runes := []rune(part)
		a, b := min(from, len(runes)), min(to, len(runes))
		row := sign.Render(prefix)
		if a > 0 {
			row += body.Render(string(runes[:a]))
		}
		if b > a {
			row += emph.Render(string(runes[a:b]))
		}
		if b < len(runes) {
			row += body.Render(string(runes[b:]))
		}
		from, to = max(0, from-len(runes)), max(0, to-len(runes))
		rows = append(rows, row)
	}
	return rows
}

// lipglossPlain renders context lines in the terminal's own foreground.
var lipglossPlain = lipgloss.NewStyle()
