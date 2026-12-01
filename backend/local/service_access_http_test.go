package local

import (
	"net/http"
	"testing"

	"github.com/helixdb/helix-foundry/backend/local/directory"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/ports"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/metadata"
)

func TestLocalAccessGrantRouteUsesPathWorkspaceAndRejectsOtherActors(t *testing.T) {
	store := &credentialStoreFake{
		workspaces:  map[string]directory.Workspace{"ws": {ID: "ws", Status: directory.StatusActive}},
		credentials: map[string]directory.ServiceCredential{}, nextID: "cred-1", token: "hlxs_0123456789abcdef",
	}
	grants := &grantRemoverFake{}
	handler := serviceCredentialsHTTPHandler(store, grants)
	owner := ports.Actor{Source: ports.SourceUser, UserID: "owner"}
	body := `{"principal":{"kind":"KIND_SERVICE_CREDENTIAL","id":"cred-1"},"targets":[{"kind":"KIND_DOCUMENT_SET","documentSetId":"set-1"}],"workflows":false}`

	response := callCredentialsHandler(handler, owner, http.MethodPut, "/v1/workspaces/ws/foundry/access/grants", body)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Len(t, grants.requests, 1)
	request := grants.requests[0]
	require.Equal(t, "ws", request.GetWorkspaceId())
	require.Equal(t, foundryv1.FoundryPrincipal_KIND_SERVICE_CREDENTIAL, request.GetPrincipal().GetKind())
	require.Equal(t, "cred-1", request.GetPrincipal().GetId())
	require.Len(t, request.GetTargets(), 1)
	require.Equal(t, foundryv1.FoundryAccessTarget_KIND_DOCUMENT_SET, request.GetTargets()[0].GetKind())
	require.Equal(t, "set-1", request.GetTargets()[0].GetDocumentSetId())
	require.NotNil(t, request.Workflows)
	require.False(t, request.GetWorkflows())
	md, ok := metadata.FromOutgoingContext(grants.contexts[0])
	require.True(t, ok)
	require.Equal(t, []string{"Bearer owner-token"}, md.Get("authorization"))

	grantee := ports.Actor{Source: ports.SourceGrantee, ServiceCredentialID: "cred-1", WorkspaceID: "ws"}
	response = callCredentialsHandler(handler, grantee, http.MethodPut, "/v1/workspaces/ws/foundry/access/grants", body)
	require.Equal(t, http.StatusNotFound, response.Code)
	require.Len(t, grants.requests, 1, "a service key cannot change its own grants")

	response = callCredentialsHandler(handler, owner, http.MethodPut, "/v1/workspaces/ws/foundry/access/grants", `{"workspaceId":"other","principal":{"kind":"KIND_SERVICE_CREDENTIAL","id":"cred-1"}}`)
	require.Equal(t, http.StatusBadRequest, response.Code)
	require.Len(t, grants.requests, 1, "body cannot redirect a grant to another workspace")
}
