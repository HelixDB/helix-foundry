package score

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/sample"
)

// VCEngine answers the typed reads of hunt criteria over the VC fixture's tables, as the engine does over the load of
// the ready-made version (backend/sample/vc.json): each table row binds the entities and links its mapping names, and
// a read is a walk over them. It reads no document, so a prop only a press release states (Company.press_round_*)
// is empty. It is the reference a drafted hunt's answer set is scored by, where the stack's engine is not at hand.
// A date condition's `today` is the sample's anchor day, the day every read of the sample is asked on.
type VCEngine struct {
	today    findings.Day
	dates    map[string]map[string]bool      // the date props of a type: true for a datetime, false for a date
	entities map[string]map[string]*vcEntity // by type, then id
	links    map[string][]vcEdge             // by link name
	names    map[string]string               // the prop an entity's name is read from, by type
}

// vcCond is a condition of a typed query as it is written; vcTest is it read.
type vcCond struct {
	Prop  string          `json:"prop"`
	Op    string          `json:"op"`
	Value json.RawMessage `json:"value"`
}

type vcTest struct {
	prop, op string
	want     any
}

type vcEntity struct {
	typ, id string
	props   map[string]any
}

type vcEdge struct{ from, to string }

// LoadVCEngine reads the fixture's SQL (tests/findings/vc/vc.sql) and the bundle's mappings.
func LoadVCEngine(sqlPath, bundlePath string) (*VCEngine, error) {
	raw, err := os.ReadFile(sqlPath)
	if err != nil {
		return nil, err
	}
	tables, err := parseInserts(string(raw))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", sqlPath, err)
	}
	raw, err = os.ReadFile(bundlePath)
	if err != nil {
		return nil, err
	}
	var bundle struct {
		OntologyTOML string `json:"ontology_toml"`
		MappingsTOML string `json:"mappings_toml"`
	}
	if err := json.Unmarshal(raw, &bundle); err != nil {
		return nil, fmt.Errorf("%s: %w", bundlePath, err)
	}
	var ont struct {
		Types map[string]struct {
			Names []string          `toml:"names"`
			Props map[string]string `toml:"props"`
		} `toml:"types"`
	}
	if _, err := toml.Decode(bundle.OntologyTOML, &ont); err != nil {
		return nil, err
	}
	var maps struct {
		Mappings map[string]struct {
			Links []struct{ Link, From, To string } `toml:"links"`
			Bind  map[string]struct {
				Type    string                    `toml:"type"`
				Key     map[string]map[string]any `toml:"key"`
				Props   map[string]any            `toml:"props"`
				Missing string                    `toml:"missing"`
			} `toml:"bind"`
		} `toml:"mappings"`
	}
	if _, err := toml.Decode(bundle.MappingsTOML, &maps); err != nil {
		return nil, err
	}
	e := &VCEngine{today: findings.MustDay(sample.AnchorDate), dates: map[string]map[string]bool{},
		entities: map[string]map[string]*vcEntity{}, links: map[string][]vcEdge{}, names: map[string]string{}}
	for ty, t := range ont.Types {
		for prop, kind := range t.Props {
			if pt := propType(kind); pt == findings.PropDate || pt == findings.PropDateTime {
				if e.dates[ty] == nil {
					e.dates[ty] = map[string]bool{}
				}
				e.dates[ty][prop] = pt == findings.PropDateTime
			}
		}
		if len(t.Names) > 0 {
			e.names[ty] = t.Names[0]
		}
	}
	// field reads a mapping's field of a row, as its transforms leave it.
	field := func(row map[string]any, spec any) any {
		switch s := spec.(type) {
		case string:
			return row[s]
		case map[string]any:
			v, _ := row[fmt.Sprint(s["field"])].(string)
			if row[fmt.Sprint(s["field"])] == nil {
				return nil
			}
			for _, tr := range s["transform"].([]any) {
				switch tr {
				case "upper":
					v = strings.ToUpper(v)
				case "collapse_ws":
					v = strings.Join(strings.Fields(v), " ")
				}
			}
			return v
		}
		return nil
	}
	for name, m := range maps.Mappings {
		for _, row := range tables[name] {
			ids := map[string]string{}
			for bind, b := range m.Bind {
				var key any
				for _, spec := range b.Key {
					key = field(row, map[string]any{"field": spec["field"], "transform": spec["transform"]})
				}
				id, ok := key.(string)
				if !ok {
					continue
				}
				ids[bind] = id
				if b.Missing == "report" {
					continue
				}
				if e.entities[b.Type] == nil {
					e.entities[b.Type] = map[string]*vcEntity{}
				}
				ent := e.entities[b.Type][id]
				if ent == nil {
					ent = &vcEntity{typ: b.Type, id: id, props: map[string]any{}}
					e.entities[b.Type][id] = ent
				}
				for prop, spec := range b.Props {
					if v := field(row, spec); v != nil {
						ent.props[prop] = v
					}
				}
			}
			for _, l := range m.Links {
				from, to := ids[l.From], ids[l.To]
				if from != "" && to != "" {
					e.links[l.Link] = append(e.links[l.Link], vcEdge{from, to})
				}
			}
		}
	}
	return e, nil
}

