package memory

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spawn08/chronos/engine/tool"
	"github.com/spawn08/chronos/storage"
)

func TestNoteRevisionsAndPartitions(t *testing.T) {
	s := openTestLayerStore(t)
	ctx := storage.WithTenant(t.Context(), "a")
	o := layerTestOptions()
	for rev := int64(0); rev < 5; rev++ {
		for _, scope := range []Scope{ScopeUser, ScopeProject} {
			n := Note{Scope: scope, Revision: rev, Markdown: fmt.Sprintf("- %s %d", scope, rev+1)}
			if err := s.WriteNote(ctx, o, n); err != nil {
				t.Fatal(err)
			}
		}
	}
	otherUser, otherProject := o, o
	otherUser.UserID, otherProject.ProjectID = "b", "elsewhere"
	for _, tc := range []struct {
		ctx   context.Context
		o     LayerOptions
		scope Scope
		want  int64
	}{
		{ctx, otherProject, ScopeUser, 5}, {ctx, otherUser, ScopeProject, 5},
		{ctx, otherUser, ScopeUser, 0}, {ctx, otherProject, ScopeProject, 0},
		{storage.WithTenant(ctx, "b"), o, ScopeUser, 0}, {storage.WithTenant(ctx, "b"), o, ScopeProject, 0},
	} {
		n, err := s.ReadNote(tc.ctx, tc.o, tc.scope, 0)
		if err != nil || n.Revision != tc.want {
			t.Fatalf("current: %+v, %v; want revision %d", n, err, tc.want)
		}
		n, err = s.ReadNote(tc.ctx, tc.o, tc.scope, 2)
		if tc.want == 0 {
			if err == nil || n.Markdown != "" || s.WriteNote(tc.ctx, tc.o, Note{Scope: tc.scope, Revision: 5, Markdown: "overwrite"}) == nil {
				t.Fatal("cross-partition backup or overwrite")
			}
		} else if err != nil || n.Markdown != "- "+string(tc.scope)+" 2" {
			t.Fatalf("backup: %+v, %v", n, err)
		}
	}
	if _, err := s.ReadNote(ctx, o, ScopeUser, 1); err == nil {
		t.Fatal("older than three backups retained")
	}
	if err := s.WriteNote(ctx, o, Note{Scope: ScopeUser, Revision: 5, Markdown: ""}); err != nil {
		t.Fatal(err)
	}
	n, err := s.ReadNote(ctx, o, ScopeUser, 0)
	if err != nil || n.Revision != 6 || n.Markdown != "" {
		t.Fatalf("clear: %+v %v", n, err)
	}
	if records := mustLayerRecall(t, s, ctx, o, LayerQuery{Scope: ScopeUser}); len(records) != 0 {
		t.Fatalf("note leaked into layered recall: %+v", records)
	}
}

func TestNoteConcurrentCompareAndSwap(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "memory.db")
	results := make(chan error, 2)
	for i := range 2 {
		s, err := OpenLayerStore(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		go func() {
			results <- s.WriteNote(ctx, layerTestOptions(), Note{Scope: ScopeProject, Revision: 0, Markdown: fmt.Sprint(i)})
		}()
	}
	first, second := <-results, <-results
	if (first == nil) == (second == nil) || !strings.Contains(fmt.Sprint(first, second), "conflict") {
		t.Fatalf("expected one conflict, got %v, %v", first, second)
	}
}

func TestNoteBoundsAndEffects(t *testing.T) {
	s := openTestLayerStore(t)
	o := layerTestOptions()
	for _, text := range []string{strings.Repeat("界", MaxNoteBytes/3+1), strings.Repeat("x\n", 41), "\xff", "\x00", "\x1b[0m", "\u202e", "- password=not-a-real-password", "Bearer sample", "sk-" + strings.Repeat("z", 40)} {
		if err := s.WriteNote(t.Context(), o, Note{Scope: ScopeUser, Revision: 0, Markdown: text}); err == nil || strings.Contains(err.Error(), text) {
			t.Fatalf("accepted or echoed unsafe note: %v", err)
		}
	}
	for _, scope := range []Scope{ScopeOrganization, ScopeTenant, "../user", ""} {
		if err := s.WriteNote(t.Context(), o, Note{Scope: scope, Revision: 0, Markdown: "no"}); err == nil {
			t.Fatalf("accepted scope %q", scope)
		}
	}
	if err := s.WriteNote(tool.WithEffectGrant(t.Context(), tool.EffectRead), o, Note{Scope: ScopeUser, Revision: 0, Markdown: "no"}); err == nil {
		t.Fatal("read-only grant allowed write")
	}
	if _, err := s.ReadNote(tool.WithEffectGrant(t.Context()), o, ScopeUser, 0); err == nil {
		t.Fatal("empty grant allowed read")
	}
	if err := s.WriteNote(t.Context(), o, Note{Scope: ScopeUser, Revision: 0, Markdown: strings.Repeat("界", MaxNoteBytes/3)}); err != nil {
		t.Fatal(err)
	}
}

func TestNoteNearFull(t *testing.T) {
	for _, tc := range []struct {
		text  string
		lines int
		full  bool
	}{
		{"", 0, false},
		{strings.Repeat("界", 384), 1, false}, // 1152 UTF-8 bytes
		{strings.Repeat("界", 384) + "!", 1, true},
		{strings.Repeat("- x\n", 30), 30, false},
		{strings.Repeat("- x\n", 30) + "- y", 31, true},
		{strings.Repeat("- x\n", MaxNoteLines), MaxNoteLines, true},
	} {
		n := Note{Markdown: tc.text}
		if n.Lines() != tc.lines || n.NearFull() != tc.full || n.validate() != nil {
			t.Errorf("%d bytes: lines=%d near full=%v, want %d, %v", len(tc.text), n.Lines(), n.NearFull(), tc.lines, tc.full)
		}
	}
}
