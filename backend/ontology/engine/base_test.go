package engine

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/onboarding/sample"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// acmeDefinition is the sample's stored draft, a real agent_bundle
// Definition, with its placeholders filled.
func acmeDefinition(t *testing.T) Definition {
	t.Helper()
	sources := map[string]string{}
	for _, name := range sample.Tables {
		sources[name] = "src_" + name
	}
	raw, err := sample.Draft(sample.Acme, sources, "set-acme")
	if err != nil {
		t.Fatal(err)
	}
	var def Definition
	if err := json.Unmarshal(raw, &def); err != nil {
		t.Fatal(err)
	}
	return def
}

// storedItems are def's draft items as stored, each a map of its fields.
func storedItems(t *testing.T, def Definition) (map[string]map[string]json.RawMessage, json.RawMessage) {
	t.Helper()
	var draft struct {
		Draft struct {
			Items   map[string]map[string]json.RawMessage `json:"items"`
			LeftOut json.RawMessage                       `json:"left_out"`
		} `json:"draft"`
	}
	if err := json.Unmarshal(def.Draft, &draft); err != nil {
		t.Fatal(err)
	}
	return draft.Draft.Items, draft.Draft.LeftOut
}

// withDraft is def with its draft's inner object replaced by inner.
func withDraft(t *testing.T, def Definition, inner string) Definition {
	t.Helper()
	def.Draft = json.RawMessage(`{"ontology_toml":"","mappings_toml":"","draft":` + inner + `}`)
	return def
}

