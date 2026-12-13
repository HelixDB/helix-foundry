package ontologyagent

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// versionChangesCase is a case of testdata/version_changes.json, which the
// site's tests/unit/version-changes-model.test.ts checks too.
type versionChangesCase struct {
	Name string             `json:"name"`
	Base storedDefinition   `json:"base"`
	Next storedDefinition   `json:"next"`
	Want *DefinitionChanges `json:"want"`
}

type storedDefinition struct {
	Format     model.OntologyFormat `json:"format"`
	Definition json.RawMessage      `json:"definition"`
}

func (d storedDefinition) version() *model.OntologyVersion {
	return &model.OntologyVersion{Format: d.Format, Definition: d.Definition}
}

func TestVersionDefinitionChanges(t *testing.T) {
	raw, err := os.ReadFile("testdata/version_changes.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Cases []versionChangesCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if len(file.Cases) == 0 {
		t.Fatal("no cases")
	}
	for _, c := range file.Cases {
		t.Run(c.Name, func(t *testing.T) {
			got, ok := VersionDefinitionChanges(c.Base.version(), c.Next.version())
			if c.Want == nil {
				if ok {
					t.Fatalf("compared them: %+v", got)
				}
				return
			}
			if !ok {
				t.Fatal("couldn't compare them")
			}
			if !reflect.DeepEqual(got, *c.Want) {
				t.Fatalf("got %+v\nwant %+v", got, *c.Want)
			}
		})
	}
}

func TestVersionDefinitionChangesNeedsBothVersions(t *testing.T) {
	v := &model.OntologyVersion{Format: model.OntologyFormatFoundryV1, Definition: json.RawMessage(`{"entities":[{"name":"A"}]}`)}
	for _, pair := range [][2]*model.OntologyVersion{{nil, v}, {v, nil}, {nil, nil}} {
		if _, ok := VersionDefinitionChanges(pair[0], pair[1]); ok {
			t.Fatalf("compared %v", pair)
		}
	}
	unknown := &model.OntologyVersion{Format: "other", Definition: v.Definition}
	if _, ok := VersionDefinitionChanges(unknown, unknown); ok {
		t.Fatal("compared a format it doesn't know")
	}
	if _, ok := VersionDefinitionChanges(v, v); !ok {
		t.Fatal("couldn't compare a version with itself")
	}
}

func TestDefinitionItemWords(t *testing.T) {
	for item, want := range map[DefinitionItem]string{
		{KindType, "Customer"}:         "the type Customer",
		{KindProp, "Person.email"}:     "the property Person.email",
		{KindMapping, "orders"}:        "the table mapping orders",
		{KindRoute, "sop"}:             "the document route sop",
		{KindEnrichment, "people"}:     "the People enrichment item people",
		{KindConstraint, "one_per_id"}: "the constraint one_per_id",
	} {
		if got := item.Words(); got != want {
			t.Errorf("%v: got %q, want %q", item, got, want)
		}
	}
	for _, kind := range definitionKinds {
		if kindWords[kind] == "" {
			t.Errorf("%s has no words", kind)
		}
	}
}

func TestItemsInWords(t *testing.T) {
	items := []DefinitionItem{{KindType, "A"}, {KindProp, "A.b"}, {KindRule, "c"}}
	for _, c := range []struct {
		items []DefinitionItem
		most  int
		want  string
	}{
		{nil, 3, ""},
		{items[:1], 3, "the type A"},
		{items[:2], 3, "the type A and the property A.b"},
		{items, 3, "the type A, the property A.b and the rule c"},
		{items, 2, "the type A, the property A.b and 1 more"},
		{items, 1, "the type A and 2 more"},
		{items, 0, "3 more"},
	} {
		if got := ItemsInWords(c.items, c.most); got != c.want {
			t.Errorf("%v at most %d: got %q, want %q", c.items, c.most, got, c.want)
		}
	}
}

func TestDropsDecisions(t *testing.T) {
	agent, v1 := model.OntologyFormatAgentBundle, model.OntologyFormatFoundryV1
	for _, c := range []struct {
		format  model.OntologyFormat
		removed []DefinitionItem
		want    bool
	}{
		{agent, []DefinitionItem{{KindRule, "late"}, {KindType, "Shipment"}}, true},
		{agent, []DefinitionItem{{KindProp, "Person.country"}}, true},
		{agent, []DefinitionItem{{KindLink, "worked_at"}, {KindEnrichment, "people"}, {KindRule, "late"}}, false},
		{agent, nil, false},
		{v1, []DefinitionItem{{KindType, "Shipment"}}, false},
	} {
		if got := DropsDecisions(c.format, c.removed); got != c.want {
			t.Errorf("%s %v: got %v, want %v", c.format, c.removed, got, c.want)
		}
	}
}
