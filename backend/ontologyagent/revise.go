package ontologyagent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"

	"github.com/BurntSushi/toml"

	agentv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/ontology_agent/v1"
	"github.com/helixdb/helix-foundry/backend/snapshot"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// ReviseDefinition is the immutable draft the agent rebuilt. JSON fields carry
// serialized JSON, not a second, backend-owned interpretation of DraftView.
type ReviseDefinition struct {
	OntologyTOML  string `json:"ontology_toml"`
	MappingsTOML  string `json:"mappings_toml"`
	DraftJSON     string `json:"draft_json"`
	QuestionsJSON string `json:"questions_json"`
}

// ReviseEval is the current load a revision is measured on, read through a
// read-only proxy (schema/revise_request.json Eval). Load is its id, the id
// of the job that created it (printable ASCII, no space); OntologyVersion is
// the version its marker records, and OntologyTOML and MappingsTOML that
// version's ontology.toml and mappings.toml as stored, never the draft's: the
// engine reads the load's People enrichment item from MappingsTOML, and a
// constraint over what only its profiles filled is not measured on the load.
// Either file not parsing refuses the revision (Evaluation). The engine
// measures on the load only if the revised draft keeps the load's types,
// links and props and the marker records OntologyVersion; otherwise it
// reports no_comparable_load and caps changed constraints at warn.
// Evaluation never writes to this target.
type ReviseEval struct {
	Database        string          `json:"database"`
	Load            string          `json:"load"`
	OntologyVersion model.LoadLabel `json:"ontology_version"`
	OntologyTOML    string          `json:"ontology_toml"`
	MappingsTOML    string          `json:"mappings_toml"`
	Helix           HelixTarget     `json:"helix"`
}

// ReviseRequest is Revise's unary request: edits of the definition, or a
// partition of it into subgraphs (contract 4.40.0, a oneOf of the two). The
// agent owns edit policy (including identifiers-only type edits), the
// partition's checks, compilation and evaluation. Its JSON is
// {definition, edits, eval?, columns?} or {definition, partition}: a
// partition measures nothing, so it takes no Eval or Columns.
type ReviseRequest struct {
	Definition ReviseDefinition
	// Change is model.OntologyEdits or a model.OntologyPartition.
	Change model.OntologyChange
	Eval   *ReviseEval
	// Columns are the columns of each table the definition's mappings read,
	// by source id (MappedColumns): the engine has no catalog, and refuses a
	// mapping put that binds a column its table lacks, or one of a table
	// whose columns aren't given, since a load would refuse that mapping.
	Columns map[string][]string
}

// reviseEditsRequest is the request's first arm on the wire.
type reviseEditsRequest struct {
	Definition ReviseDefinition    `json:"definition"`
	Edits      model.OntologyEdits `json:"edits"`
	Eval       *ReviseEval         `json:"eval,omitempty"`
	Columns    map[string][]string `json:"columns,omitempty"`
}

// MarshalJSON writes the arm the change asks for; a partition with an
// evaluation or columns, or a request with no change, is an error.
func (r ReviseRequest) MarshalJSON() ([]byte, error) {
	switch c := r.Change.(type) {
	case model.OntologyEdits:
		return json.Marshal(reviseEditsRequest{Definition: r.Definition, Edits: c, Eval: r.Eval, Columns: r.Columns})
	case model.OntologyPartition:
		if r.Eval != nil || r.Columns != nil {
			return nil, fmt.Errorf("a partition is measured on nothing: it takes no eval or columns")
		}
		return json.Marshal(struct {
			Definition ReviseDefinition        `json:"definition"`
			Partition  model.OntologyPartition `json:"partition"`
		}{r.Definition, c})
	default:
		return nil, fmt.Errorf("a revise request holds edits or a partition")
	}
}

