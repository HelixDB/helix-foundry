package integration

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"

	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
	"golang.org/x/text/unicode/norm"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type CreateOntologyPayload struct {
	Name string `json:"name"`
	// Database is the new database to make it on, for target Workspace:<id>; nil on a tenant.
	Database *NewDatabasePayload `json:"database,omitempty"`
}

// NewDatabasePayload is a database on the shared cluster in an existing project (ProjectID) or
// in one made of ProjectName: exactly one of the two.
type NewDatabasePayload struct {
	Name        string `json:"name"`
	Slug        string `json:"slug"`
	ProjectID   string `json:"project_id,omitempty"`
	ProjectName string `json:"project_name,omitempty"`
}

type CreateOntologyOperation struct {
	payload CreateOntologyPayload
	req     *foundryv1.CreateFoundryOntologyRequest
}

func (o CreateOntologyOperation) CanonicalPayload() []byte { return mustCanonical(o.payload) }

func (o CreateOntologyOperation) Execute(ctx context.Context, s *Service, identity *Identity, confirmationID string) (any, error) {
	o.req.ClientToken = confirmationID
	response, err := s.Actions.CreateFoundryOntology(ctx, o.req)
	if err != nil {
		return nil, err
	}
	return s.FoundryOntology(identity, o.req.GetWorkspaceId(), response.GetOntology()), nil
}

// NewDatabaseOntologyOperation makes the project when it is new, the database on the shared
// cluster, then the ontology on it, as the website's wizard does. It mirrors the website's
// calls: no client token for the project or database (their RPCs take none), the confirmation
// as the ontology's. CreateTenant returns the database's first key once; it is dropped, as the
// website drops it, and the user makes keys in the Helix dashboard.
type NewDatabaseOntologyOperation struct {
	workspaceID string
	payload     CreateOntologyPayload
}

func (o NewDatabaseOntologyOperation) CanonicalPayload() []byte { return mustCanonical(o.payload) }

