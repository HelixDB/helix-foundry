package findings

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/shopspring/decimal"
)

// Bounds on a hunt's criteria.
const (
	MaxCriteriaQueries = 16
	MaxMatch           = 6
	MaxAlternatives    = 3
	MaxAbsent          = 2
	MaxAnyBranches     = 4
	MaxCriterionRows   = 3
)

// Criteria are what a hunt searches for, confirmed by its owner. The types make
// the bad shapes unrepresentable: no alternative without an anchor, no "after"
// naming a non-anchor, no success without a date. A model drafts them, or a person
// builds them, but only ParseCriteria and Check let them in; and a lead's claims
// are derived from them, never written by a model.
type Criteria struct {
	// Subject is a type of the version.
	Subject string
	// Identity is an `identifiers` prop of Subject (a domain): the lead's identity,
	// what dismissals and twins go by.
	Identity *string
	// Match is why a subject fits (1..6, all must hold).
	Match []Criterion
	// Alts are tried in order: why it was not pursued, and what happened after (1..3).
	Alts []Alternative
	// Rank orders leads; the default is the recency of the success date.
	Rank *Rank
}

// Criterion is one test of a subject: alternatives (OR) of typed queries that
// share one column layout, each starting at Subject with column 0 its entity,
// ordered by date descending, at most 3 rows.
type Criterion struct {
	Name string
	Any  []json.RawMessage
}

// Alternative is one way a subject was missed.
type Alternative struct {
	Name   string
	Anchor Anchor
	// Absent are criteria that must return nothing ("no deal", "no meeting in 180 days"),
	// 0..2.
	Absent []Criterion
	// Success is what happened after the anchor; nil says "Not pursued", never "Missed".
	Success *Success
}

// Anchor is the dated first-party fact a success must come after. Closed:
// Decided and Known.
type Anchor interface {
	criterion() Criterion
	date() uint8
	anchor()
}

type (
	// Decided is a decision dated on a column ("passed on", "went cold on"). Its date
	// may not be a record-creation column.
	Decided struct {
		Criterion
		Date uint8
	}
	// Known is a first-party record that shows the subject was known ("known since": a
	// CRM row, a note, a meeting); its date may be a creation column.
	Known struct {
		Criterion
		Date uint8
	}
)

func (d Decided) criterion() Criterion { return d.Criterion }
func (k Known) criterion() Criterion   { return k.Criterion }
func (d Decided) date() uint8          { return d.Date }
func (k Known) date() uint8            { return k.Date }
func (Decided) anchor()                {}
func (Known) anchor()                  {}

// Success is a dated row after the anchor, proven as periods.
type Success struct {
	Criterion
	Date uint8
}

// Rank orders leads by a number its criterion's first row holds; Scale is fixed
// at confirm (the dry run's median).
type Rank struct {
	Criterion string
	Col       uint8
	Scale     decimal.Decimal
}

var nameRE = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)

// ---- JSON ----

type wireCriterion struct {
	Name string            `json:"name"`
	Any  []json.RawMessage `json:"any"`
	Date *uint8            `json:"date,omitempty"`
}

type wireAlt struct {
	Name    string                   `json:"name"`
	Anchor  map[string]wireCriterion `json:"anchor"`
	Absent  []wireCriterion          `json:"absent"`
	Success *wireCriterion           `json:"success"`
}

type wireCriteria struct {
	Subject      string          `json:"subject"`
	Identity     *string         `json:"identity,omitempty"`
	Match        []wireCriterion `json:"match"`
	Alternatives []wireAlt       `json:"alternatives"`
	Rank         *struct {
		Criterion string `json:"criterion"`
		Col       uint8  `json:"col"`
		Scale     string `json:"scale"`
	} `json:"rank,omitempty"`
}

// ParseCriteria reads criteria JSON without trust: closed (an unknown field is
// refused), every anchor one of `decided` or `known` with a date, a success with
// a date. It checks shape and bounds; Check checks them against the version.
func ParseCriteria(raw []byte) (Criteria, error) {
	c, err := parseCriteria(raw)
	if err != nil {
		return Criteria{}, err
	}
	return c, c.bounds()
}

