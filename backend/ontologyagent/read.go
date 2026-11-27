package ontologyagent

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/helixdb/helix-foundry/backend/access"
)

// The Read contract (schema/read_request.json, schema/read_result.json):
// reads of one load, with the version's rules applied as they are read,
// within a budget. The agent checks each read's own fields; this checks the
// request's shape and that the result answers every read, in order.

const (
	// MaxReads is the most reads one request carries.
	MaxReads = 20
	// MaxReadsBytes bounds the reads of one request as the caller sent them.
	MaxReadsBytes = 64 << 10
)

// ReadKinds are the reads a request may carry (ReadItem), each answered by
// an answer of the same kind.
var ReadKinds = []string{"entity", "pattern", "explain", "violations", "evidence", "query", "view"}

// ReadRequest reads one load (schema/read_request.json).
type ReadRequest struct {
	// RequestID names the call in the agent's logs; each call sends a new one.
	RequestID string `json:"request_id"`
	// Database names the database to the agent: the tenant id.
	Database string `json:"database"`
	// Load is the load read. Ingest must have created it with OntologyVersion,
	// and it must not be being deleted, or the call is FAILED_PRECONDITION.
	Load            string `json:"load"`
	OntologyTOML    string `json:"ontology_toml"`
	OntologyVersion string `json:"ontology_version"`
	// Helix is the read-only proxy: it forwards reads only.
	Helix HelixTarget `json:"helix"`
	// AskedAt is the day the read was asked, which rules compare `today`
	// with, YYYY-MM-DD.
	AskedAt string `json:"asked_at"`
	// ValidAt is the day to answer as of (YYYY-MM-DD, not after AskedAt),
	// empty for now (contract 4.28.0): every read but view and evidence then
	// fails ReadCurrentOnly, and evidence leaves out quotes of documents dated
	// after it.
	ValidAt string     `json:"valid_at,omitempty"`
	Budget  ReadBudget `json:"budget"`
	Reads   Reads      `json:"reads"`
	// Visibility is what the reader holds of the load, when it isn't everything:
	// the agent reads the version and the load as those sources fill them, which
	// MappingsTOML says.
	Visibility   *Visibility `json:"visibility,omitempty"`
	MappingsTOML string      `json:"mappings_toml,omitempty"`
}

// ParseValidAt reads a day to answer as of (a Read's or an Ask's valid_at,
// contract 4.28.0), checked against when it is asked: a calendar date,
// YYYY-MM-DD, not after now's day in UTC, which is the day sent as asked_at
// (the engine refuses a later one, as no load records the future). The day is
// its midnight UTC.
//
//	ParseValidAt("2026-03-01", now) // 2026-03-01 00:00 UTC
//	ParseValidAt("2026-3-1", now)   // error: not YYYY-MM-DD
//	ParseValidAt("2999-01-01", now) // error: after today
func ParseValidAt(day string, now time.Time) (time.Time, error) {
	at, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return time.Time{}, fmt.Errorf("valid_at %q is not a date, YYYY-MM-DD", day)
	}
	if today := now.UTC().Format(time.DateOnly); day > today {
		return time.Time{}, fmt.Errorf("valid_at %s is after today (%s, UTC): no load records the future", day, today)
	}
	return at, nil
}

// Visibility is what a reader holds of a load it doesn't hold all of (the
// contract's Visibility).
type Visibility struct {
	// Sources are the tables and table files it holds whole, by the ids
	// mappings read them by.
	Sources []string `json:"sources"`
	// Rows are the tables it holds some rows of (contract 4.32.0), each never
	// in Sources; left out when there are none, as the contract allows. No
	// engine before 4.32.0 is ever sent it: every call checks the agent
	// speaks ContractVersion exactly first, so Foundry and its agent ship
	// together.
	Rows []HeldRows `json:"rows,omitempty"`
	// Documents are the load's documents it holds.
	Documents VisibleDocuments `json:"documents"`
	// Sets are the document sets it holds a document of.
	Sets []string `json:"sets"`
	// Enrichment says it holds People enrichment's profiles.
	Enrichment bool `json:"enrichment"`
	// Withheld are properties decided from documents it doesn't hold.
	Withheld []WithheldProp `json:"withheld"`
}

