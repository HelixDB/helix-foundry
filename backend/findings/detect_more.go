package findings

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// ---- 6 coverage ----

func (d *dctx) coverage() {
	for _, m := range d.measures(model.FamilyCoverage) {
		parts := KeyParts(m.Key)
		if len(parts) < 3 {
			continue
		}
		ty, link := parts[1], parts[2]
		if _, ok := m.Usable(); !ok {
			continue
		}
		total, ok := d.in.Cur["count|"+ty]
		if _, usable := total.Usable(); !ok || !usable {
			continue
		}
		// a required link is the breaks' to report (`<link>.required`)
		if _, required := d.in.Cur["breaks|"+ty+"|"+link+".required"]; required {
			continue
		}
		base, hasBase := d.base(m)
		baseTotal, hasBaseTotal := d.in.Base["count|"+ty]
		if !hasBase || !hasBaseTotal {
			continue // fill at baseline decides whether lacking is news
		}
		bl, e1 := mustAnswer(base).Count()
		bt, e2 := mustAnswer(baseTotal).Count()
		if e1 != nil || e2 != nil || bt == 0 || float64(bl)/float64(bt) > 0.1 {
			continue
		}
		d.try(m.Identity, model.FamilyCoverage, model.FindingInsight, func(b *builder) bool {
			n, c := b.ref(m, false, cnt), b.ref(total, false, cnt)
			b.minSupport(c, "n_min")
			b.claim(Compare{L: Ratio{n, c}, Op: Ge, R: b.th.C("coverage.share")})
			b.claim(Compare{L: n, Op: Ge, R: b.th.C("coverage.count")})
			b.sig.Tab = model.TabHealth
			b.slot("lacking", n, UnitCount{Type: ty})
			b.slotName("link", NameLink, ty, link)
			b.slot("share", Ratio{n, c}, UnitPercent{})
			b.slot("total", c, UnitCount{Type: ty})
			b.sig.Text.Template = "coverage.insight"
			b.sig.Magnitude = clamp01(b.num(Ratio{n, c}))
			return true
		})
		d.try(m.Identity, model.FamilyCoverage, model.FindingChange, func(b *builder) bool {
			before, after := b.ref(base, true, cnt), b.ref(m, false, cnt)
			b.countChange(before, after)
			b.sig.Tab = model.TabHealth
			b.slotName("ty", NameType, "", ty)
			b.slotName("link", NameLink, ty, link)
			b.slot("before", before, UnitCount{Type: ty, Bare: true})
			b.slot("after", after, UnitCount{Type: ty, Bare: true})
			b.sig.Text.Template = "coverage.change"
			b.finishChange(before, after, MagRelChange(b.num(RelChange{before, after})))
			return true
		})
	}
}

// ---- 7 flags ----

func (d *dctx) flags() {
	for _, m := range d.measures(model.FamilyFlags) {
		parts := KeyParts(m.Key)
		if len(parts) < 3 {
			continue
		}
		flag, ty := parts[1], parts[2]
		if _, ok := m.Usable(); !ok || d.suppress[ty] {
			continue
		}
		total, ok := d.in.Cur["count|"+ty]
		if _, usable := total.Usable(); !ok || !usable {
			continue
		}
		d.try(m.Identity, model.FamilyFlags, model.FindingInsight, func(b *builder) bool {
			n, c := b.ref(m, false, cnt), b.ref(total, false, cnt)
			b.minSupport(c, "n_min")
			b.claim(Compare{L: Ratio{n, c}, Op: Ge, R: b.th.C("flags.share")})
			b.claim(Compare{L: n, Op: Ge, R: b.th.C("flags.count")})
			b.slot("n", n, UnitCount{Type: ty})
			b.slotName("flag", NameRule, ty, flag)
			b.slot("share", Ratio{n, c}, UnitPercent{})
			b.slot("total", c, UnitCount{Type: ty})
			b.sig.Text.Template = "flags.insight"
			b.sig.Magnitude = clamp01(b.num(Ratio{n, c}))
			b.sig.TimeDep = m.TimeDep
			return true
		})
		base, ok := d.base(m)
		if !ok {
			continue
		}
		d.try(m.Identity, model.FamilyFlags, model.FindingChange, func(b *builder) bool {
			before, after := b.ref(base, true, cnt), b.ref(m, false, cnt)
			b.countChange(before, after)
			b.slotName("flag", NameRule, ty, flag)
			b.slotName("ty", NameType, "", ty)
			b.slot("before", before, UnitCount{Type: ty, Bare: true})
			b.slot("after", after, UnitCount{Type: ty, Bare: true})
			b.sig.Text.Template = "flags.change"
			b.sig.TimeDep = m.TimeDep
			b.finishChange(before, after, MagRelChange(b.num(RelChange{before, after})))
			return true
		})
	}
}

