package tui

import (
	"context"
	"fmt"
	"github.com/charmbracelet/x/ansi"
	"strings"
	"sync"

	tea "charm.land/bubbletea/v2"
	"github.com/spawn08/chronos/storage"

	"github.com/spawn08/chronos-code/internal/orchestrator"
	"github.com/spawn08/chronos-code/internal/security"
)

// approvalRequestMsg asks the running Program to show a permission modal for
// a tool call. It is sent from the agent's tool-execution goroutine (see
// approvalBridge below), never from the Update loop itself, so the
// modal's answer must come back over resp rather than a direct return value.
type approvalRequestMsg struct {
	toolName string
	args     map[string]any
	resp     chan approvalDecision
	ctx      context.Context
	question *questionDialog
}

type approvalDecision struct {
	allow  bool
	always bool
	all    bool
}

type approvalCache struct {
	mu       sync.Mutex
	tools    map[string]bool
	sessions map[string]bool
}

func newApprovalCache() *approvalCache {
	return &approvalCache{tools: make(map[string]bool), sessions: make(map[string]bool)}
}

func approvalKey(sessionID, toolName string) string { return sessionID + "\x00" + toolName }

func (c *approvalCache) allowed(sessionID, toolName string) bool {
	if toolName == "memory_write" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sessions[sessionID] || c.tools[approvalKey(sessionID, toolName)]
}

func (c *approvalCache) remember(sessionID, toolName string, decision approvalDecision) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if decision.all {
		c.sessions[sessionID] = true
	} else if decision.always {
		c.tools[approvalKey(sessionID, toolName)] = true
	}
}

// approvalBridge serves tool and plan approvals through one modal queue and
// one decision cache, so approving a plan with auto-accepted edits also
// approves later file_write calls in that session.
type approvalBridge struct {
	p          *tea.Program
	cache      *approvalCache
	promptGate chan struct{}
}

func newApprovalBridge(p *tea.Program) *approvalBridge {
	return &approvalBridge{p: p, cache: newApprovalCache(), promptGate: make(chan struct{}, 1)}
}

func (b *approvalBridge) toolApproval(ctx context.Context, toolName string, args map[string]any) (bool, error) {
	sessionID := storage.SessionFromContext(ctx)
	if b.cache.allowed(sessionID, toolName) {
		return true, nil
	}
	// Concurrent subagents may request tools simultaneously. Serialize human
	// prompts so one modal cannot overwrite another, then re-check the cache
	// because an earlier "all session" decision may have approved this call.
	if err := b.acquire(ctx); err != nil {
		return false, err
	}
	defer b.release()
	if b.cache.allowed(sessionID, toolName) {
		return true, nil
	}
	dec, err := b.ask(ctx, toolName, args)
	if err != nil {
		return false, err
	}
	if dec.allow {
		b.cache.remember(sessionID, toolName, dec)
	}
	return dec.allow, nil
}

// planApproval shows the plan review modal: y approves, a approves and
// auto-accepts edits for the session, n keeps planning.
func (b *approvalBridge) planApproval(ctx context.Context, plan string) (bool, error) {
	if err := b.acquire(ctx); err != nil {
		return false, err
	}
	defer b.release()
	dec, err := b.ask(ctx, orchestrator.ExitPlanModeToolName, map[string]any{"plan": plan})
	if err != nil {
		return false, err
	}
	if dec.allow && (dec.always || dec.all) {
		b.cache.remember(storage.SessionFromContext(ctx), "file_write", approvalDecision{allow: true, always: true})
	}
	return dec.allow, nil
}

// directoryAccessToolName labels directory-access requests in the approval
// modal; it is not a real tool.
const directoryAccessToolName = "directory_access"

// directoryApproval asks the user whether the session may access dir, which
// lies outside the workspace policy roots. It is never cached here: the
// security policy records the grant, so the same directory is not asked
// about again.
func (b *approvalBridge) directoryApproval(ctx context.Context, dir, target string, access security.DirectoryAccess) (bool, error) {
	if err := b.acquire(ctx); err != nil {
		return false, err
	}
	defer b.release()
	dec, err := b.ask(ctx, directoryAccessToolName, map[string]any{
		"directory": dir,
		"path":      target,
		"access":    string(access),
	})
	if err != nil {
		return false, err
	}
	return dec.allow, nil
}

func (b *approvalBridge) ask(ctx context.Context, toolName string, args map[string]any) (approvalDecision, error) {
	resp := make(chan approvalDecision, 1)
	b.p.Send(approvalRequestMsg{toolName: toolName, args: args, resp: resp, ctx: ctx})
	select {
	case dec := <-resp:
		return dec, nil
	case <-ctx.Done():
		b.p.Send(approvalClosedMsg{resp: resp})
		return approvalDecision{}, ctx.Err()
	}
}

// All human prompts share a cancellable gate, including concurrent subagents.
func (b *approvalBridge) acquire(ctx context.Context) error {
	select {
	case b.promptGate <- struct{}{}:
		if err := ctx.Err(); err != nil {
			b.release()
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (b *approvalBridge) release() { <-b.promptGate }

type approvalClosedMsg struct{ resp chan approvalDecision }

// Notes outlive the session. Never abbreviate the replacement to a digest
// or inherit a general session grant for a durable change.
func (m *appModel) noteApproval() string {
	a := m.approval
	scope, _ := a.args["scope"].(string)
	text, _ := a.args["markdown"].(string)
	action := "Replace"
	if strings.TrimSpace(text) == "" {
		action = "Clear"
		text = "(empty note; earlier revisions retained)"
	}
	width := max(1, m.width-6)
	heading := fmt.Sprintf("%s %s memory · revision %v", action, workspaceLabel(scope), a.args["revision"])
	lines := strings.Split(ansi.Hardwrap(strings.ReplaceAll(ansi.Strip(text), "\t", "    "), width, true), "\n")
	page := m.approvalDetailBudget()
	a.noteOffset = min(a.noteOffset, (len(lines)-1)/page*page)
	end := min(len(lines), a.noteOffset+page)
	controls := "y save once  n deny"
	if len(lines) > page {
		controls += fmt.Sprintf("  ↑↓ %d–%d/%d", a.noteOffset+1, end, len(lines))
	}
	return styleApprovalModal.Width(max(1, m.width)).Render(styleHeader.Render(ansi.Truncate(heading, width, "…")) + "\n" + strings.Join(lines[a.noteOffset:end], "\n") + "\n" + styleDim.Render(ansi.Truncate(controls, width, "…")))
}
