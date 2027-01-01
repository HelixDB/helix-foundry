package config

import (
	"fmt"
	"math"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// AskConfig drives questions over a load: the backend checks a
// workspace's limits when one is asked, and the foundry-ask-worker runs them
// with the ontology agent sidecar's read-only Ask, through a per-question
// read-only proxy to the ontology's tenant.
type AskConfig struct {
	HTTP         ServiceHTTPConfig `koanf:"http"`
	PollInterval time.Duration     `koanf:"poll_interval"`
	// Lease is how long a claimed question stays owned without a renewal.
	Lease time.Duration `koanf:"lease"`
	// Concurrency is how many questions one worker runs at once; the
	// sidecar's --max-concurrent-asks matches it.
	Concurrency int `koanf:"concurrency"`
	// MaxAttempts caps a question's attempts at a failure a retry may fix;
	// the agent's internal error (INTERNAL) gets at most
	// engine.InternalAttempts.
	MaxAttempts int `koanf:"max_attempts"`
	// RetryBackoff is the wait before a failed attempt's retry.
	RetryBackoff time.Duration `koanf:"retry_backoff"`
	// Defer is how long a question held back by its workspace's running
	// questions or their reservations waits before it is tried again.
	Defer time.Duration `koanf:"defer"`
	// Agent is the sidecar's gRPC address.
	Agent AskAgentConfig `koanf:"agent"`
	// HelixTimeoutSecs is how long the agent waits for one Helix request
	// (the agent's helix.timeout_secs). A read of the graph may make several.
	HelixTimeoutSecs int `koanf:"helix_timeout_secs"`
	// MaxUSD, MaxSteps and MaxWallSecs cap one question.
	MaxUSD      float64 `koanf:"max_usd"`
	MaxSteps    int     `koanf:"max_steps"`
	MaxWallSecs int     `koanf:"max_wall_secs"`
	// MaxReads caps the reads of the graph one question makes (the agent's
	// limits.max_reads, contract 4.39.0): each call of a tool that reads the
	// graph counts one (find_entities, get_entity, query, helix_query and the
	// others; search_sections and read_section don't count), so a question
	// answers in a few reads rather than reading around it.
	MaxReads int `koanf:"max_reads"`
	// ReadWallMS and ReadScanEntities cap each read of the graph a question
	// makes (the agent's limits.read: wall_ms and scan_entities), and each
	// read foundry-read serves (ReadFoundryGraph: the MCP's read_graph,
	// dashboards, the site; its budget's wall_ms and scan_entities): its wall
	// time, in milliseconds, at most MaxWallSecs; and the matches a query may
	// read into memory before it is too broad. A read stopped at one fails
	// its step with an error naming the field and its value, and the agent
	// reads narrower or says it can't answer. The defaults are the agent's
	// own, 5,000 ms and 20,000 matches. Each Helix request of a read still
	// ends at HelixTimeoutSecs, so a wall time past it helps only reads of
	// several requests. A helix_query read runs inside Helix, past both: only
	// HelixTimeoutSecs and MaxWallSecs bound it.
	ReadWallMS       int `koanf:"read_wall_ms"`
	ReadScanEntities int `koanf:"read_scan_entities"`
	// MonthlyUSD is a workspace's monthly budget for questions, separate
	// from foundry.graph.monthly_usd; MaxRunning and PerHour bound its
	// questions at once and asked in an hour. MonthlyUSD, PerHour and the
	// grantee's two may be -1, no cap, on a self-hosted install; a
	// MonthlyUSD of 0 spends nothing.
	MonthlyUSD float64   `koanf:"monthly_usd"`
	MaxRunning int       `koanf:"max_running"`
	PerHour    model.Cap `koanf:"per_hour"`
	// GranteeMonthlyUSD and GranteePerHour bound one grantee of a workspace's
	// source grants (a member, or an agent's key) within those, so one of them
	// can't spend the workspace's questions.
	GranteeMonthlyUSD float64   `koanf:"grantee_monthly_usd"`
	GranteePerHour    model.Cap `koanf:"grantee_per_hour"`
}

// AskAgentConfig is the ontology agent sidecar of the ask worker.
type AskAgentConfig struct {
	Addr string `koanf:"addr"`
}

// AskReadyWait is how long a question's attempt waits for a sidecar still
// starting, before the agent's wall-time cap starts.
const AskReadyWait = 30 * time.Second

// AskWallSecsLimit bounds foundry.ask.max_wall_secs from above: the agent
// prices each step as read from the prompt cache, whose entries live five
// minutes, so it refuses a question allowed that long or longer.
const AskWallSecsLimit = 300

// AskAttemptMargin is what a question's attempt allows beyond the agent's
// wall-time cap: building the request, and the call's tail.
const AskAttemptMargin = 30 * time.Second

// AttemptTimeout bounds one attempt of a question: AskReadyWait for the
// sidecar, then the agent's wall-time cap, MaxWallSecs, which starts with the
// call, and AskAttemptMargin after it, so an agent that stops at its cap is
// never cut off first, however long its sidecar took to come up. The
// question's lease is renewed while the attempt runs, and its boost and proxy
// token last as long as the attempt, so none of them bounds it.
func (a AskConfig) AttemptTimeout() time.Duration {
	return AskReadyWait + time.Duration(a.MaxWallSecs)*time.Second + AskAttemptMargin
}

// MaxMicros is a question's cap, MaxUSD, in millionths of a US dollar.
func (a AskConfig) MaxMicros() int64 { return int64(math.Round(a.MaxUSD * 1e6)) }

// MonthlyMicros is a workspace's monthly budget, MonthlyUSD, in millionths
// of a US dollar.
func (a AskConfig) MonthlyMicros() model.Cap { return capMicros(a.MonthlyUSD) }

// GranteeMonthlyMicros is one grantee's monthly budget, GranteeMonthlyUSD, in
// millionths of a US dollar.
func (a AskConfig) GranteeMonthlyMicros() model.Cap { return capMicros(a.GranteeMonthlyUSD) }

func (a AskConfig) validate() error {
	switch {
	case a.MaxUSD <= 0 || a.MaxSteps < 1 || a.MaxWallSecs < 1 || a.MaxReads < 1:
		return fmt.Errorf("foundry.ask max_usd, max_steps, max_wall_secs and max_reads must be positive")
	case a.MaxWallSecs >= AskWallSecsLimit:
		return fmt.Errorf("foundry.ask.max_wall_secs must be under %d, which the agent refuses", AskWallSecsLimit)
	case a.ReadWallMS < 1 || a.ReadScanEntities < 1:
		return fmt.Errorf("foundry.ask read_wall_ms and read_scan_entities must be positive")
	case a.ReadWallMS > a.MaxWallSecs*1000:
		return fmt.Errorf("foundry.ask.read_wall_ms (%d) must be at most max_wall_secs (%ds) in milliseconds: the agent refuses a read that may outlast its question",
			a.ReadWallMS, a.MaxWallSecs)
	case a.MonthlyUSD > 0 && a.MonthlyUSD < a.MaxUSD:
		return fmt.Errorf("foundry.ask.monthly_usd must be at least max_usd, or 0 to spend nothing")
	case a.MaxRunning < 1 || a.PerHour == 0:
		return fmt.Errorf("foundry.ask max_running and per_hour must be positive")
	case a.GranteeMonthlyUSD != noCapUSD && a.GranteeMonthlyUSD < a.MaxUSD:
		return fmt.Errorf("foundry.ask.grantee_monthly_usd must be at least max_usd")
	case a.GranteePerHour == 0:
		return fmt.Errorf("foundry.ask.grantee_per_hour must be positive")
	}
	return nil
}
