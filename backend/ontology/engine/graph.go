package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/document"
	"github.com/helixdb/helix-foundry/backend/data/transcript"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// graph.go is the agent's graph-build contract (schema/ingest_*.json,
// schema/extract_*.json and schema/delete_load_*.json): the requests the
// foundry-graph-worker builds, and a reading of the events and results that
// keeps the agent's reports as it wrote them.
//
// Every node and edge a load writes carries its id as foundry_load, so loads
// of different versions sit side by side in one database: Ingest creates a
// load, Extract adds documents to it, and DeleteLoad removes it.

// HelixTarget is where Ingest and Extract write: the job's graph proxy, which
// holds the database's credentials so the agent never does.
type HelixTarget struct {
	URL   string `json:"url"`
	Token string `json:"token"`
	// MaxRequestBytes is the largest body the proxy forwards; the agent
	// refuses a larger write before sending it.
	MaxRequestBytes uint64 `json:"max_request_bytes"`
	TimeoutSecs     uint64 `json:"timeout_secs"`
}

// IngestRequest creates a load in a database and fills it from the tables
// through a version's mappings (schema/ingest_request.json).
type IngestRequest struct {
	// RequestID is the idempotency key; every attempt of a job sends its id.
	RequestID string `json:"request_id"`
	// Database names the database to the agent, which writes one at a time
	// to each; Foundry sends the tenant id.
	Database string `json:"database"`
	// Load is the load created: the load job's id, which every attempt, and
	// every later job of the load, sends.
	Load         string `json:"load"`
	OntologyTOML string `json:"ontology_toml"`
	// OntologyVersion is what the graph records in place of the TOML's own:
	// foundry-v<version number>.
	OntologyVersion model.LoadLabel `json:"ontology_version"`
	Helix           HelixTarget     `json:"helix"`
	DryRun          bool            `json:"dry_run"`
	MappingsTOML    string          `json:"mappings_toml"`
	// Sources are the tables the mappings read, as the generation named them.
	Sources   []Source `json:"sources"`
	ChunkRows uint64   `json:"chunk_rows"`
	// Reload is how a load that already exists is treated: ReloadDiff brings
	// it up to Sources in place, writing only what changed, and ReloadRemap
	// moves it to OntologyVersion first. Nil (left out) refuses one.
	Reload Reload `json:"reload,omitempty"`
}

// Reload is what Ingest does with a load the database already holds:
// ReloadDiff or ReloadRemap, the only types that implement it.
type Reload interface {
	json.Marshaler
	reload()
}

// ReloadDiff diffs each stream against what the load holds by row key and
// row hash: unchanged streams are skipped, changed rows retracted and
// written again, and removed rows retracted with what they alone supported.
type ReloadDiff struct{}

// ReloadRemap moves a split load in place from the version its marker
// records (From, with that version's files) to the request's, reloading
// only Subgraphs, then diffs it as ReloadDiff does (contract 4.50.0). The
// engine judges first whether the change stays inside Subgraphs and destroys
// nothing (IngestNotConfined otherwise), then moves the marker and says so
// (MarkerMovedEvent) before it writes anything else. From may be the
// request's own version on a retry after the move.
type ReloadRemap struct {
	From             model.LoadLabel
	FromOntologyTOML string
	FromMappingsTOML string
	// Subgraphs are 1 to model.MaxSubgraphs distinct names the request's
	// ontology declares.
	Subgraphs []string
}

func (ReloadDiff) reload()  {}
func (ReloadRemap) reload() {}

// MarshalJSON writes "diff".
func (ReloadDiff) MarshalJSON() ([]byte, error) { return []byte(`"diff"`), nil }

// MarshalJSON writes {"remap": {...}}, refusing a selection the engine
// refuses: none, more than model.MaxSubgraphs, or a name twice.
func (r ReloadRemap) MarshalJSON() ([]byte, error) {
	if len(r.Subgraphs) == 0 || len(r.Subgraphs) > model.MaxSubgraphs {
		return nil, fmt.Errorf("a remap reloads 1 to %d subgraphs, not %d", model.MaxSubgraphs, len(r.Subgraphs))
	}
	sorted := slices.Clone(r.Subgraphs)
	slices.Sort(sorted)
	if len(slices.Compact(sorted)) != len(r.Subgraphs) {
		return nil, errors.New("a remap names a subgraph twice")
	}
	type remap struct {
		FromVersion      model.LoadLabel `json:"from_version"`
		FromOntologyTOML string          `json:"from_ontology_toml"`
		FromMappingsTOML string          `json:"from_mappings_toml"`
		Subgraphs        []string        `json:"subgraphs"`
	}
	return json.Marshal(struct {
		Remap remap `json:"remap"`
	}{remap{r.From, r.FromOntologyTOML, r.FromMappingsTOML, sorted}})
}

// MarkerMovedEvent is an Ingest's "marker_moved" event (contract 4.50.0): a
// remap moved the load's marker from FromVersion to ToVersion, the
// request's, before it wrote anything else, or found it there (Already, a
// retry's). ReextractRoutes are the routes whose documents the caller sends
// to Extract again, in either version (a route added, changed or removed, or
// one that writes a changed item); SweptTypes the types whose rule breaks
// the run sweeps again. The engine goes on without waiting for the caller.
type MarkerMovedEvent struct {
	FromVersion     model.LoadLabel `json:"from_version"`
	ToVersion       model.LoadLabel `json:"to_version"`
	Already         bool            `json:"already"`
	ReextractRoutes []string        `json:"reextract_routes"`
	SweptTypes      []string        `json:"swept_types"`
}

