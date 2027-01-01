package allowance

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/host/ports/plan"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
)

var (
	from  = time.Date(2030, 3, 10, 0, 0, 0, 0, time.UTC)
	start = time.Date(2030, 3, 14, 9, 30, 0, 0, time.UTC)
	end   = time.Date(2030, 4, 14, 9, 30, 0, 0, time.UTC)
	now   = time.Date(2030, 3, 20, 12, 0, 0, 0, time.UTC)
)

// selling is a deployment whose trial, Free, Pro and Max include 1, 2, 10 and
// 50 dollars of AI from `from` on, and its catalog.
func selling(t *testing.T) (config.Billing, *plan.Catalog) {
	t.Helper()
	b := config.Billing{Plans: config.DefaultPlans(), AllowanceFrom: from, TrialAIAllowanceUSD: 1}
	b.Plans[1].AutumnPlanID, b.Plans[2].AutumnPlanID = "foundry-pro", "foundry-max"
	for i, usd := range []float64{2, 10, 50} {
		b.Plans[i].AIAllowanceUSD = usd
	}
	c, err := plan.NewCatalog(b.Plans)
	if err != nil {
		t.Fatal(err)
	}
	return b, c
}

// host is the billing system: one workspace's plan, or its failure.
type host struct {
	status plan.Status
	err    error
	reads  int
}

func (h *host) Status(context.Context, string) (plan.Status, error) {
	h.reads++
	return h.status, h.err
}

// ledger has counted work at spent and held, and keeps each limit it was
// asked under.
type ledger struct {
	Ledger
	spent, held int64
	err         error
	limits      []*model.AILimit
	opened      []model.AISpend
	sums        int
}

func (l *ledger) OpenFoundryAISpend(_ context.Context, a model.AISpend, limit *model.AILimit) (int64, error) {
	l.limits = append(l.limits, limit)
	switch {
	case l.err != nil:
		return 0, l.err
	case limit != nil && l.spent >= limit.Micros:
		return 0, store.ErrAIUsedUp
	case limit != nil && l.spent+l.held >= limit.Micros:
		return 0, store.ErrAIHeld
	}
	l.opened = append(l.opened, a)
	return a.AskMicros, nil
}

func (l *ledger) SumFoundryAISpend(context.Context, string, time.Time) (map[model.AIWork]model.AISpent, error) {
	l.sums++
	return map[model.AIWork]model.AISpent{
		model.AIWorkQuestion: {Micros: l.spent, CountedMicros: l.spent + l.held}, model.AIWorkLoad: {},
	}, l.err
}

func meter(b config.Billing, l *ledger, h ai.PlanReader, at time.Time) *Meter {
	m := NewMeter(b, l, ai.NewPlans(h))
	m.now = func() time.Time { return at }
	return m
}

func question(payer model.AIPayer) Run {
	return Run{WorkspaceID: "w", SubjectID: "q", Work: model.AIWorkQuestion, Payer: payer, HoldMicros: 500_000}
}

