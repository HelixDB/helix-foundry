package foundryfindingsworker

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// recheckItemsPerDay bounds the items a recheck run reads for an ontology in a day.
const recheckItemsPerDay = 1000

// measure is phase B: the catalogue, the keys selected, their reads in batches on the background
// lane, and what they came to saved with the history points they add.
func (rc *runCtx) measure(ctx context.Context) error {
	r := rc.r
	if err := rc.loadPlan(ctx); err != nil {
		return err
	}
	pairs, err := r.db.ListFoundryFindingMeasures(ctx, rc.ont)
	if err != nil {
		return fmt.Errorf("list the stored measures: %w", err)
	}
	types := map[string][]string{}
	var identities []string
	for _, p := range rc.plan.Measures {
		types[p.Key] = p.Types
		identities = append(identities, p.Identity)
	}
	for _, g := range rc.goals {
		if p, ok := g.Planned(); ok {
			identities = append(identities, p.Identity)
		}
	}
	rc.open = openIdentities(rc.states, identities)

	last := map[string]findings.Measure{}
	rc.base = map[string]findings.Measure{}
	rc.stored = map[string]findings.Measure{}
	fresh := map[string]findings.Measure{}
	for key, pair := range pairs {
		cur := fromRow(pair.Current, types[key])
		if _, ok := cur.Answer(); ok {
			last[key] = cur
		}
		if b, ok := baseline(pair, rc.state, types[key]); ok {
			rc.base[key] = b
			if k, err := findings.ReadKey(b.Read); err == nil {
				rc.stored[k] = b
			}
		}
	}
	// The segmented windows and source counts the catalogue does not name stay what they were until this run plans
	// them again: their rows are kept and a finding resting on one is not "no longer measurable".
	rc.adhocKeys, rc.adhocShapes = map[string]bool{}, map[string]bool{}
	for key, m := range last {
		if k := findings.KeyParts(key)[0]; k == "segmented" || k == "stated" || k == "values" && m.Family == model.FamilyLongTrend || k == "series" && findings.KeyParts(key)[3] != string(findings.GrainMonth) {
			rc.adhocKeys[key] = true
			rc.adhocShapes[shapeOf(m.Read)] = true
		}
	}
	candidates := rc.plan
	candidates.Measures = pickGrains(rc.plan.Measures, last)
	if rc.claim.Reason == model.FoundryFindingsRecheck {
		// the measures behind open findings: the reads of their evidence (a finding on a share rests on its denominator too)
		behind := rc.measuresBehindFindings()
		candidates.Measures = slices.DeleteFunc(slices.Clone(candidates.Measures), func(p findings.Planned) bool {
			return !rc.open[p.Identity] && !behind[shapeOf(p.Read())]
		})
	}
	max := findings.MaxMeasuresPerRun
	if rc.claim.Reason == model.FoundryFindingsRecheck {
		room, err := r.recheckRoom(ctx, rc.ont, rc.now)
		if err != nil {
			return err
		}
		max = min(max, room)
	}
	guarded, err := rc.guardedKeys(ctx, last)
	if err != nil {
		return err
	}
	sel := findings.Select(findings.SelectIn{
		Guarded: guarded, Plan: candidates, Goals: rc.goals, Open: rc.open, RunSeq: runSeq(len(pairs), rc.asked), Last: last, Shown: findings.ShownSpans(last, rc.open), State: rc.state, AsOf: rc.asked, OntologyID: rc.ont, Max: max,
	})
	rc.cnt.Selected = len(sel.Picked)
	byKey := map[string]findings.Planned{}
	for _, p := range rc.plan.Measures {
		byKey[p.Key] = p
	}
	for _, g := range rc.goals {
		if p, ok := g.Planned(); ok {
			byKey[p.Key] = p
		}
	}
	for key, s := range sel.Skipped {
		p := byKey[key]
		rc.cov.skip(p, s)
		// A measure read on this very state needs no read: detection takes it from the store.
		if _, unchanged := s.(model.SkipUnchanged); unchanged {
			if m, ok := last[key]; ok && m.State == rc.state {
				fresh[key] = m
			}
		}
	}
	for _, p := range rc.plan.Measures {
		if !slices.ContainsFunc(candidates.Measures, func(c findings.Planned) bool { return c.Key == p.Key }) {
			if _, skipped := sel.Skipped[p.Key]; !skipped {
				rc.cov.skip(p, model.SkipIdle{})
			}
		}
	}

	stopped := rc.read(ctx, sel.Batches, fresh)
	if stopped == nil {
		stopped = rc.segments(ctx, last, fresh, byKey, &sel)
	}
	if stopped == nil {
		stopped = rc.dateValues(ctx, last, fresh, &sel)
	}
	if errors.Is(stopped, ErrStale) {
		return ErrStale // what was read belongs to a load that is gone: nothing of it is saved
	}
	rc.cur = fresh
	for _, m := range fresh {
		if _, ok := m.Answer(); ok {
			parts, err := m.Parts()
			if err != nil {
				return err
			}
			for _, p := range parts {
				rc.remember(p.Read, p.Answer)
				rc.names.learn(p.Answer)
			}
		}
	}
	if err := rc.save(ctx, sel, fresh, byKey, identities); err != nil {
		return err
	}
	if err := rc.guardTypes(ctx); err != nil {
		return err
	}
	if stopped != nil && !errors.Is(stopped, errReadsDone) {
		return stopped
	}
	return nil
}

