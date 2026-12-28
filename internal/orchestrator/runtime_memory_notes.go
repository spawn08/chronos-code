package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spawn08/chronos/engine/model"
	"github.com/spawn08/chronos/engine/tool"
	"github.com/spawn08/chronos/sdk/agent"
	"github.com/spawn08/chronos/storage"

	"github.com/spawn08/chronos-code/internal/execution"
	"github.com/spawn08/chronos-code/internal/memory"
)

const (
	notePinName      = "managed-notes"
	noteReadGuidance = memory.MemoryReadGuidance
	noteGuidance     = memory.MemoryGuidance
	// The notes pin is bounded separately from layered recall: Markdown notes
	// are read whole (each MEMORY.md is cut at a line past 6000 characters).
	notePinMaxBytes = 16 << 10
)

// Only a host-bound top-level run can edit durable notes. Never invite a
// delegated task or background delivery to turn its input into preferences.
func noteWriteSession(ctx context.Context) bool {
	identity, ok := agent.RunIdentityFromContext(ctx)
	_, leased := execution.OperationLeaseFromContext(ctx)
	delegated, _ := ctx.Value(subagentActiveKey{}).(bool)
	return ok && !leased && !delegated && !tool.IsScratchWorkspace(ctx) &&
		identity.ParentInvocationID == "" && identity.DeliveryID == "" &&
		identity.SessionID != "" && identity.SessionID == storage.SessionFromContext(ctx) &&
		(identity.TenantID == "" || identity.TenantID == storage.TenantFromContext(ctx))
}

// noteDirs are the person's and the project's memory directories for this
// run. The local terminal uses the plain layout; a tenant or another user of
// a shared server gets separate directories.
func (r *runtimeMemory) noteDirs(ctx context.Context, a *agent.Agent) (string, string) {
	tenant := storage.TenantFromContext(ctx)
	user := r.optionsFor(ctx, a.UserID).UserID
	partition := ""
	if (tenant != "" && tenant != storage.DefaultTenant) || user != r.localUser {
		partition = tenant + "\x00" + user
	}
	return memory.MemoryDirs(r.home, partition, r.root)
}

func (r *runtimeMemory) noteDir(ctx context.Context, a *agent.Agent, scope memory.Scope) (string, error) {
	user, project := r.noteDirs(ctx, a)
	switch scope {
	case memory.ScopeUser:
		return user, nil
	case memory.ScopeProject:
		return project, nil
	}
	return "", fmt.Errorf("memory: scope must be user or project")
}

// importNote copies a note kept by an earlier version (one SQLite document per
// scope) into MEMORY.md once, so nothing the agent learned is lost.
func (r *runtimeMemory) importNote(ctx context.Context, a *agent.Agent, scope memory.Scope, dir string) {
	marker := filepath.Join(dir, ".imported")
	if _, err := os.Stat(marker); err == nil || r.store == nil {
		return
	}
	if _, err := os.Stat(filepath.Join(dir, memory.MemoryIndex)); errors.Is(err, os.ErrNotExist) {
		n, err := r.store.ReadNote(tool.WithEffectGrant(ctx, tool.EffectRead), r.optionsFor(ctx, a.UserID), scope, 0)
		if err != nil {
			return // try again next session
		}
		if strings.TrimSpace(n.Markdown) != "" {
			if _, err := memory.WriteMemoryFile(dir, memory.MemoryIndex, n.Markdown, time.Now()); err != nil {
				return
			}
		}
	}
	if os.MkdirAll(dir, 0o700) == nil {
		_ = os.WriteFile(marker, nil, 0o600)
	}
}

func (r *runtimeMemory) installNoteTools(a *agent.Agent) {
	for _, write := range []bool{false, true} {
		name, effect := "memory_read", tool.EffectRead
		description := "Read a memory file: scope user (the person, all projects) or project. file defaults to MEMORY.md; revision N reads the Nth earlier version kept in .backups. Also lists the other files there."
		required := []string{"scope"}
		properties := map[string]any{
			"scope":    map[string]any{"type": "string", "enum": []string{"user", "project"}},
			"file":     map[string]any{"type": "string", "description": "Plain file name in the memory directory, e.g. MEMORY.md or build-notes.md."},
			"revision": map[string]any{"type": "integer", "minimum": 0},
		}
		if write {
			name, effect = "memory_write", tool.EffectExternalMutation
			description = fmt.Sprintf("Replace a whole memory file (read it first; keep facts you are not changing). file defaults to MEMORY.md; empty markdown deletes the file. Earlier versions are kept. At most %d KiB; no secrets.", memory.MaxMemoryFileBytes>>10)
			properties = map[string]any{
				"scope":    properties["scope"],
				"file":     properties["file"],
				"markdown": map[string]any{"type": "string", "maxLength": memory.MaxMemoryFileBytes},
			}
			required = append(required, "markdown")
		}
		if existing, ok := a.Tools.Get(name); ok && existing.Permission == tool.PermDeny {
			continue
		}
		a.Tools.Register(&tool.Definition{
			Name: name, Effects: []tool.Effect{effect}, Permission: tool.PermRequireApproval,
			Description: description, Parameters: map[string]any{"type": "object", "additionalProperties": false,
				"properties": properties, "required": required},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				scope, file, revision, markdown, err := parseMemoryFileArgs(args, write)
				if err != nil {
					return nil, err
				}
				if !write {
					return r.readNoteFile(ctx, a, scope, file, revision)
				}
				if err := tool.RequireEffects(ctx, tool.EffectExternalMutation); err != nil {
					return nil, err
				}
				if !noteWriteSession(ctx) {
					return nil, fmt.Errorf("memory: requires a top-level user session")
				}
				if a.Guardrails != nil && a.Guardrails.CheckOutput(ctx, markdown) != nil {
					return nil, fmt.Errorf("memory: rejected by output policy")
				}
				dir, err := r.noteDir(ctx, a, scope)
				if err != nil {
					return nil, err
				}
				r.importNote(ctx, a, scope, dir)
				path, err := memory.WriteMemoryFile(dir, file, markdown, time.Now())
				if err != nil {
					return nil, err
				}
				result := map[string]any{"scope": string(scope), "path": path, "bytes": len(markdown)}
				if strings.TrimSpace(markdown) == "" {
					result["deleted"] = true
				}
				return result, nil
			},
		})
	}
}

