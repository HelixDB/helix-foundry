package findings

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

func TestParsePlan(t *testing.T) {
	raw := `{"kind":"measures","measures":[
	 {"key":"series|T|d|month|count","family":"long_trend","types":["T"],"query":{"start":{"type":"T"}},"terminal":"store","time_dependent":false,"sources":["s1"],"requests":1,"basis":"b1"},
	 {"key":"holds|late|T","family":"flags","types":["T"],"query":{"start":{"type":"T"}},"terminal":"rust","time_dependent":true,"sources":[],"basis":"b2"}],
	 "preds":[{"name":"late","kind":"derived","arity":1,"types":[["T"]],"derivable":true,"time_dependent":true,"terminal":"rust"}],
	 "fills":{"T":["s1"]},"ends":{"T":"2026-10-27"},"left_out":3,"refused":[{"key":"x|y","error":"unknown"}]}`
	p, err := ParsePlan([]byte(raw))
	require.NoError(t, err)
	require.Len(t, p.Measures, 2)
	require.Equal(t, "series|T|d|count", p.Measures[0].Identity, "a series' identity omits its grain")
	require.Equal(t, TerminalRust, p.Measures[1].Terminal)
	require.True(t, p.Measures[1].TimeDep)
	require.Equal(t, uint32(1), *p.Measures[0].Requests)
	require.Nil(t, p.Measures[1].Requests)
	require.Equal(t, MustDay("2026-10-27"), p.Ends["T"])
	require.Equal(t, uint32(3), p.LeftOut)
	require.Equal(t, []PlanRefusal{{"x|y", "unknown"}}, p.Refused)
	require.True(t, p.Preds["late"].Derivable)
	require.JSONEq(t, `{"query":{"start":{"type":"T"}}}`, string(p.Measures[0].Read()), "the query goes back byte for byte")

	for name, bad := range map[string]string{
		"not json":     `{`,
		"wrong kind":   `{"kind":"query"}`,
		"bad family":   `{"kind":"measures","measures":[{"key":"k","family":"made_up","query":{},"terminal":"store"}]}`,
		"no query":     `{"kind":"measures","measures":[{"key":"k","family":"volume","terminal":"store"}]}`,
		"bad terminal": `{"kind":"measures","measures":[{"key":"k","family":"volume","query":{},"terminal":"mars"}]}`,
		"bad end":      `{"kind":"measures","measures":[],"ends":{"T":"soon"}}`,
	} {
		_, err := ParsePlan([]byte(bad))
		require.Error(t, err, name)
	}
}

func TestIdentityOfAndKeyParts(t *testing.T) {
	for key, want := range map[string]string{
		"count|Invoice":                         "count|Invoice",
		"series|Invoice|issued_on|month|count":  "series|Invoice|issued_on|count",
		"series|Invoice|issued_on|year|sum:amt": "series|Invoice|issued_on|sum:amt",
		"cohort|Account|born|quarter|prop:x":    "cohort|Account|born|prop:x",
		"segmented|p|v|series|T|D|month|count":  "segmented|p|v|series|T|D|month|count",
	} {
		require.Equal(t, want, IdentityOf(key))
	}
	require.Equal(t, []string{"a", "b"}, KeyParts("a|b"))
}

func TestParseBucket(t *testing.T) {
	for label, want := range map[string]Period{
		"2026-03": {MustDay("2026-03-01"), MustDay("2026-03-31")},
		"2026-Q1": {MustDay("2026-01-01"), MustDay("2026-03-31")},
		"2026-Q4": {MustDay("2026-10-01"), MustDay("2026-12-31")},
		"2026":    {MustDay("2026-01-01"), MustDay("2026-12-31")},
	} {
		p, ok := ParseBucket(label)
		require.True(t, ok, label)
		require.Equal(t, want, p, label)
	}
	for _, bad := range []string{"before", "", "2026-Q5", "2026-Q0", "26-Q1", "2026-13", "2026-03-01", "xxxx"} {
		_, ok := ParseBucket(bad)
		require.False(t, ok, bad)
	}
	require.Equal(t, 60, GrainMonth.MaxBuckets())
	require.Equal(t, 40, GrainQuarter.MaxBuckets())
	require.Equal(t, 20, GrainYear.MaxBuckets())
}

