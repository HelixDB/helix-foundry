package ontologyagent

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/ontologyagent/contracttest"
	agentv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/ontology_agent/v1"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// scopedBaseDef is a split base: core's Customer, with the verdict and card
// its gate earned, and sales's Order.
func scopedBaseDef(t *testing.T, status StatusKind) Definition {
	t.Helper()
	def := Definition{
		Format: string(model.OntologyFormatAgentBundle), Status: status,
		OntologyTOML: "version = \"draft\"\n\n[subgraphs.core]\n\n[subgraphs.sales]\nuses = [\"core\"]\n", MappingsTOML: "",
		Draft: json.RawMessage(`{"ontology_toml":"","mappings_toml":"","draft":{"rev":1,"items":{` +
			`"type.Customer":{"toml":"[types.Customer]\n","status":"approved","rationale":"r","serves":[],"evidence_ids":["ev_1"],` +
			`"basis":null,"pending":null,"verdict":"essential","card":{"examples":["Acme"]},"lint":[]},` +
			`"type.Order":{"toml":"[types.Order]\n","status":"approved","rationale":"r","serves":[],"evidence_ids":[],"basis":null,` +
			`"pending":null,"lint":[]}},"left_out":[]}}`),
		Questions: json.RawMessage(`[]`), Rules: &RuleCounts{Count: 1, Evaluated: 1},
	}
	return def
}

// scopedResult is a scoped turn's result whose draft holds items and whose
// scoped is scoped.
func scopedResult(items, scoped string) string {
	return `{"status":"done","state":{"draft_rev":2},"draft":{"ontology_toml":"version = \"draft\"\n","mappings_toml":"",` +
		`"draft":{"rev":2,"items":` + items + `,"left_out":[],"questions":[]}},"bundle":null,"summary":"drafted sales",` +
		`"rules":{"count":1,"evaluated":1},"scoped":` + scoped + `,` +
		`"usage":{"input":100,"cache_read":0,"cache_write":0,"output":50,"usd":0.25}}`
}

// carriedCustomer is core's Customer as a scoped turn returns it: its
// verdict carried, no card, no evidence.
const carriedCustomer = `"type.Customer":{"toml":"[types.Customer]\n","status":"approved","rationale":"r","serves":[],"evidence_ids":[],` +
	`"basis":null,"pending":null,"verdict":"essential","card":null,"lint":[]}`

// newOrder is sales's Order as the turn redrafted it.
const newOrder = `"type.Order":{"toml":"[types.Order]\ntotal = \"decimal\"\n","status":"approved","rationale":"r2","serves":[],` +
	`"evidence_ids":["ev_9"],"basis":null,"pending":null,"lint":[]}`

// scopedHarness is a harness whose workspace has orders and invoices
// synced beside customers, two document sets, and the split base v1, with
// a plan step of sales over it: orders and set-own its own, customers its
// interface.
func scopedHarness(t *testing.T, scripts ...script) (*harness, *model.OntologyGeneration, Definition) {
	t.Helper()
	h := newHarness(t, scripts...)
	for _, name := range []string{"orders", "invoices"} {
		h.store.tables = append(h.store.tables, &model.ConnectorTable{ConnectorID: "conn-1", WorkspaceID: "ws-1", TableName: name, S3Key: snapshotKey})
	}
	h.store.sets = map[string]*model.FoundryDocumentSet{
		"set-own":   {ID: "set-own", WorkspaceID: "ws-1", Name: "Orders notes"},
		"set-other": {ID: "set-other", WorkspaceID: "ws-1", Name: "Support"},
	}
	base := scopedBaseDef(t, StatusDone)
	stopped := scopedBaseDef(t, StatusBudgetExhausted)
	h.store.versions = map[string]*model.OntologyVersion{
		"v1":      {ID: "v1", OntologyID: "ont-1", Format: model.OntologyFormatAgentBundle, Definition: mustJSON(t, base)},
		"stopped": {ID: "stopped", OntologyID: "ont-1", Format: model.OntologyFormatAgentBundle, Definition: mustJSON(t, stopped)},
	}
	gen := generation()
	orders, customers := TableSourceID("conn-1", "orders"), TableSourceID("conn-1", "customers")
	gen.Input.Tables = []model.OntologyGenerationTable{{ConnectorID: "conn-1", Table: "customers"}, {ConnectorID: "conn-1", Table: "orders"},
		{ConnectorID: "conn-1", Table: "invoices"}}
	gen.Input.DocumentSetIDs = []string{"set-own", "set-other"}
	gen.Input.BaseVersionID = "v1"
	gen.Input.Plan = &model.OntologyPlanStep{PlanID: "plan-1", Entry: 1, Mode: model.PlanStepRedraft}
	gen.Input.Scope = &model.OntologyScope{Subgraph: "sales", Description: "Orders and their lines.", Uses: []string{"core"},
		Sources: []string{orders, "set-own"}, Interface: []string{customers},
		Bridges:    []model.OntologyScopeBridge{{From: orders, To: customers, Columns: [][2]string{{"customer_id", "id"}}}},
		Dependents: []model.OntologyScopeDependent{{Name: "support", Description: "Tickets."}}}
	return h, gen, base
}

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// scopedSHA is the hash of def's scoped base.
func scopedSHA(t *testing.T, def Definition) string {
	t.Helper()
	base, err := BaseOf(def, true)
	if err != nil {
		t.Fatal(err)
	}
	return base.SHA256
}

