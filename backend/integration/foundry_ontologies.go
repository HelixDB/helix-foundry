package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"

	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func (s *Service) ListFoundryOntologies(
	ctx context.Context, identity *Identity, call *Call, input ListFoundryOntologiesInput,
) (ListFoundryOntologiesOutput, int, error) {
	call.ResourceKind, call.ResourceID = "workspace", input.WorkspaceID
	if !ValidIDs([]string{input.WorkspaceID}) || len(input.PageToken) > 1024 {
		return ListFoundryOntologiesOutput{}, 0, errCodeInvalidArguments
	}
	req := &foundryv1.ListFoundryOntologiesRequest{WorkspaceId: input.WorkspaceID, PageToken: input.PageToken}
	// A key lists only the ontologies it may read, so it needs no Workspace-wide grant.
	if identity.ServiceKey {
		if identity.WorkspaceID != input.WorkspaceID {
			return ListFoundryOntologiesOutput{}, 0, errCodeNotFound
		}
	} else if err := s.AuthorizeFoundry(ctx, identity, req, foundryUserOnly, "ListFoundryOntologies"); err != nil {
		return ListFoundryOntologiesOutput{}, 0, err
	}
	response, err := s.Foundry.ListFoundryOntologies(ctx, req)
	if err != nil {
		return ListFoundryOntologiesOutput{}, 0, FoundryError(err)
	}
	out := ListFoundryOntologiesOutput{
		ContentTrust: contentTrustUntrusted, NextPage: response.GetNextPageToken(), Ontologies: []FoundryOntologyOutput{},
	}
	for _, o := range response.GetOntologies() {
		if identity.ServiceKey && !identity.Allows(input.WorkspaceID, o.GetProjectId(),
			QueryRead) {
			continue
		}
		out.Ontologies = append(out.Ontologies, s.FoundryOntology(identity, input.WorkspaceID, o))
	}
	// A key also lists, on the first page, what source grants give it.
	if identity.ServiceKey && identity.AsGrantee != nil && input.PageToken == "" {
		granted, err := s.Foundry.ListFoundryOntologies(identity.AsGrantee(ctx), &foundryv1.ListFoundryOntologiesRequest{WorkspaceId: input.WorkspaceID})
		switch {
		// A key that lists through its own grant still does, as it did before source grants.
		case err != nil && identity.HasPermission(PermissionDatabaseQueryRead):
			return out, len(out.Ontologies), nil
		case err != nil:
			return ListFoundryOntologiesOutput{}, 0, FoundryError(err)
		}
		for _, o := range granted.GetOntologies() {
			if !slices.ContainsFunc(out.Ontologies, func(listed FoundryOntologyOutput) bool { return listed.ID == o.GetId() }) {
				out.Ontologies = append(out.Ontologies, s.FoundryOntology(identity, input.WorkspaceID, o))
			}
		}
	}
	return out, len(out.Ontologies), nil
}

