package security

import (
	"context"
	"regexp"
	"runtime"
	"strings"

	"github.com/spawn08/chronos/engine/tool/builtins"
)

// Decision is the action required before a tool call may execute.
type Decision string

const (
	Auto    Decision = "auto"
	Confirm Decision = "confirm"
	Deny    Decision = "deny"
)

// PermissionChecker resolves argument-aware tool permissions without
// executing the tool.
type PermissionChecker struct {
	policy *Policy
	guard  *Guard
}

// NewPermissionChecker creates a checker rooted at the workspace directory.
func NewPermissionChecker(policy *Policy, root string) *PermissionChecker {
	if policy == nil {
		policy = &Policy{}
	}
	return &PermissionChecker{
		policy: policy,
		guard:  NewGuard(policy, root, nil),
	}
}

// Check returns the permission decision for a tool call. Yolo only promotes
// ordinary write and shell confirmations; hard denials and explicit confirm
// rules always take precedence.
func (c *PermissionChecker) Check(toolName string, args map[string]any, yolo bool) Decision {
	return c.CheckContext(context.Background(), toolName, args, yolo)
}

// CheckContext evaluates file policy against the request-scoped workspace.
func (c *PermissionChecker) CheckContext(ctx context.Context, toolName string, args map[string]any, yolo bool) Decision {
	switch toolName {
	case "file_read", "file_write", "file_edit", "file_list", "file_glob", "file_grep":
		if toolName == "file_edit" {
			toolName = "file_write"
		}
		if err := c.guard.checkFileArgsAtRoot(toolName, args, builtins.WorkspaceRoot(ctx, c.guard.root)); err != nil {
			// Paths outside the roots are not a hard denial when a human can
			// grant the directory: the Guard hook asks at execution time.
			if _, outside := isOutsideRoots(err); !outside || c.policy.directoryApproval() == nil {
				return Deny
			}
		}
	case "shell", "shell_auto":
		if c.guard.checkShellArgs(args, toolName == "shell_auto") != nil {
			return Deny
		}
		command, _ := args["command"].(string)
		analysis := analyzeShellCommand(command)
		confirm := analysis.ambiguous
		for _, segment := range analysis.segments {
			if matchesAnyRegex(c.policy.neverAllow, segment) {
				return Deny
			}
			if runtime.GOOS == "windows" && matchesAnyRegex(c.policy.confirm, segment) {
				confirm = true
			}
		}
		if confirm {
			return Confirm
		}
		if !c.guard.shellCommandAllowed(command) {
			return Confirm
		}
		if matchesAnyRegex(c.policy.confirm, command) {
			return Confirm
		}
		if matchesAnyRegex(c.policy.autoAllow, command) {
			return Auto
		}
	}

	switch toolName {
	case "codebase_map", "codebase_search", "codebase_context", "graph_query", "find_callers",
		"find_implementations", "impact_analysis", "test_map", "co_change",
		"multi_resolution_view", "resolve_symbol",
		"file_read", "file_list", "file_glob", "file_grep", "semantic_search",
		"workspace_info", "update_plan", "exit_plan_mode", "skill",
		// Background shell control acts only on processes the shell tool
		// already approved in this session.
		"list_shells", "await_shell", "kill_shell", "manage_context", "read_artifact", "list_artifacts", "read_history", "search_sessions", "discover_tools", "call_tool", "await_tool", "cancel_tool", "message_tool":
		return Auto
	case "file_write", "shell":
		if yolo {
			return Auto
		}
		return Confirm
	case "shell_auto":
		return Auto
	default:
		return Confirm
	}
}

type shellAnalysis struct {
	segments  []string
	ambiguous bool
}

