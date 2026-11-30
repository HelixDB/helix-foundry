package findings

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// This file is the only place the engine's `measures` and query answers are
// parsed. The shapes are contract 4.36.0's (read_result.json, and the engine's
// measure.rs for the key strings and the queries they plan).

// LoadState names a load as it stood: the load and the newest succeeded graph
// job on it, so an in-place Extract, Apply or Resend is a new state.
type LoadState struct {
	LoadID string
	Rev    uint64
}

// Terminal is where a planned read's return is computed.
type Terminal string

const (
	// TerminalStore computes in the store, at any size.
	TerminalStore Terminal = "store"
	// TerminalRust computes in the engine, over matches within its scan budget.
	TerminalRust Terminal = "rust"
)

// Planned is one measure the engine's `measures` read plans: an opaque key,
// the typed query to send byte for byte, and what it depends on.
type Planned struct {
	Key string
	// Identity is what fingerprints use: Key without a series' or cohort's grain.
	Identity string
	Family   model.FindingFamily
	Types    []string
	Sources  []string
	Query    json.RawMessage
	// More are the other queries of a cohort (oldest first, one request each): Query is its first.
	More []json.RawMessage
	// Basis is a hash of the query with dates replaced by their role: windows and
	// series change their dates every run, so it is what "the mapping changed" compares.
	Basis    string
	Terminal Terminal
	TimeDep  bool
	// Requests is the Helix requests the engine expects it to take, if it says.
	Requests *uint32
}

// Read is the Read item that measures p: {"query": <Query>}, the query byte
// for byte. A cohort has more (Reads).
func (p Planned) Read() json.RawMessage { return queryItem(p.Query) }

// Reads are the Read items that measure p: Read, then one for each of More.
func (p Planned) Reads() []json.RawMessage {
	out := []json.RawMessage{p.Read()}
	for _, q := range p.More {
		out = append(out, queryItem(q))
	}
	return out
}

// SplitCohort is a cohort's reads, one per window (the engine plans them as one measure, oldest first), as measures of
// their own: one request and one answer each, which the plan bounds at 8 KiB (a cohort of a date prop carries the
// engine's exclusions of every imprecise value in each read and its echo, and six of them are not one measure). A
// window's key is the cohort's with the first day of the window, its identity likewise.
//
//	cohort|Company|first_seen_on|year|has:raised:out:FundingRound|2021-01-01
func (p Planned) SplitCohort() ([]Planned, error) {
	parts := KeyParts(p.Key)
	if len(parts) != 5 || parts[0] != "cohort" {
		return nil, fmt.Errorf("cohort %q: not a cohort key", p.Key)
	}
	queries := append([]json.RawMessage{p.Query}, p.More...)
	out := make([]Planned, len(queries))
	for i, q := range queries {
		var read struct {
			Start struct {
				Where []struct {
					Prop  string          `json:"prop"`
					Op    string          `json:"op"`
					Value json.RawMessage `json:"value"`
				} `json:"where"`
			} `json:"start"`
		}
		if err := json.Unmarshal(q, &read); err != nil {
			return nil, fmt.Errorf("cohort %q: read %d: %w", p.Key, i, err)
		}
		from := ""
		for _, w := range read.Start.Where {
			if w.Prop == parts[2] && w.Op == ">=" {
				if err := json.Unmarshal(w.Value, &from); err != nil || from == "" {
					return nil, fmt.Errorf("cohort %q: read %d: the first day of its window is not a string", p.Key, i)
				}
				break
			}
		}
		if from == "" {
			return nil, fmt.Errorf("cohort %q: read %d has no window start on %s", p.Key, i, parts[2])
		}
		w := p
		w.Key, w.Identity, w.Query, w.More = p.Key+"|"+from, p.Identity+"|"+from, q, nil
		if p.Requests != nil {
			r := max(1, (*p.Requests+uint32(len(queries))-1)/uint32(len(queries)))
			w.Requests = &r
		}
		out[i] = w
	}
	return out, nil
}

// CohortOf is the cohort a measure of one of its windows belongs to: its key without the window's first day, and the
// day ("" for a key that is the whole cohort's).
func CohortOf(key string) (cohort, from string) {
	parts := KeyParts(key)
	if len(parts) == 6 && parts[0] == "cohort" {
		return strings.Join(parts[:5], "|"), parts[5]
	}
	return key, ""
}

func queryItem(query json.RawMessage) json.RawMessage {
	out := make([]byte, 0, len(query)+10)
	out = append(out, `{"query":`...)
	out = append(out, query...)
	return append(out, '}')
}