// parseCriteria reads criteria JSON by its wire shape, without checking bounds.
func parseCriteria(raw []byte) (Criteria, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var w wireCriteria
	if err := dec.Decode(&w); err != nil {
		return Criteria{}, fmt.Errorf("criteria: %w", err)
	}
	if dec.More() {
		return Criteria{}, errors.New("criteria: more than one JSON value")
	}
	c := Criteria{Subject: w.Subject, Identity: w.Identity}
	crit := func(w wireCriterion, dated bool) (Criterion, uint8, error) {
		if dated != (w.Date != nil) {
			return Criterion{}, 0, fmt.Errorf("criterion %q: a date column %s", w.Name, map[bool]string{true: "is required", false: "is not allowed"}[dated])
		}
		var d uint8
		if w.Date != nil {
			d = *w.Date
		}
		return Criterion{Name: w.Name, Any: w.Any}, d, nil
	}
	for _, m := range w.Match {
		cr, _, err := crit(m, false)
		if err != nil {
			return Criteria{}, err
		}
		c.Match = append(c.Match, cr)
	}
	for _, a := range w.Alternatives {
		alt := Alternative{Name: a.Name}
		if len(a.Anchor) != 1 {
			return Criteria{}, fmt.Errorf("alternative %q: an anchor is exactly one of decided and known", a.Name)
		}
		for kind, wc := range a.Anchor {
			cr, d, err := crit(wc, true)
			if err != nil {
				return Criteria{}, err
			}
			switch kind {
			case "decided":
				alt.Anchor = Decided{cr, d}
			case "known":
				alt.Anchor = Known{cr, d}
			default:
				return Criteria{}, fmt.Errorf("alternative %q: anchor %q is not decided or known", a.Name, kind)
			}
		}
		for _, ab := range a.Absent {
			cr, _, err := crit(ab, false)
			if err != nil {
				return Criteria{}, err
			}
			alt.Absent = append(alt.Absent, cr)
		}
		if a.Success != nil {
			cr, d, err := crit(*a.Success, true)
			if err != nil {
				return Criteria{}, err
			}
			alt.Success = &Success{cr, d}
		}
		c.Alts = append(c.Alts, alt)
	}
	if w.Rank != nil {
		scale, err := decimal.NewFromString(w.Rank.Scale)
		if err != nil {
			return Criteria{}, fmt.Errorf("rank scale %q: %w", w.Rank.Scale, err)
		}
		c.Rank = &Rank{Criterion: w.Rank.Criterion, Col: w.Rank.Col, Scale: scale}
	}
	return c, nil
}

// JSON writes criteria as ParseCriteria reads them.
func (c Criteria) JSON() ([]byte, error) {
	wc := func(cr Criterion, date *uint8) wireCriterion {
		return wireCriterion{Name: cr.Name, Any: cr.Any, Date: date}
	}
	w := wireCriteria{Subject: c.Subject, Identity: c.Identity}
	for _, m := range c.Match {
		w.Match = append(w.Match, wc(m, nil))
	}
	for _, a := range c.Alts {
		wa := wireAlt{Name: a.Name, Anchor: map[string]wireCriterion{}}
		d := a.Anchor.date()
		switch a.Anchor.(type) {
		case Decided:
			wa.Anchor["decided"] = wc(a.Anchor.criterion(), &d)
		case Known:
			wa.Anchor["known"] = wc(a.Anchor.criterion(), &d)
		}
		for _, ab := range a.Absent {
			wa.Absent = append(wa.Absent, wc(ab, nil))
		}
		if a.Success != nil {
			sd := a.Success.Date
			s := wc(a.Success.Criterion, &sd)
			wa.Success = &s
		}
		w.Alternatives = append(w.Alternatives, wa)
	}
	if c.Rank != nil {
		w.Rank = &struct {
			Criterion string `json:"criterion"`
			Col       uint8  `json:"col"`
			Scale     string `json:"scale"`
		}{c.Rank.Criterion, c.Rank.Col, c.Rank.Scale.String()}
	}
	return json.Marshal(w)
}

