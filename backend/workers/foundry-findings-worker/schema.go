package foundryfindingsworker

import (
	"fmt"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/helixdb/helix-foundry/backend/findings"
)

// schemaOf is what criteria checks need of a version: its types, props (by kind) and identifiers, from
// its ontology.toml, and which sources fill each type.
func schemaOf(ontologyTOML string, fills map[string][]string) (findings.Schema, error) {
	var doc struct {
		Types map[string]struct {
			Props       map[string]string `toml:"props"`
			Identifiers map[string]string `toml:"identifiers"`
		} `toml:"types"`
	}
	if _, err := toml.Decode(ontologyTOML, &doc); err != nil {
		return findings.Schema{}, fmt.Errorf("read the version's types: %w", err)
	}
	out := findings.Schema{Types: map[string]findings.SchemaType{}, Fills: fills}
	for name, t := range doc.Types {
		st := findings.SchemaType{Props: map[string]findings.PropType{}}
		for prop, kind := range t.Props {
			st.Props[prop] = propType(kind)
		}
		for prop := range t.Identifiers {
			st.Identifiers = append(st.Identifiers, prop)
		}
		out.Types[name] = st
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
