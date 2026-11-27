package findings

import (
	"errors"
	"fmt"
	"slices"

	"github.com/shopspring/decimal"
)

// MaxImpactReads is how many impact reads a decision makes for its removal flips.
const MaxImpactReads = 3

// ThresholdFlips are a decision's margin flips: for each numeric Compare it rests on, the
// margin Diff(L, R), which changes sign when the decision's premise stops holding.
// Computed by code from the claims, never written by a model.
//
//	// Compare{Ref a, >=, Const 10} rests the decision: its margin is a − 10.
func ThresholdFlips(p Proof, rests []ClaimID) []Flip {
	var out []Flip
	for _, id := range rests {
		c, ok := p.ClaimByID(id)
		if !ok {
			continue
		}
		cmp, ok := c.(Compare)
		if !ok {
			continue
		}
		l, err1 := Resolve(cmp.L, p.Evidence)
		r, err2 := Resolve(cmp.R, p.Evidence)
		if err1 != nil || err2 != nil {
			continue
		}
		if _, ok := l.(Num); !ok {
			continue
		}
		if _, ok := r.(Num); !ok {
			continue
		}
		out = append(out, ThresholdFlip{Claim: id, Margin: Diff{cmp.L, cmp.R}})
	}
	return out
}

// Eval is a threshold flip's margin on the proof's evidence, and whether the claim's
// comparison still holds of it (Crossed is its negation: the flip happened).
func (f ThresholdFlip) Eval(p Proof) (decimal.Decimal, bool, error) {
	c, ok := p.ClaimByID(f.Claim)
	if !ok {
		return decimal.Zero, false, fmt.Errorf("no claim %s", f.Claim)
	}
	cmp, ok := c.(Compare)
	if !ok {
		return decimal.Zero, false, fmt.Errorf("claim %s is not a comparison", f.Claim)
	}
	v, err := Resolve(f.Margin, p.Evidence)
	if err != nil {
		return decimal.Zero, false, err
	}
	m, ok := v.(Num)
	if !ok {
		return decimal.Zero, false, errors.New("a margin is a number")
	}
	holds, err := compare(m, cmp.Op, Num{decimal.Zero})
	return m.D, holds, err
}

// VerifyFlip checks a removal flip against the proof: its impact read is in the proof, is
// an impact read of this very change watching this very predicate, and its answer shows the
// predicate lost (or, for a constraint, resolved). A forged flip fails.
func VerifyFlip(f RemovalFlip, p Proof) error {
	ev, ok := p.EvidenceByID(f.Impact)
	if !ok {
		return fmt.Errorf("flip names impact %s, which is not in the proof", f.Impact)
	}
	want, err := ImpactRead(f.Change, f.Pred)
	if err != nil {
		return err
	}
	k1, err1 := ReadKey(want)
	k2, err2 := ReadKey(ev.Read)
	if err := errors.Join(err1, err2); err != nil {
		return err
	}
	if k1 != k2 {
		return fmt.Errorf("impact %s is not a read of this change on %s", f.Impact, f.Pred)
	}
	im, err := ParseImpact(ev.Answer)
	if err != nil {
		return err
	}
	if !slices.Contains(im.Lost, f.Pred) && !slices.Contains(im.Resolved, f.Pred) {
		return fmt.Errorf("removing it does not end %s", f.Pred)
	}
	return nil
}
