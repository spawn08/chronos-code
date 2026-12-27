package session

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/spawn08/chronos/storage"
)

const UsageTraceKind = "harness_session_usage"

// UsageFiles stores one atomically published record per provider call. Distinct
// calls never rewrite shared state, so they need no global or per-session lock.
// The terminal observation replaces only its own incomplete admission record.
type UsageFiles string

func (f UsageFiles) dir(ctx context.Context, sessionID string) string {
	return filepath.Join(string(f), digest(storage.TenantFromContext(ctx), sessionID))
}

func digest(parts ...string) string {
	data, _ := json.Marshal(parts)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

type usageFile struct {
	ID        string          `json:"id"`
	Output    json.RawMessage `json:"output"`
	StartedAt time.Time       `json:"started_at"`
	EndedAt   time.Time       `json:"ended_at"`
}

func (f UsageFiles) Write(ctx context.Context, trace *storage.Trace) error {
	if f == "" {
		return fmt.Errorf("usage ledger path is not configured")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if trace.SessionID == "" || trace.ID == "" || trace.Kind != UsageTraceKind {
		return fmt.Errorf("invalid usage trace identity")
	}
	output, err := json.Marshal(trace.Output)
	if err != nil {
		return fmt.Errorf("encode usage: %w", err)
	}
	data, err := json.Marshal(usageFile{trace.ID, output, trace.StartedAt, trace.EndedAt})
	if err != nil {
		return fmt.Errorf("encode usage record: %w", err)
	}
	dir := f.dir(ctx, trace.SessionID)
	if trace.EndedAt.IsZero() {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("create usage directory: %w", err)
		}
	}
	tmp, err := os.CreateTemp(dir, ".usage-*")
	if err != nil {
		return fmt.Errorf("create usage temporary file: %w", err)
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if err := errors.Join(err, tmp.Close()); err != nil {
		return fmt.Errorf("flush usage record: %w", err)
	}
	target := filepath.Join(dir, digest(trace.ID)+".json")
	var publishErr error
	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("publish usage record: %w", errors.Join(publishErr, err))
		}
		publishErr = os.Rename(tmp.Name(), target)
		err := publishErr
		if err == nil {
			return nil
		}
		if runtime.GOOS != "windows" || !(errors.Is(err, syscall.Errno(32)) || errors.Is(err, syscall.Errno(33))) {
			return fmt.Errorf("publish usage record: %w", err)
		}
		// As in FreeHand, tolerate a transient Windows sharing violation
		// from a reader or virus scanner without deleting the old record.
		select {
		case <-ctx.Done():
			return fmt.Errorf("publish usage record: %w", errors.Join(err, ctx.Err()))
		case <-time.After(15 * time.Millisecond):
		}
	}
}

// Traces appends the file ledger to legacy DB traces without counting the same
// call twice. Read files even after rollback to database writes.
func (f UsageFiles) Traces(ctx context.Context, sessionID string, traces []*storage.Trace) ([]*storage.Trace, error) {
	if f == "" {
		return traces, nil
	}
	dir := f.dir(ctx, sessionID)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return traces, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list usage records: %w", err)
	}
	positions := make(map[string]int)
	for i, trace := range traces {
		if trace != nil && trace.Kind == UsageTraceKind {
			positions[trace.ID] = i
		}
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".json") || entry.Type() != 0 {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, fmt.Errorf("read usage record: %w", err)
		}
		var record usageFile
		if err := json.Unmarshal(data, &record); err != nil {
			return nil, fmt.Errorf("decode usage record %s: %w", name, err)
		}
		if record.ID == "" || digest(record.ID)+".json" != name || len(record.Output) == 0 {
			return nil, fmt.Errorf("invalid usage record %s", name)
		}
		trace := &storage.Trace{ID: record.ID, TenantID: storage.TenantFromContext(ctx), SessionID: sessionID, Kind: UsageTraceKind, Name: UsageTraceKind, Output: record.Output, StartedAt: record.StartedAt, EndedAt: record.EndedAt}
		if i, ok := positions[trace.ID]; ok {
			if !trace.EndedAt.Before(traces[i].EndedAt) {
				traces[i] = trace
			}
		} else {
			traces = append(traces, trace)
		}
	}
	return traces, nil
}

func (f UsageFiles) delete(ctx context.Context, sessionID string) error {
	if f == "" {
		return nil
	}
	return os.RemoveAll(f.dir(ctx, sessionID))
}
