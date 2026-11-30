package findings

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// The detectors: one function per family of measure, pure, over the run's measures
// and their baselines. A detector never publishes; it makes a Signal whose claims code
// evaluates (a claim that is false makes no signal), and Gate verifies the candidate
// again. The thresholds are in thresholds.go and the wording in words.go; both are
// named from here, so a number a claim holds is a table's.

// MaxBaselineAge is how old a baseline may be to be compared with.
const MaxBaselineAge = 35

// MaxChangesPerRun is the most change and trend findings one run opens.
const MaxChangesPerRun = 5

// DetectIn is what the detectors look at.
type DetectIn struct {
	Run  Run
	Plan Plan
	// PlanRead and PlanAnswer are the `measures` read and its answer: evidence for the
	// days each type's data ends.
	PlanRead, PlanAnswer json.RawMessage
	Goals                []Goal
	// Cur are this run's measures by key; Base each key's newest stored measure on an
	// earlier load state.
	Cur, Base map[string]Measure
	// Open are the identities with an open finding: a signal that no longer opens but
	// clears the lower bar keeps it.
	Open map[string]bool
	// Changed are types whose inputs, mapping, filling source or enrichment changed:
	// no change signal on them (the source-change guard).
	Changed map[string]bool
	// Histories are stored series' points by series id (SeriesID), for the goals' projections.
	Histories map[string]History
	// Unchecked are types whose load jobs reported rules they could not check.
	Unchecked map[string]bool
}

// Note is something detection saw and did not publish, for the run's coverage.
type Note struct {
	Family   model.FindingFamily
	Identity string
	Why      string
}

// DetectOut is what detection found.
type DetectOut struct {
	Signals []Signal
	Notes   []Note
	// Buckets are the complete buckets of each long series measured, as points of a stored series a recent
	// departure's out-of-sample test reads later; Departures are the tests of those series' newest buckets
	// against their seasons, for the notebook's registration (they never publish).
	Buckets    []BucketSeries
	Departures []Tested
	// Tests is how many tests the run made: the m of the family-wise z and alpha, which
	// Gate needs in its Run.
	Tests int
}

type dctx struct {
	in       DetectIn
	out      DetectOut
	m        int
	suppress map[string]bool // types whose volume, mix and trend are suppressed (freshness)
	planEv   *Evidence
}

// Detect runs every detector. Signals are ordered by magnitude, and at most
// MaxChangesPerRun changes and trends open.
func Detect(in DetectIn) DetectOut {
	d := &dctx{in: in, suppress: map[string]bool{}}
	d.m = d.countTests()
	d.out.Tests = d.m
	if len(in.PlanAnswer) > 0 {
		if ev, err := NewEvidence("plan", in.PlanRead, AtLive{Stamp{LoadID: in.Run.LoadID, VersionID: in.Run.VersionID, State: in.Run.State, AskedOn: in.Run.AskedOn}}, in.PlanAnswer); err == nil {
			d.planEv = &ev
		}
	}
	d.freshness() // first: it suppresses volume, mix and trend on its type
	d.volume()
	d.breaks()
	d.mix()
	d.trend()
	d.coverage()
	d.flags()
	d.concentration()
	d.outlier()
	d.cycleTime()
	d.segmentTrend()
	d.hub()
	d.sourceGap()
	d.goalProgress()
	d.cohort()
	d.longTrend()
	d.goalOffTrack()
	d.bulkDates()
	d.out.Signals = capChanges(d.out.Signals, in.Open)
	return d.out
}

// capChanges orders by magnitude and keeps at most MaxChangesPerRun changes that open a finding. A change whose
// identity already has an open finding opens nothing (it only renews the finding), so it always stays and takes no
// slot: the changes of earlier runs must not crowd out the ones this run is first to see.
func capChanges(sigs []Signal, open map[string]bool) []Signal {
	sort.SliceStable(sigs, func(i, j int) bool { return sigs[i].Magnitude > sigs[j].Magnitude })
	opened := 0
	out := sigs[:0:0]
	for _, s := range sigs {
		_, opens := s.Strength.(Opens)
		if s.Kind == model.FindingChange && opens && !slices.ContainsFunc(s.Identities, func(id string) bool { return open[id] }) {
			if opened >= MaxChangesPerRun {
				continue
			}
			opened++
		}
		out = append(out, s)
	}
	return out
}

