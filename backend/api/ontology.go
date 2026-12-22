package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"

	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/helixdb/helix-foundry/backend/access"
	"github.com/helixdb/helix-foundry/backend/connector"
	"github.com/helixdb/helix-foundry/backend/ontology"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundryreadv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundryread/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
)

const (
	defaultOntologyListLimit = 20
	maxOntologyListLimit     = 100
)

var loadMoves = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "helix_foundry_ontology_load_moves_total",
	Help: "What making a version current did with the ontology's current load, where the version or the load's declares subgraphs: moved (read at the version in place), moved_back (back at the version its graph records), kept_needs_load (the version needs a load) or kept_busy (the load is moving in place).",
}, []string{"outcome"})

// GetCurrentOntologyVersion returns the version the ontology shows; an empty
// response when it has none.
func (s *Service) GetCurrentOntologyVersion(ctx context.Context, req *foundryv1.GetCurrentOntologyVersionRequest) (*foundryv1.OntologyVersionResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	current, err := s.deps.DB.GetCurrentOntologyVersion(ctx, o.ID)
	if errors.Is(err, foundrystore.ErrNotFound) {
		return &foundryv1.OntologyVersionResponse{}, nil
	}
	if err != nil {
		return nil, status.Errorf(codes.Internal, "get current ontology: %v", err)
	}
	scope, err := s.ontologyVersionScope(ctx, current)
	if err != nil {
		return nil, err
	}
	resp, err := ontologyResponse(current, true, loadEvidence(ctx, o), s.deps.Cfg.Foundry.Ontology.SplitSubgraphs, scope)
	if err != nil {
		return nil, err
	}
	return resp, s.withSubgraphReviews(ctx, o.ID, []*foundrymodel.OntologyVersion{current}, []*foundryv1.OntologyVersion{resp.Version}, true)
}

func (s *Service) ListOntologyVersions(ctx context.Context, req *foundryv1.ListOntologyVersionsRequest) (*foundryv1.ListOntologyVersionsResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	limit := int(req.GetLimit())
	if limit <= 0 {
		limit = defaultOntologyListLimit
	}
	versions, err := s.deps.DB.ListOntologyVersions(ctx, o.ID, min(limit, maxOntologyListLimit))
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list ontology versions: %v", err)
	}
	resp := &foundryv1.ListOntologyVersionsResponse{}
	// Every legacy version of the ontology reads the same sets: read them once.
	var legacy []string
	for _, v := range versions {
		scope := legacy
		switch {
		case v.DocumentSetIDs != nil:
			scope = *v.DocumentSetIDs
		case legacy == nil:
			if legacy, err = s.ontologyVersionScope(ctx, v); err != nil {
				return nil, err
			}
			scope = legacy
		}
		resp.Versions = append(resp.Versions, ontologyVersionToProto(v, o.CurrentVersionID != nil && v.ID == *o.CurrentVersionID, scope))
	}
	if err := s.withSubgraphReviews(ctx, o.ID, versions, resp.Versions, false); err != nil {
		return nil, err
	}
	return resp, nil
}

func (s *Service) GetOntologyVersion(ctx context.Context, req *foundryv1.GetOntologyVersionRequest) (*foundryv1.OntologyVersionResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	granted, grantee := granteeLoad(ctx)
	if grantee && req.GetId() != granted.VersionID {
		return nil, status.Error(codes.NotFound, "ontology version not found")
	}
	v, err := s.loadOntologyVersion(ctx, o.ID, req.GetId())
	if err != nil {
		return nil, err
	}
	scope, err := s.ontologyVersionScope(ctx, v)
	if err != nil {
		return nil, err
	}
	resp, err := ontologyResponse(v, o.CurrentVersionID != nil && v.ID == *o.CurrentVersionID, loadEvidence(ctx, o), s.deps.Cfg.Foundry.Ontology.SplitSubgraphs && !grantee, scope)
	if err == nil && grantee {
		// A draft's cards measured what its generation read, and its
		// rationale says how; a grantee reads only the load.
		resp.Version.EvidenceWithheld = withoutCards(resp.Version.Definition) || resp.Version.EvidenceWithheld
		fields := resp.Version.GetDefinition().GetFields()
		// What drafting it cost and found, in its agent's words, is no grantee's.
		delete(fields, "summary")
		delete(fields, "usage")
		delete(fields, "rules")
		delete(fields, "parent_version_id")
		draft := fields["draft"].GetStructValue().GetFields()["draft"].GetStructValue().GetFields()
		for _, item := range draft["items"].GetStructValue().GetFields() {
			delete(item.GetStructValue().GetFields(), "rationale")
		}
		// What it left out names sources its generation read that the load may
		// not hold, with why, in its agent's words.
		delete(draft, "left_out")
		if granted.Partial {
			err = s.projectVersion(ctx, o, granted, v, resp.Version)
		}
	}
	if err == nil {
		err = s.withSubgraphReviews(ctx, o.ID, []*foundrymodel.OntologyVersion{v}, []*foundryv1.OntologyVersion{resp.Version}, true)
	}
	return resp, err
}

