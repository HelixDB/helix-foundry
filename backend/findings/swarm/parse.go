package swarm

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Parsing is the swarm's wall (§3, §6): a model's `propose` input is data, closed and strict, and everything
// it can say is a handle to a recorded read, a pointer into that read's recorded answer, the name of a
// threshold in the table, an enum or a handle to an entity an answer named. Code resolves each one, computes
// every number, renders every noun and refuses the rest: an unknown field, a handle no read made, a pointer
// that is not a number or a date, a literal number, a name the version lacks. The candidate that comes out
// still goes through the gate like any other.

// maxDepth bounds how deep an operand nests.
const maxDepth = 6

// Refusal is a proposal parse (or the gate) would not take: shown to the model as the tool's error so it
// may correct itself, never as a result.
type Refusal struct{ Why string }

func (r *Refusal) Error() string { return r.Why }

func refuse(format string, a ...any) error { return &Refusal{fmt.Sprintf(format, a...)} }

// decode reads raw as exactly one v, refusing unknown fields and trailing data. A refused field is answered with
// the fields every object of v takes: a model that guessed a name has to see the names.
func decode(raw json.RawMessage, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		if strings.Contains(err.Error(), "unknown field") {
			return refuse("the input is not what the tool takes: %v; the fields are %s", err, fieldList(reflect.TypeOf(v)))
		}
		return refuse("the input is not what the tool takes: %v", err)
	}
	if dec.More() {
		return refuse("the input has more than one JSON value")
	}
	return nil
}

// fieldList names the fields of every object type under t, as `object{field, …}`, one per type.
func fieldList(t reflect.Type) string {
	seen := map[reflect.Type]bool{}
	var lists []string
	var visit func(t reflect.Type)
	visit = func(t reflect.Type) {
		for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Map {
			t = t.Elem()
		}
		if t.Kind() != reflect.Struct || seen[t] {
			return
		}
		seen[t] = true
		name := cmp.Or(strings.TrimSuffix(t.Name(), "In"), "input")
		var fields []string
		for f := range t.Fields() {
			tag, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			fields = append(fields, cmp.Or(tag, strings.ToLower(f.Name)))
			visit(f.Type)
		}
		lists = append(lists, name+"{"+strings.Join(fields, ", ")+"}")
	}
	visit(t)
	slices.Sort(lists)
	return strings.Join(lists, " ")
}

type operandIn struct {
	Ref       *refIn      `json:"ref,omitempty"`
	Const     *string     `json:"const,omitempty"`
	Ratio     []operandIn `json:"ratio,omitempty"`
	Diff      []operandIn `json:"diff,omitempty"`
	RelChange []operandIn `json:"rel_change,omitempty"`
	Mul       []operandIn `json:"mul,omitempty"`
	Sum       []operandIn `json:"sum,omitempty"`
	Abs       *operandIn  `json:"abs,omitempty"`
}

type refIn struct {
	E       string `json:"e"`
	Pointer string `json:"pointer"`
}

type claimIn struct {
	Kind    string     `json:"kind"`
	L       *operandIn `json:"l,omitempty"`
	Op      string     `json:"op,omitempty"`
	R       *operandIn `json:"r,omitempty"`
	E       string     `json:"e,omitempty"`
	Why     string     `json:"why,omitempty"`
	Entity  string     `json:"entity,omitempty"`
	Within  int        `json:"within,omitempty"`
	N       *operandIn `json:"n,omitempty"`
	AtLeast *operandIn `json:"at_least,omitempty"`
	X1      *operandIn `json:"x1,omitempty"`
	N1      *operandIn `json:"n1,omitempty"`
	X2      *operandIn `json:"x2,omitempty"`
	N2      *operandIn `json:"n2,omitempty"`
	MinDiff *operandIn `json:"min_diff,omitempty"`
}

// claimFields are the fields each claim kind takes, beyond `kind`.
var claimFields = map[string][]string{
	"compare":     {"l", "op", "r"},
	"holds":       {"e", "why"},
	"non_empty":   {"e"},
	"ranked":      {"e", "entity", "within"},
	"min_support": {"n", "at_least"},
	"two_prop":    {"x1", "n1", "x2", "n2", "at_least", "min_diff"},
}

// rankWithin are the cutoffs a `ranked` claim may use: a model chooses among them, never a number of its own.
var rankWithin = []int{1, 3, 5, 10}

