package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// ask.go is the Ask RPC's contract (schema/ask_request.json,
// schema/ask_event.json, schema/ask_result.json): the request the ask worker
// builds, and a check of the events and the result it stores for the
// website, which renders them as the agent wrote them.

const (
	// MaxAskHistory is the most earlier turns of its thread a question carries.
	MaxAskHistory = 5
	// MaxAskVisuals is the most query results one answer shows.
	MaxAskVisuals = 4
	// MaxVisualTitleChars bounds a visual's title, in characters.
	MaxVisualTitleChars = 80
	// maxOutputRows and maxOutputGroups bound a query's recorded output, as
	// the agent bounds the query's limit.
	maxOutputRows   = 200
	maxOutputGroups = 100
	// maxHistoryQueryChars bounds a visual's query in a thread's history
	// (AnswerText), in characters, so 5 turns of 4 visuals stay small.
	maxHistoryQueryChars = 1000
)

// AskRequest is one question's request (schema/ask_request.json).
type AskRequest struct {
	// RequestID is the question's id, the same on every attempt.
	RequestID string `json:"request_id"`
	// Database names the database to the agent: the tenant id.
	Database string `json:"database"`
	// Load is the load the agent reads; its store is bound to it.
	Load string `json:"load"`
	// OntologyVersion is what the load recorded as its version: foundry-v<n>.
	OntologyVersion model.LoadLabel `json:"ontology_version"`
	OntologyTOML    string          `json:"ontology_toml"`
	MappingsTOML    string          `json:"mappings_toml"`
	// DraftJSON and QuestionsJSON are the version's Definition.draft and
	// Definition.questions, as JSON text.
	DraftJSON     string `json:"draft_json"`
	QuestionsJSON string `json:"questions_json"`
	// Goal is the brief of the generation that drafted the version.
	Goal    string         `json:"goal"`
	Catalog []CatalogEntry `json:"catalog"`
	// Question is the user's question.
	Question string `json:"question"`
	// Focus is the entity the user asked it about, if any. The agent reads it
	// before the first step; one the load doesn't hold is said so in the
	// question, which still runs.
	Focus *EntityLookup `json:"focus,omitempty"`
	// History is the thread's earlier answered turns, oldest first, at most
	// MaxAskHistory. Never nil: the schema needs an array.
	History []AskTurn `json:"history"`
	// Helix is the question's read-only proxy.
	Helix HelixTarget `json:"helix"`
	// Visibility is what the asker holds of the load, when it isn't everything.
	Visibility *Visibility `json:"visibility,omitempty"`
	// AskedAt is when the question was asked (RFC 3339), the `today` its rules see.
	AskedAt string `json:"asked_at"`
	// ValidAt is the day the question is answered as of (YYYY-MM-DD, not after
	// AskedAt), empty for now (contract 4.28.0): the engine reads entities as
	// they were then and refuses the reads that can only show the load now.
	ValidAt string `json:"valid_at,omitempty"`
	// Style is how the workspace wants its answers written (contract
	// 4.40.0), sent only when its owners or admins set one that changes
	// something (StyleOf): nil asks exactly as before.
	Style *AskStyle `json:"style,omitempty"`
	// Scope is where a question of a version with subgraphs reads (contract
	// 4.48.0): AskRoute, AskOnly or AskAll; nil leaves it out, which routes
	// with no start. A version without subgraphs reads everything whatever
	// the scope, and the engine refuses AskOnly of one.
	Scope  AskScope  `json:"scope,omitempty"`
	Limits AskLimits `json:"limits"`
	// Models is the question's model, resolved for the workspace; the key
	// goes in the call's metadata.
	Models AskModels `json:"models"`
}

// AskStyle is how a workspace wants its answers written (ask_request.json's
// AskStyle): their language, their length and a note of its own. The engine
// shows it in the question, never in the system prompt, and it shapes how
// an answer reads, never what it says or cites. Each field is left out when
// it is the default: the question's language, standard, no note.
type AskStyle struct {
	// Language is a BCP 47 tag, canonical (model.NewAnswerStyle).
	Language string `json:"language,omitempty"`
	// Length is short or detailed; standard is left out.
	Length      string `json:"length,omitempty"`
	Instruction string `json:"instruction,omitempty"`
}

// StyleOf is the style an Ask request carries for a workspace's: nil for
// the default, which changes nothing, so a workspace that never set one
// asks byte for byte as before.
func StyleOf(style model.AnswerStyle) *AskStyle {
	if style.IsDefault() {
		return nil
	}
	out := &AskStyle{Language: style.Language, Instruction: style.Instruction}
	if style.Length != model.AnswerStandard {
		out.Length = style.Length.String()
	}
	return out
}

// AskLimits are the hard caps on one question: its spend, model calls and
// wall time, as a turn's Limits, and what each of its reads of the graph may
// spend.
type AskLimits struct {
	MaxUSD      float64 `json:"max_usd"`
	MaxSteps    uint32  `json:"max_steps"`
	MaxWallSecs uint64  `json:"max_wall_secs"`
	// MaxReads caps the question's reads of the graph, counted per read tool
	// call; reads of the documents (search_sections, read_section) aren't
	// counted (contract 4.39.0). Foundry always sends its configured cap.
	MaxReads uint32 `json:"max_reads"`
	// Read is always sent: the agent reads with the caps Foundry is
	// configured with, never defaults of its own.
	Read AskReadLimits `json:"read"`
}

// AskReadLimits cap each read of the graph a question makes: a tool call's
// read and each of the load profile's. Both are at least 1. A read stopped
// at one fails its step, its error naming the field and its value. A
// helix_query read runs inside Helix, past both: HelixTarget.TimeoutSecs and
// the question's wall time bound it.
type AskReadLimits struct {
	// WallMS is one read's wall time, in milliseconds, at most the
	// question's MaxWallSecs, which the agent refuses past. Each Helix
	// request of the read also ends at HelixTarget.TimeoutSecs.
	WallMS uint64 `json:"wall_ms"`
	// ScanEntities is how many matches a query read may read into memory
	// before it is too broad. What runs inside Helix (a count, a group count,
	// an ungrouped aggregate) reads none.
	ScanEntities uint64 `json:"scan_entities"`
}