// projectVersion narrows a version to what a grantee who holds only some of its
// load's sources may see: its two files as the agent projects them, with its
// format and status and nothing else, the draft and questions and the sets it
// reads saying what the rest of its sources are. Its subgraphs are those its
// subgraph grants give anything of (granteeSubgraphs), as the ontology's
// answer tells them, less any the projected ontology.toml doesn't declare, so
// none it holds nothing of is named. That file is the agent's, told of those
// (Visibility.Subgraphs), so it names no other: of the version whole while it
// is told of none (granteeOntologyTOML), or while what it holds shows one it
// isn't told of.
func (s *Service) projectVersion(ctx context.Context, o *foundrymodel.FoundryOntology, granted foundrymodel.FoundryLoadInputs,
	v *foundrymodel.OntologyVersion, out *foundryv1.OntologyVersion) error {
	if s.deps.FoundryRead == nil {
		return status.Error(codes.Unavailable, "graph reads are not available here")
	}
	var def ontologyagent.Definition
	if err := json.Unmarshal(v.Definition, &def); err != nil || v.Format != foundrymodel.OntologyFormatAgentBundle {
		return status.Errorf(codes.Internal, "the load's version %s is not an ontology agent draft", v.ID)
	}
	ontologyTOML, told, err := s.granteeOntologyTOML(ctx, o.ID, v, def.OntologyTOML)
	if err != nil {
		return err
	}
	g, _ := access.GranteeFrom(ctx)
	visibility, err := s.granteeVisibility(ctx, g, granted.LoadID, told)
	if err != nil {
		return err
	}
	load, err := s.deps.DB.GetFoundryLoad(ctx, o.ID, granted.LoadID)
	if err != nil {
		return status.Errorf(codes.Internal, "get load: %v", err)
	}
	read, err := s.deps.FoundryRead.Read(ctx, &foundryreadv1.ReadRequest{
		WorkspaceId: o.WorkspaceID, OntologyId: o.ID, LoadId: granted.LoadID, OntologyVersion: string(load.OntologyVersion()),
		OntologyToml: ontologyTOML, ReadsJson: `[{"view":{}}]`, VisibilityJson: visibility, MappingsToml: def.MappingsTOML,
	})
	if err != nil {
		return err
	}
	view, err := ontologyagent.ParseReadView(read.GetResultJson())
	if err != nil {
		return status.Errorf(codes.Internal, "read the version's view: %v", err)
	}
	fields := out.GetDefinition().GetFields()
	for field := range fields {
		if field != "format" && field != "status" {
			delete(fields, field)
		}
	}
	fields["ontology_toml"] = structpb.NewStringValue(view.OntologyTOML)
	fields["mappings_toml"] = structpb.NewStringValue(view.MappingsTOML)
	out.GenerationId = ""
	out.DocumentSetIds = nil
	// Only those the view still declares: a view of the version whole names
	// none, so nothing offers a pick its reads would ignore.
	var declared struct {
		Subgraphs map[string]any `toml:"subgraphs"`
	}
	if _, err := toml.Decode(view.OntologyTOML, &declared); len(told) > 0 && err != nil {
		return status.Errorf(codes.Internal, "read the version's view: %v", err)
	}
	out.Subgraphs = ontologySubgraphsToProto(slices.DeleteFunc(slices.Clone(told), func(sg foundrymodel.OntologyVersionSubgraph) bool {
		_, ok := declared.Subgraphs[sg.Name]
		return !ok
	}))
	return nil
}

