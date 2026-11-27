package findings

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/shopspring/decimal"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// JSON for the sealed unions a proof holds, so the store can keep a proof and read it back to re-check it.
// Every union is a tagged object {"k": kind, ...}; a decoder refuses an unknown kind or a missing field,
// so a stored proof is parsed without trust. MarshalProof and ParseProof are the entry points.

type obj = map[string]any

func tagged(kind string, kv ...any) obj {
	m := obj{"k": kind}
	for i := 0; i < len(kv); i += 2 {
		m[kv[i].(string)] = kv[i+1]
	}
	return m
}

// fields decodes one tagged object to its kind and raw fields.
func fields(raw json.RawMessage) (string, map[string]json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return "", nil, err
	}
	var kind string
	if err := json.Unmarshal(m["k"], &kind); err != nil || kind == "" {
		return "", nil, errors.New("a union value has no kind")
	}
	return kind, m, nil
}

func get[T any](m map[string]json.RawMessage, key string) (T, error) {
	var v T
	raw, ok := m[key]
	if !ok {
		return v, fmt.Errorf("missing %q", key)
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return v, fmt.Errorf("%q: %w", key, err)
	}
	return v, nil
}

// ---- values and operands ----

func encValue(v Value) any {
	switch v := v.(type) {
	case nil:
		return nil
	case Num:
		return tagged("num", "v", v.D.String())
	case Period:
		return tagged("period", "start", int32(v.Start), "end", int32(v.End))
	case Label:
		return tagged("label", "v", v.S)
	}
	panic(fmt.Sprintf("findings: value %T", v))
}

func decValue(raw json.RawMessage) (Value, error) {
	if string(raw) == "null" || len(raw) == 0 {
		return nil, nil
	}
	kind, m, err := fields(raw)
	if err != nil {
		return nil, err
	}
	switch kind {
	case "num":
		s, err := get[string](m, "v")
		if err != nil {
			return nil, err
		}
		d, err := decimal.NewFromString(s)
		return Num{d}, err
	case "period":
		a, err1 := get[int32](m, "start")
		b, err2 := get[int32](m, "end")
		return Period{Day(a), Day(b)}, errors.Join(err1, err2)
	case "label":
		s, err := get[string](m, "v")
		return Label{s}, err
	}
	return nil, fmt.Errorf("value kind %q", kind)
}

func encRef(r Ref) obj { return obj{"e": r.E, "p": r.Pointer} }

func encOperands(os []Operand) []any {
	out := make([]any, len(os))
	for i, o := range os {
		out[i] = encOperand(o)
	}
	return out
}

func encOperand(o Operand) any {
	switch o := o.(type) {
	case nil:
		return nil
	case Ref:
		return tagged("ref", "e", o.E, "p", o.Pointer)
	case Const:
		return tagged("const", "name", o.Name, "v", encValue(o.V))
	case Ratio:
		return tagged("ratio", "a", encOperand(o.N), "b", encOperand(o.D))
	case Diff:
		return tagged("diff", "a", encOperand(o.L), "b", encOperand(o.R))
	case RelChange:
		return tagged("rel", "a", encOperand(o.Before), "b", encOperand(o.After))
	case Abs:
		return tagged("abs", "a", encOperand(o.X))
	case Max:
		return tagged("max", "a", encOperand(o.L), "b", encOperand(o.R))
	case Sqrt:
		return tagged("sqrt", "a", encOperand(o.X))
	case Mul:
		return tagged("mul", "a", encOperand(o.L), "b", encOperand(o.R))
	case Extrapolate:
		return tagged("extrapolate", "of", encOperands(o.Windows))
	case Dispersion:
		return tagged("dispersion", "of", encOperands(o.Windows))
	case Sum:
		return tagged("sum", "of", encOperands(o.Of))
	case DaysBetween:
		return tagged("days", "a", encOperand(o.From), "b", encOperand(o.To))
	case Latest:
		refs := make([]obj, len(o.Of))
		for i, r := range o.Of {
			refs[i] = encRef(r)
		}
		return tagged("latest", "of", refs)
	case LongStat:
		return tagged("long_stat", "series", encSeries(o.Series), "cadence", int(o.Cadence), "stat", int(o.Stat))
	case Project:
		return tagged("project", "series", encSeries(o.Series), "at", int32(o.At))
	case PointCount:
		return tagged("points", "series", encSeries(o.Series))
	case HistStat:
		return tagged("hist_stat", "e", o.E, "since", dayPtr(o.Since), "stat", int(o.Stat))
	}
	panic(fmt.Sprintf("findings: operand %T", o))
}