// Every plan state's workspace is held to its own allowance, counted from
// when its state says and never from before allowance_from, and told what it
// can go on with once it is spent.
func TestMeterLimits(t *testing.T) {
	b, catalog := selling(t)
	free, pro, most := catalog.Free(), catalog.Get("pro"), catalog.Get("max")
	nextMonth := time.Date(2030, 4, 1, 0, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		status  plan.Status
		limit   model.AILimit
		resets  *time.Time
		upgrade string
	}{
		"free, the month began before the switch": {plan.Status{Plan: free, State: plan.Included{}}, model.AILimit{Micros: 2_000_000, Since: from}, &nextMonth, "Pro"},
		"on trial":               {plan.Status{Plan: pro, State: plan.Trialing{Start: start, End: end}}, model.AILimit{Micros: 1_000_000, Since: start}, nil, "Max"},
		"on a trial from before": {plan.Status{Plan: pro, State: plan.Trialing{Start: from.Add(-time.Hour), End: end}}, model.AILimit{Micros: 1_000_000, Since: from}, nil, "Max"},
		"on Pro":                 {plan.Status{Plan: pro, State: plan.Paid{Start: start, End: end}}, model.AILimit{Micros: 10_000_000, Since: start}, &end, "Max"},
		"on Max":                 {plan.Status{Plan: most, State: plan.Paid{Start: start, End: end}}, model.AILimit{Micros: 50_000_000, Since: start}, &end, ""},
		"on Pro, cancelled":      {plan.Status{Plan: pro, State: plan.Paid{Start: start, End: end, Cancelling: true}}, model.AILimit{Micros: 10_000_000, Since: start}, nil, "Max"},
		"its trial over":         {plan.Status{Plan: pro, State: plan.Ended{Start: start, End: now, Why: plan.TrialOver{}}}, model.AILimit{Micros: 1_000_000, Since: start}, nil, "Max"},
		"its plan over":          {plan.Status{Plan: pro, State: plan.Ended{Start: start, End: now, Why: plan.PaidOver{}}}, model.AILimit{Micros: 10_000_000, Since: start}, nil, "Max"},
		"refused a trial, no AI": {plan.Status{Plan: pro, State: plan.Ended{Start: start, End: start, Why: plan.PersonHadTrial{}}}, model.AILimit{Micros: 0, Since: start}, nil, "Max"},
	} {
		t.Run(name, func(t *testing.T) {
			refused := UsedUp{Plan: c.status, ResetsAt: c.resets, Upgrade: c.upgrade}
			if c.limit.Micros > 0 {
				l := &ledger{spent: c.limit.Micros - 1}
				opened, err := meter(b, l, &host{status: c.status}, now).Open(t.Context(), question(model.AIPayerHelix))
				if got, ok := opened.(Admitted); err != nil || !ok || got.GrantMicros != 500_000 || got.id != l.opened[0].ID {
					t.Fatalf("with a micro left: %+v, %v", opened, err)
				}
				if !reflect.DeepEqual(l.limits, []*model.AILimit{&c.limit}) {
					t.Fatalf("limits %+v, want %+v", l.limits, c.limit)
				}
				l.held = 1
				if opened, err := meter(b, l, &host{status: c.status}, now).Open(t.Context(), question(model.AIPayerHelix)); err != nil || opened != (Held{}) {
					t.Fatalf("the last micro held: %+v, %v", opened, err)
				}
				s, err := meter(b, l, &host{status: c.status}, now).Status(t.Context(), "w")
				if err != nil || s.UsedUp != nil || s.SpentMicros != l.spent {
					t.Fatalf("Status with a micro left: %+v, %v", s, err)
				}
			}
			l := &ledger{spent: c.limit.Micros}
			opened, err := meter(b, l, &host{status: c.status}, now).Open(t.Context(), question(model.AIPayerHelix))
			if err != nil || !reflect.DeepEqual(opened, refused) {
				t.Fatalf("spent: %+v, %v; want %+v", opened, err, refused)
			}
			s, err := meter(b, l, &host{status: c.status}, now).Status(t.Context(), "w")
			want := &Status{Plan: c.status, Allowance: plan.Allowance{Micros: c.limit.Micros, Since: c.limit.Since, ResetsAt: c.resets},
				SpentMicros: l.spent, ByWork: map[model.AIWork]int64{model.AIWorkQuestion: l.spent, model.AIWorkLoad: 0}, UsedUp: &refused}
			if err != nil || !reflect.DeepEqual(s, want) {
				t.Fatalf("Status = %+v, %v; want %+v", s, err, want)
			}
		})
	}
}

// choice is the key a workspace's new work runs on, or that it can't be read.
type choice struct {
	source ai.Source
	err    error
}

func (c choice) Choice(context.Context, string) (ai.Resolved, error) {
	return ai.Resolved{Source: c.source}, c.err
}

// Work about to be queued stands where its workspace does, unless it would
// run on another key than Helix's or nothing limits the workspace, whose key
// isn't even read.
func TestMeterNewWork(t *testing.T) {
	b, catalog := selling(t)
	paid := plan.Status{Plan: catalog.Get("pro"), State: plan.Paid{Start: start, End: end}}
	used := &ledger{spent: 10_000_000}
	away := errors.New("away")
	for name, c := range map[string]struct {
		at      time.Time
		ledger  *ledger
		choice  choice
		stands  bool
		usedUp  bool
		wantErr error
	}{
		"used up":                       {at: now, ledger: used, choice: choice{source: ai.SourceHelix}, stands: true, usedUp: true},
		"with some left":                {at: now, ledger: &ledger{spent: 9_999_999}, choice: choice{source: ai.SourceHelix}, stands: true},
		"used up, on its own key":       {at: now, ledger: used, choice: choice{source: ai.SourceWorkspace}},
		"used up, its own key paused":   {at: now, ledger: used, choice: choice{err: ai.ErrProRequired}},
		"used up, no provider at all":   {at: now, ledger: used, choice: choice{err: fmt.Errorf("resolve: %w", ai.ErrNotConfigured)}},
		"used up, before the switch":    {at: from.Add(-time.Second), ledger: used, choice: choice{err: away}},
		"its spend can't be read":       {at: now, ledger: &ledger{err: away}, choice: choice{source: ai.SourceHelix}, wantErr: away},
		"whose key it is can't be read": {at: now, ledger: used, choice: choice{err: away}, wantErr: away},
	} {
		t.Run(name, func(t *testing.T) {
			s, err := meter(b, c.ledger, &host{status: paid}, c.at).NewWork(t.Context(), c.choice, "w")
			if !errors.Is(err, c.wantErr) || (s != nil) != c.stands || s != nil && (s.UsedUp != nil) != c.usedUp {
				t.Fatalf("NewWork = %+v, %v", s, err)
			}
		})
	}
}