func parseMemoryFileArgs(args map[string]any, write bool) (memory.Scope, string, int, string, error) {
	allowed := map[string]bool{"scope": true, "file": true, "revision": !write, "markdown": write}
	for key := range args {
		if !allowed[key] {
			return "", "", 0, "", fmt.Errorf("memory: unexpected argument %q", key)
		}
	}
	scope, _ := args["scope"].(string)
	if scope != string(memory.ScopeUser) && scope != string(memory.ScopeProject) {
		return "", "", 0, "", fmt.Errorf("memory: scope must be user or project")
	}
	file, ok := args["file"].(string)
	if args["file"] != nil && !ok {
		return "", "", 0, "", fmt.Errorf("memory: file must be a string")
	}
	revision := 0
	if v, present := args["revision"]; present {
		f, ok := v.(float64)
		if n, isInt := v.(int); isInt {
			f, ok = float64(n), true
		}
		if !ok || f < 0 || f != float64(int(f)) {
			return "", "", 0, "", fmt.Errorf("memory: revision must be a whole number")
		}
		revision = int(f)
	}
	markdown, ok := args["markdown"].(string)
	if write && !ok {
		return "", "", 0, "", fmt.Errorf("memory: markdown required")
	}
	return memory.Scope(scope), file, revision, markdown, nil
}

func (r *runtimeMemory) readNoteFile(ctx context.Context, a *agent.Agent, scope memory.Scope, file string, revision int) (map[string]any, error) {
	if err := tool.RequireEffects(ctx, tool.EffectRead); err != nil {
		return nil, err
	}
	dir, err := r.noteDir(ctx, a, scope)
	if err != nil {
		return nil, err
	}
	r.importNote(ctx, a, scope, dir)
	var path, text string
	if revision > 0 {
		path, text, err = memory.ReadMemoryVersion(dir, file, revision)
	} else {
		path, text, err = memory.ReadMemoryFile(dir, file)
	}
	if err != nil {
		return nil, err
	}
	if a.Guardrails != nil && a.Guardrails.CheckOutput(ctx, text) != nil {
		return nil, fmt.Errorf("memory: rejected by output policy")
	}
	return map[string]any{"scope": string(scope), "path": path, "markdown": text, "files": memory.MemoryFileNames(dir)}, nil
}

func (r *runtimeMemory) notePins(ctx context.Context, a *agent.Agent, pins []model.Message) []model.Message {
	available := func(name string, effect tool.Effect) bool {
		def, ok := a.Tools.Get(name)
		return ok && def.Handler != nil && def.Permission != tool.PermDeny && tool.RequireEffects(ctx, effect) == nil
	}
	if !available("memory_read", tool.EffectRead) {
		return pins
	}
	writable := noteWriteSession(ctx) && available("memory_write", tool.EffectExternalMutation)
	user, project := r.noteDirs(ctx, a)
	r.importNote(ctx, a, memory.ScopeUser, user)
	r.importNote(ctx, a, memory.ScopeProject, project)
	content := memory.MemoryContext(user, project, writable, time.Now())
	if content == "" {
		contextSourceOmitted(ctx, ContextSourceMemory, ContextOmittedSourceError)
		return pins
	}
	if a.Guardrails != nil && a.Guardrails.CheckOutput(ctx, content) != nil {
		contextSourceOmitted(ctx, ContextSourceMemory, ContextOmittedSourceError)
		return pins
	}
	if len(content) > notePinMaxBytes {
		content = fitNotePin(ctx, content, notePinMaxBytes)
	}
	if content == "" {
		return pins
	}
	contextSourceSelected(ctx, ContextSourceMemory, 1, len(content), false)
	return append(pins, model.Message{Role: model.RoleSystem, Name: notePinName, Content: content, TurnScoped: true})
}

// The lean turn budget may be tighter than the notes. Cut at a line and say
// where the rest is, so the model reads it instead of assuming it is gone.
func fitNotePin(ctx context.Context, text string, limit int) string {
	const marker = "\n…[memory cut to fit; read the rest with memory_read]\n</memory>"
	if limit < len(marker)+200 {
		contextSourceOmitted(ctx, ContextSourceMemory, ContextOmittedBudget)
		return ""
	}
	cut := validPrefix(text, limit-len(marker))
	if i := strings.LastIndexByte(cut, '\n'); i > len(cut)/2 {
		cut = cut[:i]
	}
	return cut + marker
}
