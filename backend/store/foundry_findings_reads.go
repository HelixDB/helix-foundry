package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// foundryFindingStatusOrder is the order a page lists statuses in: what needs
// a person first.
var foundryFindingStatusOrder = []string{"new", "acknowledged", "accepted", "stale", "dismissed"}

// FoundryFindingMaxPage is the most findings a page holds.
const FoundryFindingMaxPage = 50

type foundryFindingPageToken struct {
	Status      int     `json:"s"`
	Score       float64 `json:"v"`
	Fingerprint string  `json:"f"`
}

// FoundrySubjectHash is the hash a lead is looked up and excluded by: the
// SHA-256 of its type and its identity (the criteria's identifier value, else
// the entity id), length-prefixed.
func FoundrySubjectHash(subjectType, identity string) []byte {
	h := sha256.New()
	fmt.Fprintf(h, "%d:%s%d:%s", len(subjectType), subjectType, len(identity), identity)
	return h.Sum(nil)
}

// ListFoundryFindings is a page of an ontology's findings, in the order
// status (new, acknowledged, accepted, stale, dismissed), score descending,
// fingerprint, each status read by its index; a next page token when more
// follow. Proofs are never loaded, and context_json only for the filter's
// WithContext. ErrInvalidPageToken for a token this did not make.
func (s *mysqlDB) ListFoundryFindings(ctx context.Context, f model.FoundryFindingsFilter) ([]*model.FoundryFinding, string, error) {
	size := f.PageSize
	if size <= 0 || size > FoundryFindingMaxPage {
		size = FoundryFindingMaxPage
	}
	statuses := f.Statuses
	if len(statuses) == 0 {
		statuses = foundryFindingStatusOrder
	}
	for _, st := range statuses {
		if !slices.Contains(foundryFindingStatusOrder, st) {
			return nil, "", fmt.Errorf("unknown finding status %q", st)
		}
	}
	var token foundryFindingPageToken
	if f.PageToken != "" {
		raw, err := base64.RawURLEncoding.DecodeString(f.PageToken)
		if err == nil {
			err = json.Unmarshal(raw, &token)
		}
		if err != nil || token.Status < 0 || token.Status >= len(foundryFindingStatusOrder) || token.Fingerprint == "" {
			return nil, "", fmt.Errorf("%w: finding page token", ErrInvalidPageToken)
		}
	}
	cond := []string{"ontology_id=?"}
	base := []any{f.OntologyID}
	if f.Kind != "" {
		cond, base = append(cond, "kind=?"), append(base, string(f.Kind))
	}
	if f.Tab != "" {
		cond, base = append(cond, "tab=?"), append(base, string(f.Tab))
	}
	if f.GoalID != "" {
		cond, base = append(cond, "goal_id=?"), append(base, f.GoalID)
	}
	if f.SubjectType != "" {
		// A lead's hash is of its identity, which is not its entity's id when its goal's criteria name an identifier;
		// an open lead keeps its entity id as well.
		cond = append(cond, "(subject_hash=? OR (subject_type=? AND subject_id=?))")
		base = append(base, FoundrySubjectHash(f.SubjectType, f.SubjectID), f.SubjectType, f.SubjectID)
	}
	columns := foundryFindingColumns
	if f.WithContext {
		columns += ", context_json"
	}
	var out []*model.FoundryFinding
	for i, st := range foundryFindingStatusOrder {
		if !slices.Contains(statuses, st) || i < token.Status {
			continue
		}
		conds, args := append(slices.Clone(cond), "status=?"), append(slices.Clone(base), st)
		if f.PageToken != "" && i == token.Status {
			conds, args = append(conds, "(score < ? OR (score = ? AND fingerprint > ?))"), append(args, token.Score, token.Score, token.Fingerprint)
		}
		rows, err := s.db.QueryContext(ctx, `SELECT `+columns+` FROM foundry_findings`+whereClause(conds)+` ORDER BY score DESC, fingerprint LIMIT ?`,
			append(args, size+1-len(out))...)
		if err != nil {
			return nil, "", fmt.Errorf("list findings: %w", err)
		}
		page, err := scanAll(rows, func(r rowScanner) (*model.FoundryFinding, error) { return scanFoundryFinding(r, f.WithContext) })
		if err != nil {
			return nil, "", err
		}
		out = append(out, page...)
		if len(out) > size {
			break
		}
	}
	next := ""
	if len(out) > size {
		out = out[:size]
		last := out[len(out)-1]
		raw, _ := json.Marshal(foundryFindingPageToken{Status: slices.Index(foundryFindingStatusOrder, last.Status.Name()), Score: last.Score, Fingerprint: last.Fingerprint})
		next = base64.RawURLEncoding.EncodeToString(raw)
	}
	return out, next, nil
}

