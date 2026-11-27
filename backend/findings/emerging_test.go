package findings

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

func TestRestrict(t *testing.T) {
	dated := DatedProp{Type: "Deal", Prop: "sourced_on"}
	since := MustDay("2026-09-01")
	read := json.RawMessage(`{"query":{"start":{"type":"Company","where":[],"ids":null,"text":null},"steps":[{"via":"deal_for","dir":"in","to":"Deal","where":[{"prop":"status","op":"=","value":"met"}]}],"return":{"count":{"distinct_at":1}}}}`)
	r, err := Restrict(read, dated, since)
	require.NoError(t, err)
	require.NoError(t, VerifyRestricted(r, dated, since))
	require.Error(t, VerifyRestricted(read, dated, since), "the unrestricted read does not verify")
	require.Error(t, VerifyRestricted(r, dated, since.Add(1)), "another day does not")
	require.Error(t, VerifyRestricted(r, DatedProp{Type: "Deal", Prop: "created_on"}, since))
	require.Contains(t, string(r), `"status"`, "the rest is as it was")

	start := json.RawMessage(`{"query":{"start":{"type":"Deal","where":[],"ids":null,"text":null},"return":{"count":{"distinct_at":null}}}}`)
	r, err = Restrict(start, dated, since)
	require.NoError(t, err)
	require.NoError(t, VerifyRestricted(r, dated, since))

	_, err = Restrict(json.RawMessage(`{"query":{"start":{"type":"Company"},"return":{"count":{}}}}`), dated, since)
	require.ErrorContains(t, err, "does not reach")
	require.ErrorContains(t, VerifyRestricted(json.RawMessage(`{"query":{"start":{"type":"Company"},"return":{"count":{}}}}`), dated, since), "does not reach")
	_, err = Restrict(json.RawMessage(`{"entity":{"type":"Deal","id":"d"}}`), dated, since)
	require.Error(t, err)
	require.Error(t, VerifyRestricted(json.RawMessage(`{"entity":{}}`), dated, since))
	_, err = Restrict(json.RawMessage(`{`), dated, since)
	require.Error(t, err)
}

func TestWatchSpec(t *testing.T) {
	c, _ := watchCase(t)
	spec := WatchSpec{Reads: []json.RawMessage{json.RawMessage(`{"query":{"start":{"type":"Deal"}}}`)}, Dated: DatedProp{"Deal", "sourced_on"},
		Claims: c.Proof.Claims, Template: c.Proof.Text.Template, Slots: c.Proof.Text.Slots}
	w, err := spec.Marshal()
	require.NoError(t, err)
	back, err := ParseWatch(w)
	require.NoError(t, err)
	require.Equal(t, spec.Dated, back.Dated)
	require.Equal(t, spec.Template, back.Template)
	require.Len(t, back.Claims, 1)
	require.Contains(t, spec.Slots, "n")
	require.Equal(t, "watch", w.Kind())

	for name, bad := range map[string]string{
		"not json":      `{`,
		"no reads":      `{"reads":[],"dated":{"type":"T","prop":"p"},"claims":[],"text":{"template":"x","slots":{}}}`,
		"no dated prop": `{"reads":[{"query":{}}],"dated":{"type":"","prop":""},"claims":[],"text":{"template":"x","slots":{}}}`,
		"a bad claim":   `{"reads":[{"query":{}}],"dated":{"type":"T","prop":"p"},"claims":[{"id":"c1","claim":{"k":"made_up"}}],"text":{"template":"x","slots":{}}}`,
	} {
		_, err := ParseWatch(model.WatchTest{Spec: json.RawMessage(bad)})
		require.Error(t, err, name)
	}
	_, err = WatchCandidate(Hypothesis{Origin: HypDetector{}}, spec, nil, model.FamilyMix, 3)
	require.Error(t, err, "a watch comes from a lens or a hunter")
	hc, err := WatchCandidate(Hypothesis{Fingerprint: "f", Origin: HypHunter{GoalID: "g1"}, GoalID: ptrGoal("g1")}, spec, nil, model.FamilyMix, 3)
	require.NoError(t, err)
	require.Equal(t, GoalID("g1"), hc.Goal)
	require.Equal(t, FromAgent{Lens: "hunter"}, hc.Origin)
}