var ops = map[string]findings.Op{
	"<": findings.Lt, "<=": findings.Le, ">": findings.Gt, ">=": findings.Ge, "=": findings.Eq, "!=": findings.Ne,
}

type slotIn struct {
	Operand *operandIn `json:"operand,omitempty"`
	Type    string     `json:"type,omitempty"`
	Prop    string     `json:"prop,omitempty"`
	Name    *nameIn    `json:"name,omitempty"`
	Entity  string     `json:"entity,omitempty"`
	Source  string     `json:"source,omitempty"`
}

type nameIn struct {
	Kind string `json:"kind"`
	Type string `json:"type,omitempty"`
	Name string `json:"name"`
}

type optionIn struct {
	Label  string `json:"label"`
	Cost   string `json:"cost"`
	Serves string `json:"serves,omitempty"`
}

type decisionIn struct {
	Action   string     `json:"action"`
	Targets  []string   `json:"targets"`
	Goal     string     `json:"goal"`
	Options  []optionIn `json:"options"`
	RestsOn  []string   `json:"rests_on"`
	Tradeoff string     `json:"tradeoff"`
}

type proposalIn struct {
	Kind       string            `json:"kind"`
	Family     string            `json:"family,omitempty"`
	Signals    []string          `json:"signals,omitempty"`
	Claims     []claimIn         `json:"claims"`
	Template   string            `json:"template"`
	Slots      map[string]slotIn `json:"slots"`
	Relevance  string            `json:"relevance,omitempty"`
	Dir        string            `json:"dir,omitempty"`
	Before     string            `json:"before,omitempty"`
	After      string            `json:"after,omitempty"`
	Targets    []string          `json:"targets,omitempty"`
	Provenance []string          `json:"provenance,omitempty"`
	Decision   *decisionIn       `json:"decision,omitempty"`
}

// Parser turns a lens agent's tool input into candidates. It holds only what a model may refer to: the
// recorded reads, the entity handles and the routed signals.
type Parser struct {
	Scene   Scene
	Log     *Log
	Handles *Handles
	Lens    Lens
	// Signals are the routed signals by the handle the model sees (s1 …).
	Signals map[string]findings.Signal
	// Forbidden are the tokens of every string the model was shown: free text sharing one is refused.
	Forbidden findings.Forbidden
}

// build is one parse's working state.
type build struct {
	*Parser
	// ids maps a read handle to the evidence id it takes in the proof (identity for a proposal).
	ids func(string) findings.EvidenceID
	// ptrs are the pointers each cited read must resolve.
	ptrs  map[string]map[string]bool
	cited []string // read handles, first use first
	// where is the part being read (a claim, a slot), for a refusal to name.
	where string
}

// cite is a read handle the model wrote in field, which must be one of the reads it was given (listed under each
// signal) or made.
func (b *build) cite(handle, field string) (findings.EvidenceID, error) {
	if handle == "" {
		return "", refuse("%s: %s names no read: give the handle (r1 …) of a read you were given or made", b.where, field)
	}
	if _, ok := b.Log.Get(handle); !ok {
		return "", refuse("%s: there is no read %q in %s: cite only the reads you were given (listed under each signal) or made", b.where, handle, field)
	}
	if !slices.Contains(b.cited, handle) {
		b.cited = append(b.cited, handle)
	}
	return b.ids(handle), nil
}