// criteria lists every criterion with its role, in the order reads are made.
type roleCriterion struct {
	Criterion
	Role Role
	Alt  int
	Date *uint8
}

// Role is what a criterion does in a hunt.
type Role string

const (
	RoleMatch   Role = "match"
	RoleAnchor  Role = "anchor"
	RoleAbsent  Role = "absent"
	RoleSuccess Role = "success"
)

func (c Criteria) all() []roleCriterion {
	var out []roleCriterion
	for _, m := range c.Match {
		out = append(out, roleCriterion{Criterion: m, Role: RoleMatch, Alt: -1})
	}
	for i, a := range c.Alts {
		d := a.Anchor.date()
		out = append(out, roleCriterion{Criterion: a.Anchor.criterion(), Role: RoleAnchor, Alt: i, Date: &d})
		for _, ab := range a.Absent {
			out = append(out, roleCriterion{Criterion: ab, Role: RoleAbsent, Alt: i})
		}
		if a.Success != nil {
			sd := a.Success.Date
			out = append(out, roleCriterion{Criterion: a.Success.Criterion, Role: RoleSuccess, Alt: i, Date: &sd})
		}
	}
	return out
}

// bounds checks shape: counts, names.
func (c Criteria) bounds() error {
	switch {
	case c.Subject == "":
		return errors.New("criteria need a subject type")
	case len(c.Match) < 1 || len(c.Match) > MaxMatch:
		return fmt.Errorf("criteria need 1 to %d match criteria, not %d", MaxMatch, len(c.Match))
	case len(c.Alts) < 1 || len(c.Alts) > MaxAlternatives:
		return fmt.Errorf("criteria need 1 to %d alternatives, not %d", MaxAlternatives, len(c.Alts))
	}
	names, queries := map[string]bool{}, 0
	for _, rc := range c.all() {
		switch {
		case !nameRE.MatchString(rc.Name):
			return fmt.Errorf("criterion name %q is not [a-z0-9_]{1,32}", rc.Name)
		case names[rc.Name]:
			return fmt.Errorf("criterion name %q is used twice", rc.Name)
		case len(rc.Any) < 1 || len(rc.Any) > MaxAnyBranches:
			return fmt.Errorf("criterion %q has 1 to %d queries, not %d", rc.Name, MaxAnyBranches, len(rc.Any))
		}
		names[rc.Name] = true
		queries += len(rc.Any)
	}
	for _, a := range c.Alts {
		if !nameRE.MatchString(a.Name) {
			return fmt.Errorf("alternative name %q is not [a-z0-9_]{1,32}", a.Name)
		}
		if len(a.Absent) > MaxAbsent {
			return fmt.Errorf("alternative %q has %d absences; at most %d", a.Name, len(a.Absent), MaxAbsent)
		}
	}
	if queries > MaxCriteriaQueries {
		return fmt.Errorf("criteria hold %d queries; at most %d", queries, MaxCriteriaQueries)
	}
	if c.Rank != nil && !names[c.Rank.Criterion] {
		return fmt.Errorf("rank names %q, which is no criterion", c.Rank.Criterion)
	}
	if c.Rank != nil && !c.Rank.Scale.IsPositive() {
		return errors.New("rank scale must be positive")
	}
	return nil
}

// ---- typed queries ----

type tCondition struct {
	Prop  string          `json:"prop"`
	Op    string          `json:"op"`
	Value json.RawMessage `json:"value,omitempty"`
}

type tColumn struct {
	At   uint            `json:"at"`
	Prop *string         `json:"prop"`
	Expr json.RawMessage `json:"expr,omitempty"`
}

