package model

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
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
	// returned as the agent generator wrote it (ontologyagent.Definition).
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
	DocumentSetIDs  *[]string
	CreatedByUserID *string
	CreatedAt       time.Time
}

// OntologyVersionSources is what a version was drafted from and reads,
// without its definition, which may be large: the generation that drafted
// it, nil for one a person wrote, and its scope, a legacy version's
// resolved as GetOntologyVersionScope resolves it.
type OntologyVersionSources struct {
	GenerationID   *string
	DocumentSetIDs []string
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
