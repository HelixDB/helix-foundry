package model

import (
	"encoding/json"
	"time"
)

// FoundryGraphJobKind is what a graph job does.
type FoundryGraphJobKind string

const (
	// FoundryGraphJobLoad creates a load, whose id is its own, and fills it
	// with a version's tables, then the documents. The website's Load queues
	// it. A load that failed may be continued by another load job, with an id
	// of its own (store.RetryFoundryLoad).
	FoundryGraphJobLoad FoundryGraphJobKind = "load"
	// FoundryGraphJobExtract extracts documents into a load: the current one
	// when it was queued, by an upload, a change of current load or the end
	// of a job that owed it.
	FoundryGraphJobExtract FoundryGraphJobKind = "extract"
	// FoundryGraphJobDelete deletes a load from the database.
	FoundryGraphJobDelete FoundryGraphJobKind = "delete"
	// FoundryGraphJobApply brings the current load up to its tables' newest
	// snapshots in place, writing only what changed, then extracts the
	// documents it waits for. A refresh queues it instead of a new load.
	FoundryGraphJobApply FoundryGraphJobKind = "apply"
	// FoundryGraphJobResend sends documents its load already holds to the
	// engine again: those the load owes a resend (FoundryLoadResend). A
	// person's approval of a held claim queues it, so the engine writes what
	// the approval releases from the review the load keeps, at no cost.
	FoundryGraphJobResend FoundryGraphJobKind = "resend"
	// FoundryGraphJobReload brings subgraphs of the current load up to date
	// in place (FoundryReload): the tables their mappings read at their
	// newest snapshots, every other mapped table at the snapshot the load
	// holds, then extracts the documents it waits for, as an apply does. A
	// person asks for it; a sync never queues one.
	FoundryGraphJobReload FoundryGraphJobKind = "reload"
)

// FoundryGraphJobStatus is where a graph job is in its run.
type FoundryGraphJobStatus string

const (
	FoundryGraphJobQueued          FoundryGraphJobStatus = "queued"
	FoundryGraphJobRunning         FoundryGraphJobStatus = "running"
	FoundryGraphJobSucceeded       FoundryGraphJobStatus = "succeeded"
	FoundryGraphJobBudgetExhausted FoundryGraphJobStatus = "budget_exhausted"
	FoundryGraphJobFailed          FoundryGraphJobStatus = "failed"
	// FoundryGraphJobCancelled is a job ended from outside: a delete a new
	// load preempted, or any job of a deleted ontology. A worker running it
	// loses its lease and stops.
	FoundryGraphJobCancelled FoundryGraphJobStatus = "cancelled"
)

// Live reports a job that is queued or running.
func (s FoundryGraphJobStatus) Live() bool {
	return s == FoundryGraphJobQueued || s == FoundryGraphJobRunning
}

// FoundryGraphJobPhase is the step a graph job is on. A load starts at
// provisioning, an extract at documents; a load whose tables are in resumes
// at documents. A delete is always at deleting.
type FoundryGraphJobPhase string

const (
	// FoundryGraphJobProvisioning prepares an attempt: the agent, the
	// database's proxy, the snapshots and the documents.
	FoundryGraphJobProvisioning FoundryGraphJobPhase = "provisioning"
	FoundryGraphJobIngest       FoundryGraphJobPhase = "ingest"
	FoundryGraphJobDocuments    FoundryGraphJobPhase = "documents"
	FoundryGraphJobFinishing    FoundryGraphJobPhase = "finishing"
	FoundryGraphJobDeleting     FoundryGraphJobPhase = "deleting"
)

// RunsIngest reports whether an attempt starting at this phase loads the tables.
func (p FoundryGraphJobPhase) RunsIngest() bool {
	return p == FoundryGraphJobProvisioning || p == FoundryGraphJobIngest
}

// FoundryGraphJobProgress is how far a job got.
type FoundryGraphJobProgress struct {
	// ChunksDone is the chunks of rows an Ingest wrote; for a delete, the
	// load's nodes and edges removed by every attempt so far.
	ChunksDone     int
	DocumentsDone  int
	DocumentsTotal int
}