func dayPtr(d *Day) any {
	if d == nil {
		return nil
	}
	return int32(*d)
}

func decDayPtr(m map[string]json.RawMessage, key string) (*Day, error) {
	p, err := get[*int32](m, key)
	if err != nil || p == nil {
		return nil, err
	}
	d := Day(*p)
	return &d, nil
}

func decOperands(raw json.RawMessage) ([]Operand, error) {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	out := make([]Operand, len(items))
	for i, it := range items {
		o, err := decOperand(it)
		if err != nil {
			return nil, err
		}
		out[i] = o
	}
	return out, nil
}

func decOperand(raw json.RawMessage) (Operand, error) {
	if string(raw) == "null" || len(raw) == 0 {
		return nil, nil
	}
	kind, m, err := fields(raw)
	if err != nil {
		return nil, err
	}
	two := func() (a, b Operand, err error) {
		if a, err = decOperand(m["a"]); err != nil {
			return
		}
		b, err = decOperand(m["b"])
		return
	}
	switch kind {
	case "ref":
		e, err1 := get[EvidenceID](m, "e")
		p, err2 := get[string](m, "p")
		return Ref{e, p}, errors.Join(err1, err2)
	case "const":
		name, err := get[string](m, "name")
		if err != nil {
			return nil, err
		}
		v, err := decValue(m["v"])
		return Const{name, v}, err
	case "ratio", "diff", "rel", "max", "mul", "days":
		a, b, err := two()
		if err != nil {
			return nil, err
		}
		switch kind {
		case "ratio":
			return Ratio{a, b}, nil
		case "diff":
			return Diff{a, b}, nil
		case "rel":
			return RelChange{a, b}, nil
		case "max":
			return Max{a, b}, nil
		case "mul":
			return Mul{a, b}, nil
		}
		return DaysBetween{a, b}, nil
	case "abs", "sqrt":
		a, err := decOperand(m["a"])
		if err != nil {
			return nil, err
		}
		if kind == "abs" {
			return Abs{a}, nil
		}
		return Sqrt{a}, nil
	case "extrapolate", "dispersion", "sum":
		os, err := decOperands(m["of"])
		if err != nil {
			return nil, err
		}
		switch kind {
		case "extrapolate":
			return Extrapolate{os}, nil
		case "dispersion":
			return Dispersion{os}, nil
		}
		return Sum{os}, nil
	case "latest":
		var refs []struct {
			E EvidenceID `json:"e"`
			P string     `json:"p"`
		}
		if err := json.Unmarshal(m["of"], &refs); err != nil {
			return nil, err
		}
		out := make([]Ref, len(refs))
		for i, r := range refs {
			out[i] = Ref{r.E, r.P}
		}
		return Latest{out}, nil
	case "long_stat", "project", "points":
		s, err := decSeries(m["series"])
		if err != nil {
			return nil, err
		}
		switch kind {
		case "long_stat":
			c, err1 := get[int](m, "cadence")
			st, err2 := get[int](m, "stat")
			return LongStat{Series: s, Cadence: Cadence(c), Stat: Stat(st)}, errors.Join(err1, err2)
		case "project":
			at, err := get[int32](m, "at")
			return Project{s, Day(at)}, err
		}
		return PointCount{s}, nil
	case "hist_stat":
		e, err1 := get[EvidenceID](m, "e")
		since, err2 := decDayPtr(m, "since")
		st, err3 := get[int](m, "stat")
		return HistStat{E: e, Since: since, Stat: HistStatKind(st)}, errors.Join(err1, err2, err3)
	}
	return nil, fmt.Errorf("operand kind %q", kind)
}