// UnmarshalJSON reads either arm, refusing both changes or neither, and a
// partition beside eval or columns.
func (r *ReviseRequest) UnmarshalJSON(raw []byte) error {
	var fields struct {
		reviseEditsRequest
		Edits     json.RawMessage `json:"edits"`
		Partition json.RawMessage `json:"partition"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	*r = ReviseRequest{Definition: fields.Definition, Eval: fields.Eval, Columns: fields.Columns}
	switch {
	case (fields.Edits == nil) == (fields.Partition == nil):
		return fmt.Errorf("a revise request holds edits or a partition")
	case fields.Partition != nil:
		if r.Eval != nil || r.Columns != nil {
			return fmt.Errorf("a partition is measured on nothing: it takes no eval or columns")
		}
		var p model.OntologyPartition
		if err := json.Unmarshal(fields.Partition, &p); err != nil {
			return err
		}
		r.Change = p
	default:
		var edits model.OntologyEdits
		if err := json.Unmarshal(fields.Edits, &edits); err != nil {
			return err
		}
		r.Change = edits
	}
	return nil
}

// MembershipChange is what a revised definition changed beyond subgraph
// membership: MembershipMappings or MembershipOntology.
type MembershipChange string

const (
	// MembershipMappings is mappings.toml, which a partition never changes.
	MembershipMappings MembershipChange = "mappings"
	// MembershipOntology is ontology.toml beyond its subgraphs and their
	// members, or a file that doesn't read.
	MembershipOntology MembershipChange = "ontology"
)

func (c MembershipChange) Error() string {
	return "the revision changed " + string(c) + " beyond subgraph membership"
}

// MembershipOnly reports whether revised differs from parent in subgraph
// membership alone, as a partition must: nil, or the MembershipChange that
// says what else changed. mappings_toml must be byte-equal, and the two
// ontology_toml files equal as TOML once the top-level subgraphs table and
// the subgraph key of every types, relations, rules and constraints table are
// removed. A file that doesn't read as TOML is a MembershipOntology change.
func MembershipOnly(parent, revised ReviseDefinition) error {
	if parent.MappingsTOML != revised.MappingsTOML {
		return MembershipMappings
	}
	withoutMembership := func(text string) (map[string]any, error) {
		var file map[string]any
		if _, err := toml.Decode(text, &file); err != nil {
			return nil, err
		}
		delete(file, "subgraphs")
		for _, section := range []string{"types", "relations", "rules", "constraints"} {
			tables, _ := file[section].(map[string]any)
			for _, table := range tables {
				if table, ok := table.(map[string]any); ok {
					delete(table, "subgraph")
				}
			}
		}
		return file, nil
	}
	before, err := withoutMembership(parent.OntologyTOML)
	if err != nil {
		return MembershipOntology
	}
	after, err := withoutMembership(revised.OntologyTOML)
	if err != nil || !reflect.DeepEqual(before, after) {
		return MembershipOntology
	}
	return nil
}

// MappedColumns are the columns of each connector table the mappings in
// mappingsTOML read, by the table's source id (TableSourceID), for
// ReviseRequest.Columns: the top-level fields of its newest snapshot's first
// CatalogRows rows, as the engine's catalog of the table's file lists them
// when a load reads it (a field the sync declares but those rows lack isn't
// one a load accepts). Tables read is the mappings' sources; a table file of
// a document set, or a table that is gone or has no snapshot, has no entry,
// so the engine refuses a new column of it. Mappings that don't parse read
// nothing.
func MappedColumns(ctx context.Context, db ColumnStore, snapshots snapshot.Store, workspaceID, mappingsTOML string) (map[string][]string, error) {
	var file struct {
		Mappings map[string]struct {
			Source string `toml:"source"`
		} `toml:"mappings"`
	}
	if _, err := toml.Decode(mappingsTOML, &file); err != nil || len(file.Mappings) == 0 {
		return nil, nil
	}
	read := map[string]bool{}
	for _, m := range file.Mappings {
		read[m.Source] = true
	}
	connectors, err := db.ListConnectors(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("list connectors: %w", err)
	}
	columns := map[string][]string{}
	for _, c := range connectors {
		tables, err := db.ListConnectorTables(ctx, workspaceID, c.ID)
		if err != nil {
			return nil, fmt.Errorf("list connector %s's tables: %w", c.ID, err)
		}
		for _, t := range tables {
			id := TableSourceID(c.ID, t.TableName)
			if !read[id] || t.S3Key == "" {
				continue
			}
			rows, err := snapshot.Head(ctx, snapshots, t.S3Key, CatalogRows)
			if errors.Is(err, snapshot.ErrMissing) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("read table %s's snapshot: %w", t.TableName, err)
			}
			seen := map[string]bool{}
			for _, row := range rows {
				for field := range row {
					seen[field] = true
				}
			}
			columns[id] = slices.Sorted(maps.Keys(seen))
		}
	}
	return columns, nil
}

// CatalogRows is how many records the engine reads a JSONL file's fields
// from (crates/sources: a file catalog is the union of the top-level fields
// of its first 1000 records).
const CatalogRows = 1000

// ColumnStore is what MappedColumns reads: a workspace's connectors and
// their synced tables.
type ColumnStore interface {
	ListConnectors(ctx context.Context, workspaceID string) ([]*model.Connector, error)
	ListConnectorTables(ctx context.Context, workspaceID, connectorID string) ([]*model.ConnectorTable, error)
}

// ReviseStatus is how a revision ended: revised, with a complete definition
// and the whole draft's rule counts, or refused, with neither.
type ReviseStatus string

const (
	ReviseRevised ReviseStatus = "revised"
	ReviseRefused ReviseStatus = "refused"
)

// ReviseFindingCode is a stable agent refusal or nonfatal coverage/lint code.
// Lint and no_comparable_load may come with a revised result; budget comes
// alone, in a refusal with no cards: measuring on the load needed more rule
// instances or wall time than the engine allows, and no card comes from part
// of a measurement.
type ReviseFindingCode string

const (
	ReviseEditNotAllowed    ReviseFindingCode = "EditNotAllowed"
	ReviseInvalidDefinition ReviseFindingCode = "InvalidDefinition"
	ReviseInvalidEdit       ReviseFindingCode = "InvalidEdit"
	ReviseValidation        ReviseFindingCode = "Validation"
	ReviseEvaluation        ReviseFindingCode = "Evaluation"
	ReviseLint              ReviseFindingCode = "Lint"
	ReviseNoComparableLoad  ReviseFindingCode = "no_comparable_load"
	ReviseBudget            ReviseFindingCode = "budget"
)

// ReviseBoundary is the boundary between subgraphs a finding breaks
// (contract 4.40.0, schema/revise_result.json $defs/Boundary): the stable
// code a reader acts on, where the finding's message is for a person.
// Structural codes are about the declaration itself, crossings about an item
// that reaches past its subgraph, and the plan's codes about a partition's
// homes; BoundaryMore ends a list cut at 100.
type ReviseBoundary string

const (
	BoundarySubgraphName               ReviseBoundary = "subgraph_name"
	BoundaryTooManySubgraphs           ReviseBoundary = "too_many_subgraphs"
	BoundarySubgraphDescriptionEmpty   ReviseBoundary = "subgraph_description_empty"
	BoundarySubgraphDescriptionTooLong ReviseBoundary = "subgraph_description_too_long"
	BoundaryUnknownUse                 ReviseBoundary = "unknown_use"
	BoundaryUsesItself                 ReviseBoundary = "uses_itself"
	BoundaryUsesCycle                  ReviseBoundary = "uses_cycle"
	BoundaryExportNotType              ReviseBoundary = "export_not_type"
	BoundaryExportElsewhere            ReviseBoundary = "export_elsewhere"
	BoundaryUnknownSubgraph            ReviseBoundary = "unknown_subgraph"
	BoundarySubgraphWithoutSubgraphs   ReviseBoundary = "subgraph_without_subgraphs"
	BoundaryNoSubgraph                 ReviseBoundary = "no_subgraph"
	BoundaryLinkUnbridged              ReviseBoundary = "link_unbridged"
	BoundaryEndNotExported             ReviseBoundary = "end_not_exported"
	BoundaryImpliesAcross              ReviseBoundary = "implies_across"
	BoundaryRelationAcross             ReviseBoundary = "relation_across"
	BoundaryChainStepHidden            ReviseBoundary = "chain_step_hidden"
	BoundaryRuleReadsHidden            ReviseBoundary = "rule_reads_hidden"
	BoundaryRuleReadsPrivate           ReviseBoundary = "rule_reads_private"
	BoundaryRuleSharesPredicate        ReviseBoundary = "rule_shares_predicate"
	BoundaryRuleForeignHead            ReviseBoundary = "rule_foreign_head"
	BoundaryMappingSpansSubgraphs      ReviseBoundary = "mapping_spans_subgraphs"
	BoundaryMappingCreatesForeign      ReviseBoundary = "mapping_creates_foreign"
	BoundaryMappingResolvesHidden      ReviseBoundary = "mapping_resolves_hidden"
	BoundaryRouteSpansSubgraphs        ReviseBoundary = "route_spans_subgraphs"
	BoundaryRouteResolvesHidden        ReviseBoundary = "route_resolves_hidden"
	BoundaryEnrichmentSpansSubgraphs   ReviseBoundary = "enrichment_spans_subgraphs"
	BoundaryPlanUnknownItem            ReviseBoundary = "plan_unknown_item"
	BoundaryPlanUnplaced               ReviseBoundary = "plan_unplaced"
	BoundaryMore                       ReviseBoundary = "more"
)

// reviseBoundaries are the contract's boundary codes, in its order.
var reviseBoundaries = []ReviseBoundary{
	BoundarySubgraphName, BoundaryTooManySubgraphs, BoundarySubgraphDescriptionEmpty, BoundarySubgraphDescriptionTooLong,
	BoundaryUnknownUse, BoundaryUsesItself, BoundaryUsesCycle, BoundaryExportNotType, BoundaryExportElsewhere,
	BoundaryUnknownSubgraph, BoundarySubgraphWithoutSubgraphs, BoundaryNoSubgraph, BoundaryLinkUnbridged,
	BoundaryEndNotExported, BoundaryImpliesAcross, BoundaryRelationAcross, BoundaryChainStepHidden,
	BoundaryRuleReadsHidden, BoundaryRuleReadsPrivate, BoundaryRuleSharesPredicate, BoundaryRuleForeignHead,
	BoundaryMappingSpansSubgraphs, BoundaryMappingCreatesForeign, BoundaryMappingResolvesHidden,
	BoundaryRouteSpansSubgraphs, BoundaryRouteResolvesHidden, BoundaryEnrichmentSpansSubgraphs,
	BoundaryPlanUnknownItem, BoundaryPlanUnplaced, BoundaryMore,
}

// ReviseFinding names an edited item, or nil for a whole-definition finding.
// Boundary is the subgraph boundary it breaks, nil for any other finding; it
// is kept through a decode and an encode, so a stored report carries it.
type ReviseFinding struct {
	Code     ReviseFindingCode `json:"code"`
	Boundary *ReviseBoundary   `json:"boundary,omitempty"`
	ItemID   *string           `json:"item_id"`
	Message  string            `json:"message"`
}

// UnmarshalJSON requires the schema's fields, including an explicit nullable
// item_id, and refuses a boundary the contract doesn't list (null is none).
func (f *ReviseFinding) UnmarshalJSON(raw []byte) error {
	var fields struct {
		Code     ReviseFindingCode `json:"code"`
		Boundary *ReviseBoundary   `json:"boundary"`
		ItemID   json.RawMessage   `json:"item_id"`
		Message  *string           `json:"message"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	switch fields.Code {
	case ReviseEditNotAllowed, ReviseInvalidDefinition, ReviseInvalidEdit, ReviseValidation, ReviseEvaluation, ReviseLint, ReviseNoComparableLoad,
		ReviseBudget:
	default:
		return fmt.Errorf("unknown revise finding code %q", fields.Code)
	}
	if fields.Message == nil || fields.ItemID == nil {
		return fmt.Errorf("revise finding requires message and item_id")
	}
	if fields.Boundary != nil && !slices.Contains(reviseBoundaries, *fields.Boundary) {
		return fmt.Errorf("unknown revise boundary %q", *fields.Boundary)
	}
	var id *string
	if err := json.Unmarshal(fields.ItemID, &id); err != nil {
		return err
	}
	*f = ReviseFinding{Code: fields.Code, Boundary: fields.Boundary, ItemID: id, Message: *fields.Message}
	return nil
}

// ReviseVerdict is the harness outcome for one evaluated item.
type ReviseVerdict string

const (
	ReviseRule        ReviseVerdict = "rule"
	ReviseWarn        ReviseVerdict = "warn"
	ReviseCardRefused ReviseVerdict = "refused"
)

// ReviseCard retains the agent's EvidenceCard JSON inside its per-item envelope.
// Its card's unmeasured says what its counts leave out: rows (a mapping
// missing from the dry run's sample), documents (preview coverage), both
// ("rows, documents"), load (no comparable load) or entities (some over the
// read budget). Any caps a constraint at warn; a rule that missing rows can
// fill is refused.
type ReviseCard struct {
	Item    string          `json:"item"`
	Verdict ReviseVerdict   `json:"verdict"`
	Card    json.RawMessage `json:"card"`
}

// ReviseResult preserves engine evidence. A refused result
// carries no definition; a revised result must carry a complete definition.
type ReviseResult struct {
	Status     ReviseStatus      `json:"status"`
	Definition *ReviseDefinition `json:"definition,omitempty"`
	Findings   []ReviseFinding   `json:"findings"`
	Cards      []ReviseCard      `json:"cards"`
	Rules      *RuleCounts       `json:"rules,omitempty"`
}

// ReviseKind is what a Revise request asked for, which decides what its
// revised result must hold: edits are measured on every rule and constraint,
// while a partition measures nothing and carries its parent's counts.
type ReviseKind int

const (
	// ReviseEdits is a request of edits (contract revise_request's first arm).
	ReviseEdits ReviseKind = iota + 1
	// RevisePartition is a request of a partition into subgraphs (4.40.0).
	RevisePartition
)

// DecodeReviseResult reads a Revise result (schema/revise_result.json) of a
// request of kind, refusing one the schema's union doesn't allow: exactly a
// revised result carries a complete definition (its four fields, with
// draft_json an object and questions_json an array) and rule counts, with
// every rule and constraint evaluated for edits and no more evaluated than
// there are for a partition, whose counts are its parent's; a refused one
// carries neither key, not even as null.
// Findings and cards are always arrays; every finding has its code, its
// nullable item_id and its message; every card its item, a known verdict and
// an evidence object; a budget finding is a refusal's only finding, with no
// cards. Unknown fields and trailing JSON are refused. Card evidence is kept
// as the engine wrote it; a finding's boundary is one the contract lists.
func DecodeReviseResult(raw []byte, kind ReviseKind) (ReviseResult, error) {
	var result ReviseResult
	if kind != ReviseEdits && kind != RevisePartition {
		return result, fmt.Errorf("unknown revise kind %d", kind)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&result); err != nil {
		return result, err
	}
	if decoder.More() {
		return result, fmt.Errorf("revise result has trailing JSON")
	}
	if result.Findings == nil || result.Cards == nil {
		return result, fmt.Errorf("revise result requires findings and cards arrays")
	}
	budget := slices.ContainsFunc(result.Findings, func(f ReviseFinding) bool { return f.Code == ReviseBudget })
	if budget && (result.Status != ReviseRefused || len(result.Findings) != 1 || len(result.Cards) != 0) {
		return result, fmt.Errorf("a budget finding refuses the revision alone, with no cards")
	}
	for _, card := range result.Cards {
		if card.Verdict != "rule" && card.Verdict != "warn" && card.Verdict != "refused" {
			return result, fmt.Errorf("unknown revise verdict %q", card.Verdict)
		}
		var evidence map[string]json.RawMessage
		if card.Item == "" || json.Unmarshal(card.Card, &evidence) != nil || evidence == nil {
			return result, fmt.Errorf("revise card requires item and evidence")
		}
	}
	// Refused variants omit these keys, including explicit null values.
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return result, err
	}
	switch result.Status {
	case ReviseRefused:
		if fields["definition"] != nil || fields["rules"] != nil {
			return result, fmt.Errorf("refused revision carries a definition or rules")
		}
	case ReviseRevised:
		if result.Rules == nil || result.Rules.Evaluated > result.Rules.Count ||
			(kind == ReviseEdits && result.Rules.Evaluated != result.Rules.Count) {
			return result, fmt.Errorf("revised result requires valid rule counts")
		}
		var counts struct {
			Count     *uint32 `json:"count"`
			Evaluated *uint32 `json:"evaluated"`
		}
		if err := json.Unmarshal(fields["rules"], &counts); err != nil || counts.Count == nil || counts.Evaluated == nil {
			return result, fmt.Errorf("revised result requires count and evaluated")
		}
		var definition map[string]json.RawMessage
		if err := json.Unmarshal(fields["definition"], &definition); err != nil {
			return result, err
		}
		for _, field := range []string{"ontology_toml", "mappings_toml", "draft_json", "questions_json"} {
			if len(definition[field]) == 0 || bytes.Equal(definition[field], []byte("null")) {
				return result, fmt.Errorf("revised definition requires %s", field)
			}
		}
		d := result.Definition
		var draft map[string]json.RawMessage
		var questions []json.RawMessage
		if d != nil {
			if json.Unmarshal([]byte(d.DraftJSON), &draft) != nil || json.Unmarshal([]byte(d.QuestionsJSON), &questions) != nil {
				return result, fmt.Errorf("revised definition has invalid draft or questions JSON")
			}
		}
		if d == nil || d.OntologyTOML == "" || draft == nil || questions == nil {
			return result, fmt.Errorf("revised result has no complete definition")
		}
	default:
		return result, fmt.Errorf("unknown revise status %q", result.Status)
	}
	return result, nil
}

// Revise calls the agent's unary Revise RPC. The worker's context bounds the whole run.
func (c *Client) Revise(ctx context.Context, request []byte) (json.RawMessage, error) {
	out, err := c.agent.Revise(ctx, &agentv1.ReviseRequest{RequestJson: string(request)})
	if err != nil {
		return nil, err
	}
	return json.RawMessage(out.GetResultJson()), nil
}
