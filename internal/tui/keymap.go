package tui

import (
	"strings"
	"unicode"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
)

// keyMap declares the interactive REPL's top-level key bindings — the ones
// intercepted before falling through to the input textarea's own bindings
// (see textarea.DefaultKeyMap, which otherwise treats "enter" as
// insert-newline and "up"/"down" as line navigation).
type keyMap struct {
	Submit         key.Binding
	HistoryPrev    key.Binding
	HistoryNext    key.Binding
	Find           key.Binding
	ReverseSearch  key.Binding
	Quit           key.Binding
	AgentPicker    key.Binding
	ModelPicker    key.Binding
	LoginWizard    key.Binding
	CommandPalette key.Binding
	CopyLast       key.Binding
	CopyCode       key.Binding
	ToggleTools    key.Binding
	Paste          key.Binding
}

var keys = keyMap{
	Submit:         key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "send message")),
	HistoryPrev:    key.NewBinding(key.WithKeys("up"), key.WithHelp("↑", "previous message")),
	HistoryNext:    key.NewBinding(key.WithKeys("down"), key.WithHelp("↓", "next message")),
	Find:           key.NewBinding(key.WithKeys("ctrl+f"), key.WithHelp("ctrl+f", "find in transcript")),
	ReverseSearch:  key.NewBinding(key.WithKeys("ctrl+r"), key.WithHelp("ctrl+r", "search history")),
	Quit:           key.NewBinding(key.WithKeys("ctrl+c"), key.WithHelp("ctrl+c", "quit")),
	AgentPicker:    key.NewBinding(key.WithKeys("ctrl+a"), key.WithHelp("ctrl+a", "agent picker")),
	ModelPicker:    key.NewBinding(key.WithKeys("ctrl+m"), key.WithHelp("ctrl+m", "model picker")),
	LoginWizard:    key.NewBinding(key.WithKeys("ctrl+l"), key.WithHelp("ctrl+l", "login")),
	CommandPalette: key.NewBinding(key.WithKeys("ctrl+/", "ctrl+p"), key.WithHelp("ctrl+/", "command palette")),
	CopyLast:       key.NewBinding(key.WithKeys("ctrl+y", "ctrl+shift+c"), key.WithHelp("ctrl+y", "copy current response")),
	CopyCode:       key.NewBinding(key.WithKeys("ctrl+shift+x"), key.WithHelp("ctrl+shift+x", "copy last code block")),
	ToggleTools:    key.NewBinding(key.WithKeys("ctrl+o"), key.WithHelp("ctrl+o", "expand or collapse tool calls")),
	Paste:          key.NewBinding(key.WithKeys("ctrl+v"), key.WithHelp("ctrl+v", "paste from clipboard")),
}

func matchesShortcut(msg tea.KeyPressMsg, binding key.Binding) bool {
	// xterm can report the shifted letter while Kitty reports its base code.
	if msg.Mod.Contains(tea.ModCtrl) {
		msg.Code = unicode.ToLower(msg.Code)
	}
	return key.Matches(msg, binding)
}

func immediateUICommand(line string) bool {
	if isWorkspaceDiffRequest(line) {
		return true
	}
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return false
	}
	switch strings.ToLower(fields[0]) {
	case "/copy", "/preview", "/mouse", "/perf", "/help", "/h", "/quit", "/exit", "/q", "/inspect", "/diff", "/jobs":
		return true
	case "/session":
		return len(fields) == 2 && strings.EqualFold(fields[1], "list")
	}
	return false
}

