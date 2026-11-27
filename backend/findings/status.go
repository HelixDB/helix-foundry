package findings

import (
	"errors"
	"fmt"
	"slices"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Event is what happens to a finding. Closed: Seen, Lost, Acknowledge, Accept,
// Dismiss and Restore.
type Event interface{ event() }

type (
	// Seen is a detector (or a hunt's own proof reads) finding it again this run.
	Seen struct {
		Strength Strength
		// Magnitude is what the finding measures now (not for leads: magnitude never reopens one).
		Magnitude float64
		// Targets are the entities it names now.
		Targets []Target
		// SuccessOn is a lead's latest success date now, nil when it has none.
		SuccessOn *Day
	}
	// Lost is the finding not holding or not being checkable: the detector measured and
	// found nothing (StaleNotRefound), its identity left the catalogue (StaleNotMeasurable),
	// a re-check failed or found a claim false, a cap or a goal took it.
	Lost struct{ Reason model.FindingStaleReason }
	// Acknowledge marks an insight, change or emerging finding seen (a lead: "Following up").
	Acknowledge struct{}
	// Accept takes a decision's option, on the proof with this hash.
	Accept struct{ Option, ProofHash string }
	// Dismiss hides a finding. A lead's dismissal needs a Reason; any other kind
	// remembers its Magnitude and Targets, a lead its SuccessOn.
	Dismiss struct {
		Reason    *model.FindingDismissReason
		Magnitude float64
		Targets   []Target
		SuccessOn *Day
	}
	// Restore brings a dismissed finding back.
	Restore struct{}
)

func (Seen) event()        {}
func (Lost) event()        {}
func (Acknowledge) event() {}
func (Accept) event()      {}
func (Dismiss) event()     {}
func (Restore) event()     {}

// Transition is the status a finding moves to. To is nil when it stays none (a kept
// signal with no finding). Opened says `finding_opened` fires: only for none → New and
// Dismissed → New (a reopening or a restore), never Stale → Was.
type Transition struct {
	To     model.FindingStatus
	Opened bool
}

// ErrBadTransition is returned for an event the status does not take.
var ErrBadTransition = errors.New("no such transition")

// TargetRef is how a target is remembered in a dismissal: its type and entity key.
func TargetRef(t Target) string { return joinKey(t.Type, t.ID) }

// Next is the finding lifecycle, pure. cur is nil for a finding that does not exist yet.
//
//	none        Seen{Opens}                          → New (opened)
//	none        Seen{Keeps}                          → none
//	open        Seen                                 → the same (proof replaced)
//	open        Lost{Reason}                         → Stale{Reason, Was}
//	Stale{Was}  Seen{Opens}                          → Was (silent)
//	New         Acknowledge                          → Acknowledged
//	New, Ack    Accept (decisions only)              → Accepted
//	open, Stale Dismiss (a lead needs a reason)      → Dismissed
//	Dismissed   Seen at twice the magnitude, or with a new entity_key target → New (opened)
//	Dismissed   Seen of a lead dismissed AlreadyHandled, with a later success date → New (opened)
//	Dismissed   Restore                              → New (opened)
//
// A lead dismissed NotAFit or WrongMatch comes back only by Restore. Targets known
// only by norm_name never count as new. Any other pair is ErrBadTransition.
func Next(kind model.FindingKind, cur model.FindingStatus, ev Event) (Transition, error) {
	bad := func() (Transition, error) {
		name := "none"
		if cur != nil {
			name = cur.Name()
		}
		return Transition{}, fmt.Errorf("%w: %T on a %s %s", ErrBadTransition, ev, name, kind)
	}
	switch cur := cur.(type) {
	case nil:
		s, ok := ev.(Seen)
		if !ok {
			return bad()
		}
		if _, opens := s.Strength.(Opens); opens {
			return Transition{To: model.FindingNew{}, Opened: true}, nil
		}
		return Transition{}, nil
	case model.FindingOpen:
		switch ev := ev.(type) {
		case Seen:
			return Transition{To: cur}, nil
		case Lost:
			return Transition{To: model.FindingStale{Reason: ev.Reason, Was: cur}}, nil
		case Acknowledge:
			if _, isNew := cur.(model.FindingNew); isNew {
				return Transition{To: model.FindingAcknowledged{}}, nil
			}
		case Accept:
			if _, accepted := cur.(model.FindingAccepted); !accepted && kind == model.FindingDecision && ev.Option != "" {
				return Transition{To: model.FindingAccepted{Option: ev.Option, ProofHash: ev.ProofHash}}, nil
			}
		case Dismiss:
			return dismiss(kind, ev)
		}
	case model.FindingStale:
		switch ev := ev.(type) {
		case Seen:
			if _, opens := ev.Strength.(Opens); opens {
				return Transition{To: cur.Was}, nil
			}
			return Transition{To: cur}, nil
		case Lost:
			return Transition{To: cur}, nil
		case Dismiss:
			return dismiss(kind, ev)
		}
	case model.FindingDismissed:
		switch ev := ev.(type) {
		case Seen:
			if reopens(cur.Why, ev) {
				return Transition{To: model.FindingNew{}, Opened: true}, nil
			}
			return Transition{To: cur}, nil
		case Lost:
			return Transition{To: cur}, nil
		case Restore:
			return Transition{To: model.FindingNew{}, Opened: true}, nil
		}
	}
	return bad()
}

func dismiss(kind model.FindingKind, d Dismiss) (Transition, error) {
	if kind == model.FindingLead {
		if d.Reason == nil {
			return Transition{}, fmt.Errorf("%w: a lead is dismissed with a reason", ErrBadTransition)
		}
		out := model.DismissalLead{Reason: *d.Reason}
		if d.SuccessOn != nil {
			t := d.SuccessOn.Time()
			out.SuccessOn = &t
		}
		return Transition{To: model.FindingDismissed{Why: out}}, nil
	}
	if d.Reason != nil {
		return Transition{}, fmt.Errorf("%w: only a lead is dismissed with a reason", ErrBadTransition)
	}
	out := model.DismissalMeasured{MagnitudeAt: d.Magnitude}
	for _, t := range d.Targets {
		if t.Key == ByEntityKey {
			out.TargetsAt = append(out.TargetsAt, TargetRef(t))
		}
	}
	return Transition{To: model.FindingDismissed{Why: out}}, nil
}

// reopens says a dismissed finding seen again is new enough to show again.
func reopens(why model.FindingDismissal, s Seen) bool {
	switch w := why.(type) {
	case model.DismissalMeasured:
		if s.Magnitude >= 2*w.MagnitudeAt && s.Magnitude > w.MagnitudeAt {
			return true
		}
		for _, t := range s.Targets {
			if t.Key == ByEntityKey && !slices.Contains(w.TargetsAt, TargetRef(t)) {
				return true
			}
		}
	case model.DismissalLead:
		if w.Reason != model.DismissAlreadyHandled || s.SuccessOn == nil {
			return false
		}
		return w.SuccessOn == nil || *s.SuccessOn > DayOf(*w.SuccessOn)
	}
	return false
}