func (s *Service) GetFoundryOntology(
	ctx context.Context, identity *Identity, call *Call, input OntologyInput,
) (GetFoundryOntologyOutput, int, error) {
	call.ResourceKind, call.ResourceID = "ontology", input.OntologyID
	ws, id := input.WorkspaceID, input.OntologyID
	if !ValidIDs([]string{ws, id}) {
		return GetFoundryOntologyOutput{}, 0, errCodeInvalidArguments
	}
	req := &foundryv1.GetFoundryOntologyRequest{WorkspaceId: ws, OntologyId: id}
	if err := s.AuthorizeFoundry(ctx, identity, req, QueryRead,
		"GetFoundryOntology", "GetCurrentOntologyVersion", "ListOntologyVersions", "ListFoundryLoads",
		"ListOntologyGenerations", "ListFoundryDocumentSets", "ListConnectors"); err != nil {
		// A grantee gets the ontology and the load its grants cover, with that load's version.
		if identity.IsGrantee == nil || s.AuthorizeFoundry(ctx, identity, req, QueryRead,
			"GetFoundryOntology", "GetFoundryLoad", "GetOntologyVersion") != nil || !identity.IsGrantee(ctx) {
			return GetFoundryOntologyOutput{}, 0, err
		}
		return s.granteeFoundryOntology(ctx, identity, req)
	}
	// The ontology first, so one that isn't there costs one read. The rest don't depend on each
	// other, and an agent calls this repeatedly as it sets up, so they run at once.
	ontology, err := s.Foundry.GetFoundryOntology(ctx, req)
	if err != nil {
		return GetFoundryOntologyOutput{}, 0, FoundryError(err)
	}
	var (
		current     *foundryv1.OntologyVersionResponse
		versions    *foundryv1.ListOntologyVersionsResponse
		loads       *foundryv1.ListFoundryLoadsResponse
		generations *foundryv1.ListOntologyGenerationsResponse
		sets        *foundryv1.ListFoundryDocumentSetsResponse
	)
	reads, readCtx := errgroup.WithContext(ctx)
	reads.Go(func() (err error) {
		current, err = s.Foundry.GetCurrentOntologyVersion(readCtx, &foundryv1.GetCurrentOntologyVersionRequest{WorkspaceId: ws, OntologyId: id})
		return err
	})
	reads.Go(func() (err error) {
		versions, err = s.Foundry.ListOntologyVersions(readCtx, &foundryv1.ListOntologyVersionsRequest{WorkspaceId: ws, OntologyId: id, Limit: foundryListLimit})
		return err
	})
	reads.Go(func() (err error) {
		loads, err = s.Foundry.ListFoundryLoads(readCtx, &foundryv1.ListFoundryLoadsRequest{WorkspaceId: ws, OntologyId: id})
		return err
	})
	reads.Go(func() (err error) {
		generations, err = s.Foundry.ListOntologyGenerations(readCtx, &foundryv1.ListOntologyGenerationsRequest{WorkspaceId: ws, OntologyId: id, Limit: foundryListLimit})
		return err
	})
	// Sets are the Workspace's; the ontology's are those its current version reads.
	reads.Go(func() (err error) {
		sets, err = s.Foundry.ListFoundryDocumentSets(readCtx, &foundryv1.ListFoundryDocumentSetsRequest{WorkspaceId: ws})
		return err
	})
	if err := reads.Wait(); err != nil {
		// A member restricted to source grants, whom Foundry serves as a grantee.
		if identity.IsGrantee != nil && status.Code(err) == codes.PermissionDenied {
			return s.granteeFoundryOntology(ctx, identity, req)
		}
		return GetFoundryOntologyOutput{}, 0, FoundryError(err)
	}
	out := GetFoundryOntologyOutput{
		ContentTrust: contentTrustUntrusted, Ontology: s.FoundryOntology(identity, ws, ontology.GetOntology()),
		Versions: make([]FoundryVersionOutput, 0, len(versions.GetVersions())), Loads: make([]FoundryLoadOutput, 0, len(loads.GetLoads())),
		Generations:  make([]FoundryGenerationOutput, 0, len(generations.GetGenerations())),
		DocumentSets: []FoundryDocumentSetOutput{}, OtherDocumentSets: []FoundryDocumentSetOutput{},
	}
	if current.GetVersion() != nil {
		version := s.FoundryVersion(ws, id, current.GetVersion(), false)
		out.CurrentVersion = &version
	}
	for _, v := range versions.GetVersions() {
		out.Versions = append(out.Versions, s.FoundryVersion(ws, id, v, false))
	}
	for _, load := range loads.GetLoads() {
		out.Loads = append(out.Loads, s.FoundryLoad(ws, id, load))
	}
	if out.Ontology.CurrentLoad != nil {
		loaded, err := s.loadVersion(ctx, identity, req, ontology.GetOntology().GetCurrentLoad().GetVersionId(),
			append([]*foundryv1.OntologyVersion{current.GetVersion()}, versions.GetVersions()...))
		if err != nil {
			return GetFoundryOntologyOutput{}, 0, err
		}
		out.Ontology.CurrentLoad.Subgraphs = subgraphNames(loaded)
	}
	sources, err := s.EventSourceIDs(ctx, identity, ws, sets, generations.GetGenerations()...)
	if err != nil {
		return GetFoundryOntologyOutput{}, 0, FoundryError(err)
	}
	for _, gen := range generations.GetGenerations() {
		generation := s.FoundryGeneration(ws, id, gen)
		generation.EventSources = EventSourceReads(gen, sources)
		out.Generations = append(out.Generations, generation)
	}
	for _, set := range sets.GetSets() {
		if !slices.Contains(current.GetVersion().GetDocumentSetIds(), set.GetId()) {
			out.OtherDocumentSets = append(out.OtherDocumentSets, FoundryDocumentSet(set))
			continue
		}
		out.DocumentSets = append(out.DocumentSets, FoundryDocumentSet(set))
	}
	return out, 1, nil
}