// ---- series and tests ----

func encSeries(s Series) any {
	switch s := s.(type) {
	case FromAnswer:
		var bulk any
		if s.Bulk != nil {
			bulk = obj{"values": s.Bulk.Values, "count": s.Bulk.Count}
		}
		return tagged("answer", "e", s.E, "p", s.Pointer, "fn", s.Fn, "bulk", bulk)
	case FromHistory:
		return tagged("history", "e", s.E)
	case FromShare:
		return tagged("share", "part", encSeries(s.Part), "total", encSeries(s.Total))
	}
	panic(fmt.Sprintf("findings: series %T", s))
}

func decSeries(raw json.RawMessage) (Series, error) {
	kind, m, err := fields(raw)
	if err != nil {
		return nil, err
	}
	switch kind {
	case "answer":
		e, err1 := get[EvidenceID](m, "e")
		p, err2 := get[string](m, "p")
		fn, err4 := get[string](m, "fn")
		bulk, err3 := get[*struct {
			Values EvidenceID `json:"values"`
			Count  EvidenceID `json:"count"`
		}](m, "bulk")
		s := FromAnswer{E: e, Pointer: p, Fn: fn}
		if bulk != nil {
			s.Bulk = &BulkSource{bulk.Values, bulk.Count}
		}
		return s, errors.Join(err1, err2, err3, err4)
	case "history":
		e, err := get[EvidenceID](m, "e")
		return FromHistory{e}, err
	case "share":
		a, err1 := decSeries(m["part"])
		b, err2 := decSeries(m["total"])
		return FromShare{a, b}, errors.Join(err1, err2)
	}
	return nil, fmt.Errorf("series kind %q", kind)
}

func encTest(t TrendTest) any {
	switch t := t.(type) {
	case KendallTest:
		return tagged("kendall", "seasonal", t.Seasonal)
	case StepTest:
		return tagged("step")
	case LongTest:
		return tagged("long", "cadence", int(t.Cadence), "expect", int(t.Expect))
	case Shift:
		return tagged("shift", "median", t.Before.Median, "n", t.Before.N)
	}
	panic(fmt.Sprintf("findings: trend test %T", t))
}

func decTest(raw json.RawMessage) (TrendTest, error) {
	kind, m, err := fields(raw)
	if err != nil {
		return nil, err
	}
	switch kind {
	case "kendall":
		s, err := get[bool](m, "seasonal")
		return KendallTest{s}, err
	case "step":
		return StepTest{}, nil
	case "long":
		c, err1 := get[int](m, "cadence")
		x, err2 := get[int](m, "expect")
		return LongTest{Cadence(c), LongKind(x)}, errors.Join(err1, err2)
	case "shift":
		med, err1 := get[float64](m, "median")
		n, err2 := get[uint16](m, "n")
		return Shift{model.HypLevel{Median: med, N: n}}, errors.Join(err1, err2)
	}
	return nil, fmt.Errorf("test kind %q", kind)
}

// ---- claims ----

