package config

import (
	"fmt"
	"math"
	"time"
)

// WorkflowsConfig drives workflows' runs: an agent's request, every call it
// made with the run's id, and its answer (server/api/workflows.go).
type WorkflowsConfig struct {
	Assess WorkflowAssessConfig `koanf:"assess"`
}

// WorkflowAssessConfig drives runs' assessments: finishing a run queues one
// while Enabled, and the foundry-ask-worker runs it beside its questions,
// with the ontology agent's Assess on the workspace's question model.
type WorkflowAssessConfig struct {
	// Enabled queues a finished run's assessment; off, none is queued and
	// none can be asked for.
	Enabled bool `koanf:"enabled"`
	// MonthlyUSD is a workspace's monthly budget for assessments, apart
	// from its questions' and loads'. An assessment is skipped once what
	// the month's charged plus MaxUSD would pass it; several workers may
	// each start one at that edge, so it can pass by MaxUSD a worker.
	MonthlyUSD float64 `koanf:"monthly_usd"`
	// MaxUSD is what one attempt is expected to spend at most: the agent
	// fits the run to the model's context, about 100,000 tokens at most.
	MaxUSD float64 `koanf:"max_usd"`
	// PollInterval is how often the worker looks for one due; Lease how
	// long a claimed one stays owned without a renewal.
	PollInterval time.Duration `koanf:"poll_interval"`
	Lease        time.Duration `koanf:"lease"`
	// MaxAttempts caps the attempts at a failure a retry may fix, each
	// RetryBackoff after the last.
	MaxAttempts  int           `koanf:"max_attempts"`
	RetryBackoff time.Duration `koanf:"retry_backoff"`
}

// MonthlyMicros is MonthlyUSD in millionths of a US dollar.
func (w WorkflowAssessConfig) MonthlyMicros() int64 { return int64(math.Round(w.MonthlyUSD * 1e6)) }

// MaxMicros is MaxUSD in millionths of a US dollar.
func (w WorkflowAssessConfig) MaxMicros() int64 { return int64(math.Round(w.MaxUSD * 1e6)) }

func (w WorkflowAssessConfig) validate() error {
	switch {
	case w.MonthlyUSD < 0 || w.MaxUSD <= 0:
		return fmt.Errorf("foundry.workflows.assess.monthly_usd must not be negative and max_usd must be positive")
	case w.PollInterval <= 0 || w.RetryBackoff <= 0 || w.MaxAttempts < 1:
		return fmt.Errorf("foundry.workflows.assess poll_interval, retry_backoff and max_attempts must be positive")
	case w.Lease < 30*time.Second:
		// Renewed every third of it; shorter would lapse on a slow renewal.
		return fmt.Errorf("foundry.workflows.assess.lease must be at least 30s")
	}
	return nil
}

// ReviewsConfig drives the review walk's cards beyond the index the graph
// worker keeps of them.
type ReviewsConfig struct {
	Advise ReviewAdviceConfig `koanf:"advise"`
}

// ReviewAdviceConfig drives review advice: the graph worker's advisor
// (server/workers/foundry-graph-worker review_advice.go) asks the workspace's
// verify model about the cards of a current load the rules leave undecided,
// and the walk shows its pick as unmeasured. Hosted, it advises only on
// Helix's Claude for a workspace on a sold plan; locally, on the install's
// model, unless its .env turns it off. Off by default.
type ReviewAdviceConfig struct {
	Enabled bool `koanf:"enabled"`
	// MonthlyUSD is a workspace's monthly budget for advice, apart from
	// Founder's, questions' and loads'. A batch is sent only while what the
	// month spent plus the batch's worst case fits it; replicas advising
	// loads of one workspace at once can each pass that check, so a month
	// may pass it by a batch's worst case a replica.
	MonthlyUSD float64 `koanf:"monthly_usd"`
	// MaxPerLoad is how many cards one claim of a load sends at most; a
	// load owed again (made current, or new cards indexed) may send more.
	MaxPerLoad int `koanf:"max_per_load"`
	// CardsPerCall is how many cards one call is sent, 1 to 10.
	CardsPerCall int `koanf:"cards_per_call"`
}

// MonthlyMicros is MonthlyUSD in millionths of a US dollar.
func (r ReviewAdviceConfig) MonthlyMicros() int64 { return int64(math.Round(r.MonthlyUSD * 1e6)) }

func (r ReviewAdviceConfig) validate() error {
	switch {
	case r.MonthlyUSD < 0 || math.IsNaN(r.MonthlyUSD):
		return fmt.Errorf("foundry.reviews.advise.monthly_usd must not be negative")
	case r.CardsPerCall < 1 || r.CardsPerCall > 10:
		return fmt.Errorf("foundry.reviews.advise.cards_per_call must be 1 to 10")
	case r.MaxPerLoad < r.CardsPerCall:
		return fmt.Errorf("foundry.reviews.advise.max_per_load must be at least cards_per_call")
	}
	return nil
}

// HealConfig drives the foundry-heal-worker, which audits each ontology's
// current load with the ontology agent's Audit and stores what it finds
// for people to see (foundry_heal_findings), and the API, which says
// whether audits run at all. The worker runs beside the
// foundry-graph-worker, on its sidecar (foundry.graph.agent), reading
// through a read-only proxy of its own. Its settings are checked where it
// runs (Validate).
type HealConfig struct {
	// Enabled is the deployment's switch, off by default: off, no audit
	// runs and no finding is stored, even where the worker is a task.
	Enabled bool `koanf:"enabled"`
	// AddInPlace lets a finding's "Add this link" move the current load in
	// place to the version that adds the link (contract 4.33.0's fold), off
	// by default and only with Enabled. Off, the binary is its rollback
	// floor: no move is pressed, findings carry no state and the card drafts
	// with the agent, while moves already made stay as they are and are read.
	AddInPlace bool `koanf:"add_in_place"`
	// PollInterval is how often the worker looks for loads due an audit.
	PollInterval time.Duration `koanf:"poll_interval"`
	// Every is how long after a load's last complete audit started it is
	// audited again (nightly); a load is audited as it becomes current, too.
	Every time.Duration `koanf:"every"`
	// RetryAfter is how long after an incomplete or failed audit, or one
	// whose worker's lease ran out, the load is audited again.
	RetryAfter time.Duration `koanf:"retry_after"`
	// Lease is how long a run holds its ontology without a renewal: a
	// worker that dies holds it no longer.
	Lease time.Duration `koanf:"lease"`
}

// Validate checks the worker's settings where it runs, once Enabled; the
// foundry-heal-worker checks them as it starts, too.
func (h HealConfig) Validate() error {
	switch {
	case h.PollInterval <= 0 || h.Every <= 0 || h.RetryAfter <= 0:
		return fmt.Errorf("foundry.heal poll_interval, every and retry_after must be positive")
	case h.Lease < 30*time.Second:
		// Renewed every third of it; shorter would lapse on a slow renewal.
		return fmt.Errorf("foundry.heal.lease must be at least 30s")
	}
	return nil
}
