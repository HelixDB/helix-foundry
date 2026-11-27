package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Retention (decision 14) and what deletes findings' rows.
//
//   - A stale finding's proof is stripped of its answers 30 days after it went
//     stale (its text then reads "Proof expired; Re-check re-runs it") and the
//     row is deleted at 90 days: PruneFoundryFindings, by the (status,
//     stale_at) index, over every ontology.
//   - A dismissed finding keeps no proof; an ontology keeps at most 500 of its
//     dismissed findings that are no lead, the oldest deleted first.
//   - A goal keeps at most 2,000 dismissed leads (a hash each), deleted after a
//     year, apart from those 500.
//   - The notebook keeps at most 70 watching hypotheses, 500 dismissed ones,
//     and a dropped one for 90 days.
//   - Runs are kept to the newest 50, and those of the last two days (the day's requests are summed from them); unplanned series for 90 days.
//
// An ontology's own are pruned as one of its runs ends
// (pruneFoundryFindingsOntology), so a pass never reads another's rows.

const (
	// FoundryFindingStripDays and FoundryFindingStaleDays are how long after
	// it went stale a finding's proof is stripped, and its row deleted.
	FoundryFindingStripDays = 30
	FoundryFindingStaleDays = 90
	// FoundryFindingDroppedDays is how long a dropped hypothesis is kept.
	FoundryFindingDroppedDays = 90
	// FoundryFindingDismissedKept is how many dismissed findings that are no
	// lead an ontology keeps.
	FoundryFindingDismissedKept = 500
	// FoundryLeadsDismissedDays is how long a dismissed lead is kept.
	FoundryLeadsDismissedDays = 365
)

