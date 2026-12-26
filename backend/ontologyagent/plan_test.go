package ontologyagent

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/document"
	"github.com/helixdb/helix-foundry/backend/ontologyagent/contracttest"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// planHarness is a workspace with a Postgres database (orders, with 30
// columns and a key into customers), an API source with its events table
// and its set of pieces, a set holding a read table file, and an ontology's
// agent draft v1; and a draft proposal over all of them, a table no longer
// synced and a set deleted since among them.
func planHarness(t *testing.T, answer func(request string) (string, error)) (*harness, *model.OntologyGeneration) {
	t.Helper()
	h := newHarness(t)
	h.agent.plan = answer
	h.store.connectors = []*model.Connector{
		{ID: "conn-pg", WorkspaceID: "ws-1", Kind: "postgres", Name: "Shop", Config: json.RawMessage(`{"host":"db","port":5432,"database":"shop","schema":"public"}`)},
		{ID: "conn-ev", WorkspaceID: "ws-1", Kind: model.ConnectorKindEvents, Name: "Signups"},
	}
	columns := make([]string, 30)
	for i := range columns {
		columns[i] = fmt.Sprintf(`{"name":"c%02d"}`, i)
	}
	columns[1] = `{"name":"customer_id"}`
	h.store.tables = []*model.ConnectorTable{
		{ConnectorID: "conn-pg", WorkspaceID: "ws-1", TableName: "orders", RowCount: 1200, Columns: json.RawMessage("[" + strings.Join(columns, ",") + "]"),
			ForeignKeys: json.RawMessage(`[{"constraint":"orders_customer_id_fkey","column":"customer_id","referenced_table":"customers","referenced_column":"id"}]`)},
		{ConnectorID: "conn-pg", WorkspaceID: "ws-1", TableName: "customers", RowCount: 40, Columns: json.RawMessage(`[{"name":"id"},{"name":"email"}]`)},
		{ConnectorID: "conn-ev", WorkspaceID: "ws-1", TableName: "events", RowCount: 7, Columns: json.RawMessage(`[{"name":"id"}]`)},
	}
	key := document.RowsKey("ws-1", "doc-csv")
	h.store.sets = map[string]*model.FoundryDocumentSet{
		"set-docs":   {ID: "set-docs", WorkspaceID: "ws-1", Name: "Contracts", Documents: 12},
		"set-pieces": {ID: "set-pieces", WorkspaceID: "ws-1", Name: "Pieces", Documents: 3, Owner: &model.FoundryDocumentSetOwner{ConnectorID: "conn-ev", ConnectorKind: model.ConnectorKindEvents, ConnectorName: "Signups", Stream: "pieces"}},
	}
	h.store.files = map[string]*model.FoundryDocument{
		"doc-csv": {ID: "doc-csv", WorkspaceID: "ws-1", SetID: "set-docs", Name: "renewals.csv", MediaType: model.FoundryMediaCSV,
			Status: model.FoundryDocumentUploaded, Read: &model.FoundryFileRead{Status: model.FoundryFileReadSucceeded, ArtifactKey: &key}},
	}
	def := Definition{Format: string(model.OntologyFormatAgentBundle), Status: StatusDone, OntologyTOML: "version = \"draft\"\n\n[types.Order]\n",
		MappingsTOML: "ontology = \"draft\"\n", Draft: json.RawMessage(`{}`), Questions: json.RawMessage(`[]`)}
	h.store.versions = map[string]*model.OntologyVersion{
		"v1":   {ID: "v1", OntologyID: "ont-1", Format: model.OntologyFormatAgentBundle, Definition: mustJSON(t, def)},
		"hand": {ID: "hand", OntologyID: "ont-1", Format: model.OntologyFormatFoundryV1, Definition: json.RawMessage(`{}`)},
	}
	goal := "Sales and signups"
	gen := &model.OntologyGeneration{ID: "gen-plan", WorkspaceID: "ws-1", OntologyID: "ont-1", Goal: &goal, Attempts: 1, Input: model.OntologyGenerationInput{
		Tables: []model.OntologyGenerationTable{{ConnectorID: "conn-pg", Table: "orders"}, {ConnectorID: "conn-pg", Table: "customers"},
			{ConnectorID: "conn-ev", Table: "events"}, {ConnectorID: "conn-pg", Table: "dropped"}, {ConnectorID: "conn-gone", Table: "x"}},
		Documents:      []model.OntologyGenerationDocument{{ID: "doc-csv", SetID: "set-docs"}},
		DocumentSetIDs: []string{"set-docs", "set-pieces", "set-deleted"},
		Propose:        &model.OntologyPropose{Kind: model.ProposeDraft},
	}}
	return h, gen
}