type tQuery struct {
	Start struct {
		Type  string          `json:"type"`
		Where []tCondition    `json:"where"`
		IDs   *[]string       `json:"ids"`
		Keys  json.RawMessage `json:"keys,omitempty"`
		Text  *string         `json:"text"`
	} `json:"start"`
	Steps []struct {
		Via   string       `json:"via"`
		Dir   string       `json:"dir"`
		To    string       `json:"to"`
		Where []tCondition `json:"where"`
	} `json:"steps"`
	Filters []json.RawMessage `json:"filters"`
	Return  struct {
		Rows *struct {
			Columns []tColumn `json:"columns"`
			Limit   uint      `json:"limit"`
			Offset  uint      `json:"offset"`
			OrderBy *struct {
				At   uint            `json:"at"`
				Prop *string         `json:"prop"`
				Expr json.RawMessage `json:"expr,omitempty"`
				Desc bool            `json:"desc"`
			} `json:"order_by"`
		} `json:"rows"`
		Count      json.RawMessage `json:"count"`
		GroupCount json.RawMessage `json:"group_count"`
		Aggregate  json.RawMessage `json:"aggregate"`
	} `json:"return"`
}

func parseQuery(raw json.RawMessage) (tQuery, error) {
	var q tQuery
	if err := json.Unmarshal(raw, &q); err != nil {
		return tQuery{}, fmt.Errorf("query: %w", err)
	}
	return q, nil
}

// typeAt is the type at a position of the query's path.
func (q tQuery) typeAt(pos uint) (string, bool) {
	if pos == 0 {
		return q.Start.Type, true
	}
	if int(pos) > len(q.Steps) {
		return "", false
	}
	return q.Steps[pos-1].To, true
}

// WithIDs is a query with start.ids set: how a per-subject read is made of
// a criterion's query, the rest verbatim.
func WithIDs(query json.RawMessage, ids []string) (json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(query, &m); err != nil {
		return nil, fmt.Errorf("query: %w", err)
	}
	var start map[string]json.RawMessage
	if err := json.Unmarshal(m["start"], &start); err != nil {
		return nil, fmt.Errorf("query start: %w", err)
	}
	enc, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	start["ids"] = enc
	if m["start"], err = json.Marshal(start); err != nil {
		return nil, err
	}
	return json.Marshal(m)
}

// ---- Check ----

// PropType is the kind of a property, as the version declares it.
type PropType string

const (
	PropDate     PropType = "date"
	PropDateTime PropType = "datetime"
	PropNumber   PropType = "number"
	PropText     PropType = "text"
	PropBool     PropType = "bool"
)

// SchemaType is a type of the version.
type SchemaType struct {
	Props       map[string]PropType
	Identifiers []string
}

// Schema is what Check needs of the version: its types and props, and which
// sources fill each type (the plan's Fills).
type Schema struct {
	Types map[string]SchemaType
	Fills map[string][]string
}

// Warning is something Check lets through that a person should see at confirm.
type Warning struct{ Message string }

// creationColumns are record-creation props: a pipeline entry is created before (often long
// before) a pass, so one may anchor "known since" and never "passed on".
var creationColumns = map[string]bool{
	"createdat": true, "createdon": true, "created": true, "createdate": true, "creationdate": true,
	"createdtime": true, "datecreated": true, "addedat": true, "recordcreatedat": true, "createddate": true,
	"createtime": true, "createdts": true,
}

func isCreationColumn(prop string) bool {
	return creationColumns[strings.NewReplacer("_", "", "-", "", " ", "").Replace(strings.ToLower(prop))]
}

