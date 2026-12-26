// Package ontologyagent drafts Helix Foundry ontologies with the ontology
// agent. The agent is a sidecar of the foundry-ontology-worker pod, serving
// ontology_agent.v1.Agent on loopback; Generator runs a generation's start
// turn, and a feedback turn for each round of answers to the questions a
// turn asked, on the models the workspace's AI setting resolves to.
//
// contract.go is the agent's JSON contract, vendored in
// pb/proto/ontology_agent/v1/schema: the requests the worker builds, and a
// lenient reading of what comes back that keeps the state, the draft and the
// bundle as the agent wrote them.
package ontologyagent

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/helixdb/helix-foundry/backend/agentquestion"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// ContractVersion is the contract the vendored schemas describe, the first
// field of pb/proto/ontology_agent/v1/schema/VERSION. A generation fails
// rather than call an agent whose GetInfo reports another.
const ContractVersion = "4.50.0"

// TurnRequest is one turn's request (schema/turn_request.json).
type TurnRequest struct {
	SessionID string `json:"session_id"`
	// RequestID is the idempotency key: every attempt of a turn sends the
	// same one. An agent run with a response store replays what it already
	// paid for; Foundry's sidecar runs without one.
	RequestID string `json:"request_id"`
	// State is the last turn's state, sent back as it came: nil (JSON null)
	// for a Start, the asking turn's for the Feedback that answers it, and the
	// stopped turn's for the Continue that carries it on.
	State   json.RawMessage `json:"state"`
	Sources []Source        `json:"sources"`
	Input   Input           `json:"input"`
	Limits  Limits          `json:"limits"`
	// Models are the draft's model and its extraction previews', resolved
	// for the workspace; the key goes in the call's metadata.
	Models TurnModels `json:"models"`
}

// SourceKind is what a source is, which fixes its route, its trust and how
// it is read.
type SourceKind int

const (
	// SourceTable is a table, mapped and fully trusted: a synced table, or
	// a table file of a document set, as a file in Format.
	SourceTable SourceKind = iota
	// SourceDocuments is a document set: a few of its documents, as text
	// files, which extraction routes ([extractions.*]) name by the set's id.
	SourceDocuments
	// SourceProfiles is People enrichment's profiles (EnrichmentSource): a
	// JSONL file, mapped at EnrichmentTrust, the only trust the engine takes
	// for it. Its catalog is the engine's constant one, so a zero-byte file
	// is a source of no rows.
	SourceProfiles
)

// FileFormat is how a table's file is written. The zero value is JSON
// Lines, which every synced table and converted table file is.
type FileFormat int

const (
	// FileJSONL is one JSON object per line: a row each.
	FileJSONL FileFormat = iota
	// FileJSON is one JSON document, whose arrays of objects the agent
	// catalogs by pointer and mappings read with records and parent.
	FileJSON
)

// String is the format as the contract names it.
func (f FileFormat) String() string {
	if f == FileJSON {
		return "json"
	}
	return "jsonl"
}

// People enrichment's built-in source, as the engine reserves it.
const (
	// EnrichmentSourceID is the source's reserved id; no user mapping reads it.
	EnrichmentSourceID = "foundry_enrichment"
	// EnrichmentTrust is what everything its rows state is worth.
	EnrichmentTrust = 0.7
)

// EnrichmentSource is People enrichment's profiles as a source: the file at
// path, relative to the agent's files root, whose fingerprint identifies its
// bytes. A turn gets a zero-byte file it never reads; a load the profiles it
// applies.
func EnrichmentSource(path, fingerprint string) Source {
	return Source{Kind: SourceProfiles, ID: EnrichmentSourceID, DisplayName: "People enrichment", Path: path, Fingerprint: fingerprint}
}

// trust is how far the engine trusts what a mapped source's rows state.
func (k SourceKind) trust() float64 {
	if k == SourceProfiles {
		return EnrichmentTrust
	}
	return 1
}

