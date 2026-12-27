package tui

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/spawn08/chronos-code/internal/browser"
)

const (
	maxDocumentBytes   = 128 << 10
	documentSplitWidth = 90 // default split
	documentMinSplit   = 56 // explicit compact split: room for both chat and panel
	documentChromeRows = 2  // title and scroll controls
)

var (
	documentMarkdownLink = regexp.MustCompile(`\[([^\]\n]+)\]\((<[^>\n]+>|[^()\t\n ]+)\)`)
	documentDisplayLink  = regexp.MustCompile("‹([^‹›\\n]+)›|[^\\s`‹›<>\"']+")
	documentLine         = regexp.MustCompile(`(?::([1-9][0-9]*)(?::[0-9]+)?|#L([1-9][0-9]*)(?:-L?[0-9]+)?)$`)
	bareWebLink          = regexp.MustCompile("https?://[^\\s`‹›<>\"'\\x00]+")
	documentLinkStyle    = lipgloss.NewStyle().Underline(true)
)

func splitLocation(target string) (string, int) {
	if !strings.ContainsAny(target, ":#") {
		return target, 0
	}
	match := documentLine.FindStringSubmatch(target)
	if match == nil {
		return target, 0
	}
	n, err := strconv.Atoi(match[1] + match[2])
	if err != nil {
		return target, 0
	}
	return strings.TrimSuffix(target, match[0]), n
}

func documentTarget(target string) bool {
	path, _ := splitLocation(target)
	if path == "" || len(target) > 4096 || strings.ContainsAny(path, "‹›?#") || strings.Contains(path, "://") || workspaceLabel(path) != path {
		return false
	}
	if strings.Contains(strings.TrimPrefix(path, filepath.VolumeName(path)), ":") {
		return false
	}
	return strings.ContainsAny(path, `/\`) || len(filepath.Ext(path)) > 1 || path == "Makefile" || path == "Dockerfile" || path == "README"
}

func trimAddress(token string) string {
	token = strings.TrimRight(token, ".,;:!?*")
	for _, pair := range []string{"()", "[]", "{}"} {
		if strings.HasSuffix(token, pair[1:]) && strings.Count(token, pair[1:]) > strings.Count(token, pair[:1]) {
			token = token[:len(token)-1]
		}
	}
	return token
}

// Display the destination so terminal mouse hit testing doesn't depend on OSC
// hyperlink support, terminal-specific modifiers, or hidden control sequences.
func renderDocumentLinks(s string, protect func(string) string) string {
	if strings.Contains(s, "](") {
		s = documentMarkdownLink.ReplaceAllStringFunc(s, func(link string) string {
			match := documentMarkdownLink.FindStringSubmatch(link)
			target := strings.TrimSuffix(strings.TrimPrefix(match[2], "<"), ">")
			if !documentTarget(target) && !browser.WebURL(target) {
				return link
			}
			label := strings.Trim(match[1], "`")
			if label == target {
				label = ""
			} else {
				label += " "
			}
			return protect(label + documentLinkStyle.Render("‹"+target+"›"))
		})
	}
	return s
}

func renderWebLinks(s string, protect func(string) string) string {
	if !strings.Contains(s, "://") {
		return s
	}
	return bareWebLink.ReplaceAllStringFunc(s, func(token string) string {
		target := trimAddress(token)
		if len(target) > 4096 || !browser.WebURL(target) {
			return token
		}
		return protect(documentLinkStyle.Render(target)) + token[len(target):]
	})
}

type documentPane struct {
	path, text string
	viewport   transcriptViewport
	line       int
	wraps      map[int]string
	pressed    *transcriptCell
	patch      *workspacePatch
	fileIndex  int
	showPatch  bool
	patchRows  []int // raw patch line for each rendered row
	size       documentSize
	frame      documentFrame
}

// Retain only the most recent visible frame. Reuse the right-hand rows even
// while chat streams; repeated idle paints can reuse the composed body too.
type documentFrame struct {
	width, height, offset int
	right                 []string
	body, composed        string
}

type documentLoadedMsg struct {
	id         uint64
	line       int
	path, text string
	err        error
}