// Check refuses criteria that don't fit the version, and warns of those that
// may screen out what they look for. Refused: a Subject that isn't a type; a query not
// starting at Subject, with ids, keys or text set, not returning rows, whose column 0
// isn't the subject, unordered by date descending or over 3 rows; a date column that isn't a date prop; `Any`
// queries of one criterion with different column layouts; an `Absent` whose steps' types
// no source fills; a `Decided` date that is a record-creation column; a numeric floor on a
// prop with a `<prop>_currency` sibling unless the query also fixes that currency; an
// Identity that isn't one of Subject's identifiers (or isn't a column of the first match).
// Warned: a Match condition on a current Subject prop where a dated row type of the
// criteria has the prop's value at the time (`stage` beside `stage_at_decision`).
func (c Criteria) Check(s Schema) ([]Warning, error) {
	if err := c.bounds(); err != nil {
		return nil, err
	}
	subject, ok := s.Types[c.Subject]
	if !ok {
		return nil, fmt.Errorf("subject %q is not a type of the version", c.Subject)
	}
	if c.Identity != nil && !slices.Contains(subject.Identifiers, *c.Identity) {
		return nil, fmt.Errorf("identity %q is not one of %s's identifiers", *c.Identity, c.Subject)
	}
	var warnings []Warning
	rowTypes := map[string]bool{}
	for _, rc := range c.all() {
		var layout []string
		for i, raw := range rc.Any {
			q, err := parseQuery(raw)
			if err != nil {
				return nil, fmt.Errorf("criterion %q: %w", rc.Name, err)
			}
			l, err := c.checkQuery(rc, i, q, s)
			if err != nil {
				return nil, fmt.Errorf("criterion %q query %d: %w", rc.Name, i+1, err)
			}
			if i == 0 {
				layout = l
			} else if !slices.Equal(layout, l) {
				return nil, fmt.Errorf("criterion %q: its queries return different columns (%v and %v)", rc.Name, layout, l)
			}
			for _, st := range q.Steps {
				rowTypes[st.To] = true
				if rc.Role == RoleAbsent && len(s.Fills[st.To]) == 0 {
					return nil, fmt.Errorf("criterion %q: no source fills %s, so its absence proves nothing", rc.Name, st.To)
				}
			}
			if rc.Role == RoleAbsent && len(s.Fills[q.Start.Type]) == 0 {
				return nil, fmt.Errorf("criterion %q: no source fills %s, so its absence proves nothing", rc.Name, q.Start.Type)
			}
		}
		if c.Rank != nil && c.Rank.Criterion == rc.Name && int(c.Rank.Col) >= len(layout) {
			return nil, fmt.Errorf("rank column %d is not one of %q's %d columns", c.Rank.Col, rc.Name, len(layout))
		}
		if c.Rank != nil && c.Rank.Criterion == rc.Name && layout[c.Rank.Col] != "number" {
			return nil, fmt.Errorf("rank column %d of %q is a %s, not a number", c.Rank.Col, rc.Name, layout[c.Rank.Col])
		}
		if c.Identity != nil && rc.Role == RoleMatch && rc.Name == c.Match[0].Name {
			for i, raw := range rc.Any {
				q, _ := parseQuery(raw)
				if q.Return.Rows == nil || identityColumn(q, *c.Identity) < 0 {
					return nil, fmt.Errorf("criterion %q query %d: the first match returns the identity %q as a column", rc.Name, i+1, *c.Identity)
				}
			}
		}
	}
	for _, m := range c.Match {
		for _, raw := range m.Any {
			q, _ := parseQuery(raw)
			for _, cond := range q.Start.Where {
				for t := range rowTypes {
					for prop := range s.Types[t].Props {
						if prop == cond.Prop || strings.HasPrefix(prop, cond.Prop+"_at_") {
							warnings = append(warnings, Warning{fmt.Sprintf("%s.%s is read as it is now; %s.%s holds it as it was then, which companies that moved on may no longer match", c.Subject, cond.Prop, t, prop)})
						}
					}
				}
			}
		}
	}
	sort.Slice(warnings, func(i, j int) bool { return warnings[i].Message < warnings[j].Message })
	return slices.CompactFunc(warnings, func(a, b Warning) bool { return a.Message == b.Message }), nil
}

// identityColumn is the column of q that reads the identity prop at position 0, or -1.
func identityColumn(q tQuery, prop string) int {
	if q.Return.Rows == nil {
		return -1
	}
	return slices.IndexFunc(q.Return.Rows.Columns, func(c tColumn) bool { return c.At == 0 && c.Prop != nil && *c.Prop == prop })
}

