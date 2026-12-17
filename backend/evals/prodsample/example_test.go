package prodsample_test

import (
	"encoding/json"
	"fmt"

	"github.com/helixdb/helix-foundry/backend/evals/prodsample"
)

// A person's labels make the labelled rows cases; an unlabelled row waits.
func ExampleMergeLabels() {
	rows := []prodsample.Row{
		{ID: "prod-titles-a", Prompt: "hi", Tags: []string{"prod"}, Input: json.RawMessage(`{"message":"hi"}`)},
		{ID: "prod-titles-b", Prompt: "yo", Tags: []string{"prod"}, Input: json.RawMessage(`{"message":"yo"}`)},
	}
	cases, err := prodsample.MergeLabels(rows, []prodsample.Label{
		{ID: "prod-titles-a", Gold: json.RawMessage(`{"language":"en","keywords":["hi"],"generic_ok":true}`)},
	})
	fmt.Println(len(cases), cases[0].ID, cases[0].Tags, err)
	// Output: 1 prod-titles-a [prod gold:human] <nil>
}
