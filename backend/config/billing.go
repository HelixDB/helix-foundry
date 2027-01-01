package config

import (
	"fmt"
	"math"
	"slices"
	"time"
)

// Billing is Helix Foundry's plan catalog and checkout return
// page. A plan with no Autumn plan is not sold; with none sold Foundry billing
// is off.
type Billing struct {
	// Plans in rank order. The first is Free, which no Autumn plan grants. The
	// sold plans must share one Autumn group of their own, so attaching one
	// replaces another; a plan in helix_base's group (no group) replaces
	// helix_base and takes the helix_credits balance with it.
	Plans []PlanConfig `koanf:"plans"`
	// ReturnURL is the Foundry page Stripe Checkout sends the customer back to.
	ReturnURL string `koanf:"return_url"`
	// AllowanceFrom is the moment workspaces' AI allowances start to decide
	// what runs on Helix's model key; what was spent before it counts toward
	// none. With it set, the trial and every plan need their amount. Until
	// then, and unset, what work costs is only recorded and the monthly
	// budgets under foundry decide; from then those bind nothing
	// (Config.FoundryAt). An install never sets it.
	AllowanceFrom time.Time `koanf:"allowance_from"`
	// TrialAIAllowanceUSD is what a workspace's AI work may come to over its
	// whole trial, whichever plan it tries.
	TrialAIAllowanceUSD float64 `koanf:"trial_ai_allowance_usd"`
}

// PlanConfig is one plan: how often its connectors sync and its graphs
// refresh, and how much AI it includes. Every plan has the same sources, the
// deployment's (ConnectorsConfig.Kinds).
type PlanConfig struct {
	Code         string          `koanf:"code"`
	DisplayName  string          `koanf:"display_name"`
	AutumnPlanID string          `koanf:"autumn_plan_id"`
	Sync         SyncRulesConfig `koanf:"sync"`
	// AIAllowanceUSD is what a workspace's AI work may come to in one billing
	// period, or in a month on the plan nobody buys.
	AIAllowanceUSD float64 `koanf:"ai_allowance_usd"`
}

// AIAllowanceMicros is AIAllowanceUSD in millionths of a US dollar.
func (p PlanConfig) AIAllowanceMicros() int64 { return int64(math.Round(p.AIAllowanceUSD * 1e6)) }

// TrialAIAllowanceMicros is TrialAIAllowanceUSD in millionths of a US dollar.
func (c Billing) TrialAIAllowanceMicros() int64 {
	return int64(math.Round(c.TrialAIAllowanceUSD * 1e6))
}

// SyncRulesConfig is how often a plan's connectors sync and how.
type SyncRulesConfig struct {
	// Every is the interval a connector gets unless its owner picks a longer one.
	Every time.Duration `koanf:"every"`
	// Shortest is the shortest interval an owner may pick.
	Shortest time.Duration `koanf:"shortest"`
	// Capture lists the methods allowed: full, cursor, events, log.
	Capture []string `koanf:"capture"`
	// ReconcileEvery is how often a table that takes changes is read in full; 0 when every sync is full.
	ReconcileEvery time.Duration `koanf:"reconcile_every"`
	// RefreshEvery is the least time between two refreshes of one ontology.
	RefreshEvery time.Duration `koanf:"refresh_every"`
}

// CaptureMethods are the capture methods a plan may allow.
var CaptureMethods = []string{"full", "cursor", "events", "log"}

// DefaultPlans is Free, Pro and Max, none of them sold.
func DefaultPlans() []PlanConfig {
	return []PlanConfig{
		{Code: "free", DisplayName: "Free", Sync: SyncRulesConfig{
			Every: 24 * time.Hour, Shortest: 24 * time.Hour, Capture: []string{"full"}, RefreshEvery: 24 * time.Hour}},
		{Code: "pro", DisplayName: "Pro", Sync: SyncRulesConfig{
			Every: time.Hour, Shortest: time.Hour, Capture: []string{"full", "cursor", "events"},
			ReconcileEvery: 24 * time.Hour, RefreshEvery: time.Hour}},
		{Code: "max", DisplayName: "Max", Sync: SyncRulesConfig{
			Every: 15 * time.Minute, Shortest: 15 * time.Minute, Capture: []string{"full", "cursor", "events", "log"},
			ReconcileEvery: 24 * time.Hour, RefreshEvery: 15 * time.Minute}},
	}
}

