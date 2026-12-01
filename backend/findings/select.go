package findings

import (
	"cmp"
	"encoding/json"
	"hash/fnv"
	"maps"
	"math"
	"slices"
	"sort"
	"strings"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Bounds on what one run measures (§5 Selection).
const (
	MaxMeasuresPerRun = 200
	// MaxStoreBatch is how many Store-terminal items go in one Read call; Rust-terminal ones go alone.
	MaxStoreBatch = 10
	// MaxCallReads is how many reads one Read call carries (the contract's limit): a cohort is several.
	MaxCallReads = 20
	// MaxSegmentSeries is how many segmented series (a type's volume series of one value of a prop, as a share) a run reads.
	MaxSegmentSeries = 10

	maxWindowTypes   = 8
	maxWindowProps   = 4
	maxShares        = 10
	maxFlags         = 20
	maxSegmentTrends = 10
	maxSeriesCount   = 8 * 4
	maxSeriesSum     = 4
	maxSeriesDays    = 4
	maxCohorts       = 3
	// maxHistoryVolumes: the types a run reads quarterly volume series of (the plan's long horizons cover 8 types)
	maxHistoryVolumes = 8
)

// SelectIn is what selection chooses from.
type SelectIn struct {
	Plan  Plan
	Goals []Goal
	// Open are identities with an open finding: their keys are measured first.
	Open map[string]bool
	// RunSeq is the plan's run_seq: it rotates which family starts (RunSeq mod 17, in the column order of
	// model.FindingFamilies), so a wide catalogue is covered over runs. 0 starts at the first family: the first run of an
	// ontology reads a catalogue in the plan's own order, whatever day it is asked on.
	RunSeq int
	// Last holds each key's newest stored measure (what Unchanged compares with).
	Last  map[string]Measure
	State LoadState
	AsOf  Day
	// OntologyID spreads bucket rollovers over the first week of a bucket.
	OntologyID string
	// Max overrides MaxMeasuresPerRun when positive.
	Max int
	// Shown are the cycle-time groups (ShownSpans) whose stored windows show a change, read before the rest when no
	// open finding holds them first.
	Shown map[string]bool
	// Guarded are the keys whose newest stored measure the source-change guard would hold back from this load (a
	// mapping or a source that fills their types changed since): read first, so the guard has a measure of its own
	// to apply to and the new state becomes their baseline, whatever the rotation. At most half a run is read ahead
	// of the rotation: a change of a large type's mapping guards all its keys, and the rest wait for the next run.
	Guarded map[string]bool
}

// Selection is the keys to measure this run, in order and in calls, and the ones skipped and why.
type Selection struct {
	Picked  []Planned
	Batches [][]Planned
	Skipped map[string]model.FindingSkip
}

func windowed(p Planned) bool {
	switch p.Family {
	case model.FamilyTrend, model.FamilySegmentTrend, model.FamilyCycleTime:
		return true
	}
	return false
}

func isSeriesKey(p Planned) bool {
	k := KeyParts(p.Key)[0]
	return k == "series" || k == "cohort" || (k == "segmented" && p.Family == model.FamilyLongTrend)
}

// RolloverOffset is the days into a bucket (0..6) before an ontology re-measures its series, a hash of
// its id so the fleet does not all re-measure on the 1st.
func RolloverOffset(ontologyID string) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(ontologyID))
	return int(h.Sum32() % 7)
}

// BucketRollover reports whether the newest complete bucket of a series with grain g moved since last
// was measured, and the ontology's offset into the new bucket has passed.
func BucketRollover(g Grain, last, asOf Day, ontologyID string) bool {
	cur := BucketT(g, OnDay(asOf))
	if BucketT(g, OnDay(last)) >= cur {
		return false
	}
	return asOf.Sub(BucketPeriod(g, cur).Start) >= RolloverOffset(ontologyID)
}

