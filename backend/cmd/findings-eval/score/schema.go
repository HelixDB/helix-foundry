package score

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/helixdb/helix-foundry/backend/findings"
)

// SampleSchema reads a sample ontology bundle (backend/sample/*.json): its types and props, and the sources that
// fill each type (the mapping tables that bind it).
func SampleSchema(path string) (findings.Schema, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return findings.Schema{}, err
	}
	var bundle struct {
		OntologyTOML string `json:"ontology_toml"`
		MappingsTOML string `json:"mappings_toml"`
	}
	if err := json.Unmarshal(raw, &bundle); err != nil {
		return findings.Schema{}, fmt.Errorf("%s: %w", path, err)
	}
	var ont struct {
		Types map[string]struct {
			Props       map[string]string      `toml:"props"`
			Identifiers map[string]interface{} `toml:"identifiers"`
		} `toml:"types"`
	}
	if _, err := toml.Decode(bundle.OntologyTOML, &ont); err != nil {
		return findings.Schema{}, fmt.Errorf("%s ontology: %w", path, err)
	}
	var maps struct {
		Mappings map[string]struct {
			Bind map[string]struct {
				Type string `toml:"type"`
			} `toml:"bind"`
		} `toml:"mappings"`
	}
	if _, err := toml.Decode(bundle.MappingsTOML, &maps); err != nil {
		return findings.Schema{}, fmt.Errorf("%s mappings: %w", path, err)
	}
	out := findings.Schema{Types: map[string]findings.SchemaType{}, Fills: map[string][]string{}}
	for name, t := range ont.Types {
		st := findings.SchemaType{Props: map[string]findings.PropType{}}
		for p, kind := range t.Props {
			st.Props[p] = propType(kind)
		}
		for p := range t.Identifiers {
			st.Identifiers = append(st.Identifiers, p)
		}
		sort.Strings(st.Identifiers)
		out.Types[name] = st
	}
	for src, m := range maps.Mappings {
		for _, b := range m.Bind {
			if !slices.Contains(out.Fills[b.Type], src) {
				out.Fills[b.Type] = append(out.Fills[b.Type], src)
			}
		}
	}
	return out, nil
}

// SamplePreds are the predicates a sample's ontology plans, for a recording that holds no catalogue answer: its rules
// (derived), as the version's rule names.
func SamplePreds(path string) (map[string]findings.PredInfo, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var bundle struct {
		OntologyTOML string `json:"ontology_toml"`
	}
	if err := json.Unmarshal(raw, &bundle); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	var ont struct {
		Rules map[string]struct{} `toml:"rules"`
	}
	if _, err := toml.Decode(bundle.OntologyTOML, &ont); err != nil {
		return nil, fmt.Errorf("%s ontology: %w", path, err)
	}
	out := map[string]findings.PredInfo{}
	for name := range ont.Rules {
		out[name] = findings.PredInfo{Name: name, Kind: "derived", Arity: 1, Derivable: true}
	}
	return out, nil
}

func propType(kind string) findings.PropType {
	switch strings.ToLower(kind) {
	case "date":
		return findings.PropDate
	case "datetime", "timestamp":
		return findings.PropDateTime
	case "integer", "int", "float", "number", "decimal", "money":
		return findings.PropNumber
	case "bool", "boolean":
		return findings.PropBool
	}
	return findings.PropText
}
