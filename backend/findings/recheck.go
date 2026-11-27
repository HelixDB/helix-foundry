package findings

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Re-check (phase A of every run, and `:check`): each open finding is measured again by the rule of its
// origin, and the result is an Event for Next (or none). These functions are pure: the worker makes the
// reads and passes their outcomes in.

// Re-check bounds.
const (
	// StaleAfterDays is how long a finding may go unmeasured before it is stale.
	StaleAfterDays = 7
	// LeadStaleAfterDays is the same for a lead, which cannot happen while its criteria pass runs.
	LeadStaleAfterDays = 14
	// UnreadableAfter is how many re-checks in a row may fail to read before a finding is stale.
	UnreadableAfter = 3
	// RechecksPerRun bounds the items one run re-checks.
	RechecksPerRun = 40
)

// Stored is an open finding as the store holds it.
type Stored struct {
	Fingerprint string
	Kind        model.FindingKind
	Origin      model.FindingOrigin
	Status      model.FindingStatus
	Proof       Proof
	Body        Body
	// Identity is the detector signal's identity (a detector finding's).
	Identity string
	// TimeDep says, per Live evidence, that its read depends on today's date.
	TimeDep map[EvidenceID]bool
	// LastMeasured is the day the finding was last measured.
	LastMeasured Day
	// Failures counts re-checks in a row that could not read it; GoneOnce that a time-dependent
	// detector finding was not found last time.
	Failures int
	GoneOnce bool
}

// Recheck is the result of one finding's re-check.
type Recheck struct {
	// Event is what Next takes; nil when nothing happened.
	Event Event
	// Proof replaces the stored proof when the finding was seen again with fresh answers.
	Proof *Proof
	// Failures and GoneOnce are the new counters to store.
	Failures int
	GoneOnce bool
}

// DetectorCheck re-checks a detector finding against this run's detection. inCatalogue says its
// identity is still planned; measured that its measure was answered this run; emitted that the detector
// emitted this fingerprint again. A time-dependent finding must be gone twice before it is stale.
//
//	identity not in this version's catalogue → Lost{NotMeasurable}
//	measured, emitted                        → Seen
//	measured, not emitted                    → Lost{NotRefound} (time-dependent: the second time)
//	skipped                                  → none; unmeasured over 7 days → Lost{NotRechecked}
func DetectorCheck(f Stored, inCatalogue, measured, emitted bool, strength Strength, magnitude float64, targets []Target, asOf Day) Recheck {
	out := Recheck{Failures: 0}
	switch {
	case !inCatalogue:
		out.Event = Lost{model.StaleNotMeasurable{}}
	case measured && emitted:
		out.Event = Seen{Strength: strength, Magnitude: magnitude, Targets: targets}
	case measured:
		timeDep := false
		for _, v := range f.TimeDep {
			timeDep = timeDep || v
		}
		if timeDep && !f.GoneOnce {
			out.GoneOnce = true
			return out
		}
		out.Event = Lost{model.StaleNotRefound{}}
	default:
		if asOf.Sub(f.LastMeasured) > StaleAfterDays {
			out.Event = Lost{model.StaleNotRechecked{Since: f.LastMeasured.Time()}}
		}
		out.GoneOnce = f.GoneOnce
	}
	return out
}

// Replayed is the outcome of replaying one Live read of an agent finding.
type Replayed struct {
	Outcome Outcome
}

// schemaGone says a failure names a type, prop or link the version no longer has: the engine's `invalid`.
func schemaGone(f Failed) bool { return f.Code == "invalid" }

// transient says a read could not be made now but may be later.
func transient(f Failed) bool {
	switch f.Code {
	case "budget", "too_broad", "throttled", "contended", "busy", "hub", "overlapped":
		return true
	}
	return false
}

