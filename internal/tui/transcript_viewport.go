package tui

import (
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// The transcript is already wrapped by the renderer. Keep those rows as the
// selection snapshot and measure only visible rows, not all of scrollback on
// every stream tick. Overlays still use the general-purpose search viewport.
type transcriptViewport struct {
	rows                  []string
	width, height, offset int
}

func (v *transcriptViewport) Width() int       { return v.width }
func (v *transcriptViewport) Height() int      { return v.height }
func (v *transcriptViewport) SetWidth(w int)   { v.width = max(0, w) }
func (v *transcriptViewport) SetHeight(h int)  { v.height = max(0, h); v.SetYOffset(v.offset) }
func (v *transcriptViewport) bottom() int      { return max(0, len(v.rows)-v.height) }
func (v *transcriptViewport) YOffset() int     { return v.offset }
func (v *transcriptViewport) SetYOffset(y int) { v.offset = min(max(y, 0), v.bottom()) }
func (v *transcriptViewport) AtTop() bool      { return v.offset == 0 }
func (v *transcriptViewport) AtBottom() bool   { return v.offset == v.bottom() }
func (v *transcriptViewport) GotoTop()         { v.offset = 0 }
func (v *transcriptViewport) GotoBottom()      { v.offset = v.bottom() }
func (v *transcriptViewport) HalfPageUp()      { v.SetYOffset(v.offset - v.height/2) }
func (v *transcriptViewport) HalfPageDown()    { v.SetYOffset(v.offset + v.height/2) }
func (v *transcriptViewport) ScrollPercent() float64 {
	if v.AtBottom() {
		return 1
	}
	return float64(v.offset) / float64(v.bottom())
}
func (v *transcriptViewport) GetContent() string { return strings.Join(v.rows, "\n") }
func (v *transcriptViewport) SetContentLines(rows []string) {
	v.rows = rows
	v.SetYOffset(v.offset)
}
func (v *transcriptViewport) scrollWheel(msg tea.MouseWheelMsg) {
	if msg.Mod.Contains(tea.ModShift) {
		return
	}
	switch msg.Button {
	case tea.MouseWheelUp:
		v.SetYOffset(v.offset - 3)
	case tea.MouseWheelDown:
		v.SetYOffset(v.offset + 3)
	}
}
func (v *transcriptViewport) View() string {
	if v.width == 0 || v.height == 0 {
		return ""
	}
	var out strings.Builder
	out.Grow(min(v.width, 256) * min(v.height, 100))
	for i := 0; i < v.height; i++ {
		if i != 0 {
			out.WriteByte('\n')
		}
		if row := v.offset + i; row < len(v.rows) {
			out.WriteString(ansi.Truncate(v.rows[row], v.width, ""))
		}
	}
	return out.String()
}