// GetFoundryFinding is one finding with its proof (none for a dismissed one)
// and context: ErrNotFound for none.
func (s *mysqlDB) GetFoundryFinding(ctx context.Context, ontologyID, fingerprint string) (*model.FoundryFinding, error) {
	f, err := scanFoundryFinding(s.db.QueryRowContext(ctx, `SELECT `+foundryFindingColumns+`, context_json FROM foundry_findings WHERE ontology_id=? AND fingerprint=?`,
		ontologyID, fingerprint), true)
	if err != nil {
		return nil, err
	}
	var p model.FoundryFindingsProof
	var proof string
	var expired sql.NullTime
	switch err := s.db.QueryRowContext(ctx, `SELECT proof_json, proof_hash, asked_on, expired_at FROM foundry_finding_proofs WHERE ontology_id=? AND fingerprint=?`,
		ontologyID, fingerprint).Scan(&proof, &p.Hash, &p.AskedOn, &expired); {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return nil, fmt.Errorf("read finding %s's proof: %w", fingerprint, err)
	default:
		p.JSON, p.ExpiredAt = json.RawMessage(proof), timePtr(expired)
		f.Proof = &p
	}
	return f, nil
}

// ListFoundryFindingsToCheck is up to limit of an ontology's open findings of
// kinds (all when none), the longest unchecked first, with their proofs and
// contexts: what a re-check replays.
func (s *mysqlDB) ListFoundryFindingsToCheck(ctx context.Context, ontologyID string, kinds []model.FindingKind, limit int) ([]*model.FoundryFinding, error) {
	conds, args := []string{"f.ontology_id=?", "f.status IN ('new', 'acknowledged', 'accepted')"}, []any{ontologyID}
	if len(kinds) > 0 {
		conds = append(conds, "f.kind IN ("+idPlaceholders(len(kinds))+")")
		for _, k := range kinds {
			args = append(args, string(k))
		}
	}
	cols := strings.ReplaceAll(strings.ReplaceAll(foundryFindingColumns, "\n  ", " "), ", ", ", f.")
	rows, err := s.db.QueryContext(ctx, `SELECT f.`+cols+`, f.context_json, p.proof_json, p.proof_hash, p.asked_on, p.expired_at FROM foundry_findings f
LEFT JOIN foundry_finding_proofs p ON p.ontology_id=f.ontology_id AND p.fingerprint=f.fingerprint`+whereClause(conds)+` ORDER BY f.last_checked_at, f.fingerprint LIMIT ?`,
		append(args, limit)...)
	if err != nil {
		return nil, fmt.Errorf("list findings to check: %w", err)
	}
	return scanAll(rows, func(r rowScanner) (*model.FoundryFinding, error) {
		var proof, hash sql.NullString
		var asked, expired sql.NullTime
		f, err := scanFoundryFindingWith(r, true, &proof, &hash, &asked, &expired)
		if err != nil {
			return nil, err
		}
		if proof.Valid {
			f.Proof = &model.FoundryFindingsProof{JSON: json.RawMessage(proof.String), Hash: hash.String, AskedOn: asked.Time, ExpiredAt: timePtr(expired)}
		}
		return f, nil
	})
}

