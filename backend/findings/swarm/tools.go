package swarm

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	protoschemas "github.com/helixdb/helix-foundry/backend/pb/proto"
)

// The tools are read-only and in process. Each read tool is one background Read of 1 to MaxItems items at the run's
// asked_at; results come back handle-rewritten and at most MaxResult bytes (handles.go), and every read is
// recorded in the actor's log, so a claim may cite it.

// itemDefs are the engine's definition (read_request.json) of the item each read tool takes.
var itemDefs = map[string]string{
	"query": "Query", "entity": "EntityLookup", "explain": "ExplainRead", "pattern": "PatternRead", "violations": "ViolationsRead", "evidence": "EvidenceRead",
}

// itemsSchemas are the input schemas of the read tools that take items: 1 to MaxItems of the engine's own definition of
// the item, so a model writes the shapes the engine takes instead of guessing them from a summary (the engine refuses
// an unknown field, and answers one refusal for a whole call). Descriptions are left out: the guide says what the parts
// mean, and the schema only has to say what is spelled.
var itemsSchemas = sync.OnceValue(func() map[string]string {
	var contract struct {
		Defs map[string]any `json:"$defs"`
	}
	if err := json.Unmarshal(protoschemas.OntologyAgentReadRequest, &contract); err != nil {
		panic(fmt.Sprintf("swarm: the embedded read_request.json: %v", err)) // a build defect
	}
	out := map[string]string{}
	for tool, root := range itemDefs {
		defs := map[string]any{}
		for pending := []string{root}; len(pending) > 0; {
			name := pending[len(pending)-1]
			pending = pending[:len(pending)-1]
			def, ok := contract.Defs[name]
			if !ok {
				panic(fmt.Sprintf("swarm: read_request.json has no %s", name))
			}
			if _, seen := defs[name]; !seen {
				defs[name] = withoutDescriptions(def)
				pending = append(pending, schemaRefs(def)...)
			}
		}
		b, _ := json.Marshal(map[string]any{"type": "object", "required": []string{"items"}, "$defs": defs, "properties": map[string]any{
			"items": map[string]any{"type": "array", "minItems": 1, "maxItems": MaxItems, "items": map[string]any{"$ref": "#/$defs/" + root}}}})
		out[tool] = string(b)
	}
	return out
})

// schemaRefs are the definitions a schema node refers to, at any depth.
func schemaRefs(node any) []string {
	var refs []string
	switch node := node.(type) {
	case map[string]any:
		for k, v := range node {
			if ref, ok := v.(string); ok && k == "$ref" {
				refs = append(refs, strings.TrimPrefix(ref, "#/$defs/"))
				continue
			}
			refs = append(refs, schemaRefs(v)...)
		}
	case []any:
		for _, v := range node {
			refs = append(refs, schemaRefs(v)...)
		}
	}
	return refs
}

// withoutDescriptions is a schema without its `description` keywords (a property may be named description: only the
// keyword of a schema is dropped).
func withoutDescriptions(node any) any {
	switch node := node.(type) {
	case map[string]any:
		out := make(map[string]any, len(node))
		for k, v := range node {
			switch {
			case k == "description":
				if _, isText := v.(string); !isText {
					out[k] = v
				}
			case k == "properties":
				props := map[string]any{}
				for name, p := range v.(map[string]any) {
					props[name] = withoutDescriptions(p)
				}
				out[k] = props
			default:
				out[k] = withoutDescriptions(v)
			}
		}
		return out
	case []any:
		out := make([]any, len(node))
		for i, v := range node {
			out[i] = withoutDescriptions(v)
		}
		return out
	}
	return node
}

// readKinds maps a read tool to its Read item kind.
var readKinds = map[string]string{
	"query": "query", "entity": "entity", "explain": "explain", "pattern": "pattern", "violations": "violations",
	"evidence": "evidence", "schema": "view", "measures": "measures", "sections": "sections",
}

func def(name, desc, schema string) llm.Tool {
	return llm.Tool{Name: name, Description: desc, InputSchema: json.RawMessage(schema)}
}

// readTools are the tools every conversation that reads has.
func readTools() []llm.Tool {
	return []llm.Tool{
		def("query", "Run 1 to 5 typed queries (rows, count, group_count, aggregate or fold; filters has, lacks, stated_by). Each answer comes back under a read handle (r4 …) you may cite in claims.", itemsSchemas()["query"]),
		def("entity", "Read 1 to 5 entities with their properties and links. An entity is {\"type\":T,\"id\":handle}: the handle (n1 …) of an entity an answer showed you.", itemsSchemas()["entity"]),
		def("explain", "Explain why 1 to 5 derived facts or flags hold, as a proof tree. An entity argument is {\"type\":T,\"id\":handle}.", itemsSchemas()["explain"]),
		def("pattern", "Match 1 to 5 patterns of the ontology. An entity argument is {\"type\":T,\"id\":handle}.", itemsSchemas()["pattern"]),
		def("violations", "List the records breaking 1 to 5 constraints. An entity is {\"type\":T,\"id\":handle}.", itemsSchemas()["violations"]),
		def("evidence", "Read the stored rows and quotes behind 1 to 5 facts. An entity is {\"type\":T,\"id\":handle}.", itemsSchemas()["evidence"]),
		def("schema", "The version's types, properties, links and rules.", `{"type":"object"}`),
		def("measures", "Plan measures by key (a segmented or seasonal window, a Series or a Cohort).", `{"type":"object","properties":{"keys":{"type":"array","items":{"type":"string"}}},"required":["keys"]}`),
	}
}

