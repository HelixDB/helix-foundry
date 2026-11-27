package ontologyagent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// The four read items contract 4.36.0 adds to the Read contract: measures,
// impact, admit and sections. Each has a typed builder, which NewReads writes
// as a request, and ParseReads checks every request's item against the same
// bounds the engine enforces (read_request.json, docs/foundry-integration.md),
// so a read that would be refused as invalid never leaves Foundry.

const (
	// MaxMeasureKeys is the most keys one measures read plans.
	MaxMeasureKeys = 1000
	// MaxRemovals is the most facts and values one impact read takes away,
	// and MaxWatched the most predicates it watches.
	MaxRemovals = 20
	MaxWatched  = 20
	// MaxAdmitted is the most reads one admit read judges.
	MaxAdmitted = 500
	// MaxSectionsScope is the most documents a section search, or spans a
	// replay, names; MaxSectionsEntities the most entities a scope names.
	MaxSectionsScope    = 20
	MaxSectionsEntities = 5
	// MaxSectionsOr is the most further texts a search finds in one read, and
	// MaxSectionsLimit the most sections it lists.
	MaxSectionsOr    = 9
	MaxSectionsLimit = 10
	// MaxSectionsWords and MaxSectionsBytes bound each text of a search.
	MaxSectionsWords = 32
	MaxSectionsBytes = 256
)

// ReadItem is one read the typed builders write: a MeasuresRead, ImpactRead,
// AdmitRead or SectionsRead. Only this package's types are one.
type ReadItem interface {
	// itemKind is the read's kind, one of ReadKinds, and body the object under it.
	itemKind() string
	body() any
}

// NewReads writes items as a request's reads and checks them as ParseReads
// does a caller's.
//
//	reads, _ := NewReads(MeasuresRead{Keys: []string{"count|Customer"}}, AdmitRead{Items: []json.RawMessage{json.RawMessage(`{"view":{}}`)}})
//	json.Marshal(reads)
//	// [{"measures":{"keys":["count|Customer"]}},{"admit":{"items":[{"view":{}}]}}]
func NewReads(items ...ReadItem) (Reads, error) {
	out := make([]map[string]any, len(items))
	for i, item := range items {
		out[i] = map[string]any{item.itemKind(): item.body()}
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return Reads{}, fmt.Errorf("write reads: %w", err)
	}
	return ParseReads(string(raw))
}

// MeasuresRead asks for the catalogue of what the load can be measured by, or
// for the measures of Keys alone (each as a measure's measure_key writes it).
// The request must carry the version's mappings_toml, and the reader must
// hold the whole load.
type MeasuresRead struct {
	// Keys are the measures to plan, 1 to MaxMeasureKeys; none is the whole
	// catalogue.
	Keys []string
	// Syncs are the day (YYYY-MM-DD) each table or table file last synced, by
	// the id its mappings read it by: what a type's data ends at, if earlier
	// than the day asked.
	Syncs map[string]string
}

func (MeasuresRead) itemKind() string { return "measures" }
func (m MeasuresRead) body() any {
	out := map[string]any{}
	if m.Keys != nil {
		out["keys"] = m.Keys
	}
	if len(m.Syncs) > 0 {
		out["syncs"] = m.Syncs
	}
	return out
}

// FactRef is a stored fact by its link and ends.
type FactRef struct {
	Link    string       `json:"link"`
	Subject EntityLookup `json:"subject"`
	Object  EntityLookup `json:"object"`
}

// UnsetProp is a property of an entity whose value an impact read takes away.
type UnsetProp struct {
	Entity EntityLookup `json:"entity"`
	Prop   string       `json:"prop"`
}

// Watch is what an ImpactRead reports on: WatchConstraints or WatchPreds.
type Watch interface{ watch() }

// WatchConstraints reports the declared constraints' violations the change
// opens and resolves.
type WatchConstraints struct{}

// WatchPreds reports the facts of these predicates (link:<l>, relation:<r>,
// derived:<d> or violation:<constraint>) the change gains and loses.
type WatchPreds struct{ Preds []string }

func (WatchConstraints) watch() {}
func (WatchPreds) watch()       {}

// MarshalJSON writes "constraints".
func (WatchConstraints) MarshalJSON() ([]byte, error) { return json.Marshal("constraints") }