// Source is a table or a document set, as local files under the agent's
// files root. Foundry sends only these, at paths relative to that root, so
// nothing else can be expressed.
type Source struct {
	Kind SourceKind
	// ID is what the agent's artifacts name the source by: ASCII letters,
	// digits, '_' and '-'. Stable for one connector table; a table file's
	// document id; a document set's own id, which its routes and every
	// Extract name it by.
	ID string
	// DisplayName is what the user calls it; the agent keeps it out of the
	// artifacts.
	DisplayName string
	// Description is what it holds in the user's words; empty for none.
	Description string
	// Path is a table's file, relative to the agent's files root, written
	// in Format.
	Path   string
	Format FileFormat
	// Changes, when set, is sent in place of Path: the table's changes since
	// the position the load holds it at. Only a ReloadDiff takes it.
	Changes *ChangeFile
	// Documents are a document set's staged documents.
	Documents []DocumentFile
	// Fingerprint identifies the data; the agent measures changed data afresh.
	Fingerprint string
	// Observed is when a table's data was observed: the sync of its pinned
	// snapshot, or a table file's upload. Nil when unknown, and for a
	// document set and People enrichment's profiles, whose rows it isn't.
	Observed Observed
	// Declared is what a generation's connector table declares; nil for
	// anything else, and for a table whose discovery says nothing.
	Declared *Declared
}

// Observed is when a source's data was observed (SourceDescriptor.observed):
// ObservedSync or ObservedUpload, nothing else, as the unexported method
// seals it. An Ingest records it on the transaction of each chunk of the
// source's rows; a turn and Clues read nothing of it.
type Observed interface {
	json.Marshaler
	observed()
}

// ObservedSync is the connector sync a table's snapshot was taken at: when
// it observed the table, the sync's id, and the table's change batch the
// snapshot holds every change up to (0 before the first).
type ObservedSync struct {
	At        time.Time
	SyncID    string
	ChangeSeq uint64
}

// ObservedUpload is the upload of a table file, by its document id.
type ObservedUpload struct {
	DocumentID string
	UploadedAt time.Time
}

func (ObservedSync) observed()   {}
func (ObservedUpload) observed() {}

// MarshalJSON writes {"sync": {"at": ..., "sync_id": ..., "change_seq": ...}}.
func (o ObservedSync) MarshalJSON() ([]byte, error) {
	type sync struct {
		At        time.Time `json:"at"`
		SyncID    string    `json:"sync_id"`
		ChangeSeq uint64    `json:"change_seq"`
	}
	return json.Marshal(struct {
		Sync sync `json:"sync"`
	}{sync(o)})
}

// MarshalJSON writes {"upload": {"document_id": ..., "uploaded_at": ...}}.
func (o ObservedUpload) MarshalJSON() ([]byte, error) {
	type upload struct {
		DocumentID string    `json:"document_id"`
		UploadedAt time.Time `json:"uploaded_at"`
	}
	return json.Marshal(struct {
		Upload upload `json:"upload"`
	}{upload(o)})
}

// DocumentFile is one document of a document set, as a local text file.
type DocumentFile struct {
	DocID string `json:"doc_id"`
	// Path is relative to the agent's files root.
	Path      string    `json:"path"`
	MediaType MediaType `json:"media_type"`
	// Title is the document's name, as the user uploaded it.
	Title string `json:"title"`
}

// MarshalJSON writes a SourceDescriptor: a table is routed through mappings
// with full trust and read as a file in its format, and People
// enrichment's profiles at EnrichmentTrust as a JSONL file; a document set
// is routed to extraction and read through its documents' files. observed
// is left out when Observed is nil, and declared when Declared is.
func (s Source) MarshalJSON() ([]byte, error) {
	type mapping struct {
		Trust float64 `json:"trust"`
	}
	type file struct {
		Path   string `json:"path"`
		Format string `json:"format"`
	}
	type documents struct {
		Files []DocumentFile `json:"files"`
	}
	var route, access any = struct {
		Mapping mapping `json:"mapping"`
	}{mapping{Trust: s.Kind.trust()}}, struct {
		File file `json:"file"`
	}{file{Path: s.Path, Format: s.Format.String()}}
	switch {
	case s.Kind == SourceDocuments:
		route, access = "extraction", struct {
			Documents documents `json:"documents"`
		}{documents{Files: s.Documents}}
	case s.Changes != nil:
		access = struct {
			Changes *ChangeFile `json:"changes"`
		}{s.Changes}
	}
	return json.Marshal(struct {
		ID          string    `json:"id"`
		DisplayName string    `json:"display_name"`
		Description string    `json:"description,omitempty"`
		Route       any       `json:"route"`
		Access      any       `json:"access"`
		Fingerprint string    `json:"fingerprint"`
		Observed    Observed  `json:"observed,omitempty"`
		Declared    *Declared `json:"declared,omitempty"`
	}{s.ID, s.DisplayName, s.Description, route, access, s.Fingerprint, s.Observed, s.Declared})
}