// checkQuery returns the query's column layout: per column "entity", "date", "number", "text" or "expr".
func (c Criteria) checkQuery(rc roleCriterion, branch int, q tQuery, s Schema) ([]string, error) {
	switch {
	case q.Start.Type != c.Subject:
		return nil, fmt.Errorf("starts at %q, not the subject %q", q.Start.Type, c.Subject)
	case q.Start.IDs != nil || len(q.Start.Keys) > 0 && string(q.Start.Keys) != "null" || q.Start.Text != nil:
		return nil, errors.New("sets start ids, keys or text: a hunt names its subjects itself")
	case q.Return.Rows == nil:
		return nil, errors.New("does not return rows")
	}
	r := q.Return.Rows
	if len(r.Columns) < 1 || len(r.Columns) > 20 {
		return nil, fmt.Errorf("returns %d columns; 1 to 20", len(r.Columns))
	}
	if col := r.Columns[0]; col.At != 0 || col.Prop != nil || len(col.Expr) > 0 && string(col.Expr) != "null" {
		return nil, errors.New("column 0 is not the subject's entity (position 0)")
	}
	if r.Limit < 1 || r.Limit > MaxCriterionRows {
		return nil, fmt.Errorf("limit is %d; 1 to %d", r.Limit, MaxCriterionRows)
	}
	if r.Offset != 0 {
		return nil, errors.New("sets an offset")
	}
	if r.OrderBy == nil || !r.OrderBy.Desc || r.OrderBy.Prop == nil {
		return nil, errors.New("is not ordered by a property, latest first")
	}
	layout := make([]string, len(r.Columns))
	for i, col := range r.Columns {
		switch {
		case len(col.Expr) > 0 && string(col.Expr) != "null":
			layout[i] = "expr"
		case col.Prop == nil:
			layout[i] = "entity"
		default:
			t, ok := q.typeAt(col.At)
			if !ok {
				return nil, fmt.Errorf("column %d is at position %d, past the path", i, col.At)
			}
			pt, ok := s.Types[t].Props[*col.Prop]
			if !ok && *col.Prop != "name" {
				return nil, fmt.Errorf("column %d: %s has no property %q", i, t, *col.Prop)
			}
			switch pt {
			case PropDate, PropDateTime:
				layout[i] = "date"
			case PropNumber:
				layout[i] = "number"
			default:
				layout[i] = "text"
			}
		}
	}
	if rc.Date != nil {
		d := int(*rc.Date)
		if d < 1 || d >= len(layout) || layout[d] != "date" {
			return nil, fmt.Errorf("date column %d is not a date property", d)
		}
		ob, col := r.OrderBy, r.Columns[d]
		if ob.At != col.At || *ob.Prop != *col.Prop {
			return nil, errors.New("is not ordered by its date column, latest first")
		}
		if _, ok := rc.criterionAnchor(c).(Decided); ok && isCreationColumn(*col.Prop) {
			return nil, fmt.Errorf("a decision cannot be dated by %q, a record-creation column: use it only for \"known since\"", *col.Prop)
		}
	}
	if err := checkFloors(q, s); err != nil {
		return nil, err
	}
	return layout, nil
}

// criterionAnchor is the anchor of the alternative this criterion anchors, if it does.
func (rc roleCriterion) criterionAnchor(c Criteria) Anchor {
	if rc.Role != RoleAnchor {
		return nil
	}
	return c.Alts[rc.Alt].Anchor
}

