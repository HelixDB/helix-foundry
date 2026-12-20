package foundryaskworker

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/access"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// A key that holds only billing's subgraph of a split version asks through
// what billing gives at the current load: Stripe's customers, which billing's
// mapping reads, and not the deals table core's reads.
func TestSubgraphGranteeQuestions(t *testing.T) {
	h, q := billingGrantee(t)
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

// A grantee holding part of the load picks among the subgraphs its grants
// give, which the engine takes beside its visibility: its pick is asked
// only, sent or followed from its thread, and a pick of one it no longer
// holds a grant of routes from it instead.
func TestSubgraphGranteePicks(t *testing.T) {
	for _, tc := range []struct {
		name   string
		sent   model.QuestionScope
		thread []model.ThreadScopeRow
		want   string
	}{
		{name: "its pick, sent", sent: pick(t, "billing"), want: `{"only":["billing"]}`},
		// Its own earlier question, of what it held then (as now): a thread's
		// row is a grantee's only while its grants keep what that turn read.
		{name: "its thread's pick", thread: []model.ThreadScopeRow{{ID: "q-1", LoadID: "load-1", Scope: pick(t, "billing"),
			Seen: &access.Inputs{Tables: []access.TableRef{{ConnectorID: "conn-1", Table: "customers"}}}}},
			want: `{"only":["billing"]}`},
		{name: "a pick of a subgraph it holds no grant of", sent: pick(t, "core"), want: `{"route":{"start":["core"]}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, q := billingGrantee(t)
			h.task.runner.cfg.Foundry.Ontology.SplitSubgraphs = true
			q.Scope = tc.sent
			h.store.threadScopes = tc.thread
			if settled := h.run(t, q); len(settled) != 1 || settled[0].Status != model.FoundryQuestionAnswered {
				t.Fatalf("settled %+v", settled)
			}
			if got := askedScope(t, h); got != tc.want {
				t.Fatalf("scope %s, want %s", got, tc.want)
			}
		})
	}
}

// billingGrantee is the part harness's question asked by a key that holds
// only billing's subgraph of a version split into billing (Stripe's
// customers) and core (a deals table of a connector gone).
func billingGrantee(t *testing.T) (*harness, *model.FoundryQuestion) {
	t.Helper()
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
	return h, q
}

// A grantee holding part of a split version's load by source grants alone
// is told of none of its subgraphs, so it asks the version whole: the
// engine is sent its ontology.toml with no subgraph in it and no scope,
// whatever it was sent, so no route, scope record,
// event or prompt names one. Holding a subgraph's grant, or all of the
// load, it asks the version split, as stored, told (holding part of it) of
// the subgraphs its grants give, so the engine names no other.
func TestSourceGranteeAsksWhole(t *testing.T) {
	for _, tc := range []struct {
		name  string
		grant func(h *harness, q *model.FoundryQuestion)
		whole bool
		scope string
		// told are the subgraphs its visibility tells it of: the engine
		// names no other, and reads the version whole where what it holds
		// shows another.
		told []string
	}{
		{name: "source grants alone", whole: true, scope: "", grant: func(h *harness, q *model.FoundryQuestion) {
			h.store.subgraphGrants = nil
			h.store.grants = []model.FoundryAccessGrant{{WorkspaceID: "ws-1", Principal: *q.Grantee, Target: access.TableTarget("conn-1", "customers")}}
		}},
		{name: "a subgraph's grant", scope: `{"all":{}}`, told: []string{"billing"}, grant: func(*harness, *model.FoundryQuestion) {}},
		// A load of Stripe's customers alone, which a workspace grant holds whole.
		{name: "all of the load", scope: `{"all":{}}`, grant: func(h *harness, q *model.FoundryQuestion) {
			h.store.subgraphGrants = nil
			h.store.grants = []model.FoundryAccessGrant{{WorkspaceID: "ws-1", Principal: *q.Grantee, Target: access.WorkspaceTarget()}}
			customers := []access.TableRef{{ConnectorID: "conn-1", Table: "customers"}}
			h.store.currentLoads["ont-1"] = model.FoundryLoadInputs{LoadID: "load-1", VersionID: "ver-3", Inputs: access.Inputs{Tables: customers}}
			h.store.holdings["load-1"] = access.Holdings{Tables: customers}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, q := billingGrantee(t)
			h.task.runner.cfg.Foundry.Ontology.SplitSubgraphs = true
			tc.grant(h, q)
			q.Scope = model.ScopeAll{}
			if settled := h.run(t, q); len(settled) != 1 || settled[0].Status != model.FoundryQuestionAnswered {
				t.Fatalf("settled %+v", settled)
			}
			req := askedWithin(t, h)
			var def ontologyagent.Definition
			if err := json.Unmarshal(h.store.version.Definition, &def); err != nil {
				t.Fatal(err)
			}
			named := strings.Contains(req.OntologyTOML, "subgraph")
			switch {
			case tc.whole && (named || !strings.Contains(req.OntologyTOML, "[types.Customer]") || !strings.Contains(req.OntologyTOML, "[types.Deal]")):
				t.Fatalf("asked of\n%s\nwant it whole", req.OntologyTOML)
			case !tc.whole && req.OntologyTOML != def.OntologyTOML:
				t.Fatalf("asked of\n%s\nwant it as stored", req.OntologyTOML)
			}
			if got := askedScope(t, h); got != tc.scope {
				t.Fatalf("scope %s, want %s", got, tc.scope)
			}
			if req.Visibility == nil || !slices.Equal(req.Visibility.Subgraphs, tc.told) {
				t.Fatalf("visibility %+v, want told of %v", req.Visibility, tc.told)
			}
		})
	}
}