// Execute names what it made in the error of any later step, so the agent goes on from it
// (database.project_id, then target tenant:<id>) rather than making another. A step that fails
// for a reason it states (invalid, not found, taken, refused, over a quota, aborted) made
// nothing. Any other failure may have: one without the backend's answer, and Internal, which
// the backend also returns after its transaction committed. CreateProject and CreateTenant take
// no client token, and the ontology's is the confirmation, spent once; so for those the error
// says to look for what may have been made before trying again.
func (o NewDatabaseOntologyOperation) Execute(ctx context.Context, s *Service, identity *Identity, confirmationID string) (any, error) {
	database := o.payload.Database
	made := func(err error, what, next string) error {
		reason := string(stableErrorCode(err))
		var detailed detailedToolError
		if errors.As(FoundryError(err), &detailed) {
			reason = detailed.message
		}
		return detailedToolError{code: stableErrorCode(err), message: what + ": " + reason + "; " + next}
	}
	unsure := func(err error) bool {
		switch status.Code(err) {
		case codes.InvalidArgument, codes.NotFound, codes.AlreadyExists, codes.PermissionDenied, codes.FailedPrecondition,
			codes.ResourceExhausted, codes.Aborted, codes.OutOfRange, codes.Unimplemented, codes.Unauthenticated:
			return false
		}
		return true
	}
	projectID, newProject := database.ProjectID, ""
	if projectID == "" {
		// The project's slug from its name, as the website makes it; the backend suffixes one
		// the Workspace has.
		name := strings.TrimSpace(database.ProjectName)
		plain := strings.Map(func(r rune) rune {
			if unicode.Is(unicode.Mn, r) {
				return -1
			}
			return r
		}, norm.NFKD.String(name))
		slug := strings.Trim(foundrySlugSeparators.ReplaceAllString(strings.ToLower(plain), "-"), "-")
		if slug = strings.TrimRight(slug[:min(len(slug), maxFoundrySlugChars)], "-"); slug == "" {
			slug = "project"
		}
		project, err := s.Directory.CreateProject(ctx, o.workspaceID, slug, name)
		if err != nil && unsure(err) {
			return nil, detailedToolError{code: stableErrorCode(err), message: "Foundry may have made the project: look for it with " + toolListProjects +
				" before trying again, and if it is there prepare create_ontology with its id as database.project_id rather than making another project"}
		}
		if err != nil {
			return nil, err
		}
		projectID = project
		newProject = fmt.Sprintf("Foundry made project %s", projectID)
	}
	create := func(slug string) (string, error) {
		return s.Directory.CreateDatabase(ctx, projectID, strings.TrimSpace(database.Name), slug)
	}
	tenant, err := create(database.Slug)
	if status.Code(err) == codes.AlreadyExists {
		// A slug is unique across the shared cluster, which every Workspace shares.
		suffix := make([]byte, 3)
		_, _ = rand.Read(suffix) // crypto/rand never fails
		tenant, err = create(strings.TrimRight(database.Slug[:min(len(database.Slug), maxFoundrySlugStem)], "-") + "-" + hex.EncodeToString(suffix))
	}
	if err != nil {
		for _, detail := range status.Convert(err).Details() {
			if info, ok := detail.(*errdetails.ErrorInfo); ok && info.GetReason() == "NO_WORKSPACE_SUBSCRIPTION" {
				message := FoundryNoHelixSubscription(info.GetMetadata()["state"])
				if newProject != "" {
					message += "; " + newProject + ", for database.project_id rather than making another"
				}
				return nil, detailedToolError{code: errCodeFailedPrecondition, message: message}
			}
		}
		if unsure(err) {
			what, otherwise := "Foundry may have made the database", ""
			if newProject != "" {
				what, otherwise = newProject+" and may have made the database", ", or else with database.project_id "+projectID+","
			}
			return nil, detailedToolError{code: stableErrorCode(err), message: what + ": look for it with " + toolListDatabases + " in project " + projectID +
				" before trying again, and if it is there prepare create_ontology with target tenant:<its id> and payload {name}" + otherwise +
				" rather than making another"}
		}
		if newProject != "" {
			return nil, made(err, newProject+" but not the database",
				"prepare create_ontology again with database.project_id "+projectID+" rather than making another project")
		}
		return nil, err
	}
	tenantID := tenant
	ontology, err := s.Actions.CreateFoundryOntology(ctx, &foundryv1.CreateFoundryOntologyRequest{
		WorkspaceId: o.workspaceID, TenantId: tenantID, Name: o.payload.Name, ClientToken: confirmationID,
	})
	if err != nil {
		what, next := fmt.Sprintf("Foundry made database tenant:%s in project %s", tenantID, projectID),
			"prepare create_ontology again with target tenant:"+tenantID+" and payload {name} rather than making another database"
		if unsure(err) {
			return nil, detailedToolError{code: stableErrorCode(err), message: what + " and may have made the ontology: look for one on database tenant:" + tenantID +
				" with " + toolFoundryListOntologies + " before trying again, and if there is none " + next}
		}
		return nil, made(err, what+" but not the ontology", next)
	}
	return s.FoundryOntology(identity, o.workspaceID, ontology.GetOntology()), nil
}

type SyncConnectorOperation struct {
	req *foundryv1.SyncConnectorRequest
}

func (o SyncConnectorOperation) CanonicalPayload() []byte { return []byte("{}") }

func (o SyncConnectorOperation) Execute(ctx context.Context, s *Service, _ *Identity, _ string) (any, error) {
	response, err := s.Actions.SyncConnector(ctx, o.req)
	if status.Code(err) == codes.AlreadyExists {
		// A sync is live: answer the one that reads the source from now on.
		followUp, followErr := s.Actions.SyncConnector(ctx, &foundryv1.SyncConnectorRequest{
			WorkspaceId: o.req.GetWorkspaceId(), Id: o.req.GetId(), FollowUp: true,
		})
		response, err = followUp, followErr
		// A source that takes pieces has no follow-up: the live sync reads them.
		if status.Code(followErr) == codes.FailedPrecondition {
			live, liveErr := s.Foundry.GetConnector(ctx, &foundryv1.GetConnectorRequest{WorkspaceId: o.req.GetWorkspaceId(), Id: o.req.GetId()})
			response, err = &foundryv1.ConnectorSyncResponse{Sync: live.GetConnector().GetLastSync()}, liveErr
		}
	}
	if err != nil {
		return nil, err
	}
	return FoundrySync(response.GetSync()), nil
}

type GenerateOntologyPayload struct {
	Goal           string                   `json:"goal,omitempty"`
	ConnectorIDs   []string                 `json:"connector_ids,omitempty"`
	DocumentSetIDs []string                 `json:"document_set_ids,omitempty"`
	NoConnectors   bool                     `json:"no_connectors,omitempty"`
	EventSources   []EventSourcePickPayload `json:"event_sources,omitempty"`
	// Sample "acme" takes the sample company's ready-made draft in place of the ontology agent's:
	// no model is called, and it is done in seconds.
	Sample string `json:"sample,omitempty"`
}

