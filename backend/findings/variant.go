package findings

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

// CondAt addresses one condition of a criterion's query: Step -1 is the
// start's `where`, otherwise that step's.
type CondAt struct {
	Criterion string
	Branch    int
	Step      int
	Cond      int
}

// Delta is a typed change to confirmed criteria that a hunter proposes and a
// person confirms. Closed: AddValues, ExcludeValues, DropCondition, AddAny, AddAlternative.
type Delta interface {
	// Apply makes a copy of criteria with the change, checking the shape's bounds (the caller
	// runs Check on it before it is confirmed).
	Apply(Criteria) (Criteria, error)
	delta()
	// fields are what the variant's fingerprint is made of.
	fields() []string
}

type (
	// AddValues widens a condition: one more branch per value, a copy of the branch with
	// the condition's value replaced (a synonym, a neighbouring value).
	AddValues struct {
		At     CondAt
		Values []json.RawMessage
	}
	// ExcludeValues narrows a branch with a `!=` condition per value on the condition's prop
	// (from dismissals).
	ExcludeValues struct {
		At     CondAt
		Values []json.RawMessage
	}
	// DropCondition removes a condition, never from an anchor or a success.
	DropCondition struct{ At CondAt }
	// AddAny adds a query to a criterion's alternatives (a relocated region by a deal-level
	// prop).
	AddAny struct {
		Criterion string
		Query     json.RawMessage
	}
	// AddAlternative adds a way of missing: a path such as a founder's next company.
	AddAlternative struct{ Alternative Alternative }
)

func (AddValues) delta()      {}
func (ExcludeValues) delta()  {}
func (DropCondition) delta()  {}
func (AddAny) delta()         {}
func (AddAlternative) delta() {}

func (a CondAt) key() string {
	return fmt.Sprintf("%s/%d/%d/%d", a.Criterion, a.Branch, a.Step, a.Cond)
}

func canonicalAll(vs []json.RawMessage) []string {
	out := make([]string, 0, len(vs))
	for _, v := range vs {
		c, err := Canonical(v)
		if err != nil {
			c = v
		}
		out = append(out, string(c))
	}
	slices.Sort(out)
	return out
}

func (d AddValues) fields() []string {
	return append([]string{"add_values", d.At.key()}, canonicalAll(d.Values)...)
}
func (d ExcludeValues) fields() []string {
	return append([]string{"exclude_values", d.At.key()}, canonicalAll(d.Values)...)
}
func (d DropCondition) fields() []string { return []string{"drop_condition", d.At.key()} }
func (d AddAny) fields() []string {
	return []string{"add_any", d.Criterion, canonicalAll([]json.RawMessage{d.Query})[0]}
}
func (d AddAlternative) fields() []string {
	c := Criteria{Subject: "-", Match: nil, Alts: []Alternative{d.Alternative}}
	raw, _ := c.JSON()
	return []string{"add_alternative", string(raw)}
}

// VariantFingerprint names a delta, whatever the revision it was proposed on: what a
// dismissal and a pending list remember.
func VariantFingerprint(d Delta) string { return hashFields(append([]string{"v1"}, d.fields()...)...) }

// VariantWhy is why a hunter proposes a variant.
type VariantWhy string

const (
	WhyWiden   VariantWhy = "widen"
	WhyNarrow  VariantWhy = "narrow"
	WhyPath    VariantWhy = "path"
	WhySynonym VariantWhy = "synonym"
)

// DryRun is what a variant would find, counted by code: per criterion the number of
// subjects it returns, how many new subjects it adds over the confirmed criteria, and up
// to five named samples.
type DryRun struct {
	Counts  map[string]uint32
	New     uint32
	Samples []EntityRef
	// NewBy is how many of the new subjects each query the variant changes names, in the order of ChangesFrom (empty
	// when the dry run does not count them): a value of a widening whose query names none costs a query for nothing.
	NewBy []uint32
	// Cut says, per changed query like NewBy, that the dry run did not read every subject the query names (its pages or the
	// subjects it may screen ran out, or the query names nothing it reads): a NewBy of 0 there is unknown, not none.
	Cut []bool
}

// MaxVariantSamples is how many samples a dry run names.
const MaxVariantSamples = 5

// VariantState is where a variant stands. Closed: VariantPending, VariantConfirmed,
// VariantDismissed.
type VariantState interface{ variantState() }