func TestScopedTurn(t *testing.T) {
	ctx := context.Background()
	orders, customers := TableSourceID("conn-1", "orders"), TableSourceID("conn-1", "customers")

	// A plan step's turn is sent its own sources and its interface's, over
	// its base with the verdicts it carries, and its stored draft keeps the
	// base's items of other subgraphs as stored.
	t.Run("drafts its subgraph over its base", func(t *testing.T) {
		h, gen, base := scopedHarness(t, nil) // its script is set once the base's hash is known
		sha := scopedSHA(t, base)
		h.agent.scripts = []script{func(stream agentv1.Agent_TurnServer) error {
			return send(stream, testEvents, scopedResult(`{`+carriedCustomer+`,`+newOrder+`}`,
				`{"subgraph":"sales","base_sha256":"`+sha+`","owned":["type.Order"],"removed":[],"wanted":{"exports":[{"subgraph":"core","type":"Address"}]}}`))
		}}
		result, err := h.generator.Run(ctx, gen, h.report)
		if err != nil {
			t.Fatal(err)
		}
		request := h.agent.calls()[0]
		if err := contracttest.Validate(t, contracttest.Schema(t, "turn_request.json"), []byte(request)); err != nil {
			t.Fatalf("request %s: %v", request, err)
		}
		var req struct {
			Sources []struct {
				ID string `json:"id"`
			} `json:"sources"`
			Input struct {
				Start struct {
					Base  *Base           `json:"base"`
					Scope json.RawMessage `json:"scope"`
				} `json:"start"`
			} `json:"input"`
		}
		if err := json.Unmarshal([]byte(request), &req); err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, s := range req.Sources {
			ids = append(ids, s.ID)
		}
		if want := []string{customers, orders, "set-own"}; !slices.Equal(ids, want) {
			t.Fatalf("sent %v, want only the scope's own and interface sources %v", ids, want)
		}
		wantScope := `{"subgraph":"sales","description":"Orders and their lines.","uses":["core"],"sources":["` + orders + `","set-own"],` +
			`"interface":["` + customers + `"],"bridges":[{"from":"` + orders + `","to":"` + customers + `","columns":[["customer_id","id"]]}],` +
			`"dependents":[{"name":"support","description":"Tickets."}]}`
		if string(req.Input.Start.Scope) != wantScope {
			t.Fatalf("scope = %s\nwant    %s", req.Input.Start.Scope, wantScope)
		}
		review := req.Input.Start.Base.ReviewJSON
		if req.Input.Start.Base.SHA256 != sha || !strings.Contains(review, `"pending":null,"verdict":"essential","lint":[]`) ||
			strings.Contains(review, "card") || strings.Contains(review, "Acme") {
			t.Fatalf("the base carries its verdicts and no card: %s", review)
		}
		for _, p := range h.reported() {
			if p.Tables != 1 {
				t.Fatalf("progress counts %d tables, want the step's own one: %+v", p.Tables, p)
			}
		}
		var def struct {
			Scoped *Scoped `json:"scoped"`
			Draft  struct {
				Draft struct {
					Items map[string]json.RawMessage `json:"items"`
				} `json:"draft"`
			} `json:"draft"`
		}
		if err := json.Unmarshal(result.Definition, &def); err != nil {
			t.Fatal(err)
		}
		if def.Scoped == nil || def.Scoped.Subgraph != "sales" || string(def.Scoped.Wanted) != `{"exports":[{"subgraph":"core","type":"Address"}]}` {
			t.Fatalf("scoped = %+v", def.Scoped)
		}
		customer, order := string(def.Draft.Draft.Items["type.Customer"]), string(def.Draft.Draft.Items["type.Order"])
		if !strings.Contains(customer, `"card":{"examples":["Acme"]}`) || !strings.Contains(customer, `"evidence_ids":["ev_1"]`) {
			t.Fatalf("core's Customer isn't as the base stored it: %s", customer)
		}
		if !strings.Contains(order, `"evidence_ids":["ev_9"]`) || !strings.Contains(order, `total = \"decimal\"`) {
			t.Fatalf("sales's Order isn't as the turn drafted it: %s", order)
		}
		if result.SpentUSDMicros != 250_000 {
			t.Fatalf("spent %d", result.SpentUSDMicros)
		}
	})

	// The engine checked the turn; a result that changed another subgraph's
	// item anyway is Helix's bug, and stores nothing.
	t.Run("a turn that changed another subgraph fails", func(t *testing.T) {
		h, gen, base := scopedHarness(t, nil)
		sha := scopedSHA(t, base)
		changed := strings.Replace(carriedCustomer, `[types.Customer]\n`, `[types.Customer]\nname = \"string\"\n`, 1)
		h.agent.scripts = []script{func(stream agentv1.Agent_TurnServer) error {
			return send(stream, testEvents, scopedResult(`{`+changed+`,`+newOrder+`}`,
				`{"subgraph":"sales","base_sha256":"`+sha+`","owned":["type.Order"],"removed":[]}`))
		}}
		result, err := h.generator.Run(ctx, gen, h.report)
		f := asFailure(t, err)
		if !f.Permanent || f.Message != "internal: scoped turn changed type.Customer" || result.Definition != nil {
			t.Fatalf("failure %+v, definition %s", f, result.Definition)
		}
	})

	// A step never drafts without its base, which would drop every other
	// subgraph: a base that is gone or never finished fails it before any
	// turn.
	for name, version := range map[string]string{"a base that is gone": "v-gone", "a base that never finished": "stopped"} {
		t.Run(name+" fails the step", func(t *testing.T) {
			h, gen, _ := scopedHarness(t, respond(`"done"`))
			gen.Input.BaseVersionID = version
			_, err := h.generator.Run(ctx, gen, h.report)
			f := asFailure(t, err)
			if !f.Permanent || f.Message != BaseUnreadMessage || len(h.agent.calls()) != 0 {
				t.Fatalf("failure %+v after %d turns", f, len(h.agent.calls()))
			}
		})
	}

	// A scope the engine refuses (here an interface mapping whose source
	// changed) fails in its words, and is never retried from the sources
	// alone as a whole draft's refused base is.
	t.Run("a scope the engine refuses fails in its words", func(t *testing.T) {
		invalid := `{"invalid_input":{"errors":[{"item":"mapping.customers","kind":"invalid","message":"scope.interface: mapping.customers no longer fits the sources sent: column email is gone",` +
			`"hint":"Its source changed since subgraph ` + "`core`" + ` was drafted: redraft subgraph ` + "`core`" + ` first, then this subgraph."}]}}`
		h, gen, _ := scopedHarness(t, respond(invalid))
		_, err := h.generator.Run(ctx, gen, h.report)
		f := asFailure(t, err)
		want := "scope.interface: mapping.customers no longer fits the sources sent: column email is gone. Its source changed since subgraph `core` " +
			"was drafted: redraft subgraph `core` first, then this subgraph."
		if !f.Permanent || f.Message != want || len(h.agent.calls()) != 1 {
			t.Fatalf("failure %q after %d turns", f.Message, len(h.agent.calls()))
		}
	})

	// The engine failing a scoped turn (4.49.0's frozen check) fails the
	// step for good, its reason kept for the hold's copy and the logs.
	t.Run("a turn the engine fails keeps its reason", func(t *testing.T) {
		h, gen, _ := scopedHarness(t, respond(`{"failed":{"error":"internal: a scoped turn changed items outside sales"}}`))
		_, err := h.generator.Run(ctx, gen, h.report)
		f := asFailure(t, err)
		if !f.Permanent || f.Message != "the ontology agent failed the draft: internal: a scoped turn changed items outside sales" ||
			!strings.Contains(f.Err.Error(), "changed items outside sales") || len(h.agent.calls()) != 1 {
			t.Fatalf("failure %+v after %d turns", f, len(h.agent.calls()))
		}
	})

	t.Run("a base refused another way is never dropped", func(t *testing.T) {
		h, gen, _ := scopedHarness(t, respond(`{"invalid_input":{"errors":[{"item":"type.Customer","kind":"invalid","message":"the base's item doesn't render"}]}}`))
		_, err := h.generator.Run(ctx, gen, h.report)
		f := asFailure(t, err)
		if !f.Permanent || f.Message != "the ontology agent refused the request" || len(h.agent.calls()) != 1 {
			t.Fatalf("failure %+v after %d turns", f, len(h.agent.calls()))
		}
	})

	t.Run("a scope that isn't a request fails in its words", func(t *testing.T) {
		h, gen, _ := scopedHarness(t, func(agentv1.Agent_TurnServer) error {
			return status.Error(codes.InvalidArgument, "request_json is not a TurnRequest: scope.subgraph `all` is reserved at line 1 column 90")
		})
		_, err := h.generator.Run(ctx, gen, h.report)
		f := asFailure(t, err)
		if !f.Permanent || f.Message != "scope.subgraph `all` is reserved at line 1 column 90" {
			t.Fatalf("failure %+v", f)
		}
	})

	// A plan's first step over an ontology with no version drafts its
	// subgraph alone, every item its own.
	t.Run("a first step drafts without a base", func(t *testing.T) {
		h, gen, _ := scopedHarness(t, func(stream agentv1.Agent_TurnServer) error {
			return send(stream, testEvents, scopedResult(`{`+newOrder+`}`, `{"subgraph":"sales","base_sha256":null,"owned":["type.Order"],"removed":[]}`))
		})
		gen.Input.BaseVersionID, gen.Input.Scope.Uses = "", nil
		result, err := h.generator.Run(ctx, gen, h.report)
		if err != nil {
			t.Fatal(err)
		}
		request := h.agent.calls()[0]
		if err := contracttest.Validate(t, contracttest.Schema(t, "turn_request.json"), []byte(request)); err != nil {
			t.Fatalf("request %s: %v", request, err)
		}
		if strings.Contains(request, `"base"`) || !strings.Contains(request, `"uses":[]`) || result.Definition == nil {
			t.Fatalf("request %s", request)
		}
	})
}

