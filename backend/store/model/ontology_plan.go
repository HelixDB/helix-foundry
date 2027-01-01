package model

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"
	"unicode/utf8"
)

// Subgraph plans (migrations/20270120000000_foundry_subgraph_drafting.sql):
// an ordered list of subgraphs drafted one scoped generation (a plan step) at
// a time. The plan's stored JSON is DraftPlan's; package draftplan
// validates, estimates and runs it. Its states and hold reasons are Go
// enums, which the store writes and reads strictly.

// PlanState is where a subgraph plan is.
type PlanState string

const (
	// PlanProposed is a plan a proposal or a person made, editable until it
	// is confirmed; it expires after ProposedPlanTTL.
	PlanProposed PlanState = "proposed"
	// PlanRunning is a confirmed plan whose steps the run sweep enqueues.
	PlanRunning PlanState = "running"
	// PlanHolding waits for a person (OntologyPlan.Hold says why); it
	// expires after HoldingPlanTTL.
	PlanHolding PlanState = "holding"
	PlanDone    PlanState = "done"
	// PlanCancelled was cancelled by a person, replaced by a newer proposal,
	// or ended with its workspace.
	PlanCancelled PlanState = "cancelled"
	// PlanExpired was left proposed or holding past its expiry.
	PlanExpired PlanState = "expired"
)

// Valid reports whether s is one of the plan states.
//
//	PlanHolding.Valid()         // true
//	PlanState("paused").Valid() // false
func (s PlanState) Valid() bool {
	switch s {
	case PlanProposed, PlanRunning, PlanHolding, PlanDone, PlanCancelled, PlanExpired:
		return true
	}
	return false
}

// Live reports whether a plan in s holds its ontology's one live plan
// (proposed, running or holding).
//
//	PlanProposed.Live() // true
//	PlanDone.Live()     // false
func (s PlanState) Live() bool { return s == PlanProposed || s == PlanRunning || s == PlanHolding }

// Running reports whether a plan in s is running or holding: while it is,
// nothing but its own steps writes a version of its ontology (ErrPlanLive).
func (s PlanState) Running() bool { return s == PlanRunning || s == PlanHolding }

// UnmarshalJSON refuses a state that is not one.
func (s *PlanState) UnmarshalJSON(raw []byte) error { return unmarshalEnum(raw, s, PlanState.Valid) }

const (
	// ProposedPlanTTL is how long a proposed plan waits to be confirmed.
	ProposedPlanTTL = 7 * 24 * time.Hour
	// HoldingPlanTTL is how long a holding plan waits for a person.
	HoldingPlanTTL = 14 * 24 * time.Hour
	// AllowanceHoldTTL is how long a plan waits for the workspace's AI to
	// start over (HoldAllowance): longer than any period it is counted in.
	AllowanceHoldTTL = 45 * 24 * time.Hour
)

// HoldReason is why a plan holds.
type HoldReason string

const (
	// HoldReview is entry 0 drafted, held for review (ReviewAfterFirst).
	HoldReview HoldReason = "review"
	// HoldFailed is a step that failed; its error is the hold's detail.
	HoldFailed HoldReason = "failed"
	// HoldCapped is a step that stopped at its caps with a draft.
	HoldCapped HoldReason = "capped"
	// HoldExportsWanted is a step that wanted another subgraph's exports or
	// uses.
	HoldExportsWanted HoldReason = "exports_wanted"
	// HoldCeiling is the plan's spend at its ceiling.
	HoldCeiling HoldReason = "ceiling"
	// HoldDriverGone is a driver who can no longer manage the ontology.
	HoldDriverGone HoldReason = "driver_gone"
	// HoldRefused is the next step's input refused (its AI setting or plan,
	// a source gone).
	HoldRefused HoldReason = "refused"
	// HoldTooLarge is an ontology too large to draft another step of.
	HoldTooLarge HoldReason = "too_large"
	// HoldPaused is a pause a person asked for.
	HoldPaused HoldReason = "paused"
	// HoldAllowance is the AI the workspace's plan includes used up. The one
	// hold that waits for no one: the run sweep goes on once there is more.
	HoldAllowance HoldReason = "allowance"
)

