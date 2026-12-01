package api

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/helixdb/helix-foundry/backend/findings"
)

// What a draft's model proposes, code reads against the ontology, the data's values and the person's own words before
// the hunt compiles: it derives what the words and the data settle (the record a property was kept in as it was, the
// spelling of a value, the period of an act), drops what can never match, and refuses a number or a period the words
// do not carry or a hunt that leaves one out. The model chooses the hunt's shape; it is not asked to remember these.

// draftWorld is what a draft is read against: the ontology, what its data holds, and the person's words.
type draftWorld struct {
	schema findings.Schema
	values draftValues
	links  []draftLink
	goal   string
	// close looks up the spellings of a category, when a model is to say which values name the same (nil: none)
	close closeValues
}

// criteria calls visit for each criterion of the hunt, which may change it.
func (h *draftAnswer) criteria(visit func(role string, c *draftCriterion)) {
	for i := range h.Match {
		visit("match", &h.Match[i])
	}
	for i := range h.Alternatives {
		a := &h.Alternatives[i]
		for kind, c := range a.Anchor {
			visit("anchor", &c)
			a.Anchor[kind] = c
		}
		for j := range a.Absent {
			visit("absent", &a.Absent[j])
		}
		if a.Success != nil {
			visit("success", a.Success)
		}
	}
}

// conditions calls visit for each condition of the query with the type at its place.
func (q *draftQuery) conditions(visit func(typ string, w *draftCondition)) {
	for i := range q.Start.Where {
		visit(q.Start.Type, &q.Start.Where[i])
	}
	for i := range q.Steps {
		for j := range q.Steps[i].Where {
			visit(q.Steps[i].To, &q.Steps[i].Where[j])
		}
	}
}

// derive reads the hunt against the world, in an order each step relies on: a property kept as it was (moved from the
// decision to the match, then read from each record that keeps it), then the
// spellings, then the branches that can't match, then the periods and numbers of the words.
func (h *draftAnswer) derive(w draftWorld) error {
	h.fixDirections(w)
	if err := h.readMovingDays(w); err != nil {
		return err
	}
	h.fixDatePositions(w)
	h.closeCategories(w)
	if err := h.expandValueLists(w); err != nil {
		return err
	}
	h.hoistTwins(w)
	h.readTwins(w)
	h.dropListBranches(w)
	h.fixSpellings(w)
	h.dropDeadBranches(w)
	h.expandSpellings(w)
	h.expandCurrencies(w)
	if err := h.bindPeriods(w); err != nil {
		return err
	}
	h.dropLinkedTwins(w)
	h.warnFragments(w)
	if err := h.checkQueryCount(); err != nil {
		return err
	}
	return h.checkWords(w)
}

// ---- a property kept as it was ----

// twinPrefix says a property is the value of another as it was at some moment: region_at_decision beside region.
func twinPrefix(prop string) string { return prop + "_at_" }

// twinSource is a record that keeps properties of the subject as they were: the subject's own, or a linked type's.
type twinSource struct {
	via, dir, to string
	props        map[string]string // the subject's property -> the property of this source that keeps it
}

// twinSources are where the subject's properties are kept as they were: its own record (when it has any), and the
// types its links reach. A property of the subject with no twin on its own record is not read as it was: the
// linked records only cover the subjects that have one, so a subject without one would drop out.
func twinSources(w draftWorld, subject string) (own twinSource, linked []twinSource) {
	st := w.schema.Types[subject]
	keptBy := func(t findings.SchemaType, only func(string) bool) map[string]string {
		out := map[string]string{}
		for prop, ty := range st.Props {
			if ty != findings.PropText || !only(prop) {
				continue
			}
			var twins []string
			for other := range t.Props {
				if strings.HasPrefix(other, twinPrefix(prop)) && t.Props[other] == ty {
					twins = append(twins, other)
				}
			}
			if len(twins) == 1 { // more than one is a choice the person's words would make
				out[prop] = twins[0]
			}
		}
		return out
	}
	own = twinSource{to: subject, props: keptBy(st, func(string) bool { return true })}
	for _, l := range w.links {
		var src twinSource
		switch subject {
		case l.To:
			src = twinSource{via: l.Name, dir: "in", to: l.From}
		case l.From:
			src = twinSource{via: l.Name, dir: "out", to: l.To}
		default:
			continue
		}
		if src.to == subject {
			continue
		}
		src.props = keptBy(w.schema.Types[src.to], func(p string) bool { _, ok := own.props[p]; return ok })
		if len(src.props) > 0 {
			linked = append(linked, src)
		}
	}
	sort.Slice(linked, func(i, j int) bool { return linked[i].via+linked[i].dir < linked[j].via+linked[j].dir })
	return own, linked
}

