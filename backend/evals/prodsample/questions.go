package prodsample

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

// AskQuestion is an Analyst question as people asked it, for the engine's
// ask harness: the question, when it was asked and the day it was asked as
// of, if any.
type AskQuestion struct {
	Question string    `json:"question"`
	AskedAt  time.Time `json:"asked_at"`
	ValidAt  string    `json:"valid_at,omitempty"`
}

// AskQuestions samples questions asked of the Analyst's live ontologies, its
// own or through Founder, an agent or the MCP (tagged by origin; an agent
// key's, with no person, tagged asker:key), for keys a person writes:
// what a right answer holds depends on the load it read. Those asked of the
// sample company's ontology are tagged sample, as its load never changes, so
// a key written once stays right. Context says how production ended it.
func AskQuestions(ctx context.Context, db *sql.DB, o Options) (Set, error) {
	if err := o.Check(); err != nil {
		return Set{}, err
	}
	ext, args := externalOrKey("q.asked_by_user_id", "q.workspace_id", o.ExcludeDomains)
	q := `SELECT q.id, q.workspace_id, q.question, q.created_at, COALESCE(DATE_FORMAT(q.as_of, '%Y-%m-%d'), ''),
			q.status, q.origin, o.name = ?, q.asked_by_user_id IS NULL
		FROM foundry_questions q JOIN foundry_ontologies o ON o.id = q.ontology_id
		WHERE o.deleted_at IS NULL AND q.created_at >= ? AND ` + ext + `
		ORDER BY q.id`
	var cs []candidate
	skipped := map[string]int{}
	err := readOnly(ctx, db, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, q, append([]any{SampleOntologyName, o.Since}, args...)...)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var id, ws, question, validAt, status, origin string
			var at time.Time
			var sample, key bool
			if err := rows.Scan(&id, &ws, &question, &at, &validAt, &status, &origin, &sample, &key); err != nil {
				return err
			}
			if strings.TrimSpace(question) == "" {
				skipped["blank"]++
				continue
			}
			tags := []string{"prod", "origin:" + origin}
			if key {
				tags = append(tags, "asker:key")
			}
			if sample {
				tags = append(tags, "sample")
			} else {
				tags = append(tags, "own-data")
			}
			cs = append(cs, candidate{id: id, workspace: ws, make: func(s *Set) error {
				s.ToLabel = append(s.ToLabel, Row{ID: caseID("ask", id), Prompt: question, Tags: tags,
					Input:   mustJSON(AskQuestion{Question: question, AskedAt: at.UTC(), ValidAt: validAt}),
					Context: map[string]any{"production_status": status}})
				return nil
			}})
		}
		return rows.Err()
	})
	if err != nil {
		return Set{}, err
	}
	return collect("ask-questions", cs, o, skipped)
}
