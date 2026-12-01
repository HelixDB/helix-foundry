package swarm

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/findings"
)

// jsonFields are the names a struct's JSON takes: its tags, or its lowercased names where it has none.
func jsonFields(v any) []string {
	var out []string
	for f := range reflect.TypeOf(v).Fields() {
		tag, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		out = append(out, cmpOr(tag, strings.ToLower(f.Name)))
	}
	slices.Sort(out)
	return out
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func propertyNames(t *testing.T, node any) []string {
	t.Helper()
	props, ok := node.(map[string]any)["properties"].(map[string]any)
	if !ok {
		t.Fatalf("no properties in %v", node)
	}
	out := make([]string, 0, len(props))
	for k := range props {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// A schema shows a model exactly the fields the parser decodes: a field added to a struct and not to its schema is a
// field no model can write, and one only in the schema is refused as unknown.
func TestSchemasHoldTheFieldsTheParserDecodes(t *testing.T) {
	var propose, hypothesize map[string]any
	if err := json.Unmarshal(proposeSchema(Lens{Name: "risk", Families: riskFamilies}), &propose); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(hypothesizeSchema(Lens{Name: "risk", Families: riskFamilies}), &hypothesize); err != nil {
		t.Fatal(err)
	}
	defs := propose["$defs"].(map[string]any)
	props := propose["properties"].(map[string]any)
	hprops := hypothesize["properties"].(map[string]any)
	decision := props["decision"].(map[string]any)
	cases := []struct {
		name string
		node any
		want any
	}{
		{"proposal", propose, proposalIn{}},
		{"claim", defs["claim"], claimIn{}},
		{"operand", defs["operand"], operandIn{}},
		{"ref", defs["operand"].(map[string]any)["properties"].(map[string]any)["ref"], refIn{}},
		{"slot", defs["slot"], slotIn{}},
		{"name", defs["slot"].(map[string]any)["properties"].(map[string]any)["name"], nameIn{}},
		{"decision", decision, decisionIn{}},
		{"option", decision["properties"].(map[string]any)["options"].(map[string]any)["items"], optionIn{}},
		{"hypothesis", hypothesize, hypothesisIn{}},
		{"dated", hprops["dated"], findings.DatedProp{}},
	}
	for _, c := range cases {
		if got, want := propertyNames(t, c.node), jsonFields(c.want); !slices.Equal(got, want) {
			t.Errorf("%s: the schema has %v, the parser takes %v", c.name, got, want)
		}
	}
	// the enums are the closed sets the parser checks against
	if got := props["family"].(map[string]any)["enum"].([]any); len(got) != len(riskFamilies) {
		t.Errorf("family enum %v", got)
	}
}

// The example every lens is shown is the proposal the parser takes, and says which fields the template's slots hold.
func TestTheProposalExampleParses(t *testing.T) {
	p, _ := parserFixture(t)
	p.Signals = map[string]findings.Signal{"s1": flagSignal(t)}
	raw := strings.NewReplacer("<a type of the version>", "Invoice", "<a property of that type>", "status").Replace(proposalExample)
	var shown, used obj
	if err := json.Unmarshal([]byte(raw), &shown); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(mustJSON(t, signalProposal())), &used); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(shown, used) {
		t.Fatalf("the example is not the tested proposal:\n%s\n%s", raw, mustJSON(t, signalProposal()))
	}
	if _, err := p.Propose(json.RawMessage(raw)); err != nil {
		t.Fatalf("the example is refused: %v", err)
	}
}

// The decision a goal lens is shown is taken by the parser over the reads it names: a count (r2), a rows read that
// shows an entity (r3) and the explain of the rule for it (r4).
func TestTheDecisionExampleParses(t *testing.T) {
	p, _ := parserFixture(t)
	g := p.Scene.Goals["g1"]
	p.Lens = Lens{Name: "goal:g1", Goal: &g, Families: goalFamilies()}
	explain := json.RawMessage(explainAnswer)
	rw, err := p.Handles.Rewrite(explain)
	if err != nil || len(rw.Entities) == 0 {
		t.Fatalf("%v %v", rw.Entities, err)
	}
	p.Log.Add(Read{Item: json.RawMessage(`{"explain":` + explainItem + `}`), At: findings.AtLive{Stamp: stamp}, Answer: explain, Entities: rw.Entities})
	raw := strings.NewReplacer("<a type of the version>", "Invoice", "<the rule>", "late_payer", "<the goal's id>", "g1", `"n1"`, `"`+rw.Entities[0]+`"`).Replace(decisionExample)
	c, err := p.Propose(json.RawMessage(raw))
	if err != nil {
		t.Fatalf("the example is refused: %v", err)
	}
	d, ok := c.Body.(findings.Decision)
	if !ok || len(d.RestsOn) != 1 || len(d.Action.Targets) != 1 {
		t.Fatalf("%+v", c.Body)
	}
}

// A model that guessed a field is told the fields, not only that its guess is unknown.
func TestAnUnknownFieldIsAnsweredWithTheFields(t *testing.T) {
	p, _ := parserFixture(t)
	for name, input := range map[string]string{
		"a field of the proposal": `{"kind":"insight","signal":"s1"}`,
		"a field of a slot":       `{"kind":"insight","slots":{"a":{"ref":{}}}}`,
	} {
		_, err := p.Propose(json.RawMessage(input))
		if err == nil {
			t.Fatalf("%s: taken", name)
		}
		for _, want := range []string{"unknown field", "proposal{kind, family, signals,", "slot{operand, type, prop, name, entity, source}", "operand{ref, const,"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: %q lacks %q", name, err, want)
			}
		}
	}
}

// The hunter's `variant` schema holds the fields its parser decodes, and the variants the hunter tests use are valid to it.
func TestVariantSchemaHoldsTheFieldsTheParserDecodes(t *testing.T) {
	var s map[string]any
	if err := json.Unmarshal(variantSchema(), &s); err != nil {
		t.Fatal(err)
	}
	delta := s["properties"].(map[string]any)["delta"].(map[string]any)
	for name, c := range map[string]struct{ node, want any }{
		"variant": {s, variantIn{}}, "delta": {delta, deltaIn{}}, "at": {delta["properties"].(map[string]any)["at"], condIn{}},
		"set": {delta["properties"].(map[string]any)["set"].(map[string]any)["items"], setIn{}},
		"via": {delta["properties"].(map[string]any)["via"].(map[string]any)["items"], viaIn{}},
	} {
		want := jsonFields(c.want)
		if name == "delta" {
			// the stored deltas' whole query and alternative are written by code and scripts, never offered to a model
			want = slices.DeleteFunc(want, func(f string) bool { return f == "query" || f == "alternative" })
		}
		if got := propertyNames(t, c.node); !slices.Equal(got, want) {
			t.Errorf("%s: the schema has %v, the parser takes %v", name, got, want)
		}
	}
	for _, tool := range huntTools(Lens{Name: "hunter"}) {
		if tool.Name == "variant" && string(tool.InputSchema) != string(variantSchema()) {
			t.Errorf("the hunter's variant tool does not carry the schema: %s", tool.InputSchema)
		}
	}
}