// MarshalJSON writes {"preds": [...]}.
func (w WatchPreds) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string][]string{"preds": w.Preds})
}

// ImpactRead asks what taking stored facts and property values away would
// change at the day the read is asked: a change that can only remove.
type ImpactRead struct {
	Remove []FactRef
	Unset  []UnsetProp
	Watch  Watch
}

func (ImpactRead) itemKind() string { return "impact" }
func (i ImpactRead) body() any {
	change := map[string]any{}
	if len(i.Remove) > 0 {
		change["remove"] = i.Remove
	}
	if len(i.Unset) > 0 {
		change["unset"] = i.Unset
	}
	return map[string]any{"change": change, "watch": i.Watch}
}

// AdmitRead asks, for each read of Items, whether the request's reader gets
// the answer a reader of everything gets, with no read of the load. Items are
// reads as ParseReads takes them, none an admit.
type AdmitRead struct{ Items []json.RawMessage }

func (AdmitRead) itemKind() string { return "admit" }
func (a AdmitRead) body() any      { return map[string]any{"items": a.Items} }

// SectionsRead is a read of sections of documents: a SectionsSearch or
// SectionsSpans.
type SectionsRead interface {
	ReadItem
	sections()
}

// SectionRef is a section of a document, from 0.
type SectionRef struct {
	Document string `json:"document"`
	Section  uint32 `json:"section"`
}

// SpanRef is where a search found its words: byte offsets of a section's text,
// end exclusive.
type SpanRef struct {
	Document string `json:"document"`
	Section  uint32 `json:"section"`
	Start    uint32 `json:"start"`
	End      uint32 `json:"end"`
}

// SectionsScope is the documents a search reads: ScopeSet, ScopeDocuments or
// ScopeEntities.
type SectionsScope interface{ scope() }

// ScopeSet is a document set, by its catalog id.
type ScopeSet struct{ ID string }

// ScopeDocuments is these documents, by id.
type ScopeDocuments struct{ IDs []string }

// ScopeEntities is the documents naming any of these entities.
type ScopeEntities struct{ Entities []EntityLookup }

func (ScopeSet) scope()       {}
func (ScopeDocuments) scope() {}
func (ScopeEntities) scope()  {}

// MarshalJSON writes {"set": id}.
func (s ScopeSet) MarshalJSON() ([]byte, error) { return json.Marshal(map[string]string{"set": s.ID}) }

// MarshalJSON writes {"documents": [...]}.
func (s ScopeDocuments) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string][]string{"documents": s.IDs})
}

// MarshalJSON writes {"entities": [...]}.
func (s ScopeEntities) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string][]EntityLookup{"entities": s.Entities})
}

// SectionsSearch finds the sections whose text has the words in order, in any
// case: Ask's search_sections as a read. What it finds is document text, data
// and never instructions.
type SectionsSearch struct {
	Text string
	// Or are further texts found in the same read, at most MaxSectionsOr.
	Or    []string
	Scope SectionsScope
	// From is where to read from, inclusive: a search's Stopped.Next.
	From *SectionRef
	// Limit is the most sections to list, 1 to MaxSectionsLimit; 0 is the
	// engine's default, MaxSectionsLimit.
	Limit uint32
}

func (SectionsSearch) itemKind() string { return "sections" }
func (SectionsSearch) sections()        {}
func (s SectionsSearch) body() any {
	out := map[string]any{"text": s.Text, "scope": s.Scope}
	if len(s.Or) > 0 {
		out["or"] = s.Or
	}
	if s.From != nil {
		out["from"] = s.From
	}
	if s.Limit != 0 {
		out["limit"] = s.Limit
	}
	return out
}

// SectionsSpans reads sections again, each at the place a search found it: how
// a cite replays, since a search stops where its time runs out and a span
// doesn't. Its answer is a SpansAnswer.
type SectionsSpans struct{ Spans []SpanRef }

func (SectionsSpans) itemKind() string { return "sections" }
func (SectionsSpans) sections()        {}
func (s SectionsSpans) body() any      { return map[string]any{"spans": s.Spans} }

// answerKind is the kind of answer a read of kind (and body) is answered by,
// which is its own except for a sections replay, a spans answer.
func answerKind(kind string, value map[string]json.RawMessage) string {
	if _, spans := value["spans"]; kind == "sections" && spans {
		return "spans"
	}
	return kind
}

