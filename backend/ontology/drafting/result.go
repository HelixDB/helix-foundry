// Package drafting is what a Foundry ontology generation comes to (Result,
// or a Failure worded for the customer), and the one-line title a
// generation gets from its goal (Titler). The ontology agent drafts
// (engine.Generator); no model is called from here.
package drafting

import (
	"encoding/json"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Result is a generation's draft, or the questions the agent asked in its
// place, and what producing it cost. Tokens are set even when the attempt
// fails, because a failed answer is still billed.
type Result struct {
	// Format is the shape of Definition: an agent bundle.
	Format     model.OntologyFormat
	Definition json.RawMessage
	// Asked is set in place of Definition when the agent asked questions the
	// draft can't go on without: the generation waits for their answers.
	Asked *model.OntologyGenerationAsked
	// Model drafted it, served by a provider of kind ModelProvider
	// (anthropic, ...).
	Model         string
	ModelProvider string
	InputTokens   int
	OutputTokens  int
	// SpentUSDMicros is what the attempt's turn spent, as the agent priced
	// it, whatever the attempt ended as.
	SpentUSDMicros int64
	// Proposal is a planning generation's result (Input.Propose): the
	// agent's Plan result as it wrote it, stored with the generation's end.
	Proposal json.RawMessage
	// Plan is the plan a draft proposal proposes, read from Proposal; nil
	// for a split's proposal and any other generation.
	Plan *model.DraftPlan
	// Progress is what the attempt's turn did, nil for an attempt that never
	// reached the agent; set even when the attempt fails. Its Resume is set
	// exactly with State.
	Progress *model.OntologyGenerationProgress
	// State is the session state of a turn that stopped short. Without
	// Definition, the generation continues it after ContinueAfter; beside a
	// stopped-early Definition, it is kept for a later generation to
	// continue.
	State         json.RawMessage
	ContinueAfter time.Duration
	// Began says the agent's turn began (it sent an event or its result):
	// the model ran and is paid for, however the attempt ended.
	Began bool
}

// Failure is a failed attempt with a message for the customer. Permanent
// failures are not retried.
type Failure struct {
	Message   string
	Permanent bool
	// Internal is the ontology agent's own error (gRPC INTERNAL): retried,
	// within engine.InternalAttempts attempts in all.
	Internal bool
	// Uncounted is an attempt the agent was too busy to start: it did
	// nothing, so it is retried in seconds and its attempt given back.
	Uncounted bool
	// After is how long an Uncounted attempt waits to be retried; 0 is
	// those seconds.
	After time.Duration
	Err   error
}

func (f *Failure) Error() string {
	if f.Err == nil {
		return f.Message
	}
	return f.Message + ": " + f.Err.Error()
}

func (f *Failure) Unwrap() error { return f.Err }