func ptrGoal(g GoalID) *GoalID { return &g }

func TestPromoteAndEmergingCheck(t *testing.T) {
	c, r := emergingCase(t)
	require.IsType(t, Emerging{}, c.Body)
	require.Equal(t, model.DirUp, c.Dir)
	require.Equal(t, model.DirUp, c.Body.(Emerging).Dir, "the finding says which way it moves")
	require.Equal(t, model.FamilyFlags, c.Family)
	require.Equal(t, "emerging.trend", string(c.Proof.Text.Template))
	require.Contains(t, textOf(Signal{Text: c.Proof.Text}), "has been moving for 40 loads")
	require.Equal(t, 40, c.NewPoints)
	require.Len(t, c.Context, 1, "the measure's read is in the finding's context")
	v := Gate(c, r).(Verified)
	require.Greater(t, v.Scores.Confidence, 0.0)
	require.InDelta(t, 1, v.Scores.Confidence, 1e-9, "new points over 20, capped")

	t.Run("a shift", func(t *testing.T) {
		pts := hist(60, func(i int) float64 {
			if i < 40 {
				return 0.10 + 0.0001*float64(i%3)
			}
			return 0.30 + 0.0001*float64(i%3)
		})
		id := SeriesID("holds|late_payer|Invoice", "share")
		h := Hypothesis{Fingerprint: id, Origin: HypDetector{}, Test: model.SeriesShift{Series: id, Dir: model.DirUp, Before: model.HypLevel{Median: 0.1, N: 40}},
			Registered: Registered{At: today.Add(-20).Time(), Point: today.Add(-20)}, State: model.HypWatching{}}
		m := measure("holds|late_payer|Invoice", model.FamilyFlags, []string{"Invoice"}, countAnswer(60), newState, today)
		f := newFixture()
		f.cur[m.Key] = m
		f.histories = map[string]History{id: pts}
		cand, err := Promote(PromoteIn{Hyp: h, SeriesID: id, History: pts, Measure: m, Run: f.run()})
		require.NoError(t, err)
		require.Equal(t, "emerging.shift", string(cand.Proof.Text.Template))
		require.IsType(t, Verified{}, Gate(cand, f.run()))
		// and the check afterwards
		rc, drop := EmergingCheck(h, pts, false)
		require.IsType(t, Seen{}, rc.Event)
		require.Nil(t, drop)
	})
	t.Run("a departure of buckets is named for what it measures, in numbers", func(t *testing.T) {
		var ps []Point
		for i := 0; i < 33; i++ {
			v := 100.0 + float64(i%4)
			if i >= 30 {
				v = 230 + float64(i%4)
			}
			ps = append(ps, Point{Day: MustDay("2024-01-01").Add(31 * i), N: 1, Mean: v})
		}
		h, err := NewHistory(ps)
		require.NoError(t, err)
		key := "series|Ticket|opened_on|month|count"
		id := SeriesID(IdentityOf(key), BucketSeriesPoint)
		hyp := Hypothesis{Fingerprint: id, Origin: HypDetector{}, Test: model.SeriesShift{Series: id, Dir: model.DirUp, Before: model.HypLevel{Median: 101, N: 30}, Buckets: true},
			Registered: Registered{At: today.Add(-100).Time(), Point: ps[29].Day}, State: model.HypWatching{}}
		m := measure(key, model.FamilyLongTrend, []string{"Ticket"}, countAnswer(60), newState, today)
		f := newFixture()
		f.cur[m.Key] = m
		f.histories = map[string]History{id: h}
		cand, err := Promote(PromoteIn{Hyp: hyp, SeriesID: id, Point: BucketSeriesPoint, History: h, Measure: m, Names: PlainNames{}, Run: f.run()})
		require.NoError(t, err)
		require.Equal(t, "emerging.departure", string(cand.Proof.Text.Template))
		require.Contains(t, textOf(Signal{Text: cand.Proof.Text}), "opened_on on Ticket by month is running at")
		require.IsType(t, Verified{}, Gate(cand, f.run()))
	})
	t.Run("errors", func(t *testing.T) {
		m := measure("k", model.FamilyFlags, []string{"Invoice"}, countAnswer(60), newState, today)
		_, err := Promote(PromoteIn{Hyp: seriesHyp("s"), SeriesID: "s", History: History{}, Measure: m})
		require.Error(t, err, "no history")
		flat := hist(40, func(int) float64 { return 0.1 })
		h := Hypothesis{Fingerprint: "s", Origin: HypDetector{}, Test: model.SeriesTrend{Series: "s", Dir: model.DirUp}, Registered: Registered{Point: today.Add(-20)}}
		_, err = Promote(PromoteIn{Hyp: h, SeriesID: "s", History: flat, Measure: m})
		require.Error(t, err, "the claims must hold")
		h.Test = model.WatchTest{}
		_, err = Promote(PromoteIn{Hyp: h, SeriesID: "s", History: flat, Measure: m})
		require.Error(t, err)
	})

	pts := hist(54, func(i int) float64 {
		if i < 14 {
			return 0.10
		}
		return 0.10 + 0.002*float64(i-13) + 0.0005*float64(1-2*(i%2))
	})
	h := Hypothesis{Fingerprint: "s", Origin: HypDetector{}, Test: model.SeriesTrend{Series: "s", Dir: model.DirUp}, Registered: Registered{Point: pts.Points()[13].Day}}
	rc, drop := EmergingCheck(h, pts, false)
	require.IsType(t, Seen{}, rc.Event)
	require.Nil(t, drop)
	flat := hist(54, func(i int) float64 { return 0.1 + 0.001*float64(i%2) })
	rc, drop = EmergingCheck(h, flat, false)
	require.Equal(t, Lost{model.StaleNotRefound{}}, rc.Event)
	require.Equal(t, model.DropFaded, *drop)
	rc, drop = EmergingCheck(h, pts, true)
	require.Equal(t, Lost{model.StaleNotMeasurable{}}, rc.Event)
	require.Equal(t, model.DropSeriesReset, *drop)
	rc, drop = EmergingCheck(Hypothesis{Test: model.SeriesTrend{Dir: model.DirUp}, Registered: Registered{Point: today.Add(-1)}}, pts, false)
	require.Equal(t, Lost{model.StaleNotRefound{}}, rc.Event, "too few points after registration")
	require.NotNil(t, drop)
}