// readTwins rewrites the match criteria that test a property of the subject as it is now, where the subject's own
// record keeps it as it was: each such query is asked of that record, and of each linked record that keeps all the
// properties it tests, whichever holds it. Companies that grew or moved since the decision (or never filled the
// current property) would otherwise drop out of a hunt for the ones missed, as the plan warns of a Match on a current
// property. A property the subject keeps no earlier value of (what it is: its kind of business, its name) is read as
// it is, and so is a condition that tests for no value. Criteria that test nothing else than such properties are
// ANDed on one record (a stage and a place the company had at once), which asks fewer queries and says what a person
// means: seed in Europe, not seed somewhere and Europe somewhere else.
func (h *draftAnswer) readTwins(w draftWorld) {
	own, linked := twinSources(w, h.Subject)
	if len(own.props) == 0 {
		return
	}
	order := []string{""}
	for _, l := range linked {
		order = append(order, l.via+" "+l.dir)
	}
	type part struct {
		by   map[string][]draftQuery // by the record that keeps them
		pure bool                    // every query tests only what a record keeps as it was
	}
	parts := make([]part, len(h.Match))
	for i := range h.Match {
		parts[i] = part{by: map[string][]draftQuery{}, pure: true}
		var out []draftQuery
		for _, q := range h.Match[i].Any {
			qs, pure := q.asItWas(h.Subject, own, linked)
			parts[i].pure = parts[i].pure && pure
			for key, kq := range qs {
				parts[i].by[key] = append(parts[i].by[key], kq)
			}
			for _, key := range order {
				out = append(out, qs[key])
			}
		}
		out = slices.DeleteFunc(out, func(q draftQuery) bool { return q.Start.Type == "" })
		h.Match[i].Any = dedupe(out)
	}
	first := -1
	for i := range parts {
		if !parts[i].pure || len(parts[i].by) == 0 {
			continue
		}
		if first < 0 {
			first = i
			continue
		}
		by := map[string][]draftQuery{}
		var merged []draftQuery
		for _, key := range order {
			for _, a := range parts[first].by[key] {
				for _, b := range parts[i].by[key] {
					by[key] = append(by[key], a.and(b))
					merged = append(merged, a.and(b))
				}
			}
		}
		if merged = dedupe(merged); len(merged) == 0 || len(merged) > findings.MaxAnyBranches {
			continue
		}
		h.Match[first].Any, h.Match[i].Any, parts[first].by = merged, nil, by
	}
	h.Match = slices.DeleteFunc(h.Match, func(c draftCriterion) bool { return c.Any == nil })
}

// queryCount is the typed queries of every criterion of the hunt.
func (h *draftAnswer) queryCount() int {
	n := 0
	h.criteria(func(_ string, c *draftCriterion) { n += len(c.Any) })
	return n
}

// and is the query that also holds b's conditions of the same record: b is a test of the start or of the one step.
func (q draftQuery) and(b draftQuery) draftQuery {
	raw, _ := json.Marshal(q)
	var out draftQuery
	_ = json.Unmarshal(raw, &out)
	out.Start.Where = append(out.Start.Where, b.Start.Where...)
	for i := range b.Steps {
		out.Steps[i].Where = append(out.Steps[i].Where, b.Steps[i].Where...)
	}
	return out
}

// asItWas is the queries that read what q tests of the subject from where it was kept as it was, by the record that
// keeps it ("" for the subject's own, else the link and its direction); q itself under "" when it tests nothing kept
// so, or is not a plain test of the subject's own properties. pure says every condition of q was one kept so.
func (q draftQuery) asItWas(subject string, own twinSource, linked []twinSource) (map[string]draftQuery, bool) {
	if q.Start.Type != subject || len(q.Steps) > 0 || q.Date != nil {
		return map[string]draftQuery{"": q}, false
	}
	base := map[string]string{} // the property each own twin holds as it was
	for prop, twin := range own.props {
		base[twin] = prop
	}
	var kept, rest []draftCondition
	for _, c := range q.Start.Where {
		if _, ok := base[c.Prop]; ok { // written on the twin itself: the other records keep it too
			c.Prop = base[c.Prop]
		}
		if _, ok := own.props[c.Prop]; !ok {
			rest = append(rest, c)
		} else if c.Op == "is_null" || c.Op == "not_null" {
			return map[string]draftQuery{"": q}, false
		} else {
			kept = append(kept, c)
		}
	}
	if len(kept) == 0 {
		return map[string]draftQuery{"": q}, false
	}
	rename := func(src twinSource) []draftCondition {
		out := make([]draftCondition, len(kept))
		for i, c := range kept {
			c.Prop = src.props[c.Prop]
			out[i] = c
		}
		return out
	}
	first := draftQuery{}
	first.Start.Type, first.Start.Where = subject, append(slices.Clone(rest), rename(own)...)
	out := map[string]draftQuery{"": first}
	for _, src := range linked {
		if !slices.ContainsFunc(kept, func(c draftCondition) bool { _, ok := src.props[c.Prop]; return !ok }) {
			next := draftQuery{Steps: []draftStep{{Via: src.via, Dir: src.dir, To: src.to, Where: rename(src)}}}
			next.Start.Type, next.Start.Where = subject, slices.Clone(rest)
			out[src.via+" "+src.dir] = next
		}
	}
	return out, len(rest) == 0
}

