package config

import (
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// AgentAttemptMargin is what an agent generation's attempt needs beyond the
// agent's wall-time cap: the snapshot downloads before the call, and the two
// minutes the call may outlast the cap (engine.TurnTail).
const AgentAttemptMargin = 5 * time.Minute

// OntologyConfig drives the foundry-ontology-worker, which drafts
// ontologies with the ontology agent from the snapshots in
// foundry.sync.data_bucket.
type OntologyConfig struct {
	HTTP         ServiceHTTPConfig `koanf:"http"`
	PollInterval time.Duration     `koanf:"poll_interval"`
	// Lease is how long a claimed generation stays owned without a renewal.
	Lease time.Duration `koanf:"lease"`
	// Timeout bounds one attempt: the downloads and the agent's turn.
	Timeout time.Duration `koanf:"timeout"`
	// MaxAttempts caps a generation's attempts at a failure a retry may fix;
	// the agent's internal error (INTERNAL) gets at most
	// engine.InternalAttempts.
	MaxAttempts int `koanf:"max_attempts"`
	// MaxTables caps the tables, synced and table files, one generation
	// reads. It, MaxDocumentSets and PerHour may be -1, no cap, on a
	// self-hosted install.
	MaxTables model.Cap `koanf:"max_tables"`
	// MaxDocumentSets caps the document sets one generation, and so its
	// version's loads, read.
	MaxDocumentSets model.Cap `koanf:"max_document_sets"`
	// PerHour caps the generations a workspace may start in an hour; the
	// backend checks it when one is requested.
	PerHour model.Cap `koanf:"per_hour"`
	// AnswerDays is how long a generation waits for answers to the agent's
	// questions: after it, the worker answers each with the agent's default
	// and carries on, so an ontology is never held by questions no one
	// answers. The API says when (answers_due_at).
	AnswerDays int `koanf:"answer_days"`
	// MaxQuestionRounds caps the rounds of questions one generation may
	// ask: each answer pays for another turn, which counts toward no hourly
	// cap, so a turn that asks once the generation has had this many fails
	// it.
	MaxQuestionRounds int `koanf:"max_question_rounds"`
	// Concurrency is the drafts one worker runs at once, each holding one
	// of the agent's turns (its --max-concurrent-turns, which must be at
	// least this plus the graph worker's jobs at once plus two, for a
	// revision and an enrichment measure). The drafts share one snapshot
	// cache, which keeps every file an attempt reads until it ends.
	Concurrency int `koanf:"concurrency"`
	// RevisionLane runs revisions (an edit's preview or save) in a lane of
	// their own, one at a time beside the drafts, so an edit never waits
	// behind a draft; the agent then needs a turn for it. Off, drafts and
	// revisions share the Concurrency slots, as a hosted replica sized for one
	// attempt at a time runs them.
	RevisionLane bool `koanf:"revision_lane"`
	// MaxRunningPerWorkspace is how many generations of one workspace run at
	// once across the workers, in each lane, so one workspace can't hold
	// every worker: a deployment of many keeps it below its workers' slots
	// (replicas times Concurrency), and one that runs a single workspace sets
	// it to Concurrency.
	MaxRunningPerWorkspace int         `koanf:"max_running_per_workspace"`
	Agent                  AgentConfig `koanf:"agent"`
	// SplitSubgraphs lets :revise take a partition, which splits a version
	// into subgraphs (HELIX_FOUNDRY__ONTOLOGY__SPLIT_SUBGRAPHS), a question
	// pick the subgraphs it reads (its scope's pick; auto and all are taken
	// either way), and subgraph drafting run: plans, their proposals, a
	// version's split proposal, plan advice and verifying a subgraph
	// (server/api/ontology_plans.go); off by default. It gates nothing else: a
	// split or plan step already queued still runs, split versions still
	// read and load, and making a version current still moves the load
	// between versions that differ in subgraphs alone.
	SplitSubgraphs bool `koanf:"split_subgraphs"`
	// PlanAdvice bounds plan advice (AdviseOntologyPlan), which only runs
	// while SplitSubgraphs is on: plan_advice.per_user_per_hour is one
	// person's calls an hour (30; HELIX_FOUNDRY__ONTOLOGY__PLAN_ADVICE__PER_USER_PER_HOUR)
	// and plan_advice.monthly_usd a workspace's month of them (1.0;
	// HELIX_FOUNDRY__ONTOLOGY__PLAN_ADVICE__MONTHLY_USD). They count the
	// rows of kind plan_advice in company research's ledger, apart from its
	// research and goals, which never count advice. A call past either
	// answers one draft with no reason, as any failure of advice does.
	PlanAdvice CompanyResearchConfig `koanf:"plan_advice"`
}

// AnswerWait is AnswerDays as a duration.
func (o OntologyConfig) AnswerWait() time.Duration {
	return time.Duration(o.AnswerDays) * 24 * time.Hour
}

// AgentConfig is the ontology agent the worker drafts with: a
// sidecar in the worker's pod serving gRPC on loopback, reading the snapshots
// the worker decompresses into WorkDir.
type AgentConfig struct {
	// Addr is the sidecar's gRPC address.
	Addr string `koanf:"addr"`
	// WorkDir is the volume the worker shares with the sidecar, which serves
	// it as --files-root.
	WorkDir string      `koanf:"work_dir"`
	Limits  AgentLimits `koanf:"limits"`
	// MaxWorkBytes caps the snapshots one generation unpacks into WorkDir;
	// it stays below the volume's size.
	MaxWorkBytes int64 `koanf:"max_work_bytes"`
	// CacheKeepBytes is what the worker's snapshot cache keeps of files no
	// generation uses (engine.SnapshotCache.KeepBytes).
	CacheKeepBytes int64 `koanf:"cache_keep_bytes"`
}

// AgentLimits are the caps the agent enforces on one turn.
// foundry.ontology.timeout must leave AgentAttemptMargin above max_wall_secs.
type AgentLimits struct {
	MaxUSD      float64 `koanf:"max_usd"`
	MaxSteps    int     `koanf:"max_steps"`
	MaxWallSecs int     `koanf:"max_wall_secs"`
}
