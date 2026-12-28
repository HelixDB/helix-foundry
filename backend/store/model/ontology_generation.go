package model

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/helixdb/helix-foundry/backend/agent/agentquestion"
)

// OntologyGenerationStatus is where a generation is in its run.
type OntologyGenerationStatus string

const (
	OntologyGenerationQueued    OntologyGenerationStatus = "queued"
	OntologyGenerationRunning   OntologyGenerationStatus = "running"
	OntologyGenerationSucceeded OntologyGenerationStatus = "succeeded"
	OntologyGenerationFailed    OntologyGenerationStatus = "failed"
	// OntologyGenerationNeedsInput waits for answers to the questions the
	// agent asked (OntologyGeneration.Questions), still the ontology's live
	// generation.
	OntologyGenerationNeedsInput OntologyGenerationStatus = "needs_input"
	// OntologyGenerationCancelled was cancelled before it stored a draft.
	OntologyGenerationCancelled OntologyGenerationStatus = "cancelled"
)

// OntologyGeneration is one request to draft a version of an ontology, and the
// leased job the ontology worker claims. An ontology has at most one live one.
type OntologyGeneration struct {
	ID                string
	WorkspaceID       string
	OntologyID        string
	Status            OntologyGenerationStatus
	Goal              *string
	Title             *string // one line naming Goal, at most 60 characters; nil without a goal and before titles
	ReviseResult      json.RawMessage
	Input             OntologyGenerationInput
	LeaseOwner        *string
	LeaseUntil        *time.Time
	Attempts          int
	NextAttemptAt     time.Time
	Error             *string
	ResultVersionID   *string
	Model             *string
	InputTokens       *int
	OutputTokens      *int
	RequestedByUserID *string
	CreatedAt         time.Time
	StartedAt         *time.Time
	FinishedAt        *time.Time
	// Questions are what the agent's last turn asked, nil for a generation
	// it asked nothing of. With Answers nil the generation needs input;
	// answered and live, its next attempt carries on from TurnState.
	Questions *OntologyQuestions
	// TurnState is the agent's session state the asking turn returned,
	// opaque and sensitive (it may hold data excerpts): only
	// ClaimOntologyGeneration reads it, for the attempt that answers, and the
	// generation's end drops it. It never leaves the backend. It also holds
	// a turn that stopped short (Progress.Resume): one the generation
	// continues, or a stopped-early draft's, which a later generation
	// continues (Input.ContinueFrom).
	TurnState json.RawMessage
	// Progress is what its turns have done so far, nil before its first
	// attempt reached the agent; it stays once the generation ends.
	Progress *OntologyGenerationProgress
	// Continuable is a succeeded generation whose draft stopped early and
	// still holds its turn's state, which a generation of the ontology may
	// continue (Input.ContinueFrom).
	Continuable bool
	// PlanID is a plan step's plan (Input.Plan); nil for every other
	// generation, a plan's proposal included.
	PlanID *string
	// SpentUSDMicros is what every attempt of the generation spent, added at
	// each attempt's end; 0 for one from before it was kept.
	SpentUSDMicros int64
	// Proposal is a planning generation's (Input.Propose) Plan result, as the
	// engine returned it; GetOntologyGeneration reads it, lists leave it out.
	Proposal json.RawMessage
	// ProposedPlanID is the plan a draft proposal made, read by
	// GetOntologyGeneration only.
	ProposedPlanID *string
}

// OntologyGenerationLane is which of the ontology worker's queues a claim
// takes a generation from: with foundry.ontology.revision_lane, drafts and
// revisions apart, so an edit's preview or save never waits behind drafts;
// without it, both in one.
type OntologyGenerationLane int

const (
	// OntologyDraftLane is drafts from a brief, answers or a continue.
	OntologyDraftLane OntologyGenerationLane = iota
	// OntologyRevisionLane is revisions (Input.Revise).
	OntologyRevisionLane
	// OntologyAnyLane is drafts and revisions together, the one due longest
	// first.
	OntologyAnyLane
)

