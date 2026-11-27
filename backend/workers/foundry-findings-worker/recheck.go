package foundryfindingsworker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
		rec, err := rc.checkAgent(ctx, f, st)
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

// checkAgent replays f's Live reads and checks its claims, and for a decision its flips.
func (rc *runCtx) checkAgent(ctx context.Context, f *model.FoundryFinding, st findings.Stored) (findings.Recheck, error) {
	for _, ev := range st.Proof.Evidence {
		if at, live := ev.At.(findings.AtLive); live {
			st.TimeDep[ev.ID] = at.AskedOn != rc.asked
		}
	}
	now := map[findings.EvidenceID]findings.Outcome{}
	for _, ev := range st.Proof.Evidence {
		if _, live := ev.At.(findings.AtLive); !live {
			continue
		}
		o, err := rc.replayOutcome(ctx, ev.Read, rc.asked)
		if err != nil {
			return findings.Recheck{}, err
		}
		now[ev.ID] = o
	}
	rec, need, err := findings.AgentCheck(st, now, nil)
	if err != nil {
		return rec, err
	}
	if len(need) > 0 {
		original := map[findings.EvidenceID]findings.Outcome{}
		for _, id := range need {
			ev, _ := st.Proof.EvidenceByID(id)
			at := ev.At.(findings.AtLive)
			o, err := rc.replayOutcome(ctx, ev.Read, at.AskedOn)
			if err != nil {
				return rec, err
			}
			original[id] = o
		}
		if rec, _, err = findings.AgentCheck(st, now, original); err != nil {
			return rec, err
		}
	}
	if d, ok := st.Body.(findings.Decision); ok {
		if _, held := rec.Event.(findings.Seen); held && rec.Proof != nil {
			explains := map[int]findings.Outcome{}
			for i, fl := range d.Flips {
				if _, removal := fl.(findings.RemovalFlip); !removal {
					continue
				}
				for _, ev := range st.Proof.Evidence {
					if k, _ := readKindOf(ev.Read); k == "explain" {
						explains[i] = now[ev.ID]
						break
					}
				}
			}
			if lost, flipped := findings.DecisionCheck(d, *rec.Proof, explains); flipped {
				rec.Event, rec.Proof = lost, nil
			}
		}
	}
	return rec, nil
}

func readKindOf(read json.RawMessage) (string, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(read, &m); err != nil || len(m) != 1 {
		return "", errors.New("a read is an object with one key")
	}
	for k := range m {
		return k, nil
	}
	return "", nil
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
	if len(w.Proof) > maxProofBytes || len(w.Text) > maxTextBytes {
		return w, errors.New("too large")
	}
	if f.GoalID != nil {
		w.GoalID = *f.GoalID
	}
	return w, nil
}

// detectorChecks is phase A for detector findings, once detection has run: a finding detection made again
// is seen (its write is detection's); one whose measures were read this run and that detection did not make
// again is gone (a time-dependent one the second time); one on an identity the catalogue no longer plans
// is not measurable; one whose measures were not read waits, and is stale after seven days unmeasured.
func (rc *runCtx) detectorChecks(ctx context.Context) error {
	planned := map[string]bool{}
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
		if f.Origin != model.OriginDetector || f.Kind == model.FindingEmerging {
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
