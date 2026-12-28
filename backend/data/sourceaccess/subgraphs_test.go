package sourceaccess_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/data/sourceaccess"
	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

// The split ontology the tests grant: core holds Account, billing (which
// uses core) Invoice and Line, usage Month. Stripe's customers table is read
// by core's mapping and billing's, invoices by billing's, checks only to look
// accounts up (no subgraph's), PostHog's events by usage's; billing maps the
// table file doc-orders; core's route reads set-contracts and usage's every
// set of the scope (set-notes).
var (
	customers = access.TableTarget("stripe", "customers")
	invoices  = access.TableTarget("stripe", "invoices")
	checks    = access.TableTarget("stripe", "checks")
	events    = access.TableTarget("posthog", "events")
	setOrders = access.DocumentSetTarget("set-orders")
	setDeals  = access.DocumentSetTarget("set-contracts")
	setNotes  = access.DocumentSetTarget("set-notes")
)

func src(connectorID, table string) string { return engine.TableSourceID(connectorID, table) }

const splitOntology = `
[subgraphs.core]
description = "Accounts."
exports = ["Account"]
[subgraphs.billing]
description = "Invoices."
uses = ["core"]
[subgraphs.usage]
description = "Usage."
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
[types.Line]
subgraph = "billing"
description = "A line of a bill."
props = { line_id = "string" }
key = ["line_id"]
[types.Month]
subgraph = "usage"
description = "A month of usage."
props = { month = "string", label = "string" }
key = ["month"]
[links.billed_to]
from = "Invoice"
to = "Account"
description = "The invoice bills the account."
`

// splitMappings are the mappings; invoicesTo is where the invoices table
// writes: billing's Invoice, or (a later version) core's Account.
func splitMappings(invoicesTo string) string {
	invoicesBind := "[mappings.invoices.bind.invoice]\ntype = \"Invoice\"\nprops = { total = \"total\" }\nmissing = \"create\""
	if invoicesTo == "core" {
		invoicesBind = "[mappings.invoices.bind.account]\ntype = \"Account\"\nprops = { name = \"customer_name\" }\nmissing = \"create\""
	}
	return fmt.Sprintf(`
[mappings.accounts]
source = %q
[mappings.accounts.bind.account]
type = "Account"
props = { name = "name" }
missing = "create"

[mappings.account_invoices]
source = %[1]q
links = [{ link = "billed_to", from = "invoice", to = "account" }]
[mappings.account_invoices.bind.invoice]
type = "Invoice"
missing = "create"
[mappings.account_invoices.bind.account]
type = "Account"
missing = "report"

[mappings.invoices]
source = %q
%s

[mappings.orders]
source = "doc-orders"
[mappings.orders.bind.line]
type = "Line"
props = { line_id = "id" }
missing = "create"

[mappings.checks]
source = %q
[mappings.checks.bind.account]
type = "Account"
missing = "report"

[mappings.events]
source = %q
[mappings.events.bind.month]
type = "Month"
props = { label = "label" }
missing = "create"

[extractions.contracts]
documents = ["set-contracts"]
[extractions.contracts.types.Account]
props = ["name"]

[extractions.notes]
documents = "all"
[extractions.notes.types.Month]
props = ["label"]
`, src("stripe", "customers"), src("stripe", "invoices"), invoicesBind, src("stripe", "checks"), src("posthog", "events"))
}

// splitVersion is a version of ontology o with those files, drafted by
// generation gen.
func splitVersion(t *testing.T, id, o, gen, ontologyTOML, mappingsTOML string) *model.OntologyVersion {
	t.Helper()
	def, err := json.Marshal(engine.Definition{Format: "agent_bundle", OntologyTOML: ontologyTOML, MappingsTOML: mappingsTOML})
	require.NoError(t, err)
	return &model.OntologyVersion{ID: id, OntologyID: o, Format: model.OntologyFormatAgentBundle, Definition: def, GenerationID: &gen,
		DocumentSetIDs: &[]string{"set-notes"}, Subgraphs: []model.OntologyVersionSubgraph{{Name: "billing"}, {Name: "core"}, {Name: "usage"}}}
}

// splitGeneration drafted from every table the mappings name and doc-orders.
func splitGeneration(id string) *model.OntologyGeneration {
	return &model.OntologyGeneration{ID: id, Input: model.OntologyGenerationInput{
		Tables: []model.OntologyGenerationTable{{ConnectorID: "stripe", Table: "customers"}, {ConnectorID: "stripe", Table: "invoices"},
			{ConnectorID: "stripe", Table: "checks"}, {ConnectorID: "posthog", Table: "events"}},
		Documents: []model.OntologyGenerationDocument{{ID: "doc-orders", SetID: "set-orders"}},
	}}
}

