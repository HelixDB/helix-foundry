package findings

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/shopspring/decimal"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Label is a string an answer holds (a group's value, a status), shown as
// data: never compared, never a number.
type Label struct{ S string }

func (Label) value() {}

// Unit is how a slot's value is shown, and so which noun it takes. Closed.
// Code renders every noun from its Unit; a model chooses only a template, the
// claims its slots bind, and enums.
type Unit interface{ unit() }

type (
	// UnitCount is a whole number of Type's entities ("412 Invoices"), or just the
	// number when Bare.
	UnitCount struct {
		Type string
		Bare bool
	}
	// UnitMoney is an amount of Type's Prop ("$1,200").
	UnitMoney struct{ Type, Prop string }
	// UnitPercent is a fraction shown as a percentage ("12.5%").
	UnitPercent struct{}
	// UnitPoints is a difference of fractions shown in percentage points ("3.2 pp").
	UnitPoints struct{}
	// UnitDays is a number of days ("45 days").
	UnitDays struct{}
	// UnitDate is a period shown to its precision ("2026-03", "2026-03-04").
	UnitDate struct{}
	// UnitTimes is a multiple ("4×").
	UnitTimes struct{}
	// UnitEntity is an entity, named by Names.
	UnitEntity struct{ Type, ID string }
	// UnitSource is a data source, named by Names.
	UnitSource struct{ ID string }
	// UnitNumber is a plain number, to one decimal.
	UnitNumber struct{}
	// UnitLabel is a string from an answer, as it is.
	UnitLabel struct{}
	// UnitName is a name from the version: a type, property, rule or link.
	UnitName struct {
		Kind NameKind
		Type string
		Name string
	}
)

func (UnitCount) unit()   {}
func (UnitMoney) unit()   {}
func (UnitPercent) unit() {}
func (UnitPoints) unit()  {}
func (UnitDays) unit()    {}
func (UnitDate) unit()    {}
func (UnitTimes) unit()   {}
func (UnitEntity) unit()  {}
func (UnitSource) unit()  {}
func (UnitLabel) unit()   {}
func (UnitNumber) unit()  {}
func (UnitName) unit()    {}

// NameKind is what a UnitName names.
type NameKind string

const (
	NameType NameKind = "type"
	NameProp NameKind = "prop"
	NameRule NameKind = "rule"
	NameLink NameKind = "link"
	// NameGoal is a goal, by its id.
	NameGoal NameKind = "goal"
	// NameSeries is a measure series (a stored history), by its identity.
	NameSeries NameKind = "series"
)

func unitKind(u Unit) string {
	switch u.(type) {
	case UnitCount:
		return "count"
	case UnitMoney:
		return "money"
	case UnitPercent:
		return "percent"
	case UnitPoints:
		return "points"
	case UnitDays:
		return "days"
	case UnitDate:
		return "date"
	case UnitTimes:
		return "times"
	case UnitEntity:
		return "entity"
	case UnitSource:
		return "source"
	case UnitLabel:
		return "label"
	case UnitNumber:
		return "number"
	case UnitName:
		return "name"
	}
	return ""
}

// Names turns what the version and the load call things into words, as the
// site names them (useNaming): the caller supplies it from the load's version.
type Names interface {
	// Type is the noun for n entities of a type.
	Type(ty string, n decimal.Decimal) string
	// Name is a property's, rule's or link's (of a type) name.
	Name(kind NameKind, ty, name string) string
	// Entity is an entity's name.
	Entity(ty, id string) string
	// Source is a source's name, "Connector · table".
	Source(id string) string
	// Money is an amount of a property.
	Money(ty, prop string, amount decimal.Decimal) string
}

// PlainNames names everything as the engine does: ids and raw names, "$" for money.
type PlainNames struct{}

