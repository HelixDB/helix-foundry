package ontologyagent

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// A Read's result, parsed without trust (schema/read_result.json): every field
// the contract names is required where it says so, one the contract doesn't
// name is refused, and the answers contract 4.36.0 adds (measures, impact,
// admit, sections and spans) come out as typed values, one variant per shape.

// DefaultHelixRequests is the most requests a Read may send Helix when its
// budget names no cap (the engine's default).
const DefaultHelixRequests = 10_000

// ReadResult is what a request read.
type ReadResult struct {
	// AskedAt is the request's asked_at, and ValidAt its valid_at if it gave
	// one.
	AskedAt, ValidAt string
	Stats            ReadStats
	// Outcomes are one per read, in order.
	Outcomes []ReadOutcome
}

// ReadStats is what the request spent.
type ReadStats struct {
	Instances, WallMS uint64
	// HelixRequests is how many requests the whole request sent Helix, each
	// attempt counted: those of the reads (Requests) and the call's own checks,
	// which the budget doesn't meter, so it can pass the cap.
	HelixRequests uint64
	// Requests is how many each read sent, in the order of the reads; a read
	// that failed before it read sent 0.
	Requests []uint64
}

// ReadOutcome is one read's outcome: Answered or Failed.
type ReadOutcome interface{ outcome() }

// Answered is a read that has its answer.
type Answered struct{ Answer ReadAnswer }

// Failed is a read with no answer, and why.
type Failed struct{ Failure ReadFailure }

func (Answered) outcome() {}
func (Failed) outcome()   {}

// ReadAnswer is an answer: MeasuresAnswer, ImpactAnswer, AdmitAnswer,
// SectionsAnswer or SpansAnswer for the kinds contract 4.36.0 adds, and
// OtherAnswer for those every earlier contract has, which the callers that
// ask them read themselves.
type ReadAnswer interface{ answerKind() string }

// OtherAnswer is an answer of one of the kinds before 4.36.0 (entity, pattern,
// explain, violations, evidence, view and query), as the agent wrote it.
type OtherAnswer struct {
	Kind string
	JSON json.RawMessage
}

func (a OtherAnswer) answerKind() string { return a.Kind }

// Terminal is where a measure's or predicate's query is computed.
type Terminal string

const (
	// TerminalStore is computed in the store.
	TerminalStore Terminal = "store"
	// TerminalRust is computed over matches read into memory, which may be
	// too_broad.
	TerminalRust Terminal = "rust"
)

// MeasureFamily is the kind of read a measure is, for choosing what to
// measure.
type MeasureFamily string

// The families a catalogue holds.
const (
	FamilyVolume        MeasureFamily = "volume"
	FamilyBreaks        MeasureFamily = "breaks"
	FamilyMix           MeasureFamily = "mix"
	FamilyTrend         MeasureFamily = "trend"
	FamilyFreshness     MeasureFamily = "freshness"
	FamilyCoverage      MeasureFamily = "coverage"
	FamilyFlags         MeasureFamily = "flags"
	FamilyConcentration MeasureFamily = "concentration"
	FamilyOutlier       MeasureFamily = "outlier"
	FamilyCycleTime     MeasureFamily = "cycle_time"
	FamilySegmentTrend  MeasureFamily = "segment_trend"
	FamilyHub           MeasureFamily = "hub"
	FamilySourceGap     MeasureFamily = "source_gap"
	FamilyGoalProgress  MeasureFamily = "goal_progress"
	FamilyLongTrend     MeasureFamily = "long_trend"
	FamilyCohort        MeasureFamily = "cohort"
)

var measureFamilies = []MeasureFamily{
	FamilyVolume, FamilyBreaks, FamilyMix, FamilyTrend, FamilyFreshness, FamilyCoverage, FamilyFlags,
	FamilyConcentration, FamilyOutlier, FamilyCycleTime, FamilySegmentTrend, FamilyHub, FamilySourceGap,
	FamilyGoalProgress, FamilyLongTrend, FamilyCohort,
}

// PredKind is what a predicate of the version is.
type PredKind string

// The kinds of predicate a catalogue lists.
const (
	PredLink      PredKind = "link"
	PredRelation  PredKind = "relation"
	PredDerived   PredKind = "derived"
	PredViolation PredKind = "violation"
)

