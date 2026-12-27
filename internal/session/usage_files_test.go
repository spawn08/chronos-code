package session

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spawn08/chronos/storage"
)

func TestUsageFilesConcurrentCallsAndIdentity(t *testing.T) {
	files := UsageFiles(filepath.Join(t.TempDir(), "usage"))
	ctx := storage.WithTenant(t.Context(), "tenant\x00one")
	other := storage.WithTenant(t.Context(), "tenant")
	id := "../same-session"
	stamp := time.Now().UTC()
	for _, call := range []string{"call-a", "call-b"} {
		t.Run(call, func(t *testing.T) {
			t.Parallel()
			trace := &storage.Trace{ID: call, SessionID: id, Kind: UsageTraceKind, StartedAt: stamp, Output: "admitted"}
			if err := files.Write(ctx, trace); err != nil {
				t.Fatal(err)
			}
			trace.Output, trace.EndedAt = "finished", stamp
			if err := files.Write(ctx, trace); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Cleanup(func() {
		ctx := context.WithoutCancel(ctx)
		other := context.WithoutCancel(other)
		// Unpublished files left by a killed process are never accounting records.
		if err := os.WriteFile(filepath.Join(files.dir(ctx, id), ".usage-crash"), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		placeholder := &storage.Trace{ID: "call-a", Kind: UsageTraceKind, Output: "stale admission"}
		got, err := files.Traces(ctx, id, []*storage.Trace{placeholder})
		if err != nil || len(got) != 2 {
			t.Fatalf("records = %v, %v", got, err)
		}
		for _, trace := range got {
			if string(trace.Output.(json.RawMessage)) != `"finished"` || !trace.EndedAt.Equal(stamp) {
				t.Fatalf("invalid terminal usage: %+v", trace)
			}
		}
		if got, err := files.Traces(other, id, nil); err != nil || len(got) != 0 {
			t.Fatalf("other tenant saw %v, %v", got, err)
		}
		if got, err := files.Traces(ctx, "different", nil); err != nil || len(got) != 0 {
			t.Fatalf("other session saw %v, %v", got, err)
		}
	})
}
