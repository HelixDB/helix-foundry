package foundryfindingsworker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"strings"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// checkedKinds are the kinds phase A re-checks: leads are re-checked by their goal's criteria pass.
var checkedKinds = []model.FindingKind{model.FindingInsight, model.FindingChange, model.FindingDecision, model.FindingEmerging}

// storedOf reads an open finding as the re-check takes it: its proof and body without trust. A finding
// whose proof was stripped (it is old) has none to replay.
func storedOf(f *model.FoundryFinding) (findings.Stored, bool, error) {
	st := findings.Stored{
		Fingerprint: f.Fingerprint, Kind: f.Kind, Origin: f.Origin, Status: f.Status, LastMeasured: findings.DayOf(f.LastMeasuredAt),
		Failures: int(f.CheckFailures), GoneOnce: f.Origin == model.OriginDetector && f.CheckFailures >= 1, TimeDep: map[findings.EvidenceID]bool{},
	}
	body, err := findings.ParseBody(f.Body)
	if err != nil {
		return st, false, fmt.Errorf("finding %s: %w", f.Fingerprint, err)
	}
	st.Body = body
	if f.Proof == nil || f.Proof.ExpiredAt != nil {
		return st, false, nil
	}
	if st.Proof, err = findings.ParseProof(f.Proof.JSON); err != nil {
		return st, false, fmt.Errorf("finding %s: %w", f.Fingerprint, err)
	}
	return st, true, nil
}

// replays is phase A's reads: each open agent or decision finding, and each emerging finding of a
// `Watch`, has its Live reads replayed on the current load, version and day; claims are evaluated on the
// fresh answers (findings.AgentCheck), and a decision's flips checked. Detector findings are re-checked
// after detection (detectorChecks) and series-emerging ones on their history (emergingChecks).
func (rc *runCtx) replays(ctx context.Context) error {
	rows, err := rc.r.db.ListFoundryFindingsToCheck(ctx, rc.ont, checkedKinds, findings.RechecksPerRun)
	if err != nil {
		return fmt.Errorf("list the findings to re-check: %w", err)
	}
	rc.toCheck = rows
	rc.cov.Rechecked = len(rows)
	var failed []string
	for _, f := range rows {
		if f.Origin != model.OriginAgent {
			continue
		}
		st, whole, err := storedOf(f)
		if err != nil {
			rc.cov.Notes = append(rc.cov.Notes, noteOut{Family: string(f.Family), Identity: f.Fingerprint, Why: "a finding can't be re-checked"})
			continue
		}
		if !whole {
			continue
		}
		rec, err := rc.checkAgent(ctx, st)
		switch {
		case errors.Is(err, ErrStale):
			return ErrStale
		case err != nil && isStop(err):
			return err
		case err != nil:
			rc.cov.Notes = append(rc.cov.Notes, noteOut{Family: string(f.Family), Identity: f.Fingerprint, Why: "a re-check failed: " + truncate(err.Error(), 120)})
			continue
		}
		if rec.Failures > int(f.CheckFailures) {
			failed = append(failed, f.Fingerprint)
		}
		rc.applyCheck(f, st, rec)
	}
	if len(failed) > 0 {
		if _, err := rc.r.db.RecordFoundryFindingCheckFailures(ctx, rc.r.workerID, rc.run.ID, failed); err != nil {
			return rc.mapStale(err)
		}
	}
	return nil
}

func isStop(err error) bool {
	var s *stopErr
	return errors.As(err, &s)
}

// checkAgent replays f's Live reads and checks its claims, and for a decision its flips (findings.CheckAgent,
// the path a person's re-check takes too).
func (rc *runCtx) checkAgent(ctx context.Context, st findings.Stored) (findings.Recheck, error) {
	return findings.CheckAgent(st, rc.asked, func(read json.RawMessage, asked findings.Day) (findings.Outcome, error) {
		return rc.replayOutcome(ctx, read, asked)
	})
}

