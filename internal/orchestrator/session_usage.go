package orchestrator

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"time"

	"github.com/spawn08/chronos/engine/hooks"
	"github.com/spawn08/chronos/engine/model"
	"github.com/spawn08/chronos/storage"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/spawn08/chronos-code/internal/budget"
	"github.com/spawn08/chronos-code/internal/execution"
	"github.com/spawn08/chronos-code/internal/session"
)

const sessionUsageTrace = session.UsageTraceKind

// UsageFilesForDatabase locates usage beside a plain SQLite database so
// cross-project resume and offline session commands see the same ledger.
func UsageFilesForDatabase(dsn string) session.UsageFiles {
	if dsn == "" || dsn == ":memory:" || strings.HasPrefix(dsn, "file:") || strings.Contains(dsn, "?") || !filepath.IsAbs(dsn) {
		return ""
	}
	return session.UsageFiles(filepath.Clean(dsn) + ".usage-v1")
}

func resolveUsageFiles(setting, backend, dsn string) (session.UsageFiles, bool, error) {
	var files session.UsageFiles
	if backend == "sqlite" {
		files = UsageFilesForDatabase(dsn)
	}
	switch setting {
	case "", "auto":
		return files, files != "", nil
	case "database":
		return files, false, nil
	case "files":
		if files == "" {
			return "", false, fmt.Errorf("session.usage_backend files requires a local SQLite database path (not a URI or in-memory database)")
		}
		return files, true, nil
	default:
		return "", false, fmt.Errorf("unsupported session.usage_backend %q (want auto, database, or files)", setting)
	}
}

// RequestContext is the last successful foreground provider request, not the
// cumulative tokens of a turn. Limit is the guard's enforced window (not the
// local message-only budget, which excludes tool schemas and output reserve).
type RequestContext struct {
	InputTokens int
	Limit       int
}

type sessionUsageRecord struct {
	Cost       budget.SessionCost
	Context    RequestContext
	Incomplete bool
}

// restoreSessionUsage loads historical accounting once per bound session,
// before any live reservation can be admitted. New records carry the exact
// price paid at reconciliation, never today's catalog rate.
func (o *Orchestrator) restoreSessionUsage(ctx context.Context, id string) error {
	if o.store == nil || id == "" {
		return nil
	}
	o.sessionUsageMu.Lock()
	defer o.sessionUsageMu.Unlock()
	if _, loaded := o.sessionUsageContexts[id]; loaded {
		return nil
	}
	events, err := o.store.ListEvents(ctx, id, 0)
	if err != nil {
		return fmt.Errorf("load session cost events: %w", err)
	}
	traces, err := o.store.ListTraces(ctx, id)
	if err != nil {
		return fmt.Errorf("load session usage traces: %w", err)
	}
	traces, err = o.usageFiles.Traces(ctx, id, traces)
	if err != nil {
		return err
	}
	cost, window, err := restoreUsageRecords(events, traces)
	if err != nil {
		return err
	}
	o.currentUSDBudget().RestoreCost(id, cost)
	if o.sessionUsageContexts == nil {
		o.sessionUsageContexts = make(map[string]RequestContext)
	}
	o.sessionUsageContexts[id] = window
	return nil
}

func restoreUsageRecords(events []*storage.Event, traces []*storage.Trace) (cost budget.SessionCost, window RequestContext, err error) {
	// Older builds persisted only per-turn totals. Include those without
	// also counting the terminal summaries emitted by the per-call ledger.
	for _, event := range events {
		if event == nil || event.Type != "harness_execution_finished" {
			continue
		}
		var legacy struct {
			Cost    budget.Microdollars `json:"cost_microdollars"`
			PerCall bool                `json:"per_call_usage"`
		}
		if err = decodeUsageRecord(event.Payload, &legacy); err != nil {
			return
		}
		if !legacy.PerCall {
			cost.HistoryIncomplete = true
			if legacy.Cost < 0 || legacy.Cost > math.MaxInt64-cost.SpentMicrodollars {
				err = fmt.Errorf("invalid historical session cost")
				return
			}
			cost.SpentMicrodollars += legacy.Cost
		}
	}
	var newest, firstRecorded, firstSDKCall time.Time
	for _, trace := range traces {
		if trace == nil {
			continue
		}
		if trace.Kind == "model_call" && trace.Output != nil && (firstSDKCall.IsZero() || trace.StartedAt.Before(firstSDKCall)) {
			firstSDKCall = trace.StartedAt
		}
		if trace.Kind != sessionUsageTrace {
			continue
		}
		var record sessionUsageRecord
		if err = decodeUsageRecord(trace.Output, &record); err != nil {
			return
		}
		if firstRecorded.IsZero() || trace.StartedAt.Before(firstRecorded) {
			firstRecorded = trace.StartedAt
		}
		if record.Context.InputTokens > 0 && (newest.IsZero() || trace.EndedAt.After(newest)) {
			newest, window = trace.EndedAt, record.Context
		}
		cost.HistoryIncomplete = cost.HistoryIncomplete || record.Incomplete
		delta := record.Cost
		if delta.SpentMicrodollars < 0 || delta.SpentMicrodollars > math.MaxInt64-cost.SpentMicrodollars {
			err = fmt.Errorf("invalid recorded session cost")
			return
		}
		cost.SpentMicrodollars += delta.SpentMicrodollars
		cost.UnpricedCalls += delta.UnpricedCalls
		cost.InputTokens += delta.InputTokens
		cost.OutputTokens += delta.OutputTokens
		cost.CacheReadTokens += delta.CacheReadTokens
		cost.CacheCreationTokens += delta.CacheCreationTokens
	}
	// Old tool or interrupted calls can have an SDK trace but no terminal
	// total. Don't reprice them with today's rates or advertise a full total.
	if !firstSDKCall.IsZero() && (firstRecorded.IsZero() || firstSDKCall.Before(firstRecorded)) {
		cost.HistoryIncomplete = true
	}
	return
}