// ---- 8 concentration and 12 hub: the shares of a fold's top groups ----

func (d *dctx) concentration() {
	for _, m := range d.measures(model.FamilyConcentration) {
		d.foldShare(m, model.FamilyConcentration, "conc", "concentration.insight", "concentration.change",
			func(i int) string { return fmt.Sprintf("/result/groups/%d/values/0", i) }, "/result/total/values/0", true, true)
	}
}

func (d *dctx) hub() {
	for _, m := range d.measures(model.FamilyHub) {
		d.foldShare(m, model.FamilyHub, "hub", "hub.insight", "hub.change",
			func(i int) string { return fmt.Sprintf("/result/groups/%d/count", i) }, "/result/total/count", false, false)
	}
}

// foldShare is the rule of #8 and #12: the top group holds at least `<p>.top1` of the total (or, for
// concentration, the top five hold `conc.top5`), with at least `<p>.groups` groups; a change is the top
// share rising by `<p>.shift`. With minGroup, groups of fewer than GroupMin rows are left out: the top is the
// first group that has that many, and each group counted is claimed to.
func (d *dctx) foldShare(m Measure, family model.FindingFamily, p, insightTpl, changeTpl string, valuePtr func(int) string, totalPtr string, top5, minGroup bool) {
	a, ok := m.Usable()
	if !ok {
		return
	}
	parts := KeyParts(m.Key)
	if len(parts) < 3 {
		return
	}
	ty, prop := parts[1], parts[2]
	g, err := a.Groups()
	if err != nil || g.Total == nil {
		return
	}
	countPtr := func(i int) string { return fmt.Sprintf("/result/groups/%d/count", i) }
	// eligible are the places of the groups that count, top first
	eligible := func(g Groups) []int {
		var out []int
		for i, x := range g.Groups {
			if x.Entity != nil && (!minGroup || x.Count >= GroupMin) {
				out = append(out, i)
			}
		}
		return out
	}
	idx := eligible(g)
	if len(idx) == 0 {
		return
	}
	top := *g.Groups[idx[0]].Entity
	target := []Target{{Type: top.Type, ID: top.ID, Key: ByEntityKey}}
	groupsMin := p + ".groups"
	// support claims the groups counted have enough rows
	support := func(b *builder, mm Measure, places []int, recorded bool) {
		if !minGroup {
			return
		}
		for _, i := range places {
			b.minSupport(b.ref(mm, recorded, countPtr(i)), "group_min")
		}
	}
	build := func(topN int) func(b *builder) bool {
		return func(b *builder) bool {
			b.minSupport(b.ref(m, false, "/result/total_groups"), groupsMin)
			places := idx[:1]
			if topN == 5 {
				if len(idx) < 5 {
					return false
				}
				places = idx[:5]
			}
			support(b, m, places, false)
			refs := make([]Operand, len(places))
			for i, pl := range places {
				refs[i] = b.ref(m, false, valuePtr(pl))
			}
			var num Operand = refs[0]
			if topN == 5 {
				num = Sum{refs}
			}
			total := b.ref(m, false, totalPtr)
			b.claim(Compare{L: Ratio{num, total}, Op: Ge, R: b.th.C(p + map[int]string{1: ".top1", 5: ".top5"}[topN])})
			b.claim(Ranked{E: b.ref(m, false, valuePtr(idx[0])).E, Entity: top, Within: idx[0] + 1})
			b.slotName("ty", NameType, "", ty)
			if family == model.FamilyHub {
				b.slotName("link", NameLink, ty, prop)
			} else {
				b.slotName("prop", NameProp, ty, prop)
			}
			b.slot("share", Ratio{num, total}, UnitPercent{})
			b.sig.Text.Template = TemplateID(insightTpl)
			b.sig.Text.Slots["top"] = Slot{Unit: UnitEntity{Type: top.Type, ID: top.ID}}
			b.sig.Targets = target
			b.sig.Magnitude = clamp01(b.num(Ratio{num, total}))
			return true
		}
	}
	d.try(m.Identity, family, model.FindingInsight, build(1))
	if top5 {
		d.try(m.Identity+"|top5", family, model.FindingInsight, build(5))
	}
	base, ok := d.base(m)
	if !ok {
		return
	}
	bg, err := mustAnswer(base).Groups()
	bidx := eligible(bg)
	if err != nil || bg.Total == nil || len(bidx) == 0 {
		return
	}
	d.try(m.Identity, family, model.FindingChange, func(b *builder) bool {
		b.minSupport(b.ref(m, false, "/result/total_groups"), groupsMin)
		support(b, m, idx[:1], false)
		support(b, base, bidx[:1], true)
		after := Ratio{b.ref(m, false, valuePtr(idx[0])), b.ref(m, false, totalPtr)}
		before := Ratio{b.ref(base, true, valuePtr(bidx[0])), b.ref(base, true, totalPtr)}
		b.claim(Compare{L: Diff{after, before}, Op: Ge, R: b.th.C(p + ".shift")})
		b.slotName("ty", NameType, "", ty)
		if family == model.FamilyHub {
			b.slotName("link", NameLink, ty, prop)
		} else {
			b.slotName("prop", NameProp, ty, prop)
		}
		b.slot("before", before, UnitPercent{})
		b.slot("after", after, UnitPercent{})
		b.sig.Text.Template = TemplateID(changeTpl)
		b.sig.Kind = model.FindingChange
		b.sig.Before, b.sig.After = Refs(before)[0], Refs(after)[0]
		b.sig.Dir = model.DirUp
		b.sig.Magnitude = MagPoints(100 * b.num(Diff{after, before}))
		b.sig.Targets = target
		return true
	})
}