// CreateOntologyVersion stores a hand-written version after validating it
// against the workspace's synced tables. It never changes the current version.
// Only Definition v1 is written by hand: an agent draft comes from a
// generation. A Definition v1 can't be loaded, so it reads no document set.
func (s *Service) CreateOntologyVersion(ctx context.Context, req *foundryv1.CreateOntologyVersionRequest) (*foundryv1.OntologyVersionResponse, error) {
	if req.GetDefinition() == nil {
		return nil, status.Error(codes.InvalidArgument, "definition is required")
	}
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	if req.GetDefinition().GetFields()["format"].GetStringValue() == string(foundrymodel.OntologyFormatAgentBundle) {
		return nil, status.Error(codes.FailedPrecondition, "agent drafts can't be edited by hand yet; generate a new one")
	}
	raw, err := protojson.Marshal(req.GetDefinition())
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "definition is not valid JSON: %v", err)
	}
	if err := s.validateOntology(ctx, o.WorkspaceID, raw); err != nil {
		return nil, err
	}
	v := &foundrymodel.OntologyVersion{
		ID: id.New(), WorkspaceID: o.WorkspaceID, OntologyID: o.ID, Format: foundrymodel.OntologyFormatFoundryV1, Definition: raw,
		Source: foundrymodel.OntologySourceManual, DocumentSetIDs: &[]string{},
	}
	if userID := actor(ctx).UserID; userID != "" {
		v.CreatedByUserID = &userID
	}
	if err := s.deps.DB.CreateOntologyVersion(ctx, v); err != nil {
		if errors.Is(err, foundrystore.ErrPlanLive) {
			return nil, planLive(o.WorkspaceID)
		}
		if errors.Is(err, foundrystore.ErrConflict) {
			return nil, status.Error(codes.Aborted, "another version was saved at the same time; try again")
		}
		return nil, status.Errorf(codes.Internal, "create ontology version: %v", err)
	}
	stored, err := s.loadOntologyVersion(ctx, o.ID, v.ID)
	if err != nil {
		return nil, err
	}
	// A hand-written Definition v1 has no evidence to withhold, and reads no set.
	return ontologyResponse(stored, false, false, false, []string{})
}

// SetCurrentOntologyVersion points the ontology at a version, provided it
// still points where the caller saw it; moving back is how a rollback works.
// A version that differs from the current load's only in its subgraphs
// reads the load as it is, so the store moves the load to it in the same
// transaction, and the answer's load_move says so, or why the load was kept
// (foundryLoadMoveToProto). The version already current is made current
// again: nothing changes but a load that fell behind is brought along.
func (s *Service) SetCurrentOntologyVersion(ctx context.Context, req *foundryv1.SetCurrentOntologyVersionRequest) (*foundryv1.OntologyVersionResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	v, err := s.loadOntologyVersion(ctx, o.ID, req.GetVersionId())
	if err != nil {
		return nil, err
	}
	var expected *string
	if e := req.GetExpectedCurrentVersionId(); e != "" {
		expected = &e
	}
	scope, err := s.ontologyVersionScope(ctx, v)
	if err != nil {
		return nil, err
	}
	if fp := req.GetFillFinding(); fp != "" {
		return s.setCurrentFilling(ctx, o, v, expected, fp, scope)
	}
	var by *string
	if userID := actor(ctx).UserID; userID != "" {
		by = &userID
	}
	move, err := s.deps.DB.SetCurrentOntologyVersion(ctx, o.WorkspaceID, o.ID, v.ID, expected, by)
	if errors.Is(err, foundrystore.ErrConflict) {
		return nil, status.Error(codes.FailedPrecondition, "the current ontology changed since you loaded it; reload and try again")
	}
	if err != nil {
		return nil, status.Errorf(codes.Internal, "set current ontology: %v", err)
	}
	resp, err := ontologyResponse(v, true, loadEvidence(ctx, o), s.deps.Cfg.Foundry.Ontology.SplitSubgraphs, scope)
	if err != nil || move == nil {
		return resp, err
	}
	resp.LoadMove = foundryLoadMoveToProto(ctx, v, move, actor(ctx).UserID)
	return resp, nil
}

