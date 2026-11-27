package findings

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// The hypothesis notebook: history tests, recent-departure tests and agents register hypotheses;
// each is tested only on data that did not exist at registration (out of sample), at fixed checkpoints;
// one that holds is promoted to an emerging finding (through the same gate). Code owns every state
// change; a model only proposes.

// Notebook bounds and checkpoints.
const (
	// WatchingPerGoal and WatchingWide are the most watching hypotheses of a goal and ontology-wide;
	// together with ten active goals they make NotebookCap.
	WatchingPerGoal = 5
	WatchingWide    = 20
	// WatchWide and WatchPerGoal are how many of those a `Watch` may hold.
	WatchWide    = 10
	WatchPerGoal = 2
	// EvalRing is how many evaluations a hypothesis keeps.
	EvalRing = 16
	// ExpireAfterDays drops a hypothesis nothing has promoted.
	ExpireAfterDays = 180
	// MinCheckpointDays is how long after registration the first look is.
	MinCheckpointDays = 14
	// EvictAgeDays is how old a watching hypothesis must be to be crowded out.
	EvictAgeDays = 28
	// FutilityP is the p above which a first look drops a hypothesis as futile.
	FutilityP = 0.3
	// WatchSeparationDays is the days apart two held evals of a Watch must be.
	WatchSeparationDays = 14
	// MaxShiftBuckets is how many newly completed buckets a recent-departure promotion needs.
	ShiftBuckets = 3
)

// checkpoints are the new-point counts at which a series hypothesis is looked at.
var checkpoints = [Checkpoints]int{14, 28, 56}

// Checkpoint is the new-point count of look number i (0, 1, 2).
func Checkpoint(i int) int { return checkpoints[i] }

// Registered is when and on what a hypothesis was registered: out of sample is after Point.
type Registered struct {
	At    time.Time
	Load  LoadState
	Point Day
}

// HypOrigin is who registered a hypothesis. Closed: HypDetector, HypLens, HypHunter.
type HypOrigin interface{ hypOrigin() }

type (
	// HypDetector: the history drift tests or a recent departure.
	HypDetector struct{}
	// HypLens: a swarm lens' `hypothesize`.
	HypLens struct{ Lens string }
	// HypHunter: a hunter's `hypothesize` for a goal.
	HypHunter struct{ GoalID GoalID }
)

func (HypDetector) hypOrigin() {}
func (HypLens) hypOrigin()     {}
func (HypHunter) hypOrigin()   {}

// EvalOutcome is one look at a hypothesis. Closed: Held, FailedEval, NotMeasured.
type EvalOutcome interface{ evalOutcome() }

type (
	// Held: the test held out of sample, at p.
	Held struct{ P float64 }
	// FailedEval: it did not hold at p. Futile says the effect went the other way, or p is above 0.3.
	FailedEval struct {
		P      float64
		Futile bool
	}
	// NotMeasured: nothing could be measured: the skip says why.
	NotMeasured struct{ Skip model.FindingSkip }
)

func (Held) evalOutcome()        {}
func (FailedEval) evalOutcome()  {}
func (NotMeasured) evalOutcome() {}

// Look is one look: the day, the load, the outcome, and whether it was a checkpoint look (series
// hypotheses have three, whose levels share the promotion budget).
type Look struct {
	Day        Day
	Load       LoadState
	Outcome    EvalOutcome
	Checkpoint bool
}

// Hypothesis is a pattern someone expects to hold, and what has been seen of it.
type Hypothesis struct {
	Fingerprint string
	// GoalID is nil for an ontology-wide hypothesis.
	GoalID     *GoalID
	Origin     HypOrigin
	Test       model.HypTest
	Registered Registered
	State      model.HypState
	Evals      []Look
	// Taken is how many checkpoint looks were taken.
	Taken int
	// Score ranks watching hypotheses for eviction.
	Score float64
}

func (h Hypothesis) isWatch() bool { _, ok := h.Test.(model.WatchTest); return ok }

func (h Hypothesis) watching() bool { _, ok := h.State.(model.HypWatching); return ok }