// Plan is the answer of the `measures` read item: the catalogue of what can be
// measured on the current version and load.
type Plan struct {
	Measures []Planned
	// Fills lists, per type, the sources that fill it.
	Fills map[string][]string
	// Ends is, per type, the last day its data is complete: the earlier of the
	// run's day and the oldest sync of a source that fills it.
	Ends map[string]Day
	// LeftOut counts catalogue entries the cap of 1,000 dropped.
	LeftOut uint32
	// Refused are keys the engine would not compile, with why.
	Refused []PlanRefusal
	// Preds describes the version's predicates (flags, derived facts, violations).
	Preds map[string]PredInfo
}

// PlanRefusal is a key the engine refused to plan.
type PlanRefusal struct{ Key, Error string }

// PredInfo is what the engine says about a predicate.
type PredInfo struct {
	Name      string
	Kind      string
	Arity     int
	Derivable bool
	TimeDep   bool
	Terminal  Terminal
	TypeAtoms [][]string
}

// ParsePlan reads the `ok` answer of a `measures` read.
func ParsePlan(answer json.RawMessage) (Plan, error) {
	var a struct {
		Kind     string `json:"kind"`
		Measures []struct {
			Key      string              `json:"measure_key"`
			Identity string              `json:"identity"`
			Family   model.FindingFamily `json:"family"`
			Types    []string            `json:"types"`
			Query    json.RawMessage     `json:"query"`
			More     []json.RawMessage   `json:"more"`
			Terminal Terminal            `json:"terminal"`
			TimeDep  bool                `json:"time_dependent"`
			Sources  []string            `json:"sources"`
			Requests *uint32             `json:"requests"`
			Basis    string              `json:"basis"`
		} `json:"measures"`
		Preds []struct {
			Name      string     `json:"name"`
			Kind      string     `json:"kind"`
			Arity     int        `json:"arity"`
			Types     [][]string `json:"types"`
			Derivable bool       `json:"derivable"`
			TimeDep   bool       `json:"time_dependent"`
			Terminal  Terminal   `json:"terminal"`
		} `json:"preds"`
		Fills   map[string][]string `json:"fills"`
		Ends    map[string]string   `json:"ends"`
		LeftOut uint32              `json:"left_out"`
		Refused []struct {
			Key   string `json:"measure_key"`
			Error string `json:"error"`
		} `json:"refused"`
	}
	if err := json.Unmarshal(answer, &a); err != nil {
		return Plan{}, fmt.Errorf("measures answer: %w", err)
	}
	if a.Kind != "measures" {
		return Plan{}, fmt.Errorf("a %q answer to a measures read", a.Kind)
	}
	plan := Plan{Fills: a.Fills, Ends: make(map[string]Day, len(a.Ends)), LeftOut: a.LeftOut, Preds: map[string]PredInfo{}}
	for _, m := range a.Measures {
		if !m.Family.Valid() || m.Key == "" || m.Identity == "" || len(m.Query) == 0 || (m.Terminal != TerminalStore && m.Terminal != TerminalRust) {
			return Plan{}, fmt.Errorf("measure %q: bad identity, family, query or terminal", m.Key)
		}
		p := Planned{
			Key: m.Key, Identity: m.Identity, Family: m.Family, Types: m.Types, Sources: m.Sources,
			Query: m.Query, More: m.More, Basis: m.Basis, Terminal: m.Terminal, TimeDep: m.TimeDep, Requests: m.Requests,
		}
		if len(p.More) == 0 {
			plan.Measures = append(plan.Measures, p)
			continue
		}
		if KeyParts(p.Key)[0] != "cohort" {
			// only a cohort holds several reads: one odd measure is refused, the rest of the catalogue is still measured
			plan.Refused = append(plan.Refused, PlanRefusal{m.Key, "holds several reads but is no cohort"})
			continue
		}
		cohort, err := p.SplitCohort()
		if err != nil {
			return Plan{}, err
		}
		plan.Measures = append(plan.Measures, cohort...)
	}
	for _, p := range a.Preds {
		plan.Preds[p.Name] = PredInfo{Name: p.Name, Kind: p.Kind, Arity: p.Arity, Derivable: p.Derivable, TimeDep: p.TimeDep, Terminal: p.Terminal, TypeAtoms: p.Types}
	}
	for t, s := range a.Ends {
		d, err := ParseDay(s)
		if err != nil {
			return Plan{}, fmt.Errorf("end of %s: %w", t, err)
		}
		plan.Ends[t] = d
	}
	for _, r := range a.Refused {
		plan.Refused = append(plan.Refused, PlanRefusal{r.Key, r.Error})
	}
	return plan, nil
}