// granteeFoundryOntology is the ontology as a grantee reads it: the load its grants cover and
// that load's version, projected to what they hold, with none of its other versions, loads or
// generations.
func (s *Service) granteeFoundryOntology(ctx context.Context, identity *Identity, req *foundryv1.GetFoundryOntologyRequest) (
	GetFoundryOntologyOutput, int, error) {
	ws, id := req.GetWorkspaceId(), req.GetOntologyId()
	ontology, err := s.Foundry.GetFoundryOntology(ctx, req)
	if err != nil {
		return GetFoundryOntologyOutput{}, 0, FoundryError(err)
	}
	out := GetFoundryOntologyOutput{
		ContentTrust: contentTrustUntrusted, Ontology: s.FoundryOntology(identity, ws, ontology.GetOntology()),
		Versions: []FoundryVersionOutput{}, Loads: []FoundryLoadOutput{}, Generations: []FoundryGenerationOutput{},
		DocumentSets: []FoundryDocumentSetOutput{}, OtherDocumentSets: []FoundryDocumentSetOutput{},
	}
	loadID := ontology.GetOntology().GetCurrentLoad().GetId()
	if loadID == "" {
		return out, 1, nil
	}
	load, err := s.Foundry.GetFoundryLoad(ctx, &foundryv1.GetFoundryLoadRequest{WorkspaceId: ws, OntologyId: id, Id: loadID})
	if err != nil {
		return GetFoundryOntologyOutput{}, 0, FoundryError(err)
	}
	out.Loads = append(out.Loads, s.FoundryLoad(ws, id, load.GetLoad()))
	version, err := s.Foundry.GetOntologyVersion(ctx, &foundryv1.GetOntologyVersionRequest{WorkspaceId: ws, OntologyId: id, Id: load.GetLoad().GetVersionId()})
	if err != nil {
		return GetFoundryOntologyOutput{}, 0, FoundryError(err)
	}
	current := s.foundryVersion(ws, id, version.GetVersion(), false, true)
	out.CurrentVersion = &current
	// Projected to what the grantee holds, as its current_version is: one that holds part of
	// the load is told only the subgraphs its subgraph grants give, and picks among those (the
	// API refuses any other), so one holding part by source grants alone has none to pick.
	if out.Ontology.CurrentLoad != nil {
		out.Ontology.CurrentLoad.Subgraphs = subgraphNames(version.GetVersion())
	}
	return out, 1, nil
}

// loadVersion is the current load's version, versionID: among read, the versions get_ontology
// has read already (the current one and the newest), else read on its own, as it is when the
// load is of an older version than those. Nil when the load names none.
func (s *Service) loadVersion(ctx context.Context, identity *Identity, ontology *foundryv1.GetFoundryOntologyRequest, versionID string,
	read []*foundryv1.OntologyVersion) (*foundryv1.OntologyVersion, error) {
	if versionID == "" {
		return nil, nil
	}
	if i := slices.IndexFunc(read, func(v *foundryv1.OntologyVersion) bool { return v.GetId() == versionID }); i >= 0 {
		return read[i], nil
	}
	req := &foundryv1.GetOntologyVersionRequest{WorkspaceId: ontology.GetWorkspaceId(), OntologyId: ontology.GetOntologyId(), Id: versionID}
	if err := s.AuthorizeFoundry(ctx, identity, req, QueryRead, "GetOntologyVersion"); err != nil {
		return nil, err
	}
	version, err := s.Foundry.GetOntologyVersion(ctx, req)
	if err != nil {
		return nil, FoundryError(err)
	}
	return version.GetVersion(), nil
}

// subgraphNames is the names of the subgraphs v declares, in its order; nil for none.
func subgraphNames(v *foundryv1.OntologyVersion) []string {
	var names []string
	for _, sg := range v.GetSubgraphs() {
		names = append(names, sg.GetName())
	}
	return names
}

