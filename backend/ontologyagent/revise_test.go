package ontologyagent

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/ontologyagent/contracttest"
	agentv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/ontology_agent/v1"
	"github.com/helixdb/helix-foundry/backend/snapshot"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

type revisionServer struct {
	agentv1.UnimplementedAgentServer
	got string
}

func (s *revisionServer) Revise(_ context.Context, req *agentv1.ReviseRequest) (*agentv1.ReviseResponse, error) {
	if req.RequestJson == "refuse" {
		return nil, status.Error(codes.InvalidArgument, "invalid request")
	}
	s.got = req.RequestJson
	return &agentv1.ReviseResponse{ResultJson: `{"status":"refused","findings":[{"code":"EditNotAllowed","item_id":null,"message":"Not editable"}],"cards":[]}`}, nil
}
func TestReviseUnaryClient(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	fake := &revisionServer{}
	agentv1.RegisterAgentServer(srv, fake)
	go func() { _ = srv.Serve(listener) }()
	t.Cleanup(srv.Stop)
	client, err := Dial(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	request := ReviseRequest{Definition: ReviseDefinition{OntologyTOML: "ontology", MappingsTOML: "mappings", DraftJSON: `{"draft":{"items":{}}}`, QuestionsJSON: `[]`},
		Change: model.OntologyEdits{model.OntologyPut{ItemID: "constraint.required", TOML: "[constraints.required]"}, model.OntologyRemove{ItemID: "rule.old"}}}
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second*5)
	defer cancel()
	raw, err := client.Revise(ctx, body)
	if err != nil {
		t.Fatal(err)
	}
	result, err := DecodeReviseResult(raw, ReviseEdits)
	if err != nil {
		t.Fatal(err)
	}
	if fake.got != string(body) || result.Status != ReviseRefused || len(result.Findings) != 1 {
		t.Fatalf("%s %+v", fake.got, result)
	}
	if _, err := client.Revise(ctx, []byte("refuse")); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("RPC error lost: %v", err)
	}
	var sent map[string]json.RawMessage
	if err := json.Unmarshal(body, &sent); err != nil {
		t.Fatal(err)
	}
	if sent["eval"] != nil || string(sent["edits"]) != `[{"put":{"item_id":"constraint.required","toml":"[constraints.required]"}},{"remove":{"item_id":"rule.old"}}]` {
		t.Fatalf("wire shape %s", body)
	}
}
func TestDecodeReviseResult(t *testing.T) {
	d := ReviseDefinition{OntologyTOML: "ontology", MappingsTOML: "mappings", DraftJSON: `{}`, QuestionsJSON: `[]`}
	raw, _ := json.Marshal(ReviseResult{Status: ReviseRevised, Definition: &d, Rules: &RuleCounts{Count: 2, Evaluated: 2}, Findings: []ReviseFinding{}, Cards: []ReviseCard{}})
	if _, err := DecodeReviseResult(raw, ReviseEdits); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{`{`, `{}`, `{"status":"other","findings":[],"cards":[]}`, `{"status":"refused","definition":{},"findings":[],"cards":[]}`, `{"status":"revised","rules":{"count":0,"evaluated":0},"findings":[],"cards":[]}`,
		`{"status":"revised","rules":{"count":0,"evaluated":0},"definition":{"ontology_toml":"x","mappings_toml":"y","draft_json":"null","questions_json":"[]"},"findings":[],"cards":[]}`,
		`{"status":"revised","rules":{"count":0,"evaluated":0},"definition":{"ontology_toml":"x","mappings_toml":"y","draft_json":"{}","questions_json":"{}"},"findings":[],"cards":[]}`, `{"status":"revised","rules":{"count":0,"evaluated":0},"definition":{"ontology_toml":"x","mappings_toml":"y","draft_json":"bad","questions_json":"[]"},"findings":[],"cards":[]}`} {
		if _, err := DecodeReviseResult([]byte(raw), ReviseEdits); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}

// Edits are measured on every rule and constraint; a partition measures
// nothing and carries its parent's counts, which may leave some unevaluated,
// but never more evaluated than there are.
func TestReviseRuleCounts(t *testing.T) {
	for _, tc := range []struct {
		name, counts     string
		edits, partition bool
	}{
		{"missing", "null", false, false}, {"unevaluated", `{"count":2,"evaluated":1}`, false, true},
		{"parent's", `{"count":6,"evaluated":5}`, false, true},
		{"evaluated", `{"count":2,"evaluated":2}`, true, true}, {"empty", `{"count":0,"evaluated":0}`, true, true},
		{"over count", `{"count":1,"evaluated":2}`, false, false}, {"more than counted", `{"count":5,"evaluated":6}`, false, false},
		{"negative", `{"count":-1,"evaluated":0}`, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := `{"status":"revised","definition":{"ontology_toml":"x","mappings_toml":"y","draft_json":"{}","questions_json":"[]"},"findings":[],"cards":[],"rules":` + tc.counts + `}`
			for kind, ok := range map[ReviseKind]bool{ReviseEdits: tc.edits, RevisePartition: tc.partition} {
				if _, err := DecodeReviseResult([]byte(raw), kind); (err == nil) != ok {
					t.Fatalf("kind %d: %v", kind, err)
				}
			}
		})
	}
	// A kind that is neither is refused, whatever the result.
	if _, err := DecodeReviseResult([]byte(`{"status":"refused","findings":[],"cards":[]}`), 0); err == nil {
		t.Fatal("accepted a result of no kind")
	}
}

