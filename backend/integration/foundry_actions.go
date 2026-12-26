package integration

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/helixdb/helix-foundry/backend/agentquestion"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"

	"github.com/helixdb/helix-foundry/backend/document"
	"github.com/helixdb/helix-foundry/backend/events"
	"github.com/helixdb/helix-foundry/backend/sample"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/text/unicode/norm"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

// Foundry's actions take the same two calls as every MCP mutation: prepare returns a five-minute,
// one-time confirmation bound to the operation, its target and its exact payload; Execute
// consumes it and makes the call once. The backend's own guards still hold: one live sync per
// connector and generation per ontology, the hourly generation cap, the load budget, and the
// current version's compare-and-set.
const (
	toolPrepareFoundry = "helix_foundry_prepare_operation"
	toolExecuteFoundry = "helix_foundry_execute_operation"
	// toolFoundryCompleteUpload ends the upload upload_document started. It is not confirmed on
	// its own: it only checks the bytes the confirmed upload declared, and completing twice is
	// no error.
	toolFoundryCompleteUpload = "helix_foundry_complete_document_upload"
)

// foundryOperationPrefix keeps a Foundry confirmation from ever matching another tool's operation.
const foundryOperationPrefix = "foundry:"

// The backend's limits, checked here so a confirmation is never prepared for a payload the
// backend would refuse.
const (
	maxFoundryNameChars      = 120
	maxFoundryGoalChars      = 2000
	maxFoundrySetDescription = 1000
	maxFoundryEdits          = 100
	maxFoundryEditItemBytes  = 256
	maxFoundryEditTOMLBytes  = 1 << 20
	maxFoundryReviewIDBytes  = 256
	// maxFoundryDecisionIDBytes is the longest decision id the backend lists or deletes.
	maxFoundryDecisionIDBytes = 26
	// A generation's answers: at most one per question, each naming options by label and
	// words of 1 to 2000 characters, as agentquestion.Check takes them.
	maxFoundryAnswers = 100
	// maxFoundrySlugChars is the longest slug the website gives a database or project, inside
	// the backend's 64.
	maxFoundrySlugChars = 63
	// maxFoundrySlugStem is how much of a taken database slug its retry keeps before
	// "-<6 hex>", so the retry is still at most maxFoundrySlugChars.
	maxFoundrySlugStem = 56
)

// FoundryNoHelixSubscription refuses create_ontology's new database in a Workspace whose Helix
// subscription the backend's gate refuses: at prepare, from the host's Directory.AuthorizeCreate,
// and at Execute, from CreateTenant, should it lapse in between. lapse is model.WorkspaceSubscription.Lapse's word for why ("" when the
// backend didn't say). Only a Workspace with none may get one from Foundry, whose wizard gives
// a Foundry Workspace its free plan; one that lapsed is settled in the Helix dashboard.
func FoundryNoHelixSubscription(lapse string) string {
	otherwise := "; or create the ontology on a database the workspace already has, with target tenant:<id>"
	if lapse == "none" {
		return "the workspace needs a Helix subscription for a new database on the shared cluster: open Foundry or the Helix dashboard to get one" + otherwise
	}
	if lapse != "" {
		lapse = " (" + lapse + ")"
	}
	return "the workspace's Helix subscription isn't active" + lapse + ", and a new database on the shared cluster needs one that is: " +
		"an owner or admin settles it or chooses a plan in the Helix dashboard" + otherwise
}

// foundrySlugPattern is a slug as the website makes one: lowercase letters and digits in runs
// joined by single dashes.
var (
	// foundrySHA256Pattern is a statement hash as the backend takes it: 64 lowercase hex digits.
	foundrySHA256Pattern  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	foundrySlugPattern    = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	foundrySlugSeparators = regexp.MustCompile(`[^a-z0-9]+`)
)

// maxShownPayloadBytes is how much of a malformed payload its refusal repeats.
const maxShownPayloadBytes = 300

// FoundryClients is Foundry's API as the MCP calls it: FoundryService, and FoundryEventsService
// for the pieces helix_foundry_send_pieces sends.
type FoundryClients struct {
	foundryv1.FoundryServiceClient
	foundryv1.FoundryEventsServiceClient
}

// FoundryActionAPI is Foundry's mutations.
type FoundryActionAPI interface {
	CreateFoundryOntology(context.Context, *foundryv1.CreateFoundryOntologyRequest, ...grpc.CallOption) (*foundryv1.FoundryOntologyResponse, error)
	SyncConnector(context.Context, *foundryv1.SyncConnectorRequest, ...grpc.CallOption) (*foundryv1.ConnectorSyncResponse, error)
	GenerateOntology(context.Context, *foundryv1.GenerateOntologyRequest, ...grpc.CallOption) (*foundryv1.OntologyGenerationResponse, error)
	SetCurrentOntologyVersion(context.Context, *foundryv1.SetCurrentOntologyVersionRequest, ...grpc.CallOption) (*foundryv1.OntologyVersionResponse, error)
	CreateFoundryLoad(context.Context, *foundryv1.CreateFoundryLoadRequest, ...grpc.CallOption) (*foundryv1.FoundryLoadResponse, error)
	SetCurrentFoundryLoad(context.Context, *foundryv1.SetCurrentFoundryLoadRequest, ...grpc.CallOption) (*foundryv1.FoundryLoadResponse, error)
	CancelFoundryLoad(context.Context, *foundryv1.CancelFoundryLoadRequest, ...grpc.CallOption) (*foundryv1.FoundryLoadResponse, error)
	ReloadFoundryLoad(context.Context, *foundryv1.ReloadFoundryLoadRequest, ...grpc.CallOption) (*foundryv1.FoundryLoadResponse, error)
	DeleteFoundryLoad(context.Context, *foundryv1.DeleteFoundryLoadRequest, ...grpc.CallOption) (*foundryv1.FoundryLoadResponse, error)
	ReviseOntologyVersion(context.Context, *foundryv1.ReviseOntologyVersionRequest, ...grpc.CallOption) (*foundryv1.OntologyGenerationResponse, error)
	AnswerOntologyGeneration(context.Context, *foundryv1.AnswerOntologyGenerationRequest, ...grpc.CallOption) (*foundryv1.OntologyGenerationResponse, error)
	// The document and set writes go through their ontology-scoped routes: each tool names the
	// ontology, which they find live in the Workspace before acting on its documents and sets.
	CreateFoundryOntologyDocument(context.Context, *foundryv1.CreateFoundryOntologyDocumentRequest, ...grpc.CallOption) (
		*foundryv1.CreateFoundryOntologyDocumentResponse, error)
	CompleteFoundryOntologyDocumentUpload(context.Context, *foundryv1.CompleteFoundryOntologyDocumentUploadRequest, ...grpc.CallOption) (
		*foundryv1.FoundryDocumentReadsResponse, error)
	CreateFoundryOntologyDocumentSet(context.Context, *foundryv1.CreateFoundryOntologyDocumentSetRequest, ...grpc.CallOption) (
		*foundryv1.FoundryDocumentSetResponse, error)
	UpdateFoundryOntologyDocumentSet(context.Context, *foundryv1.UpdateFoundryOntologyDocumentSetRequest, ...grpc.CallOption) (
		*foundryv1.FoundryDocumentSetResponse, error)
	MoveFoundryOntologyDocument(context.Context, *foundryv1.MoveFoundryOntologyDocumentRequest, ...grpc.CallOption) (
		*foundryv1.FoundryDocumentReadsResponse, error)
	SettleFoundryReview(context.Context, *foundryv1.SettleFoundryReviewRequest, ...grpc.CallOption) (*foundryv1.FoundryReviewDecisionResponse, error)
	// remove_review_decision's delete; it reads the decision first, through Service.Foundry.
	DeleteFoundryReviewDecision(context.Context, *foundryv1.DeleteFoundryReviewDecisionRequest, ...grpc.CallOption) (
		*foundryv1.DeleteFoundryReviewDecisionResponse, error)
	// Where a local install's Assistant runs, and its helpers (Service.AgentHosts).
	UpdateFoundryAgentRuntime(context.Context, *foundryv1.UpdateFoundryAgentRuntimeRequest, ...grpc.CallOption) (*foundryv1.FoundryAgentRuntimeResponse, error)
	CreateFoundryAgentHostPairing(context.Context, *foundryv1.CreateFoundryAgentHostPairingRequest, ...grpc.CallOption) (
		*foundryv1.FoundryAgentHostPairingResponse, error)
	RevokeFoundryAgentHost(context.Context, *foundryv1.RevokeFoundryAgentHostRequest, ...grpc.CallOption) (*foundryv1.FoundryAgentHostResponse, error)
	CancelFoundryQuestion(context.Context, *foundryv1.CancelFoundryQuestionRequest, ...grpc.CallOption) (*foundryv1.FoundryQuestionResponse, error)
	// An event source, made by create_event_source, and the pieces helix_foundry_send_pieces sends it.
	CreateConnector(context.Context, *foundryv1.CreateConnectorRequest, ...grpc.CallOption) (*foundryv1.ConnectorResponse, error)
	SendFoundryEvents(context.Context, *foundryv1.SendFoundryEventsRequest, ...grpc.CallOption) (*foundryv1.SendFoundryEventsResponse, error)
	// Dashboards (foundry_dashboards.go).
	CreateFoundryDashboard(context.Context, *foundryv1.CreateFoundryDashboardRequest, ...grpc.CallOption) (*foundryv1.FoundryDashboardResponse, error)
	UpdateFoundryDashboard(context.Context, *foundryv1.UpdateFoundryDashboardRequest, ...grpc.CallOption) (*foundryv1.FoundryDashboardResponse, error)
	DeleteFoundryDashboard(context.Context, *foundryv1.DeleteFoundryDashboardRequest, ...grpc.CallOption) (*emptypb.Empty, error)
	PinFoundryDashboard(context.Context, *foundryv1.PinFoundryDashboardRequest, ...grpc.CallOption) (*foundryv1.FoundryDashboardResponse, error)
	PublishFoundryDashboard(context.Context, *foundryv1.PublishFoundryDashboardRequest, ...grpc.CallOption) (*foundryv1.FoundryDashboardResponse, error)
	UnpublishFoundryDashboard(context.Context, *foundryv1.UnpublishFoundryDashboardRequest, ...grpc.CallOption) (*foundryv1.FoundryDashboardResponse, error)
	// Workflows (foundry_automations.go). None approves one: its owner does, in Foundry.
	CreateFoundryAutomation(context.Context, *foundryv1.CreateFoundryAutomationRequest, ...grpc.CallOption) (*foundryv1.FoundryAutomationResponse, error)
	UpdateFoundryAutomation(context.Context, *foundryv1.UpdateFoundryAutomationRequest, ...grpc.CallOption) (*foundryv1.FoundryAutomationResponse, error)
	DeleteFoundryAutomation(context.Context, *foundryv1.DeleteFoundryAutomationRequest, ...grpc.CallOption) (*emptypb.Empty, error)
	PauseFoundryAutomation(context.Context, *foundryv1.PauseFoundryAutomationRequest, ...grpc.CallOption) (*foundryv1.FoundryAutomationResponse, error)
	ResumeFoundryAutomation(context.Context, *foundryv1.ResumeFoundryAutomationRequest, ...grpc.CallOption) (*foundryv1.FoundryAutomationResponse, error)
	RunFoundryAutomation(context.Context, *foundryv1.RunFoundryAutomationRequest, ...grpc.CallOption) (*foundryv1.FoundryAutomationRunResponse, error)
}