// countTests counts the tests whose family-wise error the z threshold divides: trend
// windows, cycle times, outliers, segment trends, long-trend series (two each) and cohorts.
func (d *dctx) countTests() int {
	n := 0
	for _, m := range d.in.Cur {
		if _, ok := m.Usable(); !ok {
			continue
		}
		switch m.Family {
		case model.FamilyTrend, model.FamilySegmentTrend:
			if _, back, ok := windowOf(m.Key); ok && back == 0 {
				n++
			}
		case model.FamilyCycleTime, model.FamilyOutlier, model.FamilyCohort:
			n++
		case model.FamilyLongTrend:
			if KeyParts(m.Key)[0] != "values" { // a date prop's days feed the bulk guard and are no test
				n += 2
			}
		}
	}
	return max(n, 1)
}

// windowOf reads a window's key, or a segmented window's: its type and date prop, and its back (WindowBack).
func windowOf(key string) (w windowRef, back int, ok bool) {
	parts := KeyParts(key)
	if seg, isSeg := ParseSegmented(key); isSeg {
		parts = KeyParts(seg.Of)
		w.segProp, w.segment = seg.Prop, seg.Value
	}
	if len(parts) != 4 || parts[0] != "window" {
		return windowRef{}, 0, false
	}
	back, ok = WindowBack(parts[3])
	w.ty, w.prop = parts[1], parts[2]
	return w, back, ok
}

type windowRef struct{ ty, prop, segProp, segment string }

func (d *dctx) measures(family model.FindingFamily) []Measure {
	var out []Measure
	for _, m := range d.in.Cur {
		if m.Family == family {
			out = append(out, m)
		}
	}
	slices.SortFunc(out, func(a, b Measure) int { return strings.Compare(a.Key, b.Key) })
	return out
}

func (d *dctx) note(family model.FindingFamily, identity, why string) {
	d.out.Notes = append(d.out.Notes, Note{family, identity, why})
}

// base is the baseline of a measure if one may be compared with: usable, newer than 35
// days, on the same basis (its mapping unchanged) and on a type whose inputs did not change.
func (d *dctx) base(m Measure) (Measure, bool) {
	b, ok := d.in.Base[m.Key]
	if !ok {
		return Measure{}, false
	}
	if _, ok := b.Usable(); !ok {
		return Measure{}, false
	}
	switch {
	case m.AskedOn.Sub(b.AskedOn) > MaxBaselineAge:
		d.note(m.Family, m.Identity, "baseline older than 35 days")
	case b.Basis != m.Basis:
		d.note(m.Family, m.Identity, "the mapping behind it changed")
	case slices.ContainsFunc(m.Types, func(t string) bool { return d.in.Changed[t] }):
		d.note(m.Family, m.Identity, "the source of a type it reads changed")
	case b.State == m.State:
		return Measure{}, false
	default:
		return b, true
	}
	return Measure{}, false
}

// ---- building a signal ----

type builder struct {
	d      *dctx
	sig    Signal
	ev     []Evidence
	ids    map[string]EvidenceID
	claims []Named[Claim]
	th     Thresholds
	err    error
}

func (d *dctx) newBuilder(s Strength) *builder {
	return &builder{d: d, th: Thresholds{Strength: s, M: d.m}, ids: map[string]EvidenceID{},
		sig: Signal{Strength: s, Tab: model.TabDecisions}}
}

// ref makes (or reuses) the evidence for a measure and resolves a pointer in it.
func (b *builder) ref(m Measure, recorded bool, ptr string) Ref {
	a, ok := m.Answer()
	if !ok {
		b.err = fmt.Errorf("measure %s has no answer", m.Key)
		return Ref{}
	}
	key := m.Key + "|" + strconv.FormatBool(recorded) + "|" + strconv.FormatUint(m.State.Rev, 10) + m.State.LoadID
	id, ok := b.ids[key]
	if !ok {
		id = EvidenceID("e" + strconv.Itoa(len(b.ev)+1))
		var at ReadAt = AtLive{m.Stamp()}
		if recorded {
			at = AtRecorded{m.Stamp()}
		}
		ev, err := NewEvidence(id, m.Read, at, a.Answer)
		if err != nil {
			b.err = err
			return Ref{}
		}
		ev.Unfilled = a.Unfilled
		b.ev = append(b.ev, ev)
		b.ids[key] = id
	}
	i := slices.IndexFunc(b.ev, func(e Evidence) bool { return e.ID == id })
	if _, done := b.ev[i].Resolved[ptr]; !done {
		v, err := valueAt(b.ev[i].Answer, ptr)
		if err != nil {
			b.err = fmt.Errorf("measure %s: %w", m.Key, err)
			return Ref{}
		}
		if b.ev[i].Resolved == nil {
			b.ev[i].Resolved = map[string]Value{}
		}
		b.ev[i].Resolved[ptr] = v
	}
	return Ref{E: id, Pointer: ptr}
}