func TestBaseOf(t *testing.T) {
	// The sample's draft, as Foundry stores every agent draft, builds a base
	// of all its items as the engine's ItemView, its files unchanged.
	t.Run("builds the stored draft's items and files", func(t *testing.T) {
		def := acmeDefinition(t)
		base, err := BaseOf(def, false)
		if err != nil {
			t.Fatal(err)
		}
		if base.Version != "draft" || base.OntologyTOML != def.OntologyTOML || base.MappingsTOML != def.MappingsTOML ||
			base.Parent != nil || base.Impact == nil || len(base.Impact) != 0 || base.AgentVersion != (BaseAgentVersion{}) {
			t.Fatalf("base = %+v", base)
		}
		var review struct {
			Version   string                       `json:"version"`
			Items     []map[string]json.RawMessage `json:"items"`
			LeftOut   json.RawMessage              `json:"left_out"`
			Questions json.RawMessage              `json:"questions"`
		}
		if err := json.Unmarshal([]byte(base.ReviewJSON), &review); err != nil {
			t.Fatal(err)
		}
		stored, leftOut := storedItems(t, def)
		if review.Version != "draft" || len(review.Items) != len(stored) || len(stored) < 50 || string(review.Questions) != "[]" {
			t.Fatalf("review: version %q, %d of %d items, questions %s", review.Version, len(review.Items), len(stored), review.Questions)
		}
		var compactLeftOut bytes.Buffer
		if err := json.Compact(&compactLeftOut, leftOut); err != nil {
			t.Fatal(err)
		}
		if string(review.LeftOut) != compactLeftOut.String() {
			t.Fatalf("left_out = %s, stored %s", review.LeftOut, leftOut)
		}
		ids := make([]string, 0, len(review.Items))
		dropped := 0
		for _, item := range review.Items {
			var id string
			if err := json.Unmarshal(item["id"], &id); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
			keys := slices.Sorted(func(yield func(string) bool) {
				for k := range item {
					if !yield(k) {
						return
					}
				}
			})
			if want := []string{"basis", "evidence_ids", "id", "lint", "pending", "rationale", "serves", "status", "toml"}; !slices.Equal(keys, want) {
				t.Fatalf("%s has fields %v, want %v", id, keys, want)
			}
			if string(item["evidence_ids"]) != "[]" || string(item["lint"]) != "[]" || string(item["pending"]) != "null" {
				t.Fatalf("%s: evidence %s, lint %s, pending %s", id, item["evidence_ids"], item["lint"], item["pending"])
			}
			was, ok := stored[id]
			if !ok {
				t.Fatalf("%s is no stored item", id)
			}
			for _, field := range []string{"toml", "status", "rationale", "serves", "basis"} {
				var got, want bytes.Buffer
				_ = json.Compact(&got, item[field])
				_ = json.Compact(&want, was[field])
				if got.String() != want.String() {
					t.Fatalf("%s.%s = %s, stored %s", id, field, got.String(), want.String())
				}
			}
			for _, field := range []string{"card", "verdict", "clues"} {
				if _, ok := was[field]; ok {
					dropped++
				}
			}
		}
		if !sort.StringsAreSorted(ids) {
			t.Fatalf("items are not in id order: %v", ids)
		}
		if dropped == 0 || strings.Contains(base.ReviewJSON, `"card"`) || strings.Contains(base.ReviewJSON, `"verdict"`) {
			t.Fatalf("the sample's cards and verdicts (%d) are left out of the base", dropped)
		}

		// The hash is the engine's: each file and the review, each after its
		// length as 8 big-endian bytes.
		h := sha256.New()
		for _, part := range []string{def.OntologyTOML, def.MappingsTOML, base.ReviewJSON} {
			_ = binary.Write(h, binary.BigEndian, uint64(len(part)))
			h.Write([]byte(part))
		}
		if want := hex.EncodeToString(h.Sum(nil)); base.SHA256 != want {
			t.Fatalf("sha256 = %s, want %s", base.SHA256, want)
		}

		// Every attempt sends the same bytes.
		again, err := BaseOf(def, false)
		if err != nil || !reflect.DeepEqual(again, base) {
			t.Fatalf("a second build differs: %v", err)
		}
		raw, err := json.Marshal(base)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{`"parent":null`, `"impact":[]`, `"agent_version":{"prompt":"","model":"","effort":"","tools":""}`} {
			if !strings.Contains(string(raw), want) {
				t.Fatalf("base JSON lacks %s: %.300s", want, raw)
			}
		}
	})

	// The version is the one the files were rendered at, which the engine
	// renders the items at to check them.
	t.Run("reads the version from ontology.toml", func(t *testing.T) {
		def := withDraft(t, Definition{OntologyTOML: "version = \"2026-10-18.1\"\n\n[types.Customer]\n", MappingsTOML: "ontology = \"2026-10-18.1\"\n"},
			`{"items":{"type.Customer":{"toml":"[types.Customer]\n","status":"approved","rationale":"r","serves":null}}}`)
		base, err := BaseOf(def, false)
		if err != nil {
			t.Fatal(err)
		}
		if base.Version != "2026-10-18.1" || !strings.HasPrefix(base.ReviewJSON, `{"version":"2026-10-18.1",`) {
			t.Fatalf("base = %+v", base)
		}
		// A missing serves, basis and left_out are empty, never missing.
		want := `{"version":"2026-10-18.1","items":[{"id":"type.Customer","toml":"[types.Customer]\n","status":"approved","rationale":"r",` +
			`"serves":[],"evidence_ids":[],"basis":null,"pending":null,"lint":[]}],"left_out":[],"questions":[]}`
		if base.ReviewJSON != want {
			t.Fatalf("review_json = %s\nwant          %s", base.ReviewJSON, want)
		}
	})

	// A whole draft's base is the same bytes as before scopes, whatever
	// verdicts are stored; a scoped one's carries each stored verdict, and
	// never a card.
	t.Run("carries verdicts only when scoped", func(t *testing.T) {
		def := withDraft(t, Definition{OntologyTOML: "version = \"2026-10-18.1\"\n\n[types.Customer]\n", MappingsTOML: "ontology = \"2026-10-18.1\"\n"},
			`{"items":{"type.Customer":{"toml":"[types.Customer]\n","status":"approved","rationale":"r","serves":null,"verdict":"helpful",`+
				`"card":{"examples":["Acme"]}},"type.Order":{"toml":"[types.Order]\n","status":"approved","rationale":"r","verdict":null}}}`)
		whole, err := BaseOf(def, false)
		if err != nil {
			t.Fatal(err)
		}
		item := func(id, toml, verdict string) string {
			return `{"id":"` + id + `","toml":"` + toml + `","status":"approved","rationale":"r","serves":[],"evidence_ids":[],"basis":null,"pending":null,` +
				verdict + `"lint":[]}`
		}
		review := func(verdict string) string {
			return `{"version":"2026-10-18.1","items":[` + item("type.Customer", `[types.Customer]\n`, verdict) + `,` +
				item("type.Order", `[types.Order]\n`, "") + `],"left_out":[],"questions":[]}`
		}
		if want := review(""); whole.ReviewJSON != want {
			t.Fatalf("whole review_json = %s\nwant                %s", whole.ReviewJSON, want)
		}
		scoped, err := BaseOf(def, true)
		if err != nil {
			t.Fatal(err)
		}
		if want := review(`"verdict":"helpful",`); scoped.ReviewJSON != want {
			t.Fatalf("scoped review_json = %s\nwant                 %s", scoped.ReviewJSON, want)
		}
		if scoped.SHA256 == whole.SHA256 || scoped.OntologyTOML != whole.OntologyTOML {
			t.Fatalf("scoped %+v, whole %+v", scoped, whole)
		}
		// The sample's stored verdicts reach a scoped base, its cards never.
		acme, err := BaseOf(acmeDefinition(t), true)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(acme.ReviewJSON, `"verdict":`) || strings.Contains(acme.ReviewJSON, `"card"`) {
			t.Fatalf("the sample's scoped base: %.400s", acme.ReviewJSON)
		}
	})

	t.Run("errs on a draft it can't read", func(t *testing.T) {
		acme := acmeDefinition(t)
		for name, def := range map[string]Definition{
			"draft not JSON":         {OntologyTOML: acme.OntologyTOML, Draft: json.RawMessage(`{"draft":`)},
			"items not a map":        withDraft(t, acme, `{"items":[]}`),
			"an item without toml":   withDraft(t, acme, `{"items":{"type.X":{"status":"approved"}}}`),
			"an item without status": withDraft(t, acme, `{"items":{"type.X":{"toml":"[types.X]\n"}}}`),
			"files of no version":    withDraft(t, Definition{OntologyTOML: "[types.Customer]\n"}, `{"items":{}}`),
			"files that don't read":  withDraft(t, Definition{OntologyTOML: "version = \n"}, `{"items":{}}`),
		} {
			if base, err := BaseOf(def, false); err == nil {
				t.Errorf("%s: built %+v", name, base)
			}
		}
	})
}

