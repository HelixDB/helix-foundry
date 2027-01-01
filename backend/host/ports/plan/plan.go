// Package plan is Foundry's plan catalog: the plans a deployment offers and
// how often each one's connectors sync and its graphs refresh. A host that
// sells plans reports the one a workspace holds (ports.PlanReader); where none
// is sold, every workspace is on the first.
package plan

import (
	"errors"
	"slices"
	"time"

	"github.com/helixdb/helix-foundry/backend/config"
)

// Capture is a way a connector's tables are read.
type Capture string

const (
	// CaptureFull reads every row.
	CaptureFull Capture = "full"
	// CaptureCursor reads rows the source says changed after a point.
	CaptureCursor Capture = "cursor"
	// CaptureEvents reads the source's change events.
	CaptureEvents Capture = "events"
	// CaptureLog reads a database's replication log.
	CaptureLog Capture = "log"
)

// SyncRules is how often a plan's connectors sync and how they may read.
type SyncRules struct {
	Every          time.Duration
	Shortest       time.Duration
	Capture        []Capture
	ReconcileEvery time.Duration
	RefreshEvery   time.Duration
}

func (r SyncRules) Allows(c Capture) bool { return slices.Contains(r.Capture, c) }

// Interval is how often a connector syncs under these rules: the owner's
// choice in seconds (choice; nil or negative is the plan's Every, 0 manual
// only) never below Shortest, and never below floor, the kind's own
// (connector.IntervalFloor). ok is false for a connector that syncs only
// when asked. The sync worker schedules by it after a sync, and a cancel
// after the sync it stopped.
func (r SyncRules) Interval(choice *int, floor time.Duration) (every time.Duration, ok bool) {
	switch {
	case choice != nil && *choice == 0:
		return 0, false
	case choice != nil && *choice > 0:
		every = max(time.Duration(*choice)*time.Second, r.Shortest)
	default:
		every = r.Every
	}
	return max(every, floor), true
}

// Plan is one entry of the Foundry plan catalog. Plans are ordered by Rank: a
// customer holding two mid-switch gets the higher.
type Plan struct {
	Code         string
	DisplayName  string
	AutumnPlanID string
	Rank         int
	Sync         SyncRules
	// AIAllowanceMicros is what a workspace's AI work may come to in one
	// period, in millionths of a US dollar; 0 where the deployment sets no
	// allowances.
	AIAllowanceMicros int64
}

// Sold reports whether an Autumn plan grants it; Free never is.
func (p *Plan) Sold() bool { return p.AutumnPlanID != "" }

// Catalog is the deployment's plans in rank order, Free first.
type Catalog struct {
	plans []*Plan
}

// NewCatalog builds the catalog the config validated.
func NewCatalog(plans []config.PlanConfig) (*Catalog, error) {
	if len(plans) == 0 || plans[0].AutumnPlanID != "" {
		return nil, errors.New("foundry plans: the first plan must be Free, sold by no Autumn plan")
	}
	c := &Catalog{}
	for i, cfg := range plans {
		rules := SyncRules{Every: cfg.Sync.Every, Shortest: cfg.Sync.Shortest, ReconcileEvery: cfg.Sync.ReconcileEvery,
			RefreshEvery: cfg.Sync.RefreshEvery}
		for _, m := range cfg.Sync.Capture {
			rules.Capture = append(rules.Capture, Capture(m))
		}
		c.plans = append(c.plans, &Plan{Code: cfg.Code, DisplayName: cfg.DisplayName, AutumnPlanID: cfg.AutumnPlanID, Rank: i, Sync: rules,
			AIAllowanceMicros: cfg.AIAllowanceMicros()})
	}
	return c, nil
}

func (c *Catalog) Free() *Plan { return c.plans[0] }

func (c *Catalog) Plans() []*Plan { return slices.Clone(c.plans) }

// Get returns the plan with code, or nil.
func (c *Catalog) Get(code string) *Plan {
	for _, p := range c.plans {
		if p.Code == code {
			return p
		}
	}
	return nil
}

// ByAutumnPlan returns the sold plan the billing system names id, or nil.
func (c *Catalog) ByAutumnPlan(id string) *Plan {
	for _, p := range c.plans {
		if p.Sold() && p.AutumnPlanID == id {
			return p
		}
	}
	return nil
}

// Status is where a workspace stands with its plan now.
type Status struct {
	// Plan is the plan whose rules apply, never nil. A workspace that ended
	// keeps its last one, so work already running finishes under the rules it
	// started with.
	Plan  *Plan
	State State
}

// State is one of Included, Trialing, Paid and Ended, never nil.
type State interface{ state() }

// Included is a workspace on the catalog's first plan, which nobody buys:
// every workspace of a deployment that sells none.
type Included struct {
	// Trial is a trial that hasn't started; nil when none is scheduled.
	Trial *Trialing
}

