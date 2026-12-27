package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spawn08/chronos/engine/hooks"
	"github.com/spawn08/chronos/engine/model"
	"github.com/spawn08/chronos/engine/tool"
	"github.com/spawn08/chronos/storage"

	"github.com/spawn08/chronos-code/internal/config"
	"github.com/spawn08/chronos-code/internal/learning"
	"github.com/spawn08/chronos-code/internal/mcpdiscover"
	"github.com/spawn08/chronos-code/internal/projectdocs"
	"github.com/spawn08/chronos-code/internal/router"
	"github.com/spawn08/chronos-code/internal/security"
)

const planModePrompt = "PLAN MODE is on. Investigate with read-only tools, then write a concise numbered implementation plan. Do not call file_write, shell, or any mutating tool. When the plan is ready, call exit_plan_mode with the full plan to request approval; once approved, implementation starts automatically in the next turn. If the request is only a question, answer it without calling exit_plan_mode."

type fileCheckpoint struct {
	Path      string
	Prev      []byte `json:"-"`
	Existed   bool
	ID        string
	SessionID string
	Abs       string
	Snapshot  string
	Journal   string `json:"-"`
	State     string
	PrevHash  string
	PostHash  string
	PrevMode  os.FileMode
	PostMode  os.FileMode
}

type sessionUXHook struct {
	orchestrator *Orchestrator
}

func (h sessionUXHook) Before(ctx context.Context, evt *hooks.Event) error {
	if evt == nil || evt.Type != hooks.EventToolCallBefore || h.orchestrator == nil {
		return nil
	}
	if _, constrained := tool.EffectGrantFromContext(ctx); !constrained && h.orchestrator.PlanMode() && mutatingTool(evt.Name) {
		return fmt.Errorf("plan mode: %s is blocked until /plan off", evt.Name)
	}
	if err := authorizeSessionEffect(ctx, evt.Name); err != nil {
		return err
	}
	if evt.Name == "file_write" {
		return h.orchestrator.prepareWrite(evt.Input, h.editSession(ctx))
	}
	return nil
}

func authorizeSessionEffect(ctx context.Context, name string) error {
	var effects []tool.Effect
	switch {
	case name == "file_write" || name == "file_edit":
		if tool.IsScratchWorkspace(ctx) {
			effects = []tool.Effect{tool.EffectScratchWrite}
		} else {
			effects = []tool.Effect{tool.EffectDeliveryWrite}
		}
	case name == "shell" || name == "shell_auto":
		effects = []tool.Effect{tool.EffectProcessExecution}
	case strings.HasPrefix(name, runtimeMCPToolNamePrefix):
		effects = []tool.Effect{tool.EffectNetwork, tool.EffectExternalMutation}
	default:
		return nil
	}
	if err := tool.RequireEffects(ctx, effects...); err != nil {
		return fmt.Errorf("plan mode: %s is blocked: %w", name, err)
	}
	return nil
}

func (h sessionUXHook) After(ctx context.Context, evt *hooks.Event) error {
	if evt == nil || evt.Type != hooks.EventToolCallAfter || h.orchestrator == nil {
		return nil
	}
	if evt.Name == "file_write" {
		if evt.Error != nil {
			h.orchestrator.discardWrite(evt.Input, h.editSession(ctx))
			return nil // Preserve the original tool error, including partial writes.
		}
		if err := h.orchestrator.finishWrite(evt.Input, h.editSession(ctx)); err != nil {
			// The runtime currently ignores after-hook errors, so also surface it.
			slog.Warn("write succeeded but checkpoint could not be committed", "error", err)
			return err
		}
	}
	return nil
}

func (h sessionUXHook) editSession(ctx context.Context) string {
	if id := storage.SessionFromContext(ctx); id != "" {
		return id
	}
	return h.orchestrator.CurrentSessionID()
}

func mutatingTool(name string) bool {
	if strings.HasPrefix(name, runtimeMCPToolNamePrefix) {
		return true
	}
	switch name {
	case "file_write", "file_edit", "shell", "shell_auto":
		return true
	default:
		return false
	}
}

func (o *Orchestrator) recordRoute(classification router.Classification, agentID string) {
	if o == nil {
		return
	}
	o.lastExecMu.Lock()
	o.lastExecRoute = classification
	o.lastExecAgent = agentID
	o.lastExecMu.Unlock()
}