// OntologyGenerationPhase is what a generation's turn is doing, from the
// tool the agent last called.
type OntologyGenerationPhase string

const (
	// GenerationPreparing is the attempt before its turn: the snapshots and
	// documents being staged for the agent.
	GenerationPreparing OntologyGenerationPhase = "preparing"
	// GenerationWaiting is the agent's turn begun and waiting for the
	// model's first answer, before any tool call says more.
	GenerationWaiting      OntologyGenerationPhase = "waiting"
	GenerationReading      OntologyGenerationPhase = "reading"
	GenerationCheckingKeys OntologyGenerationPhase = "checking_keys"
	// GenerationWriting is writing the draft's types, links and mappings.
	GenerationWriting    OntologyGenerationPhase = "writing"
	GenerationDryRun     OntologyGenerationPhase = "dry_run"
	GenerationPreviewing OntologyGenerationPhase = "previewing"
	GenerationEvaluating OntologyGenerationPhase = "evaluating"
	GenerationChecking   OntologyGenerationPhase = "checking"
	GenerationFinishing  OntologyGenerationPhase = "finishing"
)

// OntologyGenerationStop is why a turn stopped short of a finished draft.
type OntologyGenerationStop string

const (
	// GenerationStopWall is the turn's time cap.
	GenerationStopWall OntologyGenerationStop = "wall"
	// GenerationStopSteps is the generation's cap on model calls.
	GenerationStopSteps OntologyGenerationStop = "steps"
	// GenerationStopUSD is the generation's spending cap, which no turn
	// continues past.
	GenerationStopUSD OntologyGenerationStop = "usd"
	// GenerationStopContext is a conversation too long for the model; a
	// continue resumes in a fresh one.
	GenerationStopContext OntologyGenerationStop = "context"
	// GenerationStopPending is a draft that finished with rule evidence
	// still pending.
	GenerationStopPending OntologyGenerationStop = "pending"
	// GenerationStopModel is a model failure that passes with time: the
	// provider unavailable, rate limited, timed out or answering malformed.
	GenerationStopModel OntologyGenerationStop = "model"
	// GenerationStopUnfinished is a draft the model left without finishing
	// that doesn't yet account for every source.
	GenerationStopUnfinished OntologyGenerationStop = "unfinished"
)

// OntologyGenerationProgress is what a generation's turns have done, as the
// worker summarizes the agent's events every few seconds. Steps, USD and
// ElapsedSecs count every turn of the generation, against its caps (the
// time cap the generation's, which its turns share). Stored as its JSON.
type OntologyGenerationProgress struct {
	Phase    OntologyGenerationPhase `json:"phase"`
	Steps    uint32                  `json:"steps"`
	MaxSteps uint32                  `json:"max_steps"`
	USD      float64                 `json:"usd"`
	MaxUSD   float64                 `json:"max_usd"`
	// ElapsedSecs is how long the generation's turns have run, the current
	// one's so far included; a first turn's 0 while preparing.
	ElapsedSecs uint64 `json:"elapsed_secs"`
	MaxWallSecs uint64 `json:"max_wall_secs"`
	// TablesRead are how many of Tables, the tables and table files the
	// generation drafts from, the agent has read.
	TablesRead int `json:"tables_read"`
	Tables     int `json:"tables"`
	// Continues is how many times the generation continued a turn that
	// stopped short, at most MaxContinues.
	Continues    int `json:"continues"`
	MaxContinues int `json:"max_continues"`
	// WrappingUp is a turn near one of its caps, which the agent was told
	// to finish within.
	WrappingUp bool `json:"wrapping_up"`
	// Stopped is why the last turn stopped short; "" while it runs and once
	// a turn finished.
	Stopped OntologyGenerationStop `json:"stopped,omitempty"`
	// FailedCall is what a person reads of the turn's last model call that
	// failed, as the agent warned of it, worded from the failure's class and
	// HTTP status alone (never what the provider wrote); "" while none has,
	// and once the model has answered since. An attempt carries the one
	// before's until its model answers.
	FailedCall string    `json:"failed_call,omitempty"`
	UpdatedAt  time.Time `json:"updated_at"`
	// Resume is set exactly while TurnState holds a turn that stopped short.
	Resume *OntologyGenerationResume `json:"resume,omitempty"`
}