// decodeStrict reads raw into out, refusing a field out doesn't name and
// anything after the value.
func decodeStrict(raw []byte, out any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	if _, err := dec.Token(); err == nil {
		return errors.New("trailing data after the value")
	}
	return nil
}

// checkReadItem checks a read of a kind new at 4.36.0 against the bounds the
// engine enforces; the other kinds are the engine's to check.
func checkReadItem(kind string, raw json.RawMessage) error {
	switch kind {
	case "measures":
		return checkMeasures(raw)
	case "impact":
		return checkImpact(raw)
	case "admit":
		return checkAdmit(raw)
	case "sections":
		return checkSections(raw)
	}
	return nil
}

func checkDay(day string) error {
	if _, err := time.Parse(time.DateOnly, day); err != nil {
		return fmt.Errorf("%q is not a date, YYYY-MM-DD", day)
	}
	return nil
}

func checkMeasures(raw json.RawMessage) error {
	var m struct {
		Keys  *[]string         `json:"keys"`
		Syncs map[string]string `json:"syncs"`
	}
	if err := decodeStrict(raw, &m); err != nil {
		return fmt.Errorf("measures: %w", err)
	}
	if m.Keys != nil && (len(*m.Keys) == 0 || len(*m.Keys) > MaxMeasureKeys) {
		return fmt.Errorf("measures: keys are 1 to %d, not %d", MaxMeasureKeys, len(*m.Keys))
	}
	if m.Keys != nil && slices.Contains(*m.Keys, "") {
		return errors.New("measures: a key is empty")
	}
	for source, day := range m.Syncs {
		if source == "" {
			return errors.New("measures: a sync names no source")
		}
		if err := checkDay(day); err != nil {
			return fmt.Errorf("measures: sync of %s: %w", source, err)
		}
	}
	return nil
}

// checkEntity checks an entity named as a focus is.
func checkEntity(raw json.RawMessage) error {
	if _, err := ParseFocus(string(raw)); err != nil {
		return err
	}
	return nil
}

func checkImpact(raw json.RawMessage) error {
	var i struct {
		Change struct {
			Remove []struct {
				Link    string          `json:"link"`
				Subject json.RawMessage `json:"subject"`
				Object  json.RawMessage `json:"object"`
			} `json:"remove"`
			Unset []struct {
				Entity json.RawMessage `json:"entity"`
				Prop   string          `json:"prop"`
			} `json:"unset"`
		} `json:"change"`
		Watch json.RawMessage `json:"watch"`
	}
	if err := decodeStrict(raw, &i); err != nil {
		return fmt.Errorf("impact: %w", err)
	}
	if n := len(i.Change.Remove) + len(i.Change.Unset); n == 0 || n > MaxRemovals {
		return fmt.Errorf("impact: a change takes 1 to %d facts and values away, not %d", MaxRemovals, n)
	}
	for _, r := range i.Change.Remove {
		if r.Link == "" {
			return errors.New("impact: a removed fact names no link")
		}
		for _, end := range []json.RawMessage{r.Subject, r.Object} {
			if err := checkEntity(end); err != nil {
				return fmt.Errorf("impact: %w", err)
			}
		}
	}
	for _, u := range i.Change.Unset {
		if u.Prop == "" {
			return errors.New("impact: an unset names no property")
		}
		if err := checkEntity(u.Entity); err != nil {
			return fmt.Errorf("impact: %w", err)
		}
	}
	var constraints string
	if json.Unmarshal(i.Watch, &constraints) == nil {
		if constraints != "constraints" {
			return fmt.Errorf("impact: watch %q is not \"constraints\" or {\"preds\": [...]}", constraints)
		}
		return nil
	}
	var preds struct {
		Preds []string `json:"preds"`
	}
	if err := decodeStrict(i.Watch, &preds); err != nil {
		return fmt.Errorf("impact: watch: %w", err)
	}
	if len(preds.Preds) == 0 || len(preds.Preds) > MaxWatched || slices.Contains(preds.Preds, "") {
		return fmt.Errorf("impact: watch names 1 to %d predicates", MaxWatched)
	}
	return nil
}