// planDone is a done draft plan over the harness's sources: core, then
// sales using it, then signups; the contracts set left out.
func planDone() string {
	orders, customers, events := TableSourceID("conn-pg", "orders"), TableSourceID("conn-pg", "customers"), TableSourceID("conn-ev", "events")
	return `{"status":"done","draft":{"suggest":"plan","reason":"Sales and signups share only customers.","subgraphs":[` +
		`{"name":"core","description":"Customers.","uses":[],"sources":["` + customers + `"]},` +
		`{"name":"sales","description":"Orders and renewals.","uses":["core"],"sources":["` + orders + `","doc-csv"]},` +
		`{"name":"signups","description":"Signups.","uses":["core"],"sources":["` + events + `","set-pieces"]}],` +
		`"left_out":[{"source":"set-docs","reason":"not about the goal"}]},` +
		`"findings":[{"kind":"unknown_source","count":1}],"usage":{"input":900,"cache_read":0,"cache_write":0,"output":300,"usd":0.04}}`
}

func TestPropose(t *testing.T) {
	ctx := context.Background()
	results := contracttest.Schema(t, "plan_result.json")

	// A draft proposal sends the inventory of its sources, as a draft
	// would read them, and its plan names them as Foundry does.
	t.Run("a draft plan over the sources", func(t *testing.T) {
		h, gen := planHarness(t, func(string) (string, error) { return planDone(), nil })
		result, err := h.generator.Propose(ctx, gen, 16, h.report)
		if err != nil {
			t.Fatal(err)
		}
		request := h.agent.plans[0]
		if err := contracttest.Validate(t, contracttest.Schema(t, "plan_request.json"), []byte(request)); err != nil {
			t.Fatalf("request %s: %v", request, err)
		}
		if err := contracttest.Validate(t, results, []byte(planDone())); err != nil {
			t.Fatalf("the fixture isn't a plan result: %v", err)
		}
		var req struct {
			RequestID string         `json:"request_id"`
			Models    map[string]any `json:"models"`
			Limits    PlanLimits     `json:"limits"`
			Split     any            `json:"split"`
			Draft     struct {
				Goal    string           `json:"goal"`
				UnitCap int              `json:"unit_cap"`
				Sources []map[string]any `json:"sources"`
			} `json:"draft"`
		}
		if err := json.Unmarshal([]byte(request), &req); err != nil {
			t.Fatal(err)
		}
		if req.RequestID != "gen-plan" || req.Limits.MaxUSD != minPlanUSD || req.Split != nil || req.Draft.Goal != "Sales and signups" || req.Draft.UnitCap != 16 {
			t.Fatalf("request %s", request)
		}
		if plan, _ := req.Models["plan"].(map[string]any); plan["name"] != houseTurn().Draft.Name {
			t.Fatalf("planned on %v, not the draft model", req.Models["plan"])
		}
		if keys := h.agent.planKeys[0]; len(keys) != 1 || keys[0] != testKey {
			t.Fatalf("model key %v", keys)
		}
		var kinds, ids []string
		for _, s := range req.Draft.Sources {
			kinds, ids = append(kinds, s["kind"].(string)), append(ids, s["id"].(string))
		}
		orders, customers, events := TableSourceID("conn-pg", "orders"), TableSourceID("conn-pg", "customers"), TableSourceID("conn-ev", "events")
		if want := []string{orders, customers, events, "doc-csv", "set-docs", "set-pieces"}; !slices.Equal(ids, want) {
			t.Fatalf("inventory %v, want %v", ids, want)
		}
		if want := []string{"table", "table", "table", "file", "set", "set"}; !slices.Equal(kinds, want) {
			t.Fatalf("kinds %v", kinds)
		}
		first := req.Draft.Sources[0]
		if cols := first["columns"].([]any); len(cols) != maxInventoryColumns || cols[1] != "customer_id" || first["rows"] != float64(1200) ||
			first["name"] != "Shop / orders" {
			t.Fatalf("orders %v", first)
		}
		if fks, _ := json.Marshal(first["foreign_keys"]); string(fks) != `[{"columns":[["customer_id","id"]],"to":"`+customers+`"}]` {
			t.Fatalf("orders' keys %s", fks)
		}
		if f, s := req.Draft.Sources[3], req.Draft.Sources[5]; f["name"] != "Contracts / renewals.csv" || s["name"] != "Signups / Pieces" || s["documents"] != float64(3) {
			t.Fatalf("file %v, set %v", f, s)
		}

		if string(result.Proposal) != planDone() || result.SpentUSDMicros != 40_000 || result.Definition != nil || result.Model != houseTurn().Draft.Name || !result.Began {
			t.Fatalf("result %+v", result)
		}
		ref := func(s model.PlanSource) model.PlanSourceRef { return model.PlanSourceRef{Source: s} }
		want := &model.DraftPlan{Goal: "Sales and signups", Entries: []model.PlanEntry{
			{Name: "core", Description: "Customers.", Uses: []string{}, Mode: model.PlanEntryDraft,
				Sources: []model.PlanSourceRef{ref(model.PlanTable{ConnectorID: "conn-pg", Table: "customers"})}},
			{Name: "sales", Description: "Orders and renewals.", Uses: []string{"core"}, Mode: model.PlanEntryDraft,
				Sources: []model.PlanSourceRef{ref(model.PlanTable{ConnectorID: "conn-pg", Table: "orders"}), ref(model.PlanFile{DocumentID: "doc-csv"})}},
			{Name: "signups", Description: "Signups.", Uses: []string{"core"}, Mode: model.PlanEntryDraft,
				Sources: []model.PlanSourceRef{ref(model.PlanEventSource{ConnectorID: "conn-ev", Mode: model.PlanEventStructured}),
					ref(model.PlanEventSource{ConnectorID: "conn-ev", Mode: model.PlanEventExtraction})}},
		}, LeftOut: []model.PlanLeftOut{{Source: ref(model.PlanSet{SetID: "set-docs"}), Reason: "not about the goal"}}}
		if !reflect.DeepEqual(result.Plan, want) {
			t.Fatalf("plan %+v\nwant %+v", result.Plan, want)
		}
		if _, err := json.Marshal(result.Plan); err != nil {
			t.Fatalf("the plan doesn't store: %v", err)
		}
		reports := h.reported()
		if len(reports) < 2 || reports[0].Phase != model.GenerationPreparing || result.Progress == nil || result.Progress.USD != 0.04 {
			t.Fatalf("progress %+v, %+v", reports, result.Progress)
		}
	})

	// A split proposal sends the version's files and keeps the partition.
	t.Run("a split of a version", func(t *testing.T) {
		partition := `{"status":"done","partition":{"subgraphs":{"core":{"description":"All.","uses":[],"exports":[]}},` +
			`"homes":{"types":{"Order":"core"},"relations":{},"rules":{},"constraints":{}}},"findings":[],` +
			`"usage":{"input":1,"cache_read":0,"cache_write":0,"output":1,"usd":0.01}}`
		h, gen := planHarness(t, func(string) (string, error) { return partition, nil })
		gen.Input.Propose = &model.OntologyPropose{Kind: model.ProposeSplit, VersionID: "v1"}
		result, err := h.generator.Propose(ctx, gen, 16, h.report)
		if err != nil {
			t.Fatal(err)
		}
		if err := contracttest.Validate(t, contracttest.Schema(t, "plan_request.json"), []byte(h.agent.plans[0])); err != nil {
			t.Fatalf("request %s: %v", h.agent.plans[0], err)
		}
		if err := contracttest.Validate(t, results, []byte(partition)); err != nil {
			t.Fatalf("the fixture isn't a plan result: %v", err)
		}
		want := `"split":{"ontology_toml":"version = \"draft\"\n\n[types.Order]\n","mappings_toml":"ontology = \"draft\"\n"}`
		if !strings.Contains(h.agent.plans[0], want) || strings.Contains(h.agent.plans[0], `"draft":{`) {
			t.Fatalf("request %s", h.agent.plans[0])
		}
		if string(result.Proposal) != partition || result.Plan != nil || result.SpentUSDMicros != 10_000 {
			t.Fatalf("result %+v", result)
		}
	})

	failed := `{"status":"failed","error":"the plan's subgraphs don't fit","usage":{"input":1,"cache_read":0,"cache_write":0,"output":1,"usd":0.02}}`
	modelFailed := `{"status":"failed","error":"the model failed","failure":"auth","usage":{"input":0,"cache_read":0,"cache_write":0,"output":0,"usd":0}}`
	for _, raw := range []string{failed, modelFailed} {
		if err := contracttest.Validate(t, results, []byte(raw)); err != nil {
			t.Fatalf("the fixture %s isn't a plan result: %v", raw, err)
		}
	}
	for _, tc := range []struct {
		name    string
		answer  func(string) (string, error)
		prepare func(gen *model.OntologyGeneration)
		// message is the failure's; permanent, uncounted and internal its
		// kind; kept is the result stored with it.
		message                        string
		permanent, uncounted, internal bool
		kept                           string
		calls                          int
	}{
		{name: "a plan the agent couldn't make", answer: func(string) (string, error) { return failed, nil },
			message: "the ontology agent could not propose a plan: the plan's subgraphs don't fit", permanent: true, kept: failed, calls: 1},
		{name: "a model that failed", answer: func(string) (string, error) { return modelFailed, nil },
			message: "the model failed: auth", kept: modelFailed, calls: 1},
		{name: "a busy agent", answer: func(string) (string, error) { return "", status.Error(codes.ResourceExhausted, "busy") },
			message: "the ontology agent is busy; Helix will retry", uncounted: true, calls: 1},
		{name: "a request the agent refuses", answer: func(string) (string, error) { return "", status.Error(codes.InvalidArgument, "bad") },
			message: "the ontology agent refused the request", permanent: true, calls: 1},
		{name: "models it can't plan on", answer: func(string) (string, error) { return "", status.Error(codes.FailedPrecondition, "unpriced") },
			message: "the ontology agent can't plan on these models", permanent: true, calls: 1},
		{name: "an agent before plans", answer: func(string) (string, error) { return "", status.Error(codes.Unimplemented, "no") },
			message: "the ontology agent does not propose plans", permanent: true, calls: 1},
		{name: "an agent's own error", answer: func(string) (string, error) { return "", status.Error(codes.Internal, "panic") },
			message: InternalMessage("propose a plan"), internal: true, calls: 1},
		{name: "an agent unavailable", answer: func(string) (string, error) { return "", status.Error(codes.Unavailable, "down") },
			message: "the ontology agent is unavailable; Helix will retry", calls: 1},
		{name: "a result without usage", answer: func(string) (string, error) { return `{"status":"failed","error":"x"}`, nil },
			message: "the ontology agent returned a plan Helix can't read", permanent: true, calls: 1},
		{name: "a split for a draft", answer: func(string) (string, error) {
			return `{"status":"done","partition":{},"findings":[],"usage":{"input":0,"cache_read":0,"cache_write":0,"output":0,"usd":0}}`, nil
		}, message: "the ontology agent returned another kind of plan than was asked", permanent: true,
			kept: `{"status":"done","partition":{},"findings":[],"usage":{"input":0,"cache_read":0,"cache_write":0,"output":0,"usd":0}}`, calls: 1},
		{name: "a plan naming a source not sent", answer: func(string) (string, error) {
			return strings.Replace(planDone(), `"doc-csv"`, `"doc-elsewhere"`, 1), nil
		}, message: "the ontology agent returned a plan Helix can't read", permanent: true,
			kept: strings.Replace(planDone(), `"doc-csv"`, `"doc-elsewhere"`, 1), calls: 1},
		{name: "nothing left to plan from", prepare: func(gen *model.OntologyGeneration) {
			gen.Input.Tables, gen.Input.Documents, gen.Input.DocumentSetIDs = gen.Input.Tables[3:], nil, []string{"set-deleted"}
		}, message: "nothing to plan from is left: the tables, files and documents chosen were deleted or moved; choose others and try again", permanent: true},
		{name: "a version to split that is gone", prepare: func(gen *model.OntologyGeneration) {
			gen.Input.Propose = &model.OntologyPropose{Kind: model.ProposeSplit, VersionID: "v-gone"}
		}, message: "the version to split was deleted", permanent: true},
		{name: "a hand-written version to split", prepare: func(gen *model.OntologyGeneration) {
			gen.Input.Propose = &model.OntologyPropose{Kind: model.ProposeSplit, VersionID: "hand"}
		}, message: "only an ontology agent draft can be split", permanent: true},
		{name: "a generation that proposes nothing", prepare: func(gen *model.OntologyGeneration) { gen.Input.Propose = nil },
			message: "this generation proposes nothing", permanent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer := tc.answer
			if answer == nil {
				answer = func(string) (string, error) {
					t.Fatal("no plan is asked for")
					return "", nil
				}
			}
			h, gen := planHarness(t, answer)
			if tc.prepare != nil {
				tc.prepare(gen)
			}
			result, err := h.generator.Propose(ctx, gen, 16, h.report)
			f := asFailure(t, err)
			if f.Message != tc.message || f.Permanent != tc.permanent || f.Uncounted != tc.uncounted || f.Internal != tc.internal ||
				string(result.Proposal) != tc.kept || len(h.agent.plans) != tc.calls || result.Plan != nil {
				t.Fatalf("failure %+v, result %+v after %d calls", f, result, len(h.agent.plans))
			}
		})
	}
}

