package tui

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// The review is a read-only panel beside the conversation. The composer stays
// live underneath it, so a draft is never sent or lost by reviewing changes.
const (
	reviewBeside   = 110 // narrower terminals start full width unless a split was chosen
	reviewMinLog   = 36
	reviewMinPanel = 40
	reviewChrome   = 2 // header and toolbar rows
)

type reviewPane struct {
	snap     reviewSnapshot
	err      string
	loading  bool
	loaded   bool // a comparison has been shown; refreshes keep the selection
	selected int
	rows     []string
	plain    []string
	fileRows []int
	anchors  []reviewAnchor
	width    int
	offset   int
	full     bool
	finding  bool
	query    string
	matches  []reviewMatch
	match    int
	dragging bool
	guide    int
}

type reviewMatch struct{ row, from, to int }

type reviewLoadedMsg struct {
	id   uint64
	snap reviewSnapshot
	err  error
}

// openReview starts a comparison off the UI goroutine and shows the panel at
// once, so F5 responds even while a turn is streaming.
func (m *appModel) openReview(filter string) tea.Cmd {
	m.reviewRequest++
	m.documentRequest++
	id, ctx, dir := m.reviewRequest, m.ctx, m.workspaceRoot()
	if m.review == nil {
		m.review = &reviewPane{selected: reviewFilesOnly}
		m.document = nil
	}
	m.review.loading = true
	m.review.snap.filter = filter
	m.review.width = 0
	m.reflowReview()
	return func() tea.Msg {
		snap, err := collectReview(ctx, dir, filter)
		return reviewLoadedMsg{id: id, snap: snap, err: err}
	}
}

// reviewFilter accepts a file or folder of the workspace, relative or absolute.
func reviewFilter(workspace, arg string) (string, error) {
	arg = strings.TrimSpace(arg)
	if arg == "" {
		return "", nil
	}
	if filepath.IsAbs(arg) {
		rel, err := filepath.Rel(workspace, arg)
		if err != nil {
			return "", fmt.Errorf("/diff path must be inside the workspace")
		}
		arg = rel
	}
	clean := filepath.Clean(arg)
	if clean == "." {
		return "", nil
	}
	if !filepath.IsLocal(clean) || workspaceLabel(clean) != clean {
		return "", fmt.Errorf("/diff path must be inside the workspace")
	}
	return filepath.ToSlash(clean), nil
}

func (m *appModel) applyReview(msg reviewLoadedMsg) {
	r := m.review
	if r == nil || msg.id != m.reviewRequest {
		return
	}
	previous := ""
	if r.selected >= 0 && r.selected < len(r.snap.files) {
		previous = r.snap.files[r.selected].path
	}
	first := !r.loaded
	r.loading, r.loaded = false, true
	r.err = ""
	if msg.err != nil {
		r.err = msg.err.Error()
	}
	r.snap = msg.snap
	switch {
	case first && len(r.snap.files) == 1:
		r.selected = 0
	case r.selected >= 0:
		r.selected = reviewFilesOnly
		for i, f := range r.snap.files {
			if f.path == previous {
				r.selected = i
				break
			}
		}
	}
	r.width = 0
	m.reflowReview()
}

func (m *appModel) closeReview() {
	m.reviewRequest++
	m.review = nil
	m.reflowDocumentLayout()
}

func (m *appModel) reviewVisible() bool {
	return m.review != nil && !m.bottomModal && m.approval == nil && m.inspection == nil && m.viewport.Height() >= 3
}

// reviewColumn is where the divider goes (the conversation's width), or 0 when
// the panel takes the full width. The chosen split survives reopening.
func (m *appModel) reviewColumn() int {
	w := m.width
	if m.review == nil || m.review.full || w < reviewMinLog+reviewMinPanel || (m.reviewShare == 0 && w < reviewBeside) {
		return 0
	}
	share := m.reviewShare
	if share == 0 {
		share = 5200
	}
	return min(w-reviewMinPanel, max(reviewMinLog, w-(w*share+5000)/10000))
}

func (m *appModel) reviewWidth() int {
	if x := m.reviewColumn(); x > 0 {
		return m.width - x - 1
	}
	return max(1, m.width)
}

