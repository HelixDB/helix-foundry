package model

import (
	"encoding/json"
	"time"
)

// The rows of decision discovery's tables (migration 20261228000000) as the
// store reads and writes them. The closed sets they hold are
// foundry_findings.go's.

// FoundryFindingsReason is why an ontology is owed a run, and why a run was made:
// the widest owed wins (full > manual > hunt > recheck).
type FoundryFindingsReason string

const (
	FoundryFindingsFull    FoundryFindingsReason = "full"
	FoundryFindingsManual  FoundryFindingsReason = "manual"
	FoundryFindingsHunt    FoundryFindingsReason = "hunt"
	FoundryFindingsRecheck FoundryFindingsReason = "recheck"
)

// Width orders reasons, a wider owing the work of a narrower.
func (r FoundryFindingsReason) Width() int {
	switch r {
	case FoundryFindingsFull:
		return 3
	case FoundryFindingsManual:
		return 2
	case FoundryFindingsHunt:
		return 1
	}
	return 0
}

// FoundryFindingsRunStatus is where a run stands.
type FoundryFindingsRunStatus string

const (
	FoundryFindingsRunning    FoundryFindingsRunStatus = "running"
	FoundryFindingsPublished  FoundryFindingsRunStatus = "published"
	FoundryFindingsIncomplete FoundryFindingsRunStatus = "incomplete"
	FoundryFindingsPaused     FoundryFindingsRunStatus = "paused"
	FoundryFindingsDeferred   FoundryFindingsRunStatus = "deferred"
	FoundryFindingsFailed     FoundryFindingsRunStatus = "failed"
	// FoundryFindingsStale: its lease was taken (an enrichment purge) or its
	// lease lapsed; it published nothing.
	FoundryFindingsStale FoundryFindingsRunStatus = "stale"
)

// FoundryFindingsAgent is what the swarm did in a run.
type FoundryFindingsAgent string

const (
	FoundryFindingsAgentRan     FoundryFindingsAgent = "ran"
	FoundryFindingsAgentSkipped FoundryFindingsAgent = "skipped"
	FoundryFindingsAgentPaused  FoundryFindingsAgent = "paused"
)

// FoundryFindingsRun is a findings run (foundry_finding_runs).
type FoundryFindingsRun struct {
	ID, WorkspaceID, OntologyID string
	LoadID                      string
	// LoadRev is the load's rev when the run started (FoundryFindingsLoadState.Rev).
	LoadRev       uint64
	VersionID     string
	AskedOn       time.Time
	Reason        FoundryFindingsReason
	Status        FoundryFindingsRunStatus
	Agent         *FoundryFindingsAgent
	AgentReason   string
	Counts        json.RawMessage
	Coverage      json.RawMessage
	HelixRequests uint32
	USDMicros     int64
	Error         string
	StartedAt     time.Time
	FinishedAt    *time.Time
}

// FoundryFindingsClaim is a run a worker claimed: the run, what was owed and
// where an incomplete run left off.
type FoundryFindingsClaim struct {
	Run    FoundryFindingsRun
	Reason FoundryFindingsReason
	// Cursor is where the last incomplete run stopped ("" for none).
	Cursor string
	// ViewedAt is when a person last looked at the ontology's findings.
	ViewedAt *time.Time
}

// FoundryFindingsRunEnd is how a run ended, for FinishFoundryFindingRun.
type FoundryFindingsRunEnd struct {
	// Status is published, incomplete, paused, deferred or failed.
	Status      FoundryFindingsRunStatus
	Agent       *FoundryFindingsAgent
	AgentReason string
	Counts      json.RawMessage
	Coverage    json.RawMessage
	// HelixRequests and USDMicros are the run's.
	HelixRequests uint32
	USDMicros     int64
	Error         string
	// AskedOn is the day the run asked as of, when it is not the day it started (the sample company is always asked
	// at its anchor); zero leaves the day the run was started on.
	AskedOn time.Time
	// Cursor is where an incomplete run resumes ("" for none).
	Cursor string
	// Retry is how long until an unpublished run is owed again (a published
	// one is owed by its ontology's activity). At least a second.
	Retry time.Duration
}