// KeyParts splits an opaque key into its `|`-separated fields, the first its kind
// (count, breaks, values, newest, window, lacks, linked, holds, share, spread, span,
// degree, stated, segmented, series, cohort). Detectors read the fields their
// family documents; nothing else looks inside a key.
func KeyParts(key string) []string { return strings.Split(key, "|") }

// unescapeKey reads a key field the engine wrote with `%XX` for each byte of `%`, `|`, `:` and controls.
func unescapeKey(s string) (string, bool) {
	var out []byte
	for i := 0; i < len(s); i++ {
		if s[i] != '%' {
			out = append(out, s[i])
			continue
		}
		if i+3 > len(s) {
			return "", false
		}
		b, err := strconv.ParseUint(s[i+1:i+3], 16, 8)
		if err != nil {
			return "", false
		}
		out = append(out, byte(b))
		i += 2
	}
	return string(out), utf8.Valid(out)
}

// SegmentedKey is a `segmented|<key>|<prop>|<value>` key: the key it narrows (a window's or a
// series'), and the text prop and value it narrows to.
type SegmentedKey struct {
	Of, Prop, Value string
}

// ParseSegmented reads a segmented key.
//
//	ParseSegmented("segmented|window%7CInvoice%7Cissued_on%7C0|status|overdue")
//	// SegmentedKey{Of: "window|Invoice|issued_on|0", Prop: "status", Value: "overdue"}
func ParseSegmented(key string) (SegmentedKey, bool) {
	parts := KeyParts(key)
	if len(parts) != 4 || parts[0] != "segmented" {
		return SegmentedKey{}, false
	}
	of, ok1 := unescapeKey(parts[1])
	value, ok2 := unescapeKey(parts[3])
	return SegmentedKey{Of: of, Prop: parts[2], Value: value}, ok1 && ok2
}

// SegmentGroup is the identity a finding on a segmented window rests on: the key without its window's back, so the
// five windows of one segment share it. It is "" for any other key.
//
//	SegmentGroup("segmented|window%7CInvoice%7Cissued_on%7C0|status|overdue") // segmented|window%7CInvoice%7Cissued_on|status|overdue
func SegmentGroup(key string) string {
	seg, ok := ParseSegmented(key)
	parts := KeyParts(seg.Of)
	if !ok || len(parts) != 4 || parts[0] != "window" {
		return ""
	}
	return "segmented|" + escapeKey(strings.Join(parts[:3], "|")) + "|" + seg.Prop + "|" + escapeKey(seg.Value)
}

// escapeKey is unescapeKey's inverse: `%XX` for each byte of `%`, `|`, `:` and controls.
func escapeKey(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		if c := s[i]; c == '%' || c == '|' || c == ':' || c < 0x20 || c == 0x7f {
			fmt.Fprintf(&out, "%%%02X", c)
		} else {
			out.WriteByte(c)
		}
	}
	return out.String()
}

// WindowBack is a window's back as its key's last field writes it: 0 the current window, 1 to 3 the
// prior ones, 4 the same window a year ago (written 364, its days).
func WindowBack(field string) (int, bool) {
	switch field {
	case "0", "1", "2", "3":
		return int(field[0] - '0'), true
	case "364":
		return 4, true
	}
	return 0, false
}

// IdentityOf is a key without a series' or cohort's grain, so a grain
// fallback does not churn fingerprints.
//
//	IdentityOf("series|Invoice|issued_on|month|count") // series|Invoice|issued_on|count
//	IdentityOf("count|Invoice")                        // count|Invoice
func IdentityOf(key string) string {
	parts := KeyParts(key)
	if len(parts) > 4 && (parts[0] == "series" || parts[0] == "cohort") {
		parts = append(parts[:3:3], parts[4:]...)
	}
	return strings.Join(parts, "|")
}

// Grain is a calendar bucket's size, UTC.
type Grain string

const (
	GrainMonth   Grain = "month"
	GrainQuarter Grain = "quarter"
	GrainYear    Grain = "year"
)

// MaxBuckets is the most buckets a series of this grain reads.
func (g Grain) MaxBuckets() int {
	switch g {
	case GrainMonth:
		return 60
	case GrainQuarter:
		return 40
	}
	return 20
}

// ParseBucket reads a bucket label ("2026-03", "2026-Q1", "2026") as the
// days it covers; "before" and anything else is not a bucket.
func ParseBucket(label string) (Period, bool) {
	if y, q, ok := strings.Cut(label, "-Q"); ok {
		year, err1 := strconv.Atoi(y)
		quarter, err2 := strconv.Atoi(q)
		if err1 != nil || err2 != nil || quarter < 1 || quarter > 4 || len(y) != 4 {
			return Period{}, false
		}
		start, err := ParseDay(fmt.Sprintf("%04d-%02d-01", year, (quarter-1)*3+1))
		if err != nil {
			return Period{}, false
		}
		end := DayOf(start.Time().AddDate(0, 3, -1))
		return Period{start, end}, true
	}
	if len(label) != 4 && len(label) != 7 {
		return Period{}, false
	}
	p, err := ParsePeriod(label)
	return p, err == nil
}