func (m *appModel) setReviewSplit(panelCells int) {
	w := m.width
	if w < reviewMinLog+reviewMinPanel {
		return
	}
	panelCells = min(w-reviewMinLog-1, max(reviewMinPanel, panelCells))
	m.reviewShare = max(1, (panelCells*10000+w/2)/w)
	m.review.full = false
}

func (m *appModel) resizeReview(key string) {
	r := m.review
	x := m.reviewColumn()
	switch key {
	case "f6":
		if x == 0 {
			m.setReviewSplit(m.width / 2)
		} else {
			m.setReviewSplit(m.width - x - 1 - 8)
		}
	case "f7":
		if x == 0 {
			return
		}
		if x <= reviewMinLog {
			r.full = true
		} else {
			m.setReviewSplit(m.width - x - 1 + 8)
		}
	case "f8":
		if x != 0 {
			r.full = true
		} else {
			r.full = false
			if m.reviewColumn() == 0 {
				m.setReviewSplit(m.width / 2)
			}
		}
	}
	r.width = 0
	m.reflowReview()
}

// reflowReview resizes the conversation once for a new split and renders the
// panel only when its width changed; scrolling and browsing reuse the rows.
func (m *appModel) reflowReview() {
	m.reflowDocumentLayout()
	r := m.review
	if r == nil {
		return
	}
	if w := m.reviewWidth(); w != r.width {
		var anchor reviewAnchor
		if r.offset < len(r.anchors) {
			anchor = r.anchors[r.offset]
		}
		r.width = w
		r.render()
		if anchor.line > 0 {
			for i, row := range r.anchors {
				if row == anchor {
					r.offset = i
					break
				}
			}
		}
	}
	r.clamp(m.reviewHeight())
}

func (m *appModel) reviewHeight() int { return max(1, m.viewport.Height()-reviewChrome) }

func (r *reviewPane) render() {
	switch {
	case r.loading && !r.loaded:
		r.rows, r.fileRows, r.anchors = []string{styleDim.Render("Comparing the workspace with HEAD…")}, nil, nil
	case r.err != "":
		r.rows, r.fileRows, r.anchors = strings.Split(wrapText(styleError.Render(r.err), r.width), "\n"), nil, nil
	default:
		r.rows, r.fileRows, r.anchors = renderReview(r.snap, r.selected, r.width)
	}
	r.plain = make([]string, len(r.rows))
	for i, row := range r.rows {
		r.plain[i] = ansi.Strip(row)
	}
	if r.finding {
		r.find()
	}
}

func (r *reviewPane) clamp(height int) {
	r.offset = max(0, min(r.offset, len(r.rows)-height))
}

func (r *reviewPane) scroll(delta, height int) {
	r.offset += delta
	r.clamp(height)
}

// selectFile reuses the comparison on screen: browsing never runs Git again.
func (r *reviewPane) selectFile(index, height int) {
	if r.snap.noWorktree || index >= len(r.snap.files) || index < reviewAllFiles {
		return
	}
	if index != r.selected {
		r.selected = index
		r.render()
	}
	r.offset = 0
	if index >= 0 && index < len(r.fileRows) {
		// Leave the summary visible when there is room for the first hunk.
		if row := r.fileRows[index]; row+7 >= height {
			r.offset = row
		}
	}
	r.clamp(height)
}

func (r *reviewPane) jump(step, height int) {
	n := len(r.snap.files)
	if n == 0 {
		return
	}
	i := r.selected
	switch {
	case i < 0 && step > 0:
		i = 0
	case i < 0:
		i = n - 1
	default:
		i = (i + step + n) % n
	}
	r.selectFile(i, height)
}

func (r *reviewPane) find() {
	r.matches, r.match = nil, 0
	if r.query == "" {
		return
	}
	re := regexp.MustCompile("(?i)" + regexp.QuoteMeta(r.query))
	for i, line := range r.plain {
		for _, span := range re.FindAllStringIndex(line, -1) {
			r.matches = append(r.matches, reviewMatch{i, ansi.StringWidth(line[:span[0]]), ansi.StringWidth(line[:span[1]])})
			if len(r.matches) >= maxViewportLines {
				return
			}
		}
	}
}