// Trialing is a workspace trying a sold plan without paying for it, until End.
type Trialing struct{ Start, End time.Time }

// Paid is a workspace paying for its plan. Start and End are its billing
// period's.
type Paid struct {
	Start, End time.Time
	// PastDue is a plan that goes on with an unpaid invoice.
	PastDue bool
	// Cancelling is a plan that ends at End unless it is resumed.
	Cancelling bool
	// Next is the plan the workspace goes on with if this one isn't renewed:
	// one it is switching to, or the catalog's first where the host stops
	// nobody. Nil when it then may start no new work.
	Next *Plan
}

// Ended is a workspace that may start no new work: what it holds stays
// readable, and buying a plan starts it again. Start and End are its last
// period's, equal for a trial that was refused.
type Ended struct {
	Start, End time.Time
	Why        EndedWhy
}

func (Included) state() {}
func (Trialing) state() {}
func (Paid) state()     {}
func (Ended) state()    {}

// Allowance is how much AI a workspace's plan state includes, in millionths
// of a US dollar, and the time that counts toward it.
type Allowance struct {
	Micros int64
	// Since is when what it spent began to count.
	Since time.Time
	// ResetsAt is when it starts over, always after the moment it was asked
	// for; nil when nothing says it will.
	ResetsAt *time.Time
}

// AIAllowance is the allowance at now. A trial has trialMicros once, whole. A
// plan has its amount each billing period, and the plan nobody buys has it
// each calendar month, UTC. A workspace that ended keeps what it last had, for
// work still running, and one refused a trial had none.
func (s Status) AIAllowance(trialMicros int64, now time.Time) Allowance {
	var a Allowance
	var resets time.Time
	switch state := s.State.(type) {
	case Included:
		year, month, _ := now.UTC().Date()
		a = Allowance{Micros: s.Plan.AIAllowanceMicros, Since: time.Date(year, month, 1, 0, 0, 0, 0, time.UTC)}
		resets = a.Since.AddDate(0, 1, 0)
		if state.Trial != nil && state.Trial.Start.After(now) && state.Trial.Start.Before(resets) {
			resets = state.Trial.Start
		}
	case Trialing:
		a = Allowance{Micros: trialMicros, Since: state.Start}
	case Paid:
		a = Allowance{Micros: s.Plan.AIAllowanceMicros, Since: state.Start}
		if !state.Cancelling || state.Next != nil {
			resets = state.End
		}
	case Ended:
		a.Since = state.Start
		switch state.Why.(type) {
		case TrialOver:
			a.Micros = trialMicros
		case PaidOver:
			a.Micros = s.Plan.AIAllowanceMicros
		}
	}
	// A period whose renewal is yet to be reported has an end that passed.
	if resets.After(now) {
		a.ResetsAt = &resets
	}
	return a
}

// EndedWhy is one of TrialOver, PaidOver, PersonHadTrial and CompanyHadTrial,
// never nil.
type EndedWhy interface{ endedWhy() }

// TrialOver is a trial that ran out.
type TrialOver struct{}

// PaidOver is a paid plan that ran out.
type PaidOver struct{}

// PersonHadTrial is a workspace given no trial: its owner had one elsewhere.
type PersonHadTrial struct{}

// CompanyHadTrial is a workspace given no trial: someone else at its owner's
// company had one. Domain is that company's email domain, empty once the
// workspace has no owner to name it by.
type CompanyHadTrial struct{ Domain string }

func (TrialOver) endedWhy()       {}
func (PaidOver) endedWhy()        {}
func (PersonHadTrial) endedWhy()  {}
func (CompanyHadTrial) endedWhy() {}

// CheckoutResult carries a Stripe page the customer must finish, or the plan
// after Autumn charged a card on file. That plan can still read Free for a
// moment while Autumn starts the period; the caller reads Status again.
type CheckoutResult struct {
	CheckoutURL string
	// Status is the plan held once the call returns: the current one while a
	// checkout page waits for payment.
	Status Status
}

var (
	// ErrNotPaid is returned for a change that needs a paid plan.
	ErrNotPaid = errors.New("foundry: workspace has no paid plan")
	// ErrPlanNotSold means checkout asked for a plan this deployment does not sell.
	ErrPlanNotSold = errors.New("foundry: plan is not sold")
	// ErrNoCustomer means the workspace's Autumn customer could not be linked.
	ErrNoCustomer = errors.New("foundry: workspace has no billing customer")
	// ErrPromotionCode means Autumn refused the promotion code the customer typed.
	ErrPromotionCode = errors.New("foundry: promotion code was not accepted")
	// ErrDeclined means the charge was refused; nothing is active.
	ErrDeclined = errors.New("foundry: payment was declined")
	// ErrUnverified means the charge outcome is unknown; read Status again before retrying.
	ErrUnverified = errors.New("foundry: payment outcome is unknown")
)