// Outcome is what a read came to. Closed: Answered, Failed and Refused. A measure holds only the first two.
type Outcome interface{ outcome() }

// Answered holds the `ok` answer of the read. Unfilled says a rule the answer
// depends on reads a property few or none of its type's entities have, so the
// answer holds because the property is empty: no signal comes of it.
type Answered struct {
	Answer   json.RawMessage
	Unfilled bool
}

// Failed is a read that has no answer: not measured, never zero.
type Failed struct {
	Code  string
	Count uint64
}

// Refused is a read the engine would not run at all because it is malformed or breaks the Read schema, which only a
// read a model wrote can be. Why is the engine's own words, which hold text the model wrote. It is no answer and no
// failure of the data: it is never a measure or evidence, and nothing is cited from it.
type Refused struct{ Why string }

func (Answered) outcome() {}
func (Failed) outcome()   {}
func (Refused) outcome()  {}

// Skip is the skip a failed read is, in coverage terms.
func (f Failed) Skip() model.FindingSkip {
	switch f.Code {
	case "too_broad":
		return model.SkipTooBroad{Count: f.Count}
	case "budget":
		return model.SkipBudget{}
	}
	return model.SkipFailed{ReadCode: f.Code}
}

// ParseOutcome reads one element of a Read's results: {"ok": answer} or
// {"error": failure}.
func ParseOutcome(result json.RawMessage) (Outcome, error) {
	var r struct {
		OK    json.RawMessage `json:"ok"`
		Error *struct {
			Code  string `json:"code"`
			Count uint64 `json:"count"`
		} `json:"error"`
	}
	if err := json.Unmarshal(result, &r); err != nil {
		return nil, fmt.Errorf("read outcome: %w", err)
	}
	hasOK := len(r.OK) > 0 && !bytes.Equal(r.OK, []byte("null"))
	switch {
	case hasOK == (r.Error != nil):
		return nil, errors.New("a read outcome is exactly one of ok and error")
	case r.Error != nil:
		if r.Error.Code == "" {
			return nil, errors.New("a read error has no code")
		}
		return Failed{Code: r.Error.Code, Count: r.Error.Count}, nil
	}
	var u struct {
		Unfilled []json.RawMessage `json:"unfilled"`
	}
	if err := json.Unmarshal(r.OK, &u); err != nil {
		return nil, fmt.Errorf("read answer: %w", err)
	}
	return Answered{Answer: r.OK, Unfilled: len(u.Unfilled) > 0}, nil
}

// Measure is one planned measure read on a load: the read as sent, what it
// came to, and where and when.
type Measure struct {
	Key, Identity string
	Family        model.FindingFamily
	Types         []string
	Basis         string
	// Read is byte-identical to the Read item sent.
	Read      json.RawMessage
	Outcome   Outcome
	State     LoadState
	VersionID string
	AskedOn   Day
	TimeDep   bool
	// Requests is the Helix requests the read took (ReadStats.requests[i]).
	Requests uint32
}

// NewMeasure records a planned measure's outcome, read as the stamp says.
func NewMeasure(p Planned, o Outcome, at Stamp, requests uint32) Measure {
	return Measure{Key: p.Key, Identity: p.Identity, Family: p.Family, Types: p.Types, Basis: p.Basis,
		Read: p.Read(), Outcome: o, State: at.State, VersionID: at.VersionID, AskedOn: at.AskedOn, TimeDep: p.TimeDep, Requests: requests}
}

// Part is one read of a measure that takes several (a cohort's) and what it answered.
type Part struct {
	Read, Answer json.RawMessage
}

