// Package engineread is how findings talk to foundry-read: the items of a call checked against the Read contract
// (ontologyagent), and its result parsed by the contract's own parser into the outcomes findings keeps as
// evidence. The worker and the API share it, so neither holds a copy of the contract's shapes.
package engineread

import (
	"encoding/json"
	"fmt"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
)

// Call is the items of one Read request that the contract accepts, and the places of the others, which a request
// would refuse: those are failed reads the engine itself would call invalid.
type Call struct {
	// Body is the request's reads (a JSON array); empty when no item was accepted.
	Body string
	// Reads are the accepted items as the contract parsed them.
	Reads ontologyagent.Reads
	// place are the accepted items' places among all of them.
	place []int
	n     int
}

// NewCall checks each of items (1 to ontologyagent.MaxReads of them) against the contract.
func NewCall(items []json.RawMessage) (Call, error) {
	if len(items) == 0 || len(items) > ontologyagent.MaxReads {
		return Call{}, fmt.Errorf("a read call carries 1 to %d items, not %d", ontologyagent.MaxReads, len(items))
	}
	c := Call{n: len(items)}
	var sent []json.RawMessage
	for i, it := range items {
		if _, err := ontologyagent.ParseReads("[" + string(it) + "]"); err != nil {
			continue
		}
		sent, c.place = append(sent, it), append(c.place, i)
	}
	if len(sent) == 0 {
		return c, nil
	}
	body, err := json.Marshal(sent)
	if err != nil {
		return Call{}, err
	}
	reads, err := ontologyagent.ParseReads(string(body))
	if err != nil {
		return Call{}, fmt.Errorf("the items do not make a request: %w", err)
	}
	c.Body, c.Reads = string(body), reads
	return c, nil
}

// Result is a call's outcome, one an item.
type Result struct {
	Outcomes []findings.Outcome
	// Requests are the Helix requests each item took, and Helix the call's total.
	Requests []uint32
	Helix    uint64
}

// Invalid is the result of a call that sent nothing: every item was refused by the contract.
func (c Call) Invalid() Result {
	r := Result{Outcomes: make([]findings.Outcome, c.n), Requests: make([]uint32, c.n)}
	for i := range r.Outcomes {
		r.Outcomes[i] = findings.Failed{Code: string(ontologyagent.ReadInvalid)}
	}
	return r
}

// Parse reads a request's result (ontologyagent.ParseReadResult, which holds it to the contract and to the cap
// on Helix requests the request was allowed; 0 for the engine's default). A refused item is a failed read.
func (c Call) Parse(result string, helixCap uint64) (Result, error) {
	out := c.Invalid()
	res, err := ontologyagent.ParseReadResult([]byte(result), c.Reads, helixCap)
	if err != nil {
		return Result{}, err
	}
	for j, o := range res.Outcomes {
		oc, err := outcomeOf(o)
		if err != nil {
			return Result{}, fmt.Errorf("result %d: %w", j, err)
		}
		out.Outcomes[c.place[j]] = oc
		out.Requests[c.place[j]] = uint32(min(res.Stats.Requests[j], 1<<32-1))
	}
	out.Helix = res.Stats.HelixRequests
	return out, nil
}

// AnswerJSON is an answer as the engine wrote it, for findings' evidence: the older kinds as they came, and the
// 4.36.0 ones (the typed parse) written again with their kind.
func AnswerJSON(a ontologyagent.ReadAnswer) (json.RawMessage, error) {
	var kind string
	var body any
	switch a := a.(type) {
	case ontologyagent.OtherAnswer:
		return a.JSON, nil
	case ontologyagent.MeasuresAnswer:
		kind, body = "measures", a
	case ontologyagent.ImpactAnswer:
		kind, body = "impact", a
	case ontologyagent.SectionsAnswer:
		kind, body = "sections", a
	case ontologyagent.SpansAnswer:
		kind, body = "spans", map[string]any{"spans": a.Spans}
	default:
		return nil, fmt.Errorf("a %T answer is not one findings reads", a)
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	m["kind"], _ = json.Marshal(kind)
	return json.Marshal(m)
}

func outcomeOf(o ontologyagent.ReadOutcome) (findings.Outcome, error) {
	switch o := o.(type) {
	case ontologyagent.Failed:
		return findings.Failed{Code: string(o.Failure.Code), Count: o.Failure.Count}, nil
	case ontologyagent.Answered:
		raw, err := AnswerJSON(o.Answer)
		if err != nil {
			return nil, err
		}
		var u struct {
			Unfilled []json.RawMessage `json:"unfilled"`
		}
		if err := json.Unmarshal(raw, &u); err != nil {
			return nil, fmt.Errorf("read answer: %w", err)
		}
		return findings.Answered{Answer: raw, Unfilled: len(u.Unfilled) > 0}, nil
	}
	return nil, fmt.Errorf("outcome %T", o)
}