// runSeq is the plan's run_seq (§5 Selection), the number that rotates a run's family start: 0 for the first run of an
// ontology, which has stored no measure yet, so every catalogue is read from its first family on, wherever the asked day
// falls; the asked day after, which moves with each daily load. The sample company is always asked at its anchor, and
// its later runs go on where the first stopped through the keys never measured, which come before the measured ones.
// The plan's own counter of an ontology's runs is not stored.
func runSeq(stored int, asked findings.Day) int {
	if stored == 0 {
		return 0
	}
	return int(asked)
}

// maxSegmentKeys bounds the values, segmented windows and source counts a run reads of those its keys plan, the
// segments of the totals that show a change among them. The plan's "at most 200 measures" a run (§5, §12) is the catalogue's
// selection; a segment's key is not in the catalogue (the values that name it are known only after the catalogue's
// reads, and §5's refuters read ad-hoc keys compiled by `measures{keys}`), and the plan's own bound for them is "at
// most 10 segment trends" of the top 5 groups over 5 windows, up to 250 reads a run: 200 keys (8 trends of 25) stay
// within it, and a run's 400 within §12's 2,000 Helix requests a call. The plan's engine read gives a trend one fold a
// window (5 reads); the engine plans one key a group and a window (25). segmentReserve of the 200 are kept for the keys
// of totals that did not move.
const (
	maxSegmentKeys = 200
	segmentReserve = maxSegmentKeys / 4
)