// Limits are the hard caps on one turn.
type Limits struct {
	MaxUSD      float64 `json:"max_usd"`
	MaxSteps    uint32  `json:"max_steps"`
	MaxWallSecs uint64  `json:"max_wall_secs"`
}

// Input is what a turn is for: a Start, a Feedback or a Continue, nothing else, as the
// unexported method seals it.
type Input interface {
	json.Marshaler
	input()
}

// Start builds a draft from the user's brief: a first build, or, with a
// Base, a new iteration of a stored draft that starts from its items.
type Start struct {
	// Workflow is what the user does, in their words.
	Workflow string `json:"workflow"`
	// Goals are what they want the graph to answer. Never nil: the schema
	// needs an array.
	Goals []string `json:"goals"`
	// Base is the stored draft the turn builds on (BaseOf); nil for a first
	// build, which then marshals as it did before bases.
	Base *Base `json:"base,omitempty"`
	// Scope is the one subgraph a plan step's turn drafts (contract 4.49.0);
	// nil for a whole draft, which then marshals as it did before scopes.
	Scope *Scope `json:"scope,omitempty"`
}

// Scope is a scoped start's subgraph (turn_request.json $defs/Scope): a plan
// step's Input.Scope as the engine takes it. The turn writes only the
// subgraph's items; every other item stays the base's, its rule gates
// carried from the base's verdicts.
type Scope model.OntologyScope

// MarshalJSON writes the scope with every list an array, never null, as the
// schema takes them.
func (s Scope) MarshalJSON() ([]byte, error) {
	type scope Scope
	out := scope(s)
	out.Uses, out.Sources, out.Interface = nonNil(out.Uses), nonNil(out.Sources), nonNil(out.Interface)
	out.Bridges, out.Dependents = nonNil(out.Bridges), nonNil(out.Dependents)
	return json.Marshal(out)
}

// nonNil is s, or an empty slice for nil.
func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// Feedback answers the questions a turn asked of the draft at DraftRev,
// sent with that turn's state. The agent refuses answers to a question the
// draft doesn't have open (invalid_input) and feedback on another revision
// (stale_draft).
type Feedback struct {
	DraftRev uint64
	Answers  []agentquestion.Answer
}

// Continue carries a turn that stopped short (budget_exhausted, or a model
// failure that passes with time) on from the draft revision it reached,
// sent with that turn's state. The agent refuses another revision
// (stale_draft).
type Continue struct {
	DraftRev uint64 `json:"draft_rev"`
}

func (Start) input()    {}
func (Feedback) input() {}
func (Continue) input() {}

// MarshalJSON writes {"continue": {"draft_rev": ...}}.
func (c Continue) MarshalJSON() ([]byte, error) {
	type cont Continue
	return json.Marshal(struct {
		Continue cont `json:"continue"`
	}{cont(c)})
}

// MarshalJSON writes {"start": {"workflow": ..., "goals": [...]}}, with
// "base" only when the start builds on one.
func (s Start) MarshalJSON() ([]byte, error) {
	type start Start
	return json.Marshal(struct {
		Start start `json:"start"`
	}{start(s)})
}

// MarshalJSON writes {"feedback": {"draft_rev": ..., "actions": [...]}}:
// for each answer {"answer": {"question_id", "options": [...], "text"?}},
// the labels of the options chosen and the person's own words when they
// gave any, or {"leave": {"question_id"}} for a question left to the agent,
// which it then decides as its own choice, never as the person's words.
func (f Feedback) MarshalJSON() ([]byte, error) {
	type answer struct {
		QuestionID string   `json:"question_id"`
		Options    []string `json:"options"`
		Text       string   `json:"text,omitempty"`
	}
	type leave struct {
		QuestionID string `json:"question_id"`
	}
	type action struct {
		Answer *answer `json:"answer,omitempty"`
		Leave  *leave  `json:"leave,omitempty"`
	}
	type feedback struct {
		DraftRev uint64   `json:"draft_rev"`
		Actions  []action `json:"actions"`
	}
	actions := make([]action, 0, len(f.Answers))
	for _, a := range f.Answers {
		if a.Left {
			actions = append(actions, action{Leave: &leave{a.QuestionID}})
			continue
		}
		options := a.Options
		if options == nil {
			options = []string{}
		}
		actions = append(actions, action{Answer: &answer{a.QuestionID, options, a.Text}})
	}
	return json.Marshal(struct {
		Feedback feedback `json:"feedback"`
	}{feedback{DraftRev: f.DraftRev, Actions: actions}})
}