// NewMeasureOf records a planned measure whose reads are outcomes (one per Planned.Reads), at the stamp:
// the one outcome as it is; for several (a cohort), a failed one fails the measure, and else the answers are
// kept whole, each with its read, in one `parts` answer (Answered.Parts). requests are one per read.
func NewMeasureOf(p Planned, outcomes []Outcome, at Stamp, requests []uint32) (Measure, error) {
	reads := p.Reads()
	if len(outcomes) != len(reads) || len(requests) != len(reads) {
		return Measure{}, fmt.Errorf("measure %s has %d reads and %d outcomes", p.Key, len(reads), len(outcomes))
	}
	var total uint32
	for _, n := range requests {
		total += n
	}
	if len(reads) == 1 {
		if a, ok := outcomes[0].(Answered); ok && StoredLen(a.Answer) > MaxMeasureAnswer {
			return NewMeasure(p, Failed{Code: "too_large"}, at, total), nil
		}
		return NewMeasure(p, outcomes[0], at, total), nil
	}
	var parts []Part
	unfilled := false
	for i, o := range outcomes {
		switch o := o.(type) {
		case Failed:
			return NewMeasure(p, o, at, total), nil
		case Answered:
			unfilled = unfilled || o.Unfilled
			parts = append(parts, Part{Read: reads[i], Answer: o.Answer})
		default:
			return Measure{}, fmt.Errorf("measure %s: outcome %T", p.Key, o)
		}
	}
	raw, err := json.Marshal(map[string]any{"kind": "parts", "parts": parts})
	if err != nil {
		return Measure{}, err
	}
	if StoredLen(raw) > MaxMeasureAnswer {
		return NewMeasure(p, Failed{Code: "too_large"}, at, total), nil // more than a measure's row keeps
	}
	return NewMeasure(p, Answered{Answer: raw, Unfilled: unfilled}, at, total), nil
}

// MaxMeasureAnswer is the most bytes of answer a measure keeps (the store's row holds 8 KiB, counted as MySQL counts
// a JSON column: its text form, which puts a space after each comma and colon).
const MaxMeasureAnswer = 8192

// StoredLen is the length of the JSON as the store's JSON column counts it: its compact form and the space MySQL
// writes after every comma and colon outside a string.
func StoredLen(raw []byte) int {
	n, inString, escaped := 0, false, false
	for _, c := range raw {
		switch {
		case c == ' ' || c == '\n' || c == '\t' || c == '\r':
			if inString {
				n++
			}
			continue
		case inString:
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
		case c == '"':
			inString = true
		case c == ',' || c == ':':
			n++
		}
		n++
	}
	return n
}

// Parts are the reads of a measure that took several and their answers, in order; a measure of one read
// is its own single part.
func (m Measure) Parts() ([]Part, error) {
	a, ok := m.Answer()
	if !ok {
		return nil, fmt.Errorf("measure %s has no answer", m.Key)
	}
	var p struct {
		Kind  string `json:"kind"`
		Parts []Part `json:"parts"`
	}
	if err := json.Unmarshal(a.Answer, &p); err != nil || p.Kind != "parts" {
		return []Part{{Read: m.Read, Answer: a.Answer}}, nil
	}
	return p.Parts, nil
}

// Stamp is where and when the measure was read.
func (m Measure) Stamp() Stamp {
	return Stamp{LoadID: m.State.LoadID, VersionID: m.VersionID, State: m.State, AskedOn: m.AskedOn}
}

// Answer is the measure's answer, if it has one.
func (m Measure) Answer() (Answered, bool) {
	a, ok := m.Outcome.(Answered)
	return a, ok
}

// Usable is the answer of a measure that was answered and is filled: what a
// detector may read. Failed and unfilled measures have none.
func (m Measure) Usable() (Answered, bool) {
	a, ok := m.Answer()
	return a, ok && !a.Unfilled
}

// ResultPointer turns a pointer relative to a query's result (a metric goal's
// "/count" or "/value") into one in the answer.
func ResultPointer(p string) string { return "/result" + p }

// result is the query result of an answer.
type result struct {
	Kind        string            `json:"kind"`
	Count       uint64            `json:"count"`
	Rows        []rowOut          `json:"rows"`
	Total       json.RawMessage   `json:"total"`
	Groups      []json.RawMessage `json:"groups"`
	TotalGroups uint64            `json:"total_groups"`
	Value       *float64          `json:"value"`
	Values      json.RawMessage   `json:"values"`
	Skipped     uint64            `json:"skipped"`
}

type rowOut struct {
	Cells []json.RawMessage `json:"cells"`
}

func (a Answered) result() (result, error) {
	var q struct {
		Kind   string `json:"kind"`
		Result result `json:"result"`
	}
	if err := json.Unmarshal(a.Answer, &q); err != nil {
		return result{}, fmt.Errorf("query answer: %w", err)
	}
	if q.Kind != "query" {
		return result{}, fmt.Errorf("a %q answer is not a query's", q.Kind)
	}
	return q.Result, nil
}

// Count is the answer of a count query.
func (a Answered) Count() (uint64, error) {
	r, err := a.result()
	if err != nil {
		return 0, err
	}
	if r.Kind != "count" {
		return 0, fmt.Errorf("a %q result is not a count", r.Kind)
	}
	return r.Count, nil
}

