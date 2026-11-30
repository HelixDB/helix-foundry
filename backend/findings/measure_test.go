package findings

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

func TestParsePlan(t *testing.T) {
	raw := `{"kind":"measures","measures":[
	 {"measure_key":"series|T|d|month|count","identity":"series|T|d|count","family":"long_trend","types":["T"],"query":{"start":{"type":"T"}},"more":[],"terminal":"store","time_dependent":false,"sources":["s1"],"requests":1,"basis":"b1"},
	 {"measure_key":"holds|late|T","identity":"holds|late|T","family":"flags","types":["T"],"query":{"start":{"type":"T"}},"more":[],"terminal":"rust","time_dependent":true,"sources":[],"basis":"b2"},
	 {"measure_key":"cohort|T|d|year|prop:s","identity":"cohort|T|d|prop:s","family":"cohort","types":["T"],"query":{"start":{"type":"T","where":[{"prop":"d","op":">=","value":"2020-01-01"}]}},"more":[{"start":{"type":"T","where":[{"prop":"d","op":">=","value":"2021-01-01"}]}},{"start":{"type":"T","where":[{"prop":"d","op":">=","value":"2022-01-01"}]}}],"terminal":"store","time_dependent":false,"sources":[],"requests":3,"basis":"b3"}],
	 "preds":[{"name":"late","kind":"derived","arity":1,"types":[["T"]],"derivable":true,"time_dependent":true,"terminal":"rust"}],
	 "fills":{"T":["s1"]},"ends":{"T":"2026-10-27"},"left_out":3,"refused":[{"measure_key":"x|y","error":"unknown"}]}`
	p, err := ParsePlan([]byte(raw))
	require.NoError(t, err)
	require.Len(t, p.Measures, 5, "a cohort's windows are measures of their own")
	require.Equal(t, "series|T|d|count", p.Measures[0].Identity, "a series' identity omits its grain, as the engine says")
	require.Equal(t, TerminalRust, p.Measures[1].Terminal)
	require.True(t, p.Measures[1].TimeDep)
	require.Equal(t, uint32(1), *p.Measures[0].Requests)
	require.Nil(t, p.Measures[1].Requests)
	require.Equal(t, MustDay("2026-10-27"), p.Ends["T"])
	require.Equal(t, uint32(3), p.LeftOut)
	require.Equal(t, []PlanRefusal{{"x|y", "unknown"}}, p.Refused)
	require.True(t, p.Preds["late"].Derivable)
	require.JSONEq(t, `{"query":{"start":{"type":"T"}}}`, string(p.Measures[0].Read()), "the query goes back byte for byte")
	require.Len(t, p.Measures[0].Reads(), 1)
	var keys, identities []string
	for _, c := range p.Measures[2:] {
		require.Len(t, c.Reads(), 1)
		require.Empty(t, c.More)
		require.Equal(t, uint32(1), *c.Requests, "the cohort's 3 requests are one a window")
		require.Equal(t, "b3", c.Basis)
		keys, identities = append(keys, c.Key), append(identities, c.Identity)
	}
	require.Equal(t, []string{"cohort|T|d|year|prop:s|2020-01-01", "cohort|T|d|year|prop:s|2021-01-01", "cohort|T|d|year|prop:s|2022-01-01"}, keys, "oldest first")
	require.Equal(t, "cohort|T|d|prop:s|2021-01-01", identities[1], "a window's identity is the cohort's and its first day, as a finding's is")
	require.Equal(t, IdentityOf(keys[1]), identities[1])
	require.JSONEq(t, `{"query":{"start":{"type":"T","where":[{"prop":"d","op":">=","value":"2021-01-01"}]}}}`, string(p.Measures[3].Read()))

	for name, bad := range map[string]string{
		"not json":                             `{`,
		"wrong kind":                           `{"kind":"query"}`,
		"bad family":                           `{"kind":"measures","measures":[{"measure_key":"k","identity":"k","family":"made_up","query":{},"terminal":"store"}]}`,
		"no query":                             `{"kind":"measures","measures":[{"measure_key":"k","identity":"k","family":"volume","terminal":"store"}]}`,
		"no identity":                          `{"kind":"measures","measures":[{"measure_key":"k","family":"volume","query":{},"terminal":"store"}]}`,
		"bad terminal":                         `{"kind":"measures","measures":[{"measure_key":"k","identity":"k","family":"volume","query":{},"terminal":"mars"}]}`,
		"bad end":                              `{"kind":"measures","measures":[],"ends":{"T":"soon"}}`,
		"a cohort read with no window start":   `{"kind":"measures","measures":[{"measure_key":"cohort|T|d|year|prop:s","identity":"cohort|T|d|prop:s","family":"cohort","query":{"start":{"type":"T"}},"more":[{"start":{"type":"T"}}],"terminal":"store"}]}`,
		"a cohort key of another shape":        `{"kind":"measures","measures":[{"measure_key":"cohort|T|d","identity":"cohort|T|d","family":"cohort","query":{"start":{"type":"T"}},"more":[{"start":{"type":"T"}}],"terminal":"store"}]}`,
		"a cohort window start that is no day": `{"kind":"measures","measures":[{"measure_key":"cohort|T|d|year|prop:s","identity":"cohort|T|d|prop:s","family":"cohort","query":{"start":{"type":"T","where":[{"prop":"d","op":">=","value":7}]}},"more":[{"start":{"type":"T"}}],"terminal":"store"}]}`,
	} {
		_, err := ParsePlan([]byte(bad))
		require.Error(t, err, name)
	}
}