// ---- 9 outlier ----

func (d *dctx) outlier() {
	for _, m := range d.measures(model.FamilyOutlier) {
		a, ok := m.Usable()
		if !ok {
			continue
		}
		parts := KeyParts(m.Key)
		if len(parts) < 4 {
			continue
		}
		ty := parts[1]
		g, err := a.Groups()
		if err != nil || len(g.Groups) == 0 {
			continue
		}
		best, bestZ := -1, 0.0
		for i := range g.Groups {
			if z, ok := welchRest(g, i); ok && math.Abs(z) > math.Abs(bestZ) {
				best, bestZ = i, z
			}
		}
		if best < 0 {
			continue
		}
		label := g.Groups[best].Key
		d.try(m.Identity+"|"+shortHash(label), model.FamilyOutlier, model.FindingInsight, func(b *builder) bool {
			grp := fmt.Sprintf("/result/groups/%d/", best)
			n := b.ref(m, false, grp+"values/0")
			b.claim(Outlier{E: n.E, Group: best, AtLeast: b.th.C("outlier.z"), MinGroup: b.th.C("group_min"), MinGroups: b.th.C("outlier.groups")})
			b.minSupport(n, "group_min")
			b.slot("value", b.ref(m, false, grp+"value"), UnitLabel{})
			b.slotName("prop", NameProp, ty, parts[2])
			b.slotName("ty", NameType, "", ty)
			b.slot("mean", b.ref(m, false, grp+"values/1"), UnitNumber{})
			b.slot("overall", b.ref(m, false, "/result/total/values/1"), UnitNumber{})
			b.sig.Text.Template = "outlier.insight"
			b.sig.Magnitude = MagOutlier(bestZ)
			return true
		})
	}
}

