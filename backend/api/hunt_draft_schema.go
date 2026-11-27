package api

import (
	"encoding/json"
	"regexp"
	"sort"

	"github.com/helixdb/helix-foundry/backend/findings"
)

// draftName is an ontology name the tool's schema may offer: a plain identifier. Any other name stays out of the
// schema, which a model reads as instructions' neighbour, so text in an ontology can't reach it.
var draftName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// draftToolSchema is the draft tool's input as a JSON Schema in which each criterion is shaped by its role, so a hunt
// ParseCriteria refuses for its shape can't be written: a date column only on an anchor or a success (never on a match
// or an absence), one of decided and known per anchor, the bounds of the counts, a query that returns rows, ordered
// latest first, and an operator that takes the kind of value it is given. The ontology's types and links are
// enumerated; its properties and values are checked by Check and by the values the data holds.
func draftToolSchema(schema findings.Schema, links []draftLink) json.RawMessage {
	type obj = map[string]any
	names := func(in []string) any {
		var out []string
		for _, n := range in {
			if draftName.MatchString(n) {
				out = append(out, n)
			}
		}
		sort.Strings(out)
		if len(out) == 0 {
			return obj{"type": "string"}
		}
		return obj{"type": "string", "enum": out}
	}
	var types, identifiers, via []string
	seen := map[string]bool{}
	for name, t := range schema.Types {
		types = append(types, name)
		for _, id := range t.Identifiers {
			if !seen[id] {
				seen[id] = true
				identifiers = append(identifiers, id)
			}
		}
	}
	for _, l := range links {
		via = append(via, l.Name)
	}
	typeName := names(types)
	nullable := func(t string) obj { return obj{"anyOf": []obj{{"type": t}, {"type": "null"}}} }
	scalar := obj{"anyOf": []obj{{"type": "string"}, {"type": "number"}, {"type": "boolean"}}}
	prop := obj{"type": "string"}
	// the three shapes of a condition: what the operator takes decides the value's kind
	condition := obj{"anyOf": []obj{
		{"type": "object", "additionalProperties": false, "required": []string{"prop", "op", "value"}, "properties": obj{
			"prop": prop, "op": obj{"enum": []string{"=", "!=", "<", "<=", ">", ">="}}, "value": scalar}},
		{"type": "object", "additionalProperties": false, "required": []string{"prop", "op", "value"}, "properties": obj{
			"prop": prop, "op": obj{"enum": []string{"contains", "starts_with"}}, "value": obj{"type": "string"}}},
		{"type": "object", "additionalProperties": false, "required": []string{"prop", "op"}, "properties": obj{
			"prop": prop, "op": obj{"enum": []string{"is_null", "not_null"}}}},
	}}
	conditions := obj{"type": "array", "items": obj{"$ref": "#/$defs/condition"}}
	query := obj{"type": "object", "additionalProperties": false, "required": []string{"start", "steps", "return"}, "properties": obj{
		"start": obj{"type": "object", "additionalProperties": false, "required": []string{"type", "where"}, "properties": obj{
			"type": typeName, "where": conditions, "ids": obj{"type": "null"}, "text": obj{"type": "null"}}},
		"steps": obj{"type": "array", "items": obj{"type": "object", "additionalProperties": false, "required": []string{"via", "dir", "to"}, "properties": obj{
			"via": names(via), "dir": obj{"enum": []string{"in", "out"}}, "to": typeName, "where": conditions}}},
		"return": obj{"type": "object", "additionalProperties": false, "required": []string{"rows"}, "properties": obj{
			"rows": obj{"type": "object", "additionalProperties": false, "required": []string{"columns", "limit", "order_by"}, "properties": obj{
				"columns": obj{"type": "array", "minItems": 1, "maxItems": 20, "items": obj{
					"type": "object", "additionalProperties": false, "required": []string{"at", "prop"}, "properties": obj{
						"at": obj{"type": "integer", "minimum": 0}, "prop": nullable("string")}}},
				"limit": obj{"type": "integer", "minimum": 1, "maximum": findings.MaxCriterionRows},
				"order_by": obj{"type": "object", "additionalProperties": false, "required": []string{"at", "prop", "desc"}, "properties": obj{
					"at": obj{"type": "integer", "minimum": 0}, "prop": prop, "desc": obj{"const": true}}},
			}}}},
	}}
	name := obj{"type": "string", "pattern": `^[a-z0-9_]{1,32}$`}
	// criterion is the shape of a criterion that has a date column (an anchor or a success) or none (a match or an absence)
	criterion := func(dated bool) obj {
		props := obj{"name": name, "any": obj{"type": "array", "minItems": 1, "maxItems": findings.MaxAnyBranches, "items": obj{"$ref": "#/$defs/query"}}}
		required := []string{"name", "any"}
		if dated {
			props["date"] = obj{"type": "integer", "minimum": 1, "description": "the index of a date column of the query's columns, the one it is ordered by"}
			required = append(required, "date")
		}
		return obj{"type": "object", "additionalProperties": false, "required": required, "properties": props}
	}
	anchor := func(kind string) obj {
		return obj{"type": "object", "additionalProperties": false, "required": []string{kind}, "properties": obj{kind: obj{"$ref": "#/$defs/dated"}}}
	}
	identity := names(identifiers)
	criteria := obj{"type": "object", "additionalProperties": false, "required": []string{"subject", "match", "alternatives"}, "properties": obj{
		"subject":  typeName,
		"identity": identity,
		"match":    obj{"type": "array", "minItems": 1, "maxItems": findings.MaxMatch, "items": obj{"$ref": "#/$defs/undated"}},
		"alternatives": obj{"type": "array", "minItems": 1, "maxItems": findings.MaxAlternatives, "items": obj{
			"type": "object", "additionalProperties": false, "required": []string{"name", "anchor"}, "properties": obj{
				"name":   name,
				"anchor": obj{"anyOf": []obj{anchor("decided"), anchor("known")}},
				"absent": obj{"type": "array", "maxItems": findings.MaxAbsent, "items": obj{"$ref": "#/$defs/undated"}},
				"success": obj{"anyOf": []obj{{"$ref": "#/$defs/dated"}, {"type": "null"}},
					"description": "what happened after the anchor, with its date column; null when the person said nothing of it"},
			}}},
	}}
	raw, err := json.Marshal(obj{
		"type": "object", "additionalProperties": false,
		"properties": obj{
			"criteria": criteria,
			"cannot": obj{"type": "string", "enum": []string{"no_subject_type", "no_decision_data", "no_success_data"},
				"description": "Why no criteria can be written: no type of the ontology is what the person wants to find; the ontology holds no record of the decision (passed on, went cold); or it holds no dated record of what happened after."},
		},
		"$defs": obj{"condition": condition, "query": query, "undated": criterion(false), "dated": criterion(true)},
	})
	if err != nil {
		panic(err) // maps of strings and numbers always encode
	}
	return raw
}