func dedupe(qs []draftQuery) []draftQuery {
	var out []draftQuery
	seen := map[string]bool{}
	for _, q := range qs {
		raw, _ := json.Marshal(q)
		if !seen[string(raw)] {
			seen[string(raw)] = true
			out = append(out, q)
		}
	}
	return out
}

// ---- spellings and branches that can't match ----

// fixSpellings gives a text value the data's own spelling when the data holds one spelling that differs from it only in
// capitals or in the space around it, for `=` and `!=` against a property whose whole set of values was read.
func (h *draftAnswer) fixSpellings(w draftWorld) {
	h.criteria(func(_ string, c *draftCriterion) {
		for i := range c.Any {
			c.Any[i].conditions(func(typ string, cond *draftCondition) {
				set, ok := w.values[typ][cond.Prop]
				var v string
				if !ok || !set.Complete || (cond.Op != "=" && cond.Op != "!=") || json.Unmarshal(cond.Value, &v) != nil || slices.Contains(set.Values, v) {
					return
				}
				var same []string
				for _, held := range set.Values {
					if strings.EqualFold(strings.TrimSpace(held), strings.TrimSpace(v)) {
						same = append(same, held)
					}
				}
				if len(same) == 1 {
					cond.Value, _ = json.Marshal(same[0])
				}
			})
		}
	})
}

// expandSpellings adds to a criterion a branch for each spelling the data holds that differs from a text condition's
// value only in capitals (`contains infra` finds "infrastructure" and not "Infra": the engine compares text exactly),
// for a property whose whole set of values was read. A criterion that would then have more branches than a criterion
// may is left as the model wrote it.
func (h *draftAnswer) expandSpellings(w draftWorld) {
	h.criteria(func(_ string, c *draftCriterion) {
		out := slices.Clone(c.Any)
		for _, q := range c.Any {
			var variants []draftQuery
			q.conditions(func(typ string, cond *draftCondition) {
				set, ok := w.values[typ][cond.Prop]
				var v string
				if !ok || !set.Complete || len(variants) > 0 || w.schema.Types[typ].Props[cond.Prop] != findings.PropText || json.Unmarshal(cond.Value, &v) != nil {
					return
				}
				for _, held := range set.Values {
					var same bool
					switch cond.Op {
					case "=":
						same = strings.EqualFold(held, v) && held != v
					case "contains":
						same = strings.Contains(strings.ToLower(held), strings.ToLower(v)) && !strings.Contains(held, v)
					case "starts_with":
						same = strings.HasPrefix(strings.ToLower(held), strings.ToLower(v)) && !strings.HasPrefix(held, v)
					}
					if same {
						variants = append(variants, q.withCondition(typ, cond.Prop, cond.Op, v, held))
					}
				}
			})
			out = dedupe(append(out, variants...))
			if len(out) > findings.MaxAnyBranches {
				return
			}
		}
		c.Any = out
	})
}

// withCondition is q with the condition of prop (op, value) turned into prop = spelling.
func (q draftQuery) withCondition(typ, prop, op, value, spelling string) draftQuery {
	raw, _ := json.Marshal(q)
	var out draftQuery
	_ = json.Unmarshal(raw, &out)
	done := false
	out.conditions(func(t string, c *draftCondition) {
		var v string
		if !done && t == typ && c.Prop == prop && c.Op == op && json.Unmarshal(c.Value, &v) == nil && v == value {
			c.Op, c.Value, done = "=", jsonOfValue(spelling), true
		}
	})
	return out
}

func jsonOfValue(v any) json.RawMessage {
	raw, _ := json.Marshal(v)
	return raw
}

// listSeparators are what a property's values hold when each is several values written together ("a; b").
const listSeparators = ";|"

// isList says the data's own values for a property hold lists: some value of it is several written together.
func isList(set valueSet) bool {
	return slices.ContainsFunc(set.Values, func(v string) bool { return strings.ContainsAny(v, listSeparators) })
}

// dropListBranches takes out of a criterion the queries that test a property whose values are lists (the data holds
// "a; b" in it) for a value that another query of the criterion tests of a single-valued property of the same type:
// a list says what the subject touches, and describes it more loosely than the property that holds one value.
// Which properties are lists is read from the data's values, never from a name.
func (h *draftAnswer) dropListBranches(w draftWorld) {
	same := func(a, b string) bool {
		a, b = strings.ToLower(strings.TrimSpace(a)), strings.ToLower(strings.TrimSpace(b))
		return min(len(a), len(b)) >= 3 && (strings.Contains(a, b) || strings.Contains(b, a))
	}
	h.criteria(func(_ string, c *draftCriterion) {
		var kept []draftQuery
		for _, q := range c.Any {
			list := false
			q.conditions(func(typ string, cond *draftCondition) {
				var v string
				if !isList(w.values[typ][cond.Prop]) || w.schema.Types[typ].Props[cond.Prop] != findings.PropText || json.Unmarshal(cond.Value, &v) != nil {
					return
				}
				for _, o := range c.Any {
					o.conditions(func(t string, oc *draftCondition) {
						var ov string
						if t == typ && oc.Prop != cond.Prop && w.schema.Types[typ].Props[oc.Prop] == findings.PropText && !isList(w.values[t][oc.Prop]) &&
							json.Unmarshal(oc.Value, &ov) == nil && same(v, ov) {
							list = true
						}
					})
				}
			})
			if !list {
				kept = append(kept, q)
			}
		}
		if len(kept) > 0 {
			c.Any = kept
		}
	})
}

