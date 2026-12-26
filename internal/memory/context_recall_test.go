package memory

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/spawn08/chronos/storage"
)

func TestRecallContextNaturalPromptAndBudget(t *testing.T) {
	s := openTestLayerStore(t)
	ctx := context.Background()
	o := layerTestOptions()
	input := layerTestInput(KindProcedural, ScopeProject)
	input.Content = "compiler cache <reset>" + strings.Repeat(" ", 1000)
	input.Steps = []string{"clear compiler cache"}
	mustLayerRecord(t, s, ctx, o, input)
	input.Content = "compiler <reset>"
	input.Steps = []string{"clear cache"}
	mustLayerRecord(t, s, ctx, o, input)
	input.Scope = ScopeUser
	mustLayerRecord(t, s, ctx, o, input)
	input.Content = "unrelated"
	input.Steps = []string{"clear the cache"}
	mustLayerRecord(t, s, ctx, o, input)
	o.Budget = RetrievalBudget{MaxRecords: 5, MaxBytes: 500}
	query := "How should we reset the compiler cache for deployments?"
	data, n, err := s.RecallContext(ctx, o, query)
	if err != nil || n != 1 || len(data) > 500 || !json.Valid([]byte(data)) || !strings.Contains(data, `"id":"mem_`) || !strings.Contains(data, "clear cache") || strings.Contains(data, "session_id") {
		t.Fatalf("pin=%s count=%d err=%v", data, n, err)
	}
	// A duplicate can have a shorter scope label. Test the exact boundary
	// on a single partition, independently of which duplicate was newer.
	o.ProjectID = ""
	data, _, err = s.RecallContext(ctx, o, query)
	if err != nil {
		t.Fatal(err)
	}
	for _, delta := range []int{0, -1} {
		o.Budget.MaxBytes = len(data) + delta
		_, n, err := s.RecallContext(ctx, o, query)
		if err != nil || n != 1+delta {
			t.Fatalf("exact byte boundary %d: n=%d, %v", delta, n, err)
		}
	}
	if got := mustLayerRecall(t, s, ctx, layerTestOptions(), LayerQuery{Scope: ScopeProject, Query: query}); len(got) != 0 {
		t.Fatal("explicit literal query broadened")
	}
}

func TestRecallContextPartitionsAndFreshness(t *testing.T) {
	s := openTestLayerStore(t)
	ctx := storage.WithTenant(context.Background(), "tenant-a")
	o := layerTestOptions()
	for _, scope := range []Scope{ScopeProject, ScopeTenant, ScopeUser, ScopeOrganization} {
		input := layerTestInput(KindProcedural, scope)
		input.Content = "compiler " + string(scope)
		mustLayerRecord(t, s, ctx, o, input)
	}
	enabled := o
	enabled.SemanticEnabled = true
	input := layerTestInput(KindSemantic, ScopeTenant)
	input.Content = "compiler hidden"
	mustLayerRecord(t, s, ctx, enabled, input)
	input = layerTestInput(KindEpisodic, ScopeProject)
	input.Content = "compiler forgotten"
	r := mustLayerRecord(t, s, ctx, o, input)
	if err := s.Forget(ctx, o, ScopeProject, r.ID); err != nil {
		t.Fatal(err)
	}
	expired := time.Now().Add(-time.Hour)
	input.ExpiresAt = &expired
	mustLayerRecord(t, s, ctx, o, input)
	other := LayerOptions{UserID: "other", ProjectID: "other"}
	for _, tc := range []struct {
		ctx  context.Context
		o    LayerOptions
		want int
	}{{ctx, o, 4}, {ctx, enabled, 5}, {ctx, other, 1}, {storage.WithTenant(ctx, "tenant-b"), o, 0}} {
		data, n, err := s.RecallContext(tc.ctx, tc.o, "compiler")
		if err != nil || n != tc.want {
			t.Fatalf("want %d, got %d: %s, %v", tc.want, n, data, err)
		}
	}
}

