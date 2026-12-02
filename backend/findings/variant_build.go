package findings

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// What a hunter proposes is a change in the terms of the criteria (a path of links, a condition's prop and value),
// never a query: the functions here write the queries, in the shape Check requires (returns rows, column 0 the
// subject's entity, ordered by a date property latest first, within the bounds of a criterion), by copying a
// query the criteria already hold and changing only what the change names.

// MaxPathSteps is the most links a path variant follows from the subject.
const MaxPathSteps = 3

// CondInfo is one condition of the criteria's queries and the address a delta names it by.
type CondInfo struct {
	At    CondAt
	Role  Role
	Type  string
	Prop  string
	Op    string
	Value json.RawMessage
}

// Conditions lists every condition of every query of the criteria, in the order of Words.
func (c Criteria) Conditions() []CondInfo {
	var out []CondInfo
	for _, rc := range c.all() {
		for bi, raw := range rc.Any {
			q, err := parseQuery(raw)
			if err != nil {
				continue
			}
			add := func(step int, ty string, where []tCondition) {
				for ci, w := range where {
					out = append(out, CondInfo{At: CondAt{Criterion: rc.Name, Branch: bi, Step: step, Cond: ci}, Role: rc.Role, Type: ty, Prop: w.Prop, Op: w.Op, Value: w.Value})
				}
			}
			add(-1, q.Start.Type, q.Start.Where)
			for si, st := range q.Steps {
				add(si, st.To, st.Where)
			}
		}
	}
	return out
}

// LinkEnds are the types at the two ends of a link: a step "out" goes from From to To, "in" the other way.
type LinkEnds struct{ From, To []string }

// Links says what each link of the version joins.
type Links map[string]LinkEnds

// LinksOf is the links of the engine's catalogue by name (the plan names them link:<name>).
func LinksOf(p Plan) Links {
	out := Links{}
	for name, info := range p.Preds {
		if info.Kind == "link" && len(info.TypeAtoms) == 2 {
			out[strings.TrimPrefix(name, "link:")] = LinkEnds{From: info.TypeAtoms[0], To: info.TypeAtoms[1]}
		}
	}
	return out
}

// PathStep is one link of a path from the subject: a link of the version, the direction it is followed and the type
// it reaches.
type PathStep struct{ Via, Dir, To string }

func (c Criteria) queryCount() (n int) {
	for _, rc := range c.all() {
		n += len(rc.Any)
	}
	return n
}

// QueryRoom says how many queries the criteria hold of the most there can be, per criterion of the most one may hold,
// and how many alternatives of the most there can be: what a variant has to fit.
func (c Criteria) QueryRoom() map[string]any {
	per := map[string]int{}
	for _, rc := range c.all() {
		per[rc.Name] = len(rc.Any)
	}
	return map[string]any{"queries": c.queryCount(), "queries_most": MaxCriteriaQueries, "per_criterion": per, "per_criterion_most": MaxAnyBranches,
		"alternatives": len(c.Alts), "alternatives_most": MaxAlternatives}
}

func (c Criteria) names() map[string]bool {
	out := map[string]bool{}
	for _, rc := range c.all() {
		out[rc.Name] = true
	}
	for _, a := range c.Alts {
		out[a.Name] = true
	}
	return out
}