func (o *Orchestrator) LastRouteStatus() string {
	if o == nil {
		return "route:—"
	}
	o.lastExecMu.Lock()
	defer o.lastExecMu.Unlock()
	if o.lastExecRoute.Complexity == "" {
		return "route:—"
	}
	return fmt.Sprintf("route:%s/%s", o.lastExecRoute.Complexity, o.lastExecRoute.Kind)
}

func (o *Orchestrator) PlanMode() bool {
	return o != nil && o.planMode.Load()
}

func (o *Orchestrator) SetPlanMode(enabled bool) {
	if o != nil {
		o.planMode.Store(enabled)
	}
}

func (o *Orchestrator) ResumeSession(ctx context.Context, sessionID string) (string, error) {
	if o == nil || o.sessionMgr == nil {
		return "", fmt.Errorf("session manager unavailable")
	}
	agentID := o.active
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		latest, err := o.latestPriorSession(ctx, agentID)
		if err != nil {
			return "", fmt.Errorf("find latest session: %w", err)
		}
		if latest == nil {
			return "", fmt.Errorf("no prior session to resume")
		}
		sessionID = latest.ID
	}
	if err := o.sessionMgr.Ensure(ctx, sessionID, agentID); err != nil {
		return "", fmt.Errorf("resume session %s: %w", sessionID, err)
	}
	if err := o.restoreSessionUsage(ctx, sessionID); err != nil {
		return "", fmt.Errorf("resume session %s accounting: %w", sessionID, err)
	}
	o.sessionMu.Lock()
	o.sessions[agentID] = sessionID
	o.sessionMu.Unlock()
	return sessionID, nil
}

// SessionHistory reads visible messages from the original ledger. Summary
// checkpoints only change model context; the transcript keeps earlier messages.
func (o *Orchestrator) SessionHistory(ctx context.Context, sessionID string) ([]model.Message, error) {
	if o == nil || o.store == nil {
		return nil, fmt.Errorf("session storage unavailable")
	}
	events, err := o.store.ListEvents(ctx, sessionID, 0)
	if err != nil {
		return nil, fmt.Errorf("load session %s history: %w", sessionID, err)
	}
	var messages []model.Message
	for _, event := range events {
		if event == nil || event.Type != "chat_message" {
			continue
		}
		data, err := json.Marshal(event.Payload)
		if err != nil {
			return nil, fmt.Errorf("decode session %s message: %w", sessionID, err)
		}
		var message struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		}
		if err := json.Unmarshal(data, &message); err != nil {
			return nil, fmt.Errorf("decode session %s message: %w", sessionID, err)
		}
		if (message.Role == model.RoleUser || message.Role == model.RoleAssistant) && strings.TrimSpace(message.Content) != "" {
			messages = append(messages, model.Message{Role: message.Role, Content: message.Content})
		}
	}
	return messages, nil
}

// A fresh startup creates an empty current session, which may be the newest
// row. Bare /resume must pick a previous conversation rather than that row.
func (o *Orchestrator) latestPriorSession(ctx context.Context, agentID string) (*storage.Session, error) {
	const pageSize = 20
	for offset := 0; ; offset += pageSize {
		sessions, err := o.sessionMgr.List(ctx, agentID, pageSize, offset)
		if err != nil {
			return nil, err
		}
		for _, candidate := range sessions {
			if candidate.ID == o.sessionID(agentID) {
				continue
			}
			events, err := o.store.ListEvents(ctx, candidate.ID, 0)
			if err != nil {
				return nil, fmt.Errorf("load session %s events: %w", candidate.ID, err)
			}
			if len(events) > 0 {
				return candidate, nil
			}
		}
		if len(sessions) < pageSize {
			return nil, nil
		}
	}
}