// segments plans and reads the measures the engine's catalogue does not name: the segmented windows
// (segment_trend) and the segmented volume series (long_trend, a value's share of the total) of what the run
// measured, which depend on the values a load holds, and the counts of what each source states (the denominators of
// the planned source gaps). They are added to the run's selection and saved with it. At most
// ontologyagent.MaxMeasureKeys keys are planned, in as many `measures` reads as keep each within
// ontologyagent.MaxMeasureKeys keys and ontologyagent.MaxReadsBytes bytes, in order; each is a call of the run's
// budget. A refusal or a failed plan leaves that read's keys out, as measures the run could not read; a stale load,
// a paused or busy database ends the run as any read does.
func (rc *runCtx) segments(ctx context.Context, last, fresh map[string]findings.Measure, byKey map[string]findings.Planned, sel *findings.Selection) error {
	// a segment's windows and the values that name it are read on one load, or a finding on the segment is refused as
	// stale: the values come first, then the windows. The values read are those of every prop that has segments to plan
	// (stored values and the type's five windows) and of the type whose total shows a change, whichever load the last
	// measure of either is on, so a run that never stored a segment reads the values the segments of its first reads
	// need. They count inside maxSegmentKeys with the windows: the types behind open findings and the types whose total
	// moved first, the rest the least recently read first, so a catalogue of R such keys reads each within
	// ceil(R / (maxSegmentKeys - segmentReserve)) runs on new loads, and a run leaves the windows at least the reserve.
	moved := findings.MovedWindows(fresh)
	movedTypes := map[string]bool{}
	for pair := range moved {
		ty, _, _ := strings.Cut(pair, "|")
		movedTypes[ty] = true
	}
	openTypes := map[string]bool{}
	for _, p := range rc.plan.Measures {
		if rc.open[p.Identity] {
			for _, ty := range p.Types {
				openTypes[ty] = true
			}
		}
	}
	seen := make(map[string]findings.Measure, len(last)+len(fresh))
	maps.Copy(seen, last)
	maps.Copy(seen, fresh)
	segmentable := map[string]bool{}
	segmentWindows, _ := findings.SegmentKeys(seen)
	for _, w := range segmentWindows {
		if seg, ok := findings.ParseSegmented(w); ok {
			if of := findings.KeyParts(seg.Of); len(of) > 1 {
				segmentable["values|"+of[1]+"|"+seg.Prop] = true
			}
		}
	}
	for key := range last {
		if seg, ok := findings.ParseSegmented(key); ok && rc.open[findings.SegmentGroup(key)] {
			if of := findings.KeyParts(seg.Of); len(of) > 1 {
				openTypes[of[1]] = true
			}
		}
	}
	var values []findings.Planned
	for _, p := range rc.plan.Measures {
		parts := findings.KeyParts(p.Key)
		if p.Family != model.FamilyMix || len(parts) != 3 || parts[0] != "values" {
			continue
		}
		if _, usable := fresh[p.Key].Usable(); !usable && (segmentable[p.Key] || movedTypes[parts[1]]) {
			values = append(values, p)
		}
	}
	valuesRank := func(p findings.Planned) int {
		switch ty := findings.KeyParts(p.Key)[1]; {
		case openTypes[ty]:
			return 0
		case movedTypes[ty]:
			return 1
		}
		return 2
	}
	slices.SortStableFunc(values, func(a, b findings.Planned) int {
		return cmp.Or(cmp.Compare(valuesRank(a), valuesRank(b)), cmp.Compare(last[a.Key].State.Rev, last[b.Key].State.Rev))
	})
	values = values[:min(len(values), maxSegmentKeys-segmentReserve)]
	if len(values) > 0 {
		sel.Picked = append(sel.Picked, values...)
		rc.cnt.Selected = len(sel.Picked)
		if err := rc.read(ctx, findings.Batch(values), fresh); err != nil {
			return err
		}
	}
	have := make(map[string]findings.Measure, len(last)+len(fresh))
	maps.Copy(have, last)
	maps.Copy(have, fresh)
	windows, shares := findings.SegmentKeys(have)
	// the windows of a total that moved come first, so a key limit cuts the others
	var movedFirst, others []string
	for _, w := range windows {
		if movedSegment(w, moved) {
			movedFirst = append(movedFirst, w)
		} else {
			others = append(others, w)
		}
	}
	windows = append(movedFirst, others...)
	history := findings.HistoryKeys(have, rc.plan.Measures)
	keys := slices.Concat(findings.StatedKeys(rc.plan.Measures), history, shares, windows)
	if len(keys) == 0 {
		return nil
	}
	keys = keys[:min(len(keys), ontologyagent.MaxMeasureKeys)]
	maps.DeleteFunc(rc.adhocKeys, func(k string, _ bool) bool {
		p := findings.KeyParts(k)
		return p[0] == "segmented" || p[0] == "stated" || p[0] == "series" && p[3] != string(findings.GrainMonth)
	})
	for _, k := range keys {
		rc.adhocKeys[k] = true
	}
	// a read is `[{"measures":{"keys":[` and `]}}]` around the keys, each quoted and followed by a comma
	var batches [][]string
	const empty = len(`[{"measures":{"keys":[]}}]`)
	size := empty
	for _, k := range keys {
		quoted, err := json.Marshal(k)
		if err != nil {
			return err
		}
		if n := len(batches); n == 0 || len(batches[n-1]) == ontologyagent.MaxMeasureKeys || size+len(quoted)+1 > ontologyagent.MaxReadsBytes {
			batches = append(batches, nil)
			size = empty
		}
		batches[len(batches)-1] = append(batches[len(batches)-1], k)
		size += len(quoted) + 1
	}
	wanted := make(map[string]bool, len(keys))
	for _, k := range keys {
		wanted[k] = true
	}
	var planned, series, quarters []findings.Planned
	for _, batch := range batches {
		item, err := ontologyagent.NewReads(ontologyagent.MeasuresRead{Keys: batch})
		if err != nil {
			return err
		}
		raw, err := json.Marshal(item)
		if err != nil {
			return err
		}
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return err
		}
		reply, err := rc.rd.Read(ctx, items[:1])
		var re *ReadError
		switch {
		case errors.Is(err, ErrStale):
			return ErrStale
		case errors.As(err, &re) && (re.Why == ReadPaused || re.Why == ReadBusy):
			return rc.stopFor(err)
		case err != nil || reply.Overlapped:
			continue
		}
		answered, ok := reply.Outcomes[0].(findings.Answered)
		if !ok {
			continue
		}
		plan, err := findings.ParsePlan(answered.Answer)
		if err != nil {
			continue
		}
		for _, p := range plan.Measures {
			if !wanted[p.Key] || p.Family != model.FamilySegmentTrend && p.Family != model.FamilySourceGap && p.Family != model.FamilyLongTrend {
				continue
			}
			// a volume series read at the coarser grain that shows where its history starts
			if p.Family == model.FamilyLongTrend {
				if findings.KeyParts(p.Key)[0] == "series" {
					quarters = append(quarters, p)
					byKey[p.Key] = p
					rc.adhocShapes[shapeOf(p.Read())] = true
				}
				continue
			}
			// the engine files every segmented key under segment_trend; a segment of a series is a long trend's share
			if seg, ok := findings.ParseSegmented(p.Key); ok && strings.HasPrefix(seg.Of, "series|") {
				p.Family = model.FamilyLongTrend
				series = append(series, p)
			} else {
				planned = append(planned, p)
			}
			byKey[p.Key] = p
			rc.adhocShapes[shapeOf(p.Read())] = true
		}
	}
	// the segments of moved totals are read every load, and the others keep a reserve of the limit and are interleaved
	// with them (three to one) so a run ended early by the request allowance has read some of each: the totals that show
	// a change never starve the keys the next runs reach
	planned = segmentOrder(planned, last, rc.open, rc.state, moved)
	var ofMoved, ofRest []findings.Planned
	for _, p := range planned {
		if movedSegment(p.Key, moved) {
			ofMoved = append(ofMoved, p)
		} else {
			ofRest = append(ofRest, p)
		}
	}
	room := maxSegmentKeys - len(values)
	ofMoved = ofMoved[:min(len(ofMoved), room-min(len(ofRest), segmentReserve))]
	ofRest = ofRest[:min(len(ofRest), room-len(ofMoved))]
	planned = planned[:0:0]
	for len(ofMoved)+len(ofRest) > 0 {
		n := min(len(ofMoved), 3)
		planned = append(planned, ofMoved[:n]...)
		ofMoved = ofMoved[n:]
		if len(ofRest) > 0 {
			planned, ofRest = append(planned, ofRest[0]), ofRest[1:]
		}
	}
	// a share is read again only on a new load state or when its series' newest bucket moved (as a series is), and at
	// most MaxSegmentSeries a run, the keys never measured first
	var reads []findings.Planned
	for _, p := range segmentOrder(series, last, rc.open, rc.state, moved) {
		seg, _ := findings.ParseSegmented(p.Key)
		if old, ok := last[p.Key]; ok && old.State == rc.state && !findings.BucketRollover(findings.Grain(findings.KeyParts(seg.Of)[3]), old.AskedOn, rc.asked, rc.ont) {
			fresh[p.Key] = old
			continue
		}
		if len(reads) < findings.MaxSegmentSeries {
			reads = append(reads, p)
		}
	}
	planned = append(planned, reads...)
	// a quarterly series is read again on a new load state or when its newest bucket moved, as a monthly one is
	for _, p := range quarters {
		if old, ok := last[p.Key]; ok && old.State == rc.state && !findings.BucketRollover(findings.GrainQuarter, old.AskedOn, rc.asked, rc.ont) {
			fresh[p.Key] = old
			continue
		}
		planned = append(planned, p)
	}
	if len(planned) == 0 {
		return nil
	}
	sel.Picked = append(sel.Picked, planned...)
	rc.cnt.Selected = len(sel.Picked)
	return rc.read(ctx, findings.Batch(planned), fresh)
}

