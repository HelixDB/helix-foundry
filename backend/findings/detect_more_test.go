package findings

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

func TestCoverage(t *testing.T) {
	f := newFixture()
	f.add("count|Invoice", model.FamilyVolume, "Invoice", countAnswer(100), countAnswer(100))
	f.add("lacks|Invoice|invoice_for|out|Account", model.FamilyCoverage, "Invoice", countAnswer(25), countAnswer(3))
	out := Detect(f.in())
	s := signalByFamily(t, out, model.FamilyCoverage, model.FindingInsight)
	require.Equal(t, model.TabHealth, s.Tab)
	requireVerified(t, f, out, s)
	require.Equal(t, "25 Invoices lack invoice_for, 25% of 100 Invoices.", textOf(s))

	t.Run("a required link is the breaks' to report", func(t *testing.T) {
		f.add("breaks|Invoice|invoice_for.required", model.FamilyBreaks, "Invoice", countAnswer(0), nil)
		require.Empty(t, signalIDs(Detect(f.in())))
	})
	t.Run("a link that was never filled", func(t *testing.T) {
		f := newFixture()
		f.add("count|Invoice", model.FamilyVolume, "Invoice", countAnswer(100), countAnswer(100))
		f.add("lacks|Invoice|l|out|Account", model.FamilyCoverage, "Invoice", countAnswer(25), countAnswer(60))
		require.Empty(t, signalIDs(Detect(f.in())))
	})
}

func TestFlags(t *testing.T) {
	f := newFixture()
	f.add("count|Invoice", model.FamilyVolume, "Invoice", countAnswer(400), countAnswer(400))
	f.add("holds|late_payer|Invoice", model.FamilyFlags, "Invoice", countAnswer(60), countAnswer(30))
	m := f.cur["holds|late_payer|Invoice"]
	m.TimeDep = true
	f.cur["holds|late_payer|Invoice"] = m
	out := Detect(f.in())
	s := signalByFamily(t, out, model.FamilyFlags, model.FindingInsight)
	require.True(t, s.TimeDep, "a flag that reads today may move with time")
	requireVerified(t, f, out, s)
	require.Equal(t, "60 Invoices are late_payer, 15% of 400 Invoices.", textOf(s))
	ch := signalByFamily(t, out, model.FamilyFlags, model.FindingChange)
	requireVerified(t, f, out, ch)
}

func entityGroups(sum bool, shares ...float64) []string {
	var gs []string
	for i, v := range shares {
		gs = append(gs, foldGroup(entityValue("Account", fmt.Sprintf("a%d", i+1)), int(v), v))
	}
	return gs
}

func TestConcentration(t *testing.T) {
	f := newFixture()
	shares := []float64{380, 90, 80, 70, 60, 50, 40, 30, 20, 10}
	f.add("share|Invoice|amount_usd", model.FamilyConcentration, "Invoice",
		foldAnswer(`["sum"]`, 12, foldTotal(1000, 0, 1000), entityGroups(true, shares...)...),
		foldAnswer(`["sum"]`, 12, foldTotal(1000, 0, 1000), entityGroups(true, 250, 200, 150, 100, 90, 80, 70, 60, 50, 40)...))
	out := Detect(f.in())
	s := signalByFamily(t, out, model.FamilyConcentration, model.FindingInsight)
	requireVerified(t, f, out, s)
	require.Equal(t, "a1 holds 38% of amount_usd on Invoice.", textOf(s))
	require.Equal(t, []Target{{Type: "Account", ID: "a1", Key: ByEntityKey}}, s.Targets)
	ch := signalByFamily(t, out, model.FamilyConcentration, model.FindingChange)
	requireVerified(t, f, out, ch)
	require.Equal(t, "The top holder's share of amount_usd on Invoice went from 25% to 38%.", textOf(ch))

	t.Run("top five", func(t *testing.T) {
		f := newFixture()
		f.add("share|Invoice|amount_usd", model.FamilyConcentration, "Invoice",
			foldAnswer(`["sum"]`, 12, foldTotal(1000, 0, 1000), entityGroups(true, 200, 180, 150, 140, 90, 80, 60, 40, 30, 20)...), nil)
		out := Detect(f.in())
		var top5 Signal
		for _, s := range out.Signals {
			if len(s.Identities) == 1 && s.Identities[0] == "share|Invoice|amount_usd|top5" {
				top5 = s
			}
		}
		require.NotEmpty(t, top5.Claims, "the top five hold 76%%")
		requireVerified(t, f, out, top5)
	})
	t.Run("spread out", func(t *testing.T) {
		f := newFixture()
		f.add("share|Invoice|amount_usd", model.FamilyConcentration, "Invoice",
			foldAnswer(`["sum"]`, 40, foldTotal(1000, 0, 1000), entityGroups(true, 100, 100, 100, 100, 100, 100, 100, 100, 100, 100)...), nil)
		require.Empty(t, signalIDs(Detect(f.in())))
	})
	t.Run("too few groups", func(t *testing.T) {
		f := newFixture()
		f.add("share|Invoice|amount_usd", model.FamilyConcentration, "Invoice",
			foldAnswer(`["sum"]`, 4, foldTotal(1000, 0, 1000), entityGroups(true, 600, 200, 100, 100)...), nil)
		require.Empty(t, signalIDs(Detect(f.in())))
	})
}

