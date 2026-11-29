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

// groundCriteria refuses a text condition whose value the data does not hold, for a property whose whole set of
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
			}
			if json.Unmarshal(raw, &q) != nil {
				continue // Check has read it already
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
	checked, held := valueHeld(w.Op, v, set.Values)
	if !checked || held {
		return nil
	}
	what := map[string]string{"=": "is not a value", "!=": "is not a value", "contains": "is part of no value", "starts_with": "starts no value"}[w.Op]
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

// valueHeld says whether some value of a whole set satisfies a text condition: `=` is one of them, `contains` part of
// one and `starts_with` the start of one (the engine compares text exactly, capitals included). checked is false for an
// operator that no value can contradict.
func valueHeld(op, v string, values []string) (checked, held bool) {
	switch op {
	case "=", "!=":
		return true, slices.Contains(values, v)
	case "contains":
		return true, slices.ContainsFunc(values, func(h string) bool { return strings.Contains(h, v) })
	case "starts_with":
		return true, slices.ContainsFunc(values, func(h string) bool { return strings.HasPrefix(h, v) })
	}
	return false, false
}