// splitStore is a store whose ontology ont-1 has a current load at v1, the
// split version; doc-orders is in set-orders, and every connector and set the
// version reads is live.
func splitStore(t *testing.T) *fakeStore {
	t.Helper()
	sourceaccess.ForgetVersions()
	s := newStore()
	s.connectors = []*model.Connector{{ID: "stripe", Kind: "stripe"}, {ID: "posthog", Kind: "posthog"}}
	s.sets = []*model.FoundryDocumentSet{{ID: "set-orders"}, {ID: "set-contracts"}, {ID: "set-notes"}}
	s.current = map[string]string{"ont-1": "v1"}
	s.versions = map[string]*model.OntologyVersion{"v1": splitVersion(t, "v1", "ont-1", "gen-1", splitOntology, splitMappings("billing"))}
	s.generations = map[string]*model.OntologyGeneration{"gen-1": splitGeneration("gen-1")}
	s.documents = map[string]*model.FoundryDocument{"doc-orders": {ID: "doc-orders", SetID: "set-orders"}}
	return s
}

// grant gives p subgraph name of ontology o.
func (s *fakeStore) grant(p access.Principal, o, name string) {
	s.subgraphGrants = append(s.subgraphGrants, model.FoundryAccessSubgraphGrant{ID: fmt.Sprintf("sg-%d", len(s.subgraphGrants)+1),
		WorkspaceID: "ws-1", Principal: p, Ref: model.SubgraphRef{OntologyID: o, Subgraph: name}})
}

func (s *fakeStore) ListFoundryAccessSubgraphGrants(_ context.Context, _ string, principals []access.Principal) ([]model.FoundryAccessSubgraphGrant, error) {
	s.asked["subgraph grants"]++
	var out []model.FoundryAccessSubgraphGrant
	for _, g := range s.subgraphGrants {
		if len(principals) == 0 || slices.Contains(principals, g.Principal) {
			out = append(out, g)
		}
	}
	return out, s.err["subgraph grants"]
}

func (s *fakeStore) ListFoundryCurrentLoadVersions(_ context.Context, _ string, ontologyIDs []string) (map[string]string, error) {
	s.asked["current"]++
	out := map[string]string{}
	for _, o := range ontologyIDs {
		if v, ok := s.current[o]; ok {
			out[o] = v
		}
	}
	return out, s.err["current"]
}

// GetOntologyVersionSubgraphs is the list a version was stored with, read
// apart from its files (asked["subgraphs"]).
func (s *fakeStore) GetOntologyVersionSubgraphs(_ context.Context, ontologyID, id string) ([]model.OntologyVersionSubgraph, error) {
	s.asked["subgraphs"]++
	if err := s.err["version"]; err != nil {
		return nil, err
	}
	v, ok := s.versions[id]
	if !ok || v.OntologyID != ontologyID {
		return nil, foundrystore.ErrNotFound
	}
	return v.Subgraphs, nil
}

func (s *fakeStore) GetOntologyVersion(_ context.Context, ontologyID, id string) (*model.OntologyVersion, error) {
	s.asked["version"]++
	if err := s.err["version"]; err != nil {
		return nil, err
	}
	v, ok := s.versions[id]
	if !ok || v.OntologyID != ontologyID {
		return nil, foundrystore.ErrNotFound
	}
	return v, nil
}

func (s *fakeStore) GetOntologyGeneration(_ context.Context, _, id string) (*model.OntologyGeneration, error) {
	s.asked["generation"]++
	if err := s.err["generation"]; err != nil {
		return nil, err
	}
	g, ok := s.generations[id]
	if !ok {
		return nil, foundrystore.ErrNotFound
	}
	return g, nil
}

func (s *fakeStore) ListFoundryDocumentsByID(_ context.Context, _ string, ids []string) (map[string]*model.FoundryDocument, error) {
	s.asked["documents"]++
	out := map[string]*model.FoundryDocument{}
	for _, id := range ids {
		if d, ok := s.documents[id]; ok {
			out[id] = d
		}
	}
	return out, s.err["documents"]
}

// statesOf are states' states, in order.
func statesOf(states []sourceaccess.SubgraphGrantState) []access.SubgraphState {
	out := make([]access.SubgraphState, len(states))
	for i, s := range states {
		out[i] = s.State
	}
	return out
}

// A subgraph grant gives what its subgraph's writers read, a target shared
// with another subgraph only to a holder of both (the engine shows every
// writer of a visible source); a writer of no subgraph gives nothing, a route
// reading every set gives the scope, and People enrichment, a connector or the
// workspace is never given.
func TestTargetsExpandSubgraphGrants(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		held []string
		want []access.Target
	}{
		{"billing alone: the shared customers table is withheld", []string{"billing"}, []access.Target{invoices, setOrders}},
		{"core alone", []string{"core"}, []access.Target{setDeals}},
		{"billing and core read the table both claim", []string{"billing", "core"}, []access.Target{customers, invoices, setDeals, setOrders}},
		{"usage reads its table and, reading every set, the scope", []string{"usage"}, []access.Target{events, setNotes}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := splitStore(t)
			for _, name := range tc.held {
				s.grant(ada, "ont-1", name)
			}
			targets, states, err := sourceaccess.Targets(ctx, s, "ws-1", []access.Principal{ada})
			require.NoError(t, err)
			assert.Equal(t, tc.want, targets)
			assert.NotContains(t, targets, checks, "a table only a lookup reads is no subgraph's")
			for _, target := range targets {
				assert.Contains(t, []access.TargetKind{access.TargetTable, access.TargetDocumentSet}, target.Kind())
			}
			for _, st := range states {
				assert.Equal(t, access.SubgraphActive{}, st.State)
			}
		})
	}
}

