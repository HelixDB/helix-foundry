package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/access"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	"github.com/helixdb/helix-foundry/backend/sourceaccess"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// splitVersion is version id of the ontology, drafted by generation gen from
// Stripe's invoices and customers: billing's mapping reads invoices, core's
// customers.
func splitVersion(t *testing.T, id, gen string) (*model.OntologyVersion, *model.OntologyGeneration) {
	t.Helper()
	def, err := json.Marshal(ontologyagent.Definition{Format: "agent_bundle", OntologyTOML: `
[subgraphs.core]
description = "Accounts."
[subgraphs.billing]
description = "Invoices."
[types.Account]
subgraph = "core"
description = "A customer."
props = { account_id = "string", name = "string" }
key = ["account_id"]
[types.Invoice]
subgraph = "billing"
description = "A bill."
props = { invoice_id = "string", total = "float" }
key = ["invoice_id"]
`, MappingsTOML: fmt.Sprintf(`
[mappings.invoices]
source = %q
[mappings.invoices.bind.invoice]
type = "Invoice"
props = { total = "total" }
missing = "create"
[mappings.customers]
source = %q
[mappings.customers.bind.account]
type = "Account"
props = { name = "name" }
missing = "create"
`, ontologyagent.TableSourceID("conn-stripe", "invoices"), ontologyagent.TableSourceID("conn-stripe", "customers"))})
	require.NoError(t, err)
	return &model.OntologyVersion{ID: id, OntologyID: ontology, Version: 4, Format: model.OntologyFormatAgentBundle, Definition: def, GenerationID: &gen,
			Subgraphs: []model.OntologyVersionSubgraph{{Name: "billing"}, {Name: "core"}}},
		&model.OntologyGeneration{ID: gen, OntologyID: ontology, Input: model.OntologyGenerationInput{Tables: []model.OntologyGenerationTable{
			{ConnectorID: "conn-stripe", Table: "invoices"}, {ConnectorID: "conn-stripe", Table: "customers"}}}}
}

// A restricted member who holds only billing's subgraph runs a turn whose
// thread holds what billing gives at the current load (invoices), not
// core's customers.
func TestASubgraphGranteesThreadHoldsItsExpansion(t *testing.T) {
	h := newHarness(t, say("Hello."))
	h.backend.grantee = true
	version, gen := splitVersion(t, "ver-split-agent", "gen-split-agent")
	if h.db.versions == nil {
		h.db.versions = map[string]*model.OntologyVersion{}
	}
	h.db.versions[version.ID] = version
	h.db.connectors = []*model.Connector{{ID: "conn-stripe", WorkspaceID: ws, Kind: "stripe", Name: "Stripe"}}
	h.db.generations = append(h.db.generations, gen)
	h.db.current = map[string]string{ontology: version.ID}
	h.db.subgraphGrants = []model.FoundryAccessSubgraphGrant{{ID: "sg-1", WorkspaceID: ws, Principal: access.Principal{Kind: access.PrincipalUser, ID: user},
		Ref: model.SubgraphRef{OntologyID: ontology, Subgraph: "billing"}}}
	_, err := h.runner.Run(context.Background(), message("Hi"))
	require.NoError(t, err)
	granted := h.db.thread("thread1").Granted
	require.NotNil(t, granted)
	assert.Equal(t, []access.Target{access.TableTarget("conn-stripe", "invoices")}, granted.Targets)

	// Stripe deleted: billing gives nothing of it, so the thread that read it
	// is no longer hers to go on with.
	h.db.connectors = nil
	targets, _, err := sourceaccess.Targets(context.Background(), h.db, ws, []access.Principal{{Kind: access.PrincipalUser, ID: user}})
	require.NoError(t, err)
	assert.False(t, access.NewGrants(targets).Holds(granted.Targets))
}
