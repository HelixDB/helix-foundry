package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"

	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	protoschemas "github.com/helixdb/helix-foundry/backend/pb/proto"
)

func (s *Service) FoundryReadGuide(
	_ context.Context, _ *Identity, _ *Call, input FoundryReadGuideInput,
) (FoundryReadGuideOutput, int, error) {
	out := FoundryReadGuideOutput{ReadKinds: engine.ReadKinds, MaxReads: engine.MaxReads, Notes: readGuideNotes}
	if input.Kind == "" {
		out.Kinds = readGuide.kinds
		return out, len(engine.ReadKinds), nil
	}
	schema, ok := readGuide.sections[input.Kind]
	if !ok {
		return FoundryReadGuideOutput{}, 0, detailedToolError{code: errCodeInvalidArguments, message: fmt.Sprintf(
			"kind is one of %s", strings.Join(engine.ReadKinds, ", "))}
	}
	out.Kind, out.Schema = input.Kind, schema
	return out, 1, nil
}

// readGuideNotes is what the guide says of every read, with its index and each kind's section.
const readGuideNotes = "Each read is an object with exactly one key, its kind: read the guide with that kind for its JSON Schema " +
	"before you send one. Name types, properties and links as the ontology's " +
	"definition does (helix_foundry_get_ontology). An entity is {\"type\", \"id\"} with its id as reads return it, " +
	"{\"type\", \"key\"} with its key's plain values as the source holds them (the value alone for a key of one property, " +
	"or an object of each key property's value), or {\"type\", \"name\"} with a name in any spelling; with a key or a name the " +
	"type may be left out, and a value several entities share is refused, naming them. A query starts from ids, keys or text: " +
	"text finds exact names, keys and identifiers first, then names that begin with it, then shared words, and rows keep that " +
	"order unless order_by sets one. " +
	// read_request.json says none of this: every Ask prompt carries it, and Ollama's floor
	// leaves no room (the engine's docs/grpc.md, 4.46.0).
	"A group_count or a group_by's bucket of a date or datetime is day, week (ISO), month, quarter or year, in time " +
	"order, or hour_of_day (a datetime's, labelled \"00:00\" to \"23:00\") or day_of_week (\"Mon\" to \"Sun\"), " +
	"in the cycle's order with a limit of at least 24 or 7, so every hour or day is kept. time_zone, an IANA zone " +
	"written in its own case (\"Europe/Berlin\"), reads a bucket's datetimes in local time, else UTC: an hour a " +
	"clock falls back repeats sums into one label, an hour it skips has no group, and where and today stay UTC. " +
	"An entity, pattern, explain, violations or query answer may carry unfilled: each rule it depends on whose `not` " +
	"reads a property few or none of its type's entities have in the load (filled of of, and a note), so that rule " +
	"holds there because the property is empty and checked nothing; say so rather than trusting the rule. " +
	"A row an answer cites comes as its source, mapping and row_key, without values: an evidence read of its entity with prop " +
	"lists the rows that set that property (of a fact, the rows that state the link), and a query of the entity gives the value. " +
	"Every read in a call has its own result, in order."

func (s *Service) ReadFoundryGraph(
	ctx context.Context, identity *Identity, call *Call, input ReadFoundryGraphInput,
) (ReadFoundryGraphOutput, int, error) {
	call.ResourceKind, call.ResourceID = "ontology", input.OntologyID
	if !ValidIDs([]string{input.WorkspaceID, input.OntologyID}, input.LoadID, input.WorkflowRunID) {
		return ReadFoundryGraphOutput{}, 0, errCodeInvalidArguments
	}
	reads, err := json.Marshal(input.Reads)
	if err != nil {
		return ReadFoundryGraphOutput{}, 0, errCodeInvalidArguments
	}
	// Checked here too, so a malformed read says what is wrong with it.
	if _, err := engine.ParseReads(string(reads)); err != nil {
		return ReadFoundryGraphOutput{}, 0, detailedToolError{code: errCodeInvalidArguments, message: err.Error()}
	}
	req := &foundryv1.ReadFoundryGraphRequest{
		WorkspaceId: input.WorkspaceID, OntologyId: input.OntologyID, LoadId: input.LoadID, ReadsJson: string(reads), WorkflowRunId: input.WorkflowRunID,
		ValidAt: input.ValidAt,
	}
	if err := s.AuthorizeFoundry(ctx, identity, req, QueryRead,
		"ReadFoundryGraph", "GetFoundryOntology", "GetFoundryLoad"); err != nil {
		return ReadFoundryGraphOutput{}, 0, err
	}
	if req.LoadId == "" {
		ontology, err := s.Foundry.GetFoundryOntology(ctx, &foundryv1.GetFoundryOntologyRequest{WorkspaceId: input.WorkspaceID, OntologyId: input.OntologyID})
		if err != nil {
			return ReadFoundryGraphOutput{}, 0, FoundryError(err)
		}
		if req.LoadId = ontology.GetOntology().GetCurrentLoad().GetId(); req.LoadId == "" {
			return ReadFoundryGraphOutput{}, 0, detailedToolError{code: errCodeFailedPrecondition, message: "the ontology has no current load to read"}
		}
	} else {
		// As in the website's load picker, a load is read once it has finished writing and
		// while it isn't being deleted; the backend refuses only a deleted one. The current
		// load always has.
		load, err := s.Foundry.GetFoundryLoad(ctx, &foundryv1.GetFoundryLoadRequest{WorkspaceId: input.WorkspaceID, OntologyId: input.OntologyID, Id: req.LoadId})
		if err != nil {
			return ReadFoundryGraphOutput{}, 0, FoundryError(err)
		}
		if loadStatus := load.GetLoad().GetStatus(); loadStatus != "ready" && loadStatus != "partial" && loadStatus != "failed" {
			return ReadFoundryGraphOutput{}, 0, detailedToolError{code: errCodeFailedPrecondition, message: fmt.Sprintf(
				"the load is %s; only a ready, partial or failed load can be read", loadStatus)}
		}
	}
	response, err := s.Foundry.ReadFoundryGraph(ctx, req)
	if err != nil {
		return ReadFoundryGraphOutput{}, 0, FoundryError(err)
	}
	return ReadFoundryGraphOutput{
		ContentTrust: contentTrustUntrusted, OntologyID: input.OntologyID, LoadID: req.LoadId, Result: UntrustedJSON(response.GetResultJson()),
	}, len(input.Reads), nil
}