// A refused partition's findings each carry their boundary, kept through a
// decode and an encode; the Go list is the contract's.
func TestReviseBoundaries(t *testing.T) {
	raw, err := os.ReadFile("testdata/revise-refused-split.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := contracttest.Validate(t, contracttest.Schema(t, "revise_result.json"), raw); err != nil {
		t.Fatal(err)
	}
	result, err := DecodeReviseResult(raw, RevisePartition)
	if err != nil {
		t.Fatal(err)
	}
	var boundaries []ReviseBoundary
	for _, f := range result.Findings {
		if f.Boundary == nil || f.Code != ReviseValidation {
			t.Fatalf("finding %+v", f)
		}
		boundaries = append(boundaries, *f.Boundary)
	}
	want := []ReviseBoundary{BoundaryEndNotExported, BoundaryEndNotExported, BoundaryEndNotExported, BoundaryMappingCreatesForeign,
		BoundaryMappingResolvesHidden, BoundaryRouteSpansSubgraphs}
	if !slices.Equal(boundaries, want) || result.Status != ReviseRefused {
		t.Fatalf("boundaries = %v", boundaries)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	var before, after any
	_ = json.Unmarshal(raw, &before)
	_ = json.Unmarshal(encoded, &after)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("re-encoded = %s", encoded)
	}
	// The same result read as edits' keeps them too: a split version's
	// edits are refused with boundaries as well.
	if again, err := DecodeReviseResult(raw, ReviseEdits); err != nil || *again.Findings[5].Boundary != BoundaryRouteSpansSubgraphs {
		t.Fatalf("as edits: %+v, %v", again, err)
	}

	// A finding without one, or with null, has none, and encodes without the key.
	for _, finding := range []string{`{"code":"Lint","item_id":null,"message":"x"}`, `{"code":"Lint","boundary":null,"item_id":null,"message":"x"}`} {
		result, err := DecodeReviseResult([]byte(`{"status":"refused","findings":[`+finding+`],"cards":[]}`), RevisePartition)
		if err != nil || result.Findings[0].Boundary != nil {
			t.Fatalf("%s: %+v, %v", finding, result, err)
		}
		if encoded, _ := json.Marshal(result.Findings[0]); strings.Contains(string(encoded), "boundary") {
			t.Fatalf("encoded %s", encoded)
		}
	}
	// A boundary the contract doesn't list is refused.
	for _, boundary := range []string{`"crossing"`, `""`, `7`} {
		raw := `{"status":"refused","findings":[{"code":"Validation","boundary":` + boundary + `,"item_id":null,"message":"x"}],"cards":[]}`
		if _, err := DecodeReviseResult([]byte(raw), RevisePartition); err == nil {
			t.Fatalf("accepted boundary %s", boundary)
		}
	}

	listed := contracttest.Consts(t, "revise_result.json", "Boundary")
	if len(listed) != 30 || fmt.Sprint(listed) != fmt.Sprint(reviseBoundaries) {
		t.Fatalf("boundaries = %v, the contract lists %v", reviseBoundaries, listed)
	}
}