func (PlainNames) Type(ty string, n decimal.Decimal) string {
	if n.Equal(decimal.NewFromInt(1)) {
		return ty
	}
	return ty + "s"
}
func (PlainNames) Name(_ NameKind, _, name string) string { return name }
func (PlainNames) Entity(_, id string) string             { return id }
func (PlainNames) Source(id string) string                { return id }
func (PlainNames) Money(_, _ string, amount decimal.Decimal) string {
	return "$" + group(amount.Round(0).String())
}

// SourceName is how a table source reads in a list: "Shop database · orders".
func SourceName(connector, table string) string { return connector + " · " + table }

// group puts thousands separators in a decimal's integer part.
func group(s string) string {
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	whole, frac, hasFrac := strings.Cut(s, ".")
	var b strings.Builder
	for i, r := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	out := b.String()
	if hasFrac {
		out += "." + frac
	}
	if neg {
		out = "-" + out
	}
	return out
}

// TemplateID names a template of the closed set (templates below).
type TemplateID string

// template is a sentence with slots: text and {name:kind} placeholders.
type template struct {
	kinds []model.FindingKind
	parts []part
}

type part struct {
	text string // a literal, or
	slot string // a slot's name, with
	kind string // its unit kind
}

var placeholder = regexp.MustCompile(`\{([a-z0-9_]+):([a-z]+)\}`)

func tpl(kinds string, format string) template {
	t := template{}
	for _, k := range strings.Fields(kinds) {
		t.kinds = append(t.kinds, model.FindingKind(k))
	}
	rest := format
	for {
		loc := placeholder.FindStringSubmatchIndex(rest)
		if loc == nil {
			break
		}
		if loc[0] > 0 {
			t.parts = append(t.parts, part{text: rest[:loc[0]]})
		}
		t.parts = append(t.parts, part{slot: rest[loc[2]:loc[3]], kind: rest[loc[4]:loc[5]]})
		rest = rest[loc[1]:]
	}
	if rest != "" {
		t.parts = append(t.parts, part{text: rest})
	}
	return t
}

func (t template) slots() map[string]string {
	out := map[string]string{}
	for _, p := range t.parts {
		if p.slot != "" {
			out[p.slot] = p.kind
		}
	}
	return out
}

// Slot is a value shown in text: the operand it is (a claim's, or arithmetic over a
// claim's), the value it came to, and how it is shown. Entity, source, name and
// label slots have no operand to compute: their value is a label or nothing.
type Slot struct {
	Operand Operand
	Unit    Unit
	// V is the value the operand resolved to when the text was made; Gate checks it
	// against the operand.
	V Value
}

// Rendered is text made once, in Go: a template and the slots it fills. It is
// stored as segments (Segments), which the site turns into chips.
type Rendered struct {
	Template TemplateID
	Slots    map[string]Slot
}

// Segment is a piece of text: plain text, or a value that links to its evidence.
type Segment interface{ segment() }

type (
	// Text is words.
	Text struct{ S string }
	// SegmentValue is a value shown: Display is how, Slot which, and E and Pointer
	// where in a proof it comes from (empty when it is a name).
	SegmentValue struct {
		Display string
		Slot    string
		E       EvidenceID
		Pointer string
	}
)

func (Text) segment()         {}
func (SegmentValue) segment() {}

var errNoTemplate = errors.New("text names no template")

// check refuses text whose template is unknown or whose slots don't fit it
// (missing, extra, or in the wrong unit), and operands naming evidence the
// proof lacks.
func (r Rendered) check(evidence map[EvidenceID]bool) error {
	if r.Template == "" && len(r.Slots) == 0 {
		return nil
	}
	t, ok := templates[r.Template]
	if !ok {
		return fmt.Errorf("%w: %q", errNoTemplate, r.Template)
	}
	want := t.slots()
	for name := range r.Slots {
		if _, ok := want[name]; !ok {
			return fmt.Errorf("template %s has no slot %q", r.Template, name)
		}
	}
	for name, kind := range want {
		s, ok := r.Slots[name]
		switch {
		case !ok:
			return fmt.Errorf("template %s: slot %q is unbound", r.Template, name)
		case s.Unit == nil || unitKind(s.Unit) != kind:
			return fmt.Errorf("template %s: slot %q is a %s, not a %s", r.Template, name, unitKind(s.Unit), kind)
		case s.Operand == nil && s.V == nil && kind != "entity" && kind != "source" && kind != "name":
			return fmt.Errorf("template %s: slot %q has no value", r.Template, name)
		}
		for _, e := range Refs(s.Operand) {
			if !evidence[e] {
				return fmt.Errorf("template %s: slot %q reads %s, which is not in the proof", r.Template, name, e)
			}
		}
	}
	return nil
}

