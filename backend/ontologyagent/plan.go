package ontologyagent

import (
	"context"

	"github.com/helixdb/helix-foundry/backend/ontologygen"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Propose runs a planning generation (Input.Propose) through the agent's
// Plan call (contract 4.49.0): a draft proposal plans subgraphs over the
// generation's sources, a split's partitions Propose.VersionID. Its Result
// holds the call's result as the agent wrote it (Proposal), for a draft
// proposal the plan it proposes (Plan), and what the call spent; it holds
// no Definition, and the worker stores no version of it.
//
// This generator doesn't make the Plan call yet: every planning generation
// fails for good, its message saying so, and spends nothing.
func (g *Generator) Propose(context.Context, *model.OntologyGeneration, Report) (ontologygen.Result, error) {
	return ontologygen.Result{}, &ontologygen.Failure{Message: "the ontology agent can't propose subgraph plans yet", Permanent: true}
}