func (o *Orchestrator) StartupHints(ctx context.Context) string {
	if o == nil {
		return ""
	}
	var parts []string
	if o.sessionMgr != nil {
		if latest, err := o.latestPriorSession(ctx, o.active); err == nil && latest != nil {
			parts = append(parts, "/resume continues "+shortSessionID(latest.ID))
		}
	}
	waiting := map[string]bool{}
	for _, status := range o.MCPStatuses() {
		if status.State == mcpdiscover.StateApprovalRequired {
			waiting[status.Name] = true
		}
	}
	if len(waiting) > 0 {
		parts = append(parts, fmt.Sprintf("%d MCP server(s) need approval · /mcp", len(waiting)))
	}
	if store := o.suggestionStore(); store != nil {
		if pending, err := store.List(); err == nil && len(pending) > 0 {
			parts = append(parts, fmt.Sprintf("%d learning suggestion(s) · /learn", len(pending)))
		}
	}
	return strings.Join(parts, " · ")
}

func (o *Orchestrator) GraphStatus(ctx context.Context) string {
	if o == nil || o.graphStore == nil {
		return "graph: unavailable (T0 tools disabled)"
	}
	stats, err := o.graphStore.Stats(ctx)
	if err != nil {
		return "graph: " + err.Error()
	}
	return fmt.Sprintf("graph: %d files · %d symbols · %d edges · prefer codebase_search before file_read", stats.Files, stats.Symbols, stats.Edges)
}

func (o *Orchestrator) ProjectInstructionFiles() []string {
	if o == nil || o.cfg == nil {
		return nil
	}
	root := o.cfg.Workspace.Root
	if root == "" {
		return nil
	}
	bundle, err := projectdocs.Load(root, root)
	if err != nil || bundle == nil {
		return nil
	}
	names := make([]string, 0, len(bundle.Docs))
	for _, doc := range bundle.Docs {
		names = append(names, doc.RelPath)
	}
	return names
}

func (o *Orchestrator) SandboxStatus() string {
	root := ""
	if o != nil && o.cfg != nil {
		root = o.cfg.Workspace.Root
	}
	if root == "" {
		root = "."
	}
	if o == nil || o.cfg == nil || o.cfg.Server.DeliverySandbox.Image == "" {
		return "sandbox: unattended container not configured; legacy shell uses approval"
	}
	profile := o.cfg.Server.DeliverySandbox
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	sandbox, err := security.NewContainerShellSandbox(ctx, root, security.SandboxPolicy{Image: profile.Image, SocketPath: profile.SocketPath, AllowNetwork: profile.AllowNetwork})
	if err != nil {
		return "sandbox: unattended container unavailable (" + err.Error() + ")"
	}
	_ = sandbox.Close()
	return "sandbox: pinned unattended container ready; legacy shell uses approval"
}

func (o *Orchestrator) ListPendingSuggestions() ([]*learning.Suggestion, error) {
	store := o.suggestionStore()
	if store == nil {
		return nil, fmt.Errorf("learning store unavailable")
	}
	return store.List()
}

func (o *Orchestrator) AcceptSuggestion(id string) error {
	store := o.suggestionStore()
	if store == nil {
		return fmt.Errorf("learning store unavailable")
	}
	return store.Accept(id)
}

func (o *Orchestrator) RejectSuggestion(id string) error {
	store := o.suggestionStore()
	if store == nil {
		return fmt.Errorf("learning store unavailable")
	}
	return store.Reject(id)
}

func (o *Orchestrator) suggestionStore() *learning.Store {
	if o == nil || o.cfg == nil {
		return nil
	}
	dir := o.cfg.Learning.OutputDir
	if dir == "" {
		dir = ".chronos-code/learned"
	}
	if !filepath.IsAbs(dir) {
		root := o.cfg.Workspace.Root
		if root == "" {
			root = config.WorkspaceRoot()
		}
		dir = filepath.Join(root, dir)
	}
	return learning.NewStore(dir)
}

func (o *Orchestrator) writePath(input any) (rel, abs string, ok bool) {
	args, _ := input.(map[string]any)
	path, _ := args["path"].(string)
	path = strings.TrimSpace(path)
	if path == "" {
		return "", "", false
	}
	return path, o.resolvePath(path), true
}

func (o *Orchestrator) resolvePath(path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	root := ""
	if o != nil && o.cfg != nil {
		root = o.cfg.Workspace.Root
	}
	if root == "" {
		return path
	}
	return filepath.Join(root, path)
}

func shortSessionID(id string) string {
	if len(id) <= 12 {
		return id
	}
	return id[:12]
}