// dateValues reads the days each date prop of a series holds its rows on, as the `values|T|P` measure the bulk-date
// guard reads. The engine plans `values` of text props only, so this is the same count grouped by the date that a
// hunt reads for its columns (dayCountsQuery). A column read on this load state is not read again; one that could
// not be read is a skip, and its series are then tested without the guard's days only if the detector finds none.
func (rc *runCtx) dateValues(ctx context.Context, last, fresh map[string]findings.Measure, sel *findings.Selection) error {
	var planned []findings.Planned
	seen := map[string]bool{}
	for _, series := range slices.Sorted(maps.Keys(fresh)) {
		m := fresh[series]
		parts := findings.KeyParts(series)
		if m.Family != model.FamilyLongTrend || parts[0] != "series" || len(parts) < 3 {
			continue
		}
		key := "values|" + parts[1] + "|" + parts[2]
		if seen[key] {
			continue
		}
		seen[key] = true
		rc.adhocKeys[key] = true
		if old, ok := last[key]; ok && old.State == rc.state {
			fresh[key] = old
			rc.adhocShapes[shapeOf(old.Read)] = true
			continue
		}
		query := jsonOf(dayCountsQuery(parts[1], parts[2]))
		pl := findings.Planned{Key: key, Identity: findings.IdentityOf(key), Family: model.FamilyLongTrend, Types: m.Types, Query: query, Terminal: findings.TerminalStore}
		sum := sha256.Sum256([]byte(shapeOf(pl.Read())))
		pl.Basis = hex.EncodeToString(sum[:])
		rc.adhocShapes[shapeOf(pl.Read())] = true
		planned = append(planned, pl)
	}
	if len(planned) == 0 {
		return nil
	}
	sel.Picked = append(sel.Picked, planned...)
	rc.cnt.Selected = len(sel.Picked)
	return rc.read(ctx, findings.Batch(planned), fresh)
}