// Select picks at most Max measures. Order of priority:
//  1. keys behind open findings, then goal metrics;
//  2. the keys the source-change guard holds back (Guarded, at most half a run) and the totals of the types with an
//     open finding;
//  3. the values of the props whose segments are stored (and the totals of those types);
//  4. the cycle times whose stored windows show a change (Shown);
//  5. keys never measured, measured ones not read on the asked day, and those that were, each in families in a
//     rotation starting at RunSeq mod 17, the cheapest first within a family.
//
// Any catalogue is covered in at most ceil(its keys within the per-family bounds / Max) runs of one load state after
// another: a run goes on where the last stopped (keys never measured, then those not read on the asked day), so no
// family waits more than that, whatever starts the rotation. With nothing measured yet the first run is the first Max
// keys in the rotation's order, and RunSeq 0 makes that the families' column order.
//
// Per-family bounds hold; a measure whose load state is unchanged, and which is neither time-dependent nor
// windowed, is Unchanged; series and cohorts re-measure only on a new load state or a bucket rollover.
func Select(in SelectIn) Selection {
	limit := in.Max
	if limit <= 0 {
		limit = MaxMeasuresPerRun
	}
	sel := Selection{Skipped: map[string]model.FindingSkip{}}
	cands := slices.Clone(in.Plan.Measures)
	for _, g := range in.Goals {
		if p, ok := g.Planned(); ok {
			cands = append(cands, p)
		}
	}
	fam := slices.Clone(model.FindingFamilies)
	rot := in.RunSeq % len(fam)
	if rot < 0 {
		rot += len(fam)
	}
	rank := map[model.FindingFamily]int{}
	for i := range fam {
		rank[fam[(i+rot)%len(fam)]] = i
	}
	// the values of a prop whose segments are stored are read on every new load state, whatever the rotation: a
	// change of a window's total is retargeted to a segment only with the values read on the segments' load
	segmented, segmentedTypes := map[string]bool{}, map[string]bool{}
	for key := range in.Last {
		if seg, ok := ParseSegmented(key); ok {
			if of := KeyParts(seg.Of); len(of) > 1 {
				segmented["values|"+of[1]+"|"+seg.Prop] = true
				segmentedTypes[of[1]] = true
			}
		}
	}
	// the detectors that show a share or a rate of a type read its total in the same run, so the total of a type with
	// an open finding goes with the finding
	openTypes := map[string]bool{}
	for _, p := range cands {
		if in.Open[p.Identity] && p.Family != model.FamilyVolume {
			for _, ty := range p.Types {
				openTypes[ty] = true
			}
		}
	}
	cost := func(p Planned) uint32 {
		if p.Requests == nil {
			return 1 << 20
		}
		return *p.Requests
	}
	// Guarded keys go ahead of the rotation up to half a run, in the rotation's own order, so a mapping change on a
	// large type cannot fill every slot ahead of the keys never measured and the totals of the types with open findings.
	guardedFirst := map[string]bool{}
	var guarded []Planned
	for _, p := range cands {
		if in.Guarded[p.Key] && !in.Open[p.Identity] && p.Family != model.FamilyGoalProgress {
			guarded = append(guarded, p)
		}
	}
	slices.SortStableFunc(guarded, func(a, b Planned) int {
		return cmp.Or(cmp.Compare(rank[a.Family], rank[b.Family]), cmp.Compare(cost(a), cost(b)), cmp.Compare(a.Key, b.Key))
	})
	for _, p := range guarded[:min(len(guarded), limit/2)] {
		guardedFirst[p.Key] = true
	}
	priority := func(p Planned) int {
		switch {
		case in.Open[p.Identity]:
			return 0
		case p.Family == model.FamilyGoalProgress:
			return 1
		case guardedFirst[p.Key]:
			return 2
		case p.Family == model.FamilyVolume && len(p.Types) == 1 && openTypes[p.Types[0]]:
			return 2
		case p.Family == model.FamilyMix && segmented[p.Key]:
			return 3
		case p.Family == model.FamilyVolume && len(p.Types) == 1 && segmentedTypes[p.Types[0]]:
			// the mix detector needs the type's total read in the same run as its values
			return 3
		case p.Family == model.FamilyCycleTime && in.Shown[pairGroup(p)]:
			return 4
		}
		// keys never measured come before measured ones, so a run goes on where the last stopped even when the
		// asked day, which sets the rotation, does not move (the sample company is always asked at its anchor); and
		// a key read on the asked day by an earlier load waits for the measured ones not read that day, so the loads of
		// one day, each making every key stale, read what the one before it did not
		if m, measured := in.Last[p.Key]; measured {
			if m.AskedOn == in.AsOf {
				return 5 + 2*len(fam) + rank[p.Family]
			}
			return 5 + len(fam) + rank[p.Family]
		}
		return 5 + rank[p.Family]
	}
	cohorts := cohortRanks(cands, in.Last)
	sort.SliceStable(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if pa, pb := priority(a), priority(b); pa != pb {
			return pa < pb
		}
		if a.Family == b.Family {
			if ra, rb := cohorts[a.Key], cohorts[b.Key]; ra != rb {
				return ra < rb
			}
			return cost(a) < cost(b)
		}
		return false
	})
	counts := map[string]int{}
	seenIdentity := map[string]bool{}
	// A window's measures (its current and prior windows, a span's two) are compared with each other, which the gate
	// allows only when they were read on one load state: a run takes the whole group or none of it.
	size := map[string]int{}
	for _, p := range cands {
		if g := pairGroup(p); g != "" && !seenIdentity[p.Identity] {
			size[g]++
		}
	}
	admitted := map[string]bool{}
	reserved := 0
	for _, p := range cands {
		if seenIdentity[p.Identity] {
			continue // one series per identity, whichever grain was planned first
		}
		g := pairGroup(p)
		if last, ok := in.Last[p.Key]; ok && last.State == in.State && !p.TimeDep && !windowed(p) {
			if !isSeriesKey(p) {
				sel.Skipped[p.Key] = model.SkipUnchanged{}
				continue
			}
			grain := GrainMonth
			if parts := KeyParts(p.Key); len(parts) > 3 {
				grain = Grain(parts[3])
			}
			if !BucketRollover(grain, last.AskedOn, in.AsOf, in.OntologyID) {
				sel.Skipped[p.Key] = model.SkipUnchanged{}
				continue
			}
		}
		if !withinBound(p, counts) {
			sel.Skipped[p.Key] = model.SkipBudget{}
			if g != "" && admitted[g] {
				reserved--
			}
			continue
		}
		if g != "" && !admitted[g] {
			if len(sel.Picked)+reserved+size[g] > limit {
				sel.Skipped[p.Key] = model.SkipBudget{}
				continue
			}
			admitted[g] = true
			reserved += size[g]
		}
		if g != "" {
			reserved--
		} else if len(sel.Picked)+reserved >= limit {
			sel.Skipped[p.Key] = model.SkipBudget{}
			continue
		}
		seenIdentity[p.Identity] = true
		sel.Picked = append(sel.Picked, p)
	}
	sel.Batches = Batch(sel.Picked)
	return sel
}