// Fits reports whether the template may text a finding of kind.
func (r Rendered) Fits(kind model.FindingKind) bool {
	t, ok := templates[r.Template]
	return ok && slices.Contains(t.kinds, kind)
}

// Segments renders the text: each slot shown as its unit says, named by names.
//
//	Rendered{"breaks.insight", slots}.Segments(PlainNames{})
//	// Text{"Rule "}, SegmentValue{"ticket_closed", ...}, Text{" breaks on "}, ...
func (r Rendered) Segments(names Names) []Segment { return r.segments(names, false) }

// Expired renders the text of a proof whose answers were stripped: the same
// words, every number replaced by a dash.
func (r Rendered) Expired(names Names) []Segment { return r.segments(names, true) }

func (r Rendered) segments(names Names, neutral bool) []Segment {
	t, ok := templates[r.Template]
	if !ok {
		return nil
	}
	var out []Segment
	text := func(s string) {
		if n := len(out); n > 0 {
			if prev, ok := out[n-1].(Text); ok {
				out[n-1] = Text{prev.S + s}
				return
			}
		}
		out = append(out, Text{s})
	}
	for _, p := range t.parts {
		if p.slot == "" {
			text(p.text)
			continue
		}
		s := r.Slots[p.slot]
		sv := SegmentValue{Slot: p.slot, Display: "—"}
		if refs := slotRefs(s); len(refs) > 0 {
			sv.E, sv.Pointer = refs[0].E, refs[0].Pointer
		}
		if !neutral || p.kind == "entity" || p.kind == "source" || p.kind == "name" {
			sv.Display = display(s, names)
		}
		if neutral {
			sv.E, sv.Pointer = "", ""
		}
		if _, ok := s.Unit.(UnitLabel); ok && sv.Display == "" {
			continue // an empty label is no chip: the lead's absence words when it names no absent criterion
		}
		out = append(out, sv)
	}
	return out
}

// slotRefs are the first answer values a slot reads: where its chip links.
func slotRefs(s Slot) []Ref {
	var out []Ref
	walk(s.Operand, func(o Operand) {
		switch o := o.(type) {
		case Ref:
			out = append(out, o)
		case Latest:
			out = append(out, o.Of...)
		}
	})
	return out
}

func display(s Slot, names Names) string {
	num := func() decimal.Decimal {
		if n, ok := s.V.(Num); ok {
			return n.D
		}
		return decimal.Zero
	}
	switch u := s.Unit.(type) {
	case UnitCount:
		n := group(num().Round(0).String())
		if u.Bare {
			return n
		}
		return n + " " + names.Type(u.Type, num())
	case UnitMoney:
		return names.Money(u.Type, u.Prop, num())
	case UnitPercent:
		return trim(num().Mul(decimal.NewFromInt(100)).Round(1)) + "%"
	case UnitPoints:
		return trim(num().Abs().Mul(decimal.NewFromInt(100)).Round(1)) + " pp"
	case UnitDays:
		// a mean span keeps its tenth: "14.7 days from 10.5" is a 40% rise that "15 from 11" hides
		d := num().Round(1)
		if d.Equal(decimal.NewFromInt(1)) {
			return "1 day"
		}
		return group(trim(d)) + " days"
	case UnitDate:
		if p, ok := s.V.(Period); ok {
			return p.Label()
		}
	case UnitTimes:
		return trim(num().Round(1)) + "×"
	case UnitNumber:
		return trim(num().Round(1))
	case UnitEntity:
		return names.Entity(u.Type, u.ID)
	case UnitSource:
		return names.Source(u.ID)
	case UnitLabel:
		if l, ok := s.V.(Label); ok {
			return l.S
		}
	case UnitName:
		return names.Name(u.Kind, u.Type, u.Name)
	}
	return "—"
}