// movedSegment says a segmented window key is a segment of a total window in moved.
func movedSegment(key string, moved map[string]bool) bool {
	seg, ok := findings.ParseSegmented(key)
	if !ok {
		return false
	}
	parts := findings.KeyParts(seg.Of)
	return len(parts) == 4 && parts[0] == "window" && moved[parts[1]+"|"+parts[2]]
}

// segmentOrder puts the measures a run reads first: the counts the source gaps are read against, the segments of
// the windows whose total shows a change (a change is retargeted to its segment only when both are read on one load,
// whatever load their last measure is on), the windows behind open findings (a finding on a key no run measures goes
// stale), those no run has measured, those measured on an older load state, then the rest, each part in its order:
// the same first keys every run would never reach the others.
func segmentOrder(planned []findings.Planned, last map[string]findings.Measure, open map[string]bool, state findings.LoadState, moved map[string]bool) []findings.Planned {
	rank := func(p findings.Planned) int {
		m, measured := last[p.Key]
		switch {
		case p.Family == model.FamilySourceGap:
			return 0
		case movedSegment(p.Key, moved):
			return 1
		case open[p.Identity] || open[findings.SegmentGroup(p.Key)]:
			return 2
		case !measured:
			return 3
		case m.State != state:
			return 4
		}
		return 5
	}
	out := slices.Clone(planned)
	slices.SortStableFunc(out, func(a, b findings.Planned) int { return rank(a) - rank(b) })
	return out
}

// loadPlan reads the catalogue (`measures`) once a run, with the day each table source last synced, and
// the types the load left unchecked.
func (rc *runCtx) loadPlan(ctx context.Context) error {
	r := rc.r
	if rc.planRead != nil {
		return nil
	}
	syncs, err := rc.loadSyncs(ctx)
	if err != nil {
		return err
	}
	rc.syncs = syncs
	syncDays := make(map[string]string, len(syncs))
	for src, d := range syncs {
		syncDays[src] = d.String()
	}
	item, err := ontologyagent.NewReads(ontologyagent.MeasuresRead{Syncs: syncDays})
	if err != nil {
		return err
	}
	raw, err := json.Marshal(item)
	if err != nil {
		return err
	}
	var planItems []json.RawMessage
	if err := json.Unmarshal(raw, &planItems); err != nil {
		return err
	}
	planItem := planItems[0]
	reply, err := rc.rd.Read(ctx, []json.RawMessage{planItem})
	if err != nil {
		return rc.stopFor(err)
	}
	planned, ok := reply.Outcomes[0].(findings.Answered)
	switch {
	case reply.Overlapped:
		return ErrStale
	case !ok:
		return fmt.Errorf("the engine could not plan the measures: %v", reply.Outcomes[0])
	}
	if rc.plan, err = findings.ParsePlan(planned.Answer); err != nil {
		return err
	}
	rc.planRead, rc.planAnswer = planItem, planned.Answer
	rc.remember(planItem, planned.Answer)
	rc.cov.LeftOut = rc.plan.LeftOut
	rc.cnt.Planned = len(rc.plan.Measures)
	rc.unchecked = map[string]bool{}
	if types, err := r.db.FoundryLoadUnchecked(ctx, rc.state.LoadID); err != nil {
		return fmt.Errorf("read the types the load left unchecked: %w", err)
	} else {
		for _, t := range types {
			rc.unchecked[t] = true
		}
	}
	return nil
}

// errReadsDone ends the batches without ending the run: what could not be read is skipped.
var errReadsDone = errors.New("reads done")

// stopFor is the end of a run a failed call makes: ErrStale as it is, a starting or paused
// database a pause, a boost a deferral, anything else a retry.
func (rc *runCtx) stopFor(err error) error {
	var re *ReadError
	switch {
	case errors.Is(err, ErrStale):
		return ErrStale
	case !errors.As(err, &re):
		return err
	}
	switch re.Why {
	case ReadPaused:
		return &stopErr{model.FoundryFindingsPaused, retryPaused, "the database is starting or its queries are paused"}
	case ReadBusy:
		return &stopErr{model.FoundryFindingsDeferred, retryDeferred, "people are using the database"}
	case ReadThrottled, ReadContended:
		return &stopErr{model.FoundryFindingsDeferred, retryThrottled, "the database's background reads were refused: " + string(re.Why)}
	case ReadBudget:
		return &stopErr{model.FoundryFindingsDeferred, retryPaused, "the workspace's background Helix requests for today are spent"}
	}
	return err
}

