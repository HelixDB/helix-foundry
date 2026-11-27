package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

const (
	// FoundryFindingPublishBatch is the most findings one of a publish's
	// transactions writes: a person's decision waits for one batch at most.
	FoundryFindingPublishBatch = 200
	// FoundryFindingOpenCap is how many open findings an ontology keeps; past
	// it the lowest ranked go stale (crowded_out). Accepted decisions stay.
	FoundryFindingOpenCap = 500
	// FoundryFindingProofBytes is how much open findings' proofs may hold
	// (an ontology's proofs, whatever their number); past it the lowest
	// ranked go stale (crowded_out).
	FoundryFindingProofBytes = 32 << 20
)

// afterFoundryFindingsPublishBatch runs after each batch a publish commits;
// tests stop a publish between batches with it.
var afterFoundryFindingsPublishBatch = func() {}

// FoundryFindingWrite is one finding of a run: what happened to it (Event: Seen
// by a detector, an agent or the criteria pass, or Lost) and, for Seen, its
// content. A Lost one needs only its fingerprint.
type FoundryFindingWrite struct {
	Fingerprint string
	Event       findings.Event

	Kind      model.FindingKind
	Family    model.FindingFamily
	Tab       model.FindingTab
	Origin    model.FindingOrigin
	Challenge model.FindingChallenge

	Score, Relevance, Magnitude, Confidence, Novelty float64
	Template                                         string
	// Text is the segments (≤ 4 KiB), Body the typed body (≤ 16 KiB), Context
	// every read that shaped the finding (≤ 64 KiB) with ReadKeys their sorted
	// SHA-256s, QuotedDocs the documents its proof quotes.
	Text, Body, Targets, Context, ReadKeys, QuotedDocs json.RawMessage
	// Identities are the identities of the signals a detector finding rests on (a JSON array; none for the rest).
	Identities json.RawMessage
	// Proof is the proof (≤ 256 KiB), ProofHash its hash, AskedOn the day it was read as of.
	Proof     json.RawMessage
	ProofHash string
	AskedOn   time.Time

	// A lead's goal, subject (type, id and hash), criteria revision and rank.
	GoalID      string
	Subject     *model.FoundryFindingsSubject
	CriteriaRev uint32
	RankValue   *float64
}

// ranked is the score without novelty: what the caps and crowding rank by.
func (w FoundryFindingWrite) ranked() float64 { return w.Relevance * w.Magnitude * w.Confidence }

// FoundryFindingPublish is a run's findings.
type FoundryFindingPublish struct {
	WorkerID, RunID string
	Findings        []FoundryFindingWrite
}

// FoundryFindingOpened is a finding that opened (none → New, or a dismissed
// one that reopened): the finding_opened trigger fires for it.
type FoundryFindingOpened struct {
	Fingerprint string
	Kind        model.FindingKind
	GoalID      string
	Reopened    bool
}

// FoundryFindingPublished is what a publish did.
type FoundryFindingPublished struct {
	Written int
	Opened  []FoundryFindingOpened
	// Refused are new leads past the run's cap per goal (20), lowest ranked
	// first: not written, found again by the next pass.
	Refused []string
	// CrowdedOut are open findings that went stale because a cap was past.
	CrowdedOut []string
}

