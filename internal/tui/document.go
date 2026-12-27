package tui

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

const maxDocumentBytes = 128 << 10

var (
	documentMarkdownLink = regexp.MustCompile(`\[([^\]\n]+)\]\((<[^>\n]+>|[^()\t\n ]+)\)`)
	documentDisplayLink  = regexp.MustCompile(`‹([^‹›\n]+)›`)
	documentLinkStyle    = lipgloss.NewStyle().Underline(true)
)

func documentExtension(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".md", ".markdown", ".txt", ".rst", ".adoc":
		return true
	}
	return false
}

func documentTarget(path string) bool {
	return path != "" && !strings.Contains(path, "://") && !strings.ContainsAny(path, "‹›?#") && workspaceLabel(path) == path && documentExtension(path)
}

// Display the destination so terminal mouse hit testing doesn't depend on OSC
// hyperlink support, terminal-specific modifiers, or hidden control sequences.
func renderDocumentLinks(s string, protect func(string) string) string {
	if !strings.Contains(s, "](") {
		return s
	}
	return documentMarkdownLink.ReplaceAllStringFunc(s, func(link string) string {
		match := documentMarkdownLink.FindStringSubmatch(link)
		target := strings.TrimSuffix(strings.TrimPrefix(match[2], "<"), ">")
		if !documentTarget(target) {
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

type documentPane struct {
	path, text string
	viewport   viewport.Model
	width      int
}

type documentLoadedMsg struct {
	id         uint64
	path, text string
	err        error
}

func readWorkspaceDocument(workspace, target string) (string, string, error) {
	if !documentTarget(target) || workspace == "" {
		return "", "", fmt.Errorf("expected a workspace document (.md, .markdown, .txt, .rst or .adoc)")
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
		path, text, err := readWorkspaceDocument(workspace, target)
		return documentLoadedMsg{id, path, text, err}
	}
}

func (m *appModel) documentVisible() bool {
	return m.document != nil && !m.bottomModal && m.approval == nil && m.inspection == nil && m.viewport.Height() >= 3
}

func (m *appModel) transcriptWidth() int {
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
		if ext == ".md" || ext == ".markdown" {
			p.viewport.SetContent(RenderMarkdownLite(p.text, width))
		} else {
			p.viewport.SetContent(wrapText(p.text, width))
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
	header := styleHeader.Render(ansi.Truncate(p.path, p.width, "…"))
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
	lines := strings.Split(s.source, "\n")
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
	plain := logical.String()
	for _, span := range documentDisplayLink.FindAllStringSubmatchIndex(plain, -1) {
		if clicked >= ansi.StringWidth(plain[:span[0]]) && clicked < ansi.StringWidth(plain[:span[1]]) {
			if target := plain[span[2]:span[3]]; documentTarget(target) {
				return target
			}
		}
	}
	return ""
}