// DecodeMarkerMovedEvent reads a "marker_moved" event, refusing one that
// lacks a field the contract requires.
func DecodeMarkerMovedEvent(data []byte) (MarkerMovedEvent, error) {
	var raw struct {
		Event           string           `json:"event"`
		FromVersion     *model.LoadLabel `json:"from_version"`
		ToVersion       *model.LoadLabel `json:"to_version"`
		Already         *bool            `json:"already"`
		ReextractRoutes *[]string        `json:"reextract_routes"`
		SweptTypes      *[]string        `json:"swept_types"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return MarkerMovedEvent{}, fmt.Errorf("read marker_moved event: %w", err)
	}
	if raw.Event != "marker_moved" || raw.FromVersion == nil || raw.ToVersion == nil || raw.Already == nil ||
		raw.ReextractRoutes == nil || raw.SweptTypes == nil {
		return MarkerMovedEvent{}, errors.New("a marker_moved event lacks what the contract requires")
	}
	return MarkerMovedEvent{
		FromVersion: *raw.FromVersion, ToVersion: *raw.ToVersion, Already: *raw.Already,
		ReextractRoutes: *raw.ReextractRoutes, SweptTypes: *raw.SweptTypes,
	}, nil
}

// MediaType is how a document's text is written, for Extract.
type MediaType string

const (
	MediaMarkdown  MediaType = "markdown"
	MediaPlainText MediaType = "plain_text"
)

// StageText is a document's text as the agent reads it: the media type it is
// sent as, the extension of the file it is staged in, and its text, given
// what model.FoundryDocument.TextKey holds. Markdown and MDX are markdown,
// MDX with its code blanked to the same length (document.BlankMDX), so its
// sections and marks fall on the original's bytes; plain text, and the text
// a PDF's read stored (its pages split by form feeds), are plain_text, as is
// a WebVTT transcript, as its turns (transcript.Text): its sections and
// marks fall on those, which the load stores. The engine has no PDF or
// WebVTT type and needs none. False for a type that is not read as text.
func StageText(mediaType model.FoundryMediaType, text []byte) (MediaType, string, []byte, bool) {
	switch mediaType {
	case model.FoundryMediaMarkdown:
		return MediaMarkdown, ".md", text, true
	case model.FoundryMediaMDX:
		return MediaMarkdown, ".md", document.BlankMDX(text), true
	case model.FoundryMediaPlainText, model.FoundryMediaPDF:
		return MediaPlainText, ".txt", text, true
	case model.FoundryMediaVTT:
		return MediaPlainText, ".txt", transcript.Text(text), true
	}
	return "", "", nil, false
}

// ExtractDocument is one document to extract, as a local file.
type ExtractDocument struct {
	// DocID is the Foundry document id, which the graph records it by.
	DocID string `json:"doc_id"`
	// Set is the id of its document set: the routes of the request's
	// mappings that name it, or "all", are its scope. A document no route
	// names is stored with its sections and makes no model call
	// (OutcomeOutOfScope).
	Set string `json:"set"`
	// URI is where the original is kept; the agent records it and never reads it.
	URI       string    `json:"uri"`
	Path      string    `json:"path"`
	MediaType MediaType `json:"media_type"`
	// Artifacts are every saved model output of earlier runs of the
	// document, as local files. The agent replays each model call whose
	// request it finds in any of them and pays only for the rest, so a route
	// edit re-pays only the calls it changes. Never nil.
	Artifacts []string `json:"artifacts"`
	// Fill are links of the request's AskedApart to fill a document the load
	// holds with (contract 4.33.0): its saved work replays with them asked
	// apart, and what they state is written as a later transaction of the
	// document. A "filled" event says what came of it (FilledEvent).
	Fill []string `json:"fill,omitempty"`
	// FillSpellings are the spellings of the suggestion whose reviews the
	// fill takes (its finding's): a review of another relationship in the
	// same words stays. Sent with Fill, and only with it.
	FillSpellings []string `json:"fill_spellings,omitempty"`
}

// ExtractLimits are the hard caps on one Extract.
type ExtractLimits struct {
	MaxUSD            float64 `json:"max_usd"`
	DocumentsInFlight uint64  `json:"documents_in_flight"`
	MaxTextBytes      uint64  `json:"max_text_bytes"`
}

// ExtractRequest extracts documents into a load Ingest created
// (schema/extract_request.json).
type ExtractRequest struct {
	RequestID string `json:"request_id"`
	Database  string `json:"database"`
	// Load is the load written to. Ingest must have created it with
	// OntologyVersion and it must not be being deleted, or nothing is written.
	Load            string          `json:"load"`
	OntologyTOML    string          `json:"ontology_toml"`
	OntologyVersion model.LoadLabel `json:"ontology_version"`
	// MappingsTOML is the version's mappings, whose [extractions.*] routes
	// scope each document by its set.
	MappingsTOML string            `json:"mappings_toml"`
	Helix        HelixTarget       `json:"helix"`
	DryRun       bool              `json:"dry_run"`
	Documents    []ExtractDocument `json:"documents"`
	Limits       ExtractLimits     `json:"limits"`
	// Decisions are ontology-wide overrides for this request: at most
	// 10,000 of each kind and 50,000 in all (model.FoundryExtractKindDecisionsMax).
	Decisions []ExtractDecision `json:"decisions,omitempty"`
	// Models are the extraction's models, resolved for the workspace; the
	// key goes in the call's metadata.
	Models ExtractModels `json:"models"`
	// Remove are documents to take out of the load before Documents are
	// extracted; one the load doesn't hold is nothing to remove.
	Remove []string `json:"remove,omitempty"`
	// Fold moves the load in place from the version its marker records to
	// OntologyVersion first, when the change only adds (contract 4.33.0): it
	// takes no Documents and no Remove, and a "fold" event says what came of
	// it (FoldEvent).
	Fold *ExtractFold `json:"fold,omitempty"`
	// AskedApart are the links a load gained by moves in place along its
	// version's chain (FoundryAskedApart): every other call leaves them out,
	// so the documents loaded before replay, and new text is asked them in a
	// pass of their own (contract 4.33.0).
	AskedApart []string `json:"asked_apart,omitempty"`
}

// ExtractFold is the version a load moves from in place (ExtractRequest.Fold).
type ExtractFold struct {
	FromVersion      model.LoadLabel `json:"from_version"`
	FromOntologyTOML string          `json:"from_ontology_toml"`
	FromMappingsTOML string          `json:"from_mappings_toml"`
}

// FoldEvent is an Extract's "fold" event: what came of moving the load in
// place. Outcome.Kind is moved (LinksAdded), not_additive (Why) or
// marker_elsewhere (Version, the version the load's marker records).
type FoldEvent struct {
	Outcome struct {
		Kind       string                 `json:"kind"`
		LinksAdded []string               `json:"links_added"`
		Why        []model.FoundryFoldWhy `json:"why"`
		Version    string                 `json:"version"`
	} `json:"outcome"`
}

// FilledEvent is an Extract's "filled" event, just before the document's
// "document" event (contract 4.33.0): what came of filling it with links its
// commit wasn't asked. Facts, Held and ReviewsTaken are what the document
// states of them, the same however often it is sent, so a caller counts them
// once per owed document: a fill sent again after its transaction landed (a
// retry whose first answer was lost) is "landed" (contract 4.35.0), writes
// nothing, and carries the reviews that transaction took. A document with no
// such event needed a call the budget refused, or its run stopped before its
// fill: it stays owed.
type FilledEvent struct {
	DocID   string   `json:"doc_id"`
	Links   []string `json:"links"`
	Outcome struct {
		Kind   string `json:"kind"`
		Reason string `json:"reason"`
	} `json:"outcome"`
	Facts        int64 `json:"facts"`
	Held         int64 `json:"held"`
	ReviewsTaken int64 `json:"reviews_taken"`
}

// The kinds of FilledEvent's outcome, and its refusal reasons.
const (
	FillWritten     = "written"
	FillLanded      = "landed"
	FillNothing     = "nothing"
	FillNative      = "native"
	FillRefused     = "refused"
	FillNotReplayed = "not_replayed"
)

// DecodeFilledEvent reads a "filled" event, refusing one with no document
// or an outcome it doesn't know.
func DecodeFilledEvent(data []byte) (FilledEvent, error) {
	var e FilledEvent
	if err := json.Unmarshal(data, &e); err != nil {
		return e, fmt.Errorf("read filled event: %w", err)
	}
	switch {
	case e.DocID == "":
		return e, errors.New("a filled event names no document")
	case e.Outcome.Kind == FillRefused && e.Outcome.Reason == "":
		return e, errors.New("a refused fill gives no reason")
	case !slices.Contains([]string{FillWritten, FillLanded, FillNothing, FillNative, FillRefused}, e.Outcome.Kind):
		return e, fmt.Errorf("a filled event has outcome %q", e.Outcome.Kind)
	case e.Facts < 0 || e.Held < 0 || e.ReviewsTaken < 0:
		return e, errors.New("a filled event counts less than nothing")
	}
	return e, nil
}

// The kinds of FoldEvent's outcome.
const (
	FoldMoved           = "moved"
	FoldNotAdditive     = "not_additive"
	FoldMarkerElsewhere = "marker_elsewhere"
)

// AliasDecision is the wire kind of an alias (contract 4.22.0): a name of a
// type that a person linked to an entity, by a resolve decision of one
// document, carried to every document of the load. The worker derives one
// from each such resolve as it sends an Extract; no store keeps one, and
// model.FoundryReviewDecision.Validate refuses the kind, so none can be.
const AliasDecision model.FoundryReviewDecisionKind = "alias"

// ExtractDecision is one settled review, internally tagged by kind.
// Resolve's entity_key is explicitly null for "not in data"; prop's value
// preserves its JSON scalar, including null. A release names one review, by
// its document, claim and place, and nothing else. Every decision names itself by its id and when it
// was settled, which the contract takes both or neither of: the version of a
// value a prop decision overwrites keeps them. Who decided never leaves the
// BFF.
type ExtractDecision struct {
	Kind      model.FoundryReviewDecisionKind `json:"kind"`
	Type      string                          `json:"type"`
	DocID     string                          `json:"doc_id,omitempty"`
	NormName  string                          `json:"norm_name,omitempty"`
	EntityKey *string                         `json:"entity_key"`
	Prop      string                          `json:"prop,omitempty"`
	Value     json.RawMessage                 `json:"value,omitempty"`
	ClaimKey  string                          `json:"claim_key,omitempty"`
	Section   uint32                          `json:"section,omitempty"`
	Start     uint32                          `json:"start,omitempty"`
	End       uint32                          `json:"end,omitempty"`
	// StatementHash binds a release to what the person read.
	StatementHash string    `json:"statement_hash,omitempty"`
	DecisionID    string    `json:"decision_id"`
	DecidedAt     time.Time `json:"decided_at"`
}

// MarshalJSON writes a release, or a withdraw (contract 4.16.0: the release
// as it was sent, with kind withdraw), and an alias, without the fields it
// refuses: the engine reads a decision strictly, and a resolve's entity_key
// is written even when null.
func (d ExtractDecision) MarshalJSON() ([]byte, error) {
	if d.Kind == AliasDecision {
		return json.Marshal(struct {
			Kind       model.FoundryReviewDecisionKind `json:"kind"`
			Type       string                          `json:"type"`
			NormName   string                          `json:"norm_name"`
			EntityKey  *string                         `json:"entity_key"`
			DecisionID string                          `json:"decision_id"`
			DecidedAt  time.Time                       `json:"decided_at"`
		}{d.Kind, d.Type, d.NormName, d.EntityKey, d.DecisionID, d.DecidedAt})
	}
	if d.Kind == model.FoundryReviewRelease || d.Kind == model.FoundryReviewWithdraw {
		return json.Marshal(struct {
			Kind       model.FoundryReviewDecisionKind `json:"kind"`
			DocID      string                          `json:"doc_id"`
			ClaimKey   string                          `json:"claim_key"`
			Section    uint32                          `json:"section"`
			Start      uint32                          `json:"start"`
			End        uint32                          `json:"end"`
			Hash       string                          `json:"statement_hash"`
			DecisionID string                          `json:"decision_id"`
			DecidedAt  time.Time                       `json:"decided_at"`
		}{d.Kind, d.DocID, d.ClaimKey, d.Section, d.Start, d.End, d.StatementHash, d.DecisionID, d.DecidedAt})
	}
	type plain ExtractDecision
	return json.Marshal(plain(d))
}

// IngestStatus is how an Ingest ended.
type IngestStatus string

const (
	IngestDone IngestStatus = "done"
	// IngestLoadMismatch is a load the database holds from another version.
	IngestLoadMismatch IngestStatus = "load_mismatch"
	// IngestLoadUnknown is a load being deleted.
	IngestLoadUnknown IngestStatus = "load_unknown"
	// IngestIndexesPending is an index still building over data the database
	// already held; a retry goes on once it is built.
	IngestIndexesPending    IngestStatus = "indexes_pending"
	IngestSourcesChanged    IngestStatus = "sources_changed"
	IngestInvalidMappings   IngestStatus = "invalid_mappings"
	IngestSourceUnavailable IngestStatus = "source_unavailable"
	IngestOutcomeUnknown    IngestStatus = "outcome_unknown"
	IngestCancelled         IngestStatus = "cancelled"
	IngestStoreFailed       IngestStatus = "store_failed"
	// IngestDiffUnsupported is a ReloadDiff the agent can't apply in place;
	// nothing was written, and a full load gives the same graph.
	IngestDiffUnsupported IngestStatus = "diff_unsupported"
	// IngestPositionMismatch is a changes source whose from_seq isn't where
	// the load holds its stream; nothing was written for those streams.
	IngestPositionMismatch IngestStatus = "position_mismatch"
	// IngestNotConfined is a ReloadRemap whose change reaches past its
	// subgraphs, or destroys what the load holds (contract 4.50.0): nothing
	// was read or written, and Unconfined says why.
	IngestNotConfined IngestStatus = "not_confined"
)

// UnconfinedKind is what keeps a remap's change from staying inside its
// subgraphs (contract 4.50.0's UnconfinedKind).
type UnconfinedKind string

const (
	// UnconfinedOutsideSelection is a subgraph the remap didn't select that
	// the change reaches: selected too, the remap may confine.
	UnconfinedOutsideSelection UnconfinedKind = "outside_selection"
	UnconfinedTypeRemoved      UnconfinedKind = "type_removed"
	UnconfinedLinkRemoved      UnconfinedKind = "link_removed"
	UnconfinedKeyChanged       UnconfinedKind = "key_changed"
	UnconfinedNamesChanged     UnconfinedKind = "names_changed"
	UnconfinedIdentifiers      UnconfinedKind = "identifiers_changed"
	UnconfinedPropRemoved      UnconfinedKind = "prop_removed"
	UnconfinedPropRetyped      UnconfinedKind = "prop_retyped"
	UnconfinedLinkEnds         UnconfinedKind = "link_ends_changed"
	UnconfinedUses             UnconfinedKind = "uses_changed"
	UnconfinedExports          UnconfinedKind = "exports_changed"
	UnconfinedSubgraphAdded    UnconfinedKind = "subgraph_added"
	UnconfinedSubgraphRemoved  UnconfinedKind = "subgraph_removed"
	UnconfinedEnrichment       UnconfinedKind = "enrichment"
	UnconfinedMappingHeader    UnconfinedKind = "mapping_header"
	UnconfinedOther            UnconfinedKind = "other"
)

// unconfinedKinds are every kind the contract names.
var unconfinedKinds = []UnconfinedKind{
	UnconfinedOutsideSelection, UnconfinedTypeRemoved, UnconfinedLinkRemoved, UnconfinedKeyChanged, UnconfinedNamesChanged,
	UnconfinedIdentifiers, UnconfinedPropRemoved, UnconfinedPropRetyped, UnconfinedLinkEnds, UnconfinedUses, UnconfinedExports,
	UnconfinedSubgraphAdded, UnconfinedSubgraphRemoved, UnconfinedEnrichment, UnconfinedMappingHeader, UnconfinedOther,
}

// Unconfined is one reason a remap needs a full load: its kind, the item as a
// dotted path of its table ("types.Invoice.props.amount_usd"), and the
// subgraph it is homed in, nil for an item homed in none.
type Unconfined struct {
	Kind     UnconfinedKind `json:"kind"`
	Item     string         `json:"item"`
	Subgraph *string        `json:"subgraph"`
}

// Settled is what a ReloadDiff or ReloadRemap did beyond the rows that
// changed (contract 4.50.0): rows staged again for what changed around them
// over its rounds, facts and entities left without evidence and deleted,
// and Unsettled, rows still waiting when settling ran out of rounds, which
// the next apply or a new load states. Zeros for a load, and for a result
// before 4.50.0.
type Settled struct {
	Restaged        uint64 `json:"restaged"`
	Rounds          uint64 `json:"rounds"`
	FactsDeleted    uint64 `json:"facts_deleted"`
	EntitiesDeleted uint64 `json:"entities_deleted"`
	Unsettled       uint64 `json:"unsettled"`
}

// AppliedStream is what a ReloadDiff did to one stream the request named:
// zero counts for a stream it skipped as unchanged.
type AppliedStream struct {
	Stream    string `json:"stream"`
	Snapshot  string `json:"snapshot"`
	ChangeSeq *int64 `json:"change_seq"`
	Added     uint64 `json:"added"`
	Changed   uint64 `json:"changed"`
	Removed   uint64 `json:"removed"`
}

// StoredPosition is where the load holds a stream a changes source didn't start from.
type StoredPosition struct {
	Stream          string `json:"stream"`
	StoredChangeSeq *int64 `json:"stored_change_seq"`
}

// SourceChange is a stream the database holds from another snapshot or
// mapping version than the request asks for.
type SourceChange struct {
	Stream        string `json:"stream"`
	Stored        string `json:"stored"`
	StoredVersion string `json:"stored_version"`
	Snapshot      string `json:"snapshot"`
	Version       string `json:"version"`
}

// IngestResult is how an Ingest ended (schema/ingest_result.json). Which
// fields are set follows Status: Report for done and cancelled, with Applied
// and Settled for a done ReloadDiff or ReloadRemap; Unconfined for
// not_confined; StoredVersion for load_mismatch, Label for
// indexes_pending, Streams for sources_changed, Errors for invalid_mappings,
// Source for source_unavailable, Mapping, Pass, Chunk and Error for
// outcome_unknown, Error for store_failed, Reason and Unsupported for
// diff_unsupported, and Positions for position_mismatch.
type IngestResult struct {
	Status        IngestStatus
	Report        json.RawMessage
	Applied       []AppliedStream
	StoredVersion string
	Label         string
	Streams       []SourceChange
	Errors        []string
	Source        string
	Mapping       string
	Pass          string
	Chunk         uint32
	Error         string
	Reason        string
	Unsupported   []string
	Positions     []StoredPosition
	Settled       Settled
	Unconfined    []Unconfined
}

// DecodeIngestResult reads a result, refusing one whose status this contract
// doesn't name or that lacks what its status needs.
func DecodeIngestResult(data []byte) (IngestResult, error) {
	var raw struct {
		Status        IngestStatus    `json:"status"`
		Report        json.RawMessage `json:"report"`
		Applied       []AppliedStream `json:"applied"`
		StoredVersion *string         `json:"stored_version"`
		Label         *string         `json:"label"`
		// Streams' shape follows the status: sources_changed's changes,
		// diff_unsupported's names, position_mismatch's positions.
		Streams json.RawMessage `json:"streams"`
		Reason  *string         `json:"reason"`
		Errors  *[]string       `json:"errors"`
		Source  *string         `json:"source"`
		Mapping *string         `json:"mapping"`
		Pass    *string         `json:"pass"`
		Chunk   *uint32         `json:"chunk"`
		Error   *string         `json:"error"`
		Settled *Settled        `json:"settled"`
		Why     *[]Unconfined   `json:"why"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return IngestResult{}, fmt.Errorf("read ingest result: %w", err)
	}
	r := IngestResult{Status: raw.Status, Report: raw.Report}
	streams := func(into any) bool {
		return len(raw.Streams) > 0 && raw.Streams[0] == '[' && json.Unmarshal(raw.Streams, into) == nil
	}
	missing := false
	switch raw.Status {
	case IngestDone, IngestCancelled:
		missing = len(raw.Report) == 0 || raw.Report[0] != '{'
		r.Applied = raw.Applied
		// The contract's default: a result before 4.50.0 has none.
		if raw.Settled != nil {
			r.Settled = *raw.Settled
		}
	case IngestNotConfined:
		missing = raw.Why == nil || len(*raw.Why) == 0 || slices.ContainsFunc(*raw.Why, func(u Unconfined) bool {
			return !slices.Contains(unconfinedKinds, u.Kind) || u.Item == ""
		})
		if !missing {
			r.Unconfined = *raw.Why
		}
	case IngestLoadMismatch:
		missing = raw.StoredVersion == nil
		if !missing {
			r.StoredVersion = *raw.StoredVersion
		}
	case IngestLoadUnknown:
	case IngestIndexesPending:
		missing = raw.Label == nil
		if !missing {
			r.Label = *raw.Label
		}
	case IngestSourcesChanged:
		missing = !streams(&r.Streams)
	case IngestInvalidMappings:
		missing = raw.Errors == nil
		if !missing {
			r.Errors = *raw.Errors
		}
	case IngestSourceUnavailable:
		missing = raw.Source == nil
		if !missing {
			r.Source = *raw.Source
		}
	case IngestOutcomeUnknown:
		missing = raw.Mapping == nil || raw.Pass == nil || raw.Chunk == nil || raw.Error == nil
		if !missing {
			r.Mapping, r.Pass, r.Chunk, r.Error = *raw.Mapping, *raw.Pass, *raw.Chunk, *raw.Error
		}
	case IngestStoreFailed:
		missing = raw.Error == nil
		if !missing {
			r.Error = *raw.Error
		}
	case IngestDiffUnsupported:
		missing = raw.Reason == nil || !streams(&r.Unsupported)
		if !missing {
			r.Reason = *raw.Reason
		}
	case IngestPositionMismatch:
		missing = !streams(&r.Positions)
	default:
		return IngestResult{}, fmt.Errorf("unknown ingest status %q", raw.Status)
	}
	if missing {
		return IngestResult{}, fmt.Errorf("ingest result %s lacks what its status needs", raw.Status)
	}
	return r, nil
}

