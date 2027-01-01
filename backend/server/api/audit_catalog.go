package api

import (
	"errors"
	"fmt"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	directoryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/directory/v1"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

// auditDisposition is what the audit log does with a method's calls: an
// auditEntry records each that succeeds, an auditSkip none.
type auditDisposition interface{ auditDisposition() }

// auditDurability is when an entry's event is written.
type auditDurability uint8

const (
	// afterSuccess writes the event once the call has succeeded, on its
	// own: a crash between the change and the write loses it.
	afterSuccess auditDurability = iota + 1
	// inTx has the store stage the event inside the change's transaction
	// (audit.Pending.Stage), so the change and its event commit together.
	// The event is written again after success under the same id, which
	// sets the row's resource, ontology and details again (the store's
	// upsert). An inTx entry reads nothing from the response, so the row
	// committed with the change is the whole event even when that second
	// write fails.
	inTx
)

// auditEntry records a method's successful calls: one event each, of
// action on a resource of its type, whose values come from its paths.
type auditEntry struct {
	action     audit.Action
	durability auditDurability
	resource   audit.ResourceType
	// workspace is the event's workspace: the request's workspace_id unless
	// set (to a response field, or fromStore).
	workspace auditPath
	// id is the resource's id: a field, fromStore or theWorkspace.
	id auditPath
	// name is the resource's name: a field, readBefore, fromStore or none.
	name auditPath
	// ontology is the ontology the resource belongs to: the request's
	// ontology_id, where it has one, unless set. An ontology's own events
	// take their resource's id.
	ontology auditPath
	// keep are the values the event keeps (audit.Details.Fields, by dotted
	// path): scalars, enums, Timestamps and oneof cases, never a secret or
	// content (auditDenied).
	keep []auditPath
	// changed are top-level request fields the event names when the
	// request sets them (audit.Details.Changed), never their values.
	changed []string
	// count is a repeated field whose length the event keeps
	// (audit.Details.Count).
	count auditPath
	// only, when set, says which calls are recorded.
	only func(proto.Message) bool
	// onlyStaged is an inTx entry whose successful call may change nothing
	// (a second press of Send): one its store staged no event of has none.
	onlyStaged bool

	// Set by resolve.
	changedFields []protoreflect.FieldDescriptor
	fill          audit.Fill
}

// auditSkipReason is why a method's calls aren't recorded.
type auditSkipReason uint8

const (
	// skipRead changes nothing.
	skipRead auditSkipReason = iota + 1
	// skipReadLike changes nothing, though it isn't a GET: a test, preview,
	// detection or read query.
	skipReadLike
	// skipDraft drafts text for a person to use; its spend is in the usage
	// tables.
	skipDraft
	// skipPieceSend is an API source's send of pieces, recorded by its
	// batches.
	skipPieceSend
	// skipInternalDoor is a host's or relay's internal call, whose person's
	// decision is recorded on the public side.
	skipInternalDoor
	// skipPersonal is how a person keeps their own Founder threads (pins,
	// groups, settle marks, their auto-settle setting and an email they
	// closed unsent): it changes nothing of the workspace's and no one else
	// sees it.
	skipPersonal
	// skipWorkspaceGone deletes the workspace whose log would record it: a
	// deleted workspace's log is read by no one.
	skipWorkspaceGone
)

// auditSkip records nothing of a method's calls.
type auditSkip struct{ reason auditSkipReason }

func (auditEntry) auditDisposition() {}
func (auditSkip) auditDisposition()  {}

// auditCatalog is every method of FoundryService, FoundryEventsService and
// DirectoryService, by its full name, with what the audit log does with
// its calls. A method missing from it fails the tests.
var auditCatalog = buildAuditCatalog(auditRecorded, auditSkipped)

// documentUpload, documentDelete, documentMove, setCreate, setUpdate and
// setDelete are shared by the workspace's document methods and their
// ontology-scoped aliases.
var (
	documentUpload = auditEntry{action: audit.ActionDocumentUploadStarted, durability: afterSuccess, resource: audit.ResourceTypeDocument,
		id: rs("document.id"), name: rs("document.name"),
		keep: []auditPath{rs("document.set_id"), rs("document.media_type"), rs("document.size_bytes"), rs("existing")}}
	documentDelete = auditEntry{action: audit.ActionDocumentDeleted, durability: afterSuccess, resource: audit.ResourceTypeDocument,
		id: rq("id"), name: rs("document.name"), keep: []auditPath{rs("document.set_id")}}
	documentComplete = auditEntry{action: audit.ActionDocumentUploaded, durability: afterSuccess, resource: audit.ResourceTypeDocument,
		id: rq("id"), name: rs("document.name"),
		keep:  []auditPath{rs("document.set_id"), rs("document.media_type"), rs("document.size_bytes")},
		count: rs("reads")}
	documentMove = auditEntry{action: audit.ActionDocumentMoved, durability: afterSuccess, resource: audit.ResourceTypeDocument,
		id: rq("id"), name: rs("document.name"), keep: []auditPath{rq("set_id")}}
	setCreate = auditEntry{action: audit.ActionDocumentSetCreated, durability: afterSuccess, resource: audit.ResourceTypeDocumentSet,
		id: rs("set.id"), name: rs("set.name")}
	setUpdate = auditEntry{action: audit.ActionDocumentSetUpdated, durability: afterSuccess, resource: audit.ResourceTypeDocumentSet,
		id: rq("set_id"), name: rs("set.name"), changed: []string{"name", "description"}}
	setDelete = auditEntry{action: audit.ActionDocumentSetDeleted, durability: afterSuccess, resource: audit.ResourceTypeDocumentSet,
		id: rq("set_id"), name: readBefore}
)

// with is e keeping more.
func (e auditEntry) with(keep ...auditPath) auditEntry {
	e.keep = append(append([]auditPath(nil), e.keep...), keep...)
	return e
}

// auditRecorded are the methods whose calls are recorded.
var auditRecorded = map[string]auditEntry{
	// Billing.
	foundryv1.FoundryService_CreateFoundryProCheckout_FullMethodName: {action: audit.ActionPlanCheckoutStarted, durability: afterSuccess,
		resource: audit.ResourceTypeWorkspace, id: theWorkspace, keep: []auditPath{rq("tier"), rq("plan_code")}},
	foundryv1.FoundryService_CancelFoundryPro_FullMethodName: {action: audit.ActionPlanCancelled, durability: afterSuccess,
		resource: audit.ResourceTypeWorkspace, id: theWorkspace, keep: []auditPath{rs("plan.tier")}},
	foundryv1.FoundryService_ResumeFoundryPro_FullMethodName: {action: audit.ActionPlanResumed, durability: afterSuccess,
		resource: audit.ResourceTypeWorkspace, id: theWorkspace, keep: []auditPath{rs("plan.tier")}},

	// Connectors.
	foundryv1.FoundryService_CreateConnector_FullMethodName: {action: audit.ActionConnectorCreated, durability: inTx,
		resource: audit.ResourceTypeConnector, id: fromStore, name: fromStore, keep: []auditPath{rqCase("config.kind"), rq("sync_every_seconds")}},
	foundryv1.FoundryService_UpdateConnector_FullMethodName: {action: audit.ActionConnectorUpdated, durability: inTx,
		resource: audit.ResourceTypeConnector, id: rq("id"), name: rq("name"),
		keep: []auditPath{rqCase("config.kind"), rq("sync_every_seconds")}, changed: []string{"name", "config", "sync_every_seconds"}},
	foundryv1.FoundryService_DeleteConnector_FullMethodName: {action: audit.ActionConnectorDeleted, durability: inTx,
		resource: audit.ResourceTypeConnector, id: rq("id"), name: readBefore},
	foundryv1.FoundryService_SyncConnector_FullMethodName: {action: audit.ActionConnectorSyncStarted, durability: afterSuccess,
		resource: audit.ResourceTypeConnector, id: rq("id"), name: readBefore, keep: []auditPath{rq("full"), rs("sync.id")}},
	foundryv1.FoundryService_CancelConnectorSync_FullMethodName: {action: audit.ActionConnectorSyncCancelled, durability: afterSuccess,
		resource: audit.ResourceTypeConnector, id: rs("sync.connector_id"), keep: []auditPath{rq("id")}},
	foundryv1.FoundryService_StartConnectorSignIn_FullMethodName: {action: audit.ActionConnectorSignInStarted, durability: afterSuccess,
		resource: audit.ResourceTypeConnectorSignIn, id: rs("sign_in.id"), name: rq("name"), keep: []auditPath{rq("kind"), rq("connector_id")}},
	foundryv1.FoundryService_AuthorizeConnectorSignIn_FullMethodName: {action: audit.ActionConnectorSignInAuthorized, durability: afterSuccess,
		resource: audit.ResourceTypeConnectorSignIn, id: rq("id")},
	foundryv1.FoundryService_FinishConnectorSignIn_FullMethodName: {action: audit.ActionConnectorSignInFinished, durability: inTx,
		resource: audit.ResourceTypeConnectorSignIn, id: rq("id"), keep: []auditPath{rq("sync_every_seconds")}},
	foundryv1.FoundryService_CreateFoundryEventSourceToken_FullMethodName: {action: audit.ActionEventSourceTokenCreated, durability: inTx,
		resource: audit.ResourceTypeEventSourceToken, id: fromStore, keep: []auditPath{rq("connector_id")}},
	foundryv1.FoundryService_RevokeFoundryEventSourceToken_FullMethodName: {action: audit.ActionEventSourceTokenRevoked, durability: inTx,
		resource: audit.ResourceTypeEventSourceToken, id: rq("id"), keep: []auditPath{rq("connector_id")}},
	foundryv1.FoundryService_PutFoundryDataLayout_FullMethodName: {action: audit.ActionDataLayoutUpdated, durability: afterSuccess,
		resource: audit.ResourceTypeDataLayout, id: theWorkspace, keep: []auditPath{rs("revision")}},

	// Documents.
	foundryv1.FoundryService_CreateFoundryDocument_FullMethodName: documentUpload,
	foundryv1.FoundryService_UpdateFoundryDocument_FullMethodName: {action: audit.ActionDocumentRenamed, durability: afterSuccess,
		resource: audit.ResourceTypeDocument, id: rq("id"), name: rs("document.name"), changed: []string{"name"}},
	foundryv1.FoundryService_DeleteFoundryDocument_FullMethodName:         documentDelete,
	foundryv1.FoundryService_CompleteFoundryDocumentUpload_FullMethodName: documentComplete,
	foundryv1.FoundryService_MoveFoundryDocument_FullMethodName:           documentMove,
	foundryv1.FoundryService_StartFoundryDeepRead_FullMethodName: {action: audit.ActionDocumentDeepReadStarted, durability: afterSuccess,
		resource: audit.ResourceTypeDocument, id: rq("id"), name: rs("document.name"), keep: []auditPath{rs("document.set_id")}},
	foundryv1.FoundryService_CreateFoundryDocumentSet_FullMethodName:              setCreate,
	foundryv1.FoundryService_UpdateFoundryDocumentSet_FullMethodName:              setUpdate,
	foundryv1.FoundryService_DeleteFoundryDocumentSet_FullMethodName:              setDelete,
	foundryv1.FoundryService_CreateFoundryOntologyDocument_FullMethodName:         documentUpload.with(rs("routed")),
	foundryv1.FoundryService_DeleteFoundryOntologyDocument_FullMethodName:         documentDelete,
	foundryv1.FoundryService_CompleteFoundryOntologyDocumentUpload_FullMethodName: documentComplete.with(rq("workflow_run_id")),
	foundryv1.FoundryService_MoveFoundryOntologyDocument_FullMethodName:           documentMove,
	foundryv1.FoundryService_CreateFoundryOntologyDocumentSet_FullMethodName:      setCreate,
	foundryv1.FoundryService_UpdateFoundryOntologyDocumentSet_FullMethodName:      setUpdate,
	foundryv1.FoundryService_DeleteFoundryOntologyDocumentSet_FullMethodName:      setDelete,

	// Ontologies, their versions and generations.
	foundryv1.FoundryService_CreateFoundryOntology_FullMethodName: {action: audit.ActionOntologyCreated, durability: afterSuccess,
		resource: audit.ResourceTypeOntology, id: rs("ontology.id"), name: rs("ontology.name"),
		keep: []auditPath{rs("ontology.tenant_id"), rs("ontology.project_id")}},
	foundryv1.FoundryService_DeleteFoundryOntology_FullMethodName: {action: audit.ActionOntologyDeleted, durability: afterSuccess,
		resource: audit.ResourceTypeOntology, id: rq("ontology_id"), name: rs("ontology.name")},
	foundryv1.FoundryService_UpdateFoundryOntology_FullMethodName: {action: audit.ActionOntologyUpdated, durability: afterSuccess,
		resource: audit.ResourceTypeOntology, id: rq("ontology_id"), name: rs("ontology.name"),
		keep: []auditPath{rq("auto_refresh")}, changed: []string{"auto_refresh"}},
	foundryv1.FoundryService_CreateOntologyVersion_FullMethodName: {action: audit.ActionOntologyVersionCreated, durability: afterSuccess,
		resource: audit.ResourceTypeOntologyVersion, id: rs("version.id"), keep: []auditPath{rs("version.version"), rs("version.format")}},
	foundryv1.FoundryService_SetCurrentOntologyVersion_FullMethodName: {action: audit.ActionOntologyVersionMadeCurrent, durability: afterSuccess,
		resource: audit.ResourceTypeOntologyVersion, id: rq("version_id"),
		keep: []auditPath{rs("version.version"), rq("expected_current_version_id")}},
	foundryv1.FoundryService_ReviseOntologyVersion_FullMethodName: {action: audit.ActionOntologyRevisionStarted, durability: afterSuccess,
		resource: audit.ResourceTypeOntologyGeneration, id: rs("generation.id"), keep: []auditPath{rq("version_id"), rq("dry_run")},
		count: rq("edits")},
	foundryv1.FoundryService_GenerateOntology_FullMethodName: {action: audit.ActionOntologyGenerationStarted, durability: afterSuccess,
		resource: audit.ResourceTypeOntologyGeneration, id: rs("generation.id"), name: rs("generation.title"),
		keep: []auditPath{rq("no_connectors"), rq("load_when_ready"), rq("sample"), rq("continue_generation_id")}},
	foundryv1.FoundryService_AnswerOntologyGeneration_FullMethodName: {action: audit.ActionOntologyGenerationAnswered, durability: afterSuccess,
		resource: audit.ResourceTypeOntologyGeneration, id: rq("id"), name: rs("generation.title"),
		keep: []auditPath{rq("use_defaults"), rq("round")}, count: rq("answers")},
	foundryv1.FoundryService_CancelOntologyGeneration_FullMethodName: {action: audit.ActionOntologyGenerationCancelled, durability: afterSuccess,
		resource: audit.ResourceTypeOntologyGeneration, id: rq("id"), name: rs("generation.title")},
	foundryv1.FoundryService_ProposeOntologyPlan_FullMethodName: {action: audit.ActionOntologyGenerationStarted, durability: afterSuccess,
		resource: audit.ResourceTypeOntologyGeneration, id: rs("generation.id"), name: rs("generation.title"),
		keep: []auditPath{rq("no_connectors"), rq("load_when_done")}},
	foundryv1.FoundryService_ProposeOntologySubgraphs_FullMethodName: {action: audit.ActionOntologyGenerationStarted, durability: afterSuccess,
		resource: audit.ResourceTypeOntologyGeneration, id: rs("generation.id"), name: rs("generation.title"), keep: []auditPath{rq("version_id")}},
	foundryv1.FoundryService_CreateOntologyPlan_FullMethodName: {action: audit.ActionOntologyPlanCreated, durability: afterSuccess,
		resource: audit.ResourceTypeOntologyPlan, id: rs("plan.id"), count: rq("plan.entries")},
	foundryv1.FoundryService_UpdateOntologyPlan_FullMethodName: {action: audit.ActionOntologyPlanUpdated, durability: afterSuccess,
		resource: audit.ResourceTypeOntologyPlan, id: rq("plan_id"), keep: []auditPath{rq("revision")}, count: rq("plan.entries")},
	foundryv1.FoundryService_RunOntologyPlan_FullMethodName: {action: audit.ActionOntologyPlanRun, durability: afterSuccess,
		resource: audit.ResourceTypeOntologyPlan, id: rq("plan_id"), keep: []auditPath{rqCase("action"), rq("revision")}},
	foundryv1.FoundryService_VerifyOntologySubgraph_FullMethodName: {action: audit.ActionOntologySubgraphVerified, durability: afterSuccess,
		resource: audit.ResourceTypeOntologyVersion, id: rq("version_id"), keep: []auditPath{rq("name"), rq("digest")}},

	// Reviews.
	foundryv1.FoundryService_SettleFoundryReview_FullMethodName: {action: audit.ActionReviewSettled, durability: afterSuccess,
		resource: audit.ResourceTypeReview, id: rq("review_id"), keep: []auditPath{rqCase("decision.choice"), rq("drawn")}},
	foundryv1.FoundryService_BatchSettleFoundryReviews_FullMethodName: {action: audit.ActionReviewsSettled, durability: afterSuccess,
		resource: audit.ResourceTypeLoad, id: rq("load_id"), keep: []auditPath{rq("expect_open")}, count: rq("items")},
	foundryv1.FoundryService_DeleteFoundryReviewDecision_FullMethodName: {action: audit.ActionReviewDecisionDeleted, durability: afterSuccess,
		resource: audit.ResourceTypeReviewDecision, id: rq("id")},
	foundryv1.FoundryService_SettleFoundryReviewLabel_FullMethodName: {action: audit.ActionReviewLabelSaved, durability: afterSuccess,
		resource: audit.ResourceTypeReviewLabel, id: rs("label.id"), keep: []auditPath{rq("verdict"), rq("drawn"), rqCase("subject")}},
	foundryv1.FoundryService_DrawFoundryReviewSpotChecks_FullMethodName: {action: audit.ActionReviewSpotChecksDrawn, durability: afterSuccess,
		resource: audit.ResourceTypeLoad, id: rq("load_id"), count: rs("draws")},
	foundryv1.FoundryService_DismissFoundryHealFinding_FullMethodName: {action: audit.ActionHealFindingDismissed, durability: afterSuccess,
		resource: audit.ResourceTypeHealFinding, id: rq("fingerprint"), keep: []auditPath{rs("finding.kind")}},

	// Workflows.
	foundryv1.FoundryService_CreateFoundryWorkflow_FullMethodName: {action: audit.ActionWorkflowCreated, durability: afterSuccess,
		resource: audit.ResourceTypeWorkflow, id: rs("workflow.id"), name: rs("workflow.name")},
	foundryv1.FoundryService_DeleteFoundryWorkflow_FullMethodName: {action: audit.ActionWorkflowDeleted, durability: afterSuccess,
		resource: audit.ResourceTypeWorkflow, id: rq("id"), name: readBefore},
	foundryv1.FoundryService_StartFoundryWorkflowRun_FullMethodName: {action: audit.ActionWorkflowRunStarted, durability: afterSuccess,
		resource: audit.ResourceTypeWorkflowRun, id: rs("run.id"), keep: []auditPath{rq("workflow_id")}},
	foundryv1.FoundryService_FinishFoundryWorkflowRun_FullMethodName: {action: audit.ActionWorkflowRunFinished, durability: afterSuccess,
		resource: audit.ResourceTypeWorkflowRun, id: rq("id"), keep: []auditPath{rq("workflow_id"), rs("run.status")}},
	foundryv1.FoundryService_AssessFoundryWorkflowRun_FullMethodName: {action: audit.ActionWorkflowRunAssessed, durability: afterSuccess,
		resource: audit.ResourceTypeWorkflowRun, id: rq("id"), keep: []auditPath{rq("workflow_id")}},

	// Loads.
	foundryv1.FoundryService_CreateFoundryLoad_FullMethodName: {action: audit.ActionLoadStarted, durability: afterSuccess,
		resource: audit.ResourceTypeLoad, id: rs("load.id"), keep: []auditPath{rq("version_id"), rs("load.version")}},
	foundryv1.FoundryService_SetCurrentFoundryLoad_FullMethodName: {action: audit.ActionLoadMadeCurrent, durability: afterSuccess,
		resource: audit.ResourceTypeLoad, id: rq("id"), keep: []auditPath{rs("load.version")}},
	foundryv1.FoundryService_DeleteFoundryLoad_FullMethodName: {action: audit.ActionLoadDeleted, durability: afterSuccess,
		resource: audit.ResourceTypeLoad, id: rq("id"), keep: []auditPath{rs("load.version")}},
	foundryv1.FoundryService_CancelFoundryLoad_FullMethodName: {action: audit.ActionLoadCancelled, durability: afterSuccess,
		resource: audit.ResourceTypeLoad, id: rq("id"), keep: []auditPath{rs("load.version")}},
	foundryv1.FoundryService_RetryFoundryLoad_FullMethodName: {action: audit.ActionLoadRetried, durability: afterSuccess,
		resource: audit.ResourceTypeLoad, id: rq("id"), keep: []auditPath{rs("load.version")}},
	// The selection's size is kept, not its names.
	foundryv1.FoundryService_ReloadFoundryLoad_FullMethodName: {action: audit.ActionLoadReloaded, durability: afterSuccess,
		resource: audit.ResourceTypeLoad, id: rq("id"), keep: []auditPath{rq("version_id"), rs("load.version")}, count: rq("subgraphs")},
	foundryv1.FoundryService_StopFoundryLoadEnrichment_FullMethodName: {action: audit.ActionLoadEnrichmentStopped, durability: afterSuccess,
		resource: audit.ResourceTypeLoad, id: rq("id"), keep: []auditPath{rs("load.version")}},

	// Analyst.
	foundryv1.FoundryService_AskFoundryQuestion_FullMethodName: {action: audit.ActionQuestionAsked, durability: afterSuccess,
		resource: audit.ResourceTypeQuestion, id: rs("question.id"), keep: []auditPath{rq("load_id"), rq("thread_id"), rq("workflow_run_id")}},
	foundryv1.FoundryService_CancelFoundryQuestion_FullMethodName: {action: audit.ActionQuestionCancelled, durability: afterSuccess,
		resource: audit.ResourceTypeQuestion, id: rq("id")},
	foundryv1.FoundryService_RateFoundryQuestion_FullMethodName: {action: audit.ActionQuestionRated, durability: afterSuccess,
		resource: audit.ResourceTypeQuestion, id: rq("id"), keep: []auditPath{rq("rating")}},

	// Founder.
	foundryv1.FoundryService_SendFoundryAgentMessage_FullMethodName: {action: audit.ActionFounderMessageSent, durability: afterSuccess,
		resource: audit.ResourceTypeAgentThread, id: rs("turn.thread_id"), keep: []auditPath{rs("turn.id"), rq("surface"), rq("read_only")}},
	foundryv1.FoundryService_DeleteFoundryAgentThread_FullMethodName: {action: audit.ActionFounderThreadDeleted, durability: afterSuccess,
		resource: audit.ResourceTypeAgentThread, id: rq("id")},
	foundryv1.FoundryService_CancelFoundryAgentTurn_FullMethodName: {action: audit.ActionFounderTurnCancelled, durability: afterSuccess,
		resource: audit.ResourceTypeAgentTurn, id: rq("id"), keep: []auditPath{rs("turn.thread_id")}},
	foundryv1.FoundryService_EditFoundryAgentTurn_FullMethodName: {action: audit.ActionFounderTurnEdited, durability: afterSuccess,
		resource: audit.ResourceTypeAgentTurn, id: rq("id"), keep: []auditPath{rs("turn.thread_id")}},
	foundryv1.FoundryService_ExecuteFoundryAgentAction_FullMethodName: {action: audit.ActionFounderActionExecuted, durability: afterSuccess,
		resource: audit.ResourceTypeAgentAction, id: rq("id"),
		keep: []auditPath{rs("action.operation"), rs("action.status"), rs("action.thread_id")}},
	foundryv1.FoundryService_RefreshFoundryAgentAction_FullMethodName: {action: audit.ActionFounderActionRefreshed, durability: afterSuccess,
		resource: audit.ResourceTypeAgentAction, id: rq("id"), keep: []auditPath{rs("action.operation")}},
	foundryv1.FoundryService_DismissFoundryAgentAction_FullMethodName: {action: audit.ActionFounderActionDismissed, durability: afterSuccess,
		resource: audit.ResourceTypeAgentAction, id: rq("id"), keep: []auditPath{rs("action.operation")}},
	foundryv1.FoundryService_UpdateFoundryAgentRuntime_FullMethodName: {action: audit.ActionFounderRuntimeUpdated, durability: afterSuccess,
		resource: audit.ResourceTypeWorkspace, id: theWorkspace, keep: []auditPath{rq("runtime"), rq("confirm_codex")}},
	foundryv1.FoundryService_CreateFoundryAgentHostPairing_FullMethodName: {action: audit.ActionAgentHostPairingCreated, durability: inTx,
		resource: audit.ResourceTypeWorkspace, id: theWorkspace},
	foundryv1.FoundryService_RevokeFoundryAgentHost_FullMethodName: {action: audit.ActionAgentHostRevoked, durability: inTx,
		resource: audit.ResourceTypeAgentHost, id: rq("id"), name: fromStore},

	// Dashboards.
	foundryv1.FoundryService_CreateFoundryDashboard_FullMethodName: {action: audit.ActionDashboardCreated, durability: afterSuccess,
		resource: audit.ResourceTypeDashboard, id: rs("dashboard.id"), name: rs("dashboard.name")},
	foundryv1.FoundryService_UpdateFoundryDashboard_FullMethodName: {action: audit.ActionDashboardUpdated, durability: afterSuccess,
		resource: audit.ResourceTypeDashboard, id: rq("id"), name: rs("dashboard.name"), keep: []auditPath{rs("dashboard.revision")},
		changed: []string{"name", "description", "spec_json"}},
	foundryv1.FoundryService_DeleteFoundryDashboard_FullMethodName: {action: audit.ActionDashboardDeleted, durability: afterSuccess,
		resource: audit.ResourceTypeDashboard, id: rq("id"), name: readBefore},
	foundryv1.FoundryService_PinFoundryDashboard_FullMethodName: {action: audit.ActionDashboardPinned, durability: afterSuccess,
		resource: audit.ResourceTypeDashboard, id: rq("id"), name: rs("dashboard.name"), keep: []auditPath{rq("pinned")}},
	foundryv1.FoundryService_AddFoundryDashboardQuestionVisual_FullMethodName: {action: audit.ActionDashboardVisualAdded, durability: afterSuccess,
		resource: audit.ResourceTypeDashboard, id: rq("id"), name: rs("dashboard.name"), keep: []auditPath{rq("question_id"), rq("pin_load")}},
	foundryv1.FoundryService_PublishFoundryDashboard_FullMethodName: {action: audit.ActionDashboardPublished, durability: inTx,
		resource: audit.ResourceTypeDashboard, id: rq("id"), name: readBefore, keep: []auditPath{rq("expiry")}},
	foundryv1.FoundryService_UnpublishFoundryDashboard_FullMethodName: {action: audit.ActionDashboardUnpublished, durability: inTx,
		resource: audit.ResourceTypeDashboard, id: rq("id"), name: readBefore},
	foundryv1.FoundryService_UpdateFoundryDashboardSettings_FullMethodName: {action: audit.ActionPublicLinksUpdated, durability: inTx,
		resource: audit.ResourceTypeWorkspace, id: theWorkspace, keep: []auditPath{rq("public_links")}},

	// Automations.
	foundryv1.FoundryService_CreateFoundryAutomation_FullMethodName: {action: audit.ActionAutomationCreated, durability: afterSuccess,
		resource: audit.ResourceTypeAutomation, id: rs("automation.id"), name: rs("automation.name"),
		keep: []auditPath{rs("automation.trigger_kind")}},
	foundryv1.FoundryService_UpdateFoundryAutomation_FullMethodName: {action: audit.ActionAutomationUpdated, durability: afterSuccess,
		resource: audit.ResourceTypeAutomation, id: rq("id"), name: rs("automation.name"), keep: []auditPath{rs("automation.spec_revision")},
		changed: []string{"name", "description", "spec_json"}},
	foundryv1.FoundryService_DeleteFoundryAutomation_FullMethodName: {action: audit.ActionAutomationDeleted, durability: afterSuccess,
		resource: audit.ResourceTypeAutomation, id: rq("id"), name: readBefore},
	foundryv1.FoundryService_ApproveFoundryAutomation_FullMethodName: {action: audit.ActionAutomationApproved, durability: afterSuccess,
		resource: audit.ResourceTypeAutomation, id: rq("id"), name: rs("automation.name"),
		keep: []auditPath{rs("automation.approved_spec_revision")}},
	foundryv1.FoundryService_PauseFoundryAutomation_FullMethodName: {action: audit.ActionAutomationPaused, durability: afterSuccess,
		resource: audit.ResourceTypeAutomation, id: rq("id"), name: rs("automation.name")},
	foundryv1.FoundryService_ResumeFoundryAutomation_FullMethodName: {action: audit.ActionAutomationResumed, durability: afterSuccess,
		resource: audit.ResourceTypeAutomation, id: rq("id"), name: rs("automation.name")},
	foundryv1.FoundryService_RunFoundryAutomation_FullMethodName: {action: audit.ActionAutomationRunStarted, durability: afterSuccess,
		resource: audit.ResourceTypeAutomation, id: rq("id"), name: readBefore, keep: []auditPath{rs("run.id")}},
	foundryv1.FoundryService_CancelFoundryAutomationRun_FullMethodName: {action: audit.ActionAutomationRunCancelled, durability: afterSuccess,
		resource: audit.ResourceTypeAutomation, id: rq("automation_id"), name: readBefore, keep: []auditPath{rq("id")}},

	// Settings.
	foundryv1.FoundryService_UpdateFoundryEnrichment_FullMethodName: {action: audit.ActionEnrichmentUpdated, durability: inTx,
		resource: audit.ResourceTypeWorkspace, id: theWorkspace,
		keep: []auditPath{rq("enabled"), rq("monthly_credit_cap"), rq("notice_version")}},
	foundryv1.FoundryService_UpdateFoundryAI_FullMethodName: {action: audit.ActionAISettingsUpdated, durability: inTx,
		resource: audit.ResourceTypeWorkspace, id: theWorkspace, keep: []auditPath{rqCase("choice"), rqCase("provider.kind")},
		changed: []string{"api_key", "models"}},
	foundryv1.FoundryService_UpdateFoundryAnswerSettings_FullMethodName: {action: audit.ActionAnswerSettingsUpdated, durability: afterSuccess,
		resource: audit.ResourceTypeWorkspace, id: theWorkspace,
		keep: []auditPath{rq("language"), rq("length"), rq("compact_widgets")}, changed: []string{"instruction"}},

	// Access.
	foundryv1.FoundryService_SetFoundryAccessGrants_FullMethodName: {action: audit.ActionAccessGrantsSet, durability: inTx,
		resource: audit.ResourceTypePrincipal, id: rq("principal.id"), keep: []auditPath{rq("principal.kind"), rq("workflows"), rq("sync_status"), rqCase("ontology_limit.limit")},
		count: rq("targets"), changed: []string{"subgraph_grants", "ontology_limit"}},
	foundryv1.FoundryService_SetFoundryMemberRestricted_FullMethodName: {action: audit.ActionMemberRestrictionSet, durability: inTx,
		resource: audit.ResourceTypeMember, id: rq("user_id"), keep: []auditPath{rq("restricted")}},
	foundryv1.FoundryService_CreateFoundryTeam_FullMethodName: {action: audit.ActionTeamCreated, durability: inTx,
		resource: audit.ResourceTypeTeam, id: fromStore, name: fromStore, count: rq("member_user_ids")},
	foundryv1.FoundryService_UpdateFoundryTeam_FullMethodName: {action: audit.ActionTeamUpdated, durability: inTx,
		resource: audit.ResourceTypeTeam, id: rq("team_id"), name: rq("name"), count: rq("member_user_ids"),
		changed: []string{"name", "member_user_ids"}},
	foundryv1.FoundryService_DeleteFoundryTeam_FullMethodName: {action: audit.ActionTeamDeleted, durability: inTx,
		resource: audit.ResourceTypeTeam, id: rq("team_id"), name: readBefore},
	foundryv1.FoundryService_SetFoundryRolePermissions_FullMethodName: {action: audit.ActionRolePermissionsSet, durability: afterSuccess,
		resource: audit.ResourceTypeWorkspace, id: theWorkspace, count: rq("permissions")},

	// Slack and its relay.
	foundryv1.FoundryService_StartFoundrySlackInstall_FullMethodName: {action: audit.ActionSlackInstallStarted, durability: afterSuccess,
		resource: audit.ResourceTypeSlackInstall, id: theWorkspace},
	foundryv1.FoundryService_FinishFoundrySlackInstall_FullMethodName: {action: audit.ActionSlackInstalled, durability: inTx,
		resource: audit.ResourceTypeSlackInstall, workspace: fromStore, id: theWorkspace},
	foundryv1.FoundryService_DisconnectFoundrySlack_FullMethodName: {action: audit.ActionSlackDisconnected, durability: inTx,
		resource: audit.ResourceTypeSlackInstall, id: theWorkspace},
	foundryv1.FoundryService_UpdateFoundrySlack_FullMethodName: {action: audit.ActionSlackSettingsUpdated, durability: inTx,
		resource: audit.ResourceTypeSlackInstall, id: theWorkspace, keep: []auditPath{rq("identity_mode"), rq("bot_scope")}},
	foundryv1.FoundryService_CreateFoundrySlackLink_FullMethodName: {action: audit.ActionSlackLinkCreated, durability: inTx,
		resource: audit.ResourceTypeSlackLink, id: fromStore},
	foundryv1.FoundryService_DeleteFoundrySlackLink_FullMethodName: {action: audit.ActionSlackLinkDeleted, durability: inTx,
		resource: audit.ResourceTypeSlackLink, id: rq("slack_user_id")},
	foundryv1.FoundryService_SetFoundrySlackAccess_FullMethodName: {action: audit.ActionSlackAccessSet, durability: inTx,
		resource: audit.ResourceTypeSlackLink, id: rq("slack_user_id"), keep: []auditPath{rq("access")}},
	foundryv1.FoundryService_StartFoundrySlackUserSearch_FullMethodName: {action: audit.ActionSlackUserSearchStarted, durability: afterSuccess,
		resource: audit.ResourceTypeSlackInstall, id: theWorkspace},
	// A person's own Slack user token, which Founder searches their Slack
	// with: kept and deleted with their event, which names their Slack user.
	foundryv1.FoundryService_FinishFoundrySlackUserSearch_FullMethodName: {action: audit.ActionSlackUserSearchConnected, durability: inTx,
		resource: audit.ResourceTypeSlackLink, id: fromStore},
	foundryv1.FoundryService_DeleteFoundrySlackUserSearch_FullMethodName: {action: audit.ActionSlackUserSearchDisconnected, durability: inTx,
		resource: audit.ResourceTypeSlackLink, id: fromStore},
	// A person's own Gmail sign-in, named by its row's id: never the address,
	// and no event says what Founder read with it.
	foundryv1.FoundryService_StartFoundryGmail_FullMethodName: {action: audit.ActionGmailConnectStarted, durability: afterSuccess,
		resource: audit.ResourceTypeWorkspace, id: theWorkspace},
	foundryv1.FoundryService_FinishFoundryGmail_FullMethodName: {action: audit.ActionGmailConnected, durability: inTx,
		resource: audit.ResourceTypeGmailAccount, id: fromStore},
	foundryv1.FoundryService_DeleteFoundryGmail_FullMethodName: {action: audit.ActionGmailDisconnected, durability: inTx,
		resource: audit.ResourceTypeGmailAccount, id: fromStore},
	// A person's press of Send, not that it went, and once an email: their
	// answers to Google's questions about it are of the same press.
	foundryv1.FoundryService_SendFoundryGmailDraft_FullMethodName: {action: audit.ActionGmailSendPressed, durability: inTx,
		resource: audit.ResourceTypeGmailAccount, id: fromStore, onlyStaged: true,
		only: func(m proto.Message) bool {
			r, ok := m.(*foundryv1.SendFoundryGmailDraftRequest)
			return ok && r.GetEmail() != nil
		}},
	foundryv1.FoundryService_StartFoundryRelayLink_FullMethodName: {action: audit.ActionRelayLinkStarted, durability: inTx,
		resource: audit.ResourceTypeRelay, id: theWorkspace},
	foundryv1.FoundryService_CompleteFoundryRelayLink_FullMethodName: {action: audit.ActionRelayLinked, durability: inTx,
		resource: audit.ResourceTypeRelay, id: theWorkspace},
	foundryv1.FoundryService_UpdateFoundryRelay_FullMethodName: {action: audit.ActionRelayUpdated, durability: inTx,
		resource: audit.ResourceTypeRelay, id: theWorkspace, keep: []auditPath{rq("slack_approvals")}},
	foundryv1.FoundryService_UnlinkFoundryRelay_FullMethodName: {action: audit.ActionRelayUnlinked, durability: inTx,
		resource: audit.ResourceTypeRelay, id: theWorkspace},
	foundryv1.FoundryService_AuthorizeFoundryRelayLink_FullMethodName: {action: audit.ActionRelayLinkAuthorized, durability: inTx,
		resource: audit.ResourceTypeRelayLink, id: theWorkspace, name: rq("name")},
	foundryv1.FoundryService_RevokeFoundryRelayLink_FullMethodName: {action: audit.ActionRelayLinkRevoked, durability: inTx,
		resource: audit.ResourceTypeRelayLink, id: rq("link_id")},

	// The audit log: an export is the one read recorded, once, at its first
	// page.
	foundryv1.FoundryService_ExportFoundryAuditEvents_FullMethodName: {action: audit.ActionAuditLogExported, durability: afterSuccess,
		resource: audit.ResourceTypeWorkspace, id: theWorkspace,
		keep: []auditPath{rq("area"), rq("action"), rq("actor_kind"), rq("source"), rq("resource_type"), rq("start_time"), rq("end_time")},
		only: func(m proto.Message) bool {
			r, ok := m.(*foundryv1.ListFoundryAuditEventsRequest)
			return ok && r.GetPageToken() == ""
		}},

	// A local or team install's directory.
	directoryv1.DirectoryService_CreateWorkspace_FullMethodName: {action: audit.ActionWorkspaceCreated, durability: afterSuccess,
		resource: audit.ResourceTypeWorkspace, workspace: rs("id"), id: theWorkspace, name: rs("display_name"), keep: []auditPath{rs("region")}},
	directoryv1.DirectoryService_CreateProject_FullMethodName: {action: audit.ActionProjectCreated, durability: afterSuccess,
		resource: audit.ResourceTypeProject, id: rs("id"), name: rs("display_name")},
	directoryv1.DirectoryService_CreateTenant_FullMethodName: {action: audit.ActionDatabaseCreated, durability: afterSuccess,
		resource: audit.ResourceTypeDatabase, workspace: rs("tenant.workspace_id"), id: rs("tenant.id"), name: rs("tenant.name"),
		keep: []auditPath{rs("tenant.project_id")}},
	directoryv1.DirectoryService_CreateServiceCredential_FullMethodName: {action: audit.ActionAgentKeyCreated, durability: inTx,
		resource: audit.ResourceTypeAgentKey, id: fromStore, name: rq("name"), keep: []auditPath{rq("expires_at")}, count: rq("grants")},
	directoryv1.DirectoryService_RevokeServiceCredential_FullMethodName: {action: audit.ActionAgentKeyRevoked, durability: inTx,
		resource: audit.ResourceTypeAgentKey, id: rq("id"), name: fromStore},
	directoryv1.DirectoryService_InviteWorkspaceMember_FullMethodName: {action: audit.ActionMemberInvited, durability: inTx,
		resource: audit.ResourceTypeInvitation, id: fromStore, name: fromStore, keep: []auditPath{rq("role")}},
	directoryv1.DirectoryService_RevokeWorkspaceInvitation_FullMethodName: {action: audit.ActionInvitationRevoked, durability: inTx,
		resource: audit.ResourceTypeInvitation, id: rq("invitation_id"), name: fromStore},
	directoryv1.DirectoryService_RemoveWorkspaceMember_FullMethodName: {action: audit.ActionMemberRemoved, durability: inTx,
		resource: audit.ResourceTypeMember, id: rq("user_id")},
	directoryv1.DirectoryService_UpdateMemberRole_FullMethodName: {action: audit.ActionMemberRoleChanged, durability: inTx,
		resource: audit.ResourceTypeMember, id: rq("user_id"), keep: []auditPath{rq("role")}},
}

// auditSkipped are the methods whose calls aren't recorded, by why.
var auditSkipped = map[auditSkipReason][]string{
	skipRead: {
		foundryv1.FoundryService_GetFoundryPlan_FullMethodName,
		foundryv1.FoundryService_ListFoundryPlans_FullMethodName,
		foundryv1.FoundryService_ListConnectorKinds_FullMethodName,
		foundryv1.FoundryService_ListConnectors_FullMethodName,
		foundryv1.FoundryService_GetConnector_FullMethodName,
		foundryv1.FoundryService_GetConnectorSync_FullMethodName,
		foundryv1.FoundryService_ListConnectorSyncs_FullMethodName,
		foundryv1.FoundryService_GetConnectorSignIn_FullMethodName,
		foundryv1.FoundryService_ListFoundryEventSourceTokens_FullMethodName,
		foundryv1.FoundryService_ListFoundryEventBatches_FullMethodName,
		foundryv1.FoundryService_ListFoundryEventPieces_FullMethodName,
		foundryv1.FoundryService_ListFoundryDocuments_FullMethodName,
		foundryv1.FoundryService_GetFoundryDocument_FullMethodName,
		foundryv1.FoundryService_GetFoundryDocumentContent_FullMethodName,
		foundryv1.FoundryService_GetFoundryDocumentBytes_FullMethodName,
		foundryv1.FoundryService_GetFoundryDeepReadQuote_FullMethodName,
		foundryv1.FoundryService_ListFoundryDocumentSets_FullMethodName,
		foundryv1.FoundryService_ListFoundryOntologyDocumentSets_FullMethodName,
		foundryv1.FoundryService_GetFoundryDataLayout_FullMethodName,
		foundryv1.FoundryService_ListFoundryOntologies_FullMethodName,
		foundryv1.FoundryService_GetFoundryOntology_FullMethodName,
		foundryv1.FoundryService_GetCurrentOntologyVersion_FullMethodName,
		foundryv1.FoundryService_ListOntologyVersions_FullMethodName,
		foundryv1.FoundryService_GetOntologyVersion_FullMethodName,
		foundryv1.FoundryService_GetOntologyGeneration_FullMethodName,
		foundryv1.FoundryService_ListOntologyGenerations_FullMethodName,
		foundryv1.FoundryService_GetOntologyPlan_FullMethodName,
		foundryv1.FoundryService_ListFoundryReviews_FullMethodName,
		foundryv1.FoundryService_ListFoundryReviewDecisions_FullMethodName,
		foundryv1.FoundryService_ListFoundryReviewLabels_FullMethodName,
		foundryv1.FoundryService_GetFoundryReviewSummary_FullMethodName,
		foundryv1.FoundryService_ListFoundryReviewCards_FullMethodName,
		foundryv1.FoundryService_ListFoundryReviewSpotChecks_FullMethodName,
		foundryv1.FoundryService_ListFoundryHealFindings_FullMethodName,
		foundryv1.FoundryService_ListFoundryWorkflows_FullMethodName,
		foundryv1.FoundryService_GetFoundryWorkflow_FullMethodName,
		foundryv1.FoundryService_GetFoundryWorkflowInsights_FullMethodName,
		foundryv1.FoundryService_ListFoundryWorkflowRuns_FullMethodName,
		foundryv1.FoundryService_GetFoundryWorkflowRun_FullMethodName,
		foundryv1.FoundryService_ListFoundryWorkflowRunAccesses_FullMethodName,
		foundryv1.FoundryService_ListFoundryOntologyDocuments_FullMethodName,
		foundryv1.FoundryService_GetFoundryOntologyDocument_FullMethodName,
		foundryv1.FoundryService_ListFoundryLoads_FullMethodName,
		foundryv1.FoundryService_GetFoundryLoad_FullMethodName,
		foundryv1.FoundryService_GetFoundryQuestion_FullMethodName,
		foundryv1.FoundryService_ListFoundryQuestions_FullMethodName,
		foundryv1.FoundryService_ListFoundryQuestionEvents_FullMethodName,
		foundryv1.FoundryService_ListFoundryAgentThreads_FullMethodName,
		foundryv1.FoundryService_GetFoundryAgentThread_FullMethodName,
		foundryv1.FoundryService_ListFoundryAgentTurnEvents_FullMethodName,
		foundryv1.FoundryService_GetFoundryAgentRuntime_FullMethodName,
		foundryv1.FoundryService_ListFoundryDashboards_FullMethodName,
		foundryv1.FoundryService_GetFoundryDashboard_FullMethodName,
		foundryv1.FoundryService_GetFoundryDashboardSettings_FullMethodName,
		foundryv1.FoundryService_ListFoundryAutomations_FullMethodName,
		foundryv1.FoundryService_GetFoundryAutomation_FullMethodName,
		foundryv1.FoundryService_ListFoundryAutomationRuns_FullMethodName,
		foundryv1.FoundryService_GetFoundryAutomationRun_FullMethodName,
		foundryv1.FoundryService_ListFoundryAutomationSuggestions_FullMethodName,
		foundryv1.FoundryService_GetFoundryUsage_FullMethodName,
		foundryv1.FoundryService_ListFoundryAuditEvents_FullMethodName,
		foundryv1.FoundryService_GetFoundryAnswerSettings_FullMethodName,
		foundryv1.FoundryService_GetFoundrySlackUserSearch_FullMethodName,
		foundryv1.FoundryService_GetFoundryGmail_FullMethodName,
		foundryv1.FoundryService_GetFoundryGmailDraft_FullMethodName,
		foundryv1.FoundryService_GetFoundryEnrichment_FullMethodName,
		foundryv1.FoundryService_GetFoundryAI_FullMethodName,
		foundryv1.FoundryService_ListFoundryOllamaModels_FullMethodName,
		foundryv1.FoundryService_ListFoundryAccess_FullMethodName,
		foundryv1.FoundryService_GetMyFoundryAccess_FullMethodName,
		foundryv1.FoundryService_GetFoundryRolePermissions_FullMethodName,
		foundryv1.FoundryService_ListFoundrySourceAudiences_FullMethodName,
		foundryv1.FoundryService_GetFoundrySlack_FullMethodName,
		foundryv1.FoundryService_ListFoundrySlackLinks_FullMethodName,
		foundryv1.FoundryService_GetFoundryRelay_FullMethodName,
		foundryv1.FoundryService_ListFoundryRelayLinks_FullMethodName,

		foundryv1.FoundryEventsService_ValidateFoundryEventSourceToken_FullMethodName,
		foundryv1.FoundryEventsService_GetSharedFoundryDashboard_FullMethodName,
		foundryv1.FoundryEventsService_ValidateFoundryRelayToken_FullMethodName,

		directoryv1.DirectoryService_Whoami_FullMethodName,
		directoryv1.DirectoryService_ListWorkspaces_FullMethodName,
		directoryv1.DirectoryService_GetWorkspace_FullMethodName,
		directoryv1.DirectoryService_ListProjects_FullMethodName,
		directoryv1.DirectoryService_ListTenants_FullMethodName,
		directoryv1.DirectoryService_ListServiceCredentials_FullMethodName,
		directoryv1.DirectoryService_ListWorkspaceMembers_FullMethodName,
		directoryv1.DirectoryService_ListWorkspaceInvitations_FullMethodName,
	},
	skipReadLike: {
		foundryv1.FoundryService_TestConnector_FullMethodName,
		foundryv1.FoundryService_ReadFoundryGraph_FullMethodName,
		foundryv1.FoundryService_PreviewFoundryDashboardTile_FullMethodName,
		foundryv1.FoundryService_DetectFoundryAIDefault_FullMethodName,
		foundryv1.FoundryService_PreviewFoundryAccessChange_FullMethodName,
		foundryv1.FoundryService_PreviewFoundrySlackLink_FullMethodName,
		directoryv1.DirectoryService_ExecuteDatabaseReadQuery_FullMethodName,
	},
	skipDraft: {
		foundryv1.FoundryService_ResearchFoundryCompany_FullMethodName,
		foundryv1.FoundryService_DraftFoundryGoal_FullMethodName,
		foundryv1.FoundryService_AdviseOntologyPlan_FullMethodName,
	},
	skipPieceSend: {
		foundryv1.FoundryEventsService_SendFoundryEvents_FullMethodName,
	},
	skipPersonal: {
		foundryv1.FoundryService_UpdateFoundryAgentThread_FullMethodName,
		foundryv1.FoundryService_CreateFoundryAgentThreadGroup_FullMethodName,
		foundryv1.FoundryService_UpdateFoundryAgentThreadGroup_FullMethodName,
		foundryv1.FoundryService_DeleteFoundryAgentThreadGroup_FullMethodName,
		foundryv1.FoundryService_SetFoundryAgentThreadSettings_FullMethodName,
		foundryv1.FoundryService_CloseFoundryGmailDraft_FullMethodName,
	},
	skipWorkspaceGone: {
		directoryv1.DirectoryService_DeleteWorkspace_FullMethodName,
	},
	skipInternalDoor: {
		foundryv1.FoundryEventsService_CallFoundryGateway_FullMethodName,
		foundryv1.FoundryEventsService_CreateFoundryReminder_FullMethodName,
		foundryv1.FoundryEventsService_StopFoundryReminders_FullMethodName,
		foundryv1.FoundryEventsService_ReceiveSlackRequest_FullMethodName,
		foundryv1.FoundryEventsService_RecordFoundrySlackFeedGaps_FullMethodName,
		foundryv1.FoundryEventsService_RedeemFoundryRelayCode_FullMethodName,
		foundryv1.FoundryEventsService_ClaimFoundryRelayDeliveries_FullMethodName,
		foundryv1.FoundryEventsService_CallSlackForRelay_FullMethodName,
		foundryv1.FoundryEventsService_StartFoundryRelaySlackInstall_FullMethodName,
		foundryv1.FoundryEventsService_RevokeFoundryRelayToken_FullMethodName,
	},
}

// buildAuditCatalog is recorded's entries, resolved, and skipped's
// methods. It panics on an entry that doesn't resolve, a method named
// twice, or one no service has: a mistake in the tables, which the first
// test or start shows.
func buildAuditCatalog(recorded map[string]auditEntry, skipped map[auditSkipReason][]string) map[string]auditDisposition {
	out := make(map[string]auditDisposition, len(recorded)+len(skipped))
	for method, e := range recorded {
		resolved, err := e.resolved(method)
		if err != nil {
			panic(fmt.Sprintf("api: audit catalog: %s: %v", method, err))
		}
		out[method] = resolved
	}
	for reason, methods := range skipped {
		for _, method := range methods {
			if _, err := methodDescriptor(method); err != nil {
				panic(fmt.Sprintf("api: audit catalog: %v", err))
			}
			if _, twice := out[method]; twice {
				panic(fmt.Sprintf("api: audit catalog: %s named twice", method))
			}
			out[method] = auditSkip{reason: reason}
		}
	}
	return out
}

// resolved is e with its defaults filled in, its paths bound to method's
// request and response, the store's fill, and its changed fields; an error
// for an entry that breaks the catalog's rules.
func (e auditEntry) resolved(method string) (auditEntry, error) {
	md, err := methodDescriptor(method)
	if err != nil {
		return e, err
	}
	in, out := md.Input(), md.Output()
	switch {
	case !e.action.Valid() || e.action.System() || e.action.Host():
		return e, fmt.Errorf("action %d is no API action", e.action)
	case !e.resource.Valid():
		return e, fmt.Errorf("resource type %d is none of the set", e.resource)
	case e.durability != afterSuccess && e.durability != inTx:
		return e, fmt.Errorf("durability %d", e.durability)
	}
	if e.workspace.kind == pathNone {
		e.workspace = rq("workspace_id")
	}
	if fd := in.Fields().ByName("ontology_id"); e.ontology.kind == pathNone && fd != nil && fd.Kind() == protoreflect.StringKind {
		e.ontology = rq("ontology_id")
	}
	if e.keep != nil {
		e.keep = append([]auditPath(nil), e.keep...)
	}
	allowed := func(what string, p auditPath, kinds ...auditPathKind) error {
		for _, k := range kinds {
			if p.kind == k {
				return nil
			}
		}
		return fmt.Errorf("its %s can't come from a path of kind %d", what, p.kind)
	}
	errs := []error{
		allowed("workspace", e.workspace, pathField, pathStage),
		allowed("resource id", e.id, pathField, pathStage, pathWorkspace),
		allowed("resource name", e.name, pathNone, pathField, pathBefore, pathStage),
		allowed("ontology", e.ontology, pathNone, pathField),
		allowed("count", e.count, pathNone, pathField),
		e.workspace.resolve(in, out, useString),
		e.id.resolve(in, out, useString),
		e.name.resolve(in, out, useString),
		e.ontology.resolve(in, out, useString),
		e.count.resolve(in, out, useCount),
	}
	if _, ok := auditNameBefore[e.resource]; e.name.kind == pathBefore && !ok {
		errs = append(errs, fmt.Errorf("no name of a %s is read before a call", e.resource.Key()))
	}
	for i := range e.keep {
		p := &e.keep[i]
		errs = append(errs, allowed("kept value", *p, pathField, pathCase), p.resolve(in, out, useKeep))
		if p.kind == pathField && p.leaf != nil && p.denied() && !auditKeepAllowed[method+" "+p.key()] {
			errs = append(errs, fmt.Errorf("it keeps %s, whose name is denied", p.key()))
		}
	}
	e.changedFields = nil
	for _, name := range e.changed {
		fd := in.Fields().ByName(protoreflect.Name(name))
		if fd == nil {
			errs = append(errs, fmt.Errorf("%s has no field %q to name as changed", in.FullName(), name))
			continue
		}
		e.changedFields = append(e.changedFields, fd)
	}
	paths := append([]auditPath{e.workspace, e.id, e.name, e.ontology, e.count}, e.keep...)
	for _, p := range paths {
		switch {
		case p.kind == pathStage && e.durability != inTx:
			errs = append(errs, errors.New("the store stages only an inTx entry's event"))
		case e.durability == inTx && (p.kind == pathField || p.kind == pathCase) && p.side == response:
			errs = append(errs, fmt.Errorf("an inTx entry reads the response's %s, which its staged row can't hold", p.dotted))
		}
	}
	e.fill = 0
	if e.workspace.kind == pathStage {
		// The resource of an event whose workspace is the store's and is its
		// workspace is the store's too.
		e.fill |= audit.FillWorkspace
		if e.id.kind == pathWorkspace {
			e.fill |= audit.FillID
		}
	}
	if e.id.kind == pathStage {
		e.fill |= audit.FillID
	}
	if e.name.kind == pathStage {
		e.fill |= audit.FillName
	}
	return e, errors.Join(errs...)
}

// event is e's event for a call a made with req, as far as the request
// says: what the response and the store add comes later.
func (e auditEntry) event(a audit.Actor, req protoreflect.Message) audit.Event {
	ev := audit.Event{Action: e.action, Actor: a, Resource: audit.Resource{Type: e.resource}}
	e.apply(&ev, request, req)
	return ev
}

// apply sets on ev what e's paths on side read from m, that side's
// message.
func (e auditEntry) apply(ev *audit.Event, side auditSide, m protoreflect.Message) {
	if v, ok := e.workspace.text(side, m); ok {
		ev.WorkspaceID = v
	}
	if e.id.kind == pathWorkspace {
		ev.Resource.ID = ev.WorkspaceID
	} else if v, ok := e.id.text(side, m); ok {
		ev.Resource.ID = v
	}
	if v, ok := e.name.text(side, m); ok {
		ev.Resource.Name = v
	}
	if v, ok := e.ontology.text(side, m); ok {
		ev.OntologyID = v
	}
	if e.resource == audit.ResourceTypeOntology {
		ev.OntologyID = ev.Resource.ID
	}
	for _, p := range e.keep {
		v, ok := p.text(side, m)
		if !ok {
			continue
		}
		if ev.Details.Fields == nil {
			ev.Details.Fields = map[string]string{}
		}
		ev.Details.Fields[p.dotted] = v
	}
	if n, ok := e.count.count(side, m); ok {
		ev.Details.Count = n
	}
	if side == request {
		for _, fd := range e.changedFields {
			if m.Has(fd) {
				ev.Details.Changed = append(ev.Details.Changed, string(fd.Name()))
			}
		}
	}
}
