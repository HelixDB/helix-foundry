package api

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/access"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/ports"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
)

func (s *accessStore) GetOntologyGeneration(_ context.Context, ontologyID, id string) (*foundrymodel.OntologyGeneration, error) {
	for _, g := range s.generations {
		if g.ID == id && g.OntologyID == ontologyID {
			return g, nil
		}
	}
	return nil, foundrystore.ErrNotFound
}

// splitOntology makes ont-1's current load (load-1) a load of a split
// version, ver-split: billing's mapping reads conn-1's invoices, core's its
// customers, and the load holds both tables.
func splitOntology(t *testing.T, store *accessStore) {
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
`, ontologyagent.TableSourceID("conn-1", "invoices"), ontologyagent.TableSourceID("conn-1", "customers"))})
	require.NoError(t, err)
	gen := "gen-split-api"
	store.versions = append(store.versions, &foundrymodel.OntologyVersion{ID: "ver-split-api", WorkspaceID: "ws-1", OntologyID: "ont-1",
		Format: foundrymodel.OntologyFormatAgentBundle, Definition: def, GenerationID: &gen,
		Subgraphs: []foundrymodel.OntologyVersionSubgraph{{Name: "billing"}, {Name: "core"}}})
	store.generations = append(store.generations, &foundrymodel.OntologyGeneration{ID: gen, OntologyID: "ont-1",
		Input: foundrymodel.OntologyGenerationInput{Tables: []foundrymodel.OntologyGenerationTable{
			{ConnectorID: "conn-1", Table: "invoices"}, {ConnectorID: "conn-1", Table: "customers"}}}})
	store.inputs["ont-1"] = foundrymodel.FoundryLoadInputs{LoadID: "load-1", VersionID: "ver-split-api",
		Inputs: access.Inputs{Tables: []access.TableRef{{ConnectorID: "conn-1", Table: "invoices"}, stripeCustomers}}}
}

// A restricted member who holds only billing's subgraph reads what billing
// gives at the current load and nothing more: part of ont-1, and a Founder
// thread holding Stripe's invoices alone.
func TestASubgraphGranteeReadsItsExpansion(t *testing.T) {
	s, held := accessService(t)
	s.deps.Cfg.Foundry.Agent.Enabled = true
	s.deps.People = accessPeople{"user-7": {Role: ports.RoleMember}}
	held.restricted["ws-1"] = []string{"user-7"}
	splitOntology(t, held)
	user7 := access.Principal{Kind: access.PrincipalUser, ID: "user-7"}
	held.subgraphGrants = []foundrymodel.FoundryAccessSubgraphGrant{{ID: "sg-1", WorkspaceID: "ws-1", Principal: user7,
		Ref: foundrymodel.SubgraphRef{OntologyID: "ont-1", Subgraph: "billing"}}}
	store := &founderStore{accessStore: held, agent: newAgentStore()}
	s.deps.DB = store

	conn, as := served(t, s)
	client := foundryv1.NewFoundryServiceClient(conn)
	ctx := as(ports.Actor{Source: ports.SourceUser, UserID: "user-7", WorkspaceID: "ws-1"})

	mine, err := client.GetMyFoundryAccess(ctx, &foundryv1.GetMyFoundryAccessRequest{WorkspaceId: "ws-1"})
	require.NoError(t, err)
	assert.True(t, mine.GetGrantee())
	assert.True(t, mine.GetHasGrants())
	assert.Equal(t, []string{"ont-1"}, mine.GetOntologyIds())
	assert.Equal(t, []string{"ont-1"}, mine.GetPartialOntologyIds(), "billing alone holds the invoices, not the customers")

	sent, err := client.SendFoundryAgentMessage(ctx, &foundryv1.SendFoundryAgentMessageRequest{WorkspaceId: "ws-1", ClientToken: "sg-1",
		Input: textInput("What's overdue?")})
	require.NoError(t, err)
	thread := store.agent.threads[sent.GetTurn().GetThreadId()]
	require.NotNil(t, thread.Granted)
	assert.Equal(t, []access.Target{access.TableTarget("conn-1", "invoices")}, thread.Granted.Targets)

	// Its core grant too, through a team, covers the whole load.
	held.teams = append(held.teams, foundrymodel.FoundryTeam{ID: "team-core", WorkspaceID: "ws-1", MemberUserIDs: []string{"user-7"}})
	held.subgraphGrants = append(held.subgraphGrants, foundrymodel.FoundryAccessSubgraphGrant{ID: "sg-2", WorkspaceID: "ws-1",
		Principal: access.Principal{Kind: access.PrincipalTeam, ID: "team-core"}, Ref: foundrymodel.SubgraphRef{OntologyID: "ont-1", Subgraph: "core"}})
	mine, err = client.GetMyFoundryAccess(ctx, &foundryv1.GetMyFoundryAccessRequest{WorkspaceId: "ws-1"})
	require.NoError(t, err)
	assert.Equal(t, []string{"ont-1"}, mine.GetOntologyIds())
	assert.Empty(t, mine.GetPartialOntologyIds())
}