func TestHub(t *testing.T) {
	f := newFixture()
	group := func(i, n int) string { return foldGroup(entityValue("Account", fmt.Sprintf("a%d", i)), n, float64(n)) }
	f.add("degree|Contact|contact_at|out|Account", model.FamilyHub, "Contact",
		foldAnswer(`["count"]`, 25, foldTotal(1000, 0, 1000), group(1, 250), group(2, 100), group(3, 50)), nil)
	out := Detect(f.in())
	s := signalByFamily(t, out, model.FamilyHub, model.FindingInsight)
	requireVerified(t, f, out, s)
	require.Equal(t, "a1 has 25% of the contact_at links on Contact.", textOf(s))
}

// foldStats are the totals of groups of (n, mean, var).
func foldStats(groups [][3]float64) (n, mean, variance float64) {
	for _, g := range groups {
		n += g[0]
		mean += g[0] * g[1]
	}
	mean /= n
	ss := 0.0
	for _, g := range groups {
		ss += (g[0]-1)*g[2] + g[0]*(g[1]-mean)*(g[1]-mean)
	}
	return n, mean, ss / (n - 1)
}

func TestOutlier(t *testing.T) {
	plans := map[string][3]float64{"pro": {40, 30, 4}, "basic": {100, 10, 4}, "team": {100, 10, 4}, "ent": {60, 10, 4}}
	order := []string{"basic", "team", "ent", "pro"}
	var gs [][3]float64
	var groups []string
	for _, p := range order {
		gs = append(gs, plans[p])
		groups = append(groups, foldGroup(fmt.Sprintf("%q", p), int(plans[p][0]), plans[p][0], plans[p][1], plans[p][2]))
	}
	n, mean, variance := foldStats(gs)
	f := newFixture()
	f.add("spread|Invoice|discount_pct|plan", model.FamilyOutlier, "Invoice",
		foldAnswer(`["count","mean","var_samp"]`, 4, foldTotal(int(n), 0, n, mean, variance), groups...), nil)
	out := Detect(f.in())
	s := signalByFamily(t, out, model.FamilyOutlier, model.FindingInsight)
	requireVerified(t, f, out, s)
	require.Equal(t, "pro stands out on discount_pct of Invoice: a mean of 30 against 12.7 overall.", textOf(s))

	t.Run("equal-variance groups are a null", func(t *testing.T) {
		var gs [][3]float64
		var groups []string
		for _, p := range []string{"a", "b", "c", "d"} {
			g := [3]float64{100, 10, 4}
			gs = append(gs, g)
			groups = append(groups, foldGroup(fmt.Sprintf("%q", p), 100, g[0], g[1], g[2]))
		}
		n, mean, variance := foldStats(gs)
		f := newFixture()
		f.add("spread|Invoice|discount_pct|plan", model.FamilyOutlier, "Invoice",
			foldAnswer(`["count","mean","var_samp"]`, 4, foldTotal(int(n), 0, n, mean, variance), groups...), nil)
		require.Empty(t, signalIDs(Detect(f.in())))
	})
	t.Run("small groups are not tested", func(t *testing.T) {
		gs := [][3]float64{{10, 30, 4}, {100, 10, 4}, {100, 10, 4}}
		var groups []string
		for i, g := range gs {
			groups = append(groups, foldGroup(fmt.Sprintf("%q", fmt.Sprint(i)), int(g[0]), g[0], g[1], g[2]))
		}
		n, mean, variance := foldStats(gs)
		f := newFixture()
		f.add("spread|Invoice|discount_pct|plan", model.FamilyOutlier, "Invoice",
			foldAnswer(`["count","mean","var_samp"]`, 3, foldTotal(int(n), 0, n, mean, variance), groups...), nil)
		require.Empty(t, signalIDs(Detect(f.in())))
	})
}