func trim(d decimal.Decimal) string {
	s := d.String()
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	return s
}

// Label is the period as a person writes it: a day, a month (2026-03), a
// quarter (2026-Q1), a year (2026), else its two ends.
func (p Period) Label() string {
	if p.Precise() {
		return p.Start.String()
	}
	s, e := p.Start.Time(), p.End.Time()
	switch {
	case s.Day() == 1 && s.Month() == 1 && e.Month() == 12 && e.Day() == 31 && s.Year() == e.Year():
		return fmt.Sprintf("%04d", s.Year())
	case s.Day() == 1 && e.AddDate(0, 0, 1).Day() == 1 && s.Year() == e.Year() && s.Month() == e.Month():
		return s.Format("2006-01")
	case s.Day() == 1 && e.AddDate(0, 0, 1).Day() == 1 && (int(s.Month())-1)%3 == 0 && e.Month() == s.Month()+2 && s.Year() == e.Year():
		return fmt.Sprintf("%04d-Q%d", s.Year(), (int(s.Month())-1)/3+1)
	}
	return p.Start.String() + " to " + p.End.String()
}

// templates is the closed set of sentences findings are written in. Wording
// lives here and nowhere else; a model picks an id.
var templates = map[TemplateID]template{
	// insights and changes of the miners (§5)
	"volume.change":         tpl("change", "{ty:name} rows went from {before:count} to {after:count} ({rel:percent})."),
	"breaks.insight":        tpl("insight", "{n:count} break {rule:name}, {share:percent} of {total:count}."),
	"breaks.change":         tpl("change", "Breaks of {rule:name} went from {before:count} to {after:count}."),
	"mix.change":            tpl("change", "The mix of {prop:name} on {ty:name} shifted: {value:label} went from {before:percent} to {after:percent} ({pp:points})."),
	"trend.change":          tpl("change", "{ty:name} with a {prop:name} in the latest 30 days: {now:count} against {expected:number} expected."),
	"segment.change":        tpl("change", "{value:label} {ty:name} by {prop:name}: {after:count} in 30 days against {before:number} expected."),
	"seasonal.insight":      tpl("insight", "{ty:name} counts are seasonal: this year's {now:count} is within {pct:percent} of last year's {before:count}."),
	"freshness.insight":     tpl("insight", "{ty:name} stopped arriving: the newest {prop:name} is {newest:date}, {days:days} before the data's end."),
	"coverage.insight":      tpl("insight", "{lacking:count} lack {link:name}, {share:percent} of {total:count}."),
	"coverage.change":       tpl("change", "{ty:name} lacking {link:name} went from {before:count} to {after:count}."),
	"flags.insight":         tpl("insight", "{n:count} are {flag:name}, {share:percent} of {total:count}."),
	"flags.change":          tpl("change", "{flag:name} on {ty:name} went from {before:count} to {after:count}."),
	"concentration.insight": tpl("insight", "{top:entity} holds {share:percent} of {prop:name} on {ty:name}."),
	"concentration.change":  tpl("change", "The top holder's share of {prop:name} on {ty:name} went from {before:percent} to {after:percent}."),
	"outlier.insight":       tpl("insight", "{value:label} stands out on {prop:name} of {ty:name}: a mean of {mean:number} against {overall:number} overall."),
	"cycle.change":          tpl("change", "{ty:name} take {after:days} from {from:name} to {to:name} on average, from {before:days}."),
	"hub.insight":           tpl("insight", "{top:entity} has {share:percent} of the {link:name} links on {ty:name}."),
	"hub.change":            tpl("change", "The top hub's share of {link:name} on {ty:name} went from {before:percent} to {after:percent}."),
	"source_gap.insight":    tpl("insight", "{gap:count} stated by {by:source} are not stated by {other:source}, {share:percent} of {total:count}."),
	"source_gap.change":     tpl("change", "{ty:name} stated by {by:source} but not {other:source} went from {before:count} to {after:count}."),
	"goal.change":           tpl("change", "{goal:name} went from {before:number} to {after:number}."),
	"goal.off_track":        tpl("insight", "{goal:name} is {now:number} and is projected to reach {projected:number} by the target day, short of {target:number}."),
	"bulk.import":           tpl("insight", "{n:count} share the date {day:date}, likely an import."),
	"history.starts":        tpl("insight", "History of {prop:name} on {ty:name} starts {bucket:date}."),
	"history.builds":        tpl("insight", "History of {prop:name} on {ty:name} builds up from {bucket:date}."),
	"long_trend.up":         tpl("insight", "{prop:name} on {ty:name} has risen for {years:number} years, {slope:percent} a year."),
	"long_trend.down":       tpl("insight", "{prop:name} on {ty:name} has fallen for {years:number} years, {slope:percent} a year."),
	"long_trend.share_up":   tpl("insight", "{segment:label}'s share of {ty:name} by {prop:name} has risen for {years:number} years, {slope:percent} a year."),
	"long_trend.share_down": tpl("insight", "{segment:label}'s share of {ty:name} by {prop:name} has fallen for {years:number} years, {slope:percent} a year."),
	"long_trend.step":       tpl("insight", "{prop:name} on {ty:name} stepped from {before:number} to {after:number} a bucket around {at:date}."),
	"cohort.insight":        tpl("insight", "The {bucket:date} cohort of {ty:name} has {share:percent} {outcome:name}, against {prev:percent} before it and {next:percent} after."),
	"hunt.miss_pattern":     tpl("insight", "Passes with {prop:name} {group:label} became leads {times:times} as often as the fund's average ({share:percent} of {total:count})."),
	"emerging.trend":        tpl("emerging", "{what:name} has been moving for {points:count} loads: {slope:points} a week, since {since:date}."),
	"emerging.shift":        tpl("emerging", "{what:name} sits {pp:points} off where it was before {since:date}, over {points:count} loads."),
	"emerging.departure":    tpl("emerging", "{what:name} is running at {after:number} a bucket, against {before:number} before {since:date}, over {points:count} new buckets."),
	// agents' insights and decisions: numbers bound to claims of their evidence, and the name of what they are about
	"agent.count":  tpl("insight change decision emerging", "{n:count} {what:name}."),
	"agent.share":  tpl("insight change decision emerging", "{what:name}: {part:count} of {total:count}, {share:percent}."),
	"agent.change": tpl("insight change decision emerging", "{what:name}: {before:count} before, {after:count} now ({rel:percent})."),
	"agent.gap":    tpl("insight change decision emerging", "{what:name}: {a:count} against {b:count}, a gap of {gap:count}."),
	// a lead (§3)
	"lead.v1":          tpl("lead", "{subject:entity} fits: {fits:label}. Missed: {how:label} {anchor:date} ({anchor_type:name}){gap:label}; {success_type:name} {success:date}, after it."),
	"lead.not_pursued": tpl("lead", "{subject:entity} fits: {fits:label}. Not pursued: {how:label} {anchor:date} ({anchor_type:name}){gap:label}."),
}