// replayOutcome is one read's outcome on the current load at a day. A call that failed for a reason a later
// run can mend is a Failed outcome the check keeps the finding through; a paused or busy database ends the run.
func (rc *runCtx) replayOutcome(ctx context.Context, read json.RawMessage, asked findings.Day) (findings.Outcome, error) {
	reply, err := rc.rd.ReadAt(ctx, []json.RawMessage{read}, asked)
	var re *ReadError
	switch {
	case errors.Is(err, ErrStale):
		return nil, ErrStale
	case errors.As(err, &re):
		switch re.Why {
		case ReadPaused, ReadBusy:
			return nil, rc.stopFor(err)
		case ReadBudget, ReadThrottled, ReadContended:
			return findings.Failed{Code: string(re.Why)}, nil
		}
		return nil, err
	case err != nil:
		return nil, err
	case reply.Overlapped:
		return findings.Failed{Code: "overlapped"}, nil
	}
	if a, ok := reply.Outcomes[0].(findings.Answered); ok {
		rc.names.learn(a.Answer)
		if asked == rc.asked {
			rc.remember(read, a.Answer)
		}
	}
	return reply.Outcomes[0], nil
}

// applyCheck turns a re-check into what is published: a finding seen again is written with its fresh proof, a
// finding lost goes stale.
func (rc *runCtx) applyCheck(f *model.FoundryFinding, st findings.Stored, rec findings.Recheck) {
	switch ev := rec.Event.(type) {
	case findings.Seen:
		proof := st.Proof
		if rec.Proof != nil {
			proof = *rec.Proof
		}
		if w, err := rc.touch(f, proof, ev); err == nil {
			rc.put(w)
		}
	case findings.Lost:
		rc.lose(f.Fingerprint, ev.Reason)
	case nil:
		if lost, old := findings.StaleByAge(st, rc.asked); old {
			rc.lose(f.Fingerprint, lost.Reason)
		}
	}
}

// touch is the write of a finding seen again with a proof: its stored content, the fresh proof, and text
// rendered from it. Its scores are the stored ones: nothing it says moved.
func (rc *runCtx) touch(f *model.FoundryFinding, proof findings.Proof, ev findings.Event) (store.FoundryFindingWrite, error) {
	raw, err := findings.MarshalProof(proof)
	if err != nil {
		return store.FoundryFindingWrite{}, err
	}
	w := store.FoundryFindingWrite{
		Fingerprint: f.Fingerprint, Event: ev, Kind: f.Kind, Family: f.Family, Tab: f.Tab, Origin: f.Origin, Challenge: f.Challenge,
		Score: f.Score, Relevance: f.Relevance, Magnitude: f.Magnitude, Confidence: f.Confidence, Novelty: f.Novelty, Template: f.Template,
		Text: segmentsJSON(proof.Text.Segments(rc.names)), Body: f.Body, Targets: f.Targets, Context: f.Context, ReadKeys: f.ReadKeys, QuotedDocs: f.QuotedDocs,
		Proof: raw, ProofHash: hashOf(raw), AskedOn: rc.asked.Time(),
	}
	if len(f.Identities) > 0 {
		w.Identities = jsonOf(f.Identities)
	}
	if len(w.Proof) > maxProofBytes || len(w.Text) > maxTextBytes {
		return w, errors.New("too large")
	}
	if f.GoalID != nil {
		w.GoalID = *f.GoalID
	}
	// a lead is kept under its subject and criteria revision, as writeOf wrote it
	if f.Kind == model.FindingLead {
		body, err := findings.ParseBody(f.Body)
		lead, ok := body.(findings.Lead)
		if err != nil || !ok {
			return w, errors.New("a lead whose body is not a lead")
		}
		identity := lead.Identity
		if identity == "" {
			identity = lead.Subject.ID
		}
		rank := f.Magnitude
		w.GoalID, w.CriteriaRev, w.RankValue = string(lead.Goal), lead.CriteriaRev, &rank
		w.Subject = &model.FoundryFindingsSubject{Type: lead.Subject.Type, ID: lead.Subject.ID, Hash: store.FoundrySubjectHash(lead.Subject.Type, identity)}
	}
	return w, nil
}