// FoundryGraphJobSpend is model spend, in millionths of a US dollar and tokens.
type FoundryGraphJobSpend struct {
	USDMicros    int64
	InputTokens  int64
	OutputTokens int64
}

// FoundryBoostHolder is the kind of work whose attempts hold boosts, as
// foundry_boost_holders.kind stores it.
type FoundryBoostHolder string

const (
	// FoundryBoostLoad is a graph job (foundry_load_jobs): a load, an
	// extract or a load's delete, which writes the database.
	FoundryBoostLoad FoundryBoostHolder = "load"
	// FoundryBoostQuestion is a question (foundry_questions), which reads it.
	FoundryBoostQuestion FoundryBoostHolder = "question"
	// FoundryBoostRevision is a revision generation
	// (foundry_ontology_generations with a revise input), which reads it to
	// measure the revision.
	FoundryBoostRevision FoundryBoostHolder = "revise"
)

// Valid reports whether h is one of the holders above.
func (h FoundryBoostHolder) Valid() bool {
	switch h {
	case FoundryBoostLoad, FoundryBoostQuestion, FoundryBoostRevision:
		return true
	}
	return false
}

// FoundryLoadBoost is one job or question attempt's leased rate limit on a
// tenant. Independent holders hold independent leases, whose active limits
// are combined, in place of the tenant's plan limit when that is lower.
type FoundryLoadBoost struct {
	TenantID string
	Holder   FoundryBoostHolder
	// JobID is the graph job's, the question's or the revision generation's id.
	JobID string
	// Attempt is the job's attempt number: a later attempt takes the boost
	// over, and an earlier one can no longer remove it.
	Attempt           int
	RequestsPerSecond uint64
	Burst             uint64
	// TTL is how long the boost outlives an attempt that never removes it.
	TTL time.Duration
}

// FoundryGraphJob is one leased unit of work on an ontology's database. An
// ontology has at most one live job, which is the database's only Foundry
// writer.
type FoundryGraphJob struct {
	ID          string
	WorkspaceID string
	OntologyID  string
	// VersionID is the version of its load, whose ontology and mappings the
	// job writes.
	VersionID string
	// LoadID is the load the job writes or deletes: a load job's own id,
	// unless it continues a load an earlier job left failed (Continues).
	LoadID string
	Kind   FoundryGraphJobKind
	Status FoundryGraphJobStatus
	Phase  FoundryGraphJobPhase
	// ClientToken makes queueing a load idempotent; extract jobs have none.
	ClientToken   *string
	LeaseOwner    *string
	LeaseUntil    *time.Time
	Attempts      int
	NextAttemptAt time.Time
	Error         *string
	Report        json.RawMessage
	Progress      FoundryGraphJobProgress
	// LastProgressAt is when Progress last counted a chunk or document; nil
	// until it has.
	LastProgressAt    *time.Time
	Spend             FoundryGraphJobSpend
	RequestedByUserID *string
	CreatedAt         time.Time
	StartedAt         *time.Time
	FinishedAt        *time.Time
	// IndexesPendingSince is when the job's attempts began finding an index
	// still building, kept across those retries; nil while none is pending.
	IndexesPendingSince *time.Time
	// Continuable is a load job that ended failed for a reason a later job of
	// the same load may get past (FoundryGraphJobOutcome.Continuable).
	Continuable bool
	// AwaitsAllowance is a job the workspace's AI allowance stopped, whose
	// load goes on once there is more (FoundryGraphJobOutcome.AwaitsAllowance).
	AwaitsAllowance bool
	// Sources are the snapshots a load job reads, pinned on its first
	// attempt; a reload's, pinned when it is queued, and those of a load job
	// that continues a load, which the job that failed pinned.
	Sources []FoundryLoadSource
	// Reload is a reload job's selection, and for a remap the version its
	// load moves from: set exactly when Kind is FoundryGraphJobReload.
	Reload *FoundryReload
	// GraphTouchedAt is when an attempt of the job first sent the engine an
	// Ingest, as the job was claimed: nil while none has (a reload's,
	// store.MarkFoundryGraphJobTouched).
	GraphTouchedAt *time.Time
	// Origin and RefreshesLoadID are written to the load a load job creates;
	// a claim reads both back from the job's load.
	Origin          FoundryLoadOrigin
	RefreshesLoadID *string
}