// ListFoundryFindingStates is every finding of an ontology, with no content:
// what the gate needs to know of the dismissed and the last seen.
func (s *mysqlDB) ListFoundryFindingStates(ctx context.Context, ontologyID string) ([]model.FoundryFindingsState, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+foundryFindingColumns+` FROM foundry_findings WHERE ontology_id=?`, ontologyID)
	if err != nil {
		return nil, fmt.Errorf("list finding states: %w", err)
	}
	return scanAll(rows, func(r rowScanner) (model.FoundryFindingsState, error) {
		f, err := scanFoundryFinding(r, false)
		if err != nil {
			return model.FoundryFindingsState{}, err
		}
		st := model.FoundryFindingsState{Fingerprint: f.Fingerprint, Kind: f.Kind, Family: f.Family, Status: f.Status, GoalID: f.GoalID, Magnitude: f.Magnitude,
			Score: f.Score, LastMeasuredAt: f.LastMeasuredAt, LastCheckedAt: f.LastCheckedAt, CheckFailures: f.CheckFailures, Identities: f.Identities}
		if f.Subject != nil {
			st.SubjectHash = f.Subject.Hash
		}
		return st, nil
	})
}

// ListFoundryLeadExclusions are a goal's dismissed leads (at most 2,000, the
// newest), by subject hash: what its criteria pass leaves out, with the
// success date at dismissal an already_handled one reopens on.
func (s *mysqlDB) ListFoundryLeadExclusions(ctx context.Context, ontologyID, goalID string) ([]model.FoundryLeadExclusion, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT fingerprint, subject_hash, dismiss_reason, success_on_at_dismissal, decided_at FROM foundry_findings
WHERE ontology_id=? AND goal_id=? AND status='dismissed' AND kind='lead' ORDER BY decided_at DESC, fingerprint LIMIT ?`, ontologyID, goalID, FoundryLeadsDismissedKept)
	if err != nil {
		return nil, fmt.Errorf("list lead exclusions: %w", err)
	}
	return scanAll(rows, func(r rowScanner) (model.FoundryLeadExclusion, error) {
		e := model.FoundryLeadExclusion{GoalID: goalID}
		var success, at sql.NullTime
		if err := r.Scan(&e.Fingerprint, &e.SubjectHash, &e.Reason, &success, &at); err != nil {
			return e, err
		}
		e.SuccessOn, e.DismissedAt = timePtr(success), at.Time
		return e, nil
	})
}

// DecideFoundryFinding is a person's decision on a finding: userID's event,
// one of findings.Acknowledge, Accept, Dismiss and Restore, made what
// findings.Next makes of the stored status (ErrBadTransition otherwise), under
// the finding's lock. An Accept must carry the hash of the proof the person
// saw (ErrConflict if the proof was replaced since). A Dismiss deletes the
// proof, and a lead's subject key; it also counts into its goal's dismissals
// (the hunter's mark), and a dismissed emerging finding's hypothesis is
// dismissed with it. A Restore brings a dismissed finding back as new, with no
// proof until a run replaces it; a dismissed lead holds no subject to restore,
// so its row is deleted and its goal's pass is due, which finds it again as a
// new lead (nil is returned). ErrNotFound for none.
func (s *mysqlDB) DecideFoundryFinding(ctx context.Context, ontologyID, fingerprint, userID string, ev findings.Event) (*model.FoundryFinding, error) {
	switch ev.(type) {
	case findings.Acknowledge, findings.Accept, findings.Dismiss, findings.Restore:
	default:
		return nil, fmt.Errorf("a person decides with Acknowledge, Accept, Dismiss or Restore, not %T", ev)
	}
	var out *model.FoundryFinding
	err := s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		f, err := tx.lockFoundryFinding(ctx, ontologyID, fingerprint)
		if err != nil {
			return err
		}
		tr, err := findings.Next(f.Kind, f.Status, ev)
		if err != nil {
			return err
		}
		if tr.To == nil {
			return fmt.Errorf("%w: no status follows", findings.ErrBadTransition)
		}
		switch ev := ev.(type) {
		case findings.Accept:
			var hash string
			if err := tx.db.QueryRowContext(ctx, `SELECT proof_hash FROM foundry_finding_proofs WHERE ontology_id=? AND fingerprint=?`, ontologyID, fingerprint).Scan(&hash); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return ErrConflict
				}
				return err
			}
			if hash != ev.ProofHash {
				return ErrConflict
			}
		case findings.Restore:
			if f.Kind == model.FindingLead {
				if _, err := tx.db.ExecContext(ctx, `DELETE FROM foundry_findings WHERE ontology_id=? AND fingerprint=?`, ontologyID, fingerprint); err != nil {
					return err
				}
				if f.GoalID != nil {
					if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_goals SET dismiss_seq=dismiss_seq+1, h1_due_at=NOW(6) WHERE id=? AND status='active'`, *f.GoalID); err != nil {
						return err
					}
					if err := tx.oweFoundryFindings(ctx, f.WorkspaceID, ontologyID, model.FoundryFindingsHunt, 0, time0); err != nil {
						return err
					}
				}
				return nil
			}
		}
		set, args := statusColumns(f, tr.To)
		extra := ""
		switch tr.To.(type) {
		case model.FindingAcknowledged, model.FindingAccepted:
			extra = `, decided_by=?, decided_at=NOW(6)`
			args = append(args, userID)
		case model.FindingDismissed:
			extra = `, decided_by=?, decided_at=NOW(6)`
			args = append(args, userID)
			if f.Kind == model.FindingLead {
				extra += `, subject_id=NULL`
			}
		}
		if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_findings SET `+set+extra+` WHERE ontology_id=? AND fingerprint=?`, append(args, ontologyID, fingerprint)...); err != nil {
			return err
		}
		if _, dismissed := tr.To.(model.FindingDismissed); dismissed {
			if _, err := tx.db.ExecContext(ctx, `DELETE FROM foundry_finding_proofs WHERE ontology_id=? AND fingerprint=?`, ontologyID, fingerprint); err != nil {
				return err
			}
			if f.Kind == model.FindingLead {
				if f.GoalID != nil {
					if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_goals SET dismiss_seq=dismiss_seq+1 WHERE id=?`, *f.GoalID); err != nil {
						return err
					}
				}
			}
			if f.Kind == model.FindingEmerging {
				d := ev.(findings.Dismiss)
				if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_finding_hypotheses SET state='dismissed', dismissed_magnitude=?, ended_at=NOW(6)
WHERE ontology_id=? AND fingerprint=? AND state='emerging'`, d.Magnitude, ontologyID, fingerprint); err != nil {
					return err
				}
			}
		}
		if _, restored := ev.(findings.Restore); restored && f.Kind == model.FindingEmerging {
			if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_finding_hypotheses SET state='emerging', dismissed_magnitude=NULL, ended_at=NULL
WHERE ontology_id=? AND fingerprint=? AND state='dismissed'`, ontologyID, fingerprint); err != nil {
				return err
			}
		}
		out, err = scanFoundryFinding(tx.db.QueryRowContext(ctx, `SELECT `+foundryFindingColumns+` FROM foundry_findings WHERE ontology_id=? AND fingerprint=?`, ontologyID, fingerprint), false)
		return err
	})
	return out, err
}

