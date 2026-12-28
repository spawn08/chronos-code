package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spawn08/chronos/storage"
	"github.com/spawn08/chronos/storage/adapters/sqlite"
)

func seedSession(t *testing.T, o *Orchestrator, ctx context.Context, id, status string, created time.Time, messages ...string) {
	t.Helper()
	agentID := o.ActiveAgent().ID
	if err := o.store.CreateSession(ctx, &storage.Session{ID: id, AgentID: agentID, Status: status, CreatedAt: created, UpdatedAt: created}); err != nil {
		t.Fatal(err)
	}
	for i, text := range messages {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		if err := o.store.AppendEvent(ctx, &storage.Event{ID: fmt.Sprintf("%s-%d", id, i), SessionID: id, SeqNum: int64(i + 1), Type: "chat_message",
			Payload: map[string]any{"role": role, "content": text}, CreatedAt: created}); err != nil {
			t.Fatal(err)
		}
	}
}

func searchResult(t *testing.T, o *Orchestrator, ctx context.Context, args map[string]any) map[string]any {
	t.Helper()
	got, err := o.ExecuteTool(ctx, searchSessionsName, args)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(got)
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestSearchSessionsFindsEarlierConversation(t *testing.T) {
	o := newLayerTestOrchestrator(t, managedTestConfig(t))
	base := time.Now().Add(-time.Hour)
	ctx := t.Context()
	// The terminal crashed after the reply: the session never finished.
	seedSession(t, o, ctx, "sess_songs", "running", base, "Give me a list of 5 classic rock songs", "1. Stairway to Heaven — Led Zeppelin\n2. Hotel California — Eagles")
	seedSession(t, o, ctx, "sess_other", "completed", base.Add(time.Minute), "Fix the flaky parser test", "Done: the parser test now waits for the index.")
	seedSession(t, o, storage.WithTenant(ctx, "tenant-b"), "sess_private", "completed", base, "Which songs should I play?", "Private list")
	seedSession(t, o, ctx, "current", "running", base.Add(2*time.Minute), "What songs did you list in our previous session?")

	out := searchResult(t, o, storage.WithSession(ctx, "current"), map[string]any{"query": "What were the songs you listed for me in our previous session?"})
	sessions := out["sessions"].([]any)
	if len(sessions) != 1 {
		t.Fatalf("want the songs session only: %v", out)
	}
	hit := sessions[0].(map[string]any)
	text := fmt.Sprint(hit)
	if hit["session_id"] != "sess_songs" || !strings.Contains(text, "Hotel California") || hit["status"] != "running" {
		t.Fatalf("reply of the matching request missing: %v", hit)
	}
	if strings.Contains(fmt.Sprint(out), "Private list") || strings.Contains(fmt.Sprint(out), "current") && strings.Contains(fmt.Sprint(out), "\"session_id\":\"current\"") {
		t.Fatal("tenant leak or current session listed")
	}

	recent := searchResult(t, o, storage.WithSession(ctx, "current"), map[string]any{"limit": 1})
	list := recent["sessions"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["session_id"] != "sess_other" || recent["next_offset"] == nil {
		t.Fatalf("recent listing: %v", recent)
	}
	page := searchResult(t, o, storage.WithSession(ctx, "current"), map[string]any{"limit": 1, "offset": 1})
	if got := page["sessions"].([]any); len(got) != 1 || got[0].(map[string]any)["session_id"] != "sess_songs" {
		t.Fatalf("second page: %v", page)
	}
	if none := searchResult(t, o, storage.WithSession(ctx, "current"), map[string]any{"query": "kubernetes"}); len(none["sessions"].([]any)) != 0 || none["hint"] == nil {
		t.Fatalf("unrelated query matched: %v", none)
	}
}

func TestSessionSearchTerms(t *testing.T) {
	if got := sessionSearchTerms("What were the songs you listed for me in our previous session?"); strings.Join(got, ",") != "songs" {
		t.Fatalf("terms %v", got)
	}
	if got := sessionSearchTerms("the previous session"); len(got) == 0 {
		t.Fatal("common words alone found nothing to search")
	}
	if sessionTermScore("one song only", []string{"songs"}) != 1 {
		t.Fatal("plural query missed singular text")
	}
	if got := sessionExcerpt("äöü "+strings.Repeat("x", 900)+" target", strings.ToLower("äöü "+strings.Repeat("x", 900)+" target"), []string{"target"}); !strings.Contains(got, "target") || !strings.HasPrefix(got, "…") {
		t.Fatalf("excerpt %q", got)
	}
}

// otherProject writes a session into another project's database under the
// data home, as a session started from a different folder would.
func otherProject(t *testing.T, name, root string, tenant string, created time.Time, id string, messages ...string) {
	t.Helper()
	dir := filepath.Join(os.Getenv("CHRONOS_CODE_DATA_HOME"), "projects", name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "project.json"), []byte(`{"id":"`+name+`","root":"`+root+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := sqlite.New(filepath.Join(dir, "sessions.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := storage.WithTenant(t.Context(), tenant)
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateSession(ctx, &storage.Session{ID: id, AgentID: "chronos-code", Status: "running", CreatedAt: created, UpdatedAt: created}); err != nil {
		t.Fatal(err)
	}
	for i, text := range messages {
		role := []string{"user", "assistant"}[i%2]
		if err := store.AppendEvent(ctx, &storage.Event{ID: fmt.Sprintf("%s-%d", id, i), SessionID: id, SeqNum: int64(i + 1), Type: "chat_message",
			Payload: map[string]any{"role": role, "content": text}, CreatedAt: created}); err != nil {
			t.Fatal(err)
		}
	}
	// A tool result is not part of the conversation shown across projects.
	if err := store.AppendEvent(ctx, &storage.Event{ID: id + "-tool", SessionID: id, SeqNum: int64(len(messages) + 1), Type: "chat_message",
		Payload: map[string]any{"role": "tool", "content": "secret tool output"}, CreatedAt: created}); err != nil {
		t.Fatal(err)
	}
}

func TestSearchSessionsAcrossProjects(t *testing.T) {
	o := newLayerTestOrchestrator(t, managedTestConfig(t))
	ctx := storage.WithSession(t.Context(), "current")
	base := time.Now().Add(-time.Hour)
	otherProject(t, "home-folder-1", "/Users/me", storage.DefaultTenant, base, "sess_home", "List 3 jazz songs", "1. So What\n2. Take Five\n3. Blue Monk")
	otherProject(t, "shared-2", "/srv/shared", "tenant-b", base, "sess_tenant_b", "Which jazz songs?", "Private")
	if err := os.WriteFile(filepath.Join(os.Getenv("CHRONOS_CODE_DATA_HOME"), "projects", "broken"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	out := searchResult(t, o, ctx, map[string]any{"query": "jazz songs"})
	sessions := out["sessions"].([]any)
	if len(sessions) != 1 || out["scope"] != "all projects" {
		t.Fatalf("want the other project's session: %v", out)
	}
	hit := sessions[0].(map[string]any)
	if hit["session_id"] != "sess_home" || hit["project"] != "/Users/me" || !strings.Contains(fmt.Sprint(hit), "Take Five") || hit["this_project"] != nil {
		t.Fatalf("bad hit: %v", hit)
	}
	got, err := o.ExecuteTool(ctx, "read_history", map[string]any{"session_id": "sess_home"})
	if err != nil {
		t.Fatal(err)
	}
	text := fmt.Sprint(got)
	if !strings.Contains(text, "Blue Monk") || !strings.Contains(text, "/Users/me") || strings.Contains(text, "secret tool output") {
		t.Fatalf("read_history across projects: %s", text)
	}
	if _, err := o.ExecuteTool(ctx, "read_history", map[string]any{"session_id": "sess_tenant_b"}); err == nil {
		t.Fatal("read another tenant's session")
	}
	if _, err := o.ExecuteTool(storage.WithTenant(ctx, "tenant-b"), "read_history", map[string]any{"session_id": "sess_home"}); err == nil {
		t.Fatal("tenant request read local sessions of other projects")
	}

	o.SetProjectHistoryOnly()
	if out := searchResult(t, o, ctx, map[string]any{"query": "jazz songs"}); len(out["sessions"].([]any)) != 0 || out["scope"] != "this project" {
		t.Fatalf("server searched other projects: %v", out)
	}
	if _, err := o.ExecuteTool(ctx, "read_history", map[string]any{"session_id": "sess_home"}); err == nil {
		t.Fatal("server read another project")
	}
}