func TestFinishedDraft(t *testing.T) {
	acme, err := json.Marshal(acmeDefinition(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, why, err := FinishedDraft(&model.OntologyVersion{Format: model.OntologyFormatAgentBundle, Definition: acme}); why != "" || err != nil {
		t.Fatalf("a finished draft: %q, %v", why, err)
	}
	for name, v := range map[string]struct {
		version *model.OntologyVersion
		why     string
	}{
		"definition v1":    {&model.OntologyVersion{Format: model.OntologyFormatFoundryV1, Definition: json.RawMessage(`{"entities":[]}`)}, "hand-written"},
		"out of budget":    {&model.OntologyVersion{Format: model.OntologyFormatAgentBundle, Definition: json.RawMessage(`{"status":"budget_exhausted","draft":{},"questions":[]}`)}, "budget_exhausted"},
		"unreadable":       {&model.OntologyVersion{Format: model.OntologyFormatAgentBundle, Definition: json.RawMessage(`{"status":`)}, "doesn't read"},
		"draft not JSON":   {&model.OntologyVersion{Format: model.OntologyFormatAgentBundle, Definition: json.RawMessage(`{"status":"done","questions":[]}`)}, "doesn't read"},
		"questions absent": {&model.OntologyVersion{Format: model.OntologyFormatAgentBundle, Definition: json.RawMessage(`{"status":"done","draft":{}}`)}, "doesn't read"},
	} {
		if _, why, _ := FinishedDraft(v.version); !strings.Contains(why, v.why) {
			t.Errorf("%s: %q", name, why)
		}
	}
}