// TemplateKinds are the kinds a template may text, for the gate and for a model
// that has to choose.
func TemplateKinds(id TemplateID) []model.FindingKind { return templates[id].kinds }

// TemplateSlots is a template's slots and their unit kinds.
func TemplateSlots(id TemplateID) map[string]string { return maps.Clone(templates[id].slots()) }

// ---- Free text ----

// MaxFreeText is the most runes a model-written option label, cost or tradeoff holds.
const MaxFreeText = 200

var numberWords = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`zero one two three four five six seven eight nine ten eleven twelve thirteen
		fourteen fifteen sixteen seventeen eighteen nineteen twenty thirty forty fifty sixty seventy eighty ninety
		hundred hundreds thousand thousands million millions billion billions trillion half halves double triple
		quadruple twice thrice dozen dozens percent percentage pct`) {
		numberWords[w] = true
	}
}

// Forbidden is every token of every string in a model's input (answers, notebook,
// dismissed lists, variants): free text sharing one is refused, so a model can't
// quote what it was shown.
type Forbidden map[string]struct{}

// Tokens are the lowercase letter runs of s at least three long.
func Tokens(s string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) }) {
		if utf8.RuneCountInString(f) >= 3 {
			out = append(out, strings.ToLower(f))
		}
	}
	return out
}

