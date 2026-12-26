package tui

import "charm.land/lipgloss/v2"

type terminalStyle struct {
	lipgloss.Style
}

func newTerminalStyle(style lipgloss.Style) terminalStyle {
	return terminalStyle{Style: style}
}

func (s terminalStyle) Render(strs ...string) string {
	// Lip Gloss v2 emits true color from Style.Render; Sprint restores the
	// output-profile filtering that v1 applied during rendering.
	return lipgloss.Sprint(s.Style.Render(strs...))
}

func (s terminalStyle) Width(width int) terminalStyle {
	s.Style = s.Style.Width(width)
	return s
}

// Use terminal palette slots for UI ink so both light and dark profiles keep
// their own contrast. Only literal code has a dedicated background.
var (
	colorPrimary = lipgloss.Color("6")
	colorAccent  = lipgloss.Color("5")
	colorAgent   = colorPrimary
	colorUser    = lipgloss.Color("4")
	colorTool    = colorAccent
	colorError   = lipgloss.Color("1")
	colorDim     = lipgloss.Color("8")
	colorSubtle  = colorDim
	colorText    = lipgloss.Color("#E5EBF6")
	colorAdded   = lipgloss.Color("2")
	colorRemoved = colorError
	colorCodeBg  = lipgloss.Color("#1C2432")
	colorCodeFg  = lipgloss.Color("#F2BD88")
)

var (
	styleUserPrefix = newTerminalStyle(lipgloss.NewStyle().Bold(true).Foreground(colorUser))
	styleAgentName  = newTerminalStyle(lipgloss.NewStyle().Bold(true).Foreground(colorAgent))
	styleTool       = newTerminalStyle(lipgloss.NewStyle().Foreground(colorTool))
	styleError      = newTerminalStyle(lipgloss.NewStyle().Bold(true).Foreground(colorError))
	styleDim        = newTerminalStyle(lipgloss.NewStyle().Foreground(colorDim))

	// The warm accent is shared with the prompt in docs/assets/logo.svg.
	styleLogoAccent = newTerminalStyle(lipgloss.NewStyle().Foreground(lipgloss.Color("#EB6C36")))
	styleHeader     = newTerminalStyle(lipgloss.NewStyle().Bold(true).Foreground(colorPrimary))
	styleBold       = newTerminalStyle(lipgloss.NewStyle().Bold(true))
	styleItalic     = newTerminalStyle(lipgloss.NewStyle().Italic(true))
	styleInlineCode = newTerminalStyle(lipgloss.NewStyle().Foreground(colorCodeFg).Background(colorCodeBg))
	styleCodeBlock  = newTerminalStyle(lipgloss.NewStyle().Foreground(colorText).Background(colorCodeBg))
	styleCodeLang   = newTerminalStyle(lipgloss.NewStyle().Italic(true).Foreground(colorDim))
	styleBlockquote = newTerminalStyle(lipgloss.NewStyle().Italic(true).Foreground(colorDim))
	styleBullet     = newTerminalStyle(lipgloss.NewStyle().Foreground(colorPrimary))

	styleDiffAdded   = newTerminalStyle(lipgloss.NewStyle().Foreground(colorAdded))
	styleDiffRemoved = newTerminalStyle(lipgloss.NewStyle().Foreground(colorRemoved))

	styleInputBox = newTerminalStyle(lipgloss.NewStyle().
			Border(lipgloss.NormalBorder(), true, false).
			BorderForeground(colorSubtle).
			Padding(0, 1))
	styleModal = newTerminalStyle(lipgloss.NewStyle().
			Border(lipgloss.NormalBorder(), true, false).
			BorderForeground(colorPrimary).
			Padding(0, 2))
	styleApprovalModal = newTerminalStyle(lipgloss.NewStyle().
				Border(lipgloss.NormalBorder(), true, false).
				BorderForeground(colorPrimary).
				Padding(0, 1))

	styleHeaderBar      = styleBold
	styleStatusLeft     = styleAgentName
	styleStatusRight    = styleDim
	styleStatusFill     = newTerminalStyle(lipgloss.NewStyle())
	styleSeparator      = newTerminalStyle(lipgloss.NewStyle().Foreground(colorSubtle))
	styleKeyHint        = styleDim
	styleStatusModel    = newTerminalStyle(lipgloss.NewStyle().Bold(true).Foreground(colorAccent))
	styleStatusSub      = styleStatusModel
	styleStatusHookOK   = styleDiffAdded
	styleStatusWarning  = newTerminalStyle(lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("3")))
	styleStatusHookFail = styleError
)