// refPart is ref for one read of a measure that took several (a cohort's): the evidence is that read and its
// answer as the engine gave it, so it replays on its own.
func (b *builder) refPart(m Measure, part int, p Part, recorded bool, ptr string) Ref {
	key := m.Key + "#" + strconv.Itoa(part) + "|" + strconv.FormatBool(recorded) + "|" + strconv.FormatUint(m.State.Rev, 10) + m.State.LoadID
	id, ok := b.ids[key]
	if !ok {
		id = EvidenceID("e" + strconv.Itoa(len(b.ev)+1))
		var at ReadAt = AtLive{m.Stamp()}
		if recorded {
			at = AtRecorded{m.Stamp()}
		}
		ev, err := NewEvidence(id, p.Read, at, p.Answer)
		if err != nil {
			b.err = err
			return Ref{}
		}
		ev.Unfilled = m.Outcome.(Answered).Unfilled
		b.ev = append(b.ev, ev)
		b.ids[key] = id
	}
	i := slices.IndexFunc(b.ev, func(e Evidence) bool { return e.ID == id })
	if _, done := b.ev[i].Resolved[ptr]; !done {
		v, err := valueAt(b.ev[i].Answer, ptr)
		if err != nil {
			b.err = fmt.Errorf("measure %s part %d: %w", m.Key, part, err)
			return Ref{}
		}
		if b.ev[i].Resolved == nil {
			b.ev[i].Resolved = map[string]Value{}
		}
		b.ev[i].Resolved[ptr] = v
	}
	return Ref{E: id, Pointer: ptr}
}

// claim adds a claim and returns its id.
func (b *builder) claim(c Claim) ClaimID {
	id := ClaimID("c" + strconv.Itoa(len(b.claims)+1))
	b.claims = append(b.claims, Named[Claim]{id, c})
	return id
}

// slot binds a text slot to an operand, resolving its value from the evidence so far.
func (b *builder) slot(name string, o Operand, u Unit) {
	v, err := newEnv(b.ev).resolve(o)
	if err != nil {
		b.err = fmt.Errorf("slot %s: %w", name, err)
		return
	}
	if b.sig.Text.Slots == nil {
		b.sig.Text.Slots = map[string]Slot{}
	}
	b.sig.Text.Slots[name] = Slot{Operand: o, Unit: u, V: v}
}

// slotName binds a slot to a name of the version (a type, prop, rule or link).
func (b *builder) slotName(name string, kind NameKind, ty, n string) {
	if b.sig.Text.Slots == nil {
		b.sig.Text.Slots = map[string]Slot{}
	}
	b.sig.Text.Slots[name] = Slot{Unit: UnitName{Kind: kind, Type: ty, Name: n}}
}

func (b *builder) slotSource(name, id string) {
	if b.sig.Text.Slots == nil {
		b.sig.Text.Slots = map[string]Slot{}
	}
	b.sig.Text.Slots[name] = Slot{Unit: UnitSource{ID: id}}
}

// try builds a signal at Opens, then at Keeps if a finding is open on the identity, and
// emits the first whose claims all hold. It reports whether one was emitted.
func (d *dctx) try(identity string, family model.FindingFamily, kind model.FindingKind, build func(b *builder) bool) bool {
	strengths := []Strength{Opens{}}
	if d.in.Open[identity] {
		strengths = append(strengths, Keeps{})
	}
	for _, s := range strengths {
		b := d.newBuilder(s)
		b.sig.Detector, b.sig.Family, b.sig.Kind, b.sig.Identities = DetectorID(family), family, kind, []string{identity}
		if !build(b) || b.err != nil || len(b.claims) == 0 {
			continue
		}
		held := true
		for _, c := range b.claims {
			res, err := Eval(c.V, b.ev)
			if err != nil || !res.Holds {
				held = false
				break
			}
		}
		if !held {
			continue
		}
		b.sig.Evidence, b.sig.Claims = b.ev, b.claims
		d.out.Signals = append(d.out.Signals, b.sig)
		return true
	}
	return false
}