const helpText = `You are talking to Chronos Code (primary). Specialists run as subagents unless you @mention or /agent switch.

Commands:
  /agents            List all agents (* active, primary marked)
  /agent <id>        Switch to a specialist (or back to chronos-code)
  /model [name]      Show or switch the active model
  /think [level]     Show or set native thinking (auto|off|low|medium|high|xhigh|max)
  /login [provider]  Sign in (Claude Code / Codex / API key / enterprise OAuth)
  /logout <provider> Remove provider authentication
  /whoami [provider] Show authentication status
  /context           Show model context and usage
  /usage             Show tokens, cost, calls and prompt cache reuse
  /stream            Toggle streaming on/off
  /session           Show current session and recent history
  /session list      Search sessions; Enter resumes, Tab inspects metadata
  /inspect [context|changes|operational]
                     Browse full tool inputs/results and captured edits; Esc closes
  /diff [path]       Review workspace changes (or type "show diff")
  /bg <command>      Start a workspace command in the background
  /jobs              List session shells and active subagents, even while busy
  /jobs output <id>  Preview shell output or collect a background report
  /jobs send <id> <message>  Queue guidance for a running specialist
  /jobs stop <id>    Request cancellation by full shell or run ID
  /status            Show immutable operational state and VCS changes
  /task retry|resume Continue an eligible stopped task without replaying its request
  /resume [id]       Resume the latest (or given) session
  /compact           Summarize session history and reset the token budget
  /rewind            Undo the last file_write (alias: /undo)
  /plan [on|off]     Plan mode: plan read-only, approve, then implement
  /ppd <task>        Run a task as a rolling plan, verifying each step
  /learn             List pending learning suggestions
  /learn accept <id> Apply a pending suggestion (next start)
  /learn reject <id> Discard a pending suggestion
  /sandbox           Show OS sandbox helper status
  /memory            View user and project notes; legacy for older records
  /skills            List discovered skills and winning sources
  /mcp               List discovered MCP servers and connection status
  /mcp connect <name>
                     Approve and connect a discovered MCP server for this session
  /<skill> <task>    Run a task with an explicitly selected skill
  /subagent [--fork] <name> <task>
                     Run a specialist; --fork shares recent chat text
  /subagent {JSON}   Run a dynamic subagent (task, system_prompt, tools)
  /budget            Show token budget status
  /workspace         Show detected workspace info
  /add-dir [path] [read]
                     Allow a directory outside the workspace for this session
                     (read/write by default); no path lists approved ones
  /copy              Copy the current response (live text while running)
  /copy last         Copy the last completed assistant response
  /copy visible      Copy the currently visible transcript
  /copy all          Copy the full conversation transcript
  /copy code [n]     Copy the last (or nth) fenced code block
  /preview <target>  Open a workspace file[:line] or an HTTP(S) address
  /preview           Close the document preview
  /mouse             Opt out of wheel scrolling so unshifted drag-select works
  /clear             Start a new session and clear the screen
  /perf              Show frame timing stats (p50/p95/p99)
  /quit              Exit

  @<agent> <msg>     Send message to a specific agent
  @<path>            Select a bounded excerpt; receipt shows inclusion/omission
  !<cmd>             Run a local shell command in the workspace (output in chat)

Keys:
  Inspection         up/down/pgup/pgdown scroll; left/right select; ctrl+y copy
  esc                Return to live output, close a dialog, or interrupt a running turn
  F5                 Review changes; again to refresh (works mid-turn, keeps your draft)
  Review panel       click a file to expand; alt+↑/↓ files; F4 files/all; ctrl+f find
                     F6/F7 shrink/grow, F8 full width or split, drag the ↔ divider, esc close
  ctrl+p             Search commands by name or description; Tab edits before running
  enter              Send; while running, add to the running task
  Local controls     /copy, /mouse, /help, /perf and /quit run immediately
  alt+enter          Queue a follow-up to run after the current turn
  ctrl+c             Stop the running turn (queued input still runs); quit when idle
  ctrl+j             Insert newline
  up / down          Select completion, otherwise recall message history
  ctrl+r             Search message history
  ctrl+f             Find in transcript; enter next, ↑ previous, esc close
  ctrl+y, ctrl+shift+c Copy the current response (visible output if none)
  ctrl+shift+x       Copy the last fenced code block from the reply
  ctrl+o             Expand or collapse tool inputs, results, and edit previews
  tab                Complete the selected slash command, /model, agent, or @file
  mouse wheel        Scroll conversation history
  pgup / pgdown      Scroll conversation history
  ctrl+up / ctrl+down Scroll half a page
  ctrl+home / ctrl+end Jump to top / resume live output
  drag               Select transcript text; release to copy
  double-click       Copy the word or path under the pointer
  shift+drag         Use terminal-native selection where supported
  /mouse             Toggle capture for terminal-native selection
  cmd+c               Copy selected text with the terminal
  cmd+v, ctrl+v      Native clipboard paste; multiline stays in the composer
  permission: y       Allow this call once
  permission: a       Always allow this tool in the current session
  permission: A       Allow all policy-approved tools in the current session
  ctrl+a             Agent picker
  ctrl+m             Model picker (assigns a model to the current agent)
  ctrl+l             Login (Claude Code, Codex subscription, API key, enterprise OAuth)
  ctrl+/             Command palette
  ctrl+c             Interrupt active work; quit while idle`