// PublishFoundryFindingRun writes a run's findings, each as what findings.Next
// makes of its stored row and its event, in transactions of
// FoundryFindingPublishBatch findings, each of which first checks that the run
// is still running under workerID and its load still the ontology's current
// one (ErrStale otherwise, whatever it published before: a batch committed
// stays). A dismissed finding keeps no proof and a dismissed lead no subject
// key; a stale one keeps its proof (stripped at 30 days). At most
// findings.NewLeadsPerRun new leads of a goal are written, the highest ranked;
// afterwards, past 100 open leads of a goal, 500 open findings or 32 MiB of
// proofs, the lowest ranked go stale (crowded_out).
func (s *mysqlDB) PublishFoundryFindingRun(ctx context.Context, p FoundryFindingPublish) (FoundryFindingPublished, error) {
	var out FoundryFindingPublished
	run, err := s.GetFoundryFindingRunByID(ctx, p.RunID)
	if err != nil {
		return out, err
	}
	writes := slices.Clone(p.Findings)
	seen := map[string]bool{}
	for _, w := range writes {
		if seen[w.Fingerprint] {
			return out, fmt.Errorf("finding %s is published twice", w.Fingerprint)
		}
		seen[w.Fingerprint] = true
	}
	// New leads are capped per goal, before anything is written: the ranking is
	// over the whole run, not a batch.
	fps := make([]string, len(writes))
	for i, w := range writes {
		fps[i] = w.Fingerprint
	}
	existing := map[string]string{}
	for batch := range slices.Chunk(fps, 500) {
		rows, err := s.db.QueryContext(ctx, `SELECT fingerprint, status FROM foundry_findings WHERE ontology_id=? AND fingerprint IN (`+idPlaceholders(len(batch))+`)`,
			append([]any{run.OntologyID}, toAnySlice(batch)...)...)
		if err != nil {
			return out, err
		}
		for rows.Next() {
			var fp, status string
			if err := rows.Scan(&fp, &status); err != nil {
				_ = rows.Close()
				return out, err
			}
			existing[fp] = status
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			return out, err
		}
	}
	byGoal := map[string][]int{}
	for i, w := range writes {
		if _, isSeen := w.Event.(findings.Seen); !isSeen || w.Kind != model.FindingLead {
			continue
		}
		if st, ok := existing[w.Fingerprint]; ok && st != "dismissed" {
			continue
		}
		byGoal[w.GoalID] = append(byGoal[w.GoalID], i)
	}
	drop := map[int]bool{}
	for _, idx := range byGoal {
		slices.SortStableFunc(idx, func(a, b int) int {
			if d := writes[b].ranked() - writes[a].ranked(); d != 0 {
				if d < 0 {
					return -1
				}
				return 1
			}
			return strings.Compare(writes[a].Fingerprint, writes[b].Fingerprint)
		})
		if len(idx) > findings.NewLeadsPerRun {
			for _, i := range idx[findings.NewLeadsPerRun:] {
				drop[i] = true
				out.Refused = append(out.Refused, writes[i].Fingerprint)
			}
		}
	}
	writes = slices.DeleteFunc(writes, func(w FoundryFindingWrite) bool { return slices.Contains(out.Refused, w.Fingerprint) })
	for batch := range slices.Chunk(writes, FoundryFindingPublishBatch) {
		err := s.withFoundryFindingRun(ctx, p.WorkerID, p.RunID, true, func(tx *mysqlDB, run *model.FoundryFindingsRun) error {
			return tx.publishFoundryFindingBatch(ctx, run, batch, &out)
		})
		if err != nil {
			return out, err
		}
		afterFoundryFindingsPublishBatch()
	}
	err = s.withFoundryFindingRun(ctx, p.WorkerID, p.RunID, true, func(tx *mysqlDB, run *model.FoundryFindingsRun) error {
		var err error
		out.CrowdedOut, err = tx.crowdFoundryFindings(ctx, run.OntologyID)
		return err
	})
	return out, err
}

// GetFoundryFindingRunByID is a run by id alone: ErrStale for none, as a run
// that was deleted with its ontology is no run to write for.
func (s *mysqlDB) GetFoundryFindingRunByID(ctx context.Context, runID string) (*model.FoundryFindingsRun, error) {
	run, err := scanFoundryFindingRun(s.db.QueryRowContext(ctx, `SELECT `+foundryFindingRunColumns+` FROM foundry_finding_runs WHERE id=?`, runID))
	if errors.Is(err, ErrNotFound) {
		return nil, ErrStale
	}
	return run, err
}

