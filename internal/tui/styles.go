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

var (
	colorPrimary  = lipgloss.Color("#FFA46B")
	colorAccent   = lipgloss.Color("#FFB486")
	colorAgent    = lipgloss.Color("#60D9BD")
	colorUser     = lipgloss.Color("#88C8FF")
	colorTool     = lipgloss.Color("#C6A5F5")
	colorError    = lipgloss.Color("#FF818B")
	colorDim      = lipgloss.Color("#99A6BD")
	colorSubtle   = lipgloss.Color("#506079")
	colorText     = lipgloss.Color("#E5EBF6")
	colorAdded    = lipgloss.Color("#60D9BD")
	colorRemoved  = lipgloss.Color("#FF818B")
	colorCodeBg   = lipgloss.Color("#1C2432")
	colorCodeFg   = lipgloss.Color("#F2BD88")
	colorChromeBg = lipgloss.Color("#202538")
)

var (
	styleUserPrefix = newTerminalStyle(lipgloss.NewStyle().Bold(true).Foreground(colorUser))
	styleAgentName  = newTerminalStyle(lipgloss.NewStyle().Bold(true).Foreground(colorAgent))
	styleTool       = newTerminalStyle(lipgloss.NewStyle().Foreground(colorTool))
	styleError      = newTerminalStyle(lipgloss.NewStyle().Bold(true).Foreground(colorError))
	styleDim        = newTerminalStyle(lipgloss.NewStyle().Foreground(colorDim))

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
			Border(lipgloss.RoundedBorder()).
			BorderForeground(colorSubtle).
			Padding(0, 1))
	styleModal = newTerminalStyle(lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(colorPrimary).
			Padding(1, 2))
	styleApprovalModal = newTerminalStyle(lipgloss.NewStyle().
				Border(lipgloss.RoundedBorder()).
				BorderForeground(colorPrimary).
				Padding(0, 1))

	styleHeaderBar = newTerminalStyle(lipgloss.NewStyle().
			Bold(true).
			Foreground(colorText).
			Background(colorChromeBg))
	styleStatusLeft = newTerminalStyle(lipgloss.NewStyle().
			Bold(true).
			Foreground(colorAgent).
			Background(colorChromeBg))
	styleStatusRight = newTerminalStyle(lipgloss.NewStyle().
				Foreground(colorDim).
				Background(colorChromeBg))
	styleStatusFill = newTerminalStyle(lipgloss.NewStyle().
			Background(colorChromeBg))

	styleSeparator = newTerminalStyle(lipgloss.NewStyle().Foreground(colorSubtle))
	styleKeyHint   = newTerminalStyle(lipgloss.NewStyle().Foreground(colorDim))

	styleStatusModel    = newTerminalStyle(lipgloss.NewStyle().Bold(true).Foreground(colorAccent).Background(colorChromeBg))
	styleStatusSub      = newTerminalStyle(lipgloss.NewStyle().Bold(true).Foreground(colorTool).Background(colorChromeBg))
	styleStatusHookOK   = newTerminalStyle(lipgloss.NewStyle().Foreground(colorDim).Background(colorChromeBg))
	styleStatusWarning  = newTerminalStyle(lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#F5C577")).Background(colorChromeBg))
	styleStatusHookFail = newTerminalStyle(lipgloss.NewStyle().Bold(true).Foreground(colorError).Background(colorChromeBg))
)
