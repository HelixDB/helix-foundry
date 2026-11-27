package findings

import (
	"errors"
	"fmt"
	"math"
	"slices"
)

// Refutation is what a model refuter says is wrong with a candidate. A model may
// only reject: code verifies each kind, and a refutation that fails verification is
// a bluff, ignored. Closed: Contradicts, Confounded, BaseRate.
type Refutation interface{ refutation() }

type (
	// Contradicts says the same operand, replayed (the evidence Replay, a fresh read of the
	// claim's own read), makes Claim false.
	Contradicts struct {
		Claim  ClaimID
		Replay EvidenceID
	}
	// Confounded says the change is one group of Prop: Before and After are the refuter's
	// group_count reads of Prop in both windows, on which code runs the confound check.
	Confounded struct {
		Claim         ClaimID
		Prop          string
		Before, After EvidenceID
	}
	// BaseRate says the change is the season's: YearAgo is the same measure one year earlier,
	// on which code runs the year-ago check.
	BaseRate struct {
		Claim   ClaimID
		YearAgo EvidenceID
	}
)

func (Contradicts) refutation() {}
func (Confounded) refutation()  {}
func (BaseRate) refutation()    {}

// RefuteOutcome is what the refuter did with a candidate. Closed: NotRefuted, Conceded,
// Refuted.
type RefuteOutcome interface{ refuteOutcome() }

type (
	// NotRefuted: no refuter ran (a detector finding when no model is available).
	NotRefuted struct{}
	// Conceded: the refuter found nothing, after Reads reads ("Survived a challenge" shows
	// only when it issued at least one).
	Conceded struct{ Reads int }
	// Refuted: the refuter said By, with Evidence the reads it made. The gate verifies it.
	Refuted struct {
		By       Refutation
		Evidence []Evidence
	}
)

func (NotRefuted) refuteOutcome() {}
func (Conceded) refuteOutcome()   {}
func (Refuted) refuteOutcome()    {}

// ErrBluff says a refutation did not hold up under code.
var ErrBluff = errors.New("refutation not verified")

