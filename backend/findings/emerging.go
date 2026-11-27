package findings

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// DatedProp is the day-precise date prop of a type that a `Watch` hypothesis' reads are limited by.
type DatedProp struct{ Type, Prop string }

// Restriction says a candidate's reads count only records dated after Since.
type Restriction struct {
	Dated DatedProp
	Since Day
}

// Restrict limits a query read to records of Dated.Type dated after since: a `where Dated.Prop > since` at every
// position of that type, so the past cannot hold the claim again.
func Restrict(read json.RawMessage, dated DatedProp, since Day) (json.RawMessage, error) {
	var item map[string]json.RawMessage
	if err := json.Unmarshal(read, &item); err != nil || len(item) != 1 || item["query"] == nil {
		return nil, errors.New("only a query read can be restricted")
	}
	q, err := parseQuery(item["query"])
	if err != nil {
		return nil, err
	}
	raw := item["query"]
	found := false
	add := func(step int) error {
		var err error
		raw, err = editWhere(raw, CondAt{Step: step}, func(w []map[string]json.RawMessage) ([]map[string]json.RawMessage, error) {
			return append(w, map[string]json.RawMessage{"prop": mustJSON(dated.Prop), "op": mustJSON(">"), "value": mustJSON(since.String())}), nil
		})
		found = true
		return err
	}
	if q.Start.Type == dated.Type {
		if err := add(-1); err != nil {
			return nil, err
		}
	}
	for i, st := range q.Steps {
		if st.To == dated.Type {
			if err := add(i); err != nil {
				return nil, err
			}
		}
	}
	if !found {
		return nil, fmt.Errorf("the read does not reach %s", dated.Type)
	}
	return json.Marshal(map[string]json.RawMessage{"query": raw})
}

// VerifyRestricted checks a read carries Restrict's condition at every position of Dated.Type, and reaches one.
func VerifyRestricted(read json.RawMessage, dated DatedProp, since Day) error {
	var item map[string]json.RawMessage
	if err := json.Unmarshal(read, &item); err != nil || len(item) != 1 || item["query"] == nil {
		return errors.New("a watch rests on query reads")
	}
	q, err := parseQuery(item["query"])
	if err != nil {
		return err
	}
	has := func(w []tCondition) bool {
		for _, c := range w {
			var v string
			if c.Prop == dated.Prop && c.Op == ">" && json.Unmarshal(c.Value, &v) == nil && v == since.String() {
				return true
			}
		}
		return false
	}
	reached := false
	if q.Start.Type == dated.Type {
		reached = true
		if !has(q.Start.Where) {
			return fmt.Errorf("the read is not limited to %s.%s after %s", dated.Type, dated.Prop, since)
		}
	}
	for _, st := range q.Steps {
		if st.To == dated.Type {
			reached = true
			if !has(st.Where) {
				return fmt.Errorf("the read is not limited to %s.%s after %s", dated.Type, dated.Prop, since)
			}
		}
	}
	if !reached {
		return fmt.Errorf("the read does not reach %s", dated.Type)
	}
	return nil
}

// WatchSpec is an agent hypothesis: reads whose claims should hold on records dated after registration.
type WatchSpec struct {
	Reads    []json.RawMessage
	Dated    DatedProp
	Claims   []Named[Claim]
	Template TemplateID
	Slots    map[string]Slot
}

// Marshal is the spec's JSON, a model.WatchTest's Spec.
func (w WatchSpec) Marshal() (model.WatchTest, error) {
	claims := make([]obj, len(w.Claims))
	for i, c := range w.Claims {
		claims[i] = obj{"id": c.ID, "claim": encClaim(c.V)}
	}
	raw, err := json.Marshal(obj{"reads": w.Reads, "dated": obj{"type": w.Dated.Type, "prop": w.Dated.Prop}, "claims": claims,
		"text": encRendered(Rendered{Template: w.Template, Slots: w.Slots})})
	return model.WatchTest{Spec: raw}, err
}

// ParseWatch reads a stored spec without trust.
func ParseWatch(t model.WatchTest) (WatchSpec, error) {
	var m struct {
		Reads  []json.RawMessage `json:"reads"`
		Dated  DatedProp         `json:"dated"`
		Claims []struct {
			ID    ClaimID         `json:"id"`
			Claim json.RawMessage `json:"claim"`
		} `json:"claims"`
		Text json.RawMessage `json:"text"`
	}
	if err := json.Unmarshal(t.Spec, &m); err != nil {
		return WatchSpec{}, fmt.Errorf("watch: %w", err)
	}
	w := WatchSpec{Reads: m.Reads, Dated: m.Dated}
	for _, c := range m.Claims {
		cl, err := decClaim(c.Claim)
		if err != nil {
			return WatchSpec{}, fmt.Errorf("watch claim %s: %w", c.ID, err)
		}
		w.Claims = append(w.Claims, Named[Claim]{c.ID, cl})
	}
	text, err := decRendered(m.Text)
	if err != nil {
		return WatchSpec{}, err
	}
	w.Template, w.Slots = text.Template, text.Slots
	if w.Dated.Type == "" || w.Dated.Prop == "" || len(w.Reads) == 0 || len(w.Claims) == 0 {
		return WatchSpec{}, errors.New("a watch has reads, a dated prop and claims")
	}
	return w, nil
}

