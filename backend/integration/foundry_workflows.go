package integration

import (
	"context"
	"strconv"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/grpc"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
)

// Use cases (the backend's workflows, shown on an ontology's Usage page): an agent's task over
// one ontology. A run of one ties the agent's request, every read, question, send and upload it
// makes with the run's id (use_case_run_id), and its answer together, so the run shows what the
// ontology gave the agent.
const (
	toolFoundryCreateUseCase    = "helix_foundry_create_use_case"
	toolFoundryListUseCases     = "helix_foundry_list_use_cases"
	toolFoundryStartUseCaseRun  = "helix_foundry_start_use_case_run"
	toolFoundryFinishUseCaseRun = "helix_foundry_finish_use_case_run"
	toolFoundryGetUseCaseRun    = "helix_foundry_get_use_case_run"
)

// FoundryWorkflowBackendAPI is the backend's use case (workflow) RPCs.
type FoundryWorkflowBackendAPI interface {
	CreateFoundryWorkflow(context.Context, *foundryv1.CreateFoundryWorkflowRequest, ...grpc.CallOption) (*foundryv1.FoundryWorkflowResponse, error)
	ListFoundryWorkflows(context.Context, *foundryv1.ListFoundryWorkflowsRequest, ...grpc.CallOption) (*foundryv1.ListFoundryWorkflowsResponse, error)
	StartFoundryWorkflowRun(context.Context, *foundryv1.StartFoundryWorkflowRunRequest, ...grpc.CallOption) (*foundryv1.FoundryWorkflowRunResponse, error)
	FinishFoundryWorkflowRun(context.Context, *foundryv1.FinishFoundryWorkflowRunRequest, ...grpc.CallOption) (*foundryv1.FoundryWorkflowRunResponse, error)
	GetFoundryWorkflowRun(context.Context, *foundryv1.GetFoundryWorkflowRunRequest, ...grpc.CallOption) (*foundryv1.FoundryWorkflowRunResponse, error)
	ListFoundryWorkflowRunAccesses(context.Context, *foundryv1.ListFoundryWorkflowRunAccessesRequest, ...grpc.CallOption) (*foundryv1.ListFoundryWorkflowRunAccessesResponse, error)
}

type CreateFoundryWorkflowInput struct {
	OntologyInput
	Name        string `json:"name" jsonschema:"1 to 100 characters naming what the agent does, such as Support triage."`
	Description string `json:"description,omitempty" jsonschema:"What the agent does, at most 2,000 characters."`
	ClientToken string `json:"client_token,omitempty" jsonschema:"At most 64 characters; the same token returns the use case it made instead of making another."`
}

type ListFoundryWorkflowsInput struct {
	OntologyInput
	PageToken string `json:"page_token,omitempty" jsonschema:"Opaque continuation token from the previous call."`
}

type StartFoundryWorkflowRunInput struct {
	OntologyInput
	WorkflowID  string `json:"use_case_id" jsonschema:"The use case, as helix_foundry_create_use_case or helix_foundry_list_use_cases returned it."`
	Input       string `json:"input,omitempty" jsonschema:"The run's initial request, as the agent was given it, at most 64 KiB. Optional here: send it with helix_foundry_finish_use_case_run instead."`
	ClientToken string `json:"client_token,omitempty" jsonschema:"At most 64 characters; the same token returns the run it started instead of starting another."`
}

type FinishFoundryWorkflowRunInput struct {
	OntologyInput
	WorkflowID string `json:"use_case_id" jsonschema:"The run's use case."`
	RunID      string `json:"run_id" jsonschema:"The run, as helix_foundry_start_use_case_run returned it."`
	Input      string `json:"input,omitempty" jsonschema:"The run's initial request, at most 64 KiB: required unless the run was started with it."`
	Output     string `json:"output" jsonschema:"The agent's final answer, at most 256 KiB."`
}