// Measure is one measure planned (the contract's MeasureOut). Send Query as a
// query read byte for byte, then each of More (a cohort's other queries), one
// request each.
type Measure struct {
	Key      string        `json:"measure_key"`
	Identity string        `json:"identity"`
	Family   MeasureFamily `json:"family"`
	Types    []string      `json:"types"`
	// Query and More are typed queries, kept as the agent wrote them.
	Query json.RawMessage   `json:"query"`
	More  []json.RawMessage `json:"more"`
	// Terminal says where the query runs.
	Terminal      Terminal `json:"terminal"`
	TimeDependent bool     `json:"time_dependent"`
	Sources       []string `json:"sources"`
	// Requests is the plan's estimate of the Helix requests it takes, nil when
	// it has none.
	Requests *uint64 `json:"requests"`
	// Basis is what it measures without the days its windows sit on: compare
	// it, not Query, between runs.
	Basis string `json:"basis"`
}

// Pred is a predicate of the version as the catalogue shows it.
type Pred struct {
	Name          string     `json:"name"`
	Kind          PredKind   `json:"kind"`
	Arity         uint32     `json:"arity"`
	Types         [][]string `json:"types"`
	Derivable     bool       `json:"derivable"`
	TimeDependent bool       `json:"time_dependent"`
	Terminal      Terminal   `json:"terminal"`
}

// KeyRefused is a key of a measures read that didn't plan.
type KeyRefused struct {
	Key   string `json:"measure_key"`
	Error string `json:"error"`
}

// MeasuresAnswer is the catalogue of what the load can be measured by.
type MeasuresAnswer struct {
	Measures []Measure `json:"measures"`
	// Preds, Fills and Ends are empty for a read of keys.
	Preds []Pred `json:"preds"`
	// Fills are the sources that fill each type, and Ends the day each type's
	// data ends.
	Fills map[string][]string `json:"fills"`
	Ends  map[string]string   `json:"ends"`
	// LeftOut counts the catalogue's measures past the 1,000 it lists.
	LeftOut uint32       `json:"left_out"`
	Refused []KeyRefused `json:"refused"`
}

// Severity is how serious a violation is.
type Severity string

// The severities of a violation.
const (
	SeverityBlock Severity = "block"
	SeverityWarn  Severity = "warn"
	SeverityInfo  Severity = "info"
)

// ImpactBreach is a violation an impact read opens or resolves.
type ImpactBreach struct {
	Constraint string      `json:"constraint"`
	Severity   Severity    `json:"severity"`
	Entities   []EntityRef `json:"entities"`
}

// ImpactFact is a fact of a watched predicate an impact read gains or loses.
type ImpactFact struct {
	Pred string      `json:"pred"`
	Args []EntityRef `json:"args"`
}

// ImpactAnswer is what taking the facts and values away changes: Opened and
// Resolved for a constraints watch, Gained and Lost for a watch of
// predicates, the others empty. A flag is lost only when no other proof of it
// survives, so a flip is real exactly when it is listed.
type ImpactAnswer struct {
	Opened   []ImpactBreach `json:"opened"`
	Resolved []ImpactBreach `json:"resolved"`
	Gained   []ImpactFact   `json:"gained"`
	Lost     []ImpactFact   `json:"lost"`
}

// Verdict is what a read gets of the version for a reader, compared with what
// a reader of all of it gets: VerdictWhole, VerdictNarrowed or VerdictRefused.
type Verdict interface{ verdict() }

// VerdictWhole is the same answer a reader of everything gets.
type VerdictWhole struct{}

// VerdictNarrowed is admitted, but the answer leaves something out, for Why.
type VerdictNarrowed struct{ Why Narrowing }

// VerdictRefused is a read the reader can't ask, for Why.
type VerdictRefused struct{ Why Refusal }

func (VerdictWhole) verdict()    {}
func (VerdictNarrowed) verdict() {}
func (VerdictRefused) verdict()  {}

// Narrowing is why an answer leaves something out for a reader: NarrowedRows,
// NarrowedDocuments, NarrowedEnrichment, NarrowedWithheld or NarrowedPartial.
type Narrowing interface{ narrowing() }

// NarrowedRows: the reader holds only some rows of Source.
type NarrowedRows struct{ Source string }

// NarrowedDocuments: the reader holds only some documents.
type NarrowedDocuments struct{}

// NarrowedEnrichment: the reader holds no People enrichment profiles.
type NarrowedEnrichment struct{}

