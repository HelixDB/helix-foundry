package integration

// What an agent is shown of a finding is made safe here (plan §11): a string
// that came from the company's data or a model is {"untrusted": …}, the rest
// (kinds, operators, ids Foundry made, numbers) is as it is. A recorded answer
// keeps its shape, so a pointer into it is the pointer into what Foundry recorded.

// engineWords are the keys whose strings are the engine's own words (a kind, a
// function, an operator, the version's names) or Foundry's own ids of evidence
// and claims: shown as they are. Every other string of a recorded read, answer,
// claim or text is graph data, and is wrapped.
var engineWords = map[string]bool{
	"kind": true, "fn": true, "op": true, "code": true, "grain": true, "terminal": true, "dir": true, "type": true, "via": true, "to": true,
	"prop": true, "pred": true, "stopped": true, "link": true, "template": true, "slot": true, "e": true, "p": true, "values": true, "count": true,
	"evidence": true, "claim": true, "claims": true, "pointer": true, "hash": true, "provenance": true,
}

// criteriaValues are the keys of a hunt's criteria and a metric's query whose
// contents are values or names someone typed (a person, or the hunter, a model),
// not the typed structure around them.
var criteriaValues = map[string]bool{"value": true, "ids": true, "keys": true, "text": true, "name": true}

// decodeUntrusted reads raw as exactly as it was written; a document that isn't
// JSON is one untrusted string.
func decodeUntrusted(raw string) (any, bool) {
	var v any
	if err := decodeExact([]byte(raw), &v); err != nil {
		return untrusted(raw), false
	}
	return v, true
}

// wrapStrings wraps every string of v but those under a key of plain.
func wrapStrings(v any, plain map[string]bool, key string) any {
	switch v := v.(type) {
	case string:
		if plain[key] {
			return v
		}
		return untrusted(v)
	case []any:
		for i, item := range v {
			v[i] = wrapStrings(item, plain, key)
		}
	case map[string]any:
		for k, item := range v {
			v[k] = wrapStrings(item, plain, k)
		}
	}
	return v
}

// wrapKeys wraps every string at or under a key of keys: what was typed in
// a value position, never the typed structure.
func wrapKeys(v any, keys map[string]bool, inside bool) any {
	switch v := v.(type) {
	case string:
		if inside {
			return untrusted(v)
		}
	case []any:
		for i, item := range v {
			v[i] = wrapKeys(item, keys, inside)
		}
	case map[string]any:
		for k, item := range v {
			v[k] = wrapKeys(item, keys, inside || keys[k])
		}
	}
	return v
}

// untrustedGraph is a document of graph data (a recorded read's answer, a flip's
// operands) with its strings wrapped.
func untrustedGraph(raw string) any {
	v, ok := decodeUntrusted(raw)
	if !ok {
		return v
	}
	return exactNumbers(wrapStrings(v, engineWords, ""))
}

// untrustedCriteria is a hunt's criteria or a metric's query, as update_goal
// takes them, with the values typed into them wrapped.
func untrustedCriteria(raw string) any {
	v, ok := decodeUntrusted(raw)
	if !ok {
		return v
	}
	return exactNumbers(wrapKeys(v, criteriaValues, false))
}

// untrustedProof is a finding's proof JSON, each recorded read, answer, claim and
// the text with its graph strings wrapped, and its claims by id. A proof that
// can't be read is one untrusted string.
func untrustedProof(raw string) (any, map[string]any) {
	v, ok := decodeUntrusted(raw)
	proof, isObject := v.(map[string]any)
	if !ok || !isObject {
		return untrusted(raw), nil
	}
	claims := map[string]any{}
	if evidence, ok := proof["evidence"].([]any); ok {
		for _, e := range evidence {
			if item, ok := e.(map[string]any); ok {
				for _, key := range []string{"read", "answer", "resolved"} {
					item[key] = wrapStrings(item[key], engineWords, key)
				}
			}
		}
	}
	if list, ok := proof["claims"].([]any); ok {
		for _, c := range list {
			if item, ok := c.(map[string]any); ok {
				item["claim"] = wrapStrings(item["claim"], engineWords, "claim")
				if id, ok := item["id"].(string); ok {
					claims[id] = item["claim"]
				}
			}
		}
	}
	proof["text"] = wrapStrings(proof["text"], engineWords, "text")
	return exactNumbers(proof), claims
}