// remember records a code-made read's answer, which the gate checks a detector's evidence against.
func (rc *runCtx) remember(read, answer json.RawMessage) {
	if k, err := findings.ReadKey(read); err == nil {
		rc.answers[k] = answer
	}
}

// read sends the batches, adding what they measured to fresh. It returns the error that ended the
// run (a pause, a deferral, a stale load), errReadsDone once reads stopped for want of budget or
// after repeated refusals, or nil when every batch was read or skipped for its own reason.
func (rc *runCtx) read(ctx context.Context, batches [][]findings.Planned, fresh map[string]findings.Measure) error {
	refused := 0
	for i, batch := range batches {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := rc.readBatch(ctx, batch, fresh)
		var re *ReadError
		switch {
		case err == nil:
			refused = 0
			continue
		case errors.Is(err, ErrStale):
			return ErrStale
		case errors.As(err, &re) && (re.Why == ReadPaused || re.Why == ReadBusy):
			rc.skipRest(batches[i:], re.Why)
			return rc.stopFor(err)
		case errors.As(err, &re) && re.Why == ReadBudget && rc.rd.Spent():
			rc.skipRest(batches[i:], re.Why)
			return errReadsDone
		case errors.As(err, &re):
			rc.incomplete = rc.incomplete || re.Why == ReadThrottled || re.Why == ReadContended
			rc.skipBatch(batch, re.Why)
			if refused++; refused >= 2 {
				rc.skipRest(batches[i+1:], re.Why)
				return errReadsDone
			}
		default:
			return err
		}
	}
	return nil
}

func (rc *runCtx) skipBatch(batch []findings.Planned, why ReadFailure) {
	for _, p := range batch {
		rc.cov.skip(p, skipOf(why))
	}
}

func (rc *runCtx) skipRest(batches [][]findings.Planned, why ReadFailure) {
	for _, b := range batches {
		rc.skipBatch(b, why)
	}
}

// skipOf is the coverage skip a failed call is.
func skipOf(why ReadFailure) model.FindingSkip {
	switch why {
	case ReadBusy:
		return model.SkipBusy{}
	case ReadThrottled:
		return model.SkipThrottled{}
	case ReadContended:
		return model.SkipContended{}
	case ReadBudget:
		return model.SkipBudget{}
	}
	return model.SkipFailed{ReadCode: string(why)}
}

// readBatch reads one batch. A call too large or too slow is read again as two halves, down to one
// read, which is then a budget skip.
func (rc *runCtx) readBatch(ctx context.Context, batch []findings.Planned, fresh map[string]findings.Measure) error {
	// each planned measure is one read, a cohort's several, in order
	var items []json.RawMessage
	for _, p := range batch {
		items = append(items, p.Reads()...)
	}
	reply, err := rc.rd.Read(ctx, items)
	var re *ReadError
	if errors.As(err, &re) && re.Why == ReadBudget && len(batch) > 1 && !rc.rd.Spent() {
		half := len(batch) / 2
		if err := rc.readBatch(ctx, batch[:half], fresh); err != nil {
			return err
		}
		return rc.readBatch(ctx, batch[half:], fresh)
	}
	if err != nil {
		return err
	}
	next := 0
	for _, p := range batch {
		n := len(p.Reads())
		outcomes, requests := reply.Outcomes[next:next+n], reply.Requests[next:next+n]
		next += n
		if reply.Overlapped {
			rc.cov.skip(p, model.SkipOverlapped{})
			continue
		}
		m, err := findings.NewMeasureOf(p, outcomes, reply.Stamp, requests)
		if err != nil {
			return err
		}
		switch o := m.Outcome.(type) {
		case findings.Failed:
			rc.cov.skip(p, o.Skip())
		case findings.Answered:
			rc.cnt.Answered++
			measuresTotal.Inc()
		}
		fresh[p.Key] = m
	}
	return nil
}

