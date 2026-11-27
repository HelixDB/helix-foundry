package api

import (
	"context"
	"encoding/json"
	"slices"
	"sort"
	"strings"

	"github.com/helixdb/helix-foundry/backend/findings"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
)

// What a draft is told of the data's own words: the most common values of a few categorical properties, so "devtools"
// finds "Developer Tools". They are the engine's `values|T|P` measures, read as the caller, and are data: they reach the
// model wrapped as untrusted.
const (
	draftValueProps    = 40
	draftValuesPerType = 8
	draftValuesShown   = 20
	draftValueBytes    = 60
)

// valueSet is what the data holds of one text property: its most common values, or all of them when the read held no
// more than it returned.
type valueSet struct {
	Values   []string
	Complete bool
}

// draftValues are the value sets of the properties a draft is told of, by type and property.
type draftValues map[string]map[string]valueSet

// topValues reads the most common values of the text properties the plan measures (`values|Type|prop`: at most eight a
// type and forty in all, identifiers left out), by type and prop. A read that fails leaves its prop out: a draft is
// written without it.
func (s *Service) topValues(ctx context.Context, o *foundrymodel.FoundryOntology, load *foundrymodel.FoundryLoad, schema findings.Schema, plan findings.Plan) draftValues {
	perType := map[string]int{}
	var picked []findings.Planned
	measures := slices.Clone(plan.Measures)
	sort.Slice(measures, func(i, j int) bool { return measures[i].Key < measures[j].Key })
	for _, m := range measures {
		parts := findings.KeyParts(m.Key)
		if len(parts) != 3 || parts[0] != "values" || len(picked) >= draftValueProps || perType[parts[1]] >= draftValuesPerType {
			continue
		}
		t, ok := schema.Types[parts[1]]
		if !ok || t.Props[parts[2]] != findings.PropText || slices.Contains(t.Identifiers, parts[2]) {
			continue
		}
		perType[parts[1]]++
		picked = append(picked, m)
	}
	out := draftValues{}
	if len(picked) == 0 {
		return out
	}
	items := make([]json.RawMessage, len(picked))
	for i, m := range picked {
		items[i] = m.Read()
	}
	outcomes, err := s.readItems(ctx, o, load, items)
	if err != nil {
		return out
	}
	for i, m := range picked {
		a, ok := outcomes[i].(findings.Answered)
		if !ok || a.Unfilled {
			continue
		}
		g, err := a.Groups()
		if err != nil {
			continue
		}
		// complete: every group of the read is here, whole
		complete := g.TotalGroups == 0 && len(g.Groups) < draftValuesShown || g.TotalGroups > 0 && int(g.TotalGroups) <= len(g.Groups)
		var values []string
		for _, grp := range g.Groups {
			if grp.Null || grp.Key == "" {
				continue
			}
			if len(values) >= draftValuesShown {
				complete = false
				continue
			}
			v := grp.Key
			if len(v) > draftValueBytes {
				v, complete = strings.ToValidUTF8(v[:draftValueBytes], ""), false
			}
			values = append(values, v)
		}
		parts := findings.KeyParts(m.Key)
		if len(values) > 0 {
			if out[parts[1]] == nil {
				out[parts[1]] = map[string]valueSet{}
			}
			out[parts[1]][parts[2]] = valueSet{Values: values, Complete: complete}
		}
	}
	return out
}