func TestParseOutcome(t *testing.T) {
	o, err := ParseOutcome([]byte(`{"ok":` + string(countAnswer(3)) + `}`))
	require.NoError(t, err)
	require.False(t, o.(Answered).Unfilled)
	o, err = ParseOutcome([]byte(`{"ok":{"kind":"query","result":{"kind":"count","count":1},"unfilled":[{"rule":"rule:r"}]}}`))
	require.NoError(t, err)
	require.True(t, o.(Answered).Unfilled)
	o, err = ParseOutcome([]byte(`{"error":{"code":"too_broad","message":"m","limit":100,"count":412118}}`))
	require.NoError(t, err)
	require.Equal(t, Failed{Code: "too_broad", Count: 412118}, o)
	require.Equal(t, model.SkipTooBroad{Count: 412118}, o.(Failed).Skip())
	require.Equal(t, model.SkipBudget{}, Failed{Code: "budget"}.Skip())
	require.Equal(t, model.SkipFailed{ReadCode: "hub"}, Failed{Code: "hub"}.Skip())
	for name, bad := range map[string]string{"both": `{"ok":{"kind":"query"},"error":{"code":"x"}}`, "neither": `{}`, "no code": `{"error":{}}`, "not json": `{`, "null ok": `{"ok":null}`} {
		_, err := ParseOutcome([]byte(bad))
		require.Error(t, err, name)
	}
}

func TestAnswerAccessors(t *testing.T) {
	m := Measure{Outcome: Answered{Answer: countAnswer(7)}}
	a, ok := m.Usable()
	require.True(t, ok)
	n, err := a.Count()
	require.NoError(t, err)
	require.Equal(t, uint64(7), n)
	_, err = Answered{Answer: groupsAnswer(1, "a", 1)}.Count()
	require.Error(t, err)
	_, ok = Measure{Outcome: Failed{Code: "budget"}}.Usable()
	require.False(t, ok)
	_, ok = Measure{Outcome: Answered{Answer: countAnswer(1), Unfilled: true}}.Usable()
	require.False(t, ok)
	_, err = Answered{Answer: json.RawMessage(`{"kind":"explain"}`)}.Count()
	require.Error(t, err)

	g, err := Answered{Answer: groupsAnswer(5, "a", 3, "b", 2)}.Groups()
	require.NoError(t, err)
	require.Equal(t, uint64(5), g.TotalGroups)
	require.Equal(t, "a", g.Groups[0].Key)
	require.Equal(t, 1, g.Groups[1].Index)
	null, err := Answered{Answer: query(`{"kind":"group_count","groups":[{"value":null,"count":4}],"total_groups":1}`)}.Groups()
	require.NoError(t, err)
	require.True(t, null.Groups[0].Null)

	fold, err := Answered{Answer: foldAnswer(`["count","mean"]`, 2, foldTotal(10, 1, 10, 2.5), foldGroup(entityValue("A", "a1"), 4, 4, 2), foldGroup(`"x"`, 6, 6, 3))}.Groups()
	require.NoError(t, err)
	require.Equal(t, &EntityRef{"A", "a1"}, fold.Groups[0].Entity)
	require.Equal(t, uint64(1), fold.LoadSkipped())
	require.Equal(t, 2.5, *fold.Total.Values[1])
	require.Equal(t, []string{"count", "mean"}, fold.Fns)

	ga, err := Answered{Answer: query(`{"kind":"grouped_aggregate","groups":[{"value":{"type":"A","id":"a1","name":"n"},"aggregate":"2025-03-04","values":1},{"value":{"type":"A","id":"a2","name":"n"},"aggregate":"2025-03","values":1},{"value":{"type":"A","id":"a3","name":"n"},"aggregate":null,"values":0},{"value":{"type":"A","id":"a4","name":"n"},"aggregate":4.5,"values":2}],"total_groups":4}`)}.Groups()
	require.NoError(t, err)
	require.Equal(t, OnDay(MustDay("2025-03-04")), *ga.Groups[0].Date)
	require.False(t, ga.Groups[1].Date.Precise(), "a month is not a day")
	require.Nil(t, ga.Groups[2].Values[0])
	require.Equal(t, 4.5, *ga.Groups[3].Values[0])
	_, err = Answered{Answer: countAnswer(1)}.Groups()
	require.Error(t, err)

	v, values, skipped, err := Answered{Answer: query(`{"kind":"aggregate","value":12.5,"values":4,"skipped":1}`)}.Aggregate()
	require.NoError(t, err)
	require.Equal(t, 12.5, *v)
	require.Equal(t, uint64(4), values)
	require.Equal(t, uint64(1), skipped)
	_, _, _, err = Answered{Answer: countAnswer(1)}.Aggregate()
	require.Error(t, err)

	rows, total, err := Answered{Answer: rowsAnswer(9, row(`"a"`, `"2025-01-01"`))}.Rows()
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, uint64(9), total)
	_, _, err = Answered{Answer: countAnswer(1)}.Rows()
	require.Error(t, err)

	p, has, err := Answered{Answer: rowsAnswer(1, row(`"2026-09-01"`))}.Newest()
	require.NoError(t, err)
	require.True(t, has)
	require.Equal(t, OnDay(MustDay("2026-09-01")), p)
	_, has, err = Answered{Answer: rowsAnswer(0)}.Newest()
	require.NoError(t, err)
	require.False(t, has)
	_, _, err = Answered{Answer: rowsAnswer(1, row(`5`))}.Newest()
	require.Error(t, err)

	cs, err := Answered{Answer: json.RawMessage(`{"kind":"cohort","buckets":[{"bucket":"2020","n":10,"x":2}]}`)}.Cohorts()
	require.NoError(t, err)
	require.Equal(t, []Cohort{{"2020", 10, 2}}, cs)
	_, err = Answered{Answer: countAnswer(1)}.Cohorts()
	require.Error(t, err)

	require.Equal(t, "/result/count", ResultPointer("/count"))
}