// StatusKind is how a turn ended.
type StatusKind string

const (
	StatusDone              StatusKind = "done"
	StatusNeedsInput        StatusKind = "needs_input"
	StatusApproved          StatusKind = "approved"
	StatusBudgetExhausted   StatusKind = "budget_exhausted"
	StatusSourceUnavailable StatusKind = "source_unavailable"
	StatusModelFailed       StatusKind = "model_failed"
	StatusInvalidInput      StatusKind = "invalid_input"
	StatusStaleDraft        StatusKind = "stale_draft"
	// StatusFailed is the engine failing the turn itself (contract 4.49.0):
	// a scoped turn that changed items outside its subgraph. Its draft is
	// not to be used, and the same state fails every later turn.
	StatusFailed StatusKind = "failed"
)

// Status is how a turn ended, with the detail the worker acts on. The
// invalid_input errors stay in the result for the user.
type Status struct {
	Kind StatusKind
	// Source is the source that kept failing, for StatusSourceUnavailable.
	Source string
	// Failure is how the model failed, for StatusModelFailed.
	Failure ModelFailure
	// Invalid is what the agent found wrong with the input, as it wrote it
	// ({"errors": [...]}), for StatusInvalidInput: for the logs.
	Invalid string
	// Error is the engine's reason, for StatusFailed.
	Error string
}

// UnmarshalJSON reads a status in either of its forms: a name ("done") or a
// tagged object ({"model_failed": {"reason": "unavailable"}}). A status this contract
// doesn't name is an error, since the worker can't decide what it means.
func (s *Status) UnmarshalJSON(data []byte) error {
	var name StatusKind
	if json.Unmarshal(data, &name) == nil {
		switch name {
		case StatusDone, StatusNeedsInput, StatusApproved, StatusBudgetExhausted, StatusStaleDraft:
			*s = Status{Kind: name}
			return nil
		}
		return fmt.Errorf("unknown turn status %q", name)
	}
	var tagged struct {
		SourceUnavailable *struct {
			Source string `json:"source"`
		} `json:"source_unavailable"`
		ModelFailed *struct {
			Reason ModelFailure `json:"reason"`
		} `json:"model_failed"`
		InvalidInput json.RawMessage `json:"invalid_input"`
		Failed       *struct {
			Error string `json:"error"`
		} `json:"failed"`
	}
	if err := json.Unmarshal(data, &tagged); err != nil {
		return fmt.Errorf("read turn status: %w", err)
	}
	switch {
	case tagged.SourceUnavailable != nil:
		*s = Status{Kind: StatusSourceUnavailable, Source: tagged.SourceUnavailable.Source}
	case tagged.ModelFailed != nil && tagged.ModelFailed.Reason != "":
		*s = Status{Kind: StatusModelFailed, Failure: tagged.ModelFailed.Reason}
	case tagged.InvalidInput != nil:
		*s = Status{Kind: StatusInvalidInput, Invalid: string(tagged.InvalidInput)}
	case tagged.Failed != nil:
		*s = Status{Kind: StatusFailed, Error: tagged.Failed.Error}
	default:
		return fmt.Errorf("unknown turn status %s", data)
	}
	return nil
}

// Usage is what a turn spent: tokens by kind, and dollars.
type Usage struct {
	Input      uint64  `json:"input"`
	CacheRead  uint64  `json:"cache_read"`
	CacheWrite uint64  `json:"cache_write"`
	Output     uint64  `json:"output"`
	USD        float64 `json:"usd"`
}

// RuleCounts are a draft's rules and constraints, and how many of them the
// agent evaluated against data before finishing (TurnResult.rules).
type RuleCounts struct {
	Count     uint32 `json:"count"`
	Evaluated uint32 `json:"evaluated"`
}