func TestCycleTime(t *testing.T) {
	f := newFixture()
	span := func(n, mean, variance float64, skipped int) []byte {
		return foldAnswer(`["count","mean","var_samp"]`, 0, foldTotal(int(n), skipped, n, mean, variance))
	}
	f.add("span|Invoice|issued_on|paid_on|0", model.FamilyCycleTime, "Invoice", span(100, 30, 25, 5), nil)
	f.add("span|Invoice|issued_on|paid_on|1", model.FamilyCycleTime, "Invoice", span(100, 20, 25, 5), nil)
	out := Detect(f.in())
	s := signalByFamily(t, out, model.FamilyCycleTime, model.FindingChange)
	requireVerified(t, f, out, s)
	require.Equal(t, model.DirUp, s.Dir)
	require.Equal(t, "Invoice take 30 days from issued_on to paid_on on average, from 20 days.", textOf(s))

	t.Run("a fall", func(t *testing.T) {
		f := newFixture()
		f.add("span|Invoice|issued_on|paid_on|0", model.FamilyCycleTime, "Invoice", span(100, 20, 25, 5), nil)
		f.add("span|Invoice|issued_on|paid_on|1", model.FamilyCycleTime, "Invoice", span(100, 30, 25, 5), nil)
		out := Detect(f.in())
		s := signalByFamily(t, out, model.FamilyCycleTime, model.FindingChange)
		require.Equal(t, model.DirDown, s.Dir)
		requireVerified(t, f, out, s)
	})
	t.Run("the engine leaves out a skipped count of none", func(t *testing.T) {
		f := newFixture()
		bare := func(n, mean, variance float64) []byte {
			return query(fmt.Sprintf(`{"kind":"fold","groups":[],"total_groups":0,"total":{"values":%d,"results":{"count":%v,"avg":%v,"var_samp":%v}}}`, int(n), n, mean, variance))
		}
		f.add("span|Invoice|issued_on|paid_on|0", model.FamilyCycleTime, "Invoice", bare(105, 14.7, 15.3), nil)
		f.add("span|Invoice|issued_on|paid_on|1", model.FamilyCycleTime, "Invoice", bare(109, 10.5, 10.8), nil)
		out := Detect(f.in())
		s := signalByFamily(t, out, model.FamilyCycleTime, model.FindingChange)
		requireVerified(t, f, out, s)
	})
	t.Run("half the dates are missing", func(t *testing.T) {
		f := newFixture()
		f.add("span|Invoice|issued_on|paid_on|0", model.FamilyCycleTime, "Invoice", span(100, 30, 25, 200), nil)
		f.add("span|Invoice|issued_on|paid_on|1", model.FamilyCycleTime, "Invoice", span(100, 20, 25, 5), nil)
		require.Empty(t, signalIDs(Detect(f.in())))
	})
	t.Run("a small shift", func(t *testing.T) {
		f := newFixture()
		f.add("span|Invoice|issued_on|paid_on|0", model.FamilyCycleTime, "Invoice", span(100, 21, 25, 5), nil)
		f.add("span|Invoice|issued_on|paid_on|1", model.FamilyCycleTime, "Invoice", span(100, 20, 25, 5), nil)
		require.Empty(t, signalIDs(Detect(f.in())))
	})
	t.Run("noise is not a change", func(t *testing.T) {
		f := newFixture()
		f.add("span|Invoice|issued_on|paid_on|0", model.FamilyCycleTime, "Invoice", span(40, 30, 900, 5), nil)
		f.add("span|Invoice|issued_on|paid_on|1", model.FamilyCycleTime, "Invoice", span(40, 20, 900, 5), nil)
		require.Empty(t, signalIDs(Detect(f.in())), "10 days on a standard deviation of 30 over 40 rows is not significant")
	})
}

