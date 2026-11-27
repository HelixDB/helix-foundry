package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// The hypothesis notebook (foundry_finding_hypotheses): patterns someone
// expects to hold, tested out of sample (findings.Step). Its states are
// code's alone; a person's only decision is to dismiss the emerging finding a
// hypothesis was promoted to (DecideFoundryFinding), which a run's save never
// undoes.

// FoundryNotebookWatching is how many watching hypotheses an ontology keeps.
const FoundryNotebookWatching = findings.NotebookCap

// FoundryNotebookDismissed is how many dismissed hypotheses an ontology keeps,
// the oldest dismissed deleted first.
const FoundryNotebookDismissed = 500

const foundryHypothesisColumns = `ontology_id, workspace_id, fingerprint, goal_id, origin, lens, test_kind, test_json, series_id, state, drop_reason, registered_at,
  registered_point, registered_load_id, registered_load_rev, quoted_docs, evals, score, last_eval_at, promoted_at, dismissed_magnitude, ended_at`

func scanFoundryHypothesis(row rowScanner) (model.FoundryFindingsHypothesis, error) {
	var h model.FoundryFindingsHypothesis
	var goal, lens, series, reason sql.NullString
	var kind, state string
	var test, docs, evals []byte
	var last, promoted, ended sql.NullTime
	var magnitude sql.NullFloat64
	if err := row.Scan(&h.OntologyID, &h.WorkspaceID, &h.Fingerprint, &goal, &h.Origin, &lens, &kind, &test, &series, &state, &reason, &h.RegisteredAt,
		&h.RegisteredPoint, &h.RegisteredLoadID, &h.RegisteredLoadRev, &docs, &evals, &h.Score, &last, &promoted, &magnitude, &ended); err != nil {
		return h, err
	}
	var err error
	if h.Test, err = model.ParseHypTest(kind, test); err != nil {
		return h, fmt.Errorf("hypothesis %s: %w", h.Fingerprint, err)
	}
	h.GoalID, h.Lens, h.SeriesID, h.QuotedDocs, h.Evals, h.LastEvalAt = stringPtr(goal), lens.String, series.String, docs, evals, timePtr(last)
	switch state {
	case "watching":
		h.State = model.HypWatching{}
	case "emerging":
		h.State = model.HypEmerging{Finding: h.Fingerprint, At: promoted.Time}
	case "dropped":
		h.State = model.HypDropped{Reason: model.HypDropReason(reason.String), At: ended.Time}
	case "dismissed":
		h.State = model.HypDismissed{At: ended.Time, MagnitudeAt: magnitude.Float64}
	default:
		return h, fmt.Errorf("hypothesis %s: unknown state %q", h.Fingerprint, state)
	}
	return h, nil
}

// ListFoundryFindingHypotheses are the ontology's notebook rows in states
// (watching, emerging, dropped, dismissed; all when none), those last tested
// longest ago first.
func (s *mysqlDB) ListFoundryFindingHypotheses(ctx context.Context, ontologyID string, states ...string) ([]model.FoundryFindingsHypothesis, error) {
	query, args := `SELECT `+foundryHypothesisColumns+` FROM foundry_finding_hypotheses WHERE ontology_id=?`, []any{ontologyID}
	if len(states) > 0 {
		query += ` AND state IN (` + idPlaceholders(len(states)) + `)`
		args = append(args, toAnySlice(states)...)
	}
	rows, err := s.db.QueryContext(ctx, query+` ORDER BY last_eval_at, fingerprint`, args...)
	if err != nil {
		return nil, fmt.Errorf("list hypotheses: %w", err)
	}
	return scanAll(rows, scanFoundryHypothesis)
}