// PathAlternative makes the alternative "the same as `from`, but its anchor is reached over path from the subject":
// the founder's other company, the co-investor's portfolio. The path must end at the subject's own type, for the
// anchor's query to go on from there. The new alternative holds the anchor's queries, the first query of from's
// success (the later fact, about the subject itself) and every absence of from, copied as they are (they start at the
// subject), so that a route that raises a subject `from` rules out does not raise it; all of them count against
// MaxCriteriaQueries.
// links says what the version's links join (nil skips the check of the path against them).
func PathAlternative(c Criteria, from, name string, path []PathStep, links Links) (AddAlternative, error) {
	var base *Alternative
	var have []string
	for i := range c.Alts {
		have = append(have, c.Alts[i].Name)
		// the alternative by its name, or by the name of its anchor (a model often names the one it read)
		if c.Alts[i].Name == from || c.Alts[i].Anchor.criterion().Name == from {
			base = &c.Alts[i]
		}
	}
	if base == nil {
		return AddAlternative{}, fmt.Errorf("there is no alternative %q: the criteria's are %s", from, strings.Join(have, ", "))
	}
	if len(path) < 1 || len(path) > MaxPathSteps {
		return AddAlternative{}, fmt.Errorf("a path has 1 to %d links, not %d", MaxPathSteps, len(path))
	}
	at := c.Subject
	for i, st := range path {
		if st.Dir != "out" && st.Dir != "in" {
			return AddAlternative{}, fmt.Errorf("link %d: dir is out or in", i+1)
		}
		if len(links) > 0 {
			ends, ok := links[st.Via]
			if !ok {
				return AddAlternative{}, fmt.Errorf("link %d: %q is not a link of the version (the links are %s)", i+1, st.Via, strings.Join(keysOf(links), ", "))
			}
			near, far := ends.From, ends.To
			if st.Dir == "in" {
				near, far = far, near
			}
			if !slices.Contains(near, at) || !slices.Contains(far, st.To) {
				return AddAlternative{}, fmt.Errorf("link %d: %s %s goes from %s to %s, not from %s to %s", i+1, st.Via, st.Dir, strings.Join(near, "/"), strings.Join(far, "/"), at, st.To)
			}
		}
		at = st.To
	}
	if at != c.Subject {
		return AddAlternative{}, fmt.Errorf("the path ends at %s; it must end at %s, the subject, for the anchor to go on from there", at, c.Subject)
	}
	anchor := base.Anchor.criterion()
	extra := len(anchor.Any)
	if base.Success != nil {
		extra++
	}
	for _, ab := range base.Absent {
		extra += len(ab.Any)
	}
	if len(c.Alts) >= MaxAlternatives {
		return AddAlternative{}, fmt.Errorf("the criteria hold %d alternatives, the most there can be", MaxAlternatives)
	}
	if n := c.queryCount(); n+extra > MaxCriteriaQueries {
		return AddAlternative{}, fmt.Errorf("the criteria hold %d queries of at most %d, and a path alternative needs %d more", n, MaxCriteriaQueries, extra)
	}
	taken := c.names()
	stem := strings.Trim(strings.ToLower(name), "_ ")
	if stem == "" {
		stem = from + "_path"
	}
	unique := func(s string) string {
		s = strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' {
				return r
			}
			return '_'
		}, s)
		s = s[:min(len(s), 32)]
		for i := 2; taken[s] || !nameRE.MatchString(s); i++ {
			suffix := fmt.Sprintf("_%d", i)
			s = strings.Trim(s[:min(len(s), 32-len(suffix))], "_") + suffix
		}
		taken[s] = true
		return s
	}
	alt := Alternative{Name: unique(stem[:min(len(stem), 24)])}
	queries := make([]json.RawMessage, len(anchor.Any))
	for i, raw := range anchor.Any {
		q, err := prefixPath(raw, c.Subject, path)
		if err != nil {
			return AddAlternative{}, fmt.Errorf("the anchor %q query %d: %w", anchor.Name, i+1, err)
		}
		queries[i] = q
	}
	ac := Criterion{Name: unique(alt.Name + "_anchor"), Any: queries}
	switch base.Anchor.(type) {
	case Decided:
		alt.Anchor = Decided{ac, base.Anchor.date()}
	default:
		alt.Anchor = Known{ac, base.Anchor.date()}
	}
	if base.Success != nil {
		alt.Success = &Success{Criterion{Name: unique(alt.Name + "_success"), Any: []json.RawMessage{slices.Clone(base.Success.Any[0])}}, base.Success.Date}
	}
	for _, ab := range base.Absent {
		alt.Absent = append(alt.Absent, Criterion{Name: unique(alt.Name + "_" + ab.Name), Any: slices.Clone(ab.Any)})
	}
	return AddAlternative{Alternative: alt}, nil
}

