package findings

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// This file is the only place the engine's `measures` and query answers are
// parsed. The shapes follow the current Read contract (read_result.json) for
// query answers and the plan's §3 and §5 for contract 4.36.0's additions; the
// assumed ones are listed in the ledger ("Assumed 4.36.0 shapes") so
// reconciling with the regenerated schemas is a change to this file alone.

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
	// Basis is a hash of the query with dates replaced by their role: windows and
	// series change their dates every run, so it is what "the mapping changed" compares.
	Basis    string
	Terminal Terminal
	TimeDep  bool
	// Requests is the Helix requests the engine expects it to take, if it says.
	Requests *uint32
}

// Read is the Read item that measures p: {"query": <Query>}, the query byte
// for byte.
func (p Planned) Read() json.RawMessage {
	out := make([]byte, 0, len(p.Query)+10)
	out = append(out, `{"query":`...)
	out = append(out, p.Query...)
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
			Key      string              `json:"key"`
			Family   model.FindingFamily `json:"family"`
			Types    []string            `json:"types"`
			Query    json.RawMessage     `json:"query"`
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
			Key   string `json:"key"`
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
		if !m.Family.Valid() || m.Key == "" || len(m.Query) == 0 || (m.Terminal != TerminalStore && m.Terminal != TerminalRust) {
			return Plan{}, fmt.Errorf("measure %q: bad family, query or terminal", m.Key)
		}
		plan.Measures = append(plan.Measures, Planned{
			Key: m.Key, Identity: IdentityOf(m.Key), Family: m.Family, Types: m.Types, Sources: m.Sources,
			Query: m.Query, Basis: m.Basis, Terminal: m.Terminal, TimeDep: m.TimeDep, Requests: m.Requests,
		})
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

// Outcome is what a measure's read came to. Closed: Answered and Failed.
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

func (Answered) outcome() {}
func (Failed) outcome()   {}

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
	Fns         []string          `json:"fns"`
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
	// Count is how many entities, or values for an aggregate group.
	Count   uint64
	Skipped uint64
	// Values are a fold's functions' values, in Fns order (nil: no values).
	Values []*float64
	// Date is a grouped min or max of a date prop (answered as an ISO day or month).
	Date *Period
}

// Groups are a grouped answer: group_count, grouped_aggregate or a fold.
type Groups struct {
	Groups      []Group
	TotalGroups uint64
	// Fns names a fold's functions.
	Fns []string
	// Total is a fold's ungrouped totals, if it has them.
	Total *GroupTotal
}

// GroupTotal is a fold's totals over every group.
type GroupTotal struct {
	Values  []*float64
	Count   uint64
	Skipped uint64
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
	out := Groups{TotalGroups: r.TotalGroups, Fns: r.Fns}
	if r.Kind == "fold" && len(r.Total) > 0 {
		var t struct {
			Values  []*float64 `json:"values"`
			Count   uint64     `json:"count"`
			Skipped uint64     `json:"skipped"`
		}
		if err := json.Unmarshal(r.Total, &t); err != nil {
			return Groups{}, fmt.Errorf("fold total: %w", err)
		}
		out.Total = &GroupTotal{Values: t.Values, Count: t.Count, Skipped: t.Skipped}
	}
	for i, raw := range r.Groups {
		var g struct {
			Value     json.RawMessage `json:"value"`
			Count     uint64          `json:"count"`
			Aggregate json.RawMessage `json:"aggregate"`
			Values    json.RawMessage `json:"values"`
			Skipped   uint64          `json:"skipped"`
		}
		if err := json.Unmarshal(raw, &g); err != nil {
			return Groups{}, fmt.Errorf("group %d: %w", i, err)
		}
		grp := Group{Index: i, Count: g.Count, Skipped: g.Skipped}
		switch r.Kind {
		case "group_count":
		case "grouped_aggregate":
			agg := bytes.TrimSpace(g.Aggregate)
			switch {
			case len(agg) == 0 || string(agg) == "null":
				grp.Values = []*float64{nil}
			case agg[0] == '"':
				var s string
				if err := json.Unmarshal(agg, &s); err != nil {
					return Groups{}, err
				}
				p, err := ParsePeriod(s)
				if err != nil {
					return Groups{}, fmt.Errorf("group %d: %w", i, err)
				}
				grp.Date = &p
			default:
				var f float64
				if err := json.Unmarshal(agg, &f); err != nil {
					return Groups{}, fmt.Errorf("group %d aggregate: %w", i, err)
				}
				grp.Values = []*float64{&f}
			}
			if err := json.Unmarshal(g.Values, &grp.Count); err != nil {
				return Groups{}, fmt.Errorf("group %d values: %w", i, err)
			}
		case "fold":
			if err := json.Unmarshal(g.Values, &grp.Values); err != nil {
				return Groups{}, fmt.Errorf("group %d values: %w", i, err)
			}
		default:
			return Groups{}, fmt.Errorf("a %q result is not grouped", r.Kind)
		}
		value := bytes.TrimSpace(g.Value)
		switch {
		case len(value) == 0 || string(value) == "null":
			grp.Null = true
		case value[0] == '"':
			if err := json.Unmarshal(value, &grp.Key); err != nil {
				return Groups{}, err
			}
		case value[0] == '{':
			var e EntityRef
			if err := json.Unmarshal(value, &e); err != nil || e.Type == "" {
				return Groups{}, fmt.Errorf("group %d: not an entity", i)
			}
			grp.Entity, grp.Key = &e, e.String()
		default:
			grp.Key = string(value)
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

// ParseImpact reads an `impact` answer. Opened and resolved are constraint names; gained and
// lost are `pred(arg, ...)` facts, each shown as its predicate name alone here (what a
// flip watches for).
func ParseImpact(answer json.RawMessage) (Impact, error) {
	var a struct {
		Kind     string   `json:"kind"`
		Opened   []string `json:"opened"`
		Resolved []string `json:"resolved"`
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
	out := Impact{Opened: a.Opened, Resolved: a.Resolved}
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