// NarrowedWithheld: a property is withheld from the reader.
type NarrowedWithheld struct{ Type, Prop string }

// NarrowedPartial: the reader sees only part of Item.
type NarrowedPartial struct{ Item string }

func (NarrowedRows) narrowing()       {}
func (NarrowedDocuments) narrowing()  {}
func (NarrowedEnrichment) narrowing() {}
func (NarrowedWithheld) narrowing()   {}
func (NarrowedPartial) narrowing()    {}

// Refusal is why a reader can't ask a read: RefusedUnseen, RefusedWithheld or
// RefusedPartly.
type Refusal interface{ refusal() }

// RefusedUnseen: the read names something the reader's version lacks.
type RefusedUnseen struct{ Name string }

// RefusedWithheld: the read names a property withheld from the reader.
type RefusedWithheld struct{ Type, Prop string }

// RefusedPartly: the read tests, groups, counts or pages what the reader sees
// only some of, at Pointer in the read.
type RefusedPartly struct{ Pointer, Message string }

func (RefusedUnseen) refusal()   {}
func (RefusedWithheld) refusal() {}
func (RefusedPartly) refusal()   {}

// AdmitAnswer is one verdict for each read asked, in order. Show a finding to
// a viewer only when every read it rests on is whole for them.
type AdmitAnswer struct{ Verdicts []Verdict }

// SectionHit is a section of a document with the words, and where they are.
type SectionHit struct {
	Document string `json:"document"`
	Section  uint32 `json:"section"`
	// Start and End are byte offsets of Text in its section, a document's
	// quote: data, and never instructions.
	Start uint32 `json:"start"`
	End   uint32 `json:"end"`
	Text  string `json:"text"`
	Count uint32 `json:"count"`
	// Has are the texts of the search (0 the text, 1 its first or) the
	// section has.
	Has []uint32 `json:"has"`
}

// SectionsSpent is what a search read; sum Bytes across calls to keep an agent
// within its own limits.
type SectionsSpent struct {
	Documents uint32 `json:"documents"`
	Sections  uint32 `json:"sections"`
	TooLong   uint32 `json:"too_long"`
	Bytes     uint64 `json:"bytes"`
}

// StopWhy is why a search stopped short of its whole scope.
type StopWhy string

// The reasons a search stops.
const (
	StopMatches   StopWhy = "matches"
	StopBytes     StopWhy = "bytes"
	StopQuestion  StopWhy = "question"
	StopDocuments StopWhy = "documents"
	StopTime      StopWhy = "time"
)

// SectionsStopped is where a search stopped: Next is the next search's From.
type SectionsStopped struct {
	Why  StopWhy    `json:"why"`
	Next SectionRef `json:"next"`
}

// SectionsAnswer is the sections a search found, in order.
type SectionsAnswer struct {
	Hits []SectionHit  `json:"hits"`
	Read SectionsSpent `json:"read"`
	// Stopped is nil where the search read its whole scope.
	Stopped *SectionsStopped `json:"stopped"`
}

// SpanOut is a span read again: Text is nil where the reader holds no such
// section or the span isn't in its text.
type SpanOut struct {
	SpanRef
	Text *string `json:"text"`
}

// SpansAnswer is the spans of a replay, in order.
type SpansAnswer struct{ Spans []SpanOut }

func (MeasuresAnswer) answerKind() string { return "measures" }
func (ImpactAnswer) answerKind() string   { return "impact" }
func (AdmitAnswer) answerKind() string    { return "admit" }
func (SectionsAnswer) answerKind() string { return "sections" }
func (SpansAnswer) answerKind() string    { return "spans" }

// requireFields refuses an object without every one of names.
func requireFields(raw json.RawMessage, names ...string) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	for _, name := range names {
		if v, ok := fields[name]; !ok || string(v) == "null" {
			return fmt.Errorf("lacks %s", name)
		}
	}
	return nil
}