// pruneFoundryFindingsOntology applies the ontology's retention caps, in the
// caller's transaction.
func (s *mysqlDB) pruneFoundryFindingsOntology(ctx context.Context, ontologyID string) error {
	var at sql.NullTime
	var id sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT started_at, id FROM foundry_finding_runs WHERE ontology_id=? ORDER BY started_at DESC, id DESC LIMIT 1 OFFSET ?`,
		ontologyID, FoundryFindingRunsKept-1).Scan(&at, &id)
	switch {
	case err == nil:
		// A run's candidates go with it.
		for _, q := range []string{
			`DELETE c FROM foundry_finding_candidates c JOIN foundry_finding_runs r ON r.id=c.run_id
WHERE r.ontology_id=? AND r.active_key IS NULL AND (r.started_at < ? OR (r.started_at = ? AND r.id < ?)) AND r.started_at < NOW(6) - INTERVAL 2 DAY`,
			`DELETE FROM foundry_finding_runs WHERE ontology_id=? AND active_key IS NULL AND (started_at < ? OR (started_at = ? AND id < ?)) AND started_at < NOW(6) - INTERVAL 2 DAY`,
		} {
			if _, err := s.db.ExecContext(ctx, q, ontologyID, at.Time, at.Time, id.String); err != nil {
				return fmt.Errorf("prune findings runs: %w", err)
			}
		}
	case err != sql.ErrNoRows:
		return fmt.Errorf("find an ontology's oldest kept findings run: %w", err)
	}
	for _, q := range []struct {
		query string
		args  []any
	}{
		// Dismissed findings that are no lead, past the newest 500.
		{`DELETE FROM foundry_findings WHERE ontology_id=? AND status='dismissed' AND kind<>'lead' AND fingerprint IN (
  SELECT fingerprint FROM (SELECT fingerprint FROM foundry_findings WHERE ontology_id=? AND status='dismissed' AND kind<>'lead'
    ORDER BY decided_at DESC, fingerprint LIMIT 18446744073709551615 OFFSET ?) past)`, []any{ontologyID, ontologyID, FoundryFindingDismissedKept}},
		// Dismissed leads older than a year.
		{`DELETE FROM foundry_findings WHERE ontology_id=? AND status='dismissed' AND kind='lead' AND decided_at < NOW(6) - INTERVAL ? DAY`, []any{ontologyID, FoundryLeadsDismissedDays}},
		// Dropped hypotheses after 90 days, and dismissed ones past the newest 500.
		{`DELETE FROM foundry_finding_hypotheses WHERE ontology_id=? AND state='dropped' AND ended_at < NOW(6) - INTERVAL ? DAY`, []any{ontologyID, FoundryFindingDroppedDays}},
		{`DELETE FROM foundry_finding_hypotheses WHERE ontology_id=? AND state='dismissed' AND fingerprint IN (
  SELECT fingerprint FROM (SELECT fingerprint FROM foundry_finding_hypotheses WHERE ontology_id=? AND state='dismissed'
    ORDER BY ended_at DESC, fingerprint LIMIT 18446744073709551615 OFFSET ?) past)`, []any{ontologyID, ontologyID, FoundryNotebookDismissed}},
	} {
		if _, err := s.db.ExecContext(ctx, q.query, q.args...); err != nil {
			return fmt.Errorf("prune findings: %w", err)
		}
	}
	// Dismissed leads past 2,000 a goal, the oldest first.
	rows, err := s.db.QueryContext(ctx, `SELECT goal_id FROM foundry_findings WHERE ontology_id=? AND status='dismissed' AND kind='lead'
GROUP BY goal_id HAVING COUNT(*) > ?`, ontologyID, FoundryLeadsDismissedKept)
	if err != nil {
		return err
	}
	goals, err := scanStrings(rows)
	if err != nil {
		return err
	}
	for _, goal := range goals {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM foundry_findings WHERE ontology_id=? AND goal_id=? AND status='dismissed' AND kind='lead' AND fingerprint IN (
  SELECT fingerprint FROM (SELECT fingerprint FROM foundry_findings WHERE ontology_id=? AND goal_id=? AND status='dismissed' AND kind='lead'
    ORDER BY decided_at DESC, fingerprint LIMIT 18446744073709551615 OFFSET ?) past)`, ontologyID, goal, ontologyID, goal, FoundryLeadsDismissedKept); err != nil {
			return fmt.Errorf("prune a goal's dismissed leads: %w", err)
		}
	}
	return nil
}