// Valid reports whether r is one of the hold reasons.
//
//	HoldCeiling.Valid()         // true
//	HoldReason("stuck").Valid() // false
func (r HoldReason) Valid() bool {
	switch r {
	case HoldReview, HoldFailed, HoldCapped, HoldExportsWanted, HoldCeiling, HoldDriverGone, HoldRefused, HoldTooLarge, HoldPaused, HoldAllowance:
		return true
	}
	return false
}

// UnmarshalJSON refuses a reason that is not one.
func (r *HoldReason) UnmarshalJSON(raw []byte) error { return unmarshalEnum(raw, r, HoldReason.Valid) }

// maxHoldDetailBytes bounds a hold's detail (its column's width).
const maxHoldDetailBytes = 1024

// PlanHold is why a holding plan holds: the reason, the entry it names and
// what to say. A plan has one exactly while it is holding.
type PlanHold struct {
	Reason HoldReason
	Entry  int
	// Detail is the step's error, a refusal's words or ""; at most 1,024
	// bytes (HoldDetail cuts one to fit).
	Detail string
}

// HoldDetail is text cut to fit a hold's detail: at most 1,024 bytes, cut
// at a character, with "…" where it was cut.
//
//	HoldDetail("the connector was deleted") // "the connector was deleted"
func HoldDetail(text string) string {
	if len(text) <= maxHoldDetailBytes {
		return text
	}
	const ellipsis = "…"
	cut := maxHoldDetailBytes - len(ellipsis)
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + ellipsis
}

// Check refuses a hold that can't be stored: an unknown reason, a negative
// entry or a detail past 1,024 bytes.
func (h PlanHold) Check() error {
	switch {
	case !h.Reason.Valid():
		return fmt.Errorf("unknown hold reason %q", h.Reason)
	case h.Entry < 0:
		return fmt.Errorf("a hold names an entry from 0")
	case len(h.Detail) > maxHoldDetailBytes:
		return fmt.Errorf("a hold's detail is at most %d bytes", maxHoldDetailBytes)
	}
	return nil
}

// PlanEntryMode is how an entry drafts its subgraph.
type PlanEntryMode string

const (
	// PlanEntryDraft drafts a subgraph the base doesn't declare.
	PlanEntryDraft PlanEntryMode = "draft"
	// PlanEntryRedraft redrafts one the base declares.
	PlanEntryRedraft PlanEntryMode = "redraft"
)

// Valid reports whether m is draft or redraft.
func (m PlanEntryMode) Valid() bool { return m == PlanEntryDraft || m == PlanEntryRedraft }

// UnmarshalJSON refuses a mode that is not one.
func (m *PlanEntryMode) UnmarshalJSON(raw []byte) error {
	return unmarshalEnum(raw, m, PlanEntryMode.Valid)
}

// PlanEventMode is how an entry reads an API source: its table of pieces,
// or its pieces' text through the source's set.
type PlanEventMode string

const (
	PlanEventStructured PlanEventMode = "structured"
	PlanEventExtraction PlanEventMode = "extraction"
)

// Valid reports whether m is structured or extraction.
func (m PlanEventMode) Valid() bool { return m == PlanEventStructured || m == PlanEventExtraction }

// UnmarshalJSON refuses a mode that is not one.
func (m *PlanEventMode) UnmarshalJSON(raw []byte) error {
	return unmarshalEnum(raw, m, PlanEventMode.Valid)
}

// PlanSource is one source of a plan entry: a PlanTable, PlanFile, PlanSet
// or PlanEventSource, nothing else, as the unexported method seals it.
type PlanSource interface{ planSource() }

// PlanTable is a connector's synced table.
type PlanTable struct {
	ConnectorID string `json:"connector_id"`
	Table       string `json:"table"`
}