// foundryLoadMoveToProto answers what making v current did with the
// ontology's current load, counting and logging it: moved in place, or kept
// at its version with a sentence that says why and what to do. A load that
// is moving in place is busy, and v is to be made current again once it
// has; every other kept load needs a load of v.
func foundryLoadMoveToProto(ctx context.Context, v *foundrymodel.OntologyVersion, move *foundrymodel.FoundryLoadMove, userID string) *foundryv1.FoundryLoadMove {
	out := &foundryv1.FoundryLoadMove{LoadId: move.LoadID, FromVersionId: move.FromVersionID}
	switch outcome := move.Outcome.(type) {
	case foundrymodel.FoundryLoadMoved:
		out.Outcome = &foundryv1.FoundryLoadMove_Moved{Moved: &foundryv1.FoundryLoadMoved{}}
		counted := "moved"
		if outcome.Back {
			counted = "moved_back"
		}
		loadMoves.WithLabelValues(counted).Inc()
		log.From(ctx).Info("ontology: the current load moved between versions in place", "ontology", v.OntologyID, "load", move.LoadID,
			"from", move.FromVersion, "to", v.Version, "marker", outcome.MarkerVersion, "back", outcome.Back, "user", userID)
	case foundrymodel.FoundryLoadKept:
		reason, counted := foundryv1.FoundryLoadKeptReason_FOUNDRY_LOAD_KEPT_REASON_NEEDS_LOAD, "kept_needs_load"
		if outcome.Why == foundrymodel.FoundryLoadKeptMoving || outcome.Why == foundrymodel.FoundryLoadKeptReloading {
			reason, counted = foundryv1.FoundryLoadKeptReason_FOUNDRY_LOAD_KEPT_REASON_BUSY, "kept_busy"
		}
		out.Outcome = &foundryv1.FoundryLoadMove_Kept{Kept: &foundryv1.FoundryLoadKept{
			Reason: reason, Message: loadKeptMessage(outcome, move.FromVersion, v.Version),
		}}
		loadMoves.WithLabelValues(counted).Inc()
		log.From(ctx).Info("ontology: the current load was kept at its version", "ontology", v.OntologyID, "load", move.LoadID,
			"version", move.FromVersion, "why", string(outcome.Why))
	}
	return out
}

// loadKeptMessage says, for the person, why the current load stayed at
// version loaded when version made was made current, and what to do.
func loadKeptMessage(kept foundrymodel.FoundryLoadKept, loaded, made int) string {
	switch kept.Why {
	case foundrymodel.FoundryLoadKeptDiffers:
		return fmt.Sprintf("the current load is version %d, which differs from version %d in more than its subgraphs: load version %d", loaded, made, made)
	case foundrymodel.FoundryLoadKeptSources:
		return fmt.Sprintf("version %d reads other document sets or tables than the current load: load version %d", made, made)
	case foundrymodel.FoundryLoadKeptNotServable:
		return fmt.Sprintf("the current load is %s: load version %d", kept.LoadStatus, made)
	case foundrymodel.FoundryLoadKeptMoveFailed:
		return fmt.Sprintf("the current load's last move in place failed: load version %d", made)
	case foundrymodel.FoundryLoadKeptMoving:
		return fmt.Sprintf("the current load is moving to another version: make version %d current again once it has", made)
	case foundrymodel.FoundryLoadKeptReloading:
		return "Kept the current load as it is: a subgraph reload of it is running"
	}
	return ""
}