// welchRest is Welch's z of group i of a fold of count, mean and sample variance against all the other
// groups, taken from the totals; ok is false for a group without the numbers.
func welchRest(g Groups, i int) (z float64, ok bool) {
	if g.Total == nil || len(g.Fns) != 3 || i >= len(g.Groups) {
		return 0, false
	}
	vals := func(vs []*float64) (n, m, v float64, ok bool) {
		if len(vs) != 3 || vs[0] == nil || vs[1] == nil || vs[2] == nil {
			return 0, 0, 0, false
		}
		return *vs[0], *vs[1], *vs[2], true
	}
	n1, m1, v1, ok1 := vals(g.Groups[i].Values)
	n, m, v, ok2 := vals(g.Total.Values)
	n2 := n - n1
	if !ok1 || !ok2 || n1 < 2 || n2 < 2 {
		return 0, false
	}
	m2 := (n*m - n1*m1) / n2
	v2 := math.Max(0, (v*(n-1)-v1*(n1-1)-n1*(m1-m)*(m1-m)-n2*(m2-m)*(m2-m))/(n2-1))
	se := math.Sqrt(v1/n1 + v2/n2)
	if se == 0 {
		return 0, false
	}
	return (m1 - m2) / se, true
}

func shortHash(s string) string { return hashFields("g", s)[:8] }

// ---- 10 cycle time ----

func (d *dctx) cycleTime() {
	cur := map[string]Measure{}
	prior := map[string]Measure{}
	for _, m := range d.measures(model.FamilyCycleTime) {
		parts := KeyParts(m.Key)
		if len(parts) < 5 {
			continue
		}
		group := strings.Join(parts[:4], "|")
		switch parts[len(parts)-1] {
		case "0":
			cur[group] = m
		case "1":
			prior[group] = m
		}
	}
	for group, m := range cur {
		p, ok := prior[group]
		if !ok {
			continue
		}
		parts := KeyParts(group)
		ty, from, to := parts[1], parts[2], parts[3]
		_, ok1 := m.Usable()
		_, ok2 := p.Usable()
		if !ok1 || !ok2 || d.suppress[ty] {
			continue
		}
		d.try(m.Identity, model.FamilyCycleTime, model.FindingChange, func(b *builder) bool {
			c := func(mm Measure, i int) Ref { return b.ref(mm, false, fmt.Sprintf("/result/total/values/%d", i)) }
			n0, mean0, var0 := c(m, 0), c(m, 1), c(m, 2)
			n1, mean1, var1 := c(p, 0), c(p, 1), c(p, 2)
			b.minSupport(n0, "n_min")
			b.minSupport(n1, "n_min")
			// filled in at least half the rows, both windows
			for _, mm := range []Measure{m, p} {
				sk := b.ref(mm, false, "/result/total/skipped")
				n := c(mm, 0)
				b.claim(Compare{L: Ratio{n, Sum{[]Operand{n, sk}}}, Op: Ge, R: b.th.C("half")})
			}
			b.claim(Compare{L: abs(RelChange{mean1, mean0}), Op: Ge, R: b.th.C("cycle.rel")})
			b.claim(Compare{L: abs(Diff{mean0, mean1}), Op: Ge, R: b.th.C("cycle.days")})
			if b.num(mean0) >= b.num(mean1) {
				b.claim(ZScore{Mean1: mean0, Var1: var0, N1: n0, Mean2: mean1, Var2: var1, N2: n1, AtLeast: b.th.C("z_open")})
			} else {
				b.claim(ZScore{Mean1: mean1, Var1: var1, N1: n1, Mean2: mean0, Var2: var0, N2: n0, AtLeast: b.th.C("z_open")})
			}
			b.slotName("ty", NameType, "", ty)
			b.slotName("from", NameProp, ty, from)
			b.slotName("to", NameProp, ty, to)
			b.slot("before", mean1, UnitDays{})
			b.slot("after", mean0, UnitDays{})
			b.sig.Text.Template = "cycle.change"
			b.finishChange(mean1, mean0, MagRelChange(b.num(RelChange{mean1, mean0})))
			return true
		})
	}
}

// ---- 11 segment trend ----

func (d *dctx) segmentTrend() {
	for _, ws := range d.windowSets(model.FamilySegmentTrend) {
		if d.suppress[ws.ty] {
			continue
		}
		values, ok := d.in.Cur["values|"+ws.ty+"|"+ws.segProp]
		if _, usable := values.Usable(); !ok || !usable {
			continue
		}
		g, err := mustAnswer(values).Groups()
		if err != nil {
			continue
		}
		idx := groupIndex(g, ws.segment)
		if idx < 0 || idx >= 5 {
			continue // only the top five groups are tested
		}
		d.windowTrend(model.FamilySegmentTrend, ws, ws.group, func(b *builder) (Ref, bool) {
			return b.ref(values, false, fmt.Sprintf("/result/groups/%d/value", idx)), true
		})
	}
}