// PlanFile is a table file, by its document id.
type PlanFile struct{ DocumentID string }

// PlanSet is a document set, by its id.
type PlanSet struct{ SetID string }

// PlanEventSource is an API source, read as Mode says.
type PlanEventSource struct {
	ConnectorID string        `json:"connector_id"`
	Mode        PlanEventMode `json:"mode"`
}

func (PlanTable) planSource()       {}
func (PlanFile) planSource()        {}
func (PlanSet) planSource()         {}
func (PlanEventSource) planSource() {}

// PlanSourceRef holds one PlanSource. Its JSON is externally tagged, one
// key exactly:
//
//	{"table": {"connector_id": "…", "table": "public.orders"}}
//	{"file": "<document id>"}
//	{"set": "<set id>"}
//	{"event_source": {"connector_id": "…", "mode": "structured"}}
//
// Writing one without a source, or reading anything else (no key, two, an
// unknown one, an empty id, an unknown mode), is an error.
type PlanSourceRef struct{ Source PlanSource }

type planSourceJSON struct {
	Table       *PlanTable       `json:"table,omitempty"`
	File        *string          `json:"file,omitempty"`
	Set         *string          `json:"set,omitempty"`
	EventSource *PlanEventSource `json:"event_source,omitempty"`
}

// MarshalJSON writes the source under its key.
func (r PlanSourceRef) MarshalJSON() ([]byte, error) {
	var out planSourceJSON
	switch s := r.Source.(type) {
	case PlanTable:
		out.Table = &s
	case PlanFile:
		out.File = &s.DocumentID
	case PlanSet:
		out.Set = &s.SetID
	case PlanEventSource:
		out.EventSource = &s
	default:
		return nil, fmt.Errorf("a plan source is a table, a file, a set or an API source")
	}
	return json.Marshal(out)
}

// UnmarshalJSON reads a source as MarshalJSON writes it, and nothing else.
func (r *PlanSourceRef) UnmarshalJSON(raw []byte) error {
	var in planSourceJSON
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&in); err != nil {
		return fmt.Errorf("plan source: %w", err)
	}
	var sources []PlanSource
	if t := in.Table; t != nil {
		if t.ConnectorID == "" || t.Table == "" {
			return fmt.Errorf("a plan table names its connector and table")
		}
		sources = append(sources, *t)
	}
	if in.File != nil {
		sources = append(sources, PlanFile{DocumentID: *in.File})
	}
	if in.Set != nil {
		sources = append(sources, PlanSet{SetID: *in.Set})
	}
	if e := in.EventSource; e != nil {
		if e.ConnectorID == "" {
			return fmt.Errorf("a plan API source names its connector")
		}
		sources = append(sources, *e)
	}
	if len(sources) != 1 {
		return fmt.Errorf(`a plan source is one of {"table"}, {"file"}, {"set"} or {"event_source"}`)
	}
	if (in.File != nil && *in.File == "") || (in.Set != nil && *in.Set == "") {
		return fmt.Errorf("a plan file or set names its id")
	}
	r.Source = sources[0]
	return nil
}

// PlanEntry is one subgraph of a plan, drafted in its order.
type PlanEntry struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// Uses are earlier entries or subgraphs the base declares, by name.
	Uses []string `json:"uses"`
	// Sources are the entry's own; a source may sit in several entries.
	Sources []PlanSourceRef `json:"sources"`
	Mode    PlanEntryMode   `json:"mode"`
}

// PlanLeftOut is a source the plan leaves out, and why.
type PlanLeftOut struct {
	Source PlanSourceRef `json:"source"`
	Reason string        `json:"reason"`
}