// The engine's own wire JSON (testdata/README.md): each result is valid by
// the vendored schema, decodes, and encodes back to the same JSON, its card
// evidence untouched.
func TestEngineReviseExamples(t *testing.T) {
	schema := contracttest.Schema(t, "revise_result.json")
	unmeasured := func(c ReviseCard) string {
		var card struct {
			Unmeasured *string `json:"unmeasured"`
		}
		_ = json.Unmarshal(c.Card, &card)
		if card.Unmeasured == nil {
			return ""
		}
		return *card.Unmeasured
	}
	for name, check := range map[string]func(t *testing.T, r ReviseResult){
		"measured": func(t *testing.T, r ReviseResult) {
			if r.Status != ReviseRevised || *r.Rules != (RuleCounts{Count: 2, Evaluated: 2}) || len(r.Cards) != 2 || len(r.Findings) != 0 ||
				r.Cards[0].Verdict != ReviseRule || r.Cards[1].Verdict != ReviseWarn || unmeasured(r.Cards[1]) != "" {
				t.Fatalf("%+v", r)
			}
		},
		"no-load": func(t *testing.T, r ReviseResult) {
			if r.Status != ReviseRevised || r.Findings[0].Code != ReviseNoComparableLoad || r.Findings[0].ItemID != nil ||
				unmeasured(r.Cards[0]) != "load" || r.Cards[0].Verdict != ReviseWarn {
				t.Fatalf("%+v", r)
			}
		},
		"entities": func(t *testing.T, r ReviseResult) {
			if r.Status != ReviseRevised || len(r.Findings) != 0 || unmeasured(r.Cards[0]) != "entities" || r.Cards[0].Verdict != ReviseWarn {
				t.Fatalf("%+v", r)
			}
		},
		"budget": func(t *testing.T, r ReviseResult) {
			if r.Status != ReviseRefused || len(r.Findings) != 1 || r.Findings[0].Code != ReviseBudget || len(r.Cards) != 0 ||
				r.Definition != nil || r.Rules != nil {
				t.Fatalf("%+v", r)
			}
		},
		"refused": func(t *testing.T, r ReviseResult) {
			if r.Status != ReviseRefused || r.Findings[0].Code != ReviseEditNotAllowed || *r.Findings[0].ItemID != "binding.x" {
				t.Fatalf("%+v", r)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile("testdata/revise-" + name + ".json")
			if err != nil {
				t.Fatal(err)
			}
			if err := contracttest.Validate(t, schema, raw); err != nil {
				t.Fatal(err)
			}
			result, err := DecodeReviseResult(raw, ReviseEdits)
			if err != nil {
				t.Fatal(err)
			}
			check(t, result)
			encoded, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			var before, after any
			_ = json.Unmarshal(raw, &before)
			_ = json.Unmarshal(encoded, &after)
			if !reflect.DeepEqual(before, after) {
				t.Fatalf("evidence changed: %s", encoded)
			}
		})
	}
}

