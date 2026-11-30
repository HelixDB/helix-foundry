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
// the compile or ParseCriteria refuses for its shape can't be written: a date only on the queries of an anchor and of a
// success, one of decided and known per anchor, the bounds of the counts. The hunt's fields are the tool's own, not
// inside a "criteria" field: given one, a model writes the whole hunt as a string, which is the likelier to be
// broken JSON. The ontology's types and links are enumerated; its properties and values are checked by the compile,
// Check and the values the data holds. It is flat and has no alternatives of shapes, on purpose, for the same reason.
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
	prop := obj{"type": "string"}
	// one shape of condition, kept flat: a model given nested alternatives writes the whole hunt as a string
	condition := obj{"type": "object", "additionalProperties": false, "required": []string{"prop", "op"}, "properties": obj{
		"prop": prop, "op": obj{"type": "string", "enum": []string{"=", "!=", "<", "<=", ">", ">=", "contains", "starts_with", "is_null", "not_null"}},
		"value": obj{"description": "the text, number, bool or day to compare with; none for is_null and not_null"}}}
	conditions := obj{"type": "array", "items": condition}
	query := func(dated bool) obj {
		props := obj{
			"start": obj{"type": "object", "additionalProperties": false, "required": []string{"type", "where"}, "properties": obj{
				"type": typeName, "where": conditions}},
			"steps": obj{"type": "array", "items": obj{"type": "object", "additionalProperties": false, "required": []string{"via", "dir", "to"}, "properties": obj{
				"via": names(via), "dir": obj{"type": "string", "enum": []string{"in", "out"}}, "to": typeName, "where": conditions}}},
		}
		required := []string{"start", "steps"}
		if dated {
			props["date"] = obj{"type": "object", "additionalProperties": false, "required": []string{"at", "prop"},
				"description": "the date the row is dated by: a date property of the type at position at of the path (0 is the start, 1 the first step's type)",
				"properties":  obj{"at": obj{"type": "integer", "minimum": 0}, "prop": prop}}
			required = append(required, "date")
		}
		return obj{"type": "object", "additionalProperties": false, "required": required, "properties": props}
	}
	name := obj{"type": "string", "pattern": `^[a-z0-9_]{1,32}$`}
	// criterion is the shape of a criterion whose queries are dated (an anchor or a success) or not (a match or an absence)
	criterion := func(dated bool) obj {
		props := obj{"name": name, "any": obj{"type": "array", "minItems": 1, "maxItems": findings.MaxAnyBranches, "items": query(dated)},
			"said": obj{"type": "string", "maxLength": 200,
				"description": "the words of the goal that name what the criterion says, copied exactly; for an absence, the words of its act, which the period it follows is read from"}}
		return obj{"type": "object", "additionalProperties": false, "required": []string{"name", "any"}, "properties": props}
	}
	success := criterion(true)
	success["description"] = "what happened after the anchor; leave it out when the person said nothing of it"
	raw, err := json.Marshal(obj{
		"type": "object", "additionalProperties": false,
		"properties": obj{
			"subject":  typeName,
			"identity": names(identifiers),
			"match":    obj{"type": "array", "minItems": 1, "maxItems": findings.MaxMatch, "items": criterion(false)},
			"alternatives": obj{"type": "array", "minItems": 1, "maxItems": findings.MaxAlternatives, "items": obj{
				"type": "object", "additionalProperties": false, "required": []string{"name", "anchor", "absent"}, "properties": obj{
					"name": name,
					"anchor": obj{"type": "object", "additionalProperties": false, "minProperties": 1, "maxProperties": 1,
						"description": "exactly one of decided and known",
						"properties":  obj{"decided": criterion(true), "known": criterion(true)}},
					"absent":  obj{"type": "array", "maxItems": findings.MaxAbsent, "items": criterion(false)},
					"success": success,
				}}},
			"rank": obj{"type": "object", "additionalProperties": false, "required": []string{"criterion", "prop"},
				"description": "only when the person said how to order what is found (the biggest first): the name of a criterion that is not an absence, and a number property of a record on its path, whose greatest value orders the leads",
				"properties":  obj{"criterion": name, "prop": prop}},
			"cannot": obj{"type": "string", "enum": []string{"no_subject_type", "no_decision_data", "no_success_data"},
				"description": "Instead of the hunt's fields, alone: why no hunt can be written: no type of the ontology is what the person wants to find; the ontology holds no record of the decision (passed on, went cold); or it holds no dated record of what happened after."},
		},
	})
	if err != nil {
		panic(err) // maps of strings and numbers always encode
	}
	return raw
}
