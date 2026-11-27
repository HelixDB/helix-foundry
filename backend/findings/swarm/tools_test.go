package swarm

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

func resolved(t *testing.T, schema string) *jsonschema.Resolved {
	t.Helper()
	var s jsonschema.Schema
	if err := json.Unmarshal([]byte(schema), &s); err != nil {
		t.Fatal(err)
	}
	r, err := s.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// A read tool's input schema is the engine's own definition of its item: the reads the code writes are valid under it,
// and a field the engine would refuse is not.
func TestReadToolSchemasAreTheEnginesItems(t *testing.T) {
	good := map[string]string{
		"query": `{"items":[{"start":{"type":"Invoice","where":[{"prop":"status","op":"=","value":"overdue"}]},
			"steps":[{"via":"invoice_for","dir":"out","to":"Subscription"}],
			"filters":[{"at":0,"lacks":{"via":"invoice_for","dir":"out"}}],
			"return":{"rows":{"columns":[{"at":0,"prop":"status"}],"limit":5}}}]}`,
		"entity":     `{"items":[{"type":"Account","id":"n1"}]}`,
		"explain":    `{"items":[{"pred":"derived:overdue","args":[{"type":"Invoice","id":"n2"}]}]}`,
		"pattern":    `{"items":[{"pred":"link:invoice_for","args":[{"type":"Invoice","id":"n2"},null]}]}`,
		"violations": `{"items":[{"constraint":"invoice_for.required","limit":10}]}`,
		"evidence":   `{"items":[{"entity":{"type":"Invoice","id":"n2"}}]}`,
	}
	bad := map[string]string{
		"query":      `{"items":[{"start":{"type":"Invoice","bogus":1},"return":{"count":{}}}]}`,
		"entity":     `{"items":[{"type":"Account","id":"n1","extra":1}]}`,
		"explain":    `{"items":[{"pred":"derived:overdue"}]}`,
		"pattern":    `{"items":[{"args":[null]}]}`,
		"violations": `{"items":[{"limit":"ten"}]}`,
		"evidence":   `{"items":[{"fact":{}}]}`,
	}
	for _, tool := range readTools() {
		if _, takes := itemDefs[tool.Name]; !takes {
			continue
		}
		r := resolved(t, string(tool.InputSchema))
		for name, doc := range map[string]string{"good": good[tool.Name], "bad": bad[tool.Name]} {
			var v any
			if err := json.Unmarshal([]byte(doc), &v); err != nil {
				t.Fatalf("%s %s: %v", tool.Name, name, err)
			}
			if err := r.Validate(v); (err == nil) != (name == "good") {
				t.Errorf("%s: a %s input gives %v", tool.Name, name, err)
			}
		}
		var none any
		_ = json.Unmarshal([]byte(`{"items":[]}`), &none)
		if r.Validate(none) == nil {
			t.Errorf("%s takes no items", tool.Name)
		}
		if strings.Contains(string(tool.InputSchema), `"description"`) {
			t.Errorf("%s: a description is left in its schema", tool.Name)
		}
	}
	for _, kind := range itemDefs {
		if kind == "" {
			t.Fatal("a tool without a definition")
		}
	}
}

func TestHandlesInAToolInputAreTheStoredIDs(t *testing.T) {
	h := NewHandles()
	if _, err := h.Rewrite(entityGroups("")); err != nil {
		t.Fatal(err)
	}
	ent, ok := h.Lookup("n1")
	if !ok {
		t.Fatal("no handle n1")
	}
	in := `{"items":[{"type":"Wrong","id":"n1"},{"type":"Account","id":"acc-9"},{"start":{"type":"Account","ids":["n1","n77","plain"]},"note":"n1"}]}`
	var doc any
	if err := json.Unmarshal([]byte(in), &doc); err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(h.resolve(doc))
	want := `{"items":[{"id":"` + ent.Ref.ID + `","type":"` + ent.Ref.Type + `"},{"id":"acc-9","type":"Account"},{"note":"n1","start":{"ids":["` + ent.Ref.ID + `","n77","plain"],"type":"Account"}}]}`
	if string(got) != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

// A model aims a read at an entity by the handle an answer showed it; the engine is asked about the stored entity.
func TestAnEntityReadByHandleReachesTheEngineWithItsID(t *testing.T) {
	w := newWorld()
	ask := &scripted{steps: []step{
		turn(100, 10, use("query", `{"items":[`+string(queryOf(groupsRead()))+`]}`)),
		turn(100, 10, use("entity", `{"items":[{"type":"Account","id":"n1"}]}`)),
		turn(100, 10, use("nothing", `{"reason":"nothing_new"}`)),
	}}
	env, _, _ := testEnv(w, ask, concede())
	if _, err := RunSwarm(context.Background(), env, Input{Signals: scored(flagSignal(t))}); err != nil {
		t.Fatal(err)
	}
	var sent []string
	for _, it := range w.items {
		sent = append(sent, string(it))
	}
	last := sent[len(sent)-1]
	if !strings.Contains(last, `"entity"`) || !strings.Contains(last, `"id":"acc-1"`) || strings.Contains(last, `"n1"`) {
		t.Fatalf("the engine was asked %s", last)
	}
}