// checkFloors refuses a numeric floor on a prop with a currency sibling unless the
// same conditions fix the currency: there is no conversion.
func checkFloors(q tQuery, s Schema) error {
	check := func(typ string, where []tCondition) error {
		for _, cond := range where {
			if cond.Op != ">" && cond.Op != ">=" {
				continue
			}
			if _, ok := s.Types[typ].Props[cond.Prop+"_currency"]; !ok {
				continue
			}
			if !slices.ContainsFunc(where, func(o tCondition) bool { return o.Prop == cond.Prop+"_currency" && o.Op == "=" }) {
				return fmt.Errorf("a floor on %s.%s without fixing %s_currency: amounts in other currencies are not converted", typ, cond.Prop, cond.Prop)
			}
		}
		return nil
	}
	if err := check(q.Start.Type, q.Start.Where); err != nil {
		return err
	}
	for _, st := range q.Steps {
		if err := check(st.To, st.Where); err != nil {
			return err
		}
	}
	return nil
}

// ---- Words ----

// WordLine is one criterion in words.
type WordLine struct {
	Role     Role
	Name     string
	Segments []Segment
}

// Words renders each criterion in words, values as chips without evidence:
// "Deal whose status is Passed". Alternatives of a criterion read "or".
func (c Criteria) Words(names Names) []WordLine {
	var out []WordLine
	for _, rc := range c.all() {
		line := WordLine{Role: rc.Role, Name: rc.Name}
		for i, raw := range rc.Any {
			if i > 0 {
				line.Segments = append(line.Segments, Text{" or "})
			}
			q, err := parseQuery(raw)
			if err != nil {
				line.Segments = append(line.Segments, Text{"(unreadable query)"})
				continue
			}
			line.Segments = append(line.Segments, queryWords(q, names)...)
		}
		out = append(out, line)
	}
	return out
}

var opWords = map[string]string{
	"=": "is", "!=": "is not", "<": "is below", "<=": "is at most", ">": "is above", ">=": "is at least",
	"contains": "contains", "starts_with": "starts with", "is_null": "is empty", "not_null": "is set",
}

// relDayOpWords are the words of a comparison with a day counted from today: ">= today-180d" is the last 180 days,
// which "is at least 180 days ago" would say the other way round.
var relDayOpWords = map[string]string{"<": "is before", "<=": "is on or before", ">": "is after", ">=": "is on or after"}

func queryWords(q tQuery, names Names) []Segment {
	var out []Segment
	text := func(s string) { out = append(out, Text{s}) }
	conds := func(ty string, where []tCondition) {
		for i, w := range where {
			if i == 0 {
				text(" whose ")
			} else {
				text(" and ")
			}
			out = append(out, SegmentValue{Display: names.Name(NameProp, ty, w.Prop)})
			words := opWords[w.Op]
			var day string
			if json.Unmarshal(w.Value, &day) == nil && (day == "today" || relDay.MatchString(day)) && relDayOpWords[w.Op] != "" {
				words = relDayOpWords[w.Op]
			}
			text(" " + words)
			if w.Op != "is_null" && w.Op != "not_null" {
				text(" ")
				out = append(out, SegmentValue{Display: valueWords(w.Value)})
			}
		}
	}
	text(names.Name(NameType, "", q.Start.Type))
	conds(q.Start.Type, q.Start.Where)
	from := q.Start.Type
	for _, st := range q.Steps {
		text(", " + names.Name(NameLink, from, st.Via) + " ")
		text(names.Name(NameType, "", st.To))
		conds(st.To, st.Where)
		from = st.To
	}
	return out
}

var relDay = regexp.MustCompile(`^today([+-])(\d+)d$`)

func valueWords(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		switch m := relDay.FindStringSubmatch(s); {
		case s == "today":
			return "today"
		case m != nil && m[1] == "-":
			return m[2] + " days ago"
		case m != nil:
			return "in " + m[2] + " days"
		}
		return s
	}
	return strings.Trim(string(raw), `"`)
}

// SegmentsText is segments as one plain string, a value as its display.
func SegmentsText(segs []Segment) string { return plainText(segs) }

func plainText(segs []Segment) string {
	var b strings.Builder
	for _, s := range segs {
		switch s := s.(type) {
		case Text:
			b.WriteString(s.S)
		case SegmentValue:
			b.WriteString(s.Display)
		}
	}
	return b.String()
}