// PruneFoundryFindings ages the findings of every ontology that went stale:
// up to limit proofs stale for 30 days are stripped of their answers (their
// text re-rendered with neutral values), and up to limit rows stale for 90
// days are deleted with their proofs. It reports how many of each.
func (s *mysqlDB) PruneFoundryFindings(ctx context.Context, limit int) (stripped, deleted int, err error) {
	rows, err := s.db.QueryContext(ctx, `SELECT ontology_id, fingerprint FROM foundry_findings WHERE status='stale' AND stale_at < NOW(6) - INTERVAL ? DAY LIMIT ?`,
		FoundryFindingStaleDays, limit)
	if err != nil {
		return 0, 0, fmt.Errorf("find stale findings to delete: %w", err)
	}
	type key struct{ ontology, fingerprint string }
	old, err := scanAll(rows, func(r rowScanner) (key, error) {
		var k key
		return k, r.Scan(&k.ontology, &k.fingerprint)
	})
	if err != nil {
		return 0, 0, err
	}
	for _, k := range old {
		err := s.WithTx(ctx, func(txDB Store) error {
			tx := txDB.(*mysqlDB)
			for _, table := range []string{"foundry_finding_proofs", "foundry_findings"} {
				if _, err := tx.db.ExecContext(ctx, `DELETE FROM `+table+` WHERE ontology_id=? AND fingerprint=?`+map[bool]string{true: ` AND status='stale'`, false: ``}[table == "foundry_findings"], k.ontology, k.fingerprint); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return stripped, deleted, fmt.Errorf("delete a stale finding: %w", err)
		}
		deleted++
	}
	rows, err = s.db.QueryContext(ctx, `SELECT f.ontology_id, f.fingerprint FROM foundry_findings f
JOIN foundry_finding_proofs p ON p.ontology_id=f.ontology_id AND p.fingerprint=f.fingerprint
WHERE f.status='stale' AND f.stale_at < NOW(6) - INTERVAL ? DAY AND p.expired_at IS NULL LIMIT ?`, FoundryFindingStripDays, limit)
	if err != nil {
		return stripped, deleted, fmt.Errorf("find stale proofs to strip: %w", err)
	}
	aged, err := scanAll(rows, func(r rowScanner) (key, error) {
		var k key
		return k, r.Scan(&k.ontology, &k.fingerprint)
	})
	if err != nil {
		return stripped, deleted, err
	}
	for _, k := range aged {
		if err := s.WithTx(ctx, func(txDB Store) error { return txDB.(*mysqlDB).stripFoundryFinding(ctx, k.ontology, k.fingerprint) }); err != nil {
			return stripped, deleted, err
		}
		stripped++
	}
	return stripped, deleted, nil
}

// stripFoundryFinding strips a finding's proof of its answers and re-renders
// its text neutral, under its row's lock.
func (s *mysqlDB) stripFoundryFinding(ctx context.Context, ontologyID, fingerprint string) error {
	var text, proof sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT f.text_json, p.proof_json FROM foundry_findings f
JOIN foundry_finding_proofs p ON p.ontology_id=f.ontology_id AND p.fingerprint=f.fingerprint
WHERE f.ontology_id=? AND f.fingerprint=? AND p.expired_at IS NULL FOR UPDATE`, ontologyID, fingerprint).Scan(&text, &proof)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	stripped, neutral := StripFoundryProof([]byte(proof.String), []byte(text.String))
	if _, err := s.db.ExecContext(ctx, `UPDATE foundry_finding_proofs SET proof_json=?, expired_at=NOW(6) WHERE ontology_id=? AND fingerprint=?`, string(stripped), ontologyID, fingerprint); err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE foundry_findings SET text_json=? WHERE ontology_id=? AND fingerprint=?`, string(neutral), ontologyID, fingerprint)
	return err
}

// StripFoundryProof is a proof without the answers its evidence holds (null,
// with an empty resolved) and the finding's text with every value that came
// from an answer replaced by a dash: the entity, source and name slots keep
// their words. Text is the segments (a list of {"text"} and {"value", "slot",
// "evidence", "pointer"}); one that does not parse is left as it is, and a
// proof that does not parse as findings' own has every value segment
// dashed. The proof's own bytes, hash and claims are left: it is no longer
// replayable, and says so by its absent answers.
func StripFoundryProof(proof, text []byte) (strippedProof, neutralText []byte) {
	var p struct {
		Evidence []map[string]json.RawMessage `json:"evidence"`
	}
	var whole map[string]json.RawMessage
	strippedProof = proof
	if json.Unmarshal(proof, &whole) == nil && json.Unmarshal(proof, &p) == nil {
		for _, ev := range p.Evidence {
			ev["answer"], ev["resolved"] = json.RawMessage("null"), json.RawMessage("{}")
		}
		if b, err := json.Marshal(p.Evidence); err == nil {
			whole["evidence"] = b
			if out, err := json.Marshal(whole); err == nil {
				strippedProof = out
			}
		}
	}
	neutral := map[string]bool{}
	if parsed, err := findings.ParseProof(proof); err == nil {
		for _, seg := range parsed.Text.Expired(findings.PlainNames{}) {
			if v, ok := seg.(findings.SegmentValue); ok && v.Display == "—" {
				neutral[v.Slot] = true
			}
		}
	}
	var segments []map[string]json.RawMessage
	if json.Unmarshal(text, &segments) != nil {
		return strippedProof, text
	}
	for _, seg := range segments {
		raw, isValue := seg["value"]
		if !isValue {
			continue
		}
		var slot string
		_ = json.Unmarshal(seg["slot"], &slot)
		if len(neutral) == 0 || neutral[slot] {
			seg["value"] = json.RawMessage(`"—"`)
		}
		_ = raw
	}
	if out, err := json.Marshal(segments); err == nil {
		neutralText = out
	} else {
		neutralText = text
	}
	return strippedProof, neutralText
}

// onFoundryDocumentsDeleted is what deleting documents does to findings, in
// the deleting transaction: in each live ontology of the workspace, the
// findings whose proofs quote one are stripped (their text neutral) and
// re-checked, the candidates naming it are deleted, and the hypotheses citing
// it are dropped (source_gone), the emerging findings they were promoted to
// made stale, so injected material does not outlive its document.
func (s *mysqlDB) onFoundryDocumentsDeleted(ctx context.Context, workspaceID string, documentIDs []string) error {
	if len(documentIDs) == 0 {
		return nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM foundry_ontologies WHERE workspace_id=? AND deleted_at IS NULL`, workspaceID)
	if err != nil {
		return err
	}
	ontologies, err := scanStrings(rows)
	if err != nil {
		return err
	}
	contains := func(column string) (string, []any) {
		parts := make([]string, len(documentIDs))
		args := make([]any, len(documentIDs))
		for i, id := range documentIDs {
			parts[i], args[i] = "JSON_CONTAINS("+column+", JSON_QUOTE(?))", id
		}
		return "(" + strings.Join(parts, " OR ") + ")", args
	}
	for _, ontologyID := range ontologies {
		cond, args := contains("quoted_docs")
		hits, err := s.db.QueryContext(ctx, `SELECT fingerprint FROM foundry_findings WHERE ontology_id=? AND `+cond, append([]any{ontologyID}, args...)...)
		if err != nil {
			return fmt.Errorf("find findings quoting a deleted document: %w", err)
		}
		quoting, err := scanStrings(hits)
		if err != nil {
			return err
		}
		for _, fp := range quoting {
			if err := s.stripFoundryFinding(ctx, ontologyID, fp); err != nil {
				return err
			}
		}
		hits, err = s.db.QueryContext(ctx, `SELECT fingerprint, state FROM foundry_finding_hypotheses WHERE ontology_id=? AND state IN ('watching', 'emerging') AND `+cond+` FOR UPDATE`,
			append([]any{ontologyID}, args...)...)
		if err != nil {
			return err
		}
		type hyp struct{ fingerprint, state string }
		cited, err := scanAll(hits, func(r rowScanner) (hyp, error) {
			var h hyp
			return h, r.Scan(&h.fingerprint, &h.state)
		})
		if err != nil {
			return err
		}
		for _, h := range cited {
			if _, err := s.db.ExecContext(ctx, `UPDATE foundry_finding_hypotheses SET state='dropped', drop_reason='source_gone', ended_at=NOW(6) WHERE ontology_id=? AND fingerprint=?`,
				ontologyID, h.fingerprint); err != nil {
				return err
			}
			if h.state == "emerging" {
				if err := s.staleFoundryFinding(ctx, ontologyID, h.fingerprint, model.StaleNotMeasurable{}); err != nil {
					return err
				}
			}
		}
		parts := make([]string, len(documentIDs))
		cargs := []any{ontologyID}
		for i, id := range documentIDs {
			parts[i] = "JSON_SEARCH(candidate_json, 'one', ?) IS NOT NULL"
			cargs = append(cargs, id)
		}
		if _, err := s.db.ExecContext(ctx, `DELETE FROM foundry_finding_candidates WHERE ontology_id=? AND (`+strings.Join(parts, " OR ")+`)`, cargs...); err != nil {
			return fmt.Errorf("delete candidates naming a deleted document: %w", err)
		}
		if len(quoting) > 0 || len(cited) > 0 {
			var workspace string
			if err := s.db.QueryRowContext(ctx, `SELECT workspace_id FROM foundry_ontologies WHERE id=?`, ontologyID).Scan(&workspace); err != nil {
				return err
			}
			if err := s.oweFoundryFindings(ctx, workspace, ontologyID, model.FoundryFindingsRecheck, foundryFindingRecheckDelay, time0); err != nil {
				return err
			}
		}
	}
	return nil
}

// deleteFoundryFindingsData deletes what an ontology's findings hold: its
// measures, findings and their proofs, candidates, series, hypotheses and
// visibility counts, in the caller's transaction. With all, also its runs (a
// run in flight then finds its row gone), its owed row and its goals.
func (s *mysqlDB) deleteFoundryFindingsData(ctx context.Context, ontologyID string, all bool) error {
	tables := []string{"foundry_finding_visibility", "foundry_finding_hypotheses", "foundry_finding_series", "foundry_finding_candidates", "foundry_finding_proofs",
		"foundry_findings", "foundry_finding_measures"}
	if all {
		tables = append(tables, "foundry_finding_runs", "foundry_finding_owed", "foundry_goals", "foundry_finding_calls")
	}
	for _, table := range tables {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM `+table+` WHERE ontology_id=?`, ontologyID); err != nil {
			return fmt.Errorf("delete the ontology's %s: %w", table, err)
		}
	}
	return nil
}