// Aggregate is an ungrouped aggregate: its value (nil for the mean of nothing),
// how many values it is over, and how many entities had none.
func (a Answered) Aggregate() (value *float64, values, skipped uint64, err error) {
	r, err := a.result()
	if err != nil {
		return nil, 0, 0, err
	}
	if r.Kind != "aggregate" {
		return nil, 0, 0, fmt.Errorf("a %q result is not an aggregate", r.Kind)
	}
	var n uint64
	if err := json.Unmarshal(r.Values, &n); err != nil {
		return nil, 0, 0, fmt.Errorf("aggregate values: %w", err)
	}
	return r.Value, n, r.Skipped, nil
}

// Group is one group of a grouped answer.
type Group struct {
	// Index is its place in the answer's groups.
	Index int
	// Key is the group's value as text; Null marks the entities without one.
	Key  string
	Null bool
	// Entity is set for a group by entity.
	Entity *EntityRef
	// Count is how many entities a group_count group holds, and how many values an aggregate's or a
	// fold's does (a fold with a `count` function: what it gave).
	Count   uint64
	Skipped uint64
	// Value is a grouped aggregate's number (nil: none).
	Value *float64
	// Results are a fold group's functions' numbers by the function's name (nil: no value); Dates its
	// least or greatest day of a date prop, a day, a month or a year as the data is written.
	Results map[string]*float64
	Dates   map[string]Period
}

// Groups are a grouped answer: group_count, grouped_aggregate or a fold.
type Groups struct {
	// Kind is the result's: group_count, grouped_aggregate or fold.
	Kind        string
	Groups      []Group
	TotalGroups uint64
	// Skipped is how many entities a bucketed answer put in no bucket.
	Skipped uint64
	// Total is a fold's totals over every entity at the position, if it has them.
	Total *GroupTotal
}

// GroupTotal is a fold's totals over every group.
type GroupTotal struct {
	Results map[string]*float64
	Dates   map[string]Period
	// Values is how many values the functions are over; Skipped how many entities had none.
	Values  uint64
	Skipped uint64
}

// folded reads a fold's `results`: each function's number, or its day for a date's least or greatest.
func folded(raw json.RawMessage) (map[string]*float64, map[string]Period, error) {
	var in map[string]json.RawMessage
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, nil, fmt.Errorf("fold results: %w", err)
	}
	nums, days := map[string]*float64{}, map[string]Period{}
	for fn, v := range in {
		v = bytes.TrimSpace(v)
		switch {
		case len(v) == 0 || string(v) == "null":
			nums[fn] = nil
		case v[0] == '"':
			var s string
			if err := json.Unmarshal(v, &s); err != nil {
				return nil, nil, err
			}
			p, err := ParsePeriod(s)
			if err != nil {
				return nil, nil, fmt.Errorf("fold %s: %w", fn, err)
			}
			days[fn] = p
		default:
			var f float64
			if err := json.Unmarshal(v, &f); err != nil {
				return nil, nil, fmt.Errorf("fold %s: %w", fn, err)
			}
			nums[fn] = &f
		}
	}
	return nums, days, nil
}

// spread is the count, mean and sample variance a spread read's fold gives (`count`, `avg`, `var_samp`):
// ok is false when any is none (a group of one value has no variance).
func spread(results map[string]*float64) (n, mean, variance float64, ok bool) {
	c, a, v := results["count"], results["avg"], results["var_samp"]
	if c == nil || a == nil || v == nil {
		return 0, 0, 0, false
	}
	return *c, *a, *v, true
}

// CountPointer is where group i of the answer holds how many it counts: a count (group_count), the
// values an aggregate is over, or a fold's `count` function.
func (g Groups) CountPointer(i int) string {
	switch g.Kind {
	case "group_count":
		return fmt.Sprintf("/result/groups/%d/count", i)
	case "fold":
		if _, ok := g.Groups[i].Results["count"]; ok {
			return fmt.Sprintf("/result/groups/%d/results/count", i)
		}
	}
	return fmt.Sprintf("/result/groups/%d/values", i)
}

// KeyPointer is where group i of the answer holds its value: `value`, or a fold's `key`.
func (g Groups) KeyPointer(i int) string {
	if g.Kind == "fold" {
		return fmt.Sprintf("/result/groups/%d/key", i)
	}
	return fmt.Sprintf("/result/groups/%d/value", i)
}

// ResultPointer is where group i of a fold holds a function's result.
func (g Groups) ResultPointer(i int, fn string) string {
	return fmt.Sprintf("/result/groups/%d/results/%s", i, fn)
}