func (b *build) operand(in operandIn, depth int) (findings.Operand, error) {
	if depth > maxDepth {
		return nil, refuse("an operand nests more than %d deep", maxDepth)
	}
	set := 0
	for _, ok := range []bool{in.Ref != nil, in.Const != nil, in.Ratio != nil, in.Diff != nil, in.RelChange != nil,
		in.Mul != nil, in.Sum != nil, in.Abs != nil} {
		if ok {
			set++
		}
	}
	if set != 1 {
		return nil, refuse("an operand is exactly one of ref, const, ratio, diff, rel_change, mul, sum, abs")
	}
	pair := func(name string, xs []operandIn) (a, c findings.Operand, err error) {
		if len(xs) != 2 {
			return nil, nil, refuse("%s takes two operands", name)
		}
		if a, err = b.operand(xs[0], depth+1); err != nil {
			return nil, nil, err
		}
		c, err = b.operand(xs[1], depth+1)
		return a, c, err
	}
	switch {
	case in.Ref != nil:
		id, err := b.cite(in.Ref.E, "ref e")
		if err != nil {
			return nil, err
		}
		if !strings.HasPrefix(in.Ref.Pointer, "/") {
			return nil, refuse("pointer %q is not a JSON pointer into the answer", in.Ref.Pointer)
		}
		if b.ptrs[in.Ref.E] == nil {
			b.ptrs[in.Ref.E] = map[string]bool{}
		}
		b.ptrs[in.Ref.E][in.Ref.Pointer] = true
		return findings.Ref{E: id, Pointer: in.Ref.Pointer}, nil
	case in.Const != nil:
		v, ok := findings.ConstValue(*in.Const, b.Scene.Tests)
		if !ok {
			return nil, refuse("%q is not a named threshold", *in.Const)
		}
		return findings.Const{Name: *in.Const, V: v}, nil
	case in.Ratio != nil:
		n, d, err := pair("ratio", in.Ratio)
		return findings.Ratio{N: n, D: d}, err
	case in.Diff != nil:
		l, r, err := pair("diff", in.Diff)
		return findings.Diff{L: l, R: r}, err
	case in.RelChange != nil:
		before, after, err := pair("rel_change", in.RelChange)
		return findings.RelChange{Before: before, After: after}, err
	case in.Mul != nil:
		l, r, err := pair("mul", in.Mul)
		return findings.Mul{L: l, R: r}, err
	case in.Sum != nil:
		if len(in.Sum) < 2 || len(in.Sum) > 12 {
			return nil, refuse("sum takes 2 to 12 operands")
		}
		of := make([]findings.Operand, len(in.Sum))
		for i, x := range in.Sum {
			o, err := b.operand(x, depth+1)
			if err != nil {
				return nil, err
			}
			of[i] = o
		}
		return findings.Sum{Of: of}, nil
	default:
		x, err := b.operand(*in.Abs, depth+1)
		return findings.Abs{X: x}, err
	}
}

func (b *build) claim(i int, in claimIn, whys *[]findings.WhyChain) (findings.Named[findings.Claim], error) {
	id := findings.ClaimID("c" + strconv.Itoa(i+1))
	b.where = "claim " + string(id)
	none := findings.Named[findings.Claim]{}
	var raw map[string]json.RawMessage
	buf, _ := json.Marshal(in)
	_ = json.Unmarshal(buf, &raw)
	allowed, ok := claimFields[in.Kind]
	if !ok {
		return none, refuse("claim %s: %q is not a claim kind", id, in.Kind)
	}
	for k := range raw {
		if k != "kind" && !slices.Contains(allowed, k) {
			return none, refuse("claim %s: a %s claim has no field %q", id, in.Kind, k)
		}
	}
	op := func(name string, x *operandIn) (findings.Operand, error) {
		if x == nil {
			return nil, refuse("claim %s: %s is missing", id, name)
		}
		return b.operand(*x, 0)
	}
	var c findings.Claim
	switch in.Kind {
	case "compare":
		l, err := op("l", in.L)
		if err != nil {
			return none, err
		}
		r, err := op("r", in.R)
		if err != nil {
			return none, err
		}
		o, ok := ops[in.Op]
		if !ok {
			return none, refuse("claim %s: %q is not a comparison", id, in.Op)
		}
		c = findings.Compare{L: l, Op: o, R: r}
	case "holds":
		e, err := b.cite(in.E, "e")
		if err != nil {
			return none, err
		}
		why := in.Why
		if why == "" {
			why = in.E
		}
		w, err := b.cite(why, "why")
		if err != nil {
			return none, err
		}
		*whys = append(*whys, findings.WhyChain{Claim: id, Evidence: w})
		c = findings.Holds{E: e}
	case "non_empty":
		e, err := b.cite(in.E, "e")
		if err != nil {
			return none, err
		}
		c = findings.NonEmpty{E: e}
	case "ranked":
		e, err := b.cite(in.E, "e")
		if err != nil {
			return none, err
		}
		ent, ok := b.Handles.Lookup(in.Entity)
		if !ok {
			return none, refuse("claim %s: there is no entity %q", id, in.Entity)
		}
		if !slices.Contains(rankWithin, in.Within) {
			return none, refuse("claim %s: within is one of %v", id, rankWithin)
		}
		c = findings.Ranked{E: e, Entity: ent.Ref, Within: in.Within}
	case "min_support":
		n, err := op("n", in.N)
		if err != nil {
			return none, err
		}
		a, err := op("at_least", in.AtLeast)
		if err != nil {
			return none, err
		}
		c = findings.MinSupport{N: n, AtLeast: a}
	default: // two_prop
		args := make([]findings.Operand, 0, 6)
		for _, f := range []struct {
			name string
			x    *operandIn
		}{{"x1", in.X1}, {"n1", in.N1}, {"x2", in.X2}, {"n2", in.N2}, {"at_least", in.AtLeast}, {"min_diff", in.MinDiff}} {
			o, err := op(f.name, f.x)
			if err != nil {
				return none, err
			}
			args = append(args, o)
		}
		c = findings.TwoProp{X1: args[0], N1: args[1], X2: args[2], N2: args[3], AtLeast: args[4], MinDiff: args[5]}
	}
	return findings.Named[findings.Claim]{ID: id, V: c}, nil
}