func encClaim(c Claim) any {
	switch c := c.(type) {
	case Compare:
		return tagged("compare", "l", encOperand(c.L), "op", string(c.Op), "r", encOperand(c.R))
	case Holds:
		return tagged("holds", "e", c.E)
	case NonEmpty:
		return tagged("non_empty", "e", c.E)
	case Ranked:
		return tagged("ranked", "e", c.E, "entity", c.Entity, "within", c.Within)
	case MinSupport:
		return tagged("min_support", "n", encOperand(c.N), "at_least", encOperand(c.AtLeast))
	case ZScore:
		return tagged("z", "ops", encOperands([]Operand{c.Mean1, c.Var1, c.N1, c.Mean2, c.Var2, c.N2, c.AtLeast}))
	case CountZ:
		return tagged("count_z", "ops", encOperands([]Operand{c.X, c.Expected, c.Dispersion, c.AtLeast}))
	case TwoProp:
		return tagged("two_prop", "ops", encOperands([]Operand{c.X1, c.N1, c.X2, c.N2, c.AtLeast, c.MinDiff}))
	case Outlier:
		return tagged("outlier", "e", c.E, "group", c.Group, "ops", encOperands([]Operand{c.AtLeast, c.MinGroup, c.MinGroups}))
	case Trend:
		return tagged("trend", "series", encSeries(c.Series), "test", encTest(c.Test), "dir", string(c.Dir), "alpha", encOperand(c.Alpha), "since", dayPtr(c.Since))
	}
	panic(fmt.Sprintf("findings: claim %T", c))
}

func decClaim(raw json.RawMessage) (Claim, error) {
	kind, m, err := fields(raw)
	if err != nil {
		return nil, err
	}
	ops := func(n int) ([]Operand, error) {
		os, err := decOperands(m["ops"])
		if err == nil && len(os) != n {
			err = fmt.Errorf("%s has %d operands, not %d", kind, len(os), n)
		}
		return os, err
	}
	switch kind {
	case "compare":
		l, err1 := decOperand(m["l"])
		op, err2 := get[string](m, "op")
		r, err3 := decOperand(m["r"])
		if err := errors.Join(err1, err2, err3); err != nil {
			return nil, err
		}
		o := Op(op)
		if !slicesContainsOp(o) {
			return nil, fmt.Errorf("comparison %q", op)
		}
		return Compare{l, o, r}, nil
	case "holds":
		e, err := get[EvidenceID](m, "e")
		return Holds{e}, err
	case "non_empty":
		e, err := get[EvidenceID](m, "e")
		return NonEmpty{e}, err
	case "ranked":
		e, err1 := get[EvidenceID](m, "e")
		ent, err2 := get[EntityRef](m, "entity")
		w, err3 := get[int](m, "within")
		return Ranked{e, ent, w}, errors.Join(err1, err2, err3)
	case "min_support":
		n, err1 := decOperand(m["n"])
		a, err2 := decOperand(m["at_least"])
		return MinSupport{n, a}, errors.Join(err1, err2)
	case "z":
		o, err := ops(7)
		if err != nil {
			return nil, err
		}
		return ZScore{o[0], o[1], o[2], o[3], o[4], o[5], o[6]}, nil
	case "count_z":
		o, err := ops(4)
		if err != nil {
			return nil, err
		}
		return CountZ{o[0], o[1], o[2], o[3]}, nil
	case "two_prop":
		o, err := ops(6)
		if err != nil {
			return nil, err
		}
		return TwoProp{o[0], o[1], o[2], o[3], o[4], o[5]}, nil
	case "outlier":
		e, err1 := get[EvidenceID](m, "e")
		g, err2 := get[int](m, "group")
		o, err3 := ops(3)
		if err := errors.Join(err1, err2, err3); err != nil {
			return nil, err
		}
		return Outlier{e, g, o[0], o[1], o[2]}, nil
	case "trend":
		s, err1 := decSeries(m["series"])
		t, err2 := decTest(m["test"])
		d, err3 := get[string](m, "dir")
		a, err4 := decOperand(m["alpha"])
		since, err5 := decDayPtr(m, "since")
		if err := errors.Join(err1, err2, err3, err4, err5); err != nil {
			return nil, err
		}
		if d != string(model.DirUp) && d != string(model.DirDown) {
			return nil, fmt.Errorf("direction %q", d)
		}
		return Trend{Series: s, Test: t, Dir: model.FindingDir(d), Alpha: a, Since: since}, nil
	}
	return nil, fmt.Errorf("claim kind %q", kind)
}

func slicesContainsOp(o Op) bool {
	switch o {
	case Lt, Le, Gt, Ge, Eq, Ne:
		return true
	}
	return false
}

// ---- evidence and proof ----