// FoundryAllowanceToken, with the id of the job the workspace's AI allowance
// stopped, is the client token of the job that goes on from it on its own
// (store.QueueFoundryAllowanceWake).
const FoundryAllowanceToken = "allowance:"

// Continues reports a load job that continues a load an earlier job left
// failed, or that the workspace's AI allowance stopped: it writes that load,
// whose id isn't its own.
func (j *FoundryGraphJob) Continues() bool {
	return j.Kind == FoundryGraphJobLoad && j.ID != j.LoadID
}

// FoundryGraphJobUpdate is what a running attempt records as it goes.
type FoundryGraphJobUpdate struct {
	Phase    FoundryGraphJobPhase
	Progress FoundryGraphJobProgress
	// IngestViolations, once the attempt's Ingest is done and its report
	// counted them, is the job's load's FoundryLoad.IngestViolations. Nil
	// leaves the load's count as it is.
	IngestViolations *uint64
	// Report, given once as the attempt's Ingest is done, is the job's
	// report so far. Nil leaves the job's as it is.
	Report json.RawMessage
}

// FoundryGraphJobOutcome ends an attempt. A non-nil RetryAt requeues the job;
// otherwise Status is succeeded, budget_exhausted or failed, and a delete
// job never ends budget_exhausted.
type FoundryGraphJobOutcome struct {
	RetryAt *time.Time
	// Uncounted, only with RetryAt, means the attempt did nothing wrong: the
	// worker stopped during it (a deploy or a restart), or the database was
	// still building an index. The retry gives the attempt back, so it
	// doesn't count against max_attempts.
	Uncounted bool
	// IndexesPendingSince is the job's FoundryGraphJob.IndexesPendingSince
	// after this attempt: when an index still building was first found, for
	// a retry of one; nil clears it.
	IndexesPendingSince *time.Time
	Status              FoundryGraphJobStatus
	// Error is why, written for the customer.
	Error string
	// IngestDone means the version's tables are in the load: a retry skips
	// Ingest.
	IngestDone bool
	Report     json.RawMessage
	Progress   FoundryGraphJobProgress
	// ReindexReviews says the attempt may have changed the load's reviews
	// past the documents it recorded: it sent an Extract (its end-of-run
	// sweep, the value decisions it carried) or an apply's diff changed
	// rows. The load's review cards are owed a full pass.
	ReindexReviews bool
	// HeldSets, only with Status budget_exhausted, are the sets with an
	// allowance (FoundrySetAllowance) some of whose documents the job left
	// unrecorded when a budget, theirs, the job's or the month's, stopped
	// it. A partial refresh that held some
	// never drops what the load it refreshed extracted of them: it replaces
	// that load only once it recorded every document of theirs that load
	// recorded, those deleted since included, and is deleted otherwise
	// (FinishFoundryGraphJob). Any other job ignores them.
	HeldSets []string
	// MoveSent means the attempt sent its load's move in place (a resend
	// job's fold): only such an attempt's failure counts against the move
	// (store failFoundryLoadMove), not one that failed before it.
	MoveSent bool
	// GraphUntouched, only on a reload that ends failed with its tables not
	// in, means no attempt of the job sent the engine an Ingest (the job as
	// claimed had no GraphTouchedAt) and this one stopped before or at a
	// refusal the engine gives before it writes: the load is as it was, so
	// no full refresh follows. The worker alone can tell: this attempt
	// marks the job touched as it sends its Ingest.
	GraphUntouched bool
	// ModelUnread, only with Status budget_exhausted, means the model left
	// documents unread, not a budget: a workspace's own provider refused its
	// key or quota, or the model failed documents the run sent. A load job's
	// partial load a person started then replaces the current load, as a
	// ready one would, so they are read again (QueueFoundryReread); one a
	// budget stopped waits for a person.
	ModelUnread bool
	// AwaitsAllowance means the workspace's AI allowance stopped the job's
	// work, not a cap of its own: with Status budget_exhausted the job's, and
	// with succeeded a resend's fill, paused. The work goes on by itself once
	// there is more (store.QueueFoundryAllowanceWake).
	AwaitsAllowance bool
	// Continuable, only with Status failed, means what failed the job may
	// have passed: its attempts ran out, or no document could be read. A load
	// job's load can then be continued (store.RetryFoundryLoad); one refused
	// for good, by the engine or for what it reads, would fail the same way.
	Continuable bool
	// Next is what an ended job may queue after it; a retry ignores it.
	Next FoundryGraphNext
}

