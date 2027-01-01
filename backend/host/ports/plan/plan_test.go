package plan

import (
	"reflect"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/config"
)

const (
	proPlan = "foundry-pro"
	maxPlan = "foundry-max"
)

// catalogSelling is the default catalog with Pro and Max sold under these
// Autumn plans; an empty id leaves that plan unsold.
func catalogSelling(t *testing.T, pro, max string) *Catalog {
	t.Helper()
	plans := config.DefaultPlans()
	plans[1].AutumnPlanID, plans[2].AutumnPlanID = pro, max
	c, err := NewCatalog(plans)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestFoundryCatalog(t *testing.T) {
	// A billing system names the sold plans only; Free is no plan of its.
	t.Run("finds a sold plan by its billing plan", func(t *testing.T) {
		c := catalogSelling(t, proPlan, "")
		if got := c.ByAutumnPlan(proPlan); got == nil || got.Code != "pro" {
			t.Fatalf("ByAutumnPlan(%s) = %+v, want pro", proPlan, got)
		}
		if got := c.ByAutumnPlan(""); got != nil {
			t.Fatalf("ByAutumnPlan(\"\") = %+v, want none", got)
		}
		if got := c.ByAutumnPlan(maxPlan); got != nil {
			t.Fatalf("ByAutumnPlan(%s) = %+v, want none: max is not sold", maxPlan, got)
		}
	})
	// The sync rules the scheduler reads come straight from the entry.
	t.Run("carries each plan's sync rules", func(t *testing.T) {
		max := catalogSelling(t, proPlan, maxPlan).Get("max")
		if max.Sync.Every != 15*time.Minute || !max.Sync.Allows(CaptureLog) || max.Rank != 2 {
			t.Fatalf("max = %+v", max)
		}
		if free := catalogSelling(t, proPlan, maxPlan).Free(); free.Sync.Allows(CaptureCursor) || free.Sold() {
			t.Fatalf("free = %+v", free)
		}
	})
}

func TestSyncInterval(t *testing.T) {
	rules := SyncRules{Every: 6 * time.Hour, Shortest: 15 * time.Minute}
	seconds := func(n int) *int { return &n }
	for _, c := range []struct {
		name   string
		choice *int
		floor  time.Duration
		want   time.Duration
		ok     bool
	}{
		{"the plan's interval", nil, 0, 6 * time.Hour, true},
		{"a negative choice is the plan's", seconds(-1), 0, 6 * time.Hour, true},
		{"the owner's choice", seconds(3600), 0, time.Hour, true},
		{"never below the plan's shortest", seconds(60), 0, 15 * time.Minute, true},
		{"never below the kind's floor", seconds(1800), time.Hour, time.Hour, true},
		{"the floor over the plan's interval", nil, 12 * time.Hour, 12 * time.Hour, true},
		{"manual only", seconds(0), time.Hour, 0, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, ok := rules.Interval(c.choice, c.floor)
			if got != c.want || ok != c.ok {
				t.Fatalf("Interval = %v, %v; want %v, %v", got, ok, c.want, c.ok)
			}
		})
	}
}

// Each plan state's allowance: how much, counted from when, and when it starts
// over, if anything says it will.
func TestAIAllowance(t *testing.T) {
	plans := config.DefaultPlans()
	for i := range plans {
		plans[i].AIAllowanceUSD = float64(i + 1)
	}
	c, err := NewCatalog(plans)
	if err != nil {
		t.Fatal(err)
	}
	const trial, free, pro = 500_000, 1_000_000, 2_000_000
	at := func(month time.Month, day, hour, minute, second int) time.Time {
		return time.Date(2030, month, day, hour, minute, second, 0, time.UTC)
	}
	resets := func(t time.Time) *time.Time { return &t }
	start, end := at(3, 14, 9, 30, 0), at(4, 14, 9, 30, 0)
	scheduled := Included{Trial: &Trialing{Start: start, End: end}}
	for name, tc := range map[string]struct {
		plan  string
		state State
		now   time.Time
		want  Allowance
	}{
		"free":                               {"free", Included{}, at(3, 20, 1, 0, 0), Allowance{free, at(3, 1, 0, 0, 0), resets(at(4, 1, 0, 0, 0))}},
		"free, a month's first instant":      {"free", Included{}, at(3, 1, 0, 0, 0), Allowance{free, at(3, 1, 0, 0, 0), resets(at(4, 1, 0, 0, 0))}},
		"free, a month's last second":        {"free", Included{}, at(3, 31, 23, 59, 59), Allowance{free, at(3, 1, 0, 0, 0), resets(at(4, 1, 0, 0, 0))}},
		"free, over the new year":            {"free", Included{}, at(12, 31, 23, 59, 59), Allowance{free, at(12, 1, 0, 0, 0), resets(at(13, 1, 0, 0, 0))}},
		"free, in another zone's next month": {"free", Included{}, at(3, 31, 23, 0, 0).In(time.FixedZone("", 2*3600)), Allowance{free, at(3, 1, 0, 0, 0), resets(at(4, 1, 0, 0, 0))}},
		"a trial to come this month":         {"free", scheduled, start.Add(-time.Second), Allowance{free, at(3, 1, 0, 0, 0), resets(start)}},
		"a trial to come next month":         {"free", scheduled, at(2, 20, 0, 0, 0), Allowance{free, at(2, 1, 0, 0, 0), resets(at(3, 1, 0, 0, 0))}},
		"a trial due, not begun":             {"free", scheduled, start, Allowance{free, at(3, 1, 0, 0, 0), resets(at(4, 1, 0, 0, 0))}},
		"on trial":                           {"pro", Trialing{start, end}, start, Allowance{trial, start, nil}},
		"on trial, its last second":          {"pro", Trialing{start, end}, end.Add(-time.Second), Allowance{trial, start, nil}},
		"paid":                               {"pro", Paid{Start: start, End: end}, start, Allowance{pro, start, resets(end)}},
		"paid, its period's last second":     {"pro", Paid{Start: start, End: end}, end.Add(-time.Second), Allowance{pro, start, resets(end)}},
		"paid, its renewal not reported":     {"pro", Paid{Start: start, End: end}, end, Allowance{pro, start, nil}},
		"paid, past due":                     {"pro", Paid{Start: start, End: end, PastDue: true}, start, Allowance{pro, start, resets(end)}},
		"cancelling, then nothing":           {"pro", Paid{Start: start, End: end, Cancelling: true}, start, Allowance{pro, start, nil}},
		"cancelling, then another plan":      {"pro", Paid{Start: start, End: end, Cancelling: true, Next: c.Free()}, start, Allowance{pro, start, resets(end)}},
		"a trial over":                       {"pro", Ended{start, end, TrialOver{}}, end, Allowance{trial, start, nil}},
		"a paid plan over":                   {"pro", Ended{start, end, PaidOver{}}, end, Allowance{pro, start, nil}},
		"no trial, as its owner had one":     {"pro", Ended{start, start, PersonHadTrial{}}, end, Allowance{0, start, nil}},
		"no trial, as its company had one":   {"pro", Ended{start, start, CompanyHadTrial{"acme.example"}}, end, Allowance{0, start, nil}},
	} {
		t.Run(name, func(t *testing.T) {
			got := Status{Plan: c.Get(tc.plan), State: tc.state}.AIAllowance(trial, tc.now)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("AIAllowance = %+v (resets %v), want %+v (resets %v)", got, got.ResetsAt, tc.want, tc.want.ResetsAt)
			}
		})
	}
}