type GetFoundryWorkflowRunInput struct {
	OntologyInput
	WorkflowID string `json:"use_case_id" jsonschema:"The run's use case."`
	RunID      string `json:"run_id" jsonschema:"The run."`
	AfterSeq   int32  `json:"after_seq,omitempty" jsonschema:"Return the calls it recorded after this seq; 0 from the first."`
}

type FoundryWorkflowOutput struct {
	ContentTrust string `json:"content_trust,omitempty"`
	ID           string `json:"id"`
	OntologyID   string `json:"ontology_id"`
	Name         string `json:"name"`
	Description  string `json:"description"`
	Runs         int64  `json:"runs"`
	FinishedRuns int64  `json:"finished_runs"`
	CreatedAt    string `json:"created_at"`
	LastRunAt    string `json:"last_run_at,omitempty"`
	// Origin is who made it: a person, or Foundry for a workflow (the
	// backend's origin automation, said as agents read it).
	Origin     string                           `json:"origin" jsonschema:"person (an owner or admin made it), or workflow: Foundry made it to record the runs of a workflow (its workflow field) that use this ontology, and only Foundry starts and finishes its runs."`
	Automation *FoundryWorkflowAutomationOutput `json:"workflow,omitempty" jsonschema:"The agent (workflow) whose runs it records, for a use case of origin workflow."`
}

// FoundryWorkflowAutomationOutput is the workflow (the backend's automation) a
// use case Foundry made records the runs of.
type FoundryWorkflowAutomationOutput struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Deleted says the workflow was deleted: the use case keeps its runs as history.
	Deleted bool `json:"deleted"`
}

type ListFoundryWorkflowsOutput struct {
	ContentTrust  string                  `json:"content_trust"`
	Workflows     []FoundryWorkflowOutput `json:"use_cases"`
	NextPageToken string                  `json:"next_page_token,omitempty"`
}

type FoundryWorkflowRunOutput struct {
	ContentTrust string `json:"content_trust"`
	ID           string `json:"id"`
	WorkflowID   string `json:"use_case_id"`
	// Status is open (it records calls made with its id) or finished.
	Status     string                              `json:"status"`
	Input      string                              `json:"input,omitempty"`
	Output     string                              `json:"output,omitempty"`
	StartedAt  string                              `json:"started_at"`
	FinishedAt string                              `json:"finished_at,omitempty"`
	Counts     *foundryv1.FoundryWorkflowRunCounts `json:"counts"`
	Assessment *FoundryWorkflowAssessmentOutput    `json:"assessment,omitempty" jsonschema:"Its assessment, once it finished: how much what it read made its answer. A run that made no call to the ontology has none: it isn't assessed."`
	// AutomationRunID is the workflow's (the backend's automation's) run it records, for a run
	// Foundry started: never a use_case_run_id, so it is named apart from one.
	AutomationRunID string `json:"from_workflow_run_id,omitempty" jsonschema:"For a run Foundry started: the workflow run it records (helix_foundry_get_workflow_run's run_id; its use case's workflow names the workflow). Not a use_case_run_id: this run's own id is id."`
	Next            string `json:"next,omitempty"`
}

// FoundryWorkflowAssessmentOutput is a run's assessment by the ontology agent.
type FoundryWorkflowAssessmentOutput struct {
	// Status is queued, running, done, failed or skipped (the workspace's AI
	// used up, or a run queued before ones without a call went unassessed).
	Status  string `json:"status"`
	Verdict string `json:"verdict,omitempty" jsonschema:"Once done: essential, helpful, marginal, unused or misleading."`
	// See FoundryVersionOutput.Definition: the description keeps the schema an object.
	Assessment any     `json:"assessment,omitempty" jsonschema:"Untrusted, once done: the summary, the answer's claims (supported, unsupported or contradicted, with the calls' seqs that bear on them), the gaps the ontology had for the request, and suggested changes."`
	LeftOut    []int32 `json:"left_out,omitempty" jsonschema:"The calls whose results were left out to fit the model."`
	Error      string  `json:"error,omitempty"`
	USDMicros  *int64  `json:"usd_micros,omitempty"`
}