// Source grants come first, each target once; a user's teams' rows of an
// ontology are held with its own, so a table core and billing share reads
// when the user holds one and its team the other.
func TestTargetsJoinSourceGrantsAndTeams(t *testing.T) {
	ctx := context.Background()
	s := splitStore(t)
	s.grants = []model.FoundryAccessGrant{{Principal: ada, Target: invoices}, {Principal: ada, Target: access.EnrichmentTarget()}}
	s.grant(ada, "ont-1", "billing")
	s.grant(team, "ont-1", "core")
	targets, states, err := sourceaccess.Targets(ctx, s, "ws-1", []access.Principal{ada, team})
	require.NoError(t, err)
	assert.Equal(t, []access.Target{invoices, access.EnrichmentTarget(), customers, setDeals, setOrders}, targets)
	require.Len(t, states, 2)
	assert.Equal(t, ada, states[0].Grant.Principal)
	assert.Equal(t, team, states[1].Grant.Principal)

	alone, _, err := sourceaccess.Targets(ctx, s, "ws-1", []access.Principal{team})
	require.NoError(t, err)
	assert.Equal(t, []access.Target{setDeals}, alone, "the team's own rows alone")

	before := s.asked["current"]
	none, states, err := sourceaccess.Targets(ctx, s, "ws-1", []access.Principal{bob})
	require.NoError(t, err)
	assert.Empty(t, none)
	assert.Empty(t, states)
	assert.Equal(t, before, s.asked["current"], "no subgraph grant reads no current load")
}

// A table file's set is read where the file is now, every call, though the
// version is read once: moving the file into a set core's route reads makes
// that set billing's too, so a core-only holder stops reading it.
func TestTargetsFollowATableFileThatMoves(t *testing.T) {
	ctx := context.Background()
	s := splitStore(t)
	s.grant(ada, "ont-1", "core")
	targets, _, err := sourceaccess.Targets(ctx, s, "ws-1", []access.Principal{ada})
	require.NoError(t, err)
	assert.Equal(t, []access.Target{setDeals}, targets)
	require.Equal(t, 1, s.asked["version"])

	s.documents["doc-orders"] = &model.FoundryDocument{ID: "doc-orders", SetID: "set-contracts"} // MoveFoundryDocument
	targets, _, err = sourceaccess.Targets(ctx, s, "ws-1", []access.Principal{ada})
	require.NoError(t, err)
	assert.Empty(t, targets, "set-contracts is claimed by billing and core now")
	assert.Equal(t, 1, s.asked["version"], "the version came from the cache")
	assert.Equal(t, 1, s.asked["generation"])
	assert.Equal(t, 2, s.asked["documents"], "where the file is was read again")
}

// A source that resolves to nothing gives nothing, and its grant applies in
// part: the subgraph's other targets still follow.
func TestTargetsCountSourcesGone(t *testing.T) {
	ctx := context.Background()
	t.Run("a deleted table file", func(t *testing.T) {
		s := splitStore(t)
		gone := time.Now()
		s.documents["doc-orders"].DeletedAt = &gone
		s.grant(ada, "ont-1", "billing")
		targets, states, err := sourceaccess.Targets(ctx, s, "ws-1", []access.Principal{ada})
		require.NoError(t, err)
		assert.Equal(t, []access.Target{invoices}, targets)
		assert.Equal(t, []access.SubgraphState{access.SubgraphUnresolved{Sources: 1}}, statesOf(states))
	})
	t.Run("a table file the store no longer has", func(t *testing.T) {
		s := splitStore(t)
		delete(s.documents, "doc-orders")
		s.grant(ada, "ont-1", "billing")
		targets, states, err := sourceaccess.Targets(ctx, s, "ws-1", []access.Principal{ada})
		require.NoError(t, err)
		assert.Equal(t, []access.Target{invoices}, targets)
		assert.Equal(t, []access.SubgraphState{access.SubgraphUnresolved{Sources: 1}}, statesOf(states))
	})
	t.Run("a table not among the generation's", func(t *testing.T) {
		s := splitStore(t)
		s.generations["gen-1"].Input.Tables = slices.DeleteFunc(slices.Clone(s.generations["gen-1"].Input.Tables),
			func(t model.OntologyGenerationTable) bool { return t.ConnectorID == "posthog" })
		s.grant(ada, "ont-1", "usage")
		targets, states, err := sourceaccess.Targets(ctx, s, "ws-1", []access.Principal{ada})
		require.NoError(t, err)
		assert.Equal(t, []access.Target{setNotes}, targets)
		assert.Equal(t, []access.SubgraphState{access.SubgraphUnresolved{Sources: 1}}, statesOf(states))
	})
	t.Run("a version whose generation is gone: every mapping's source", func(t *testing.T) {
		s := splitStore(t)
		delete(s.generations, "gen-1")
		s.grant(ada, "ont-1", "billing")
		s.grant(ada, "ont-1", "core")
		targets, states, err := sourceaccess.Targets(ctx, s, "ws-1", []access.Principal{ada})
		require.NoError(t, err)
		assert.Equal(t, []access.Target{setDeals}, targets, "the routes still read")
		assert.Equal(t, []access.SubgraphState{access.SubgraphUnresolved{Sources: 3}, access.SubgraphUnresolved{Sources: 1}}, statesOf(states))
	})
}