// IngestViolations reads, from a done Ingest's report, how many violation
// records the load's tables left open: what each mapping's create and
// resolve passes opened, less what they resolved, plus what the sweep of the
// entities the load created opened, less what it closed (a record it
// updated stays open). The report is the ingest crate's (ingest::Report),
// which the contract leaves as display data, so this reads only the counts
// and is nil when it can't give one: a pass skipped chunks an earlier run
// wrote, whose records it doesn't count; the sweep didn't run in this call;
// or the report isn't one it reads.
func IngestViolations(report json.RawMessage) *uint64 {
	type counted struct {
		Count *uint64 `json:"count"`
	}
	type pass struct {
		Skipped  *uint64 `json:"skipped"`
		Opened   counted `json:"violations_opened"`
		Resolved counted `json:"violations_resolved"`
	}
	var r struct {
		Mappings *[]struct {
			Create  pass `json:"create"`
			Resolve pass `json:"resolve"`
		} `json:"mappings"`
		Created struct {
			Sweep  string  `json:"sweep"`
			Opened counted `json:"opened"`
			Closed counted `json:"closed"`
		} `json:"created"`
	}
	if json.Unmarshal(report, &r) != nil || r.Mappings == nil || r.Created.Sweep != "swept" {
		return nil
	}
	opened, closed := []counted{r.Created.Opened}, []counted{r.Created.Closed}
	for _, m := range *r.Mappings {
		for _, p := range []pass{m.Create, m.Resolve} {
			if p.Skipped == nil || *p.Skipped != 0 {
				return nil
			}
			opened, closed = append(opened, p.Opened), append(closed, p.Resolved)
		}
	}
	// Each sum is of counts of records held in memory, so it can't overflow;
	// a missing count, or more closed than opened, is a report this can't read.
	sum := func(counts []counted) (total uint64, ok bool) {
		for _, c := range counts {
			if c.Count == nil {
				return 0, false
			}
			total += *c.Count
		}
		return total, true
	}
	open, okOpened := sum(opened)
	shut, okClosed := sum(closed)
	if !okOpened || !okClosed || shut > open {
		return nil
	}
	left := open - shut
	return &left
}

