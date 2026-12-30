package config

import (
	"fmt"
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
}

// PlanConfig is one plan: the connector kinds it allows and how often
// its connectors sync and its graphs refresh.
type PlanConfig struct {
	Code         string          `koanf:"code"`
	DisplayName  string          `koanf:"display_name"`
	AutumnPlanID string          `koanf:"autumn_plan_id"`
	Kinds        []string        `koanf:"kinds"`
	Sync         SyncRulesConfig `koanf:"sync"`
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
	// Free has the SaaS kinds and the pushed kinds, event sources (API
	// sources and Clay sources) and SharePoint Server, whose rows Helix holds.
	free := []string{"stripe", "workos", "posthog", "github", "linear", "calcom", "granola", "slack", "notion", "google", "databuddy", "attio", "events", "clay", "salesforce", "atlassian", "microsoft365", "powerbi", "hubspot", "shopify", "klaviyo", "meta_ads", "google_ads", "microsoft_ads", "amazon_seller", "paypal", "mollie", "triple_whale", "sevdesk", "dealhub", "apollo", "ebay", "sharepoint_server"}
	every := append(slices.Clone(free), "postgres", "mysql", "s3", "sqlserver", "snowflake", "bigquery", "clickhouse", "mongodb", "oracle", "redshift", "databricks", "sap_hana", "convex", "rest")
	return []PlanConfig{
		{Code: "free", DisplayName: "Free", Kinds: free, Sync: SyncRulesConfig{
			Every: 24 * time.Hour, Shortest: 24 * time.Hour, Capture: []string{"full"}, RefreshEvery: 24 * time.Hour}},
		{Code: "pro", DisplayName: "Pro", Kinds: every, Sync: SyncRulesConfig{
			Every: time.Hour, Shortest: time.Hour, Capture: []string{"full", "cursor", "events"},
			ReconcileEvery: 24 * time.Hour, RefreshEvery: time.Hour}},
		{Code: "max", DisplayName: "Max", Kinds: every, Sync: SyncRulesConfig{
			Every: 15 * time.Minute, Shortest: 15 * time.Minute, Capture: []string{"full", "cursor", "events", "log"},
			ReconcileEvery: 24 * time.Hour, RefreshEvery: 15 * time.Minute}},
	}
}

// Enabled reports whether any Foundry plan is sold.
func (c Billing) Enabled() bool {
	return slices.ContainsFunc(c.Plans, func(p PlanConfig) bool { return p.AutumnPlanID != "" })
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
	if !c.Enabled() {
		return nil
	}
	return validatePageURL("billing.autumn.foundry.return_url", c.ReturnURL)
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
