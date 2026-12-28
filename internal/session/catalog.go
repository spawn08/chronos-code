package session

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" driver used by the session stores
)

// Every project keeps its conversations in its own sessions.db under
// <home>/projects/<name>-<id>/. The catalog reads them all, read-only, so an
// earlier conversation can be found from any folder, like one sessions
// directory for the whole installation.

// HistoryMessage is one user message or reply of an earlier session.
type HistoryMessage struct {
	Seq     int64
	Role    string
	Content string
}

// HistorySession is an earlier session with its conversation text.
type HistorySession struct {
	ID          string
	Status      string
	Title       string
	ProjectRoot string
	Database    string
	Created     time.Time
	Updated     time.Time
	Messages    []HistoryMessage
}

type projectDatabase struct {
	path, root string
	modified   time.Time
}

// projectDatabases lists the session databases under home, most recently
// written first. A database is never newer than its last write, which lets
// a search stop early.
func projectDatabases(home, skip string) []projectDatabase {
	dirs, _ := os.ReadDir(filepath.Join(home, "projects"))
	var out []projectDatabase
	skip = filepath.Clean(skip)
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		dir := filepath.Join(home, "projects", d.Name())
		db := filepath.Join(dir, "sessions.db")
		info, err := os.Stat(db)
		if err != nil || !info.Mode().IsRegular() || filepath.Clean(db) == skip {
			continue
		}
		modified := info.ModTime()
		if wal, err := os.Stat(db + "-wal"); err == nil && wal.ModTime().After(modified) {
			modified = wal.ModTime()
		}
		root := ""
		if data, err := os.ReadFile(filepath.Join(dir, "project.json")); err == nil {
			var meta struct {
				Root string `json:"root"`
			}
			if json.Unmarshal(data, &meta) == nil {
				root = meta.Root
			}
		}
		out = append(out, projectDatabase{path: db, root: root, modified: modified})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].modified.After(out[j].modified) })
	return out
}

func openHistory(ctx context.Context, path string) (*sql.DB, error) {
	// query_only: the catalog never writes another project's database.
	// A plain path, as the session stores use, also works for Windows drive paths.
	dsn := path + "?_pragma=busy_timeout(2000)&_pragma=query_only(1)&_time_format=sqlite"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	return db, nil
}

func readSessions(ctx context.Context, db *sql.DB, tenant, where string, args ...any) ([]HistorySession, error) {
	rows, err := db.QueryContext(ctx, `SELECT id, status, metadata, created_at, updated_at FROM sessions WHERE tenant_id=? `+where, append([]any{tenant}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HistorySession
	for rows.Next() {
		var s HistorySession
		var meta sql.NullString
		if err := rows.Scan(&s.ID, &s.Status, &meta, &s.Created, &s.Updated); err != nil {
			return nil, err
		}
		var m map[string]any
		if meta.Valid && json.Unmarshal([]byte(meta.String), &m) == nil {
			s.Title, _ = m["title"].(string)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// readMessages fills in the user messages and replies of sessions.
func readMessages(ctx context.Context, db *sql.DB, sessions []HistorySession) error {
	if len(sessions) == 0 {
		return nil
	}
	index := make(map[string]int, len(sessions))
	args := make([]any, 0, len(sessions))
	for i, s := range sessions {
		index[s.ID] = i
		args = append(args, s.ID)
	}
	rows, err := db.QueryContext(ctx, `SELECT session_id, seq_num, payload FROM events WHERE type='chat_message' AND session_id IN (?`+
		strings.Repeat(",?", len(args)-1)+`) ORDER BY session_id, seq_num`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var seq int64
		var payload sql.NullString
		if err := rows.Scan(&id, &seq, &payload); err != nil {
			return err
		}
		var m struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		}
		if !payload.Valid || json.Unmarshal([]byte(payload.String), &m) != nil || (m.Role != "user" && m.Role != "assistant") || strings.TrimSpace(m.Content) == "" {
			continue
		}
		i := index[id]
		sessions[i].Messages = append(sessions[i].Messages, HistoryMessage{Seq: seq, Role: m.Role, Content: m.Content})
	}
	return rows.Err()
}

// RecentHistory returns up to limit of the newest sessions with a
// conversation, from every project database under home except skip (the
// caller's own, already open). Unreadable databases are left out.
func RecentHistory(ctx context.Context, home, skip, tenant string, limit int) ([]HistorySession, error) {
	var out []HistorySession
	for _, p := range projectDatabases(home, skip) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if len(out) >= limit && p.modified.Before(out[limit-1].Created) {
			break // older databases hold only older sessions
		}
		db, err := openHistory(ctx, p.path)
		if err != nil {
			continue
		}
		sessions, err := readSessions(ctx, db, tenant, `ORDER BY created_at DESC LIMIT ?`, limit)
		if err == nil {
			err = readMessages(ctx, db, sessions)
		}
		_ = db.Close()
		if err != nil {
			continue
		}
		for _, s := range sessions {
			if len(s.Messages) == 0 {
				continue
			}
			s.ProjectRoot, s.Database = p.root, p.path
			out = append(out, s)
		}
		sort.SliceStable(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
		if len(out) > limit {
			out = out[:limit]
		}
	}
	return out, nil
}

// FindHistory looks for one session in the project databases under home,
// preferring hint (a database a search returned it from).
func FindHistory(ctx context.Context, home, skip, tenant, id, hint string) (*HistorySession, error) {
	databases := projectDatabases(home, skip)
	if hint != "" {
		sort.SliceStable(databases, func(i, j int) bool { return databases[i].path == hint && databases[j].path != hint })
	}
	for _, p := range databases {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		db, err := openHistory(ctx, p.path)
		if err != nil {
			continue
		}
		sessions, err := readSessions(ctx, db, tenant, `AND id=?`, id)
		if err == nil && len(sessions) == 1 {
			err = readMessages(ctx, db, sessions)
			_ = db.Close()
			if err != nil {
				return nil, fmt.Errorf("read session %s: %w", id, err)
			}
			s := sessions[0]
			s.ProjectRoot, s.Database = p.root, p.path
			return &s, nil
		}
		_ = db.Close()
	}
	return nil, fmt.Errorf("session %s not found in any project", id)
}
