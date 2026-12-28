package tui

import (
	"regexp"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// Hit testing uses terminal cells, not bytes. See LICENSE.terminal-selection
// for the copyright and license notice for the adapted gestures.
var transcriptWord = regexp.MustCompile(`[\pL\pN\pM_./~:@%+=-]+`)

type transcriptCell struct{ row, col int }

type selectionView interface {
	Width() int
	Height() int
	YOffset() int
	SetYOffset(int)
	GetContent() string
}

type transcriptSelection struct {
	viewport       selectionView
	wraps          map[int]string
	promptRows     map[int]bool
	rows           []string
	anchor, end    transcriptCell
	pressed        transcriptCell
	pressTime      time.Time
	dragging, word bool
}

func (s transcriptSelection) bounds() (first, last transcriptCell, ok bool) {
	first, last = s.anchor, s.end
	if first == last && !s.word {
		return first, last, false
	}
	if first.row > last.row || (first.row == last.row && first.col > last.col) {
		first, last = last, first
	}
	last.col++ // The cell under the mouse is included.
	return first, last, true
}

func (s transcriptSelection) text() string {
	first, last, ok := s.bounds()
	if !ok {
		return ""
	}
	lines := s.rows
	var out []string
	for i := first.row; i <= last.row && i < len(lines); i++ {
		line := strings.TrimRight(ansi.Strip(lines[i]), " \t")
		from, to := 0, ansi.StringWidth(line)
		if i == first.row {
			from = first.col
		}
		if i == last.row {
			to = min(to, last.col)
		}
		if gutter := s.gutter(i, line); gutter > from {
			from = gutter
		}
		part := ""
		if from < to {
			part = ansi.Cut(line, from, to)
		}
		part = strings.TrimRight(part, " \t")
		if wrap := s.wraps[i-1]; i > first.row && wrap != "" && out[len(out)-1] != "" {
			if wrap == transcriptWrapSpace && part != "" {
				out[len(out)-1] += " "
			}
			out[len(out)-1] += strings.TrimLeft(part, " \t")
		} else {
			out = append(out, part)
		}
	}
	return strings.TrimRight(strings.Join(out, "\n"), "\n")
}

func (s transcriptSelection) gutter(row int, line string) int {
	if s.promptRows[row] {
		return 3
	}
	return transcriptGutterWidth(line)
}

func transcriptGutterWidth(line string) int {
	for _, mark := range []string{"├", "│", "└"} {
		if line == " "+mark || strings.HasPrefix(line, " "+mark+"  ") {
			return turnGutter
		}
	}
	return 0
}

// Use exactly the same row boundaries as View. Workspace and overlay chrome
// are never part of a transcript selection.
func (m *appModel) selectionViewport() (selectionView, int) {
	if !m.ready || !m.mouseCapture || m.bottomModal || m.approval != nil || m.picker != nil || m.wizard != nil || m.searching {
		return nil, 0
	}
	if m.inspection != nil {
		return &m.inspection.viewport, 1
	}
	if (m.documentVisible() && !m.documentDocked()) || (m.reviewVisible() && m.reviewColumn() == 0) || m.startView() != "" {
		return nil, 0
	}
	return &m.viewport, 0
}

func (m *appModel) pressTranscript(row, col int) {
	v, top := m.selectionViewport()
	if v == nil || row < top || row >= top+v.Height() || col < 0 || col >= v.Width() {
		m.selection = transcriptSelection{}
		return
	}
	rows := m.viewport.rows
	if v != &m.viewport {
		rows = m.inspection.rows
	}
	at := transcriptCell{v.YOffset() + row - top, col}
	if at.row >= len(rows) {
		m.selection = transcriptSelection{}
		return
	}
	now := time.Now()
	prev := m.selection
	m.selection = transcriptSelection{viewport: v, rows: rows, anchor: at, end: at, pressed: at, pressTime: now, dragging: true}
	if v == &m.viewport {
		m.selection.wraps = m.transcriptWraps
		m.selection.promptRows = m.transcriptPrompts
	}
	if prev.viewport != v || !m.selectionSourceValid(v, prev) || prev.pressed != at || now.Sub(prev.pressTime) >= 400*time.Millisecond {
		return
	}
	line := ansi.Strip(rows[at.row])
	for _, span := range transcriptWord.FindAllStringIndex(line, -1) {
		start, end := ansi.StringWidth(line[:span[0]]), ansi.StringWidth(line[:span[1]])
		if start <= col && col < end {
			m.selection.anchor.col, m.selection.end.col, m.selection.word = start, end-1, true
			break
		}
	}
}

func (m *appModel) selectionSourceValid(v selectionView, s transcriptSelection) bool {
	// Main viewport replacements invalidate the snapshot at the write site.
	// GetContent joins every line, so don't use it on the mouse/frame path.
	return v == &m.viewport || (m.inspection != nil && len(s.rows) > 0 && len(m.inspection.rows) > 0 && &s.rows[0] == &m.inspection.rows[0])
}

func (m *appModel) dragTranscript(row, col int) {
	s := &m.selection
	if !s.dragging {
		return
	}
	v, top := m.selectionViewport()
	if v == nil || v != s.viewport || !m.selectionSourceValid(v, *s) {
		return
	}
	if row == top+s.pressed.row-v.YOffset() && col == s.pressed.col && s.word {
		return
	}
	offset := v.YOffset()
	switch {
	case row <= top:
		v.SetYOffset(offset - 1)
	case row >= top+v.Height()-1:
		v.SetYOffset(offset + 1)
	}
	if v == &m.viewport && v.YOffset() != offset {
		m.afterViewportScroll()
	}
	s.end = transcriptPosition(v, top, row, col)
}

func transcriptPosition(v selectionView, top, row, col int) transcriptCell {
	return transcriptCell{v.YOffset() + min(max(row-top, 0), v.Height()-1), min(max(col, 0), v.Width()-1)}
}

// Some terminals coalesce the last motion event into the release. Use the
// release coordinates, without scrolling a second time when at an edge.
func (m *appModel) releaseTranscriptAt(row, col int) tea.Cmd {
	s := &m.selection
	if v, top := m.selectionViewport(); s.dragging && v != nil && v == s.viewport && v.Height() > 0 {
		at := transcriptPosition(v, top, row, col)
		if !s.word || at != s.pressed {
			s.end = at
		}
	}
	return m.releaseTranscript()
}

func (m *appModel) releaseTranscript() tea.Cmd {
	s := &m.selection
	if !s.dragging {
		return nil
	}
	s.dragging = false
	v, _ := m.selectionViewport()
	if v == nil || v != s.viewport || !m.selectionSourceValid(v, *s) {
		resume := s.viewport == &m.viewport && m.followOutput && m.viewportDirty
		m.selection = transcriptSelection{}
		if resume {
			m.refreshViewport()
		}
		return nil
	}
	text := s.text()
	if v == &m.viewport && m.followOutput && m.viewportDirty {
		m.refreshViewport()
	}
	if strings.TrimSpace(text) == "" {
		return nil
	}
	return m.copyClipboardCmd(text, "copied selection")
}

func (m *appModel) highlightTranscript(view string) string {
	s := m.selection
	first, last, ok := s.bounds()
	if !ok || s.viewport == nil {
		return view
	}
	v, top := m.selectionViewport()
	if v != s.viewport || !m.selectionSourceValid(v, s) {
		return view
	}
	lines := strings.Split(view, "\n")
	for i := max(first.row-v.YOffset(), 0); i <= last.row-v.YOffset() && i < v.Height() && top+i < len(lines); i++ {
		line := lines[top+i]
		width := ansi.StringWidth(line)
		from, to := 0, min(v.Width(), width, ansi.StringWidth(strings.TrimRight(ansi.Strip(line), " \t")))
		if i+v.YOffset() == first.row {
			from = first.col
		}
		if i+v.YOffset() == last.row {
			to = min(to, last.col)
		}
		from = max(from, s.gutter(i+v.YOffset(), ansi.Strip(ansi.Cut(line, 0, min(v.Width(), 5)))))
		if from < to {
			lines[top+i] = ansi.Cut(line, 0, from) + "\x1b[7m" + ansi.Strip(ansi.Cut(line, from, to)) + "\x1b[0m" + ansi.Cut(line, to, width)
		}
	}
	return strings.Join(lines, "\n")
}