func readWorkspaceDocument(workspace, target string) (string, string, error) {
	if target == "" || workspace == "" || workspaceLabel(target) != target {
		return "", "", fmt.Errorf("expected a workspace text file")
	}
	if filepath.IsAbs(target) {
		var err error
		target, err = filepath.Rel(workspace, target)
		if err != nil {
			return "", "", fmt.Errorf("document must be inside the workspace")
		}
	}
	if !filepath.IsLocal(target) || strings.Contains(target, ":") {
		return "", "", fmt.Errorf("document must be inside the workspace")
	}
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return "", "", fmt.Errorf("cannot open the workspace")
	}
	defer root.Close()
	info, err := root.Stat(target)
	if err != nil || !info.Mode().IsRegular() {
		return "", "", fmt.Errorf("document not found or not a regular workspace file")
	}
	if info.Size() > maxDocumentBytes {
		return "", "", fmt.Errorf("document exceeds the 128 KiB preview limit")
	}
	f, err := root.Open(target)
	if err != nil {
		return "", "", fmt.Errorf("cannot open document inside the workspace")
	}
	defer f.Close()
	current, err := f.Stat()
	if err != nil || !current.Mode().IsRegular() || !os.SameFile(info, current) {
		return "", "", fmt.Errorf("document changed before preview")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxDocumentBytes+1))
	if err != nil || len(data) > maxDocumentBytes || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return "", "", fmt.Errorf("document is unreadable, binary, or exceeds the preview limit")
	}
	return filepath.Clean(target), cleanDocumentText(string(data)), nil
}

func cleanDocumentText(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.In(r, unicode.Cf)) {
			return -1
		}
		return r
	}, ansi.Strip(text))
}

func (m *appModel) requestDocument(target string) tea.Cmd {
	if !browser.WebURL(target) {
		m.diffRequestID++
	}
	m.documentRequest++
	id, workspace := m.documentRequest, m.workspaceRoot()
	ctx, orch := m.ctx, m.orch
	var sessionID string
	if orch != nil {
		sessionID = orch.CurrentSessionID()
	}
	return func() tea.Msg {
		if browser.WebURL(target) {
			return documentLoadedMsg{id: id, err: browser.Open(target)}
		}
		file, line := splitLocation(target)
		if orch != nil && workspaceLabel(file) == file {
			if data, matched, err := orch.ReadLinkedTerminalLog(ctx, sessionID, file, maxDocumentBytes); matched {
				if err == nil && (len(data) > maxDocumentBytes || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0) {
					err = fmt.Errorf("terminal log is binary or exceeds the preview limit")
				}
				return documentLoadedMsg{id: id, path: filepath.Clean(file), text: cleanDocumentText(string(data)), line: line, err: err}
			}
		}
		path, text, err := readWorkspaceDocument(workspace, file)
		return documentLoadedMsg{id: id, path: path, text: text, line: line, err: err}
	}
}

func (m *appModel) documentVisible() bool {
	return m.document != nil && !m.bottomModal && m.approval == nil && m.inspection == nil && m.viewport.Height() > documentChromeRows
}

type documentSize uint8

const (
	documentAuto documentSize = iota
	documentDocked
	documentExpanded
)

func (m *appModel) documentDocked() bool {
	switch m.document.size {
	case documentDocked:
		return m.width >= documentMinSplit
	case documentExpanded:
		return false
	default:
		return m.width >= documentSplitWidth
	}
}

func (m *appModel) toggleDocumentSize() {
	if !m.documentVisible() || m.width < documentMinSplit {
		return
	}
	p := m.document
	if m.documentDocked() {
		p.size = documentExpanded
	} else {
		p.size = documentDocked
	}
	p.pressed = nil
	p.frame = documentFrame{}
	m.reflowDocumentLayout()
}

func (m *appModel) transcriptWidth() int {
	if m.documentVisible() && m.documentDocked() {
		if m.width < documentSplitWidth {
			return m.width/2 - 1
		}
		if m.document.patch != nil {
			return m.width - m.width*47/100 - 1
		}
		return m.width - max(32, m.width/3) - 1
	}
	return max(1, m.width)
}