func (r *reviewPane) showMatch(height int) {
	if len(r.matches) == 0 {
		return
	}
	row := r.matches[r.match].row
	if row < r.offset || row >= r.offset+height {
		r.offset = max(0, row-height/3)
		r.clamp(height)
	}
}

func (m *appModel) handleReviewKey(msg tea.KeyPressMsg) (bool, tea.Cmd) {
	r := m.review
	height := m.reviewHeight()
	key := msg.String()
	if r.finding {
		switch {
		case msg.Code == tea.KeyEsc:
			r.finding, r.query, r.matches = false, "", nil
		case msg.Code == tea.KeyEnter || msg.Code == tea.KeyDown:
			if len(r.matches) > 0 {
				r.match = (r.match + 1) % len(r.matches)
				r.showMatch(height)
			}
		case msg.Code == tea.KeyUp:
			if len(r.matches) > 0 {
				r.match = (r.match - 1 + len(r.matches)) % len(r.matches)
				r.showMatch(height)
			}
		case msg.Code == tea.KeyBackspace:
			r.query = removeLastRune(r.query)
			r.find()
			r.showMatch(height)
		case msg.Code == tea.KeyPgUp || msg.Code == tea.KeyPgDown:
			return m.handleReviewScrollKey(msg.Code, height)
		case msg.Text != "" && len(r.query)+len(msg.Text) <= 256:
			r.query += workspaceLabel(msg.Text)
			r.find()
			r.showMatch(height)
		}
		return true, nil
	}
	switch key {
	case "esc":
		m.closeReview()
	case "alt+up":
		r.jump(-1, height)
	case "alt+down":
		r.jump(1, height)
	case "f4":
		if r.selected == reviewAllFiles {
			r.selectFile(reviewFilesOnly, height)
		} else {
			r.selectFile(reviewAllFiles, height)
		}
	case "f5":
		return true, m.openReview(r.snap.filter)
	case "alt+left":
		r.selectFile(reviewFilesOnly, height)
	case "alt+right":
		if r.selected < 0 && len(r.snap.files) > 0 {
			r.selectFile(0, height)
		}
	case "alt+z":
		m.resizeReview("f8")
	case "f6", "f7", "f8":
		m.resizeReview(key)
	case "pgup", "pgdown":
		return m.handleReviewScrollKey(msg.Code, height)
	default:
		if matchesShortcut(msg, keys.Find) {
			r.finding, r.query, r.matches = true, "", nil
			return true, nil
		}
		return false, nil
	}
	return true, nil
}

func (m *appModel) handleReviewScrollKey(code rune, height int) (bool, tea.Cmd) {
	if code == tea.KeyPgUp {
		m.review.scroll(-height, height)
	} else {
		m.review.scroll(height, height)
	}
	return true, nil
}

// reviewHeader is also the hit map for clicks on the first panel row.
func (m *appModel) reviewHeader(width int) []string {
	back, closeLabel := "← back  ", "  esc"
	smaller, larger, zoom := "  − F6", "  + F7", "  Full F8"
	if m.reviewColumn() == 0 {
		zoom = "  Split F8"
	}
	if width < 55 {
		back, smaller, larger = "← ", "  − ", " + "
		zoom = strings.TrimSuffix(zoom, " F8")
	}
	if m.width < reviewMinLog+reviewMinPanel {
		smaller, larger, zoom = "", "", ""
	}
	title := "Review changes"
	if f := m.review.snap.filter; f != "" {
		title += " · " + workspaceLabel(f)
	}
	room := max(1, width-ansi.StringWidth(back+smaller+larger+zoom+closeLabel))
	return []string{back, padCells(fitStart(title, room), room), smaller, larger, zoom, closeLabel}
}

func (m *appModel) clickReviewHeader(col int) {
	for i, part := range m.reviewHeader(m.reviewWidth()) {
		col -= ansi.StringWidth(part)
		if col >= 0 {
			continue
		}
		switch i {
		case 0, 5:
			m.closeReview()
		case 2:
			m.resizeReview("f6")
		case 3:
			m.resizeReview("f7")
		case 4:
			m.resizeReview("f8")
		}
		return
	}
}