// EventSourcePickPayload is an API source a generation drafts from; mode is a key of
// eventSourceModes.
type EventSourcePickPayload struct {
	ConnectorID string `json:"connector_id"`
	Mode        string `json:"mode"`
}

type GenerateOntologyOperation struct {
	payload GenerateOntologyPayload
	req     *foundryv1.GenerateOntologyRequest
}

func (o GenerateOntologyOperation) CanonicalPayload() []byte { return mustCanonical(o.payload) }

// Execute names the event sources it drafts from by its own picks, in their modes: the backend
// takes every pick or refuses the generation, connector_ids names none, and a source read by
// extraction is its set, which the generation names by id alone.
func (o GenerateOntologyOperation) Execute(ctx context.Context, s *Service, _ *Identity, _ string) (any, error) {
	response, err := s.Actions.GenerateOntology(ctx, o.req)
	if err != nil {
		return nil, err
	}
	out := s.FoundryGeneration(o.req.GetWorkspaceId(), o.req.GetOntologyId(), response.GetGeneration())
	for _, pick := range o.payload.EventSources {
		out.EventSources = append(out.EventSources, FoundryEventSourceReadOutput{EventSourceID: pick.ConnectorID, Mode: pick.Mode})
	}
	return out, nil
}

type SetCurrentVersionPayload struct {
	VersionID                string `json:"version_id"`
	ExpectedCurrentVersionID string `json:"expected_current_version_id"`
}

type SetCurrentVersionOperation struct {
	payload SetCurrentVersionPayload
	req     *foundryv1.SetCurrentOntologyVersionRequest
}

func (o SetCurrentVersionOperation) CanonicalPayload() []byte { return mustCanonical(o.payload) }

// maxNotedItems is how many items a note names; the rest it counts.
const maxNotedItems = 30

// note names what the version lacks that the expected current version defines, which new loads
// stop writing once it is current, and says when making it current deletes review decisions
// for good (engine.DropsDecisions): nothing when nothing is current, when either can't
// be read or the two can't be compared (engine.VersionDefinitionChanges), or when it
// lacks nothing.
func (o SetCurrentVersionOperation) note(ctx context.Context, s *Service) string {
	if o.payload.ExpectedCurrentVersionID == "" || o.payload.ExpectedCurrentVersionID == o.payload.VersionID {
		return ""
	}
	read := func(id string) *foundryv1.OntologyVersion {
		response, err := s.Foundry.GetOntologyVersion(ctx, &foundryv1.GetOntologyVersionRequest{
			WorkspaceId: o.req.GetWorkspaceId(), OntologyId: o.req.GetOntologyId(), Id: id,
		})
		if err != nil {
			return nil
		}
		return response.GetVersion()
	}
	next, current := read(o.payload.VersionID), read(o.payload.ExpectedCurrentVersionID)
	if next == nil || current == nil {
		return ""
	}
	stored := storedVersion(next)
	changes, ok := engine.VersionDefinitionChanges(storedVersion(current), stored)
	if !ok || len(changes.Removed) == 0 {
		return ""
	}
	removed := changes.Removed
	things, them := "1 thing", "it"
	if len(removed) > 1 {
		things, them = fmt.Sprintf("%d things", len(removed)), "them"
	}
	decisions := ""
	if engine.DropsDecisions(stored.Format, removed) {
		decisions = fmt.Sprintf("Review decisions about the types and properties it lacks are deleted, and making version %d current again doesn't bring them back. ",
			current.GetVersion())
	}
	return fmt.Sprintf("Version %d lacks %s that version %d, the current version, defines: %s. "+
		"Once it is current, new loads no longer write %s. %sTell the user before they run it; to keep %s, keep version %d current "+
		"(a new generation builds on the current version).",
		next.GetVersion(), things, current.GetVersion(), engine.ItemsInWords(removed, maxNotedItems), them, decisions, them, current.GetVersion())
}

func (o SetCurrentVersionOperation) Execute(ctx context.Context, s *Service, _ *Identity, _ string) (any, error) {
	response, err := s.Actions.SetCurrentOntologyVersion(ctx, o.req)
	if err != nil {
		return nil, err
	}
	out := SetCurrentVersionOutput{FoundryVersionOutput: s.FoundryVersion(o.req.GetWorkspaceId(), o.req.GetOntologyId(), response.GetVersion(), false)}
	if move := response.GetLoadMove(); move != nil {
		out.LoadMove = &FoundryLoadMoveOutput{LoadID: move.GetLoadId(), FromVersionID: move.GetFromVersionId()}
		if kept := move.GetKept(); kept != nil {
			out.LoadMove.Kept = &FoundryLoadKeptOutput{Reason: EnumName(kept.GetReason().String(), "FOUNDRY_LOAD_KEPT_REASON_"), Message: kept.GetMessage()}
		} else {
			out.LoadMove.Moved = &struct{}{}
		}
	}
	return out, nil
}