// Result is a fold group's or total's number of a function, and whether it has one.
func (g Group) Result(fn string) (float64, bool) {
	v := g.Results[fn]
	if v == nil {
		return 0, false
	}
	return *v, true
}

// Result is a fold total's number of a function, and whether it has one.
func (t GroupTotal) Result(fn string) (float64, bool) {
	v := t.Results[fn]
	if v == nil {
		return 0, false
	}
	return *v, true
}

// groupKey reads a group's value: a label, a bucket, a number, an entity ({type, id}) or none.
func groupKey(raw json.RawMessage, i int) (key string, null bool, entity *EntityRef, err error) {
	value := bytes.TrimSpace(raw)
	switch {
	case len(value) == 0 || string(value) == "null":
		return "", true, nil, nil
	case value[0] == '"':
		return key, false, nil, json.Unmarshal(value, &key)
	case value[0] == '{':
		var e EntityRef
		if err := json.Unmarshal(value, &e); err != nil || e.Type == "" {
			return "", false, nil, fmt.Errorf("group %d: not an entity", i)
		}
		return e.String(), false, &e, nil
	}
	return string(value), false, nil, nil
}

// Groups reads a grouped answer.
func (a Answered) Groups() (Groups, error) {
	r, err := a.result()
	if err != nil {
		return Groups{}, err
	}
	switch r.Kind {
	case "group_count", "grouped_aggregate", "fold":
	default:
		return Groups{}, fmt.Errorf("a %q result is not grouped", r.Kind)
	}
	out := Groups{Kind: r.Kind, TotalGroups: r.TotalGroups, Skipped: r.Skipped}
	if r.Kind == "fold" {
		var t struct {
			Results json.RawMessage `json:"results"`
			Values  uint64          `json:"values"`
			Skipped uint64          `json:"skipped"`
		}
		if len(r.Total) == 0 {
			return Groups{}, errors.New("a fold has totals")
		}
		if err := json.Unmarshal(r.Total, &t); err != nil {
			return Groups{}, fmt.Errorf("fold total: %w", err)
		}
		nums, days, err := folded(t.Results)
		if err != nil {
			return Groups{}, err
		}
		out.Total = &GroupTotal{Results: nums, Dates: days, Values: t.Values, Skipped: t.Skipped}
	}
	for i, raw := range r.Groups {
		var g struct {
			Value     json.RawMessage `json:"value"`
			Key       json.RawMessage `json:"key"`
			Count     uint64          `json:"count"`
			Aggregate *float64        `json:"aggregate"`
			Results   json.RawMessage `json:"results"`
			Values    uint64          `json:"values"`
			Skipped   uint64          `json:"skipped"`
		}
		if err := json.Unmarshal(raw, &g); err != nil {
			return Groups{}, fmt.Errorf("group %d: %w", i, err)
		}
		grp := Group{Index: i, Count: g.Count, Skipped: g.Skipped}
		keyRaw := g.Value
		switch r.Kind {
		case "grouped_aggregate":
			grp.Value, grp.Count = g.Aggregate, g.Values
		case "fold":
			keyRaw, grp.Count = g.Key, g.Values
			if grp.Results, grp.Dates, err = folded(g.Results); err != nil {
				return Groups{}, fmt.Errorf("group %d: %w", i, err)
			}
			if n := grp.Results["count"]; n != nil && *n >= 0 {
				grp.Count = uint64(*n)
			}
		}
		if grp.Key, grp.Null, grp.Entity, err = groupKey(keyRaw, i); err != nil {
			return Groups{}, err
		}
		out.Groups = append(out.Groups, grp)
	}
	return out, nil
}

// Rows is a rows answer: each row's cells, raw.
func (a Answered) Rows() (rows [][]json.RawMessage, total uint64, err error) {
	r, err := a.result()
	if err != nil {
		return nil, 0, err
	}
	if r.Kind != "rows" {
		return nil, 0, fmt.Errorf("a %q result is not rows", r.Kind)
	}
	for _, row := range r.Rows {
		rows = append(rows, row.Cells)
	}
	if len(r.Total) > 0 {
		if err := json.Unmarshal(r.Total, &total); err != nil {
			return nil, 0, fmt.Errorf("rows total: %w", err)
		}
	}
	return rows, total, nil
}

// Newest is the date in the first cell of the first row, if there is one:
// what a `newest` measure answers.
func (a Answered) Newest() (Period, bool, error) {
	rows, _, err := a.Rows()
	if err != nil || len(rows) == 0 {
		return Period{}, false, err
	}
	var s string
	if len(rows[0]) == 0 || json.Unmarshal(rows[0][0], &s) != nil {
		return Period{}, false, errors.New("newest: the first cell is not a date")
	}
	p, err := ParsePeriod(s)
	return p, err == nil, err
}