// What nothing limits is recorded all the same, however much was spent: work
// on a key that isn't Helix's, work that must not stop, any work until the
// switch has passed or where no plan is sold, and any while the billing
// system is away.
func TestMeterAdmitsUnlimited(t *testing.T) {
	b, catalog := selling(t)
	paid := plan.Status{Plan: catalog.Get("pro"), State: plan.Paid{Start: start, End: end}}
	ended := plan.Status{Plan: catalog.Get("pro"), State: plan.Ended{Start: start, End: now, Why: plan.PaidOver{}}}
	always := question(model.AIPayerHelix)
	always.Always = true
	undated := b
	undated.AllowanceFrom = time.Time{}
	for name, c := range map[string]struct {
		billing config.Billing
		host    ai.PlanReader
		at      time.Time
		run     Run
		// reads is how often it asked for the plan; whole workspaces that
		// nothing limits have no Status.
		reads     int
		unlimited bool
	}{
		"the workspace's own key":   {b, &host{status: paid}, now, question(model.AIPayerWorkspace), 0, false},
		"an install's key":          {b, &host{status: paid}, now, question(model.AIPayerInstall), 0, false},
		"work that must not stop":   {b, &host{status: paid}, now, always, 0, false},
		"and once the plan ended":   {b, &host{status: ended}, now, always, 0, false},
		"no date":                   {undated, &host{status: paid}, now, question(model.AIPayerHelix), 0, true},
		"a second before the date":  {b, &host{status: paid}, from.Add(-time.Second), question(model.AIPayerHelix), 0, true},
		"no plan sold":              {b, nil, now, question(model.AIPayerHelix), 0, true},
		"a plan that can't be read": {b, &host{err: errors.New("away")}, now, question(model.AIPayerHelix), 1, true},
	} {
		t.Run(name, func(t *testing.T) {
			l := &ledger{spent: 1_000_000_000}
			m := meter(c.billing, l, c.host, c.at)
			opened, err := m.Open(t.Context(), c.run)
			if got, ok := opened.(Admitted); err != nil || !ok || got.GrantMicros != c.run.HoldMicros {
				t.Fatalf("Open = %+v, %v", opened, err)
			}
			if len(l.limits) != 1 || l.limits[0] != nil || l.sums != 0 {
				t.Fatalf("limits %v and %d sums, want one recording under no limit", l.limits, l.sums)
			}
			want := model.AISpend{ID: l.opened[0].ID, WorkspaceID: "w", SubjectID: "q", Work: model.AIWorkQuestion, Payer: c.run.Payer, AskMicros: 500_000}
			if l.opened[0] != want || want.ID == "" {
				t.Fatalf("recorded %+v, want %+v", l.opened[0], want)
			}
			if h, ok := c.host.(*host); ok && h.reads != c.reads {
				t.Fatalf("%d plan reads, want %d", h.reads, c.reads)
			}
			s, err := m.Status(t.Context(), "w")
			if err != nil || (s == nil) != c.unlimited {
				t.Fatalf("Status = %+v, %v", s, err)
			}
		})
	}
	// The switch's own first instant limits.
	l := &ledger{spent: 1_000_000_000}
	if opened, err := meter(b, l, &host{status: paid}, from).Open(t.Context(), question(model.AIPayerHelix)); err != nil || reflect.TypeOf(opened) != reflect.TypeFor[UsedUp]() {
		t.Fatalf("at the date: %+v, %v", opened, err)
	}
}