// AgentCheck re-checks an agent finding by replaying each Live read on the current load, version and day (now),
// and evaluating its claims on the fresh answers. If a claim is false and its read depends on today, the same
// reads at the original day (original) say whether it held then (TimePassed) or the data changed
// (DataChanged); need lists the evidence ids whose original replays are wanted, when original lacks them.
//
//	error naming a missing type, prop or link → Lost{SchemaGone}
//	budget, too_broad, throttled, contended   → kept; the third in a row → Lost{Unreadable}
//	all claims true                           → Seen, the proof replaced
//	some false, true at the original day      → Lost{TimePassed}
//	some false, false then too                → Lost{DataChanged{claim, before, after}}
func AgentCheck(f Stored, now, original map[EvidenceID]Outcome) (r Recheck, need []EvidenceID, err error) {
	r.Failures = f.Failures
	fresh := make([]Evidence, 0, len(f.Proof.Evidence))
	for _, ev := range f.Proof.Evidence {
		if _, live := ev.At.(AtLive); !live {
			fresh = append(fresh, ev)
			continue
		}
		switch o := now[ev.ID].(type) {
		case Failed:
			switch {
			case schemaGone(o):
				r.Event = Lost{model.StaleSchemaGone{}}
				return r, nil, nil
			case transient(o):
				r.Failures = f.Failures + 1
				if r.Failures >= UnreadableAfter {
					r.Event = Lost{model.StaleUnreadable{}}
				}
				return r, nil, nil
			}
			return r, nil, fmt.Errorf("evidence %s: unexpected failure %q", ev.ID, o.Code)
		case Answered:
			again, err := reevidence(ev, o)
			if err != nil {
				return r, nil, err
			}
			fresh = append(fresh, again)
		default:
			return r, nil, fmt.Errorf("evidence %s was not replayed", ev.ID)
		}
	}
	r.Failures = 0
	var failing []Named[Claim]
	var actual = map[ClaimID]string{}
	for _, c := range f.Proof.Claims {
		res, err := Eval(c.V, fresh)
		if err != nil || !res.Holds {
			failing = append(failing, c)
			actual[c.ID] = res.Actual
			if err != nil {
				actual[c.ID] = err.Error()
			}
		}
	}
	if len(failing) == 0 {
		p := f.Proof
		p.Evidence = fresh
		r.Proof = &p
		r.Event = Seen{Strength: Opens{}}
		return r, nil, nil
	}
	first := failing[0]
	var timeDep []EvidenceID
	for _, id := range ClaimRefs(first.V) {
		if f.TimeDep[id] {
			timeDep = append(timeDep, id)
		}
	}
	if len(timeDep) == 0 {
		r.Event = Lost{model.StaleDataChanged{Claim: string(first.ID), After: actual[first.ID]}}
		return r, nil, nil
	}
	back := make([]Evidence, 0, len(f.Proof.Evidence))
	for _, ev := range fresh {
		if slices.Contains(timeDep, ev.ID) {
			o, ok := original[ev.ID].(Answered)
			if !ok {
				need = append(need, ev.ID)
				continue
			}
			orig, _ := f.Proof.EvidenceByID(ev.ID)
			again, err := reevidence(orig, o)
			if err != nil {
				return r, nil, err
			}
			ev = again
		}
		back = append(back, ev)
	}
	if len(need) > 0 {
		return r, need, nil
	}
	res, err := Eval(first.V, back)
	if err == nil && res.Holds {
		r.Event = Lost{model.StaleTimePassed{}}
		return r, nil, nil
	}
	r.Event = Lost{model.StaleDataChanged{Claim: string(first.ID), Before: res.Actual, After: actual[first.ID]}}
	return r, nil, nil
}

// OutcomeReplayer reads one item on the current load and version as of a day: the caller's, whose lane, limits and
// failures are its own. An error ends the check (a paused database, a changed load); a read the engine refused
// for now is a Failed outcome, which AgentCheck keeps the finding through.
type OutcomeReplayer func(read json.RawMessage, asked Day) (Outcome, error)

