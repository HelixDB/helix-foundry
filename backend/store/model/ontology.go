package model

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// OntologySource says who wrote an ontology version.
type OntologySource string

const (
	OntologySourceManual    OntologySource = "manual"
	OntologySourceGenerated OntologySource = "generated"
)

// OntologyFormat says what a version's definition holds.
type OntologyFormat string

const (
	// OntologyFormatFoundryV1 is ontology.Definition: entities, relationships,
	// rules and constraints, validated against the synced tables.
	OntologyFormatFoundryV1 OntologyFormat = "foundry_v1"
	// OntologyFormatAgentBundle is the ontology agent's draft, stored and
	// returned as the agent generator wrote it (engine.Definition).
	OntologyFormatAgentBundle OntologyFormat = "agent_bundle"
)

// OntologyVersion is one immutable version of a Foundry ontology. Versions
// number 1, 2, 3 per ontology; the current one is a pointer on the ontology.
type OntologyVersion struct {
	ID           string
	WorkspaceID  string
	OntologyID   string
	Version      int
	Format       OntologyFormat
	Definition   json.RawMessage
	Source       OntologySource
	GenerationID *string
	// DocumentSetIDs is the version's scope: the document sets its loads
	// read, so the snapshot of a load is the uploaded documents of these
	// sets. Empty reads none. Nil only for a version written before scopes
	// (legacy), which reads its ontology's live sets until the
	// workspace-foundry-documents step stores them; every new version has one.
	DocumentSetIDs *[]string
	// Subgraphs is the subgraphs its ontology.toml declares, in name order
	// (OntologySubgraphs): nil for a version that declares none, as every
	// Definition v1 does. It is stored with the version and never changes.
	Subgraphs       []OntologyVersionSubgraph
	CreatedByUserID *string
	CreatedAt       time.Time
}

// LoadLabel is the label a load written at the version records in its
// graph, and the one a move in place by the engine leaves there
// (ExtractFold): foundry-v<Version>. For a load that exists, the label to
// send is its own (FoundryLoad.OntologyVersion), which may be another
// version's.
//
//	(&OntologyVersion{Version: 3}).LoadLabel() // "foundry-v3"
func (v *OntologyVersion) LoadLabel() LoadLabel {
	return LoadLabel(fmt.Sprintf("foundry-v%d", v.Version))
}

// OntologyVersionSubgraph is one subgraph a version declares: a
// `[subgraphs.<name>]` table of its ontology.toml, with how many of its types
// name it as their `subgraph`, and, for an agent draft whose engine reported
// them (contract 4.49.0 DraftView subgraphs), the digest of what it holds and
// the source ids its mappings and routes read. Its JSON is the stored
// column's and the answer's.
type OntologyVersionSubgraph struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Types       int    `json:"types"`
	// Digest is "sha256:<hex>" of the subgraph's own items and the exports
	// it uses, its name left out; "" when the draft reported none (it can't
	// be verified).
	Digest  string   `json:"digest,omitempty"`
	Sources []string `json:"sources,omitempty"`
}

// MergeDraftSubgraphs adds to subgraphs (OntologySubgraphs' list) the digest
// and sources a definition's DraftView reports for each, by name: draftJSON
// is the stored definition's `draft`, whose `subgraphs` is
// [{"name", "digest", "sources"}]. A draft that does not read, or reports
// none, adds nothing, and a name the list doesn't hold is left out.
//
//	MergeDraftSubgraphs([]OntologyVersionSubgraph{{Name: "core"}},
//		json.RawMessage(`{"subgraphs": [{"name": "core", "digest": "sha256:ab", "sources": ["src_1"]}]}`))
//	// [{Name: "core", Digest: "sha256:ab", Sources: ["src_1"]}]
func MergeDraftSubgraphs(subgraphs []OntologyVersionSubgraph, draftJSON json.RawMessage) []OntologyVersionSubgraph {
	var draft struct {
		Subgraphs []struct {
			Name    string   `json:"name"`
			Digest  string   `json:"digest"`
			Sources []string `json:"sources"`
		} `json:"subgraphs"`
	}
	if len(draftJSON) == 0 || json.Unmarshal(draftJSON, &draft) != nil {
		return subgraphs
	}
	for _, reported := range draft.Subgraphs {
		i := slices.IndexFunc(subgraphs, func(s OntologyVersionSubgraph) bool { return s.Name == reported.Name })
		if i < 0 {
			continue
		}
		subgraphs[i].Digest, subgraphs[i].Sources = reported.Digest, reported.Sources
	}
	return subgraphs
}