// SummarizeFoundryFindings counts the open findings (new, acknowledged and
// accepted) of each of the ontologies, by kind and tab, with how many are new.
func (s *mysqlDB) SummarizeFoundryFindings(ctx context.Context, ontologyIDs []string) ([]model.FoundryFindingsOpenCount, error) {
	var out []model.FoundryFindingsOpenCount
	for batch := range slices.Chunk(ontologyIDs, 200) {
		rows, err := s.db.QueryContext(ctx, `SELECT ontology_id, kind, tab, COUNT(*), SUM(status='new') FROM foundry_findings
WHERE ontology_id IN (`+idPlaceholders(len(batch))+`) AND status IN ('new', 'acknowledged', 'accepted') GROUP BY ontology_id, kind, tab ORDER BY ontology_id, kind, tab`, toAnySlice(batch)...)
		if err != nil {
			return nil, fmt.Errorf("summarize findings: %w", err)
		}
		part, err := scanAll(rows, func(r rowScanner) (model.FoundryFindingsOpenCount, error) {
			var c model.FoundryFindingsOpenCount
			var kind, tab string
			err := r.Scan(&c.OntologyID, &kind, &tab, &c.Open, &c.New)
			c.Kind, c.Tab = model.FindingKind(kind), model.FindingTab(tab)
			return c, err
		})
		if err != nil {
			return nil, err
		}
		out = append(out, part...)
	}
	return out, nil
}