// EnrichmentApplied reads, from a done Ingest's report, what the load did
// with People enrichment's profiles: of the rows the item's expansion
// mapping enrichment_<name> read (one per profile), how many bound a person
// (applied) and how many bound no one (unmatched: the person changed since
// the lookup). Only that mapping counts: its work history's mapping also
// counts roles at employers the load doesn't hold. ok is false when the
// report has no such mapping or isn't one it reads.
func EnrichmentApplied(report json.RawMessage, item string) (applied, unmatched int64, ok bool) {
	type pass struct {
		Unmatched int64 `json:"unmatched"`
	}
	var r struct {
		Mappings []struct {
			Mapping string `json:"mapping"`
			Rows    int64  `json:"rows"`
			Create  pass   `json:"create"`
			Resolve pass   `json:"resolve"`
		} `json:"mappings"`
	}
	if json.Unmarshal(report, &r) != nil {
		return 0, 0, false
	}
	for _, m := range r.Mappings {
		if m.Mapping != "enrichment_"+item {
			continue
		}
		unmatched = m.Create.Unmatched + m.Resolve.Unmatched
		if unmatched < 0 || unmatched > m.Rows {
			return 0, 0, false
		}
		return m.Rows - unmatched, unmatched, true
	}
	return 0, 0, false
}

