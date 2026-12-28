package orchestrator

import (
	"context"
	"strings"
	"time"

	"github.com/spawn08/chronos/engine/model"
	"github.com/spawn08/chronos/sdk/agent"
)

// turnProgress is owned by one foreground model loop. Only observe completed
// model rounds, never tool events, provider fragments or hidden reasoning.
type turnProgress struct {
	since             time.Time
	silent, reminders int
}

func interactiveProgress(ctx context.Context) *turnProgress {
	turn, _ := ctx.Value(turnPinsKey{}).(*turnPins)
	if turn == nil || turn.progress == nil || ctx.Value(childContextKey{}) != nil {
		return nil
	}
	identity, _ := agent.RunIdentityFromContext(ctx)
	if identity.ParentInvocationID != "" || identity.DeliveryID != "" {
		return nil
	}
	return turn.progress
}

func (p *turnProgress) observe(reply *model.ChatResponse, now time.Time) {
	if strings.TrimSpace(reply.Content) != "" {
		*p = turnProgress{since: now}
	} else if len(reply.ToolCalls) != 0 {
		p.silent++
	}
}

// Check only when another call is already happening. Time spent waiting for
// a tool counts, but no timer can wake the model or extend a finished turn.
func (p *turnProgress) due(now time.Time) bool {
	if p.silent == 0 || p.reminders >= 3 || (p.silent < 5 && now.Sub(p.since) < time.Minute) {
		return false
	}
	p.reminders++
	p.silent = 0
	p.since = now
	return true
}