// setCurrentFilling is SetCurrentOntologyVersion for a finding's "Add this
// link": the version is made current, and the current load owes a move in
// place to it, which a resend job sends (SetCurrentOntologyVersionFilling).
// The finding must be the ontology's, open, of a relationship no link
// covers, and the version must declare and route its link for its set
// (ontologyagent.StatesLink): a press attaches no other version to it. A
// finding dismissed after this check never fills (DueFoundryHealFills).
func (s *Service) setCurrentFilling(ctx context.Context, o *foundrymodel.FoundryOntology, v *foundrymodel.OntologyVersion, expected *string,
	fingerprint string, scope []string) (*foundryv1.OntologyVersionResponse, error) {
	if heal := s.deps.Cfg.Foundry.Heal; !heal.Enabled || !heal.AddInPlace {
		return nil, status.Error(codes.FailedPrecondition, "adding a link in place is off in this deployment")
	}
	f, err := s.deps.DB.GetFoundryHealFinding(ctx, o.ID, fingerprint)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Error(codes.NotFound, "finding not found")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "get heal finding: %v", err)
	case f.Status != foundrymodel.FoundryHealOpen:
		return nil, status.Errorf(codes.FailedPrecondition, "the finding is %s, not open", f.Status)
	}
	canonical, set, ok := unmatchedLink(f)
	if !ok {
		return nil, status.Error(codes.FailedPrecondition, "the finding names no relationship to add a link for")
	}
	var def ontologyagent.Definition
	if json.Unmarshal(v.Definition, &def) != nil || !ontologyagent.StatesLink(def.OntologyTOML, def.MappingsTOML, canonical, set) {
		return nil, status.Errorf(codes.FailedPrecondition, "version %d doesn't declare and route %s for the finding's documents", v.Version, canonical)
	}
	resend := &foundrymodel.FoundryGraphJob{ID: id.New()}
	if userID := actor(ctx).UserID; userID != "" {
		resend.RequestedByUserID = &userID
	}
	_, err = s.deps.DB.SetCurrentOntologyVersionFilling(ctx, o.WorkspaceID, o.ID, v.ID, expected, fingerprint, resend)
	var refused *foundrystore.FillRefusal
	if errors.As(err, &refused) {
		return nil, status.Error(codes.FailedPrecondition, refused.Why)
	}
	if errors.Is(err, foundrystore.ErrConflict) {
		return nil, status.Error(codes.FailedPrecondition, "the current ontology changed since you loaded it; reload and try again")
	}
	if err != nil {
		return nil, status.Errorf(codes.Internal, "set current ontology: %v", err)
	}
	return ontologyResponse(v, true, loadEvidence(ctx, o), s.deps.Cfg.Foundry.Ontology.SplitSubgraphs, scope)
}

// validateOntology checks a definition against the tables the workspace has synced.
func (s *Service) validateOntology(ctx context.Context, workspaceID string, raw []byte) error {
	def, err := ontology.Parse(raw)
	if err == nil {
		var tables []ontology.Table
		tables, err = s.syncedTables(ctx, workspaceID)
		if err != nil {
			return err
		}
		err = ontology.Validate(def, tables)
	}
	var invalidErr *ontology.InvalidError
	if errors.As(err, &invalidErr) {
		return status.Error(codes.InvalidArgument, "the ontology is not valid: "+strings.Join(invalidErr.Problems, "; "))
	}
	return err
}

// syncedTables lists every table the workspace's connectors have synced.
func (s *Service) syncedTables(ctx context.Context, workspaceID string) ([]ontology.Table, error) {
	connectors, err := s.deps.DB.ListConnectors(ctx, workspaceID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list connectors: %v", err)
	}
	var out []ontology.Table
	for _, c := range connectors {
		tables, err := s.deps.DB.ListConnectorTables(ctx, workspaceID, c.ID)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "list connector %s tables: %v", c.ID, err)
		}
		for _, t := range tables {
			var columns []connector.Column
			if err := json.Unmarshal(t.Columns, &columns); err != nil {
				return nil, status.Errorf(codes.Internal, "read connector %s table %s columns: %v", c.ID, t.TableName, err)
			}
			names := make([]string, len(columns))
			for i, col := range columns {
				names[i] = col.Name
			}
			out = append(out, ontology.Table{ConnectorID: c.ID, Name: t.TableName, Columns: names})
		}
	}
	return out, nil
}

