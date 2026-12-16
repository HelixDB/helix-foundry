package founderrouting_test

import (
	"context"
	"fmt"

	"github.com/helixdb/helix-foundry/backend/agent/llm"

	"github.com/helixdb/helix-foundry/backend/evals/founderrouting"
)

// A case's request is the worker's first call of the turn: the page the
// person was on, with the browser's zone (the default here), marked as data,
// then their words.
func ExampleRequest() {
	req, err := founderrouting.Request(context.Background(), founderrouting.In{
		Message: "How many invoices are overdue right now?",
		Asker:   founderrouting.Member,
		Page:    &founderrouting.Page{OntologyID: "01JF8B2K7Q4M9W3XRT5VN6CPHD", OntologyName: "Customer contracts"},
	}, 0)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(req.Messages[0].Content[0].(llm.Text).Text)
	fmt.Println(req.MaxOutput)
	// Output:
	// <page_context>{"ontology_id":"01JF8B2K7Q4M9W3XRT5VN6CPHD","ontology_name":"Customer contracts","time_zone":"Europe/London"}</page_context>
	//
	// How many invoices are overdue right now?
	// 8192
}
