package api

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/helixdb/helix-foundry/backend/findings"
)

// What a draft's model writes is a hunt of paths and conditions, not of rows: it names no column, ordering, limit or
// date index. Those are derived here, so the mistakes they invite (a date column that is no date, a column at a
// position the path doesn't reach, an identity column left out) can't be made. compile turns the draft into the
// criteria JSON that a person's builder writes, which ParseCriteria and Check then read as they read any.

// draftAnswer is a draft's tool call: a hunt, or why none can be written.
type draftAnswer struct {
	Subject      string           `json:"subject"`
	Identity     *string          `json:"identity"`
	Match        []draftCriterion `json:"match"`
	Alternatives []draftAlt       `json:"alternatives"`
	// Rank orders the leads by a number of one criterion's records (plan §3 Rank).
	Rank   *draftRank `json:"rank"`
	Cannot string     `json:"cannot"`
	// Name is a label models give their hunt, though the grammar has no place for one: read, and not used.
	Name string `json:"name"`
	// notes are what the derivation tells the person of its own changes.
	notes []string
}

// draftRank names a criterion and a number property on its path: code finds the record and the column, and the scale
// is read from the dry run when the hunt is drafted.
type draftRank struct {
	Criterion string `json:"criterion"`
	Prop      string `json:"prop"`
}

type draftAlt struct {
	Name    string                    `json:"name"`
	Anchor  map[string]draftCriterion `json:"anchor"`
	Absent  []draftCriterion          `json:"absent"`
	Success *draftCriterion           `json:"success"`
}

type draftCriterion struct {
	Name string       `json:"name"`
	Any  []draftQuery `json:"any"`
	// Said is the words of the goal that say it, copied exactly: what binds a period to the act it follows.
	Said string `json:"said"`
}

type draftQuery struct {
	Start struct {
		Type  string           `json:"type"`
		Where []draftCondition `json:"where"`
	} `json:"start"`
	Steps []draftStep `json:"steps"`
	// Date is the record's date, on the queries of an anchor and of a success only.
	Date *struct {
		At   uint   `json:"at"`
		Prop string `json:"prop"`
	} `json:"date"`
}

type draftStep struct {
	Via   string           `json:"via"`
	Dir   string           `json:"dir"`
	To    string           `json:"to"`
	Where []draftCondition `json:"where"`
}

type draftCondition struct {
	Prop  string          `json:"prop"`
	Op    string          `json:"op"`
	Value json.RawMessage `json:"value,omitempty"`
	// Values lists the spellings of a text value the data holds, for "=": code writes the fewest queries that find them.
	Values []json.RawMessage `json:"values,omitempty"`
}

// structural are the fields of the grammar that hold a list or an object: a model sometimes writes one as the JSON of it in a string.
var structural = map[string]bool{"match": true, "alternatives": true, "absent": true, "any": true, "anchor": true, "success": true,
	"steps": true, "where": true, "start": true, "date": true, "rank": true}

// unstring reads each structural field written as a string of its JSON as what it holds, so that the model's meaning
// isn't lost to how it wrote it. It reports whether anything changed. enclosing is the closers of the containers around
// v, innermost first, v's own excluded. What may follow the value in the string is a left-over of those closers, in
// order (the hunt's own, written inside the string): any other text, or a closer the hunt does not have there, is not
// read, for the repair to name.
func unstring(v any, enclosing string) (any, bool) {
	changed := false
	switch v := v.(type) {
	case map[string]any:
		for k, f := range v {
			if s, ok := f.(string); ok && structural[k] {
				var inner any
				dec := json.NewDecoder(strings.NewReader(s))
				dec.UseNumber()
				if trimmed := strings.TrimSpace(s); (strings.HasPrefix(trimmed, "[") || strings.HasPrefix(trimmed, "{")) && dec.Decode(&inner) == nil &&
					strings.HasPrefix("}"+enclosing, strings.Join(strings.Fields(s[dec.InputOffset():]), "")) {
					f, changed = inner, true
				}
			}
			if g, c := unstring(f, "}"+enclosing); c {
				f, changed = g, true
			}
			v[k] = f
		}
		return v, changed
	case []any:
		for i, f := range v {
			if g, c := unstring(f, "]"+enclosing); c {
				v[i], changed = g, true
			}
		}
		return v, changed
	}
	return v, false
}