// cnt is a count measure's pointer.
const cnt = "/result/count"

func abs(o Operand) Operand { return Abs{o} }

// minSupport adds a MinSupport on n of at least the named threshold.
func (b *builder) minSupport(n Operand, threshold string) ClaimID {
	return b.claim(MinSupport{N: n, AtLeast: b.th.C(threshold)})
}

// countChange is the change rule of counts (#1): the relative change is at least
// volume.rel and the absolute change at least the greater of volume.abs and
// volume.k·√before, with at least n_min both times.
func (b *builder) countChange(before, after Ref) {
	b.minSupport(before, "n_min")
	b.minSupport(after, "n_min")
	b.claim(Compare{L: abs(RelChange{before, after}), Op: Ge, R: b.th.C("volume.rel")})
	b.claim(Compare{L: abs(Diff{after, before}), Op: Ge, R: Max{b.th.C("volume.abs"), Mul{b.th.C("volume.k"), Sqrt{before}}}})
}

func dirOfChange(before, after Value) model.FindingDir {
	if after.(Num).D.GreaterThan(before.(Num).D) {
		return model.DirUp
	}
	return model.DirDown
}

// valueOf resolves an operand against a builder's evidence.
func (b *builder) valueOf(o Operand) Value {
	v, err := newEnv(b.ev).resolve(o)
	if err != nil {
		b.err = err
		return Num{}
	}
	return v
}

func (b *builder) num(o Operand) float64 {
	n, _ := b.valueOf(o).(Num)
	return n.D.InexactFloat64()
}

// finishChange sets a change's before and after evidence and direction.
func (b *builder) finishChange(before, after Ref, magnitude float64) {
	b.sig.Kind = model.FindingChange
	b.sig.Before, b.sig.After = before.E, after.E
	b.sig.Dir = dirOfChange(b.valueOf(before), b.valueOf(after))
	b.sig.Magnitude = magnitude
}

// ---- 5 freshness ----

func (d *dctx) freshness() {
	for _, m := range d.measures(model.FamilyFreshness) {
		a, ok := m.Usable()
		if !ok || d.planEv == nil {
			continue
		}
		ty := m.Types[0]
		_, has, err := a.Newest()
		if err != nil || !has {
			continue
		}
		parts := KeyParts(m.Key)
		id := m.Identity
		// A stop is news against a baseline that was still arriving. An open finding holds while the newest is still
		// that old, whatever the load before it was: a re-load of the data that stopped has a baseline that stopped too.
		if !d.in.Open[id] {
			base, hasBase := d.base(m)
			if !hasBase {
				continue
			}
			bn, bHas, _ := mustAnswer(base).Newest()
			if !bHas || bn.End.Sub(base.AskedOn) < -30 {
				continue // the baseline had already stopped
			}
		}
		prop := parts[len(parts)-1]
		if d.try(id, model.FamilyFreshness, model.FindingInsight, func(b *builder) bool {
			b.sig.Tab = model.TabHealth
			newestRef := b.ref(m, false, "/result/rows/0/cells/0")
			// the claim rests on one day of the catalogue, which is all the proof cites of it (the gate holds the
			// engine to that day: Within)
			endPtr := "/ends/" + ty
			end, err := Lookup(d.planEv.Answer, endPtr)
			if err != nil {
				return false
			}
			cited, err := json.Marshal(map[string]any{"ends": map[string]json.RawMessage{ty: end}})
			if err != nil {
				return false
			}
			planEv, err := NewEvidence(d.planEv.ID, d.planEv.Read, d.planEv.At, cited, endPtr)
			if err != nil {
				return false
			}
			b.ev = append(b.ev, planEv)
			endRef := Ref{E: planEv.ID, Pointer: endPtr}
			b.claim(Compare{L: DaysBetween{newestRef, endRef}, Op: Gt, R: b.th.C("fresh.days")})
			days := DaysBetween{newestRef, endRef}
			b.slotName("ty", NameType, "", ty)
			b.slotName("prop", NameProp, ty, prop)
			b.slot("newest", newestRef, UnitDate{})
			b.slot("days", days, UnitDays{})
			b.sig.Text.Template = "freshness.insight"
			b.sig.Magnitude = MagFreshness(b.num(days))
			return true
		}) {
			d.suppress[ty] = true
		}
	}
}

