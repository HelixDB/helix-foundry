package findings

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Hand-written answers: the shapes of read_result.json for query answers, and the assumed
// 4.36.0 shapes the ledger lists for folds, cohorts and measures.

const (
	testLoad    = "load1"
	testVersion = "v1"
)

var (
	today    = MustDay("2026-10-27")
	oldState = LoadState{LoadID: "load0", Rev: 3}
	newState = LoadState{LoadID: testLoad, Rev: 7}
)

func query(result string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"kind":"query","query_echo":{},"result":%s,"stats":{"matched":1,"patterns":1,"terminal":"store"}}`, result))
}

func countAnswer(n int) json.RawMessage {
	return query(fmt.Sprintf(`{"kind":"count","count":%d}`, n))
}

// groupsAnswer is a group_count of label:count pairs.
func groupsAnswer(total int, pairs ...any) json.RawMessage {
	var gs []string
	for i := 0; i < len(pairs); i += 2 {
		gs = append(gs, fmt.Sprintf(`{"value":%q,"count":%d}`, pairs[i], pairs[i+1]))
	}
	return query(fmt.Sprintf(`{"kind":"group_count","groups":[%s],"total_groups":%d}`, strings.Join(gs, ","), total))
}

func rowsAnswer(total int, rows ...string) json.RawMessage {
	return query(fmt.Sprintf(`{"kind":"rows","rows":[%s],"total":%d}`, strings.Join(rows, ","), total))
}

// foldAnswer is a fold of fns (named as a request names them: count, sum, avg, var_samp, min, max; "mean" is accepted
// for avg); each group is written by foldGroup (`value`, the functions' numbers in fns' order, how many values) and the
// total by foldTotal, and become the engine's shape: groups `{key, results{fn: n}, values, skipped}`.
func foldAnswer(fns string, totalGroups int, total string, groups ...string) json.RawMessage {
	var names []string
	if err := json.Unmarshal([]byte(fns), &names); err != nil {
		panic(err)
	}
	for i, n := range names {
		if n == "mean" {
			names[i] = "avg"
		}
	}
	results := func(vals []*float64) map[string]any {
		out := map[string]any{}
		for i, n := range names {
			if i < len(vals) && vals[i] != nil {
				out[n] = *vals[i]
			} else {
				out[n] = nil
			}
		}
		return out
	}
	var gs []any
	for _, raw := range groups {
		var g struct {
			Value   json.RawMessage `json:"value"`
			Values  []*float64      `json:"values"`
			Count   int             `json:"count"`
			Skipped int             `json:"skipped"`
		}
		if err := json.Unmarshal([]byte(raw), &g); err != nil {
			panic(err)
		}
		out := map[string]any{"key": g.Value, "results": results(g.Values), "values": g.Count}
		if g.Skipped > 0 {
			out["skipped"] = g.Skipped
		}
		gs = append(gs, out)
	}
	var t struct {
		Values  []*float64 `json:"values"`
		Count   int        `json:"count"`
		Skipped int        `json:"skipped"`
	}
	if err := json.Unmarshal([]byte(total), &t); err != nil {
		panic(err)
	}
	tot := map[string]any{"results": results(t.Values), "values": t.Count}
	if t.Skipped > 0 {
		tot["skipped"] = t.Skipped
	}
	if gs == nil {
		gs = []any{}
	}
	raw, err := json.Marshal(map[string]any{"kind": "fold", "groups": gs, "total_groups": totalGroups, "total": tot})
	if err != nil {
		panic(err)
	}
	return query(string(raw))
}

func measure(key string, fam model.FindingFamily, types []string, answer json.RawMessage, st LoadState, asked Day) Measure {
	read := json.RawMessage(fmt.Sprintf(`{"query":{"start":{"type":%q,"where":[],"ids":null,"text":null},"return":{"count":{"distinct_at":null}},"tag":%q}}`, types[0], key))
	return Measure{Key: key, Identity: IdentityOf(key), Family: fam, Types: types, Basis: "b-" + key, Read: read,
		Outcome: Answered{Answer: answer}, State: st, VersionID: testVersion, AskedOn: asked}
}

// detectFixture holds a run's current and baseline measures and builds DetectIn and Run from them.
type detectFixture struct {
	cur, base map[string]Measure
	open      map[string]bool
	goals     []Goal
	ends      map[string]Day
	histories map[string]History
}

func newFixture() *detectFixture {
	return &detectFixture{cur: map[string]Measure{}, base: map[string]Measure{}, open: map[string]bool{}, ends: map[string]Day{}}
}

func (f *detectFixture) add(key string, fam model.FindingFamily, ty string, now, before json.RawMessage) {
	if now != nil {
		f.cur[key] = measure(key, fam, []string{ty}, now, newState, today)
	}
	if before != nil {
		f.base[key] = measure(key, fam, []string{ty}, before, oldState, today.Add(-3))
	}
}

func (f *detectFixture) in() DetectIn {
	plan := Plan{Ends: f.ends, Fills: map[string][]string{}}
	in := DetectIn{Run: f.run(), Plan: plan, Goals: f.goals, Cur: f.cur, Base: f.base, Open: f.open, Changed: map[string]bool{}, Unchecked: map[string]bool{}, Histories: f.histories}
	if len(f.ends) > 0 {
		ends := map[string]string{}
		for t, d := range f.ends {
			ends[t] = d.String()
		}
		in.PlanRead = json.RawMessage(`{"measures":{}}`)
		raw, _ := json.Marshal(map[string]any{"kind": "measures", "measures": []any{}, "ends": ends, "fills": map[string]any{}, "preds": []any{}, "left_out": 0, "refused": []any{}})
		in.PlanAnswer = raw
	}
	return in
}

func (f *detectFixture) run() Run {
	r := Run{LoadID: testLoad, VersionID: testVersion, State: newState, AskedOn: today, Tests: 1,
		Answers: map[string]json.RawMessage{}, Stored: map[string]Measure{}, History: map[string]json.RawMessage{},
		Goals: map[GoalID]Goal{}, Fills: map[string][]string{}, Syncs: map[string]Day{}, Bulk: map[string][]Day{},
		Dismissed: map[string]model.FindingDismissed{}, Priors: map[string]Prior{}, Forbidden: Forbidden{}}
	for _, m := range f.cur {
		parts, _ := m.Parts()
		for _, p := range parts {
			k, _ := ReadKey(p.Read)
			r.Answers[k] = p.Answer
		}
	}
	for _, m := range f.base {
		k, _ := ReadKey(m.Read)
		r.Stored[k] = m
	}
	if len(f.ends) > 0 {
		k, _ := ReadKey(json.RawMessage(`{"measures":{}}`))
		raw := f.in2().PlanAnswer
		r.Answers[k] = raw
	}
	for _, g := range f.goals {
		r.Goals[g.ID] = g
	}
	for id, h := range f.histories {
		r.History[id] = HistoryAnswer(id, h)
	}
	return r
}

// in2 builds the plan answer without recursing into run.
func (f *detectFixture) in2() DetectIn {
	ends := map[string]string{}
	for t, d := range f.ends {
		ends[t] = d.String()
	}
	raw, _ := json.Marshal(map[string]any{"kind": "measures", "measures": []any{}, "ends": ends, "fills": map[string]any{}, "preds": []any{}, "left_out": 0, "refused": []any{}})
	return DetectIn{PlanAnswer: raw}
}

func findSignal(t *testing.T, out DetectOut, identity string) Signal {
	t.Helper()
	for _, s := range out.Signals {
		if slices_Contains(s.Identities, identity) {
			return s
		}
	}
	require.Failf(t, "no signal", "%s among %v", identity, signalIDs(out))
	return Signal{}
}

func slices_Contains(s []string, v string) bool {
	for _, e := range s {
		if e == v {
			return true
		}
	}
	return false
}

func signalIDs(out DetectOut) []string {
	var ids []string
	for _, s := range out.Signals {
		ids = append(ids, s.Identities...)
	}
	return ids
}

// gate runs a signal's candidate through the gate with the fixture's run.
func gateSignal(t *testing.T, f *detectFixture, s Signal, out DetectOut) Verdict {
	t.Helper()
	r := f.run()
	r.Tests = out.Tests
	return Gate(s.Candidate(), r)
}

// foldGroup is one group of a fold answer: value is a JSON value, vals the fns' values.
func foldGroup(value string, count int, vals ...float64) string {
	vs := make([]string, len(vals))
	for i, v := range vals {
		vs[i] = fmt.Sprint(v)
	}
	return fmt.Sprintf(`{"value":%s,"values":[%s],"count":%d,"skipped":0}`, value, strings.Join(vs, ","), count)
}

func entityValue(ty, id string) string {
	return fmt.Sprintf(`{"type":%q,"id":%q,"name":%q}`, ty, id, "name of "+id)
}

func foldTotal(count, skipped int, vals ...float64) string {
	vs := make([]string, len(vals))
	for i, v := range vals {
		vs[i] = fmt.Sprint(v)
	}
	return fmt.Sprintf(`{"values":[%s],"count":%d,"skipped":%d}`, strings.Join(vs, ","), count, skipped)
}

// windowKey is a window's key as the engine writes it: its back is 0 the current window, 1 to 3 the prior ones, and
// 364 (a year's weeks) for the same window a year ago, which the tests call 4.
func windowKey(ty, prop string, back int) string {
	if back == 4 {
		back = 364
	}
	return fmt.Sprintf("window|%s|%s|%d", ty, prop, back)
}

// segmentedKey is a key narrowed to the rows whose prop is value, as the engine writes it.
func segmentedKey(of, prop, value string) string {
	return "segmented|" + escapeKey(of) + "|" + prop + "|" + escapeKey(value)
}

// signalFor finds a signal by family and requires exactly the identities.
func signalByFamily(t *testing.T, out DetectOut, fam model.FindingFamily, kind model.FindingKind) Signal {
	t.Helper()
	for _, s := range out.Signals {
		if s.Family == fam && s.Kind == kind {
			return s
		}
	}
	require.Failf(t, "no signal", "%s %s among %v", fam, kind, signalIDs(out))
	return Signal{}
}

func requireVerified(t *testing.T, f *detectFixture, out DetectOut, s Signal) Verified {
	t.Helper()
	v := gateSignal(t, f, s, out)
	ver, ok := v.(Verified)
	require.True(t, ok, "gate: %+v", v)
	return ver
}

func textOf(s Signal) string { return plainText(s.Text.Segments(PlainNames{})) }

// seriesAnswer is a bucketed group_count of month values from `from` (a first of month), counts[i] for month i;
// a zero count is left out as the engine leaves empty buckets out, and `skipped` entities are in no bucket.
func seriesAnswer(grain Grain, from string, to string, labels []string, counts []int, nullCount int) json.RawMessage {
	var gs []string
	for i, l := range labels {
		if counts[i] > 0 {
			gs = append(gs, fmt.Sprintf(`{"value":%q,"count":%d}`, l, counts[i]))
		}
	}
	skipped := ""
	if nullCount > 0 {
		skipped = fmt.Sprintf(`,"skipped":%d`, nullCount) // entities in no bucket
	}
	return json.RawMessage(fmt.Sprintf(`{"kind":"query","query_echo":{"start":{"type":"T"},"return":{"group_count":{"at":0,"prop":"d","limit":61,"bucket":{"grain":%q,"from":%q,"to":%q}}}},"result":{"kind":"group_count","groups":[%s],"total_groups":%d%s},"stats":{"matched":1,"patterns":1,"terminal":"store"}}`,
		grain, from, to, strings.Join(gs, ","), len(gs), skipped))
}

// monthly returns the month labels from the first of `from` for n months.
func monthLabels(from string, n int) []string {
	d := MustDay(from)
	out := make([]string, n)
	t := d.Time()
	for i := 0; i < n; i++ {
		out[i] = t.AddDate(0, i, 0).Format("2006-01")
	}
	return out
}

func monthEnd(from string, n int) string {
	return MustDay(from).Time().AddDate(0, n, 0).Format("2006-01-02")
}

func mathExp(x float64) float64 { return math.Exp(x) }

// cohortMeasure is a `prop:S` cohort measure of one-year cohorts from firstYear: cohort i has ns[i] entities, xs[i] of
// which have a value of S (a group of their own) and the rest none; its parts are the plain queries the engine plans.
func cohortMeasure(key, ty, born string, firstYear int, ns, xs []int) Measure {
	p := Planned{Key: key, Identity: IdentityOf(key), Family: model.FamilyCohort, Types: []string{ty}, Basis: "b-" + key}
	var outcomes []Outcome
	var requests []uint32
	for i := range ns {
		from, to := fmt.Sprintf("%d-01-01", firstYear+i), fmt.Sprintf("%d-01-01", firstYear+i+1)
		q := fmt.Sprintf(`{"start":{"type":%q,"where":[{"prop":%q,"op":">=","value":%q},{"prop":%q,"op":"<","value":%q}]},"return":{"group_count":{"at":0,"prop":"s","limit":20}}}`, ty, born, from, born, to)
		if i == 0 {
			p.Query = json.RawMessage(q)
		} else {
			p.More = append(p.More, json.RawMessage(q))
		}
		groups := []string{fmt.Sprintf(`{"value":"yes","count":%d}`, xs[i])}
		if ns[i]-xs[i] > 0 {
			groups = append(groups, fmt.Sprintf(`{"value":null,"count":%d}`, ns[i]-xs[i]))
		}
		answer := fmt.Sprintf(`{"kind":"query","query_echo":%s,"result":{"kind":"group_count","groups":[%s],"total_groups":%d},"stats":{"matched":1,"patterns":1,"terminal":"store"}}`, q, strings.Join(groups, ","), len(groups))
		outcomes = append(outcomes, Answered{Answer: json.RawMessage(answer)})
		requests = append(requests, 1)
	}
	m, err := NewMeasureOf(p, outcomes, Stamp{LoadID: testLoad, VersionID: testVersion, State: newState, AskedOn: today}, requests)
	if err != nil {
		panic(err)
	}
	return m
}

// cohortWindows is a cohort of year windows as the plan has it: one measure for each window, keyed by its first day,
// of the same reads and answers as cohortMeasure's parts. skip leaves windows out (by index).
func cohortWindows(key, ty, born string, firstYear int, ns, xs []int, skip ...int) map[string]Measure {
	whole := cohortMeasure(key, ty, born, firstYear, ns, xs)
	parts, err := whole.Parts()
	if err != nil {
		panic(err)
	}
	out := map[string]Measure{}
	for i, part := range parts {
		if slices.Contains(skip, i) {
			continue
		}
		wkey := fmt.Sprintf("%s|%d-01-01", key, firstYear+i)
		m := whole
		m.Key, m.Identity, m.Read, m.Outcome = wkey, IdentityOf(wkey), part.Read, Answered{Answer: part.Answer}
		out[wkey] = m
	}
	return out
}