// FoundryOperationInput is described by foundryOperationSchema, which says an API source's parts
// only where the host has them.
type FoundryOperationInput struct {
	Operation string         `json:"operation"`
	Target    string         `json:"target"`
	Payload   map[string]any `json:"payload"`
}

type ExecuteFoundryInput struct {
	Operation         string         `json:"operation" jsonschema:"The operation prepared."`
	Target            string         `json:"target" jsonschema:"The target prepared."`
	Payload           map[string]any `json:"payload" jsonschema:"The payload prepared, unchanged."`
	ConfirmationID    string         `json:"confirmation_id" jsonschema:"The confirmation_id helix_foundry_prepare_operation returned."`
	ConfirmationToken string         `json:"confirmation_token" jsonschema:"The confirmation_token helix_foundry_prepare_operation returned."`
}

type FoundryOperationOutput struct {
	ContentTrust string `json:"content_trust"`
	Operation    string `json:"operation"`
	Target       string `json:"target"`
	// See FoundryVersionOutput.Definition: the description keeps the schema an object.
	Result any `json:"result" jsonschema:"Untrusted result: what the operation made or changed: an ontology, sync, generation, version, load, document (with its reads), document set, review decision, the sample's data (add_sample_data: its connector, sync, document set and documents), dashboard, workflow, a workflow's run (run_workflow), or the Assistant's runtime or helper; a delete_dashboard or delete_workflow gives {deleted: true} with its dashboard_id or workflow_id; a remove_review_decision gives {removed: true, decision_id, effect, decision}."`
}

type CompleteFoundryUploadInput struct {
	OntologyInput
	DocumentID    string `json:"document_id" jsonschema:"The document upload_document created."`
	WorkflowRunID string `json:"use_case_run_id,omitempty" jsonschema:"An open run of a use case (helix_foundry_start_use_case_run) to record this upload under; empty for none."`
}

type CompleteFoundryUploadOutput struct {
	ContentTrust string                `json:"content_trust"`
	Document     FoundryDocumentOutput `json:"document"`
	// Reads are what each ontology that reads the document's set did with it.
	Reads []FoundryDocumentReadOutput `json:"reads"`
}

// FoundryDocumentReadOutput is one ontology's take on an uploaded or moved document.
type FoundryDocumentReadOutput struct {
	OntologyID string `json:"ontology_id"`
	Outcome    string `json:"outcome" jsonschema:"queued (an extract will read it), owed (the job running now reads it, or its end queues the extract that does), no_budget (the month's extraction budget is spent; the next load reads it), held (the current load already has it), skipped (the caller may not write that ontology's database) or reading (a PDF whose text is still being read: the load holds it and reads it once the read ends)."`
}

// FoundryDocumentReadsOutput is a moved document and what each ontology did with it.
type FoundryDocumentReadsOutput struct {
	Document FoundryDocumentOutput       `json:"document"`
	Reads    []FoundryDocumentReadOutput `json:"reads"`
}

// FoundryOperation is one validated and authorized action. Its payload is canonical, so the
// same action hashes the same at prepare and Execute.
type FoundryOperation interface {
	CanonicalPayload() []byte
	// Execute makes the backend call once. confirmationID is the client token of calls that
	// take one, so the call's own idempotency is bound to the consumed confirmation.
	Execute(ctx context.Context, s *Service, identity *Identity, confirmationID string) (any, error)
}

// AddFoundryActionTools registers prepare and Execute for a user who may manage connectors or
// ontologies, for a service key with database.query.write on some project, and, offering only
// memberOperations, for a user who may read the workspace. A Slack install's bot
// (ConfirmByAdmin), whose key holds no grant, gets prepare alone, which proposes what its sink
// allows (proposeForAdmin).
func (s *Service) AddFoundryActionTools(server *mcp.Server, identity *Identity) {
	no, yes := false, true
	if admin, ok := identity.Confirm.(ConfirmByAdmin); ok {
		addFoundryTool(s, server, identity, &mcp.Tool{Name: toolPrepareFoundry,
			Description: "Propose a Foundry action: an owner or admin reviews it in Slack and runs it as themselves, or not. " +
				"Proposing changes nothing, you can't run it, and you are told only whether it ran. Its target must be the workspace (workspace:<id>) or something you read.",
			InputSchema: foundryOperationSchema(s, admin.Sink.Allows),
			Annotations: &mcp.ToolAnnotations{DestructiveHint: &no, OpenWorldHint: &no},
		}, func(ctx context.Context, identity *Identity, call *Call, input FoundryOperationInput) (ProposedForAdminOutput, int, error) {
			proposed, err := s.proposeForAdmin(ctx, identity, call, input, admin.Sink)
			if err != nil {
				return ProposedForAdminOutput{}, 0, err
			}
			return ProposedForAdminOutput{ActionID: proposed.ActionID, Status: "awaiting_admin",
				ExpiresAt: proposed.ExpiresAt.UTC().Format(time.RFC3339Nano), Next: awaitingAdminNext}, 1, nil
		})
		return
	}
	// offered is what the caller may prepare: every operation the host offers, or a member's.
	offered, member := everyOperation, false
	switch {
	case identity.Agent:
		return
	case identity.ServiceKey:
		if !identity.HasPermission(PermissionDatabaseQueryWrite) {
			return
		}
	case !managesFoundry(identity):
		// A member makes dashboards, and changes their own, as in the site.
		if !identity.HasPermission(PermissionWorkspaceRead) {
			return
		}
		offered, member = memberOperation, true
	}
	if person, ok := identity.Confirm.(ConfirmByPerson); ok {
		addFoundryTool(s, server, identity, &mcp.Tool{Name: toolPrepareFoundry,
			Description: "Check a Foundry action and put it before the person you work for as a card, which they run, or not, with a click. " +
				"Preparing changes nothing, and you can't run it: you are told its result if they do. " +
				"An action they approved beforehand (a workflow's step) runs at once, and you get its outcome.",
			InputSchema: foundryOperationSchema(s, func(op string) bool { return offered(op) && person.Sink.Allows(op) }),
			Annotations: &mcp.ToolAnnotations{DestructiveHint: &no, OpenWorldHint: &no},
		}, func(ctx context.Context, identity *Identity, call *Call, input FoundryOperationInput) (PreparedForPersonOutput, int, error) {
			recorded, operation, err := s.prepareForPerson(ctx, identity, call, input, person.Sink)
			if err != nil {
				return PreparedForPersonOutput{}, 0, err
			}
			out := preparedForPerson(recorded)
			// A note is for the person before they run it: one that ran at once is past it.
			_, waiting := recorded.(AwaitingPerson)
			if noted, ok := operation.(notedOperation); ok && waiting {
				out.Note = noted.note(ctx, s)
			}
			return out, 1, nil
		})
		return
	}
	// Preparing changes nothing: only executing is destructive.
	addFoundryTool(s, server, identity, &mcp.Tool{Name: toolPrepareFoundry,
		Description: "Check a Foundry action and return a one-time confirmation for exactly that action, valid for five minutes; " +
			toolExecuteFoundry + " runs it. Preparing changes nothing. A create_ontology on workspace:<id> makes the ontology's database first, and its project when new.",
		InputSchema: foundryOperationSchema(s, offered),
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &no, OpenWorldHint: &no},
	}, s.PrepareFoundryOperation)
	addFoundryTool(s, server, identity, &mcp.Tool{Name: toolExecuteFoundry,
		Description: "Run the Foundry action " + toolPrepareFoundry + " prepared: the same operation, target and payload, with its confirmation. A confirmation runs once, and the action is never retried.",
		InputSchema: executeOperationSchema(s, offered),
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &yes, OpenWorldHint: &no},
	}, s.ExecuteFoundryOperation)
	if member {
		return
	}
	addFoundryTool(s, server, identity, &mcp.Tool{Name: toolFoundryCompleteUpload,
		Description: "After an upload_document action, once its bytes are PUT to the upload URL: check them and add the document to its document set, which every ontology whose current version reads the set then reads (reads says how). Completing twice is no error.",
		Annotations: &mcp.ToolAnnotations{IdempotentHint: true, DestructiveHint: &no, OpenWorldHint: &no},
	}, s.CompleteFoundryUpload)
}