// FoundryGraphNext is what the end of a job leaves behind: the ontology keeps
// RetainLoads loads, and the job may queue one more, an extract of the
// current load it owes (within Budget) or else a delete of the oldest load
// being deleted, with the id given here.
type FoundryGraphNext struct {
	ExtractID string
	DeleteID  string
	// ResendID is the id of the resend job queued when the current load owes
	// documents one (FoundryLoadResend) and nothing else goes first.
	ResendID string
	// RefreshID is the id of the full refresh load an apply or a reload
	// queues: in its place when it failed before its tables were in (a
	// reload only once an attempt of it sent an Ingest), or, for an apply,
	// after it when the load it brought up to date was built before
	// RebuildBefore (a rebuild of the same snapshots, which the rebuild then
	// compares it with).
	RefreshID     string
	RebuildBefore time.Time
	Budget        FoundryGraphBudget
	RetainLoads   int
}

// FoundryGraphJobFinish is what finishing an attempt did.
type FoundryGraphJobFinish string

const (
	// FoundryGraphJobRetried requeued the job after a failed attempt.
	FoundryGraphJobRetried FoundryGraphJobFinish = "retried"
	// FoundryGraphJobMerged requeued a finished attempt because documents
	// uploaded during it still wait for its load, the current one: the next
	// attempt extracts them.
	FoundryGraphJobMerged FoundryGraphJobFinish = "merged"
	// FoundryGraphJobEnded ended the job with the outcome's status.
	FoundryGraphJobEnded FoundryGraphJobFinish = "ended"
)

// FoundryGraphBudget is a workspace's monthly cap on graph spend: work is
// queued, and spends, only while the jobs created since Since spent under
// its cap (CapFor). Work no person started stops ReserveMicros (one job's
// cap, or half a small month) short of CapMicros, so a backlog nobody asked
// for always leaves a person that much of the month.
type FoundryGraphBudget struct {
	Since         time.Time
	CapMicros     Cap
	ReserveMicros int64
}

// CapFor is the month's cap for a job requestedBy a person, or by nobody
// (nil): a refresh, or an extract no one asked for, stops ReserveMicros
// short of CapMicros, and is held back at nothing by no cap.
func (b FoundryGraphBudget) CapFor(requestedBy *string) Cap {
	if requestedBy != nil || b.CapMicros == NoCap {
		return b.CapMicros
	}
	// Never below 0, where a reserve past the cap could read as NoCap.
	return max(b.CapMicros-Cap(b.ReserveMicros), 0)
}

// FoundrySetAllowance is what work no person started (refreshes, and
// extracts no one asked for) may spend in a UTC month extracting the
// documents of the sets one connector kind owns, in millionths of a US
// dollar: SetMicros on each set, and WorkspaceMicros on all of a
// workspace's sets of the kind together. Both are positive
// (config.Foundry.SetAllowances), or NoCap once the workspace's AI allowance
// decides instead. It bounds that work within the graph budget's share for it
// (FoundryGraphBudget.CapFor), never beyond.
type FoundrySetAllowance struct {
	SetMicros       Cap
	WorkspaceMicros Cap
}

// FoundryDocumentSetSpend is what work no person started spent, in
// millionths of a US dollar, extracting a connector's set's documents in one
// UTC month, as read (provider.FoundryDocumentSetSpend): USDMicros on the
// set, and WorkspaceUSDMicros on all of its workspace's sets of
// ConnectorKind together, this one and those of deleted connectors
// included. Skipped means a sync of the set's stream left documents
// unwritten in some month while work no person started could spend no more
// on the set: the next sync with room reads in full.
type FoundryDocumentSetSpend struct {
	SetID              string
	ConnectorKind      string
	ConnectorName      string
	USDMicros          int64
	WorkspaceUSDMicros int64
	Skipped            bool
}
