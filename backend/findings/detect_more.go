package findings

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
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
		d.foldShare(m, model.FamilyConcentration, "conc", "concentration.insight", "concentration.change", "sum", true, true)
	}
}

func (d *dctx) hub() {
	for _, m := range d.measures(model.FamilyHub) {
		d.foldShare(m, model.FamilyHub, "hub", "hub.insight", "hub.change", "count", false, false)
	}
}

// foldShare is the rule of #8 and #12: the top group holds at least `<p>.top1` of the total (or, for
// concentration, the top five hold `conc.top5`), with at least `<p>.groups` groups; a change is the top
// share rising by `<p>.shift`. With minGroup, groups of fewer than GroupMin rows are left out: the top is the
// first group that has that many, and each group counted is claimed to.
func (d *dctx) foldShare(m Measure, family model.FindingFamily, p, insightTpl, changeTpl, fn string, top5, minGroup bool) {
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
	valuePtr := func(g Groups, i int) string { return g.ResultPointer(i, fn) }
	totalPtr := "/result/total/results/" + fn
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
	support := func(b *builder, mm Measure, gg Groups, places []int, recorded bool) {
		if !minGroup {
			return
		}
		for _, i := range places {
			b.minSupport(b.ref(mm, recorded, gg.CountPointer(i)), "group_min")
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
			support(b, m, g, places, false)
			refs := make([]Operand, len(places))
			for i, pl := range places {
				refs[i] = b.ref(m, false, valuePtr(g, pl))
			}
			var num Operand = refs[0]
			if topN == 5 {
				num = Sum{refs}
			}
			total := b.ref(m, false, totalPtr)
			b.claim(Compare{L: Ratio{num, total}, Op: Ge, R: b.th.C(p + map[int]string{1: ".top1", 5: ".top5"}[topN])})
			b.claim(Ranked{E: b.ref(m, false, valuePtr(g, idx[0])).E, Entity: top, Within: idx[0] + 1})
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
		support(b, m, g, idx[:1], false)
		support(b, base, bg, bidx[:1], true)
		after := Ratio{b.ref(m, false, valuePtr(g, idx[0])), b.ref(m, false, totalPtr)}
		before := Ratio{b.ref(base, true, valuePtr(bg, bidx[0])), b.ref(base, true, totalPtr)}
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
			n := b.ref(m, false, g.ResultPointer(best, "count"))
			b.claim(Outlier{E: n.E, Group: best, AtLeast: b.th.C("outlier.z"), MinGroup: b.th.C("group_min"), MinGroups: b.th.C("outlier.groups")})
			b.minSupport(n, "group_min")
			b.slot("value", b.ref(m, false, g.KeyPointer(best)), UnitLabel{})
			b.slotName("prop", NameProp, ty, parts[2])
			b.slotName("ty", NameType, "", ty)
			b.slot("mean", b.ref(m, false, g.ResultPointer(best, "avg")), UnitNumber{})
			b.slot("overall", b.ref(m, false, "/result/total/results/avg"), UnitNumber{})
			b.sig.Text.Template = "outlier.insight"
			b.sig.Magnitude = MagOutlier(bestZ)
			return true
		})
	}
}