func (m *appModel) reflowDocumentLayout() {
	width := m.transcriptWidth()
	if m.viewport.Width() != width {
		m.selection = transcriptSelection{}
		m.viewport.SetWidth(width)
		m.invalidateRenderCache()
		m.refreshViewportNow()
	}
	m.resizeDocument()
}

func (m *appModel) resizeDocument() {
	p := m.document
	if p == nil {
		return
	}
	if !m.documentVisible() {
		return
	}
	width := max(1, m.width-m.documentStartCol()-1)
	offset := p.viewport.YOffset()
	p.viewport.SetHeight(m.viewport.Height() - documentChromeRows)
	if p.viewport.Width() == width {
		return
	}
	p.pressed = nil
	p.frame = documentFrame{}
	p.viewport.SetWidth(width)
	if p.patch != nil {
		anchor := -1
		if offset < len(p.patchRows) {
			anchor = p.patchRows[offset]
		}
		p.renderDiff()
		if anchor >= 0 {
			for i, line := range p.patchRows {
				if line == anchor {
					offset = i
					break
				}
			}
		}
		p.viewport.SetYOffset(offset)
		if !p.showPatch {
			p.revealDiffSelection()
		}
		return
	}
	text := strings.ReplaceAll(p.text, "\t", "    ")
	kind := p.kind()
	var rows []string
	switch kind {
	case "Markdown":
		rows = strings.Split(renderMarkdown(text, width, wrapTranscriptText, true), "\n")
	case "HTML":
		rows = strings.Split(renderDocumentHTML(text, width), "\n")
	default:
		// Source anchors are measured after wrapping, while their numbers
		// still refer to the original source lines.
		lines := strings.Split(text, "\n")
		p.line = min(p.line, len(lines))
		for i, line := range lines {
			if i+1 == p.line {
				offset = len(rows)
				line = styleHeader.Render(line)
			}
			rows = append(rows, strings.Split(ansi.Hardwrap(line, width, true), "\n")...)
		}
	}
	p.wraps = nil
	for i, row := range rows {
		if body, mark := takeTranscriptWrap(row); mark != "" {
			rows[i] = body
			if p.wraps == nil {
				p.wraps = make(map[int]string)
			}
			p.wraps[i] = mark
		}
	}
	p.viewport.SetContentLines(rows)
	p.viewport.SetYOffset(offset)
}

func (p *documentPane) kind() string {
	if p.line > 0 {
		return "Source"
	}
	switch strings.ToLower(filepath.Ext(p.path)) {
	case ".md", ".markdown", ".mdown", ".mkd":
		return "Markdown"
	case ".html", ".htm", ".xhtml":
		return "HTML"
	default:
		return "Text"
	}
}

// The viewport, frame and mouse hit testing share this content origin.
func (m *appModel) documentStartCol() int {
	if m.documentDocked() {
		return m.transcriptWidth() + 2 // divider and left padding
	}
	if m.width >= 3 {
		return 1
	}
	return 0
}

func (m *appModel) closeDocument() {
	m.diffRequestID++
	m.documentRequest++
	m.document = nil
	m.reflowDocumentLayout()
}

func (m *appModel) documentView(body string) string {
	p := m.document
	f := &p.frame
	w, h, y := m.width, p.viewport.Height(), p.viewport.YOffset()
	docked := m.documentDocked()
	if !docked {
		body = "" // expanded panels replace only the transcript body
	}
	if f.right == nil || f.width != w || f.height != h || f.offset != y {
		*f = documentFrame{width: w, height: h, offset: y, right: p.frameRows(m.documentButtons())}
	}
	if f.composed != "" && f.body == body {
		return f.composed
	}
	f.body = body
	var out strings.Builder
	leftWidth, start := m.viewport.Width(), m.documentStartCol()
	divider := styleDim.Render("│") + " "
	prefix := strings.Repeat(" ", start)
	for i, row := range f.right {
		if i > 0 {
			out.WriteByte('\n')
		}
		if docked {
			chat, tail, _ := strings.Cut(body, "\n")
			body = tail
			chat = ansi.Truncate(chat, leftWidth, "")
			out.WriteString(chat)
			out.WriteString(strings.Repeat(" ", leftWidth-ansi.StringWidth(chat)))
			out.WriteString(divider)
		} else {
			out.WriteString(prefix)
		}
		out.WriteString(row)
	}
	f.composed = out.String()
	return f.composed
}