// LoadSkipped says how many entities a date or computed measure had no value
// for, from an aggregate or a fold's totals.
func (g Groups) LoadSkipped() uint64 {
	if g.Total != nil {
		return g.Total.Skipped
	}
	return 0
}

// Impact is the answer of an `impact` read: what a removal opens, resolves, gains and loses,
// as predicates with their arguments.
type Impact struct {
	Opened, Resolved []string
	Gained, Lost     []string
}

// ParseImpact reads an `impact` answer. Opened and resolved are the violations of constraints
// (named here by the constraint); gained and lost are facts of the watched predicates, each shown
// as its predicate name alone here (what a flip watches for).
func ParseImpact(answer json.RawMessage) (Impact, error) {
	type breach struct {
		Constraint string `json:"constraint"`
	}
	var a struct {
		Kind     string   `json:"kind"`
		Opened   []breach `json:"opened"`
		Resolved []breach `json:"resolved"`
		Gained   []struct {
			Pred string `json:"pred"`
		} `json:"gained"`
		Lost []struct {
			Pred string `json:"pred"`
		} `json:"lost"`
	}
	if err := json.Unmarshal(answer, &a); err != nil {
		return Impact{}, fmt.Errorf("impact answer: %w", err)
	}
	if a.Kind != "impact" {
		return Impact{}, fmt.Errorf("a %q answer to an impact read", a.Kind)
	}
	var out Impact
	for _, b := range a.Opened {
		out.Opened = append(out.Opened, b.Constraint)
	}
	for _, b := range a.Resolved {
		out.Resolved = append(out.Resolved, b.Constraint)
	}
	for _, g := range a.Gained {
		out.Gained = append(out.Gained, g.Pred)
	}
	for _, l := range a.Lost {
		out.Lost = append(out.Lost, l.Pred)
	}
	return out, nil
}

// ImpactRead is the Read item that asks what removing a premise does to a predicate or
// constraint: {"impact": {"change": {...}, "watch": {"preds": [pred]}}}.
func ImpactRead(change Removal, pred string) (json.RawMessage, error) {
	ref := func(e EntityRef) map[string]string { return map[string]string{"type": e.Type, "id": e.ID} }
	c := map[string]any{"remove": []any{}, "unset": []any{}}
	switch r := change.(type) {
	case RemoveFact:
		c["remove"] = []any{map[string]any{"link": r.Link, "subject": ref(r.Subject), "object": ref(r.Object)}}
	case UnsetProp:
		c["unset"] = []any{map[string]any{"entity": ref(r.Entity), "prop": r.Prop}}
	default:
		return nil, fmt.Errorf("removal %T", change)
	}
	return json.Marshal(map[string]any{"impact": map[string]any{"change": c, "watch": map[string]any{"preds": []string{pred}}}})
}

// Leaves are the removals an explain answer offers: each stated premise fact (a link
// between two entities) and each tested property, whose absence could end the proof.
func Leaves(answer json.RawMessage) ([]Removal, error) {
	var a struct {
		Kind  string `json:"kind"`
		Steps []struct {
			Pred string       `json:"pred"`
			Args []*EntityRef `json:"args"`
			Via  string       `json:"via"`
			Test *string      `json:"test"`
		} `json:"steps"`
	}
	if err := json.Unmarshal(answer, &a); err != nil {
		return nil, fmt.Errorf("explain answer: %w", err)
	}
	if a.Kind != "explain" {
		return nil, fmt.Errorf("a %q answer to an explain read", a.Kind)
	}
	var out []Removal
	for _, s := range a.Steps {
		switch {
		case s.Via == "stated" && len(s.Args) == 2 && s.Args[0] != nil && s.Args[1] != nil && !strings.Contains(strings.TrimPrefix(s.Pred, "link:"), ":"):
			out = append(out, RemoveFact{Link: strings.TrimPrefix(s.Pred, "link:"), Subject: *s.Args[0], Object: *s.Args[1]})
		case s.Via == "property" && strings.HasPrefix(s.Pred, "test:") && len(s.Args) >= 1 && s.Args[0] != nil && s.Test != nil:
			if f := strings.Fields(*s.Test); len(f) > 0 {
				out = append(out, UnsetProp{Entity: *s.Args[0], Prop: f[0]})
			}
		}
	}
	return out, nil
}

// ExplainHolds says an explain answer shows its fact holding (it has a root).
func ExplainHolds(answer json.RawMessage) (bool, error) {
	var a struct {
		Root *int `json:"root"`
	}
	if err := json.Unmarshal(answer, &a); err != nil {
		return false, err
	}
	return a.Root != nil, nil
}