// EventName is an event's kind: every Ingest and Extract event names itself.
func EventName(data []byte) (string, error) {
	var e struct {
		Event string `json:"event"`
	}
	if err := json.Unmarshal(data, &e); err != nil || e.Event == "" {
		return "", fmt.Errorf("read event: %s is not a named event", data)
	}
	return e.Event, nil
}

// OutcomeKind is how one document ended.
type OutcomeKind string

const (
	OutcomeIngested        OutcomeKind = "ingested"
	OutcomeAlreadyIngested OutcomeKind = "already_ingested"
	OutcomeDuplicate       OutcomeKind = "duplicate"
	OutcomeFailed          OutcomeKind = "failed"
	// OutcomeOutOfScope is a document whose set no route of the version
	// names: stored with its sections, with no model call.
	OutcomeOutOfScope OutcomeKind = "out_of_scope"
)

// DocumentRemoved is a document of an Extract's Remove taken out of its load
// (event document_removed), with the facts and entities it alone held up.
type DocumentRemoved struct {
	DocID           string `json:"doc_id"`
	FactsRemoved    uint64 `json:"facts_removed"`
	EntitiesRemoved uint64 `json:"entities_removed"`
}

// DocumentOutcome is how one document ended: Of is set for duplicate, Code
// and Retryable for failed, and ModelFailure for a failed code "model".
type DocumentOutcome struct {
	Kind         OutcomeKind  `json:"kind"`
	Of           string       `json:"of"`
	Code         string       `json:"code"`
	ModelFailure ModelFailure `json:"model_failure,omitempty"`
	Retryable    bool         `json:"retryable"`
}