// fileInCoresSet is splitStore with billing's orders file in the set core's
// route reads.
func fileInCoresSet(t *testing.T) *fakeStore {
	t.Helper()
	s := splitStore(t)
	s.documents["doc-orders"].SetID = "set-contracts"
	return s
}

// A table file deleted leaves its rows in the current load, held by whoever
// holds the set it was in: the set stays its subgraph's, so another
// subgraph's grantee never starts reading them.
func TestTargetsAfterATableFileIsDeleted(t *testing.T) {
	ctx := context.Background()
	s := fileInCoresSet(t)
	s.grant(ada, "ont-1", "core")
	s.grant(bob, "ont-1", "core")
	s.grant(bob, "ont-1", "billing")
	read := func(p access.Principal) []access.Target {
		targets, _, err := sourceaccess.Targets(ctx, s, "ws-1", []access.Principal{p})
		require.NoError(t, err)
		return targets
	}
	require.Empty(t, read(ada), "core alone, the file there")
	require.Equal(t, []access.Target{customers, invoices, setDeals}, read(bob))

	gone := time.Now()
	s.documents["doc-orders"].DeletedAt = &gone // DeleteFoundryDocument
	assert.Empty(t, read(ada), "core alone, the file deleted: its rows are in the load still")
	assert.Equal(t, []access.Target{customers, invoices, setDeals}, read(bob), "a holder of both keeps the set")
	v, err := sourceaccess.VersionClaims(ctx, s, liveIn(t, s), "ws-1", "ont-1", "v1")
	require.NoError(t, err)
	assert.Equal(t, access.Subgraphs("billing", "core"), v.Claims.By[setDeals], "Access still shows it shared")
	assert.Equal(t, access.SubgraphUnresolved{Sources: 1}, v.Claims.StateOf("billing"))
	assert.Equal(t, access.SubgraphActive{}, v.Claims.StateOf("core"))

	// A move of a deleted file is refused, so its preview gives no one more.
	snap, err := sourceaccess.ReadSnapshot(ctx, s, "ws-1", nil)
	require.NoError(t, err)
	assert.Empty(t, snap.Gains(snap.WithMove("doc-orders", "set-orders")))
}

