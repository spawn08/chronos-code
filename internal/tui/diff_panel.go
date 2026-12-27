package tui

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

const diffSnapshotIntro = "Read-only workspace snapshot (includes existing staged, unstaged, and untracked changes).\n\n"

type workspacePatch struct {
	files          []patchFile
	message        string
	added, removed int
	truncated      bool
}

type patchFile struct {
	name, status   string
	lines          []string
	added, removed int
}

func parseWorkspacePatch(content string) *workspacePatch {
	patch := &workspacePatch{}
	var file *patchFile
	inHunk := false
	for line := range strings.SplitSeq(strings.TrimPrefix(content, diffSnapshotIntro), "\n") {
		line = strings.TrimSuffix(line, "\r")
		switch {
		case strings.HasPrefix(line, "diff --git "):
			header := strings.TrimPrefix(line, "diff --git ")
			if sep := strings.LastIndex(header, " b/"); sep >= 0 {
				header = header[sep+3:]
			}
			patch.files = append(patch.files, patchFile{name: workspaceLabel(header), status: "Modified"})
			file = &patch.files[len(patch.files)-1]
			inHunk = false
		case strings.HasPrefix(line, "[diff snapshot truncated;"):
			patch.truncated = true
		case file == nil:
			if line != "" {
				if patch.message != "" {
					patch.message += "\n"
				}
				patch.message += line
			}
		case !inHunk && (strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "+++ ")):
			name := strings.TrimSuffix(line[4:], "\t")
			if name != "/dev/null" {
				if decoded, err := strconv.Unquote(name); err == nil {
					name = decoded
				}
				prefix := "a/"
				if line[0] == '+' {
					prefix = "b/"
				}
				name = strings.TrimPrefix(strings.TrimPrefix(name, prefix), "./")
				file.name = workspaceLabel(name)
			}
		case !inHunk && strings.HasPrefix(line, "index "):
			// Object IDs are not useful in the review pane.
		case !inHunk && strings.HasPrefix(line, "new file mode "):
			file.status = "Added"
		case !inHunk && strings.HasPrefix(line, "deleted file mode "):
			file.status = "Deleted"
		case !inHunk && strings.HasPrefix(line, "rename to "):
			file.status = "Renamed"
			file.name = workspaceLabel(strings.TrimPrefix(line, "rename to "))
		case line != "":
			file.lines = append(file.lines, line)
			if strings.HasPrefix(line, "@@ ") {
				inHunk = true
			} else if inHunk {
				switch line[0] {
				case '+':
					patch.added++
					file.added++
				case '-':
					patch.removed++
					file.removed++
				}
			}
		}
	}
	return patch
}

func patchHunkStart(line string) (old, next int) {
	parts := strings.Fields(line)
	if len(parts) >= 4 && parts[0] == "@@" && strings.HasPrefix(parts[1], "-") && strings.HasPrefix(parts[2], "+") {
		oldStart, _, _ := strings.Cut(parts[1][1:], ",")
		newStart, _, _ := strings.Cut(parts[2][1:], ",")
		old, _ = strconv.Atoi(oldStart)
		next, _ = strconv.Atoi(newStart)
	}
	return old, next
}

func diffCounts(added, removed int) string {
	return styleDiffAdded.Render(fmt.Sprintf("+%d", added)) + " " + styleDiffRemoved.Render(fmt.Sprintf("−%d", removed))
}