type FoundryWorkflowAccessOutput struct {
	Seq int32  `json:"seq"`
	At  string `json:"at"`
	// Kind is read, question, send or upload.
	Kind          string   `json:"kind"`
	LoadID        string   `json:"load_id,omitempty"`
	Reads         any      `json:"reads,omitempty" jsonschema:"A read's reads, as sent."`
	Result        any      `json:"result,omitempty" jsonschema:"Untrusted: a read's result as it was returned, absent when the run left it out."`
	ResultOmitted bool     `json:"result_omitted,omitempty"`
	QuestionID    string   `json:"question_id,omitempty"`
	ConnectorID   string   `json:"connector_id,omitempty"`
	SendSeq       string   `json:"send_seq,omitempty"`
	PieceIDs      []string `json:"piece_ids,omitempty"`
	DocumentID    string   `json:"document_id,omitempty"`
	SetID         string   `json:"set_id,omitempty"`
}

type GetFoundryWorkflowRunOutput struct {
	Run      FoundryWorkflowRunOutput      `json:"run"`
	Accesses []FoundryWorkflowAccessOutput `json:"accesses"`
	// NextAfterSeq is after_seq for the next page; absent when none follows.
	NextAfterSeq int32 `json:"next_after_seq,omitempty"`
}

// addFoundryWorkflowTools registers the use case tools: creating one for a user who manages
// ontologies, and the rest for whoever reads ontologies, through their databases or source
// grants, an agent's key included.
func (s *Service) addFoundryWorkflowTools(server *mcp.Server, identity *Identity, reads bool) {
	no := false
	if !identity.ServiceKey && identity.HasPermission(PermissionWorkspaceOntologyManage) {
		addFoundryTool(s, server, identity, &mcp.Tool{Name: toolFoundryCreateUseCase,
			Description: "Create a use case of a Foundry ontology: an agent's task (such as answering support tickets) whose runs record what the agent read and wrote between its request and its answer. " +
				"Start a run with " + toolFoundryStartUseCaseRun + " each time the agent works on a request.",
			Annotations: &mcp.ToolAnnotations{IdempotentHint: true, DestructiveHint: &no, OpenWorldHint: &no},
		}, s.CreateFoundryWorkflow)
	}
	if !reads {
		return
	}
	addFoundryTool(s, server, identity, tool(toolFoundryListUseCases,
		"List a Foundry ontology's use cases, newest first, with how many runs each kept. A use case of origin workflow is Foundry's record of "+
			"the runs of one of its agents (workflows, as Foundry's agent tools name them) that use the ontology: only Foundry starts and finishes its runs."), s.ListFoundryWorkflows)
	// A host without API sources names no send tool.
	tracked := toolFoundryReadGraph + ", " + toolFoundryAsk + " and " + toolFoundryCompleteUpload
	if s.Events {
		tracked = toolFoundryReadGraph + ", " + toolFoundryAsk + ", " + toolFoundrySendPieces + " and " + toolFoundryCompleteUpload
	}
	addFoundryTool(s, server, identity, &mcp.Tool{Name: toolFoundryStartUseCaseRun,
		Description: "Start a run of a Foundry use case when the agent takes on a request. Pass the run's id as use_case_run_id to " + tracked +
			" while working on it: each records what it read or wrote under the run. " +
			"Finish it with " + toolFoundryFinishUseCaseRun + " and the agent's answer. A use case of origin workflow (one of Foundry's agents) takes none: Foundry runs those.",
		Annotations: &mcp.ToolAnnotations{IdempotentHint: true, DestructiveHint: &no, OpenWorldHint: &no},
	}, s.StartFoundryWorkflowRun)
	addFoundryTool(s, server, identity, &mcp.Tool{Name: toolFoundryFinishUseCaseRun,
		Description: "Finish a run of a Foundry use case with the agent's final answer, and its initial request if the run was started without it. A finished run records nothing more. Finishing again with the same answer is no error. " +
			"A run that made calls with its id is assessed for how much the ontology helped; one that made none isn't, and counts apart as not using the ontology.",
		Annotations: &mcp.ToolAnnotations{IdempotentHint: true, DestructiveHint: &no, OpenWorldHint: &no},
	}, s.FinishFoundryWorkflowRun)
	addFoundryTool(s, server, identity, tool(toolFoundryGetUseCaseRun,
		"Get a run of a Foundry use case with the calls it recorded, 100 at a time: each read with its result, question, send with its pieces' ids, and upload."), s.GetFoundryWorkflowRun)
}