func TestAssertScoped(t *testing.T) {
	base := scopedBaseDef(t, StatusDone)
	sha := scopedSHA(t, base)
	turn := func(items, scoped string) TurnResult {
		t.Helper()
		r, err := DecodeTurnResult([]byte(scopedResult(items, scoped)))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	own := func(owned, removed string) string {
		return fmt.Sprintf(`{"subgraph":"sales","base_sha256":"%s","owned":%s,"removed":%s}`, sha, owned, removed)
	}
	unscoped, err := DecodeTurnResult([]byte(testResult(`"done"`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		base *Definition
		turn TurnResult
		want string
	}{
		{"its own item changed", &base, turn(`{`+carriedCustomer+`,`+newOrder+`}`, own(`["type.Order"]`, `[]`)), ""},
		{"its own item removed", &base, turn(`{`+carriedCustomer+`}`, own(`[]`, `["type.Order"]`)), ""},
		{"no base, all its own", nil, turn(`{`+newOrder+`}`, `{"subgraph":"sales","base_sha256":null,"owned":["type.Order"],"removed":[]}`), ""},
		{"no scoped", &base, unscoped, "internal: the scoped turn's result says nothing of its subgraph"},
		{"another subgraph", &base, turn(`{`+carriedCustomer+`}`, `{"subgraph":"core","base_sha256":"`+sha+`","owned":[],"removed":[]}`),
			"internal: the scoped turn drafted core, not sales"},
		{"another base", &base, turn(`{`+carriedCustomer+`}`, `{"subgraph":"sales","base_sha256":"ab","owned":[],"removed":["type.Order"]}`),
			"internal: the scoped turn drafted over another base"},
		{"a base the step lacks", nil, turn(`{`+newOrder+`}`, own(`["type.Order"]`, `[]`)),
			"internal: the scoped turn drafted over a base, and its step has none"},
		{"another subgraph's item changed", &base,
			turn(`{`+strings.Replace(carriedCustomer, `[types.Customer]\n`, `[types.Client]\n`, 1)+`,`+newOrder+`}`, own(`["type.Order"]`, `[]`)),
			"internal: scoped turn changed type.Customer"},
		{"another subgraph's item dropped", &base, turn(`{`+newOrder+`}`, own(`["type.Order"]`, `[]`)), "internal: scoped turn changed type.Customer"},
		{"another subgraph's item added", &base,
			turn(`{`+carriedCustomer+`,`+newOrder+`,"type.Address":{"toml":"[types.Address]\n","status":"approved"}}`, own(`["type.Order"]`, `[]`)),
			"internal: scoped turn changed type.Address"},
		{"a removed item kept", &base, turn(`{`+carriedCustomer+`,`+newOrder+`}`, own(`[]`, `["type.Order"]`)),
			"internal: scoped turn changed type.Order"},
		{"an item both owned and removed", &base, turn(`{`+carriedCustomer+`}`, own(`["type.Order"]`, `["type.Order"]`)),
			"internal: scoped turn changed type.Order"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := AssertScoped(tc.base, "sales", tc.turn)
			if got := fmt.Sprint(err); tc.want == "" && err != nil || tc.want != "" && got != tc.want {
				t.Fatalf("AssertScoped = %v, want %q", err, tc.want)
			}
		})
	}
}

func ExampleAssertScoped() {
	base := Definition{OntologyTOML: "version = \"draft\"\n", Draft: json.RawMessage(`{"draft":{"items":{` +
		`"type.Customer":{"toml":"[types.Customer]\n","status":"approved"},"type.Order":{"toml":"[types.Order]\n","status":"approved"}}}}`)}
	bundle, _ := BaseOf(base, true)
	turn, _ := DecodeTurnResult([]byte(`{"status":"done","state":{},"draft":{"ontology_toml":"","mappings_toml":"","draft":{"rev":2,"items":{` +
		`"type.Customer":{"toml":"[types.Customer]\nname = \"string\"\n"},"type.Order":{"toml":"[types.Order]\n"}}}},` +
		`"scoped":{"subgraph":"sales","base_sha256":"` + bundle.SHA256 + `","owned":["type.Order"],"removed":[]},"usage":{}}`))
	fmt.Println(AssertScoped(&base, "sales", turn))
	// Output: internal: scoped turn changed type.Customer
}

func TestScopeRefusal(t *testing.T) {
	for invalid, want := range map[string]string{
		`{"errors":[{"message":"scope.base has unevaluated rules: draft it whole first","hint":"type.Order's rules are pending."}]}`:                            "scope.base has unevaluated rules: draft it whole first. type.Order's rules are pending.",
		`{"errors":[{"message":"scope.sources names x, which the request doesn't send"},{"message":"scope.uses names core, which the base doesn't declare."}]}`: "scope.sources names x, which the request doesn't send; scope.uses names core, which the base doesn't declare.",
		`{"errors":[{"item":"type.X","message":"no such item"}]}`:                                                                                               "",
		`not json`: "",
	} {
		if got := scopeRefusal(invalid); got != want {
			t.Errorf("scopeRefusal(%s) = %q, want %q", invalid, got, want)
		}
	}
	for err, want := range map[error]string{
		status.Error(codes.InvalidArgument, "request_json is not a TurnRequest: scope.dependents names sales twice"): "scope.dependents names sales twice",
		status.Error(codes.InvalidArgument, "request_json is not a TurnRequest: missing field `workflow`"):           "",
		status.Error(codes.Unavailable, "scope.x"):                                                                   "",
		fmt.Errorf("scope.x"): "",
	} {
		if got := scopeStatus(err); got != want {
			t.Errorf("scopeStatus(%v) = %q, want %q", err, got, want)
		}
	}
}