// The agent prices a Plan call before it makes it, and refuses one over its
// cap: the cap covers the widest plan on the draft model's own rates,
// within what a whole draft may spend.
func TestProposeCap(t *testing.T) {
	// asked is what the agent prices a call over a prompt of bytes at
	// (agent-server's plan::propose).
	asked := func(r Rates, bytes uint64) float64 {
		return float64(bytes/3*r.Input+16_384*r.Output) / 1e9
	}
	const widest = 400 << 10
	refused := `{"status":"failed","error":"the plan's call would cost up to $15.18, over its $10.00 limit","usage":{"input":0,"cache_read":0,"cache_write":0,"output":0,"usd":0}}`
	for _, tc := range []struct {
		name    string
		rates   Rates
		affords uint64
		max     float64
		// hint is what a refused call's failure ends with.
		hint string
	}{
		{name: "a free model", max: minPlanUSD, affords: widest},
		{name: "a cheap model", rates: Rates{Input: 1_000, Output: 5_000}, max: minPlanUSD, affords: widest},
		{name: "a dear model", rates: Rates{Input: 5_000, Output: 25_000}, max: 1.1, affords: widest},
		{name: "an owner's higher rates", rates: Rates{Input: 30_000, Output: 120_000}, max: 6.1, affords: widest},
		{name: "rates past a draft's cap", rates: Rates{Input: 75_000, Output: 300_000}, max: 10, affords: 40 << 10,
			hint: ". Choose a less expensive model for drafting in Settings › AI models, or plan over fewer sources"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, gen := planHarness(t, func(string) (string, error) { return refused, nil })
			h.ai.rates = tc.rates
			_, err := h.generator.Propose(context.Background(), gen, 16, h.report)
			if f := asFailure(t, err); !f.Permanent || f.Message != "the ontology agent could not propose a plan: the plan's call would cost up to $15.18, over its $10.00 limit"+tc.hint {
				t.Fatalf("failure %q", f.Message)
			}
			var req struct {
				Limits PlanLimits `json:"limits"`
			}
			if err := json.Unmarshal([]byte(h.agent.plans[0]), &req); err != nil {
				t.Fatal(err)
			}
			got := req.Limits.MaxUSD
			if got < asked(tc.rates, tc.affords) || got < minPlanUSD || got > tc.max {
				t.Fatalf("capped at $%v: want at least $%v and at most $%v", got, asked(tc.rates, tc.affords), tc.max)
			}
			if reported := h.reported(); reported[0].MaxUSD != got {
				t.Fatalf("reported a cap of $%v, sent $%v", reported[0].MaxUSD, got)
			}
		})
	}
}