// ---- 13 source gap ----

func (d *dctx) sourceGap() {
	for _, m := range d.measures(model.FamilySourceGap) {
		parts := KeyParts(m.Key)
		if len(parts) < 4 || parts[3] == "" {
			continue // the count of one source is the denominator, not a gap
		}
		ty, s1, s2 := parts[1], parts[2], parts[3]
		if _, ok := m.Usable(); !ok || d.suppress[ty] {
			continue
		}
		only, ok := d.in.Cur["stated|"+ty+"|"+s1+"|"]
		if _, usable := only.Usable(); !ok || !usable {
			continue
		}
		// each source states at least half the type at baseline
		half := func(src string) bool {
			c, ok1 := d.in.Base["stated|"+ty+"|"+src+"|"]
			t, ok2 := d.in.Base["count|"+ty]
			if !ok1 || !ok2 {
				return false
			}
			n, e1 := mustAnswer(c).Count()
			tt, e2 := mustAnswer(t).Count()
			return e1 == nil && e2 == nil && tt > 0 && float64(n)/float64(tt) >= 0.5
		}
		if !half(s1) || !half(s2) {
			continue
		}
		d.try(m.Identity, model.FamilySourceGap, model.FindingInsight, func(b *builder) bool {
			gap, n := b.ref(m, false, cnt), b.ref(only, false, cnt)
			b.minSupport(n, "n_min")
			b.claim(Compare{L: Ratio{gap, n}, Op: Ge, R: b.th.C("gap.share")})
			b.claim(Compare{L: gap, Op: Ge, R: b.th.C("gap.count")})
			b.sig.Tab = model.TabHealth
			b.slot("gap", gap, UnitCount{Type: ty})
			b.slotSource("by", s1)
			b.slotSource("other", s2)
			b.slot("share", Ratio{gap, n}, UnitPercent{})
			b.slot("total", n, UnitCount{Type: ty})
			b.sig.Text.Template = "source_gap.insight"
			b.sig.Magnitude = clamp01(b.num(Ratio{gap, n}))
			return true
		})
		base, ok := d.base(m)
		if !ok {
			continue
		}
		d.try(m.Identity, model.FamilySourceGap, model.FindingChange, func(b *builder) bool {
			before, after := b.ref(base, true, cnt), b.ref(m, false, cnt)
			b.countChange(before, after)
			b.sig.Tab = model.TabHealth
			b.slotName("ty", NameType, "", ty)
			b.slotSource("by", s1)
			b.slotSource("other", s2)
			b.slot("before", before, UnitCount{Type: ty, Bare: true})
			b.slot("after", after, UnitCount{Type: ty, Bare: true})
			b.sig.Text.Template = "source_gap.change"
			b.finishChange(before, after, MagRelChange(b.num(RelChange{before, after})))
			return true
		})
	}
}

// ---- 14 goal progress ----

func (d *dctx) goalProgress() {
	for _, g := range d.in.Goals {
		pl, ok := g.Planned()
		if !ok {
			continue
		}
		m, ok := d.in.Cur[pl.Key]
		if !ok {
			continue
		}
		a, ok := m.Usable()
		if !ok {
			d.note(model.FamilyGoalProgress, pl.Key, "the goal can't be measured")
			continue
		}
		metric := g.Kind.(Metric)
		if _, err := metric.Value(a); err != nil {
			d.note(model.FamilyGoalProgress, pl.Key, "the goal can't be measured")
			continue
		}
		base, ok := d.base(m)
		if !ok {
			continue
		}
		support := "/result/values"
		if metric.Pointer == "/count" {
			support = cnt
		}
		d.try(pl.Key, model.FamilyGoalProgress, model.FindingChange, func(b *builder) bool {
			ptr := ResultPointer(metric.Pointer)
			before, after := b.ref(base, true, ptr), b.ref(m, false, ptr)
			b.minSupport(b.ref(base, true, support), "n_min")
			b.minSupport(b.ref(m, false, support), "n_min")
			b.claim(Compare{L: abs(RelChange{before, after}), Op: Ge, R: b.th.C("volume.rel")})
			b.slotName("goal", NameGoal, "", string(g.ID))
			b.slot("before", before, UnitNumber{})
			b.slot("after", after, UnitNumber{})
			b.sig.Text.Template = "goal.change"
			b.sig.TimeDep = m.TimeDep
			b.finishChange(before, after, MagRelChange(b.num(RelChange{before, after})))
			return true
		})
	}
}