// DocumentCounts are what one document put in the database.
type DocumentCounts struct {
	Entities   uint64 `json:"entities"`
	Mentions   uint64 `json:"mentions"`
	Facts      uint64 `json:"facts"`
	Reviews    uint64 `json:"reviews"`
	Unresolved uint64 `json:"unresolved"`
	Rejected   uint64 `json:"rejected"`
	// Attributes are property values it gave evidence for.
	Attributes uint64 `json:"attributes"`
	// AttributeReviews are attributes the verifier left for review.
	AttributeReviews uint64 `json:"attribute_reviews"`
	// PropConflicts are properties whose evidence disagrees with a row or
	// with other documents, so the property has a review.
	PropConflicts uint64 `json:"prop_conflicts"`
	// Created are entities it created, of types its routes may create.
	Created uint64 `json:"created"`
	// IdentifiersUnverified are identifiers the verifier did not accept,
	// which resolved nothing.
	IdentifiersUnverified uint64 `json:"identifiers_unverified"`
	// Released are reviews a person released that were written as facts;
	// ReleaseRefused, those that stay held; ReleaseMissed, release decisions of
	// a document this run committed that name no review of it.
	Released       uint64 `json:"released"`
	ReleaseRefused uint64 `json:"release_refused"`
	ReleaseMissed  uint64 `json:"release_missed"`
	// AttributesOverEntries are attributes left out because the commit had
	// no entries left for them.
	AttributesOverEntries uint64 `json:"attributes_over_entries"`
	// Resolved counts its entities by how they resolved.
	Resolved ResolvedCounts `json:"resolved"`
}

// ResolvedCounts are a document's entities by how each resolved to the
// load's: by a verified identifier, by name, alias, legal form, part of a
// row's name or an identifier that is its own name, or created.
type ResolvedCounts struct {
	User        uint64 `json:"user"`
	Adjudicated uint64 `json:"adjudicated"`
	Identifier  uint64 `json:"identifier"`
	Name        uint64 `json:"name"`
	Alias       uint64 `json:"alias"`
	// LegalForm, PartName and OwnName are read off the event and stored
	// nowhere: a document's stored counts have no column for them. Each such
	// link has a review a person can overturn, which is what a page lists.
	// PartName are entities linked by a name that is part of one row's name;
	// OwnName, by an identifier the verifier held back that is the name the
	// text calls the entity by, which Identifier doesn't count (contract
	// 4.13.0).
	LegalForm uint64 `json:"legal_form"`
	PartName  uint64 `json:"part_name"`
	OwnName   uint64 `json:"own_name"`
	Created   uint64 `json:"created"`
	// Carried are entities linked by an alias, as a person's word with no
	// review (contract 4.22.0).
	Carried uint64 `json:"carried"`
}

// DocumentUsage is what one document spent.
type DocumentUsage struct {
	USDMicros    uint64 `json:"usd_micros"`
	InputTokens  uint64 `json:"input_tokens"`
	OutputTokens uint64 `json:"output_tokens"`
	Replayed     bool   `json:"replayed"`
	// Phases are its calls by phase: asked of a model, and replayed from
	// its saved work at no cost.
	Phases struct {
		Entity     PhaseUsage `json:"entity"`
		Link       PhaseUsage `json:"link"`
		Verify     PhaseUsage `json:"verify"`
		Adjudicate PhaseUsage `json:"adjudicate"`
	} `json:"phases"`
}

// ExtractUsage is what an Extract has spent so far, both its models' calls and
// every document's together.
type ExtractUsage struct {
	USDMicros    int64
	InputTokens  int64
	OutputTokens int64
}

