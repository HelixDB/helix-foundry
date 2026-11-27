package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// A finding's row and its status columns. The status the columns hold is the
// sealed model.FindingStatus (findings.Next is its lifecycle):
//
//	status        new | acknowledged | accepted | dismissed | stale
//	was_status    the open status a stale finding was (new, acknowledged, accepted)
//	stale_*       why, and when, it went stale
//	decided_*     who last acknowledged, accepted or dismissed it (kept while it
//	              stays that way, even stale; none once it is new again)
//	accepted_*    the option accepted and the hash of the proof it was accepted on
//	dismissal     a measured finding's magnitude and targets at dismissal, or a
//	              lead's reason and the latest success date then

const foundryFindingColumns = `ontology_id, workspace_id, fingerprint, kind, family, tab, origin, challenge, status, was_status, stale_reason, stale_detail,
  stale_at, decided_by, decided_at, accepted_option, accepted_proof_hash, magnitude_at_dismissal, targets_at_dismissal, dismiss_reason,
  success_on_at_dismissal, score, relevance, magnitude, confidence, novelty, template, text_json, body_json, targets_json, read_keys, quoted_docs,
  goal_id, subject_hash, subject_type, subject_id, criteria_rev, rank_value, first_run_id, last_run_id, last_load_id, first_seen_at, last_seen_at,
  last_measured_at, last_checked_at, check_failures, identities`

// scanFoundryFinding reads foundryFindingColumns, then context_json when withContext.
func scanFoundryFinding(row rowScanner, withContext bool) (*model.FoundryFinding, error) {
	return scanFoundryFindingWith(row, withContext)
}

// scanFoundryFindingWith is scanFoundryFinding with more columns after,
// scanned into extra.
func scanFoundryFindingWith(row rowScanner, withContext bool, extra ...any) (*model.FoundryFinding, error) {
	var f model.FoundryFinding
	var kind, family, tab, origin, challenge, status string
	var was, staleReason, decidedBy, option, proofHash, dismissReason, goalID, subjectType, subjectID sql.NullString
	var staleDetail, targetsAt, subjectHash []byte
	var staleAt, decidedAt, successOn sql.NullTime
	var magnitudeAt, rank sql.NullFloat64
	var criteriaRev sql.NullInt64
	var text, body, targets, readKeys, quoted, context, identities []byte
	dest := []any{&f.OntologyID, &f.WorkspaceID, &f.Fingerprint, &kind, &family, &tab, &origin, &challenge, &status, &was, &staleReason, &staleDetail,
		&staleAt, &decidedBy, &decidedAt, &option, &proofHash, &magnitudeAt, &targetsAt, &dismissReason, &successOn, &f.Score, &f.Relevance, &f.Magnitude,
		&f.Confidence, &f.Novelty, &f.Template, &text, &body, &targets, &readKeys, &quoted, &goalID, &subjectHash, &subjectType, &subjectID, &criteriaRev,
		&rank, &f.FirstRunID, &f.LastRunID, &f.LastLoadID, &f.FirstSeenAt, &f.LastSeenAt, &f.LastMeasuredAt, &f.LastCheckedAt, &f.CheckFailures, &identities}
	if withContext {
		dest = append(dest, &context)
	}
	if err := row.Scan(append(dest, extra...)...); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	f.Kind, f.Family, f.Tab, f.Origin, f.Challenge = model.FindingKind(kind), model.FindingFamily(family), model.FindingTab(tab), model.FindingOrigin(origin), model.FindingChallenge(challenge)
	var err error
	if f.Status, err = foundryFindingStatus(f.Kind, status, was, staleReason, staleDetail, option, proofHash, magnitudeAt, targetsAt, dismissReason, successOn); err != nil {
		return nil, fmt.Errorf("finding %s: %w", f.Fingerprint, err)
	}
	f.DecidedBy, f.DecidedAt, f.StaleAt = decidedBy.String, timePtr(decidedAt), timePtr(staleAt)
	f.Text, f.Body, f.Targets, f.ReadKeys, f.QuotedDocs, f.Context = text, body, targets, readKeys, quoted, context
	if len(identities) > 0 {
		if err := json.Unmarshal(identities, &f.Identities); err != nil {
			return nil, fmt.Errorf("finding %s: identities: %w", f.Fingerprint, err)
		}
	}
	f.GoalID = stringPtr(goalID)
	if subjectHash != nil {
		f.Subject = &model.FoundryFindingsSubject{Type: subjectType.String, ID: subjectID.String, Hash: subjectHash}
	}
	if criteriaRev.Valid {
		v := uint32(criteriaRev.Int64)
		f.CriteriaRev = &v
	}
	if rank.Valid {
		f.RankValue = &rank.Float64
	}
	return &f, nil
}