func TestSegmentTrend(t *testing.T) {
	f := newFixture()
	f.add("values|Account|segment", model.FamilyMix, "Account", groupsAnswer(2, "Enterprise", 300, "SMB", 100), nil)
	for back, n := range map[int]int{0: 60, 1: 41, 2: 42, 3: 40, 4: 20} {
		k := segmentedKey(windowKey("Account", "created_on", back), "segment", "Enterprise")
		f.cur[k] = measure(k, model.FamilySegmentTrend, []string{"Account"}, countAnswer(n), newState, today)
	}
	out := Detect(f.in())
	s := signalByFamily(t, out, model.FamilySegmentTrend, model.FindingChange)
	requireVerified(t, f, out, s)
	require.Equal(t, "Enterprise Account by created_on: 60 in 30 days against 42 expected.", textOf(s))
}

func TestSourceGap(t *testing.T) {
	f := newFixture()
	f.add("count|Account", model.FamilyVolume, "Account", countAnswer(300), countAnswer(300))
	f.add("stated|Account|crm|", model.FamilySourceGap, "Account", countAnswer(200), countAnswer(180))
	f.add("stated|Account|billing|", model.FamilySourceGap, "Account", countAnswer(250), countAnswer(200))
	f.add("stated|Account|crm|billing", model.FamilySourceGap, "Account", countAnswer(30), countAnswer(30))
	out := Detect(f.in())
	s := signalByFamily(t, out, model.FamilySourceGap, model.FindingInsight)
	require.Equal(t, model.TabHealth, s.Tab)
	requireVerified(t, f, out, s)
	require.Equal(t, "30 Accounts stated by crm are not stated by billing, 15% of 200 Accounts.", textOf(s))

	t.Run("a source that states little is no gap", func(t *testing.T) {
		f := newFixture()
		f.add("count|Account", model.FamilyVolume, "Account", countAnswer(300), countAnswer(300))
		f.add("stated|Account|crm|", model.FamilySourceGap, "Account", countAnswer(200), countAnswer(100))
		f.add("stated|Account|billing|", model.FamilySourceGap, "Account", countAnswer(250), countAnswer(200))
		f.add("stated|Account|crm|billing", model.FamilySourceGap, "Account", countAnswer(30), countAnswer(30))
		require.Empty(t, signalIDs(Detect(f.in())))
	})
}

func TestGoalProgress(t *testing.T) {
	q := []byte(`{"start":{"type":"Invoice","where":[],"ids":null,"text":null},"return":{"count":{"distinct_at":null}}}`)
	g := Goal{ID: "g1", OntologyID: "o", Text: "Grow invoices", Status: GoalActive, Kind: Metric{Query: q, Pointer: "/count"}}
	f := newFixture()
	f.goals = []Goal{g}
	f.add("goal|g1", model.FamilyGoalProgress, "Invoice", countAnswer(560), countAnswer(412))
	out := Detect(f.in())
	s := signalByFamily(t, out, model.FamilyGoalProgress, model.FindingChange)
	requireVerified(t, f, out, s)
	require.Equal(t, "g1 went from 412 to 560.", textOf(s))

	t.Run("a goal that can't be measured", func(t *testing.T) {
		f := newFixture()
		f.goals = []Goal{g}
		f.add("goal|g1", model.FamilyGoalProgress, "Invoice", groupsAnswer(1, "x", 1), countAnswer(412))
		out := Detect(f.in())
		require.Empty(t, signalIDs(out))
		require.Equal(t, "the goal can't be measured", out.Notes[0].Why)
	})
}