// A connector deleted gives a subgraph's grantee nothing, though the version
// still maps its tables and reads its sets and the load holds them; every
// other source of the subgraph stays.
func TestTargetsAfterAConnectorIsDeleted(t *testing.T) {
	ctx := context.Background()
	messages := access.TableTarget("conn-slack", "messages")
	setup := func(t *testing.T) *fakeStore {
		s := splitStore(t)
		s.connectors = append(s.connectors, &model.Connector{ID: "conn-slack", Kind: "slack"})
		s.sets = append(s.sets, &model.FoundryDocumentSet{ID: "set-conv", Owner: &model.FoundryDocumentSetOwner{ConnectorID: "conn-slack"}})
		s.generations["gen-1"].Input.Tables = append(s.generations["gen-1"].Input.Tables, model.OntologyGenerationTable{ConnectorID: "conn-slack", Table: "messages"})
		s.versions["v1"] = splitVersion(t, "v1", "ont-1", "gen-1", splitOntology, splitMappings("billing")+fmt.Sprintf(`
[mappings.messages]
source = %q
[mappings.messages.bind.month]
type = "Month"
props = { label = "text" }
missing = "create"

[extractions.conversations]
documents = ["set-conv"]
[extractions.conversations.types.Month]
props = ["label"]
`, src("conn-slack", "messages")))
		s.versions["v1"].DocumentSetIDs = &[]string{"set-notes", "set-conv"}
		s.sharing["ada@example.com"] = shared("C1")
		s.grant(ada, "ont-1", "usage")
		return s
	}
	s := setup(t)
	before, err := sourceaccess.ReadSnapshot(ctx, s, "ws-1", nil)
	require.NoError(t, err)
	require.Equal(t, []access.Target{messages, events, access.DocumentSetTarget("set-conv"), setNotes}, before.Of(ada))

	preview := before.WithoutConnector("conn-slack", []string{"set-conv"})
	s.connectors, s.sets = s.connectors[:2], s.sets[:3] // DeleteConnector
	after, err := sourceaccess.ReadSnapshot(ctx, s, "ws-1", nil)
	require.NoError(t, err)
	assert.Equal(t, []access.Target{events, setNotes}, after.Of(ada), "its live sources, nothing of Slack")
	assert.Equal(t, []access.SubgraphState{access.SubgraphUnresolved{Sources: 2}}, statesOf(after.States()), "its messages and Conversations route")
	assert.Equal(t, after.Of(ada), preview.Of(ada), "the preview says what the deletion then does")
	assert.Equal(t, after.States(), preview.States())

	var asked int
	g, err := sourceaccess.New(s, people{asked: &asked}, now).Grants(ctx, access.Grantee{WorkspaceID: "ws-1", Principal: ada})
	require.NoError(t, err)
	part := g.Part(access.Holdings{
		Tables:    []access.TableRef{{ConnectorID: "conn-slack", Table: "messages"}, {ConnectorID: "posthog", Table: "events"}},
		Documents: []access.DocumentRef{{ID: "d1", Set: conv, Stream: "conversations", ExternalID: "C1:2026-11-01"}, {ID: "d2", Set: access.SetRef{SetID: "set-notes"}}},
	})
	assert.Equal(t, []access.TableRef{{ConnectorID: "posthog", Table: "events"}}, part.Tables)
	assert.Equal(t, []string{"d2"}, part.Documents)
	assert.Empty(t, part.Rows)
}

// Grants read just before a connector is deleted give nothing of it: what
// they give is checked against the connectors live as they are used.
func TestSourceGrantsOfADeletedConnector(t *testing.T) {
	ctx := context.Background()
	for _, target := range []access.Target{access.ConnectorTarget("conn-slack"), access.TableTarget("conn-slack", "messages"), access.DocumentSetTarget("set-conv")} {
		s := newStore(target, access.ConnectorTarget("conn-stripe"))
		s.connectors = s.connectors[:1] // DeleteConnector, its grants read before
		g, err := sourceaccess.New(s, nil, now).Grants(ctx, access.Grantee{WorkspaceID: "ws-1", Principal: key})
		require.NoError(t, err)
		assert.False(t, g.ReadsTable(access.TableRef{ConnectorID: "conn-slack", Table: "messages"}), "%v", target)
		assert.False(t, g.ReachesSet(conv), "%v", target)
		assert.True(t, g.CoversTable(access.TableRef{ConnectorID: "conn-stripe", Table: "customers"}), "%v: a live connector", target)
	}
}

// An uploaded set deleted is given by no subgraph; its named route counts
// unresolved, a route reading every set reads the others.
func TestTargetsAfterASetIsDeleted(t *testing.T) {
	ctx := context.Background()
	s := splitStore(t)
	s.versions["v1"].DocumentSetIDs = &[]string{"set-notes", "set-contracts"}
	s.sets = slices.DeleteFunc(s.sets, func(set *model.FoundryDocumentSet) bool { return set.ID == "set-contracts" })
	s.grant(ada, "ont-1", "core")
	s.grant(ada, "ont-1", "usage")
	targets, states, err := sourceaccess.Targets(ctx, s, "ws-1", []access.Principal{ada})
	require.NoError(t, err)
	assert.Equal(t, []access.Target{events, setNotes}, targets)
	assert.Equal(t, []access.SubgraphState{access.SubgraphUnresolved{Sources: 1}, access.SubgraphActive{}}, statesOf(states))
}