func (s *Service) loadOntologyVersion(ctx context.Context, ontologyID, versionID string) (*foundrymodel.OntologyVersion, error) {
	if versionID == "" {
		return nil, status.Error(codes.InvalidArgument, "version id is required")
	}
	v, err := s.deps.DB.GetOntologyVersion(ctx, ontologyID, versionID)
	if errors.Is(err, foundrystore.ErrNotFound) {
		return nil, status.Error(codes.NotFound, "ontology version not found")
	}
	if err != nil {
		return nil, status.Errorf(codes.Internal, "get ontology version: %v", err)
	}
	return v, nil
}

// ontologyVersionScope is the document sets v reads: its own scope, or for
// a legacy version its ontology's live sets (GetOntologyVersionScope).
func (s *Service) ontologyVersionScope(ctx context.Context, v *foundrymodel.OntologyVersion) ([]string, error) {
	if v.DocumentSetIDs != nil {
		return *v.DocumentSetIDs, nil
	}
	scope, err := s.deps.DB.GetOntologyVersionScope(ctx, v.OntologyID, v.ID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "get ontology version scope: %v", err)
	}
	return scope, nil
}

// ontologyResponse answers v with its definition and scope (the sets it
// reads). Without evidence (see loadEvidence), a revised version's draft
// items go without their cards: Revise measured them on the ontology's load.
// A generated draft's cards measure synced rows and document previews,
// which a member reads anyway. split is whether the caller may split a
// version (the deployment splits and the caller is no grantee): v says so
// when Revise would take it.
func ontologyResponse(v *foundrymodel.OntologyVersion, current, evidence, split bool, scope []string) (*foundryv1.OntologyVersionResponse, error) {
	pv := ontologyVersionToProto(v, current, scope)
	pv.SplitAvailable = split && revisable(v) == nil
	var def structpb.Struct
	if err := protojson.Unmarshal(v.Definition, &def); err != nil {
		return nil, status.Errorf(codes.Internal, "read ontology version %s: %v", v.ID, err)
	}
	if !evidence && def.Fields["parent_version_id"].GetStringValue() != "" {
		pv.EvidenceWithheld = withoutCards(&def)
	}
	pv.Definition = &def
	return &foundryv1.OntologyVersionResponse{Version: pv}, nil
}

// withoutCards takes every item's card out of a draft's definition, and
// reports whether there were any.
func withoutCards(def *structpb.Struct) bool {
	// definition.draft is the DraftView, its draft the engine's Draft.
	items := def.GetFields()["draft"].GetStructValue().GetFields()["draft"].GetStructValue().GetFields()["items"].GetStructValue().GetFields()
	withheld := false
	for _, item := range items {
		fields := item.GetStructValue().GetFields()
		withheld = withheld || fields["card"].GetStructValue() != nil
		delete(fields, "card")
	}
	return withheld
}

// loadEvidence reports whether the caller may see what was measured on o's
// load (a revision's result, a revised draft's cards): only one who may
// query its database, as reading the load itself needs. That is the actor's
// query_read scope of o's workspace, as its front end resolved it; without
// one, it is withheld.
func loadEvidence(ctx context.Context, o *foundrymodel.FoundryOntology) bool {
	read, _ := actor(ctx).Scope(o.WorkspaceID)
	return read.Allows(o.ProjectID)
}

var ontologySourceToProto = map[foundrymodel.OntologySource]foundryv1.OntologySource{
	foundrymodel.OntologySourceManual:    foundryv1.OntologySource_ONTOLOGY_SOURCE_MANUAL,
	foundrymodel.OntologySourceGenerated: foundryv1.OntologySource_ONTOLOGY_SOURCE_GENERATED,
}

var ontologyFormatToProto = map[foundrymodel.OntologyFormat]foundryv1.OntologyFormat{
	foundrymodel.OntologyFormatFoundryV1:   foundryv1.OntologyFormat_ONTOLOGY_FORMAT_FOUNDRY_V1,
	foundrymodel.OntologyFormatAgentBundle: foundryv1.OntologyFormat_ONTOLOGY_FORMAT_AGENT_BUNDLE,
}