// A measure that is no cohort but carries more reads is refused alone: the other measures of the catalogue stay.
func TestParsePlanRefusesOnlyAMeasureWithStrayReads(t *testing.T) {
	raw := `{"kind":"measures","measures":[
	 {"measure_key":"count|T","identity":"count|T","family":"volume","types":["T"],"query":{"start":{"type":"T"}},"more":[],"terminal":"store","basis":"b"},
	 {"measure_key":"count|U","identity":"count|U","family":"volume","types":["U"],"query":{"start":{"type":"U"}},"more":[{"start":{"type":"U"}}],"terminal":"store","basis":"b"},
	 {"measure_key":"count|V","identity":"count|V","family":"volume","types":["V"],"query":{"start":{"type":"V"}},"terminal":"store","basis":"b"}]}`
	p, err := ParsePlan([]byte(raw))
	require.NoError(t, err)
	var keys []string
	for _, m := range p.Measures {
		keys = append(keys, m.Key)
	}
	require.Equal(t, []string{"count|T", "count|V"}, keys)
	require.Len(t, p.Refused, 1)
	require.Equal(t, "count|U", p.Refused[0].Key)
}

func TestIdentityOfAndKeyParts(t *testing.T) {
	for key, want := range map[string]string{
		"count|Invoice":                         "count|Invoice",
		"series|Invoice|issued_on|month|count":  "series|Invoice|issued_on|count",
		"series|Invoice|issued_on|year|sum:amt": "series|Invoice|issued_on|sum:amt",
		"cohort|Account|born|quarter|prop:x":    "cohort|Account|born|prop:x",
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
	require.Equal(t, "fold", fold.Kind)
	require.Equal(t, &EntityRef{"A", "a1"}, fold.Groups[0].Entity)
	require.Equal(t, uint64(1), fold.LoadSkipped())
	mean, ok := fold.Total.Result("avg")
	require.True(t, ok)
	require.Equal(t, 2.5, mean)
	require.Equal(t, uint64(4), fold.Groups[0].Count, "a fold's count is its count function")
	require.Equal(t, "/result/groups/1/results/count", fold.CountPointer(1))
	require.Equal(t, "/result/groups/1/key", fold.KeyPointer(1))
	require.Equal(t, "/result/groups/1/results/avg", fold.ResultPointer(1, "avg"))
	require.Equal(t, "/result/groups/0/count", func() string { g, _ := Answered{Answer: groupsAnswer(1, "a", 1)}.Groups(); return g.CountPointer(0) }())

	dates, err := Answered{Answer: query(`{"kind":"fold","groups":[
	 {"key":{"type":"A","id":"a1"},"results":{"max":"2025-03-04"},"values":1},
	 {"key":{"type":"A","id":"a2"},"results":{"max":"2025-03"},"values":1},
	 {"key":{"type":"A","id":"a3"},"results":{"max":null},"values":0,"skipped":1}],"total_groups":3,"total":{"results":{"max":"2025-03-04"},"values":2,"skipped":1}}`)}.Groups()
	require.NoError(t, err)
	require.Equal(t, OnDay(MustDay("2025-03-04")), dates.Groups[0].Dates["max"])
	require.False(t, dates.Groups[1].Dates["max"].Precise(), "a month is not a day")
	require.Empty(t, dates.Groups[2].Dates, "no day: its date was not to the day")
	require.Equal(t, uint64(1), dates.Groups[2].Skipped)
	require.Equal(t, OnDay(MustDay("2025-03-04")), *latestOf(dates.Groups[0].Dates))
	require.Nil(t, latestOf(dates.Groups[2].Dates))

	ga, err := Answered{Answer: query(`{"kind":"grouped_aggregate","groups":[{"value":"a","aggregate":null,"values":0},{"value":"b","aggregate":4.5,"values":2}],"total_groups":2}`)}.Groups()
	require.NoError(t, err)
	require.Nil(t, ga.Groups[0].Value)
	require.Equal(t, 4.5, *ga.Groups[1].Value)
	require.Equal(t, uint64(2), ga.Groups[1].Count)
	require.Equal(t, "/result/groups/1/values", ga.CountPointer(1))
	_, err = Answered{Answer: query(`{"kind":"fold","groups":[],"total_groups":0}`)}.Groups()
	require.Error(t, err, "a fold has totals")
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

	require.Equal(t, "/result/count", ResultPointer("/count"))
}

func TestImpactAndLeaves(t *testing.T) {
	im, err := ParseImpact(json.RawMessage(`{"kind":"impact","opened":[{"constraint":"c1","severity":"warn","entities":[]}],"resolved":[{"constraint":"c2","severity":"info","entities":[{"type":"A","id":"a"}]}],"gained":[{"pred":"g","args":[]}],"lost":[{"pred":"late","args":[]}]}`))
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

func TestSegmentedWindowAndEscapedKeys(t *testing.T) {
	key := segmentedKey("window|Invoice|issued_on|364", "status", "past|due: 100%")
	require.Equal(t, "segmented|window%7CInvoice%7Cissued_on%7C364|status|past%7Cdue%3A 100%25", key)
	seg, ok := ParseSegmented(key)
	require.True(t, ok)
	require.Equal(t, SegmentedKey{Of: "window|Invoice|issued_on|364", Prop: "status", Value: "past|due: 100%"}, seg)
	w, back, ok := windowOf(key)
	require.True(t, ok)
	require.Equal(t, windowRef{ty: "Invoice", prop: "issued_on", segProp: "status", segment: "past|due: 100%"}, w)
	require.Equal(t, 4, back, "a year ago is 364 days back")
	w, back, ok = windowOf("window|Invoice|issued_on|2")
	require.True(t, ok)
	require.Equal(t, windowRef{ty: "Invoice", prop: "issued_on"}, w)
	require.Equal(t, 2, back)
	for _, bad := range []string{"window|Invoice|issued_on|5", "window|Invoice|issued_on", "count|Invoice", "segmented|window|a|b", "segmented|x%ZZ|p|v", "segmented|x%|p|v"} {
		_, _, ok := windowOf(bad)
		require.False(t, ok, bad)
	}
	for _, f := range []struct {
		field string
		back  int
		ok    bool
	}{{"0", 0, true}, {"3", 3, true}, {"364", 4, true}, {"4", 0, false}, {"30", 0, false}, {"", 0, false}} {
		back, ok := WindowBack(f.field)
		require.Equal(t, f.ok, ok, f.field)
		require.Equal(t, f.back, back, f.field)
	}
}

func TestMeasureOfSeveralReads(t *testing.T) {
	p := Planned{Key: "cohort|T|d|year|prop:s", Identity: "cohort|T|d|prop:s", Family: model.FamilyCohort, Types: []string{"T"}, Basis: "b",
		Query: json.RawMessage(`{"start":{"type":"T","where":[1]}}`), More: []json.RawMessage{json.RawMessage(`{"start":{"type":"T","where":[2]}}`)}}
	at := Stamp{LoadID: "l", VersionID: "v", State: LoadState{LoadID: "l", Rev: 1}, AskedOn: today}
	a1, a2 := Answered{Answer: countAnswer(1)}, Answered{Answer: countAnswer(2)}
	m, err := NewMeasureOf(p, []Outcome{a1, a2}, at, []uint32{1, 2})
	require.NoError(t, err)
	require.Equal(t, uint32(3), m.Requests)
	require.JSONEq(t, string(p.Read()), string(m.Read), "the first read is the measure's")
	parts, err := m.Parts()
	require.NoError(t, err)
	require.Len(t, parts, 2)
	require.JSONEq(t, string(countAnswer(2)), string(parts[1].Answer))
	require.JSONEq(t, `{"query":{"start":{"type":"T","where":[2]}}}`, string(parts[1].Read))
	_, ok := m.Usable()
	require.True(t, ok)

	t.Run("one failed read fails the measure", func(t *testing.T) {
		m, err := NewMeasureOf(p, []Outcome{a1, Failed{Code: "budget"}}, at, []uint32{1, 0})
		require.NoError(t, err)
		require.Equal(t, Failed{Code: "budget"}, m.Outcome)
	})
	t.Run("an unfilled part makes it unfilled", func(t *testing.T) {
		m, err := NewMeasureOf(p, []Outcome{a1, Answered{Answer: countAnswer(2), Unfilled: true}}, at, []uint32{1, 1})
		require.NoError(t, err)
		_, ok := m.Usable()
		require.False(t, ok)
	})
	t.Run("more than a row keeps fails the measure", func(t *testing.T) {
		big := Answered{Answer: json.RawMessage(`{"kind":"query","pad":"` + strings.Repeat("x", MaxMeasureAnswer) + `"}`)}
		m, err := NewMeasureOf(p, []Outcome{a1, big}, at, []uint32{1, 1})
		require.NoError(t, err)
		require.Equal(t, Failed{Code: "too_large"}, m.Outcome)
	})
	t.Run("one read is as NewMeasure makes it", func(t *testing.T) {
		single := Planned{Key: "count|T", Identity: "count|T", Family: model.FamilyVolume, Query: json.RawMessage(`{"start":{"type":"T"}}`)}
		m, err := NewMeasureOf(single, []Outcome{a1}, at, []uint32{4})
		require.NoError(t, err)
		require.Equal(t, a1, m.Outcome)
		require.Equal(t, uint32(4), m.Requests)
		parts, err := m.Parts()
		require.NoError(t, err)
		require.Len(t, parts, 1)
	})
	t.Run("outcomes and reads must match", func(t *testing.T) {
		_, err := NewMeasureOf(p, []Outcome{a1}, at, []uint32{1})
		require.Error(t, err)
		_, err = Measure{Key: "k", Outcome: Failed{Code: "budget"}}.Parts()
		require.Error(t, err)
	})
}

func TestStoredLenCountsTheSpaceAfterEachCommaAndColon(t *testing.T) {
	require.Equal(t, len(`{"a": 1, "b": [1, 2]}`), StoredLen([]byte(`{"a":1,"b":[1,2]}`)))
	require.Equal(t, len(`{"a": 1, "b": [1, 2]}`), StoredLen([]byte("{ \"a\" : 1,\n \"b\" : [1, 2] }")), "whitespace between tokens is not counted twice")
	require.Equal(t, len(`{"k": "a, b: \" c,"}`), StoredLen([]byte(`{"k":"a, b: \" c,"}`)), "a string's own punctuation and escapes are left as they are")
	require.Zero(t, StoredLen(nil))

	t.Run("a single read's answer over a row's bytes fails the measure", func(t *testing.T) {
		p := Planned{Key: "count|T", Identity: "count|T", Family: model.FamilyVolume, Query: json.RawMessage(`{"start":{"type":"T"}}`)}
		// compact, 8,100 bytes: past 8,192 once the store writes its spaces
		items := strings.Repeat(`{"a":1},`, 1000)
		raw := json.RawMessage(`[` + items[:len(items)-1] + `]`)
		require.LessOrEqual(t, len(raw), MaxMeasureAnswer)
		m, err := NewMeasureOf(p, []Outcome{Answered{Answer: raw}}, Stamp{}, []uint32{1})
		require.NoError(t, err)
		require.Equal(t, Failed{Code: "too_large"}, m.Outcome)
	})
}

func TestCohortOf(t *testing.T) {
	cohort, from := CohortOf("cohort|Company|first_seen_on|year|has:raised:out:FundingRound|2021-01-01")
	require.Equal(t, "cohort|Company|first_seen_on|year|has:raised:out:FundingRound", cohort)
	require.Equal(t, "2021-01-01", from)
	cohort, from = CohortOf("cohort|Company|first_seen_on|year|has:raised:out:FundingRound")
	require.Equal(t, "cohort|Company|first_seen_on|year|has:raised:out:FundingRound", cohort)
	require.Empty(t, from, "a key that is the whole cohort's")
	cohort, from = CohortOf("series|Deal|sourced_on|month|count")
	require.Equal(t, "series|Deal|sourced_on|month|count", cohort)
	require.Empty(t, from)
}