// OntologyGenerationResume is where a turn that stopped short is continued
// from: the draft revision, and what the turns before spent, which the
// next turn's caps leave out.
type OntologyGenerationResume struct {
	DraftRev uint64  `json:"draft_rev"`
	Steps    uint32  `json:"steps"`
	USD      float64 `json:"usd"`
	// WallSecs is how long the turns before ran.
	WallSecs uint64 `json:"wall_secs,omitempty"`
	// Read are the source ids of the tables the turns before read.
	Read []string `json:"read"`
}

// OntologyQuestion is a question the agent asked about its draft, as the
// turn's draft has it (schema/turn_result.json Question): the shape every
// agent's questions have (agentquestion), and the draft items it is about.
// Its text, header, options and recommended answer are the model's words and
// may quote the data. Its JSON is the agent's, which the store keeps:
//
//	{"id": "Q1", "items": ["type.Customer"], "header": "Customers", "text": "...",
//	 "options": [{"label": "...", "description": "..."}], "multiple": false,
//	 "default": "...", "blocking": true}
//
// default being the recommended answer, and header and default null for none.
type OntologyQuestion struct {
	agentquestion.Question
	// Items are the draft items it is about, such as type.Customer; may be empty.
	Items []string
}

// ontologyQuestionJSON is a question as the ontology agent writes it.
type ontologyQuestionJSON struct {
	ID       string                 `json:"id"`
	Items    []string               `json:"items"`
	Header   *string                `json:"header"`
	Text     string                 `json:"text"`
	Options  []agentquestion.Option `json:"options"`
	Multiple bool                   `json:"multiple"`
	Default  *string                `json:"default"`
	Blocking bool                   `json:"blocking"`
}

// MarshalJSON writes the question as the agent does.
func (q OntologyQuestion) MarshalJSON() ([]byte, error) {
	out := ontologyQuestionJSON{ID: q.ID, Items: q.Items, Text: q.Text, Options: []agentquestion.Option{}, Blocking: q.Blocking}
	if out.Items == nil {
		out.Items = []string{}
	}
	if q.Header != "" {
		out.Header = &q.Header
	}
	if q.Recommended != "" {
		out.Default = &q.Recommended
	}
	if c := q.Choice; c != nil {
		out.Options, out.Multiple = c.Options, c.Multiple
	}
	return json.Marshal(out)
}

// UnmarshalJSON reads a question as the agent writes it, refusing one
// agentquestion refuses.
func (q *OntologyQuestion) UnmarshalJSON(data []byte) error {
	var in ontologyQuestionJSON
	if err := json.Unmarshal(data, &in); err != nil {
		return err
	}
	var header, recommended string
	if in.Header != nil {
		header = *in.Header
	}
	if in.Default != nil {
		recommended = *in.Default
	}
	question, err := agentquestion.New(in.ID, header, in.Text, in.Blocking, in.Options, in.Multiple, recommended)
	if err != nil {
		return err
	}
	*q = OntologyQuestion{Question: question, Items: in.Items}
	return nil
}

// OntologyQuestions are the questions a turn asked and, once given, their
// answers.
type OntologyQuestions struct {
	// Round is which round of questions they are, from 1: each answer pays
	// for another turn, which may ask again, so the worker caps the rounds
	// (foundry.ontology.max_question_rounds).
	Round int
	// DraftRev is the draft revision they were asked of, which the answers'
	// feedback names.
	DraftRev uint64
	Asked    []OntologyQuestion
	AskedAt  time.Time
	// Answers are nil while the generation waits; once given, at most one
	// per question asked, every blocking one answered (agentquestion.Check).
	Answers []agentquestion.Answer
}