// expandCurrencies asks a floor on an amount that has a currency beside it (amount, amount_currency) in each currency
// the data holds, unless the person's words name a currency: the amounts are not converted, so a floor in one currency
// leaves out the companies that raised it in another. A criterion that would then have more branches than a
// criterion may is left as the model wrote it.
func (h *draftAnswer) expandCurrencies(w draftWorld) {
	if namesCurrency.MatchString(w.goal) {
		return
	}
	h.criteria(func(_ string, c *draftCriterion) {
		var out []draftQuery
		for _, q := range c.Any {
			out = append(out, q.inEachCurrency(w)...)
		}
		if out = dedupe(out); len(out) <= findings.MaxAnyBranches {
			c.Any = out
		}
	})
}

var namesCurrency = regexp.MustCompile(`(?i)[$€£]|\b(usd|eur|gbp|dollars?|euros?|pounds?|sterling)\b`)

// inEachCurrency is the query once for each currency of the data, when it floors an amount that has a currency beside
// it; the query itself otherwise.
func (q draftQuery) inEachCurrency(w draftWorld) []draftQuery {
	type spot struct {
		typ, prop string
		step      int // -1 for the start
	}
	var found *spot
	check := func(typ string, step int, where []draftCondition) {
		for _, c := range where {
			cur := c.Prop + "_currency"
			if found != nil || (c.Op != ">=" && c.Op != ">") || w.schema.Types[typ].Props[cur] != findings.PropText || !w.values[typ][cur].Complete {
				continue
			}
			found = &spot{typ: typ, prop: cur, step: step}
		}
	}
	check(q.Start.Type, -1, q.Start.Where)
	for i, st := range q.Steps {
		check(st.To, i, st.Where)
	}
	if found == nil {
		return []draftQuery{q}
	}
	var out []draftQuery
	for _, cur := range w.values[found.typ][found.prop].Values {
		raw, _ := json.Marshal(q)
		var next draftQuery
		_ = json.Unmarshal(raw, &next)
		where := &next.Start.Where
		if found.step >= 0 {
			where = &next.Steps[found.step].Where
		}
		*where = slices.DeleteFunc(*where, func(c draftCondition) bool { return c.Prop == found.prop })
		*where = append(*where, draftCondition{Prop: found.prop, Op: "=", Value: jsonOfValue(cur)})
		out = append(out, next)
	}
	return out
}

// dropDeadBranches takes out of each criterion the queries that test a value the data does not hold, where another
// query of the criterion remains: the alternatives are ORed, so a query that can never match changes nothing. A
// criterion whose every query is dead is left whole for the grounding to refuse, with the values the data holds.
func (h *draftAnswer) dropDeadBranches(w draftWorld) {
	h.criteria(func(_ string, c *draftCriterion) {
		var alive []draftQuery
		for _, q := range c.Any {
			dead := false
			q.conditions(func(typ string, cond *draftCondition) {
				set, ok := w.values[typ][cond.Prop]
				var v string
				if ok && set.Complete && cond.Op != "!=" && w.schema.Types[typ].Props[cond.Prop] == findings.PropText && json.Unmarshal(cond.Value, &v) == nil {
					if checked, held := valueHeld(cond.Op, v, set.Values); checked && !held {
						dead = true
					}
				}
			})
			if !dead {
				alive = append(alive, q)
			}
		}
		if len(alive) > 0 {
			c.Any = alive
		}
	})
}

// ---- periods ----

// period is a span of time the person's words name, and where.
type period struct {
	start, end int // byte offsets in the goal
	days       int
}