func (s *Service) GetFoundryVersion(
	ctx context.Context, identity *Identity, call *Call, input GetFoundryVersionInput,
) (GetFoundryVersionOutput, int, error) {
	call.ResourceKind, call.ResourceID = "ontology", input.OntologyID
	if !ValidIDs([]string{input.WorkspaceID, input.OntologyID, input.VersionID}) {
		return GetFoundryVersionOutput{}, 0, errCodeInvalidArguments
	}
	req := &foundryv1.GetOntologyVersionRequest{WorkspaceId: input.WorkspaceID, OntologyId: input.OntologyID, Id: input.VersionID}
	if err := s.AuthorizeFoundry(ctx, identity, req, QueryRead,
		"GetOntologyVersion"); err != nil {
		return GetFoundryVersionOutput{}, 0, err
	}
	response, err := s.Foundry.GetOntologyVersion(ctx, req)
	if err != nil {
		return GetFoundryVersionOutput{}, 0, FoundryError(err)
	}
	version := s.foundryVersion(input.WorkspaceID, input.OntologyID, response.GetVersion(), true, identity.IsGrantee != nil && identity.IsGrantee(ctx))
	// A definition already past the cap is refused as it is: its tables aren't read.
	if version.definitionBytes <= maxFoundryDefinitionBytes {
		s.nameVersionTables(ctx, identity, input, &version)
		version.Changes = s.versionChanges(ctx, identity, input, response.GetVersion())
	}
	if version.definitionBytes > maxFoundryDefinitionBytes {
		message := fmt.Sprintf("the definition is %d KiB, past the %d KiB this tool returns", version.definitionBytes>>10, maxFoundryDefinitionBytes>>10)
		if version.LoadRefusal != "" {
			message += fmt.Sprintf("; load_refusal: %q", version.LoadRefusal)
		}
		message += "; open the version in Foundry"
		if version.URL != "" {
			message += ": " + version.URL
		}
		return GetFoundryVersionOutput{}, 0, detailedToolError{code: errCodeFailedPrecondition, message: message}
	}
	return GetFoundryVersionOutput{ContentTrust: contentTrustUntrusted, Version: version}, 1, nil
}

// tableSourceID is how a left-out entry starts when it is about a synced table: the table's
// id (engine.TableSourceID), then the field when it names one.
var tableSourceID = regexp.MustCompile(`^src_[0-9a-f]{16}\b`)

// nameVersionTables names the synced tables of an agent bundle read whole, which its
// definition knows only by engine.TableSourceID: a hash no tool returns. The tables are
// those of the version's generation, which a revision copies from its parent's.
//   - version.Tables lists each with its id.
//   - A left-out entry that starts with one's id gains its connector_id and table.
//
// It reads the generation only for a caller who may: a grantee's version has no left_out, and
// names tables its load may not hold. A generation that can't be read leaves the ids as they
// are.
func (s *Service) nameVersionTables(ctx context.Context, identity *Identity, input GetFoundryVersionInput, version *FoundryVersionOutput) {
	definition, _ := version.Definition.(map[string]any)
	if version.Format != "agent_bundle" || version.GenerationID == "" || definition == nil ||
		identity.IsGrantee != nil && identity.IsGrantee(ctx) {
		return
	}
	req := &foundryv1.GetOntologyGenerationRequest{WorkspaceId: input.WorkspaceID, OntologyId: input.OntologyID, Id: version.GenerationID}
	if s.AuthorizeFoundry(ctx, identity, req, QueryRead, "GetOntologyGeneration") != nil {
		return
	}
	response, err := s.Foundry.GetOntologyGeneration(ctx, req)
	if err != nil {
		return
	}
	byID := map[string]FoundryVersionTableOutput{}
	for _, t := range response.GetGeneration().GetTables() {
		table := FoundryVersionTableOutput{
			SourceID: engine.TableSourceID(t.GetConnectorId(), t.GetTable()), ConnectorID: t.GetConnectorId(), Table: t.GetTable(),
		}
		byID[table.SourceID] = table
		version.Tables = append(version.Tables, table)
	}
	leftOut, _ := definition["left_out"].([]any)
	named := false
	for _, entry := range leftOut {
		fields, _ := entry.(map[string]any)
		what, _ := fields["what"].(string)
		table, ok := byID[tableSourceID.FindString(what)]
		if !ok {
			continue
		}
		fields["connector_id"], fields["table"], named = table.ConnectorID, table.Table, true
	}
	if named {
		// get_version's cap is on the definition as it is returned.
		raw, _ := json.Marshal(definition)
		version.definitionBytes = len(raw)
	}
}