// DraftPlan is a plan's subgraphs and their sources, as stored
// (foundry_ontology_plans.plan). Package draftplan validates it; the
// store keeps what it is given.
type DraftPlan struct {
	Goal    string        `json:"goal"`
	Entries []PlanEntry   `json:"entries"`
	LeftOut []PlanLeftOut `json:"left_out"`
	// IncludeDependents redrafts, after a redraft of X, every subgraph that
	// uses X, so they can use what X adds.
	IncludeDependents bool `json:"include_dependents"`
}

// PlanRates are what one unit (a table, a file or a set of an entry's own)
// costs and takes, per the workspace's recent drafts or the defaults.
type PlanRates struct {
	USDMicrosPerUnit int64 `json:"usd_micros_per_unit"`
	SecsPerUnit      int64 `json:"secs_per_unit"`
	// Samples are the drafts measured; under 3, the rates are the defaults.
	Samples int `json:"samples"`
}

// PlanEntryEstimate is one entry's share of an estimate.
type PlanEntryEstimate struct {
	Units     int   `json:"units"`
	USDMicros int64 `json:"usd_micros"`
	Secs      int64 `json:"secs"`
}

// PlanEstimate is what a plan is expected to cost and take, entry by entry,
// with the default ceiling Confirm proposes. Stored as its JSON.
type PlanEstimate struct {
	Entries          []PlanEntryEstimate `json:"entries"`
	USDMicros        int64               `json:"usd_micros"`
	Secs             int64               `json:"secs"`
	CeilingUSDMicros int64               `json:"ceiling_usd_micros"`
	Rates            PlanRates           `json:"rates"`
	// Measured is rates from enough of the workspace's drafts.
	Measured bool `json:"measured"`
}

// OntologyPlan is a subgraph plan of an ontology
// (foundry_ontology_plans). Revision counts its writes: every write checks
// the one its caller read.
type OntologyPlan struct {
	ID          string
	WorkspaceID string
	OntologyID  string
	State       PlanState
	Revision    int
	Plan        DraftPlan
	// BaseVersionID is the ontology's newest finished version when the plan
	// was made; nil for an ontology with none.
	BaseVersionID *string
	// ProposedByGenerationID is the proposal that made it; nil for one a
	// person wrote (Add, Redraft).
	ProposedByGenerationID *string
	ReviewAfterFirst       bool
	// Acknowledged are the step generations whose hold a Continue cleared.
	Acknowledged   []string
	PauseRequested bool
	// MaxUSDMicros is the ceiling, set at confirm; nil before.
	MaxUSDMicros *int64
	LoadWhenDone bool
	// Hold is set exactly while the plan is holding.
	Hold            *PlanHold
	Estimate        *PlanEstimate
	DriverUserID    *string
	CreatedByUserID string
	ConfirmedAt     *time.Time
	// ExpiresAt is set while proposed or holding.
	ExpiresAt *time.Time
	CreatedAt time.Time
	UpdatedAt time.Time
}

// BasedOn reports whether versionID ("" for none) is the plan's base.
func (p *OntologyPlan) BasedOn(versionID string) bool {
	if p.BaseVersionID == nil {
		return versionID == ""
	}
	return *p.BaseVersionID == versionID
}

// ProposedPlan is the plan a draft proposal's success makes
// (OntologyGenerationOutcome.ProposedPlan): the rest of its row comes from
// the proposal's generation.
type ProposedPlan struct {
	ID       string
	Plan     DraftPlan
	Estimate *PlanEstimate
}

// OntologyPlanEdit replaces a proposed plan's subgraphs and estimate
// (UpdateOntologyPlan), if its revision is still Revision.
type OntologyPlanEdit struct {
	OntologyID string
	PlanID     string
	Revision   int
	Plan       DraftPlan
	Estimate   *PlanEstimate
}