// FoundryFindingsLoadState is where an ontology's current load stands: the
// load, the rev (the newest graph job that wrote it, in microseconds since the
// epoch, 0 for none) and whether a graph job or an enrichment write is live on
// it, which makes a read of it overlap that write.
type FoundryFindingsLoadState struct {
	LoadID    string
	VersionID string
	Rev       uint64
	Writing   bool
}

// FoundryFindingsMeasure is one measure key's answer in one run: either an
// Answer or a Failure (an answered one never has a failure).
type FoundryFindingsMeasure struct {
	// Key is the plan's key text; the table's key is its SHA-256.
	Key      string
	Identity string
	Family   FindingFamily
	// Read is the Read item as sent.
	Read       json.RawMessage
	Answer     json.RawMessage
	AnswerHash string
	Failure    string
	Unfilled   bool
	TimeDep    bool
	Requests   uint32
	// Basis is the plan's basis (sha256 hex).
	Basis      string
	LoadID     string
	LoadRev    uint64
	VersionID  string
	AskedOn    time.Time
	MeasuredAt time.Time
}

// FoundryFindingsMeasurePair is a key's current measure and the one before it,
// read on a different load state.
type FoundryFindingsMeasurePair struct {
	Current FoundryFindingsMeasure
	Prev    *FoundryFindingsMeasure
}

// FoundryFindingsSeries is a measure's history (foundry_finding_series): Points
// is findings.History's packed form.
type FoundryFindingsSeries struct {
	ID, OntologyID, WorkspaceID string
	Identity, Point             string
	Family                      FindingFamily
	Unit                        string
	Basis                       string
	Points                      []byte
	LastLoadID                  string
	LastLoadRev                 uint64
	LastPointOn                 time.Time
	ResetAt, UnplannedSince     *time.Time
	KeepRank                    uint8
}

// FoundryFindingsSubject is the entity a lead is about. ID is empty once the
// lead is dismissed; Hash (SHA-256 of type and identity) is what exclusion and
// lookup use.
type FoundryFindingsSubject struct {
	Type string
	ID   string
	Hash []byte
}

// FoundryFindingsProof is a finding's proof (foundry_finding_proofs).
type FoundryFindingsProof struct {
	JSON    json.RawMessage
	Hash    string
	AskedOn time.Time
	// ExpiredAt is when its answers were stripped, nil while whole.
	ExpiredAt *time.Time
}

// FoundryFinding is a finding as listed and read. Context and Proof are
// loaded only when asked for.
type FoundryFinding struct {
	OntologyID, WorkspaceID, Fingerprint string
	Kind                                 FindingKind
	Family                               FindingFamily
	Tab                                  FindingTab
	Origin                               FindingOrigin
	Challenge                            FindingChallenge
	Status                               FindingStatus
	// DecidedBy and DecidedAt are who last acknowledged, accepted or dismissed it.
	DecidedBy                                              string
	DecidedAt                                              *time.Time
	StaleAt                                                *time.Time
	Score, Relevance, Magnitude, Confidence, Novelty       float64
	Template                                               string
	Text, Body, Targets, ReadKeys, QuotedDocs, Context     json.RawMessage
	GoalID                                                 *string
	Subject                                                *FoundryFindingsSubject
	CriteriaRev                                            *uint32
	RankValue                                              *float64
	FirstRunID, LastRunID, LastLoadID                      string
	FirstSeenAt, LastSeenAt, LastMeasuredAt, LastCheckedAt time.Time
	CheckFailures                                          uint8
	// Identities are the identities of the signals a detector finding rests on.
	Identities []string
	Proof      *FoundryFindingsProof
}

// FoundryFindingsState is what the gate and the detectors need to know of a
// stored finding: no content.
type FoundryFindingsState struct {
	Fingerprint    string
	Kind           FindingKind
	Family         FindingFamily
	Status         FindingStatus
	GoalID         *string
	SubjectHash    []byte
	Magnitude      float64
	Score          float64
	LastMeasuredAt time.Time
	LastCheckedAt  time.Time
	CheckFailures  uint8
	// Identities are the identities of the signals a detector finding rests on.
	Identities []string
}

