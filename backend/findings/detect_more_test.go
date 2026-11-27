package findings

import (
	"fmt"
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
		k := fmt.Sprintf("segmented|segment|Enterprise|window|Account|created_on|%d|30", back)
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

func TestCohort(t *testing.T) {
	cohort := func(xs ...int) []byte {
		bs := ""
		for i, x := range xs {
			if i > 0 {
				bs += ","
			}
			bs += fmt.Sprintf(`{"bucket":"%d","n":100,"x":%d}`, 2020+i, x)
		}
		return []byte(`{"kind":"cohort","buckets":[` + bs + `]}`)
	}
	f := newFixture()
	f.add("cohort|Account|created_on|year|prop:renewed", model.FamilyCohort, "Account", cohort(12, 30, 14, 15, 16), nil)
	out := Detect(f.in())
	s := signalByFamily(t, out, model.FamilyCohort, model.FindingInsight)
	requireVerified(t, f, out, s)
	require.Equal(t, "The 2021 cohort of Account has 30% renewed, against 12% before it and 14% after.", textOf(s))

	for name, xs := range map[string][]int{
		"equal shares":                  {20, 20, 20, 20, 20},
		"a monotone decline":            {40, 32, 24, 16, 8},
		"a monotone rise":               {8, 16, 24, 32, 40},
		"the newest cohort is excluded": {12, 14, 15, 16, 60},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture()
			f.add("cohort|Account|created_on|year|prop:renewed", model.FamilyCohort, "Account", cohort(xs...), nil)
			require.Empty(t, signalIDs(Detect(f.in())))
		})
	}
}
