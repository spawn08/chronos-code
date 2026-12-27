package orchestrator

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/spawn08/chronos/storage"
	sqlstore "github.com/spawn08/chronos/storage/adapters/sqlite"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

type notifyBusyStore struct {
	storage.Storage
	busy chan struct{}
	once sync.Once
}

func (s *notifyBusyStore) InsertTrace(ctx context.Context, trace *storage.Trace) error {
	err := s.Storage.InsertTrace(ctx, trace)
	var sqliteErr *sqlite.Error
	if errors.As(err, &sqliteErr) && sqliteErr.Code()&0xff == sqlite3.SQLITE_BUSY {
		s.once.Do(func() { close(s.busy) })
	}
	return err
}

func TestSessionUsageRetriesSQLiteWriterContention(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "usage.db")
	store, err := sqlstore.New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	observer := &notifyBusyStore{Storage: store, busy: make(chan struct{})}
	o := &Orchestrator{store: observer}
	admission := sessionUsageAdmission{id: "usage-locked", started: time.Now().UTC()}
	if err := o.writeSessionUsage(ctx, admission, sessionUsageRecord{Incomplete: true}, time.Time{}); err != nil {
		t.Fatal(err)
	}

	writer, err := sql.Open("sqlite", path)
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
	ended := time.Now().UTC()
	result := make(chan error, 1)
	go func() {
		result <- o.writeSessionUsage(ctx, admission, sessionUsageRecord{Context: RequestContext{InputTokens: 42}}, ended)
	}()
	select {
	case <-observer.busy:
	case err := <-result:
		t.Fatalf("usage write returned before observing contention: %v", err)
	case <-time.After(4 * time.Second):
		t.Fatal("contention was not observed")
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	trace, err := store.GetTrace(ctx, admission.id)
	if err != nil {
		t.Fatal(err)
	}
	var got sessionUsageRecord
	if err := decodeUsageRecord(trace.Output, &got); err != nil {
		t.Fatal(err)
	}
	if got.Incomplete || got.Context.InputTokens != 42 || !trace.EndedAt.Equal(ended) {
		t.Fatalf("final usage did not replace admission: %+v, ended %s", got, trace.EndedAt)
	}
}
