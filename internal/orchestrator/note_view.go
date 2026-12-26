package orchestrator

import (
	"context"
	"fmt"

	"github.com/spawn08/chronos-code/internal/memory"
	"github.com/spawn08/chronos/engine/tool"
)

func (o *Orchestrator) ManagedNotesEnabled() bool {
	return o.runtimeMemory != nil && o.runtimeMemory.managed
}

// CurrentNotes is a user-initiated, read-only snapshot. Do not add this to
// conversation history or allow the caller to pick a user or workspace.
func (o *Orchestrator) CurrentNotes(ctx context.Context) ([]memory.Note, error) {
	a := o.ActiveAgent()
	if !o.ManagedNotesEnabled() || a == nil {
		return nil, fmt.Errorf("managed notes unavailable")
	}
	if def, ok := a.Tools.Get("memory_read"); !ok || def.Permission == tool.PermDeny {
		return nil, fmt.Errorf("memory read disabled")
	}
	var notes []memory.Note
	for _, scope := range []memory.Scope{memory.ScopeUser, memory.ScopeProject} {
		n, err := o.runtimeMemory.readNote(ctx, a, scope, 0)
		if err != nil {
			return nil, fmt.Errorf("load %s notes: %w", scope, err)
		}
		notes = append(notes, n)
	}
	return notes, nil
}