// unit is the Unit a slot of kind takes, from what the model named. Names are checked against the version,
// entities against the handles, so nothing a model spells reaches the text.
func (b *build) unit(kind, slot string, in slotIn) (findings.Unit, error) {
	sc := b.Scene
	typeOf := func() (string, error) {
		if _, ok := sc.Schema.Types[in.Type]; !ok {
			return "", refuse("slot %s: %q is not a type of the version", slot, in.Type)
		}
		return in.Type, nil
	}
	switch kind {
	case "count":
		t, err := typeOf()
		return findings.UnitCount{Type: t}, err
	case "money":
		t, err := typeOf()
		if err != nil {
			return nil, err
		}
		if _, ok := sc.Schema.Types[t].Props[in.Prop]; !ok {
			return nil, refuse("slot %s: %q is not a property of %s", slot, in.Prop, t)
		}
		return findings.UnitMoney{Type: t, Prop: in.Prop}, nil
	case "percent":
		return findings.UnitPercent{}, nil
	case "points":
		return findings.UnitPoints{}, nil
	case "days":
		return findings.UnitDays{}, nil
	case "date":
		return findings.UnitDate{}, nil
	case "times":
		return findings.UnitTimes{}, nil
	case "number":
		return findings.UnitNumber{}, nil
	case "entity":
		e, ok := b.Handles.Lookup(in.Entity)
		if !ok {
			return nil, refuse("slot %s: there is no entity %q", slot, in.Entity)
		}
		return findings.UnitEntity{Type: e.Ref.Type, ID: e.Ref.ID}, nil
	case "source":
		for _, srcs := range sc.Plan.Fills {
			if slices.Contains(srcs, in.Source) {
				return findings.UnitSource{ID: in.Source}, nil
			}
		}
		return nil, refuse("slot %s: %q is not a source of the version", slot, in.Source)
	case "name":
		if in.Name == nil {
			return nil, refuse("slot %s: a name slot takes name{kind, type, name}", slot)
		}
		n := *in.Name
		switch n.Kind {
		case "type":
			if _, ok := sc.Schema.Types[n.Name]; !ok {
				return nil, refuse("slot %s: %q is not a type of the version", slot, n.Name)
			}
			return findings.UnitName{Kind: findings.NameType, Name: n.Name}, nil
		case "prop":
			if _, ok := sc.Schema.Types[n.Type].Props[n.Name]; !ok {
				return nil, refuse("slot %s: %q is not a property of %q", slot, n.Name, n.Type)
			}
			return findings.UnitName{Kind: findings.NameProp, Type: n.Type, Name: n.Name}, nil
		case "rule", "link":
			// the plan names a predicate by its kind: derived:<rule>, violation:<constraint>, link:<link>
			prefixes := []string{"derived:", "violation:", "relation:"}
			if n.Kind == "link" {
				prefixes = []string{"link:"}
			}
			if !slices.ContainsFunc(prefixes, func(p string) bool { _, ok := sc.Plan.Preds[p+n.Name]; return ok }) {
				return nil, refuse("slot %s: %q is not a %s of the version: write the name without its %s prefix", slot, n.Name, n.Kind, strings.Join(prefixes, " "))
			}
			kind := findings.NameRule
			if n.Kind == "link" {
				kind = findings.NameLink
			}
			return findings.UnitName{Kind: kind, Type: n.Type, Name: n.Name}, nil
		case "goal":
			if _, ok := sc.Goals[findings.GoalID(n.Name)]; !ok {
				return nil, refuse("slot %s: %q is not an active goal", slot, n.Name)
			}
			return findings.UnitName{Kind: findings.NameGoal, Name: n.Name}, nil
		}
		return nil, refuse("slot %s: %q is not a kind of name", slot, n.Kind)
	}
	return nil, refuse("slot %s: a model does not write %s slots", slot, kind)
}