func TestRecallContextEpisodeQuality(t *testing.T) {
	s := openTestLayerStore(t)
	ctx := context.Background()
	o := layerTestOptions()
	for _, tc := range []struct {
		session, request, status, outcome string
		old                               bool
	}{
		{"older", "compiler cache", "completed", "stale", true},
		{"failed", "compiler cache", "failed", "no", false},
		{"canceled", "compiler cache", "canceled", "no", false},
		{o.SessionID, "compiler cache", "completed", "in history", false},
		{"previous", "remember: compiler cache", "completed", "private", false},
		{"previous", "something else", "completed", "compiler cache", false},
		{"previous", "compiler cache", "completed", "obsolete", false},
		{"previous", "compiler cache", "completed", "successful check with detailed results", false},
	} {
		input := layerTestInput(KindEpisodic, ScopeProject)
		input.Content = "Task: " + tc.request + "\nOutcome (" + tc.status + "): " + tc.outcome
		input.Revision = TaskOutcomeRevision
		writer := o
		writer.SessionID = tc.session
		r := mustLayerRecord(t, s, ctx, writer, input)
		if tc.old {
			if _, err := s.db.ExecContext(ctx, `UPDATE layer_memories SET created_at = 0 WHERE id = ?`, r.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, q := range []string{"thanks", "continue", "how do we", "compiler syntax", "***"} {
		if data, _, err := s.RecallContext(ctx, o, q); err != nil || data != "" {
			t.Fatalf("noise %q: %q %v", q, data, err)
		}
	}
	data, n, err := s.RecallContext(ctx, o, "please explain the compiler cache")
	if err != nil || n != 1 || !strings.Contains(data, "successful") {
		t.Fatalf("got %q, %v", data, err)
	}
	if got := mustLayerRecall(t, s, ctx, o, LayerQuery{Scope: ScopeProject}); len(got) != 8 {
		t.Fatalf("explicit history lost: %d", len(got))
	}
}

func TestRankedNotesAreScopedAndRetriesIdempotent(t *testing.T) {
	s := NewStore(t.TempDir())
	text := "compiler " + strings.Repeat("雪", 50)
	r, err := s.Add(CategoryProject, text)
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.Add(CategoryProject, text)
	if err != nil || r.ID != again.ID {
		t.Fatalf("retry: %v %v", again, err)
	}
	if _, err := s.Add(CategoryFeedback, text); err != nil {
		t.Fatal(err)
	}
	ranked := s.ForContext(WithRankedRecall(context.Background()))
	got, err := ranked.Recall("please explain compiler", 5)
	if err != nil || len(got) != 1 || !utf8.ValidString(got[0].Record.Content) {
		t.Fatalf("ranked: %+v %v", got, err)
	}
	if block, err := ranked.ContextBlock(5); err != nil || block != "" {
		t.Fatalf("ranked recent fallback: %q %v", block, err)
	}
	if block, err := s.ContextBlock(5); err != nil || !utf8.ValidString(block) || strings.Count(block, "compiler") != 1 {
		t.Fatalf("recent notes: %q %v", block, err)
	}
	if got, err := s.Recall("compiler", 5); err != nil || len(got) != 2 || got[0].Record.Content != text {
		t.Fatalf("explicit notes: %+v %v", got, err)
	}
}

func TestRecallContextCompactAttributionAndNoWorkForNoise(t *testing.T) {
	s := openTestLayerStore(t)
	ctx := context.Background()
	o := layerTestOptions()
	record := mustLayerRecord(t, s, ctx, o, layerTestInput(KindProcedural, ScopeProject))
	full, err := json.Marshal([]LayerRecord{record})
	if err != nil {
		t.Fatal(err)
	}
	data, n, err := s.RecallContext(ctx, o, "atlas")
	if err != nil || n != 1 || len(data) >= len(full) {
		t.Fatalf("context=%q, full=%s, err=%v", data, full, err)
	}
	for _, value := range []string{record.ID, record.Provenance.Source, record.Provenance.Revision, record.Content, record.Steps[0]} {
		if !strings.Contains(data, value) {
			t.Fatalf("lost attribution or steps in %q", data)
		}
	}
	t.Logf("procedural record: %d bytes full, %d bytes in prompt", len(full), len(data))
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if data, _, err := s.RecallContext(ctx, o, "please continue"); err != nil || data != "" {
		t.Fatalf("noise touched closed store: %q %v", data, err)
	}
}