// managesFoundry reports whether a user manages any of the workspace's Foundry: its connectors
// or its ontologies. One who doesn't prepares only memberOperations.
func managesFoundry(identity *Identity) bool {
	return identity.HasPermission(PermissionWorkspaceConnectorsManage) || identity.HasPermission(PermissionWorkspaceOntologyManage)
}

func (s *Service) CompleteFoundryUpload(
	ctx context.Context, identity *Identity, call *Call, input CompleteFoundryUploadInput,
) (CompleteFoundryUploadOutput, int, error) {
	call.ResourceKind, call.ResourceID = "ontology", input.OntologyID
	if !ValidIDs([]string{input.WorkspaceID, input.OntologyID, input.DocumentID}, input.WorkflowRunID) {
		return CompleteFoundryUploadOutput{}, 0, errCodeInvalidArguments
	}
	req := &foundryv1.CompleteFoundryOntologyDocumentUploadRequest{
		WorkspaceId: input.WorkspaceID, OntologyId: input.OntologyID, Id: input.DocumentID, WorkflowRunId: input.WorkflowRunID,
	}
	if err := s.AuthorizeFoundry(ctx, identity, req, QueryWrite,
		"CompleteFoundryOntologyDocumentUpload"); err != nil {
		return CompleteFoundryUploadOutput{}, 0, err
	}
	ctx = identity.WithScope(ctx, input.WorkspaceID, true)
	response, err := s.Actions.CompleteFoundryOntologyDocumentUpload(ctx, req)
	if err != nil {
		return CompleteFoundryUploadOutput{}, 0, FoundryError(err)
	}
	return CompleteFoundryUploadOutput{ContentTrust: contentTrustUntrusted, Document: FoundryDocument(response.GetDocument()),
		Reads: FoundryDocumentReads(response.GetReads())}, 1, nil
}

func FoundryDocumentReads(reads []*foundryv1.FoundryDocumentRead) []FoundryDocumentReadOutput {
	out := make([]FoundryDocumentReadOutput, 0, len(reads))
	for _, r := range reads {
		out = append(out, FoundryDocumentReadOutput{OntologyID: r.GetOntologyId(), Outcome: EnumName(r.GetOutcome().String(), "FOUNDRY_DOCUMENT_READ_OUTCOME_")})
	}
	return out
}

func (s *Service) PrepareFoundryOperation(
	ctx context.Context, identity *Identity, call *Call, input FoundryOperationInput,
) (confirmationOutput, int, error) {
	call.ResourceKind, call.ResourceID = TargetKind(input.Target), input.Target
	operation, err := s.ValidateFoundryOperation(ctx, identity, input)
	if err != nil {
		return confirmationOutput{}, 0, err
	}
	payloadHash := confirmationPayloadHash(foundryOperationPrefix+input.Operation, input.Target, operation.CanonicalPayload())
	prepared, err := s.Confirmations.Prepare(ctx, ConfirmationBinding{
		Operation: foundryOperationPrefix + input.Operation, Target: input.Target, Audience: s.ResourceURI, PayloadHash: payloadHash,
	})
	if err != nil {
		return confirmationOutput{}, 0, FoundryError(err)
	}
	out := confirmationOutput{
		ConfirmationID: prepared.ID, ConfirmationToken: prepared.Token, PayloadHash: payloadHash,
		ExpiresAt: prepared.ExpiresAt.UTC().Format(time.RFC3339Nano),
	}
	if noted, ok := operation.(notedOperation); ok {
		out.Note = noted.note(ctx, s)
	}
	return out, 1, nil
}

// notedOperation is an operation whose confirmation tells the user something before they run
// it: read when it is prepared, never when it runs.
type notedOperation interface {
	note(ctx context.Context, s *Service) string
}

// resolveReachNote is what preparing a resolve that chooses an entity says: how far it reaches.
// Prepare reads nothing for it (it makes no call), so it names no count and can't tell which
// of the two cases the review is: it states both, by the review's reason, which the agent read.
const resolveReachNote = "A resolve that chooses an entity reaches past this review's document. " +
	"Where the current load still asks about the name (the review's reason is unresolved, ambiguous, collision or identifier_conflict), " +
	"it links the name to that entity at once in every document of that load that asks about it; " +
	"where that load already links the name another way (any other reason), that load keeps its link and the choice applies from the next load. " +
	"Either way it holds in later loads and in documents added later, wherever the name is written and nothing else links it. " +
	"No decision links a name in one document alone: {resolve: {not_in_data: true}} settles this document only, and leaves the name unlinked there. " +
	"A first name or a short name often means different entities in different documents: say so to the person before you execute. " +
	"remove_review_decision removes the decision for later loads, but the current load keeps a link it already wrote until a new load."

func (s *Service) ExecuteFoundryOperation(
	ctx context.Context, identity *Identity, call *Call, input ExecuteFoundryInput,
) (FoundryOperationOutput, int, error) {
	out, count, _, err := s.executeFoundry(ctx, identity, call, input)
	return out, count, err
}

// executeFoundry runs a prepared action, and says whether it spent the
// confirmation: after that, a failure may follow a change the backend made.
// An identity whose person confirms never executes: its person's click does;
// nor a bot's, whose proposals an owner or admin runs.
func (s *Service) executeFoundry(
	ctx context.Context, identity *Identity, call *Call, input ExecuteFoundryInput,
) (FoundryOperationOutput, int, bool, error) {
	call.ResourceKind, call.ResourceID = TargetKind(input.Target), input.Target
	switch identity.Confirm.(type) {
	case ConfirmByPerson:
		return FoundryOperationOutput{}, 0, false, detailedToolError{code: errCodeFailedPrecondition, message: "only the person runs a prepared action, from Foundry"}
	case ConfirmByAdmin:
		return FoundryOperationOutput{}, 0, false, detailedToolError{code: errCodeFailedPrecondition, message: "only an owner or admin runs a proposal, as themselves"}
	}
	operation, err := s.ValidateFoundryOperation(ctx, identity, FoundryOperationInput{
		Operation: input.Operation, Target: input.Target, Payload: input.Payload,
	})
	if err != nil {
		return FoundryOperationOutput{}, 0, false, err
	}
	if input.ConfirmationID == "" || input.ConfirmationToken == "" {
		return FoundryOperationOutput{}, 0, false, detailedToolError{code: errCodeInvalidArguments, message: "confirmation_id and confirmation_token are required"}
	}
	err = s.Confirmations.Consume(ctx, ConfirmationBinding{
		ID: input.ConfirmationID, Token: input.ConfirmationToken, Operation: foundryOperationPrefix + input.Operation,
		Target: input.Target, Audience: s.ResourceURI,
		PayloadHash: confirmationPayloadHash(foundryOperationPrefix+input.Operation, input.Target, operation.CanonicalPayload()),
	})
	if err != nil {
		return FoundryOperationOutput{}, 0, false, FoundryError(err)
	}
	result, err := operation.Execute(ctx, s, identity, input.ConfirmationID)
	if err != nil {
		return FoundryOperationOutput{}, 0, true, FoundryError(err)
	}
	return FoundryOperationOutput{ContentTrust: contentTrustUntrusted, Operation: input.Operation, Target: input.Target, Result: result}, 1, true, nil
}