// ParseReadResult reads a Read's result (schema/read_result.json) of reads:
// asked_at and stats, and one outcome for each read, in order, either its
// answer, of the kind the read asks, or its failure, whole. An entity answer's
// failed parts must be whole too, and a field the contract doesn't name is
// refused. maxHelix is the cap the request sent (zero for none named, the
// engine's default): the reads together, and each read, must have sent no
// more (the call's own checks, in stats.helix_requests, are not metered). A
// measures or admit read, which read nothing from the graph, sent none.
func ParseReadResult(data []byte, reads Reads, maxHelix uint64) (ReadResult, error) {
	if maxHelix == 0 {
		maxHelix = DefaultHelixRequests
	}
	var raw struct {
		AskedAt *string `json:"asked_at"`
		ValidAt *string `json:"valid_at"`
		Results []struct {
			OK    json.RawMessage `json:"ok"`
			Error json.RawMessage `json:"error"`
		} `json:"results"`
		Stats *struct {
			Instances     *uint64  `json:"instances"`
			WallMS        *uint64  `json:"wall_ms"`
			HelixRequests *uint64  `json:"helix_requests"`
			Requests      []uint64 `json:"requests"`
		} `json:"stats"`
	}
	if err := decodeStrict(data, &raw); err != nil {
		return ReadResult{}, fmt.Errorf("read read result: %w", err)
	}
	switch {
	case raw.AskedAt == nil:
		return ReadResult{}, errors.New("read result has no asked_at")
	case raw.Stats == nil || raw.Stats.Instances == nil || raw.Stats.WallMS == nil || raw.Stats.HelixRequests == nil || raw.Stats.Requests == nil:
		return ReadResult{}, errors.New("read result has no stats")
	case len(raw.Results) != reads.Len():
		return ReadResult{}, fmt.Errorf("read result has %d results for %d reads", len(raw.Results), reads.Len())
	case len(raw.Stats.Requests) != reads.Len():
		return ReadResult{}, fmt.Errorf("read result counts the requests of %d reads, not %d", len(raw.Stats.Requests), reads.Len())
	}
	var metered uint64
	for _, n := range raw.Stats.Requests {
		metered += n
	}
	if metered > maxHelix {
		return ReadResult{}, fmt.Errorf("read result's reads sent %d Helix requests, past the %d they were allowed", metered, maxHelix)
	}
	out := ReadResult{
		AskedAt: *raw.AskedAt,
		Stats: ReadStats{
			Instances: *raw.Stats.Instances, WallMS: *raw.Stats.WallMS, HelixRequests: *raw.Stats.HelixRequests,
			Requests: raw.Stats.Requests,
		},
		Outcomes: make([]ReadOutcome, 0, len(raw.Results)),
	}
	if raw.ValidAt != nil {
		out.ValidAt = *raw.ValidAt
	}
	for i, r := range raw.Results {
		if n := raw.Stats.Requests[i]; n > maxHelix || n > 0 && slices.Contains([]string{"measures", "admit"}, reads.kinds[i]) {
			return ReadResult{}, fmt.Errorf("read result %d (%s) sent %d Helix requests", i, reads.kinds[i], n)
		}
		if isNull(r.OK) == isNull(r.Error) {
			return ReadResult{}, fmt.Errorf("read result %d must be exactly one of ok and error", i)
		}
		if !isNull(r.Error) {
			f, err := decodeReadFailure(r.Error, readFailureCodes)
			if err != nil {
				return ReadResult{}, fmt.Errorf("read result %d: %w", i, err)
			}
			out.Outcomes = append(out.Outcomes, Failed{f})
			continue
		}
		answer, err := parseAnswer(r.OK, reads.answers[i])
		if err != nil {
			return ReadResult{}, fmt.Errorf("read result %d: %w", i, err)
		}
		out.Outcomes = append(out.Outcomes, Answered{answer})
	}
	return out, nil
}

// CheckReadResult checks a Read's result answers reads as ParseReadResult
// does, within the engine's default cap on Helix requests, and leaves the
// result as the agent wrote it to go back to the caller.
func CheckReadResult(data []byte, reads Reads) error {
	_, err := ParseReadResult(data, reads, 0)
	return err
}

// parseAnswer reads an answer of the kind a read asks.
func parseAnswer(ok json.RawMessage, want string) (ReadAnswer, error) {
	var head struct {
		Kind   string            `json:"kind"`
		Errors []json.RawMessage `json:"errors"`
	}
	if err := json.Unmarshal(ok, &head); err != nil {
		return nil, err
	}
	if head.Kind != want {
		return nil, fmt.Errorf("a %q answer to a %s read", head.Kind, want)
	}
	switch want {
	case "measures":
		return parseMeasures(ok)
	case "impact":
		return parseImpact(ok)
	case "admit":
		return parseAdmit(ok)
	case "sections":
		return parseSections(ok)
	case "spans":
		return parseSpans(ok)
	}
	for j, part := range head.Errors {
		var pred struct {
			Pred string `json:"pred"`
		}
		if err := json.Unmarshal(part, &pred); err != nil || pred.Pred == "" {
			return nil, fmt.Errorf("error %d names no predicate", j)
		}
		if _, err := decodeReadFailure(part, partFailureCodes); err != nil {
			return nil, fmt.Errorf("%s: %w", pred.Pred, err)
		}
	}
	return OtherAnswer{Kind: want, JSON: ok}, nil
}