// foundryFindingStatus assembles the status the columns hold.
func foundryFindingStatus(kind model.FindingKind, status string, was, staleReason sql.NullString, staleDetail []byte, option, proofHash sql.NullString,
	magnitudeAt sql.NullFloat64, targetsAt []byte, dismissReason sql.NullString, successOn sql.NullTime) (model.FindingStatus, error) {
	open := func(name string) (model.FindingOpen, error) {
		switch name {
		case "new":
			return model.FindingNew{}, nil
		case "acknowledged":
			return model.FindingAcknowledged{}, nil
		case "accepted":
			return model.FindingAccepted{Option: option.String, ProofHash: proofHash.String}, nil
		}
		return nil, fmt.Errorf("status %q is not an open status", name)
	}
	switch status {
	case "dismissed":
		if kind == model.FindingLead {
			d := model.DismissalLead{Reason: model.FindingDismissReason(dismissReason.String)}
			if successOn.Valid {
				d.SuccessOn = &successOn.Time
			}
			return model.FindingDismissed{Why: d}, nil
		}
		d := model.DismissalMeasured{MagnitudeAt: magnitudeAt.Float64}
		if len(targetsAt) > 0 {
			if err := json.Unmarshal(targetsAt, &d.TargetsAt); err != nil {
				return nil, fmt.Errorf("targets at dismissal: %w", err)
			}
		}
		return model.FindingDismissed{Why: d}, nil
	case "stale":
		reason, err := model.ParseFindingStaleReason(staleReason.String, staleDetail)
		if err != nil {
			return nil, err
		}
		wasOpen, err := open(was.String)
		if err != nil {
			return nil, err
		}
		return model.FindingStale{Reason: reason, Was: wasOpen}, nil
	}
	return open(status)
}

// lockFoundryFinding reads a finding FOR UPDATE: ErrNotFound for none.
func (s *mysqlDB) lockFoundryFinding(ctx context.Context, ontologyID, fingerprint string) (*model.FoundryFinding, error) {
	return scanFoundryFinding(s.db.QueryRowContext(ctx, `SELECT `+foundryFindingColumns+` FROM foundry_findings WHERE ontology_id=? AND fingerprint=? FOR UPDATE`,
		ontologyID, fingerprint), false)
}

// statusColumns are the columns a status sets, with the decider kept where the
// finding stays acknowledged or accepted (also when stale), and cleared where
// it is new or dismissed (the caller sets the dismisser).
func statusColumns(f *model.FoundryFinding, to model.FindingStatus) (set string, args []any) {
	var was, staleReason, staleDetail, option, proofHash, staleAt any
	eff := to
	if st, ok := to.(model.FindingStale); ok {
		eff = st.Was
		was, staleReason, staleAt = st.Was.Name(), st.Reason.Code(), time.Now().UTC()
		if f.StaleAt != nil {
			if _, stale := f.Status.(model.FindingStale); stale {
				staleAt = *f.StaleAt
			}
		}
		if d := st.Reason.Detail(); len(d) > 0 {
			staleDetail = string(d)
		}
	}
	if a, ok := eff.(model.FindingAccepted); ok {
		option, proofHash = a.Option, a.ProofHash
	}
	by, at := any(nil), any(nil)
	switch eff.(type) {
	case model.FindingAcknowledged, model.FindingAccepted:
		if f.DecidedBy != "" && f.DecidedAt != nil {
			by, at = f.DecidedBy, f.DecidedAt.UTC()
		}
	}
	var magnitude, targets, reason, successOn any
	if d, ok := to.(model.FindingDismissed); ok {
		switch w := d.Why.(type) {
		case model.DismissalMeasured:
			magnitude = w.MagnitudeAt
			b, _ := json.Marshal(append([]string{}, w.TargetsAt...))
			targets = string(b)
		case model.DismissalLead:
			reason = string(w.Reason)
			if w.SuccessOn != nil {
				successOn = w.SuccessOn.UTC()
			}
		}
	}
	return `status=?, was_status=?, stale_reason=?, stale_detail=?, stale_at=?, decided_by=?, decided_at=?, accepted_option=?, accepted_proof_hash=?,
  magnitude_at_dismissal=?, targets_at_dismissal=?, dismiss_reason=?, success_on_at_dismissal=?`,
		[]any{to.Name(), was, staleReason, staleDetail, staleAt, by, at, option, proofHash, magnitude, targets, reason, successOn}
}

// writeFoundryFindingStatus moves a locked finding to status to, leaving its
// content as it is.
func (s *mysqlDB) writeFoundryFindingStatus(ctx context.Context, f *model.FoundryFinding, to model.FindingStatus) error {
	set, args := statusColumns(f, to)
	_, err := s.db.ExecContext(ctx, `UPDATE foundry_findings SET `+set+` WHERE ontology_id=? AND fingerprint=?`, append(args, f.OntologyID, f.Fingerprint)...)
	if err != nil {
		return fmt.Errorf("write finding %s's status: %w", f.Fingerprint, err)
	}
	return nil
}
