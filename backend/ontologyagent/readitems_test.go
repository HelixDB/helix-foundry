package ontologyagent

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/ontologyagent/contracttest"
)

// engineReadKinds are the kinds of the engine's ReadItem, derived from the
// vendored schema: the one key each of its variants names.
func engineReadKinds(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(contracttest.Dir(t), "read_request.json"))
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Defs struct {
			ReadItem struct {
				OneOf []struct {
					Properties map[string]json.RawMessage `json:"properties"`
				} `json:"oneOf"`
			} `json:"ReadItem"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, variant := range schema.Defs.ReadItem.OneOf {
		if len(variant.Properties) != 1 {
			t.Fatalf("a ReadItem variant names %d kinds", len(variant.Properties))
		}
		for kind := range variant.Properties {
			kinds = append(kinds, kind)
		}
	}
	slices.Sort(kinds)
	return kinds
}

// The kinds Foundry sends are exactly the engine's, so a read the engine
// added can't go unsent and one it dropped can't go on being sent.
func TestReadKindsAreTheEngines(t *testing.T) {
	got := slices.Sorted(slices.Values(ReadKinds))
	if want := engineReadKinds(t); !slices.Equal(got, want) {
		t.Fatalf("ReadKinds = %v, the engine's ReadItem = %v", got, want)
	}
	// Each answers with a kind of its own, the one exception being a replay.
	for _, kind := range ReadKinds {
		if answerKind(kind, nil) != kind {
			t.Errorf("%s is answered by another kind", kind)
		}
	}
	if answerKind("sections", map[string]json.RawMessage{"spans": nil}) != "spans" {
		t.Error("a sections replay isn't answered by spans")
	}
}

func ExampleNewReads() {
	reads, err := NewReads(
		MeasuresRead{Keys: []string{"count|Customer"}},
		ImpactRead{
			Remove: []FactRef{{Link: "signed_by", Subject: EntityLookup{Type: "Contract", ID: "msa"}, Object: EntityLookup{Type: "Person", ID: "ann"}}},
			Watch:  WatchPreds{Preds: []string{"derived:unsigned"}},
		},
		AdmitRead{Items: []json.RawMessage{json.RawMessage(`{"view":{}}`)}},
		SectionsSearch{Text: "signed", Scope: ScopeSet{ID: "set_1"}, Limit: 1},
		SectionsSpans{Spans: []SpanRef{{Document: "contracts", Section: 0, Start: 4, End: 7}}},
	)
	if err != nil {
		panic(err)
	}
	body, _ := json.MarshalIndent(reads, "", "  ")
	fmt.Println(string(body))
	// Output:
	// [
	//   {
	//     "measures": {
	//       "keys": [
	//         "count|Customer"
	//       ]
	//     }
	//   },
	//   {
	//     "impact": {
	//       "change": {
	//         "remove": [
	//           {
	//             "link": "signed_by",
	//             "subject": {
	//               "type": "Contract",
	//               "id": "msa"
	//             },
	//             "object": {
	//               "type": "Person",
	//               "id": "ann"
	//             }
	//           }
	//         ]
	//       },
	//       "watch": {
	//         "preds": [
	//           "derived:unsigned"
	//         ]
	//       }
	//     }
	//   },
	//   {
	//     "admit": {
	//       "items": [
	//         {
	//           "view": {}
	//         }
	//       ]
	//     }
	//   },
	//   {
	//     "sections": {
	//       "limit": 1,
	//       "scope": {
	//         "set": "set_1"
	//       },
	//       "text": "signed"
	//     }
	//   },
	//   {
	//     "sections": {
	//       "spans": [
	//         {
	//           "document": "contracts",
	//           "section": 0,
	//           "start": 4,
	//           "end": 7
	//         }
	//       ]
	//     }
	//   }
	// ]
}

func ExampleIngestUncheckedTypes() {
	report := json.RawMessage(`{"created":{"sweep":"swept","unchecked":{"count":2,"examples":[],"by_type":{"Place":true,"Person":true}}}}`)
	fmt.Println(IngestUncheckedTypes(report))
	fmt.Println(IngestUncheckedTypes(json.RawMessage(`{"created":{"unchecked":{"count":0,"examples":[]}}}`)) == nil)
	// Output:
	// [Person Place]
	// true
}

// everyNewRead is a request of each new read, as the engine's own tests send
// them (crates/agent-server/tests/read.rs).
var everyNewRead = []string{
	`{"measures":{"syncs":{"stripe":"2026-10-10"}}}`,
	`{"measures":{"keys":["count|Customer","window|Customer|nope|0"]}}`,
	`{"impact":{"change":{"remove":[{"link":"signed_by","subject":{"type":"Contract","id":"msa"},"object":{"type":"Person","id":"ann"}}]},"watch":"constraints"}}`,
	`{"impact":{"change":{"unset":[{"entity":{"type":"Customer","id":"scus_1"},"prop":"full_name"}]},"watch":{"preds":["derived:active","link:party_to"]}}}`,
	`{"admit":{"items":[{"view":{}},{"entity":{"type":"Customer","id":"scus_1"}}]}}`,
	`{"sections":{"text":"acme corp","or":["bob"],"scope":{"documents":["contracts"]}}}`,
	`{"sections":{"text":"signed","scope":{"documents":["contracts"]},"from":{"document":"contracts","section":1},"limit":1}}`,
	`{"sections":{"text":"signed","scope":{"entities":[{"type":"Customer","id":"scus_1"},{"name":"Acme"}]}}}`,
	`{"sections":{"spans":[{"document":"contracts","section":0,"start":4,"end":7}]}}`,
}

func TestNewReadItems(t *testing.T) {
	// The reads the engine's tests send are ones it takes: the request that
	// carries them matches the schema, and Foundry's own checks let them by.
	t.Run("takes the reads the engine takes", func(t *testing.T) {
		schema := contracttest.Schema(t, "read_request.json")
		for _, read := range everyNewRead {
			reads, err := ParseReads("[" + read + "]")
			if err != nil {
				t.Errorf("%s: %v", read, err)
				continue
			}
			body, _ := json.Marshal(ReadRequest{
				RequestID: "r", Database: "d", Load: "l", OntologyTOML: "o", OntologyVersion: "v", MappingsTOML: "m",
				Helix:   HelixTarget{URL: "http://127.0.0.1:1", Token: "t", MaxRequestBytes: 1 << 21, TimeoutSecs: 10},
				AskedAt: "2026-10-19", Budget: BackgroundReadBudget, Reads: reads,
			})
			if err := contracttest.Validate(t, schema, body); err != nil {
				t.Errorf("%s does not match read_request.json: %v", read, err)
			}
		}
	})

	// A typed item is written as the engine reads it, and checked on the way.
	t.Run("builds the reads from their types", func(t *testing.T) {
		schema := contracttest.Schema(t, "read_request.json")
		ann := FactRef{Link: "signed_by", Subject: EntityLookup{Type: "Contract", ID: "msa"}, Object: EntityLookup{Type: "Person", ID: "ann"}}
		for name, item := range map[string]ReadItem{
			"the catalogue":    MeasuresRead{Syncs: map[string]string{"stripe": "2026-10-10"}},
			"some keys":        MeasuresRead{Keys: []string{"count|Customer", "series|Invoice|issued_on|month|count"}},
			"a constraints":    ImpactRead{Remove: []FactRef{ann}, Watch: WatchConstraints{}},
			"a unset":          ImpactRead{Unset: []UnsetProp{{Entity: EntityLookup{Type: "Customer", ID: "c"}, Prop: "p"}}, Watch: WatchPreds{Preds: []string{"derived:x"}}},
			"an admit":         AdmitRead{Items: []json.RawMessage{json.RawMessage(`{"pattern":{"pred":"link:x","args":[null,null]}}`)}},
			"a search":         SectionsSearch{Text: "signed by", Or: []string{"bob"}, Scope: ScopeDocuments{IDs: []string{"d1"}}, From: &SectionRef{Document: "d1", Section: 2}, Limit: 10},
			"a search by name": SectionsSearch{Text: "x", Scope: ScopeEntities{Entities: []EntityLookup{{Name: "Acme"}}}},
			"a replay":         SectionsSpans{Spans: []SpanRef{{Document: "d1", Section: 0, Start: 0, End: 0}}},
		} {
			reads, err := NewReads(item)
			if err != nil {
				t.Errorf("%s: %v", name, err)
				continue
			}
			body, _ := json.Marshal(ReadRequest{
				RequestID: "r", Database: "d", Load: "l", OntologyTOML: "o", OntologyVersion: "v", MappingsTOML: "m",
				Helix:   HelixTarget{URL: "http://127.0.0.1:1", Token: "t", MaxRequestBytes: 1 << 21, TimeoutSecs: 10},
				AskedAt: "2026-10-19", Budget: BackgroundReadBudget, Reads: reads,
			})
			if err := contracttest.Validate(t, schema, body); err != nil {
				t.Errorf("%s: %s does not match read_request.json: %v", name, body, err)
			}
		}
	})

	t.Run("answers a replay by spans and every other read by its own kind", func(t *testing.T) {
		reads, err := ParseReads("[" + strings.Join(everyNewRead, ",") + "]")
		if err != nil {
			t.Fatal(err)
		}
		want := "measures,measures,impact,impact,admit,sections,sections,sections,spans"
		if got := strings.Join(reads.answers, ","); got != want {
			t.Fatalf("answers = %s, want %s", got, want)
		}
	})

	// Foundry refuses what the engine would refuse as invalid, before the
	// call: each of these is a read the engine's tests send and see refused,
	// or a bound its schema or docs name.
	t.Run("refuses a read the engine would", func(t *testing.T) {
		keys := func(n int) string { return `"` + strings.Join(slices.Repeat([]string{"count|T"}, n), `","`) + `"` }
		fact := `{"link":"l","subject":{"type":"A","id":"a"},"object":{"type":"B","id":"b"}}`
		removals := func(n int) string { return strings.TrimSuffix(strings.Repeat(fact+",", n), ",") }
		items := func(n int) string { return strings.TrimSuffix(strings.Repeat(`{"view":{}},`, n), ",") }
		set := `{"set":"s"}`
		for name, read := range map[string]string{
			"a measures of no keys":            `{"measures":{"keys":[]}}`,
			"a measures of too many keys":      `{"measures":{"keys":[` + keys(MaxMeasureKeys+1) + `]}}`,
			"a measures with an empty key":     `{"measures":{"keys":[""]}}`,
			"a sync of no source":              `{"measures":{"syncs":{"":"2026-10-10"}}}`,
			"a sync that is no day":            `{"measures":{"syncs":{"stripe":"yesterday"}}}`,
			"a measures with an unknown":       `{"measures":{"limit":1}}`,
			"an impact taking nothing":         `{"impact":{"change":{},"watch":"constraints"}}`,
			"an impact taking too much":        `{"impact":{"change":{"remove":[` + removals(MaxRemovals+1) + `]},"watch":"constraints"}}`,
			"an impact watching nothing":       `{"impact":{"change":{"remove":[` + fact + `]},"watch":{"preds":[]}}}`,
			"an impact watching too much":      `{"impact":{"change":{"remove":[` + fact + `]},"watch":{"preds":[` + keys(MaxWatched+1) + `]}}}`,
			"an impact with another watch":     `{"impact":{"change":{"remove":[` + fact + `]},"watch":"everything"}}`,
			"an impact with no watch":          `{"impact":{"change":{"remove":[` + fact + `]}}}`,
			"a fact with no link":              `{"impact":{"change":{"remove":[{"subject":{"type":"A","id":"a"},"object":{"type":"B","id":"b"}}]},"watch":"constraints"}}`,
			"an unset with no property":        `{"impact":{"change":{"unset":[{"entity":{"type":"A","id":"a"},"prop":""}]},"watch":"constraints"}}`,
			"an unset of an entity by id only": `{"impact":{"change":{"unset":[{"entity":{"id":"a"},"prop":"p"}]},"watch":"constraints"}}`,
			"an admit of nothing":              `{"admit":{"items":[]}}`,
			"an admit of too much":             `{"admit":{"items":[` + items(MaxAdmitted+1) + `]}}`,
			"an admit of an admit":             `{"admit":{"items":[{"admit":{"items":[{"view":{}}]}}]}}`,
			"an admit of an unknown read":      `{"admit":{"items":[{"search":{}}]}}`,
			"an admit of a read of two kinds":  `{"admit":{"items":[{"view":{},"entity":{}}]}}`,
			"an admit of a non-object read":    `{"admit":{"items":[{"view":1}]}}`,
			"a search of no words":             `{"sections":{"text":" ","scope":` + set + `}}`,
			"a search of too many words":       `{"sections":{"text":"` + strings.Repeat("a ", MaxSectionsWords+1) + `","scope":` + set + `}}`,
			"a search of too many bytes":       `{"sections":{"text":"` + strings.Repeat("a", MaxSectionsBytes+1) + `","scope":` + set + `}}`,
			"a search of too many ors":         `{"sections":{"text":"a","or":[` + keys(MaxSectionsOr+1) + `],"scope":` + set + `}}`,
			"a search with no scope":           `{"sections":{"text":"a"}}`,
			"a search of two scopes":           `{"sections":{"text":"a","scope":{"set":"s","documents":["d"]}}}`,
			"a search of no documents":         `{"sections":{"text":"a","scope":{"documents":[]}}}`,
			"a search of too many documents":   `{"sections":{"text":"a","scope":{"documents":[` + keys(MaxSectionsScope+1) + `]}}}`,
			"a search of too many entities":    `{"sections":{"text":"a","scope":{"entities":[` + strings.TrimSuffix(strings.Repeat(`{"name":"x"},`, MaxSectionsEntities+1), ",") + `]}}}`,
			"a search of an entity of no form": `{"sections":{"text":"a","scope":{"entities":[{"type":"T"}]}}}`,
			"a search of an empty set":         `{"sections":{"text":"a","scope":{"set":""}}}`,
			"a search listing none":            `{"sections":{"text":"a","scope":` + set + `,"limit":0}}`,
			"a search listing too many":        `{"sections":{"text":"a","scope":` + set + `,"limit":11}}`,
			"a search from no document":        `{"sections":{"text":"a","scope":` + set + `,"from":{"document":"","section":0}}}`,
			"a search with a replay's field":   `{"sections":{"text":"a","scope":` + set + `,"spans":[]}}`,
			"a replay of nothing":              `{"sections":{"spans":[]}}`,
			"a replay of a backwards span":     `{"sections":{"spans":[{"document":"d","section":0,"start":5,"end":4}]}}`,
			"a replay of no document":          `{"sections":{"spans":[{"document":"","section":0,"start":0,"end":1}]}}`,
			"a replay with a field to spare":   `{"sections":{"spans":[{"document":"d","section":0,"start":0,"end":1,"text":"x"}]}}`,
		} {
			if _, err := ParseReads("[" + read + "]"); err == nil {
				t.Errorf("%s: parsed", name)
			}
		}
		// And the same refusal reaches a typed item, which is checked as a caller's is.
		if _, err := NewReads(ImpactRead{Watch: WatchConstraints{}}); err == nil {
			t.Error("an impact taking nothing was built")
		}
		if _, err := NewReads(AdmitRead{Items: []json.RawMessage{json.RawMessage(`{"admit":{"items":[{"view":{}}]}}`)}}); err == nil {
			t.Error("an admit of an admit was built")
		}
	})
}

// The helix_requests cap goes out beside the rest of a budget when it is set,
// and is left out for the engine's default when it isn't.
func TestReadBudgetHelixRequests(t *testing.T) {
	body, _ := json.Marshal(BackgroundReadBudget)
	if !strings.Contains(string(body), `"helix_requests":2000`) {
		t.Fatalf("the background budget is %s", body)
	}
	body, _ = json.Marshal(DefaultReadBudget)
	if strings.Contains(string(body), "helix_requests") {
		t.Fatalf("the interactive budget is %s", body)
	}
	// 4.36.0's schema takes it.
	reads, _ := NewReads(MeasuresRead{})
	request, _ := json.Marshal(ReadRequest{
		RequestID: "r", Database: "d", Load: "l", OntologyTOML: "o", OntologyVersion: "v", MappingsTOML: "m",
		Helix:   HelixTarget{URL: "http://127.0.0.1:1", Token: "t", MaxRequestBytes: 1 << 21, TimeoutSecs: 10},
		AskedAt: "2026-10-19", Budget: BackgroundReadBudget, Reads: reads,
	})
	if err := contracttest.Validate(t, contracttest.Schema(t, "read_request.json"), request); err != nil {
		t.Fatalf("%s does not match read_request.json: %v", request, err)
	}
	over := strings.Replace(string(request), `"helix_requests":2000`, `"helix_requests":0`, 1)
	if err := contracttest.Validate(t, contracttest.Schema(t, "read_request.json"), []byte(over)); err == nil {
		t.Fatalf("read_request.json accepted a cap of none: %s", over)
	}
}
