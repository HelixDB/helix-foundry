package foundryaskworker

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/helixdb/helix-foundry/backend/access"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// A key that holds only billing's subgraph of a split version asks through
// what billing gives at the current load: Stripe's customers, which billing's
// mapping reads, and not the deals table core's reads.
func TestSubgraphGranteeQuestions(t *testing.T) {
	h, q := partHarness(t)
	h.store.grants = nil
	h.store.subgraphGrants = []model.FoundryAccessSubgraphGrant{{ID: "sg-1", WorkspaceID: "ws-1", Principal: *q.Grantee,
		Ref: model.SubgraphRef{OntologyID: "ont-1", Subgraph: "billing"}}}
	def, err := json.Marshal(ontologyagent.Definition{Format: "agent_bundle", Status: ontologyagent.StatusDone, OntologyTOML: `
[subgraphs.core]
description = "Deals."
[subgraphs.billing]
description = "Customers."
[types.Customer]
subgraph = "billing"
description = "A customer."
props = { customer_id = "string", name = "string" }
key = ["customer_id"]
[types.Deal]
subgraph = "core"
description = "A deal."
props = { deal_id = "string", stage = "string" }
key = ["deal_id"]
`, MappingsTOML: fmt.Sprintf(`
[mappings.customers]
source = %q
[mappings.customers.bind.customer]
type = "Customer"
props = { name = "name" }
missing = "create"
[mappings.deals]
source = %q
[mappings.deals.bind.deal]
type = "Deal"
props = { stage = "stage" }
missing = "create"
`, ontologyagent.TableSourceID("conn-1", "customers"), ontologyagent.TableSourceID("conn-gone", "deals"))})
	if err != nil {
		t.Fatal(err)
	}
	h.store.version.Definition = def
	h.store.version.Subgraphs = []model.OntologyVersionSubgraph{{Name: "billing"}, {Name: "core"}}
	settled := h.run(t, q)
	if len(settled) != 1 || settled[0].Status != model.FoundryQuestionAnswered {
		t.Fatalf("settled %+v", settled)
	}
	req := askedWithin(t, h)
	if req.Visibility == nil || !slices.Equal(req.Visibility.Sources, []string{ontologyagent.TableSourceID("conn-1", "customers")}) ||
		len(req.Visibility.Sets) != 0 {
		t.Fatalf("visibility %+v", req.Visibility)
	}
	seen := access.Inputs{Tables: []access.TableRef{{ConnectorID: "conn-1", Table: "customers"}}}
	if got := h.store.seen[q.ID]; got == nil || fmt.Sprint(*got) != fmt.Sprint(seen) {
		t.Fatalf("seen %+v", h.store.seen)
	}
}