// Questions are the questions asked, without their items: what
// agentquestion.Check checks answers against.
func (q *OntologyQuestions) Questions() []agentquestion.Question {
	out := make([]agentquestion.Question, 0, len(q.Asked))
	for _, asked := range q.Asked {
		out = append(out, asked.Question)
	}
	return out
}

// OntologyGenerationAsked is a turn that ended asking questions
// (OntologyGenerationOutcome.Asked): the session state to carry on from,
// the draft revision it asked of, and the questions, at least one blocking.
type OntologyGenerationAsked struct {
	State     json.RawMessage
	DraftRev  uint64
	Questions []OntologyQuestion
}

// OntologyGenerationInput is what the generation was asked to cover. The
// worker reads each table's newest snapshot, which may be later than SyncID.
type OntologyGenerationInput struct {
	Revise *OntologyRevision         `json:"revise,omitempty"`
	Tables []OntologyGenerationTable `json:"tables"`
	// DocumentSetIDs are the document sets the draft reads, none when empty:
	// the agent reads each set's newest uploaded documents when the
	// generation runs, and drafts the types, props and links extraction fills
	// from them (a Contract linked to the tables' Customer). Sets deleted
	// since are left out. The version it stores has them as its scope. A
	// revision's are its parent version's scope; the version it stores adds
	// the live sets its revised routes name.
	DocumentSetIDs []string `json:"document_set_ids,omitempty"`
	// Documents are the table files of DocumentSetIDs whose read had
	// succeeded when the generation was requested: each is a table of its
	// own, whose source id is the document's id, which the draft maps
	// beside the synced tables. Loads of its versions read those still
	// uploaded in the version's sets. A revision's are its parent's.
	Documents []OntologyGenerationDocument `json:"documents,omitempty"`
	// BaseVersionID is the version that was current when the generation was
	// requested; the draft extends it.
	BaseVersionID string `json:"base_version_id,omitempty"`
	// Sample is the sample company (sample.Acme) whose ready-made draft
	// the generation stores in place of the AI's, mapped to Documents; empty
	// for an AI draft.
	Sample string `json:"sample,omitempty"`
	// LoadWhenReady asks for an ontology's first draft to be made current
	// and loaded once stored (OntologyGenerationOutcome.Load), and its
	// requester emailed when that ends (FoundryNotifyOntologyReady).
	LoadWhenReady bool `json:"load_when_ready,omitempty"`
	// ContinueFrom is the succeeded generation whose stopped-early draft
	// this one continues: queuing it moves that one's turn state here, and
	// its first turn carries on from it (Progress.Resume) with caps of its
	// own. Empty for a draft from the brief.
	ContinueFrom string `json:"continue_from,omitempty"`
	// Plan is a plan step's place in its plan, nil for any other
	// generation; only AdvanceOntologyPlan queues one.
	Plan *OntologyPlanStep `json:"plan,omitempty"`
	// Scope is a scoped draft's scope (the engine's Start.scope); only plan
	// steps carry one.
	Scope *OntologyScope `json:"scope,omitempty"`
	// Propose is a planning generation, which drafts nothing: it proposes a
	// plan, or a version's split.
	Propose *OntologyPropose `json:"propose,omitempty"`
}

// FirstDraftLoadTokenPrefix, then the generation's id, is the client token
// of a first draft's load (OntologyGenerationOutcome.Load), by which its
// email finds it. A client token a user sends may be anything, so storing
// the draft leaves a token already taken alone.
const FirstDraftLoadTokenPrefix = "first-draft:"

type OntologyGenerationTable struct {
	ConnectorID string `json:"connector_id"`
	Table       string `json:"table"`
	SyncID      string `json:"sync_id"`
}

