package integration

import (
	"context"
	"regexp"
	"time"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/grpc"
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
	RetryFoundryLoad(context.Context, *foundryv1.RetryFoundryLoadRequest, ...grpc.CallOption) (*foundryv1.FoundryLoadResponse, error)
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