func (s *mysqlDB) publishFoundryFindingBatch(ctx context.Context, run *model.FoundryFindingsRun, batch []FoundryFindingWrite, out *FoundryFindingPublished) error {
	fps := make([]string, len(batch))
	for i, w := range batch {
		fps[i] = w.Fingerprint
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+foundryFindingColumns+` FROM foundry_findings WHERE ontology_id=? AND fingerprint IN (`+idPlaceholders(len(fps))+`) FOR UPDATE`,
		append([]any{run.OntologyID}, toAnySlice(fps)...)...)
	if err != nil {
		return fmt.Errorf("lock findings: %w", err)
	}
	stored := map[string]*model.FoundryFinding{}
	for rows.Next() {
		f, err := scanFoundryFinding(rows, false)
		if err != nil {
			_ = rows.Close()
			return err
		}
		stored[f.Fingerprint] = f
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, w := range batch {
		cur := stored[w.Fingerprint]
		kind := w.Kind
		var curStatus model.FindingStatus
		if cur != nil {
			kind, curStatus = cur.Kind, cur.Status
		}
		tr, err := findings.Next(kind, curStatus, w.Event)
		if err != nil {
			return fmt.Errorf("finding %s: %w", w.Fingerprint, err)
		}
		if tr.To == nil {
			continue
		}
		_, seen := w.Event.(findings.Seen)
		same := cur != nil && reflect.DeepEqual(tr.To, cur.Status)
		_, open := tr.To.(model.FindingOpen)
		switch {
		case !seen && same:
			continue
		case !seen:
			// Lost: the content stays; the proof with it.
			set, args := statusColumns(cur, tr.To)
			if _, err := s.db.ExecContext(ctx, `UPDATE foundry_findings SET `+set+`, last_run_id=?, last_checked_at=NOW(6) WHERE ontology_id=? AND fingerprint=?`,
				append(args, run.ID, run.OntologyID, w.Fingerprint)...); err != nil {
				return fmt.Errorf("write finding %s: %w", w.Fingerprint, err)
			}
			out.Written++
		case same && !open:
			// A stale finding not seen opening, or a dismissed one not reopened:
			// no new content, no proof.
			if _, dismissed := tr.To.(model.FindingDismissed); dismissed {
				if _, err := s.db.ExecContext(ctx, `UPDATE foundry_findings SET last_run_id=?, last_seen_at=NOW(6), last_measured_at=NOW(6), last_checked_at=NOW(6)
WHERE ontology_id=? AND fingerprint=?`, run.ID, run.OntologyID, w.Fingerprint); err != nil {
					return err
				}
			}
			continue
		default:
			if err := s.writeFoundryFindingContent(ctx, run, w, cur, tr.To); err != nil {
				return err
			}
			out.Written++
			if tr.Opened {
				out.Opened = append(out.Opened, FoundryFindingOpened{Fingerprint: w.Fingerprint, Kind: kind, GoalID: w.GoalID, Reopened: cur != nil})
			}
		}
	}
	return nil
}

// writeFoundryFindingContent writes a finding seen: its content and status
// to, and its proof.
func (s *mysqlDB) writeFoundryFindingContent(ctx context.Context, run *model.FoundryFindingsRun, w FoundryFindingWrite, cur *model.FoundryFinding, to model.FindingStatus) error {
	if len(w.Proof) == 0 || w.ProofHash == "" {
		return fmt.Errorf("finding %s has no proof", w.Fingerprint)
	}
	if w.Kind == model.FindingLead && (w.Subject == nil || w.Subject.ID == "" || len(w.Subject.Hash) != 32 || w.GoalID == "" || w.CriteriaRev == 0) {
		return fmt.Errorf("lead %s has no goal, subject or criteria revision", w.Fingerprint)
	}
	f := cur
	if f == nil {
		f = &model.FoundryFinding{OntologyID: run.OntologyID}
	}
	_, statusArgs := statusColumns(f, to)
	var goalID, subjectHash, subjectType, subjectID, criteriaRev, rank any
	if w.GoalID != "" {
		goalID = w.GoalID
	}
	if w.Kind == model.FindingLead {
		subjectHash, subjectType, subjectID, criteriaRev, rank = w.Subject.Hash, w.Subject.Type, w.Subject.ID, w.CriteriaRev, w.RankValue
		if w.RankValue == nil {
			rank = nil
		}
	}
	const cols = `kind, family, tab, origin, challenge, score, relevance, magnitude, confidence, novelty, template, text_json, body_json, targets_json,
  context_json, read_keys, quoted_docs, identities, goal_id, subject_hash, subject_type, subject_id, criteria_rev, rank_value`
	content := []any{string(w.Kind), string(w.Family), string(w.Tab), string(w.Origin), string(w.Challenge), w.Score, w.Relevance, w.Magnitude, w.Confidence,
		w.Novelty, w.Template, string(w.Text), string(w.Body), string(w.Targets), string(w.Context), string(w.ReadKeys), string(w.QuotedDocs), nullJSON(w.Identities), goalID,
		subjectHash, subjectType, subjectID, criteriaRev, rank}
	assign := make([]string, 0, 32)
	for _, c := range strings.Split(strings.ReplaceAll(cols, "\n  ", " "), ", ") {
		assign = append(assign, strings.TrimSpace(c)+"=VALUES("+strings.TrimSpace(c)+")")
	}
	// Insert the whole row, with the status columns beside the content; on a
	// duplicate, replace both and the run's stamps.
	statusNames := []string{"status", "was_status", "stale_reason", "stale_detail", "stale_at", "decided_by", "decided_at", "accepted_option", "accepted_proof_hash",
		"magnitude_at_dismissal", "targets_at_dismissal", "dismiss_reason", "success_on_at_dismissal"}
	for _, c := range statusNames {
		assign = append(assign, c+"=VALUES("+c+")")
	}
	args := append([]any{run.OntologyID, run.WorkspaceID, w.Fingerprint}, content...)
	args = append(args, statusArgs...)
	args = append(args, run.ID, run.ID, run.LoadID)
	_, err := s.db.ExecContext(ctx, `INSERT INTO foundry_findings (ontology_id, workspace_id, fingerprint, `+cols+`, `+strings.Join(statusNames, ", ")+`,
  first_run_id, last_run_id, last_load_id, first_seen_at, last_seen_at, last_measured_at, last_checked_at, check_failures)
VALUES (`+idPlaceholders(3+len(content)+len(statusNames)+3)+`, NOW(6), NOW(6), NOW(6), NOW(6), 0)
ON DUPLICATE KEY UPDATE `+strings.Join(assign, ", ")+`, last_run_id=VALUES(last_run_id), last_load_id=VALUES(last_load_id), last_seen_at=NOW(6),
  last_measured_at=NOW(6), last_checked_at=NOW(6), check_failures=0`, args...)
	if err != nil {
		return fmt.Errorf("write finding %s: %w", w.Fingerprint, err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO foundry_finding_proofs (ontology_id, fingerprint, proof_json, proof_hash, asked_on) VALUES (?, ?, ?, ?, ?)
ON DUPLICATE KEY UPDATE proof_json=VALUES(proof_json), proof_hash=VALUES(proof_hash), asked_on=VALUES(asked_on), expired_at=NULL`,
		run.OntologyID, w.Fingerprint, string(w.Proof), w.ProofHash, w.AskedOn.UTC()); err != nil {
		return fmt.Errorf("write finding %s's proof: %w", w.Fingerprint, err)
	}
	return nil
}

// crowdFoundryFindings takes the lowest ranked open findings to stale
// (crowded_out) while a goal holds more than 100 open leads, the ontology
// more than FoundryFindingOpenCap open findings, or their proofs more than
// FoundryFindingProofBytes. Ranked is relevance × magnitude × confidence, the
// score without novelty. An accepted decision is never crowded out.
func (s *mysqlDB) crowdFoundryFindings(ctx context.Context, ontologyID string) ([]string, error) {
	var crowded []string
	crowd := func(fps []string) error {
		for _, fp := range fps {
			if err := s.staleFoundryFinding(ctx, ontologyID, fp, model.StaleCrowdedOut{}); err != nil {
				return err
			}
			crowded = append(crowded, fp)
		}
		return nil
	}
	fingerprints := func(query string, args ...any) ([]string, error) {
		rows, err := s.db.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, err
		}
		return scanStrings(rows)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT goal_id, COUNT(*) FROM foundry_findings
WHERE ontology_id=? AND kind='lead' AND status IN ('new', 'acknowledged') GROUP BY goal_id HAVING COUNT(*) > ?`, ontologyID, findings.MaxOpenLeads)
	if err != nil {
		return nil, err
	}
	type over struct {
		goal string
		n    int
	}
	goals, err := scanAll(rows, func(r rowScanner) (over, error) {
		var o over
		return o, r.Scan(&o.goal, &o.n)
	})
	if err != nil {
		return nil, err
	}
	for _, g := range goals {
		fps, err := fingerprints(`SELECT fingerprint FROM foundry_findings WHERE ontology_id=? AND goal_id=? AND kind='lead' AND status IN ('new', 'acknowledged')
ORDER BY relevance*magnitude*confidence, fingerprint DESC LIMIT ?`, ontologyID, g.goal, g.n-findings.MaxOpenLeads)
		if err != nil {
			return nil, err
		}
		if err := crowd(fps); err != nil {
			return nil, err
		}
	}
	var open int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM foundry_findings WHERE ontology_id=? AND status IN ('new', 'acknowledged', 'accepted')`, ontologyID).Scan(&open); err != nil {
		return nil, err
	}
	if open > FoundryFindingOpenCap {
		fps, err := fingerprints(`SELECT fingerprint FROM foundry_findings WHERE ontology_id=? AND status IN ('new', 'acknowledged')
ORDER BY relevance*magnitude*confidence, fingerprint DESC LIMIT ?`, ontologyID, open-FoundryFindingOpenCap)
		if err != nil {
			return nil, err
		}
		if err := crowd(fps); err != nil {
			return nil, err
		}
	}
	var held int64
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(LENGTH(p.proof_json)), 0) FROM foundry_finding_proofs p
JOIN foundry_findings f ON f.ontology_id=p.ontology_id AND f.fingerprint=p.fingerprint
WHERE p.ontology_id=? AND f.status IN ('new', 'acknowledged', 'accepted')`, ontologyID).Scan(&held); err != nil {
		return nil, err
	}
	if held > FoundryFindingProofBytes {
		rows, err := s.db.QueryContext(ctx, `SELECT f.fingerprint, LENGTH(p.proof_json) FROM foundry_findings f
JOIN foundry_finding_proofs p ON p.ontology_id=f.ontology_id AND p.fingerprint=f.fingerprint
WHERE f.ontology_id=? AND f.status IN ('new', 'acknowledged') ORDER BY f.relevance*f.magnitude*f.confidence, f.fingerprint DESC`, ontologyID)
		if err != nil {
			return nil, err
		}
		type sized struct {
			fp string
			n  int64
		}
		cands, err := scanAll(rows, func(r rowScanner) (sized, error) {
			var c sized
			return c, r.Scan(&c.fp, &c.n)
		})
		if err != nil {
			return nil, err
		}
		var fps []string
		for _, c := range cands {
			if held <= FoundryFindingProofBytes {
				break
			}
			if slices.Contains(crowded, c.fp) {
				continue
			}
			fps, held = append(fps, c.fp), held-c.n
		}
		if err := crowd(fps); err != nil {
			return nil, err
		}
	}
	return crowded, nil
}

// RecordFoundryFindingCheckFailures adds one to the check failures of each
// open finding a re-check could not read (budget, too broad, throttled,
// contended), and returns their counts; a published Seen resets one. The
// third in a row is the worker's to make stale (unreadable).
func (s *mysqlDB) RecordFoundryFindingCheckFailures(ctx context.Context, workerID, runID string, fingerprints []string) (map[string]uint8, error) {
	counts := map[string]uint8{}
	err := s.withFoundryFindingRun(ctx, workerID, runID, false, func(tx *mysqlDB, run *model.FoundryFindingsRun) error {
		for batch := range slices.Chunk(fingerprints, 200) {
			if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_findings SET check_failures=LEAST(check_failures + 1, 250), last_run_id=?, last_checked_at=NOW(6)
WHERE ontology_id=? AND fingerprint IN (`+idPlaceholders(len(batch))+`) AND status IN ('new', 'acknowledged', 'accepted')`,
				append([]any{run.ID, run.OntologyID}, toAnySlice(batch)...)...); err != nil {
				return err
			}
			rows, err := tx.db.QueryContext(ctx, `SELECT fingerprint, check_failures FROM foundry_findings WHERE ontology_id=? AND fingerprint IN (`+idPlaceholders(len(batch))+`)`,
				append([]any{run.OntologyID}, toAnySlice(batch)...)...)
			if err != nil {
				return err
			}
			for rows.Next() {
				var fp string
				var n uint8
				if err := rows.Scan(&fp, &n); err != nil {
					_ = rows.Close()
					return err
				}
				counts[fp] = n
			}
			_ = rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
		}
		return nil
	})
	return counts, err
}