// VerifyRefutation runs the code check behind a refutation, which holds only if the claim it
// names really is false or confounded by the evidence it cites:
//
//   - Contradicts: the claim, evaluated with the replayed evidence in place of the one
//     it reads from (same read), is false;
//   - Confounded: one value of Prop carries at least 80% of the change in the two group
//     reads (Confound);
//   - BaseRate: the claim's after-count is within 10% of the year-ago read's (Seasonal).
//
// nil means verified; a bluff is ErrBluff with why.
func VerifyRefutation(proof Proof, r Refuted) error {
	bluff := func(f string, a ...any) error { return fmt.Errorf("%w: "+f, append([]any{ErrBluff}, a...)...) }
	claim := func(id ClaimID) (Claim, error) {
		c, ok := proof.ClaimByID(id)
		if !ok {
			return nil, bluff("no claim %s", id)
		}
		return c, nil
	}
	own := func(id EvidenceID) (Evidence, error) {
		i := slices.IndexFunc(r.Evidence, func(e Evidence) bool { return e.ID == id })
		if i < 0 {
			return Evidence{}, bluff("the refuter made no read %s", id)
		}
		return r.Evidence[i], nil
	}
	switch by := r.By.(type) {
	case Contradicts:
		c, err := claim(by.Claim)
		if err != nil {
			return err
		}
		replay, err := own(by.Replay)
		if err != nil {
			return err
		}
		subst := slices.Clone(proof.Evidence)
		replaced := false
		for i, ev := range subst {
			if _, live := ev.At.(AtLive); !live || !slices.Contains(ClaimRefs(c), ev.ID) {
				continue // only what was read live can be read again
			}
			k1, err1 := ReadKey(ev.Read)
			k2, err2 := ReadKey(replay.Read)
			if err1 != nil || err2 != nil || k1 != k2 {
				continue
			}
			again := Evidence{ID: ev.ID, Read: ev.Read, At: replay.At, Answer: replay.Answer, Resolved: map[string]Value{}, Hash: replay.Hash}
			for p := range ev.Resolved {
				v, err := valueAt(replay.Answer, p)
				if err != nil {
					return bluff("the replay holds nothing at %s", p)
				}
				again.Resolved[p] = v
			}
			subst[i], replaced = again, true
		}
		if !replaced {
			return bluff("the replay is not a read of the claim's own evidence")
		}
		res, err := Eval(c, subst)
		if err != nil || res.Holds {
			return bluff("the claim still holds on the replay")
		}
		return nil
	case Confounded:
		if _, err := claim(by.Claim); err != nil {
			return err
		}
		before, err := own(by.Before)
		if err != nil {
			return err
		}
		after, err := own(by.After)
		if err != nil {
			return err
		}
		gb, err1 := Answered{Answer: before.Answer}.Groups()
		ga, err2 := Answered{Answer: after.Answer}.Groups()
		if err := errors.Join(err1, err2); err != nil {
			return bluff("the group reads are unreadable: %v", err)
		}
		if _, ok := Confound(gb, ga); !ok {
			return bluff("no single value of %s carries the change", by.Prop)
		}
		return nil
	case BaseRate:
		c, err := claim(by.Claim)
		if err != nil {
			return err
		}
		cmp, ok := c.(Compare)
		if !ok {
			return bluff("a base rate refutes a comparison")
		}
		yearAgo, err := own(by.YearAgo)
		if err != nil {
			return err
		}
		ya, err := valueAt(yearAgo.Answer, "/result/count")
		if err != nil {
			return bluff("the year-ago read holds no count")
		}
		var after Value
		for _, o := range []Operand{cmp.L, cmp.R} {
			walk(o, func(o Operand) {
				if rc, ok := o.(RelChange); ok && after == nil {
					after, _ = newEnv(proof.Evidence).resolve(rc.After)
				}
			})
		}
		an, ok1 := after.(Num)
		yn, ok2 := ya.(Num)
		if !ok1 || !ok2 || !Seasonal(an.D.InexactFloat64(), yn.D.InexactFloat64()) {
			return bluff("the change is not within the season's band")
		}
		return nil
	}
	return bluff("unknown refutation %T", r.By)
}

// Seasonal says a count is within ±10% of the same window a year earlier: the change
// against the previous window is the season's, not news.
//
//	Seasonal(103, 100) // true
//	Seasonal(130, 100) // false
func Seasonal(current, yearAgo float64) bool {
	if yearAgo <= 0 {
		return false
	}
	return math.Abs(current-yearAgo) <= thresholds["season.band"].open*yearAgo
}

// ConfoundResult is the group that carries a change.
type ConfoundResult struct {
	Value string
	Share float64
}

// Confound looks for one group that carries at least 80% of the change in group counts
// between two windows ("Simpson's": a total moved because one segment did). The share is of
// the sum of absolute group changes, so offsetting moves can't hide it.
func Confound(before, after Groups) (ConfoundResult, bool) {
	delta := map[string]float64{}
	for _, g := range before.Groups {
		delta[g.Key] -= float64(g.Count)
	}
	for _, g := range after.Groups {
		delta[g.Key] += float64(g.Count)
	}
	var total, bestAbs float64
	var best string
	for k, d := range delta {
		total += math.Abs(d)
		if math.Abs(d) > bestAbs || (math.Abs(d) == bestAbs && k < best) {
			best, bestAbs = k, math.Abs(d)
		}
	}
	if total == 0 {
		return ConfoundResult{}, false
	}
	share := bestAbs / total
	return ConfoundResult{best, share}, share >= thresholds["confound.share"].open
}

// GrowthExpected is the count a linear extrapolation of the prior windows (oldest first) gives
// for the next: what a steady grower is expected to show, so steady growth is not a change.
func GrowthExpected(priors []float64) (float64, error) {
	if len(priors) < 2 {
		return 0, errors.New("growth needs at least two prior windows")
	}
	return extrapolate(priors), nil
}