func (s *Service) CreateFoundryWorkflow(
	ctx context.Context, identity *Identity, call *Call, input CreateFoundryWorkflowInput,
) (FoundryWorkflowOutput, int, error) {
	call.ResourceKind, call.ResourceID = "ontology", input.OntologyID
	if !ValidIDs([]string{input.WorkspaceID, input.OntologyID}) || input.Name == "" {
		return FoundryWorkflowOutput{}, 0, errCodeInvalidArguments
	}
	req := &foundryv1.CreateFoundryWorkflowRequest{
		WorkspaceId: input.WorkspaceID, OntologyId: input.OntologyID, Name: input.Name, Description: input.Description, ClientToken: input.ClientToken,
	}
	if err := s.AuthorizeFoundry(ctx, identity, req, foundryUserOnly, "CreateFoundryWorkflow"); err != nil {
		return FoundryWorkflowOutput{}, 0, err
	}
	response, err := s.Workflows.CreateFoundryWorkflow(ctx, req)
	if err != nil {
		return FoundryWorkflowOutput{}, 0, FoundryError(err)
	}
	out := FoundryWorkflow(response.GetWorkflow())
	out.ContentTrust = contentTrustUntrusted
	return out, 1, nil
}

func (s *Service) ListFoundryWorkflows(
	ctx context.Context, identity *Identity, call *Call, input ListFoundryWorkflowsInput,
) (ListFoundryWorkflowsOutput, int, error) {
	call.ResourceKind, call.ResourceID = "ontology", input.OntologyID
	if !ValidIDs([]string{input.WorkspaceID, input.OntologyID}) {
		return ListFoundryWorkflowsOutput{}, 0, errCodeInvalidArguments
	}
	req := &foundryv1.ListFoundryWorkflowsRequest{WorkspaceId: input.WorkspaceID, OntologyId: input.OntologyID, PageToken: input.PageToken}
	if err := s.AuthorizeFoundry(ctx, identity, req, QueryRead, "ListFoundryWorkflows"); err != nil {
		return ListFoundryWorkflowsOutput{}, 0, err
	}
	response, err := s.Workflows.ListFoundryWorkflows(ctx, req)
	if err != nil {
		return ListFoundryWorkflowsOutput{}, 0, FoundryError(err)
	}
	out := ListFoundryWorkflowsOutput{ContentTrust: contentTrustUntrusted, Workflows: []FoundryWorkflowOutput{}, NextPageToken: response.GetNextPageToken()}
	for _, w := range response.GetWorkflows() {
		out.Workflows = append(out.Workflows, FoundryWorkflow(w))
	}
	return out, len(out.Workflows), nil
}

func (s *Service) StartFoundryWorkflowRun(
	ctx context.Context, identity *Identity, call *Call, input StartFoundryWorkflowRunInput,
) (FoundryWorkflowRunOutput, int, error) {
	call.ResourceKind, call.ResourceID = "ontology", input.OntologyID
	if !ValidIDs([]string{input.WorkspaceID, input.OntologyID, input.WorkflowID}) {
		return FoundryWorkflowRunOutput{}, 0, errCodeInvalidArguments
	}
	req := &foundryv1.StartFoundryWorkflowRunRequest{
		WorkspaceId: input.WorkspaceID, OntologyId: input.OntologyID, WorkflowId: input.WorkflowID, Input: input.Input, ClientToken: input.ClientToken,
	}
	if err := s.AuthorizeFoundry(ctx, identity, req, QueryRead, "StartFoundryWorkflowRun"); err != nil {
		return FoundryWorkflowRunOutput{}, 0, err
	}
	response, err := s.Workflows.StartFoundryWorkflowRun(ctx, req)
	if err != nil {
		return FoundryWorkflowRunOutput{}, 0, FoundryError(err)
	}
	out := s.FoundryWorkflowRun(response.GetRun())
	out.Next = "Pass use_case_run_id " + out.ID + " to every Foundry call made for this request, then call " +
		toolFoundryFinishUseCaseRun + " with the answer."
	return out, 1, nil
}