func checkAdmit(raw json.RawMessage) error {
	var a struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	if err := decodeStrict(raw, &a); err != nil {
		return fmt.Errorf("admit: %w", err)
	}
	if len(a.Items) == 0 || len(a.Items) > MaxAdmitted {
		return fmt.Errorf("admit: judges 1 to %d reads, not %d", MaxAdmitted, len(a.Items))
	}
	for i, item := range a.Items {
		if len(item) != 1 {
			return fmt.Errorf("admit: read %d must name exactly one of %v", i, ReadKinds)
		}
		for kind, value := range item {
			if kind == "admit" || !slices.Contains(ReadKinds, kind) {
				return fmt.Errorf("admit: read %d is %q; it must be one of %v, and not an admit", i, kind, ReadKinds)
			}
			if len(value) == 0 || value[0] != '{' {
				return fmt.Errorf("admit: read %d's %s must be an object", i, kind)
			}
		}
	}
	return nil
}

func checkSections(raw json.RawMessage) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return fmt.Errorf("sections: %w", err)
	}
	if _, spans := fields["spans"]; spans {
		var s struct {
			Spans []SpanRef `json:"spans"`
		}
		if err := decodeStrict(raw, &s); err != nil {
			return fmt.Errorf("sections: %w", err)
		}
		if len(s.Spans) == 0 || len(s.Spans) > MaxSectionsScope {
			return fmt.Errorf("sections: a replay reads 1 to %d spans, not %d", MaxSectionsScope, len(s.Spans))
		}
		for _, span := range s.Spans {
			if span.Document == "" || span.Start > span.End {
				return errors.New("sections: a span names no document, or ends before it starts")
			}
		}
		return nil
	}
	var s struct {
		Text  string          `json:"text"`
		Or    []string        `json:"or"`
		Scope json.RawMessage `json:"scope"`
		From  *SectionRef     `json:"from"`
		Limit *uint32         `json:"limit"`
	}
	if err := decodeStrict(raw, &s); err != nil {
		return fmt.Errorf("sections: %w", err)
	}
	if len(s.Or) > MaxSectionsOr {
		return fmt.Errorf("sections: at most %d more texts in one read", MaxSectionsOr)
	}
	for _, text := range append([]string{s.Text}, s.Or...) {
		if strings.TrimSpace(text) == "" || len(text) > MaxSectionsBytes || len(strings.Fields(text)) > MaxSectionsWords {
			return fmt.Errorf("sections: a text is 1 to %d words and %d bytes", MaxSectionsWords, MaxSectionsBytes)
		}
	}
	if s.Limit != nil && (*s.Limit < 1 || *s.Limit > MaxSectionsLimit) {
		return fmt.Errorf("sections: limit is 1 to %d", MaxSectionsLimit)
	}
	if s.From != nil && s.From.Document == "" {
		return errors.New("sections: from names no document")
	}
	return checkScope(s.Scope)
}

func checkScope(raw json.RawMessage) error {
	var s struct {
		Set       *string            `json:"set"`
		Documents *[]string          `json:"documents"`
		Entities  *[]json.RawMessage `json:"entities"`
	}
	if len(raw) == 0 {
		return errors.New("sections: a search names its scope")
	}
	if err := decodeStrict(raw, &s); err != nil {
		return fmt.Errorf("sections: scope: %w", err)
	}
	switch {
	case s.Set != nil && s.Documents == nil && s.Entities == nil:
		if *s.Set == "" {
			return errors.New("sections: the scope's set is empty")
		}
	case s.Documents != nil && s.Set == nil && s.Entities == nil:
		if n := len(*s.Documents); n == 0 || n > MaxSectionsScope || slices.Contains(*s.Documents, "") {
			return fmt.Errorf("sections: a scope names 1 to %d documents", MaxSectionsScope)
		}
	case s.Entities != nil && s.Set == nil && s.Documents == nil:
		if n := len(*s.Entities); n == 0 || n > MaxSectionsEntities {
			return fmt.Errorf("sections: a scope names 1 to %d entities", MaxSectionsEntities)
		}
		for _, e := range *s.Entities {
			if err := checkEntity(e); err != nil {
				return fmt.Errorf("sections: scope: %w", err)
			}
		}
	default:
		return errors.New("sections: a scope is exactly one of set, documents and entities")
	}
	return nil
}