func (b *build) text(in proposalIn, kind model.FindingKind) (findings.TemplateID, map[string]findings.Slot, error) {
	tid := findings.TemplateID(in.Template)
	if !strings.HasPrefix(in.Template, "agent.") {
		return "", nil, refuse("template %q is not one a model may choose (agent.*)", in.Template)
	}
	if !slices.Contains(findings.TemplateKinds(tid), kind) {
		return "", nil, refuse("template %q does not fit a %s", in.Template, kind)
	}
	want := findings.TemplateSlots(tid)
	for name := range in.Slots {
		if _, ok := want[name]; !ok {
			return "", nil, refuse("template %q has no slot %q", in.Template, name)
		}
	}
	slots := map[string]findings.Slot{}
	for name, ukind := range want {
		s, ok := in.Slots[name]
		if !ok {
			return "", nil, refuse("slot %q of %q is not bound", name, in.Template)
		}
		b.where = "slot " + name
		u, err := b.unit(ukind, name, s)
		if err != nil {
			return "", nil, err
		}
		slot := findings.Slot{Unit: u}
		switch ukind {
		case "entity", "name", "source":
			if s.Operand != nil {
				return "", nil, refuse("slot %s is a name and takes no operand", name)
			}
		default:
			if s.Operand == nil {
				return "", nil, refuse("slot %s needs an operand over a claim's reads", name)
			}
			if slot.Operand, err = b.operand(*s.Operand, 0); err != nil {
				return "", nil, err
			}
		}
		slots[name] = slot
	}
	return tid, slots, nil
}

// evidence builds the proof's reads: each cited read, with every pointer a claim or a slot takes resolved
// against its recorded answer (a pointer that is not a number or a date is refused).
func (b *build) evidence() ([]findings.Evidence, error) {
	out := make([]findings.Evidence, 0, len(b.cited))
	for _, h := range b.cited {
		r, _ := b.Log.Get(h)
		ptrs := slices.Sorted(maps.Keys(b.ptrs[h]))
		ev, err := findings.NewEvidence(b.ids(h), r.Item, r.At, r.Answer, ptrs...)
		if err != nil {
			return nil, refuse("read %s: %v", h, err)
		}
		for p, v := range ev.Resolved {
			if _, text := v.(findings.Label); text {
				return nil, refuse("read %s: %s holds text, not a number or a date", h, p)
			}
		}
		ev.Unfilled = r.Unfilled
		out = append(out, ev)
	}
	return out, nil
}

// Propose parses a `propose` input: a candidate of the lens, which the gate still has to verify.
func (p *Parser) Propose(raw json.RawMessage) (findings.Candidate, error) {
	var in proposalIn
	if err := decode(raw, &in); err != nil {
		return findings.Candidate{}, err
	}
	b := &build{Parser: p, ids: func(h string) findings.EvidenceID { return findings.EvidenceID(h) }, ptrs: map[string]map[string]bool{}}
	return b.candidate(in)
}

