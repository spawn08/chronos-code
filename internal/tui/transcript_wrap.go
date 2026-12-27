package tui

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// Render-only row metadata. Remove it before the viewport sees the rows, so
// it cannot affect cell widths, search, or what the terminal draws.
const (
	transcriptWrapSpace = "\u2063"
	transcriptWrapJoin  = "\u2064"
	transcriptPrompt    = "\u2062"
)

var transcriptMetadata = strings.NewReplacer(transcriptWrapSpace, "", transcriptWrapJoin, "", transcriptPrompt, "")

func takeTranscriptWrap(row string) (string, string) {
	for _, mark := range [...]string{transcriptWrapSpace, transcriptWrapJoin} {
		if body, ok := strings.CutSuffix(row, mark); ok {
			return body, mark
		}
	}
	return row, ""
}

func wrapTranscriptText(text string, width int) string {
	if strings.ContainsAny(text, transcriptWrapSpace+transcriptWrapJoin+transcriptPrompt) {
		text = transcriptMetadata.Replace(text)
	}
	if width <= 0 {
		return text
	}
	wrapped := wrapText(text, width)
	if strings.Count(wrapped, "\n") == strings.Count(text, "\n") {
		return wrapped
	}
	rows := strings.Split(wrapped, "\n")
	offset := 0
	for _, line := range strings.Split(text, "\n") {
		count := 1
		if ansi.StringWidth(line) > width && strings.ContainsRune(text, '\n') {
			count += strings.Count(wrapText(line, width), "\n")
		} else if !strings.ContainsRune(text, '\n') {
			count = len(rows)
		}
		if offset+count > len(rows) {
			return wrapped
		}
		remaining := ansi.Strip(line)
		for j := offset; j < offset+count-1; j++ {
			part := strings.TrimRight(ansi.Strip(rows[j]), " \t")
			if rest, ok := strings.CutPrefix(remaining, part); ok {
				remaining = strings.TrimLeft(rest, " \t")
				if len(remaining) != len(rest) {
					rows[j] += transcriptWrapSpace
				} else {
					rows[j] += transcriptWrapJoin
				}
			} else {
				break
			}
		}
		offset += count
	}
	if offset != len(rows) {
		return wrapped
	}
	return strings.Join(rows, "\n")
}

// Fit the path around its receipt status so a long path doesn't push the
// error or omission reason onto an unrelated-looking row.
func wrapAttachmentReceipt(text string, width int) string {
	if width <= 0 {
		return text
	}
	rows := strings.Split(text, "\n")
	for i, row := range rows {
		if path, status, ok := strings.Cut(row, ": "); ok && strings.HasPrefix(path, "- ") && ansi.StringWidth(": "+status)+6 <= width {
			rows[i] = ansi.Truncate(path, width-ansi.StringWidth(": "+status), "…") + ": " + status
		} else {
			rows[i] = wrapText(row, width)
		}
	}
	return strings.Join(rows, "\n")
}
