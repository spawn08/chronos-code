package tui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/x/ansi"

	"github.com/spawn08/chronos-code/internal/orchestrator"
)

const (
	inlinePlanPreviewBytes = 16 << 10
	inlinePlanPreviewLines = 256
)

type activityRenderKey struct {
	content, args, result, failure, plan, editPreview string
	width                                             int
	expanded, editApplied                             bool
	activity                                          activityKind
}

type activityRenderCache struct {
	key      activityRenderKey
	preview  []string
	rendered string
}

func (m *appModel) renderActivityItem(item *turnItem, content string) string {
	key := activityRenderKey{content: item.content, args: item.args, result: item.result, failure: item.failure, plan: item.plan, editPreview: item.editPreview, width: m.viewport.Width(), expanded: m.toolsExpanded, editApplied: item.editApplied, activity: item.activity}
	if cache := item.activityCache; cache != nil && cache.key == key && slices.Equal(cache.preview, item.preview) {
		return cache.rendered
	}
	line := content
	if width := m.viewport.Width(); width > 0 {
		line = ansi.Truncate(content, width, "…")
	}
	if item.editApplied && item.editPreview != "" {
		line += "\n" + m.renderToolExcerpt("edit diff (captured replacement):", item.editPreview)
	}
	if item.plan != "" {
		plan := boundedTextTail(item.plan, inlinePlanPreviewBytes, inlinePlanPreviewLines)
		if len(plan) < len(item.plan) {
			line += "\n" + styleDim.Render("    plan preview · /inspect shows the full plan")
		}
		line += "\n" + indentLines(RenderMarkdownLite(plan, max(1, m.viewport.Width()-4)), "    ")
	}
	if !m.toolsExpanded && len(item.preview) > 0 {
		line += "\n" + m.renderToolPreview(item.preview)
	}
	if m.toolsExpanded && item.activity == activityTool {
		if item.args != "" && (!item.editApplied || item.editPreview == "") {
			line += "\n" + m.renderToolExcerptLimit("arguments:", item.args, expandedExcerptBytes, expandedExcerptLines, false)
		}
		if item.result != "" {
			line += "\n" + m.renderToolExcerptLimit("result:", item.result, expandedExcerptBytes, expandedExcerptLines, false)
		}
		if item.failure != "" {
			label := "error:"
			if orchestrator.IsScopedInstructionsNeeded(item.failure) {
				label = "instruction loading:"
			}
			line += "\n" + m.renderToolExcerpt(label, item.failure)
		}
	}
	line = boundedTextTail(line, maxItemRenderBytes, maxViewportLines)
	item.activityCache = &activityRenderCache{key: key, preview: slices.Clone(item.preview), rendered: line}
	return line
}

// Use a tight stack for activity, leaving a blank line around conversation.
func (m *appModel) renderCollapsedItems(items []turnItem) string {
	var b strings.Builder
	for i := 0; i < len(items); {
		if i > 0 {
			b.WriteByte('\n')
			if items[i-1].kind != turnItemActivity || items[i].kind != turnItemActivity {
				b.WriteByte('\n')
			}
		}
		if items[i].kind != turnItemActivity || items[i].activity != activityTool {
			b.WriteString(m.renderOneItem(&items[i]))
			i++
			continue
		}
		j := i + 1
		for j < len(items) && items[j].kind == turnItemActivity && items[j].activity == activityTool {
			j++
		}
		b.WriteString(m.renderActivityRun(items[i:j]))
		i = j
	}
	return b.String()
}

func (m *appModel) renderActivityRun(run []turnItem) string {
	if len(run) == 1 {
		return m.renderOneItem(&run[0])
	}
	var b strings.Builder
	width := m.viewport.Width()
	label := styleTool.Render("  ▸ ") + styleBold.Render(fmt.Sprintf("%d tool calls", len(run)))
	// Show what the batch did, not three repeated help commands. Keep the
	// original count and all individual rows available in expanded view.
	counts := map[string]int{}
	for _, item := range run {
		switch item.toolName {
		case "file_read", "file_list":
			counts["read"]++
		case "file_grep", "file_glob", "codebase_search":
			counts["search"]++
		case "file_write", "file_edit", "apply_patch":
			counts["edit"]++
		case "shell", "shell_auto":
			counts["command"]++
		}
	}
	var details []string
	for _, name := range []string{"read", "search", "edit", "command"} {
		n := counts[name]
		if n == 0 {
			continue
		}
		if n > 1 {
			if name == "search" {
				name += "es"
			} else {
				name += "s"
			}
		}
		details = append(details, fmt.Sprintf("%d %s", n, name))
	}
	if summary := strings.Join(details, ", "); summary != "" && ansi.StringWidth(label)+len(summary)+20 <= width {
		label += styleDim.Render(" · " + summary)
	}
	for _, hint := range []string{"ctrl+o expand", "/inspect"} {
		if width > 0 && ansi.StringWidth(label)+3+len(hint) > width {
			break
		}
		label += styleDim.Render(" · " + hint)
	}
	b.WriteString(truncateToWidth(label, width))
	for i := range run {
		item := &run[i]
		if i == len(run)-1 || item.plan != "" || (item.editApplied && item.editPreview != "") || activityNeedsPeek(item.content) {
			b.WriteByte('\n')
			b.WriteString(m.renderOneItem(item))
		}
	}
	return b.String()
}

func activityNeedsPeek(content string) bool {
	for _, state := range []string{"· running", "· working", "· writing", "· failed", "· not run", "· deferred"} {
		if strings.Contains(content, state) {
			return true
		}
	}
	return false
}
