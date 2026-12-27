package orchestrator

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/spawn08/chronos/engine/model"
	"github.com/spawn08/chronos/engine/tool"
	"github.com/spawn08/chronos/sdk/agent"
	"github.com/spawn08/chronos/storage"
)

// Context edits are a projection, not mutations of event history. Only the
// selected fingerprints outlive a turn. Never store raw history in a global
// cache or let a child edit its parent's request.
const contextSelection = "harness/context/selection"

type contextEdits struct {
	mu         sync.Mutex
	owner      string
	hidden     map[string]bool
	candidates []model.Message
	bytes      int
}

func requestEdits(ctx context.Context) *contextEdits {
	pins, _ := ctx.Value(turnPinsKey{}).(*turnPins)
	id, _ := agent.RunIdentityFromContext(ctx)
	if pins == nil || storage.SessionFromContext(ctx) == "" || ctx.Value(childContextKey{}) != nil || id.ParentInvocationID != "" {
		return nil
	}
	return &pins.edits
}

func resultKey(m model.Message) string {
	return fmt.Sprintf("trim:%x", sha256.Sum256([]byte(m.ToolCallID+"\x00"+m.Name+"\x00"+m.Content)))
}

// Only old, paired, text-only observations qualify. Keep whole batches at
// the tail, including parallel calls. Do not infer tool identity from output.
func (e *contextEdits) project(ctx context.Context, files storage.SessionFileStore, messages []model.Message) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	sid := storage.SessionFromContext(ctx)
	owner := storage.TenantFromContext(ctx) + "\x00" + sid
	if e.owner != owner {
		data, err := files.GetFile(ctx, sid, contextSelection)
		var hidden map[string]bool
		if err == nil {
			err = json.Unmarshal(data, &hidden)
		}
		if err != nil && !errors.Is(err, storage.ErrFileNotFound) {
			return ""
		} // fail open to unabridged history
		e.owner, e.hidden = owner, hidden
	}
	e.candidates = nil
	e.bytes = 0
	rounds := 0
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == model.RoleAssistant && len(messages[i].ToolCalls) > 0 {
			rounds++
		}
	}
	var eligible map[string]string
	for i, m := range messages {
		if m.Role != model.RoleTool {
			eligible = nil
		}
		if m.Role == model.RoleAssistant && len(m.ToolCalls) > 0 {
			if rounds > 3 {
				eligible = make(map[string]string)
				for _, call := range m.ToolCalls {
					switch call.Name {
					case "file_read", "file_list", "file_grep", "file_glob", "codebase_search", "shell":
						args := strings.ToLower(call.Arguments)
						if !strings.Contains(args, "agents.md") && !strings.Contains(args, "claude.md") && !strings.Contains(args, "skill.md") && !strings.Contains(args, "memory.md") {
							eligible[call.ID] = call.Name
						}
					}
				}
			}
			rounds--
		}
		if m.Role != model.RoleTool || m.ToolCallID == "" {
			continue
		}
		// One call can authorize only one result in this contiguous batch,
		// even if that result is too small or otherwise ineligible for trimming.
		name := eligible[m.ToolCallID]
		delete(eligible, m.ToolCallID)
		if name == "" || (m.Name != "" && m.Name != name) || len(m.Content) < 2048 || len(m.Parts)+len(m.Audio) > 0 || !utf8.ValidString(m.Content) {
			continue
		}
		id := resultKey(m)
		if e.hidden[id] {
			end := len(m.Content) - 320
			for !utf8.RuneStart(m.Content[end]) {
				end++
			}
			messages[i].Content = validPrefix(m.Content, 320) + "\n[Earlier output trimmed. read_artifact artifact_id=" + id + "]\n" + m.Content[end:]
		} else if len(e.candidates) < 64 && e.bytes+len(m.Content) <= 2<<20 {
			e.candidates = append(e.candidates, m)
			e.bytes += len(m.Content)
		}
	}
	if e.bytes >= 64<<10 {
		return fmt.Sprintf("%d KiB of older results eligible for manage_context. Trim only if many more calls are likely: changing history breaks prefix cache reuse.", e.bytes>>10)
	}
	return ""
}

func contextTool(store storage.Storage) *tool.Definition {
	return &tool.Definition{Name: "manage_context", Permission: tool.PermAllow, Effects: []tool.Effect{tool.EffectScratchWrite},
		Description: "Preview, trim or restore older tool outputs in upcoming requests. Trim keeps both ends and a read_artifact pointer; optional ids select individual results. Original session history is unchanged. Restore removes this filter, not independent compaction.",
		Parameters:  map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{"action": map[string]any{"type": "string", "enum": []string{"preview", "trim", "restore"}}, "ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}}, "required": []string{"action"}},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			edits := requestEdits(ctx)
			files, ok := store.(storage.SessionFileStore)
			if edits == nil || !ok {
				return nil, fmt.Errorf("manage_context requires a live session")
			}
			edits.mu.Lock()
			defer edits.mu.Unlock()
			sid := storage.SessionFromContext(ctx)
			if edits.owner != storage.TenantFromContext(ctx)+"\x00"+sid {
				return nil, fmt.Errorf("no snapshot for this session")
			}
			action, _ := args["action"].(string)
			next := map[string]bool{}
			for id := range edits.hidden {
				next[id] = true
			}
			switch action {
			case "preview":
				results := []map[string]any{}
				for _, m := range edits.candidates {
					results = append(results, map[string]any{"id": m.ToolCallID, "tool": m.Name, "bytes": len(m.Content)})
				}
				return map[string]any{"eligible": results, "bytes": edits.bytes, "trimmed": len(next)}, nil
			case "restore":
				if _, exists := args["ids"]; exists {
					return nil, fmt.Errorf("restore resets all selections; omit ids")
				}
				clear(next)
			case "trim":
				var ids []string
				if value, exists := args["ids"]; exists {
					data, err := json.Marshal(value)
					if err != nil || json.Unmarshal(data, &ids) != nil || len(ids) == 0 {
						return nil, fmt.Errorf("ids must be a nonempty list of eligible result IDs")
					}
				}
				selected := map[string]bool{}
				for _, id := range ids {
					selected[id] = true
				}
				var matches []model.Message
				for _, m := range edits.candidates {
					if len(ids) == 0 || selected[m.ToolCallID] {
						matches = append(matches, m)
						delete(selected, m.ToolCallID)
					}
				}
				if len(selected) > 0 || len(next)+len(matches) > 512 {
					return nil, fmt.Errorf("selection unavailable or too large; preview or restore first")
				}
				for _, m := range matches {
					key := resultKey(m)
					if err := files.PutFile(ctx, sid, artifactPrefix+key, []byte(m.Content)); err != nil {
						return nil, fmt.Errorf("archive result: %w", err)
					}
					next[key] = true
				}
			default:
				return nil, fmt.Errorf("expected preview, trim or restore")
			}
			data, err := json.Marshal(next)
			if err != nil {
				return nil, fmt.Errorf("encode context selection: %w", err)
			}
			if err := files.PutFile(ctx, sid, contextSelection, data); err != nil {
				return nil, fmt.Errorf("persist context selection: %w", err)
			}
			edits.hidden = next
			return map[string]any{"trimmed": len(next), "applies": "next request"}, nil
		}}
}