// cohortRanks orders the cohorts a run reads when its bound (maxCohorts) cuts the others: those whose outcome is a link
// the entities have ("raised", "where are they now") before the ones that group by a prop, and in each the cohorts of
// the date entities arrive on (the type's volume series, once measured) before those of the dates their life runs
// through. The rest keep the catalogue's order. Among cohorts already measured the one read longest ago goes first,
// whatever it groups by, so a bound that cuts the others cuts each for one run only and none starves.
//
// This replaces the plan's cheapest-first order within the family (§5 Selection): that order put the key that shows
// a link's outcome (T3's `has:raised`) 14th of the catalogue's 74, five runs in.
func cohortRanks(cands []Planned, last map[string]Measure) map[string]int {
	var ms []Measure
	for _, m := range last {
		ms = append(ms, m)
	}
	arrival := map[string]int{} // type|prop -> its place among the type's volume series
	byType := map[string][]rawRank{}
	for _, r := range rawRanks(ms) {
		byType[r.ty] = append(byType[r.ty], r)
	}
	for _, rs := range byType {
		slices.SortFunc(rs, func(a, b rawRank) int {
			switch {
			case a.outranks(b):
				return -1
			case b.outranks(a):
				return 1
			}
			return 0
		})
		for i, r := range rs {
			parts := KeyParts(r.key)
			arrival[parts[1]+"|"+parts[2]] = i
		}
	}
	out := map[string]int{}
	for _, p := range cands {
		if p.Family != model.FamilyCohort {
			continue
		}
		cohort, _ := CohortOf(p.Key)
		parts := KeyParts(cohort)
		if len(parts) != 5 {
			continue
		}
		place, ok := arrival[parts[1]+"|"+parts[2]]
		if !ok {
			place = len(byType[parts[1]]) // a date no series measured goes after the ones that were
		}
		out[p.Key] = place
		if !strings.HasPrefix(parts[4], "has:") {
			out[p.Key] += 1 << 10 // what a type's entities have comes before what they say
		}
	}
	var measured []Planned
	for _, p := range cands {
		if _, ok := out[p.Key]; ok {
			if _, ok := last[p.Key]; ok {
				measured = append(measured, p)
			}
		}
	}
	slices.SortFunc(measured, func(a, b Planned) int {
		return cmp.Or(cmp.Compare(last[a.Key].AskedOn, last[b.Key].AskedOn), cmp.Compare(out[a.Key], out[b.Key]), strings.Compare(a.Key, b.Key))
	})
	for i, p := range measured {
		out[p.Key] = i
	}
	return out
}