var (
	wordNumbers = map[string]int{"a": 1, "an": 1, "one": 1, "two": 2, "three": 3, "four": 4, "five": 5, "six": 6, "seven": 7, "eight": 8, "nine": 9,
		"ten": 10, "eleven": 11, "twelve": 12, "eighteen": 18, "twenty": 20, "thirty": 30, "forty": 40, "fifty": 50, "sixty": 60, "ninety": 90}
	unitDays = map[string]int{"day": 1, "week": 7, "month": 30, "year": 365}
	number   = `(\d+|a|an|one|two|three|four|five|six|seven|eight|nine|ten|eleven|twelve|eighteen|twenty|thirty|forty|fifty|sixty|ninety)`
	unit     = `(day|week|month|year)s?`
	// "in the last six months", "past year", "within 90 days", "six months ago"
	periodWords = regexp.MustCompile(`(?i)\b(?:(?:in|within|over|for|during)\s+)?(?:the\s+)?(?:(?:last|past|previous)\s+(?:` + number + `\s+)?` + unit + `|` + number + `[\s-]+` + unit + `\s+ago)\b`)
	periodIn    = regexp.MustCompile(`(?i)\b(?:in|within|over|for|during)\s+(?:the\s+)?` + number + `\s+` + unit + `\b`)
	// a span with a name of its own: "for half a year", "in the last quarter", "past fortnight"
	periodNamed = regexp.MustCompile(`(?i)\b(?:(?:in|within|over|for|during)\s+(?:(?:the|a)\s+)?(?:(?:last|past|previous)\s+)?|(?:last|past|previous)\s+)(half(?:\s+a)?[\s-]+year|quarter|fortnight)\b`)
	namedDays   = map[string]int{"half year": 180, "quarter": 90, "fortnight": 14}
)

// goalPeriods are the periods the person's words name: in the last six months (180 days: a month is 30), within a
// year, 90 days ago.
func goalPeriods(goal string) []period {
	var out []period
	for _, re := range []*regexp.Regexp{periodWords, periodIn} {
		for _, m := range re.FindAllStringSubmatchIndex(goal, -1) {
			p := period{start: m[0], end: m[1]}
			// the count and the unit are the last two groups that matched, in either alternative
			var count, unitWord string
			for g := 1; g*2+1 < len(m); g++ {
				if m[g*2] < 0 {
					continue
				}
				s := strings.ToLower(goal[m[g*2]:m[g*2+1]])
				if _, isUnit := unitDays[strings.TrimSuffix(s, "s")]; isUnit {
					unitWord = strings.TrimSuffix(s, "s")
				} else if count == "" {
					count = s
				}
			}
			n := 1
			if count != "" {
				if v, err := strconv.Atoi(count); err == nil {
					n = v
				} else {
					n = wordNumbers[count]
				}
			}
			if p.days = n * unitDays[unitWord]; p.days <= 0 || slices.ContainsFunc(out, func(o period) bool { return o.start < p.end && p.start < o.end }) {
				continue
			}
			out = append(out, p)
		}
	}
	for _, m := range periodNamed.FindAllStringSubmatchIndex(goal, -1) {
		p := period{start: m[0], end: m[1]}
		name := strings.Join(strings.Fields(strings.NewReplacer("-", " ", " a ", " ").Replace(strings.ToLower(goal[m[2]:m[3]]))), " ")
		if p.days = namedDays[name]; p.days > 0 && !slices.ContainsFunc(out, func(o period) bool { return o.start < p.end && p.start < o.end }) {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].start < out[j].start })
	return out
}

// movingDay is a day counted from today, as the reference engine reads one: today, today-180d, today+30d.
var movingDay = regexp.MustCompile(`^today(?:[+-]\d+d)?$`)

// readMovingDays settles the values of the hunt that are counted from today: a count of days written without its unit
// (today-180) is the days it says, and any other value of a date property that starts as one but is not one the engine reads is refused
// here, in words a repair can use, rather than failing the dry run of a draft that otherwise reads.
func (h *draftAnswer) readMovingDays(w draftWorld) error {
	var failure error
	h.criteria(func(_ string, c *draftCriterion) {
		for i := range c.Any {
			c.Any[i].conditions(func(typ string, cond *draftCondition) {
				var day string
				if pt := w.schema.Types[typ].Props[cond.Prop]; pt != findings.PropDate && pt != findings.PropDateTime {
					return
				}
				if json.Unmarshal(cond.Value, &day) != nil || !strings.HasPrefix(day, "today") || movingDay.MatchString(day) {
					return
				}
				if fixed := day + "d"; movingDay.MatchString(fixed) {
					cond.Value, _ = json.Marshal(fixed)
				} else if failure == nil {
					failure = fmt.Errorf("criterion %q: %q is not a day: write today, today-180d (days back) or today+30d", c.Name, clip(day, 40))
				}
			})
		}
	})
	return failure
}

// relativeDay reads a moving window's value: today-180d is 180.
var relativeDay = regexp.MustCompile(`^today-(\d+)d$`)

// isRecency says a condition tests when an act last happened, the way a never or a period says it: a day that is set,
// or one that is no older than a moving window.
func isRecency(w draftWorld, typ string, c draftCondition) bool {
	if ty := w.schema.Types[typ].Props[c.Prop]; ty != findings.PropDate && ty != findings.PropDateTime {
		return false
	}
	if c.Op == "not_null" {
		return true
	}
	var v string
	return (c.Op == ">=" || c.Op == ">") && json.Unmarshal(c.Value, &v) == nil && relativeDay.MatchString(v)
}