func (b *build) candidate(in proposalIn) (findings.Candidate, error) {
	var kind model.FindingKind
	switch in.Kind {
	case "insight":
		kind = model.FindingInsight
	case "change":
		kind = model.FindingChange
	case "decision":
		kind = model.FindingDecision
	default:
		return findings.Candidate{}, refuse("kind is insight, change or decision")
	}
	if (in.Kind == "decision") != (in.Decision != nil) {
		return findings.Candidate{}, refuse("a decision carries decision{…}, and nothing else does")
	}
	if len(in.Claims) == 0 || len(in.Claims) > findings.MaxClaims {
		return findings.Candidate{}, refuse("1 to %d claims, not %d", findings.MaxClaims, len(in.Claims))
	}
	// signals, family
	var sigs []findings.Signal
	ids := make([]findings.SignalID, 0, len(in.Signals))
	for _, h := range in.Signals {
		s, ok := b.Signals[h]
		if !ok {
			return findings.Candidate{}, refuse("there is no signal %q", h)
		}
		sigs = append(sigs, s)
		ids = append(ids, s.ID())
	}
	family := model.FindingFamily(in.Family)
	switch {
	case len(sigs) > 0:
		family = sigs[0].Family
	case !slices.Contains(b.Lens.Families, family):
		return findings.Candidate{}, refuse("with no signal, family is one of %v", b.Lens.Families)
	}
	var claims []findings.Named[findings.Claim]
	var whys []findings.WhyChain
	for i, c := range in.Claims {
		nc, err := b.claim(i, c, &whys)
		if err != nil {
			return findings.Candidate{}, err
		}
		claims = append(claims, nc)
	}
	claimIDs := make([]findings.ClaimID, len(claims))
	for i, c := range claims {
		claimIDs[i] = c.ID
	}
	known := func(id string) (findings.ClaimID, error) {
		cid := findings.ClaimID(id)
		if !slices.Contains(claimIDs, cid) {
			return "", refuse("there is no claim %q (claims are c1, c2 … in the order written)", id)
		}
		return cid, nil
	}
	tid, slots, err := b.text(in, kind)
	if err != nil {
		return findings.Candidate{}, err
	}
	var body findings.Body
	var dir model.FindingDir
	switch kind {
	case model.FindingInsight:
		body = findings.Insight{Claims: claimIDs}
	case model.FindingChange:
		if dir, err = direction(in.Dir); err != nil {
			return findings.Candidate{}, err
		}
		b.where = "the change"
		before, err := b.cite(in.Before, "before")
		if err != nil {
			return findings.Candidate{}, err
		}
		after, err := b.cite(in.After, "after")
		if err != nil {
			return findings.Candidate{}, err
		}
		body = findings.Change{Before: before, After: after, Dir: dir, Claims: claimIDs}
	default:
		d, err := b.decision(*in.Decision, known)
		if err != nil {
			return findings.Candidate{}, err
		}
		body = d
	}
	var prov []findings.EvidenceID
	b.where = "the proof"
	for _, h := range in.Provenance {
		id, err := b.cite(h, "provenance")
		if err != nil {
			return findings.Candidate{}, err
		}
		prov = append(prov, id)
	}
	// targets: handles of entities a cited read (a claim's, a slot's or provenance) shows
	targets, err := b.targets(in.Targets)
	if err != nil {
		return findings.Candidate{}, err
	}
	if len(b.cited) > findings.MaxEvidence {
		return findings.Candidate{}, refuse("the proof cites %d reads; at most %d", len(b.cited), findings.MaxEvidence)
	}
	evidence, err := b.evidence()
	if err != nil {
		return findings.Candidate{}, err
	}
	// every slot value is what its operand resolves to, computed here
	for name, s := range slots {
		if s.Operand == nil {
			continue
		}
		v, err := findings.Resolve(s.Operand, evidence)
		if err != nil {
			return findings.Candidate{}, refuse("slot %s: %v", name, err)
		}
		s.V = v
		slots[name] = s
	}
	rel, err := relevance(in.Relevance)
	if err != nil {
		return findings.Candidate{}, err
	}
	proof := findings.Proof{Evidence: evidence, Claims: claims, Why: whys, Provenance: prov,
		Text: findings.Rendered{Template: tid, Slots: slots}}
	if err := proof.Check(); err != nil {
		return findings.Candidate{}, refuse("the proof is not well formed: %v", err)
	}
	if d, ok := body.(findings.Decision); ok {
		d.Flips = findings.ThresholdFlips(proof, d.RestsOn)
		body = d
	}
	c := findings.Candidate{
		Origin: findings.FromAgent{Lens: b.Lens.Name, PromptVersion: b.Scene.PromptVersion},
		Family: family, Tab: findings.FamilyTab(family), Signals: ids, Body: body, Proof: proof, Targets: targets,
		Refute: findings.NotRefuted{}, Context: b.Log.Items(), Relevance: rel, Dir: dir,
		Magnitude: magnitude(sigs, claims, evidence), TimeDep: timeDep(sigs, evidence), Sources: b.sources(sigs, evidence),
	}
	if d, ok := body.(findings.Decision); ok {
		c.Goal = d.Goal
	}
	if len(sigs) == 0 {
		var queries []json.RawMessage
		for _, ev := range evidence {
			if k, _ := readKind(ev.Read); k == "query" {
				queries = append(queries, queryOf(ev.Read))
			}
		}
		if c.Subject, err = findings.AgentSubject(queries); err != nil || c.Subject == "" {
			return findings.Candidate{}, refuse("with no signal, the finding must rest on a query read")
		}
	}
	return c, nil
}