// A grant that can't be expanded gives nothing, never everything.
func TestTargetsFailClosed(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, s *fakeStore)
		want  access.SubgraphState
	}{
		{"no current load", func(_ *testing.T, s *fakeStore) { s.current = nil }, access.SubgraphNoCurrentLoad{}},
		{"a subgraph the version doesn't declare", func(_ *testing.T, s *fakeStore) { s.subgraphGrants[0].Ref.Subgraph = "ops" },
			access.SubgraphNotInVersion{}},
		{"a version that declares no subgraphs", func(t *testing.T, s *fakeStore) {
			s.versions["v1"] = splitVersion(t, "v1", "ont-1", "gen-1", "[types.Account]\ndescription = \"A customer.\"\n", "")
			s.versions["v1"].Subgraphs = nil
		}, access.SubgraphNotInVersion{}},
		{"a Definition v1", func(_ *testing.T, s *fakeStore) { s.versions["v1"].Format = model.OntologyFormatFoundryV1 }, access.SubgraphNotInVersion{}},
		{"files that don't parse", func(t *testing.T, s *fakeStore) {
			s.versions["v1"] = splitVersion(t, "v1", "ont-1", "gen-1", "[subgraphs.billing", "")
		}, access.SubgraphUnreadable{}},
		{"a route whose documents aren't sets", func(t *testing.T, s *fakeStore) {
			s.versions["v1"] = splitVersion(t, "v1", "ont-1", "gen-1", splitOntology,
				splitMappings("billing")+"\n[extractions.odd]\ndocuments = 3\n[extractions.odd.types.Invoice]\ncreate = true\n")
		}, access.SubgraphUnreadable{}},
		{"a writer spanning two subgraphs", func(t *testing.T, s *fakeStore) {
			s.versions["v1"] = splitVersion(t, "v1", "ont-1", "gen-1", splitOntology, splitMappings("billing")+`
[mappings.both]
source = "doc-orders"
[mappings.both.bind.invoice]
type = "Invoice"
props = { total = "total" }
missing = "create"
[mappings.both.bind.month]
type = "Month"
props = { label = "label" }
missing = "create"
`)
		}, access.SubgraphUnreadable{}},
		{"a definition that isn't JSON", func(_ *testing.T, s *fakeStore) { s.versions["v1"].Definition = json.RawMessage(`[`) },
			access.SubgraphUnreadable{}},
		{"a current load at a version the store doesn't have", func(_ *testing.T, s *fakeStore) { s.current["ont-1"] = "v-missing" },
			access.SubgraphUnreadable{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := splitStore(t)
			s.grant(ada, "ont-1", "billing")
			tc.setup(t, s)
			targets, states, err := sourceaccess.Targets(ctx, s, "ws-1", []access.Principal{ada})
			require.NoError(t, err)
			assert.Empty(t, targets)
			assert.Equal(t, []access.SubgraphState{tc.want}, statesOf(states))
		})
	}
}

// A version whose current load moves to another version changes what each
// grant gives, and no grant changes.
func TestTargetsFollowTheCurrentLoad(t *testing.T) {
	ctx := context.Background()
	s := splitStore(t)
	s.versions["v2"] = splitVersion(t, "v2", "ont-1", "gen-1", splitOntology, splitMappings("core"))
	s.grant(ada, "ont-1", "billing")
	s.grant(bob, "ont-1", "core")
	rows := slices.Clone(s.subgraphGrants)
	read := func(p access.Principal) []access.Target {
		targets, _, err := sourceaccess.Targets(ctx, s, "ws-1", []access.Principal{p})
		require.NoError(t, err)
		return targets
	}
	assert.Contains(t, read(ada), invoices)
	assert.NotContains(t, read(bob), invoices)

	s.current["ont-1"] = "v2" // SetCurrentFoundryLoad
	assert.NotContains(t, read(ada), invoices, "billing's grantee stops reading invoices")
	assert.Contains(t, read(bob), invoices, "core's starts")
	assert.Equal(t, rows, s.subgraphGrants, "no grant changed")
}

// Several ontologies' grants are read in one call: one current-load read,
// one read of every table file and of what is live, each version (its subgraphs list, then the
// whole) once, then from the cache.
func TestTargetsReadEachVersionOnce(t *testing.T) {
	ctx := context.Background()
	s := splitStore(t)
	s.versions["v-other"] = splitVersion(t, "v-other", "ont-2", "gen-1", splitOntology, splitMappings("billing"))
	s.current["ont-2"] = "v-other"
	s.grant(ada, "ont-1", "billing")
	s.grant(ada, "ont-1", "core")
	s.grant(ada, "ont-2", "usage")
	r := sourceaccess.New(s, nil, now)
	targets, states, err := r.Targets(ctx, "ws-1", []access.Principal{ada})
	require.NoError(t, err)
	assert.Equal(t, []access.Target{customers, invoices, setDeals, setOrders, events, setNotes}, targets)
	assert.Len(t, states, 3)
	assert.Equal(t, map[string]int{"grants": 1, "subgraph grants": 1, "current": 1, "subgraphs": 2, "version": 2, "generation": 2, "documents": 1,
		"connectors": 1, "sets": 1}, s.asked)

	// The same call reads nothing again, whatever the principals' order, and
	// hands out copies.
	targets[0] = checks
	again, _, err := r.Targets(ctx, "ws-1", []access.Principal{ada, ada})
	require.NoError(t, err)
	assert.Equal(t, customers, again[0])
	assert.Equal(t, 1, s.asked["grants"])

	// Another call reads the grants and loads again, never the versions.
	_, _, err = sourceaccess.New(s, nil, now).Targets(ctx, "ws-1", []access.Principal{ada})
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"grants": 2, "subgraph grants": 2, "current": 2, "subgraphs": 2, "version": 2, "generation": 2, "documents": 2,
		"connectors": 2, "sets": 2}, s.asked)
}

