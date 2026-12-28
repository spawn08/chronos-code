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

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/spawn08/chronos-code/internal/browser"
)

const maxDocumentBytes = 128 << 10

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
	path, text  string
	viewport    viewport.Model
	width, line int
	rows        []string
	wraps       map[int]string
	pressed     *transcriptCell
}

type documentLoadedMsg struct {
	id         uint64
	line       int
	path, text string
	err        error
}

func readWorkspaceDocument(workspace, target string) (string, string, error) {
	if !documentTarget(target) || workspace == "" {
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
	clean := strings.ReplaceAll(string(data), "\r\n", "\n")
	clean = strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.In(r, unicode.Cf)) {
			return -1
		}
		return r
	}, ansi.Strip(clean))
	return filepath.Clean(target), clean, nil
}

func (m *appModel) requestDocument(target string) tea.Cmd {
	m.documentRequest++
	id, workspace := m.documentRequest, m.workspaceRoot()
	return func() tea.Msg {
		if browser.WebURL(target) {
			return documentLoadedMsg{id: id, err: browser.Open(target)}
		}
		file, line := splitLocation(target)
		path, text, err := readWorkspaceDocument(workspace, file)
		return documentLoadedMsg{id: id, path: path, text: text, line: line, err: err}
	}
}

func (m *appModel) documentVisible() bool {
	return m.document != nil && !m.bottomModal && m.approval == nil && m.inspection == nil && m.viewport.Height() >= 3
}

func (m *appModel) transcriptWidth() int {
	if m.review != nil {
		if x := m.reviewColumn(); x > 0 {
			return x
		}
		return max(1, m.width)
	}
	if m.document != nil && m.width >= 90 {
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
	width := max(1, m.width)
	if m.width >= 90 {
		width -= m.transcriptWidth() + 1
	}
	p.viewport.SetHeight(max(1, m.viewport.Height()-2))
	if p.width != width {
		p.width = width
		p.viewport.SetWidth(width)
		offset := p.viewport.YOffset()
		ext := strings.ToLower(filepath.Ext(p.path))
		if p.line > 0 {
			// Line anchors refer to source lines, not rendered Markdown. Keep the
			// original line visible even if previous rows wrap at this pane width.
			lines := strings.Split(strings.ReplaceAll(p.text, "\t", "    "), "\n")
			p.line = min(len(lines), p.line)
			offset = 0
			for i, line := range lines {
				lines[i] = wrapText(line, width)
				if i < p.line-1 {
					offset += 1 + strings.Count(lines[i], "\n")
				}
				if i == p.line-1 {
					lines[i] = styleHeader.Render(lines[i])
				}
			}
			p.viewport.SetContent(strings.Join(lines, "\n"))
		} else if ext == ".md" || ext == ".markdown" {
			p.rows = strings.Split(renderMarkdownLite(p.text, width, wrapTranscriptText), "\n")
			p.wraps = make(map[int]string)
			for i, row := range p.rows {
				if body, mark := takeTranscriptWrap(row); mark != "" {
					p.rows[i] = body
					p.wraps[i] = mark
				}
			}
			p.viewport.SetContentLines(p.rows)
		} else {
			p.viewport.SetContent(wrapText(strings.ReplaceAll(p.text, "\t", "    "), width))
		}
		p.viewport.SetYOffset(offset)
	}
}

func (m *appModel) closeDocument() {
	m.documentRequest++
	m.document = nil
	m.reflowDocumentLayout()
}

func (m *appModel) documentView(body string) string {
	p := m.document
	title := p.path
	if p.line > 0 {
		title += fmt.Sprintf(":%d", p.line)
	}
	header := styleHeader.Render(ansi.Truncate(title, p.width, "…"))
	footer := styleDim.Render(ansi.Truncate("scroll here · alt+↑/↓ · esc close", p.width, "…"))
	panel := joinLayout(header, p.viewport.View(), footer)
	if m.width < 90 {
		return panel
	}
	left, right := strings.Split(body, "\n"), strings.Split(panel, "\n")
	var out strings.Builder
	for i, line := range right {
		if i > 0 {
			out.WriteByte('\n')
		}
		if i < len(left) {
			out.WriteString(left[i])
			out.WriteString(strings.Repeat(" ", max(0, m.transcriptWidth()-ansi.StringWidth(left[i]))))
		} else {
			out.WriteString(strings.Repeat(" ", m.transcriptWidth()))
		}
		out.WriteString("│")
		out.WriteString(line)
	}
	return out.String()
}

func (m *appModel) documentPointer(row, col int) bool {
	if !m.documentVisible() {
		return false
	}
	return row >= 0 && row < m.viewport.Height() && (m.width < 90 || col > m.transcriptWidth())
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
	if !m.mouseCapture || !m.documentPointer(row, col) || row < 1 || row > m.document.viewport.Height() || m.picker != nil || m.wizard != nil || m.searching {
		return nil
	}
	if m.width >= 90 {
		col -= m.transcriptWidth() + 1
	}
	y := row - 1 + m.document.viewport.YOffset()
	if y >= len(m.document.rows) || col < 0 || col >= m.document.width {
		return nil
	}
	return &transcriptCell{y, col}
}

func (m *appModel) releasePaneLink(row, col int) string {
	p := m.document
	if p == nil || p.pressed == nil {
		return ""
	}
	pressed := p.pressed
	p.pressed = nil
	if at := m.paneCell(row, col); at == nil || *at != *pressed {
		return ""
	}
	hit := transcriptSelection{rows: p.rows, wraps: p.wraps, pressed: *pressed}
	target := hit.linkAtPress()
	if target == "" || browser.WebURL(target) || filepath.IsAbs(target) {
		return target
	}
	return filepath.Join(filepath.Dir(p.path), target)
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