// ontologyVersionToProto leaves the definition out; lists stay small. scope
// is the sets v reads (ontologyVersionScope).
func ontologyVersionToProto(v *foundrymodel.OntologyVersion, current bool, scope []string) *foundryv1.OntologyVersion {
	out := &foundryv1.OntologyVersion{
		Id: v.ID, WorkspaceId: v.WorkspaceID, OntologyId: v.OntologyID, Version: int32(v.Version), Source: ontologySourceToProto[v.Source],
		Format: ontologyFormatToProto[v.Format], CreatedAt: timestamppb.New(v.CreatedAt), IsCurrent: current, DocumentSetIds: scope,
		Subgraphs: ontologySubgraphsToProto(v.Subgraphs),
	}
	if v.GenerationID != nil {
		out.GenerationId = *v.GenerationID
	}
	if v.CreatedByUserID != nil {
		out.CreatedByUserId = *v.CreatedByUserID
	}
	return out
}

// ontologySubgraphsToProto is a version's subgraphs as an answer lists them.
func ontologySubgraphsToProto(subgraphs []foundrymodel.OntologyVersionSubgraph) []*foundryv1.OntologyVersionSubgraph {
	out := make([]*foundryv1.OntologyVersionSubgraph, len(subgraphs))
	for i, sg := range subgraphs {
		out[i] = &foundryv1.OntologyVersionSubgraph{Name: sg.Name, Description: sg.Description, Types: int32(sg.Types)}
	}
	return out
}

// revisable refuses a version Revise can't take: only a finished agent
// draft with a generation, whose inputs its revision reads, can be revised.
func revisable(v *foundrymodel.OntologyVersion) error {
	if v.Format != foundrymodel.OntologyFormatAgentBundle || v.GenerationID == nil {
		return status.Error(codes.FailedPrecondition, "only an agent version with generation inputs can be revised")
	}
	var def ontologyagent.Definition
	if err := json.Unmarshal(v.Definition, &def); err != nil || len(def.Draft) == 0 || def.Status != ontologyagent.StatusDone {
		return status.Error(codes.FailedPrecondition, "only a finished agent draft can be revised")
	}
	return nil
}

// ReviseOntologyVersion queues edits, or a partition into subgraphs where
// the deployment splits; the worker owns every engine call, and the engine
// judges a partition's names and homes. It copies the parent's generation's
// tables so the new manual version retains its source names and can be
// loaded with the normal generation_id contract, and takes the parent
// version's scope as its document sets: the version it stores reads them,
// and the live sets its revised routes name.
func (s *Service) ReviseOntologyVersion(ctx context.Context, req *foundryv1.ReviseOntologyVersionRequest) (*foundryv1.OntologyGenerationResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	parent, err := s.loadOntologyVersion(ctx, o.ID, req.GetVersionId())
	if err != nil {
		return nil, err
	}
	if err := revisable(parent); err != nil {
		return nil, err
	}
	change, err := s.ontologyChange(o.WorkspaceID, req)
	if err != nil {
		return nil, err
	}
	revision := &foundrymodel.OntologyRevision{ParentVersionID: parent.ID, DryRun: req.GetDryRun(), Change: change}
	inputs, err := s.deps.DB.GetOntologyGeneration(ctx, o.ID, *parent.GenerationID)
	if errors.Is(err, foundrystore.ErrNotFound) {
		return nil, status.Error(codes.FailedPrecondition, "the parent generation is unavailable")
	}
	if err != nil {
		return nil, status.Errorf(codes.Internal, "get parent generation: %v", err)
	}
	scope, err := s.ontologyVersionScope(ctx, parent)
	if err != nil {
		return nil, err
	}
	gen := &foundrymodel.OntologyGeneration{ID: id.New(), WorkspaceID: o.WorkspaceID, OntologyID: o.ID, Goal: inputs.Goal,
		Input: foundrymodel.OntologyGenerationInput{Tables: inputs.Input.Tables, Documents: inputs.Input.Documents, DocumentSetIDs: scope, Revise: revision}}
	if user := actor(ctx).UserID; user != "" {
		gen.RequestedByUserID = &user
	}
	if err := s.deps.DB.EnqueueOntologyGeneration(ctx, gen, s.deps.Cfg.Foundry.Ontology.PerHour); errors.Is(err, foundrystore.ErrPlanLive) {
		return nil, planLive(o.WorkspaceID)
	} else if errors.Is(err, foundrystore.ErrConflict) {
		return nil, status.Error(codes.AlreadyExists, generationLive)
	} else if errors.Is(err, foundrystore.ErrNotFound) {
		return nil, status.Error(codes.NotFound, "ontology not found")
	} else if err != nil {
		return nil, status.Errorf(codes.Internal, "queue revision: %v", err)
	}
	// Just queued: no result to withhold.
	return s.ontologyGenerationResponse(ctx, o.ID, gen.ID, false)
}