// SetCurrentVersionOutput is set_current_version's result: the version made current and,
// beside it, what that did with the ontology's current load.
type SetCurrentVersionOutput struct {
	FoundryVersionOutput
	// LoadMove is absent when there was nothing to move: no current load, one already at the
	// version, or an ontology no version of which declares subgraphs.
	LoadMove *FoundryLoadMoveOutput `json:"load_move,omitempty"`
}

// FoundryLoadMoveOutput is what making a version current did with the current load: moved to
// it in place (the two differ only in what subgraph each item belongs to: no job, nothing
// written), or kept at from_version_id, with why.
type FoundryLoadMoveOutput struct {
	LoadID        string                 `json:"load_id"`
	FromVersionID string                 `json:"from_version_id"`
	Moved         *struct{}              `json:"moved,omitempty"`
	Kept          *FoundryLoadKeptOutput `json:"kept,omitempty"`
}

// FoundryLoadKeptOutput is why the load stayed: needs_load (load the version to read it) or
// busy (make it current again shortly), and the backend's words.
type FoundryLoadKeptOutput struct {
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

type OntologyEditPayload struct {
	Put    *OntologyPutPayload    `json:"put,omitempty"`
	Remove *OntologyRemovePayload `json:"remove,omitempty"`
}

type OntologyPutPayload struct {
	ItemID string `json:"item_id"`
	TOML   string `json:"toml"`
}

type OntologyRemovePayload struct {
	ItemID string `json:"item_id"`
}

// ReviseVersionPayload is revise_version's: edits, or a partition into subgraphs, never both.
type ReviseVersionPayload struct {
	VersionID string                          `json:"version_id"`
	Edits     []OntologyEditPayload           `json:"edits,omitempty"`
	Partition *foundrymodel.OntologyPartition `json:"partition,omitempty"`
	DryRun    bool                            `json:"dry_run,omitempty"`
}

type ReviseVersionOperation struct {
	payload ReviseVersionPayload
	req     *foundryv1.ReviseOntologyVersionRequest
}

func (o ReviseVersionOperation) CanonicalPayload() []byte { return mustCanonical(o.payload) }

func (o ReviseVersionOperation) Execute(ctx context.Context, s *Service, _ *Identity, _ string) (any, error) {
	response, err := s.Actions.ReviseOntologyVersion(ctx, o.req)
	if err != nil {
		return nil, err
	}
	return s.FoundryGeneration(o.req.GetWorkspaceId(), o.req.GetOntologyId(), response.GetGeneration()), nil
}

type AnswerGenerationQuestionsPayload struct {
	GenerationID string                    `json:"generation_id"`
	Round        int32                     `json:"round"`
	Answers      []GenerationAnswerPayload `json:"answers,omitempty"`
	UseDefaults  bool                      `json:"use_defaults,omitempty"`
}

// GenerationAnswerPayload is one answer: the labels of the options chosen, and the user's own
// words (agentquestion.Answer).
type GenerationAnswerPayload struct {
	QuestionID string   `json:"question_id"`
	Options    []string `json:"options"`
	Text       string   `json:"text,omitempty"`
}

type AnswerGenerationQuestionsOperation struct {
	payload AnswerGenerationQuestionsPayload
	req     *foundryv1.AnswerOntologyGenerationRequest
}

func (o AnswerGenerationQuestionsOperation) CanonicalPayload() []byte {
	return mustCanonical(o.payload)
}

// Execute answers with the caller's write scope (Identity.WithScope): answering a first draft
// that loads once ready writes the ontology's database, which the backend checks.
func (o AnswerGenerationQuestionsOperation) Execute(ctx context.Context, s *Service, identity *Identity, _ string) (any, error) {
	response, err := s.Actions.AnswerOntologyGeneration(identity.WithScope(ctx, o.req.GetWorkspaceId(), true), o.req)
	if err != nil {
		return nil, err
	}
	return s.FoundryGeneration(o.req.GetWorkspaceId(), o.req.GetOntologyId(), response.GetGeneration()), nil
}
