package prodsample

import (
	"encoding/json"
	"fmt"
	"slices"
)

// Label is a person's gold for one row of to-label.jsonl, by its id.
type Label struct {
	ID   string          `json:"id"`
	Gold json.RawMessage `json:"gold"`
}

// MergeLabels makes the labelled rows cases, in rows' order and tagged
// gold:human, leaving out rows without a label. It refuses a label of no row,
// one row labelled twice and an empty gold: a mistyped id would otherwise
// drop a label without a word. Whether each gold is its eval's is the eval's
// Load to say.
//
//	rows := []prodsample.Row{{ID: "prod-titles-a", Prompt: "hi", Tags: []string{"prod"}, Input: json.RawMessage(`{"message":"hi"}`)}}
//	cases, _ := prodsample.MergeLabels(rows, []prodsample.Label{{ID: "prod-titles-a", Gold: json.RawMessage(`{"language":"en","keywords":["hi"]}`)}})
//	// cases[0].Tags: ["prod", "gold:human"]
func MergeLabels(rows []Row, labels []Label) ([]Case, error) {
	gold := map[string]json.RawMessage{}
	for _, l := range labels {
		switch {
		case gold[l.ID] != nil:
			return nil, fmt.Errorf("%s labelled twice", l.ID)
		case len(l.Gold) == 0 || string(l.Gold) == "null":
			return nil, fmt.Errorf("%s: no gold", l.ID)
		}
		gold[l.ID] = l.Gold
	}
	cases := []Case{}
	for _, r := range rows {
		g, ok := gold[r.ID]
		if !ok {
			continue
		}
		delete(gold, r.ID)
		cases = append(cases, Case{ID: r.ID, Prompt: r.Prompt, Tags: append(slices.Clone(r.Tags), "gold:human"), Input: r.Input, Gold: g})
	}
	for id := range gold {
		return nil, fmt.Errorf("label %s is of no row", id)
	}
	return cases, nil
}