// bindPeriods gives each absence the period of the words it says, and writes its date condition from it: "never
// decided on" is a day that is set, whatever its age; "spoke to in the last six months" a day within 180 days of
// today. A period bounds the act it follows (the nearest the words name before it, else the one after it), and the
// model's own window on an absence is replaced by that, so a "never" the person left unbounded can't be given a window
// and a period can't be given to the wrong act. A criterion names its act by quoting the words that say it ("said");
// an absence that tests when an act happened must.
func (h *draftAnswer) bindPeriods(w draftWorld) error {
	type act struct {
		c        *draftCriterion
		absent   bool
		from, to int
		days     int
	}
	var acts []*act
	var failure error
	h.criteria(func(role string, c *draftCriterion) {
		if failure != nil {
			return
		}
		recency := false
		if role == "absent" {
			for i := range c.Any {
				c.Any[i].conditions(func(typ string, cond *draftCondition) { recency = recency || isRecency(w, typ, *cond) })
			}
		}
		said := strings.TrimSpace(c.Said)
		if said == "" {
			if recency {
				failure = fmt.Errorf("criterion %q tests when something happened: say in \"said\" the words of the goal that name it, exactly as they are written", c.Name)
			}
			return
		}
		at := strings.Index(strings.ToLower(w.goal), strings.ToLower(said))
		if at < 0 && !recency {
			c.Said = "" // words that bound no act (the opposite result a hunt adds, such as "taken up") are no part of the goal
			return
		}
		if at < 0 {
			failure = fmt.Errorf("criterion %q: %q are not words of the goal; copy the words that name it exactly", c.Name, clip(said, 80))
			return
		}
		acts = append(acts, &act{c: c, absent: recency, from: at, to: at + len(said)})
	})
	if failure != nil {
		return failure
	}
	for i, a := range acts {
		for _, b := range acts[i+1:] {
			if a.absent && b.absent && a.from < b.to && b.from < a.to {
				return fmt.Errorf("criteria %q and %q quote the same words: each act is named by its own words, so that a period goes to the one it follows", a.c.Name, b.c.Name)
			}
		}
	}
	for _, p := range goalPeriods(w.goal) {
		var owner *act
		for _, a := range acts {
			if a.from <= p.start && p.end <= a.to {
				owner = a
				break
			}
		}
		if owner == nil { // else the nearest act before it
			for _, a := range acts {
				if a.to <= p.start && (owner == nil || a.to > owner.to) {
					owner = a
				}
			}
		}
		if owner == nil { // else the nearest after it
			for _, a := range acts {
				if a.from >= p.end && (owner == nil || a.from < owner.from) {
					owner = a
				}
			}
		}
		if owner != nil && owner.absent {
			if owner.days != 0 {
				return fmt.Errorf("criterion %q is given two periods by the goal's words: say what each of them bounds in a criterion of its own", owner.c.Name)
			}
			owner.days = p.days
		}
	}
	for _, a := range acts {
		if !a.absent {
			continue
		}
		for i := range a.c.Any {
			a.c.Any[i].conditions(func(typ string, cond *draftCondition) {
				switch {
				case !isRecency(w, typ, *cond):
				case a.days == 0:
					*cond = draftCondition{Prop: cond.Prop, Op: "not_null"}
				default:
					cond.Op = ">="
					cond.Value, _ = json.Marshal(fmt.Sprintf("today-%dd", a.days))
				}
			})
		}
	}
	return nil
}

// ---- numbers and periods the words carry ----

// goalNumber is a number the person's words carry, and whether it is a sum the hunt must test: a figure with a unit
// (5M, 2.5 million, half a million), a currency sign or thousands written with commas, or one of five digits or more.
// A bare number below that (a year, a head count) is only one the hunt may test.
type goalNumber struct {
	value float64
	sum   bool
}

var (
	figure     = `\d+(?:,\d{3})*(?:\.\d+)?`
	scaleWords = `thousand|million|billion`
	// 5M, $10k, 2.5 million, 5000000, 1,000
	goalFigure = regexp.MustCompile(`(?i)([$€£])?\s?(` + figure + `)(?:(k|mm|m|bn|b)\b|\s+(` + scaleWords + `)\b)?`)
	// 5-10 million, 2 to 3 billion: the unit follows the second figure only
	goalRange    = regexp.MustCompile(`(?i)(` + figure + `)\s?(?:-|–|to)\s?(` + figure + `)\s+(` + scaleWords + `)\b`)
	goalWords    = regexp.MustCompile(`[a-z]+`)
	amountMul    = map[string]float64{"k": 1e3, "thousand": 1e3, "m": 1e6, "mm": 1e6, "million": 1e6, "b": 1e9, "bn": 1e9, "billion": 1e9}
	spelledScale = map[string]float64{"thousand": 1e3, "million": 1e6, "billion": 1e9}
	spelledUnit  = map[string]float64{"one": 1, "two": 2, "three": 3, "four": 4, "five": 5, "six": 6, "seven": 7, "eight": 8, "nine": 9, "ten": 10,
		"eleven": 11, "twelve": 12, "thirteen": 13, "fourteen": 14, "fifteen": 15, "sixteen": 16, "seventeen": 17, "eighteen": 18, "nineteen": 19,
		"twenty": 20, "thirty": 30, "forty": 40, "fifty": 50, "sixty": 60, "seventy": 70, "eighty": 80, "ninety": 90}
)