// TurnResult is what a turn returned (schema/turn_result.json). State, Draft,
// Questions and Bundle are kept as the agent wrote them.
type TurnResult struct {
	Status Status
	// State is opaque; the agent bounds it at about 1 MB.
	State json.RawMessage
	// Draft is the draft with its rendered files, as the agent sent it.
	Draft json.RawMessage
	// OntologyTOML and MappingsTOML are the draft's rendered files.
	OntologyTOML string
	MappingsTOML string
	// DraftRev is the draft's revision, which feedback on it names.
	DraftRev uint64
	// Questions are the questions the agent asked the user about the draft.
	Questions json.RawMessage
	// Bundle is the approved bundle, set exactly when Status is approved.
	Bundle json.RawMessage
	// Summary is what the model said of the turn when it finished it.
	Summary *string
	// Rules are the draft's rule counts; nil when the agent sent none.
	Rules *RuleCounts
	// Scoped is what a scoped turn says of its subgraph; nil for a whole
	// draft's turn.
	Scoped *Scoped
	Usage  Usage
}

// Scoped is what a scoped turn's result says of its subgraph
// (turn_result.json scoped, contract 4.49.0): the subgraph, the base's hash
// (nil for a step without a base), the subgraph's items at the turn's end
// (Owned) and those of the base it removed, and what it wanted of the
// subgraphs it uses, as the agent wrote it (nil for nothing). Every other
// item is the base's, which AssertScoped checks again. A stored scoped
// draft keeps it (Definition.Scoped), where a plan reads what its step
// wanted.
type Scoped struct {
	Subgraph   string          `json:"subgraph"`
	BaseSHA256 *string         `json:"base_sha256"`
	Owned      []string        `json:"owned"`
	Removed    []string        `json:"removed"`
	Wanted     json.RawMessage `json:"wanted,omitempty"`
}

// DecodeTurnResult reads a result. Fields it doesn't know are ignored; a
// missing state, draft or approved bundle is an error.
func DecodeTurnResult(data []byte) (TurnResult, error) {
	var raw struct {
		Status  *Status         `json:"status"`
		State   json.RawMessage `json:"state"`
		Draft   json.RawMessage `json:"draft"`
		Bundle  json.RawMessage `json:"bundle"`
		Summary *string         `json:"summary"`
		Rules   *RuleCounts     `json:"rules"`
		Scoped  *Scoped         `json:"scoped"`
		Usage   Usage           `json:"usage"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return TurnResult{}, fmt.Errorf("read turn result: %w", err)
	}
	var view struct {
		OntologyTOML *string `json:"ontology_toml"`
		MappingsTOML *string `json:"mappings_toml"`
		Draft        struct {
			Rev       uint64          `json:"rev"`
			Questions json.RawMessage `json:"questions"`
		} `json:"draft"`
	}
	if len(raw.Draft) > 0 {
		if err := json.Unmarshal(raw.Draft, &view); err != nil {
			return TurnResult{}, fmt.Errorf("read turn result draft: %w", err)
		}
	}
	hasBundle := len(raw.Bundle) > 0 && string(raw.Bundle) != "null"
	switch {
	case raw.Status == nil:
		return TurnResult{}, fmt.Errorf("turn result has no status")
	case len(raw.State) == 0 || raw.State[0] != '{':
		return TurnResult{}, fmt.Errorf("turn result has no state")
	case view.OntologyTOML == nil || view.MappingsTOML == nil:
		return TurnResult{}, fmt.Errorf("turn result has no rendered draft")
	case hasBundle != (raw.Status.Kind == StatusApproved):
		return TurnResult{}, fmt.Errorf("turn result %s has bundle=%t", raw.Status.Kind, hasBundle)
	case raw.Rules != nil && raw.Rules.Evaluated > raw.Rules.Count:
		return TurnResult{}, fmt.Errorf("turn result evaluated %d of %d rules", raw.Rules.Evaluated, raw.Rules.Count)
	}
	result := TurnResult{
		Status: *raw.Status, State: raw.State, Draft: raw.Draft, OntologyTOML: *view.OntologyTOML, MappingsTOML: *view.MappingsTOML,
		DraftRev: view.Draft.Rev, Questions: view.Draft.Questions, Summary: raw.Summary, Rules: raw.Rules, Scoped: raw.Scoped, Usage: raw.Usage,
	}
	if len(result.Questions) == 0 {
		result.Questions = json.RawMessage(`[]`)
	}
	if hasBundle {
		result.Bundle = raw.Bundle
	}
	return result, nil
}