// StepEvent is what a look did to a hypothesis. Closed: StepNone, StepPromote, StepDrop.
type StepEvent interface{ stepEvent() }

type (
	// StepNone: still watching.
	StepNone struct{}
	// StepPromote: it holds out of sample; it goes through the gate as an emerging candidate.
	StepPromote struct{}
	// StepDrop: it is dropped for Reason.
	StepDrop struct{ Reason model.HypDropReason }
)

func (StepNone) stepEvent()    {}
func (StepPromote) stepEvent() {}
func (StepDrop) stepEvent()    {}

// Step applies one look to a hypothesis. Pure.
//
//   - 180 days unpromoted: Dropped{Expired};
//   - three NotMeasured looks in a row: Dropped{Unreadable};
//   - a series hypothesis: a checkpoint look that Held promotes; at the first look a futile one drops it
//     (Futile), after the last a failed one drops it (Failed);
//   - a Watch: held on two looks at least 14 days apart with none failed promotes; two of the last four failed
//     drops it (Failed).
//
// A hypothesis that is not watching takes no look.
func Step(h Hypothesis, e Look, now time.Time) (Hypothesis, StepEvent) {
	if !h.watching() {
		return h, StepNone{}
	}
	h.Evals = append(slices.Clone(h.Evals), e)
	if len(h.Evals) > EvalRing {
		h.Evals = h.Evals[len(h.Evals)-EvalRing:]
	}
	if e.Checkpoint {
		h.Taken++
	}
	drop := func(r model.HypDropReason) (Hypothesis, StepEvent) {
		h.State = model.HypDropped{Reason: r, At: now}
		return h, StepDrop{r}
	}
	if now.Sub(h.Registered.At) >= ExpireAfterDays*24*time.Hour {
		if _, held := e.Outcome.(Held); !held {
			return drop(model.DropExpired)
		}
	}
	tail := 0
	for i := len(h.Evals) - 1; i >= 0; i-- {
		if _, ok := h.Evals[i].Outcome.(NotMeasured); !ok {
			break
		}
		tail++
	}
	if tail >= 3 {
		return drop(model.DropUnreadable)
	}
	if h.isWatch() {
		var held []Day
		failed := 0
		recent := h.Evals[max(0, len(h.Evals)-4):]
		for _, ev := range h.Evals {
			switch ev.Outcome.(type) {
			case Held:
				held = append(held, ev.Day)
			case FailedEval:
				failed++
			}
		}
		recentFailed := 0
		for _, ev := range recent {
			if _, ok := ev.Outcome.(FailedEval); ok {
				recentFailed++
			}
		}
		if recentFailed >= 2 {
			return drop(model.DropFailed)
		}
		if failed == 0 && len(held) >= 2 && held[len(held)-1].Sub(held[0]) >= WatchSeparationDays {
			return h, StepPromote{}
		}
		return h, StepNone{}
	}
	if !e.Checkpoint {
		return h, StepNone{}
	}
	switch o := e.Outcome.(type) {
	case Held:
		return h, StepPromote{}
	case FailedEval:
		if h.Taken == 1 && o.Futile {
			return drop(model.DropFutile)
		}
		if h.Taken >= Checkpoints {
			return drop(model.DropFailed)
		}
	}
	return h, StepNone{}
}

// Promoted marks a hypothesis promoted to the finding with this fingerprint.
func (h Hypothesis) Promoted(finding string, now time.Time) Hypothesis {
	h.State = model.HypEmerging{Finding: finding, At: now}
	return h
}

// Dropped marks a hypothesis dropped.
func (h Hypothesis) Dropped(r model.HypDropReason, now time.Time) Hypothesis {
	h.State = model.HypDropped{Reason: r, At: now}
	return h
}

// Dismissed marks a hypothesis dismissed with its finding, at the magnitude it was dismissed at.
func (h Hypothesis) Dismissed(magnitude float64, now time.Time) Hypothesis {
	h.State = model.HypDismissed{At: now, MagnitudeAt: magnitude}
	return h
}