func (s *Service) FinishFoundryWorkflowRun(
	ctx context.Context, identity *Identity, call *Call, input FinishFoundryWorkflowRunInput,
) (FoundryWorkflowRunOutput, int, error) {
	call.ResourceKind, call.ResourceID = "ontology", input.OntologyID
	if !ValidIDs([]string{input.WorkspaceID, input.OntologyID, input.WorkflowID, input.RunID}) || input.Output == "" {
		return FoundryWorkflowRunOutput{}, 0, errCodeInvalidArguments
	}
	req := &foundryv1.FinishFoundryWorkflowRunRequest{
		WorkspaceId: input.WorkspaceID, OntologyId: input.OntologyID, WorkflowId: input.WorkflowID, Id: input.RunID,
		Input: input.Input, Output: input.Output,
	}
	if err := s.AuthorizeFoundry(ctx, identity, req, QueryRead, "FinishFoundryWorkflowRun"); err != nil {
		return FoundryWorkflowRunOutput{}, 0, err
	}
	response, err := s.Workflows.FinishFoundryWorkflowRun(ctx, req)
	if err != nil {
		return FoundryWorkflowRunOutput{}, 0, FoundryError(err)
	}
	return s.FoundryWorkflowRun(response.GetRun()), 1, nil
}

func (s *Service) GetFoundryWorkflowRun(
	ctx context.Context, identity *Identity, call *Call, input GetFoundryWorkflowRunInput,
) (GetFoundryWorkflowRunOutput, int, error) {
	call.ResourceKind, call.ResourceID = "ontology", input.OntologyID
	if !ValidIDs([]string{input.WorkspaceID, input.OntologyID, input.WorkflowID, input.RunID}) || input.AfterSeq < 0 {
		return GetFoundryWorkflowRunOutput{}, 0, errCodeInvalidArguments
	}
	get := &foundryv1.GetFoundryWorkflowRunRequest{WorkspaceId: input.WorkspaceID, OntologyId: input.OntologyID, WorkflowId: input.WorkflowID, Id: input.RunID}
	list := &foundryv1.ListFoundryWorkflowRunAccessesRequest{
		WorkspaceId: input.WorkspaceID, OntologyId: input.OntologyID, WorkflowId: input.WorkflowID, Id: input.RunID, AfterSeq: input.AfterSeq,
	}
	if err := s.AuthorizeFoundry(ctx, identity, get, QueryRead, "GetFoundryWorkflowRun", "ListFoundryWorkflowRunAccesses"); err != nil {
		return GetFoundryWorkflowRunOutput{}, 0, err
	}
	run, err := s.Workflows.GetFoundryWorkflowRun(ctx, get)
	if err != nil {
		return GetFoundryWorkflowRunOutput{}, 0, FoundryError(err)
	}
	page, err := s.Workflows.ListFoundryWorkflowRunAccesses(ctx, list)
	if err != nil {
		return GetFoundryWorkflowRunOutput{}, 0, FoundryError(err)
	}
	out := GetFoundryWorkflowRunOutput{Run: s.FoundryWorkflowRun(run.GetRun()), Accesses: []FoundryWorkflowAccessOutput{}}
	for _, a := range page.GetAccesses() {
		out.Accesses = append(out.Accesses, FoundryWorkflowAccess(a))
	}
	if page.GetMore() && len(out.Accesses) > 0 {
		out.NextAfterSeq = out.Accesses[len(out.Accesses)-1].Seq
	}
	return out, len(out.Accesses), nil
}