// WatchCandidate makes the emerging candidate of a Watch that promoted: its claims over the evidence of its latest
// held look, whose reads must carry the date restriction (the gate checks it).
func WatchCandidate(h Hypothesis, spec WatchSpec, evidence []Evidence, family model.FindingFamily, loads uint16) (Candidate, error) {
	ids := make([]ClaimID, len(spec.Claims))
	for i, c := range spec.Claims {
		ids[i] = c.ID
	}
	lens := ""
	switch o := h.Origin.(type) {
	case HypLens:
		lens = o.Lens
	case HypHunter:
		lens = "hunter"
	default:
		return Candidate{}, errors.New("a watch comes from a lens or a hunter")
	}
	c := Candidate{
		Origin: FromAgent{Lens: lens}, Family: family, Tab: FamilyTab(family),
		Signals: []SignalID{SignalID(h.Fingerprint)}, Body: Emerging{Claims: ids, Since: h.Registered.Point, Loads: loads},
		Proof:    Proof{Evidence: evidence, Claims: spec.Claims, Text: Rendered{Template: spec.Template, Slots: spec.Slots}},
		Restrict: &Restriction{Dated: spec.Dated, Since: h.Registered.Point}, Dir: model.DirUp, NewPoints: int(loads),
	}
	if h.GoalID != nil {
		c.Goal = *h.GoalID
	}
	return c, nil
}

// PromoteIn is what promoting a series hypothesis needs.
type PromoteIn struct {
	Hyp      Hypothesis
	SeriesID string
	// Point is the stored series' point (a mix group's, a long series' buckets), which its name says.
	Point   string
	History History
	// Measure is the live replay of the measure behind the series, which the finding's context holds.
	Measure Measure
	Names   Names
	Run     Run
}

// Promote makes the emerging candidate of a series hypothesis that held out of sample: a History evidence
// of the stored points, a live replay of the measure behind it, and a Trend claim whose points are only those
// after registration, at the promotion level. It goes through the same gate as any candidate.
func Promote(in PromoteIn) (Candidate, error) {
	h := in.Hyp
	pts := in.History.Points()
	if len(pts) == 0 {
		return Candidate{}, errors.New("no history to promote on")
	}
	hev, err := NewHistoryEvidence("h1", in.SeriesID, in.History, pts[0].Day, pts[len(pts)-1].Day)
	if err != nil {
		return Candidate{}, err
	}
	mev, err := NewEvidence("m1", in.Measure.Read, AtLive{in.Measure.Stamp()}, mustAnswer(in.Measure).Answer)
	if err != nil {
		return Candidate{}, err
	}
	since := h.Registered.Point
	th := Thresholds{Strength: Opens{}, M: 1}
	series := FromHistory{E: hev.ID}
	count := HistStat{E: hev.ID, Since: &since, Stat: HSCount}
	var test TrendTest
	var dir model.FindingDir
	switch t := h.Test.(type) {
	case model.SeriesTrend:
		test, dir = KendallTest{}, t.Dir
	case model.SeriesShift:
		test, dir = Shift{Before: t.Before}, t.Dir
	default:
		return Candidate{}, fmt.Errorf("%T is no series test", h.Test)
	}
	floor := "emerging.min"
	if s, ok := h.Test.(model.SeriesShift); ok && s.Buckets {
		floor = "emerging.buckets"
	}
	claims := []Named[Claim]{
		{"c1", MinSupport{N: count, AtLeast: th.C(floor)}},
		{"c2", Trend{Series: series, Test: test, Dir: dir, Alpha: th.C("alpha_checkpoint"), Since: &since}},
	}
	ev := []Evidence{hev, mev}
	e := newEnv(ev)
	for _, c := range claims {
		if r, err := e.eval(c.V); err != nil || !r.Holds {
			return Candidate{}, fmt.Errorf("claim %s does not hold: %v %s", c.ID, err, r.Actual)
		}
	}
	slot := func(o Operand, u Unit) Slot {
		v, _ := e.resolve(o)
		return Slot{Operand: o, Unit: u, V: v}
	}
	slots := map[string]Slot{
		"what":   {Unit: UnitName{Kind: NameSeries, Name: seriesLabel(in.Measure, in.Point, in.Names)}},
		"points": slot(count, UnitCount{Bare: true}),
		"since":  slot(HistStat{E: hev.ID, Since: &since, Stat: HSFirst}, UnitDate{}),
	}
	tpl := TemplateID("emerging.trend")
	var magnitude float64
	mean := HistStat{E: hev.ID, Since: &since, Stat: HSMean}
	meanBefore := HistStat{E: hev.ID, Since: &since, Stat: HSMeanBefore}
	switch test.(type) {
	case KendallTest:
		slope := HistStat{E: hev.ID, Since: &since, Stat: HSSlopeWeek}
		slots["slope"] = slot(slope, UnitPoints{})
		s, _ := e.num(slope)
		m, _ := e.num(mean)
		magnitude = MagEmerging(s.InexactFloat64() * 30 / 7 / math.Max(math.Abs(m.InexactFloat64()), 1e-9))
	case Shift:
		tpl = "emerging.shift"
		slots["pp"] = slot(Diff{mean, meanBefore}, UnitPoints{})
		if s, ok := h.Test.(model.SeriesShift); ok && s.Buckets {
			// a long series' buckets are counts or sums, not percent points
			tpl = "emerging.departure"
			delete(slots, "pp")
			slots["before"], slots["after"] = slot(meanBefore, UnitNumber{}), slot(mean, UnitNumber{})
		}
		a, _ := e.num(mean)
		b, _ := e.num(meanBefore)
		magnitude = clamp01(math.Abs(a.InexactFloat64()-b.InexactFloat64()) / math.Max(math.Abs(b.InexactFloat64()), 1e-9))
	}
	n, _ := e.num(count)
	var origin Origin = FromDetector{ID: "emerging"}
	switch o := h.Origin.(type) {
	case HypLens:
		origin = FromAgent{Lens: o.Lens}
	case HypHunter:
		origin = FromAgent{Lens: "hunter"}
	}
	c := Candidate{
		Origin: origin, Family: in.Measure.Family, Tab: FamilyTab(in.Measure.Family),
		Signals: []SignalID{SignalID(in.SeriesID)}, Body: Emerging{Claims: []ClaimID{"c1", "c2"}, Since: since, Loads: uint16(n.IntPart()), Dir: dir},
		Proof:   Proof{Evidence: ev, Claims: claims, Text: Rendered{Template: tpl, Slots: slots}},
		Context: []json.RawMessage{in.Measure.Read}, Dir: dir, Magnitude: magnitude, NewPoints: int(n.IntPart()), TimeDep: in.Measure.TimeDep,
	}
	if h.GoalID != nil {
		c.Goal = *h.GoalID
	}
	return c, nil
}