// SaveFoundryFindingHypotheses writes the notebook rows of a run (inserting
// or replacing each by fingerprint) while workerID holds it (ErrStale
// otherwise). A hypothesis a person dismissed (its emerging finding) stays
// dismissed whatever the run saw, and a dismissed one is never watched or
// promoted again by a run. ErrLimitExceeded, with nothing written, when more
// than FoundryNotebookWatching hypotheses would be watching.
func (s *mysqlDB) SaveFoundryFindingHypotheses(ctx context.Context, workerID, runID string, hyps []model.FoundryFindingsHypothesis) error {
	return s.withFoundryFindingRun(ctx, workerID, runID, false, func(tx *mysqlDB, run *model.FoundryFindingsRun) error {
		fps := make([]string, len(hyps))
		for i, h := range hyps {
			fps[i] = h.Fingerprint
		}
		dismissed := map[string]bool{}
		for batch := range slices.Chunk(fps, 500) {
			rows, err := tx.db.QueryContext(ctx, `SELECT fingerprint FROM foundry_finding_hypotheses WHERE ontology_id=? AND state='dismissed' AND fingerprint IN (`+idPlaceholders(len(batch))+`) FOR UPDATE`,
				append([]any{run.OntologyID}, toAnySlice(batch)...)...)
			if err != nil {
				return err
			}
			got, err := scanStrings(rows)
			if err != nil {
				return err
			}
			for _, fp := range got {
				dismissed[fp] = true
			}
		}
		for _, h := range hyps {
			if dismissed[h.Fingerprint] {
				if _, isDismissed := h.State.(model.HypDismissed); !isDismissed {
					continue
				}
			}
			testJSON, err := model.HypTestJSON(h.Test)
			if err != nil {
				return err
			}
			var state, reason, promoted, ended, magnitude, last, goal, lens, series any
			switch st := h.State.(type) {
			case model.HypWatching:
				state = "watching"
			case model.HypEmerging:
				state, promoted = "emerging", st.At.UTC()
			case model.HypDropped:
				state, reason, ended = "dropped", string(st.Reason), st.At.UTC()
			case model.HypDismissed:
				state, ended, magnitude, promoted = "dismissed", st.At.UTC(), st.MagnitudeAt, st.At.UTC()
			default:
				return fmt.Errorf("hypothesis %s has no state", h.Fingerprint)
			}
			if h.LastEvalAt != nil {
				last = h.LastEvalAt.UTC()
			}
			if h.GoalID != nil {
				goal = *h.GoalID
			}
			lens, series = nullString(h.Lens), nullString(h.SeriesID)
			docs, evals := nullJSONOr(h.QuotedDocs, "[]"), nullJSONOr(h.Evals, "[]")
			if _, err := tx.db.ExecContext(ctx, `INSERT INTO foundry_finding_hypotheses (ontology_id, fingerprint, workspace_id, goal_id, origin, lens, test_kind, test_json,
  series_id, state, drop_reason, registered_at, registered_point, registered_load_id, registered_load_rev, quoted_docs, evals, score, last_eval_at,
  promoted_at, dismissed_magnitude, ended_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON DUPLICATE KEY UPDATE goal_id=VALUES(goal_id), origin=VALUES(origin), lens=VALUES(lens), test_kind=VALUES(test_kind), test_json=VALUES(test_json),
  series_id=VALUES(series_id), state=VALUES(state), drop_reason=VALUES(drop_reason), quoted_docs=VALUES(quoted_docs), evals=VALUES(evals),
  score=VALUES(score), last_eval_at=VALUES(last_eval_at),
  promoted_at=IF(VALUES(state)='watching', NULL, IF(VALUES(state)='emerging', VALUES(promoted_at), promoted_at)),
  dismissed_magnitude=VALUES(dismissed_magnitude), ended_at=VALUES(ended_at)`,
				run.OntologyID, h.Fingerprint, run.WorkspaceID, goal, h.Origin, lens, h.Test.Kind(), string(testJSON), series, state, reason, h.RegisteredAt.UTC(),
				h.RegisteredPoint.UTC(), h.RegisteredLoadID, h.RegisteredLoadRev, docs, evals, h.Score, last, promoted, magnitude, ended); err != nil {
				return fmt.Errorf("save hypothesis %s: %w", h.Fingerprint, err)
			}
		}
		var watching int
		if err := tx.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM foundry_finding_hypotheses WHERE ontology_id=? AND state='watching'`, run.OntologyID).Scan(&watching); err != nil {
			return err
		}
		if watching > FoundryNotebookWatching {
			return ErrLimitExceeded
		}
		return nil
	})
}

func nullJSONOr(j json.RawMessage, empty string) any {
	if len(j) == 0 {
		return empty
	}
	return string(j)
}

// SaveFoundryFindingCandidates writes a run's candidates, and why the gate
// rejected them, while workerID holds the run (ErrStale otherwise). They are
// deleted with the run.
func (s *mysqlDB) SaveFoundryFindingCandidates(ctx context.Context, workerID, runID string, cands []model.FoundryFindingsCandidate) error {
	return s.withFoundryFindingRun(ctx, workerID, runID, false, func(tx *mysqlDB, run *model.FoundryFindingsRun) error {
		for _, c := range cands {
			if _, err := tx.db.ExecContext(ctx, `INSERT INTO foundry_finding_candidates (run_id, seq, ontology_id, lens, verdict, reason, candidate_json, usd_micros, prompt_version, model)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON DUPLICATE KEY UPDATE lens=VALUES(lens), verdict=VALUES(verdict), reason=VALUES(reason), candidate_json=VALUES(candidate_json),
  usd_micros=VALUES(usd_micros), prompt_version=VALUES(prompt_version), model=VALUES(model)`,
				runID, c.Seq, run.OntologyID, c.Lens, c.Verdict, nullString(c.Reason), string(c.JSON), c.USDMicros, nullString(c.PromptVersion), nullString(c.Model)); err != nil {
				return fmt.Errorf("save candidate %d: %w", c.Seq, err)
			}
		}
		return nil
	})
}

// ListFoundryFindingCandidates are a run's candidates, in order.
func (s *mysqlDB) ListFoundryFindingCandidates(ctx context.Context, ontologyID, runID string) ([]model.FoundryFindingsCandidate, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT run_id, seq, ontology_id, lens, verdict, reason, candidate_json, usd_micros, prompt_version, model
FROM foundry_finding_candidates WHERE ontology_id=? AND run_id=? ORDER BY seq`, ontologyID, runID)
	if err != nil {
		return nil, fmt.Errorf("list candidates: %w", err)
	}
	return scanAll(rows, func(r rowScanner) (model.FoundryFindingsCandidate, error) {
		var c model.FoundryFindingsCandidate
		var reason, prompt, mdl sql.NullString
		var body []byte
		err := r.Scan(&c.RunID, &c.Seq, &c.OntologyID, &c.Lens, &c.Verdict, &reason, &body, &c.USDMicros, &prompt, &mdl)
		c.Reason, c.JSON, c.PromptVersion, c.Model = reason.String, body, prompt.String, mdl.String
		return c, err
	})
}