// Grants (what every check of a grantee reads) are built from the effective
// targets: a subgraph-only grantee reads its subgraph's tables.
func TestGrantsHoldWhatSubgraphGrantsGive(t *testing.T) {
	ctx := context.Background()
	s := splitStore(t)
	s.grant(key, "ont-1", "billing")
	g, err := sourceaccess.New(s, nil, now).Grants(ctx, access.Grantee{WorkspaceID: "ws-1", Principal: key})
	require.NoError(t, err)
	assert.True(t, g.CoversTable(access.TableRef{ConnectorID: "stripe", Table: "invoices"}))
	assert.False(t, g.CoversTable(access.TableRef{ConnectorID: "stripe", Table: "customers"}))
	assert.True(t, g.CoversSet(access.SetRef{SetID: "set-orders"}))
}

func TestTargetsSayWhyTheyCantBeRead(t *testing.T) {
	ctx := context.Background()
	for _, read := range []string{"grants", "subgraph grants", "current", "version", "generation", "documents", "connectors", "sets"} {
		t.Run(read, func(t *testing.T) {
			s := splitStore(t)
			s.grant(ada, "ont-1", "billing")
			s.err[read] = errors.New("down")
			_, _, err := sourceaccess.Targets(ctx, s, "ws-1", []access.Principal{ada})
			require.ErrorContains(t, err, "down")
			assert.NotErrorIs(t, err, sourceaccess.ErrSubgraphsUnreadable)
			_, err = sourceaccess.New(s, nil, now).Grants(ctx, access.Grantee{WorkspaceID: "ws-1", Principal: ada})
			require.ErrorContains(t, err, "down", "nor are grants")
		})
	}
	t.Run("a failed read is not kept", func(t *testing.T) {
		s := splitStore(t)
		s.grant(ada, "ont-1", "billing")
		s.err["generation"] = errors.New("down")
		_, _, err := sourceaccess.Targets(ctx, s, "ws-1", []access.Principal{ada})
		require.Error(t, err)
		delete(s.err, "generation")
		targets, _, err := sourceaccess.Targets(ctx, s, "ws-1", []access.Principal{ada})
		require.NoError(t, err)
		assert.Equal(t, []access.Target{invoices, setOrders}, targets)
	})
	t.Run("a version not found is read again", func(t *testing.T) {
		s := splitStore(t)
		s.grant(ada, "ont-1", "billing")
		v := s.versions["v1"]
		delete(s.versions, "v1")
		_, states, err := sourceaccess.Targets(ctx, s, "ws-1", []access.Principal{ada})
		require.NoError(t, err)
		assert.Equal(t, []access.SubgraphState{access.SubgraphUnreadable{}}, statesOf(states))
		s.versions["v1"] = v
		targets, _, err := sourceaccess.Targets(ctx, s, "ws-1", []access.Principal{ada})
		require.NoError(t, err)
		assert.Equal(t, []access.Target{invoices, setOrders}, targets)
	})
	t.Run("an unreadable version is kept so", func(t *testing.T) {
		s := splitStore(t)
		s.versions["v1"] = splitVersion(t, "v1", "ont-1", "gen-1", "[subgraphs.billing", "")
		s.grant(ada, "ont-1", "billing")
		for range 2 {
			_, _, err := sourceaccess.Targets(ctx, s, "ws-1", []access.Principal{ada})
			require.NoError(t, err)
		}
		assert.Equal(t, 1, s.asked["version"])
	})
}

// liveIn is what s has live.
func liveIn(t *testing.T, s *fakeStore) sourceaccess.Live {
	t.Helper()
	live, err := sourceaccess.ReadLive(context.Background(), s, "ws-1")
	require.NoError(t, err)
	return live
}