const (
	paneBack = iota
	paneResize
	paneClose
	paneButtonCount
)

type paneButtons [paneButtonCount]string

// Ordered left to right; rendering and hit testing share the same labels.
func (m *appModel) documentButtons() (buttons paneButtons) {
	p := m.document
	width := p.viewport.Width()
	buttons[paneClose] = "[×]"
	if width < 3 {
		buttons[paneClose] = "×"
	}
	if p.showPatch && width >= 8 {
		buttons[paneBack] = "[←]"
		if width >= 42 {
			buttons[paneBack] = "[← Files]"
		}
	}
	if m.width >= documentMinSplit {
		if !m.documentDocked() {
			buttons[paneResize] = "[Shrink]"
		} else if width >= 42 {
			buttons[paneResize] = "[Expand]"
		} else {
			buttons[paneResize] = "[+]"
		}
	}
	return buttons
}

func (p *documentPane) frameRows(labels paneButtons) []string {
	title := p.path
	if p.line > 0 {
		title += fmt.Sprintf(":%d", p.line)
	}
	width := p.viewport.Width()
	var controlsRow []string
	for _, label := range labels {
		if label != "" {
			controlsRow = append(controlsRow, styleHeader.Render(label))
		}
	}
	buttons := strings.Join(controlsRow, " ")
	titleWidth := max(0, width-ansi.StringWidth(buttons)-1)
	header := styleHeader.Render(ansi.Truncate("Preview · "+fitWorkspace(title, max(0, titleWidth-10)), titleWidth, "…"))
	progress := fmt.Sprintf("%s · %d%%", p.kind(), int(p.viewport.ScrollPercent()*100))
	controls := "Alt+↑/↓ · Esc"
	if patch := p.patch; patch != nil {
		label := fmt.Sprintf("Changes · %d files", len(patch.files))
		if len(patch.files) == 1 {
			label = "Changes · 1 file"
		}
		stats := diffCounts(patch.added, patch.removed)
		progress = "Read-only"
		controls = "Alt+↑↓ Select · Alt+→ Open"
		if len(patch.files) == 0 {
			controls = "Esc Close"
		}
		if p.showPatch {
			file := patch.files[p.fileIndex]
			stats = diffCounts(file.added, file.removed)
			prefix := fmt.Sprintf("%d/%d %s · ", p.fileIndex+1, len(patch.files), file.status)
			nameWidth := titleWidth - ansi.StringWidth(prefix)
			if nameWidth-ansi.StringWidth(stats)-2 >= 10 {
				nameWidth -= ansi.StringWidth(stats) + 2
			}
			label = prefix + fitWorkspace(file.name, max(0, nameWidth))
			controls = "Alt+← Files · Alt+↑↓ Scroll"
		}
		if patch.truncated {
			progress = "Partial diff"
			if ansi.StringWidth(progress+"  "+controls) > width {
				label = "Partial · " + label
			}
		}
		header = styleHeader.Render(ansi.Truncate(label, titleWidth, "…"))
		if ansi.StringWidth(header+stats)+2 <= titleWidth {
			header = chromeRow(header, stats, titleWidth)
		}
	}
	header = chromeRow(header, buttons, width)
	if ansi.StringWidth(progress+"  "+controls) > width {
		progress = ""
	}
	footer := styleDim.Render(chromeRow(progress, ansi.Truncate(controls, width, "…"), width))
	return strings.Split(joinLayout(header, p.viewport.View(), footer), "\n")
}

func (m *appModel) documentPointer(row, col int) bool {
	if !m.documentVisible() {
		return false
	}
	return row >= 0 && row < m.viewport.Height() && col >= 0 && col < m.width && (!m.documentDocked() || col > m.viewport.Width())
}

func (m *appModel) clickedDocument(row, col int) string {
	s := m.selection
	v, top := m.selectionViewport()
	if v != &m.viewport || !s.dragging || s.word || s.anchor != s.end || row < top || row >= top+v.Height() || col < 0 || col >= v.Width() || transcriptPosition(v, top, row, col) != s.pressed {
		return ""
	}
	return s.linkAtPress()
}