// VisibleDocuments is every one of a load's documents, or those of Only.
type VisibleDocuments struct {
	All  bool
	Only []string
}

// MarshalJSON writes "all", or {"only": [...]}.
func (d VisibleDocuments) MarshalJSON() ([]byte, error) {
	if d.All {
		return json.Marshal("all")
	}
	only := d.Only
	if only == nil {
		only = []string{}
	}
	return json.Marshal(map[string][]string{"only": only})
}

// UnmarshalJSON reads what MarshalJSON writes.
func (d *VisibleDocuments) UnmarshalJSON(raw []byte) error {
	var all string
	if err := json.Unmarshal(raw, &all); err == nil {
		if all != "all" {
			return fmt.Errorf("documents is %q; it must be \"all\" or {\"only\": [...]}", all)
		}
		*d = VisibleDocuments{All: true}
		return nil
	}
	var only struct {
		Only []string `json:"only"`
	}
	if err := json.Unmarshal(raw, &only); err != nil {
		return err
	}
	*d = VisibleDocuments{Only: only.Only}
	return nil
}

// HeldRows are the rows of one source a reader holds (the contract's
// HeldRows): those whose row key's Field is one of Items, or, with Prefix,
// starts with one of them.
type HeldRows struct {
	Source, Field string
	Prefix        bool
	Items         []string
}

// MarshalJSON writes {"source", "field", "values": [...]}, or "prefixes" for
// Prefix.
func (h HeldRows) MarshalJSON() ([]byte, error) {
	items := h.Items
	if items == nil {
		items = []string{}
	}
	key := "values"
	if h.Prefix {
		key = "prefixes"
	}
	return json.Marshal(map[string]any{"source": h.Source, "field": h.Field, key: items})
}

