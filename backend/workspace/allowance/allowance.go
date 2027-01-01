// Package allowance is how much AI a workspace's plan includes: the meter
// every attempt that calls a model opens before its first call, reports to as
// it spends and closes as it ends, and the words that say the AI is used up.
//
// One meter admits work on Helix's key in every process, by the one ledger
// (store/foundry_ai_spend.go). Work on a workspace's own key or an install's
// is recorded and never refused. Until billing.autumn.foundry.allowance_from
// has passed, and on a deployment that sells no plan, nothing is refused.
package allowance

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/host/ports/plan"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
)

// Ledger is the ledger of what AI work costs; store.Store is one.
type Ledger interface {
	OpenFoundryAISpend(ctx context.Context, a model.AISpend, limit *model.AILimit) (grantMicros int64, err error)
	RecordFoundryAISpend(ctx context.Context, id string, usdMicros int64) error
	CloseFoundryAISpend(ctx context.Context, id string, usdMicros int64) error
	SumFoundryAISpend(ctx context.Context, workspaceID string, since time.Time) (map[model.AIWork]model.AISpent, error)
}

// Meter admits attempts that call a model and records what they spend.
type Meter struct {
	billing config.Billing
	db      Ledger
	plans   *ai.Plans
	now     func() time.Time
}

// NewMeter limits workspaces by the plans billing describes and plans reads:
// the ones the process's ai.Resolver reads too. Plans that sell nothing, or
// nil, limit no one.
func NewMeter(billing config.Billing, db Ledger, plans *ai.Plans) *Meter {
	return &Meter{billing: billing, db: db, plans: plans, now: time.Now}
}

// Run is one attempt about to call a model.
type Run struct {
	WorkspaceID string
	// SubjectID is what the attempt is for: a question, a turn, a job, a
	// generation. It has one attempt open at a kind of work: opening the
	// next closes one a dead process left.
	SubjectID string
	Work      model.AIWork
	// Payer is whose key it runs on (ai.Source.Payer).
	Payer model.AIPayer
	// HoldMicros is what it counts for until it has spent more: its own cap,
	// or a part of it. Above zero on Helix's key.
	HoldMicros int64
	// Partial is an attempt that can go on with less than it asks: it is
	// granted no more than is free, and holds a part of that
	// (model.AILimit.Grant).
	Partial bool
	// Always is work that must not stop for money, such as the rebuild that
	// takes withdrawn People enrichment out of a graph: recorded, never
	// refused.
	Always bool
}

// Opened is what became of a Run: Admitted, UsedUp or Held.
type Opened interface{ opened() }

// Admitted is an attempt that may go ahead and finish, and where it reports
// what it spends.
type Admitted struct {
	*Spend
	// GrantMicros is what it may spend: HoldMicros, or less for a Partial one
	// with less left.
	GrantMicros int64
}

// UsedUp refuses an attempt whose workspace has spent its allowance. Words
// says so to a person.
type UsedUp struct {
	// Plan is the plan it was refused on, read for this refusal.
	Plan plan.Status
	// ResetsAt is when the allowance starts over; nil when nothing says it
	// will.
	ResetsAt *time.Time
	// Upgrade is the name of the next plan up that includes more; "" when
	// none does.
	Upgrade string
}

// Held refuses an attempt while running ones hold what is left: it may fit in
// a few seconds, once one of them ends.
type Held struct{}

func (Admitted) opened() {}
func (UsedUp) opened()   {}
func (Held) opened()     {}

// Open asks to start r. An attempt is admitted while anything is left, and
// then finishes, so the last one may pass the allowance by what it goes on to
// spend. An admitted attempt is Closed once, however it ends. A workspace
// whose plan can't be read is admitted: billing being away stops no one.
//
// store.ErrConflict is another attempt at the same work of r's subject opened
// at the same moment; store.ErrNotFound a workspace that is gone.
func (m *Meter) Open(ctx context.Context, r Run) (Opened, error) {
	attempt := model.AISpend{ID: id.New(), WorkspaceID: r.WorkspaceID, SubjectID: r.SubjectID, Work: r.Work, Payer: r.Payer,
		AskMicros: r.HoldMicros, Partial: r.Partial}
	var opened Opened
	limited := false
	if r.Payer == model.AIPayerHelix && !r.Always {
		var err error
		limited, err = m.decide(ctx, r.WorkspaceID, func(held plan.Status, a plan.Allowance) (refused bool, err error) {
			grant, err := m.db.OpenFoundryAISpend(ctx, attempt, &model.AILimit{Micros: a.Micros, Since: a.Since})
			switch {
			case errors.Is(err, store.ErrAIUsedUp):
				opened = m.usedUp(held, a)
			case errors.Is(err, store.ErrAIHeld):
				opened = Held{}
			case err != nil:
				return false, err
			default:
				opened = Admitted{Spend: &Spend{db: m.db, id: attempt.ID}, GrantMicros: grant}
				return false, nil
			}
			return true, nil
		})
		if err != nil {
			return nil, err
		}
	}
	if limited {
		return opened, nil
	}
	grant, err := m.db.OpenFoundryAISpend(ctx, attempt, nil)
	if err != nil {
		return nil, err
	}
	return Admitted{Spend: &Spend{db: m.db, id: attempt.ID}, GrantMicros: grant}, nil
}