// The plan reads a cohort window by window, each its own measure; the finding is the one a measure of parts gives, on
// the identity of the cohort and the window's first day, and a window that was not read ends the run of cohorts.
func TestCohortWindowsAreMeasuresOfTheirOwn(t *testing.T) {
	key := "cohort|Account|created_on|year|prop:renewed"
	build := func(skip ...int) *detectFixture {
		f := newFixture()
		for k, m := range cohortWindows(key, "Account", "created_on", 2020, []int{100, 100, 100, 100, 100}, []int{12, 45, 14, 15, 16}, skip...) {
			f.cur[k] = m
		}
		return f
	}
	f := build()
	out := Detect(f.in())
	s := signalByFamily(t, out, model.FamilyCohort, model.FindingInsight)
	ver := requireVerified(t, f, out, s)
	require.Equal(t, "The 2021-01-01 cohort of Account has 45% renewed, against 12% before it and 14% after.", textOf(s))
	require.Equal(t, []string{"cohort|Account|created_on|prop:renewed|2021-01-01"}, s.Identities)
	require.Len(t, ver.Candidate.Proof.Evidence, 3, "the cohort and its two neighbours, each a replayable read of its own measure")

	t.Run("a window that was not read ends the run", func(t *testing.T) {
		f := build(2) // 2022 missing: 2020 and 2021 are all that touch
		require.Empty(t, signalIDs(Detect(f.in())), "two cohorts are no run of four")
		f = build(4) // the newest is excluded anyway: 2020-2023 stay
		s := signalByFamily(t, Detect(f.in()), model.FamilyCohort, model.FindingInsight)
		require.Equal(t, "The 2021-01-01 cohort of Account has 45% renewed, against 12% before it and 14% after.", textOf(s))
	})
	t.Run("a window that failed is no window", func(t *testing.T) {
		f := build()
		w := f.cur["cohort|Account|created_on|year|prop:renewed|2022-01-01"]
		w.Outcome = Failed{Code: "budget"}
		f.cur[w.Key] = w
		require.Empty(t, signalIDs(Detect(f.in())))
	})
}