func (p *workspacePatch) filesView(width, selected int) []string {
	rows := make([]string, 0, len(p.files)+1)
	for i, file := range p.files {
		marker := "  "
		if i == selected {
			marker = styleHeader.Render("› ")
		}
		status := file.status + "  "
		if width < 27 {
			status = file.status[:1] + "  "
		}
		counts := diffCounts(file.added, file.removed)
		room := width - ansi.StringWidth(status+marker+counts) - 2
		if room < 8 {
			counts = ""
			room = width - ansi.StringWidth(status+marker)
		}
		name := fitWorkspace(file.name, max(0, room))
		if i == selected {
			name = styleBold.Render(name)
		}
		row := ansi.Truncate(marker+styleDim.Render(status)+name, width, "…")
		if counts != "" {
			row = chromeRow(row, counts, width)
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		message := p.message
		if message == "" {
			message = "No workspace changes."
		}
		rows = strings.Split(ansi.Hardwrap(cleanDocumentText(message), width, true), "\n")
	}
	return rows
}

func (file patchFile) render(width int) (rows []string, rawRows []int) {
	old, next, hunk := 0, 0, 0
	for rawIndex, raw := range file.lines {
		line := strings.ReplaceAll(cleanDocumentText(raw), "\t", "    ")
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "@@ ") {
			old, next = patchHunkStart(line)
			hunk++
			if len(rows) != 0 {
				rows = append(rows, "")
				rawRows = append(rawRows, rawIndex)
			}
			location := fmt.Sprintf("Change %d · line %d", hunk, next)
			if file.status == "Deleted" {
				location = fmt.Sprintf("Change %d · old line %d", hunk, old)
			}
			if _, section, ok := strings.Cut(line[3:], " @@ "); ok && section != "" {
				location += " · " + section
			}
			rows = append(rows, styleHeader.Render(ansi.Truncate(location, width, "…")))
			rawRows = append(rawRows, rawIndex)
			if width >= 28 {
				rows = append(rows, styleDim.Render("  Old   New │ Code"))
				rawRows = append(rawRows, rawIndex)
			}
			continue
		}
		var before, after string
		style := styleDim
		if hunk > 0 {
			switch line[0] {
			case '+':
				after, next = strconv.Itoa(next), next+1
				style = styleDiffAdded
			case '-':
				before, old = strconv.Itoa(old), old+1
				style = styleDiffRemoved
			case ' ':
				before, after = strconv.Itoa(old), strconv.Itoa(next)
				old, next = old+1, next+1
			}
		}
		gutter := ""
		if width >= 28 && (before != "" || after != "") {
			gutter = fmt.Sprintf("%5s %5s │ ", before, after)
		}
		span := len(gutter)
		if gutter != "" {
			span = ansi.StringWidth(gutter)
		}
		for row := range strings.SplitSeq(ansi.Hardwrap(line, max(1, width-span), true), "\n") {
			rows = append(rows, styleDim.Render(gutter)+style.Render(row))
			rawRows = append(rawRows, rawIndex)
			if gutter != "" {
				gutter = strings.Repeat(" ", span-2) + "│ "
			}
		}
	}
	if len(rows) == 0 {
		return strings.Split(ansi.Hardwrap("No text changes in this file.", width, true), "\n"), nil
	}
	return rows, rawRows
}

func (p *documentPane) showDiffFile(index int, open bool) {
	if index < 0 || index >= len(p.patch.files) {
		return
	}
	p.fileIndex, p.showPatch = index, open
	p.pressed = nil
	p.renderDiff()
	if open {
		p.viewport.GotoTop()
	} else {
		p.revealDiffSelection()
	}
}

func (p *documentPane) revealDiffSelection() {
	if p.fileIndex < p.viewport.YOffset() {
		p.viewport.SetYOffset(p.fileIndex)
	} else if p.fileIndex >= p.viewport.YOffset()+p.viewport.Height() {
		p.viewport.SetYOffset(p.fileIndex - p.viewport.Height() + 1)
	}
}

func (p *documentPane) renderDiff() {
	p.frame = documentFrame{}
	width := p.viewport.Width()
	if p.showPatch {
		rows, rawRows := p.patch.files[p.fileIndex].render(width)
		p.patchRows = rawRows
		p.viewport.SetContentLines(rows)
	} else {
		p.patchRows = nil
		p.viewport.SetContentLines(p.patch.filesView(width, p.fileIndex))
	}
}