// ---- series looks ----

// ErrNoLook says no checkpoint is due.
var ErrNoLook = errors.New("no checkpoint is due")

// NextLook says whether a series hypothesis' next checkpoint is reached: it has at least that many points
// after registration, over at least 14 days.
func (h Hypothesis) NextLook(hist History, asOf Day) (newPoints int, ok bool) {
	if h.Taken >= Checkpoints {
		return 0, false
	}
	var n int
	for _, p := range hist.Points() {
		if p.Day > h.Registered.Point {
			n++
		}
	}
	return n, n >= checkpoints[h.Taken] && asOf.Sub(DayOf(h.Registered.At)) >= MinCheckpointDays
}

// SeriesLook runs a series hypothesis' next checkpoint look on its history, nothing else. A trend is
// a one-sided Mann–Kendall (Yue–Wang, for the series' persistence too) of the points after registration, held when p < AlphaCheckpoint and the Sen
// sign is the hypothesis' direction; a shift is a one-sided Mann–Whitney of those points against the ones at or
// before registration. The first look is futile when the Sen sign is opposite or p > 0.3.
func (h Hypothesis) SeriesLook(hist History, asOf Day, load LoadState) (Look, error) {
	if _, ok := h.NextLook(hist, asOf); !ok {
		return Look{}, ErrNoLook
	}
	var after, before []Obs
	for _, p := range hist.Points() {
		o := Obs{T: int32(p.Day), V: p.Mean}
		if p.Day > h.Registered.Point {
			after = append(after, o)
		} else {
			before = append(before, o)
		}
	}
	ev := Look{Day: asOf, Load: load, Checkpoint: true}
	oa, err := NewObservations(after)
	if err != nil {
		return Look{}, err
	}
	switch t := h.Test.(type) {
	case model.SeriesTrend:
		up := t.Dir == model.DirUp
		p, slope, err := trendLook(oa, up, hist.Points())
		if err != nil {
			return Look{}, err
		}
		wrongWay := slope == map[bool]int{true: -1, false: 1}[up]
		if p < AlphaCheckpoint && !wrongWay {
			ev.Outcome = Held{P: p}
		} else {
			ev.Outcome = FailedEval{P: p, Futile: wrongWay || p > FutilityP}
		}
	case model.SeriesShift:
		if t.Before.N < 12 {
			return Look{}, fmt.Errorf("a shift needs at least 12 earlier points, not %d", t.Before.N)
		}
		side := Less
		if t.Dir == model.DirUp {
			side = Greater
		}
		bv := make([]float64, len(before))
		for i, o := range before {
			bv[i] = o.V
		}
		r, err := MannWhitney(oa.Values(), bv, side)
		if err != nil {
			return Look{}, err
		}
		p := shiftP(r.P, oa.Len(), hist.Points())
		if p < AlphaCheckpoint {
			ev.Outcome = Held{P: p}
		} else {
			ev.Outcome = FailedEval{P: p, Futile: p > FutilityP}
		}
	default:
		return Look{}, fmt.Errorf("%T is no series test", h.Test)
	}
	return ev, nil
}

// ---- the notebook ----

// Notebook is an ontology's hypotheses.
type Notebook struct{ Hyps []Hypothesis }

// Errors of Register.
var (
	// ErrDismissed: its finding was dismissed; only Next's reopening brings it back.
	ErrDismissed = errors.New("the hypothesis was dismissed")
	// ErrExists: it is already watching or emerging.
	ErrExists = errors.New("the hypothesis is already registered")
	// ErrFull: the notebook has no room, and nothing may be crowded out.
	ErrFull = errors.New("notebook full")
	// ErrUnpowered: its shift test could never reach the promotion level.
	ErrUnpowered = errors.New("a shift of this size can never promote")
)

// NotebookCapacity is the most hypotheses an ontology watches.
func NotebookCapacity() int { return NotebookCap }

func (nb Notebook) find(fp string) int {
	return slices.IndexFunc(nb.Hyps, func(h Hypothesis) bool { return h.Fingerprint == fp })
}