// ---- 16 cohort ----

// Cohort is one cohort bucket of a cohort answer: how many were born in it and how many of those
// reached the outcome.
type Cohort struct {
	Bucket string
	N, X   uint64
}

// Cohorts reads a cohort answer: {"kind": "cohort", "buckets": [{"bucket", "n", "x"}]}, oldest
// first (assumed 4.36.0 shape).
func (a Answered) Cohorts() ([]Cohort, error) {
	var c struct {
		Kind    string `json:"kind"`
		Buckets []struct {
			Bucket string `json:"bucket"`
			N      uint64 `json:"n"`
			X      uint64 `json:"x"`
		} `json:"buckets"`
	}
	if err := json.Unmarshal(a.Answer, &c); err != nil {
		return nil, err
	}
	if c.Kind != "cohort" {
		return nil, fmt.Errorf("a %q answer is not a cohort's", c.Kind)
	}
	out := make([]Cohort, len(c.Buckets))
	for i, b := range c.Buckets {
		out[i] = Cohort{b.Bucket, b.N, b.X}
	}
	return out, nil
}

func (d *dctx) cohort() {
	for _, m := range d.measures(model.FamilyCohort) {
		a, ok := m.Usable()
		if !ok {
			continue
		}
		parts := KeyParts(m.Key)
		if len(parts) < 5 {
			continue
		}
		ty := parts[1]
		cs, err := a.Cohorts()
		if err != nil || len(cs) < 4 {
			continue
		}
		cs = cs[:len(cs)-1] // the newest cohort has had the least time to reach an outcome
		outcome, kind := parts[4], NameProp
		if strings.HasPrefix(outcome, "has:") {
			kind = NameLink
		}
		outcome = outcome[strings.Index(outcome, ":")+1:]
		if kind == NameLink {
			outcome = strings.SplitN(outcome, ":", 2)[0]
		}
		for i := 1; i < len(cs)-1; i++ {
			i := i
			share := func(c Cohort) float64 { return float64(c.X) / math.Max(float64(c.N), 1) }
			if share(cs[i]) <= share(cs[i-1]) || share(cs[i]) <= share(cs[i+1]) {
				continue // only a cohort higher than both neighbours stands out
			}
			d.try(m.Identity+"|"+cs[i].Bucket, model.FamilyCohort, model.FindingInsight, func(b *builder) bool {
				at := func(j int, f string) Ref { return b.ref(m, false, "/buckets/"+strconv.Itoa(j)+"/"+f) }
				for _, j := range []int{i - 1, i, i + 1} {
					b.minSupport(at(j, "n"), "group_min")
				}
				for _, j := range []int{i - 1, i + 1} {
					b.claim(TwoProp{X1: at(i, "x"), N1: at(i, "n"), X2: at(j, "x"), N2: at(j, "n"), AtLeast: b.th.C("z_open"), MinDiff: b.th.C("cohort.pp")})
				}
				b.slotName("ty", NameType, "", ty)
				b.slot("bucket", at(i, "bucket"), UnitDate{})
				b.slot("share", Ratio{at(i, "x"), at(i, "n")}, UnitPercent{})
				b.slotName("outcome", kind, ty, outcome)
				b.slot("prev", Ratio{at(i-1, "x"), at(i-1, "n")}, UnitPercent{})
				b.slot("next", Ratio{at(i+1, "x"), at(i+1, "n")}, UnitPercent{})
				b.sig.Text.Template = "cohort.insight"
				b.sig.Magnitude = MagPoints(100 * (share(cs[i]) - math.Max(share(cs[i-1]), share(cs[i+1]))))
				return true
			})
		}
	}
}
