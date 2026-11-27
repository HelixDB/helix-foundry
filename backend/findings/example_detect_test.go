package findings

import (
	"fmt"
	"math"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// One example per detector: the text of the finding hand-written answers produce.

func exampleSay(f *detectFixture, fam model.FindingFamily, kind model.FindingKind) {
	out := Detect(f.in())
	for _, s := range out.Signals {
		if s.Family == fam && s.Kind == kind {
			fmt.Println(textOf(s))
			return
		}
	}
	fmt.Println("nothing")
}

func ExampleDetect_volume() {
	f := newFixture()
	f.add("count|Invoice", model.FamilyVolume, "Invoice", countAnswer(560), countAnswer(412))
	exampleSay(f, model.FamilyVolume, model.FindingChange)
	// Output: Invoice rows went from 412 to 560 (35.9%).
}

func ExampleDetect_breaks() {
	f := newFixture()
	f.add("count|Ticket", model.FamilyVolume, "Ticket", countAnswer(400), countAnswer(400))
	f.add("breaks|Ticket|ticket_closed_after_opened", model.FamilyBreaks, "Ticket", countAnswer(40), countAnswer(8))
	exampleSay(f, model.FamilyBreaks, model.FindingInsight)
	// Output: 40 Tickets break ticket_closed_after_opened, 10% of 400 Tickets.
}

func ExampleDetect_mix() {
	f := newFixture()
	f.add("count|Account", model.FamilyVolume, "Account", countAnswer(500), countAnswer(450))
	f.add("values|Account|segment", model.FamilyMix, "Account", groupsAnswer(2, "Enterprise", 250, "SMB", 250), groupsAnswer(2, "Enterprise", 150, "SMB", 300))
	exampleSay(f, model.FamilyMix, model.FindingChange)
	// Output: The mix of segment on Account shifted: Enterprise went from 33.3% to 50% (16.7 pp).
}

func ExampleDetect_trend() {
	f := newFixture()
	for back, n := range map[int]int{0: 60, 1: 41, 2: 42, 3: 40, 4: 20} {
		k := windowKey("Invoice", "issued_on", back)
		f.cur[k] = measure(k, model.FamilyTrend, []string{"Invoice"}, countAnswer(n), newState, today)
	}
	exampleSay(f, model.FamilyTrend, model.FindingChange)
	// Output: Invoice with a issued_on in the latest 30 days: 60 against 42 expected.
}

func ExampleDetect_freshness() {
	f := newFixture()
	f.ends["MonthlyUsage"] = today
	newest := func(day string) []byte { return rowsAnswer(1, `{"cells":["`+day+`"]}`) }
	f.add("newest|MonthlyUsage|month", model.FamilyFreshness, "MonthlyUsage", newest("2026-09-01"), newest("2026-10-20"))
	exampleSay(f, model.FamilyFreshness, model.FindingInsight)
	// Output: MonthlyUsage stopped arriving: the newest month is 2026-09-01, 56 days before the data's end.
}

func ExampleDetect_coverage() {
	f := newFixture()
	f.add("count|Invoice", model.FamilyVolume, "Invoice", countAnswer(100), countAnswer(100))
	f.add("lacks|Invoice|invoice_for|out|Account", model.FamilyCoverage, "Invoice", countAnswer(25), countAnswer(3))
	exampleSay(f, model.FamilyCoverage, model.FindingInsight)
	// Output: 25 Invoices lack invoice_for, 25% of 100 Invoices.
}

func ExampleDetect_flags() {
	f := newFixture()
	f.add("count|Invoice", model.FamilyVolume, "Invoice", countAnswer(400), countAnswer(400))
	f.add("holds|late_payer|Invoice", model.FamilyFlags, "Invoice", countAnswer(60), countAnswer(60))
	exampleSay(f, model.FamilyFlags, model.FindingInsight)
	// Output: 60 Invoices are late_payer, 15% of 400 Invoices.
}

func ExampleDetect_concentration() {
	f := newFixture()
	f.add("share|Invoice|amount_usd", model.FamilyConcentration, "Invoice",
		foldAnswer(`["sum"]`, 12, foldTotal(1000, 0, 1000), entityGroups(true, 380, 90, 80, 70, 60, 50, 40, 30, 20, 10)...), nil)
	exampleSay(f, model.FamilyConcentration, model.FindingInsight)
	// Output: a1 holds 38% of amount_usd on Invoice.
}

func ExampleDetect_outlier() {
	gs := [][3]float64{{100, 10, 4}, {100, 10, 4}, {60, 10, 4}, {40, 30, 4}}
	var groups []string
	for i, g := range gs {
		groups = append(groups, foldGroup(fmt.Sprintf("%q", []string{"basic", "team", "ent", "pro"}[i]), int(g[0]), g[0], g[1], g[2]))
	}
	n, mean, variance := foldStats(gs)
	f := newFixture()
	f.add("spread|Invoice|discount_pct|plan", model.FamilyOutlier, "Invoice",
		foldAnswer(`["count","mean","var_samp"]`, 4, foldTotal(int(n), 0, n, mean, variance), groups...), nil)
	exampleSay(f, model.FamilyOutlier, model.FindingInsight)
	// Output: pro stands out on discount_pct of Invoice: a mean of 30 against 12.7 overall.
}

func ExampleDetect_cycleTime() {
	f := newFixture()
	span := func(mean float64) []byte {
		return foldAnswer(`["count","mean","var_samp"]`, 0, foldTotal(100, 5, 100, mean, 25))
	}
	f.add("span|Invoice|issued_on|paid_on|0", model.FamilyCycleTime, "Invoice", span(30), nil)
	f.add("span|Invoice|issued_on|paid_on|1", model.FamilyCycleTime, "Invoice", span(20), nil)
	exampleSay(f, model.FamilyCycleTime, model.FindingChange)
	// Output: Invoice take 30 days from issued_on to paid_on on average, from 20 days.
}

func ExampleDetect_segmentTrend() {
	f := newFixture()
	f.add("values|Account|segment", model.FamilyMix, "Account", groupsAnswer(2, "Enterprise", 300, "SMB", 100), nil)
	for back, n := range map[int]int{0: 60, 1: 41, 2: 42, 3: 40, 4: 20} {
		k := fmt.Sprintf("segmented|segment|Enterprise|window|Account|created_on|%d|30", back)
		f.cur[k] = measure(k, model.FamilySegmentTrend, []string{"Account"}, countAnswer(n), newState, today)
	}
	exampleSay(f, model.FamilySegmentTrend, model.FindingChange)
	// Output: Enterprise Account by created_on: 60 in 30 days against 42 expected.
}

func ExampleDetect_hub() {
	f := newFixture()
	g := func(i, n int) string { return foldGroup(entityValue("Account", fmt.Sprintf("a%d", i)), n, float64(n)) }
	f.add("degree|Contact|contact_at|out|Account", model.FamilyHub, "Contact", foldAnswer(`["count"]`, 25, foldTotal(1000, 0, 1000), g(1, 250), g(2, 100)), nil)
	exampleSay(f, model.FamilyHub, model.FindingInsight)
	// Output: a1 has 25% of the contact_at links on Contact.
}

func ExampleDetect_sourceGap() {
	f := newFixture()
	f.add("count|Account", model.FamilyVolume, "Account", countAnswer(300), countAnswer(300))
	f.add("stated|Account|crm|", model.FamilySourceGap, "Account", countAnswer(200), countAnswer(180))
	f.add("stated|Account|billing|", model.FamilySourceGap, "Account", countAnswer(250), countAnswer(200))
	f.add("stated|Account|crm|billing", model.FamilySourceGap, "Account", countAnswer(30), countAnswer(30))
	exampleSay(f, model.FamilySourceGap, model.FindingInsight)
	// Output: 30 Accounts stated by crm are not stated by billing, 15% of 200 Accounts.
}

func ExampleDetect_goalProgress() {
	q := []byte(`{"start":{"type":"Invoice","where":[],"ids":null,"text":null},"return":{"count":{"distinct_at":null}}}`)
	f := newFixture()
	f.goals = []Goal{{ID: "g1", Status: GoalActive, Kind: Metric{Query: q, Pointer: "/count"}}}
	f.add("goal|g1", model.FamilyGoalProgress, "Invoice", countAnswer(560), countAnswer(412))
	exampleSay(f, model.FamilyGoalProgress, model.FindingChange)
	// Output: g1 went from 412 to 560.
}

func ExampleDetect_longTrend() {
	// five years of monthly tickets, +25% a year, with a yearly season
	f, _ := longFixture(60, func(i int) float64 {
		return 40 * (1 + 0.25*float64(i)/12) * (1 + 0.3*math.Sin(2*math.Pi*float64(i)/12))
	})
	exampleSay(f, model.FamilyLongTrend, model.FindingInsight)
	// Output: opened_on on Ticket has risen for 5 years, 16.3% a year.
}

func ExampleDetect_cohort() {
	cohort := []byte(`{"kind":"cohort","buckets":[{"bucket":"2020","n":100,"x":12},{"bucket":"2021","n":100,"x":30},{"bucket":"2022","n":100,"x":14},{"bucket":"2023","n":100,"x":15},{"bucket":"2024","n":100,"x":16}]}`)
	f := newFixture()
	f.add("cohort|Account|created_on|year|prop:renewed", model.FamilyCohort, "Account", cohort, nil)
	exampleSay(f, model.FamilyCohort, model.FindingInsight)
	// Output: The 2021 cohort of Account has 30% renewed, against 12% before it and 14% after.
}