// Register adds a watching hypothesis. A dismissed fingerprint is refused (ErrDismissed), a watching or
// emerging one exists (ErrExists), a dropped one is registered again in place. A shift that could never
// reach the promotion level (MannWhitneyMinP of its first look's new points against its earlier points) is
// ErrUnpowered. When the goal's or the ontology's watching slots are full, the lowest-scored watching hypothesis of the
// same kind (a `Watch` or a series test) older than 28 days is crowded out; a `Watch` never crowds out a series
// hypothesis; else ErrFull.
func (nb Notebook) Register(h Hypothesis, now time.Time) (Notebook, error) {
	if h.Fingerprint == "" || h.Test == nil || h.Origin == nil {
		return nb, errors.New("a hypothesis has a fingerprint, an origin and a test")
	}
	if s, ok := h.Test.(model.SeriesShift); ok {
		// the first look of a point-wise shift has 14 new points; a bucket-wise one has three
		first := Checkpoint(0)
		if s.Buckets {
			first = ShiftBuckets
		}
		if s.Before.N < 12 || MannWhitneyMinP(first, int(s.Before.N)) > AlphaCheckpoint {
			return nb, ErrUnpowered
		}
	}
	h.State, h.Evals, h.Taken = model.HypWatching{}, nil, 0
	out := Notebook{Hyps: slices.Clone(nb.Hyps)}
	if i := out.find(h.Fingerprint); i >= 0 {
		switch out.Hyps[i].State.(type) {
		case model.HypDismissed:
			return nb, ErrDismissed
		case model.HypWatching, model.HypEmerging:
			return nb, ErrExists
		}
		out.Hyps = slices.Delete(out.Hyps, i, i+1)
	}
	scope := func(x Hypothesis) bool {
		return x.watching() && ((x.GoalID == nil) == (h.GoalID == nil)) && (h.GoalID == nil || *x.GoalID == *h.GoalID)
	}
	limit, watchLimit := WatchingWide, WatchWide
	if h.GoalID != nil {
		limit, watchLimit = WatchingPerGoal, WatchPerGoal
	}
	var inScope, watchInScope []int
	for i, x := range out.Hyps {
		if scope(x) {
			inScope = append(inScope, i)
			if x.isWatch() {
				watchInScope = append(watchInScope, i)
			}
		}
	}
	pool := inScope
	cap := limit
	if h.isWatch() {
		pool, cap = watchInScope, watchLimit
		if len(inScope) >= limit && len(watchInScope) < watchLimit {
			cap = len(watchInScope) // the scope is full of series hypotheses a Watch may not evict
		}
	}
	if len(pool) >= cap {
		// crowd out the lowest-scored watching hypothesis of the same kind, old enough
		victim, lowest := -1, 0.0
		for _, i := range pool {
			x := out.Hyps[i]
			if x.isWatch() != h.isWatch() || now.Sub(x.Registered.At) < EvictAgeDays*24*time.Hour {
				continue
			}
			if victim < 0 || x.Score < lowest {
				victim, lowest = i, x.Score
			}
		}
		if victim < 0 {
			return nb, ErrFull
		}
		out.Hyps[victim] = out.Hyps[victim].Dropped(model.DropCrowdedOut, now)
	}
	out.Hyps = append(out.Hyps, h)
	return out, nil
}

// Watching are the watching hypotheses, for a run's looks (oldest registration first).
func (nb Notebook) Watching() []Hypothesis {
	var out []Hypothesis
	for _, h := range nb.Hyps {
		if h.watching() {
			out = append(out, h)
		}
	}
	slices.SortStableFunc(out, func(a, b Hypothesis) int { return a.Registered.At.Compare(b.Registered.At) })
	return out
}

// Replace puts an updated hypothesis in the notebook by fingerprint.
func (nb Notebook) Replace(h Hypothesis) Notebook {
	out := Notebook{Hyps: slices.Clone(nb.Hyps)}
	if i := out.find(h.Fingerprint); i >= 0 {
		out.Hyps[i] = h
	}
	return out
}