// EmergingCheck re-tests a promoted series hypothesis on all its points after registration: it stays while the
// test holds at twice the promotion level in its direction, else the finding goes stale (NotRefound) and the hypothesis
// is dropped Faded; a series whose basis was reset is NotMeasurable and its hypothesis dropped SeriesReset.
func EmergingCheck(h Hypothesis, hist History, reset bool) (Recheck, *model.HypDropReason) {
	if reset {
		r := model.DropSeriesReset
		return Recheck{Event: Lost{model.StaleNotMeasurable{}}}, &r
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
	faded := model.DropFaded
	lost := Recheck{Event: Lost{model.StaleNotRefound{}}}
	oa, err := NewObservations(after)
	if err != nil {
		return lost, &faded
	}
	limit := 2 * AlphaPromote
	switch t := h.Test.(type) {
	case model.SeriesTrend:
		up := t.Dir == model.DirUp
		p, slope, err := trendLook(oa, up, hist.Points())
		if err == nil && p < limit && slope == map[bool]int{true: 1, false: -1}[up] {
			return Recheck{Event: Seen{Strength: Opens{}}}, nil
		}
	case model.SeriesShift:
		side := Less
		if t.Dir == model.DirUp {
			side = Greater
		}
		bv := make([]float64, len(before))
		for i, o := range before {
			bv[i] = o.V
		}
		if r, err := MannWhitney(oa.Values(), bv, side); err == nil && shiftP(r.P, oa.Len(), hist.Points()) < limit {
			return Recheck{Event: Seen{Strength: Opens{}}}, nil
		}
	}
	return lost, &faded
}

// seriesLabel names a stored series in words from the version's own names (a key's type, prop, link, rule or flag):
// what it measures, never a value of the data.
func seriesLabel(m Measure, point string, names Names) string {
	if names == nil {
		names = PlainNames{}
	}
	p := KeyParts(m.Key)
	at := func(i int) string {
		if i < len(p) {
			return p[i]
		}
		return ""
	}
	ty := names.Name(NameType, "", at(1))
	switch p[0] {
	case "breaks":
		return names.Name(NameRule, at(1), at(2)) + " breaks on " + ty
	case "holds":
		return "flag " + names.Name(NameRule, at(2), at(1)) + " on " + names.Name(NameType, "", at(2))
	case "lacks":
		return ty + " with no " + names.Name(NameLink, at(1), at(2))
	case "newest":
		return "how old the newest " + ty + " is by " + names.Name(NameProp, at(1), at(2))
	case "stated":
		return ty + " stated by " + at(2) + " but not " + at(3)
	case "share":
		return names.Name(NameProp, at(1), at(2)) + " of " + ty + " held by its top " + map[bool]string{true: "five", false: "one"}[point == "top5"]
	case "degree":
		return "how many " + names.Name(NameLink, at(1), at(2)) + " the busiest " + ty + " has"
	case "values":
		return names.Name(NameProp, at(1), at(2)) + " of " + ty + ", its most common values"
	case "series":
		return names.Name(NameProp, at(1), at(2)) + " on " + ty + " by " + at(3)
	case "goal":
		return "a goal's value"
	}
	return m.Identity
}