var reviewToolbar = []string{"Files  ", "↑ Prev  ", "↓ Next  ", "All  "}

func (m *appModel) clickReviewToolbar(col int) {
	r, height := m.review, m.reviewHeight()
	for i, label := range reviewToolbar {
		col -= ansi.StringWidth(label)
		if col >= 0 {
			continue
		}
		switch i {
		case 0:
			r.selectFile(reviewFilesOnly, height)
		case 1:
			r.jump(-1, height)
		case 2:
			r.jump(1, height)
		case 3:
			r.selectFile(reviewAllFiles, height)
		}
		return
	}
}

func (r *reviewPane) toolbar(width int) string {
	if r.finding {
		count := fmt.Sprintf("%d matches", len(r.matches))
		if len(r.matches) > 0 {
			count = fmt.Sprintf("%d/%d", r.match+1, len(r.matches))
		}
		if r.query == "" {
			count = "type to find"
		}
		return ansi.Truncate(styleHeader.Render("Find ")+r.query+"▏  "+styleDim.Render(count+" · enter next · ↑ previous · esc"), width, "…")
	}
	if r.snap.noWorktree {
		return styleDim.Render(ansi.Truncate("F5 refresh", width, "…"))
	}
	var b strings.Builder
	for i, label := range reviewToolbar {
		active := (i == 0 && r.selected == reviewFilesOnly) || (i == 3 && r.selected == reviewAllFiles)
		if active {
			b.WriteString(styleReviewActive.Render(strings.TrimRight(label, " ")) + label[len(strings.TrimRight(label, " ")):])
		} else {
			b.WriteString(styleReviewButton.Render(label))
		}
	}
	room := max(0, width-ansi.StringWidth(strings.Join(reviewToolbar, "")))
	hint := "alt+↑↓ files · F4 files/all · F5 refresh · ctrl+f find"
	if i := r.selected; i >= 0 && i < len(r.snap.files) {
		count := fmt.Sprintf("%d/%d  ", i+1, len(r.snap.files))
		hint = count + fitStart(workspaceLabel(r.snap.files[i].path), max(1, room-ansi.StringWidth(count)))
	}
	return b.String() + styleDim.Render(ansi.Truncate(hint, room, "…"))
}

// panelRows draws the header, toolbar and visible rows, padded to width so the
// divider and anything to its right stay in place.
func (m *appModel) panelRows(width, height int) []string {
	r := m.review
	out := make([]string, 0, height)
	var header strings.Builder
	for i, part := range m.reviewHeader(width) {
		switch i {
		case 1:
			header.WriteString(styleHeader.Render(part))
		case 5:
			header.WriteString(styleDim.Render(part))
		default:
			header.WriteString(styleReviewButton.Render(part))
		}
	}
	out = append(out, ansi.Truncate(header.String(), width, ""))
	if height > 1 {
		out = append(out, r.toolbar(width))
	}
	body := max(0, height-reviewChrome)
	for i := 0; i < body; i++ {
		row := r.offset + i
		if row >= len(r.rows) {
			out = append(out, "")
			continue
		}
		out = append(out, r.highlight(row, ansi.Truncate(r.rows[row], width, "")))
	}
	return out
}

func (r *reviewPane) highlight(row int, line string) string {
	if !r.finding || len(r.matches) == 0 {
		return line
	}
	for i, match := range r.matches {
		if match.row != row {
			continue
		}
		style := "\x1b[4m"
		if i == r.match {
			style = "\x1b[7m"
		}
		width := ansi.StringWidth(line)
		line = ansi.Cut(line, 0, match.from) + style + ansi.Strip(ansi.Cut(line, match.from, match.to)) + "\x1b[0m" + ansi.Cut(line, match.to, width)
	}
	return line
}

