package ontologyagent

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

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/sample"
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
		base, err := BaseOf(def)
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
		again, err := BaseOf(def)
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
		base, err := BaseOf(def)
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
			if base, err := BaseOf(def); err == nil {
				t.Errorf("%s: built %+v", name, base)
			}
		}
	})
}

func TestExtendable(t *testing.T) {
	acme, err := json.Marshal(acmeDefinition(t))
	if err != nil {
		t.Fatal(err)
	}
	if ok, why := Extendable(&model.OntologyVersion{Format: model.OntologyFormatAgentBundle, Definition: acme}); !ok || why != "" {
		t.Fatalf("a finished draft: %v, %q", ok, why)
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
		if ok, why := Extendable(v.version); ok || !strings.Contains(why, v.why) {
			t.Errorf("%s: %v, %q", name, ok, why)
		}
	}
}

func TestChanges(t *testing.T) {
	base := acmeDefinition(t)
	stored, _ := storedItems(t, base)
	ids := slices.Sorted(func(yield func(string) bool) {
		for id := range stored {
			if !yield(id) {
				return
			}
		}
	})
	// The next draft drops the first item, rewrites the second and adds one.
	next := map[string]map[string]json.RawMessage{}
	for id, item := range stored {
		next[id] = item
	}
	delete(next, ids[0])
	changed := map[string]json.RawMessage{}
	for k, v := range stored[ids[1]] {
		changed[k] = v
	}
	changed["toml"] = json.RawMessage(`"# rewritten\n"`)
	next[ids[1]] = changed
	next["type.Zeppelin"] = map[string]json.RawMessage{"toml": json.RawMessage(`"[types.Zeppelin]\n"`), "status": json.RawMessage(`"approved"`)}
	inner, err := json.Marshal(map[string]any{"items": next, "left_out": []any{}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := Changes(base, withDraft(t, base, string(inner)))
	if err != nil {
		t.Fatal(err)
	}
	want := ItemChanges{Added: []string{"type.Zeppelin"}, Changed: []string{ids[1]}, Removed: []string{ids[0]}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Changes = %+v, want %+v", got, want)
	}
	// The same draft changes nothing, and says so with empty lists.
	same, err := Changes(base, base)
	if err != nil || same.Added == nil || same.Changed == nil || same.Removed == nil || len(same.Added)+len(same.Changed)+len(same.Removed) != 0 {
		t.Fatalf("Changes(base, base) = %+v, %v", same, err)
	}
	raw, _ := json.Marshal(same)
	if string(raw) != `{"added":[],"changed":[],"removed":[]}` {
		t.Fatalf("no changes marshal as %s", raw)
	}
	if _, err := Changes(base, Definition{Draft: json.RawMessage(`{`)}); err == nil {
		t.Fatal("a draft that doesn't read compared")
	}
}

func TestDescribeItem(t *testing.T) {
	for id, want := range map[string][2]string{
		"type.Customer":               {"type", "Customer"},
		"link.contact_at":             {"link", "contact_at"},
		"link.contact_at.cardinality": {"link", "contact_at (cardinality)"},
		"mapping.customers":           {"table mapping", "customers"},
		"extraction.probe_notes":      {"document route", "probe_notes"},
		"enrichment.people":           {"People enrichment", "people"},
		"relation.peers":              {"relation", "peers"},
		"rule.overdue":                {"rule", "overdue"},
		"constraint.ends_after":       {"constraint", "ends_after"},
		"cq.CQ1":                      {"competency question", "CQ1"},
		"widget.x":                    {"item", "widget.x"},
		"type.":                       {"item", "type."},
		"plain":                       {"item", "plain"},
	} {
		kind, name := DescribeItem(id)
		assert.Equal(t, want, [2]string{kind, name}, id)
	}
}

func TestVersionChanges(t *testing.T) {
	stored := func(def Definition) *model.OntologyVersion {
		raw, err := json.Marshal(def)
		require.NoError(t, err)
		return &model.OntologyVersion{Format: model.OntologyFormatAgentBundle, Definition: raw}
	}
	acme := acmeDefinition(t)
	fewer := withDraft(t, acme, `{"items":{"type.Account":{"toml":"[types.Account]","status":"approved"},"type.Customer":{"toml":"[types.Customer]","status":"approved"}}}`)
	changes, ok := VersionChanges(stored(acme), stored(fewer))
	require.True(t, ok)
	assert.Contains(t, changes.Removed, "type.Ticket")
	assert.NotContains(t, changes.Removed, "type.Account")
	assert.Equal(t, []string{"type.Account"}, changes.Changed)
	assert.Equal(t, []string{"type.Customer"}, changes.Added)

	handwritten := &model.OntologyVersion{Format: model.OntologyFormatFoundryV1, Definition: []byte(`{}`)}
	projected := &model.OntologyVersion{Format: model.OntologyFormatAgentBundle, Definition: []byte(`{"format":"agent_bundle","status":"done","ontology_toml":""}`)}
	for name, pair := range map[string][2]*model.OntologyVersion{
		"hand-written": {handwritten, stored(acme)}, "projected": {stored(acme), projected}, "nil": {nil, stored(acme)},
		"unreadable": {stored(acme), {Format: model.OntologyFormatAgentBundle, Definition: []byte(`{`)}},
	} {
		_, ok := VersionChanges(pair[0], pair[1])
		assert.False(t, ok, name)
	}
}