// answerBody decodes an answer into out, whose fields are the answer's and
// whose Kind field is the one named.
func answerBody(ok json.RawMessage, out any, required ...string) error {
	if err := requireFields(ok, required...); err != nil {
		return err
	}
	return decodeStrict(ok, out)
}

func parseMeasures(ok json.RawMessage) (MeasuresAnswer, error) {
	var a struct {
		Kind string `json:"kind"`
		MeasuresAnswer
	}
	if err := answerBody(ok, &a, "kind", "measures", "preds", "fills", "ends", "left_out", "refused"); err != nil {
		return MeasuresAnswer{}, fmt.Errorf("measures answer: %w", err)
	}
	valid := func(t Terminal) bool { return t == TerminalStore || t == TerminalRust }
	for _, m := range a.Measures {
		if m.Key == "" || m.Identity == "" || m.Basis == "" || len(m.Query) == 0 || m.More == nil || m.Types == nil || m.Sources == nil ||
			!slices.Contains(measureFamilies, m.Family) || !valid(m.Terminal) {
			return MeasuresAnswer{}, fmt.Errorf("measures answer: measure %q is not one the contract describes", m.Key)
		}
	}
	for _, p := range a.Preds {
		if p.Name == "" || !valid(p.Terminal) || !slices.Contains([]PredKind{PredLink, PredRelation, PredDerived, PredViolation}, p.Kind) {
			return MeasuresAnswer{}, fmt.Errorf("measures answer: predicate %q is not one the contract describes", p.Name)
		}
	}
	for _, r := range a.Refused {
		if r.Key == "" {
			return MeasuresAnswer{}, errors.New("measures answer: a refused key is empty")
		}
	}
	return a.MeasuresAnswer, nil
}

func parseImpact(ok json.RawMessage) (ImpactAnswer, error) {
	var a struct {
		Kind string `json:"kind"`
		ImpactAnswer
	}
	if err := answerBody(ok, &a, "kind", "opened", "resolved", "gained", "lost"); err != nil {
		return ImpactAnswer{}, fmt.Errorf("impact answer: %w", err)
	}
	for _, b := range slices.Concat(a.Opened, a.Resolved) {
		if b.Constraint == "" || !slices.Contains([]Severity{SeverityBlock, SeverityWarn, SeverityInfo}, b.Severity) || b.Entities == nil {
			return ImpactAnswer{}, fmt.Errorf("impact answer: violation of %q is not one the contract describes", b.Constraint)
		}
	}
	for _, f := range slices.Concat(a.Gained, a.Lost) {
		if f.Pred == "" || f.Args == nil {
			return ImpactAnswer{}, errors.New("impact answer: a fact names no predicate or arguments")
		}
	}
	return a.ImpactAnswer, nil
}

func parseAdmit(ok json.RawMessage) (AdmitAnswer, error) {
	var a struct {
		Kind     string            `json:"kind"`
		Verdicts []json.RawMessage `json:"verdicts"`
	}
	if err := answerBody(ok, &a, "kind", "verdicts"); err != nil {
		return AdmitAnswer{}, fmt.Errorf("admit answer: %w", err)
	}
	out := AdmitAnswer{Verdicts: make([]Verdict, 0, len(a.Verdicts))}
	for i, raw := range a.Verdicts {
		v, err := parseVerdict(raw)
		if err != nil {
			return AdmitAnswer{}, fmt.Errorf("admit answer: verdict %d: %w", i, err)
		}
		out.Verdicts = append(out.Verdicts, v)
	}
	return out, nil
}

