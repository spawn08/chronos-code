package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Automatic recall has a different contract from explicit Recall: a prompt is
// not a literal AND query. Bound the search expression, ignore conversational
// glue, and count distinct hits so repetition cannot manufacture relevance.
func contextTerms(query string) []string {
	var terms []string
	seen := make(map[string]bool)
	for _, word := range tokenize(query) {
		switch word {
		case "the", "this", "that", "these", "those", "an", "and", "or", "of", "in", "on", "at", "to", "for", "from", "by",
			"with", "about", "as", "it", "its", "is", "are", "was", "be", "been", "have", "has", "do", "does",
			"did", "how", "what", "where", "why", "when", "which", "we", "you", "my", "our", "me", "us", "can", "could",
			"would", "should", "will", "please", "help", "thanks", "yes", "ok", "continue", "again", "now", "just", "use", "using", "need", "want", "task", "outcome", "completed":
			continue
		}
		if !seen[word] {
			terms = append(terms, word)
			seen[word] = true
			if len(terms) == 12 {
				break
			}
		}
	}
	return terms
}

// contextEntry is the prompt projection, not the administrative/tool API.
// Keep attribution and the ID for forgetting, but omit partition identifiers,
// duplicate timestamps and status flags that are constant for active rows.
type contextEntry struct {
	ID        string   `json:"id"`
	Scope     Scope    `json:"scope"`
	Kind      Kind     `json:"kind"`
	Content   string   `json:"content"`
	Steps     []string `json:"steps,omitempty"`
	Source    string   `json:"source"`
	Revision  string   `json:"revision"`
	Date      string   `json:"date"`
	hits      int
	automatic bool
	created   int64
}

// TaskOutcomeRevision identifies bounded automatic task history.
const TaskOutcomeRevision = "task-outcome/v1"

// RecallContext searches all configured exact partitions in a single snapshot.
// The returned JSON array is only for turn-scoped pins. Explicit searches keep
// their literal matching, full provenance and ranked-prefix budget semantics.
func (s *LayerStore) RecallContext(ctx context.Context, options LayerOptions, query string) (string, int, error) {
	o, err := normalizeLayerOptions(options)
	if err != nil {
		return "", 0, err
	}
	if err := layerText("query", query, 1024, false); err != nil {
		return "", 0, err
	}
	terms := contextTerms(query)
	if len(terms) == 0 {
		return "", 0, nil
	}
	tenant, _, err := layerPartition(ctx, o, ScopeTenant)
	if err != nil {
		return "", 0, err
	}
	quoted := make([]string, len(terms))
	for i, term := range terms {
		quoted[i] = `"` + term + `"`
	}
	now := time.Now()
	// Never automatically replay raw failures, current-session history, or
	// old task transcripts. These are still available via explicit recall.
	rows, err := s.db.QueryContext(ctx, `SELECT m.id, m.scope, m.kind, m.content, m.steps, m.source, m.revision, m.created_at
		FROM layer_memories_fts JOIN layer_memories m ON m.row_id = layer_memories_fts.rowid
		WHERE layer_memories_fts MATCH ? AND m.tenant_id = ? AND m.invalidated = 0
		AND (m.expires_at IS NULL OR m.expires_at > ?) AND (? OR m.kind != 'semantic')
		AND ((m.scope = 'tenant' AND m.scope_id = '') OR (m.scope_id != '' AND (
			(m.scope = 'project' AND m.scope_id = ?) OR (m.scope = 'user' AND m.scope_id = ?) OR
			(m.scope = 'organization' AND m.scope_id = ? AND m.published = 1))))
		AND (m.kind != 'episodic' OR m.revision != ? OR
			(m.session_id != ? AND m.created_at >= ? AND instr(m.content, char(10) || 'Outcome (completed): ') > 0))
		ORDER BY (m.kind = 'episodic' AND m.revision = ?), bm25(layer_memories_fts), m.created_at DESC, m.id LIMIT ?`,
		strings.Join(quoted, " OR "), tenant, now.UnixNano(), o.SemanticEnabled,
		o.ProjectID, o.UserID, o.OrganizationID, TaskOutcomeRevision, o.SessionID,
		now.Add(-30*24*time.Hour).UnixNano(), TaskOutcomeRevision, min(MaxLayerRecords, max(16, 4*o.Budget.MaxRecords)))
	if err != nil {
		return "", 0, fmt.Errorf("layer memory: context recall: %w", err)
	}
	defer rows.Close()
	var candidates []contextEntry
	for rows.Next() {
		var e contextEntry
		var steps string
		if err := rows.Scan(&e.ID, &e.Scope, &e.Kind, &e.Content, &steps, &e.Source, &e.Revision, &e.created); err != nil {
			return "", 0, fmt.Errorf("layer memory: scan context: %w", err)
		}
		e.Date = time.Unix(0, e.created).UTC().Format(time.DateOnly)
		if err := json.Unmarshal([]byte(steps), &e.Steps); err != nil {
			return "", 0, fmt.Errorf("layer memory: decode context steps: %w", err)
		}
		e.automatic = e.Kind == KindEpisodic && e.Revision == TaskOutcomeRevision
		text := e.Content
		if e.automatic {
			// A generic word in a previous answer is not a task match.
			request, outcome, _ := strings.Cut(strings.TrimPrefix(text, "Task: "), "\nOutcome (completed): ")
			if _, command, _ := ParseIntent(request); command || strings.TrimSpace(outcome) == "" || strings.Contains(outcome, "\nOutcome (") {
				continue
			}
			text = request
		}
		words := termFreqs(tokenize(text + " " + strings.Join(e.Steps, " ")))
		for _, term := range terms {
			if words[term] > 0 {
				e.hits++
			}
		}
		minHits := 1
		if len(terms) >= 3 || (e.automatic && len(terms) > 1) {
			minHits = 2
		}
		if e.hits < minHits {
			continue
		}
		candidates = append(candidates, e)
	}
	if err := rows.Err(); err != nil {
		return "", 0, fmt.Errorf("layer memory: iterate context: %w", err)
	}
	return packContext(candidates, o.Budget)
}

func packContext(candidates []contextEntry, budget RetrievalBudget) (string, int, error) {
	// Keep BM25 ordering for ties; prefer explicit knowledge over transcripts.
	sort.SliceStable(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.automatic != b.automatic {
			return !a.automatic
		}
		if a.hits != b.hits {
			return a.hits > b.hits
		}
		// A short, obsolete answer must not win because of BM25 length normalization.
		return a.automatic && a.created > b.created
	})
	var data strings.Builder
	data.WriteByte('[')
	seen := make(map[string]bool)
	count := 0
	for _, e := range candidates {
		key := strings.TrimSpace(e.Content) + "\x00" + strings.Join(e.Steps, "\x00")
		if seen[key] {
			continue
		}
		encoded, err := json.Marshal(e)
		if err != nil {
			return "", 0, fmt.Errorf("layer memory: encode context: %w", err)
		}
		comma := count > 0
		size := data.Len() + len(encoded) + 1
		if comma {
			size++
		}
		if size > budget.MaxBytes {
			continue
		}
		if comma {
			data.WriteByte(',')
		}
		data.Write(encoded)
		seen[key] = true
		count++
		// Automatic outcomes sort last; include at most one.
		if count == budget.MaxRecords || e.automatic {
			break
		}
	}
	if count == 0 {
		return "", 0, nil
	}
	data.WriteByte(']')
	return data.String(), count, nil
}