// DecodeExtractSpentEvent reads a spent event, which follows each model call
// an Extract makes (contract 4.52.0): each replaces the one before, and the
// last is what an Extract cost whose result has no totals, or that ended with
// none. One that doesn't say what was spent is refused.
func DecodeExtractSpentEvent(data []byte) (ExtractUsage, error) {
	var raw struct {
		Usage *struct {
			USDMicros    *int64 `json:"usd_micros"`
			InputTokens  *int64 `json:"input_tokens"`
			OutputTokens *int64 `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return ExtractUsage{}, fmt.Errorf("read spent event: %w", err)
	}
	u := raw.Usage
	if u == nil || u.USDMicros == nil || u.InputTokens == nil || u.OutputTokens == nil || *u.USDMicros < 0 || *u.InputTokens < 0 || *u.OutputTokens < 0 {
		return ExtractUsage{}, errors.New("a spent event says no spend")
	}
	return ExtractUsage{USDMicros: *u.USDMicros, InputTokens: *u.InputTokens, OutputTokens: *u.OutputTokens}, nil
}

// PhaseUsage is a document's calls of one phase.
type PhaseUsage struct {
	Calls    uint64 `json:"calls"`
	Replayed uint64 `json:"replayed"`
}

// Artifact is a document's model output, sent before its commit.
type Artifact struct {
	DocID string `json:"doc_id"`
	Key   string `json:"key"`
	JSON  string `json:"json"`
}

// DocumentEvent is a document that reached its final state.
type DocumentEvent struct {
	DocID     string          `json:"doc_id"`
	Outcome   DocumentOutcome `json:"outcome"`
	TextBytes uint64          `json:"text_bytes"`
	Sections  uint64          `json:"sections"`
	Counts    DocumentCounts  `json:"counts"`
	Usage     DocumentUsage   `json:"usage"`
	// Releases are what the run did with each release decision sent with the
	// document, by the decision's id (contract 4.12.0), and from 4.16.0 with
	// each withdraw, first. Counts counts reviews, of which one decision may
	// name several, and no withdraw.
	Releases []DocumentRelease `json:"releases"`
	// Names are what the run did with each resolve decision of the document
	// and each alias that met a name of it where the names rung asked
	// (contract 4.22.0): empty for a duplicate, an out_of_scope document and
	// one that failed before its commit.
	Names []NamedDecision `json:"names"`
}

// NamedDecision is what a run did with one name decision of a document
// (extract_event.json $defs/NamedDecision). DecisionID is nil when the
// request named none.
type NamedDecision struct {
	Decision   model.FoundryNameDecision `json:"decision"`
	Type       string                    `json:"type"`
	NormName   string                    `json:"norm_name"`
	DecisionID *string                   `json:"decision_id"`
	Outcome    NameOutcome               `json:"outcome"`
}

// NameOutcome is what became of a name decision: written, not_asked,
// not_named, or refused for Reason (the engine's NameRefusal, kept as it
// came, as ReleaseOutcome.Reason is).
type NameOutcome struct {
	Kind   model.FoundryNameOutcomeKind `json:"kind"`
	Reason model.FoundryNameRefusal     `json:"reason,omitempty"`
}

// DocumentRelease is what a run did with one release decision of a document.
type DocumentRelease struct {
	DecisionID string         `json:"decision_id"`
	Outcome    ReleaseOutcome `json:"outcome"`
}

// ReleaseOutcome is what became of a release decision, or a withdraw
// (contract 4.16.0: withdrawn, not_written, or refused with differs or
// too_large; listed before the releases): written (from contract
// 4.14.0, on a link that holds one value, also when a statement dated after
// the approval takes effect holds the link and the quote is kept as evidence
// alone);
// refused, its
// reviews staying held for Reason (the engine's ReleaseRefusal, a word such as
// unresolved, legal_form, part_name, own_name, changed, differs, conflict or blocked, kept as it
// came: a later engine may give one this backend hasn't seen); missed (the run
// committed the document, whose commit held no review at the decision's key,
// nor from 4.14.0 one at its place stating what its hash binds); or not_held (the load held the document already, with no such
// review: one a release wrote before, or a claim this load never held there).
type ReleaseOutcome struct {
	Kind   model.FoundryReleaseOutcomeKind `json:"kind"`
	Reason string                          `json:"reason,omitempty"`
}

// DecodeArtifact reads an artifact event.
func DecodeArtifact(data []byte) (Artifact, error) {
	var a Artifact
	if err := json.Unmarshal(data, &a); err != nil {
		return Artifact{}, fmt.Errorf("read artifact event: %w", err)
	}
	if a.DocID == "" || a.Key == "" || a.JSON == "" {
		return Artifact{}, fmt.Errorf("artifact event lacks its document, key or JSON")
	}
	return a, nil
}

// DecodeDocumentEvent reads a document event, refusing an outcome this
// contract doesn't name or one missing what its kind needs, a release that
// names no decision or outcome, a name decision of a kind or outcome it
// doesn't know, and a refusal without its reason. Releases and names it
// lacks read as none.
func DecodeDocumentEvent(data []byte) (DocumentEvent, error) {
	var raw struct {
		DocumentEvent
		Outcome struct {
			Kind         OutcomeKind   `json:"kind"`
			Of           *string       `json:"of"`
			Code         *string       `json:"code"`
			ModelFailure *ModelFailure `json:"model_failure"`
			Retryable    *bool         `json:"retryable"`
		} `json:"outcome"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return DocumentEvent{}, fmt.Errorf("read document event: %w", err)
	}
	e := raw.DocumentEvent
	e.Outcome = DocumentOutcome{Kind: raw.Outcome.Kind}
	switch o := raw.Outcome; o.Kind {
	case OutcomeIngested, OutcomeAlreadyIngested, OutcomeOutOfScope:
	case OutcomeDuplicate:
		if o.Of == nil || *o.Of == "" {
			return DocumentEvent{}, fmt.Errorf("duplicate document %s names no original", e.DocID)
		}
		e.Outcome.Of = *o.Of
	case OutcomeFailed:
		if o.Code == nil || o.Retryable == nil {
			return DocumentEvent{}, fmt.Errorf("failed document %s has no code", e.DocID)
		}
		switch *o.Code {
		case "model":
			if o.ModelFailure == nil {
				return DocumentEvent{}, fmt.Errorf("failed document %s names no model failure", e.DocID)
			}
			e.Outcome.ModelFailure = *o.ModelFailure
		case "too_large", "unsupported", "store":
			if o.ModelFailure != nil {
				return DocumentEvent{}, fmt.Errorf("failed document %s has a model failure with code %q", e.DocID, *o.Code)
			}
		default:
			return DocumentEvent{}, fmt.Errorf("failed document %s has unknown code %q", e.DocID, *o.Code)
		}
		e.Outcome.Code, e.Outcome.Retryable = *o.Code, *o.Retryable
	default:
		return DocumentEvent{}, fmt.Errorf("document %s has unknown outcome %q", e.DocID, o.Kind)
	}
	if e.DocID == "" {
		return DocumentEvent{}, fmt.Errorf("document event names no document")
	}
	for _, r := range e.Releases {
		if r.DecisionID == "" || r.Outcome.Kind == "" || (r.Outcome.Kind == model.FoundryReleaseOutcomeRefused) != (r.Outcome.Reason != "") {
			return DocumentEvent{}, fmt.Errorf("document %s has a release that names no decision or outcome, or a refusal without its reason", e.DocID)
		}
	}
	for _, n := range e.Names {
		known := (n.Decision == model.FoundryNameResolve || n.Decision == model.FoundryNameAlias) && n.Type != "" && n.NormName != ""
		switch n.Outcome.Kind {
		case model.FoundryNameWritten, model.FoundryNameNotAsked, model.FoundryNameNotNamed:
			known = known && n.Outcome.Reason == ""
		case model.FoundryNameRefused:
			known = known && n.Outcome.Reason != ""
		default:
			known = false
		}
		if !known {
			return DocumentEvent{}, fmt.Errorf("document %s has a name decision of an unknown kind or outcome, or a refusal without its reason", e.DocID)
		}
	}
	return e, nil
}

// ExtractStatus is how an Extract ended.
type ExtractStatus string

const (
	ExtractDone ExtractStatus = "done"
	// ExtractLoadMismatch is a load the database holds from another version.
	ExtractLoadMismatch ExtractStatus = "load_mismatch"
	// ExtractLoadUnknown is a load the database does not hold, or one being deleted.
	ExtractLoadUnknown ExtractStatus = "load_unknown"
	// ExtractIndexesPending is an index still building over data the database
	// already held; a retry goes on once it is built.
	ExtractIndexesPending  ExtractStatus = "indexes_pending"
	ExtractBudgetExhausted ExtractStatus = "budget_exhausted"
	ExtractCancelled       ExtractStatus = "cancelled"
	ExtractOutcomeUnknown  ExtractStatus = "outcome_unknown"
	ExtractStoreFailed     ExtractStatus = "store_failed"
)

// ExtractResult is how an Extract ended (schema/extract_result.json): Totals
// for done, budget_exhausted and cancelled, StoredVersion for load_mismatch,
// Label for indexes_pending, DocID and Error for outcome_unknown, Error for
// store_failed.
type ExtractResult struct {
	Status        ExtractStatus
	Totals        json.RawMessage
	StoredVersion string
	Label         string
	DocID         string
	Error         string
}

// DecodeExtractResult reads a result, refusing an unknown status or one
// lacking what its status needs.
func DecodeExtractResult(data []byte) (ExtractResult, error) {
	var raw struct {
		Status        ExtractStatus   `json:"status"`
		Totals        json.RawMessage `json:"totals"`
		StoredVersion *string         `json:"stored_version"`
		Label         *string         `json:"label"`
		DocID         *string         `json:"doc_id"`
		Error         *string         `json:"error"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return ExtractResult{}, fmt.Errorf("read extract result: %w", err)
	}
	r := ExtractResult{Status: raw.Status, Totals: raw.Totals}
	missing := false
	switch raw.Status {
	case ExtractDone, ExtractBudgetExhausted, ExtractCancelled:
		missing = len(raw.Totals) == 0 || raw.Totals[0] != '{'
	case ExtractLoadMismatch:
		missing = raw.StoredVersion == nil
		if !missing {
			r.StoredVersion = *raw.StoredVersion
		}
	case ExtractLoadUnknown:
	case ExtractIndexesPending:
		missing = raw.Label == nil
		if !missing {
			r.Label = *raw.Label
		}
	case ExtractOutcomeUnknown:
		missing = raw.DocID == nil || raw.Error == nil
		if !missing {
			r.DocID, r.Error = *raw.DocID, *raw.Error
		}
	case ExtractStoreFailed:
		missing = raw.Error == nil
		if !missing {
			r.Error = *raw.Error
		}
	default:
		return ExtractResult{}, fmt.Errorf("unknown extract status %q", raw.Status)
	}
	if missing {
		return ExtractResult{}, fmt.Errorf("extract result %s lacks what its status needs", raw.Status)
	}
	return r, nil
}

// MaxDeleteBatch is the most nodes or edges one DeleteLoad request may delete.
const MaxDeleteBatch = 5000

// DeleteLoadRequest removes one load from a database: its edges, then its
// nodes, Batch per request, then its marker (schema/delete_load_request.json).
// Deleting the load's nodes also deletes every edge attached to them, edges
// the user attached included; nothing without the load's foundry_load is
// touched.
type DeleteLoadRequest struct {
	// RequestID is the idempotency key; every attempt of a delete job sends its id.
	RequestID string      `json:"request_id"`
	Database  string      `json:"database"`
	Load      string      `json:"load"`
	Helix     HelixTarget `json:"helix"`
	// Batch is the most nodes or edges one request deletes, 1 to MaxDeleteBatch.
	Batch uint64 `json:"batch"`
}

// DeleteLoadStatus is how a DeleteLoad ended.
type DeleteLoadStatus string

const (
	// DeleteLoadDone is a load gone, its marker last; a load the database
	// never held is done with nothing deleted.
	DeleteLoadDone DeleteLoadStatus = "done"
	// DeleteLoadCancelled stopped between requests; the load stays, marked deleting.
	DeleteLoadCancelled DeleteLoadStatus = "cancelled"
	// DeleteLoadOutcomeUnknown is a request that may or may not have committed.
	DeleteLoadOutcomeUnknown DeleteLoadStatus = "outcome_unknown"
	DeleteLoadStoreFailed    DeleteLoadStatus = "store_failed"
)

// DeleteLoadResult is how a DeleteLoad ended (schema/delete_load_result.json):
// Nodes and Edges for done and cancelled, Label and Error for
// outcome_unknown, Error for store_failed. What was deleted before a failure
// stays deleted, and a retry goes on from there.
type DeleteLoadResult struct {
	Status DeleteLoadStatus
	Nodes  uint64
	Edges  uint64
	Label  string
	Error  string
}

// DecodeDeleteLoadResult reads a result, refusing an unknown status or one
// lacking what its status needs.
func DecodeDeleteLoadResult(data []byte) (DeleteLoadResult, error) {
	var raw struct {
		Status DeleteLoadStatus `json:"status"`
		Nodes  *uint64          `json:"nodes"`
		Edges  *uint64          `json:"edges"`
		Label  *string          `json:"label"`
		Error  *string          `json:"error"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return DeleteLoadResult{}, fmt.Errorf("read delete load result: %w", err)
	}
	r := DeleteLoadResult{Status: raw.Status}
	missing := false
	switch raw.Status {
	case DeleteLoadDone, DeleteLoadCancelled:
		missing = raw.Nodes == nil || raw.Edges == nil
		if !missing {
			r.Nodes, r.Edges = *raw.Nodes, *raw.Edges
		}
	case DeleteLoadOutcomeUnknown:
		missing = raw.Label == nil || raw.Error == nil
		if !missing {
			r.Label, r.Error = *raw.Label, *raw.Error
		}
	case DeleteLoadStoreFailed:
		missing = raw.Error == nil
		if !missing {
			r.Error = *raw.Error
		}
	default:
		return DeleteLoadResult{}, fmt.Errorf("unknown delete load status %q", raw.Status)
	}
	if missing {
		return DeleteLoadResult{}, fmt.Errorf("delete load result %s lacks what its status needs", raw.Status)
	}
	return r, nil
}
