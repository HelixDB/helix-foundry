package foundryfindingsworker

import (
	"context"
	"encoding/json"
	"time"

	"github.com/helixdb/helix-foundry/backend/ai"
	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Swarm is the model half of findings, behind one interface so the worker owns
// when it runs and what it may spend, and tests script it. An implementation
// wraps backend/findings/swarm (RunSwarm, RunHunter, RefuteLeads), which builds
// its models from In.Resolved, and reads, gates, spends and registers
// through the handles it is given.
//
// Nothing a model writes becomes a number, a noun or an entity name of a
// published finding: every candidate returned is gated by Env.Gate, and a
// refutation counts only when code verified it.
type Swarm interface {
	// Allowed says whether a resolved AI setting may be asked at all: nil, or an error naming why not (Ollama,
	// an OpenAI-compatible server taking two calls or fewer at once, a model without tool calls). The
	// worker shows its text as the reason the model half is paused.
	Allowed(r ai.Resolved) error
	// Run is phase D: the lens agents over the routed signals and the model
	// refuter over their candidates.
	Run(ctx context.Context, env Env, in RunIn) (RunOut, error)
	// Hunt is the weekly hunter (H2) of one goal. It proposes variants and
	// registers hypotheses; it publishes no lead.
	Hunt(ctx context.Context, env Env, in HuntIn) (HuntOut, error)
	// RefuteLeads is H3's lead refuter over a hunt's new leads: a refutation code
	// verified marks a lead challenged; nothing else changes.
	RefuteLeads(ctx context.Context, env Env, in RefuteIn) (RefuteOut, error)
	// RefuteCandidate is the model refuter on one agent candidate that passed the gate's early steps (a Watch that
	// promoted): it may only reject, by a refutation code verifies.
	RefuteCandidate(ctx context.Context, env Env, in RefuteCandidateIn) (RefuteCandidateOut, error)
}

// RefuteCandidateIn is the candidate to refute.
type RefuteCandidateIn struct{ Candidate findings.Candidate }

// RefuteCandidateOut is what the refuter made of it: Outcome is its Refute (NotRefuted unless it reached an answer),
// Items the reads it made, which join the candidate's context, and End why it stopped.
type RefuteCandidateOut struct {
	Outcome findings.RefuteOutcome
	Items   []json.RawMessage
	End     string
}

// Env is what every entry point reaches the run through.
type Env struct {
	// Resolved is the workspace's provider, model and key (ai.Resolver.Resolve).
	Resolved ai.Resolved
	// Reader reads on the background lane of the run's load at its asked_at.
	Reader Reader
	// Ledger reserves the month's money before each model call and settles it after.
	Ledger Ledger
	// Notebook is the ontology's hypothesis notebook.
	Notebook Notebook
	// Gate verifies a candidate like any other, with the tokens of every string the
	// model was shown as the run's Forbidden.
	Gate Gate
	// Scene is what the run knows of its load, goals and day.
	Scene Scene
	// Dry dry-runs a criteria variant with H1's screen on the variant's seed (the hunter's).
	Dry DryRunner
}

// Scene is read-only context.
type Scene struct {
	Stamp findings.Stamp
	// Schema is the version's types, props and the sources that fill them.
	Schema findings.Schema
	// Tests is the run's test count (findings.Run.Tests).
	Tests int
	Plan  findings.Plan
	Names findings.Names
	Syncs map[string]findings.Day
	Goals map[findings.GoalID]findings.Goal
	Now   time.Time
}

// Gate is the verify gate bound to the run.
type Gate interface {
	Verify(c findings.Candidate, forbidden findings.Forbidden) findings.Verdict
}

// Ledger reserves model spend against the workspace's month.
type Ledger interface {
	// Reserve takes micros for component, or refuses with *CapError; Settle returns the unused part.
	Reserve(ctx context.Context, component model.FoundryFindingsComponent, micros int64) (Reservation, error)
}

// Reservation is spend held for one call.
type Reservation interface {
	Settle(ctx context.Context, actualMicros int64) error
}

// CapError is a reservation the month's caps refused.
type CapError struct {
	Stop model.FoundryFindingsSpendStop
}

func (e *CapError) Error() string { return "the month's model spend has no room: " + string(e.Stop) }

// Notebook is the ontology's hypothesis notebook, in the store.
type Notebook interface {
	// Entries are the goal's hypotheses as a prompt shows them (nil: the ontology-wide ones).
	Entries(ctx context.Context, goal *findings.GoalID) ([]NotebookEntry, error)
	// Register stores h by findings.Notebook.Register's rules (ErrDismissed, ErrExists, ErrFull, ErrUnpowered
	// come back as they are).
	Register(ctx context.Context, h findings.Hypothesis) error
}

// NotebookEntry is one notebook line a prompt shows; every field came from MySQL and reaches a model wrapped as untrusted.
type NotebookEntry struct {
	State             string
	Words             string
	Held, Failed, New int
}

// DryRunner dry-runs a variant: how many subjects the changed criteria find that the confirmed ones do not.
type DryRunner interface {
	DryRun(ctx context.Context, goal findings.GoalID, variant findings.Criteria) (findings.DryRun, error)
}

// RunIn is phase D's input: the signals this run's detection made, after the gate had them, and the
// goals' notebooks the lenses read.
type RunIn struct {
	Scored []Scored
	Goals  []findings.Goal
	// Existing are the fingerprints of findings stored already, which a candidate attaches to.
	Existing map[string]bool
}

// Scored is a verified signal's candidate with its score, which routing reads (novelty ≥ 0.6 triggers).
type Scored struct {
	Signal  findings.Signal
	Verdict findings.Verified
}

// LensEnd is how one lens's conversation ended: kept in the run's coverage, so a run that ran and published nothing says
// why (a lens that was refused twice, one that found nothing worth a person's time, one that ran out of calls).
type LensEnd struct {
	Lens string `json:"lens"`
	// Stop is the swarm's closed reason: answered, refused, silent, calls, time, starved, model and the rest.
	Stop  string `json:"stop"`
	Calls int    `json:"calls"`
	Reads int    `json:"reads"`
	// Invalid is how many of its reads the engine refused as malformed.
	Invalid int `json:"invalid,omitempty"`
	// FlipReads are the impact reads code made for a decision's removal flips (outside the lens's own reads).
	FlipReads int `json:"flip_reads,omitempty"`
	// Refused are the reasons its proposals were refused.
	Refused []string `json:"refused,omitempty"`
	// Refusal is every refusal, joined, in the words the model was told. It can echo what the model wrote, so it goes to
	// the log and never to coverage.
	Refusal string `json:"-"`
}

// RunOut is what phase D made.
type RunOut struct {
	// Verified are the candidates that passed the gate (with a refutation verified by code applied).
	Verified []findings.Verified
	// Candidates are every candidate with its verdict, for audit.
	Candidates []model.FoundryFindingsCandidate
	// USDMicros is what the run settled; Lenses how many agents ran.
	USDMicros int64
	Lenses    int
	// Ended is how each lens ended.
	Ended []LensEnd
	// End is why model work stopped: done, starved, reads, stale, canceled.
	End string
	// Starved names the part and the cap when End is starved.
	Starved string
	// Invalid is how many reads the models wrote that the engine refused as malformed, which counted against their
	// read caps and were told to them.
	Invalid int
}

// HuntIn is the hunter's input for one goal.
type HuntIn struct {
	Goal findings.Goal
	// Anchors are the subjects the criteria pass found passing Match and an anchor, Leads those that are leads,
	// SuccessCoverage the share with any success row, Reached of Of the anchor rows seeded.
	Anchors, Leads  int
	SuccessCoverage float64
	Reached, Of     uint32
	// Dismissed are the goal's dismissed leads (newest 200): why, and the values of the subject's props the criteria's
	// Match conditions test, for the ones whose subject the pass reached (a dismissed lead keeps only a hash).
	Dismissed []DismissedLead
	// Pending and DismissedVariants are the fingerprints of the variants the goal holds, which are never proposed twice;
	// Variants says them in words.
	Pending, DismissedVariants []string
	Variants                   []VariantNote
	// What the hunter is told before it reads anything (no read made them): the criteria in words and what the pass
	// counted, the miss-pattern insights, the categorical props' common values, the types near the subject and a
	// profile of them from stored measures. All of it came from data and is shown wrapped.
	Words       []string
	Counts      map[string]uint32
	MissPattern []string
	Categories  []Category
	Reach       []string
	Profile     []string
}

// DismissedLead is a dismissed lead as the hunter is told of it: its reason and "prop: value" for each prop of the
// subject a Match condition tests.
type DismissedLead struct {
	Reason string
	Match  []string
}

// Category is a categorical property's most common values; More are the values it holds beyond them.
type Category struct {
	Type, Prop string
	Values     []string
	More       int
}

// VariantNote is a variant the goal holds, in words.
type VariantNote struct{ State, Why, Words string }

// HuntOut is the hunter's result.
type HuntOut struct {
	// Variants are the typed deltas it proposed, dry-run by code, at most three kept, best first.
	Variants []StoredVariant
	// Registered counts the hypotheses it put in the notebook.
	Registered int
	End        string
	Starved    string
	// Ended is how its conversation ended, whether or not it kept a variant.
	Ended *HunterEnd
}

// HunterEnd is how a hunter's conversation ended: kept in the hunt's coverage and last pass, so a pass that proposed no
// variant says why (it was done at once, every variant it tried was refused, it ran out of calls). Every field is a
// closed reason or a count.
type HunterEnd struct {
	// Stop is the swarm's closed reason: answered, refused, silent, calls, time, starved, model and the rest.
	Stop string `json:"stop"`
	// Done is the reason it gave when it ended with `done`: found, exhausted, budget or nothing_new.
	Done  string `json:"done,omitempty"`
	Calls int    `json:"calls"`
	Reads int    `json:"reads"`
	// Tried is how many variants it proposed; Refused the reasons code refused them for.
	Tried   int      `json:"tried"`
	Refused []string `json:"refused,omitempty"`
	// Requests is the Helix requests its dry runs made (at most swarm.MaxHunterRequests); DryBudget says they ran out and
	// ended it. Seconds is how long the conversation took, its wall limit being 15 minutes.
	Requests  int  `json:"requests,omitempty"`
	DryBudget bool `json:"dry_budget,omitempty"`
	Seconds   int  `json:"seconds,omitempty"`
	// Prompt names the hunter's prompt and tool schemas (swarm.HunterPromptVersion).
	Prompt string `json:"prompt,omitempty"`
	// Attempts are the variant calls and how each came out (kept or the reason code refused it).
	Attempts []HunterAttempt `json:"attempts,omitempty"`
	// Refusal is the last refusal in the words the model was told. It can echo what the model wrote, so it goes to the
	// log and never to coverage or the goal.
	Refusal string `json:"-"`
}

// HunterAttempt is one call of the hunter's `variant` tool: the kind of delta, kept or why not, and the new subjects
// it found. Detail is what the model was told, for the log only: it can echo what the model wrote.
type HunterAttempt struct {
	Kind    string `json:"kind"`
	Outcome string `json:"outcome"`
	New     uint32 `json:"new,omitempty"`
	Detail  string `json:"-"`
}

// StoredVariant is a variant as the goal keeps it pending: its fingerprint, and Doc, the JSON the API serves
// (the delta, why, base revision and its dry run's counts and samples), which the worker keeps as it is.
type StoredVariant struct {
	Fingerprint string
	Doc         json.RawMessage
}

// RefuteIn is the lead refuter's input: a goal's new leads, verified and not yet published.
type RefuteIn struct {
	Goal  findings.GoalID
	Leads []findings.Verified
}

// RefuteOut is what the lead refuter found: the leads whose refutation code verified, by fingerprint.
type RefuteOut struct {
	// Challenged are the refutations code verified, by lead fingerprint.
	Challenged map[string]findings.Refuted
	Reads      int
	End        string
	Starved    string
}
