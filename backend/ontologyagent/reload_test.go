package ontologyagent

import (
	"container/list"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// reloadOntology declares billing (Invoice), core (Customer) and usage
// (Event); billing and core both read the customers table, billing reads
// invoices and the general set's documents, usage reads events, and nothing
// reads refunds.
const reloadOntology = `
[subgraphs.core]
description = "Customers."
[subgraphs.billing]
description = "Invoices."
[subgraphs.usage]
description = "Usage."
[types.Customer]
subgraph = "core"
description = "A customer."
props = { name = "string" }
[types.Invoice]
subgraph = "billing"
description = "A bill."
props = { total = "float", customer_name = "string" }
[types.Event]
subgraph = "usage"
description = "A use."
props = { kind = "string" }
`

var (
	srcInvoices  = TableSourceID("stripe", "invoices")
	srcCustomers = TableSourceID("stripe", "customers")
	srcEvents    = TableSourceID("segment", "events")
)

func reloadMappings(extra string) string {
	return fmt.Sprintf(`
[mappings.customers]
source = %q
[mappings.customers.bind.customer]
type = "Customer"
props = { name = "name" }
missing = "create"
[mappings.billed]
source = %q
[mappings.billed.bind.invoice]
type = "Invoice"
props = { customer_name = "name" }
missing = "create"
[mappings.invoices]
source = %q
[mappings.invoices.bind.invoice]
type = "Invoice"
props = { total = "total" }
missing = "create"
[mappings.events]
source = %q
[mappings.events.bind.event]
type = "Event"
props = { kind = "kind" }
missing = "create"
[extractions.notes]
documents = ["general"]
[extractions.notes.types.Invoice]
create = true
`, srcCustomers, srcCustomers, srcInvoices, srcEvents) + extra
}

func reloadVersion(t *testing.T, id string, number int, ontology, mappings string) *model.OntologyVersion {
	t.Helper()
	def, err := json.Marshal(Definition{Format: "agent_bundle", OntologyTOML: ontology, MappingsTOML: mappings})
	require.NoError(t, err)
	subgraphs, err := model.OntologySubgraphs(ontology)
	require.NoError(t, err)
	return &model.OntologyVersion{ID: id, Version: number, Format: model.OntologyFormatAgentBundle, Definition: def, Subgraphs: subgraphs}
}

func reloadGeneration(documents ...string) *model.OntologyGeneration {
	gen := &model.OntologyGeneration{Input: model.OntologyGenerationInput{Tables: []model.OntologyGenerationTable{
		{ConnectorID: "stripe", Table: "invoices"}, {ConnectorID: "stripe", Table: "customers"},
		{ConnectorID: "segment", Table: "events"}, {ConnectorID: "stripe", Table: "refunds"},
		{ConnectorID: "stripe", Table: "invoices"}, // named twice: pinned once
	}}}
	for _, d := range documents {
		gen.Input.Documents = append(gen.Input.Documents, model.OntologyGenerationDocument{ID: d, SetID: "general"})
	}
	return gen
}

func ptr(s string) *string { return &s }

func reload(t *testing.T, from *string, names ...string) model.FoundryReload {
	t.Helper()
	r, err := model.NewFoundryReload(names, from)
	require.NoError(t, err)
	return r
}

func TestPlanReload(t *testing.T) {
	v := reloadVersion(t, "v8", 8, reloadOntology, reloadMappings(""))
	t.Run("reads the selection fresh, the rest as the load holds it", func(t *testing.T) {
		plan, err := PlanReload(ReloadInput{Reload: reload(t, nil, "billing"), Target: v, Generation: reloadGeneration()})
		require.NoError(t, err)
		assert.Equal(t, "v8", plan.VersionID)
		assert.Equal(t, 8, plan.Version)
		assert.Nil(t, plan.Refused)
		assert.Nil(t, plan.SourcesRefused)
		assert.Equal(t, []model.FoundryReloadTable{
			{FoundryTableRef: model.FoundryTableRef{ConnectorID: "stripe", Table: "invoices"}, Read: model.FoundryReloadFresh, By: "billing"},
			{FoundryTableRef: model.FoundryTableRef{ConnectorID: "stripe", Table: "customers"}, Read: model.FoundryReloadFresh, By: "billing"},
			{FoundryTableRef: model.FoundryTableRef{ConnectorID: "segment", Table: "events"}, Read: model.FoundryReloadHeld, By: "usage"},
			{FoundryTableRef: model.FoundryTableRef{ConnectorID: "stripe", Table: "refunds"}, Read: model.FoundryReloadCarried},
		}, plan.Tables, "a table billing and core read is billing's to bump; one no mapping reads is carried")
	})
	t.Run("a table only another subgraph reads is held", func(t *testing.T) {
		plan, err := PlanReload(ReloadInput{Reload: reload(t, nil, "usage"), Target: v, Generation: reloadGeneration()})
		require.NoError(t, err)
		reads := map[string]model.FoundryReloadTable{}
		for _, row := range plan.Tables {
			reads[row.Table] = row
		}
		assert.Equal(t, model.FoundryReloadHeld, reads["invoices"].Read)
		assert.Equal(t, "billing", reads["invoices"].By)
		assert.Equal(t, model.FoundryReloadHeld, reads["customers"].Read)
		assert.Equal(t, "billing", reads["customers"].By, "the first reader in name order")
		assert.Equal(t, model.FoundryReloadFresh, reads["events"].Read)
	})
	t.Run("refuses what the version can't reload", func(t *testing.T) {
		whole := reloadVersion(t, "v7", 7, "[types.Customer]\ndescription = \"A customer.\"\n", "")
		plan, err := PlanReload(ReloadInput{Reload: reload(t, nil, "billing"), Target: whole})
		require.NoError(t, err)
		assert.Equal(t, model.FoundryReloadWhole(7), plan.Refused)
		plan, err = PlanReload(ReloadInput{Reload: reload(t, ptr("v7"), "billing"), Target: v, From: whole, Generation: reloadGeneration()})
		require.NoError(t, err)
		assert.Equal(t, model.FoundryReloadFromWhole(7, 8), plan.Refused)
		plan, err = PlanReload(ReloadInput{Reload: reload(t, nil, "billing", "ops"), Target: v, Generation: reloadGeneration()})
		require.NoError(t, err)
		assert.Equal(t, model.FoundryReloadUnknown(8, "ops"), plan.Refused)
		assert.True(t, plan.Refused.Invalid)
		enriched := reloadVersion(t, "v9", 9, reloadOntology, reloadMappings(`
[enrichments.people]
type = "Customer"
clues = { email = "name" }
`))
		plan, err = PlanReload(ReloadInput{Reload: reload(t, nil, "billing"), Target: enriched, Generation: reloadGeneration()})
		require.NoError(t, err)
		assert.Equal(t, model.FoundryReloadEnriches(9), plan.Refused)
		_, err = PlanReload(ReloadInput{Reload: reload(t, ptr("v7"), "billing"), Target: v})
		assert.Error(t, err, "a remap names the version it moves from")
	})
	t.Run("refuses sources the generation doesn't name or that are gone", func(t *testing.T) {
		gen := reloadGeneration()
		gen.Input.Tables = withoutInvoices(gen.Input.Tables)
		plan, err := PlanReload(ReloadInput{Reload: reload(t, nil, "usage"), Target: v, Generation: gen})
		require.NoError(t, err)
		assert.Nil(t, plan.Refused)
		assert.Equal(t, model.FoundryReloadNotGenerated(8), plan.SourcesRefused)

		mapsFile := reloadVersion(t, "v10", 10, reloadOntology, reloadMappings(`
[mappings.orders]
source = "doc_orders"
[mappings.orders.bind.invoice]
type = "Invoice"
props = { total = "amount" }
missing = "create"
`))
		plan, err = PlanReload(ReloadInput{Reload: reload(t, nil, "usage"), Target: mapsFile, Generation: reloadGeneration("doc_orders")})
		require.NoError(t, err)
		assert.Nil(t, plan.SourcesRefused, "a table file the generation recorded and that is still there")
		plan, err = PlanReload(ReloadInput{Reload: reload(t, nil, "usage"), Target: mapsFile, Generation: reloadGeneration("doc_orders"),
			Gone: []GoneDocumentTable{{ID: "doc_orders", Name: "orders.csv"}, {ID: "doc_other", Name: "other.csv"}}})
		require.NoError(t, err)
		assert.Equal(t, model.FoundryReloadFileGone(GoneFileWords("orders.csv"), "billing"), plan.SourcesRefused)
		assert.Contains(t, plan.SourcesRefused.Message, `the file "orders.csv" this version maps was deleted or moved out of its document sets`)
		assert.Contains(t, plan.SourcesRefused.Message, "(subgraph `billing`)")
	})
	t.Run("a version that doesn't read is an error", func(t *testing.T) {
		broken := reloadVersion(t, "v11", 11, reloadOntology, "")
		broken.Definition = json.RawMessage(`{"format": "agent_bundle", "ontology_toml": "[subgraphs.core"}`)
		_, err := PlanReload(ReloadInput{Reload: reload(t, nil, "core"), Target: broken})
		assert.Error(t, err)
	})
}

func TestSubgraphReads(t *testing.T) {
	v := reloadVersion(t, "v8", 8, reloadOntology, reloadMappings(""))
	reads, err := SubgraphReads(v, reloadGeneration(), nil)
	require.NoError(t, err)
	assert.Equal(t, model.FoundryReloadReads{VersionID: "v8", Subgraphs: []model.FoundrySubgraphReads{
		{Name: "billing", Tables: []model.FoundryTableRef{{ConnectorID: "stripe", Table: "customers"}, {ConnectorID: "stripe", Table: "invoices"}},
			Sets: []string{"general"}, SharedWith: []string{"core"}},
		{Name: "core", Tables: []model.FoundryTableRef{{ConnectorID: "stripe", Table: "customers"}}, SharedWith: []string{"billing"}},
		{Name: "usage", Tables: []model.FoundryTableRef{{ConnectorID: "segment", Table: "events"}}},
	}}, reads)

	whole := reloadVersion(t, "v7", 7, "[types.Customer]\ndescription = \"A customer.\"\n", "")
	reads, err = SubgraphReads(whole, nil, nil)
	require.NoError(t, err)
	assert.Empty(t, reads.Subgraphs, "a version that declares none has no rows")

	gen := reloadGeneration()
	gen.Input.Tables = withoutInvoices(gen.Input.Tables)
	reads, err = SubgraphReads(v, gen, nil)
	require.NoError(t, err)
	assert.Equal(t, model.FoundryReloadNotGenerated(8).Message, reads.Blocked)
	assert.Len(t, reads.Subgraphs, 3, "a blocked version still has its rows")
}

func TestGoneFileWords(t *testing.T) {
	assert.Equal(t, `the file "orders.csv" this version maps was deleted or moved out of its document sets; `+
		`revise the version to stop mapping it, or put the file back, then load again`, GoneFileWords("orders.csv"))
}

func withoutInvoices(tables []model.OntologyGenerationTable) []model.OntologyGenerationTable {
	var out []model.OntologyGenerationTable
	for _, t := range tables {
		if t.Table != "invoices" {
			out = append(out, t)
		}
	}
	return out
}

// A version's members are read from its files once, and kept by its id for
// the definition they were read from; the cache holds reloadMembersCap
// versions, forgetting the least recently used first.
func TestReloadMembersCache(t *testing.T) {
	v := reloadVersion(t, "v-cached", 8, reloadOntology, reloadMappings(""))
	first, err := readReloadMembers(v)
	require.NoError(t, err)
	again, err := readReloadMembers(v)
	require.NoError(t, err)
	assert.Same(t, first.members, again.members, "read once")

	enriched := reloadVersion(t, "v-cached", 8, reloadOntology,
		reloadMappings("[enrichments.people]\ntype = \"Customer\"\nclues = { email = \"name\" }\n"))
	other, err := readReloadMembers(enriched)
	require.NoError(t, err)
	assert.NotSame(t, first.members, other.members, "another definition under the same id is read again")
	assert.True(t, other.enriches)
	assert.False(t, first.enriches)

	c := membersCache{byID: map[string]*list.Element{}, order: list.New()}
	sum := func(i int) [sha256.Size]byte { return sha256.Sum256([]byte(fmt.Sprint(i))) }
	for i := range reloadMembersCap + 1 {
		c.put(fmt.Sprint(i), sum(i), reloadMembers{enriches: i%2 == 0})
		if i > 0 {
			_, ok := c.get("1", sum(1)) // kept in use
			require.True(t, ok)
		}
	}
	assert.Equal(t, reloadMembersCap, c.order.Len())
	assert.Len(t, c.byID, reloadMembersCap)
	_, ok := c.get("0", sum(0))
	assert.False(t, ok, "the least recently used is forgotten")
	_, ok = c.get("1", sum(1))
	assert.True(t, ok, "one in use is kept")
	_, ok = c.get("1", sum(2))
	assert.False(t, ok, "only for the definition it was read from")
}
