package config

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// GraphConfig drives the foundry-graph-worker, which loads Foundry
// ontologies' databases with the ontology agent sidecar: a load ingests the
// tables of an approved version, then extracts the documents, writing through
// a per-attempt proxy to the ontology's tenant; a delete removes an old load.
type GraphConfig struct {
	HTTP         ServiceHTTPConfig `koanf:"http"`
	PollInterval time.Duration     `koanf:"poll_interval"`
	// Lease is how long a claimed job stays owned without a renewal. An
	// attempt with no renewal for Lease less HelixTimeoutSecs stops writing,
	// so it must be at least twice HelixTimeoutSecs.
	Lease time.Duration `koanf:"lease"`
	// Concurrency is how many jobs one worker runs at once, of different
	// ontologies; its sidecar's --max-concurrent-turns leaves room for them
	// beside the drafts, and its work volume holds Concurrency times
	// Agent.MaxWorkBytes. A deployment that runs a worker per pod keeps 1 and
	// runs more jobs with more replicas.
	Concurrency int `koanf:"concurrency"`
	// MaxRunningPerWorkspace is how many jobs of one workspace run at once
	// across the workers, deletes aside, so one workspace can't hold every
	// worker: a deployment of many keeps it below its workers' slots (replicas
	// times Concurrency), and one that runs a single workspace sets it to
	// Concurrency.
	MaxRunningPerWorkspace int `koanf:"max_running_per_workspace"`
	// Timeout bounds one attempt: downloads, Ingest and Extract.
	Timeout time.Duration `koanf:"timeout"`
	// MaxAttempts caps a job's attempts at a failure a retry may fix; the
	// agent's internal error (INTERNAL) gets at most
	// engine.InternalAttempts. An attempt that reaches Timeout after
	// writing a new chunk doesn't count.
	MaxAttempts int `koanf:"max_attempts"`
	// RetryBackoff is the first retry's wait, doubling after. It must exceed
	// twice the agent's Helix timeout, so a write that timed out has settled.
	RetryBackoff time.Duration `koanf:"retry_backoff"`
	// ShutdownDrain is how long a stopping worker lets the agent's stream end
	// by itself before cancelling it; it must fit the pod's grace period.
	ShutdownDrain time.Duration `koanf:"shutdown_drain"`
	// Agent is the sidecar: its gRPC address and the volume it reads.
	Agent GraphAgentConfig `koanf:"agent"`
	// HelixTimeoutSecs is how long the agent waits for one Helix request.
	HelixTimeoutSecs int `koanf:"helix_timeout_secs"`
	// ChunkRows is the most rows one Ingest write holds.
	ChunkRows int `koanf:"chunk_rows"`
	// DocumentsInFlight is how many documents Extract works on at once.
	DocumentsInFlight int `koanf:"documents_in_flight"`
	// MaxJobUSD caps one job's model spend; MonthlyUSD a workspace's per
	// calendar month, across its ontologies, checked before work is queued
	// and when it runs (MonthBudget). MonthlyUSD is at least MaxJobUSD, or 0,
	// which spends nothing, or -1, no cap, on a self-hosted install.
	MaxJobUSD  float64 `koanf:"max_job_usd"`
	MonthlyUSD float64 `koanf:"monthly_usd"`
	// Apply makes a refresh bring the current load up to date in place,
	// writing only what changed; off, every refresh builds a new load.
	Apply bool `koanf:"apply"`
	// RemapInPlace lets a subgraph reload (ReloadFoundryLoad with a
	// version_id) move the current load in place to the ontology's current
	// version, when that differs from the load's only inside the subgraphs
	// reloaded (engine contract 4.50.0's remap;
	// HELIX_FOUNDRY__GRAPH__REMAP_IN_PLACE). Off by default: a person loads
	// the new version in full. It needs foundry.ontology.split_subgraphs,
	// which every subgraph reload does.
	RemapInPlace bool `koanf:"remap_in_place"`
	// RebuildEvery is how long a load is applied to before an apply that
	// brings it up to date queues a full load of the same snapshots, which is
	// compared with it: drift is what applies left unlike a fresh load.
	RebuildEvery time.Duration `koanf:"rebuild_every"`
	// RetainLoads is how many loads an ontology keeps: the current one; when
	// it is at least 2, one ready or partial load to roll back to that holds
	// no purged People enrichment profiles (at the end of the job that made a
	// new load current, the one it replaced; at any other job's end, the
	// newest); and the newest ready, partial or failed others. Older ones are
	// deleted.
	RetainLoads int `koanf:"retain_loads"`
	// DeleteBatch is the most nodes or edges one request of a load's delete
	// removes, 1 to 5,000.
	DeleteBatch int `koanf:"delete_batch"`
	// LoadRateLimit is the gateway rate limit an ontology's database gets
	// while an attempt writes it, where its plan's is lower. Zero turns it off.
	LoadRateLimit GraphLoadRateLimit `koanf:"load_rate_limit"`
}