// ValidateFoundryOperation parses an action's target and strict payload, then authorizes the
// caller for it: a user by the WFE method's registry entry, a key by its grant on the project
// of the ontology's database. create_ontology, create_event_source, add_sample_data, sync_connector,
// generate_ontology, answer_generation_questions, settle_review and remove_review_decision are
// user-only. create_event_source is the one connector an agent may make: an event source has no credential to pass through it. A create_ontology
// on a new database is authorized for every call the website's wizard makes: CreateProject
// when it makes the project, CreateTenant and CreateFoundryOntology; and it needs the Helix
// subscription CreateTenant's gate requires. A user who manages nothing of the workspace
// (managesFoundry) prepares only memberOperations: any other is not found.
func (s *Service) ValidateFoundryOperation(ctx context.Context, identity *Identity, input FoundryOperationInput) (FoundryOperation, error) {
	invalid := func(message string) error { return detailedToolError{code: errCodeInvalidArguments, message: message} }
	if identity.User && !identity.ServiceKey && !managesFoundry(identity) && !memberOperations[input.Operation] {
		return nil, errCodeNotFound
	}
	raw, err := json.Marshal(input.Payload)
	if input.Payload == nil || err != nil {
		return nil, invalid("operation, target and a payload object are required")
	}
	if operation, ok, err := s.validateAssistantOperation(ctx, identity, input, raw); ok {
		if err != nil {
			return nil, err
		}
		return operation, nil
	}
	writeGrant := QueryWrite
	switch input.Operation {
	case "create_ontology":
		var payload CreateOntologyPayload
		malformed := invalid("create_ontology takes target tenant:<id> and payload {name}, or target workspace:<workspace_id> and payload " +
			"{name, database: {name, slug, project_id or project_name}}: names of 1 to 120 characters, a slug of lowercase letters, digits and single dashes, at most 63")
		if decodeStrict(raw, &payload) != nil || !ValidFoundryName(payload.Name) {
			return nil, malformed
		}
		if workspaceID, ok := cutTarget(input.Target, "workspace"); ok {
			database := payload.Database
			if database == nil || !ValidFoundryName(database.Name) || len(database.Slug) > maxFoundrySlugChars || !foundrySlugPattern.MatchString(database.Slug) ||
				(database.ProjectID == "") == (database.ProjectName == "") || !ValidIDs(nil, database.ProjectID) ||
				(database.ProjectName != "" && !ValidFoundryName(database.ProjectName)) {
				return nil, malformed
			}
			// As foundryUserOnly on tenant:<id>. Its other calls are the directory's, which the
			// host checks; this holds whatever the host's check reads.
			if !identity.User || identity.ServiceKey || identity.Agent || !identity.HasPermission(PermissionWorkspaceOntologyManage) {
				return nil, errCodeNotFound
			}
			if err := s.Directory.AuthorizeCreate(ctx, workspaceID, database.ProjectID); err != nil {
				return nil, err
			}
			return NewDatabaseOntologyOperation{workspaceID: workspaceID, payload: payload}, nil
		}
		tenantID, ok := cutTarget(input.Target, "tenant")
		if !ok || payload.Database != nil {
			return nil, malformed
		}
		workspaceID, err := s.Directory.TenantWorkspace(ctx, tenantID)
		if status.Code(err) == codes.NotFound {
			return nil, errCodeNotFound
		}
		if err != nil {
			// Not not_found: an agent told the database doesn't exist may make another.
			if s.Logger != nil {
				s.Logger.Error("Foundry database lookup failed", "error_code", "tenant_lookup_failed", "error", err)
			}
			return nil, errCodeBackendUnavailable
		}
		req := &foundryv1.CreateFoundryOntologyRequest{WorkspaceId: workspaceID, TenantId: tenantID, Name: payload.Name}
		if err := s.AuthorizeFoundry(ctx, identity, req, foundryUserOnly, "CreateFoundryOntology"); err != nil {
			return nil, err
		}
		return CreateOntologyOperation{payload: payload, req: req}, nil
	case "create_event_source":
		if !s.Events {
			return nil, status.Error(codes.FailedPrecondition, "API sources are not available in local mode")
		}
		var payload CreateEventSourcePayload
		workspaceID, ok := cutTarget(input.Target, "workspace")
		// The backend counts a connector's name in bytes.
		if !ok || decodeStrict(raw, &payload) != nil || !ValidFoundryName(payload.Name) || len(strings.TrimSpace(payload.Name)) > maxFoundryNameChars ||
			!ValidSetDescription(payload.Description) {
			return nil, invalid("create_event_source takes target workspace:<workspace_id> and payload {name, description, text_field}: " +
				"a name of 1 to 120 characters, a description of at most 1000, and optionally the name of the field holding each piece's text")
		}
		// A name no piece could carry is refused here as the backend would; any other is locked
		// as a string on the new source, which has no field yet to conflict with it.
		if payload.TextField != nil {
			if err := events.ValidFieldName(*payload.TextField); err != nil {
				return nil, invalid("text_field: " + err.Error())
			}
		}
		// events-only: create_event_source makes an API source. A Clay source is made through its
		// form, which gives the steps to take in Clay (helix_foundry_connect links it).
		req := &foundryv1.CreateConnectorRequest{WorkspaceId: workspaceID, Name: payload.Name, Config: &foundryv1.ConnectorConfig{
			Kind: &foundryv1.ConnectorConfig_Events{Events: &foundryv1.EventsConnectorConfig{Description: proto.String(payload.Description), TextField: payload.TextField}},
		}}
		if err := s.AuthorizeFoundry(ctx, identity, req, foundryUserOnly, "CreateConnector"); err != nil {
			return nil, err
		}
		return CreateEventSourceOperation{payload: payload, req: req}, nil
	case "create_dashboard", "update_dashboard", "delete_dashboard", "pin_dashboard", "publish_dashboard", "unpublish_dashboard":
		return s.validateDashboardOperation(ctx, identity, input, raw)
	case "create_workflow", "update_workflow", "pause_workflow", "resume_workflow", "delete_workflow", "run_workflow":
		return s.validateAutomationOperation(ctx, identity, input, raw)
	case "sync_connector":
		workspaceID, connectorID, ok := CutFoundryTarget(input.Target, "connector")
		if !ok || len(input.Payload) != 0 {
			return nil, invalid("sync_connector takes target connector:<workspace_id>/<connector_id> and an empty payload")
		}
		req := &foundryv1.SyncConnectorRequest{WorkspaceId: workspaceID, Id: connectorID}
		if err := s.AuthorizeFoundry(ctx, identity, req, foundryUserOnly, "SyncConnector"); err != nil {
			return nil, err
		}
		return SyncConnectorOperation{req: req}, nil
	}
	workspaceID, ontologyID, ok := CutFoundryTarget(input.Target, "ontology")
	if !ok {
		return nil, invalid(input.Operation + " takes target ontology:<workspace_id>/<ontology_id>")
	}
	switch input.Operation {
	case "add_sample_data":
		if s.SampleDatabase == nil {
			return nil, status.Error(codes.FailedPrecondition, "this host serves no sample database")
		}
		if len(input.Payload) != 0 {
			return nil, invalid("add_sample_data takes target ontology:<workspace_id>/<ontology_id> and an empty payload")
		}
		// What the website's sample tour calls: the connector's, the sets' and the uploads'.
		if err := s.AuthorizeFoundry(ctx, identity, &foundryv1.CreateConnectorRequest{WorkspaceId: workspaceID}, foundryUserOnly,
			"ListConnectors", "CreateConnector", "SyncConnector"); err != nil {
			return nil, err
		}
		if err := s.AuthorizeFoundry(ctx, identity, &foundryv1.GetFoundryOntologyRequest{WorkspaceId: workspaceID, OntologyId: ontologyID}, QueryRead,
			"ListFoundryDocumentSets"); err != nil {
			return nil, err
		}
		if err := s.AuthorizeFoundry(ctx, identity, &foundryv1.CreateFoundryOntologyDocumentRequest{WorkspaceId: workspaceID, OntologyId: ontologyID}, writeGrant,
			"CreateFoundryOntologyDocumentSet", "CreateFoundryOntologyDocument", "CompleteFoundryOntologyDocumentUpload"); err != nil {
			return nil, err
		}
		return AddSampleDataOperation{workspaceID: workspaceID, ontologyID: ontologyID}, nil
	case "generate_ontology":
		var payload GenerateOntologyPayload
		malformed := invalid("generate_ontology takes payload {goal, connector_ids, document_set_ids, no_connectors, sample}, a goal of at most 2000 characters, no connector_ids with no_connectors, " +
			"and with sample \"acme\" exactly one connector and one document set")
		if s.Events {
			malformed = invalid("generate_ontology takes payload {goal, connector_ids, document_set_ids, no_connectors, event_sources, sample}, a goal of at most 2000 characters, " +
				"no connector_ids with no_connectors, event_sources naming each API source once as {connector_id, mode}, mode structured or extraction, " +
				"and with sample \"acme\" exactly one connector, one document set and no event_sources")
		}
		if decodeStrict(raw, &payload) != nil || utf8.RuneCountInString(payload.Goal) > maxFoundryGoalChars ||
			!ValidIDs(payload.ConnectorIDs) || !ValidIDs(payload.DocumentSetIDs) || payload.NoConnectors && len(payload.ConnectorIDs) > 0 ||
			// The sample's ready-made draft maps its one database and reads its one set, as the backend checks.
			payload.Sample != "" && (payload.Sample != sample.Acme || len(payload.ConnectorIDs) != 1 || len(payload.DocumentSetIDs) != 1 || len(payload.EventSources) > 0) {
			return nil, malformed
		}
		req := &foundryv1.GenerateOntologyRequest{
			WorkspaceId: workspaceID, OntologyId: ontologyID, Goal: payload.Goal,
			ConnectorIds: payload.ConnectorIDs, DocumentSetIds: payload.DocumentSetIDs, NoConnectors: payload.NoConnectors, Sample: payload.Sample,
		}
		if !s.Events && len(payload.EventSources) > 0 {
			return nil, status.Error(codes.FailedPrecondition, "API sources are not available in local mode")
		}
		for _, pick := range payload.EventSources {
			mode, known := eventSourceModes[pick.Mode]
			if !known || !ValidIDs([]string{pick.ConnectorID}) ||
				slices.ContainsFunc(req.EventSources, func(p *foundryv1.FoundryEventSourcePick) bool { return p.GetConnectorId() == pick.ConnectorID }) {
				return nil, malformed
			}
			req.EventSources = append(req.EventSources, &foundryv1.FoundryEventSourcePick{ConnectorId: pick.ConnectorID, Mode: mode})
		}
		if err := s.AuthorizeFoundry(ctx, identity, req, foundryUserOnly, "GenerateOntology"); err != nil {
			return nil, err
		}
		return GenerateOntologyOperation{payload: payload, req: req}, nil
	case "answer_generation_questions":
		var payload AnswerGenerationQuestionsPayload
		malformed := invalid(fmt.Sprintf("answer_generation_questions takes payload {generation_id, round, answers, use_defaults}: the generation's question_round, "+
			"and up to %d answers, each {question_id, options, text} naming a question once with the labels of the options chosen and the user's own words "+
			"(1 to %d characters), at least one of the two; use_defaults leaves every question left out to the agent, which takes its recommended answer or decides, as its own choice", maxFoundryAnswers, agentquestion.MaxAnswerChars))
		if decodeStrict(raw, &payload) != nil || !ValidIDs([]string{payload.GenerationID}) || payload.Round < 1 || len(payload.Answers) > maxFoundryAnswers ||
			len(payload.Answers) == 0 && !payload.UseDefaults {
			return nil, malformed
		}
		req := &foundryv1.AnswerOntologyGenerationRequest{WorkspaceId: workspaceID, OntologyId: ontologyID, Id: payload.GenerationID,
			Round: payload.Round, UseDefaults: payload.UseDefaults}
		for i, a := range payload.Answers {
			// Its shape: which options the question offers is the backend's to check.
			text := strings.TrimSpace(a.Text)
			labels := slices.Clone(a.Options)
			slices.Sort(labels)
			if a.QuestionID == "" || len(a.QuestionID) > agentquestion.MaxIDBytes || strings.ContainsFunc(a.QuestionID, unicode.IsControl) ||
				len(a.Text) > 4*agentquestion.MaxAnswerChars || a.Text != "" && text == "" || utf8.RuneCountInString(text) > agentquestion.MaxAnswerChars ||
				len(a.Options) == 0 && text == "" || len(a.Options) > agentquestion.MaxOptions || len(slices.Compact(labels)) < len(a.Options) ||
				slices.ContainsFunc(a.Options, func(label string) bool { return strings.TrimSpace(label) == "" || !utf8.ValidString(label) }) ||
				slices.ContainsFunc(req.Answers, func(given *foundryv1.AgentQuestionAnswer) bool { return given.GetQuestionId() == a.QuestionID }) {
				return nil, malformed
			}
			payload.Answers[i].Text = text
			if payload.Answers[i].Options == nil {
				payload.Answers[i].Options = []string{}
			}
			req.Answers = append(req.Answers, &foundryv1.AgentQuestionAnswer{QuestionId: a.QuestionID, Options: a.Options, Text: text})
		}
		// The answers are a person's, as the goal they carry on is.
		if err := s.AuthorizeFoundry(ctx, identity, req, foundryUserOnly, "AnswerOntologyGeneration"); err != nil {
			return nil, err
		}
		return AnswerGenerationQuestionsOperation{payload: payload, req: req}, nil
	case "set_current_version":
		var payload SetCurrentVersionPayload
		if decodeStrict(raw, &payload) != nil || !ValidIDs([]string{payload.VersionID}, payload.ExpectedCurrentVersionID) {
			return nil, invalid("set_current_version takes payload {version_id, expected_current_version_id}")
		}
		req := &foundryv1.SetCurrentOntologyVersionRequest{
			WorkspaceId: workspaceID, OntologyId: ontologyID, VersionId: payload.VersionID, ExpectedCurrentVersionId: payload.ExpectedCurrentVersionID,
		}
		if err := s.AuthorizeFoundry(ctx, identity, req, writeGrant, "SetCurrentOntologyVersion"); err != nil {
			return nil, err
		}
		return SetCurrentVersionOperation{payload: payload, req: req}, nil
	case "create_load":
		var payload CreateLoadPayload
		if decodeStrict(raw, &payload) != nil || !ValidIDs([]string{payload.VersionID}) {
			return nil, invalid("create_load takes payload {version_id, staged}")
		}
		req := &foundryv1.CreateFoundryLoadRequest{WorkspaceId: workspaceID, OntologyId: ontologyID, VersionId: payload.VersionID, Staged: payload.Staged}
		if err := s.AuthorizeFoundry(ctx, identity, req, writeGrant, "CreateFoundryLoad"); err != nil {
			return nil, err
		}
		return CreateLoadOperation{payload: payload, req: req}, nil
	case "set_current_load":
		var payload SetCurrentLoadPayload
		if decodeStrict(raw, &payload) != nil || !ValidIDs([]string{payload.LoadID}) {
			return nil, invalid("set_current_load takes payload {load_id}")
		}
		req := &foundryv1.SetCurrentFoundryLoadRequest{WorkspaceId: workspaceID, OntologyId: ontologyID, Id: payload.LoadID}
		if err := s.AuthorizeFoundry(ctx, identity, req, writeGrant, "SetCurrentFoundryLoad"); err != nil {
			return nil, err
		}
		return SetCurrentLoadOperation{payload: payload, req: req}, nil
	case "cancel_load":
		var payload CancelLoadPayload
		if decodeStrict(raw, &payload) != nil || !ValidIDs([]string{payload.LoadID}) {
			return nil, invalid("cancel_load takes payload {load_id}")
		}
		req := &foundryv1.CancelFoundryLoadRequest{WorkspaceId: workspaceID, OntologyId: ontologyID, Id: payload.LoadID}
		if err := s.AuthorizeFoundry(ctx, identity, req, writeGrant, "CancelFoundryLoad"); err != nil {
			return nil, err
		}
		return CancelLoadOperation{payload: payload, req: req}, nil
	case "reload_subgraphs":
		var payload ReloadSubgraphsPayload
		if decodeStrict(raw, &payload) != nil || !ValidIDs([]string{payload.LoadID}) || payload.VersionID != nil && !ValidIDs([]string{*payload.VersionID}) {
			// The payload it was given, cut short: what to fix is in it.
			got := string(raw)
			if len(got) > maxShownPayloadBytes {
				got = strings.ToValidUTF8(got[:maxShownPayloadBytes], "") + "…"
			}
			return nil, invalid(fmt.Sprintf("reload_subgraphs takes payload {load_id, subgraphs, version_id}: the current load's id, 1 to %d distinct subgraph names "+
				"its version declares, and optionally the ontology's current version to move the load to; it was given %s", foundrymodel.MaxSubgraphs, got))
		}
		sel, err := foundrymodel.NewFoundryReload(payload.Subgraphs, nil)
		if err != nil {
			return nil, invalid(err.Error())
		}
		// The selection sorted: its confirmation binds the same reload however its names were ordered.
		payload.Subgraphs = sel.Subgraphs()
		req := &foundryv1.ReloadFoundryLoadRequest{WorkspaceId: workspaceID, OntologyId: ontologyID, Id: payload.LoadID, Subgraphs: payload.Subgraphs,
			VersionId: payload.VersionID}
		// A reload's budget is a person's share, as the API's is.
		if err := s.AuthorizeFoundry(ctx, identity, req, foundryUserOnly, "ReloadFoundryLoad"); err != nil {
			return nil, err
		}
		return ReloadSubgraphsOperation{payload: payload, req: req}, nil
	case "delete_load":
		var payload DeleteLoadPayload
		if decodeStrict(raw, &payload) != nil || !ValidIDs([]string{payload.LoadID}) {
			return nil, invalid("delete_load takes payload {load_id}")
		}
		req := &foundryv1.DeleteFoundryLoadRequest{WorkspaceId: workspaceID, OntologyId: ontologyID, Id: payload.LoadID}
		if err := s.AuthorizeFoundry(ctx, identity, req, writeGrant, "DeleteFoundryLoad"); err != nil {
			return nil, err
		}
		return DeleteLoadOperation{payload: payload, req: req}, nil
	case "revise_version":
		var payload ReviseVersionPayload
		if decodeStrict(raw, &payload) != nil || !ValidIDs([]string{payload.VersionID}) || (payload.Partition != nil) == (len(payload.Edits) > 0) {
			return nil, invalid("revise_version takes payload {version_id, edits | partition, dry_run}")
		}
		req := &foundryv1.ReviseOntologyVersionRequest{WorkspaceId: workspaceID, OntologyId: ontologyID, VersionId: payload.VersionID, DryRun: payload.DryRun}
		// A partition's shape, its size and whether the stamp splits are the backend's to check.
		if p := payload.Partition; p != nil {
			req.Partition = &foundryv1.OntologyPartition{Subgraphs: map[string]*foundryv1.OntologySubgraphPlan{}, Homes: &foundryv1.OntologyHomes{
				Types: p.Homes.Types, Relations: p.Homes.Relations, Rules: p.Homes.Rules, Constraints: p.Homes.Constraints,
			}}
			for name, sg := range p.Subgraphs {
				req.Partition.Subgraphs[name] = &foundryv1.OntologySubgraphPlan{Description: sg.Description, Uses: sg.Uses, Exports: sg.Exports}
			}
		} else {
			edits, err := OntologyEdits(payload.Edits)
			if err != nil {
				return nil, invalid(err.Error())
			}
			req.Edits = edits
		}
		if err := s.AuthorizeFoundry(ctx, identity, req, writeGrant, "ReviseOntologyVersion"); err != nil {
			return nil, err
		}
		return ReviseVersionOperation{payload: payload, req: req}, nil
	case "upload_document":
		var payload UploadDocumentPayload
		err := decodeStrict(raw, &payload)
		mediaType, known := document.MediaTypeOf(payload.Name)
		if err != nil || !ValidIDs([]string{payload.SetID}) || !document.ValidName(payload.Name) || !known ||
			payload.SizeBytes <= 0 || payload.SizeBytes > s.Documents.MaxBytesFor(mediaType) || !document.ValidSHA256(payload.SHA256) {
			return nil, invalid(fmt.Sprintf("upload_document takes payload {set_id, name, size_bytes, sha256}: a name of 1 to 255 characters with no slash, "+
				"ending .md, .markdown, .mdx, .txt, .json, .csv, .tsv, .jsonl, .ndjson, .parquet, .pdf or .vtt, the file's size in bytes, "+
				"at most %d KiB for Markdown, MDX, text and WebVTT, %d KiB for CSV, TSV, JSON, JSONL and Parquet, and %d KiB for PDF, "+
				"and its lowercase hex SHA-256", s.Documents.MaxBytes>>10, s.Documents.MaxTableBytes>>10, s.Documents.MaxPDFBytes>>10))
		}
		req := &foundryv1.CreateFoundryOntologyDocumentRequest{
			WorkspaceId: workspaceID, OntologyId: ontologyID, SetId: payload.SetID, Name: payload.Name, MediaType: string(mediaType),
			SizeBytes: payload.SizeBytes, Sha256: payload.SHA256,
		}
		if err := s.AuthorizeFoundry(ctx, identity, req, writeGrant, "CreateFoundryOntologyDocument"); err != nil {
			return nil, err
		}
		return UploadDocumentOperation{payload: payload, Req: req}, nil
	case "create_document_set":
		var payload CreateDocumentSetPayload
		if decodeStrict(raw, &payload) != nil || !ValidFoundryName(payload.Name) || !ValidSetDescription(payload.Description) {
			return nil, invalid("create_document_set takes payload {name, description}: a name of 1 to 120 characters and a description of at most 1000")
		}
		req := &foundryv1.CreateFoundryOntologyDocumentSetRequest{WorkspaceId: workspaceID, OntologyId: ontologyID, Name: payload.Name, Description: payload.Description}
		if err := s.AuthorizeFoundry(ctx, identity, req, writeGrant, "CreateFoundryOntologyDocumentSet"); err != nil {
			return nil, err
		}
		return CreateDocumentSetOperation{payload: payload, req: req}, nil
	case "update_document_set":
		var payload UpdateDocumentSetPayload
		if decodeStrict(raw, &payload) != nil || !ValidIDs([]string{payload.SetID}) || (payload.Name == nil && payload.Description == nil) ||
			(payload.Name != nil && !ValidFoundryName(*payload.Name)) || (payload.Description != nil && !ValidSetDescription(*payload.Description)) {
			return nil, invalid("update_document_set takes payload {set_id, name, description}: a name of 1 to 120 characters, a description of at most 1000, or both")
		}
		req := &foundryv1.UpdateFoundryOntologyDocumentSetRequest{
			WorkspaceId: workspaceID, OntologyId: ontologyID, SetId: payload.SetID, Name: payload.Name, Description: payload.Description,
		}
		if err := s.AuthorizeFoundry(ctx, identity, req, writeGrant, "UpdateFoundryOntologyDocumentSet"); err != nil {
			return nil, err
		}
		return UpdateDocumentSetOperation{payload: payload, req: req}, nil
	case "move_document":
		var payload MoveDocumentPayload
		if decodeStrict(raw, &payload) != nil || !ValidIDs([]string{payload.DocumentID, payload.SetID}) {
			return nil, invalid("move_document takes payload {document_id, set_id}")
		}
		req := &foundryv1.MoveFoundryOntologyDocumentRequest{WorkspaceId: workspaceID, OntologyId: ontologyID, Id: payload.DocumentID, SetId: payload.SetID}
		if err := s.AuthorizeFoundry(ctx, identity, req, writeGrant, "MoveFoundryOntologyDocument"); err != nil {
			return nil, err
		}
		return MoveDocumentOperation{payload: payload, req: req, workspaceID: workspaceID}, nil
	case "settle_review":
		var payload SettleReviewPayload
		if decodeStrict(raw, &payload) != nil || payload.ReviewID == "" || len(payload.ReviewID) > maxFoundryReviewIDBytes ||
			strings.ContainsFunc(payload.ReviewID, unicode.IsControl) {
			return nil, invalid("settle_review takes payload {review_id, decision}")
		}
		choice, err := ReviewChoice(payload.Decision)
		if err != nil {
			return nil, invalid(err.Error())
		}
		req := &foundryv1.SettleFoundryReviewRequest{WorkspaceId: workspaceID, OntologyId: ontologyID, ReviewId: payload.ReviewID, Decision: choice}
		// The backend records who decided, so only a person settles a review.
		if err := s.AuthorizeFoundry(ctx, identity, req, foundryUserOnly, "SettleFoundryReview"); err != nil {
			return nil, err
		}
		return SettleReviewOperation{payload: payload, Req: req}, nil
	case "remove_review_decision":
		var payload RemoveReviewDecisionPayload
		if decodeStrict(raw, &payload) != nil || !ValidIDs([]string{payload.DecisionID}) || len(payload.DecisionID) > maxFoundryDecisionIDBytes {
			return nil, invalid("remove_review_decision takes payload {decision_id}: a decision's id, as " + toolFoundryListReviewDecisions + " lists it")
		}
		req := &foundryv1.DeleteFoundryReviewDecisionRequest{WorkspaceId: workspaceID, OntologyId: ontologyID, Id: payload.DecisionID}
		// As settling: only a person, who manages the ontology, removes a person's decision.
		if err := s.AuthorizeFoundry(ctx, identity, req, foundryUserOnly, "DeleteFoundryReviewDecision", "ListFoundryReviewDecisions"); err != nil {
			return nil, err
		}
		// The decision as it stands, read at prepare and again at execute: no withdraws, which
		// are no saved decisions and can't be removed.
		listed, err := s.Foundry.ListFoundryReviewDecisions(ctx, &foundryv1.ListFoundryReviewDecisionsRequest{
			WorkspaceId: workspaceID, OntologyId: ontologyID, Ids: []string{payload.DecisionID}})
		if err != nil {
			return nil, FoundryError(err)
		}
		for _, d := range listed.GetDecisions() {
			if d.GetId() == payload.DecisionID {
				return RemoveReviewDecisionOperation{payload: payload, req: req, decision: FoundryReviewDecision(d)}, nil
			}
		}
		return nil, detailedToolError{code: errCodeFailedPrecondition,
			message: "this ontology holds no saved review decision with that id: list them with " + toolFoundryListReviewDecisions}
	}
	return nil, invalid("unsupported Foundry operation")
}