// pairGroup is what a measure's windows share: a window's key or a span's without its back, "" for any other.
func pairGroup(p Planned) string {
	if p.Family != model.FamilyTrend && p.Family != model.FamilyCycleTime {
		return ""
	}
	i := strings.LastIndex(p.Key, "|")
	if i < 0 {
		return ""
	}
	return p.Key[:i]
}

// withinBound counts p against its family's bound and says whether it fits.
func withinBound(p Planned, counts map[string]int) bool {
	parts := KeyParts(p.Key)
	use := func(bucket string, max int) bool {
		if counts[bucket] >= max {
			return false
		}
		counts[bucket]++
		return true
	}
	switch p.Family {
	case model.FamilyTrend:
		if len(parts) >= 3 {
			return windowBound(parts, counts)
		}
	case model.FamilyMix:
		return use("mix", maxShares)
	case model.FamilyFlags:
		return use("flags", maxFlags)
	case model.FamilySegmentTrend:
		return use("segtrend:"+strings.Join(parts[:min(3, len(parts))], "|"), maxSegmentTrends*5)
	case model.FamilyLongTrend:
		switch {
		case parts[0] == "segmented":
			return use("series:segmented", MaxSegmentSeries)
		case strings.HasSuffix(p.Key, "|count"):
			return use("series:count", maxSeriesCount)
		case strings.Contains(p.Key, "|sum:"):
			return use("series:sum", maxSeriesSum)
		case strings.Contains(p.Key, "|days:"):
			return use("series:days", maxSeriesDays)
		}
	case model.FamilyCohort:
		// the windows of a cohort are measures of their own, and the bound counts cohorts
		cohort, _ := CohortOf(p.Key)
		if counts["cohort:"+cohort] > 0 {
			return true
		}
		if !use("cohort", maxCohorts) {
			return false
		}
		counts["cohort:"+cohort]++
	}
	return true
}

// windowBound allows a window of a (type, prop) while the type is among the first 8 and the prop among its first 4.
func windowBound(parts []string, counts map[string]int) bool {
	tkey, pkey := "wtype:"+parts[1], "wprop:"+parts[1]+"|"+parts[2]
	if counts[pkey] > 0 {
		return true // another window of an admitted (type, prop)
	}
	if counts[tkey] >= maxWindowProps {
		return false
	}
	if counts[tkey] == 0 {
		types := 0
		for k := range counts {
			if strings.HasPrefix(k, "wtype:") {
				types++
			}
		}
		if types >= maxWindowTypes {
			return false
		}
	}
	counts[tkey]++
	counts[pkey]++
	return true
}

// Batch groups picked measures into Read calls: Store-terminal ones ten at a time and MaxCallReads reads at most, in
// order; a Rust-terminal one alone.
func Batch(ps []Planned) [][]Planned {
	var out [][]Planned
	var cur []Planned
	reads := 0
	flush := func() {
		reads = 0
		if len(cur) > 0 {
			out = append(out, cur)
			cur = nil
		}
	}
	for _, p := range ps {
		if p.Terminal == TerminalRust {
			flush()
			out = append(out, []Planned{p})
			continue
		}
		if n := 1 + len(p.More); reads+n > MaxCallReads {
			flush()
		}
		cur, reads = append(cur, p), reads+1+len(p.More)
		if len(cur) == MaxStoreBatch {
			flush()
		}
	}
	flush()
	return out
}

// ChooseGrain picks a series' grain, one per identity: Month first (60 buckets, five years); Year (20)
// replaces it once Month's "before" bucket holds at least NMin (more history beats monthly
// detail); Quarter (40) replaces Month when the median month bucket is under 5.
func ChooseGrain(monthBefore uint64, medianMonthBucket float64) Grain {
	switch {
	case monthBefore >= NMin:
		return GrainYear
	case medianMonthBucket < 5:
		return GrainQuarter
	}
	return GrainMonth
}