func TestDecodePlanResult(t *testing.T) {
	usage := `"usage":{"input":1,"cache_read":0,"cache_write":0,"output":1,"usd":0.5}`
	for raw, ok := range map[string]bool{
		`{"status":"done","draft":{"suggest":"one_draft","reason":"r","subgraphs":[],"left_out":[]},"findings":[],` + usage + `}`: true,
		`{"status":"done","partition":{},"findings":[],` + usage + `}`:                                                            true,
		`{"status":"failed","error":"why",` + usage + `}`:                                                                         true,
		`{"status":"done","findings":[],` + usage + `}`:                                                                           false,
		`{"status":"done","draft":{},"partition":{},` + usage + `}`:                                                               false,
		`{"status":"failed",` + usage + `}`:                                                                                       false,
		`{"status":"planned",` + usage + `}`:                                                                                      false,
		`{"status":"done","partition":{}}`:                                                                                        false,
		`[]`:                                                                                                                      false,
	} {
		if _, err := DecodePlanResult([]byte(raw)); (err == nil) != ok {
			t.Errorf("DecodePlanResult(%s) = %v, want ok %t", raw, err, ok)
		}
	}
}

func ExampleInventoryTable_MarshalJSON() {
	rows := int64(1200)
	out, _ := json.Marshal(Inventory{Goal: "Sales", UnitCap: 16, Sources: []InventorySource{
		InventoryTable{ID: "src_1", Name: "Shop / orders", Columns: []string{"id", "customer_id"}, Rows: &rows,
			ForeignKeys: []InventoryKey{{To: "src_2", Columns: [][2]string{{"customer_id", "id"}}}}},
		InventoryFile{ID: "doc_1", Name: "General / renewals.csv"},
		InventorySet{ID: "set_1", Name: "Contracts", Documents: 40},
	}})
	fmt.Println(string(out))
	// Output: {"goal":"Sales","unit_cap":16,"sources":[{"kind":"table","id":"src_1","name":"Shop / orders","columns":["id","customer_id"],"rows":1200,"foreign_keys":[{"to":"src_2","columns":[["customer_id","id"]]}]},{"kind":"file","id":"doc_1","name":"General / renewals.csv"},{"kind":"set","id":"set_1","name":"Contracts","documents":40}]}
}