func TestImpactAndLeaves(t *testing.T) {
	im, err := ParseImpact(json.RawMessage(`{"kind":"impact","opened":["c1"],"resolved":["c2"],"gained":[{"pred":"g","args":[]}],"lost":[{"pred":"late","args":[]}]}`))
	require.NoError(t, err)
	require.Equal(t, Impact{Opened: []string{"c1"}, Resolved: []string{"c2"}, Gained: []string{"g"}, Lost: []string{"late"}}, im)
	_, err = ParseImpact(json.RawMessage(`{"kind":"query"}`))
	require.Error(t, err)
	_, err = ParseImpact(json.RawMessage(`{`))
	require.Error(t, err)

	read, err := ImpactRead(RemoveFact{Link: "l", Subject: EntityRef{"A", "a"}, Object: EntityRef{"B", "b"}}, "late")
	require.NoError(t, err)
	require.JSONEq(t, `{"impact":{"change":{"remove":[{"link":"l","subject":{"type":"A","id":"a"},"object":{"type":"B","id":"b"}}],"unset":[]},"watch":{"preds":["late"]}}}`, string(read))
	read, err = ImpactRead(UnsetProp{Entity: EntityRef{"A", "a"}, Prop: "p"}, "late")
	require.NoError(t, err)
	require.Contains(t, string(read), `"unset":[{"entity":{"id":"a","type":"A"},"prop":"p"}]`)

	explain := json.RawMessage(`{"kind":"explain","root":2,"steps":[
	 {"pred":"link:subscription_of","args":[{"type":"Sub","id":"s1"},{"type":"Account","id":"a1"}],"via":"stated","premises":[]},
	 {"pred":"test:due","args":[{"type":"Invoice","id":"i1"}],"via":"property","test":"due_on < today - 30d","premises":[]},
	 {"pred":"derived:late","args":[{"type":"Invoice","id":"i1"}],"via":"rule:late","premises":[0,1]}]}`)
	leaves, err := Leaves(explain)
	require.NoError(t, err)
	require.Equal(t, []Removal{
		RemoveFact{Link: "subscription_of", Subject: EntityRef{"Sub", "s1"}, Object: EntityRef{"Account", "a1"}},
		UnsetProp{Entity: EntityRef{"Invoice", "i1"}, Prop: "due_on"},
	}, leaves)
	held, err := ExplainHolds(explain)
	require.NoError(t, err)
	require.True(t, held)
	held, _ = ExplainHolds(json.RawMessage(`{"kind":"explain","root":null,"steps":[]}`))
	require.False(t, held)
	_, err = Leaves(json.RawMessage(`{"kind":"query"}`))
	require.Error(t, err)
	_, err = ExplainHolds(json.RawMessage(`{`))
	require.Error(t, err)
}

func TestNewMeasureAndPlannedRead(t *testing.T) {
	p := Planned{Key: "count|T", Identity: "count|T", Family: model.FamilyVolume, Types: []string{"T"}, Query: json.RawMessage(`{"start":{"type":"T"}}`), Basis: "b", TimeDep: true}
	m := NewMeasure(p, Answered{Answer: countAnswer(1)}, Stamp{LoadID: "l", VersionID: "v", State: LoadState{"l", 4}, AskedOn: today}, 2)
	require.Equal(t, p.Read(), m.Read)
	require.Equal(t, "v", m.VersionID)
	require.Equal(t, uint32(2), m.Requests)
	require.True(t, m.TimeDep)
	require.Equal(t, Stamp{LoadID: "l", VersionID: "v", State: LoadState{"l", 4}, AskedOn: today}, m.Stamp())
	_, ok := m.Answer()
	require.True(t, ok)
}