const (
	// MaxSubgraphs is the most subgraphs an ontology version declares, so
	// the most names a question's scope gives (the engine's contract 4.48.0).
	MaxSubgraphs = 16
	// maxSubgraphNameBytes bounds a subgraph's name, in bytes.
	maxSubgraphNameBytes = 64
)

// reservedSubgraphs are the words no subgraph is named: what a scope, a
// filter or Foundry's own labels say. Every name starting foundry_ is
// Foundry's too.
var reservedSubgraphs = []string{"all", "auto", "bridges", "default", "foundry", "none"}

// ValidSubgraphName reports whether name is a subgraph's name as the engine
// reads one (ask_request.json $defs/SubgraphName): a lower-case letter, then
// lower-case letters, digits or `_`, at most 64 bytes, and not `all`,
// `auto`, `bridges`, `default`, `foundry`, `none` or `foundry_…`.
//
//	ValidSubgraphName("billing")    // true
//	ValidSubgraphName("Billing")    // false
//	ValidSubgraphName("foundry_x")  // false
func ValidSubgraphName(name string) bool {
	if name == "" || len(name) > maxSubgraphNameBytes || name[0] < 'a' || name[0] > 'z' {
		return false
	}
	for _, c := range []byte(name) {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return !slices.Contains(reservedSubgraphs, name) && !strings.HasPrefix(name, "foundry_")
}

// OntologySubgraphs lists the subgraphs an ontology.toml declares, in name
// order: each table under `subgraphs`, with its `description` when that is a
// string and the count of `types.*` tables whose `subgraph` is its name. Nil
// means it declares none. The read is lenient, since the ontology agent is
// the file's judge: what is not a table is no subgraph, a type naming a
// subgraph the file doesn't declare counts for none, and only a file that is
// not TOML is an error.
//
//	subgraphs, _ := OntologySubgraphs(`
//	[subgraphs.billing]
//	description = "Plans and invoices."
//	[types.Invoice]
//	subgraph = "billing"
//	`)
//	// subgraphs == []OntologyVersionSubgraph{{Name: "billing", Description: "Plans and invoices.", Types: 1}}
func OntologySubgraphs(ontologyTOML string) ([]OntologyVersionSubgraph, error) {
	var file map[string]any
	if _, err := toml.Decode(ontologyTOML, &file); err != nil {
		return nil, err
	}
	declared, _ := file["subgraphs"].(map[string]any)
	types, _ := file["types"].(map[string]any)
	members := map[string]int{}
	for _, t := range types {
		table, _ := t.(map[string]any)
		if home, ok := table["subgraph"].(string); ok {
			members[home]++
		}
	}
	var out []OntologyVersionSubgraph
	for name, s := range declared {
		table, ok := s.(map[string]any)
		if !ok {
			continue
		}
		description, _ := table["description"].(string)
		out = append(out, OntologyVersionSubgraph{Name: name, Description: description, Types: members[name]})
	}
	slices.SortFunc(out, func(a, b OntologyVersionSubgraph) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// OntologyVersionSources is what a version was drafted from and reads,
// without its definition, which may be large: its ontology, the generation
// that drafted it, nil for one a person wrote, its scope, a legacy
// version's resolved as GetOntologyVersionScope resolves it, and the
// subgraphs it declares, in name order.
type OntologyVersionSources struct {
	OntologyID     string
	GenerationID   *string
	DocumentSetIDs []string
	Subgraphs      []OntologyVersionSubgraph
}

// MappedSources returns the ids of the sources a mappings.toml's
// [mappings.<name>] tables read, sorted and once each. A nested mapping
// (parent) reads its parent's source, and names none of its own. Mappings
// with no [mappings] read none; a source that is not a string is an error.
func MappedSources(mappingsTOML string) ([]string, error) {
	var mappings map[string]any
	if _, err := toml.Decode(mappingsTOML, &mappings); err != nil {
		return nil, fmt.Errorf("read mappings: %w", err)
	}
	tables, ok := mappings["mappings"].(map[string]any)
	if !ok && mappings["mappings"] != nil {
		return nil, fmt.Errorf("mappings must be a table of mappings")
	}
	sources := map[string]bool{}
	for name, value := range tables {
		mapping, ok := value.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("mappings.%s must be a table", name)
		}
		switch source := mapping["source"].(type) {
		case nil:
		case string:
			sources[source] = true
		default:
			return nil, fmt.Errorf("mappings.%s.source must be a source id", name)
		}
	}
	return slices.Sorted(maps.Keys(sources)), nil
}