// UnmarshalJSON reads what MarshalJSON writes: exactly one of values and
// prefixes.
func (h *HeldRows) UnmarshalJSON(raw []byte) error {
	var fields struct {
		Source   string    `json:"source"`
		Field    string    `json:"field"`
		Values   *[]string `json:"values"`
		Prefixes *[]string `json:"prefixes"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	switch {
	case (fields.Values == nil) == (fields.Prefixes == nil):
		return fmt.Errorf("rows of %q hold values or prefixes, exactly one", fields.Source)
	case fields.Values != nil:
		*h = HeldRows{Source: fields.Source, Field: fields.Field, Items: *fields.Values}
	default:
		*h = HeldRows{Source: fields.Source, Field: fields.Field, Prefix: true, Items: *fields.Prefixes}
	}
	return nil
}

// WithheldProp is a property a reader doesn't see at all.
type WithheldProp struct {
	Type string `json:"type"`
	Prop string `json:"prop"`
}

// VisibilityOf is what the agent reads of part: its tables and table files
// held whole as sources, and the tables it holds some rows of as rows, each
// by the id mappings read it by (TableSourceID).
//
//	VisibilityOf(access.Part{Rows: []access.TableRows{{Table: access.TableRef{ConnectorID: "c", Table: "messages"},
//		Rule: access.ItemPrefixRows("message_id", ":"), Items: []string{"C1"}}}}).Rows
//	// [{Source: TableSourceID("c", "messages"), Field: "message_id", Prefix: true, Items: ["C1:"]}]
func VisibilityOf(part access.Part) Visibility {
	out := Visibility{
		Sources: make([]string, 0, len(part.Tables)+len(part.Files)), Sets: make([]string, 0, len(part.Sets)),
		Documents: VisibleDocuments{All: part.AllDocuments, Only: part.Documents}, Enrichment: part.Enrichment,
		Withheld: make([]WithheldProp, 0, len(part.Withheld)),
	}
	for _, t := range part.Tables {
		out.Sources = append(out.Sources, TableSourceID(t.ConnectorID, t.Table))
	}
	for _, r := range part.Rows {
		field, prefix, items := r.Held()
		out.Rows = append(out.Rows, HeldRows{Source: TableSourceID(r.Table.ConnectorID, r.Table.Table), Field: field, Prefix: prefix, Items: items})
	}
	out.Sources = append(out.Sources, part.Files...)
	for _, s := range part.Sets {
		out.Sets = append(out.Sets, s.SetID)
	}
	for _, w := range part.Withheld {
		out.Withheld = append(out.Withheld, WithheldProp{Type: w.Type, Prop: w.Prop})
	}
	return out
}

// ReadView is the answer to a view read: the version's files as the reader
// sees them, and what it sees only some of.
type ReadView struct {
	OntologyTOML string   `json:"ontology_toml"`
	MappingsTOML string   `json:"mappings_toml"`
	Partial      []string `json:"partial"`
}

// ReadBudget is what one read call may spend (ReadLimits); past any bound a
// read ends in a budget, hub or too_broad error, never a partial answer.
type ReadBudget struct {
	// Rounds are rounds of reads from the graph, per read.
	Rounds uint64 `json:"rounds"`
	// Facts are stated facts read, per read.
	Facts uint64 `json:"facts"`
	// PerList is the most facts one adjacency list may hold: a longer one (a
	// hub) fails what needs it.
	PerList uint64 `json:"per_list"`
	// Instances are rule instances fired or weighed, over the whole call.
	Instances uint64 `json:"instances"`
	// ScanEntities is the most matches a query read may read at any stage
	// before it is too_broad.
	ScanEntities uint64 `json:"scan_entities"`
	// WallMS is the whole call's time, enforced inside evaluation.
	WallMS uint64 `json:"wall_ms"`
	// HelixRequests is the most requests the call sends Helix (contract
	// 4.36.0); zero sends none and the agent's default, 10,000, applies.
	HelixRequests uint64 `json:"helix_requests,omitempty"`
}

// DefaultReadBudget is the budget every interactive Foundry read call sends:
// the agent's own defaults.
var DefaultReadBudget = ReadBudget{Rounds: 64, Facts: 200_000, PerList: 10_000, Instances: 2_000_000, ScanEntities: 20_000, WallMS: 5_000}

// BackgroundReadBudget is the budget of Foundry's own scheduled reads
// (foundry-read's background lane), which no person waits on: 2 minutes of
// wall time, 100,000 entities scanned and 2,000 Helix requests, the rest the
// agent's defaults. Sent only at contract 4.36.0, which adds the request cap.
var BackgroundReadBudget = ReadBudget{
	Rounds: 64, Facts: 200_000, PerList: 10_000, Instances: 2_000_000, ScanEntities: 100_000, WallMS: 120_000, HelixRequests: 2_000,
}

// Reads are 1 to MaxReads reads, each a JSON object with exactly one key, a
// kind of ReadKinds, whose value is an object. Only ParseReads makes one.
type Reads struct {
	items []json.RawMessage
	// kinds are the items' kinds, in order.
	kinds []string
}

// ParseReads checks a caller's reads: a JSON array of at most MaxReadsBytes.
// Each read is written again from its one key, so the agent reads exactly
// what was checked.
func ParseReads(raw string) (Reads, error) {
	if len(raw) > MaxReadsBytes {
		return Reads{}, fmt.Errorf("reads are at most %d bytes", MaxReadsBytes)
	}
	var items []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return Reads{}, errors.New("reads must be a JSON array of objects")
	}
	if len(items) == 0 || len(items) > MaxReads {
		return Reads{}, fmt.Errorf("a request has 1 to %d reads, not %d", MaxReads, len(items))
	}
	out := Reads{items: make([]json.RawMessage, 0, len(items)), kinds: make([]string, 0, len(items))}
	for i, item := range items {
		if len(item) != 1 {
			return Reads{}, fmt.Errorf("read %d must name exactly one of %v", i, ReadKinds)
		}
		for kind, value := range item {
			if !slices.Contains(ReadKinds, kind) {
				return Reads{}, fmt.Errorf("read %d is %q; it must be one of %v", i, kind, ReadKinds)
			}
			if len(value) == 0 || value[0] != '{' {
				return Reads{}, fmt.Errorf("read %d's %s must be an object", i, kind)
			}
			out.kinds = append(out.kinds, kind)
		}
		encoded, err := json.Marshal(item)
		if err != nil {
			return Reads{}, fmt.Errorf("read %d: %w", i, err)
		}
		out.items = append(out.items, encoded)
	}
	return out, nil
}

// Len is how many reads there are; the result has one result for each.
func (r Reads) Len() int { return len(r.items) }

// MarshalJSON writes the reads as the array the agent reads.
func (r Reads) MarshalJSON() ([]byte, error) { return json.Marshal(r.items) }

// ReadErrorCode is why one read, or part of an entity read, has no answer.
type ReadErrorCode string

const (
	// ReadBudgetExceeded went past the request's budget: "too deep to compute live".
	ReadBudgetExceeded ReadErrorCode = "budget"
	// ReadHub needs an adjacency list longer than the budget's per_list.
	ReadHub ReadErrorCode = "hub"
	// ReadTooBroad is a query that would read more than scan_entities matches.
	ReadTooBroad ReadErrorCode = "too_broad"
	// ReadUnknownEntity names an entity the load doesn't hold.
	ReadUnknownEntity ReadErrorCode = "unknown_entity"
	// ReadNotVisible would test, order, group or count what the reader sees
	// only some of.
	ReadNotVisible ReadErrorCode = "not_visible"
	// ReadInvalid doesn't fit the ontology: an unknown type, predicate or
	// constraint, a wrong number of arguments, a limit out of range.
	ReadInvalid ReadErrorCode = "invalid"
	// ReadCurrentOnly reads the load as it is now, so it can't answer as of
	// the request's valid_at (contract 4.28.0): every read but view and
	// evidence under one.
	ReadCurrentOnly ReadErrorCode = "current_only"
)

// ReadFailure is why a read has no answer (read_result.json Failure), one
// variant per code, each with its own fields: Limit for budget, hub and
// too_broad; Count too for too_broad; an optional Pointer for invalid.
type ReadFailure struct {
	Code    ReadErrorCode
	Message string
	// Limit is the bound the read went over.
	Limit uint64
	// Count is how many matches a too_broad query would read.
	Count uint64
	// Pointer is, for an invalid query, a JSON pointer to what is wrong in it.
	Pointer *string
}

// readFailureCodes are the codes a whole read may fail with, and
// partFailureCodes those part of an entity read may (PartFailure).
var (
	readFailureCodes = []ReadErrorCode{ReadBudgetExceeded, ReadHub, ReadTooBroad, ReadUnknownEntity, ReadInvalid, ReadNotVisible, ReadCurrentOnly}
	partFailureCodes = []ReadErrorCode{ReadBudgetExceeded, ReadHub, ReadInvalid}
)

// decodeReadFailure reads a failure whose code is one of codes, refusing one
// without the fields its code needs.
func decodeReadFailure(data json.RawMessage, codes []ReadErrorCode) (ReadFailure, error) {
	var raw struct {
		Code    ReadErrorCode `json:"code"`
		Message *string       `json:"message"`
		Limit   *uint64       `json:"limit"`
		Count   *uint64       `json:"count"`
		Pointer *string       `json:"pointer"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return ReadFailure{}, fmt.Errorf("read failure: %w", err)
	}
	if !slices.Contains(codes, raw.Code) {
		return ReadFailure{}, fmt.Errorf("unknown error code %q", raw.Code)
	}
	if raw.Message == nil {
		return ReadFailure{}, fmt.Errorf("%s error has no message", raw.Code)
	}
	f := ReadFailure{Code: raw.Code, Message: *raw.Message}
	switch raw.Code {
	case ReadBudgetExceeded, ReadHub:
		if raw.Limit == nil {
			return ReadFailure{}, fmt.Errorf("%s error has no limit", raw.Code)
		}
		f.Limit = *raw.Limit
	case ReadTooBroad:
		if raw.Limit == nil || raw.Count == nil {
			return ReadFailure{}, fmt.Errorf("too_broad error lacks its limit or count")
		}
		f.Limit, f.Count = *raw.Limit, *raw.Count
	case ReadInvalid, ReadNotVisible:
		f.Pointer = raw.Pointer
	}
	return f, nil
}