// MovedWindows are the (type, date prop) pairs, as "T|P", whose total windows in cur, read on one load, show a
// change the window trend could open: the current window's count against the extrapolation of the three before it,
// at the lowest z any run's test count opens at, with the expectation at the detector's floor. A change is
// retargeted to its segment only if the segment's windows and the prop's values are read on the same load, so a run
// reads them for these pairs first. Nothing here opens a finding; the detector's own rule does.
//
//	MovedWindows(cur) // {"Subscription|ended_on": true}
func MovedWindows(cur map[string]Measure) map[string]bool {
	counts := map[string]*[4]float64{}
	have := map[string]int{}
	for key, m := range cur {
		w, back, ok := windowOf(key)
		if !ok || w.segProp != "" || back > 3 {
			continue
		}
		a, usable := m.Usable()
		if !usable {
			continue
		}
		n, err := a.Count()
		if err != nil {
			continue
		}
		pair := w.ty + "|" + w.prop
		if counts[pair] == nil {
			counts[pair] = &[4]float64{}
		}
		counts[pair][back] = float64(n)
		have[pair]++
	}
	out := map[string]bool{}
	for pair, v := range counts {
		if have[pair] != 4 {
			continue
		}
		expected := extrapolate([]float64{v[3], v[2], v[1]})
		if expected < thresholds["trend.count"].open {
			continue
		}
		z := (v[0] - expected) / math.Sqrt(dispersion([]float64{v[3], v[2], v[1]})*math.Max(expected, 1))
		if math.Abs(z) >= ZOpen(1) {
			out[pair] = true
		}
	}
	return out
}

// ShownSpans are the cycle-time groups ("span|T|from|to") whose stored current and prior windows, read on one load,
// show a change the detector could open: the fill claim, both windows at the minimum support, the mean moved by the
// relative and absolute floors, and the Welch z at the lowest z any run's test count opens at. A change the run's cap
// on new changes held back leaves no finding to keep its measure first, so a run reads these groups first until it
// opens (selection's Shown). The tier is bound as the cap is: the MaxChangesPerRun groups without an open finding
// (open, by identity) with the largest relative change, the order the cap itself keeps, so a group the detector never
// opens can hold at most those slots, not all of a run's.
//
//	ShownSpans(last, nil) // {"span|Invoice|issued_on|paid_on": true}
func ShownSpans(last map[string]Measure, open map[string]bool) map[string]bool {
	type window struct{ n, skipped, mean, variance float64 }
	read := func(m Measure) (window, bool) {
		a, ok := m.Usable()
		if !ok {
			return window{}, false
		}
		var v struct {
			Result struct {
				Total struct {
					Skipped float64 `json:"skipped"`
					Results struct {
						Count   float64 `json:"count"`
						Avg     float64 `json:"avg"`
						VarSamp float64 `json:"var_samp"`
					}
				}
			}
		}
		if json.Unmarshal(a.Answer, &v) != nil {
			return window{}, false
		}
		r := v.Result.Total.Results
		return window{r.Count, v.Result.Total.Skipped, r.Avg, r.VarSamp}, true
	}
	type shown struct {
		group string
		rel   float64
	}
	var found []shown
	for key, m := range last {
		parts := KeyParts(key)
		if m.Family != model.FamilyCycleTime || len(parts) != 5 || parts[4] != "0" || open[m.Identity] {
			continue
		}
		pm := last[strings.TrimSuffix(key, "0")+"1"]
		cur, ok1 := read(m)
		prior, ok2 := read(pm)
		if !ok1 || !ok2 || m.State != pm.State || min(cur.n, prior.n) < NMin {
			continue
		}
		if cur.n < thresholds["half"].open*(cur.n+cur.skipped) || prior.n < thresholds["half"].open*(prior.n+prior.skipped) {
			continue
		}
		se := math.Sqrt(cur.variance/cur.n + prior.variance/prior.n)
		if se == 0 || prior.mean == 0 {
			continue
		}
		rel := math.Abs(cur.mean-prior.mean) / math.Abs(prior.mean)
		if rel >= thresholds["cycle.rel"].open &&
			math.Abs(cur.mean-prior.mean) >= thresholds["cycle.days"].open &&
			math.Abs(cur.mean-prior.mean)/se >= ZOpen(1) {
			found = append(found, shown{strings.TrimSuffix(key, "|0"), rel})
		}
	}
	sort.Slice(found, func(i, j int) bool {
		if found[i].rel != found[j].rel {
			return found[i].rel > found[j].rel
		}
		return found[i].group < found[j].group
	})
	out := map[string]bool{}
	for _, s := range found[:min(len(found), MaxChangesPerRun)] {
		out[s.group] = true
	}
	return out
}