// purgeFoundryFindings is the enrichment purge's end of an ontology's
// findings, in the consent's transaction and under the ontology's lock: every
// live lease of its runs is taken over (the run ends stale and publishes
// nothing, whatever it still writes finding its lease gone), the findings,
// measures, candidates, series and hypotheses are deleted (history restarts),
// the hunts' cursors and marks are cleared, and the ontology's owed row is held
// (enrichment_purge) so nothing claims it until its clean load is current.
func (s *mysqlDB) purgeFoundryFindings(ctx context.Context, workspaceID, ontologyID string) error {
	if _, err := s.db.ExecContext(ctx, `INSERT INTO foundry_finding_owed (ontology_id, workspace_id, reason, due_at, held) VALUES (?, ?, 'full', NOW(6), 'enrichment_purge')
ON DUPLICATE KEY UPDATE held='enrichment_purge', lease_owner=NULL, lease_until=NULL, next_reason=NULL, next_due_at=NULL, `+"`cursor`"+`=NULL`, ontologyID, workspaceID); err != nil {
		return fmt.Errorf("hold findings for the purge: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE foundry_finding_runs SET status='stale', active_key=NULL, lease_owner=NULL, lease_until=NULL, finished_at=NOW(6),
  error='enrichment was turned off' WHERE ontology_id=? AND active_key IS NOT NULL`, ontologyID); err != nil {
		return fmt.Errorf("take over findings runs: %w", err)
	}
	if err := s.deleteFoundryFindingsData(ctx, ontologyID, false); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE foundry_goals SET hunt_cursor=NULL, hunt_mark=NULL, last_hunt=NULL, last_hunt_run_id=NULL, dismiss_seq=0
WHERE ontology_id=? AND kind='hunt'`, ontologyID)
	return err
}

// releaseFoundryFindings ends the purge's hold on an ontology's findings, in
// the transaction that ends the purge: its next run is a full one, due now,
// and every hunt's pass starts over.
func (s *mysqlDB) releaseFoundryFindings(ctx context.Context, ontologyID string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE foundry_finding_owed SET held=NULL, reason='full', due_at=NOW(6), next_reason=NULL, next_due_at=NULL WHERE ontology_id=? AND held IS NOT NULL`, ontologyID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		_, err = s.db.ExecContext(ctx, `UPDATE foundry_goals SET h1_due_at=NOW(6) WHERE ontology_id=? AND status='active' AND kind='hunt'`, ontologyID)
	}
	return err
}