type (
	// VariantPending waits for an owner.
	VariantPending struct{}
	// VariantConfirmed became criteria revision Rev.
	VariantConfirmed struct {
		By  string
		At  time.Time
		Rev uint32
	}
	// VariantDismissed was rejected and is remembered by its fingerprint.
	VariantDismissed struct {
		By string
		At time.Time
	}
)

func (VariantPending) variantState()   {}
func (VariantConfirmed) variantState() {}
func (VariantDismissed) variantState() {}

// Variant is a proposed change to a hunt's criteria. Nothing publishes under an
// unconfirmed variant, so injected text can at worst suggest a widening a person
// rejects.
type Variant struct {
	Fingerprint string
	// Base is the criteria revision it was proposed on; confirming it after the criteria
	// moved is refused.
	Base   uint32
	Delta  Delta
	Why    VariantWhy
	DryRun DryRun
	State  VariantState
}

// NewVariant makes a pending variant of delta on revision base.
func NewVariant(base uint32, d Delta, why VariantWhy, dry DryRun) Variant {
	if len(dry.Samples) > MaxVariantSamples {
		dry.Samples = dry.Samples[:MaxVariantSamples]
	}
	return Variant{Fingerprint: VariantFingerprint(d), Base: base, Delta: d, Why: why, DryRun: dry, State: VariantPending{}}
}

// clone deep-copies criteria so a delta never aliases the confirmed ones.
func (c Criteria) clone() Criteria {
	raw, err := c.JSON()
	if err != nil {
		panic(fmt.Sprintf("findings: criteria do not encode: %v", err)) // fixed shapes always encode
	}
	out, err := parseCriteria(raw)
	if err != nil {
		panic(fmt.Sprintf("findings: criteria do not decode: %v", err))
	}
	return out
}

var errNoSuchCond = errors.New("no such condition")

// Apply makes the criteria a variant confirms: a copy of c with d applied. It checks the
// bounds of shape (branches, alternatives, queries) and that d addresses what exists;
// the caller runs Check on the result before it is confirmed.
func (d AddValues) apply(c Criteria) (Criteria, error) {
	out := c.clone()
	return out, out.edit(d.At.Criterion, func(rc *Criterion, _ Role) error {
		base, err := branchOf(*rc, d.At)
		if err != nil {
			return err
		}
		room := min(MaxAnyBranches-len(rc.Any), MaxCriteriaQueries-c.queryCount())
		if len(d.Values) > room {
			return fmt.Errorf("every value adds a query to %q, which holds %d of at most %d (the criteria %d of %d): add %s", rc.Name, len(rc.Any), MaxAnyBranches, c.queryCount(), MaxCriteriaQueries,
				map[bool]string{true: "no value, there is no room", false: fmt.Sprintf("at most %d values", room)}[room <= 0])
		}
		held := map[string]bool{}
		for _, q := range rc.Any {
			if cq, err := Canonical(q); err == nil {
				held[string(cq)] = true
			}
		}
		for _, v := range d.Values {
			q, err := setCond(base, d.At, func(cond map[string]json.RawMessage) { cond["value"] = v })
			if err != nil {
				return err
			}
			if cq, err := Canonical(q); err == nil {
				if held[string(cq)] {
					return fmt.Errorf("criterion %q already holds a query for %s", rc.Name, v)
				}
				held[string(cq)] = true
			}
			rc.Any = append(rc.Any, q)
		}
		return nil
	})
}

// Apply narrows the branch with a `!=` per value on the condition's prop.
func (d ExcludeValues) apply(c Criteria) (Criteria, error) {
	out := c.clone()
	return out, out.edit(d.At.Criterion, func(rc *Criterion, _ Role) error {
		base, err := branchOf(*rc, d.At)
		if err != nil {
			return err
		}
		q, err := appendConds(base, d.At, d.Values)
		if err != nil {
			return err
		}
		rc.Any[d.At.Branch] = q
		return nil
	})
}

// Apply removes the condition from its branch; never from an anchor or a success.
func (d DropCondition) apply(c Criteria) (Criteria, error) {
	out := c.clone()
	return out, out.edit(d.At.Criterion, func(rc *Criterion, role Role) error {
		if role == RoleAnchor || role == RoleSuccess {
			return fmt.Errorf("a condition of %q, an anchor or a success, cannot be dropped", rc.Name)
		}
		base, err := branchOf(*rc, d.At)
		if err != nil {
			return err
		}
		q, err := dropCond(base, d.At)
		if err != nil {
			return err
		}
		rc.Any[d.At.Branch] = q
		return nil
	})
}