// PlanUpdate is what AdvanceOntologyPlan writes of a plan. State is
// required, and Hold is set exactly when State is holding; every other
// field left nil (or empty) keeps what the plan holds. The store derives
// live_key and expires_at from State: a plan entering holding expires
// HoldingPlanTTL later, and a running, done, cancelled or expired one never.
type PlanUpdate struct {
	State PlanState
	Hold  *PlanHold
	// Plan replaces the plan's subgraphs (an applied exports' new uses).
	Plan *DraftPlan
	// Acknowledge adds step generation ids to Acknowledged.
	Acknowledge      []string
	PauseRequested   *bool
	ReviewAfterFirst *bool
	MaxUSDMicros     *int64
	LoadWhenDone     *bool
	DriverUserID     *string
	// Confirm stamps confirmed_at (proposed → running).
	Confirm bool
}

// Check refuses an update that can't be stored: an unknown state, a hold
// without holding or holding without one, or a hold that can't be stored.
func (u PlanUpdate) Check() error {
	switch {
	case !u.State.Valid():
		return fmt.Errorf("unknown plan state %q", u.State)
	case (u.State == PlanHolding) != (u.Hold != nil):
		return fmt.Errorf("a plan holds exactly while it is holding")
	case u.Hold != nil:
		return u.Hold.Check()
	}
	return nil
}

// AdvanceArgs move a plan along (AdvanceOntologyPlan): from one of From at
// Revision, writing Update and, with Gen, queuing a step of the plan.
type AdvanceArgs struct {
	PlanID   string
	From     []PlanState
	Revision int
	Update   PlanUpdate
	// Gen is the step to queue, nil for none: its Input.Plan names the plan.
	Gen *OntologyGeneration
	// PerHour is the workspace's cap on generations started in an hour,
	// which a counted step (Input.Plan.Counted) is checked against.
	PerHour Cap
	// Load, only with Update.State done, is the load of the plan's head that
	// a run done with load_when_done queues: its version is made the
	// ontology's current one in the same transaction, then the load is
	// queued under its client token (PlanDoneLoadTokenPrefix and the plan's
	// id), as CreateFoundryLoad would. A live load or extract leaves the head
	// current with no load queued, for a person to load.
	Load *FoundryGraphJob
}

// PlanDoneLoadTokenPrefix, then the plan's id, is the client token of the
// load a plan done with load_when_done queues (AdvanceArgs.Load).
const PlanDoneLoadTokenPrefix = "plan-done:"

// PlanStepMode is what a plan step does.
type PlanStepMode string

const (
	// PlanStepDraft drafts a new subgraph.
	PlanStepDraft PlanStepMode = "draft"
	// PlanStepRedraft redrafts one the base declares.
	PlanStepRedraft PlanStepMode = "redraft"
	// PlanStepExports is a partition revision of the head that adds the
	// exports and uses a step wanted.
	PlanStepExports PlanStepMode = "exports"
	// PlanStepContinue continues a step that stopped at its caps.
	PlanStepContinue PlanStepMode = "continue"
)

// Valid reports whether m is one of the step modes.
func (m PlanStepMode) Valid() bool {
	switch m {
	case PlanStepDraft, PlanStepRedraft, PlanStepExports, PlanStepContinue:
		return true
	}
	return false
}

// UnmarshalJSON refuses a mode that is not one.
func (m *PlanStepMode) UnmarshalJSON(raw []byte) error {
	return unmarshalEnum(raw, m, PlanStepMode.Valid)
}

// OntologyPlanStep is a plan step's place in its plan
// (OntologyGenerationInput.Plan). Counted is the run's first step, the one
// the hourly cap counts.
type OntologyPlanStep struct {
	PlanID  string       `json:"plan_id"`
	Entry   int          `json:"entry"`
	Mode    PlanStepMode `json:"mode"`
	Counted bool         `json:"counted"`
}

// OntologyScope is a scoped turn's scope, the engine's Start.scope (contract
// 4.49.0 turn_request.json): the subgraph it drafts, its plan description
// and uses, its own sources and the interface sources it reads, the foreign
// keys between them, and the subgraphs that use it.
type OntologyScope struct {
	Subgraph    string   `json:"subgraph"`
	Description string   `json:"description"`
	Uses        []string `json:"uses"`
	// Sources are the engine's source ids of the entry's own sources.
	Sources []string `json:"sources"`
	// Interface are those of the sources its not-owned mappings read,
	// disjoint from Sources.
	Interface  []string                 `json:"interface"`
	Bridges    []OntologyScopeBridge    `json:"bridges"`
	Dependents []OntologyScopeDependent `json:"dependents"`
}