func mustAnswer(m Measure) Answered {
	a, _ := m.Answer()
	return a
}

// ---- 1 volume ----

func (d *dctx) volume() {
	for _, m := range d.measures(model.FamilyVolume) {
		ty := m.Types[0]
		if d.suppress[ty] {
			continue
		}
		if _, ok := m.Usable(); !ok {
			continue
		}
		base, ok := d.base(m)
		if !ok {
			continue
		}
		d.try(m.Identity, model.FamilyVolume, model.FindingChange, func(b *builder) bool {
			before, after := b.ref(base, true, cnt), b.ref(m, false, cnt)
			b.countChange(before, after)
			b.slotName("ty", NameType, "", ty)
			b.slot("before", before, UnitCount{Type: ty, Bare: true})
			b.slot("after", after, UnitCount{Type: ty, Bare: true})
			b.slot("rel", abs(RelChange{before, after}), UnitPercent{})
			b.sig.Text.Template = "volume.change"
			b.finishChange(before, after, MagRelChange(b.num(RelChange{before, after})))
			return true
		})
	}
}

// ---- 2 breaks ----

func (d *dctx) breaks() {
	for _, m := range d.measures(model.FamilyBreaks) {
		ty := m.Types[0]
		parts := KeyParts(m.Key)
		if len(parts) < 3 || strings.HasSuffix(parts[2], ".self_loop") {
			continue // self-loops are warnings, never claimed
		}
		rule := parts[2]
		if _, ok := m.Usable(); !ok {
			continue
		}
		if d.in.Unchecked[ty] {
			d.note(model.FamilyBreaks, m.Identity, fmt.Sprintf("some %s may not have been checked", ty))
			continue
		}
		total, ok := d.in.Cur["count|"+ty]
		if _, usable := total.Usable(); !ok || !usable {
			continue
		}
		d.try(m.Identity, model.FamilyBreaks, model.FindingInsight, func(b *builder) bool {
			n, c := b.ref(m, false, cnt), b.ref(total, false, cnt)
			b.minSupport(c, "n_min")
			b.claim(Compare{L: Ratio{n, c}, Op: Ge, R: b.th.C("breaks.share")})
			b.claim(Compare{L: n, Op: Ge, R: b.th.C("breaks.count")})
			b.sig.Tab = model.TabHealth
			b.slot("n", n, UnitCount{Type: ty})
			b.slotName("rule", NameRule, ty, rule)
			b.slot("share", Ratio{n, c}, UnitPercent{})
			b.slot("total", c, UnitCount{Type: ty})
			b.sig.Text.Template = "breaks.insight"
			b.sig.Magnitude = MagBreaks(b.num(n))
			return true
		})
		base, ok := d.base(m)
		if !ok {
			continue
		}
		d.try(m.Identity, model.FamilyBreaks, model.FindingChange, func(b *builder) bool {
			before, after, c := b.ref(base, true, cnt), b.ref(m, false, cnt), b.ref(total, false, cnt)
			b.minSupport(c, "n_min")
			b.minSupport(Sum{[]Operand{before, after}}, "breaks.count")
			b.claim(Compare{L: Diff{after, before}, Op: Ge, R: b.th.C("breaks.delta")})
			b.claim(Compare{L: RelChange{before, after}, Op: Ge, R: b.th.C("breaks.rel")})
			b.sig.Tab = model.TabHealth
			b.slotName("rule", NameRule, ty, rule)
			b.slot("before", before, UnitCount{Type: ty, Bare: true})
			b.slot("after", after, UnitCount{Type: ty, Bare: true})
			b.sig.Text.Template = "breaks.change"
			b.finishChange(before, after, MagBreaks(b.num(Diff{after, before})))
			return true
		})
	}
}

// ---- 3 mix ----

// groupIndex finds a group's place by key.
func groupIndex(g Groups, key string) int {
	return slices.IndexFunc(g.Groups, func(x Group) bool { return !x.Null && x.Key == key })
}