// Apply adds a query to a criterion.
func (d AddAny) apply(c Criteria) (Criteria, error) {
	out := c.clone()
	return out, out.edit(d.Criterion, func(rc *Criterion, _ Role) error {
		rc.Any = append(rc.Any, slices.Clone(d.Query))
		return nil
	})
}

// Apply adds an alternative.
func (d AddAlternative) apply(c Criteria) (Criteria, error) {
	out := c.clone()
	raw, err := (Criteria{Subject: out.Subject, Match: out.Match, Alts: []Alternative{d.Alternative}}).JSON()
	if err != nil {
		return Criteria{}, err
	}
	parsed, err := parseCriteria(raw)
	if err != nil {
		return Criteria{}, err
	}
	out.Alts = append(out.Alts, parsed.Alts...)
	return out, nil
}

func finish(c Criteria, err error) (Criteria, error) {
	if err != nil {
		return Criteria{}, err
	}
	return c, c.bounds()
}

func (d AddValues) Apply(c Criteria) (Criteria, error)      { return finish(d.apply(c)) }
func (d ExcludeValues) Apply(c Criteria) (Criteria, error)  { return finish(d.apply(c)) }
func (d DropCondition) Apply(c Criteria) (Criteria, error)  { return finish(d.apply(c)) }
func (d AddAny) Apply(c Criteria) (Criteria, error)         { return finish(d.apply(c)) }
func (d AddAlternative) Apply(c Criteria) (Criteria, error) { return finish(d.apply(c)) }

// edit applies f to the named criterion, wherever it sits.
func (c *Criteria) edit(name string, f func(*Criterion, Role) error) error {
	for i := range c.Match {
		if c.Match[i].Name == name {
			return f(&c.Match[i], RoleMatch)
		}
	}
	for i := range c.Alts {
		a := &c.Alts[i]
		anchor := a.Anchor.criterion()
		if anchor.Name == name {
			if err := f(&anchor, RoleAnchor); err != nil {
				return err
			}
			switch an := a.Anchor.(type) {
			case Decided:
				a.Anchor = Decided{anchor, an.Date}
			case Known:
				a.Anchor = Known{anchor, an.Date}
			}
			return nil
		}
		for j := range a.Absent {
			if a.Absent[j].Name == name {
				return f(&a.Absent[j], RoleAbsent)
			}
		}
		if a.Success != nil && a.Success.Name == name {
			return f(&a.Success.Criterion, RoleSuccess)
		}
	}
	return fmt.Errorf("no criterion %q", name)
}

func branchOf(rc Criterion, at CondAt) (json.RawMessage, error) {
	if at.Branch < 0 || at.Branch >= len(rc.Any) {
		return nil, fmt.Errorf("criterion %q has no query %d", rc.Name, at.Branch)
	}
	return rc.Any[at.Branch], nil
}

// whereOf finds the `where` list a CondAt names inside a query's JSON.
func editWhere(query json.RawMessage, at CondAt, f func(where []map[string]json.RawMessage) ([]map[string]json.RawMessage, error)) (json.RawMessage, error) {
	var q map[string]json.RawMessage
	if err := json.Unmarshal(query, &q); err != nil {
		return nil, err
	}
	var holder map[string]json.RawMessage
	var setHolder func(map[string]json.RawMessage) error
	if at.Step < 0 {
		if err := json.Unmarshal(q["start"], &holder); err != nil {
			return nil, err
		}
		setHolder = func(h map[string]json.RawMessage) (err error) { q["start"], err = json.Marshal(h); return }
	} else {
		var steps []map[string]json.RawMessage
		if err := json.Unmarshal(q["steps"], &steps); err != nil || at.Step >= len(steps) {
			return nil, fmt.Errorf("no step %d", at.Step)
		}
		holder = steps[at.Step]
		setHolder = func(h map[string]json.RawMessage) (err error) {
			steps[at.Step] = h
			q["steps"], err = json.Marshal(steps)
			return
		}
	}
	var where []map[string]json.RawMessage
	if len(holder["where"]) > 0 {
		if err := json.Unmarshal(holder["where"], &where); err != nil {
			return nil, err
		}
	}
	where, err := f(where)
	if err != nil {
		return nil, err
	}
	if holder["where"], err = json.Marshal(where); err != nil {
		return nil, err
	}
	if err := setHolder(holder); err != nil {
		return nil, err
	}
	return json.Marshal(q)
}

