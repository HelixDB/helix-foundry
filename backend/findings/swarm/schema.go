package swarm

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/helixdb/helix-foundry/backend/findings"
)

// The inputs of `propose` and `hypothesize` are written by a model from their JSON Schemas, so each holds every field
// parse.go and hypo.go decode and nothing else (a test holds them to the structs). The parser stays the wall: a schema
// is only what a model is shown, and a provider may not enforce it.

// closed is an object schema that takes only its properties.
func closed(props map[string]any, required ...string) map[string]any {
	s := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func strs(items ...string) map[string]any {
	s := map[string]any{"type": "array", "items": map[string]any{"type": "string"}}
	if len(items) > 0 {
		s["description"] = items[0]
	}
	return s
}

// names are xs as the strings a schema enumerates.
func names[T ~string](xs []T) []string {
	out := make([]string, len(xs))
	for i, x := range xs {
		out[i] = string(x)
	}
	return out
}

func text(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }

func operandRef() map[string]any { return map[string]any{"$ref": "#/$defs/operand"} }

// definitions are the schemas of the parts of a proposal: an operand, a claim, a slot binding.
func definitions() map[string]any {
	pair := map[string]any{"type": "array", "items": operandRef(), "minItems": 2, "maxItems": 2}
	claimDoc := make([]string, 0, len(claimFields))
	for _, k := range slices.Sorted(maps.Keys(claimFields)) {
		claimDoc = append(claimDoc, k+": "+strings.Join(claimFields[k], ", "))
	}
	operand := closed(map[string]any{
		"ref":        closed(map[string]any{"e": text("a read handle (r1 …)"), "pointer": text("a JSON pointer into that read's answer, to a number or a date")}, "e", "pointer"),
		"const":      map[string]any{"enum": thresholdNames},
		"ratio":      pair,
		"diff":       pair,
		"rel_change": pair,
		"mul":        pair,
		"sum":        map[string]any{"type": "array", "items": operandRef(), "minItems": 2, "maxItems": 12},
		"abs":        operandRef(),
	})
	operand["minProperties"], operand["maxProperties"] = 1, 1
	operand["description"] = "exactly one of ref, const, ratio, diff, rel_change, mul, sum, abs"
	operandField := func(desc string) map[string]any {
		return map[string]any{"$ref": "#/$defs/operand", "description": desc}
	}
	claim := closed(map[string]any{
		"kind":     map[string]any{"enum": slices.Sorted(maps.Keys(claimFields)), "description": "the fields each kind takes: " + strings.Join(claimDoc, "; ")},
		"l":        operandField("compare: the left side"),
		"op":       map[string]any{"enum": slices.Sorted(maps.Keys(ops))},
		"r":        operandField("compare: the right side"),
		"e":        text("holds, non_empty, ranked: a read handle"),
		"why":      text("holds: the handle of an explain read"),
		"entity":   text("ranked: an entity handle (n1 …)"),
		"within":   map[string]any{"enum": rankWithin},
		"n":        operandField("min_support: how many records the claim rests on"),
		"at_least": operandField("min_support, two_prop: the least allowed, a threshold"),
		"x1":       operandRef(), "n1": operandRef(), "x2": operandRef(), "n2": operandRef(), "min_diff": operandRef(),
	}, "kind")
	slot := closed(map[string]any{
		"operand": operandField("the value, over a claim's reads (count, money, percent, points, days, date, times, number slots)"),
		"type":    text("count, money: a type of the version"),
		"prop":    text("money: a property of that type"),
		"name": closed(map[string]any{
			"kind": map[string]any{"enum": []string{"type", "prop", "rule", "link", "goal"}},
			"type": text("prop: the type"), "name": text("the name of the type, property, rule, link or the goal's id"),
		}, "kind", "name"),
		"entity": text("entity slots: an entity handle"),
		"source": text("source slots: a source id of the version"),
	})
	return map[string]any{"operand": operand, "claim": claim, "slot": slot}
}

// proposeSchema is the input of `propose` for lens l.
func proposeSchema(l Lens) json.RawMessage {
	s := closed(map[string]any{
		"kind":     map[string]any{"enum": []string{"insight", "change", "decision"}},
		"family":   map[string]any{"enum": names(l.Families), "description": "only when signals is empty: what the finding is about"},
		"signals":  strs("handles of the routed signals it is about (s1 …); the family follows the first"),
		"claims":   map[string]any{"type": "array", "items": map[string]any{"$ref": "#/$defs/claim"}, "minItems": 1, "maxItems": findings.MaxClaims},
		"template": map[string]any{"enum": names(agentTemplates)},
		"slots":    map[string]any{"type": "object", "additionalProperties": map[string]any{"$ref": "#/$defs/slot"}, "description": "every slot of the template, by name"},
		"relevance": map[string]any{"enum": []string{"direct", "indirect"},
			"description": "how directly it bears on a goal"},
		"dir":        map[string]any{"enum": []string{"up", "down"}, "description": "kind change, required: which way it moved"},
		"before":     text("kind change, required: the read handle of the earlier value"),
		"after":      text("kind change, required: the read handle of the later value"),
		"targets":    strs("entity handles (n1 …) that a read you cite (in a claim, a slot or provenance) shows, that the finding is about"),
		"provenance": strs("read handles the finding was found from, beyond its claims'; cite here the read that shows a target"),
		"decision": closed(map[string]any{
			"action":   map[string]any{"enum": names(findings.ActionKinds)},
			"targets":  strs("entity handles the action is about"),
			"goal":     text("the id of an active goal it serves"),
			"options":  map[string]any{"type": "array", "minItems": findings.MinOptions - 1, "maxItems": findings.MaxOptions - 1, "items": closed(map[string]any{"label": text("what to do"), "cost": text("what it costs"), "serves": text("the id of an active goal")}, "label", "cost")},
			"rests_on": strs("claim names (c1 …) the decision rests on"),
			"tradeoff": text("what is given up"),
		}, "action", "goal", "options", "rests_on", "tradeoff"),
	}, "kind", "claims", "template", "slots")
	s["$defs"] = definitions()
	b, _ := json.Marshal(s)
	return b
}

// hypothesizeSchema is the input of `hypothesize` for lens l.
func hypothesizeSchema(l Lens) json.RawMessage {
	s := closed(map[string]any{
		"family":   map[string]any{"enum": names(l.Families)},
		"claims":   map[string]any{"type": "array", "items": map[string]any{"$ref": "#/$defs/claim"}, "minItems": 1, "maxItems": findings.MaxClaims, "description": "compare, min_support, non_empty or two_prop, over your own query reads"},
		"dir":      map[string]any{"enum": []string{"up", "down"}},
		"dated":    closed(map[string]any{"type": text("a type your reads start from"), "prop": text("a day-precise date property of it")}, "type", "prop"),
		"template": map[string]any{"enum": names(agentTemplates)},
		"slots":    map[string]any{"type": "object", "additionalProperties": map[string]any{"$ref": "#/$defs/slot"}},
		"goal":     text("the id of an active goal"),
	}, "family", "claims", "dir", "dated", "template", "slots")
	s["$defs"] = definitions()
	b, _ := json.Marshal(s)
	return b
}