func (d *dctx) mix() {
	for _, m := range d.measures(model.FamilyMix) {
		ty := m.Types[0]
		parts := KeyParts(m.Key)
		if d.suppress[ty] || len(parts) < 3 {
			continue
		}
		prop := parts[2]
		a, ok := m.Usable()
		if !ok {
			continue
		}
		base, ok := d.base(m)
		if !ok {
			continue
		}
		cg, err1 := a.Groups()
		bg, err2 := mustAnswer(base).Groups()
		total, okT := d.in.Cur["count|"+ty]
		baseTotal, okB := d.in.Base["count|"+ty]
		if err1 == nil && err2 == nil && !okT {
			d.note(model.FamilyMix, m.Identity, "the total of "+ty+" was not read with it")
		}
		if err1 != nil || err2 != nil || !okT || !okB {
			continue
		}
		tc, ac := mustAnswer(total).Count()
		tb, ab := mustAnswer(baseTotal).Count()
		if ac != nil || ab != nil || tc < 100 || tb < 100 {
			continue
		}
		// props with at most 20 groups covering at least 90% of the rows, both times
		if !covers(cg, tc) || !covers(bg, tb) {
			continue
		}
		mover, shift := topMover(cg, bg, tc, tb)
		if mover == "" {
			continue
		}
		cur, old := groupIndex(cg, mover), groupIndex(bg, mover)
		d.mixTry(m, base, total, baseTotal, ty, prop, mover, cur, old, cg, bg, shift)
	}
}

// covers says a grouped answer has at most 20 groups that hold at least 90% of n.
func covers(g Groups, n uint64) bool {
	var sum uint64
	for _, x := range g.Groups {
		sum += x.Count
	}
	return g.TotalGroups <= 20 && float64(sum) >= 0.9*float64(n)
}

// topMover is the group whose share moved most between two answers, and by how much.
func topMover(cur, old Groups, nCur, nOld uint64) (string, float64) {
	shares := map[string]float64{}
	for _, g := range old.Groups {
		if !g.Null {
			shares[g.Key] -= float64(g.Count) / float64(nOld)
		}
	}
	for _, g := range cur.Groups {
		if !g.Null {
			shares[g.Key] += float64(g.Count) / float64(nCur)
		}
	}
	best, bestAbs := "", 0.0
	for k, s := range shares {
		if a := abs64(s); a > bestAbs || (a == bestAbs && k < best) {
			best, bestAbs = k, a
		}
	}
	return best, bestAbs
}

func abs64(x float64) float64 {
	if x < 0 {
		return -x
	}
	return x
}

func (d *dctx) mixTry(m, base, total, baseTotal Measure, ty, prop, mover string, cur, old int, cg, bg Groups, shift float64) {
	tvClaim := func(b *builder, curRefs, oldRefs map[string]Operand, nc, nb Ref) bool {
		var diffs []Operand
		keys := map[string]bool{}
		for k := range curRefs {
			keys[k] = true
		}
		for k := range oldRefs {
			keys[k] = true
		}
		ks := make([]string, 0, len(keys))
		for k := range keys {
			ks = append(ks, k)
		}
		slices.Sort(ks)
		zero := Const{Name: "zero", V: NumInt(0)}
		for _, k := range ks {
			c, o := curRefs[k], oldRefs[k]
			if c == nil {
				c = zero
			}
			if o == nil {
				o = zero
			}
			diffs = append(diffs, Abs{Diff{Ratio{c, nc}, Ratio{o, nb}}})
		}
		b.claim(Compare{L: Mul{b.th.C("half"), Sum{diffs}}, Op: Ge, R: b.th.C("mix.tv")})
		return true
	}
	build := func(useTV bool) func(b *builder) bool {
		return func(b *builder) bool {
			nc, nb := b.ref(total, false, cnt), b.ref(baseTotal, true, cnt)
			b.minSupport(nc, "mix.n")
			b.minSupport(nb, "mix.n")
			curRefs, oldRefs := map[string]Operand{}, map[string]Operand{}
			for _, g := range cg.Groups {
				if !g.Null {
					curRefs[g.Key] = b.ref(m, false, cg.CountPointer(g.Index))
				}
			}
			for _, g := range bg.Groups {
				if !g.Null {
					oldRefs[g.Key] = b.ref(base, true, bg.CountPointer(g.Index))
				}
			}
			var label Ref
			cShare, oShare := Operand(Const{Name: "zero", V: NumInt(0)}), Operand(Const{Name: "zero", V: NumInt(0)})
			if cur >= 0 {
				cShare = Ratio{curRefs[mover], nc}
				label = b.ref(m, false, cg.KeyPointer(cur))
			}
			if old >= 0 {
				oShare = Ratio{oldRefs[mover], nb}
				if cur < 0 {
					label = b.ref(base, true, bg.KeyPointer(old))
				}
			}
			if useTV {
				tvClaim(b, curRefs, oldRefs, nc, nb)
			} else {
				b.claim(Compare{L: Abs{Diff{cShare, oShare}}, Op: Ge, R: b.th.C("mix.shift")})
			}
			b.slotName("ty", NameType, "", ty)
			b.slotName("prop", NameProp, ty, prop)
			b.slot("value", label, UnitLabel{})
			b.slot("before", oShare, UnitPercent{})
			b.slot("after", cShare, UnitPercent{})
			b.slot("pp", Diff{cShare, oShare}, UnitPoints{})
			b.sig.Text.Template = "mix.change"
			b.sig.Kind = model.FindingChange
			b.sig.Before, b.sig.After = b.ref(baseTotal, true, cnt).E, nc.E
			if cShare != nil && b.num(Diff{cShare, oShare}) >= 0 {
				b.sig.Dir = model.DirUp
			} else {
				b.sig.Dir = model.DirDown
			}
			b.sig.Magnitude = MagPoints(shift * 100)
			return true
		}
	}
	_ = d.try(m.Identity, model.FamilyMix, model.FindingChange, build(true)) || d.try(m.Identity, model.FamilyMix, model.FindingChange, build(false))
}