func parseFigure(s string) (float64, bool) {
	n, err := strconv.ParseFloat(strings.ReplaceAll(s, ",", ""), 64)
	return n, err == nil
}

// goalNumbers are the numbers the person's words carry, in digits or spelled out (five million, a hundred thousand,
// two and a half million, half a million).
func goalNumbers(goal string) []goalNumber {
	var out []goalNumber
	for _, m := range goalRange.FindAllStringSubmatch(goal, -1) {
		mul := amountMul[strings.ToLower(m[3])]
		for _, f := range m[1:3] {
			if n, ok := parseFigure(f); ok {
				out = append(out, goalNumber{n * mul, true})
			}
		}
	}
	for _, m := range goalFigure.FindAllStringSubmatch(goalRange.ReplaceAllString(goal, " "), -1) {
		n, ok := parseFigure(m[2])
		if !ok {
			continue
		}
		unit := strings.ToLower(m[3] + m[4])
		out = append(out, goalNumber{n * max(amountMul[unit], 1), unit != "" || m[1] != "" || strings.Contains(m[2], ",") || n >= 1e5 && !strings.Contains(m[2], ".")})
	}
	words := goalWords.FindAllString(strings.ToLower(goal), -1)
	at := func(i int) string {
		if i < len(words) {
			return words[i]
		}
		return ""
	}
	for i := 0; i < len(words); i++ {
		if words[i] == "half" && at(i+1) == "a" && spelledScale[at(i+2)] > 0 {
			out = append(out, goalNumber{spelledScale[at(i+2)] / 2, true})
			i += 2
			continue
		}
		// a run of number words closed by a scale: "two and a half million", "a hundred thousand", "two million five hundred thousand"
		var total, current float64
		j, seen, scaled := i, false, false
	run:
		for ; j < len(words); j++ {
			w := words[j]
			switch n, isUnit := spelledUnit[w]; {
			case isUnit:
				current, seen = current+n, true
			case w == "hundred":
				current, seen = max(current, 1)*100, true
			case spelledScale[w] > 0 && seen:
				total, current, scaled = total+current*spelledScale[w], 0, true
			case (w == "a" || w == "an") && !seen && (at(j+1) == "hundred" || spelledScale[at(j+1)] > 0):
				current, seen = 1, true
			case w == "and" && seen && (spelledUnit[at(j+1)] > 0 || at(j+1) == "hundred" || at(j+1) == "a" && at(j+2) == "half"):
			case w == "a" && seen && at(j+1) == "half":
				current, j = current+0.5, j+1
			default:
				break run
			}
		}
		if scaled {
			out = append(out, goalNumber{total + current, true})
		}
		i = max(i, j-1)
	}
	return out
}

// checkWords refuses a hunt that tests a number of 1,000 or more or a moving window the person's words don't carry
// (a sum, a year and a head count are all numbers they may give), or leaves a sum or a period that they carry untested:
// the criteria are said to hold everything the person said and no more.
func (h *draftAnswer) checkWords(w draftWorld) error {
	var sums, windows []float64
	h.criteria(func(_ string, c *draftCriterion) {
		for i := range c.Any {
			c.Any[i].conditions(func(_ string, cond *draftCondition) {
				var n float64
				var s string
				switch {
				case json.Unmarshal(cond.Value, &n) == nil && n >= 1000:
					sums = append(sums, n)
				case json.Unmarshal(cond.Value, &s) == nil && relativeDay.MatchString(s):
					d, _ := strconv.Atoi(relativeDay.FindStringSubmatch(s)[1])
					windows = append(windows, float64(d))
				}
			})
		}
	})
	near := func(a, b float64) bool { return math.Abs(a-b) <= math.Max(3, math.Abs(b)/20) }
	same := func(a, b float64) bool { return math.Abs(a-b) < 1e-6*math.Max(1, b) }
	meant := goalNumbers(w.goal)
	for _, n := range sums {
		if !slices.ContainsFunc(meant, func(m goalNumber) bool { return same(n, m.value) }) {
			return fmt.Errorf("the hunt tests %s, which is no number of the goal: write only the numbers the person gave", strconv.FormatFloat(n, 'f', -1, 64))
		}
	}
	for _, m := range meant {
		if m.sum && !slices.ContainsFunc(sums, func(n float64) bool { return same(n, m.value) }) {
			return fmt.Errorf("the goal names %s but no condition of the hunt tests it", strconv.FormatFloat(m.value, 'f', -1, 64))
		}
	}
	periods := goalPeriods(w.goal)
	for _, n := range windows {
		if !slices.ContainsFunc(periods, func(p period) bool { return near(n, float64(p.days)) }) {
			return fmt.Errorf("the hunt has a window of %d days, which is no period of the goal: write only the periods the person gave", int(n))
		}
	}
	for _, p := range periods {
		if !slices.ContainsFunc(windows, func(n float64) bool { return near(n, float64(p.days)) }) {
			return fmt.Errorf("the goal says %q but no condition of the hunt tests it: a period bounds the date of the act it follows", w.goal[p.start:p.end])
		}
	}
	return nil
}

