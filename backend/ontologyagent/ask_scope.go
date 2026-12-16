package ontologyagent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// ask_scope.go is where a question of a version with subgraphs reads
// (contract 4.48.0): the scope a request asks with (ask_request.json
// AskScope) and the route a result records (ask_result.json ScopeRecord). A
// version without subgraphs reads everything whatever the scope, refuses
// AskOnly, and records no route.

const (
	// MaxSubgraphs is the most subgraphs an ontology declares, so the most
	// names a scope gives.
	MaxSubgraphs = 16
	// maxSubgraphNameBytes bounds a subgraph's name, in bytes; a hint is
	// bounded alike, in characters.
	maxSubgraphNameBytes = 64
	// internalPrefix starts every name Foundry keeps for itself.
	internalPrefix = "foundry_"
)

// reservedSubgraphs are the words no subgraph is named: what a scope, a
// filter or Foundry's own labels say.
var reservedSubgraphs = []string{"all", "auto", "bridges", "default", "foundry", "none"}

// ValidSubgraphName reports whether name is a subgraph's name as the engine
// reads one (ask_request.json $defs/SubgraphName): a lower-case letter, then
// lower-case letters, digits or `_`, at most 64 bytes, and not `all`,
// `auto`, `bridges`, `default`, `foundry`, `none` or `foundry_…`.
//
//	ValidSubgraphName("billing")    // true
//	ValidSubgraphName("Billing")    // false
//	ValidSubgraphName("foundry_x")  // false
func ValidSubgraphName(name string) bool {
	if name == "" || len(name) > maxSubgraphNameBytes || name[0] < 'a' || name[0] > 'z' {
		return false
	}
	for _, c := range []byte(name) {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return !slices.Contains(reservedSubgraphs, name) && !strings.HasPrefix(name, internalPrefix)
}

// The engine's words for a scope it refuses (crates/ask contract.rs), which
// the API shows the asker as they are.
var (
	errRouteStart = errors.New("scope.route.start names at most 16 subgraphs, each at most 64 characters")
	errOnlyNames  = errors.New("scope.only names 1 to 16 subgraphs, each once")
	errScopeShape = errors.New(`a scope is {"route": {"start": [...]}}, {"only": [...]} or {"all": {}}`)
)

// errSubgraphName is the engine's words for a name that isn't one.
func errSubgraphName(name string) error {
	return fmt.Errorf("subgraph `%s` is not a valid name: a lower-case letter, then lower-case letters, digits or `_`, "+
		"at most 64 bytes, and not `all`, `auto`, `bridges`, `default`, `foundry`, `none` or `foundry_…`", name)
}

// AskScope is where a question of a split version reads: AskRoute, AskOnly
// or AskAll, the request's `scope` (contract 4.48.0). A nil AskScope leaves
// the field out, which the engine reads as AskRoute with no start. Each
// writes itself as the engine writes it back, checked first, so a scope the
// engine would refuse fails json.Marshal rather than reach it.
type AskScope interface {
	askScope()
	// Check reports why the engine would refuse the scope, in its words;
	// nil for one it takes.
	Check() error
}

// AskRoute routes from the subgraph index, opening Start first. A hint that
// names no subgraph the asker reads is left out and listed in the result's
// `scope.ignored`, never an error: Start is at most MaxSubgraphs strings of
// at most 64 characters, repeats ignored.
type AskRoute struct {
	Start []string
}

// AskOnly reads only Subgraphs, with those every other subgraph uses, and
// never opens another: 1 to MaxSubgraphs distinct subgraph names, each a
// subgraph of the version as the asker reads it (which the engine checks).
type AskOnly struct {
	Subgraphs []string
}

// AskAll reads every subgraph.
type AskAll struct{}

func (AskRoute) askScope() {}
func (AskOnly) askScope()  {}
func (AskAll) askScope()   {}

// Check refuses more than MaxSubgraphs hints, repeats counted, or a hint
// over 64 characters.
func (s AskRoute) Check() error {
	if len(s.Start) > MaxSubgraphs || slices.ContainsFunc(s.Start, func(h string) bool {
		return utf8.RuneCountInString(h) > maxSubgraphNameBytes
	}) {
		return errRouteStart
	}
	return nil
}

// Check refuses a name that isn't a subgraph's, none, more than
// MaxSubgraphs or one given twice.
func (s AskOnly) Check() error {
	for _, name := range s.Subgraphs {
		if !ValidSubgraphName(name) {
			return errSubgraphName(name)
		}
	}
	sorted := slices.Sorted(slices.Values(s.Subgraphs))
	if len(sorted) == 0 || len(sorted) > MaxSubgraphs || len(slices.Compact(sorted)) != len(s.Subgraphs) {
		return errOnlyNames
	}
	return nil
}

// Check takes every AskAll.
func (AskAll) Check() error { return nil }

// MarshalJSON writes {"route":{"start":[...]}}, the hints in the order
// given, each once.
func (s AskRoute) MarshalJSON() ([]byte, error) {
	if err := s.Check(); err != nil {
		return nil, err
	}
	start := make([]string, 0, len(s.Start))
	for _, h := range s.Start {
		if !slices.Contains(start, h) {
			start = append(start, h)
		}
	}
	return json.Marshal(map[string]map[string][]string{"route": {"start": start}})
}

// MarshalJSON writes {"only":[...]}, the names in name order.
func (s AskOnly) MarshalJSON() ([]byte, error) {
	if err := s.Check(); err != nil {
		return nil, err
	}
	return json.Marshal(map[string][]string{"only": slices.Sorted(slices.Values(s.Subgraphs))})
}

// MarshalJSON writes {"all":{}}.
func (AskAll) MarshalJSON() ([]byte, error) { return []byte(`{"all":{}}`), nil }

// ParseAskScope reads a scope as the engine does: exactly one of `route`
// (an object with an optional `start`), `only` (an array of names) and
// `all` (an empty object), nothing else beside it, and what Check refuses
// refused in the engine's words. What it returns is as written; written
// again it is the engine's form.
//
//	ParseAskScope([]byte(`{"route":{"start":["billing"]}}`)) // AskRoute{Start: ["billing"]}
//	ParseAskScope([]byte(`{"only":["usage","core"]}`))       // AskOnly{Subgraphs: ["usage", "core"]}
//	ParseAskScope([]byte(`{"all":{}}`))                      // AskAll{}
func ParseAskScope(data []byte) (AskScope, error) {
	var tagged map[string]json.RawMessage
	if err := json.Unmarshal(data, &tagged); err != nil || len(tagged) != 1 {
		return nil, errScopeShape
	}
	var scope AskScope
	switch {
	case tagged["route"] != nil:
		var route struct {
			Start json.RawMessage `json:"start"`
		}
		r := AskRoute{Start: []string{}}
		if err := strict(tagged["route"], &route); err != nil ||
			route.Start != nil && (isNull(route.Start) || json.Unmarshal(route.Start, &r.Start) != nil) {
			return nil, errScopeShape
		}
		scope = r
	case tagged["only"] != nil:
		var names []string
		if err := json.Unmarshal(tagged["only"], &names); err != nil || names == nil {
			return nil, errScopeShape
		}
		scope = AskOnly{Subgraphs: names}
	case tagged["all"] != nil:
		var all struct{}
		if err := strict(tagged["all"], &all); err != nil {
			return nil, errScopeShape
		}
		scope = AskAll{}
	default:
		return nil, errScopeShape
	}
	if err := scope.Check(); err != nil {
		return nil, err
	}
	return scope, nil
}

// strict decodes an object into v, refusing null, fields v lacks and what
// follows it.
func strict(data json.RawMessage, v any) error {
	if isNull(data) {
		return errScopeShape
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil || d.More() {
		return errScopeShape
	}
	return nil
}

// AskScopeMode is the scope a question was asked with, its route's `mode`.
type AskScopeMode string

const (
	AskScopeRoute AskScopeMode = "route"
	AskScopeOnly  AskScopeMode = "only"
	AskScopeAll   AskScopeMode = "all"
)

// AskOpenedBy is why a question opened a subgraph. Each mode has its own
// reasons (scopeReasons): a pinned question never widened.
type AskOpenedBy string

const (
	// OpenedBase is a subgraph every other one uses: its card is in the
	// system prompt, whatever the mode.
	OpenedBase AskOpenedBy = "base"
	// OpenedStart is one a route's start hints named.
	OpenedStart AskOpenedBy = "start"
	// OpenedFocus is the home of the type of the entity asked about.
	OpenedFocus AskOpenedBy = "focus"
	// OpenedRoute is one the model opened from the index.
	OpenedRoute AskOpenedBy = "route"
	// OpenedWiden is one the model opened after a search of every type
	// found something in it.
	OpenedWiden AskOpenedBy = "widen"
	// OpenedPinned is one the request's `only` named.
	OpenedPinned AskOpenedBy = "pinned"
	// OpenedAll is any other subgraph of a question asked of them all.
	OpenedAll AskOpenedBy = "all"
)

// scopeReasons are each mode's reasons, in the schema's order
// (ask_result.json RouteBy, PinBy and AllBy).
var scopeReasons = map[AskScopeMode][]AskOpenedBy{
	AskScopeRoute: {OpenedBase, OpenedStart, OpenedFocus, OpenedRoute, OpenedWiden},
	AskScopeOnly:  {OpenedBase, OpenedPinned},
	AskScopeAll:   {OpenedBase, OpenedAll},
}

// AskOpened is a subgraph a question opened, and why.
type AskOpened struct {
	Subgraph string      `json:"subgraph"`
	By       AskOpenedBy `json:"by"`
}

// AskScopeRecord is where a question of a split version read
// (ask_result.json ScopeRecord), on every outcome of one. Go has no sum
// types, so one struct holds the three modes and DecodeAskScopeRecord
// refuses what a mode can't hold: Opened is every mode's, each By one of the
// mode's reasons; Unopened is route's and only's (empty, never nil), nil for
// all, which opens every subgraph; Ignored is route's alone (empty, never
// nil), the start hints that named no subgraph the asker reads, as written.
// The engine lists Opened base first, by name, then in open order, and
// Unopened by name.
type AskScopeRecord struct {
	Mode     AskScopeMode
	Opened   []AskOpened
	Unopened []string
	Ignored  []string
}

// DecodeAskScopeRecord reads a result's `scope` as the engine's schema
// does: a known mode with exactly its fields, each subgraph a valid name
// and each reason one of its mode's.
func DecodeAskScopeRecord(data []byte) (AskScopeRecord, error) {
	var raw struct {
		Mode     AskScopeMode `json:"mode"`
		Opened   *[]AskOpened `json:"opened"`
		Unopened *[]string    `json:"unopened"`
		Ignored  *[]string    `json:"ignored"`
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&raw); err != nil || d.More() {
		return AskScopeRecord{}, fmt.Errorf("read the question's scope: %.200s", data)
	}
	reasons, known := scopeReasons[raw.Mode]
	switch {
	case !known:
		return AskScopeRecord{}, fmt.Errorf("the question's scope has an unknown mode %q", raw.Mode)
	case raw.Opened == nil:
		return AskScopeRecord{}, fmt.Errorf("the question's %s scope lists nothing opened", raw.Mode)
	case (raw.Unopened == nil) != (raw.Mode == AskScopeAll):
		return AskScopeRecord{}, fmt.Errorf("the question's %s scope has unopened only where its mode lists them", raw.Mode)
	case (raw.Ignored == nil) != (raw.Mode != AskScopeRoute):
		return AskScopeRecord{}, fmt.Errorf("the question's %s scope has ignored hints only where its mode lists them", raw.Mode)
	}
	r := AskScopeRecord{Mode: raw.Mode, Opened: *raw.Opened}
	for _, o := range r.Opened {
		switch {
		case !ValidSubgraphName(o.Subgraph):
			return AskScopeRecord{}, fmt.Errorf("the question's scope opened %q, not a subgraph's name", o.Subgraph)
		case !slices.Contains(reasons, o.By):
			return AskScopeRecord{}, fmt.Errorf("the question's %s scope opened %s by %q", r.Mode, o.Subgraph, o.By)
		}
	}
	if raw.Unopened != nil {
		r.Unopened = *raw.Unopened
		if i := slices.IndexFunc(r.Unopened, func(s string) bool { return !ValidSubgraphName(s) }); i >= 0 {
			return AskScopeRecord{}, fmt.Errorf("the question's scope left %q unopened, not a subgraph's name", r.Unopened[i])
		}
	}
	if raw.Ignored != nil {
		r.Ignored = *raw.Ignored
	}
	return r, nil
}