// FoundryFindingVisibilityKept is how many partial grantees' counts an
// ontology keeps; the oldest are replaced.
const FoundryFindingVisibilityKept = 200

// GetFoundryFindingVisibility is a partial grantee's open counts for
// visibilityHash, valid while they were made on the ontology's last published
// run: ErrNotFound when there are none or a newer run published since.
func (s *mysqlDB) GetFoundryFindingVisibility(ctx context.Context, ontologyID, visibilityHash string) (*model.FoundryFindingsVisibility, error) {
	var v model.FoundryFindingsVisibility
	var counts []byte
	err := s.db.QueryRowContext(ctx, `SELECT v.ontology_id, v.visibility_hash, v.workspace_id, v.run_id, v.counts FROM foundry_finding_visibility v
WHERE v.ontology_id=? AND v.visibility_hash=? AND v.run_id <=> (SELECT r.id FROM foundry_finding_runs r
  WHERE r.ontology_id=v.ontology_id AND r.status='published' ORDER BY r.started_at DESC, r.id DESC LIMIT 1)`, ontologyID, visibilityHash).
		Scan(&v.OntologyID, &v.VisibilityHash, &v.WorkspaceID, &v.RunID, &counts)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read finding visibility: %w", err)
	}
	v.Counts = counts
	return &v, nil
}

// PutFoundryFindingVisibility stores a partial grantee's counts made on run
// runID, if it is still the ontology's last published run (ErrStale
// otherwise), replacing the ontology's oldest past FoundryFindingVisibilityKept.
func (s *mysqlDB) PutFoundryFindingVisibility(ctx context.Context, v model.FoundryFindingsVisibility) error {
	return s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		var latest sql.NullString
		if err := tx.db.QueryRowContext(ctx, `SELECT (SELECT r.id FROM foundry_finding_runs r WHERE r.ontology_id=? AND r.status='published'
  ORDER BY r.started_at DESC, r.id DESC LIMIT 1)`, v.OntologyID).Scan(&latest); err != nil {
			return err
		}
		if latest.String != v.RunID {
			return ErrStale
		}
		if _, err := tx.db.ExecContext(ctx, `INSERT INTO foundry_finding_visibility (ontology_id, visibility_hash, workspace_id, run_id, counts) VALUES (?, ?, ?, ?, ?)
ON DUPLICATE KEY UPDATE run_id=VALUES(run_id), counts=VALUES(counts), created_at=NOW(6)`, v.OntologyID, v.VisibilityHash, v.WorkspaceID, v.RunID, string(v.Counts)); err != nil {
			return err
		}
		_, err := tx.db.ExecContext(ctx, `DELETE FROM foundry_finding_visibility WHERE ontology_id=? AND visibility_hash NOT IN (
  SELECT visibility_hash FROM (SELECT visibility_hash FROM foundry_finding_visibility WHERE ontology_id=? ORDER BY created_at DESC, visibility_hash LIMIT ?) kept)`,
			v.OntologyID, v.OntologyID, FoundryFindingVisibilityKept)
		return err
	})
}