// CheckReadResult checks a Read's result (schema/read_result.json) answers
// reads: asked_at and stats, and one result for each read, in order, either
// its answer, of the read's kind, or its failure, whole. An entity answer's
// failed parts must be whole too. The result goes back to the caller as the
// agent wrote it; fields this contract doesn't name are left alone.
func CheckReadResult(data []byte, reads Reads) error {
	var result struct {
		AskedAt *string `json:"asked_at"`
		Results []struct {
			OK    json.RawMessage `json:"ok"`
			Error json.RawMessage `json:"error"`
		} `json:"results"`
		Stats *struct {
			Instances *uint64 `json:"instances"`
			WallMS    *uint64 `json:"wall_ms"`
		} `json:"stats"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return fmt.Errorf("read read result: %w", err)
	}
	switch {
	case result.AskedAt == nil:
		return errors.New("read result has no asked_at")
	case result.Stats == nil || result.Stats.Instances == nil || result.Stats.WallMS == nil:
		return errors.New("read result has no stats")
	case len(result.Results) != reads.Len():
		return fmt.Errorf("read result has %d results for %d reads", len(result.Results), reads.Len())
	}
	for i, r := range result.Results {
		if isNull(r.OK) == isNull(r.Error) {
			return fmt.Errorf("read result %d must be exactly one of ok and error", i)
		}
		if !isNull(r.Error) {
			if _, err := decodeReadFailure(r.Error, readFailureCodes); err != nil {
				return fmt.Errorf("read result %d: %w", i, err)
			}
			continue
		}
		var answer struct {
			Kind   string            `json:"kind"`
			Errors []json.RawMessage `json:"errors"`
		}
		if err := json.Unmarshal(r.OK, &answer); err != nil {
			return fmt.Errorf("read result %d: %w", i, err)
		}
		if answer.Kind != reads.kinds[i] {
			return fmt.Errorf("read result %d is a %q answer to a %s read", i, answer.Kind, reads.kinds[i])
		}
		for j, part := range answer.Errors {
			var pred struct {
				Pred string `json:"pred"`
			}
			if err := json.Unmarshal(part, &pred); err != nil || pred.Pred == "" {
				return fmt.Errorf("read result %d: error %d names no predicate", i, j)
			}
			if _, err := decodeReadFailure(part, partFailureCodes); err != nil {
				return fmt.Errorf("read result %d: %s: %w", i, pred.Pred, err)
			}
		}
	}
	return nil
}

// ParseReadView reads the answer to one view read out of its result.
func ParseReadView(result string) (ReadView, error) {
	var parsed struct {
		Results []struct {
			OK *struct {
				ReadView
				Kind string `json:"kind"`
			} `json:"ok"`
		} `json:"results"`
	}
	if err := json.Unmarshal([]byte(result), &parsed); err != nil {
		return ReadView{}, err
	}
	if len(parsed.Results) != 1 || parsed.Results[0].OK == nil || parsed.Results[0].OK.Kind != "view" {
		return ReadView{}, errors.New("the result holds no view")
	}
	return parsed.Results[0].OK.ReadView, nil
}