// ---- 4 trend ----

// windows groups window measures of one type and prop by back: 0 current, 1-3 prior, 4 year ago.
type windowSet struct {
	ty, prop string
	by       [5]*Measure
	segment  string // the segment value, for a segmented window; "" otherwise
	segProp  string // the prop it is segmented by
	group    string // identity of the group of windows
}

func (d *dctx) windowSets(family model.FindingFamily) []windowSet {
	sets := map[string]*windowSet{}
	for _, m := range d.measures(family) {
		w, back, ok := windowOf(m.Key)
		if !ok || (family == model.FamilyTrend) != (w.segment == "" && w.segProp == "") {
			continue
		}
		// the group is the window without its back: window|T|D, or segmented|<window|T|D>|prop|value
		ws := windowSet{ty: w.ty, prop: w.prop, segment: w.segment, segProp: w.segProp, group: "window|" + w.ty + "|" + w.prop}
		if w.segProp != "" {
			ws.group = "segmented|" + escapeKey(ws.group) + "|" + w.segProp + "|" + escapeKey(w.segment)
		}
		cur := sets[ws.group]
		if cur == nil {
			cp := ws
			cur = &cp
			sets[ws.group] = cur
		}
		mm := m
		cur.by[back] = &mm
	}
	out := make([]windowSet, 0, len(sets))
	for _, s := range sets {
		out = append(out, *s)
	}
	slices.SortFunc(out, func(a, b windowSet) int { return strings.Compare(a.group, b.group) })
	return out
}

func (d *dctx) trend() {
	for _, ws := range d.windowSets(model.FamilyTrend) {
		if d.suppress[ws.ty] {
			continue
		}
		if seg, ok := d.confoundedBy(ws); ok {
			// the segment confound refuter: a total whose change is one segment's is that segment's finding
			d.note(model.FamilyTrend, ws.group, "the change is one segment's: "+seg.segProp+" = "+seg.segment)
			continue
		}
		d.windowTrend(model.FamilyTrend, ws, ws.group, nil)
	}
}

// windowDelta is a window set's current count less the extrapolation of the three before it; ok is false
// when a window is missing or unusable.
func windowDelta(ws windowSet) (float64, bool) {
	var v [4]float64
	for i := range v {
		if ws.by[i] == nil {
			return 0, false
		}
		if _, usable := ws.by[i].Usable(); !usable {
			return 0, false
		}
		n, err := mustAnswer(*ws.by[i]).Count()
		if err != nil {
			return 0, false
		}
		v[i] = float64(n)
	}
	return v[0] - extrapolate([]float64{v[3], v[2], v[1]}), true
}

// confoundedBy finds a segment of the same type and date prop that carries at least 80% of a window set's
// change (Simpson's): the total then adds nothing the segment's own finding does not say.
func (d *dctx) confoundedBy(ws windowSet) (windowSet, bool) {
	total, ok := windowDelta(ws)
	if !ok || total == 0 {
		return windowSet{}, false
	}
	for _, seg := range d.windowSets(model.FamilySegmentTrend) {
		if seg.ty != ws.ty || seg.prop != ws.prop {
			continue
		}
		if delta, ok := windowDelta(seg); ok && delta/total >= thresholds["confound.share"].open {
			return seg, true
		}
	}
	return windowSet{}, false
}