// holdRecorded makes the baseline of each key an open change finding recorded its evidence on that recorded answer
// (findings.RecordedBaselines), in place of the newest measure on another load state: the finding of a change that is
// still true is seen again by the next load of the same data, not lost as not refound. Detection, the gate and the
// source-change guard read the baselines after it. A finding not under re-check this run (the run takes the 40 least
// recently checked) or whose proof was stripped holds nothing: its key keeps the newest baseline.
func (rc *runCtx) holdRecorded() {
	var open []findings.Stored
	for _, f := range rc.toCheck {
		if f.Origin != model.OriginDetector || f.Kind != model.FindingChange {
			continue
		}
		if st, whole, err := storedOf(f); err == nil && whole {
			open = append(open, st)
		}
	}
	for key, b := range findings.RecordedBaselines(open, rc.cur) {
		rc.base[key] = b
		if k, err := findings.ReadKey(b.Read); err == nil {
			rc.stored[k] = b
		}
	}
}

// detectorChecks is phase A for detector findings, once detection has run: a finding detection made again
// is seen (its write is detection's); one whose measures were read this run and that detection did not make
// again is gone (a time-dependent one the second time); one on an identity the catalogue no longer plans
// is not measurable; one whose measures were not read waits, and is stale after seven days unmeasured.
func (rc *runCtx) detectorChecks(ctx context.Context) error {
	planned := maps.Clone(rc.adhocShapes)
	if planned == nil {
		planned = map[string]bool{}
	}
	for _, p := range rc.plan.Measures {
		planned[shapeOf(p.Read())] = true
	}
	for _, g := range rc.goals {
		if p, ok := g.Planned(); ok {
			planned[shapeOf(p.Read())] = true
		}
	}
	measured := map[string]bool{}
	timeDep := map[string]bool{}
	for _, m := range rc.cur {
		if _, ok := m.Usable(); ok {
			s := shapeOf(m.Read)
			measured[s], timeDep[s] = true, m.TimeDep
		}
	}
	var gone []string
	for _, f := range rc.toCheck {
		// a hunt's miss pattern is the hunt pass's: it rests on reads that name subjects, which no catalogue plans
		if f.Origin != model.OriginDetector || f.Kind == model.FindingEmerging || f.Family == model.FamilyHunt {
			continue
		}
		if rc.emitted[f.Fingerprint] {
			continue
		}
		st, whole, err := storedOf(f)
		if err != nil || !whole {
			continue
		}
		inCatalogue, seen := true, true
		for _, ev := range st.Proof.Evidence {
			if _, live := ev.At.(findings.AtLive); !live || !measureEvidence.MatchString(string(ev.ID)) {
				continue
			}
			s := shapeOf(ev.Read)
			inCatalogue = inCatalogue && planned[s]
			seen = seen && measured[s]
			st.TimeDep[ev.ID] = timeDep[s]
		}
		rec := findings.DetectorCheck(st, inCatalogue, seen, false, findings.Opens{}, f.Magnitude, nil, rc.asked)
		if rec.GoneOnce && !st.GoneOnce {
			gone = append(gone, f.Fingerprint)
		}
		if lost, ok := rec.Event.(findings.Lost); ok {
			rc.lose(f.Fingerprint, lost.Reason)
		}
	}
	if len(gone) > 0 {
		if _, err := rc.r.db.RecordFoundryFindingCheckFailures(ctx, rc.r.workerID, rc.run.ID, gone); err != nil {
			return rc.mapStale(err)
		}
	}
	return nil
}

// measureEvidence is the id of a detector's evidence of a measure ("e1", "e2"); the plan's, the
// provenance and why reads have others.
var measureEvidence = regexp.MustCompile(`^e[0-9]+$`)

var dateLiteral = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)

// shapeOf is a read with its dates replaced by their role: windows and series change them every run,
// so what says "the same measure" is the read without them.
func shapeOf(read json.RawMessage) string {
	var v any
	dec := json.NewDecoder(bytes.NewReader(read))
	dec.UseNumber()
	if dec.Decode(&v) != nil {
		return string(read)
	}
	var norm func(any) any
	norm = func(v any) any {
		switch v := v.(type) {
		case string:
			if dateLiteral.MatchString(v) {
				return "D"
			}
			return v
		case map[string]any:
			for k, x := range v {
				v[k] = norm(x)
			}
			return v
		case []any:
			for i, x := range v {
				v[i] = norm(x)
			}
			return v
		}
		return v
	}
	out, err := json.Marshal(norm(v))
	if err != nil {
		return strings.TrimSpace(string(read))
	}
	return string(out)
}