func TestCohort(t *testing.T) {
	key := "cohort|Account|created_on|year|prop:renewed"
	cohorts := func(f *detectFixture, xs ...int) {
		ns := make([]int, len(xs))
		for i := range ns {
			ns[i] = 100
		}
		f.cur[key] = cohortMeasure(key, "Account", "created_on", 2020, ns, xs)
	}
	f := newFixture()
	cohorts(f, 12, 30, 14, 15, 16)
	out := Detect(f.in())
	s := signalByFamily(t, out, model.FamilyCohort, model.FindingInsight)
	requireVerified(t, f, out, s)
	require.Equal(t, "The 2021-01-01 cohort of Account has 30% renewed, against 12% before it and 14% after.", textOf(s))
	p, _ := f.cur[key].Parts()
	require.Len(t, p, 5, "each cohort is a read of its own, as the engine plans it")
	var proof Proof
	for _, v := range []Verdict{Gate(s.Candidate(), f.run())} {
		proof = v.(Verified).Candidate.Proof
	}
	require.Len(t, proof.Evidence, 3, "the cohort and its two neighbours, each a replayable read")

	for name, xs := range map[string][]int{
		"equal shares":                  {20, 20, 20, 20, 20},
		"a monotone decline":            {40, 32, 24, 16, 8},
		"a monotone rise":               {8, 16, 24, 32, 40},
		"the newest cohort is excluded": {12, 14, 15, 16, 60},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture()
			cohorts(f, xs...)
			require.Empty(t, signalIDs(Detect(f.in())))
		})
	}
	t.Run("cohorts whose groups are not all there cannot be told", func(t *testing.T) {
		f := newFixture()
		cohorts(f, 12, 30, 14, 15, 16)
		parts, _ := f.cur[key].Parts()
		for i := range parts {
			parts[i].Answer = json.RawMessage(strings.Replace(string(parts[i].Answer), `"total_groups":2`, `"total_groups":25`, 1))
		}
		raw, _ := json.Marshal(map[string]any{"kind": "parts", "parts": parts})
		m := f.cur[key]
		m.Outcome = Answered{Answer: raw}
		f.cur[key] = m
		require.Empty(t, signalIDs(Detect(f.in())))
	})
	t.Run("a has outcome counts from the series of the born prop", func(t *testing.T) {
		hasKey := "cohort|Account|created_on|year|has:billed_to:out:Invoice"
		p := Planned{Key: hasKey, Identity: hasKey, Family: model.FamilyCohort, Types: []string{"Account"}, Basis: "b"}
		var outcomes []Outcome
		var requests []uint32
		for i, x := range []int{10, 45, 12, 14, 15} {
			from, to := fmt.Sprintf("%d-01-01", 2020+i), fmt.Sprintf("%d-01-01", 2021+i)
			q := fmt.Sprintf(`{"start":{"type":"Account","where":[{"prop":"created_on","op":">=","value":%q},{"prop":"created_on","op":"<","value":%q}]},"filters":[{"at":0,"has":{"via":"billed_to","dir":"out","to":"Invoice"}}],"return":{"count":{"distinct_at":0}}}`, from, to)
			if i == 0 {
				p.Query = json.RawMessage(q)
			} else {
				p.More = append(p.More, json.RawMessage(q))
			}
			outcomes = append(outcomes, Answered{Answer: json.RawMessage(fmt.Sprintf(`{"kind":"query","query_echo":%s,"result":{"kind":"count","count":%d},"stats":{"matched":1,"patterns":1,"terminal":"store"}}`, q, x))})
			requests = append(requests, 1)
		}
		m, err := NewMeasureOf(p, outcomes, Stamp{LoadID: testLoad, VersionID: testVersion, State: newState, AskedOn: today}, requests)
		require.NoError(t, err)
		build := func(withSeries bool) *detectFixture {
			f := newFixture()
			f.cur[hasKey] = m
			if withSeries {
				// 120 months from 2016-01, 100 entities born in each of the cohorts' years: 25, 25, 25 and 25 a quarter
				labels := monthLabels("2016-01-01", 120)
				counts := make([]int, 120)
				for i := range counts {
					counts[i] = 8
					if i >= 48 { // from 2020
						counts[i] = 0
						if i%3 == 0 {
							counts[i] = 100 / 4 * 1
						}
					}
				}
				f.cur["series|Account|created_on|month|count"] = measure("series|Account|created_on|month|count", model.FamilyLongTrend, []string{"Account"},
					seriesAnswer(GrainMonth, "2016-01-01", "2026-01-01", labels, counts, 0), newState, today)
			}
			return f
		}
		require.Empty(t, signalIDs(Detect(build(false).in())), "no series, no whole to take a share of")
		f := build(true)
		out := Detect(f.in())
		var found bool
		for _, s := range out.Signals {
			found = found || s.Family == model.FamilyCohort
		}
		require.True(t, found, "%v", signalIDs(out))
	})
}

// A first load has no baseline: the sources' shares are read as they stand, so a gap in the first data is found.
func TestSourceGapOnAFirstLoad(t *testing.T) {
	f := newFixture()
	f.add("count|Account", model.FamilyVolume, "Account", countAnswer(150), nil)
	f.add("stated|Account|crm|", model.FamilySourceGap, "Account", countAnswer(150), nil)
	f.add("stated|Account|billing|", model.FamilySourceGap, "Account", countAnswer(120), nil)
	f.add("stated|Account|crm|billing", model.FamilySourceGap, "Account", countAnswer(30), nil)
	out := Detect(f.in())
	s := signalByFamily(t, out, model.FamilySourceGap, model.FindingInsight)
	requireVerified(t, f, out, s)
	require.Equal(t, "30 Accounts stated by crm are not stated by billing, 20% of 150 Accounts.", textOf(s))

	t.Run("a source that states little is still no gap", func(t *testing.T) {
		f := newFixture()
		f.add("count|Account", model.FamilyVolume, "Account", countAnswer(150), nil)
		f.add("stated|Account|crm|", model.FamilySourceGap, "Account", countAnswer(150), nil)
		f.add("stated|Account|billing|", model.FamilySourceGap, "Account", countAnswer(40), nil)
		f.add("stated|Account|crm|billing", model.FamilySourceGap, "Account", countAnswer(30), nil)
		require.Empty(t, signalIDs(Detect(f.in())))
	})
}