// VersionClaims is what a version's subgraphs read, of what is live.
func TestVersionClaims(t *testing.T) {
	ctx := context.Background()
	s := splitStore(t)
	v, err := sourceaccess.VersionClaims(ctx, s, liveIn(t, s), "ws-1", "ont-1", "v1")
	require.NoError(t, err)
	require.NotNil(t, v.Members)
	assert.False(t, v.Enriches)
	assert.Equal(t, []access.Target{setDeals}, v.Claims.Expand(access.Subgraphs("core")))

	none, err := sourceaccess.VersionClaims(ctx, s, sourceaccess.Live{}, "ws-1", "ont-1", "v1")
	require.NoError(t, err)
	assert.Empty(t, none.Claims.Expand(access.Subgraphs("billing", "core", "usage")), "nothing live, nothing given")

	s.versions["v-enriched"] = splitVersion(t, "v-enriched", "ont-1", "gen-1", splitOntology,
		splitMappings("billing")+"\n[enrichments.people]\ntype = \"Account\"\nclues = { email = \"name\" }\n")
	enriched, err := sourceaccess.VersionClaims(ctx, s, liveIn(t, s), "ws-1", "ont-1", "v-enriched")
	require.NoError(t, err)
	assert.True(t, enriched.Enriches)
	for _, set := range enriched.Claims.By {
		assert.NotEmpty(t, set)
	}
	assert.NotContains(t, enriched.Claims.Expand(access.Subgraphs("billing", "core", "usage")), access.EnrichmentTarget())

	_, err = sourceaccess.VersionClaims(ctx, s, liveIn(t, s), "ws-1", "ont-1", "v-missing")
	assert.ErrorIs(t, err, sourceaccess.ErrSubgraphsUnreadable)
	_, err = sourceaccess.VersionClaims(ctx, s, liveIn(t, s), "ws-1", "ont-2", "v1")
	assert.ErrorIs(t, err, sourceaccess.ErrSubgraphsUnreadable, "another ontology's version")
	s.err["documents"] = errors.New("down")
	_, err = sourceaccess.VersionClaims(ctx, s, liveIn(t, s), "ws-1", "ont-1", "v1")
	assert.ErrorContains(t, err, "down")
	s.err["version"] = errors.New("down")
	_, err = sourceaccess.VersionClaims(ctx, s, liveIn(t, s), "ws-1", "ont-1", "v-new")
	assert.ErrorContains(t, err, "down")
}

// The cache keeps the newest versions read, at most its cap.
func TestVersionCacheKeepsTheNewest(t *testing.T) {
	ctx := context.Background()
	s := splitStore(t)
	for i := range sourceaccess.VersionCacheCap + 3 {
		id := fmt.Sprintf("v-%d", i)
		s.versions[id] = splitVersion(t, id, "ont-1", "gen-1", splitOntology, splitMappings("billing"))
		_, err := sourceaccess.VersionClaims(ctx, s, liveIn(t, s), "ws-1", "ont-1", id)
		require.NoError(t, err)
	}
	assert.Equal(t, sourceaccess.VersionCacheCap, sourceaccess.CachedVersions())
	before := s.asked["version"]
	_, err := sourceaccess.VersionClaims(ctx, s, liveIn(t, s), "ws-1", "ont-1", fmt.Sprintf("v-%d", sourceaccess.VersionCacheCap+2))
	require.NoError(t, err)
	assert.Equal(t, before, s.asked["version"], "the newest is kept")
	_, err = sourceaccess.VersionClaims(ctx, s, liveIn(t, s), "ws-1", "ont-1", "v-0")
	require.NoError(t, err)
	assert.Equal(t, before+1, s.asked["version"], "the oldest was dropped")
}

// A version that declares no subgraphs is known so by its stored list: its
// files are never read and it isn't kept, so whole versions never push split
// ones out of the cache.
func TestWholeVersionsAreNotRead(t *testing.T) {
	ctx := context.Background()
	s := splitStore(t)
	s.versions["v-whole"] = splitVersion(t, "v-whole", "ont-1", "gen-1", "[types.Account]\ndescription = \"A customer.\"\n", "")
	s.versions["v-whole"].Subgraphs = nil
	cached := sourceaccess.CachedVersions()
	for range 2 {
		v, err := sourceaccess.VersionClaims(ctx, s, liveIn(t, s), "ws-1", "ont-1", "v-whole")
		require.NoError(t, err)
		assert.Nil(t, v.Members)
		assert.Empty(t, v.Claims.By)
	}
	assert.Zero(t, s.asked["version"], "its files aren't read")
	assert.Equal(t, 2, s.asked["subgraphs"], "its list is read each time, uncached")
	assert.Equal(t, cached, sourceaccess.CachedVersions(), "nothing is kept")
}

// A snapshot works out each ontology's claims once, however many rows,
// principals and changes read them, and a change's snapshot works them out
// again as it leaves them.
func TestSnapshotClaimsOnce(t *testing.T) {
	ctx := context.Background()
	s := splitStore(t)
	s.grant(ada, "ont-1", "billing")
	s.grant(key, "ont-1", "core")
	snap, err := sourceaccess.ReadSnapshot(ctx, s, "ws-1", nil)
	require.NoError(t, err)
	first := snap.Claims("ont-1")
	require.NotEmpty(t, first.By)
	for range 3 {
		snap.States()
		snap.All()
	}
	again := snap.Claims("ont-1")
	assert.Equal(t, fmt.Sprintf("%p", first.By), fmt.Sprintf("%p", again.By), "the same claims, not rebuilt")
	all := access.Subgraphs("billing", "core", "usage")
	assert.Contains(t, first.Expand(all), invoices)
	gone := snap.WithoutConnector("stripe", nil)
	assert.NotContains(t, gone.Claims("ont-1").Expand(all), invoices, "the change's own claims")
	assert.Equal(t, first, snap.Claims("ont-1"), "the snapshot it came from is as it was")
	assert.Empty(t, snap.Claims("ont-none").By, "an ontology it read nothing of")
}