// MaxKeys is the most keys one `measures` call plans.
const MaxKeys = 10

// items turns a read tool's input into Read items.
func items(kind string, input json.RawMessage) ([]json.RawMessage, error) {
	if err := checkStrings(input); err != nil {
		return nil, err
	}
	switch kind {
	case "view":
		return []json.RawMessage{json.RawMessage(`{"view":{}}`)}, nil
	case "measures":
		var in struct {
			Keys []string `json:"keys"`
		}
		if err := decode(input, &in); err != nil {
			return nil, err
		}
		if len(in.Keys) == 0 || len(in.Keys) > MaxKeys {
			return nil, fmt.Errorf("1 to %d keys", MaxKeys)
		}
		return []json.RawMessage{mustItem("measures", map[string]any{"keys": in.Keys})}, nil
	}
	var in struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := decode(input, &in); err != nil {
		return nil, err
	}
	if len(in.Items) == 0 || len(in.Items) > MaxItems {
		return nil, fmt.Errorf("1 to %d items", MaxItems)
	}
	out := make([]json.RawMessage, len(in.Items))
	for i, it := range in.Items {
		out[i] = mustItem(kind, it)
	}
	return out, nil
}

func mustItem(kind string, v any) json.RawMessage {
	b, err := json.Marshal(map[string]any{kind: v})
	if err != nil {
		panic(fmt.Sprintf("swarm: read item does not encode: %v", err)) // v came from JSON
	}
	return b
}

// runRead runs a read tool. The entity handles in its input (an entity's `id`, a start's `ids`) are the stored ids they
// stand for: answers show a model handles only.
func (a *actor) runRead(ctx context.Context, u llm.ToolUse) toolResult {
	input := u.Input
	if k := readKinds[u.Name]; k != "view" && k != "measures" {
		var doc any
		if json.Unmarshal(input, &doc) == nil {
			input, _ = json.Marshal(a.handles.resolve(doc))
		}
	}
	its, err := items(readKinds[u.Name], input)
	if err != nil {
		return fail("%s: %v", u.Name, err)
	}
	return a.read(ctx, its, nil)
}

// FindTypes is the most types one `find` searches.
const FindTypes = 12

// find searches every type (or the ones named) for text: up to FindTypes `query` items with start.text, ten rows
// each, in Read calls of MaxItems.
func (a *actor) find(ctx context.Context, input json.RawMessage) toolResult {
	if err := checkStrings(input); err != nil {
		return fail("find: %v", err)
	}
	var in struct {
		Text  string   `json:"text"`
		Types []string `json:"types"`
	}
	if err := decode(input, &in); err != nil {
		return fail("find: %v", err)
	}
	if in.Text == "" {
		return fail("find: text is empty")
	}
	types := in.Types
	if len(types) == 0 {
		for t := range a.env.Scene.Schema.Types {
			types = append(types, t)
		}
		sort.Strings(types)
	}
	if len(types) > FindTypes {
		types = types[:FindTypes]
	}
	for _, t := range types {
		if _, ok := a.env.Scene.Schema.Types[t]; !ok {
			return fail("find: %q is not a type of the version", t)
		}
	}
	var results []json.RawMessage
	for chunk := range slices.Chunk(types, MaxItems) {
		its := make([]json.RawMessage, len(chunk))
		for i, t := range chunk {
			q, _ := json.Marshal(map[string]any{"start": map[string]any{"type": t, "text": in.Text}, "return": map[string]any{"rows": map[string]any{"limit": 10}}})
			its[i] = mustItem("query", json.RawMessage(q))
		}
		r := a.readBy(ctx, its, chunk, byCode)
		if a.fatal != "" || r.isErr {
			return r
		}
		results = append(results, json.RawMessage(r.content))
	}
	b, _ := json.Marshal(results)
	return toolResult{content: string(b)}
}

// MaxSectionHits is the most sections one search returns.
const MaxSectionHits = 10

// sectionsTool is the hunter's `sections`: Ask's section search over documents, one item.
func (a *actor) sectionsTool(ctx context.Context, input json.RawMessage) toolResult {
	if err := checkStrings(input); err != nil {
		return fail("sections: %v", err)
	}
	var in struct {
		Text  string          `json:"text"`
		Or    []string        `json:"or,omitempty"`
		Scope json.RawMessage `json:"scope"`
		Limit int             `json:"limit"`
	}
	if err := decode(input, &in); err != nil {
		return fail("sections: %v", err)
	}
	if in.Text == "" || in.Limit < 1 || in.Limit > MaxSectionHits || len(in.Scope) == 0 || len(in.Or) > 8 {
		return fail("sections: text, a scope and a limit of 1 to %d", MaxSectionHits)
	}
	if a.sections.Bytes > MaxSectionBytes || a.sections.Docs > MaxSectionDocs {
		return toolResult{content: `[{"outcome":"budget"}]`}
	}
	return a.read(ctx, []json.RawMessage{mustItem("sections", json.RawMessage(input))}, nil)
}