// EntityRef is one entity of a load: its type, and its identity in the load,
// the key's encoding for a keyed type (such as `scus_1`) or the normalized
// name for a named one.
type EntityRef struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

func (e EntityRef) whole() bool { return e.Type != "" && e.ID != "" }

// EntityLookup is an entity as a request names one (contract 4.27.0): its type
// and exactly one of its id as reads return it, its key's plain values (Key: the
// value alone, a string or an integer, for a key of one property, or an object
// of each key property's value) or a name in any spelling. With a key or a name
// the type may be left out: the engine finds the entity among every type, and
// refuses a value several entities share, naming them.
type EntityLookup struct {
	Type string          `json:"type,omitempty"`
	ID   string          `json:"id,omitempty"`
	Key  json.RawMessage `json:"key,omitempty"`
	Name string          `json:"name,omitempty"`
}

// errFocus says what a focus may be.
var errFocus = errors.New(`a focus is {"type", "id"}, {"type"?, "key"} or {"type"?, "name"}: ` +
	`exactly one of id, key and name, an id with its type, a key a string, an integer or an object of them`)

// ParseFocus reads what a question is asked about: an EntityLookup, its
// shape checked here and what it names resolved by the engine.
//
//	ParseFocus(`{"type": "Customer", "id": "scus_1"}`) // by its id
//	ParseFocus(`{"type": "Site", "key": "app.example.com"}`) // by its key's plain value
//	ParseFocus(`{"name": "Acme Corp"}`) // by a name, among every type
func ParseFocus(raw string) (EntityLookup, error) {
	d := json.NewDecoder(strings.NewReader(raw))
	d.DisallowUnknownFields()
	var focus EntityLookup
	if err := d.Decode(&focus); err != nil || d.More() {
		return EntityLookup{}, errFocus
	}
	// A type or an id given empty is refused, as the engine refuses it, not read as left out.
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &fields) != nil {
		return EntityLookup{}, errFocus
	}
	for _, field := range []string{"type", "id"} {
		if v, ok := fields[field]; ok && string(v) == `""` {
			return EntityLookup{}, errFocus
		}
	}
	given := 0
	for _, set := range []bool{focus.ID != "", focus.Key != nil, focus.Name != ""} {
		if set {
			given++
		}
	}
	switch {
	case given != 1,
		focus.ID != "" && focus.Type == "",
		focus.Name != "" && strings.TrimSpace(focus.Name) == "",
		focus.Key != nil && !keyValues(focus.Key):
		return EntityLookup{}, errFocus
	}
	return focus, nil
}

// keyValues is whether raw is a key's plain values: a string, an integer, or a
// non-empty object of them.
func keyValues(raw json.RawMessage) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v any
	if d.Decode(&v) != nil {
		return false
	}
	scalar := func(v any) bool {
		switch v := v.(type) {
		case string:
			return true
		case json.Number:
			_, err := v.Int64()
			return err == nil
		}
		return false
	}
	if obj, ok := v.(map[string]any); ok {
		for _, value := range obj {
			if !scalar(value) {
				return false
			}
		}
		return len(obj) > 0
	}
	return scalar(v)
}

// CatalogKind is what a source in the catalog is.
type CatalogKind string

const (
	CatalogTable       CatalogKind = "table"
	CatalogDocumentSet CatalogKind = "document_set"
)

// CatalogEntry names one source of the version to the agent: the id its
// artifacts use, and what the user calls it.
type CatalogEntry struct {
	ID   string      `json:"id"`
	Kind CatalogKind `json:"kind"`
	Name string      `json:"name"`
}

// AskTurn is one earlier question of the thread and its answer as plain text.
type AskTurn struct {
	Question string `json:"question"`
	Answer   string `json:"answer"`
}

// TableSourceID is the id the agent knows a connector table by
// (model.TableSourceID).
func TableSourceID(connectorID, table string) string {
	return model.TableSourceID(connectorID, table)
}

// TableDisplayName is what the user calls a connector table, as a
// connector's document set is called (model.FoundryDocumentSet.DisplayName).
func TableDisplayName(connectorName, table string) string {
	return model.ConnectorPartName(connectorName, table)
}

// AskEventKind is what an Ask event reports, its "event" field.
type AskEventKind string

const (
	AskStarted    AskEventKind = "started"
	AskToolCall   AskEventKind = "tool_call"
	AskToolResult AskEventKind = "tool_result"
	AskSpent      AskEventKind = "spent"
	AskFinished   AskEventKind = "finished"
)

// AskEvent is one event of an Ask stream (schema/ask_event.json): one of
// AskStartedEvent, AskToolCallEvent, AskToolResultEvent, AskSpentEvent and
// AskFinishedEvent.
type AskEvent interface {
	Kind() AskEventKind
}

// AskStartedEvent opens the stream, naming the model that answers.
type AskStartedEvent struct {
	Model ModelRef
}

// AskToolCallEvent is a tool the agent called, with its input as the model
// wrote it; a query's input is the typed query itself.
type AskToolCallEvent struct {
	CallID string
	Tool   string
	Input  json.RawMessage
}

// AskToolResultEvent is what a call returned: a line saying what it found,
// and at most one of EvidenceID, for a read recorded as evidence the answer
// may cite, and Error, for a call that failed or was refused. The answer or
// cannot_answer call that ends the question has neither.
type AskToolResultEvent struct {
	CallID     string
	Summary    string
	EvidenceID string
	Error      *string
}

// AskSpentEvent follows each model call with what the question has spent in
// this Ask so far (contract 4.52.0): each replaces the one before, and the
// last is what an Ask that ends with no result cost.
type AskSpentEvent struct {
	Usage Usage
}

// AskFinishedEvent closes the events; the result follows.
type AskFinishedEvent struct{}

func (AskStartedEvent) Kind() AskEventKind    { return AskStarted }
func (AskToolCallEvent) Kind() AskEventKind   { return AskToolCall }
func (AskToolResultEvent) Kind() AskEventKind { return AskToolResult }
func (AskSpentEvent) Kind() AskEventKind      { return AskSpent }
func (AskFinishedEvent) Kind() AskEventKind   { return AskFinished }