func direction(s string) (model.FindingDir, error) {
	switch s {
	case "up":
		return model.DirUp, nil
	case "down":
		return model.DirDown, nil
	}
	return "", refuse("dir is up or down")
}

func relevance(s string) (float64, error) {
	switch s {
	case "":
		return 0, nil
	case "direct":
		return 1, nil
	case "indirect":
		return 0.8, nil
	}
	return 0, refuse("relevance is direct or indirect")
}

func (b *build) targets(handles []string) ([]findings.Target, error) {
	if len(handles) > findings.MaxTargets {
		return nil, refuse("%d targets; at most %d", len(handles), findings.MaxTargets)
	}
	shown := map[string]bool{}
	for _, c := range b.cited {
		r, _ := b.Log.Get(c)
		for _, n := range r.Entities {
			shown[n] = true
		}
	}
	var out []findings.Target
	for _, h := range handles {
		e, ok := b.Handles.Lookup(h)
		if !ok {
			return nil, refuse("there is no entity %q", h)
		}
		if !shown[h] {
			var showing []string
			for _, r := range b.Log.reads {
				if slices.Contains(r.Entities, h) {
					showing = append(showing, r.Handle)
				}
			}
			if len(showing) == 0 {
				return nil, refuse("entity %s is shown by none of the reads you cite, and by none you made: aim only at entities your reads showed", h)
			}
			return nil, refuse("entity %s is shown by none of the reads you cite: cite a read that shows it (%s) in a claim or in provenance", h, strings.Join(showing[:min(len(showing), 3)], ", "))
		}
		out = append(out, findings.Target{Type: e.Ref.Type, ID: e.Ref.ID, Key: findings.ByEntityKey, Label: e.Name})
	}
	return out, nil
}

func (b *build) decision(in decisionIn, known func(string) (findings.ClaimID, error)) (findings.Decision, error) {
	d := findings.Decision{Goal: findings.GoalID(in.Goal), Tradeoff: in.Tradeoff}
	kind := findings.ActionKind(in.Action)
	if !slices.Contains(findings.ActionKinds, kind) {
		return d, refuse("action is one of %v", findings.ActionKinds)
	}
	if g, ok := b.Scene.Goals[d.Goal]; !ok || g.Status != findings.GoalActive {
		return d, refuse("goal %q is not an active goal", in.Goal)
	}
	if len(in.Options) < findings.MinOptions-1 || len(in.Options) > findings.MaxOptions-1 {
		return d, refuse("%d to %d options besides do nothing, which is added", findings.MinOptions-1, findings.MaxOptions-1)
	}
	d.Action = findings.Action{Kind: kind}
	for _, h := range in.Targets {
		e, ok := b.Handles.Lookup(h)
		if !ok {
			return d, refuse("there is no entity %q", h)
		}
		d.Action.Targets = append(d.Action.Targets, e.Ref)
	}
	// every free text is checked before a refusal, so one retry can mend them all
	var badText []string
	for i, o := range in.Options {
		opt := findings.Option{ID: "o" + strconv.Itoa(i+1), Label: o.Label, Cost: o.Cost}
		for field, free := range map[string]string{"label": o.Label, "cost": o.Cost} {
			if err := findings.CheckFreeText(free, b.Forbidden); err != nil {
				badText = append(badText, fmt.Sprintf("option %s %s: %v", opt.ID, field, err))
			}
		}
		if o.Serves != "" {
			g := findings.GoalID(o.Serves)
			if gg, ok := b.Scene.Goals[g]; !ok || gg.Status != findings.GoalActive {
				return d, refuse("option %s serves goal %q, which is not active", opt.ID, o.Serves)
			}
			opt.Serves = &g
		}
		d.Options = append(d.Options, opt)
	}
	d.Options = append(d.Options, findings.Option{ID: "nothing", Label: findings.DoNothingLabel, DoNothing: true})
	if err := findings.CheckFreeText(in.Tradeoff, b.Forbidden); err != nil {
		badText = append(badText, fmt.Sprintf("tradeoff: %v", err))
	}
	if len(badText) > 0 {
		slices.Sort(badText)
		return d, refuse("%s", strings.Join(badText, "; "))
	}
	if len(in.RestsOn) == 0 {
		return d, refuse("a decision rests on claims")
	}
	for _, id := range in.RestsOn {
		cid, err := known(id)
		if err != nil {
			return d, err
		}
		d.RestsOn = append(d.RestsOn, cid)
	}
	return d, nil
}