// CheckAgent is AgentCheck with its reads made: every Live read of an agent finding or decision is replayed at
// today; when a claim is false and a read was first made on another day, the reads of that day say whether it
// held then (TimePassed) or the data changed (DataChanged); a decision's flips are checked on the fresh proof
// (DecisionCheck). The worker's phase A and a person's `:check` take this one path.
func CheckAgent(st Stored, today Day, replay OutcomeReplayer) (Recheck, error) {
	st.TimeDep = maps.Clone(st.TimeDep)
	if st.TimeDep == nil {
		st.TimeDep = map[EvidenceID]bool{}
	}
	now := map[EvidenceID]Outcome{}
	for _, ev := range st.Proof.Evidence {
		at, live := ev.At.(AtLive)
		if !live {
			continue
		}
		st.TimeDep[ev.ID] = at.AskedOn != today
		o, err := replay(ev.Read, today)
		if err != nil {
			return Recheck{}, err
		}
		now[ev.ID] = o
	}
	rec, need, err := AgentCheck(st, now, nil)
	if err != nil {
		return rec, err
	}
	if len(need) > 0 {
		original := map[EvidenceID]Outcome{}
		for _, id := range need {
			ev, _ := st.Proof.EvidenceByID(id)
			o, err := replay(ev.Read, ev.At.(AtLive).AskedOn)
			if err != nil {
				return rec, err
			}
			original[id] = o
		}
		if rec, _, err = AgentCheck(st, now, original); err != nil {
			return rec, err
		}
	}
	if d, ok := st.Body.(Decision); ok {
		if _, held := rec.Event.(Seen); held && rec.Proof != nil {
			if lost, flipped := DecisionCheck(d, *rec.Proof); flipped {
				rec.Event, rec.Proof = lost, nil
			}
		}
	}
	return rec, nil
}

// reevidence is an evidence with a new answer, its resolved pointers read again from it.
func reevidence(ev Evidence, o Answered) (Evidence, error) {
	ptrs := make([]string, 0, len(ev.Resolved))
	for p := range ev.Resolved {
		ptrs = append(ptrs, p)
	}
	slices.Sort(ptrs)
	again, err := NewEvidence(ev.ID, ev.Read, ev.At, o.Answer, ptrs...)
	if err != nil {
		// a pointer that no longer resolves: the answer changed shape, which no claim can survive
		again, err = NewEvidence(ev.ID, ev.Read, ev.At, o.Answer)
		if err != nil {
			return Evidence{}, err
		}
	}
	again.Unfilled = o.Unfilled
	return again, nil
}

// DecisionCheck says whether a decision's flips have happened, on the fresh evidence of its proof
// (AgentCheck's replaced proof, whose impact reads were replayed with the rest): a threshold margin that
// changed sign (its claim no longer holds), or a verified removal whose impact read no longer shows the
// predicate lost (the premise it would remove is already gone, or no longer carries it). A flipped decision
// is stale.
func DecisionCheck(d Decision, fresh Proof) (Lost, bool) {
	for _, f := range d.Flips {
		switch f := f.(type) {
		case ThresholdFlip:
			_, holds, err := f.Eval(fresh)
			if err != nil || !holds {
				return Lost{model.StaleFlipped{Flip: fmt.Sprintf("margin of %s", f.Claim)}}, true
			}
		case RemovalFlip:
			if VerifyFlip(f, fresh) != nil {
				return Lost{model.StaleFlipped{Flip: "premise of " + f.Pred}}, true
			}
		}
	}
	return Lost{}, false
}

// LeadCheckIn is what a lead's re-check needs.
type LeadCheckIn struct {
	// Criteria are the goal's current criteria and Rev their revision.
	Criteria Criteria
	Rev      uint32
	// Stored is the lead; In the derivation inputs with this run's outcomes (every read of
	// the current criteria for the subject).
	Stored Stored
	In     LeadInput
	// SubjectExists is the count read of the subject's id: false when the first Match read is empty and
	// the entity is gone from the load.
	SubjectExists bool
	// Original holds the same reads' outcomes at the lead's original asked_at, for time-dependent criteria;
	// nil when the criteria read nothing that depends on today.
	Original map[EvidenceID]Outcome
}