// TableSourceID is the id the agent knows a connector table by: the first 8
// bytes of SHA-256 of the connector id, NUL and the table, so every turn and
// question names one connector table alike, and a version's mappings name it
// so (MappedSources).
func TableSourceID(connectorID, table string) string {
	sum := sha256.Sum256([]byte(connectorID + "\x00" + table))
	return "src_" + hex.EncodeToString(sum[:8])
}

// OntologyGenerationDocument is a table file a generation drafts from, and
// the set it was in then.
type OntologyGenerationDocument struct {
	ID    string `json:"id"`
	SetID string `json:"set_id"`
}

// OntologyGenerationLapsed is the error a claim leaves on a generation it
// took back from a lease that ran out (ClaimOntologyGeneration): the attempt
// before recorded no outcome of its own.
const OntologyGenerationLapsed = "the last attempt stopped without finishing; Helix is retrying"

// OntologyGenerationOutcome ends a generation's attempt. A non-nil RetryAt
// requeues it; otherwise Status must be succeeded, with Result (except a
// revision preview), failed, or needs_input with Asked. ReviseResult stores
// cards and findings. Tokens add to what earlier attempts spent.
type OntologyGenerationOutcome struct {
	Status       OntologyGenerationStatus
	ReviseResult json.RawMessage
	// Asked is set exactly with Status needs_input: what the turn asked, and
	// the state the answers carry on from.
	Asked   *OntologyGenerationAsked
	Error   string
	RetryAt *time.Time
	// Uncounted, only with RetryAt, gives the attempt back: the worker
	// stopped it itself, or the agent was too busy to start it, before the
	// agent's turn began, so it is no failure of the generation's and spent
	// no model.
	Uncounted bool
	// Unrun, only with Status failed, gives the claim back: the claim that
	// gave up past max_attempts ran no attempt, so attempts reads those that
	// ran.
	Unrun bool
	// Progress replaces the generation's when set. Its Resume is set exactly
	// with State.
	Progress *OntologyGenerationProgress
	// State is the session state of a turn that stopped short: with
	// RetryAt, the generation continues it, its attempts starting again;
	// with a succeeded Result (a draft that stopped early), it is kept for a
	// later generation to continue.
	State  json.RawMessage
	Result *OntologyVersion
	Model  string
	// ModelProvider is the provider kind that served Model (anthropic, ...).
	ModelProvider string
	InputTokens   int
	OutputTokens  int
	// SpentUSDMicros is what the attempt spent, added to the generation's.
	SpentUSDMicros int64
	// Proposal is a planning generation's Plan result, stored whatever the
	// attempt ended as; only a generation with Input.Propose holds one.
	Proposal json.RawMessage
	// ProposedPlan is set exactly with the success of a draft proposal
	// (Input.Propose kind draft), which succeeds without a Result: the plan
	// it makes, proposed over Input.Propose.BaseVersionID, replacing an
	// older proposed plan of the ontology. A plan running or holding fails
	// the proposal for good in its place.
	ProposedPlan *ProposedPlan
	// Load is set only beside Result, for a first draft
	// (OntologyGenerationInput.LoadWhenReady) that a load takes and the
	// month's budget has room for: the load of Result that storing it
	// queues once it has made Result the ontology's current version, as
	// CreateFoundryLoad would. It starts at provisioning and creates its
	// load with its own id, under the token FirstDraftLoadTokenPrefix and
	// the generation's id. Nil leaves the draft for review.
	Load *FoundryGraphJob
}

// OntologyRevision is a queued change of an immutable parent: edits, or a
// partition into subgraphs. Tables and sets remain in Input so the resulting
// manual version is loadable by its generation.
//
// Its JSON, the generation's stored input, is
// {"parent_version_id", "edits": […], "dry_run"} or
// {"parent_version_id", "partition": {…}, "dry_run"}. Reading refuses both
// keys; a row with neither is a list's (ListOntologyGenerations leaves a
// revision's payload out) and reads as no edits, which the worker refuses to
// run.
type OntologyRevision struct {
	ParentVersionID string
	DryRun          bool
	// Change is the edits or the partition; a revision read from JSON
	// always has one.
	Change OntologyChange
}