func setCond(query json.RawMessage, at CondAt, f func(map[string]json.RawMessage)) (json.RawMessage, error) {
	return editWhere(query, at, func(where []map[string]json.RawMessage) ([]map[string]json.RawMessage, error) {
		if at.Cond < 0 || at.Cond >= len(where) {
			return nil, errNoSuchCond
		}
		f(where[at.Cond])
		return where, nil
	})
}

func dropCond(query json.RawMessage, at CondAt) (json.RawMessage, error) {
	return editWhere(query, at, func(where []map[string]json.RawMessage) ([]map[string]json.RawMessage, error) {
		if at.Cond < 0 || at.Cond >= len(where) {
			return nil, errNoSuchCond
		}
		return slices.Delete(where, at.Cond, at.Cond+1), nil
	})
}

func appendConds(query json.RawMessage, at CondAt, values []json.RawMessage) (json.RawMessage, error) {
	return editWhere(query, at, func(where []map[string]json.RawMessage) ([]map[string]json.RawMessage, error) {
		if at.Cond < 0 || at.Cond >= len(where) {
			return nil, errNoSuchCond
		}
		prop := where[at.Cond]["prop"]
		for _, v := range values {
			where = append(where, map[string]json.RawMessage{"prop": prop, "op": json.RawMessage(`"!="`), "value": v})
		}
		return where, nil
	})
}

// DeltaWords says a change to criteria in words, from the names of the version: "Add Developer Tools to the sector
// condition of thesis". Values are shown as chips without evidence, like every word of a criterion's.
func DeltaWords(c Criteria, d Delta, names Names) []Segment {
	var out []Segment
	text := func(s string) { out = append(out, Text{s}) }
	values := func(vs []json.RawMessage) {
		for i, v := range vs {
			if i > 0 {
				text(", ")
			}
			out = append(out, SegmentValue{Display: valueWords(v)})
		}
	}
	condition := func(at CondAt) {
		text(" the ")
		if ty, prop, ok := condAt(c, at); ok {
			out = append(out, SegmentValue{Display: names.Name(NameProp, ty, prop)})
			text(" condition of ")
		} else {
			text("condition of ")
		}
		text(at.Criterion)
	}
	switch d := d.(type) {
	case AddValues:
		text("Add ")
		values(d.Values)
		text(" to")
		condition(d.At)
	case ExcludeValues:
		text("Leave out ")
		values(d.Values)
		text(" from")
		condition(d.At)
	case DropCondition:
		text("Drop")
		condition(d.At)
	case AddAny:
		text("Also match " + d.Criterion + " by ")
		if q, err := parseQuery(d.Query); err == nil {
			out = append(out, queryWords(q, names)...)
		} else {
			text("another query")
		}
	case AddAlternative:
		text("Add the way of missing " + d.Alternative.Name + ": ")
		if cr, _ := anchorOfAlt(d.Alternative.Anchor); len(cr.Any) > 0 {
			if q, err := parseQuery(cr.Any[0]); err == nil {
				out = append(out, queryWords(q, names)...)
			}
		}
	}
	return out
}

// condAt is the type and prop of the condition a CondAt names in c.
func condAt(c Criteria, at CondAt) (ty, prop string, ok bool) {
	for _, rc := range c.all() {
		if rc.Name != at.Criterion || at.Branch < 0 || at.Branch >= len(rc.Any) {
			continue
		}
		q, err := parseQuery(rc.Any[at.Branch])
		if err != nil {
			return "", "", false
		}
		if at.Step < 0 {
			if at.Cond >= 0 && at.Cond < len(q.Start.Where) {
				return q.Start.Type, q.Start.Where[at.Cond].Prop, true
			}
			return "", "", false
		}
		if at.Step < len(q.Steps) && at.Cond >= 0 && at.Cond < len(q.Steps[at.Step].Where) {
			return q.Steps[at.Step].To, q.Steps[at.Step].Where[at.Cond].Prop, true
		}
	}
	return "", "", false
}

// anchorOfAlt is an alternative's anchor criterion and its date column.
func anchorOfAlt(a Anchor) (Criterion, uint8) { return a.criterion(), a.date() }