func keysOf[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// prefixPath is a query that starts at the subject, follows path, and goes on as query did from where the path
// ends: the start's conditions move to the path's last record, the positions of the columns, the order and the
// filters move by the path's length, and column 0 stays the subject's entity.
func prefixPath(query json.RawMessage, subject string, path []PathStep) (json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(query, &m); err != nil {
		return nil, err
	}
	var start map[string]json.RawMessage
	if err := json.Unmarshal(m["start"], &start); err != nil {
		return nil, err
	}
	var where []json.RawMessage
	if len(start["where"]) > 0 {
		if err := json.Unmarshal(start["where"], &where); err != nil {
			return nil, err
		}
	}
	var steps []map[string]json.RawMessage
	if len(m["steps"]) > 0 {
		if err := json.Unmarshal(m["steps"], &steps); err != nil {
			return nil, err
		}
	}
	out := make([]map[string]json.RawMessage, 0, len(path)+len(steps))
	for i, st := range path {
		w := []json.RawMessage{}
		if i == len(path)-1 {
			w = where
		}
		out = append(out, map[string]json.RawMessage{"via": mustJSON(st.Via), "dir": mustJSON(st.Dir), "to": mustJSON(st.To), "where": mustJSON(w)})
	}
	m["start"] = mustJSON(map[string]any{"type": subject, "where": []any{}, "ids": nil, "text": nil})
	m["steps"] = mustJSON(append(out, steps...))
	shift := len(path)
	if len(m["filters"]) > 0 && string(m["filters"]) != "null" {
		var filters []map[string]json.RawMessage
		if err := json.Unmarshal(m["filters"], &filters); err != nil {
			return nil, err
		}
		for _, f := range filters {
			var at int
			if err := json.Unmarshal(f["at"], &at); err != nil {
				return nil, fmt.Errorf("a filter without a position")
			}
			f["at"] = mustJSON(at + shift)
		}
		m["filters"] = mustJSON(filters)
	}
	var ret map[string]map[string]json.RawMessage
	if err := json.Unmarshal(m["return"], &ret); err != nil || ret["rows"] == nil {
		return nil, fmt.Errorf("it does not return rows")
	}
	rows := ret["rows"]
	var cols []map[string]json.RawMessage
	if err := json.Unmarshal(rows["columns"], &cols); err != nil {
		return nil, err
	}
	for i, col := range cols {
		if len(col["expr"]) > 0 && string(col["expr"]) != "null" {
			return nil, fmt.Errorf("column %d is computed, which a path cannot move", i)
		}
		var at int
		if err := json.Unmarshal(col["at"], &at); err != nil {
			return nil, err
		}
		if i == 0 {
			continue // the subject's entity
		}
		col["at"] = mustJSON(at + shift)
	}
	rows["columns"] = mustJSON(cols)
	if len(rows["order_by"]) > 0 && string(rows["order_by"]) != "null" {
		var ob map[string]json.RawMessage
		if err := json.Unmarshal(rows["order_by"], &ob); err != nil {
			return nil, err
		}
		var at int
		if err := json.Unmarshal(ob["at"], &at); err != nil {
			return nil, err
		}
		ob["at"] = mustJSON(at + shift)
		rows["order_by"] = mustJSON(ob)
	}
	m["return"] = mustJSON(map[string]any{"rows": rows})
	return json.Marshal(m)
}

// CondSet sets a condition of the query a branch copy is made from: at Step (-1 is the start) a condition on Prop
// with Op and Value, which replaces the query's condition on that prop or is added to the conditions.
type CondSet struct {
	Step  int
	Prop  string
	Op    string
	Value json.RawMessage
}

// condOps are the operators a condition takes.
var condOps = []string{"=", "!=", "<", "<=", ">", ">=", "contains", "starts_with"}

// BranchWith makes the AddAny that adds to criterion a copy of its query `branch` with the conditions of set: a
// region held by another prop, a stage beside the one it asks. The schema, when it knows the type, says which props
// a condition may name and what their values are.
func BranchWith(c Criteria, criterion string, branch int, set []CondSet, s Schema) (AddAny, error) {
	var rc *roleCriterion
	for _, r := range c.all() {
		if r.Name == criterion {
			r := r
			rc = &r
		}
	}
	if rc == nil {
		return AddAny{}, fmt.Errorf("there is no criterion %q: the criteria's are %s", criterion, strings.Join(keysOf(c.names()), ", "))
	}
	if branch < 0 || branch >= len(rc.Any) {
		return AddAny{}, fmt.Errorf("criterion %q has queries 0 to %d, not %d", criterion, len(rc.Any)-1, branch)
	}
	if len(set) < 1 || len(set) > 4 {
		return AddAny{}, fmt.Errorf("a copy sets 1 to 4 conditions, not %d", len(set))
	}
	if len(rc.Any) >= MaxAnyBranches {
		return AddAny{}, fmt.Errorf("criterion %q holds %d queries, the most it can", criterion, MaxAnyBranches)
	}
	if n := c.queryCount(); n >= MaxCriteriaQueries {
		return AddAny{}, fmt.Errorf("the criteria hold %d queries, the most there can be", MaxCriteriaQueries)
	}
	q, err := parseQuery(rc.Any[branch])
	if err != nil {
		return AddAny{}, err
	}
	out := slices.Clone(rc.Any[branch])
	for _, cs := range set {
		ty := q.Start.Type
		switch {
		case cs.Step >= len(q.Steps):
			return AddAny{}, fmt.Errorf("query %d of %q has steps 0 to %d, not %d", branch, criterion, len(q.Steps)-1, cs.Step)
		case cs.Step >= 0:
			ty = q.Steps[cs.Step].To
		case cs.Step < -1:
			return AddAny{}, fmt.Errorf("step is -1 for the start's conditions, else the step's position")
		}
		if !slices.Contains(condOps, cs.Op) {
			return AddAny{}, fmt.Errorf("op is one of %s", strings.Join(condOps, ", "))
		}
		if st, known := s.Types[ty]; known {
			pt, has := st.Props[cs.Prop]
			if !has {
				return AddAny{}, fmt.Errorf("%s has no property %q: its properties are %s", ty, cs.Prop, strings.Join(keysOf(st.Props), ", "))
			}
			if err := checkValueType(cs, pt); err != nil {
				return AddAny{}, fmt.Errorf("%s.%s: %w", ty, cs.Prop, err)
			}
		}
		at := CondAt{Criterion: criterion, Branch: branch, Step: cs.Step}
		out, err = editWhere(out, at, func(where []map[string]json.RawMessage) ([]map[string]json.RawMessage, error) {
			cond := map[string]json.RawMessage{"prop": mustJSON(cs.Prop), "op": mustJSON(cs.Op), "value": cs.Value}
			for i, w := range where {
				if bytes.Equal(w["prop"], cond["prop"]) {
					where[i] = cond
					return where, nil
				}
			}
			return append(where, cond), nil
		})
		if err != nil {
			return AddAny{}, err
		}
	}
	return AddAny{Criterion: criterion, Query: out}, nil
}

func checkValueType(cs CondSet, pt PropType) error {
	var v any
	if err := json.Unmarshal(cs.Value, &v); err != nil {
		return fmt.Errorf("the value is JSON")
	}
	switch v.(type) {
	case string:
		if pt == PropNumber || pt == PropBool {
			return fmt.Errorf("a %s is compared with a %s, not a string", pt, pt)
		}
	case float64:
		if pt != PropNumber {
			return fmt.Errorf("a %s is compared with a string, not a number", pt)
		}
	case bool:
		if pt != PropBool {
			return fmt.Errorf("a %s is not compared with a boolean", pt)
		}
	default:
		return fmt.Errorf("the value is a string, a number or a boolean")
	}
	return nil
}

// QueryChange is a query a variant holds that the confirmed criteria do not, and what a dry run reads to find the subjects
// it can change the verdict of.
type QueryChange struct {
	Criterion string
	Role      Role
	// Query is the new query (a widening). Left, for a narrowing (the branch with `!=` conditions added), are the
	// confirmed branch's query with each of them as an `=`: the rows the variant leaves out.
	Query json.RawMessage
	Left  []json.RawMessage
}

// ChangesFrom lists the queries of c (a variant's criteria) that confirmed does not hold.
func (c Criteria) ChangesFrom(confirmed Criteria) []QueryChange {
	have := map[string][]json.RawMessage{}
	for _, rc := range confirmed.all() {
		have[rc.Name] = rc.Any
	}
	canon := func(q json.RawMessage) string {
		b, err := Canonical(q)
		if err != nil {
			return string(q)
		}
		return string(b)
	}
	var out []QueryChange
	for _, rc := range c.all() {
		held := map[string]bool{}
		for _, q := range have[rc.Name] {
			held[canon(q)] = true
		}
		for bi, q := range rc.Any {
			if held[canon(q)] {
				continue
			}
			ch := QueryChange{Criterion: rc.Name, Role: rc.Role, Query: q}
			if bi < len(have[rc.Name]) {
				if left, ok := narrowedFrom(have[rc.Name][bi], q); ok {
					ch.Query, ch.Left = nil, left
				}
			}
			out = append(out, ch)
		}
	}
	return out
}

// narrowedFrom says q is the confirmed query with `!=` conditions added at its positions, and gives the confirmed
// query with each added condition as an `=`.
func narrowedFrom(confirmed, q json.RawMessage) (left []json.RawMessage, ok bool) {
	cq, err1 := parseQuery(confirmed)
	nq, err2 := parseQuery(q)
	if err1 != nil || err2 != nil || len(cq.Steps) != len(nq.Steps) || cq.Start.Type != nq.Start.Type {
		return nil, false
	}
	same := func(a, b tCondition) bool { return a.Prop == b.Prop && a.Op == b.Op && bytes.Equal(a.Value, b.Value) }
	positions := func(t tQuery) [][]tCondition {
		out := [][]tCondition{t.Start.Where}
		for _, st := range t.Steps {
			out = append(out, st.Where)
		}
		return out
	}
	cp, np := positions(cq), positions(nq)
	for pos := range cp {
		if len(np[pos]) < len(cp[pos]) {
			return nil, false
		}
		for i, w := range cp[pos] {
			if !same(w, np[pos][i]) {
				return nil, false
			}
		}
		for _, extra := range np[pos][len(cp[pos]):] {
			if extra.Op != "!=" {
				return nil, false
			}
			read, err := editWhere(confirmed, CondAt{Step: pos - 1}, func(where []map[string]json.RawMessage) ([]map[string]json.RawMessage, error) {
				return append(where, map[string]json.RawMessage{"prop": mustJSON(extra.Prop), "op": mustJSON("="), "value": extra.Value}), nil
			})
			if err != nil {
				return nil, false
			}
			left = append(left, read)
		}
	}
	return left, len(left) > 0
}

// PageRead is the Read item of a criterion's query as a page of rows: limit rows from offset, the query's own order.
func PageRead(query json.RawMessage, limit, offset uint) (json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(query, &m); err != nil {
		return nil, err
	}
	var ret map[string]map[string]json.RawMessage
	if err := json.Unmarshal(m["return"], &ret); err != nil || ret["rows"] == nil {
		return nil, fmt.Errorf("it does not return rows")
	}
	ret["rows"]["limit"], ret["rows"]["offset"] = mustJSON(limit), mustJSON(offset)
	m["return"] = mustJSON(ret)
	enc, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]json.RawMessage{"query": enc})
}