func (m *appModel) paneCell(row, col int) *transcriptCell {
	if !m.mouseCapture || !m.documentPointer(row, col) || m.picker != nil || m.wizard != nil || m.searching {
		return nil
	}
	col -= m.documentStartCol()
	p := m.document
	width := p.viewport.Width()
	if col < 0 || col >= width {
		return nil
	}
	if row == 0 {
		labels := m.documentButtons()
		end := width
		for i := len(labels) - 1; i >= 0; i-- {
			if labels[i] == "" {
				continue
			}
			start := end - ansi.StringWidth(labels[i])
			if col >= start && col < end {
				return &transcriptCell{-1, i}
			}
			end = start - 1
		}
		return nil
	}
	if p.showPatch || row > p.viewport.Height() {
		return nil
	}
	y := row - 1 + p.viewport.YOffset()
	if y >= len(p.viewport.rows) {
		return nil
	}
	return &transcriptCell{y, col}
}

func (m *appModel) releasePaneClick(row, col int) (target string, handled bool) {
	p := m.document
	if p == nil || p.pressed == nil {
		return "", false
	}
	pressed := p.pressed
	p.pressed = nil
	if at := m.paneCell(row, col); at == nil || *at != *pressed {
		return "", false
	}
	if pressed.row == -1 {
		switch pressed.col {
		case paneClose:
			m.closeDocument()
		case paneBack:
			p.showDiffFile(p.fileIndex, false)
		case paneResize:
			m.toggleDocumentSize()
		}
		return "", true
	}
	if p.patch != nil {
		p.showDiffFile(pressed.row, true)
		return "", true
	}
	hit := transcriptSelection{rows: p.viewport.rows, wraps: p.wraps, pressed: *pressed}
	target = hit.linkAtPress()
	if target == "" || browser.WebURL(target) || filepath.IsAbs(target) {
		return target, true
	}
	return filepath.Join(filepath.Dir(p.path), target), true
}

func (s transcriptSelection) linkAtPress() string {
	col := s.pressed.col
	lines := s.rows
	start, end := s.pressed.row, s.pressed.row
	for start > 0 && s.wraps[start-1] != "" {
		start--
	}
	for end+1 < len(lines) && s.wraps[end] != "" {
		end++
	}
	var logical strings.Builder
	cell, clicked := 0, -1
	for i := start; i <= end; i++ {
		plain := ansi.Strip(lines[i])
		gutter := s.gutter(i, plain)
		if gutter != 0 {
			plain = ansi.Cut(plain, gutter, ansi.StringWidth(plain))
		}
		plain = strings.TrimRight(plain, " \t")
		width := ansi.StringWidth(plain)
		if i == s.pressed.row && col >= gutter && col < gutter+width {
			clicked = cell + col - gutter
		}
		logical.WriteString(plain)
		cell += width
		if i < end && s.wraps[i] == transcriptWrapSpace {
			logical.WriteByte(' ')
			cell++
		}
	}
	if clicked < 0 {
		return ""
	}
	return linkAtCell(logical.String(), clicked)
}

// Only the visible destination is clickable: a Markdown label cannot disguise
// another host. Use terminal cells rather than bytes for wide characters.
func linkAtCell(plain string, clicked int) string {
	pos, cell := 0, 0
	for pos < len(plain) {
		span := documentDisplayLink.FindStringSubmatchIndex(plain[pos:])
		if span == nil {
			break
		}
		for i, index := range span {
			if index >= 0 {
				span[i] += pos
			}
		}
		start, end := span[0], span[1]
		cell += ansi.StringWidth(plain[pos:start])
		if clicked < cell {
			break
		}
		token := plain[start:end]
		next := cell + ansi.StringWidth(token)
		if clicked >= next {
			pos, cell = end, next
			continue
		}
		var target string
		if span[2] >= 0 {
			target = plain[span[2]:span[3]]
		} else {
			left := strings.TrimLeft(token, "([{*")
			cell += len(token) - len(left)
			target = trimAddress(left)
			if clicked < cell || clicked >= cell+ansi.StringWidth(target) {
				return ""
			}
		}
		if len(target) <= 4096 && (browser.WebURL(target) || documentTarget(target)) {
			return target
		}
		break
	}
	return ""
}