// welchRest is Welch's z of group i of a fold of count, mean and sample variance against all the other
// groups, taken from the totals; ok is false for a group without the numbers.
func welchRest(g Groups, i int) (z float64, ok bool) {
	if g.Total == nil || i >= len(g.Groups) {
		return 0, false
	}
	n1, m1, v1, ok1 := spread(g.Groups[i].Results)
	n, m, v, ok2 := spread(g.Total.Results)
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
			c := func(mm Measure, fn string) Ref { return b.ref(mm, false, "/result/total/results/"+fn) }
			n0, mean0, var0 := c(m, "count"), c(m, "avg"), c(m, "var_samp")
			n1, mean1, var1 := c(p, "count"), c(p, "avg"), c(p, "var_samp")
			b.minSupport(n0, "n_min")
			b.minSupport(n1, "n_min")
			// filled in at least half the rows, both windows
			for _, mm := range []Measure{m, p} {
				// the engine leaves out a skipped count of none: every row has both dates, which holds with no claim
				if _, err := valueAt(mustAnswer(mm).Answer, "/result/total/skipped"); err != nil {
					continue
				}
				sk := b.ref(mm, false, "/result/total/skipped")
				n := c(mm, "count")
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
			return b.ref(values, false, g.KeyPointer(idx)), true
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
		// each source states at least half the type at baseline; what has no baseline yet (a first load, a count never
		// taken before) is read as it stands
		half := func(src string) bool {
			read := func(key string) (Measure, bool) {
				if m, ok := d.in.Base[key]; ok {
					return m, true
				}
				m, ok := d.in.Cur[key]
				return m, ok
			}
			c, ok1 := read("stated|" + ty + "|" + src + "|")
			t, ok2 := read("count|" + ty)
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

// cohortData is one cohort of a cohort measure: the window its entities were born in, and how many they were
// and how many reached the outcome, as operands over the evidence that says so.
type cohortData struct {
	// from is the first day of the window (the label of the cohort), read from its query's own echo.
	from  string
	n, x  uint64
	nOf   func(b *builder) Operand
	xOf   func(b *builder) Operand
	label func(b *builder) Ref
}

// echoFrom finds where a cohort query's echo holds the first day of its window: its `>=` condition on the
// born prop.
func echoFrom(answer json.RawMessage, born string) (ptr, day string, ok bool) {
	var a struct {
		Echo struct {
			Start struct {
				Where []struct {
					Prop  string `json:"prop"`
					Op    string `json:"op"`
					Value string `json:"value"`
				} `json:"where"`
			} `json:"start"`
		} `json:"query_echo"`
	}
	if json.Unmarshal(answer, &a) != nil {
		return "", "", false
	}
	for i, w := range a.Echo.Start.Where {
		if w.Prop == born && w.Op == ">=" {
			return fmt.Sprintf("/query_echo/start/where/%d/value", i), w.Value, true
		}
	}
	return "", "", false
}

// cohortsOf reads the cohorts of a cohort, oldest first, from the measures of its windows (one read each, or the several of
// a measure that kept them as parts) as they answer: for a `prop:S` outcome
// the cohort's whole is the sum of its groups' counts (the groups must be all of them) and those that have a value
// of S reached it; for a `has:link` outcome the answer counts those that did, and the whole is the series of
// the born prop's counts over the cohort's window (from buckets that lie inside it). A cohort whose numbers
// cannot be told, or that does not begin where the one before it ends, is left out, and the run of cohorts ends there:
// only neighbours are compared.
func (d *dctx) cohortsOf(ms []Measure, born, outcome string, window func(from string) (Period, bool)) []cohortData {
	type read struct {
		m    Measure
		i    int
		part Part
	}
	var reads []read
	for _, m := range ms {
		parts, err := m.Parts()
		if err != nil {
			return nil
		}
		for i, part := range parts {
			reads = append(reads, read{m, i, part})
		}
	}
	var out []cohortData
	next := ""
	for _, r := range reads {
		m, i, part := r.m, r.i, r.part
		ptr, from, ok := echoFrom(part.Answer, born)
		if !ok || (next != "" && from != next) {
			return out
		}
		if p, ok := window(from); ok {
			next = (p.End + 1).String()
		}
		c := cohortData{from: from, label: func(b *builder) Ref { return b.refPart(m, i, part, false, ptr) }}
		if strings.HasPrefix(outcome, "prop:") {
			g, err := Answered{Answer: part.Answer}.Groups()
			if err != nil || g.Kind != "group_count" || g.TotalGroups != uint64(len(g.Groups)) {
				return out
			}
			var whole, with []int
			for _, x := range g.Groups {
				whole = append(whole, x.Index)
				c.n += x.Count
				if !x.Null {
					with = append(with, x.Index)
					c.x += x.Count
				}
			}
			sum := func(places []int) func(b *builder) Operand {
				return func(b *builder) Operand {
					refs := make([]Operand, len(places))
					for j, pl := range places {
						refs[j] = b.refPart(m, i, part, false, g.CountPointer(pl))
					}
					return Sum{refs}
				}
			}
			c.nOf, c.xOf = sum(whole), sum(with)
		} else {
			n, err := Answered{Answer: part.Answer}.Count()
			if err != nil {
				return out
			}
			p, ok := window(from)
			if !ok {
				return out
			}
			whole, nOf, ok := d.bornTotal(m, p)
			if !ok {
				return out
			}
			c.n, c.x, c.nOf = whole, n, nOf
			c.xOf = func(b *builder) Operand { return b.refPart(m, i, part, false, "/result/count") }
		}
		out = append(out, c)
	}
	return out
}

// bornTotal is how many entities were born in a window, from the series of the born prop's counts whose
// buckets lie inside it (at any grain); ok is false when no series covers the window whole.
func (d *dctx) bornTotal(cohort Measure, w Period) (uint64, func(b *builder) Operand, bool) {
	parts := KeyParts(cohort.Key)
	if len(parts) < 3 {
		return 0, nil, false
	}
	for _, key := range sortedKeys(d.in.Cur) {
		kp := KeyParts(key)
		if len(kp) != 5 || kp[0] != "series" || kp[1] != parts[1] || kp[2] != parts[2] || kp[4] != "count" {
			continue
		}
		sm := d.in.Cur[key]
		a, ok := sm.Usable()
		if !ok {
			continue
		}
		g, err := a.Groups()
		if err != nil {
			continue
		}
		var n uint64
		var places []int
		for _, x := range g.Groups {
			p, ok := ParseBucket(x.Key)
			if x.Null || !ok || p.Start < w.Start || p.End > w.End {
				continue
			}
			places = append(places, x.Index)
			n += x.Count
		}
		// an empty bucket is absent: the window is covered when the series' range holds it, which its buckets' own
		// first and last do not say. The series' echo does.
		_, from, to, err := bucketEcho(a.Answer)
		if err != nil || from > w.Start || to <= w.End || len(places) == 0 {
			continue
		}
		return n, func(b *builder) Operand {
			refs := make([]Operand, len(places))
			for j, pl := range places {
				refs[j] = b.ref(sm, false, g.CountPointer(pl))
			}
			return Sum{refs}
		}, true
	}
	return 0, nil, false
}

func sortedKeys(m map[string]Measure) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func (d *dctx) cohort() {
	windows := map[string][]Measure{} // a cohort's windows are measures of their own, in the order of their first days
	for _, m := range d.measures(model.FamilyCohort) {
		if _, ok := m.Usable(); ok {
			cohort, _ := CohortOf(m.Key)
			windows[cohort] = append(windows[cohort], m)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(windows)) {
		m := windows[key][0]
		parts := KeyParts(key)
		if len(parts) != 5 {
			continue
		}
		_, from := CohortOf(m.Key)
		identity := strings.TrimSuffix(m.Identity, "|"+from)
		ty, born, grain, outcome := parts[1], parts[2], parts[3], parts[4]
		window := func(from string) (Period, bool) {
			p, err := ParsePeriod(from)
			if err != nil || len(from) != 10 {
				return Period{}, false
			}
			t := p.Start.Time()
			if grain == "year" {
				return Period{p.Start, DayOf(t.AddDate(1, 0, -1))}, true
			}
			return Period{p.Start, DayOf(t.AddDate(0, 3, -1))}, true
		}
		cs := d.cohortsOf(windows[key], born, outcome, window)
		if len(cs) < 4 {
			continue
		}
		cs = cs[:len(cs)-1] // the newest cohort has had the least time to reach an outcome
		kind, name := NameProp, strings.TrimPrefix(outcome, "prop:")
		if strings.HasPrefix(outcome, "has:") {
			kind, name = NameLink, strings.SplitN(strings.TrimPrefix(outcome, "has:"), ":", 2)[0]
		}
		for i := 1; i < len(cs)-1; i++ {
			i := i
			share := func(c cohortData) float64 { return float64(c.x) / math.Max(float64(c.n), 1) }
			if share(cs[i]) <= share(cs[i-1]) || share(cs[i]) <= share(cs[i+1]) {
				continue // only a cohort higher than both neighbours stands out
			}
			d.try(identity+"|"+cs[i].from, model.FamilyCohort, model.FindingInsight, func(b *builder) bool {
				for _, j := range []int{i - 1, i, i + 1} {
					b.minSupport(cs[j].nOf(b), "group_min")
				}
				for _, j := range []int{i - 1, i + 1} {
					b.claim(TwoProp{X1: cs[i].xOf(b), N1: cs[i].nOf(b), X2: cs[j].xOf(b), N2: cs[j].nOf(b), AtLeast: b.th.C("z_open"), MinDiff: b.th.C("cohort.pp")})
				}
				b.slotName("ty", NameType, "", ty)
				b.slot("bucket", cs[i].label(b), UnitDate{})
				b.slot("share", Ratio{cs[i].xOf(b), cs[i].nOf(b)}, UnitPercent{})
				b.slotName("outcome", kind, ty, name)
				b.slot("prev", Ratio{cs[i-1].xOf(b), cs[i-1].nOf(b)}, UnitPercent{})
				b.slot("next", Ratio{cs[i+1].xOf(b), cs[i+1].nOf(b)}, UnitPercent{})
				b.sig.Text.Template = "cohort.insight"
				b.sig.Magnitude = MagPoints(100 * (share(cs[i]) - math.Max(share(cs[i-1]), share(cs[i+1]))))
				return true
			})
		}
	}
}