// brokenStrings says which fields were written as text that holds JSON that does not parse, all of them in the order
// of their places, so a repair can be told to write each field itself and where its text broke ("" when none was).
func brokenStrings(v any, path string) string {
	var out []string
	switch v := v.(type) {
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(v)) {
			at := k
			if path != "" {
				at = path + "." + k
			}
			if s, ok := v[k].(string); ok {
				if trimmed := strings.TrimSpace(s); structural[k] && (strings.HasPrefix(trimmed, "[") || strings.HasPrefix(trimmed, "{")) {
					var inner any
					if err := json.Unmarshal([]byte(s), &inner); err != nil {
						out = append(out, fmt.Sprintf("%q is written as a string of JSON that does not parse (%v): write the field itself, not inside quotes, with its brackets and braces matched", at, err))
					}
				}
				continue
			}
			if inner := brokenStrings(v[k], at); inner != "" {
				out = append(out, inner)
			}
		}
	case []any:
		for i, f := range v {
			if inner := brokenStrings(f, fmt.Sprintf("%s[%d]", path, i)); inner != "" {
				out = append(out, inner)
			}
		}
	}
	return strings.Join(out, "; ")
}

// decodeDraft reads a tool call's input, closed: a field of no grammar is refused.
func decodeDraft(raw json.RawMessage) (draftAnswer, error) {
	var h draftAnswer
	var generic any
	first := json.NewDecoder(bytes.NewReader(raw))
	first.UseNumber()
	if first.Decode(&generic) == nil {
		// the hunt is named by the person who confirms it: a name written beside its fields is no part of it
		named := false
		if m, ok := generic.(map[string]any); ok {
			if _, named = m["name"].(string); named {
				delete(m, "name")
			}
		}
		if fixed, changed := unstring(generic, ""); changed || named {
			if out, err := json.Marshal(fixed); err == nil {
				raw = out
			}
		}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&h); err != nil {
		if bad := brokenStrings(generic, ""); bad != "" {
			return draftAnswer{}, fmt.Errorf("the answer is not a hunt or a cannot: %s", bad)
		}
		return draftAnswer{}, fmt.Errorf("the answer is not a hunt or a cannot: %w", err)
	}
	if dec.More() {
		return draftAnswer{}, errors.New("the answer is more than one JSON value")
	}
	return h, nil
}

// written says whether the call writes a hunt, as against saying why it can't.
func (h draftAnswer) written() bool {
	return h.Subject != "" || h.Identity != nil || len(h.Match) > 0 || len(h.Alternatives) > 0
}

// criteriaJSON compiles the hunt into criteria JSON. Each query returns the subject's entity (column 0), the identity
// when the criterion is the first match, and its date; it is ordered latest first over three rows. An anchor's and a
// success's query is ordered by the date it names; any other by a date property of its path (orderedBy).
func (h draftAnswer) criteriaJSON(schema findings.Schema) (json.RawMessage, error) {
	type obj = map[string]any
	// criterion compiles one criterion: dated for an anchor or a success, role-ordered otherwise.
	rankCol, ranked := 0, false
	criterion := func(c draftCriterion, dated, match, first bool) (obj, error) {
		queries := make([]any, len(c.Any))
		for i, q := range c.Any {
			at, prop, err := q.orderedBy(schema, dated, match)
			if err != nil {
				return nil, fmt.Errorf("criterion %q query %d: %w", c.Name, i+1, err)
			}
			columns := []obj{{"at": 0, "prop": nil}}
			if first && h.Identity != nil {
				columns = append(columns, obj{"at": 0, "prop": *h.Identity})
			}
			if dated {
				columns = append(columns, obj{"at": at, "prop": prop})
			}
			if h.Rank != nil && h.Rank.Criterion == c.Name {
				rankAt, err := q.numberAt(schema, h.Rank.Prop)
				if err != nil {
					return nil, fmt.Errorf("rank criterion %q query %d: %w", c.Name, i+1, err)
				}
				rankCol, ranked = len(columns), true
				columns = append(columns, obj{"at": rankAt, "prop": h.Rank.Prop})
			}
			steps := make([]obj, len(q.Steps))
			for j, st := range q.Steps {
				steps[j] = obj{"via": st.Via, "dir": st.Dir, "to": st.To, "where": conditions(st.Where)}
			}
			queries[i] = obj{
				"start": obj{"type": q.Start.Type, "where": conditions(q.Start.Where), "ids": nil, "text": nil},
				"steps": steps,
				"return": obj{"rows": obj{"columns": columns, "limit": findings.MaxCriterionRows,
					"order_by": obj{"at": at, "prop": prop, "desc": true}}},
			}
		}
		out := obj{"name": c.Name, "any": queries}
		if dated {
			out["date"] = 1
		}
		return out, nil
	}
	var wire struct {
		Subject      string  `json:"subject"`
		Identity     *string `json:"identity,omitempty"`
		Match        []obj   `json:"match"`
		Alternatives []obj   `json:"alternatives"`
		Rank         obj     `json:"rank,omitempty"`
	}
	wire.Subject, wire.Identity = h.Subject, h.Identity
	for i, m := range h.Match {
		c, err := criterion(m, false, true, i == 0)
		if err != nil {
			return nil, err
		}
		wire.Match = append(wire.Match, c)
	}
	for _, a := range h.Alternatives {
		if len(a.Anchor) != 1 {
			return nil, fmt.Errorf("alternative %q: an anchor is exactly one of decided and known", a.Name)
		}
		alt := obj{"name": a.Name, "absent": []obj{}}
		for kind, anchor := range a.Anchor {
			if kind != "decided" && kind != "known" {
				return nil, fmt.Errorf("alternative %q: anchor %q is not decided or known", a.Name, kind)
			}
			c, err := criterion(anchor, true, false, false)
			if err != nil {
				return nil, err
			}
			alt["anchor"] = obj{kind: c}
		}
		absent := []obj{}
		for _, ab := range a.Absent {
			if h.Rank != nil && h.Rank.Criterion == ab.Name {
				return nil, fmt.Errorf("rank names %q, an absence, which finds no row to rank by", ab.Name)
			}
			c, err := criterion(ab, false, false, false)
			if err != nil {
				return nil, err
			}
			absent = append(absent, c)
		}
		alt["absent"] = absent
		if a.Success != nil {
			c, err := criterion(*a.Success, true, false, false)
			if err != nil {
				return nil, err
			}
			alt["success"] = c
		}
		wire.Alternatives = append(wire.Alternatives, alt)
	}
	if h.Rank != nil {
		if !ranked {
			return nil, fmt.Errorf("rank names %q, which is no criterion of the hunt", h.Rank.Criterion)
		}
		// the scale is the dry run's median, set where the hunt is drafted; 1 until then
		wire.Rank = obj{"criterion": h.Rank.Criterion, "col": rankCol, "scale": "1"}
	}
	return json.Marshal(wire)
}