func encStamp(s Stamp) obj {
	return obj{"load": s.LoadID, "version": s.VersionID, "state_load": s.State.LoadID, "rev": s.State.Rev, "asked_on": int32(s.AskedOn)}
}

func decStamp(m map[string]json.RawMessage) (Stamp, error) {
	var s Stamp
	var asked int32
	var errs []error
	grab := func(key string, dst any) {
		if err := json.Unmarshal(m[key], dst); err != nil {
			errs = append(errs, fmt.Errorf("stamp %q: %w", key, err))
		}
	}
	grab("load", &s.LoadID)
	grab("version", &s.VersionID)
	grab("state_load", &s.State.LoadID)
	grab("rev", &s.State.Rev)
	grab("asked_on", &asked)
	s.AskedOn = Day(asked)
	return s, errors.Join(errs...)
}

func encAt(a ReadAt) any {
	switch a := a.(type) {
	case AtLive:
		m := encStamp(a.Stamp)
		m["k"] = "live"
		return m
	case AtRecorded:
		m := encStamp(a.Stamp)
		m["k"] = "recorded"
		return m
	case AtHistory:
		return tagged("history", "series", a.SeriesID, "from", int32(a.From), "to", int32(a.To))
	}
	panic(fmt.Sprintf("findings: read at %T", a))
}

func decAt(raw json.RawMessage) (ReadAt, error) {
	kind, m, err := fields(raw)
	if err != nil {
		return nil, err
	}
	switch kind {
	case "live", "recorded":
		s, err := decStamp(m)
		if err != nil {
			return nil, err
		}
		if kind == "live" {
			return AtLive{s}, nil
		}
		return AtRecorded{s}, nil
	case "history":
		id, err1 := get[string](m, "series")
		from, err2 := get[int32](m, "from")
		to, err3 := get[int32](m, "to")
		return AtHistory{id, Day(from), Day(to)}, errors.Join(err1, err2, err3)
	}
	return nil, fmt.Errorf("read-at kind %q", kind)
}

func encEvidence(e Evidence) obj {
	resolved := obj{}
	for p, v := range e.Resolved {
		resolved[p] = encValue(v)
	}
	return obj{"id": e.ID, "read": e.Read, "at": encAt(e.At), "answer": e.Answer, "resolved": resolved, "hash": e.Hash, "unfilled": e.Unfilled}
}

func decEvidence(raw json.RawMessage) (Evidence, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return Evidence{}, err
	}
	id, err1 := get[EvidenceID](m, "id")
	hash, err2 := get[string](m, "hash")
	unfilled, err3 := get[bool](m, "unfilled")
	at, err4 := decAt(m["at"])
	if err := errors.Join(err1, err2, err3, err4); err != nil {
		return Evidence{}, err
	}
	ev := Evidence{ID: id, Read: m["read"], At: at, Answer: m["answer"], Hash: hash, Unfilled: unfilled, Resolved: map[string]Value{}}
	var resolved map[string]json.RawMessage
	if err := json.Unmarshal(m["resolved"], &resolved); err != nil {
		return Evidence{}, err
	}
	for p, rv := range resolved {
		v, err := decValue(rv)
		if err != nil {
			return Evidence{}, fmt.Errorf("resolved %q: %w", p, err)
		}
		ev.Resolved[p] = v
	}
	return ev, nil
}

func encUnit(u Unit) any {
	switch u := u.(type) {
	case nil:
		return nil
	case UnitCount:
		return tagged("count", "type", u.Type, "bare", u.Bare)
	case UnitMoney:
		return tagged("money", "type", u.Type, "prop", u.Prop)
	case UnitPercent:
		return tagged("percent")
	case UnitPoints:
		return tagged("points")
	case UnitDays:
		return tagged("days")
	case UnitDate:
		return tagged("date")
	case UnitTimes:
		return tagged("times")
	case UnitNumber:
		return tagged("number")
	case UnitEntity:
		return tagged("entity", "type", u.Type, "id", u.ID)
	case UnitSource:
		return tagged("source", "id", u.ID)
	case UnitLabel:
		return tagged("label")
	case UnitName:
		return tagged("name", "kind", string(u.Kind), "type", u.Type, "name", u.Name)
	}
	panic(fmt.Sprintf("findings: unit %T", u))
}

