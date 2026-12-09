package ontologyagent

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// DefinitionKind is a kind of what a version defines, in the order lists
// keep them. The site's version-changes-model.ts reads definitions the same
// way; testdata/version_changes.json holds the cases both check.
type DefinitionKind string

const (
	KindType       DefinitionKind = "type"
	KindProp       DefinitionKind = "prop"
	KindLink       DefinitionKind = "link"
	KindRelation   DefinitionKind = "relation"
	KindMapping    DefinitionKind = "mapping"
	KindRoute      DefinitionKind = "route"
	KindEnrichment DefinitionKind = "enrichment"
	KindRule       DefinitionKind = "rule"
	KindConstraint DefinitionKind = "constraint"
)

var definitionKinds = []DefinitionKind{
	KindType, KindProp, KindLink, KindRelation, KindMapping, KindRoute, KindEnrichment, KindRule, KindConstraint,
}

// kindWords is each kind in words, for a sentence: "the type Customer".
var kindWords = map[DefinitionKind]string{
	KindType: "type", KindProp: "property", KindLink: "link", KindRelation: "relation", KindMapping: "table mapping",
	KindRoute: "document route", KindEnrichment: "People enrichment item", KindRule: "rule", KindConstraint: "constraint",
}

// DefinitionItem is one thing a version defines: a type, a property of a
// type (Name "Type.prop"), a link, a relation, a table mapping, a document
// route, a People enrichment item, a rule or a constraint, by its name.
type DefinitionItem struct {
	Kind DefinitionKind `json:"kind"`
	Name string         `json:"name"`
}

// Words is the item in a sentence: "the type Customer", "the property
// Person.email".
func (i DefinitionItem) Words() string {
	return "the " + kindWords[i.Kind] + " " + i.Name
}