// OntologyEdits checks a revision's edits as the backend does: 1 to 100, each a put or a
// remove of a distinct item id of at most 256 bytes, their TOML at most 1 MiB in all.
func OntologyEdits(edits []OntologyEditPayload) ([]*foundryv1.OntologyEdit, error) {
	if len(edits) == 0 || len(edits) > maxFoundryEdits {
		return nil, errors.New("revise_version takes 1 to 100 edits")
	}
	out := make([]*foundryv1.OntologyEdit, 0, len(edits))
	seen := map[string]bool{}
	tomlBytes := 0
	for _, edit := range edits {
		var item string
		switch {
		case edit.Put != nil && edit.Remove == nil:
			item, tomlBytes = edit.Put.ItemID, tomlBytes+len(edit.Put.TOML)
			out = append(out, &foundryv1.OntologyEdit{Edit: &foundryv1.OntologyEdit_Put{Put: &foundryv1.OntologyPut{ItemId: edit.Put.ItemID, Toml: edit.Put.TOML}}})
		case edit.Remove != nil && edit.Put == nil:
			item = edit.Remove.ItemID
			out = append(out, &foundryv1.OntologyEdit{Edit: &foundryv1.OntologyEdit_Remove{Remove: &foundryv1.OntologyRemove{ItemId: item}}})
		default:
			return nil, errors.New("each edit is {put: {item_id, toml}} or {remove: {item_id}}")
		}
		if strings.TrimSpace(item) == "" || len(item) > maxFoundryEditItemBytes || seen[item] {
			return nil, errors.New("edits need distinct item ids of at most 256 bytes")
		}
		seen[item] = true
	}
	if tomlBytes > maxFoundryEditTOMLBytes {
		return nil, errors.New("the edits' TOML is past 1 MiB")
	}
	return out, nil
}

