package tui

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/spawn08/chronos-code/internal/security"
)

var toolJobID = regexp.MustCompile(`^run-[A-Za-z0-9]+$`)
var shellJobID = regexp.MustCompile(`^sh-[A-Za-z0-9]+$`)

const jobsUsage = "/jobs · /jobs output <id> · /jobs stop <id> · /jobs send <run-id> <message>"

type jobsSnapshotMsg struct {
	pending *inspectionOverlay
	content string
}

// Keep the running turn, its cancellation and the input queue untouched. Tool
// hooks can prompt for approval, so run them off the Bubble Tea update loop.
func (m *appModel) openJobs(arg string) tea.Cmd {
	fields := strings.Fields(arg)
	name := "list_shells"
	args := map[string]any{}
	switch {
	case arg == "" || arg == "list":
	case len(fields) == 2 && (fields[0] == "output" || fields[0] == "stop") && toolJobID.MatchString(fields[1]):
		name = "await_tool"
		if fields[0] == "stop" {
			name = "cancel_tool"
		}
		args["tool_run_id"] = fields[1]
		args["timeout_ms"] = 0
	case len(fields) >= 3 && fields[0] == "send" && toolJobID.MatchString(fields[1]):
		_, message, _ := strings.Cut(arg, fields[1])
		name = "message_tool"
		args["tool_run_id"], args["message"] = fields[1], strings.TrimSpace(message)
	case shellJobID.MatchString(arg):
		args["shell_id"] = arg
	case len(fields) == 2 && (fields[0] == "output" || fields[0] == "stop") && shellJobID.MatchString(fields[1]):
		args["shell_id"] = fields[1]
		if fields[0] == "stop" {
			name = "kill_shell"
		}
	default:
		m.openInspection("Session jobs", "Usage: "+jobsUsage)
		return nil
	}
	m.openInspection("Session jobs", "Loading…")
	pending, ctx, orch := m.inspection, m.ctx, m.orch
	list := len(args) == 0
	var agents string
	if list {
		if active := m.operational.ActiveSpecialists; len(active) > 0 {
			agents = "Active specialists: " + jobLabel(renderSpecialists(active)) + "\n"
		}
		if m.pendingSubagents > 0 {
			agents += fmt.Sprintf("Pending subagents: %d %s\n", m.pendingSubagents, jobLabel(strings.Join(m.activeSpecialists(nil), ", ")))
		}
	}
	return func() tea.Msg {
		result, err := orch.ExecuteTool(ctx, name, args)
		if id, ok := args["tool_run_id"].(string); ok {
			return jobsSnapshotMsg{pending, renderToolJob(id, result, err)}
		}
		if list && orch != nil {
			for _, line := range orch.RunningTools(ctx) {
				agents += jobLabel(line) + "\n"
			}
		}
		return jobsSnapshotMsg{pending, agents + renderShellJobs(result, err, name == "kill_shell")}
	}
}

func renderShellJobs(result any, err error, stop bool) string {
	if err != nil {
		return "Shell jobs: " + jobLabel(err.Error())
	}
	values, _ := result.(map[string]any)
	if stop {
		id, _ := values["shell_id"].(string)
		if values["status"] != "exited" || values["killed"] != true {
			return "Stop not confirmed. Check /jobs again."
		}
		return "Stopped " + jobLabel(id) + "\n" + jobOutput(values)
	}
	jobs, ok := values["jobs"].([]security.ShellSnapshot)
	if !ok {
		return "Shell jobs unavailable: unexpected list_shells response."
	}
	if len(jobs) == 0 {
		return "No background shells in this session."
	}
	slices.SortStableFunc(jobs, func(a, b security.ShellSnapshot) int {
		return b.StartedAt.Compare(a.StartedAt)
	})
	var b strings.Builder
	b.WriteString(jobsUsage + "\n\n")
	for _, job := range jobs {
		elapsed, state := time.Since(job.StartedAt), "running"
		if job.Exited {
			elapsed, state = job.CompletedAt.Sub(job.StartedAt), fmt.Sprintf("exited %d", job.ExitCode)
		}
		fmt.Fprintf(&b, "%s  %s · %s  %s\n", jobLabel(job.ID), state, elapsed.Round(time.Second), jobLabel(job.Command))
	}
	if _, ok := values["output"]; ok {
		total, _ := values["output_bytes"].(int)
		fmt.Fprintf(&b, "\nRecent output (%d bytes total):\n%s", total, jobOutput(values))
	}
	return b.String()
}

func jobLabel(s string) string {
	if len(s) > 1024 {
		s = s[:1024] + "…"
	}
	return ansi.Truncate(workspaceLabel(strings.Join(strings.Fields(s), " ")), 160, "…")
}

func jobOutput(values map[string]any) string {
	text, _ := values["output"].(string)
	text = strings.TrimRight(text, "\r\n")
	tail := boundedTextTail(text, 8<<10, 80)
	lines := strings.Split(tail, "\n")
	for i, line := range lines {
		lines[i] = workspaceLabel(strings.ReplaceAll(line, "\t", "    "))
	}
	output := strings.Join(lines, "\n")
	if len(tail) < len(text) || values["output_truncated"] == true {
		return "[earlier output omitted]\n" + output
	}
	if output == "" {
		return "(no output)"
	}
	return output
}

// Show only the result, never the saved invocation arguments or internal IDs.
func renderToolJob(id string, result any, err error) string {
	if err != nil {
		return jobLabel(err.Error())
	}
	receipt, ok := result.(map[string]any)
	if !ok || receipt["tool_run_id"] != id {
		return "No matching run receipt."
	}
	if receipt["status"] == "message_queued" {
		return id + " · message queued for the next tool boundary"
	}
	text := fmt.Sprintf("%s · %v · %v", id, receipt["tool"], receipt["status"])
	if failure, ok := receipt["error"].(string); ok {
		text += " · " + failure
	}
	text = jobLabel(text)
	report := receipt["result"]
	if nested, ok := report.(map[string]any); ok && receipt["tool"] == "spawn_subagent" {
		report = nested["result"]
	}
	if report != nil {
		text += "\n" + jobOutput(map[string]any{"output": inspectionValue(report)})
	}
	return text
}