func (m *appModel) reviewView(body string) string {
	height := m.viewport.Height()
	x := m.reviewColumn()
	if x == 0 {
		return strings.Join(m.panelRows(m.width, height), "\n")
	}
	if r := m.review; r.dragging {
		x = min(m.width-reviewMinPanel, max(reviewMinLog, r.guide))
	}
	panel := m.panelRows(m.reviewWidth(), height)
	left := strings.Split(body, "\n")
	var out strings.Builder
	for i := 0; i < height; i++ {
		if i > 0 {
			out.WriteByte('\n')
		}
		line := ""
		if i < len(left) {
			line = m.cellWidth.Truncate(left[i], x, "")
		}
		out.WriteString(line + strings.Repeat(" ", max(0, x-m.cellWidth.StringWidth(line))))
		if i == height/2 {
			out.WriteString(styleReviewActive.Render("↔"))
		} else {
			out.WriteString(styleSeparator.Render("│"))
		}
		if i < len(panel) {
			out.WriteString(m.cellWidth.Truncate(panel[i], m.width-x-1, ""))
		}
	}
	return out.String()
}

// reviewPointer reports whether a body cell belongs to the panel or divider.
func (m *appModel) reviewPointer(row, col int) bool {
	if !m.reviewVisible() || row < 0 || row >= m.viewport.Height() {
		return false
	}
	return col >= m.reviewColumn()
}

func (m *appModel) pressReview(row, col int) bool {
	if !m.reviewPointer(row, col) {
		return false
	}
	r := m.review
	x := m.reviewColumn()
	if x > 0 && col == x {
		r.dragging, r.guide = true, col
		return true
	}
	if x > 0 {
		col -= x + 1
	}
	switch {
	case row == 0:
		m.clickReviewHeader(col)
	case row == 1 && !r.finding:
		m.clickReviewToolbar(col)
	case row >= reviewChrome:
		at := r.offset + row - reviewChrome
		height := m.reviewHeight()
		for i, fileRow := range r.fileRows {
			if fileRow != at {
				continue
			}
			if i == r.selected {
				r.selectFile(reviewFilesOnly, height)
				if i < len(r.fileRows) {
					r.offset = max(0, r.fileRows[i]-(row-reviewChrome))
					r.clamp(height)
				}
			} else {
				r.selectFile(i, height)
			}
			break
		}
	}
	return true
}

func (m *appModel) dragReview(col int) bool {
	if m.review == nil || !m.review.dragging {
		return false
	}
	m.review.guide = col
	return true
}

// Reflowing the conversation on every motion event would stall streaming, so
// the divider follows the pointer and the new split is applied on release.
func (m *appModel) releaseReview(col int) bool {
	r := m.review
	if r == nil || !r.dragging {
		return false
	}
	r.dragging = false
	m.setReviewSplit(m.width - col - 1)
	r.width = 0
	m.reflowReview()
	return true
}

func (m *appModel) wheelReview(msg tea.MouseWheelMsg) bool {
	mouse := msg.Mouse()
	if !m.reviewPointer(mouse.Y, mouse.X) {
		return false
	}
	delta := 3
	if mouse.Button == tea.MouseWheelUp {
		delta = -3
	}
	if mouse.Button == tea.MouseWheelUp || mouse.Button == tea.MouseWheelDown {
		m.review.scroll(delta, m.reviewHeight())
	}
	return true
}

// turnChangedFiles decides whether to offer the review shortcut after a turn.
func turnChangedFiles(items []turnItem, changedPaths []string) bool {
	for _, item := range items {
		if item.editApplied {
			return true
		}
	}
	for _, path := range changedPaths {
		if path != "" && path != "." {
			return true
		}
	}
	return false
}

// clickedReviewShortcut is a click on "Review changes" in the footer row.
func (m *appModel) clickedReviewShortcut(row, col int) bool {
	if !m.ready || m.bottomModal || m.approval != nil || m.picker != nil || m.wizard != nil || m.searching || m.inspection != nil {
		return false
	}
	header := m.renderHeaderBar()
	if header == "" || row != m.height-1-lipgloss.Height(m.renderStatusBar()) {
		return false
	}
	plain := ansi.Strip(header)
	for _, label := range []string{reviewShortcut, reviewShortcutShort} {
		if i := strings.Index(plain, label); i >= 0 {
			start := ansi.StringWidth(plain[:i])
			return col >= start && col < start+ansi.StringWidth(label)
		}
	}
	return false
}