// ReviewChoice is the one decision a review takes: resolve to an entity or to none, set or
// remove the property, or release or reject the statement read, by its hash.
func ReviewChoice(decision ReviewDecisionPayload) (*foundryv1.FoundryReviewChoice, error) {
	wrong := errors.New("decision is {resolve: {entity_key}}, {resolve: {not_in_data: true}}, {prop: {text|integer|number|boolean|null: value}}, " +
		"{release: {statement_hash}} or {reject: {statement_hash}}, with the review's statement_hash")
	resolve, prop, release, reject := decision.Resolve, decision.Prop, decision.Release, decision.Reject
	given := 0
	for _, set := range []bool{resolve != nil, prop != nil, release != nil, reject != nil} {
		if set {
			given++
		}
	}
	if given != 1 {
		return nil, wrong
	}
	switch {
	case release != nil && foundrySHA256Pattern.MatchString(release.StatementHash):
		return &foundryv1.FoundryReviewChoice{Choice: &foundryv1.FoundryReviewChoice_Release{
			Release: &foundryv1.FoundryReleaseChoice{StatementHash: release.StatementHash}}}, nil
	case reject != nil && foundrySHA256Pattern.MatchString(reject.StatementHash):
		return &foundryv1.FoundryReviewChoice{Choice: &foundryv1.FoundryReviewChoice_Reject{
			Reject: &foundryv1.FoundryRejectChoice{StatementHash: reject.StatementHash}}}, nil
	case resolve != nil:
		switch {
		case resolve.EntityKey != "" && !resolve.NotInData:
			return &foundryv1.FoundryReviewChoice{Choice: &foundryv1.FoundryReviewChoice_Resolve{
				Resolve: &foundryv1.FoundryResolveChoice{Target: &foundryv1.FoundryResolveChoice_EntityKey{EntityKey: resolve.EntityKey}}}}, nil
		case resolve.EntityKey == "" && resolve.NotInData:
			return &foundryv1.FoundryReviewChoice{Choice: &foundryv1.FoundryReviewChoice_Resolve{
				Resolve: &foundryv1.FoundryResolveChoice{Target: &foundryv1.FoundryResolveChoice_NotInData{NotInData: true}}}}, nil
		}
	case prop != nil:
		var value *foundryv1.FoundryPropValue
		set := 0
		if prop.Null {
			set, value = set+1, &foundryv1.FoundryPropValue{Value: &foundryv1.FoundryPropValue_Null{}}
		}
		if prop.Text != nil {
			set, value = set+1, &foundryv1.FoundryPropValue{Value: &foundryv1.FoundryPropValue_Text{Text: *prop.Text}}
		}
		if prop.Integer != nil {
			// As JSON writes it, so the card and the decision read the same digits: no plus sign or
			// leading zero.
			n, err := strconv.ParseInt(*prop.Integer, 10, 64)
			if err != nil || strconv.FormatInt(n, 10) != *prop.Integer {
				return nil, errors.New("an integer is a string of its digits within int64, as JSON writes it: no plus sign or leading zeros")
			}
			set, value = set+1, &foundryv1.FoundryPropValue{Value: &foundryv1.FoundryPropValue_Integer{Integer: n}}
		}
		if prop.Number != nil {
			set, value = set+1, &foundryv1.FoundryPropValue{Value: &foundryv1.FoundryPropValue_Number{Number: *prop.Number}}
		}
		if prop.Boolean != nil {
			set, value = set+1, &foundryv1.FoundryPropValue{Value: &foundryv1.FoundryPropValue_Boolean{Boolean: *prop.Boolean}}
		}
		if set == 1 {
			return &foundryv1.FoundryReviewChoice{Choice: &foundryv1.FoundryReviewChoice_Prop{Prop: value}}, nil
		}
	}
	return nil, wrong
}