// A plan read a moment ago may admit, never refuse: a refusal reads it again,
// so an upgrade another process saw happen counts here at once. One that
// can't be read again refuses no one.
func TestMeterRefusesOnAFreshPlan(t *testing.T) {
	b, catalog := selling(t)
	pro := plan.Status{Plan: catalog.Get("pro"), State: plan.Paid{Start: start, End: end}}
	upgraded := plan.Status{Plan: catalog.Get("max"), State: plan.Paid{Start: start, End: end}}
	asks := map[string]func(*Meter) (stopped bool, err error){
		"Open": func(m *Meter) (bool, error) {
			opened, err := m.Open(context.Background(), question(model.AIPayerHelix))
			_, admitted := opened.(Admitted)
			return !admitted, err
		},
		"Status": func(m *Meter) (bool, error) {
			s, err := m.Status(context.Background(), "w")
			return s != nil && s.UsedUp != nil, err
		},
	}
	for name, ask := range asks {
		t.Run(name, func(t *testing.T) {
			h, l := &host{status: pro}, &ledger{spent: 1}
			m := meter(b, l, h, now)
			step := func(what string, stopped bool, reads int) {
				t.Helper()
				if got, err := ask(m); err != nil || got != stopped {
					t.Fatalf("%s: stopped %v, %v", what, got, err)
				}
				if h.reads != reads {
					t.Fatalf("%s: %d plan reads, want %d", what, h.reads, reads)
				}
			}
			step("first", false, 1)
			step("again within a minute", false, 1)
			l.spent = 10_000_000
			step("used up", true, 2)
			step("still used up", true, 3)
			h.status = upgraded
			step("upgraded", false, 4)
			step("and again", false, 4)
			l.spent = 50_000_000
			h.err = errors.New("away")
			step("used up, billing away", false, 5)
		})
	}
	// Work held by others is decided on the plan as it is now too.
	h, l := &host{status: pro}, &ledger{}
	m := meter(b, l, h, now)
	if _, err := m.Open(t.Context(), question(model.AIPayerHelix)); err != nil {
		t.Fatal(err)
	}
	l.held, h.status = 10_000_000, upgraded
	if opened, err := m.Open(t.Context(), question(model.AIPayerHelix)); err != nil || opened == (Held{}) {
		t.Fatalf("held on the plan before: %+v, %v", opened, err)
	}
}

// What the ledger can't do is the caller's to hear, and opens nothing.
func TestMeterFailures(t *testing.T) {
	b, catalog := selling(t)
	h := &host{status: plan.Status{Plan: catalog.Get("pro"), State: plan.Paid{Start: start, End: end}}}
	for _, failure := range []error{store.ErrConflict, store.ErrNotFound, errors.New("away")} {
		m := meter(b, &ledger{err: failure}, h, now)
		for _, payer := range []model.AIPayer{model.AIPayerHelix, model.AIPayerWorkspace} {
			if opened, err := m.Open(t.Context(), question(payer)); opened != nil || !errors.Is(err, failure) {
				t.Fatalf("Open = %+v, %v; want %v", opened, err, failure)
			}
		}
		if s, err := m.Status(t.Context(), "w"); s != nil || !errors.Is(err, failure) {
			t.Fatalf("Status = %+v, %v; want %v", s, err, failure)
		}
	}
}

// A load asks for what it can get.
func TestMeterPassesPartial(t *testing.T) {
	b, _ := selling(t)
	l := &ledger{}
	r := question(model.AIPayerInstall)
	r.Partial = true
	if _, err := meter(b, l, nil, now).Open(t.Context(), r); err != nil || !l.opened[0].Partial {
		t.Fatalf("opened %+v, %v", l.opened, err)
	}
}

// The next plan up is the lowest one sold that includes more.
func TestUpgrade(t *testing.T) {
	b, catalog := selling(t)
	for name, c := range map[string]struct {
		edit func(*config.Billing)
		want string
	}{
		"Pro":                  {func(*config.Billing) {}, "Pro"},
		"Pro isn't sold":       {func(b *config.Billing) { b.Plans[1].AutumnPlanID = "" }, "Max"},
		"Pro includes no more": {func(b *config.Billing) { b.Plans[1].AIAllowanceUSD = 2 }, "Max"},
		"none includes more":   {func(b *config.Billing) { b.Plans[1].AIAllowanceUSD, b.Plans[2].AutumnPlanID = 2, "" }, ""},
	} {
		edited := b
		edited.Plans = append([]config.PlanConfig(nil), b.Plans...)
		c.edit(&edited)
		opened, err := meter(edited, &ledger{spent: 2_000_000}, &host{status: plan.Status{Plan: catalog.Free(), State: plan.Included{}}}, now).
			Open(t.Context(), question(model.AIPayerHelix))
		if got, ok := opened.(UsedUp); err != nil || !ok || got.Upgrade != c.want {
			t.Errorf("%s: %+v, %v", name, opened, err)
		}
	}
}