// FoundryFindingsFilter selects the findings of one ontology. Zero fields
// select everything.
type FoundryFindingsFilter struct {
	OntologyID string
	// Statuses are the status names wanted, in any order; the page lists them
	// New, Acknowledged, Accepted, Stale, Dismissed.
	Statuses []string
	Kind     FindingKind
	Tab      FindingTab
	GoalID   string
	// SubjectType and SubjectID select a lead by its subject: by its identity's hash, or by its entity id while it is open.
	SubjectType, SubjectID string
	// PageSize is at most 50.
	PageSize  int
	PageToken string
	// WithContext also loads context_json (a partial grantee's admit reads).
	WithContext bool
}

// FoundryFindingsOpenCount is open findings of a kind and tab, with how many are new.
type FoundryFindingsOpenCount struct {
	OntologyID string
	Kind       FindingKind
	Tab        FindingTab
	Open, New  int64
}

// FoundryFindingsVisibility is a partial grantee's open counts, valid while
// RunID is the ontology's last published run.
type FoundryFindingsVisibility struct {
	OntologyID, VisibilityHash, WorkspaceID, RunID string
	Counts                                         json.RawMessage
}

// FoundryGoal is a goal (foundry_goals). Kind is GoalUnmeasured, GoalMetric or
// GoalHunt (whose Rev is the criteria revision).
type FoundryGoal struct {
	ID, WorkspaceID, OntologyID string
	Text                        string
	Kind                        FindingGoalKind
	Archived                    bool
	// The hunt's own state; zero for any other goal.
	HuntDueAt, H1DueAt *time.Time
	HuntMark           json.RawMessage
	HuntCursor         json.RawMessage
	LastHuntRunID      string
	LastHunt           json.RawMessage
	Variants           json.RawMessage
	DismissSeq         uint64
	CreatedBy          string
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

// FoundryGoalUpdate changes a goal. Kind, if set, is the goal's new kind:
// the same as it is, or any, for a goal that is unmeasured. A hunt's
// criteria changed (compared as JSON text) bumps its revision and makes its
// hunt due soon. Variants, if set, replaces the hunt's variants (an empty
// message clears them). ExpectRev, if set, refuses the update with
// ErrConflict unless the hunt's revision is it.
type FoundryGoalUpdate struct {
	Text      *string
	Kind      FindingGoalKind
	Variants  *json.RawMessage
	ExpectRev *uint32
}

// FoundryHuntDue is an active hunt owing its criteria pass or its weekly
// hunter; Weekly says its weekly slot has come (the hunter's turn).
type FoundryHuntDue struct {
	Goal   FoundryGoal
	Weekly bool
}

// FoundryHuntFinish records a hunt goal's pass. Last is always saved, the
// pass is no longer due (h1_due_at cleared) unless StillDue (a pass that
// could not run, which Last says), and Weekly ends the weekly slot
// (the next is the goal's weekly slot from a day on). Mark and Cursor, if
// non-nil, replace the hunter's mark and the keyset cursor (empty clears
// them). Variants replaces the variants only while they still are
// VariantsWas (the person may have confirmed or dismissed one meanwhile).
type FoundryHuntFinish struct {
	GoalID      string
	Last        json.RawMessage
	Mark        *json.RawMessage
	Cursor      *json.RawMessage
	Weekly      bool
	StillDue    bool
	Variants    *json.RawMessage
	VariantsWas json.RawMessage
}

// FoundryLeadExclusion is a dismissed lead of a goal, by subject hash.
type FoundryLeadExclusion struct {
	GoalID, Fingerprint string
	SubjectHash         []byte
	Reason              FindingDismissReason
	SuccessOn           *time.Time
	DismissedAt         time.Time
}

// FoundryFindingsHypothesis is a notebook row (foundry_finding_hypotheses).
type FoundryFindingsHypothesis struct {
	OntologyID, WorkspaceID, Fingerprint string
	GoalID                               *string
	// Origin is detector, lens or hunter; Lens names a lens's.
	Origin, Lens string
	Test         HypTest
	// SeriesID is the history series a series test reads.
	SeriesID          string
	State             HypState
	RegisteredAt      time.Time
	RegisteredPoint   time.Time
	RegisteredLoadID  string
	RegisteredLoadRev uint64
	QuotedDocs        json.RawMessage
	Evals             json.RawMessage
	Score             float64
	LastEvalAt        *time.Time
}

// FoundryFindingsCandidate is a run's candidate and what the gate made of it.
type FoundryFindingsCandidate struct {
	RunID, OntologyID string
	Seq               uint32
	Lens, Verdict     string
	Reason            string
	JSON              json.RawMessage
	USDMicros         int64
	PromptVersion     string
	Model             string
}

// FoundryFindingsSettings are a workspace's switches (foundry_findings_settings).
type FoundryFindingsSettings struct {
	WorkspaceID  string
	Enabled      bool
	AgentEnabled bool
	// MonthlyUSDMicros is the cap the owner set, nil for the host's default.
	MonthlyUSDMicros *int64
	MutedFamilies    []FindingFamily
	UpdatedBy        string
	UpdatedAt        time.Time
}

// FoundryFindingsComponent is what a model call is for; each has its own
// ledger so the hunt share can be enforced.
type FoundryFindingsComponent string

const (
	FoundryFindingsSwarm FoundryFindingsComponent = "swarm"
	FoundryFindingsHunts FoundryFindingsComponent = "hunt"
	FoundryFindingsDraft FoundryFindingsComponent = "draft"
)

// FoundryFindingsSpendRequest asks to reserve Micros, the most one model call
// may cost counting its retries, against the month of Month.
type FoundryFindingsSpendRequest struct {
	WorkspaceID, OntologyID string
	Component               FoundryFindingsComponent
	Month                   time.Time
	Micros                  int64
	// Cap is the month's cap when the workspace's settings set none.
	Cap int64
}

// FoundryFindingsSpendStop is what kept a reservation from being made; empty
// when it was.
type FoundryFindingsSpendStop string

const (
	FoundryFindingsSpendFits FoundryFindingsSpendStop = ""
	// SpendMonth: the month's cap has no room.
	FoundryFindingsSpendMonth FoundryFindingsSpendStop = "month"
	// SpendHuntShare: the hunts' share of the month (60%) has no room.
	FoundryFindingsSpendHuntShare FoundryFindingsSpendStop = "hunt_share"
	// SpendHuntsDue: the swarm or a draft would reserve into what the active
	// hunts' remaining weekly runs need.
	FoundryFindingsSpendHuntsDue FoundryFindingsSpendStop = "hunts_due"
)

// FoundryFindingsSpend is one component's ledger for a month.
type FoundryFindingsSpend struct {
	OntologyID string
	Component  FoundryFindingsComponent
	Settled    int64
	Reserved   int64
}

// FoundryFindingsOwed is what an ontology owes: the run due, why, whether a
// purge holds it or a worker leases it, and what was owed during the lease.
type FoundryFindingsOwed struct {
	Due    time.Time
	Reason FoundryFindingsReason
	Held   bool
	Leased bool
	// NextReason and NextDue are what was owed while it was leased: the owed
	// run once the lease ends.
	NextReason *FoundryFindingsReason
	NextDue    *time.Time
}

// FoundryFindingsCallKind is a call of a person that is limited by its rate.
type FoundryFindingsCallKind string

const (
	// FoundryFindingsCallDraft is a hunt draft (DraftFoundryHunt): at most 5 an
	// hour per person and 20 a day per workspace.
	FoundryFindingsCallDraft FoundryFindingsCallKind = "draft"
	// FoundryFindingsCallCheck is a re-check of one finding (:check): at most
	// one in 5 minutes per finding and 12 an hour per ontology.
	FoundryFindingsCallCheck FoundryFindingsCallKind = "check"
	// FoundryFindingsCallDiscover is Hunt now for one goal: at most one a day per goal.
	FoundryFindingsCallDiscover FoundryFindingsCallKind = "discover"
	// FoundryFindingsCallRun is a run asked for with no goal: at most one an
	// hour per ontology.
	FoundryFindingsCallRun FoundryFindingsCallKind = "run"
)

// FoundryFindingsCall is a call to count against its limits. Subject is the
// finding's fingerprint for a check and the goal's id for Hunt now, and is
// empty for the others; UserID is always the caller's.
type FoundryFindingsCall struct {
	Kind                    FoundryFindingsCallKind
	WorkspaceID, OntologyID string
	UserID, Subject         string
}

// FoundryFindingsRequested is what a run asked for is owed as: the reason it
// will run for and when it is due.
type FoundryFindingsRequested struct {
	Reason FoundryFindingsReason
	Due    time.Time
}
