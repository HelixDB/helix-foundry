package config

import (
	"fmt"
	"math"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// AutomationsConfig drives automations (package automation,
// server/api/automations.go, the foundry-automation-worker): a person's graph of
// steps Foundry runs as them when its trigger fires. Its Assistant steps are
// the Assistant's turns, run by the foundry-agent-worker (foundry.agent must
// be enabled for them), under a monthly budget and a running cap of
// automations' own, apart from what people's turns spend: an hourly
// automation would otherwise spend the month's Assistant in days, and lock
// people out of it. Off unless enabled: the API refuses automations and the
// worker idles; a standalone install turns it on.
type AutomationsConfig struct {
	Enabled bool `koanf:"enabled"`
	// HTTP is the worker's health listener.
	HTTP ServiceHTTPConfig `koanf:"http"`
	// PollInterval is how often the worker fires schedules due, looks for
	// ended work, and walks runs.
	PollInterval time.Duration `koanf:"poll_interval"`
	// Lease is how long a claimed run stays owned without a renewal, renewed
	// before each step: at least MinAutomationLease, so it outlasts the
	// longest action a step runs.
	Lease time.Duration `koanf:"lease"`
	// MaxAttempts caps the attempts of one run that fail in a row, with none
	// between them that got as far as waiting on a step; RetryBackoff is the
	// wait before the next, doubling.
	MaxAttempts  int           `koanf:"max_attempts"`
	RetryBackoff time.Duration `koanf:"retry_backoff"`
	// Settle is how long after work ended an event trigger counts it: every
	// transaction that ended work before it has committed by then.
	Settle time.Duration `koanf:"settle"`
	// WatchEvery is how often one event trigger looks for ended work;
	// WatchBatch how many look in one tick.
	WatchEvery time.Duration `koanf:"watch_every"`
	WatchBatch int           `koanf:"watch_batch"`
	// MaxPerWorkspace is how many automations a workspace keeps. It,
	// RunsPerDay and MonthlyUSD may be -1, no cap, on a self-hosted install.
	MaxPerWorkspace model.Cap `koanf:"max_per_workspace"`
	// RunsPerDay is how many runs a workspace's automations start in any 24
	// hours; past it a trigger's run is recorded skipped, and Run now refused.
	RunsPerDay model.Cap `koanf:"runs_per_day"`
	// MonthlyUSD is a workspace's monthly budget for its automations'
	// Assistant steps, reserved as each turn is claimed; MaxUSD caps one
	// step's turn; MaxRunning is how many of those turns run at once.
	MonthlyUSD float64 `koanf:"monthly_usd"`
	MaxUSD     float64 `koanf:"max_usd"`
	MaxRunning int     `koanf:"max_running"`
	// PauseAfterFailures pauses an automation whose runs failed that many
	// times in a row, and emails its owner; FailureBackoff is how long a
	// failed run holds back its automation's next, doubling with each
	// failure in a row, up to a day.
	PauseAfterFailures int           `koanf:"pause_after_failures"`
	FailureBackoff     time.Duration `koanf:"failure_backoff"`
	// StepWait is how long a run waits for an Assistant step's turn before
	// it reads it again.
	StepWait time.Duration `koanf:"step_wait"`
}

// AutomationActionTimeout bounds one action step's call in the
// foundry-automation-worker; MinAutomationLease, the least
// foundry.automations.lease, outlasts it and the writes around it, as the
// worker renews a run's lease before each step.
const (
	AutomationActionTimeout = 2 * time.Minute
	MinAutomationLease      = 2 * AutomationActionTimeout
)

// MaxMicros is one Assistant step's cap, in millionths of a US dollar.
func (a AutomationsConfig) MaxMicros() int64 { return int64(math.Round(a.MaxUSD * 1e6)) }

// MonthlyMicros is a workspace's monthly automations budget, in millionths
// of a US dollar.
func (a AutomationsConfig) MonthlyMicros() model.Cap { return capMicros(a.MonthlyUSD) }

// validate checks what the API and both workers read: the caps.
func (a AutomationsConfig) validate() error {
	switch {
	case a.MaxPerWorkspace == 0 || a.RunsPerDay == 0 || a.MaxRunning < 1 || a.PauseAfterFailures < 1:
		return fmt.Errorf("foundry.automations max_per_workspace, runs_per_day, max_running and pause_after_failures must be positive")
	case a.MaxUSD <= 0 || a.MonthlyUSD > 0 && a.MonthlyUSD < a.MaxUSD:
		return fmt.Errorf("foundry.automations.max_usd must be positive, and monthly_usd at least it, or 0 to spend nothing")
	}
	return nil
}

// AssistantConfig is the Assistant (foundry.agent): Foundry's own agent,
// which a person talks to in the site and which prepares actions they run
// with a click. The foundry-agent-worker runs its turns on the workspace's
// model provider (the ask model) and Foundry's tools, under budgets of its
// own, apart from questions'. Off unless enabled: hosted, sends are refused
// and the worker idles; a standalone install turns it on.
type AssistantConfig struct {
	Enabled bool `koanf:"enabled"`
	// HTTP is the worker's health listener.
	HTTP         ServiceHTTPConfig `koanf:"http"`
	PollInterval time.Duration     `koanf:"poll_interval"`
	// Lease is how long a claimed turn stays owned without a renewal.
	Lease time.Duration `koanf:"lease"`
	// Concurrency is how many turns one worker runs at once.
	Concurrency int `koanf:"concurrency"`
	// MaxAttempts caps a turn's attempts; a turn that stopped resumes from
	// what its transcript committed.
	MaxAttempts  int           `koanf:"max_attempts"`
	RetryBackoff time.Duration `koanf:"retry_backoff"`
	// Defer is how long a turn held back by its workspace's running turns or
	// their reservations waits before it is tried again.
	Defer time.Duration `koanf:"defer"`
	// MaxUSD, MaxSteps and MaxWallSecs cap one turn: its spend, model calls
	// and time.
	MaxUSD      float64 `koanf:"max_usd"`
	MaxSteps    int     `koanf:"max_steps"`
	MaxWallSecs int     `koanf:"max_wall_secs"`
	// PerHour is how many messages one user may send in an hour;
	// MonthlyUSD a workspace's monthly budget, reserved as each turn is
	// claimed; MaxRunning its turns at once. PerHour and MonthlyUSD may be
	// -1, no cap, on a self-hosted install.
	PerHour    model.Cap `koanf:"per_hour"`
	MonthlyUSD float64   `koanf:"monthly_usd"`
	MaxRunning int       `koanf:"max_running"`
	// ContextTokens is about how much of the transcript a call sends: the
	// oldest turns past it are left out (the first message stays).
	ContextTokens int `koanf:"context_tokens"`
	// MaxPendingActions is how many prepared actions a thread may wait on
	// its person for at once.
	MaxPendingActions int `koanf:"max_pending_actions"`
}

// MaxMicros is a turn's cap, MaxUSD, in millionths of a US dollar.
func (a AssistantConfig) MaxMicros() int64 { return int64(math.Round(a.MaxUSD * 1e6)) }

// MonthlyMicros is a workspace's monthly budget, in millionths of a US dollar.
func (a AssistantConfig) MonthlyMicros() model.Cap { return capMicros(a.MonthlyUSD) }

// AttemptTimeout bounds one attempt of a turn: its wall time and a minute
// for its last tool call and settling.
func (a AssistantConfig) AttemptTimeout() time.Duration {
	return time.Duration(a.MaxWallSecs)*time.Second + time.Minute
}

func (a AssistantConfig) validate() error {
	switch {
	case a.MaxUSD <= 0 || a.MaxSteps < 1 || a.MaxWallSecs < 1:
		return fmt.Errorf("foundry.agent max_usd, max_steps and max_wall_secs must be positive")
	case a.MonthlyUSD > 0 && a.MonthlyUSD < a.MaxUSD:
		return fmt.Errorf("foundry.agent.monthly_usd must be at least max_usd, or 0 to spend nothing")
	case a.PerHour == 0 || a.MaxRunning < 1 || a.MaxPendingActions < 1:
		return fmt.Errorf("foundry.agent per_hour, max_running and max_pending_actions must be positive")
	case a.ContextTokens < 8000:
		return fmt.Errorf("foundry.agent.context_tokens must be at least 8000")
	}
	return nil
}
