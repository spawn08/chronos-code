package memory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/spawn08/chronos/engine/tool"
)

// Note is one complete Markdown document. The host supplies all partition
// identities and the writing session; neither is part of the model projection.
type Note struct {
	Scope    Scope  `json:"scope"`
	Revision int64  `json:"revision"`
	Markdown string `json:"markdown"`
	// Path and Files describe a file-backed note: its MEMORY.md and the
	// other note files in the same directory.
	Path  string   `json:"path,omitempty"`
	Files []string `json:"files,omitempty"`
}

const (
	MaxNoteBytes = 1536
	MaxNoteLines = 40
)

// Lines counts a final newline as a terminator, not an extra line.
func (n Note) Lines() int {
	if n.Markdown == "" {
		return 0
	}
	return 1 + strings.Count(strings.TrimSuffix(n.Markdown, "\n"), "\n")
}

// NearFull flags notes using more than three quarters of either allowance.
func (n Note) NearFull() bool {
	return len(n.Markdown) > MaxNoteBytes*3/4 || n.Lines() > MaxNoteLines*3/4
}

// Fail closed on obvious credential material, even in example snippets. The
// runtime also applies the agent's configured output guardrails.
var noteSecret = regexp.MustCompile(`(?i)-----BEGIN .*PRIVATE KEY|AKIA[A-Z0-9]{16}|(?:sk-|gh[pousr]_|github_pat_)[a-z0-9_-]{12,}|bearer\s+\S+|(?:password|passwd|api[_ -]?key|secret|token)["']?\s*[:=]\s*\S|://[^/\s]+:[^/\s]+@`)

func (n Note) validate() error {
	text := n.Markdown
	if err := layerText("markdown", text, MaxNoteBytes, false); err != nil {
		return err
	}
	for _, r := range text {
		if (unicode.IsControl(r) && r != '\n' && r != '\t') || unicode.Is(unicode.Bidi_Control, r) {
			return fmt.Errorf("memory: unsafe control character")
		}
	}
	if n.Lines() > MaxNoteLines || noteSecret.MatchString(text) {
		return fmt.Errorf("memory: keep notes to %d lines without secrets", MaxNoteLines)
	}
	return nil
}

func notePartition(ctx context.Context, o LayerOptions, scope Scope, revision int64) (string, string, error) {
	if (scope != ScopeUser && scope != ScopeProject) || revision < 0 {
		return "", "", fmt.Errorf("memory: invalid note scope or revision")
	}
	return layerPartition(ctx, o, scope)
}

// ReadNote returns the current note (revision zero if never written) or one
// exact retained revision. Backups are never included in automatic context.
func (s *LayerStore) ReadNote(ctx context.Context, o LayerOptions, scope Scope, revision int64) (Note, error) {
	if err := tool.RequireEffects(ctx, tool.EffectRead); err != nil {
		return Note{}, err
	}
	tenant, id, err := notePartition(ctx, o, scope, revision)
	if err != nil {
		return Note{}, err
	}
	n := Note{Scope: scope}
	err = s.db.QueryRowContext(ctx, `SELECT revision, markdown FROM memory_notes
		WHERE tenant_id=? AND scope=? AND scope_id=? AND (?=0 OR revision=?)
		ORDER BY revision DESC LIMIT 1`, tenant, scope, id, revision, revision).Scan(&n.Revision, &n.Markdown)
	if errors.Is(err, sql.ErrNoRows) && revision == 0 {
		return n, nil
	}
	if err != nil {
		return Note{}, fmt.Errorf("memory: read note: %w", err)
	}
	if err := n.validate(); err != nil {
		return Note{}, err
	}
	return n, nil
}

// WriteNote compares the current revision and appends its replacement in a
// single SQLite statement, including across processes. The insert trigger keeps
// three backups. An empty replacement clears the note without resetting the CAS.
func (s *LayerStore) WriteNote(ctx context.Context, o LayerOptions, n Note) error {
	if err := tool.RequireEffects(ctx, tool.EffectExternalMutation); err != nil {
		return err
	}
	tenant, id, err := notePartition(ctx, o, n.Scope, n.Revision)
	if err != nil {
		return err
	}
	if err := layerText("session_id", o.SessionID, maxLayerMetadataBytes, true); err != nil {
		return err
	}
	if err := n.validate(); err != nil {
		return err
	}
	result, err := s.db.ExecContext(ctx, `INSERT INTO memory_notes(tenant_id, scope, scope_id, revision, markdown, session_id)
		SELECT ?1, ?2, ?3, ?4+1, ?5, ?6 WHERE ?4=COALESCE((SELECT MAX(revision)
		FROM memory_notes WHERE tenant_id=?1 AND scope=?2 AND scope_id=?3), 0)`,
		tenant, n.Scope, id, n.Revision, n.Markdown, o.SessionID)
	if err != nil {
		return fmt.Errorf("memory: write note: %w", err)
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		return fmt.Errorf("memory: revision conflict; read the current note and merge changes")
	}
	return nil
}

// ParseNoteArgs checks required fields even for clients without schema
// enforcement. Missing Markdown must not be mistaken for a request to clear.
func ParseNoteArgs(args map[string]any, write bool) (Note, error) {
	var note Note
	_, revision := args["revision"]
	text, markdown := args["markdown"].(string)
	if write {
		if len(args) != 3 || !revision || !markdown || !utf8.ValidString(text) || len(text) > MaxNoteBytes {
			return Note{}, fmt.Errorf("memory: expected scope, revision and bounded Markdown")
		}
	} else if len(args) != 1 && !(len(args) == 2 && revision) {
		return Note{}, fmt.Errorf("memory: expected scope and optional revision")
	}
	if _, ok := args["scope"].(string); !ok {
		return Note{}, fmt.Errorf("memory: scope required")
	}
	if err := decodeLayerArgs(args, &note); err != nil {
		return Note{}, err
	}
	return note, nil
}