// magnitude is how big the thing is, from code alone: the routed signals' (the largest), else the largest
// relative change a claim states (MagRelChange), else the floor a claim with no change ranks at.
func magnitude(sigs []findings.Signal, claims []findings.Named[findings.Claim], evidence []findings.Evidence) float64 {
	best := 0.0
	for _, s := range sigs {
		best = max(best, s.Magnitude)
	}
	if best > 0 {
		return best
	}
	for _, c := range claims {
		cmp, ok := c.V.(findings.Compare)
		if !ok {
			continue
		}
		for _, o := range []findings.Operand{cmp.L, cmp.R} {
			rc, ok := o.(findings.RelChange)
			if !ok {
				continue
			}
			if v, err := findings.Resolve(rc, evidence); err == nil {
				if n, ok := v.(findings.Num); ok {
					best = max(best, findings.MagRelChange(n.D.Abs().InexactFloat64()))
				}
			}
		}
	}
	if best > 0 {
		return best
	}
	return MagnitudeFloor
}

// MagnitudeFloor is the magnitude of an agent finding that states no relative change and rests on no signal:
// it ranks below everything that does.
const MagnitudeFloor = 0.1

// timeDep is whether a read it rests on may depend on today's date: a routed signal's, or any rule read
// (explain, violations, pattern), whose rules may test `today` (the engine does not say per read).
func timeDep(sigs []findings.Signal, evidence []findings.Evidence) bool {
	for _, s := range sigs {
		if s.TimeDep {
			return true
		}
	}
	for _, ev := range evidence {
		switch k, _ := readKind(ev.Read); k {
		case "explain", "violations", "pattern":
			return true
		}
	}
	return false
}

// sources are the sources filling the types the reads touch (and the routed signals' own), each with the day
// it last synced.
func (b *build) sources(sigs []findings.Signal, evidence []findings.Evidence) []findings.SourceSync {
	seen := map[string]bool{}
	var out []findings.SourceSync
	add := func(id string, day findings.Day) {
		if !seen[id] {
			seen[id] = true
			out = append(out, findings.SourceSync{ID: id, Synced: day})
		}
	}
	for _, s := range sigs {
		for _, ss := range s.Sources {
			add(ss.ID, ss.Synced)
		}
	}
	for _, ev := range evidence {
		for _, t := range typesOf(ev.Read) {
			for _, src := range b.Scene.Plan.Fills[t] {
				add(src, b.Scene.Syncs[src])
			}
		}
	}
	slices.SortFunc(out, func(a, c findings.SourceSync) int { return strings.Compare(a.ID, c.ID) })
	return out
}

func readKind(read json.RawMessage) (string, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(read, &m); err != nil || len(m) != 1 {
		return "", errors.New("a read is an object with exactly one key")
	}
	for k := range m {
		return k, nil
	}
	return "", nil
}

// queryOf is the typed query inside a `query` read item.
func queryOf(read json.RawMessage) json.RawMessage {
	var m map[string]json.RawMessage
	_ = json.Unmarshal(read, &m)
	return m["query"]
}

// typesOf are the types a query read starts at or steps to.
func typesOf(read json.RawMessage) []string {
	var q struct {
		Start struct {
			Type string `json:"type"`
		} `json:"start"`
		Steps []struct {
			To string `json:"to"`
		} `json:"steps"`
	}
	if json.Unmarshal(queryOf(read), &q) != nil {
		return nil
	}
	var out []string
	if q.Start.Type != "" {
		out = append(out, q.Start.Type)
	}
	for _, s := range q.Steps {
		if s.To != "" {
			out = append(out, s.To)
		}
	}
	return out
}