// MaxHistorySeries bounds the quarterly series a run reads beside the monthly ones: one per type's volume series (the
// plan's long horizons cover at most 8 types, §5 Selection) and, besides those, one per date a cohort of a link is born
// on, within the plan's 3 cohort keys. Each adds two tests (a series' trend and its change point) to the run's
// countTests, 22 at most.
const MaxHistorySeries = maxHistoryVolumes + maxCohorts

// HistoryKeys are the quarterly series to read beside the monthly ones of each type's volume series and of each date a
// cohort is born on, whose rows reach back beyond the monthly window (its "before" bucket holds at least NMin): ten
// years of quarters show where a history starts and total the old cohorts of a `has:` outcome, which five years of
// months cannot. The engine's catalogue plans months alone, and a caller names the quarters; the monthly series stays
// the one that tells trends and steps (see longSeries.coarse). planned are the catalogue's measures, whose cohorts name
// the dates. At most MaxHistorySeries are named, the volume series of the types that date the most rows first, then
// the dates of the `has:` cohorts that were read, in the order a run reads them (cohortRanks); the answer is in key order.
//
//	HistoryKeys(cur, plan.Measures) // ["series|Deal|sourced_on|quarter|count"]
func HistoryKeys(cur map[string]Measure, planned []Planned) []string {
	ranks := rawRanks(slices.Collect(maps.Values(cur)))
	best := map[string]rawRank{}
	for _, r := range ranks {
		if b, ok := best[r.ty]; !ok || r.outranks(b) {
			best[r.ty] = r
		}
	}
	// the monthly series with rows before its window, by key
	reaches := func(key string) bool {
		a, ok := cur[key].Usable()
		if !ok || Grain(KeyParts(key)[3]) != GrainMonth {
			return false
		}
		g, err := a.Groups()
		if err != nil {
			return false
		}
		for _, x := range g.Groups {
			if x.Key == beforeBucket {
				return x.Count >= NMin
			}
		}
		return false
	}
	byRank := func(keys map[string]bool) []string {
		out := slices.Sorted(maps.Keys(keys))
		slices.SortStableFunc(out, func(a, b string) int {
			switch {
			case ranks[a].outranks(ranks[b]):
				return -1
			case ranks[b].outranks(ranks[a]):
				return 1
			}
			return 0
		})
		return out
	}
	volume := map[string]bool{}
	for _, r := range best {
		if reaches(r.key) {
			volume[r.key] = true
		}
	}
	// the dates of the cohorts that were read (one that could not be has no totals to add up), in the order a run reads
	// them (cohortRanks)
	var cohorts []Planned
	for _, p := range planned {
		if _, ok := cur[p.Key].Usable(); !ok {
			continue
		}
		cohort, _ := CohortOf(p.Key)
		if parts := KeyParts(cohort); p.Family == model.FamilyCohort && len(parts) == 5 && strings.HasPrefix(parts[4], "has:") {
			cohorts = append(cohorts, p)
		}
	}
	order := cohortRanks(cohorts, cur)
	slices.SortStableFunc(cohorts, func(a, b Planned) int { return cmp.Compare(order[a.Key], order[b.Key]) })
	var dates []string
	for _, p := range cohorts {
		parts := KeyParts(p.Key)
		if key := strings.Join([]string{"series", parts[1], parts[2], string(GrainMonth), "count"}, "|"); !volume[key] && reaches(key) && !slices.Contains(dates, key) {
			dates = append(dates, key)
		}
	}
	keys := slices.Concat(byRank(volume)[:min(len(volume), maxHistoryVolumes)], dates[:min(len(dates), maxCohorts)])
	out := make([]string, len(keys))
	for i, key := range keys {
		parts := KeyParts(key)
		out[i] = strings.Join([]string{"series", parts[1], parts[2], string(GrainQuarter), "count"}, "|")
	}
	slices.Sort(out)
	return out
}