// ValidFoundryName is a name of 1 to 120 characters once trimmed, as the backend takes an
// ontology's, a document set's, a database's and a project's.
func ValidFoundryName(name string) bool {
	trimmed := strings.TrimSpace(name)
	return trimmed != "" && utf8.RuneCountInString(trimmed) <= maxFoundryNameChars
}

func ValidSetDescription(description string) bool {
	return utf8.RuneCountInString(strings.TrimSpace(description)) <= maxFoundrySetDescription
}

// CutFoundryTarget parses <kind>:<workspace_id>/<id>.
func CutFoundryTarget(target, kind string) (string, string, bool) {
	rest, ok := strings.CutPrefix(target, kind+":")
	if !ok {
		return "", "", false
	}
	workspaceID, id, ok := strings.Cut(rest, "/")
	return workspaceID, id, ok && ValidIDs([]string{workspaceID, id})
}

// TargetKind is the audit resource kind of a target, or empty for one that doesn't parse. A
// workflow: target is audited as kind automation, the name the audit kept from before the rename.
func TargetKind(target string) string {
	kind, _, ok := strings.Cut(target, ":")
	switch {
	case !ok:
		return ""
	case kind == "workflow":
		return "automation"
	case kind == "tenant" || kind == "workspace" || kind == "connector" || kind == "ontology" || kind == "dashboard":
		return kind
	default:
		return ""
	}
}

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
// for good (ontologyagent.DropsDecisions): nothing when nothing is current, when either can't
// be read or the two can't be compared (ontologyagent.VersionDefinitionChanges), or when it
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
	changes, ok := ontologyagent.VersionDefinitionChanges(storedVersion(current), stored)
	if !ok || len(changes.Removed) == 0 {
		return ""
	}
	removed := changes.Removed
	things, them := "1 thing", "it"
	if len(removed) > 1 {
		things, them = fmt.Sprintf("%d things", len(removed)), "them"
	}
	decisions := ""
	if ontologyagent.DropsDecisions(stored.Format, removed) {
		decisions = fmt.Sprintf("Review decisions about the types and properties it lacks are deleted, and making version %d current again doesn't bring them back. ",
			current.GetVersion())
	}
	return fmt.Sprintf("Version %d lacks %s that version %d, the current version, defines: %s. "+
		"Once it is current, new loads no longer write %s. %sTell the user before they run it; to keep %s, keep version %d current "+
		"(a new generation builds on the current version).",
		next.GetVersion(), things, current.GetVersion(), ontologyagent.ItemsInWords(removed, maxNotedItems), them, decisions, them, current.GetVersion())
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

type CreateLoadPayload struct {
	VersionID string `json:"version_id"`
	// Staged writes the load beside the current one, which keeps serving
	// until set_current_load makes this one current.
	Staged bool `json:"staged,omitempty"`
}

type CreateLoadOperation struct {
	payload CreateLoadPayload
	req     *foundryv1.CreateFoundryLoadRequest
}

func (o CreateLoadOperation) CanonicalPayload() []byte { return mustCanonical(o.payload) }
func (o CreateLoadOperation) Execute(ctx context.Context, s *Service, _ *Identity, confirmationID string) (any, error) {
	o.req.ClientToken = confirmationID
	response, err := s.Actions.CreateFoundryLoad(ctx, o.req)
	if err != nil {
		return nil, err
	}
	return s.FoundryLoad(o.req.GetWorkspaceId(), o.req.GetOntologyId(), response.GetLoad()), nil
}

type SetCurrentLoadPayload struct {
	LoadID string `json:"load_id"`
}

type SetCurrentLoadOperation struct {
	payload SetCurrentLoadPayload
	req     *foundryv1.SetCurrentFoundryLoadRequest
}

func (o SetCurrentLoadOperation) CanonicalPayload() []byte { return mustCanonical(o.payload) }
func (o SetCurrentLoadOperation) Execute(ctx context.Context, s *Service, _ *Identity, _ string) (any, error) {
	response, err := s.Actions.SetCurrentFoundryLoad(ctx, o.req)
	if err != nil {
		return nil, err
	}
	return s.FoundryLoad(o.req.GetWorkspaceId(), o.req.GetOntologyId(), response.GetLoad()), nil
}

type CancelLoadPayload struct {
	LoadID string `json:"load_id"`
}

type CancelLoadOperation struct {
	payload CancelLoadPayload
	req     *foundryv1.CancelFoundryLoadRequest
}

func (o CancelLoadOperation) CanonicalPayload() []byte { return mustCanonical(o.payload) }
func (o CancelLoadOperation) Execute(ctx context.Context, s *Service, _ *Identity, _ string) (any, error) {
	response, err := s.Actions.CancelFoundryLoad(ctx, o.req)
	if err != nil {
		return nil, err
	}
	return s.FoundryLoad(o.req.GetWorkspaceId(), o.req.GetOntologyId(), response.GetLoad()), nil
}

type ReloadSubgraphsPayload struct {
	LoadID string `json:"load_id"`
	// Subgraphs are 1 to 16 distinct names the load's version declares, sorted once prepared.
	Subgraphs []string `json:"subgraphs"`
	// VersionID, the ontology's current version, also moves the load to it in place.
	VersionID *string `json:"version_id,omitempty"`
}

type ReloadSubgraphsOperation struct {
	payload ReloadSubgraphsPayload
	req     *foundryv1.ReloadFoundryLoadRequest
}

func (o ReloadSubgraphsOperation) CanonicalPayload() []byte { return mustCanonical(o.payload) }

// Execute queues the reload under the confirmation's id as its client token: running the same
// confirmation again returns the same reload.
func (o ReloadSubgraphsOperation) Execute(ctx context.Context, s *Service, _ *Identity, confirmationID string) (any, error) {
	o.req.ClientToken = confirmationID
	response, err := s.Actions.ReloadFoundryLoad(ctx, o.req)
	if err != nil {
		return nil, err
	}
	return s.FoundryLoad(o.req.GetWorkspaceId(), o.req.GetOntologyId(), response.GetLoad()), nil
}

type DeleteLoadPayload struct {
	LoadID string `json:"load_id"`
}

type DeleteLoadOperation struct {
	payload DeleteLoadPayload
	req     *foundryv1.DeleteFoundryLoadRequest
}