func decodeUsageRecord(value any, target any) error {
	data, err := json.Marshal(value)
	if err == nil {
		err = json.Unmarshal(data, target)
	}
	if err != nil {
		return fmt.Errorf("decode session accounting record: %w", err)
	}
	return nil
}

type sessionUsageAdmission struct {
	id      string
	started time.Time
}

func (o *Orchestrator) beginSessionUsage(ctx context.Context, evt *hooks.Event) error {
	if o.store == nil {
		return nil
	}
	admission := sessionUsageAdmission{id: "usage-" + rand.Text(), started: time.Now().UTC()}
	if err := o.writeSessionUsage(ctx, admission, sessionUsageRecord{Incomplete: true}, time.Time{}); err != nil {
		return err
	}
	evt.Metadata[sessionUsageAdmissionKey] = admission
	return nil
}

func (o *Orchestrator) finishUnsuccessfulSessionUsage(ctx context.Context, evt *hooks.Event) error {
	attempts, known := evt.Metadata["provider_attempts"].(int)
	// Only an explicit zero proves no provider attempt could have been billed.
	return o.finishSessionUsage(ctx, evt, sessionUsageRecord{Incomplete: !known || attempts > 0})
}

func reportedSessionUsage(resp *model.ChatResponse) bool {
	return resp != nil && (resp.UsageKnown || resp.Usage != (model.Usage{}))
}

func (o *Orchestrator) recordSessionUsage(ctx context.Context, evt *hooks.Event, usage model.Usage, spent budget.Microdollars, unpriced bool) error {
	id := storage.SessionFromContext(ctx)
	record := sessionUsageRecord{Cost: budget.SessionCost{
		InputTokens: int64(max(0, usage.UncachedPromptTokens())), OutputTokens: int64(max(0, usage.CompletionTokens)),
		CacheReadTokens: int64(max(0, usage.CacheReadTokens)), CacheCreationTokens: int64(max(0, usage.CacheCreationTokens)), SpentMicrodollars: spent,
	}}
	if unpriced {
		record.Cost.UnpricedCalls = 1
	}
	req, _ := evt.Input.(*model.ChatRequest)
	delegated, _ := ctx.Value(subagentActiveKey{}).(bool)
	child, _ := ctx.Value(childContextKey{}).(*childContext)
	_, background := execution.OperationLeaseFromContext(ctx)
	if evt.Error == nil && req != nil && !delegated && child == nil && !background && !summaryRequest(req) {
		guard, _ := evt.Metadata[guardBudgetMetadataKey].(map[string]any)
		limit, _ := guard["context_limit"].(int)
		input := usage.PromptWindowTokens()
		if input > 0 {
			record.Context = RequestContext{InputTokens: input, Limit: limit}
			o.sessionUsageMu.Lock()
			if o.sessionUsageContexts == nil {
				o.sessionUsageContexts = make(map[string]RequestContext)
			}
			o.sessionUsageContexts[id] = record.Context
			o.sessionUsageMu.Unlock()
		}
	}
	attempts, _ := evt.Metadata["provider_attempts"].(int)
	record.Incomplete = evt.Error != nil || attempts > 1
	return o.finishSessionUsage(ctx, evt, record)
}

func (o *Orchestrator) finishSessionUsage(ctx context.Context, evt *hooks.Event, record sessionUsageRecord) error {
	admission, persisted := evt.Metadata[sessionUsageAdmissionKey].(sessionUsageAdmission)
	if !persisted {
		return nil
	}
	err := o.writeSessionUsage(ctx, admission, record, time.Now().UTC())
	if err != nil || record.Incomplete {
		o.currentUSDBudget().MarkHistoryIncomplete(storage.SessionFromContext(ctx))
	}
	return err
}

func (o *Orchestrator) writeSessionUsage(ctx context.Context, admission sessionUsageAdmission, record sessionUsageRecord, ended time.Time) error {
	ctx, cancel := durableObservationContext(ctx)
	defer cancel()
	trace := &storage.Trace{ID: admission.id, SessionID: storage.SessionFromContext(ctx), Kind: sessionUsageTrace, Name: sessionUsageTrace, Output: record, StartedAt: admission.started, EndedAt: ended}
	if o.writeUsageFiles {
		if err := o.usageFiles.Write(ctx, trace); err != nil {
			return fmt.Errorf("persist file-backed session usage: %w", err)
		}
		return nil
	}
	// The trace is an upsert with a stable ID. Retry only SQLite writer
	// contention, never the model call or the in-memory budget settlement.
	for delay := 10 * time.Millisecond; ; delay = min(2*delay, 200*time.Millisecond) {
		err := o.store.InsertTrace(ctx, trace)
		if err == nil {
			return nil
		}
		var sqliteErr *sqlite.Error
		if !errors.As(err, &sqliteErr) || sqliteErr.Code()&0xff != sqlite3.SQLITE_BUSY {
			return fmt.Errorf("persist session usage: %w", err)
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("persist session usage: %w", errors.Join(err, ctx.Err()))
		case <-timer.C:
		}
	}
}

const sessionUsageAdmissionKey = "chronos_code.session_usage_admission"

func (o *Orchestrator) LastRequestContext() RequestContext {
	id := o.CurrentSessionID()
	o.sessionUsageMu.RLock()
	defer o.sessionUsageMu.RUnlock()
	return o.sessionUsageContexts[id]
}