// FoundryWorkflow is a use case as the tools return it, without its content trust, which a list
// says once.
func FoundryWorkflow(w *foundryv1.FoundryWorkflow) FoundryWorkflowOutput {
	out := FoundryWorkflowOutput{
		ID: w.GetId(), OntologyID: w.GetOntologyId(), Name: w.GetName(), Description: w.GetDescription(),
		Runs: w.GetRuns(), FinishedRuns: w.GetFinishedRuns(), CreatedAt: protoTimestamp(w.GetCreatedAt()), LastRunAt: protoTimestamp(w.GetLastRunAt()),
		Origin: "person",
	}
	if a := w.GetAutomation(); a != nil {
		out.Origin, out.Automation = "workflow", &FoundryWorkflowAutomationOutput{ID: a.GetAutomationId(), Name: a.GetName(), Deleted: a.GetDeleted()}
	}
	return out
}

// FoundryWorkflowRun is a run as the tools return it: its input and output are whoever sent
// them, so it is untrusted.
func (s *Service) FoundryWorkflowRun(r *foundryv1.FoundryWorkflowRun) FoundryWorkflowRunOutput {
	counts := r.GetCounts()
	if counts == nil {
		counts = &foundryv1.FoundryWorkflowRunCounts{}
	}
	return FoundryWorkflowRunOutput{
		ContentTrust: contentTrustUntrusted, ID: r.GetId(), WorkflowID: r.GetWorkflowId(), Status: r.GetStatus(),
		Input: r.GetInput(), Output: r.GetOutput(), StartedAt: protoTimestamp(r.GetStartedAt()), FinishedAt: protoTimestamp(r.GetFinishedAt()),
		Counts: counts, Assessment: s.FoundryWorkflowAssessment(r.GetAssessment()), AutomationRunID: r.GetAutomationRunId(),
	}
}

// FoundryWorkflowAssessment is a run's assessment as the tools return it; nil for none.
func (s *Service) FoundryWorkflowAssessment(a *foundryv1.FoundryWorkflowAssessment) *FoundryWorkflowAssessmentOutput {
	if a == nil {
		return nil
	}
	out := &FoundryWorkflowAssessmentOutput{Status: a.GetStatus(), Verdict: a.GetVerdict(), LeftOut: a.GetLeftOut(), Error: a.GetError(), USDMicros: s.cost(a.GetUsdMicros())}
	if a.GetAssessmentJson() != "" {
		out.Assessment = s.withoutUsage(UntrustedJSON(a.GetAssessmentJson()))
	}
	return out
}

// FoundryWorkflowAccess is one call a run recorded, named by its kind.
func FoundryWorkflowAccess(a *foundryv1.FoundryWorkflowAccess) FoundryWorkflowAccessOutput {
	out := FoundryWorkflowAccessOutput{Seq: a.GetSeq(), At: protoTimestamp(a.GetAt())}
	switch x := a.GetAccess().(type) {
	case *foundryv1.FoundryWorkflowAccess_Read:
		out.Kind, out.LoadID, out.ResultOmitted = "read", x.Read.GetLoadId(), x.Read.GetResultOmitted()
		out.Reads = UntrustedJSON(x.Read.GetReadsJson())
		if !out.ResultOmitted {
			out.Result = UntrustedJSON(x.Read.GetResultJson())
		}
	case *foundryv1.FoundryWorkflowAccess_Question:
		out.Kind, out.LoadID, out.QuestionID = "question", x.Question.GetLoadId(), x.Question.GetQuestionId()
	case *foundryv1.FoundryWorkflowAccess_Send:
		out.Kind, out.ConnectorID, out.PieceIDs = "send", x.Send.GetConnectorId(), x.Send.GetPieceIds()
		out.SendSeq = strconv.FormatInt(x.Send.GetSeq(), 10)
	case *foundryv1.FoundryWorkflowAccess_Upload:
		out.Kind, out.DocumentID, out.SetID = "upload", x.Upload.GetDocumentId(), x.Upload.GetSetId()
	}
	return out
}
