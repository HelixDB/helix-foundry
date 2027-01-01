// Package allowancetest is the ledger of AI work in memory, for the tests of
// whatever pays for a model.
package allowancetest

import (
	"context"
	"sync"
	"time"

	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/host/ports/plan"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
	"github.com/helixdb/helix-foundry/backend/workspace/allowance"
)

// Run is an attempt the ledger admitted, and what it reported.
type Run struct {
	model.AISpend
	// Reports are its figures in order, its Close's last.
	Reports []int64
	Closed  bool
}

// Spent is what the ledger holds of r: the most it ever reported.
func (r Run) Spent() int64 {
	var most int64
	for _, usd := range r.Reports {
		most = max(most, usd)
	}
	return most
}

// Ledger is an allowance.Ledger for one test. Its zero value admits all.
type Ledger struct {
	mu   sync.Mutex
	runs []*Run
	// limited fails what an allowance limits, and all fails every attempt.
	limited, all error
	// left is what the workspace had left to spend when Leave said so, and
	// since the attempts admitted before it; nil is plenty.
	left  *int64
	since int
	// held is what running work elsewhere holds of left.
	held int64
}

// Billing is a deployment that sells Pro, where the AI each plan includes has
// long decided what runs.
func Billing() config.Billing {
	b := config.Billing{Plans: config.DefaultPlans(), AllowanceFrom: time.Unix(0, 0)}
	b.Plans[1].AutumnPlanID = "foundry-pro"
	return b
}

// Meter meters by l a workspace whose plan includes AI.
func (l *Ledger) Meter() *allowance.Meter {
	return l.MeterOf(Billing())
}

// MeterOf is Meter on a deployment that sells what billing says.
func (l *Ledger) MeterOf(billing config.Billing) *allowance.Meter {
	return allowance.NewMeter(billing, l, ai.NewPlans(pro{}))
}

// Refuse has the ledger refuse work on Helix's key with err
// (store.ErrAIUsedUp or store.ErrAIHeld) from now on; nil admits it again.
func (l *Ledger) Refuse(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.limited = err
}

// Fail has every attempt's opening fail with err from now on, as a ledger
// that can't be reached does.
func (l *Ledger) Fail(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.all = err
}

// Use has the workspace spend micros of its Allowance on questions.
func (l *Ledger) Use(micros int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.runs = append(l.runs, &Run{AISpend: model.AISpend{Work: model.AIWorkQuestion, Payer: model.AIPayerHelix}, Reports: []int64{micros}, Closed: true})
}

// Leave has the workspace left with micros of its allowance, of which running
// work elsewhere holds held: what an attempt is granted from now on, and
// whether it is refused, is model.AILimit.Grant's.
func (l *Ledger) Leave(micros, held int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.left, l.held, l.since = &micros, held, len(l.runs)
}

// Release ends the running work elsewhere, which spent nothing.
func (l *Ledger) Release() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.held = 0
}

// Runs are the attempts admitted so far, oldest first.
func (l *Ledger) Runs() []Run {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]Run, len(l.runs))
	for i, r := range l.runs {
		out[i] = *r
		out[i].Reports = append([]int64(nil), r.Reports...)
	}
	return out
}

// OpenFoundryAISpend implements allowance.Ledger.
func (l *Ledger) OpenFoundryAISpend(_ context.Context, a model.AISpend, limit *model.AILimit) (int64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case l.all != nil:
		return 0, l.all
	case limit != nil && l.limited != nil:
		return 0, l.limited
	}
	grant := a.AskMicros
	if limit != nil && l.left != nil {
		spent := model.AISpent{CountedMicros: l.held}
		for _, r := range l.runs[l.since:] {
			spent.Micros += r.Spent()
			spent.CountedMicros += r.Spent()
		}
		var wait bool
		switch grant, _, wait = (model.AILimit{Micros: *l.left}).Grant(a, spent); {
		case wait:
			return 0, store.ErrAIHeld
		case grant == 0:
			return 0, store.ErrAIUsedUp
		}
	}
	l.runs = append(l.runs, &Run{AISpend: a})
	return grant, nil
}

// RecordFoundryAISpend implements allowance.Ledger.
func (l *Ledger) RecordFoundryAISpend(_ context.Context, id string, usdMicros int64) error {
	return l.report(id, usdMicros, false)
}

// CloseFoundryAISpend implements allowance.Ledger.
func (l *Ledger) CloseFoundryAISpend(_ context.Context, id string, usdMicros int64) error {
	return l.report(id, usdMicros, true)
}

func (l *Ledger) report(id string, usdMicros int64, closed bool) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range l.runs {
		if r.ID == id {
			r.Reports, r.Closed = append(r.Reports, usdMicros), r.Closed || closed
			return nil
		}
	}
	return store.ErrNotFound
}

// SumFoundryAISpend implements allowance.Ledger.
func (l *Ledger) SumFoundryAISpend(context.Context, string, time.Time) (map[model.AIWork]model.AISpent, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := map[model.AIWork]model.AISpent{}
	for _, r := range l.runs {
		if r.Payer == model.AIPayerHelix {
			s := out[r.Work]
			s.Micros += r.Spent()
			s.CountedMicros += r.Spent()
			out[r.Work] = s
		}
	}
	return out, nil
}

// Key is whose key a workspace's new work runs on (allowance.Choices).
type Key ai.Source

func (k Key) Choice(context.Context, string) (ai.Resolved, error) {
	return ai.Resolved{Source: ai.Source(k)}, nil
}

// Allowance is what the plan of a Meter's workspaces includes.
const Allowance = 1_000_000

// pro has every workspace on a plan with an allowance.
type pro struct{}

func (pro) Status(context.Context, string) (plan.Status, error) {
	now := time.Now()
	return plan.Status{Plan: &plan.Plan{Code: "pro", DisplayName: "Pro", AutumnPlanID: "foundry-pro", Rank: 1, AIAllowanceMicros: Allowance},
		State: plan.Paid{Start: now.Add(-time.Hour), End: now.Add(time.Hour)}}, nil
}
