package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spawn08/chronos-code/internal/budget"
	"github.com/spawn08/chronos-code/internal/session"
	"github.com/spawn08/chronos/engine/hooks"
	"github.com/spawn08/chronos/storage"
)

func TestResolveSessionUsageBackend(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.db")
	for _, tc := range []struct {
		name, setting, backend, dsn     string
		wantFiles, wantWrite, wantError bool
	}{
		{"programmatic default", "", "sqlite", path, true, true, false},
		{"embedded default", "auto", "sqlite", path, true, true, false},
		{"database keeps file history", "database", "sqlite", path, true, false, false},
		{"require files", "files", "sqlite", path, true, true, false},
		{"in-memory fallback", "auto", "sqlite", ":memory:", false, false, false},
		{"URI fallback", "auto", "sqlite", "file:test.db", false, false, false},
		{"postgres fallback", "auto", "postgres", "postgres://localhost/test", false, false, false},
		{"unsupported explicit files", "files", "sqlite", ":memory:", false, false, true},
		{"unknown option", "typo", "sqlite", path, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files, write, err := resolveUsageFiles(tc.setting, tc.backend, tc.dsn)
			if (files != "") != tc.wantFiles || write != tc.wantWrite || (err != nil) != tc.wantError {
				t.Fatalf("files=%q write=%v err=%v; want files=%v write=%v error=%v", files, write, err, tc.wantFiles, tc.wantWrite, tc.wantError)
			}
		})
	}
}

func TestSessionUsageFilesBypassWriterAndRestoreBothLedgers(t *testing.T) {
	root, _ := runtimeTestEnvironment(t)
	cfg := runtimeTestConfig(root)
	o, err := New(t.Context(), cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	defer o.Close()
	if !o.writeUsageFiles || o.usageFiles == "" {
		t.Fatalf("file mode not wired: enabled=%t path=%q", o.writeUsageFiles, o.usageFiles)
	}
	paths, err := cfg.ResolveProjectPaths("")
	if err != nil {
		t.Fatal(err)
	}
	id := o.CurrentSessionID()
	ctx := storage.WithSession(t.Context(), id)
	started := time.Now().UTC().Add(-time.Minute)
	legacy := &storage.Trace{ID: "legacy-usage", SessionID: id, Kind: sessionUsageTrace, StartedAt: started, EndedAt: started, Output: sessionUsageRecord{Cost: budget.SessionCost{InputTokens: 12, SpentMicrodollars: 7}}}
	if err := o.store.InsertTrace(ctx, legacy); err != nil {
		t.Fatal(err)
	}
	writer, err := sql.Open("sqlite", paths.SessionsDB)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	conn, err := writer.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer conn.ExecContext(context.Background(), "ROLLBACK")
	event := &hooks.Event{Metadata: map[string]any{}}
	if err := o.beginSessionUsage(ctx, event); err != nil {
		t.Fatal(err)
	}
	interrupted := &hooks.Event{Metadata: map[string]any{}}
	if err := o.beginSessionUsage(ctx, interrupted); err != nil {
		t.Fatal(err)
	}
	final := sessionUsageRecord{Cost: budget.SessionCost{InputTokens: 30, SpentMicrodollars: 9}, Context: RequestContext{InputTokens: 42, Limit: 400000}}
	if err := o.finishSessionUsage(ctx, event, final); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		t.Fatal(err)
	}
	if err := o.Close(); err != nil {
		t.Fatal(err)
	}
	cfg.Session.UsageBackend = "database"
	restarted, err := New(t.Context(), cfg, id)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	want := budget.SessionCost{InputTokens: 42, SpentMicrodollars: 16, HistoryIncomplete: true}
	if got := restarted.SessionCost(); got != want {
		t.Fatalf("restored usage = %+v; want %+v", got, want)
	}
	if got := restarted.LastRequestContext(); got != final.Context {
		t.Fatalf("restored context = %+v; want %+v", got, final.Context)
	}
	export := filepath.Join(root, "usage-export.json")
	if err := restarted.SessionManager().Export(ctx, id, export); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(export)
	if err != nil {
		t.Fatal(err)
	}
	var exported session.ExportedSession
	if err := json.Unmarshal(data, &exported); err != nil {
		t.Fatal(err)
	}
	if len(exported.Traces) != 3 {
		t.Fatalf("export has %d traces; want legacy, completed, interrupted", len(exported.Traces))
	}
	if err := restarted.SessionManager().Delete(ctx, id); err != nil {
		t.Fatal(err)
	}
	if traces, err := restarted.usageFiles.Traces(ctx, id, nil); err != nil || len(traces) != 0 {
		t.Fatalf("deleted sidecar still visible: %v (%v)", traces, err)
	}
}