// NewForbidden collects the tokens of strs.
func NewForbidden(strs ...string) Forbidden {
	f := Forbidden{}
	f.Add(strs...)
	return f
}

// Add adds the tokens of strs.
func (f Forbidden) Add(strs ...string) {
	for _, s := range strs {
		for _, t := range Tokens(s) {
			f[t] = struct{}{}
		}
	}
}

// AddAnswer adds the tokens of every string value in an answer (not its keys).
func (f Forbidden) AddAnswer(answer json.RawMessage) error {
	v, err := decode(answer)
	if err != nil {
		return err
	}
	var visit func(any)
	visit = func(v any) {
		switch v := v.(type) {
		case string:
			f.Add(v)
		case []any:
			for _, e := range v {
				visit(e)
			}
		case map[string]any:
			for _, e := range v {
				visit(e)
			}
		}
	}
	visit(v)
	return nil
}

// CheckFreeText accepts a model-written label, cost or tradeoff: at most
// MaxFreeText runes, no digit or other number, no percent or currency sign, no number
// word, no control, format, markup or link character, and no token a string in the
// model's input holds.
//
//	CheckFreeText("Contact the account owner", forbidden) // nil
//	CheckFreeText("Contact 12 owners", forbidden)         // error: a digit
func CheckFreeText(s string, forbidden Forbidden) error {
	switch {
	case strings.TrimSpace(s) == "":
		return errors.New("free text is empty")
	case utf8.RuneCountInString(s) > MaxFreeText:
		return fmt.Errorf("free text is over %d characters", MaxFreeText)
	}
	for _, r := range s {
		switch {
		case unicode.IsNumber(r):
			return errors.New("free text holds a number")
		case r == '%' || unicode.Is(unicode.Sc, r):
			return errors.New("free text holds a percent or currency sign")
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Co, r):
			return errors.New("free text holds a control or hidden character")
		case strings.ContainsRune("<>{}[]`\\|@#", r):
			return errors.New("free text holds markup")
		}
	}
	if strings.Contains(s, "://") || strings.Contains(strings.ToLower(s), "www.") {
		return errors.New("free text holds a link")
	}
	// every fault at once, so a model that mends one is not told the next only on its last try
	var repeated, numbers []string
	for _, t := range Tokens(s) {
		switch _, seen := forbidden[t]; {
		case numberWords[t]:
			if !slices.Contains(numbers, t) {
				numbers = append(numbers, t)
			}
		case seen && !slices.Contains(repeated, t):
			repeated = append(repeated, t)
		}
	}
	switch {
	case len(numbers) > 0 && len(repeated) > 0:
		return fmt.Errorf("free text holds a number word %q and repeats something from the data: %q; write it with other words", numbers, repeated)
	case len(numbers) > 0:
		return fmt.Errorf("free text holds a number word %q; write it with other words", numbers)
	case len(repeated) > 0:
		return fmt.Errorf("free text repeats something from the data: %q; write it with other words", repeated)
	}
	return nil
}