// ontologyChange is what a revision changes: 1 to 100 edits, or a partition
// into 1 to 16 subgraphs, never both. A partition is refused while the
// deployment doesn't split, after the request's shape is checked, so a
// malformed one is told so wherever it is sent.
func (s *Service) ontologyChange(workspaceID string, req *foundryv1.ReviseOntologyVersionRequest) (foundrymodel.OntologyChange, error) {
	if p := req.GetPartition(); p != nil {
		if len(req.GetEdits()) > 0 {
			return nil, status.Error(codes.InvalidArgument, "send edits or a partition, not both")
		}
		if !s.deps.Cfg.Foundry.Ontology.SplitSubgraphs {
			return nil, s.splitOff(workspaceID)
		}
		if len(p.GetSubgraphs()) == 0 || len(p.GetSubgraphs()) > 16 {
			return nil, status.Error(codes.InvalidArgument, "a partition declares 1 to 16 subgraphs")
		}
		partition := foundrymodel.OntologyPartition{Subgraphs: map[string]foundrymodel.OntologySubgraphPlan{}, Homes: foundrymodel.OntologyHomes{
			Types: p.GetHomes().GetTypes(), Relations: p.GetHomes().GetRelations(), Rules: p.GetHomes().GetRules(), Constraints: p.GetHomes().GetConstraints(),
		}}
		for name, sg := range p.GetSubgraphs() {
			partition.Subgraphs[name] = foundrymodel.OntologySubgraphPlan{Description: sg.GetDescription(), Uses: sg.GetUses(), Exports: sg.GetExports()}
		}
		// The engine's request and the stored input carry it as this JSON.
		if raw, err := json.Marshal(partition); err != nil || len(raw) > 256<<10 {
			return nil, status.Error(codes.InvalidArgument, "the partition exceeds 256 KiB")
		}
		return partition, nil
	}
	if len(req.GetEdits()) == 0 || len(req.GetEdits()) > 100 {
		return nil, status.Error(codes.InvalidArgument, "provide 1 to 100 edits")
	}
	var edits foundrymodel.OntologyEdits
	seen := map[string]bool{}
	bytes := 0
	for _, e := range req.GetEdits() {
		var edit foundrymodel.OntologyEdit
		switch op := e.GetEdit().(type) {
		case *foundryv1.OntologyEdit_Put:
			edit = foundrymodel.OntologyPut{ItemID: op.Put.GetItemId(), TOML: op.Put.GetToml()}
			bytes += len(op.Put.GetToml())
		case *foundryv1.OntologyEdit_Remove:
			edit = foundrymodel.OntologyRemove{ItemID: op.Remove.GetItemId()}
		default:
			return nil, status.Error(codes.InvalidArgument, "each edit is a put or a remove")
		}
		item := edit.Item()
		if strings.TrimSpace(item) == "" || len(item) > 256 || seen[item] {
			return nil, status.Error(codes.InvalidArgument, "edits require distinct item ids of at most 256 bytes")
		}
		// People enrichment's item is Helix's to offer: none is put or removed while its flag is off. Consent
		// isn't checked here; a load without it applies no profiles, and says so.
		if strings.HasPrefix(item, "enrichment.") && !s.deps.Cfg.Foundry.Enrichment.Enabled {
			return nil, errEnrichmentUnavailable
		}
		seen[item] = true
		if bytes > 1<<20 {
			return nil, status.Error(codes.InvalidArgument, "edit TOML exceeds 1 MiB")
		}
		edits = append(edits, edit)
	}
	return edits, nil
}