func decUnit(raw json.RawMessage) (Unit, error) {
	kind, m, err := fields(raw)
	if err != nil {
		return nil, err
	}
	switch kind {
	case "count":
		t, err1 := get[string](m, "type")
		b, err2 := get[bool](m, "bare")
		return UnitCount{t, b}, errors.Join(err1, err2)
	case "money":
		t, err1 := get[string](m, "type")
		p, err2 := get[string](m, "prop")
		return UnitMoney{t, p}, errors.Join(err1, err2)
	case "percent":
		return UnitPercent{}, nil
	case "points":
		return UnitPoints{}, nil
	case "days":
		return UnitDays{}, nil
	case "date":
		return UnitDate{}, nil
	case "times":
		return UnitTimes{}, nil
	case "number":
		return UnitNumber{}, nil
	case "entity":
		t, err1 := get[string](m, "type")
		id, err2 := get[string](m, "id")
		return UnitEntity{t, id}, errors.Join(err1, err2)
	case "source":
		id, err := get[string](m, "id")
		return UnitSource{id}, err
	case "label":
		return UnitLabel{}, nil
	case "name":
		k, err1 := get[string](m, "kind")
		t, err2 := get[string](m, "type")
		n, err3 := get[string](m, "name")
		return UnitName{NameKind(k), t, n}, errors.Join(err1, err2, err3)
	}
	return nil, fmt.Errorf("unit kind %q", kind)
}

func encRendered(r Rendered) obj {
	slots := obj{}
	for name, s := range r.Slots {
		slots[name] = obj{"operand": encOperand(s.Operand), "unit": encUnit(s.Unit), "v": encValue(s.V)}
	}
	return obj{"template": r.Template, "slots": slots}
}

func decRendered(raw json.RawMessage) (Rendered, error) {
	var m struct {
		Template TemplateID                `json:"template"`
		Slots    map[string]map[string]any `json:"slots"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return Rendered{}, err
	}
	var rawSlots struct {
		Slots map[string]map[string]json.RawMessage `json:"slots"`
	}
	if err := json.Unmarshal(raw, &rawSlots); err != nil {
		return Rendered{}, err
	}
	r := Rendered{Template: m.Template, Slots: map[string]Slot{}}
	for name, s := range rawSlots.Slots {
		op, err1 := decOperand(s["operand"])
		var unit Unit
		var err2 error
		if string(s["unit"]) != "null" {
			unit, err2 = decUnit(s["unit"])
		}
		v, err3 := decValue(s["v"])
		if err := errors.Join(err1, err2, err3); err != nil {
			return Rendered{}, fmt.Errorf("slot %q: %w", name, err)
		}
		r.Slots[name] = Slot{Operand: op, Unit: unit, V: v}
	}
	return r, nil
}

// MarshalProof is a proof's JSON, as foundry_finding_proofs.proof_json keeps it.
func MarshalProof(p Proof) ([]byte, error) {
	ev := make([]obj, len(p.Evidence))
	for i, e := range p.Evidence {
		ev[i] = encEvidence(e)
	}
	claims := make([]obj, len(p.Claims))
	for i, c := range p.Claims {
		claims[i] = obj{"id": c.ID, "claim": encClaim(c.V)}
	}
	why := make([]obj, len(p.Why))
	for i, w := range p.Why {
		why[i] = obj{"claim": w.Claim, "evidence": w.Evidence}
	}
	return json.Marshal(obj{"evidence": ev, "claims": claims, "why": why, "provenance": p.Provenance, "text": encRendered(p.Text)})
}

// ParseProof reads a stored proof without trust: an unknown kind, a missing field or a bad value is an
// error, and the proof's own Check runs on the result.
func ParseProof(raw []byte) (Proof, error) {
	var m struct {
		Evidence   []json.RawMessage `json:"evidence"`
		Claims     []json.RawMessage `json:"claims"`
		Why        []WhyChain        `json:"why"`
		Provenance []EvidenceID      `json:"provenance"`
		Text       json.RawMessage   `json:"text"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return Proof{}, fmt.Errorf("proof: %w", err)
	}
	p := Proof{Why: m.Why, Provenance: m.Provenance}
	for _, e := range m.Evidence {
		ev, err := decEvidence(e)
		if err != nil {
			return Proof{}, fmt.Errorf("proof evidence: %w", err)
		}
		p.Evidence = append(p.Evidence, ev)
	}
	for _, c := range m.Claims {
		var nc struct {
			ID    ClaimID         `json:"id"`
			Claim json.RawMessage `json:"claim"`
		}
		if err := json.Unmarshal(c, &nc); err != nil {
			return Proof{}, err
		}
		cl, err := decClaim(nc.Claim)
		if err != nil {
			return Proof{}, fmt.Errorf("proof claim %s: %w", nc.ID, err)
		}
		p.Claims = append(p.Claims, Named[Claim]{nc.ID, cl})
	}
	text, err := decRendered(m.Text)
	if err != nil {
		return Proof{}, fmt.Errorf("proof text: %w", err)
	}
	p.Text = text
	return p, p.Check()
}