func TestSeriesLabelsSayWhatIsMeasured(t *testing.T) {
	say := func(key, point string) string {
		return seriesLabel(Measure{Key: key, Identity: IdentityOf(key)}, point, PlainNames{})
	}
	require.Equal(t, "late breaks on Invoice", say("breaks|Invoice|late", ""))
	require.Equal(t, "flag late_payer on Invoice", say("holds|late_payer|Invoice", ""))
	require.Equal(t, "Invoice with no invoice_for", say("lacks|Invoice|invoice_for|out|Account", ""))
	require.Equal(t, "how old the newest Ticket is by opened_on", say("newest|Ticket|opened_on", ""))
	require.Equal(t, "Account stated by crm but not billing", say("stated|Account|crm|billing", ""))
	require.Equal(t, "amount_usd of Invoice held by its top one", say("share|Invoice|amount_usd|-|entity", "top1"))
	require.Equal(t, "amount_usd of Invoice held by its top five", say("share|Invoice|amount_usd|-|entity", "top5"))
	require.Equal(t, "how many contact_at the busiest Account has", say("degree|Account|contact_at|in|Contact", ""))
	require.Equal(t, "status of Invoice, its most common values", say("values|Invoice|status", "g:ab"))
	require.Equal(t, "opened_on on Ticket by month", say("series|Ticket|opened_on|month|count", "bucket"))
	require.Equal(t, "a goal's value", say("goal|g1", ""))
	require.Equal(t, "count|Invoice", say("count|Invoice", ""))
	require.Equal(t, "late breaks on Invoice", seriesLabel(Measure{Key: "breaks|Invoice|late"}, "", nil), "no names: the plain ones")
}