// Status is where a workspace stands with its allowance: what its usage page
// shows, and what refuses a person before anything is queued.
type Status struct {
	Plan plan.Status
	// Allowance counts from no earlier than allowance_from.
	Allowance plan.Allowance
	// SpentMicros is what work on Helix's key has spent since
	// Allowance.Since, and ByWork each kind's part of it. What running work
	// holds isn't in them.
	SpentMicros int64
	ByWork      map[model.AIWork]int64
	// UsedUp is set once the allowance is spent: new work on Helix's key is
	// refused with it. Work on another key goes on.
	UsedUp *UsedUp
}

// Status reads where workspaceID stands; nil where nothing limits it: a
// deployment that sells no plan, a time before allowance_from, and a plan
// that can't be read.
func (m *Meter) Status(ctx context.Context, workspaceID string) (*Status, error) {
	var s *Status
	limited, err := m.decide(ctx, workspaceID, func(held plan.Status, a plan.Allowance) (refused bool, err error) {
		works, err := m.db.SumFoundryAISpend(ctx, workspaceID, a.Since)
		if err != nil {
			return false, err
		}
		s = &Status{Plan: held, Allowance: a, ByWork: map[model.AIWork]int64{}}
		for work, spent := range works {
			s.ByWork[work] = spent.Micros
			s.SpentMicros += spent.Micros
		}
		if s.SpentMicros < a.Micros {
			return false, nil
		}
		refusal := m.usedUp(held, a)
		s.UsedUp = &refusal
		return true, nil
	})
	if err != nil || !limited {
		return nil, err
	}
	return s, nil
}

// Choices says whose key a workspace's new work runs on; ai.Resolver is one.
type Choices interface {
	Choice(ctx context.Context, workspaceID string) (ai.Resolved, error)
}

// NewWork is Status for work about to be queued, before it is known what it
// costs: nil where nothing limits it, as Status, and where it wouldn't run on
// Helix's key: on another, or on none while a workspace's own provider is
// paused, which refuses it for its own reason. It is what refuses a person
// before anything is queued, and what tells work that waits for the allowance
// to go on.
func (m *Meter) NewWork(ctx context.Context, choices Choices, workspaceID string) (*Status, error) {
	s, err := m.Status(ctx, workspaceID)
	if err != nil || s == nil {
		return nil, err
	}
	resolved, err := choices.Choice(ctx, workspaceID)
	switch {
	case errors.Is(err, ai.ErrNotConfigured) || errors.Is(err, ai.ErrProRequired):
		return nil, nil
	case err != nil:
		return nil, err
	case resolved.Source.Payer() != model.AIPayerHelix:
		return nil, nil
	}
	return s, nil
}

// decide has ask answer for workspaceID's plan and allowance, and reports
// whether anything limits the workspace; ask isn't heard where nothing does.
// A plan read within the last minute may admit, but a refusal on one is asked
// again on the plan as it is now, so whoever has just upgraded goes on at
// once, whichever process they meet.
func (m *Meter) decide(ctx context.Context, workspaceID string, ask func(plan.Status, plan.Allowance) (refused bool, err error)) (limited bool, err error) {
	now := m.now()
	if !m.billing.AllowanceDecides(now) || !m.plans.Sells() {
		return false, nil
	}
	held, kept := m.plans.Kept(workspaceID)
	for {
		if !kept {
			if held, err = m.plans.Read(ctx, workspaceID); err != nil {
				log.From(ctx).Warn("ai allowance: the workspace's plan can't be read, so its work goes on", "workspace", workspaceID, "err", err)
				return false, nil
			}
		}
		a := held.AIAllowance(m.billing.TrialAIAllowanceMicros(), now)
		if a.Since.Before(m.billing.AllowanceFrom) {
			a.Since = m.billing.AllowanceFrom
		}
		refused, err := ask(held, a)
		if err != nil || !refused || !kept {
			return true, err
		}
		kept = false
	}
}

// usedUp is the refusal of a workspace on held, whose allowance a is spent.
func (m *Meter) usedUp(held plan.Status, a plan.Allowance) UsedUp {
	u := UsedUp{Plan: held, ResetsAt: a.ResetsAt}
	for rank, p := range m.billing.Plans {
		if rank > held.Plan.Rank && p.AutumnPlanID != "" && p.AIAllowanceMicros() > held.Plan.AIAllowanceMicros {
			u.Upgrade = cmp.Or(u.Upgrade, p.DisplayName)
		}
	}
	return u
}

// Spend is an admitted attempt's row of the ledger. Its reports go by the row
// alone, so an attempt that lost its lease or its job can still say what it
// spent.
type Spend struct {
	db Ledger
	id string
}

// Record says the attempt has spent usdMicros in all so far; a figure below
// an earlier one changes nothing. An attempt that reports nothing for ten
// minutes stops holding what it hasn't spent, so a long one reports as it
// goes. A report that can't be written is logged and stops no work: the next
// says it all again.
func (s *Spend) Record(ctx context.Context, usdMicros int64) {
	if err := s.db.RecordFoundryAISpend(ctx, s.id, usdMicros); err != nil && ctx.Err() == nil {
		log.From(ctx).Warn("ai allowance: what an attempt spent so far wasn't recorded", "attempt", s.id, "usd_micros", usdMicros, "err", err)
	}
}

// Close ends the attempt, which spent usdMicros in all, or what it last
// recorded if that was more. It is written even when ctx has ended, as a
// cancelled run's has; what can't be written is logged.
func (s *Spend) Close(ctx context.Context, usdMicros int64) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := s.db.CloseFoundryAISpend(ctx, s.id, usdMicros); err != nil {
		log.From(ctx).Error("ai allowance: what an attempt spent wasn't recorded", "attempt", s.id, "usd_micros", usdMicros, "err", err)
	}
}