// T3 of the VC fixture: companies first seen in 2020 to 2025 (80, 100, 80, 40, 20 and 15), 10, 50, 11, 5, 2 and 1 of them
// with a funding round. The totals come from the quarterly series of first_seen_on (the monthly window of five
// years does not reach 2020), and the 2021 cohort stands out at the z of a run that made 700 tests.
func quarterlyCohortTexts(t *testing.T, raised []int) []string {
	t.Helper()
	hasKey := "cohort|Company|first_seen_on|year|has:raised:out:FundingRound"
	p := Planned{Key: hasKey, Identity: hasKey, Family: model.FamilyCohort, Types: []string{"Company"}, Basis: "b"}
	var outcomes []Outcome
	var requests []uint32
	ns := []int{80, 100, 80, 40, 20, 15}
	for i, x := range raised {
		from, to := fmt.Sprintf("%d-01-01", 2020+i), fmt.Sprintf("%d-01-01", 2021+i)
		q := fmt.Sprintf(`{"start":{"type":"Company","where":[{"prop":"first_seen_on","op":">=","value":%q},{"prop":"first_seen_on","op":"<","value":%q}]},"filters":[{"at":0,"has":{"via":"raised","dir":"out","to":"FundingRound"}}],"return":{"count":{"distinct_at":0}}}`, from, to)
		if i == 0 {
			p.Query = json.RawMessage(q)
		} else {
			p.More = append(p.More, json.RawMessage(q))
		}
		outcomes = append(outcomes, Answered{Answer: json.RawMessage(fmt.Sprintf(`{"kind":"query","query_echo":%s,"result":{"kind":"count","count":%d},"stats":{"matched":1,"patterns":1,"terminal":"store"}}`, q, x))})
		requests = append(requests, 1)
	}
	m, err := NewMeasureOf(p, outcomes, Stamp{LoadID: testLoad, VersionID: testVersion, State: newState, AskedOn: today}, requests)
	require.NoError(t, err)
	f := newFixture()
	f.cur[hasKey] = m
	// 2016-Q4 to 2026-Q3: a cohort's companies fall evenly over its four quarters
	labels := make([]string, 40)
	counts := make([]int, 40)
	for i := range labels {
		year, quarter := 2016+(3+i)/4, (3+i)%4+1
		labels[i] = fmt.Sprintf("%d-Q%d", year, quarter)
		if year >= 2020 && year <= 2025 {
			counts[i] = ns[year-2020] / 4
		}
	}
	key := "series|Company|first_seen_on|quarter|count"
	f.cur[key] = measure(key, model.FamilyLongTrend, []string{"Company"}, seriesAnswer(GrainQuarter, "2016-10-01", "2026-10-01", labels, counts, 0), newState, today)
	for i := 0; i < 350; i++ { // the tests of the other series a run holds: z_open for m = 700
		k := fmt.Sprintf("series|Deal|d%d|month|days:x", i)
		f.cur[k] = measure(k, model.FamilyLongTrend, []string{"Deal"}, countAnswer(3), newState, today)
	}
	out := Detect(f.in())
	var texts []string
	for _, s := range out.Signals {
		if s.Family == model.FamilyCohort {
			requireVerified(t, f, out, s)
			texts = append(texts, textOf(s))
		}
	}
	return texts
}

func TestCohortStandsOutOfQuarterlyTotalsAtTheZOfAWideRun(t *testing.T) {
	texts := quarterlyCohortTexts(t, []int{10, 50, 11, 5, 2, 1})
	require.Equal(t, 1, len(texts), "%v", texts)
	require.Contains(t, texts[0], "2021")
}

// CONFLICT T3: the plan's 30% against 12% and 14% is 30, 10 and 11 of 100, 80 and 80 companies, z = 2.8 and 2.6: under
// z_open of a run of hundreds of tests, whatever the read and the totals.
func TestThePlansT3SharesDoNotReachZOpenAtFourHundredCompanies(t *testing.T) {
	require.Empty(t, quarterlyCohortTexts(t, []int{10, 30, 11, 5, 2, 1}))
}