var insertInto = regexp.MustCompile(`(?s)INSERT INTO (\w+) \(([^)]*)\) VALUES\s*(.*?);\n`)

// parseInserts reads the INSERT statements the generator writes: a table's columns, then rows of quoted text,
// numbers and NULL. Timestamps come out as RFC 3339, so they compare with a date as text does.
func parseInserts(sql string) (map[string][]map[string]any, error) {
	out := map[string][]map[string]any{}
	for _, m := range insertInto.FindAllStringSubmatch(sql, -1) {
		var cols []string
		for _, c := range strings.Split(m[2], ",") {
			cols = append(cols, strings.TrimSpace(c))
		}
		body := m[3]
		for i := 0; i < len(body); {
			if body[i] != '(' {
				i++
				continue
			}
			i++
			row := map[string]any{}
			for c := 0; ; c++ {
				for body[i] == ' ' {
					i++
				}
				var v any
				switch {
				case body[i] == '\'':
					var b strings.Builder
					for i++; ; i++ {
						if body[i] == '\'' {
							if i+1 < len(body) && body[i+1] == '\'' {
								b.WriteByte('\'')
								i++
								continue
							}
							i++
							break
						}
						b.WriteByte(body[i])
					}
					v = vcTime(b.String())
				default:
					j := i
					for body[j] != ',' && body[j] != ')' {
						j++
					}
					tok := strings.TrimSpace(body[i:j])
					i = j
					switch f, err := strconv.ParseFloat(tok, 64); {
					case tok == "NULL":
					case err == nil:
						v = f
					default:
						return nil, fmt.Errorf("a value %q in %s", tok, m[1])
					}
				}
				if c >= len(cols) {
					return nil, fmt.Errorf("a row of %s has more values than its %d columns", m[1], len(cols))
				}
				if v != nil {
					row[cols[c]] = v
				}
				if body[i] == ')' {
					i++
					break
				}
				i++ // the comma
			}
			out[m[1]] = append(out[m[1]], row)
		}
	}
	return out, nil
}