// Split reports whether the revision is a partition into subgraphs.
func (r OntologyRevision) Split() bool {
	_, split := r.Change.(OntologyPartition)
	return split
}

// MarshalJSON writes the change under its key; a revision with no change is
// an error.
func (r OntologyRevision) MarshalJSON() ([]byte, error) {
	out := struct {
		ParentVersionID string             `json:"parent_version_id"`
		Edits           *OntologyEdits     `json:"edits,omitempty"`
		Partition       *OntologyPartition `json:"partition,omitempty"`
		DryRun          bool               `json:"dry_run"`
	}{ParentVersionID: r.ParentVersionID, DryRun: r.DryRun}
	switch c := r.Change.(type) {
	case OntologyEdits:
		out.Edits = &c
	case OntologyPartition:
		out.Partition = &c
	default:
		return nil, fmt.Errorf("a revision holds edits or a partition")
	}
	return json.Marshal(out)
}

// UnmarshalJSON reads a revision as MarshalJSON writes it, or a list's row
// of one, which has neither key (no edits) or a partition without its plan.
func (r *OntologyRevision) UnmarshalJSON(raw []byte) error {
	var fields struct {
		ParentVersionID string          `json:"parent_version_id"`
		DryRun          bool            `json:"dry_run"`
		Edits           json.RawMessage `json:"edits"`
		Partition       json.RawMessage `json:"partition"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	*r = OntologyRevision{ParentVersionID: fields.ParentVersionID, DryRun: fields.DryRun}
	switch {
	case fields.Edits != nil && fields.Partition != nil:
		return fmt.Errorf("a revision holds edits or a partition, not both")
	case fields.Partition != nil:
		var p OntologyPartition
		if err := json.Unmarshal(fields.Partition, &p); err != nil {
			return fmt.Errorf("partition: %w", err)
		}
		r.Change = p
	case fields.Edits != nil:
		var edits OntologyEdits
		if err := json.Unmarshal(fields.Edits, &edits); err != nil {
			return err
		}
		r.Change = edits
	default:
		r.Change = OntologyEdits(nil)
	}
	return nil
}

// OntologyChange is what a revision changes: OntologyEdits or an
// OntologyPartition, nothing else, as the unexported method seals it.
type OntologyChange interface{ ontologyChange() }

func (OntologyEdits) ontologyChange()     {}
func (OntologyPartition) ontologyChange() {}

// OntologyPartition splits a version into subgraphs (contract 4.47.0
// revise_request.json $defs/Plan): each subgraph's description, uses and
// exports by name, and the home of every type, and of any relation, rule or
// constraint the caller places itself. Its JSON is the REST body's, the MCP
// payload's, the stored input's and the engine's alike. Names and homes are
// the engine's to judge.
type OntologyPartition struct {
	Subgraphs map[string]OntologySubgraphPlan `json:"subgraphs"`
	Homes     OntologyHomes                   `json:"homes"`
}

// OntologySubgraphPlan is one subgraph of a partition: what it holds, the
// subgraphs it uses and the types it exports, by name.
type OntologySubgraphPlan struct {
	Description string   `json:"description"`
	Uses        []string `json:"uses,omitempty"`
	Exports     []string `json:"exports,omitempty"`
}

// OntologyHomes are a partition's homes: each item's subgraph, by its name.
// Types names every type; a relation, rule or constraint left out is placed
// by the engine.
type OntologyHomes struct {
	Types       map[string]string `json:"types"`
	Relations   map[string]string `json:"relations,omitempty"`
	Rules       map[string]string `json:"rules,omitempty"`
	Constraints map[string]string `json:"constraints,omitempty"`
}

// MarshalJSON writes subgraphs and homes.types as objects even when empty,
// and leaves out empty lists and the other homes, as the engine's defaults.
func (p OntologyPartition) MarshalJSON() ([]byte, error) {
	type plain OntologyPartition
	out := plain(p)
	if out.Subgraphs == nil {
		out.Subgraphs = map[string]OntologySubgraphPlan{}
	}
	if out.Homes.Types == nil {
		out.Homes.Types = map[string]string{}
	}
	return json.Marshal(out)
}

// UnmarshalJSON refuses a key the plan doesn't have, at any depth. A key
// left out reads empty: a list's row keeps the partition without its plan.
func (p *OntologyPartition) UnmarshalJSON(raw []byte) error {
	type plain OntologyPartition
	var out plain
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&out); err != nil {
		return err
	}
	*p = OntologyPartition(out)
	return nil
}

// OntologyEdit is one edit of a revision: an OntologyPut or an
// OntologyRemove, nothing else, as the unexported method seals it. A put
// always has its TOML and a remove never has any.
type OntologyEdit interface {
	// Item is the draft item the edit puts or removes, such as rule.overdue.
	Item() string
	ontologyEdit()
}

// OntologyPut puts an item's TOML snippet in the draft, replacing the item
// if the draft has it.
type OntologyPut struct {
	ItemID string `json:"item_id"`
	TOML   string `json:"toml"`
}

// OntologyRemove removes an item from the draft.
type OntologyRemove struct {
	ItemID string `json:"item_id"`
}

func (p OntologyPut) Item() string    { return p.ItemID }
func (r OntologyRemove) Item() string { return r.ItemID }
func (OntologyPut) ontologyEdit()     {}
func (OntologyRemove) ontologyEdit()  {}

// OntologyEdits are a revision's edits, in order, in the agent's externally
// tagged JSON, which the generation's input stores and Revise sends:
// {"put":{"item_id","toml"}} or {"remove":{"item_id"}} each. Reading refuses
// any other shape: an unknown or second tag, a put without its toml, a
// remove with one.
type OntologyEdits []OntologyEdit

// MarshalJSON writes each edit under its tag; a nil edit is an error.
func (es OntologyEdits) MarshalJSON() ([]byte, error) {
	tagged := make([]any, 0, len(es))
	for i, e := range es {
		switch e := e.(type) {
		case OntologyPut:
			tagged = append(tagged, map[string]OntologyPut{"put": e})
		case OntologyRemove:
			tagged = append(tagged, map[string]OntologyRemove{"remove": e})
		default:
			return nil, fmt.Errorf("edit %d is neither a put nor a remove", i)
		}
	}
	return json.Marshal(tagged)
}

// UnmarshalJSON reads edits as MarshalJSON writes them, and nothing else.
func (es *OntologyEdits) UnmarshalJSON(raw []byte) error {
	var tagged []json.RawMessage
	if err := json.Unmarshal(raw, &tagged); err != nil {
		return err
	}
	edits := make(OntologyEdits, 0, len(tagged))
	for i, one := range tagged {
		var edit struct {
			Put *struct {
				ItemID *string `json:"item_id"`
				TOML   *string `json:"toml"`
			} `json:"put"`
			Remove *struct {
				ItemID *string `json:"item_id"`
			} `json:"remove"`
		}
		decoder := json.NewDecoder(bytes.NewReader(one))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&edit); err != nil {
			return fmt.Errorf("edit %d: %w", i, err)
		}
		switch {
		case edit.Put != nil && edit.Remove == nil && edit.Put.ItemID != nil && edit.Put.TOML != nil:
			edits = append(edits, OntologyPut{ItemID: *edit.Put.ItemID, TOML: *edit.Put.TOML})
		case edit.Remove != nil && edit.Put == nil && edit.Remove.ItemID != nil:
			edits = append(edits, OntologyRemove{ItemID: *edit.Remove.ItemID})
		default:
			return fmt.Errorf("edit %d is neither {\"put\":{item_id,toml}} nor {\"remove\":{item_id}}", i)
		}
	}
	*es = edits
	return nil
}
