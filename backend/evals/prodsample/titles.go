package prodsample

import (
	"context"
	"database/sql"
	"strings"

	"github.com/helixdb/helix-foundry/backend/evals/titles"
)

// Titles samples the titles eval: the first message of each person's live
// Founder chat on the site (never an agent's run, a deleted chat, or one
// started in Slack, whose text Helix deletes on a schedule people are told
// of), which is what agent.Titler titles. A message
// whose language and topic words are plain gets constructed gold
// (titles.GoldFromMessage, tagged gold:constructed); any other is labelled
// by a person, with the title production wrote beside it as context.
func Titles(ctx context.Context, db *sql.DB, o Options) (Set, error) {
	if err := o.Check(); err != nil {
		return Set{}, err
	}
	ext, args := external("th.user_id", o.ExcludeDomains)
	q := `SELECT th.id, th.workspace_id, t.input, COALESCE(th.title, '')
		FROM foundry_agent_threads th
		JOIN foundry_agent_turns t ON t.thread_id = th.id AND t.kind = 'message' AND t.surface = 'site' AND NOT t.read_only
		WHERE th.kind = 'chat' AND th.deleted_at IS NULL AND th.created_at >= ? AND ` + ext + `
		AND t.created_at = (SELECT MIN(t2.created_at) FROM foundry_agent_turns t2
			WHERE t2.thread_id = th.id AND t2.kind = 'message')
		ORDER BY th.id, t.id`
	var cs []candidate
	skipped := map[string]int{}
	err := readOnly(ctx, db, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, q, append([]any{o.Since}, args...)...)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		seen := map[string]bool{}
		for rows.Next() {
			var id, ws, msg, title string
			if err := rows.Scan(&id, &ws, &msg, &title); err != nil {
				return err
			}
			if seen[id] || strings.TrimSpace(msg) == "" {
				// Two first turns at one instant: the thread counts once.
				skipped["blank_or_repeat"]++
				continue
			}
			seen[id] = true
			cs = append(cs, candidate{id: id, workspace: ws, make: func(s *Set) error {
				input := mustJSON(titles.In{Message: msg})
				if gold, ok := titles.GoldFromMessage(msg); ok {
					s.Cases = append(s.Cases, Case{ID: caseID("titles", id), Prompt: msg,
						Tags: []string{"prod", "gold:constructed", string(gold.Language)}, Input: input, Gold: mustJSON(gold)})
					return nil
				}
				s.ToLabel = append(s.ToLabel, Row{ID: caseID("titles", id), Prompt: msg, Tags: []string{"prod"},
					Input: input, Context: map[string]any{"production_title": title}})
				return nil
			}})
		}
		return rows.Err()
	})
	if err != nil {
		return Set{}, err
	}
	return collect("titles", cs, o, skipped)
}
