package orchestrator

import (
	"context"
	"strings"
	"sync"

	"github.com/spawn08/chronos/engine/hooks"
	"github.com/spawn08/chronos/storage"
)

// CacheStats counts local observations, not provider cache evictions. A request
// can change multiple categories, but each category counts at most once per call.
type CacheStats struct {
	ModelCalls, ToolCalls                                 int
	ToolSchemas, SystemPrompt, ProjectInstructions, Other int
	Compactions                                           int
}

const maxCacheStatsSessions = 256

type cacheStatsKey struct{ tenant, session string }
type cacheStatsEntry struct {
	CacheStats
	updated uint64
}

type cacheStatsTracker struct {
	mu       sync.Mutex
	clock    uint64
	sessions map[cacheStatsKey]*cacheStatsEntry
}

// SessionCacheStats returns a snapshot for the active session in this tenant.
func (o *Orchestrator) SessionCacheStats(ctx context.Context) CacheStats {
	key := cacheStatsKey{storage.TenantFromContext(ctx), o.CurrentSessionID()}
	t := &o.cacheStats
	t.mu.Lock()
	defer t.mu.Unlock()
	if entry := t.sessions[key]; entry != nil {
		return entry.CacheStats
	}
	return CacheStats{}
}

func (t *cacheStatsTracker) record(ctx context.Context, session string, delta CacheStats) {
	if session == "" {
		return
	}
	key := cacheStatsKey{storage.TenantFromContext(ctx), session}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sessions == nil {
		t.sessions = make(map[cacheStatsKey]*cacheStatsEntry)
	}
	entry := t.sessions[key]
	if entry == nil {
		// Only scan the bounded counter table when admitting a new session at capacity.
		if len(t.sessions) >= maxCacheStatsSessions {
			var oldest cacheStatsKey
			var age uint64
			for k, e := range t.sessions {
				if oldest.session == "" || e.updated < age {
					oldest, age = k, e.updated
				}
			}
			delete(t.sessions, oldest)
		}
		entry = &cacheStatsEntry{}
		t.sessions[key] = entry
	}
	t.clock++
	entry.updated = t.clock
	entry.ModelCalls += delta.ModelCalls
	entry.ToolCalls += delta.ToolCalls
	entry.Compactions += delta.Compactions
	entry.ToolSchemas += delta.ToolSchemas
	entry.SystemPrompt += delta.SystemPrompt
	entry.ProjectInstructions += delta.ProjectInstructions
	entry.Other += delta.Other
}

func (t *cacheStatsTracker) observe(ctx context.Context, evt *hooks.Event) {
	switch evt.Type {
	case hooks.EventModelCallAfter:
		t.record(ctx, storage.SessionFromContext(ctx), CacheStats{ModelCalls: 1})
	case hooks.EventToolCallAfter:
		t.record(ctx, storage.SessionFromContext(ctx), CacheStats{ToolCalls: 1})
	case hooks.EventSummarization:
		// The SDK emits one event per checkpoint, even for multi-call summaries.
		// Forced compaction carries the session ID in Name, not necessarily ctx.
		if evt.Error == nil {
			t.record(ctx, evt.Name, CacheStats{Compactions: 1})
		}
	}
}

func (t *cacheStatsTracker) observeChanges(ctx context.Context, changed []string) {
	var delta CacheStats
	for _, name := range changed {
		switch {
		case name == "tool_schemas":
			delta.ToolSchemas = 1
		case strings.HasPrefix(name, "standing/system/"):
			delta.SystemPrompt = 1
		case strings.HasPrefix(name, "standing/"+string(ContextSourceProjectDocs)+"/"):
			delta.ProjectInstructions = 1
		default:
			delta.Other = 1
		}
	}
	t.record(ctx, storage.SessionFromContext(ctx), delta)
}