// OntologyScopeBridge is a foreign key between an own source and an
// interface one, either way: From's columns, each paired with the To column
// it references, and the constraint's name when the source has one.
type OntologyScopeBridge struct {
	From       string      `json:"from"`
	To         string      `json:"to"`
	Columns    [][2]string `json:"columns"`
	Constraint *string     `json:"constraint,omitempty"`
}

// OntologyScopeDependent is a subgraph that uses the scope's.
type OntologyScopeDependent struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// ProposeKind is what a planning generation proposes.
type ProposeKind string

const (
	// ProposeDraft proposes a plan for an ontology with no finished version; its
	// success makes the plan (OntologyGenerationOutcome.ProposedPlan).
	ProposeDraft ProposeKind = "draft"
	// ProposeSplit proposes a partition of a version into subgraphs; its
	// result is the proposal alone.
	ProposeSplit ProposeKind = "split"
)

// Valid reports whether k is draft or split.
func (k ProposeKind) Valid() bool { return k == ProposeDraft || k == ProposeSplit }

// UnmarshalJSON refuses a kind that is not one.
func (k *ProposeKind) UnmarshalJSON(raw []byte) error {
	return unmarshalEnum(raw, k, ProposeKind.Valid)
}

// OntologyPropose is a planning generation's ask
// (OntologyGenerationInput.Propose). It succeeds without a version.
type OntologyPropose struct {
	Kind ProposeKind `json:"kind"`
	// BaseVersionID is the ontology's newest finished version when it was
	// asked, which the plan a draft proposal makes is over. Empty for none, as
	// in every proposal asked today: only an ontology with no finished version
	// takes a draft proposal.
	BaseVersionID string `json:"base_version_id,omitempty"`
	// VersionID is the version a split proposal partitions.
	VersionID string `json:"version_id,omitempty"`
	// LoadWhenDone is the plan's: the head is made current and loaded once
	// the run is done.
	LoadWhenDone bool `json:"load_when_done,omitempty"`
}

// PlanStepResult is what a plan step that stored a version made, as the run
// reads it without the version's definition: whether its draft finished
// (definition status done; a step stopped at its caps didn't), and what it
// wanted of other subgraphs (the stored definition's scoped.wanted, the
// engine's turn_result scoped.wanted), nil for nothing.
type PlanStepResult struct {
	GenerationID string
	VersionID    string
	Finished     bool
	Wanted       json.RawMessage
}

// OntologyRateSample is one succeeded draft of a workspace as plan rates
// measure it: what it spent (SpentUSDMicros, 0 for one from before spend
// was kept, which ProgressUSD then stands for), how long its turns ran, and
// its units, its input's tables, files and sets.
type OntologyRateSample struct {
	SpentUSDMicros int64
	ProgressUSD    float64
	Secs           int64
	Units          int
}

// OntologySubgraphReview is a person's verification of a subgraph, by the
// digest of what it holds (foundry_ontology_subgraph_reviews): one per
// ontology and digest, the newest kept.
type OntologySubgraphReview struct {
	OntologyID  string
	WorkspaceID string
	Digest      string
	// NameAt is the subgraph's name in VersionID, the version verified.
	NameAt           string
	VersionID        string
	VerifiedByUserID string
	VerifiedAt       time.Time
}

// unmarshalEnum reads a JSON string into v, refusing one valid refuses.
func unmarshalEnum[T ~string](raw []byte, v *T, valid func(T) bool) error {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return err
	}
	if !valid(T(s)) {
		return fmt.Errorf("unknown %T %q", *v, s)
	}
	*v = T(s)
	return nil
}