// readGuide is the read contract the guide hands out, built from the read_request.json built
// into the binary: one that doesn't hold ReadItem, a kind a branch of it, and their
// definitions is a build defect.
var readGuide = func() ReadGuideSections {
	guide, err := ReadGuide(protoschemas.OntologyAgentReadRequest)
	if err != nil {
		panic(fmt.Sprintf("mcp: the embedded read_request.json: %v", err))
	}
	return guide
}()

// ReadGuideSections is the guide's index of read kinds, and each kind's section: the JSON
// Schema of one read of it.
type ReadGuideSections struct {
	kinds    []ReadKindGuide
	sections map[string]map[string]any
}

// ReadGuide is a read_request.json's ReadItem split by kind: each branch of its oneOf, with
// every definition the branch uses and none of the request's envelope, so the guide can't
// drift from what engine.ParseReads and the agent accept, and no one section holds all
// of them.
func ReadGuide(requestSchema []byte) (ReadGuideSections, error) {
	var request struct {
		Defs map[string]any `json:"$defs"`
	}
	if err := json.Unmarshal(requestSchema, &request); err != nil {
		return ReadGuideSections{}, err
	}
	item, _ := request.Defs["ReadItem"].(map[string]any)
	branches, _ := item["oneOf"].([]any)
	if len(branches) == 0 {
		return ReadGuideSections{}, errors.New("no ReadItem of kinds")
	}
	guide := ReadGuideSections{sections: map[string]map[string]any{}}
	for _, b := range branches {
		branch, _ := b.(map[string]any)
		properties, _ := branch["properties"].(map[string]any)
		if len(properties) != 1 {
			return ReadGuideSections{}, fmt.Errorf("a ReadItem branch of %d kinds", len(properties))
		}
		kind := slices.Collect(maps.Keys(properties))[0]
		defs := map[string]any{}
		pending := SchemaRefs(branch)
		for len(pending) > 0 {
			name := pending[len(pending)-1]
			pending = pending[:len(pending)-1]
			if _, seen := defs[name]; seen {
				continue
			}
			def, ok := request.Defs[name]
			if !ok {
				return ReadGuideSections{}, fmt.Errorf("no definition %q", name)
			}
			defs[name] = def
			pending = append(pending, SchemaRefs(def)...)
		}
		section := maps.Clone(branch)
		section["$schema"], section["$defs"] = "https://json-schema.org/draft/2020-12/schema", defs
		description, _ := branch["description"].(string)
		guide.kinds = append(guide.kinds, ReadKindGuide{Kind: kind, Description: description})
		guide.sections[kind] = section
	}
	return guide, nil
}

// SchemaRefs are the definitions a schema node refers to, at any depth.
func SchemaRefs(node any) []string {
	var refs []string
	switch node := node.(type) {
	case map[string]any:
		for key, value := range node {
			if ref, ok := value.(string); ok && key == "$ref" {
				refs = append(refs, strings.TrimPrefix(ref, "#/$defs/"))
				continue
			}
			refs = append(refs, SchemaRefs(value)...)
		}
	case []any:
		for _, value := range node {
			refs = append(refs, SchemaRefs(value)...)
		}
	}
	return refs
}