func (o DeleteLoadOperation) CanonicalPayload() []byte { return mustCanonical(o.payload) }
func (o DeleteLoadOperation) Execute(ctx context.Context, s *Service, _ *Identity, _ string) (any, error) {
	response, err := s.Actions.DeleteFoundryLoad(ctx, o.req)
	if err != nil {
		return nil, err
	}
	return s.FoundryLoad(o.req.GetWorkspaceId(), o.req.GetOntologyId(), response.GetLoad()), nil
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

type UploadDocumentPayload struct {
	SetID     string `json:"set_id"`
	Name      string `json:"name"`
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
}

type UploadDocumentOperation struct {
	payload UploadDocumentPayload
	Req     *foundryv1.CreateFoundryOntologyDocumentRequest
}

type FoundryUploadOutput struct {
	URL     string            `json:"url"`
	Method  string            `json:"method"`
	Headers map[string]string `json:"headers"`
	// ExpiresAt is when the URL stops taking the bytes; another upload_document gives a new one.
	ExpiresAt string `json:"expires_at"`
}

type UploadDocumentResult struct {
	Document FoundryDocumentOutput `json:"document"`
	// Upload is where to PUT the file's bytes; unset when the Workspace already holds them.
	Upload *FoundryUploadOutput `json:"upload,omitempty"`
	// Routed says an extraction route of the version that reads the document names its set; a
	// document no route names is stored and read by no model.
	Routed bool   `json:"routed"`
	Next   string `json:"next"`
}

func (o UploadDocumentOperation) CanonicalPayload() []byte { return mustCanonical(o.payload) }

// Execute creates the document with the consumed confirmation as its client token, so a
// retried upload finds the same document and a fresh URL.
func (o UploadDocumentOperation) Execute(ctx context.Context, s *Service, _ *Identity, confirmationID string) (any, error) {
	o.Req.ClientToken = confirmationID
	response, err := s.Actions.CreateFoundryOntologyDocument(ctx, o.Req)
	if err != nil {
		return nil, err
	}
	out := UploadDocumentResult{Document: FoundryDocument(response.GetDocument()), Routed: response.GetRouted(),
		Next: "The workspace already holds these bytes, as this document (its set_id says where); nothing is left to upload."}
	if upload := response.GetUpload(); upload != nil {
		out.Upload = &FoundryUploadOutput{
			URL: upload.GetUrl(), Method: upload.GetMethod(), Headers: upload.GetHeaders(), ExpiresAt: protoTimestamp(upload.GetExpiresAt()),
		}
		out.Next = "Send the file's exact bytes to upload.url with upload.method and every upload.headers entry before upload.expires_at " +
			"(curl -X PUT --data-binary @<file> -H '<name>: <value>' ... '<url>'), then call " + toolFoundryCompleteUpload + " with the document's id."
	}
	return out, nil
}

type CreateDocumentSetPayload struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type CreateDocumentSetOperation struct {
	payload CreateDocumentSetPayload
	req     *foundryv1.CreateFoundryOntologyDocumentSetRequest
}

func (o CreateDocumentSetOperation) CanonicalPayload() []byte { return mustCanonical(o.payload) }
func (o CreateDocumentSetOperation) Execute(ctx context.Context, s *Service, _ *Identity, _ string) (any, error) {
	response, err := s.Actions.CreateFoundryOntologyDocumentSet(ctx, o.req)
	if err != nil {
		return nil, err
	}
	return FoundryDocumentSet(response.GetSet()), nil
}

// UpdateDocumentSetPayload's fields are pointers: an absent field is left as it is, and an empty
// description clears it.
type UpdateDocumentSetPayload struct {
	SetID       string  `json:"set_id"`
	Name        *string `json:"name,omitempty"`
	Description *string `json:"description,omitempty"`
}

type UpdateDocumentSetOperation struct {
	payload UpdateDocumentSetPayload
	req     *foundryv1.UpdateFoundryOntologyDocumentSetRequest
}

func (o UpdateDocumentSetOperation) CanonicalPayload() []byte { return mustCanonical(o.payload) }
func (o UpdateDocumentSetOperation) Execute(ctx context.Context, s *Service, _ *Identity, _ string) (any, error) {
	response, err := s.Actions.UpdateFoundryOntologyDocumentSet(ctx, o.req)
	if err != nil {
		return nil, err
	}
	return FoundryDocumentSet(response.GetSet()), nil
}

type MoveDocumentPayload struct {
	DocumentID string `json:"document_id"`
	SetID      string `json:"set_id"`
}

type MoveDocumentOperation struct {
	payload MoveDocumentPayload
	req     *foundryv1.MoveFoundryOntologyDocumentRequest
	// workspaceID scopes the move to the ontologies the caller may write (Identity.WithScope).
	workspaceID string
}

func (o MoveDocumentOperation) CanonicalPayload() []byte { return mustCanonical(o.payload) }
func (o MoveDocumentOperation) Execute(ctx context.Context, s *Service, identity *Identity, _ string) (any, error) {
	response, err := s.Actions.MoveFoundryOntologyDocument(identity.WithScope(ctx, o.workspaceID, true), o.req)
	if err != nil {
		return nil, err
	}
	return FoundryDocumentReadsOutput{Document: FoundryDocument(response.GetDocument()), Reads: FoundryDocumentReads(response.GetReads())}, nil
}

type ReviewResolvePayload struct {
	EntityKey string `json:"entity_key,omitempty"`
	NotInData bool   `json:"not_in_data,omitempty"`
}

// PropValuePayload holds one value; integer is a string so every digit of an int64 is kept.
type PropValuePayload struct {
	Null    bool     `json:"null,omitempty"`
	Text    *string  `json:"text,omitempty"`
	Integer *string  `json:"integer,omitempty"`
	Number  *float64 `json:"number,omitempty"`
	Boolean *bool    `json:"boolean,omitempty"`
}

type ReviewDecisionPayload struct {
	Resolve *ReviewResolvePayload `json:"resolve,omitempty"`
	Prop    *PropValuePayload     `json:"prop,omitempty"`
	// Release approves the statement a review holds back, Reject says it is wrong: each names
	// the statement read by its hash (helix_foundry_list_reviews' statement_hash).
	Release *StatementPayload `json:"release,omitempty"`
	Reject  *StatementPayload `json:"reject,omitempty"`
}

type StatementPayload struct {
	StatementHash string `json:"statement_hash"`
}

type SettleReviewPayload struct {
	ReviewID string                `json:"review_id"`
	Decision ReviewDecisionPayload `json:"decision"`
}

type SettleReviewOperation struct {
	payload SettleReviewPayload
	Req     *foundryv1.SettleFoundryReviewRequest
}

func (o SettleReviewOperation) CanonicalPayload() []byte { return mustCanonical(o.payload) }

// note says how far a resolve that chooses an entity reaches. It reads nothing: hosted's tests
// assert a settle's prepare makes no call.
func (o SettleReviewOperation) note(context.Context, *Service) string {
	if o.payload.Decision.Resolve == nil || o.payload.Decision.Resolve.EntityKey == "" {
		return ""
	}
	return resolveReachNote
}
func (o SettleReviewOperation) Execute(ctx context.Context, s *Service, _ *Identity, _ string) (any, error) {
	response, err := s.Actions.SettleFoundryReview(ctx, o.Req)
	if err != nil {
		return nil, err
	}
	return FoundryReviewDecision(response.GetDecision()), nil
}

type RemoveReviewDecisionPayload struct {
	DecisionID string `json:"decision_id"`
}

// RemoveReviewDecisionOperation removes a saved review decision. Its confirmation binds the
// decision's id alone: a choice changed under the same id since prepare is removed as it
// stands, and decision is what validating read at execute, just before the delete.
type RemoveReviewDecisionOperation struct {
	payload  RemoveReviewDecisionPayload
	req      *foundryv1.DeleteFoundryReviewDecisionRequest
	decision FoundryReviewDecisionOutput
}

// RemovedReviewDecisionOutput is remove_review_decision's result.
type RemovedReviewDecisionOutput struct {
	Removed    bool   `json:"removed"`
	DecisionID string `json:"decision_id"`
	// Effect is removalEffect: read before the delete, so a forecast of what the store does.
	Effect   string                      `json:"effect"`
	Decision FoundryReviewDecisionOutput `json:"decision"`
}

func (o RemoveReviewDecisionOperation) CanonicalPayload() []byte { return mustCanonical(o.payload) }
func (o RemoveReviewDecisionOperation) Execute(ctx context.Context, s *Service, _ *Identity, _ string) (any, error) {
	if _, err := s.Actions.DeleteFoundryReviewDecision(ctx, o.req); err != nil {
		return nil, err
	}
	return RemovedReviewDecisionOutput{Removed: true, DecisionID: o.payload.DecisionID, Effect: removalEffect(o.decision), Decision: o.decision}, nil
}

// What removing a decision does to the ontology's current load (removalEffect), as
// DeleteFoundryReviewDecision's store call decides it from the load's own copy.
const (
	// removalTakenBack: a release the load may have written, which it is sent a withdraw of.
	removalTakenBack = "taken_back"
	// removalValueWithdrawn: a value the load holds, sent to it no more.
	removalValueWithdrawn = "value_withdrawn"
	// removalKept: a resolve the load wrote or was made with, whose copy stays in its list.
	removalKept = "kept_until_next_load"
	// removalUnconfirmed: a resolve whose job failed before saying what it did.
	removalUnconfirmed = "unconfirmed"
	// removalListedAgain: a reject, whose claim people see again.
	removalListedAgain = "listed_again"
	// removalDropped: nothing of the decision is in the load.
	removalDropped = "dropped"
)

// removalEffect is what removing d does to the current load, from what the list said became
// of d there (its applied, absent while that load's list doesn't hold it). The store decides
// under the ontology's lock, after this read, so it is a forecast: a job that ended in between
// may have written what this calls dropped.
func removalEffect(d FoundryReviewDecisionOutput) string {
	status := ""
	if d.Applied != nil {
		status = d.Applied.Status
	}
	switch d.Kind {
	case "release":
		if d.Applied != nil && d.Applied.TakesBack {
			return removalTakenBack
		}
	case "prop":
		// Every load that holds the value stops being sent it; the current one only if it does.
		if d.Applied != nil {
			return removalValueWithdrawn
		}
	case "reject":
		return removalListedAgain
	case "resolve":
		switch {
		case d.Applied == nil, status == "pending", status == "refused":
			// Not in the load's list, or a copy that wrote nothing: the store drops it.
		case status == "unconfirmed":
			// The store drops this copy too, but its failed job may have linked the name.
			return removalUnconfirmed
		default:
			// Written, or read as the load was made: the copy stays, and every Extract of that
			// load goes on sending the name's link with the documents that write it.
			return removalKept
		}
	}
	return removalDropped
}