// GraphLoadRateLimit is a load's rate limit: both numbers set, or
// neither (off).
type GraphLoadRateLimit struct {
	RequestsPerSecond uint64 `koanf:"requests_per_second"`
	Burst             uint64 `koanf:"burst"`
}

// Enabled reports whether loads lift their database's rate limit.
func (l GraphLoadRateLimit) Enabled() bool { return l.RequestsPerSecond > 0 }

func (l GraphLoadRateLimit) validate() error {
	if (l.RequestsPerSecond == 0) != (l.Burst == 0) || l.RequestsPerSecond > math.MaxUint32 || l.Burst > math.MaxUint32 {
		return fmt.Errorf("foundry.graph.load_rate_limit requests_per_second and burst must both be set, up to %d, or both be 0 (off)", uint32(math.MaxUint32))
	}
	return nil
}

// GraphAgentConfig is the ontology agent sidecar of the graph worker.
type GraphAgentConfig struct {
	Addr string `koanf:"addr"`
	// WorkDir is the volume the worker shares with the sidecar, which serves
	// it read-only as --files-root.
	WorkDir string `koanf:"work_dir"`
	// MaxWorkBytes caps the snapshots one load unpacks into WorkDir; the
	// volume holds Concurrency times it.
	MaxWorkBytes int64 `koanf:"max_work_bytes"`
	// CacheKeepBytes is what the worker's snapshot cache keeps of files no
	// load uses, for the next loads (engine.SnapshotCache.KeepBytes):
	// every sync replaces its snapshots, so the old ones go past it.
	CacheKeepBytes int64 `koanf:"cache_keep_bytes"`
}

// MonthBudget is the graph budget of the UTC calendar month now is in: what
// the workspace's jobs created since its first day may spend, MonthlyUSD,
// of which work no person started leaves MaxJobUSD, or half the month where
// that is less, so a month no larger than one job still refreshes
// (model.FoundryGraphBudget.CapFor).
func (g GraphConfig) MonthBudget(now time.Time) model.FoundryGraphBudget {
	now = now.UTC()
	reserve := g.MaxJobUSD
	if g.MonthlyUSD != noCapUSD {
		reserve = min(reserve, g.MonthlyUSD/2)
	}
	return model.FoundryGraphBudget{
		Since:         time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC),
		CapMicros:     capMicros(g.MonthlyUSD),
		ReserveMicros: int64(math.Round(reserve * 1e6)),
	}
}

// GraphRetryFloor is the least foundry.graph.retry_backoff and lease may be:
// twice the agent's Helix timeout, so a write that timed out has committed or
// not by the time the retry reads the store, and an attempt stops writing a
// Helix timeout before its lease could lapse.
func (g GraphConfig) GraphRetryFloor() time.Duration {
	return 2 * time.Duration(g.HelixTimeoutSecs) * time.Second
}

// SetAllowances maps a connector kind to what work no person started
// (refreshes, and extracts no one asked for) may spend in a UTC month
// extracting the documents of the sets that kind owns: on each set, and on
// all of a workspace's sets of the kind together. Every event source's kind
// (model.TakesPieces) has the API sources' allowance, and the store counts
// their sets together as one kind's. Without monthly budgets
// (Foundry.WithoutMonthlyBudgets) the amounts are no cap, and the kinds stay:
// their sets are still read and held apart. A kind it leaves out has no
// allowance; its sets draw on the graph's budget alone
// (GraphConfig.MonthBudget).
func (f Foundry) SetAllowances() map[string]model.FoundrySetAllowance {
	sources := model.FoundrySetAllowance{
		SetMicros:       capMicros(f.Events.MaxSystemUSDPerSourceMonth),
		WorkspaceMicros: capMicros(f.Events.MaxSystemUSDPerWorkspaceMonth),
	}
	out := map[string]model.FoundrySetAllowance{}
	for _, kind := range model.PieceKinds() {
		out[kind] = sources
	}
	return out
}

// graphFloorError says which of foundry.graph's lease and retry_backoff are
// under twice helix_timeout_secs, both at once when both are, and the least
// each may be.
func (c *Config) graphFloorError(g GraphConfig) error {
	floor := g.GraphRetryFloor()
	var under, raise []string
	for _, v := range []struct {
		key, env, what string
		value          time.Duration
	}{
		{"lease", "FOUNDRY_GRAPH_LEASE", "the lease", g.Lease},
		{"retry_backoff", "FOUNDRY_GRAPH_RETRY_BACKOFF", "the backoff", g.RetryBackoff},
	} {
		if v.value < floor {
			under = append(under, fmt.Sprintf("foundry.graph.%s%s is %s", v.key, c.localName(" ("+v.env+")"), v.value))
			raise = append(raise, v.what)
		}
	}
	return fmt.Errorf("%s, under twice helix_timeout_secs%s (%ds): raise %s to at least %s, or lower the timeout",
		strings.Join(under, " and "), c.localName(" (FOUNDRY_GRAPH_HELIX_TIMEOUT_SECS)"), g.HelixTimeoutSecs,
		strings.Join(raise, " and "), floor)
}