// ItemsInWords names items in a sentence, at most most of them and the rest
// counted: "the type Shipment, the rule late and 3 more".
func ItemsInWords(items []DefinitionItem, most int) string {
	words := make([]string, 0, min(len(items), most)+1)
	for _, item := range items[:min(len(items), most)] {
		words = append(words, item.Words())
	}
	if rest := len(items) - len(words); rest > 0 {
		words = append(words, fmt.Sprintf("%d more", rest))
	}
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

// DropsDecisions reports whether making a version of format current, in
// place of one that defines removed besides, deletes review decisions for
// good: set-current prunes the decisions an agent draft no longer takes,
// those on a type or property it doesn't define (the store's
// pruneFoundryReviewDecisions), and making the other version current again
// doesn't bring them back. A Definition v1 prunes nothing.
func DropsDecisions(format model.OntologyFormat, removed []DefinitionItem) bool {
	return format == model.OntologyFormatAgentBundle && slices.ContainsFunc(removed, func(i DefinitionItem) bool {
		return i.Kind == KindType || i.Kind == KindProp
	})
}

// DefinitionChanges is how one version's definition differs from another's,
// each list in kind order, then by name, and never nil. A renamed item is one
// removed and one added; a property is listed only on a type both define.
type DefinitionChanges struct {
	// Added are the items only the newer version defines.
	Added []DefinitionItem `json:"added"`
	// Changed are the items both define differently, descriptions aside.
	Changed []DefinitionItem `json:"changed"`
	// Removed are the items only the older version defines.
	Removed []DefinitionItem `json:"removed"`
}

// definitionShape is what a definition defines: each item's body by kind and
// name, as canonical JSON without its description.
type definitionShape map[DefinitionKind]map[string]string

// VersionDefinitionChanges compares the stored versions base and next by what
// they define (DefinitionChanges). ok is false when they can't be compared:
// either is nil, their formats differ, or either definition doesn't read or
// defines no type (an agent draft without its ontology.toml).
//
// An agent draft defines its ontology.toml's types (each property of their
// props apart), links, relations, rules and constraints, and its
// mappings.toml's mappings, extractions (document routes) and enrichments. A
// Definition v1 defines its entities (each of their properties apart, by its
// type), relationships, rules and constraints, the first of a name counted.
// An item changed when its table, less its description (and a type's props,
// compared one by one), differs.
func VersionDefinitionChanges(base, next *model.OntologyVersion) (DefinitionChanges, bool) {
	if base == nil || next == nil || base.Format != next.Format {
		return DefinitionChanges{}, false
	}
	before, ok := readShape(base)
	if !ok {
		return DefinitionChanges{}, false
	}
	after, ok := readShape(next)
	if !ok {
		return DefinitionChanges{}, false
	}
	return compareShapes(before, after), true
}

func readShape(v *model.OntologyVersion) (definitionShape, bool) {
	switch v.Format {
	case model.OntologyFormatAgentBundle:
		return agentShape(v.Definition)
	case model.OntologyFormatFoundryV1:
		return foundryShape(v.Definition)
	}
	return nil, false
}

func agentShape(raw json.RawMessage) (definitionShape, bool) {
	var def struct {
		OntologyTOML string `json:"ontology_toml"`
		MappingsTOML string `json:"mappings_toml"`
	}
	if json.Unmarshal(raw, &def) != nil {
		return nil, false
	}
	var ontology, mappings map[string]any
	if _, err := toml.Decode(def.OntologyTOML, &ontology); err != nil {
		return nil, false
	}
	if _, err := toml.Decode(def.MappingsTOML, &mappings); err != nil {
		return nil, false
	}
	types := tomlTables(ontology["types"])
	if len(types) == 0 {
		return nil, false
	}
	shape := definitionShape{}
	for name, t := range types {
		props, _ := t["props"].(map[string]any)
		for prop, kind := range props {
			shape.put(KindProp, name+"."+prop, kind)
		}
		shape.put(KindType, name, without(t, "description", "props"))
	}
	for kind, tables := range map[DefinitionKind]map[string]map[string]any{
		KindLink: tomlTables(ontology["links"]), KindRelation: tomlTables(ontology["relations"]),
		KindRule: tomlTables(ontology["rules"]), KindConstraint: tomlTables(ontology["constraints"]),
		KindMapping: tomlTables(mappings["mappings"]), KindRoute: tomlTables(mappings["extractions"]),
		KindEnrichment: tomlTables(mappings["enrichments"]),
	} {
		for name, t := range tables {
			shape.put(kind, name, without(t, "description"))
		}
	}
	return shape, true
}

// tomlTables are the tables of a TOML table by name, leaving out any value
// that isn't one.
func tomlTables(v any) map[string]map[string]any {
	all, _ := v.(map[string]any)
	out := make(map[string]map[string]any, len(all))
	for name, t := range all {
		if table, ok := t.(map[string]any); ok {
			out[name] = table
		}
	}
	return out
}

func foundryShape(raw json.RawMessage) (definitionShape, bool) {
	var def map[string]any
	if json.Unmarshal(raw, &def) != nil {
		return nil, false
	}
	entities := named(def["entities"])
	if len(entities) == 0 {
		return nil, false
	}
	shape := definitionShape{}
	for _, e := range entities {
		name := e["name"].(string)
		if shape.has(KindType, name) {
			continue
		}
		for _, p := range named(e["properties"]) {
			shape.put(KindProp, name+"."+p["name"].(string), p["type"])
		}
		shape.put(KindType, name, without(e, "description", "properties"))
	}
	for kind, list := range map[DefinitionKind][]map[string]any{
		KindLink: named(def["relationships"]), KindRule: named(def["rules"]), KindConstraint: named(def["constraints"]),
	} {
		for _, entry := range list {
			shape.put(kind, entry["name"].(string), without(entry, "description"))
		}
	}
	return shape, true
}

// named are the objects of a JSON array that have a non-empty string name.
func named(v any) []map[string]any {
	list, _ := v.([]any)
	out := make([]map[string]any, 0, len(list))
	for _, entry := range list {
		object, _ := entry.(map[string]any)
		if name, _ := object["name"].(string); name != "" {
			out = append(out, object)
		}
	}
	return out
}

// without is table less the keys named.
func without(table map[string]any, keys ...string) map[string]any {
	out := make(map[string]any, len(table))
	for k, v := range table {
		if !slices.Contains(keys, k) {
			out[k] = v
		}
	}
	return out
}

func (s definitionShape) has(kind DefinitionKind, name string) bool {
	_, ok := s[kind][name]
	return ok
}

// put records an item's body as canonical JSON (encoding/json sorts map
// keys), keeping the first of a name.
func (s definitionShape) put(kind DefinitionKind, name string, body any) {
	if s.has(kind, name) {
		return
	}
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	// A TOML table holds only what JSON encodes (its datetimes as text).
	_ = encoder.Encode(body)
	if s[kind] == nil {
		s[kind] = map[string]string{}
	}
	s[kind][name] = out.String()
}

func compareShapes(before, after definitionShape) DefinitionChanges {
	out := DefinitionChanges{Added: []DefinitionItem{}, Changed: []DefinitionItem{}, Removed: []DefinitionItem{}}
	// A property counts only on a type both versions define: a type added or
	// removed carries its properties with it.
	onBoth := func(kind DefinitionKind, name string) bool {
		if kind != KindProp {
			return true
		}
		typ, _, _ := strings.Cut(name, ".")
		return before.has(KindType, typ) && after.has(KindType, typ)
	}
	for _, kind := range definitionKinds {
		for name, body := range after[kind] {
			if !onBoth(kind, name) {
				continue
			}
			switch was, ok := before[kind][name]; {
			case !ok:
				out.Added = append(out.Added, DefinitionItem{kind, name})
			case was != body:
				out.Changed = append(out.Changed, DefinitionItem{kind, name})
			}
		}
		for name := range before[kind] {
			if _, ok := after[kind][name]; !ok && onBoth(kind, name) {
				out.Removed = append(out.Removed, DefinitionItem{kind, name})
			}
		}
	}
	for _, list := range [][]DefinitionItem{out.Added, out.Changed, out.Removed} {
		slices.SortFunc(list, func(a, b DefinitionItem) int {
			return cmp.Or(cmp.Compare(slices.Index(definitionKinds, a.Kind), slices.Index(definitionKinds, b.Kind)), strings.Compare(a.Name, b.Name))
		})
	}
	return out
}