// DecodeAskEvent reads an event, refusing a kind this contract doesn't name
// or one missing a field its kind needs. The worker checks the agent speaks
// this contract before it asks, so nothing else arrives from a sound agent.
func DecodeAskEvent(data []byte) (AskEvent, error) {
	var raw struct {
		Event      AskEventKind    `json:"event"`
		Model      *string         `json:"model"`
		Provider   *ProviderKind   `json:"provider"`
		CallID     *string         `json:"call_id"`
		Tool       *string         `json:"tool"`
		Input      json.RawMessage `json:"input"`
		EvidenceID *string         `json:"evidence_id"`
		Summary    *string         `json:"summary"`
		Error      *string         `json:"error"`
		Usage      *struct {
			Usage
			USD *float64 `json:"usd"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("read ask event: %w", err)
	}
	switch raw.Event {
	case AskStarted:
		if raw.Model == nil || *raw.Model == "" || raw.Provider == nil || !slices.Contains(ProviderKinds, *raw.Provider) {
			return nil, fmt.Errorf("started event names no model or provider")
		}
		return AskStartedEvent{Model: ModelRef{Provider: *raw.Provider, Name: *raw.Model}}, nil
	case AskToolCall:
		if raw.CallID == nil || *raw.CallID == "" || raw.Tool == nil || *raw.Tool == "" || isNull(raw.Input) {
			return nil, fmt.Errorf("tool_call event lacks its call id, tool or input")
		}
		return AskToolCallEvent{CallID: *raw.CallID, Tool: *raw.Tool, Input: raw.Input}, nil
	case AskToolResult:
		switch {
		case raw.CallID == nil || *raw.CallID == "" || raw.Summary == nil:
			return nil, fmt.Errorf("tool_result event lacks its call id or summary")
		case raw.EvidenceID != nil && *raw.EvidenceID == "":
			return nil, fmt.Errorf("tool_result event has an empty evidence id")
		case raw.EvidenceID != nil && raw.Error != nil:
			return nil, fmt.Errorf("tool_result event has both an evidence id and an error")
		}
		e := AskToolResultEvent{CallID: *raw.CallID, Summary: *raw.Summary, Error: raw.Error}
		if raw.EvidenceID != nil {
			e.EvidenceID = *raw.EvidenceID
		}
		return e, nil
	case AskSpent:
		if raw.Usage == nil || raw.Usage.USD == nil || *raw.Usage.USD < 0 {
			return nil, fmt.Errorf("spent event says no spend")
		}
		usage := raw.Usage.Usage
		usage.USD = *raw.Usage.USD
		return AskSpentEvent{Usage: usage}, nil
	case AskFinished:
		return AskFinishedEvent{}, nil
	}
	return nil, fmt.Errorf("ask event %.200s has an unknown kind %q", data, raw.Event)
}

// AskStatus is how a question ended.
type AskStatus string

const (
	AskAnswered        AskStatus = "answered"
	AskCannotAnswer    AskStatus = "cannot_answer"
	AskBudgetExhausted AskStatus = "budget_exhausted"
	AskFailed          AskStatus = "failed"
)

// AskLimit is the cap that ended a budget_exhausted question (contract
// 4.41.0). Of caps reached at once the agent names the wall time, then the
// spend, then the steps.
type AskLimit string

const (
	// AskLimitUnnamed is a budget_exhausted result stored before contract
	// 4.41.0, which names no cap: any of them may have ended it.
	AskLimitUnnamed AskLimit = ""
	// AskLimitSpend is the spend cap, max_usd: what was left wouldn't pay
	// for another model call.
	AskLimitSpend AskLimit = "spend"
	// AskLimitSteps is the step cap, max_steps: every model call it allows
	// was made.
	AskLimitSteps AskLimit = "steps"
	// AskLimitWallTime is the wall-time cap, max_wall_secs: the time left
	// ran out, or wouldn't fit another call.
	AskLimitWallTime AskLimit = "wall_time"
	// AskLimitContext is the model's context window: the conversation
	// outgrew it, or the question was too long for the model to begin with.
	AskLimitContext AskLimit = "context"
)

// AskLimitsNamed are every cap a result may name.
var AskLimitsNamed = []AskLimit{AskLimitSpend, AskLimitSteps, AskLimitWallTime, AskLimitContext}

// AskFailure is why a question failed, a failed result's reason. A model
// call's failure is its ModelFailure prefixed model_ (ModelFailure reads it),
// but for unavailable, which is model_failed, and a question too long for
// the model, which ends budget_exhausted instead.
type AskFailure string

const (
	// AskModelFailed is a model call that failed after the agent's retries:
	// the provider was unavailable.
	AskModelFailed AskFailure = "model_failed"
	// AskModelRefused is a model that declined.
	AskModelRefused     AskFailure = "model_refused"
	AskModelAuth        AskFailure = "model_auth"
	AskModelPermission  AskFailure = "model_permission"
	AskModelNotFound    AskFailure = "model_not_found"
	AskModelRateLimited AskFailure = "model_rate_limited"
	AskModelQuota       AskFailure = "model_quota"
	AskModelUnsupported AskFailure = "model_unsupported"
	AskModelTruncated   AskFailure = "model_truncated"
	AskModelMalformed   AskFailure = "model_malformed"
	AskModelTimeout     AskFailure = "model_timeout"
	AskModelChanged     AskFailure = "model_changed"
	AskModelPrivateHost AskFailure = "model_private_host"
	// AskNoAnswer is a model that stopped, reminded, without answer or cannot_answer.
	AskNoAnswer AskFailure = "no_answer"
	// AskLoadUnknown is a graph that holds no such load, or is deleting it.
	AskLoadUnknown AskFailure = "load_unknown"
	// AskLoadMismatch is a load of another version.
	AskLoadMismatch AskFailure = "load_mismatch"
	// AskStoreFailed is a graph that couldn't be read.
	AskStoreFailed AskFailure = "store_failed"
)

// askModelFailures are the reasons that are a model call's failure.
var askModelFailures = map[AskFailure]ModelFailure{
	AskModelFailed: ModelUnavailable, AskModelRefused: ModelRefused, AskModelAuth: ModelAuth, AskModelPermission: ModelPermission,
	AskModelNotFound: ModelNotFound, AskModelRateLimited: ModelRateLimited, AskModelQuota: ModelQuota,
	AskModelUnsupported: ModelUnsupported, AskModelTruncated: ModelTruncated, AskModelMalformed: ModelMalformed,
	AskModelTimeout: ModelTimeout, AskModelChanged: ModelChanged, AskModelPrivateHost: ModelPrivateHost,
}

// AskFailures are every reason a question fails for.
var AskFailures = []AskFailure{
	AskModelFailed, AskModelRefused, AskModelAuth, AskModelPermission, AskModelNotFound, AskModelRateLimited, AskModelQuota,
	AskModelUnsupported, AskModelTruncated, AskModelMalformed, AskModelTimeout, AskModelChanged, AskModelPrivateHost,
	AskNoAnswer, AskLoadUnknown, AskLoadMismatch, AskStoreFailed,
}

// ModelFailure is how the model call failed, when the reason is a model
// call's failure.
func (f AskFailure) ModelFailure() (ModelFailure, bool) {
	m, ok := askModelFailures[f]
	return m, ok
}

// AskResult is how a question ended (schema/ask_result.json). The worker
// keeps the JSON the agent sent as the question's result, for the website to
// render; this is what it checked that JSON holds.
type AskResult struct {
	Status AskStatus
	// Answer and Citations are an answered question's, nil otherwise.
	Answer    *AskAnswer
	Citations []AskCitation
	// Reason and Gap say, in plain text, why a cannot_answer question can't
	// be answered and what the ontology or the data would need.
	Reason string
	Gap    string
	// Kind is a cannot_answer's kind of gap, empty in a result of a
	// contract before 4.7.0.
	Kind GapKind
	// Failure is why a failed question failed.
	Failure AskFailure
	// Limit is the cap that ended a budget_exhausted question;
	// AskLimitUnnamed for one stored before contract 4.41.0, and for every
	// other status.
	Limit AskLimit
	// Queries are the typed queries the agent ran, by their results' evidence.
	Queries []AskQuery
	Usage   Usage
	// Scope is where a question of a version with subgraphs read (contract
	// 4.48.0), nil for a version without them and in a result of an earlier
	// contract. A scope DecodeAskScopeRecord refuses never fails the
	// question: Scope is nil and ScopeErr says why, for the worker to log.
	Scope    *AskScopeRecord
	ScopeErr error
}

// GapKind is what the load lacks that a cannot_answer question needs
// (ask_result.json GapKind).
type GapKind string

const (
	// GapUncovered is a time before what the load records begins.
	GapUncovered GapKind = "uncovered"
	// GapAfterAsOf is a time after the one the question is answered as of:
	// its valid_at, else when it was asked.
	GapAfterAsOf GapKind = "after_as_of"
	// GapUndeclaredRelation and GapUndeclaredProperty are a link or a
	// property the ontology doesn't declare.
	GapUndeclaredRelation GapKind = "undeclared_relation"
	GapUndeclaredProperty GapKind = "undeclared_property"
	// GapAbsent is an entity in no source.
	GapAbsent GapKind = "absent"
	// GapNotOpened is not found in what the question read: it may be in a
	// subgraph it didn't open. Only of a version with subgraphs, asked to
	// route or to read only some (contract 4.48.0); asking again with AskAll
	// reads the rest.
	GapNotOpened GapKind = "not_opened"
)

// GapKinds are every kind of gap, in the schema's order.
var GapKinds = []GapKind{GapUncovered, GapAfterAsOf, GapUndeclaredRelation, GapUndeclaredProperty, GapAbsent, GapNotOpened}

// AskAnswer is an answer: plain text in blocks, with [cN] markers and no
// links, images or HTML, and the query results it shows as tables or charts.
type AskAnswer struct {
	Blocks []AnswerBlock `json:"blocks"`
	// Visuals are at most MaxAskVisuals query results, each of a query of the
	// result with an output and shown once. Nil for an answer that shows
	// none, as every answer of a contract before 3.11.0.
	Visuals []AskVisual `json:"visuals,omitempty"`
}

// VisualKind is how a visual shows its result. It is a hint: the website
// shows a table when the output's shape doesn't suit it.
type VisualKind string

const (
	// VisualAuto leaves the kind to the website, from the output's shape.
	VisualAuto   VisualKind = ""
	VisualTable  VisualKind = "table"
	VisualBar    VisualKind = "bar"
	VisualLine   VisualKind = "line"
	VisualFigure VisualKind = "figure"
)

var visualKinds = []VisualKind{VisualAuto, VisualTable, VisualBar, VisualLine, VisualFigure}

// visualNames name each kind in a thread's history (AnswerText).
var visualNames = map[VisualKind]string{
	VisualAuto: "a table or a chart", VisualTable: "a table", VisualBar: "a bar chart", VisualLine: "a line chart", VisualFigure: "a figure",
}

// AskVisual is a query result an answer shows as a table or a chart. What it
// shows is the output the agent recorded for the query (AskQuery.Output),
// never text the model wrote; the model chose only which result, where, the
// kind and the title.
type AskVisual struct {
	// EvidenceID is the query's result, as AskQuery names it.
	EvidenceID string `json:"evidence_id"`
	// After is the index of the block it follows, from 0; nil puts it after
	// the last block.
	After *uint32    `json:"after,omitempty"`
	Kind  VisualKind `json:"kind,omitempty"`
	// Title is plain text of at most MaxVisualTitleChars characters; empty
	// for none.
	Title string `json:"title,omitempty"`
}

// AnswerBlock is a paragraph or a list: exactly one of Para and List is set.
type AnswerBlock struct {
	Para *string  `json:"para,omitempty"`
	List []string `json:"list,omitempty"`
}

// AskCitation points marker ("c1" for [c1]) at a target the tool result
// recorded as evidence EvidenceID showed.
type AskCitation struct {
	Marker     string         `json:"marker"`
	EvidenceID string         `json:"evidence_id"`
	Target     CitationTarget `json:"target"`
}

// CitationTarget is what a citation points at: exactly one of its fields is set.
type CitationTarget struct {
	Entity    *EntityRef       `json:"entity,omitempty"`
	Fact      *FactTarget      `json:"fact,omitempty"`
	Derived   *DerivedTarget   `json:"derived,omitempty"`
	Row       *RowTarget       `json:"row,omitempty"`
	Quote     *QuoteTarget     `json:"quote,omitempty"`
	Violation *ViolationTarget `json:"violation,omitempty"`
	Result    *ResultTarget    `json:"result,omitempty"`
	Version   *VersionTarget   `json:"version,omitempty"`
}

// FactTarget is a stated fact: a link from its subject to its object.
type FactTarget struct {
	Link    string    `json:"link"`
	Subject EntityRef `json:"subject"`
	Object  EntityRef `json:"object"`
}

// DerivedTarget is a fact the rules derive: `link:<l>`, `relation:<r>`,
// `derived:<d>` or `violation:<c>` over its arguments.
type DerivedTarget struct {
	Pred string      `json:"pred"`
	Args []EntityRef `json:"args"`
}

// RowTarget is a source row, by its source, the mapping that read it and its
// key. A People enrichment row (EnrichmentSourceID) has no key: its key is
// the provider's profile id, which a stored result must not keep.
type RowTarget struct {
	Source  string `json:"source"`
	Mapping string `json:"mapping"`
	RowKey  string `json:"row_key"`
}

// QuoteTarget is a span of a document: a section, from 0, and byte offsets
// Start to End (exclusive) into that section's text.
type QuoteTarget struct {
	DocID   string `json:"doc_id"`
	Section uint32 `json:"section"`
	Start   uint64 `json:"start"`
	End     uint64 `json:"end"`
}

// ViolationTarget is a stored violation record, by its constraint and key.
type ViolationTarget struct {
	Constraint string `json:"constraint"`
	Key        string `json:"key"`
}

// ResultTarget is a whole tool result, such as a query's count.
type ResultTarget struct {
	EvidenceID string `json:"evidence_id"`
}

// VersionTarget is a state the load recorded, as a history showed it: what
// Of was as of the transaction Tx, the load's own opaque id for it, which
// committed At. It names that one state, which the load may no longer hold.
type VersionTarget struct {
	Tx string    `json:"tx"`
	At time.Time `json:"at"`
	Of VersionOf `json:"of"`
}

// VersionOf is what a recorded version is of: exactly one of its fields is
// set. Record is a violation record, open or not.
type VersionOf struct {
	Entity *EntityRef       `json:"entity,omitempty"`
	Prop   *PropTarget      `json:"prop,omitempty"`
	Fact   *FactTarget      `json:"fact,omitempty"`
	Record *ViolationTarget `json:"record,omitempty"`
}

// PropTarget is one of an entity's properties.
type PropTarget struct {
	Entity EntityRef `json:"entity"`
	Prop   string    `json:"prop"`
}

// AskQuery is a typed ontology query the agent ran, as it wrote it with its
// entity ids resolved, by the evidence id of its result, with the output the
// agent recorded for it.
type AskQuery struct {
	EvidenceID string          `json:"evidence_id"`
	Query      json.RawMessage `json:"query"`
	// Output is the query's output as the agent computed it, before it was
	// cut for the model, kept as the agent wrote it: the Read call's query
	// answer by its "kind" (rows, count, group_count, aggregate or
	// grouped_aggregate), at most 200 rows or 100 groups, and an optional
	// "cut" saying what was left out. The outputs of a result are at most
	// 512 KiB together. Nil when none was recorded: in a result of a contract
	// before 3.11.0, or past that bound for a query no visual shows.
	Output json.RawMessage `json:"output,omitempty"`
}

// DecodeAskResult reads a result, refusing a status this contract doesn't
// name, a missing status, usage or queries, and what a status lacks: an
// answer with its blocks and citations, a cannot_answer's reason and gap, a
// failure's known reason, a budget stop's limit when it names one (a result
// stored before contract 4.41.0 names none). It refuses an answer or a limit
// on another status, a limit this contract doesn't name, a block
// that is not exactly a paragraph or a list, a citation without its marker,
// evidence or exactly one whole target (a row with a key, but a People
// enrichment row without one; a version with its transaction, its time and
// exactly one whole thing it is of), a marker cited twice, two queries of
// one evidence, an output DecodeQueryOutput refuses, a visual checkVisuals
// refuses, and a gap's kind on another status or of a kind GapKinds lacks.
// A result of a contract before 3.11.0 reads as one with no outputs and no
// visuals, and one before 4.48.0 as one with no scope. A scope
// DecodeAskScopeRecord refuses is left out (AskResult.ScopeErr), never
// refused: the route is what the website shows of where it read, and the
// answer stands without it.
func DecodeAskResult(data []byte) (AskResult, error) {
	var raw struct {
		Status    *AskStatus      `json:"status"`
		Answer    *AskAnswer      `json:"answer"`
		Citations *[]AskCitation  `json:"citations"`
		Reason    json.RawMessage `json:"reason"`
		Gap       *string         `json:"gap"`
		Limit     json.RawMessage `json:"limit"`
		Queries   *[]AskQuery     `json:"queries"`
		Usage     *Usage          `json:"usage"`
		Kind      *GapKind        `json:"kind"`
		Scope     json.RawMessage `json:"scope"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return AskResult{}, fmt.Errorf("read ask result: %w", err)
	}
	switch {
	case raw.Status == nil:
		return AskResult{}, fmt.Errorf("ask result has no status")
	case raw.Queries == nil || raw.Usage == nil:
		return AskResult{}, fmt.Errorf("ask result has no queries or usage")
	case *raw.Status != AskAnswered && raw.Answer != nil:
		return AskResult{}, fmt.Errorf("ask result is %s with an answer", *raw.Status)
	case *raw.Status != AskBudgetExhausted && !isNull(raw.Limit):
		return AskResult{}, fmt.Errorf("ask result is %s with a limit", *raw.Status)
	case raw.Kind != nil && *raw.Status != AskCannotAnswer:
		return AskResult{}, fmt.Errorf("ask result is %s with a gap's kind", *raw.Status)
	case raw.Kind != nil && !slices.Contains(GapKinds, *raw.Kind):
		return AskResult{}, fmt.Errorf("ask result's gap is of an unknown kind %q", *raw.Kind)
	}
	r := AskResult{Status: *raw.Status, Queries: *raw.Queries, Usage: *raw.Usage}
	if raw.Kind != nil {
		r.Kind = *raw.Kind
	}
	if !isNull(raw.Scope) {
		if scope, err := DecodeAskScopeRecord(raw.Scope); err != nil {
			r.ScopeErr = err
		} else {
			r.Scope = &scope
		}
	}
	switch r.Status {
	case AskAnswered:
		if raw.Answer == nil || len(raw.Answer.Blocks) == 0 || raw.Citations == nil {
			return AskResult{}, fmt.Errorf("ask result is answered with no answer or citations")
		}
		r.Answer, r.Citations = raw.Answer, *raw.Citations
	case AskCannotAnswer:
		if isNull(raw.Reason) || json.Unmarshal(raw.Reason, &r.Reason) != nil || raw.Gap == nil {
			return AskResult{}, fmt.Errorf("ask result is cannot_answer with no reason or gap")
		}
		r.Gap = *raw.Gap
	case AskFailed:
		if json.Unmarshal(raw.Reason, &r.Failure) != nil || !slices.Contains(AskFailures, r.Failure) {
			return AskResult{}, fmt.Errorf("ask result failed with an unknown reason %s", raw.Reason)
		}
	case AskBudgetExhausted:
		if !isNull(raw.Limit) && (json.Unmarshal(raw.Limit, &r.Limit) != nil || !slices.Contains(AskLimitsNamed, r.Limit)) {
			return AskResult{}, fmt.Errorf("ask result is budget_exhausted with an unknown limit %s", raw.Limit)
		}
	default:
		return AskResult{}, fmt.Errorf("unknown ask status %q", r.Status)
	}
	if r.Answer != nil {
		for i, b := range r.Answer.Blocks {
			if (b.Para == nil) == (b.List == nil) {
				return AskResult{}, fmt.Errorf("answer block %d is not exactly a paragraph or a list", i)
			}
		}
	}
	markers := make(map[string]bool, len(r.Citations))
	for _, c := range r.Citations {
		switch {
		case c.Marker == "" || c.EvidenceID == "":
			return AskResult{}, fmt.Errorf("a citation lacks its marker or evidence")
		case markers[c.Marker]:
			return AskResult{}, fmt.Errorf("citation %s is given twice", c.Marker)
		}
		markers[c.Marker] = true
		if err := c.Target.validate(); err != nil {
			return AskResult{}, fmt.Errorf("citation %s: %w", c.Marker, err)
		}
	}
	// outputs says, of each query's evidence, whether its output was recorded.
	outputs := make(map[string]bool, len(r.Queries))
	for i := range r.Queries {
		q := &r.Queries[i]
		if q.EvidenceID == "" || isNull(q.Query) || q.Query[0] != '{' {
			return AskResult{}, fmt.Errorf("a query lacks its evidence or itself")
		}
		if _, twice := outputs[q.EvidenceID]; twice {
			return AskResult{}, fmt.Errorf("two queries are recorded as %s", q.EvidenceID)
		}
		if isNull(q.Output) {
			q.Output = nil
		} else if _, err := DecodeQueryOutput(q.Output); err != nil {
			return AskResult{}, fmt.Errorf("query %s's output: %w", q.EvidenceID, err)
		}
		outputs[q.EvidenceID] = q.Output != nil
	}
	if r.Answer != nil {
		if err := r.Answer.checkVisuals(outputs); err != nil {
			return AskResult{}, err
		}
	}
	return r, nil
}

// checkVisuals checks an answer shows at most MaxAskVisuals results, each
// once, each of a query whose output was recorded (outputs, by evidence id),
// after one of its blocks, of a kind this contract names, titled within
// MaxVisualTitleChars.
func (a AskAnswer) checkVisuals(outputs map[string]bool) error {
	if len(a.Visuals) > MaxAskVisuals {
		return fmt.Errorf("the answer has %d visuals, more than %d", len(a.Visuals), MaxAskVisuals)
	}
	shown := make(map[string]bool, len(a.Visuals))
	for i, v := range a.Visuals {
		recorded, ran := outputs[v.EvidenceID]
		switch {
		case !ran:
			return fmt.Errorf("visual %d shows %q, not a query of the question", i, v.EvidenceID)
		case !recorded:
			return fmt.Errorf("visual %d shows %s, whose output was not recorded", i, v.EvidenceID)
		case shown[v.EvidenceID]:
			return fmt.Errorf("two visuals show %s", v.EvidenceID)
		case v.After != nil && uint64(*v.After) >= uint64(len(a.Blocks)):
			return fmt.Errorf("visual %d follows block %d of %d", i, *v.After, len(a.Blocks))
		case !slices.Contains(visualKinds, v.Kind):
			return fmt.Errorf("visual %d is of an unknown kind %q", i, v.Kind)
		case utf8.RuneCountInString(v.Title) > MaxVisualTitleChars:
			return fmt.Errorf("visual %d's title is over %d characters", i, MaxVisualTitleChars)
		}
		shown[v.EvidenceID] = true
	}
	return nil
}

// QueryOutput is a query's recorded output (AskQuery.Output) as
// DecodeQueryOutput reads it: the Read call's query answer, one of
// RowsOutput, CountOutput, AggregateOutput, GroupCountOutput and
// GroupedAggregateOutput. Cells and group values are kept as the agent
// wrote them, data to show only as text; Cut, when not empty, says what the
// agent left out.
type QueryOutput interface{ queryOutput() }

// RowsOutput is rows, at most 200, and how many distinct rows there are.
type RowsOutput struct {
	Rows  []OutputRow
	Total uint64
	Cut   string
}

// OutputRow is one row: its cells and the edges it went along, as written.
type OutputRow struct {
	Cells []json.RawMessage
	Edges []json.RawMessage
}

// CountOutput is how many distinct entities there are at a position.
type CountOutput struct {
	Count uint64
	Cut   string
}

// AggregateOutput is an aggregate over a position's entities: Value nil for
// a mean, least or greatest of no values; over Values values, Skipped of the
// entities having had no value of a computed measure. The least or greatest
// of a date or datetime property is Time, the time as the agent wrote it (a
// date at its precision, a datetime in RFC 3339 UTC), with Value nil; Time
// is empty for every other aggregate.
type AggregateOutput struct {
	Value   *float64
	Time    string
	Values  uint64
	Skipped uint64
	Cut     string
}

// GroupCountOutput is counts by value, at most 100 groups, of TotalGroups.
type GroupCountOutput struct {
	Groups      []GroupCount
	TotalGroups uint64
	Cut         string
}

// GroupCount is one group's value, as written (null for none), and count.
type GroupCount struct {
	Value json.RawMessage
	Count uint64
}

// GroupedAggregateOutput is an aggregate by value, at most 100 groups, of
// TotalGroups.
type GroupedAggregateOutput struct {
	Groups      []GroupAggregate
	TotalGroups uint64
	Cut         string
}

// GroupAggregate is one group's value, as written (null for none), and its
// aggregate over Values values: Aggregate nil as AggregateOutput's Value,
// and Time, a least or greatest time, as AggregateOutput's.
type GroupAggregate struct {
	Value     json.RawMessage
	Aggregate *float64
	Time      string
	Values    uint64
	Skipped   uint64
}

func (RowsOutput) queryOutput()             {}
func (CountOutput) queryOutput()            {}
func (AggregateOutput) queryOutput()        {}
func (GroupCountOutput) queryOutput()       {}
func (GroupedAggregateOutput) queryOutput() {}

// DecodeQueryOutput reads a recorded output, refusing one that isn't the
// Read call's query answer of a kind this contract names, with the fields
// its kind needs and at most maxOutputRows rows or maxOutputGroups groups,
// or whose cut, if any, isn't text.
func DecodeQueryOutput(raw json.RawMessage) (QueryOutput, error) {
	type queryAnswer struct {
		Kind string `json:"kind"`
		Rows *[]struct {
			Cells *[]json.RawMessage `json:"cells"`
			Edges *[]json.RawMessage `json:"edges"`
		} `json:"rows"`
		Groups *[]struct {
			Value     json.RawMessage `json:"value"`
			Count     *uint64         `json:"count"`
			Aggregate json.RawMessage `json:"aggregate"`
			Values    *uint64         `json:"values"`
			Skipped   uint64          `json:"skipped"`
		} `json:"groups"`
		Total       *uint64         `json:"total"`
		Count       *uint64         `json:"count"`
		TotalGroups *uint64         `json:"total_groups"`
		Value       json.RawMessage `json:"value"`
		Values      *uint64         `json:"values"`
		Skipped     uint64          `json:"skipped"`
		Cut         string          `json:"cut"`
	}
	var o queryAnswer
	if err := json.Unmarshal(raw, &o); err != nil {
		return nil, err
	}
	// aggregate is a field that is there, a number, null or a time (a
	// string not empty), the only things an aggregate's value is.
	aggregate := func(raw json.RawMessage) (*float64, string, bool) {
		var n *float64
		if len(raw) > 0 && json.Unmarshal(raw, &n) == nil {
			return n, "", true
		}
		var at string
		return nil, at, json.Unmarshal(raw, &at) == nil && at != ""
	}
	switch o.Kind {
	case "rows":
		if o.Rows == nil || o.Total == nil || len(*o.Rows) > maxOutputRows {
			return nil, fmt.Errorf("rows are not at most %d rows and their total", maxOutputRows)
		}
		out := RowsOutput{Rows: make([]OutputRow, 0, len(*o.Rows)), Total: *o.Total, Cut: o.Cut}
		for i, row := range *o.Rows {
			if row.Cells == nil || row.Edges == nil {
				return nil, fmt.Errorf("row %d lacks its cells or edges", i)
			}
			out.Rows = append(out.Rows, OutputRow{Cells: *row.Cells, Edges: *row.Edges})
		}
		return out, nil
	case "count":
		if o.Count == nil {
			return nil, errors.New("a count lacks its count")
		}
		return CountOutput{Count: *o.Count, Cut: o.Cut}, nil
	case "aggregate":
		value, at, ok := aggregate(o.Value)
		if !ok || o.Values == nil {
			return nil, errors.New("an aggregate lacks its value or values")
		}
		return AggregateOutput{Value: value, Time: at, Values: *o.Values, Skipped: o.Skipped, Cut: o.Cut}, nil
	case "group_count", "grouped_aggregate":
		if o.Groups == nil || o.TotalGroups == nil || len(*o.Groups) > maxOutputGroups {
			return nil, fmt.Errorf("%s is not at most %d groups and their total", o.Kind, maxOutputGroups)
		}
		counts := GroupCountOutput{Groups: make([]GroupCount, 0, len(*o.Groups)), TotalGroups: *o.TotalGroups, Cut: o.Cut}
		aggregates := GroupedAggregateOutput{Groups: make([]GroupAggregate, 0, len(*o.Groups)), TotalGroups: *o.TotalGroups, Cut: o.Cut}
		for i, g := range *o.Groups {
			value, at, isAggregate := aggregate(g.Aggregate)
			whole := len(g.Value) > 0 && g.Count != nil
			if o.Kind == "grouped_aggregate" {
				whole = len(g.Value) > 0 && isAggregate && g.Values != nil
			}
			if !whole {
				return nil, fmt.Errorf("%s group %d is not whole", o.Kind, i)
			}
			if o.Kind == "group_count" {
				counts.Groups = append(counts.Groups, GroupCount{Value: g.Value, Count: *g.Count})
			} else {
				aggregates.Groups = append(aggregates.Groups, GroupAggregate{Value: g.Value, Aggregate: value, Time: at, Values: *g.Values, Skipped: g.Skipped})
			}
		}
		if o.Kind == "group_count" {
			return counts, nil
		}
		return aggregates, nil
	}
	return nil, fmt.Errorf("unknown kind %q", o.Kind)
}

// validate checks exactly one target is set, and that it is whole: a
// version is whole with its transaction, its time and exactly one whole
// thing it is of.
func (t CitationTarget) validate() error {
	set, whole := 0, true
	if t.Entity != nil {
		set, whole = set+1, t.Entity.whole()
	}
	if t.Fact != nil {
		set, whole = set+1, t.Fact.whole()
	}
	if t.Derived != nil {
		set, whole = set+1, t.Derived.Pred != "" && t.Derived.Args != nil
		for _, a := range t.Derived.Args {
			whole = whole && a.whole()
		}
	}
	if t.Row != nil {
		set, whole = set+1, t.Row.Source != "" && t.Row.Mapping != "" && (t.Row.RowKey == "") == (t.Row.Source == EnrichmentSourceID)
	}
	if t.Quote != nil {
		set, whole = set+1, t.Quote.DocID != "" && t.Quote.Start <= t.Quote.End
	}
	if t.Violation != nil {
		set, whole = set+1, t.Violation.whole()
	}
	if t.Result != nil {
		set, whole = set+1, t.Result.EvidenceID != ""
	}
	if t.Version != nil {
		set, whole = set+1, t.Version.Tx != "" && !t.Version.At.IsZero() && t.Version.Of.whole()
	}
	switch {
	case set != 1:
		return fmt.Errorf("it has %d targets, not one", set)
	case !whole:
		return fmt.Errorf("its target is not whole")
	}
	return nil
}

func (f FactTarget) whole() bool { return f.Link != "" && f.Subject.whole() && f.Object.whole() }

func (v ViolationTarget) whole() bool { return v.Constraint != "" && v.Key != "" }

// whole reports exactly one of what a version can be of is set, and whole.
func (o VersionOf) whole() bool {
	set, whole := 0, true
	if o.Entity != nil {
		set, whole = set+1, o.Entity.whole()
	}
	if o.Prop != nil {
		set, whole = set+1, o.Prop.Entity.whole() && o.Prop.Prop != ""
	}
	if o.Fact != nil {
		set, whole = set+1, o.Fact.whole()
	}
	if o.Record != nil {
		set, whole = set+1, o.Record.whole()
	}
	return set == 1 && whole
}

// isNull reports a JSON value that is absent or null.
func isNull(raw json.RawMessage) bool { return len(raw) == 0 || string(raw) == "null" }

// AnswerText is a stored result's answer as plain text: its paragraphs, and
// its lists' items one a line, blocks a blank line apart. Citation markers
// stay. Each visual is a line after the block it follows, saying what it
// showed and the query it showed the result of (cut past
// maxHistoryQueryChars), so a later question can refer to its rows and the
// agent can read them again; the outputs themselves are left out. It is
// empty for a result with no answer, or one that isn't a result.
func AnswerText(result json.RawMessage) string {
	r, err := DecodeAskResult(result)
	if err != nil || r.Answer == nil {
		return ""
	}
	queries := make(map[string]json.RawMessage, len(r.Queries))
	for _, q := range r.Queries {
		queries[q.EvidenceID] = q.Query
	}
	// shown are the visuals' lines by the block they follow.
	shown := make(map[int][]string, len(r.Answer.Visuals))
	for _, v := range r.Answer.Visuals {
		after := len(r.Answer.Blocks) - 1
		if v.After != nil {
			after = int(*v.After)
		}
		var query bytes.Buffer
		_ = json.Compact(&query, queries[v.EvidenceID]) // decoded as JSON, so it compacts
		text := query.String()
		if runes := []rune(text); len(runes) > maxHistoryQueryChars {
			text = string(runes[:maxHistoryQueryChars]) + "…"
		}
		title := ""
		if v.Title != "" {
			title = fmt.Sprintf(" titled %q,", v.Title)
		}
		shown[after] = append(shown[after], fmt.Sprintf("[Shown here, not in the text: %s%s of the result of the query %s]",
			visualNames[v.Kind], title, text))
	}
	blocks := make([]string, 0, len(r.Answer.Blocks)+len(r.Answer.Visuals))
	for i, b := range r.Answer.Blocks {
		switch {
		case b.Para != nil:
			blocks = append(blocks, *b.Para)
		default:
			blocks = append(blocks, "- "+strings.Join(b.List, "\n- "))
		}
		blocks = append(blocks, shown[i]...)
	}
	return strings.Join(blocks, "\n\n")
}

// VisualOutputs are the outputs a stored result's visuals show, by evidence id,
// as stored: what a view draws its charts and tables from beside the result
// WithoutOutputs leaves (ExampleVisualOutputs). A visual whose query recorded
// no output, a result without visuals, and anything that isn't a result have
// none (nil).
func VisualOutputs(result json.RawMessage) map[string]json.RawMessage {
	var doc struct {
		Answer struct {
			Visuals []struct {
				EvidenceID string `json:"evidence_id"`
			} `json:"visuals"`
		} `json:"answer"`
		Queries []struct {
			EvidenceID string          `json:"evidence_id"`
			Output     json.RawMessage `json:"output"`
		} `json:"queries"`
	}
	if json.Unmarshal(result, &doc) != nil {
		return nil
	}
	shown := make(map[string]bool, len(doc.Answer.Visuals))
	for _, v := range doc.Answer.Visuals {
		shown[v.EvidenceID] = true
	}
	outputs := map[string]json.RawMessage{}
	for _, q := range doc.Queries {
		if shown[q.EvidenceID] && len(q.Output) > 0 && string(q.Output) != "null" {
			outputs[q.EvidenceID] = q.Output
		}
	}
	if len(outputs) == 0 {
		return nil
	}
	return outputs
}

// WithoutOutputs is a stored result with its queries' outputs left out, for a
// list of questions: an output is up to 512 KiB of rows, and a list page holds
// many answers. The rest is kept, visuals too: a listed answer's visuals name
// outputs it leaves out, which the question itself carries. Only a result
// that had an output is written again, its keys perhaps in another order and
// its text as it was (no HTML escapes); one with none, or anything that isn't
// a result, comes back as it is.
func WithoutOutputs(result json.RawMessage) json.RawMessage {
	var doc map[string]json.RawMessage
	var queries []map[string]json.RawMessage
	if json.Unmarshal(result, &doc) != nil || json.Unmarshal(doc["queries"], &queries) != nil {
		return result
	}
	cut := false
	for _, q := range queries {
		_, had := q["output"]
		cut = cut || had
		delete(q, "output")
	}
	if !cut {
		return result
	}
	marshal := func(v any) ([]byte, error) {
		var b bytes.Buffer
		e := json.NewEncoder(&b)
		e.SetEscapeHTML(false)
		err := e.Encode(v)
		return bytes.TrimSuffix(b.Bytes(), []byte("\n")), err
	}
	var err error
	if doc["queries"], err = marshal(queries); err != nil {
		return result
	}
	out, err := marshal(doc)
	if err != nil {
		return result
	}
	return out
}