// save stores the run's measures and the history points they add, and reads the series back for
// the notebook's tests.
func (rc *runCtx) save(ctx context.Context, sel findings.Selection, fresh map[string]findings.Measure, byKey map[string]findings.Planned, identities []string) error {
	r := rc.r
	planned := maps.Clone(rc.adhocKeys)
	if planned == nil {
		planned = map[string]bool{}
	}
	for k := range byKey {
		planned[k] = true
	}
	keys := slices.Sorted(maps.Keys(planned))
	var rows []model.FoundryFindingsMeasure
	for _, p := range sel.Picked {
		m, ok := fresh[p.Key]
		if !ok {
			continue
		}
		row, err := toRow(m, rc.now)
		if err != nil {
			return err
		}
		rows = append(rows, row)
	}
	hyps, err := r.db.ListFoundryFindingHypotheses(ctx, rc.ont, "watching")
	if err != nil {
		return fmt.Errorf("list the notebook: %w", err)
	}
	splits := map[string][]findings.Day{}
	for _, h := range hyps {
		if h.SeriesID != "" {
			splits[h.SeriesID] = append(splits[h.SeriesID], findings.DayOf(h.RegisteredPoint))
		}
	}
	samples := samplesOf(rc.cur, rc.plan, rc.goals, rc.open, rc.asked)
	for i, s := range samples {
		samples[i].Splits = splits[findings.SeriesID(s.Identity, s.Point)]
	}
	// Samples of keys read on an earlier day add nothing today: a measure that was not read is no point.
	samples = slices.DeleteFunc(samples, func(s store.FoundryFindingSeriesSample) bool {
		k := s.Identity
		for _, p := range sel.Picked {
			if p.Identity == k {
				return false
			}
		}
		return true
	})
	results, err := r.db.SaveFoundryFindingMeasures(ctx, store.FoundryFindingMeasuresSave{
		WorkerID: r.workerID, RunID: rc.run.ID, Measures: rows, Planned: keys, PlannedIdentities: identities, Series: samples, AsOf: rc.asked,
	})
	if err != nil {
		return rc.mapStale(err)
	}
	rc.seriesReset = map[string]bool{}
	for _, res := range results {
		if res.Recorded == findings.Reset {
			rc.seriesReset[res.SeriesID] = true
		}
	}
	rc.cnt.Skipped = 0
	for _, n := range rc.cov.SkipCounts {
		rc.cnt.Skipped += n
	}
	return rc.loadHistories(ctx)
}

// mapStale is ErrStale for the store's: the run's lease was taken or the load is no longer current.
func (rc *runCtx) mapStale(err error) error {
	if errors.Is(err, store.ErrStale) {
		return ErrStale
	}
	return err
}

// loadHistories reads the ontology's series for the goals' projections and the history tests.
func (rc *runCtx) loadHistories(ctx context.Context) error {
	rows, err := rc.r.db.ListFoundryFindingSeries(ctx, rc.ont)
	if err != nil {
		return fmt.Errorf("list the series: %w", err)
	}
	rc.series = rows
	rc.histories = map[string]findings.History{}
	for _, row := range rows {
		h, err := findings.Decode(row.Points)
		if err != nil {
			return fmt.Errorf("series %s: %w", row.ID, err)
		}
		rc.histories[row.ID] = h
	}
	return nil
}

// loadSyncs are the days each table source of the load last synced, from the snapshots the load pinned.
func (rc *runCtx) loadSyncs(ctx context.Context) (map[string]findings.Day, error) {
	sources, err := rc.r.db.ListFoundryLoadSources(ctx, []string{rc.state.LoadID})
	if err != nil {
		return nil, fmt.Errorf("list the load's sources: %w", err)
	}
	out := map[string]findings.Day{}
	for _, s := range sources[rc.state.LoadID] {
		if s.SyncedAt.IsZero() {
			continue
		}
		id := ontologyagent.TableSourceID(s.ConnectorID, s.Table)
		if d := findings.DayOf(s.SyncedAt); d > out[id] {
			out[id] = d
		}
	}
	return out, nil
}

// pickGrains keeps one grain of each series identity: Month first; Year once the stored month
// answer's "before" bucket holds at least NMin; Quarter when its median month bucket is under 5.
// Identities with one planned grain are as planned.
func pickGrains(planned []findings.Planned, last map[string]findings.Measure) []findings.Planned {
	byIdentity := map[string][]findings.Planned{}
	for _, p := range planned {
		if findings.KeyParts(p.Key)[0] == "series" {
			byIdentity[p.Identity] = append(byIdentity[p.Identity], p)
		}
	}
	chosen := map[string]string{}
	for ident, ps := range byIdentity {
		if len(ps) < 2 {
			continue
		}
		grain := findings.GrainMonth
		for _, p := range ps {
			if findings.KeyParts(p.Key)[3] != string(findings.GrainMonth) {
				continue
			}
			if m, ok := last[p.Key]; ok {
				if a, ok := m.Usable(); ok {
					before, median := monthShape(a)
					grain = findings.ChooseGrain(before, median)
				}
			}
		}
		for _, p := range ps {
			if findings.KeyParts(p.Key)[3] == string(grain) {
				chosen[ident] = p.Key
			}
		}
	}
	return slices.DeleteFunc(slices.Clone(planned), func(p findings.Planned) bool {
		k, ok := chosen[p.Identity]
		return ok && p.Key != k && findings.KeyParts(p.Key)[0] == "series"
	})
}