func conditions(in []draftCondition) []draftCondition {
	if in == nil {
		return []draftCondition{}
	}
	return in
}

// numberAt is the position of the deepest record on the query's path that has a number property of that name: the
// column a rank reads.
func (q draftQuery) numberAt(schema findings.Schema, prop string) (uint, error) {
	types := q.types()
	for pos := len(types) - 1; pos >= 0; pos-- {
		if schema.Types[types[pos]].Props[prop] == findings.PropNumber {
			return uint(pos), nil
		}
	}
	return 0, fmt.Errorf("no record on its path has a number property %q", prop)
}

// types are the types along the query's path, by position.
func (q draftQuery) types() []string {
	out := []string{q.Start.Type}
	for _, st := range q.Steps {
		out = append(out, st.To)
	}
	return out
}

// orderedBy is the position and the date property a query is ordered by. A dated query (an anchor's or a success's)
// names it: a date of its path, as a column's would be. Any other is ordered by a date property of its path, so
// the rows exist whatever the model chose: a match, which reads a subject, by the subject's own; an absence by the
// deepest record's. At a position, a date property a condition tests comes first (a row it tests is a row that
// has it), then a day (before a timestamp, which a record's creation is), then the name's order.
func (q draftQuery) orderedBy(schema findings.Schema, dated, match bool) (uint, string, error) {
	types := q.types()
	for _, t := range types {
		if _, ok := schema.Types[t]; !ok {
			return 0, "", fmt.Errorf("%q is not a type of the version", t)
		}
	}
	if dated {
		if q.Date == nil {
			return 0, "", errors.New("it names no date: an anchor and a success are dated by a date property of a record on their path")
		}
		d := q.Date
		if int(d.At) >= len(types) {
			return 0, "", fmt.Errorf("its date is at position %d, but its path has positions 0 to %d", d.At, len(types)-1)
		}
		if pt := schema.Types[types[d.At]].Props[d.Prop]; pt != findings.PropDate && pt != findings.PropDateTime {
			return 0, "", fmt.Errorf("its date %s.%s is not a date property", types[d.At], d.Prop)
		}
		return d.At, d.Prop, nil
	}
	positions := make([]int, len(types))
	for i := range positions {
		positions[i] = i
	}
	if !match {
		slices.Reverse(positions)
	}
	for _, pos := range positions {
		props := schema.Types[types[pos]].Props
		isDate := func(p string) bool { return props[p] == findings.PropDate || props[p] == findings.PropDateTime }
		where := q.Start.Where
		if pos > 0 {
			where = q.Steps[pos-1].Where
		}
		for _, w := range where {
			if isDate(w.Prop) {
				return uint(pos), w.Prop, nil
			}
		}
		var dates []string
		for p := range props {
			if isDate(p) {
				dates = append(dates, p)
			}
		}
		if len(dates) > 0 {
			// a day before a timestamp (a record's creation is one), then by name
			return uint(pos), slices.MinFunc(dates, func(a, b string) int {
				return cmp.Or(cmp.Compare(props[a], props[b]), cmp.Compare(a, b))
			}), nil
		}
	}
	return 0, "", errors.New("no type on its path has a date property to order its rows by: follow a link to a type that has one")
}