var sqlTimestamp = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2}) (\d{2}:\d{2}:\d{2})\+00$`)

func vcTime(s string) string {
	if m := sqlTimestamp.FindStringSubmatch(s); m != nil {
		return m[1] + "T" + m[2] + "Z"
	}
	return s
}

// Subjects are the ids of the entities of a type.
func (e *VCEngine) Subjects(typ string) []string {
	var ids []string
	for id := range e.entities[typ] {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// Read answers one read item of a criterion: {"query": …} returning rows. An anchor's or a success's read leaves out
// the rows dated an import day (skipImportDays), which the gate sets aside; a match or an absence counts them.
func (e *VCEngine) Read(read json.RawMessage, skipImportDays bool) (json.RawMessage, error) {
	var item struct {
		Query struct {
			Start struct {
				Type  string    `json:"type"`
				Where []vcCond  `json:"where"`
				IDs   *[]string `json:"ids"`
			} `json:"start"`
			Steps []struct {
				Via   string   `json:"via"`
				Dir   string   `json:"dir"`
				To    string   `json:"to"`
				Where []vcCond `json:"where"`
			} `json:"steps"`
			Return struct {
				Rows *struct {
					Columns []struct {
						At   int     `json:"at"`
						Prop *string `json:"prop"`
					} `json:"columns"`
					Limit   int `json:"limit"`
					OrderBy *struct {
						At   int    `json:"at"`
						Prop string `json:"prop"`
						Desc bool   `json:"desc"`
					} `json:"order_by"`
				} `json:"rows"`
			} `json:"return"`
		} `json:"query"`
	}
	if err := json.Unmarshal(read, &item); err != nil {
		return nil, err
	}
	q := item.Query
	if q.Return.Rows == nil {
		return nil, fmt.Errorf("the engine answers rows reads only")
	}
	// A condition on a date prop reads its value as a dateOperand, once, before any entity is tested.
	compile := func(typ string, where []vcCond) ([]vcTest, error) {
		tests := make([]vcTest, len(where))
		for i, w := range where {
			tests[i] = vcTest{prop: w.Prop, op: w.Op}
			if len(w.Value) > 0 {
				_ = json.Unmarshal(w.Value, &tests[i].want)
			}
			datetime, isDate := e.dates[typ][w.Prop]
			if !isDate || w.Op == "is_null" || w.Op == "not_null" {
				continue
			}
			if w.Op == "contains" || w.Op == "starts_with" {
				return nil, fmt.Errorf("%s.%s is a date: %s tests text", typ, w.Prop, w.Op)
			}
			operand, err := parseDateOperand(tests[i].want)
			if err != nil {
				return nil, fmt.Errorf("%s.%s %s: %w", typ, w.Prop, w.Op, err)
			}
			tests[i].want = operand.text(e.today, datetime)
		}
		return tests, nil
	}
	holds := func(ent *vcEntity, tests []vcTest) bool {
		for _, t := range tests {
			if !vcCompare(ent.props[t.prop], t.op, t.want) {
				return false
			}
		}
		return true
	}
	startTests, err := compile(q.Start.Type, q.Start.Where)
	if err != nil {
		return nil, err
	}
	stepTests := make([][]vcTest, len(q.Steps))
	for i, st := range q.Steps {
		if stepTests[i], err = compile(st.To, st.Where); err != nil {
			return nil, err
		}
	}
	var paths [][]*vcEntity
	for _, ent := range e.entities[q.Start.Type] {
		if q.Start.IDs != nil && !contains(*q.Start.IDs, ent.id) || !holds(ent, startTests) {
			continue
		}
		paths = append(paths, []*vcEntity{ent})
	}
	for i, st := range q.Steps {
		var next [][]*vcEntity
		for _, p := range paths {
			from := p[len(p)-1]
			for _, edge := range e.links[st.Via] {
				var toID string
				switch {
				case st.Dir == "out" && edge.from == from.id:
					toID = edge.to
				case st.Dir == "in" && edge.to == from.id:
					toID = edge.from
				default:
					continue
				}
				if ent := e.entities[st.To][toID]; ent != nil && holds(ent, stepTests[i]) {
					next = append(next, append(append([]*vcEntity(nil), p...), ent))
				}
			}
		}
		paths = next
	}
	r := q.Return.Rows
	if ob := r.OrderBy; ob != nil {
		// A row with no value of the ordering prop is not a row of it (an assumption: the criteria read dates), and
		// nor is one dated an import day: the gate sets those aside as unfilled (findings.BulkDays).
		paths = slices.DeleteFunc(paths, func(p []*vcEntity) bool {
			v, ok := p[ob.At].props[ob.Prop].(string)
			return !ok && p[ob.At].props[ob.Prop] == nil || ok && skipImportDays && e.bulkDay(p[ob.At].typ, ob.Prop, v)
		})
		sort.SliceStable(paths, func(i, j int) bool {
			a, b := paths[i][ob.At].props[ob.Prop], paths[j][ob.At].props[ob.Prop]
			if a == nil || b == nil {
				return a != nil && b == nil
			}
			return vcLess(b, a)
		})
	}
	total := len(paths)
	if r.Limit > 0 && len(paths) > r.Limit {
		paths = paths[:r.Limit]
	}
	rows := make([]map[string]any, 0, len(paths))
	for _, p := range paths {
		cells := make([]any, len(r.Columns))
		for i, col := range r.Columns {
			ent := p[col.At]
			if col.Prop == nil {
				cells[i] = map[string]any{"type": ent.typ, "id": ent.id, "name": e.nameOf(ent)}
			} else {
				cells[i] = ent.props[*col.Prop]
			}
		}
		rows = append(rows, map[string]any{"cells": cells, "edges": []any{}})
	}
	return json.Marshal(map[string]any{"kind": "query", "query_echo": map[string]any{},
		"result": map[string]any{"kind": "rows", "rows": rows, "total": total},
		"stats":  map[string]any{"matched": total, "patterns": 1, "terminal": "store"}})
}

// bulkDay says value is a day at least 5% of a prop's values, and at least 20, hold: an import day.
func (e *VCEngine) bulkDay(typ, prop, value string) bool {
	if len(value) != len("2006-01-02") {
		return false
	}
	n, same := 0, 0
	for _, ent := range e.entities[typ] {
		if v, ok := ent.props[prop].(string); ok {
			n++
			if v == value {
				same++
			}
		}
	}
	return same >= 20 && same*20 >= n
}

func (e *VCEngine) nameOf(ent *vcEntity) string {
	if s, ok := ent.props[e.names[ent.typ]].(string); ok {
		return s
	}
	return ent.id
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// vcLess orders two values of one kind, numbers by size and text as is (dates and timestamps are ISO text).
func vcLess(a, b any) bool {
	if x, ok := a.(float64); ok {
		y, _ := b.(float64)
		return x < y
	}
	return fmt.Sprint(a) < fmt.Sprint(b)
}

// vcCompare is a condition of a typed query: a missing value fails every test but is_null and !=.
func vcCompare(have any, op string, want any) bool {
	switch op {
	case "is_null":
		return have == nil
	case "not_null":
		return have != nil
	case "!=":
		return have == nil || fmt.Sprint(have) != fmt.Sprint(want)
	}
	if have == nil || want == nil {
		return false
	}
	switch op {
	case "=":
		return fmt.Sprint(have) == fmt.Sprint(want)
	case "contains":
		return strings.Contains(fmt.Sprint(have), fmt.Sprint(want))
	case "starts_with":
		return strings.HasPrefix(fmt.Sprint(have), fmt.Sprint(want))
	}
	_, num := have.(float64)
	_, wnum := want.(float64)
	if num != wnum {
		return false
	}
	switch op {
	case "<":
		return vcLess(have, want)
	case "<=":
		return !vcLess(want, have)
	case ">":
		return vcLess(want, have)
	case ">=":
		return !vcLess(have, want)
	}
	return false
}

// Leads are the companies' identities (their domains) the criteria find over the tables: every subject's reads
// answered by the engine and the criteria's own derivation, as the worker's pass makes them.
func (e *VCEngine) Leads(c findings.Criteria, fills map[string][]string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, id := range e.Subjects(c.Subject) {
		reads, err := c.SubjectReads(id)
		if err != nil {
			return nil, err
		}
		outcomes := map[findings.EvidenceID]findings.Outcome{}
		for _, r := range reads {
			answer, err := e.Read(r.Read, r.Role == findings.RoleAnchor || r.Role == findings.RoleSuccess)
			if err != nil {
				return nil, err
			}
			outcomes[r.ID] = findings.Answered{Answer: answer}
		}
		d, err := c.Derive(findings.LeadInput{Goal: "draft", Rev: 1, Subject: findings.EntityRef{Type: c.Subject, ID: id}, Outcomes: outcomes,
			Names: findings.PlainNames{}, Fills: fills, Stamp: findings.Stamp{AskedOn: e.today}})
		if err != nil {
			return nil, fmt.Errorf("%s: %w", id, err)
		}
		if d.Candidate == nil {
			continue
		}
		lead, ok := d.Candidate.Body.(findings.Lead)
		if !ok || seen[lead.Identity] {
			continue
		}
		seen[lead.Identity] = true
		out = append(out, lead.Identity)
	}
	sort.Strings(out)
	return out, nil
}

// TopValues mimics the draft prompt's `values|Type|prop` measures over the tables: per type, the most common values
// (at most perProp) of up to perType text props that are no identifier, in the alphabetical order the plan's keys
// sort in, and at most maxProps in all. Which props the engine's plan measures is its own; here they are the
// categorical ones (at most 50 distinct values).
func (e *VCEngine) TopValues(schema findings.Schema, maxProps, perType, perProp int) map[string]map[string][]string {
	type cand struct{ typ, prop string }
	var cands []cand
	for ty, t := range schema.Types {
		for p, kind := range t.Props {
			if kind == findings.PropText && !slices.Contains(t.Identifiers, p) {
				cands = append(cands, cand{ty, p})
			}
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		return cands[i].typ+"|"+cands[i].prop < cands[j].typ+"|"+cands[j].prop
	})
	out := map[string]map[string][]string{}
	count, per := 0, map[string]int{}
	for _, c := range cands {
		if count >= maxProps || per[c.typ] >= perType {
			continue
		}
		freq := map[string]int{}
		for _, ent := range e.entities[c.typ] {
			if v, ok := ent.props[c.prop].(string); ok && v != "" {
				freq[v]++
			}
		}
		if len(freq) == 0 || len(freq) > 50 {
			continue
		}
		values := make([]string, 0, len(freq))
		for v := range freq {
			values = append(values, v)
		}
		sort.Slice(values, func(i, j int) bool {
			if freq[values[i]] != freq[values[j]] {
				return freq[values[i]] > freq[values[j]]
			}
			return values[i] < values[j]
		})
		values = values[:min(len(values), perProp)]
		if out[c.typ] == nil {
			out[c.typ] = map[string][]string{}
		}
		out[c.typ][c.prop] = values
		count++
		per[c.typ]++
	}
	return out
}
