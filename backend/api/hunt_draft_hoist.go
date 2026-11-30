package api

import (
	"encoding/json"
	"slices"
	"sort"
	"strconv"

	"github.com/helixdb/helix-foundry/backend/findings"
)

// hoisted is one test of a subject's property as it was, read off the record of a decision: the subject's own property
// (stage) and the value it is tested to equal.
type hoisted struct {
	Prop  string
	Value json.RawMessage
}

// hoistTwins moves what an anchor says of the subject as it was when a record of it was made (the stage or place a
// deal was decided at) into the match, where it is read from every record that keeps it. "Companies at Series A that we
// passed on" describes the company, and a company that was at Series A on one deal and passed on at seed on another is
// still one; tying the stage to the deal that was passed on leaves it out. It moves only when every anchor query of
// every alternative carries the same tests (a hunt whose branches differ in them says which branch the words bind), and
// drops a test the match already makes of the same property.
func (h *draftAnswer) hoistTwins(w draftWorld) {
	own, linked := twinSources(w, h.Subject)
	if len(own.props) == 0 || len(linked) == 0 || len(h.Alternatives) == 0 {
		return
	}
	type plan struct {
		kind string
		at   int // the alternative
		q    int // the anchor's query
		sets []hoisted
	}
	var plans []plan
	for i, a := range h.Alternatives {
		for kind, c := range a.Anchor {
			for j, q := range c.Any {
				taken := q.twinTests(h.Subject, linked)
				if len(taken) == 0 {
					return
				}
				plans = append(plans, plan{kind, i, j, taken})
			}
		}
	}
	if len(plans) == 0 {
		return
	}
	tested := map[string]bool{} // the subject's properties the match already tests
	for _, m := range h.Match {
		for _, q := range m.Any {
			for _, c := range q.Start.Where {
				for prop, twin := range own.props {
					if c.Prop == prop || c.Prop == twin {
						tested[prop] = true
					}
				}
			}
		}
	}
	// one query of the match for each distinct set of tests the anchors make together, the same in every alternative
	var sets [][]hoisted
	perAlt := map[int][]string{}
	seen := map[string]bool{}
	for _, p := range plans {
		var fresh []hoisted
		for _, t := range p.sets {
			if !tested[t.Prop] {
				fresh = append(fresh, t)
			}
		}
		raw, _ := json.Marshal(fresh)
		if len(fresh) > 0 && !slices.Contains(perAlt[p.at], string(raw)) {
			perAlt[p.at] = append(perAlt[p.at], string(raw))
		}
		if len(fresh) > 0 && !seen[string(raw)] {
			seen[string(raw)] = true
			sets = append(sets, fresh)
		}
	}
	for i := range h.Alternatives {
		sort.Strings(perAlt[i])
		if !slices.Equal(perAlt[i], perAlt[0]) {
			return
		}
	}
	if len(sets) > findings.MaxAnyBranches || (len(sets) > 0 && len(h.Match) >= findings.MaxMatch) {
		return
	}
	for _, p := range plans {
		a := h.Alternatives[p.at]
		c := a.Anchor[p.kind]
		c.Any = slices.Clone(c.Any)
		c.Any[p.q] = c.Any[p.q].withoutTwinTests(linked)
		a.Anchor[p.kind] = c
	}
	if len(sets) == 0 {
		return
	}
	crit := draftCriterion{Name: h.freeName("subject_as_it_was")}
	for _, set := range sets {
		var q draftQuery
		q.Start.Type = h.Subject
		for _, t := range set {
			q.Start.Where = append(q.Start.Where, draftCondition{Prop: t.Prop, Op: "=", Value: t.Value})
		}
		crit.Any = append(crit.Any, q)
	}
	h.Match = append(h.Match, crit)
}

// twinTests are the equalities that q's first step makes of a property the record it reaches keeps as it was, by the
// subject's property.
func (q draftQuery) twinTests(subject string, linked []twinSource) []hoisted {
	src, ok := q.twinStep(subject, linked)
	if !ok {
		return nil
	}
	var out []hoisted
	for _, c := range q.Steps[0].Where {
		if prop, ok := src.subjectProp(c.Prop); ok && c.Op == "=" && c.Value != nil {
			out = append(out, hoisted{Prop: prop, Value: c.Value})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Prop < out[j].Prop })
	return out
}

// withoutTwinTests is q without the tests twinTests reads.
func (q draftQuery) withoutTwinTests(linked []twinSource) draftQuery {
	src, ok := q.twinStep(q.Start.Type, linked)
	if !ok {
		return q
	}
	raw, _ := json.Marshal(q)
	var out draftQuery
	_ = json.Unmarshal(raw, &out)
	out.Steps[0].Where = slices.DeleteFunc(out.Steps[0].Where, func(c draftCondition) bool {
		_, ok := src.subjectProp(c.Prop)
		return ok && c.Op == "=" && c.Value != nil
	})
	return out
}

// twinStep is the linked source that q's first step reaches from the subject.
func (q draftQuery) twinStep(subject string, linked []twinSource) (twinSource, bool) {
	if q.Start.Type != subject || len(q.Steps) == 0 {
		return twinSource{}, false
	}
	i := slices.IndexFunc(linked, func(l twinSource) bool {
		return l.via == q.Steps[0].Via && l.dir == q.Steps[0].Dir && l.to == q.Steps[0].To
	})
	if i < 0 {
		return twinSource{}, false
	}
	return linked[i], true
}

// subjectProp is the property of the subject that the source's property keeps as it was.
func (s twinSource) subjectProp(prop string) (string, bool) {
	for p, t := range s.props {
		if t == prop {
			return p, true
		}
	}
	return "", false
}

// freeName is base, or base with a number, when no criterion of the hunt has it.
func (h *draftAnswer) freeName(base string) string {
	used := map[string]bool{}
	h.criteria(func(_ string, c *draftCriterion) { used[c.Name] = true })
	name := base
	for n := 2; used[name]; n++ {
		name = base + "_" + strconv.Itoa(n)
	}
	return name
}
