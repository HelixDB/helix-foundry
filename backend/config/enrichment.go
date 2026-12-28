package config

import (
	"fmt"
	"time"
)

// EnrichmentProvider is who the foundry-enrichment-worker looks people
// up with.
type EnrichmentProvider string

const (
	// EnrichmentContextDev calls context.dev with api_key.
	EnrichmentContextDev EnrichmentProvider = "contextdev"
	// EnrichmentFake answers in process, from the clue's text: no
	// person's data leaves Helix.
	EnrichmentFake EnrichmentProvider = "fake"
)

// EnrichmentConfig drives People enrichment: a load whose version
// enriches a type looks its people up while the job is parked at
// provisioning, and the foundry-enrichment-worker, the only holder of the
// provider's key, makes the calls.
type EnrichmentConfig struct {
	HTTP ServiceHTTPConfig `koanf:"http"`
	// Enabled is the deployment's switch, not the users': off, loads make
	// no calls and apply the profiles earlier loads found. A deployment sets
	// it only where it runs the worker.
	Enabled  bool               `koanf:"enabled"`
	Provider EnrichmentProvider `koanf:"provider"`
	// BaseURL is context.dev's API root; APIKey its key, which only the
	// worker's process should hold.
	BaseURL string `koanf:"base_url"`
	APIKey  string `koanf:"api_key"`
	// MinScore is the least match score the accept gate takes.
	MinScore int `koanf:"min_score"`
	// Concurrency is the calls a replica makes at once before any 429.
	Concurrency int `koanf:"concurrency"`
	// MaxRunning is how many steps run at once, at most one per workspace.
	MaxRunning int `koanf:"max_running"`
	// ClaimWait is how long a queued step waits for a worker; LoadWait how
	// long a claimed one calls; Grace how long past LoadWait the load waits
	// for it to publish.
	ClaimWait time.Duration `koanf:"claim_wait"`
	LoadWait  time.Duration `koanf:"load_wait"`
	Grace     time.Duration `koanf:"grace"`
	// MonthlyCreditsMax is the most an owner may set as a workspace's
	// monthly cap; GlobalMonthlyCredits Helix's across workspaces.
	MonthlyCreditsMax    int64 `koanf:"monthly_credits_max"`
	GlobalMonthlyCredits int64 `koanf:"global_monthly_credits"`
	// RawRetentionDays keeps the raw calls; NotFoundDays is how long a
	// person not found is not looked up again.
	RawRetentionDays int `koanf:"raw_retention_days"`
	NotFoundDays     int `koanf:"not_found_days"`
	// PollInterval is how often the worker claims and sweeps; Lease how long
	// a claimed step stays its own without a renewal.
	PollInterval time.Duration `koanf:"poll_interval"`
	Lease        time.Duration `koanf:"lease"`
	// MaxPeople is the most people the graph worker plans for one load's
	// step: it holds enrichment.PersonBytes (49) of memory per person, so
	// 2,000,000 people take about 90 MB live (220 MB peak RSS measured) of
	// its container's 512Mi. A load with more fails its step and goes on
	// with the newest profiles.
	MaxPeople int `koanf:"max_people"`
}

// EnrichmentCallTimeout bounds one context.dev call; the request asks
// context.dev to give up 10s sooner.
const EnrichmentCallTimeout = 30 * time.Second

func (e EnrichmentConfig) validate() error {
	switch {
	case e.HTTP.Listen == "":
		return fmt.Errorf("foundry.enrichment.http.listen must be set when 'foundry-enrichment-worker' is in tasks")
	case e.Provider != EnrichmentContextDev && e.Provider != EnrichmentFake:
		return fmt.Errorf("foundry.enrichment.provider is %q; it must be contextdev or fake", e.Provider)
	case e.Provider == EnrichmentContextDev && (e.APIKey == "" || e.BaseURL == ""):
		return fmt.Errorf("foundry.enrichment api_key and base_url must be set for the contextdev provider")
	case e.MinScore < 0 || e.MinScore > 100:
		return fmt.Errorf("foundry.enrichment.min_score must be 0 to 100")
	case e.Concurrency < 4 || e.MaxRunning < 1:
		return fmt.Errorf("foundry.enrichment concurrency must be at least 4 and max_running at least 1")
	case e.ClaimWait <= 0 || e.LoadWait <= 0 || e.Grace <= 0 || e.PollInterval <= 0:
		return fmt.Errorf("foundry.enrichment claim_wait, load_wait, grace and poll_interval must be positive")
	case e.Lease < 2*EnrichmentCallTimeout:
		// Calls stop a call's timeout before the lease could lapse; the rest is the time between renewals.
		return fmt.Errorf("foundry.enrichment.lease %s must be at least twice a call's timeout (%s)", e.Lease, EnrichmentCallTimeout)
	case e.MonthlyCreditsMax < 1 || e.GlobalMonthlyCredits < e.MonthlyCreditsMax:
		return fmt.Errorf("foundry.enrichment monthly_credits_max must be positive and global_monthly_credits at least it")
	case e.RawRetentionDays < 1 || e.NotFoundDays < 1:
		return fmt.Errorf("foundry.enrichment raw_retention_days and not_found_days must be positive")
	}
	return nil
}