// ---- bodies ----

func encRemoval(r Removal) any {
	switch r := r.(type) {
	case RemoveFact:
		return tagged("fact", "link", r.Link, "subject", r.Subject, "object", r.Object)
	case UnsetProp:
		return tagged("unset", "entity", r.Entity, "prop", r.Prop)
	}
	panic(fmt.Sprintf("findings: removal %T", r))
}

func decRemoval(raw json.RawMessage) (Removal, error) {
	kind, m, err := fields(raw)
	if err != nil {
		return nil, err
	}
	switch kind {
	case "fact":
		l, err1 := get[string](m, "link")
		s, err2 := get[EntityRef](m, "subject")
		o, err3 := get[EntityRef](m, "object")
		return RemoveFact{l, s, o}, errors.Join(err1, err2, err3)
	case "unset":
		e, err1 := get[EntityRef](m, "entity")
		p, err2 := get[string](m, "prop")
		return UnsetProp{e, p}, errors.Join(err1, err2)
	}
	return nil, fmt.Errorf("removal kind %q", kind)
}

// MarshalBody is a body's JSON (body_json).
func MarshalBody(b Body) ([]byte, error) {
	switch b := b.(type) {
	case Insight:
		return json.Marshal(tagged("insight", "claims", b.Claims))
	case Change:
		return json.Marshal(tagged("change", "before", b.Before, "after", b.After, "dir", string(b.Dir), "claims", b.Claims))
	case Emerging:
		return json.Marshal(tagged("emerging", "claims", b.Claims, "since", int32(b.Since), "loads", b.Loads, "dir", string(b.Dir)))
	case Lead:
		return json.Marshal(tagged("lead", "goal", b.Goal, "subject", b.Subject, "identity", b.Identity, "rev", b.CriteriaRev,
			"alt", b.Alt, "match", b.Match, "gap", b.Gap, "success", b.Success))
	case Decision:
		flips := make([]any, len(b.Flips))
		for i, f := range b.Flips {
			switch f := f.(type) {
			case ThresholdFlip:
				flips[i] = tagged("threshold", "claim", f.Claim, "margin", encOperand(f.Margin))
			case RemovalFlip:
				flips[i] = tagged("removal", "change", encRemoval(f.Change), "impact", f.Impact, "pred", f.Pred)
			}
		}
		opts := make([]obj, len(b.Options))
		for i, o := range b.Options {
			opts[i] = obj{"id": o.ID, "label": o.Label, "serves": o.Serves, "cost": o.Cost, "do_nothing": o.DoNothing}
		}
		return json.Marshal(tagged("decision", "action", obj{"kind": string(b.Action.Kind), "targets": b.Action.Targets},
			"options", opts, "goal", b.Goal, "rests_on", b.RestsOn, "flips", flips, "tradeoff", b.Tradeoff))
	}
	return nil, fmt.Errorf("body %T", b)
}

