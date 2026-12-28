package sourceaccess_test

import (
	"fmt"

	"github.com/helixdb/helix-foundry/backend/data/sourceaccess"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

// A grantee's billing grant gives something and its usage grant nothing (the
// version dropped usage): it is told of billing alone, and only of the
// ontology the grants name.
func ExampleHeldSubgraphs() {
	grant := func(o, name string) model.FoundryAccessSubgraphGrant {
		return model.FoundryAccessSubgraphGrant{Ref: model.SubgraphRef{OntologyID: o, Subgraph: name}}
	}
	states := []sourceaccess.SubgraphGrantState{
		{Grant: grant("ont-1", "billing"), State: access.SubgraphActive{}},
		{Grant: grant("ont-1", "usage"), State: access.SubgraphNotInVersion{}},
		{Grant: grant("ont-2", "core"), State: access.SubgraphActive{}},
	}
	fmt.Println(sourceaccess.HeldSubgraphs("ont-1", states).Names())
	fmt.Println(len(sourceaccess.HeldSubgraphs("ont-3", states)))
	// Output:
	// [billing]
	// 0
}
