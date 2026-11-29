package findings

import (
	"math"
	"slices"
	"strings"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// ---- 15 long trend ----

// longSeries is one series to test: a Series measure, or a segment's share of one.
type longSeries struct {
	m       Measure // the series measure
	total   *Measure
	segment string
	segProp string
	values  *Measure // the segment prop's Values, for the label
	// coarse: the same series is also read at a finer grain (HistoryKeys). A coarse one reaches further back and
	// tells where history begins or builds up; the finer one tells trends and steps.
	coarse bool
	// reachesBack: a coarser grain of the same series is read, and it tells where history begins or builds up.
	reachesBack bool
}

func (d *dctx) longTrend() {
	rawTrend := map[string]rawVolume{} // at most one raw volume trend per type, and no echo of its step
	all := d.measures(model.FamilyLongTrend)
	finest := finestGrains(all)
	coarsest := map[string]Grain{}
	for _, m := range all {
		if parts := KeyParts(m.Key); parts[0] == "series" && len(parts) >= 5 && grainOrder[Grain(parts[3])] >= grainOrder[coarsest[m.Identity]] {
			coarsest[m.Identity] = Grain(parts[3])
		}
	}
	for _, m := range rawFirst(all) {
		parts := KeyParts(m.Key)
		switch parts[0] {
		case "series":
			if len(parts) < 5 {
				continue
			}
			d.longOne(longSeries{m: m, coarse: Grain(parts[3]) != finest[m.Identity], reachesBack: Grain(parts[3]) != coarsest[m.Identity]}, parts[1], parts[2], parts[4], rawTrend)
		case "segmented":
			// segmented|<series key>|<prop>|<value>: the series of the rows with that value
			seg, ok := ParseSegmented(m.Key)
			of := KeyParts(seg.Of)
			if !ok || len(of) < 5 || of[0] != "series" {
				continue
			}
			total, ok := d.in.Cur[seg.Of]
			if !ok {
				continue
			}
			values := d.in.Cur["values|"+of[1]+"|"+seg.Prop]
			ls := longSeries{m: m, total: &total, segment: seg.Value, segProp: seg.Prop, values: &values}
			d.longOne(ls, of[1], of[2], of[4], rawTrend)
		}
	}
}

// beforeBucket is the group of a series' rows dated before its window.
const beforeBucket = "before"

// grainOrder is the order of grains, finest first.
var grainOrder = map[Grain]int{GrainMonth: 0, GrainQuarter: 1, GrainYear: 2}

// finestGrains is the finest grain each series identity is measured at among ms.
func finestGrains(ms []Measure) map[string]Grain {
	out := map[string]Grain{}
	for _, m := range ms {
		parts := KeyParts(m.Key)
		if parts[0] != "series" || len(parts) < 5 {
			continue
		}
		g := Grain(parts[3])
		if have, ok := out[m.Identity]; !ok || grainOrder[g] < grainOrder[have] {
			out[m.Identity] = g
		}
	}
	return out
}

// rawRank is how a raw count series carries its type's volume: the entities it dates, then how early.
type rawRank struct {
	key     string
	ty      string
	counted uint64
	mean    float64
}

// outranks says r carries the volume of its type before o does: it dates more entities, then dates them earlier on
// average (the date they arrive at, before the dates their life runs through), then key order.
func (r rawRank) outranks(o rawRank) bool {
	return r.counted > o.counted || r.counted == o.counted && (r.mean < o.mean || r.mean == o.mean && r.key < o.key)
}

// rawRanks ranks the usable raw count series among ms, by key.
func rawRanks(ms []Measure) map[string]rawRank {
	ranks := map[string]rawRank{}
	finest := finestGrains(ms)
	for _, m := range ms {
		parts := KeyParts(m.Key)
		if parts[0] != "series" || len(parts) < 5 || parts[4] != "count" || Grain(parts[3]) != finest[m.Identity] {
			continue
		}
		a, ok := m.Usable()
		if !ok {
			continue
		}
		g, err := a.Groups()
		if err != nil {
			continue
		}
		r := rawRank{key: m.Key, ty: parts[1]}
		_, from, _, echoErr := bucketEcho(a.Answer)
		var dated uint64
		for _, x := range g.Groups {
			r.counted += x.Count
			switch p, ok := ParseBucket(x.Key); {
			case x.Null:
			case ok:
				r.mean += float64(x.Count) * float64(p.Start)
				dated += x.Count
			case x.Key == beforeBucket && echoErr == nil:
				// rows before the window are earlier than every bucket in it
				r.mean += float64(x.Count) * float64(from-1)
				dated += x.Count
			}
		}
		if dated > 0 {
			r.mean /= float64(dated)
		}
		ranks[m.Key] = r
	}
	return ranks
}

// rawFirst orders a type's raw count series so that the one that carries its volume trend is tried first: the date
// prop that dates the most entities (a volume counts the type's entities), then the one whose entities are dated
// earliest on average (the date they arrive at, before the dates their life runs through), then key order. The
// order of everything else, and between types, is the key order.
func rawFirst(ms []Measure) []Measure {
	ranks := rawRanks(ms)
	place := map[string]int{}
	for _, a := range ranks {
		for _, b := range ranks {
			if b.ty == a.ty && b.outranks(a) {
				place[a.key]++
			}
		}
	}
	out := slices.Clone(ms)
	slices.SortStableFunc(out, func(a, b Measure) int { return place[a.Key] - place[b.Key] })
	return out
}

// rawVolume is what a type's volume series published: a trend or a step, and where the step fell.
type rawVolume struct {
	step bool
	dir  int
	at   Day
}

// echoDays is how long after a volume step another series' step in the same direction is the same event: the dates a
// row's life runs through (decided, last contacted) step where its arrival does, a deal's cycle later, up to about half
// a year.
const echoDays = 190

// echoes is whether a step at day at, in direction dir, repeats this volume step.
func (r rawVolume) echoes(dir int, at Day) bool {
	return r.step && dir == r.dir && at >= r.at && at <= r.at+echoDays
}

func (d *dctx) longOne(ls longSeries, ty, prop, of string, rawTrend map[string]rawVolume) {
	m := ls.m
	a, ok := m.Usable()
	if !ok {
		return
	}
	if ls.total != nil {
		if _, ok := ls.total.Usable(); !ok {
			return
		}
	}
	g, _, _, err := bucketEcho(a.Answer)
	if err != nil {
		return
	}
	groups, err := a.Groups()
	if err != nil {
		return
	}
	var counted uint64
	for _, x := range groups.Groups {
		counted += x.Count
	}
	if counted < NMin {
		return
	}
	// entities in no bucket: their date is not to the day, or absent
	if float64(groups.Skipped) > 0.5*float64(counted+groups.Skipped) {
		d.note(model.FamilyLongTrend, m.Identity, "dates not to the day")
		return
	}
	cad := cadenceOf(g)
	// the fold function a sum or days series reads its buckets' values from; a count's are the counts
	fn := ""
	switch {
	case strings.HasPrefix(of, "sum:"):
		fn = "sum"
	case strings.HasPrefix(of, "days:"):
		fn = "avg"
	}
	if ls.segment != "" && ls.values != nil {
		if _, ok := ls.values.Usable(); !ok {
			return
		}
	}
	// the date prop's own Values read finds import dates
	datesValues, hasV := d.in.Cur["values|"+ty+"|"+prop]
	typeCount, hasC := d.in.Cur["count|"+ty]
	bulk := hasV && hasC && usable(datesValues) && usable(typeCount)

	var stepped rawVolume
	type verdict struct {
		kind   LongKind
		long   Long
		an     LongAnalysis
		suffix string
	}
	// analyze is the verdict a suffix publishes: a trend or a step (the finest grain only), where history begins, or
	// where it builds up. A series' change point and the one before it are both its own: a history start under a later
	// step is still a start.
	analyze := func(b *builder, suffix string) (verdict, Series, bool) {
		var s Series = b.fromAnswer(m, bulk, datesValues, typeCount, fn)
		if ls.total != nil {
			s = FromShare{Part: s, Total: b.fromAnswer(*ls.total, bulk, datesValues, typeCount, fn)}
		}
		if b.err != nil {
			return verdict{}, nil, false
		}
		sd, err := newEnv(b.ev).seriesData(s, nil)
		if err != nil {
			return verdict{}, nil, false
		}
		an, err := AnalyzeLong(sd.obs, cad)
		if an.Ramp {
			return verdict{ExpectRamp, nil, an, "|ramp"}, s, !ls.reachesBack
		}
		if err != nil {
			return verdict{}, s, false
		}
		_, keeps := b.th.Strength.(Keeps)
		if suffix == "|start" {
			if ls.reachesBack {
				return verdict{}, s, false
			}
			if keeps && an.KeepsStart() {
				return verdict{ExpectDataStart, DataStart{}, an, suffix}, s, true
			}
			if v, ok := an.OpensStart(uint16(b.th.M)); !keeps && ok {
				return verdict{ExpectDataStart, v, an, suffix}, s, true
			}
			return verdict{}, s, false
		}
		if ls.coarse {
			return verdict{}, s, false
		}
		var v Long
		if keeps {
			v = NoLong{}
			for _, was := range []Long{Trending{Dir: 1}, Trending{Dir: -1}, Stepping{Dir: 1}, Stepping{Dir: -1}} {
				if an.Keeps(was) {
					v = was
					break
				}
			}
		} else {
			v = an.Opens(uint16(b.th.M))
		}
		switch v.(type) {
		case Trending:
			return verdict{ExpectTrending, v, an, ""}, s, true
		case Stepping:
			return verdict{ExpectStepping, v, an, "|step"}, s, true
		}
		return verdict{}, s, false
	}
	if ls.segment == "" && !ls.coarse {
		d.buckets(m, bulk, datesValues, typeCount, fn, cad, g)
	}
	for _, suffix := range []string{"", "|step", "|start", "|ramp"} {
		identity := m.Identity + suffix
		starts := ""
		if d.try(identity, model.FamilyLongTrend, model.FindingInsight, func(b *builder) bool {
			v, series, ok := analyze(b, suffix)
			if !ok || v.suffix != suffix {
				return false
			}
			dir := 1
			switch l := v.long.(type) {
			case Trending:
				dir = l.Dir
			case Stepping:
				dir = l.Dir
			}
			modelDir := model.DirUp
			if dir < 0 {
				modelDir = model.DirDown
			}
			// the sample: every bucket's count behind the series
			var counts []Operand
			for _, x := range groups.Groups {
				counts = append(counts, b.ref(m, false, groups.CountPointer(x.Index)))
			}
			b.minSupport(Sum{counts}, "n_min")
			alpha := "alpha_open"
			if v.kind == ExpectRamp {
				alpha = "alpha_keep"
			}
			b.claim(Trend{Series: series, Test: LongTest{Cadence: cad, Expect: v.kind}, Dir: modelDir, Alpha: b.th.C(alpha)})
			if ls.segment != "" {
				vg := mustAnswerOf(ls.values)
				i := groupIndex(vg, ls.segment)
				if i < 0 {
					return false
				}
				label := b.ref(*ls.values, false, vg.KeyPointer(i))
				b.claim(NonEmpty{E: label.E}) // the segment is a group of the type's own values
				b.slot("segment", label, UnitLabel{})
			}
			b.slotName("ty", NameType, "", ty)
			b.slotName("prop", NameProp, ty, prop)
			stat := func(s Stat) LongStat { return LongStat{Series: series, Cadence: cad, Stat: s} }
			switch v.kind {
			case ExpectTrending:
				l := v.long.(Trending)
				if _, seen := rawTrend[ty]; of == "count" && ls.segment == "" && seen {
					return false
				}
				b.slot("years", stat(StatYears), UnitNumber{})
				b.slot("slope", stat(StatAnnual), UnitPercent{})
				b.sig.Text.Template = "long_trend.up"
				if dir < 0 {
					b.sig.Text.Template = "long_trend.down"
				}
				if ls.segment != "" {
					b.sig.Text.Template = "long_trend.share_up"
					if dir < 0 {
						b.sig.Text.Template = "long_trend.share_down"
					}
				}
				b.sig.Magnitude = MagLongTrend(l.RelAnnual)
				b.sig.Unseasoned = l.Unseasoned
			case ExpectStepping:
				l := v.long.(Stepping)
				at := BucketPeriod(grainOf(cad), l.At).Start
				if of == "count" && ls.segment == "" && rawTrend[ty].echoes(dir, at) {
					return false
				}
				stepped = rawVolume{step: true, dir: dir, at: at}
				b.slot("before", stat(StatBefore), UnitNumber{})
				b.slot("after", stat(StatAfter), UnitNumber{})
				b.slot("at", stat(StatAt), UnitDate{})
				b.sig.Text.Template = "long_trend.step"
				b.sig.Magnitude = MagRelChange((l.After - l.Before) / math.Max(math.Abs(l.Before), 1))
			case ExpectDataStart:
				if st, ok := v.an.start(); ok {
					starts = BucketPeriod(grainOf(cad), v.an.Obs.At(st.After).T).Label()
				}
				b.sig.Tab = model.TabHealth
				b.slot("bucket", stat(StatStart), UnitDate{})
				b.sig.Text.Template = "history.starts"
				b.sig.Magnitude = 0.1
			case ExpectRamp:
				b.sig.Tab = model.TabHealth
				b.sig.Text.Template = "history.builds"
				b.slot("bucket", stat(StatAt), UnitDate{})
				b.sig.Magnitude = 0.1
			}
			b.sig.Dir = modelDir
			return true
		}) && starts != "" {
			d.note(model.FamilyLongTrend, identity, "history starts "+starts)
		}
	}
	for _, s := range d.out.Signals {
		if s.Family == model.FamilyLongTrend && s.Tab != model.TabHealth && len(s.Identities) == 1 && (s.Identities[0] == m.Identity || s.Identities[0] == m.Identity+"|step") && ls.segment == "" && of == "count" {
			if _, seen := rawTrend[ty]; !seen {
				rawTrend[ty] = rawVolume{}
				if s.Identities[0] == m.Identity+"|step" {
					rawTrend[ty] = stepped
				}
			}
		}
	}
}

// BucketSeriesPoint is the point of a long series' stored history that holds its complete buckets.
const BucketSeriesPoint = "bucket"

// BucketSeries are the complete buckets of one long series, oldest first, each a point on the day its bucket
// starts: what a recent departure's `SeriesShift{Buckets}` reads its before and its next completed buckets from.
type BucketSeries struct {
	Identity, Point string
	Family          model.FindingFamily
	Basis           string
	Load            LoadState
	Points          []Point
}

// DepartureEffectFloor is how far, as a fraction of its season's median, the newest buckets must sit from it
// for a departure to be registered at all.
const DepartureEffectFloor = 0.2

// buckets records a long series' complete buckets and tests its newest ones against their seasons (DetectDeparture).
// Neither publishes: the points go to history, and the test registers a hypothesis at Benjamini–Hochberg q < 0.1 whose
// out-of-sample data are the next buckets to complete.
func (d *dctx) buckets(m Measure, bulk bool, values, count Measure, fn string, cad Cadence, g Grain) {
	b := d.newBuilder(Opens{})
	series := b.fromAnswer(m, bulk, values, count, fn)
	if b.err != nil {
		return
	}
	sd, err := newEnv(b.ev).seriesData(series, nil)
	if err != nil || sd.obs.Len() == 0 {
		return
	}
	if an, err := AnalyzeLong(sd.obs, cad); an.Ramp || err != nil {
		return // history that is still building up, or too short, is no baseline
	}
	pts := make([]Point, sd.obs.Len())
	for i := range pts {
		o := sd.obs.At(i)
		pts[i] = Point{Day: BucketPeriod(g, o.T).Start, N: 1, Mean: o.V}
	}
	d.out.Buckets = append(d.out.Buckets, BucketSeries{Identity: m.Identity, Point: BucketSeriesPoint, Family: m.Family, Basis: m.Basis, Load: m.State, Points: pts})
	dep, err := DetectDeparture(sd.obs, cad)
	if err != nil || dep.Dir == 0 {
		return
	}
	before := sd.obs.Values()[:sd.obs.Len()-DepartureBuckets]
	dir := model.DirUp
	if dep.Dir < 0 {
		dir = model.DirDown
	}
	id := SeriesID(m.Identity, BucketSeriesPoint)
	effect := math.Abs(dep.Shift)
	if !dep.Relative {
		effect /= math.Max(math.Abs(median(before)), 1e-9) // a difference, as a fraction of the level it left
	}
	d.out.Departures = append(d.out.Departures, Tested{
		Series: id, Identity: m.Identity, P: dep.P, Effect: effect, Eligible: effect >= DepartureEffectFloor,
		Test: model.SeriesShift{Series: id, Dir: dir, Before: model.HypLevel{Median: median(before), N: uint16(min(len(before), 1<<16-1))}, Buckets: true},
	})
}

func usable(m Measure) bool { _, ok := m.Usable(); return ok }

func mustAnswerOf(m *Measure) Groups {
	g, _ := mustAnswer(*m).Groups()
	return g
}

// fromAnswer is the series of a measure, with the bulk-date reads when there are any.
func (b *builder) fromAnswer(m Measure, bulk bool, values, count Measure, fn string) FromAnswer {
	s := FromAnswer{E: b.ref(m, false, "/result/total_groups").E, Pointer: "/result/groups", Fn: fn}
	if bulk {
		s.Bulk = &BulkSource{Values: b.ref(values, false, "/result/total_groups").E, Count: b.ref(count, false, cnt).E}
	}
	return s
}

// ---- 14 goal progress, off track ----

// GoalOffTrack reports a metric goal whose history, projected linearly (Sen), misses its target by its day.
// It is a goal-progress insight resting on a History evidence and a projection claim.
func (d *dctx) goalOffTrack() {
	for _, g := range d.in.Goals {
		m, ok := g.Kind.(Metric)
		if !ok || g.Status != GoalActive || m.Target == nil || m.Target.By == nil || m.Target.Direction == model.GoalHold {
			continue
		}
		key := goalKey(g.ID)
		cur, ok := d.in.Cur[key]
		if !ok || !usable(cur) {
			continue
		}
		id := SeriesID(key, "value")
		h, ok := d.in.Histories[id]
		if !ok || h.Len() < MinProjectPoints {
			continue
		}
		constName := "goal:" + string(g.ID) + ":target"
		op := Lt // projected below the target of an increasing goal
		if m.Target.Direction == model.GoalDecrease {
			op = Gt
		}
		d.try(key+"|off_track", model.FamilyGoalProgress, model.FindingInsight, func(b *builder) bool {
			first, _ := h.Last()
			pts := h.Points()
			ev, err := NewHistoryEvidence("h1", id, h, pts[0].Day, first.Day)
			if err != nil {
				b.err = err
				return false
			}
			b.ev = append(b.ev, ev)
			series := FromHistory{E: ev.ID}
			b.minSupport(PointCount{series}, "project.min")
			target := Const{Name: constName, V: NumFloat(m.Target.Value.InexactFloat64())}
			projected := Project{Series: series, At: *m.Target.By}
			b.claim(Compare{L: projected, Op: op, R: target})
			now := b.ref(cur, false, ResultPointer(m.Pointer))
			b.claim(Compare{L: now, Op: op, R: target}) // and it is short of the target now
			b.slotName("goal", NameGoal, "", string(g.ID))
			b.slot("now", now, UnitNumber{})
			b.slot("projected", projected, UnitNumber{})
			b.slot("target", target, UnitNumber{})
			b.sig.Text.Template = "goal.off_track"
			b.sig.TimeDep = cur.TimeDep
			b.sig.Magnitude = clamp01(math.Abs(b.num(projected)-b.num(target)) / math.Max(math.Abs(b.num(target)), 1))
			return true
		})
	}
}

// ---- bulk dates ----

// bulkDates says which days a date prop's rows pile up on (5% of them and at least 20): an import date. Series
// tests drop its bucket and lead claims refuse it; Health says so, once per type and prop, by the prop's own
// `Values` read.
func (d *dctx) bulkDates() {
	seen := map[string]bool{}
	for _, m := range d.measures(model.FamilyLongTrend) {
		parts := KeyParts(m.Key)
		if parts[0] != "series" || len(parts) < 3 || seen[parts[1]+"|"+parts[2]] {
			continue
		}
		seen[parts[1]+"|"+parts[2]] = true
		ty, prop := parts[1], parts[2]
		values, hasV := d.in.Cur["values|"+ty+"|"+prop]
		count, hasC := d.in.Cur["count|"+ty]
		if !hasV || !hasC || !usable(values) || !usable(count) {
			continue
		}
		vg, err1 := mustAnswer(values).Groups()
		n, err2 := mustAnswer(count).Count()
		if err1 != nil || err2 != nil {
			continue
		}
		for _, day := range BulkDays(vg, n) {
			i := groupIndex(vg, day.String())
			d.try("bulk|"+ty+"|"+prop+"|"+day.String(), model.FamilyLongTrend, model.FindingInsight, func(b *builder) bool {
				rows := b.ref(values, false, vg.CountPointer(i))
				total := b.ref(count, false, cnt)
				b.minSupport(rows, "bulk.count")
				b.claim(Compare{L: Ratio{rows, total}, Op: Ge, R: b.th.C("bulk.share")})
				b.sig.Tab = model.TabHealth
				b.slot("n", rows, UnitCount{Type: ty})
				b.slot("day", b.ref(values, false, vg.KeyPointer(i)), UnitDate{})
				b.sig.Text.Template = "bulk.import"
				b.sig.Magnitude = 0.1
				return true
			})
		}
	}
}
