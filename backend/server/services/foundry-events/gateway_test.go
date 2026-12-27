package foundryevents

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
)

// gatewayCalls are the gateway's requests the fake backend took, with their
// Actors; gatewayErr answers each when set.
type gatewayCalls struct {
	calls  []*foundryv1.CallFoundryGatewayRequest
	actors []ports.Actor
	err    error
}

func (b *fakeBackend) CallFoundryGateway(ctx context.Context, req *foundryv1.CallFoundryGatewayRequest) (*foundryv1.CallFoundryGatewayResponse, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.gateway.calls = append(b.gateway.calls, req)
	actor, _ := ports.ActorFrom(ctx)
	b.gateway.actors = append(b.gateway.actors, actor)
	if b.gateway.err != nil {
		return nil, b.gateway.err
	}
	return &foundryv1.CallFoundryGatewayResponse{AnswerJson: []byte(`{"seq":3}`)}, nil
}

// gatewayRequest is a request of method to path of source-1 with body,
// bearing liveToken.
func gatewayRequest(method, path, body string) *http.Request {
	r := httptest.NewRequest(method, "/v1/sources/source-1"+path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+liveToken)
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	r.Header.Set("X-Forwarded-For", address)
	return r
}

func TestGatewayRoutes(t *testing.T) {
	// Each route forwards its body whole, as the token, to its route of
	// CallFoundryGateway, and answers the backend's JSON as it is.
	t.Run("forwards each route's body as the send token", func(t *testing.T) {
		d := newDoor(t, nil)
		for _, tc := range []struct {
			method, path, body string
			route              foundryv1.GatewayRoute
		}{
			{http.MethodGet, "/gateway", "", foundryv1.GatewayRoute_GATEWAY_ROUTE_HANDSHAKE},
			{http.MethodPost, "/documents", `{"client_token":"x","documents":[]}`, foundryv1.GatewayRoute_GATEWAY_ROUTE_DOCUMENTS},
			{http.MethodPost, "/documents:delete", `{"external_ids":["a"]}`, foundryv1.GatewayRoute_GATEWAY_ROUTE_DELETE},
			{http.MethodPut, "/audiences", `{"generation":1}`, foundryv1.GatewayRoute_GATEWAY_ROUTE_AUDIENCES},
		} {
			rec := d.do(gatewayRequest(tc.method, tc.path, tc.body))
			require.Equal(t, http.StatusOK, rec.Code, "%s %s: %s", tc.method, tc.path, rec.Body)
			assert.JSONEq(t, `{"seq":3}`, rec.Body.String())
			assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
			call := d.backend.gateway.calls[len(d.backend.gateway.calls)-1]
			assert.Equal(t, tc.route, call.GetRoute())
			assert.Equal(t, tc.body, string(call.GetBody()))
			assert.Equal(t, "workspace-1", call.GetWorkspaceId())
			assert.Equal(t, "source-1", call.GetConnectorId())
		}
		actor := d.backend.gateway.actors[0]
		assert.Equal(t, ports.Actor{Source: ports.SourceEventSource, EventSourceTokenID: "token-1", WorkspaceID: "workspace-1"}, actor)
		d.requireIdle(t, d.cfg.Endpoint)
	})
	// The send's checks come first: no token, another source's path, a body
	// that isn't JSON, a type other than JSON, a body past the cap.
	t.Run("refuses what a send's checks refuse, forwarding nothing", func(t *testing.T) {
		d := newDoor(t, nil)
		unsigned := gatewayRequest(http.MethodPost, "/documents", `{}`)
		unsigned.Header.Del("Authorization")
		other := httptest.NewRequest(http.MethodGet, "/v1/sources/source-2/gateway", nil)
		other.Header.Set("Authorization", "Bearer "+liveToken)
		notJSON := gatewayRequest(http.MethodPost, "/documents", `{`)
		form := gatewayRequest(http.MethodPost, "/documents", `{}`)
		form.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		big := gatewayRequest(http.MethodPost, "/documents", `"`+strings.Repeat("x", int(d.cfg.Endpoint.MaxBodyBytes))+`"`)
		for name, tc := range map[string]struct {
			r    *http.Request
			code int
		}{
			"no token":        {unsigned, http.StatusUnauthorized},
			"another source":  {other, http.StatusNotFound},
			"not JSON":        {notJSON, http.StatusBadRequest},
			"a form":          {form, http.StatusUnsupportedMediaType},
			"past the cap":    {big, http.StatusRequestEntityTooLarge},
			"another method":  {gatewayRequest(http.MethodDelete, "/documents", ""), http.StatusMethodNotAllowed},
			"another subpath": {gatewayRequest(http.MethodPost, "/documents:purge", `{}`), http.StatusNotFound},
		} {
			if rec := d.do(tc.r); rec.Code != tc.code {
				t.Errorf("%s = %d %s, want %d", name, rec.Code, rec.Body, tc.code)
			}
		}
		assert.Empty(t, d.backend.gateway.calls)
		d.requireIdle(t, d.cfg.Endpoint)
	})
	// The backend's refusals are a send's: a 409 keeps its reason, a 429
	// its wait, and PERMISSION_DENIED is a revoked token.
	t.Run("answers the backend's refusals as a send's", func(t *testing.T) {
		d := newDoor(t, nil)
		full, _ := status.New(codes.FailedPrecondition, "this upsert would leave the connection holding 1001 documents").
			WithDetails(&errdetails.ErrorInfo{Reason: "FOUNDRY_GATEWAY_FULL"})
		d.backend.gateway.err = full.Err()
		rec := d.do(gatewayRequest(http.MethodPost, "/documents", `{}`))
		require.Equal(t, http.StatusConflict, rec.Code)
		got := errorOf(t, rec)
		assert.Equal(t, "FOUNDRY_GATEWAY_FULL", got.Reason)
		assert.Contains(t, got.Message, "1001 documents")

		d.backend.gateway.err = status.Error(codes.InvalidArgument, "documents[0]: text is empty")
		rec = d.do(gatewayRequest(http.MethodPost, "/documents", `{}`))
		require.Equal(t, http.StatusBadRequest, rec.Code)
		assert.Equal(t, "documents[0]: text is empty", errorOf(t, rec).Message)

		d.backend.gateway.err = status.Error(codes.Unavailable, "down")
		rec = d.do(gatewayRequest(http.MethodGet, "/gateway", ""))
		require.Equal(t, http.StatusServiceUnavailable, rec.Code)
		assert.Equal(t, "1", rec.Header().Get("Retry-After"))

		d.backend.gateway.err = status.Error(codes.PermissionDenied, "this send token is revoked")
		rec = d.do(gatewayRequest(http.MethodGet, "/gateway", ""))
		require.Equal(t, http.StatusUnauthorized, rec.Code)
		d.requireIdle(t, d.cfg.Endpoint)
	})
}