// ParseBody reads a stored body without trust.
func ParseBody(raw []byte) (Body, error) {
	kind, m, err := fields(raw)
	if err != nil {
		return nil, err
	}
	switch kind {
	case "insight":
		c, err := get[[]ClaimID](m, "claims")
		return Insight{c}, err
	case "change":
		b, err1 := get[EvidenceID](m, "before")
		a, err2 := get[EvidenceID](m, "after")
		d, err3 := get[model.FindingDir](m, "dir")
		c, err4 := get[[]ClaimID](m, "claims")
		return Change{b, a, d, c}, errors.Join(err1, err2, err3, err4)
	case "emerging":
		c, err1 := get[[]ClaimID](m, "claims")
		s, err2 := get[int32](m, "since")
		l, err3 := get[uint16](m, "loads")
		d, err4 := get[model.FindingDir](m, "dir")
		return Emerging{c, Day(s), l, d}, errors.Join(err1, err2, err3, err4)
	case "lead":
		g, err1 := get[GoalID](m, "goal")
		s, err2 := get[EntityRef](m, "subject")
		id, err3 := get[string](m, "identity")
		rev, err4 := get[uint32](m, "rev")
		alt, err5 := get[uint8](m, "alt")
		match, err6 := get[[]ClaimID](m, "match")
		gap, err7 := get[[]ClaimID](m, "gap")
		succ, err8 := get[*ClaimID](m, "success")
		return Lead{g, s, id, rev, alt, match, gap, succ}, errors.Join(err1, err2, err3, err4, err5, err6, err7, err8)
	case "decision":
		var d Decision
		var a struct {
			Kind    ActionKind  `json:"kind"`
			Targets []EntityRef `json:"targets"`
		}
		var opts []struct {
			ID        string  `json:"id"`
			Label     string  `json:"label"`
			Serves    *GoalID `json:"serves"`
			Cost      string  `json:"cost"`
			DoNothing bool    `json:"do_nothing"`
		}
		var flips []json.RawMessage
		var errs []error
		grab := func(key string, dst any) {
			if err := json.Unmarshal(m[key], dst); err != nil {
				errs = append(errs, fmt.Errorf("decision %q: %w", key, err))
			}
		}
		grab("action", &a)
		grab("options", &opts)
		grab("goal", &d.Goal)
		grab("rests_on", &d.RestsOn)
		grab("flips", &flips)
		grab("tradeoff", &d.Tradeoff)
		if err := errors.Join(errs...); err != nil {
			return nil, err
		}
		d.Action = Action{a.Kind, a.Targets}
		for _, o := range opts {
			d.Options = append(d.Options, Option{o.ID, o.Label, o.Serves, o.Cost, o.DoNothing})
		}
		for _, f := range flips {
			fk, fm, err := fields(f)
			if err != nil {
				return nil, err
			}
			switch fk {
			case "threshold":
				c, err1 := get[ClaimID](fm, "claim")
				mg, err2 := decOperand(fm["margin"])
				if err := errors.Join(err1, err2); err != nil {
					return nil, err
				}
				d.Flips = append(d.Flips, ThresholdFlip{c, mg})
			case "removal":
				ch, err1 := decRemoval(fm["change"])
				imp, err2 := get[EvidenceID](fm, "impact")
				pred, err3 := get[string](fm, "pred")
				if err := errors.Join(err1, err2, err3); err != nil {
					return nil, err
				}
				d.Flips = append(d.Flips, RemovalFlip{ch, imp, pred})
			default:
				return nil, fmt.Errorf("flip kind %q", fk)
			}
		}
		return d, nil
	}
	return nil, fmt.Errorf("body kind %q", kind)
}