// LeadCheck re-checks a lead with the current criteria's per-subject reads:
//
//	any alternative holds                                    → Seen (proof replaced; the alternative may change)
//	none holds, the revision differs                         → Lost{GoalChanged}
//	none holds, the Match read is empty, the subject gone    → Lost{SubjectGone}
//	Match and the success still hold, an anchor or absence stopped holding → Lost{Acted}
//	none holds, a time-dependent criterion held at the original day → Lost{TimePassed}
//	else                                                     → Lost{DataChanged}
//
// A read that failed is undecided: no event, never a verdict.
func LeadCheck(in LeadCheckIn) (Recheck, error) {
	r := Recheck{}
	d, err := in.Criteria.Derive(in.In)
	if err != nil {
		return r, err
	}
	if len(d.Undecided) > 0 {
		return r, nil
	}
	if d.Candidate != nil {
		p := d.Candidate.Proof
		r.Proof = &p
		r.Event = Seen{Strength: Opens{}, SuccessOn: successOn(*d.Candidate), Targets: d.Candidate.Targets}
		return r, nil
	}
	switch {
	case in.Rev != storedRev(in.Stored): // the goal's criteria moved on
		r.Event = Lost{model.StaleGoalChanged{}}
	case !d.Match && !in.SubjectExists:
		r.Event = Lost{model.StaleSubjectGone{}}
	case d.Match && actedOn(d):
		r.Event = Lost{model.StaleActed{}}
	default:
		if in.Original != nil {
			again := in.In
			again.Outcomes = in.Original
			if od, err := in.Criteria.Derive(again); err == nil && od.Candidate != nil && len(od.Undecided) == 0 {
				r.Event = Lost{model.StaleTimePassed{}}
				return r, nil
			}
		}
		what := "match"
		if d.Match {
			what = "gap"
		}
		r.Event = Lost{model.StaleDataChanged{Claim: what}}
	}
	return r, nil
}

// CheckLead is LeadCheck with its second look made: a lead that no longer holds only because its data moved
// is read again at the day its proof was made (today is the day of in's reads), and it is TimePassed when it
// held then. original reads the lead's per-subject reads at a day; it is not asked for a lead that still
// holds or went for another reason, nor when the lead was made today.
func CheckLead(in LeadCheckIn, today Day, original func(Day) (map[EvidenceID]Outcome, error)) (Recheck, error) {
	rec, err := LeadCheck(in)
	if err != nil {
		return rec, err
	}
	lost, ok := rec.Event.(Lost)
	if !ok {
		return rec, nil
	}
	if _, changed := lost.Reason.(model.StaleDataChanged); !changed {
		return rec, nil
	}
	day := today
	for _, ev := range in.Stored.Proof.Evidence {
		if at, live := ev.At.(AtLive); live {
			day = at.AskedOn
			break
		}
	}
	if day == today {
		return rec, nil
	}
	if in.Original, err = original(day); err != nil {
		return rec, err
	}
	return LeadCheck(in)
}

// actedOn says a lead's success still holds while its gap has stopped: some alternative with a success
// has rows for it, but its anchor or absences no longer hold.
func actedOn(d Derivation) bool {
	for _, a := range d.Alts {
		if a.HasSuccess && a.Success && !(a.Anchor && a.Absent) {
			return true
		}
	}
	return false
}

// StaleByAge reports whether a lead went unmeasured long enough to be stale, which cannot happen while its
// criteria pass runs.
func StaleByAge(f Stored, asOf Day) (Lost, bool) {
	limit := StaleAfterDays
	if f.Kind == model.FindingLead {
		limit = LeadStaleAfterDays
	}
	if asOf.Sub(f.LastMeasured) > limit {
		return Lost{model.StaleNotRechecked{Since: f.LastMeasured.Time()}}, true
	}
	return Lost{}, false
}

// ErrNotOpen is returned for a re-check of a finding that is not open.
var ErrNotOpen = errors.New("only an open finding is re-checked")

// Open says a stored finding is New, Acknowledged or Accepted.
func (f Stored) Open() bool {
	_, ok := f.Status.(model.FindingOpen)
	return ok
}

// storedRev is the criteria revision a stored lead was made on (0 for a body that is no lead).
func storedRev(f Stored) uint32 {
	if l, ok := f.Body.(Lead); ok {
		return l.CriteriaRev
	}
	return 0
}