func analyzeShellCommand(command string) shellAnalysis {
	var segments []string
	start := 0
	quote := rune(0)
	escaped := false
	compound := false
	runes := []rune(command)
	for i, current := range runes {
		if escaped {
			escaped = false
			continue
		}
		if current == '\\' && quote != '\'' {
			escaped = true
			continue
		}
		if quote != 0 {
			if quote == '"' && current == '$' && i+1 < len(runes) && runes[i+1] == '(' {
				compound = true
				if end := matchingParen(runes, i+2); end > i+2 {
					if nested := strings.TrimSpace(string(runes[i+2 : end])); nested != "" {
						segments = append(segments, nested)
					}
				}
			}
			if quote == '"' && current == '`' {
				compound = true
				if end := nextRune(runes, i+1, '`'); end > i+1 {
					segments = append(segments, strings.TrimSpace(string(runes[i+1:end])))
				}
			}
			if current == quote {
				quote = 0
			}
			continue
		}
		if current == '\'' || current == '"' {
			quote = current
			continue
		}
		if current == '`' || current == '\n' || current == '\r' || current == ';' || current == '|' || current == '&' || current == '<' || current == '>' {
			compound = true
			if current == '`' {
				if end := nextRune(runes, i+1, '`'); end > i+1 {
					segments = append(segments, strings.TrimSpace(string(runes[i+1:end])))
				}
			}
			if segment := strings.TrimSpace(string(runes[start:i])); segment != "" {
				segments = append(segments, segment)
			}
			start = i + 1
		}
		if current == '$' && i+1 < len(runes) && runes[i+1] == '(' {
			compound = true
			if end := matchingParen(runes, i+2); end > i+2 {
				if nested := strings.TrimSpace(string(runes[i+2 : end])); nested != "" {
					segments = append(segments, nested)
				}
			}
		}
	}
	if segment := strings.TrimSpace(string(runes[start:])); segment != "" {
		segments = append(segments, segment)
	}
	if len(segments) == 0 {
		segments = []string{strings.TrimSpace(command)}
	}
	interpreterSegments, interpreter := interpretedSegments(command)
	segments = append(segments, interpreterSegments...)
	analysis := shellAnalysis{segments: segments, ambiguous: compound || quote != 0 || escaped || interpreter}
	if runtime.GOOS == "windows" {
		analysis.includeWindowsSyntax(command)
	}
	return analysis
}

func nextRune(value []rune, start int, target rune) int {
	for i := start; i < len(value); i++ {
		if value[i] == target {
			return i
		}
	}
	return -1
}

func matchingParen(command []rune, start int) int {
	depth := 1
	for i := start; i < len(command); i++ {
		switch command[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func interpretedSegments(command string) ([]string, bool) {
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return nil, false
	}
	start := 0
	if filepathBase(fields[0]) == "env" {
		start = 1
		for start < len(fields) && (strings.HasPrefix(fields[start], "-") || strings.Contains(fields[start], "=")) {
			start++
		}
	}
	var payloads []string
	for i := start; i < len(fields); i++ {
		name := filepathBase(fields[i])
		var flags map[string]bool
		switch name {
		case "sh", "bash", "dash", "zsh", "ksh", "fish", "python", "python3":
			flags = map[string]bool{"-c": true}
		case "node":
			flags = map[string]bool{"-e": true, "--eval": true}
		case "ruby", "perl":
			flags = map[string]bool{"-e": true}
		default:
			continue
		}
		for j := i + 1; j < len(fields); j++ {
			if flags[fields[j]] && j+1 < len(fields) {
				if flagAt := strings.Index(command, fields[j]); flagAt >= 0 {
					payload := strings.TrimSpace(command[flagAt+len(fields[j]):])
					if len(payload) >= 2 && (payload[0] == '\'' && payload[len(payload)-1] == '\'' || payload[0] == '"' && payload[len(payload)-1] == '"') {
						payload = payload[1 : len(payload)-1]
					}
					payloads = append(payloads, payload)
				}
				break
			}
		}
		return payloads, true
	}
	return nil, false
}

func filepathBase(path string) string {
	if index := strings.LastIndexAny(path, `/\\`); index >= 0 {
		return path[index+1:]
	}
	return path
}

// RefusesShellCommand reports whether a shell.never_allow rule refuses a
// segment of command. Such a command is refused in every approval mode.
func (p *Policy) RefusesShellCommand(command string) bool {
	if p == nil {
		return false
	}
	for _, segment := range analyzeShellCommand(command).segments {
		if matchesAnyRegex(p.neverAllow, segment) {
			return true
		}
	}
	return false
}

func matchesAnyRegex(patterns []*regexp.Regexp, value string) bool {
	for _, pattern := range patterns {
		if pattern.MatchString(value) {
			return true
		}
	}
	return false
}
