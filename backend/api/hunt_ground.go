package api

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/helixdb/helix-foundry/backend/findings"
)

// draftHeldBytes bounds the values a refusal names, which reach the model's second call.
const draftHeldBytes = 400

// groundCondition is a condition of a typed query, as far as grounding reads it.
type groundCondition struct {
	Prop  string          `json:"prop"`
	Op    string          `json:"op"`
	Value json.RawMessage `json:"value"`
}

// groundCriteria refuses an ordering the path or its type doesn't hold, and a text condition whose value the data does not hold, for a property whose whole set of
// values was read: `=` and `!=` take one of them, `contains` a part of one and `starts_with` the start of one (the
// engine compares text exactly, capitals included). A value the model made up finds nothing, or something the person
// did not mean, and the dry run would only show a count. A property whose values were not all read (the most common
// were) is not checked: the data may hold more than was shown.
func groundCriteria(c findings.Criteria, schema findings.Schema, values draftValues) error {
	check := func(cr findings.Criterion) error {
		for _, raw := range cr.Any {
			var q struct {
				Start struct {
					Type  string
					Where []groundCondition
				}
				Steps []struct {
					To    string
					Where []groundCondition
				}
				Return struct {
					Rows struct {
						OrderBy struct {
							At   uint
							Prop string
						} `json:"order_by"`
					}
				}
			}
			if json.Unmarshal(raw, &q) != nil {
				continue // Check has read it already
			}
			// Check holds an ordering only to the date column of an anchor or a success: the engine refuses one at a
			// position the path doesn't reach, or on a property its type doesn't have.
			order := q.Return.Rows.OrderBy
			if int(order.At) > len(q.Steps) {
				return fmt.Errorf("criterion %q: it orders by position %d, but its path has positions 0 to %d", cr.Name, order.At, len(q.Steps))
			}
			at := q.Start.Type
			if order.At > 0 {
				at = q.Steps[order.At-1].To
			}
			if _, ok := schema.Types[at].Props[order.Prop]; !ok && order.Prop != "name" {
				return fmt.Errorf("criterion %q: it orders by %s.%s, and %s has no such property", cr.Name, at, order.Prop, at)
			}
			for _, w := range q.Start.Where {
				if err := groundOne(cr.Name, q.Start.Type, w, schema, values); err != nil {
					return err
				}
			}
			for _, st := range q.Steps {
				for _, w := range st.Where {
					if err := groundOne(cr.Name, st.To, w, schema, values); err != nil {
						return err
					}
				}
			}
		}
		return nil
	}
	for _, m := range c.Match {
		if err := check(m); err != nil {
			return err
		}
	}
	for _, a := range c.Alts {
		var anchor findings.Criterion
		switch a := a.Anchor.(type) {
		case findings.Decided:
			anchor = a.Criterion
		case findings.Known:
			anchor = a.Criterion
		}
		for _, cr := range append(append([]findings.Criterion{anchor}, a.Absent...), successOf(a)...) {
			if err := check(cr); err != nil {
				return err
			}
		}
	}
	return nil
}

func successOf(a findings.Alternative) []findings.Criterion {
	if a.Success == nil {
		return nil
	}
	return []findings.Criterion{a.Success.Criterion}
}

func groundOne(criterion, typ string, w groundCondition, schema findings.Schema, values draftValues) error {
	set, ok := values[typ][w.Prop]
	if !ok || !set.Complete || schema.Types[typ].Props[w.Prop] != findings.PropText {
		return nil
	}
	var v string
	if json.Unmarshal(w.Value, &v) != nil {
		return nil // a number or a bool is no spelling
	}
	var held bool
	var what string
	switch w.Op {
	case "=", "!=":
		held, what = slices.Contains(set.Values, v), "is not a value"
	case "contains":
		held, what = slices.ContainsFunc(set.Values, func(h string) bool { return strings.Contains(h, v) }), "is part of no value"
	case "starts_with":
		held, what = slices.ContainsFunc(set.Values, func(h string) bool { return strings.HasPrefix(h, v) }), "starts no value"
	default:
		return nil
	}
	if held {
		return nil
	}
	var list []string
	size := 0
	for _, h := range set.Values {
		quoted := strconv.Quote(h)
		if size += len(quoted) + 2; size > draftHeldBytes {
			break
		}
		list = append(list, quoted)
	}
	return fmt.Errorf("criterion %q: %q %s of %s.%s in the data, which holds only %s; use the data's own spelling", criterion, v, what, typ, w.Prop, strings.Join(list, ", "))
}
