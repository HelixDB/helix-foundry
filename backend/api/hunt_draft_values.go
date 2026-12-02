package api

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/helixdb/helix-foundry/backend/findings"
)

// maxValueList bounds the spellings one condition lists.
const maxValueList = 40

// expandValueLists writes each condition that lists values ("values": every spelling the data holds of what the person
// said) as the fewest queries that find exactly those values, so a category the data spells ten ways is no longer
// limited to what four alternatives can say one spelling at a time. A criterion that would need more queries than a
// criterion may hold is refused with the count, for the model to say it with fewer.
func (h *draftAnswer) expandValueLists(w draftWorld) error {
	var failure error
	h.criteria(func(_ string, c *draftCriterion) {
		if failure != nil {
			return
		}
		var out []draftQuery
		for _, q := range c.Any {
			qs, err := q.expandLists(w)
			if err != nil {
				failure = fmt.Errorf("criterion %q: %w", c.Name, err)
				return
			}
			out = append(out, qs...)
		}
		if out = dedupe(out); len(out) > findings.MaxAnyBranches {
			failure = fmt.Errorf("criterion %q needs %d queries for the values it lists, at most %d: list fewer values, or leave out a place they are listed twice", c.Name, len(out), findings.MaxAnyBranches)
			return
		}
		c.Any = out
	})
	return failure
}

// expandLists is the queries q stands for: one for each way of choosing a branch of every list it holds.
func (q draftQuery) expandLists(w draftWorld) ([]draftQuery, error) {
	type place struct {
		step, at int // step -1 for the start
		typ      string
	}
	var places []place
	for i, c := range q.Start.Where {
		if c.Values != nil {
			places = append(places, place{-1, i, q.Start.Type})
		}
	}
	for s, st := range q.Steps {
		for i, c := range st.Where {
			if c.Values != nil {
				places = append(places, place{s, i, st.To})
			}
		}
	}
	out := []draftQuery{q.clone()}
	for _, p := range places {
		cond := q.Start.Where
		if p.step >= 0 {
			cond = q.Steps[p.step].Where
		}
		c := cond[p.at]
		branches, err := c.listBranches(w, p.typ)
		if err != nil {
			return nil, err
		}
		var next []draftQuery
		for _, base := range out {
			for _, b := range branches {
				n := base.clone()
				where := &n.Start.Where
				if p.step >= 0 {
					where = &n.Steps[p.step].Where
				}
				(*where)[p.at] = b
				next = append(next, n)
			}
		}
		if len(next) > 4*findings.MaxAnyBranches {
			return nil, fmt.Errorf("the lists of values multiply to %d queries: list fewer values", len(next))
		}
		out = next
	}
	return out, nil
}

func (q draftQuery) clone() draftQuery {
	raw, _ := json.Marshal(q)
	var out draftQuery
	_ = json.Unmarshal(raw, &out)
	return out
}

// listBranches are the conditions that together find the values c lists of a text property: the fewest, each a
// `contains` of a fragment that no SHOWN value the person did not list holds, or an exact value. Over only the commonest
// values (a partial set) a fragment is checked against what is shown, so it may match values that are not (warnFragments).
func (c draftCondition) listBranches(w draftWorld, typ string) ([]draftCondition, error) {
	switch {
	case w.schema.Types[typ].Props[c.Prop] != findings.PropText:
		return nil, fmt.Errorf("%q is not a text property of %s: a list of values is for text", c.Prop, typ)
	case c.Op != "=" || c.Value != nil:
		return nil, fmt.Errorf("a list of values of %q is written with \"=\" and no \"value\"", c.Prop)
	case len(c.Values) == 0 || len(c.Values) > maxValueList:
		return nil, fmt.Errorf("a list of values of %q holds 1 to %d values, not %d", c.Prop, maxValueList, len(c.Values))
	}
	var wanted []string
	for _, raw := range c.Values {
		var v string
		if json.Unmarshal(raw, &v) != nil {
			return nil, fmt.Errorf("the values of %q are text: write each as a listed value, exactly", c.Prop)
		}
		if !slices.Contains(wanted, v) {
			wanted = append(wanted, v)
		}
	}
	set := w.values[typ][c.Prop]
	exact := func(v string) draftCondition {
		return draftCondition{Prop: c.Prop, Op: "=", Value: jsonOfValue(v)}
	}
	if len(set.Values) == 0 {
		out := make([]draftCondition, len(wanted))
		for i, v := range wanted {
			out[i] = exact(v)
		}
		return out, nil
	}
	// a value that is not among those shown finds nothing when they are all of them, and is kept when they are only the
	// commonest; if none is held the first stays, for the grounding to refuse with the values held
	var held, unseen []string
	for _, v := range wanted {
		switch {
		case slices.Contains(set.Values, v):
			held = append(held, v)
		case !set.Complete:
			unseen = append(unseen, v)
		}
	}
	if len(held)+len(unseen) == 0 {
		return []draftCondition{exact(wanted[0])}, nil
	}
	var others []string // the held values the person did not list: no fragment may find one
	for _, u := range set.Values {
		if !slices.Contains(held, u) {
			others = append(others, strings.ToLower(u))
		}
	}
	safe := func(f string) bool {
		return !slices.ContainsFunc(others, func(u string) bool { return strings.Contains(u, strings.ToLower(f)) })
	}
	// fragments of at least three letters of a listed value that no other value holds
	var fragments []string
	for _, v := range held {
		for i := range len(v) {
			for j := i + 3; j <= len(v); j++ {
				if f := v[i:j]; strings.ToValidUTF8(f, "") == f && safe(f) && !slices.Contains(fragments, f) {
					fragments = append(fragments, f)
				}
			}
		}
	}
	slices.Sort(fragments)
	var out []draftCondition
	left := slices.Clone(held)
	for len(left) > 0 {
		best, bestCover := "", 0
		for _, f := range fragments {
			n := 0
			for _, v := range left {
				if strings.Contains(v, f) {
					n++
				}
			}
			if n > bestCover || (n == bestCover && n > 0 && len(f) > len(best)) {
				best, bestCover = f, n
			}
		}
		if bestCover < 2 { // a fragment that finds one value is no better than the value
			for _, v := range left {
				out = append(out, exact(v))
			}
			break
		}
		out = append(out, draftCondition{Prop: c.Prop, Op: "contains", Value: jsonOfValue(best)})
		left = slices.DeleteFunc(left, func(v string) bool { return strings.Contains(v, best) })
	}
	for _, v := range unseen {
		out = append(out, exact(v))
	}
	return out, nil
}

// warnFragments tells the person of each fragment condition (`contains`, `starts_with`) over a category whose values
// were only partly shown or not shown at all, however it was written: the data's check read the values shown (none, for
// a category without any), so values that are not shown may match it too.
func (h *draftAnswer) warnFragments(w draftWorld) {
	said := map[string]bool{}
	h.criteria(func(_ string, c *draftCriterion) {
		for i := range c.Any {
			c.Any[i].conditions(func(typ string, cond *draftCondition) {
				set := w.values[typ][cond.Prop]
				var f string
				if (cond.Op != "contains" && cond.Op != "starts_with") || set.Complete || json.Unmarshal(cond.Value, &f) != nil {
					return
				}
				note := fmt.Sprintf("criterion %q: %s %s %q was checked only against the commonest values of %s, so values that are not shown may match it too",
					c.Name, cond.Prop, strings.ReplaceAll(cond.Op, "_", " "), f, cond.Prop)
				if !said[note] {
					said[note] = true
					h.notes = append(h.notes, note)
				}
			})
		}
	})
}
