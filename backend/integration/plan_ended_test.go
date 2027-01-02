package integration

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
)

const planOver = "Your free trial of Foundry ended on 3 March. An owner or admin can add a card to start it again."

// endedBackend refuses a question because workspace-1's plan has ended.
type endedBackend struct{ *signInBackend }

func (endedBackend) AskFoundryQuestion(context.Context, *foundryv1.AskFoundryQuestionRequest, ...grpc.CallOption) (*foundryv1.FoundryQuestionResponse, error) {
	return nil, planEnded()
}

func planEnded() error {
	st, err := status.New(codes.FailedPrecondition, planOver).
		WithDetails(&errdetails.ErrorInfo{Reason: "FOUNDRY_PLAN_ENDED", Metadata: map[string]string{"workspace_id": "workspace-1"}})
	if err != nil {
		panic(err)
	}
	return st.Err()
}

// A refusal because the workspace has used its AI has a stable code of its
// own, which tells an agent that nothing was done and the same call may pass
// later; HTTP answers 412 with it.
func TestAIAllowanceUsedKeepsItsCode(t *testing.T) {
	const words = "This workspace has used its AI for this period."
	st, err := status.New(codes.FailedPrecondition, words).WithDetails(&errdetails.ErrorInfo{Reason: "FOUNDRY_AI_ALLOWANCE_USED"})
	require.NoError(t, err)
	code, message, ok := ToolErrorDetails(FoundryError(st.Err()))
	require.True(t, ok)
	assert.Equal(t, AIAllowanceUsed, code)
	assert.Equal(t, words, message)
	w := httptest.NewRecorder()
	WriteHTTPError(w, FoundryError(st.Err()), "request-1")
	assert.Equal(t, http.StatusPreconditionFailed, w.Code)
	assert.JSONEq(t, `{"error":{"code":"foundry_ai_allowance_used","message":"`+words+`","request_id":"request-1"}}`, w.Body.String())
}

// An agent refused because the workspace's plan ended reads one stable code,
// the backend's sentence and the page where an owner adds a card, however it
// is refused; a host with no site gives the sentence alone, and HTTP answers
// 412 with the code.
func TestPlanEndedKeepsItsCodeAndLinksThePlan(t *testing.T) {
	ask := map[string]any{"workspace_id": "workspace-1", "ontology_id": "ontology-1", "question": "Who renews next?", "client_token": "0123456789abcdef"}
	host := &Service{Foundry: endedBackend{newSignInBackend()}, FoundryURL: "https://foundry.example"}
	_, refused := call(t, connect(t, host, manager()), toolFoundryAsk, ask)
	assert.Equal(t, "foundry_plan_ended: "+planOver+" https://foundry.example/settings/billing?workspace=workspace-1", refused)

	host.FoundryURL = ""
	_, refused = call(t, connect(t, host, manager()), toolFoundryAsk, ask)
	assert.Equal(t, "foundry_plan_ended: "+planOver, refused)

	code, message, ok := ToolErrorDetails(FoundryError(planEnded()))
	require.True(t, ok)
	assert.Equal(t, "foundry_plan_ended", code)
	assert.Equal(t, planOver, message)

	w := httptest.NewRecorder()
	WriteHTTPError(w, FoundryError(planEnded()), "request-1")
	assert.Equal(t, http.StatusPreconditionFailed, w.Code)
	assert.JSONEq(t, `{"error":{"code":"foundry_plan_ended","message":"`+planOver+`","request_id":"request-1"}}`, w.Body.String())
}

// madeDirectory makes every project and database asked of it.
type madeDirectory struct{ refusingDirectory }

func (madeDirectory) CreateDatabase(context.Context, string, string, string) (string, error) {
	return "tenant-1", nil
}

// endedActions refuses an ontology because workspace-1's plan has ended.
type endedActions struct{ FoundryActionAPI }

func (endedActions) CreateFoundryOntology(context.Context, *foundryv1.CreateFoundryOntologyRequest, ...grpc.CallOption) (*foundryv1.FoundryOntologyResponse, error) {
	return nil, planEnded()
}

// A plan that ends between the database and its ontology names both what was
// made and the Workspace whose plan page the refusal links.
func TestPlanEndedAfterTheDatabaseStillNamesItsWorkspace(t *testing.T) {
	s := &Service{Directory: madeDirectory{}, Actions: endedActions{}}
	operation, err := s.ValidateFoundryOperation(context.Background(), everyTool(), FoundryOperationInput{
		Operation: "create_ontology", Target: "workspace:workspace-1", Payload: map[string]any{
			"name": "Ontology", "database": map[string]any{"name": "Database", "slug": "database", "project_id": "project-1"},
		}})
	require.NoError(t, err)
	_, err = operation.(NewDatabaseOntologyOperation).Execute(context.Background(), s, everyTool(), "confirmation-1")
	var refused detailedToolError
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, errCodeFoundryPlanEnded, refused.code)
	assert.Equal(t, "workspace-1", refused.planOf)
	assert.Equal(t, "Foundry made database tenant:tenant-1 in project project-1 but not the ontology: "+strings.TrimSuffix(planOver, ".")+
		"; prepare create_ontology again with target tenant:tenant-1 and payload {name} rather than making another database", refused.message)
}