// The engine's own request reads into ReviseRequest and writes back the same
// JSON: the externally tagged edits and every Eval field, ontology_toml and
// mappings_toml too.
func TestEngineReviseRequest(t *testing.T) {
	raw, err := os.ReadFile("testdata/revise-request.json")
	if err != nil {
		t.Fatal(err)
	}
	var request ReviseRequest
	if err := json.Unmarshal(raw, &request); err != nil {
		t.Fatal(err)
	}
	if request.Eval == nil || request.Eval.Load != "fixture-load" || !strings.Contains(request.Eval.OntologyTOML, "[types.Place]") ||
		!strings.Contains(request.Eval.MappingsTOML, `ontology = "draft"`) {
		t.Fatalf("eval %+v", request.Eval)
	}
	encoded, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	var before, after any
	_ = json.Unmarshal(raw, &before)
	_ = json.Unmarshal(encoded, &after)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("request changed: %s", encoded)
	}
	if err := contracttest.Validate(t, contracttest.Schema(t, "revise_request.json"), encoded); err != nil {
		t.Fatal(err)
	}
}

func TestReviseFindingCodes(t *testing.T) {
	for _, code := range []ReviseFindingCode{ReviseEditNotAllowed, ReviseInvalidDefinition, ReviseInvalidEdit, ReviseValidation, ReviseEvaluation, ReviseLint, ReviseNoComparableLoad, ReviseBudget} {
		raw, _ := json.Marshal(ReviseResult{Status: ReviseRefused, Findings: []ReviseFinding{{Code: code, Message: "<untrusted>"}}, Cards: []ReviseCard{}})
		if _, err := DecodeReviseResult(raw, ReviseEdits); err != nil {
			t.Fatal(err)
		}
	}
	// A budget stop refuses with its one finding: no card comes from part of a
	// measurement, and nothing measured part way is a revision.
	budget := `{"code":"budget","item_id":null,"message":"over budget"}`
	card := `{"item":"constraint.cycle","verdict":"warn","card":{}}`
	for _, raw := range []string{
		`{"status":"refused","findings":[` + budget + `,{"code":"Lint","item_id":null,"message":"x"}],"cards":[]}`,
		`{"status":"refused","findings":[` + budget + `],"cards":[` + card + `]}`,
		`{"status":"revised","definition":{"ontology_toml":"x","mappings_toml":"","draft_json":"{}","questions_json":"[]"},"findings":[` + budget + `],"cards":[],"rules":{"count":0,"evaluated":0}}`,
	} {
		if _, err := DecodeReviseResult([]byte(raw), ReviseEdits); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	for _, finding := range []string{`null`, `{}`, `{"code":"future","item_id":null,"message":"x"}`, `{"code":"Lint","message":"x"}`, `{"code":"Lint","item_id":null}`, `{"code":"Lint","item_id":7,"message":"x"}`, `{"code":7,"item_id":null,"message":"x"}`, `{"code":"Lint","item_id":null,"message":null}`} {
		raw := `{"status":"refused","findings":[` + finding + `],"cards":[]}`
		if _, err := DecodeReviseResult([]byte(raw), ReviseEdits); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}

func TestReviseUnionAndCards(t *testing.T) {
	for _, fields := range []string{`,"definition":null`, `,"definition":{}`, `,"rules":null`, `,"rules":{"count":0,"evaluated":0}`, `,"unknown":true`} {
		raw := `{"status":"refused","findings":[],"cards":[]` + fields + `}`
		if _, err := DecodeReviseResult([]byte(raw), ReviseEdits); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	for _, card := range []string{`null`, `{}`, `{"item_id":"constraint.cycle","verdict":"warn","card":{}}`, `{"item":"constraint.cycle","verdict":"future","card":{}}`, `{"item":"constraint.cycle","verdict":"warn","card":null}`, `{"item":"constraint.cycle","verdict":"warn","card":[]}`} {
		raw := `{"status":"refused","findings":[],"cards":[` + card + `]}`
		if _, err := DecodeReviseResult([]byte(raw), ReviseEdits); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	for _, counts := range []string{`{}`, `{"count":0}`, `{"evaluated":0}`, `{"count":null,"evaluated":0}`} {
		raw := `{"status":"revised","definition":{"ontology_toml":"x","mappings_toml":"","draft_json":"{}","questions_json":"[]"},"findings":[],"cards":[],"rules":` + counts + `}`
		if _, err := DecodeReviseResult([]byte(raw), ReviseEdits); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}

func TestReviseRequestSchema(t *testing.T) {
	request := ReviseRequest{Definition: ReviseDefinition{OntologyTOML: "x", DraftJSON: `{}`, QuestionsJSON: `[]`},
		Change: model.OntologyEdits{model.OntologyPut{ItemID: "constraint.cycle", TOML: "[constraints.cycle]"}, model.OntologyRemove{ItemID: "rule.old"}}}
	request.Eval = &ReviseEval{Database: "fixture-db", Load: "01JDLOAD0000000000000000AB", OntologyVersion: "foundry-v3", OntologyTOML: "version = \"draft\"", MappingsTOML: "ontology = \"draft\"", Helix: HelixTarget{URL: "http://127.0.0.1:1", Token: "fixture", MaxRequestBytes: 2097152, TimeoutSecs: 60}}
	raw, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	if err := contracttest.Validate(t, contracttest.Schema(t, "revise_request.json"), raw); err != nil {
		t.Fatal(err)
	}
}

func TestReviseDefinitionFields(t *testing.T) {
	raw, err := os.ReadFile("testdata/revise-no-load.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ontology_toml", "mappings_toml", "draft_json", "questions_json"} {
		for _, null := range []bool{false, true} {
			var value map[string]any
			_ = json.Unmarshal(raw, &value)
			definition := value["definition"].(map[string]any)
			if null {
				definition[name] = nil
			} else {
				delete(definition, name)
			}
			invalid, _ := json.Marshal(value)
			if _, err := DecodeReviseResult(invalid, ReviseEdits); err == nil {
				t.Fatalf("accepted missing/null %s", name)
			}
		}
	}
	if _, err := DecodeReviseResult([]byte(`{"status":"refused","findings":[],"cards":[]} {}`), ReviseEdits); err == nil {
		t.Fatal("accepted trailing JSON")
	}
}

func ExampleDecodeReviseResult() {
	refused, _ := DecodeReviseResult([]byte(`{"status":"refused","findings":[{"code":"budget","item_id":null,"message":"Measuring needs more than its budget."}],"cards":[]}`), ReviseEdits)
	fmt.Println(refused.Status, refused.Findings[0].Code, refused.Definition == nil)
	revised, _ := DecodeReviseResult([]byte(`{"status":"revised","definition":{"ontology_toml":"version = \"draft\"","mappings_toml":"","draft_json":"{}","questions_json":"[]"},`+
		`"findings":[{"code":"no_comparable_load","item_id":null,"message":"No comparable load."}],`+
		`"cards":[{"item":"constraint.cycle","verdict":"warn","card":{"unmeasured":"load"}}],"rules":{"count":1,"evaluated":1}}`), ReviseEdits)
	fmt.Println(revised.Status, revised.Cards[0].Verdict, *revised.Rules)
	_, err := DecodeReviseResult([]byte(`{"status":"revised","findings":[],"cards":[]}`), ReviseEdits)
	fmt.Println(err != nil)
	// A split carries its parent's counts: read as a partition, a rule left
	// unevaluated is no fault; read as edits, it is.
	split := []byte(`{"status":"revised","definition":{"ontology_toml":"[subgraphs.core]","mappings_toml":"","draft_json":"{}","questions_json":"[]"},` +
		`"findings":[],"cards":[],"rules":{"count":6,"evaluated":5}}`)
	_, asPartition := DecodeReviseResult(split, RevisePartition)
	_, asEdits := DecodeReviseResult(split, ReviseEdits)
	fmt.Println(asPartition == nil, asEdits != nil)
	// Output:
	// refused budget true
	// revised warn {1 1}
	// true
	// true true
}

// columnStore is a workspace with one connector of two synced tables, each
// with a snapshot.
type columnStore struct {
	listed int
}

func (s *columnStore) ListConnectors(context.Context, string) ([]*model.Connector, error) {
	s.listed++
	return []*model.Connector{{ID: "conn-1"}}, nil
}

func (s *columnStore) ListConnectorTables(context.Context, string, string) ([]*model.ConnectorTable, error) {
	return []*model.ConnectorTable{
		// The sync declares more columns than the rows carry: a load reads the rows'.
		{TableName: "customers", S3Key: "customers.jsonl.gz", Columns: json.RawMessage(`[{"name":"id"},{"name":"full_name"},{"name":"region"},{"name":"fax"}]`)},
		{TableName: "invoices", S3Key: "invoices.jsonl.gz", Columns: json.RawMessage(`[{"name":"number"}]`)},
		{TableName: "gone", S3Key: "gone.jsonl.gz"},
	}, nil
}

// snapshotStore holds gzipped NDJSON snapshots by key.
type snapshotStore map[string][]map[string]any

func (s snapshotStore) Open(_ context.Context, key string) (io.ReadCloser, error) {
	rows, ok := s[key]
	if !ok {
		return nil, snapshot.ErrMissing
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	for _, row := range rows {
		line, _ := json.Marshal(row)
		_, _ = gz.Write(append(line, '\n'))
	}
	_ = gz.Close()
	return io.NopCloser(&buf), nil
}

func (snapshotStore) Put(context.Context, string, io.ReadSeeker) error { return nil }
func (snapshotStore) Delete(context.Context, string) error             { return nil }

// A revision that puts a mapping sends the columns of each table its
// parent's mappings read, by source id, as a load's catalog reads them:
// the top-level fields of the snapshot's first rows.
func TestMappedColumns(t *testing.T) {
	customers, gone := TableSourceID("conn-1", "customers"), TableSourceID("conn-1", "gone")
	rows := make([]map[string]any, 0, CatalogRows+1)
	for i := range CatalogRows {
		rows = append(rows, map[string]any{"id": i, "full_name": "x"})
	}
	rows[3]["region"] = "west"
	// Past the rows a catalog reads: no load accepts it.
	rows = append(rows, map[string]any{"id": 0, "late": true})
	snaps := snapshotStore{"customers.jsonl.gz": rows}
	mappings := fmt.Sprintf("version = \"draft\"\nontology = \"draft\"\n[mappings.customers]\nsource = %q\n[mappings.gone]\nsource = %q\n[mappings.notes]\nsource = \"doc-1\"\n", customers, gone)
	db := &columnStore{}
	got, err := MappedColumns(context.Background(), db, snaps, "ws-1", mappings)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string][]string{customers: {"full_name", "id", "region"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("columns = %v, want %v", got, want)
	}
	// Mappings that read nothing, or don't parse, ask the store nothing.
	for _, text := range []string{"version = \"draft\"\nontology = \"draft\"\n", "old mappings"} {
		db := &columnStore{}
		if got, err := MappedColumns(context.Background(), db, snaps, "ws-1", text); err != nil || got != nil || db.listed != 0 {
			t.Fatalf("%q: %v, %v, listed %d", text, got, err, db.listed)
		}
	}
	// It marshals as the schema's columns.
	raw, err := json.Marshal(ReviseRequest{Columns: got, Change: model.OntologyEdits{}})
	if err != nil || !strings.Contains(string(raw), `"columns":{"`+customers+`":["full_name","id","region"]}`) {
		t.Fatalf("request = %s, %v", raw, err)
	}
}