// emptyWarnings says of each criterion of a draft that finds no record in the data now (an absence that finds none
// holds of everyone, and an unfilled or unread one says nothing yet): the hunt is still the person's to confirm, and a success
// that reads zero shows the data caveat. It is no refusal: the same fact may only be recorded later, or the dry read
// is all there is to tell.
func emptyWarnings(c findings.Criteria, counts []huntCount) []string {
	absences := map[string]bool{}
	for _, a := range c.Alts {
		for _, ab := range a.Absent {
			absences[ab.Name] = true
		}
	}
	var out []string
	for _, hc := range counts {
		if hc.count == 0 && !hc.unfilled && !hc.unread && !absences[hc.name] {
			out = append(out, fmt.Sprintf("criterion %q finds no record in the data yet", hc.name))
		}
	}
	return out
}

// fixDirections gives each step the direction its link has between the two types it joins: a link goes one way between
// two different types, so the types the model named settle it, and a step written the other way would walk the link
// backwards. A step whose link does not join those types, or a link from a type to itself, is left as written.
func (h *draftAnswer) fixDirections(w draftWorld) {
	h.criteria(func(_ string, c *draftCriterion) {
		for i := range c.Any {
			q := &c.Any[i]
			from := q.Start.Type
			for s := range q.Steps {
				st := &q.Steps[s]
				for _, l := range w.links {
					switch {
					case l.Name != st.Via || l.From == l.To:
					case l.From == from && l.To == st.To:
						st.Dir = "out"
					case l.To == from && l.From == st.To:
						st.Dir = "in"
					}
				}
				from = st.To
			}
		}
	})
}

// fixDatePositions points a query's date at the deepest record of its path that has the date property it names, when it
// says a position the path does not reach or a record without the property: the property says which record dates the row.
func (h *draftAnswer) fixDatePositions(w draftWorld) {
	h.criteria(func(role string, c *draftCriterion) {
		for i := range c.Any {
			q := &c.Any[i]
			if q.Date == nil {
				continue
			}
			types := q.types()
			isDate := func(at int) bool {
				ty := w.schema.Types[types[at]].Props[q.Date.Prop]
				return ty == findings.PropDate || ty == findings.PropDateTime
			}
			if int(q.Date.At) < len(types) && isDate(int(q.Date.At)) {
				continue
			}
			for at := len(types) - 1; at >= 0; at-- {
				if isDate(at) {
					q.Date.At = uint(at)
					break
				}
			}
		}
	})
}

// checkQueryCount refuses a hunt that, once its spellings, currencies and records are written out, holds more queries
// than a hunt may, in words that say what grew: the model wrote fewer.
func (h *draftAnswer) checkQueryCount() error {
	if n := h.queryCount(); n > findings.MaxCriteriaQueries {
		return fmt.Errorf("the hunt holds %d queries once each spelling, currency and record that keeps a fact is asked; at most %d: write fewer branches, or fewer alternatives that repeat what comes after", n, findings.MaxCriteriaQueries)
	}
	return nil
}

// dropLinkedTwins takes out of the match the queries that read a property the subject keeps as it was from a linked
// record, where the subject's own record is asked too, when the hunt holds more queries than a hunt may, or a match
// criterion more than a criterion may (each spelling asked of each record): the linked
// records are the ones the budget gives up, and the person is told.
func (h *draftAnswer) dropLinkedTwins(w draftWorld) {
	if h.queryCount() <= findings.MaxCriteriaQueries && !slices.ContainsFunc(h.Match, func(c draftCriterion) bool { return len(c.Any) > findings.MaxAnyBranches }) {
		return
	}
	own, linked := twinSources(w, h.Subject)
	if len(own.props) == 0 {
		return
	}
	dropped := false
	for i := range h.Match {
		var kept []draftQuery
		for _, q := range h.Match[i].Any {
			src, ok := q.twinStep(h.Subject, linked)
			if ok && len(q.Steps) == 1 && !slices.ContainsFunc(q.Steps[0].Where, func(c draftCondition) bool { _, twin := src.subjectProp(c.Prop); return !twin }) {
				continue
			}
			kept = append(kept, q)
		}
		if len(kept) > 0 && len(kept) < len(h.Match[i].Any) {
			h.Match[i].Any, dropped = kept, true
		}
	}
	if dropped {
		h.notes = append(h.notes, "what the company was when first seen is read from its own record only: asking each deal too would have made the hunt longer than it may be")
	}
}