// windowTrend compares the current window with the extrapolation of the three before it
// (z vs extrapolation, ĉ ≥ 5, c0 + ĉ ≥ NMin), and turns a change that is within ±10% of a year
// ago into a seasonal insight. valueRef supplies the segment's label for segmented windows.
func (d *dctx) windowTrend(family model.FindingFamily, ws windowSet, identity string, valueRef func(b *builder) (Ref, bool)) {
	for _, i := range []int{0, 1, 2, 3} {
		if ws.by[i] == nil {
			return
		}
		if _, ok := ws.by[i].Usable(); !ok {
			return
		}
	}
	if slices.ContainsFunc(ws.by[0].Types, func(t string) bool { return d.in.Changed[t] }) {
		d.note(family, identity, "the source of a type it reads changed")
		return
	}
	cur, p1, p2, p3 := *ws.by[0], *ws.by[1], *ws.by[2], *ws.by[3]
	build := func(seasonal bool) func(b *builder) bool {
		return func(b *builder) bool {
			c0 := b.ref(cur, false, cnt)
			priors := []Operand{b.ref(p3, false, cnt), b.ref(p2, false, cnt), b.ref(p1, false, cnt)}
			expected := Extrapolate{priors}
			b.minSupport(Sum{[]Operand{c0, expected}}, "n_min")
			b.claim(Compare{L: expected, Op: Ge, R: b.th.C("trend.count")})
			b.claim(CountZ{X: c0, Expected: expected, Dispersion: Dispersion{priors}, AtLeast: b.th.C("z_open")})
			if ws.segment != "" {
				if valueRef == nil {
					return false
				}
				ref, ok := valueRef(b)
				if !ok {
					return false
				}
				b.claim(NonEmpty{E: ref.E}) // the segment is a group of the type's own values
				b.slot("value", ref, UnitLabel{})
			}
			b.slotName("ty", NameType, "", ws.ty)
			b.slot("now", c0, UnitCount{Type: ws.ty, Bare: true})
			b.slot("expected", expected, UnitNumber{}) // an extrapolation is not a whole number
			before := priors[2].(Ref)
			b.sig.Before, b.sig.After = before.E, c0.E
			if b.num(c0) >= b.num(expected) {
				b.sig.Dir = model.DirUp
			} else {
				b.sig.Dir = model.DirDown
			}
			b.sig.Magnitude = MagRelChange((b.num(c0) - b.num(expected)) / max(b.num(expected), 1))
			if seasonal {
				ya := ws.by[4]
				if ya == nil {
					return false
				}
				if _, ok := ya.Usable(); !ok {
					return false
				}
				yr := b.ref(*ya, false, cnt)
				if !Seasonal(b.num(c0), b.num(yr)) {
					return false
				}
				b.claim(Compare{L: abs(RelChange{yr, c0}), Op: Le, R: b.th.C("season.band")})
				delete(b.sig.Text.Slots, "expected")
				b.slot("before", yr, UnitCount{Type: ws.ty, Bare: true})
				b.slot("pct", abs(RelChange{yr, c0}), UnitPercent{})
				b.sig.Kind = model.FindingInsight
				b.sig.Text.Template = "seasonal.insight"
				b.sig.Tab = model.TabDecisions
				b.sig.Magnitude = 0
				return true
			}
			b.sig.Kind = model.FindingChange
			b.sig.Text.Template = "trend.change"
			if ws.segment != "" {
				b.sig.Text.Template = "segment.change"
				delete(b.sig.Text.Slots, "now")
				delete(b.sig.Text.Slots, "expected")
				b.slot("before", expected, UnitNumber{})
				b.slot("after", c0, UnitCount{Type: ws.ty, Bare: true})
			}
			b.slotName("prop", NameProp, ws.ty, ws.prop)
			return true
		}
	}
	// a change that is the season's is an insight, not a change
	if ya := ws.by[4]; ya != nil {
		if d.try(identity+"|seasonal", family, model.FindingInsight, build(true)) {
			return
		}
	}
	d.try(identity, family, model.FindingChange, build(false))
}