// Enabled reports whether any Foundry plan is sold.
func (c Billing) Enabled() bool {
	return slices.ContainsFunc(c.Plans, func(p PlanConfig) bool { return p.AutumnPlanID != "" })
}

// AllowanceDecides reports whether, at now, workspaces' AI allowances decide
// what runs on Helix's model key: plans are sold, and AllowanceFrom has come.
func (c Billing) AllowanceDecides(now time.Time) bool {
	return !c.AllowanceFrom.IsZero() && !now.Before(c.AllowanceFrom) && c.Enabled()
}

func (c Billing) validate() error {
	if len(c.Plans) == 0 {
		return fmt.Errorf("billing.autumn.foundry.plans needs at least the Free plan")
	}
	if c.Plans[0].AutumnPlanID != "" {
		return fmt.Errorf("billing.autumn.foundry.plans[0] is Free and must have no autumn_plan_id")
	}
	codes, autumnIDs := map[string]bool{}, map[string]bool{}
	for i, p := range c.Plans {
		field := fmt.Sprintf("billing.autumn.foundry.plans[%d]", i)
		switch {
		case p.Code == "" || p.DisplayName == "":
			return fmt.Errorf("%s needs a code and a display_name", field)
		case codes[p.Code]:
			return fmt.Errorf("%s repeats code %q", field, p.Code)
		case p.AutumnPlanID != "" && autumnIDs[p.AutumnPlanID]:
			return fmt.Errorf("%s repeats autumn_plan_id %q", field, p.AutumnPlanID)
		}
		codes[p.Code], autumnIDs[p.AutumnPlanID] = true, p.AutumnPlanID != ""
		if err := p.Sync.validate(field + ".sync"); err != nil {
			return err
		}
	}
	// A plan left without its amount would stop everyone on it that day.
	if !c.AllowanceFrom.IsZero() {
		if err := validateAllowance("billing.autumn.foundry.trial_ai_allowance_usd", c.TrialAIAllowanceUSD); err != nil {
			return err
		}
		for i, p := range c.Plans {
			if err := validateAllowance(fmt.Sprintf("billing.autumn.foundry.plans[%d].ai_allowance_usd", i), p.AIAllowanceUSD); err != nil {
				return err
			}
		}
	}
	if !c.Enabled() {
		return nil
	}
	return validatePageURL("billing.autumn.foundry.return_url", c.ReturnURL)
}

// validateAllowance wants at least a millionth of a dollar, and an amount that
// millionths can count.
func validateAllowance(field string, usd float64) error {
	if usd >= 1e-6 && usd <= 1e9 {
		return nil
	}
	return fmt.Errorf("%s must be an amount above zero once billing.autumn.foundry.allowance_from is set", field)
}

func (r SyncRulesConfig) validate(field string) error {
	switch {
	case r.Every <= 0 || r.Shortest <= 0 || r.Shortest > r.Every:
		return fmt.Errorf("%s needs every and shortest above zero, shortest at most every", field)
	case r.ReconcileEvery != 0 && r.ReconcileEvery < r.Every:
		return fmt.Errorf("%s.reconcile_every must be 0 or at least every", field)
	case r.RefreshEvery <= 0:
		return fmt.Errorf("%s.refresh_every must be above zero", field)
	case !slices.Contains(r.Capture, "full"):
		return fmt.Errorf("%s.capture must include full", field)
	}
	for _, c := range r.Capture {
		if !slices.Contains(CaptureMethods, c) {
			return fmt.Errorf("%s.capture %q is not one of %v", field, c, CaptureMethods)
		}
	}
	return nil
}