// monthShape is a monthly series answer's "before" bucket and the median of its month buckets.
func monthShape(a findings.Answered) (before uint64, median float64) {
	g, err := a.Groups()
	if err != nil {
		return 0, 100
	}
	var counts []float64
	for _, grp := range g.Groups {
		if grp.Key == "before" {
			before = grp.Count
			continue
		}
		if _, ok := findings.ParseBucket(grp.Key); ok {
			counts = append(counts, float64(grp.Count))
		}
	}
	if len(counts) == 0 {
		return before, 100
	}
	sort.Float64s(counts)
	return before, counts[len(counts)/2]
}

// recheckRoom is how many more items a recheck run may read for the ontology today: its allowance less the
// requests of the day's recheck runs, which the store counts across replicas (an item is at least a request).
func (r *runner) recheckRoom(ctx context.Context, ontologyID string, now time.Time) (int, error) {
	used, err := r.db.FoundryFindingRecheckRequestsSince(ctx, ontologyID, now.UTC().Truncate(24*time.Hour))
	if err != nil {
		return 0, fmt.Errorf("count the day's recheck requests: %w", err)
	}
	return max(recheckItemsPerDay-int(min(used, recheckItemsPerDay)), 0), nil
}

// measuresBehindFindings are the shapes of the measures the open detector findings under re-check rest on.
func (rc *runCtx) measuresBehindFindings() map[string]bool {
	out := map[string]bool{}
	for _, f := range rc.toCheck {
		if f.Origin != model.OriginDetector || f.Family == model.FamilyHunt || f.Proof == nil || f.Proof.ExpiredAt != nil {
			continue
		}
		proof, err := findings.ParseProof(f.Proof.JSON)
		if err != nil {
			continue
		}
		for _, ev := range proof.Evidence {
			if _, live := ev.At.(findings.AtLive); live && measureEvidence.MatchString(string(ev.ID)) {
				out[shapeOf(ev.Read)] = true
			}
		}
	}
	return out
}

// recordBuckets stores the complete buckets of the long series this run measured as the points of a series of their own
// (one point a bucket, on the day it starts), only those newer than the last one stored: a recent departure registered
// from them is confirmed by buckets that completed after it. The histories are read again for the notebook.
func (rc *runCtx) recordBuckets(ctx context.Context, buckets []findings.BucketSeries) error {
	if len(buckets) == 0 {
		return nil
	}
	ids := make([]string, len(buckets))
	for i, b := range buckets {
		ids[i] = findings.SeriesID(b.Identity, b.Point)
	}
	rows, err := rc.r.db.ListFoundryFindingSeries(ctx, rc.ont, ids...)
	if err != nil {
		return fmt.Errorf("list the bucket series: %w", err)
	}
	lastDay := map[string]findings.Day{}
	for _, row := range rows {
		h, err := findings.Decode(row.Points)
		if err != nil {
			return fmt.Errorf("series %s: %w", row.ID, err)
		}
		if p, ok := h.Last(); ok {
			lastDay[row.ID] = p.Day
		}
	}
	hyps, err := rc.r.db.ListFoundryFindingHypotheses(ctx, rc.ont, "watching")
	if err != nil {
		return fmt.Errorf("list the notebook: %w", err)
	}
	var samples []store.FoundryFindingSeriesSample
	for i, b := range buckets {
		var fresh []findings.Sample
		for _, p := range b.Points {
			if last, have := lastDay[ids[i]]; !have || p.Day > last {
				fresh = append(fresh, findings.Sample{Day: p.Day, Value: p.Mean, Load: b.Load, Basis: b.Basis, TimeDep: true})
			}
		}
		if len(fresh) == 0 {
			continue
		}
		rank := uint8(rankRest)
		if rc.open[b.Identity] {
			rank = rankOpen
		}
		s := store.FoundryFindingSeriesSample{Identity: b.Identity, Point: b.Point, Family: b.Family, Unit: unitNumber, KeepRank: rank, Sample: fresh[0], More: fresh[1:]}
		for _, h := range hyps {
			if h.SeriesID == ids[i] {
				s.Splits = append(s.Splits, findings.DayOf(h.RegisteredPoint))
			}
		}
		samples = append(samples, s)
	}
	if len(samples) == 0 {
		return nil
	}
	results, err := rc.r.db.AppendFoundryFindingSeries(ctx, rc.r.workerID, rc.run.ID, samples, rc.asked)
	if err != nil {
		return rc.mapStale(err)
	}
	if rc.seriesReset == nil {
		rc.seriesReset = map[string]bool{}
	}
	for _, res := range results {
		if res.Recorded == findings.Reset {
			rc.seriesReset[res.SeriesID] = true
		}
	}
	return rc.loadHistories(ctx)
}