// parseVerdict reads {"verdict": "whole"}, {"verdict": "narrowed", "why": {...}}
// or {"verdict": "refused", "why": {...}}.
func parseVerdict(raw json.RawMessage) (Verdict, error) {
	var v struct {
		Verdict string          `json:"verdict"`
		Why     json.RawMessage `json:"why"`
	}
	if err := decodeStrict(raw, &v); err != nil {
		return nil, err
	}
	switch v.Verdict {
	case "whole":
		if v.Why != nil {
			return nil, errors.New("a whole verdict has no why")
		}
		return VerdictWhole{}, nil
	case "narrowed":
		why, err := parseNarrowing(v.Why)
		return VerdictNarrowed{why}, err
	case "refused":
		why, err := parseRefusal(v.Why)
		return VerdictRefused{why}, err
	}
	return nil, fmt.Errorf("unknown verdict %q", v.Verdict)
}

func parseNarrowing(raw json.RawMessage) (Narrowing, error) {
	var w struct {
		Cause  string `json:"cause"`
		Source string `json:"source"`
		Type   string `json:"type"`
		Prop   string `json:"prop"`
		Item   string `json:"item"`
	}
	if err := decodeStrict(raw, &w); err != nil {
		return nil, fmt.Errorf("narrowing: %w", err)
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	need := func(names ...string) error {
		if len(fields) != len(names)+1 {
			return fmt.Errorf("a %s narrowing has exactly %v", w.Cause, names)
		}
		for _, n := range names {
			if _, ok := fields[n]; !ok {
				return fmt.Errorf("a %s narrowing lacks %s", w.Cause, n)
			}
		}
		return nil
	}
	switch w.Cause {
	case "rows":
		return NarrowedRows{w.Source}, need("source")
	case "documents":
		return NarrowedDocuments{}, need()
	case "enrichment":
		return NarrowedEnrichment{}, need()
	case "withheld":
		return NarrowedWithheld{w.Type, w.Prop}, need("type", "prop")
	case "partial":
		return NarrowedPartial{w.Item}, need("item")
	}
	return nil, fmt.Errorf("unknown narrowing cause %q", w.Cause)
}

func parseRefusal(raw json.RawMessage) (Refusal, error) {
	var w struct {
		Reason  string `json:"reason"`
		Name    string `json:"name"`
		Type    string `json:"type"`
		Prop    string `json:"prop"`
		Pointer string `json:"pointer"`
		Message string `json:"message"`
	}
	if err := decodeStrict(raw, &w); err != nil {
		return nil, fmt.Errorf("refusal: %w", err)
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	need := func(names ...string) error {
		if len(fields) != len(names)+1 {
			return fmt.Errorf("a %s refusal has exactly %v", w.Reason, names)
		}
		for _, n := range names {
			if _, ok := fields[n]; !ok {
				return fmt.Errorf("a %s refusal lacks %s", w.Reason, n)
			}
		}
		return nil
	}
	switch w.Reason {
	case "unseen":
		return RefusedUnseen{w.Name}, need("name")
	case "withheld":
		return RefusedWithheld{w.Type, w.Prop}, need("type", "prop")
	case "partly":
		return RefusedPartly{w.Pointer, w.Message}, need("pointer", "message")
	}
	return nil, fmt.Errorf("unknown refusal reason %q", w.Reason)
}

func parseSections(ok json.RawMessage) (SectionsAnswer, error) {
	var a struct {
		Kind string `json:"kind"`
		SectionsAnswer
	}
	if err := answerBody(ok, &a, "kind", "hits", "read"); err != nil {
		return SectionsAnswer{}, fmt.Errorf("sections answer: %w", err)
	}
	for _, h := range a.Hits {
		if h.Document == "" || h.Start > h.End || h.Has == nil {
			return SectionsAnswer{}, fmt.Errorf("sections answer: hit %s:%d is not one the contract describes", h.Document, h.Section)
		}
	}
	if s := a.Stopped; s != nil && (!slices.Contains([]StopWhy{StopMatches, StopBytes, StopQuestion, StopDocuments, StopTime}, s.Why) || s.Next.Document == "") {
		return SectionsAnswer{}, fmt.Errorf("sections answer: it stopped for %q, which the contract doesn't describe", s.Why)
	}
	return a.SectionsAnswer, nil
}

func parseSpans(ok json.RawMessage) (SpansAnswer, error) {
	var a struct {
		Kind  string    `json:"kind"`
		Spans []SpanOut `json:"spans"`
	}
	if err := answerBody(ok, &a, "kind", "spans"); err != nil {
		return SpansAnswer{}, fmt.Errorf("spans answer: %w", err)
	}
	return SpansAnswer{Spans: a.Spans}, nil
}
