package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
)

// sourcesBackend answers the connector list and records each send, as the backend would for a
// caller it admitted.
type sourcesBackend struct {
	FoundryBackendAPI
	FoundryActionAPI
	mu      sync.Mutex
	sends   []*foundryv1.SendFoundryEventsRequest
	sendErr error
}

func (b *sourcesBackend) ListConnectors(_ context.Context, r *foundryv1.ListConnectorsRequest, _ ...grpc.CallOption) (*foundryv1.ListConnectorsResponse, error) {
	if r.GetWorkspaceId() != "workspace-2" {
		return nil, status.Error(codes.NotFound, "not found")
	}
	text := "body"
	return &foundryv1.ListConnectorsResponse{Connectors: []*foundryv1.Connector{
		{Id: "pg-1", Kind: "postgres", Name: "Shop"},
		{Id: "src-1", Kind: "events", Name: "Leads", Config: &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Events{Events: &foundryv1.EventsConnectorConfig{
			TextField: &text, Fields: []*foundryv1.EventSourceField{{Name: "body", Type: "string"}, {Name: "score", Type: "number"}},
		}}}},
		{Id: "src-2", Kind: "events", Name: "Notes"},
		{Id: "clay-1", Kind: "clay", Name: "Enriched leads", Config: &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Clay{Clay: &foundryv1.ClayConnectorConfig{
			TextField: proto.String("summary"), KeyColumn: proto.String("Domain"), Fields: []*foundryv1.EventSourceField{{Name: "summary", Type: "string"}},
		}}}},
	}}, nil
}

func (b *sourcesBackend) SendFoundryEvents(_ context.Context, r *foundryv1.SendFoundryEventsRequest, _ ...grpc.CallOption) (*foundryv1.SendFoundryEventsResponse, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sends = append(b.sends, r)
	if b.sendErr != nil {
		return nil, b.sendErr
	}
	return &foundryv1.SendFoundryEventsResponse{
		Batch:     &foundryv1.FoundryEventBatch{Seq: 7, Pieces: int32(len(r.GetPieces())), CreatedAt: timestamppb.Now()},
		NewFields: []*foundryv1.EventSourceField{{Name: "score", Type: "number"}},
		Capacity:  &foundryv1.EventSourceCapacity{Rows: 10, MaxRows: 100, Bytes: 20, MaxBytes: 1000},
	}, nil
}

type sourcesHost struct {
	backend *sourcesBackend
	handler http.Handler
	// grants are each Authorize call's grant and methods, in order.
	grants []string
}

// sourcesFixture serves the HTTP API as a host would to a user (user true: a local install's owner)
// or to a partner app's install, which holds no Workspace permission of its own; refuse makes the
// host's Authorize refuse every call.
func sourcesFixture(t *testing.T, user, refuse bool) *sourcesHost {
	t.Helper()
	h := &sourcesHost{backend: &sourcesBackend{}}
	s := &Service{Foundry: h.backend, Actions: h.backend, Events: true}
	identity := &Identity{User: user, ServiceKey: !user, WorkspaceID: "workspace-2",
		Authorize: func(_ context.Context, _ any, grant Grant, methods ...string) error {
			h.grants = append(h.grants, string(grant)+" "+strings.Join(methods, ","))
			if refuse {
				return status.Error(codes.PermissionDenied, "secret reason")
			}
			return nil
		},
	}
	h.handler = NewHTTPHandler(func(r *http.Request, ontologyID string) (HTTPCall, error) {
		require.Empty(t, ontologyID, "a source route is the workspace's")
		return HTTPCall{Context: r.Context(), Service: s, Identity: identity, WorkspaceID: "workspace-2", Caller: r.Header.Get("X-Caller")}, nil
	})
	return h
}

func (h *sourcesHost) send(t *testing.T, path, key, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Caller", "install-1")
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	w := httptest.NewRecorder()
	h.handler.ServeHTTP(w, r)
	return w
}

func TestHTTPListSources(t *testing.T) {
	t.Run("a partner app's install lists the API sources, asking for SourceSend", func(t *testing.T) {
		h := sourcesFixture(t, false, false)
		w := httptest.NewRecorder()
		h.handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/sources", nil))
		require.Equal(t, 200, w.Code, w.Body.String())
		assert.Equal(t, []string{"foundry.source.send ListConnectors"}, h.grants)
		var out map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		assert.NoError(t, contractSchema(t, "SourceList").Validate(out), w.Body.String())
		sources := out["sources"].([]any)
		require.Len(t, sources, 3, "the PostgreSQL connector is no API source; the Clay source is one")
		leads := sources[0].(map[string]any)
		assert.Equal(t, "src-1", leads["id"])
		assert.Equal(t, "body", leads["text_field"])
		assert.Len(t, leads["fields"], 2)
		assert.NotContains(t, sources[1].(map[string]any), "text_field")
		clay := sources[2].(map[string]any)
		assert.Equal(t, "clay-1", clay["id"])
		assert.Equal(t, "summary", clay["text_field"])
		assert.Len(t, clay["fields"], 1)
	})
	t.Run("a person lists them as one who may sync its connectors", func(t *testing.T) {
		h := sourcesFixture(t, true, false)
		w := httptest.NewRecorder()
		h.handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/sources", nil))
		require.Equal(t, 200, w.Code, w.Body.String())
		assert.Equal(t, []string{"user ListConnectors,SyncConnector"}, h.grants)
	})
	t.Run("a refusal is not_found, naming nothing", func(t *testing.T) {
		h := sourcesFixture(t, false, true)
		w := httptest.NewRecorder()
		h.handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/sources", nil))
		require.Equal(t, 404, w.Code, w.Body.String())
		assert.NotContains(t, w.Body.String(), "secret")
	})
	t.Run("a query parameter is refused", func(t *testing.T) {
		h := sourcesFixture(t, false, false)
		w := httptest.NewRecorder()
		h.handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/sources?page_token=x", nil))
		require.Equal(t, 400, w.Code, w.Body.String())
	})
}

func TestHTTPSendPieces(t *testing.T) {
	t.Run("a send reaches the backend byte for byte, under the caller's client token", func(t *testing.T) {
		h := sourcesFixture(t, false, false)
		data := `{"body":"Ada asked for a demo","score":12345678901234567890,"nested":{"a":[1,2]}}`
		w := h.send(t, "/v1/sources/src-1/pieces", "zap-run-1", `{"pieces":[{"id":"lead-1","occurred_at":"2026-12-01T10:00:00Z","data":`+data+`},{"id":"lead-2","data": {}}]}`)
		require.Equal(t, 200, w.Code, w.Body.String())
		assert.Equal(t, []string{"foundry.source.send SendFoundryEvents"}, h.grants)
		require.Len(t, h.backend.sends, 1)
		req := h.backend.sends[0]
		assert.Equal(t, "workspace-2", req.GetWorkspaceId())
		assert.Equal(t, "src-1", req.GetConnectorId())
		assert.Equal(t, httpClientToken("install-1", "zap-run-1"), req.GetClientToken())
		require.Len(t, req.GetPieces(), 2)
		assert.Equal(t, data, req.GetPieces()[0].GetDataJson(), "integers past 2^53 and key order are kept")
		assert.Equal(t, "2026-12-01T10:00:00Z", req.GetPieces()[0].GetOccurredAt().AsTime().Format("2006-01-02T15:04:05Z07:00"))
		assert.Nil(t, req.GetPieces()[1].GetOccurredAt())
		var out map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		assert.NoError(t, contractSchema(t, "SendResult").Validate(out), w.Body.String())
		assert.Equal(t, "7", out["seq"])
		assert.Equal(t, float64(2), out["pieces"])
	})
	t.Run("the same key from another caller is another send", func(t *testing.T) {
		assert.NotEqual(t, httpClientToken("install-1", "k"), httpClientToken("install-2", "k"))
	})
	t.Run("a person sends as one who may sync the source", func(t *testing.T) {
		h := sourcesFixture(t, true, false)
		w := h.send(t, "/v1/sources/src-1/pieces", "k", `{"pieces":[{"id":"a","data":{"x":1}}]}`)
		require.Equal(t, 200, w.Code, w.Body.String())
		assert.Equal(t, []string{"user SyncConnector"}, h.grants)
	})
	t.Run("a source the host refuses is not_found and sends nothing", func(t *testing.T) {
		h := sourcesFixture(t, false, true)
		w := h.send(t, "/v1/sources/src-9/pieces", "k", `{"pieces":[{"id":"a","data":{"x":1}}]}`)
		require.Equal(t, 404, w.Code, w.Body.String())
		assert.Empty(t, h.backend.sends)
	})
	t.Run("the backend's refusal of a piece keeps its message", func(t *testing.T) {
		h := sourcesFixture(t, false, false)
		h.backend.sendErr = status.Error(codes.InvalidArgument, `piece 0 ("a"): field "score" is a number, not a string`)
		w := h.send(t, "/v1/sources/src-1/pieces", "k", `{"pieces":[{"id":"a","data":{"score":"x"}}]}`)
		require.Equal(t, 400, w.Code, w.Body.String())
		assert.Contains(t, w.Body.String(), `field \"score\" is a number`)
	})
	t.Run("a full source is a failed precondition", func(t *testing.T) {
		h := sourcesFixture(t, false, false)
		h.backend.sendErr = status.Error(codes.FailedPrecondition, "this API source is full")
		w := h.send(t, "/v1/sources/src-1/pieces", "k", `{"pieces":[{"id":"a","data":{"x":1}}]}`)
		require.Equal(t, 412, w.Code, w.Body.String())
		assert.Contains(t, w.Body.String(), "full")
	})
	for _, c := range []struct{ name, path, key, body, want string }{
		{"no Idempotency-Key", "/v1/sources/src-1/pieces", "", `{"pieces":[{"id":"a","data":{}}]}`, "Idempotency-Key"},
		{"a key past 64 bytes", "/v1/sources/src-1/pieces", strings.Repeat("k", 65), `{"pieces":[{"id":"a","data":{}}]}`, "Idempotency-Key"},
		{"data that is no object", "/v1/sources/src-1/pieces", "k", `{"pieces":[{"id":"a","data":{}},{"id":"b","data":[1]}]}`, "pieces[1].data must be a JSON object"},
		{"data left out", "/v1/sources/src-1/pieces", "k", `{"pieces":[{"id":"a"}]}`, "pieces[0].data must be a JSON object"},
		{"data that is null", "/v1/sources/src-1/pieces", "k", `{"pieces":[{"id":"a","data":null}]}`, "pieces[0].data must be a JSON object"},
		{"an unknown field", "/v1/sources/src-1/pieces", "k", `{"pieces":[{"id":"a","data":{},"extra":1}]}`, "expected a JSON object containing pieces"},
		{"two bodies", "/v1/sources/src-1/pieces", "k", `{"pieces":[]} {}`, "exactly one JSON object"},
		{"a bad occurred_at", "/v1/sources/src-1/pieces", "k", `{"pieces":[{"id":"a","occurred_at":"yesterday","data":{}}]}`, "occurred_at"},
		{"a malformed source id", "/v1/sources/src%201/pieces", "k", `{"pieces":[{"id":"a","data":{}}]}`, "invalid_arguments"},
	} {
		t.Run(c.name+" is refused before any send", func(t *testing.T) {
			h := sourcesFixture(t, false, false)
			w := h.send(t, c.path, c.key, c.body)
			require.Equal(t, 400, w.Code, w.Body.String())
			assert.Contains(t, w.Body.String(), c.want)
			assert.Empty(t, h.backend.sends)
		})
	}
	t.Run("a body past the limit is refused", func(t *testing.T) {
		h := sourcesFixture(t, false, false)
		big := `{"pieces":[{"id":"a","data":{"x":"` + strings.Repeat("y", httpMaxPiecesBody) + `"}}]}`
		w := h.send(t, "/v1/sources/src-1/pieces", "k", big)
		require.Equal(t, 400, w.Code, w.Body.String())
		assert.Empty(t, h.backend.sends)
	})
	t.Run("a body under 1 MiB but past the other routes' 64 KiB is taken", func(t *testing.T) {
		h := sourcesFixture(t, false, false)
		body := `{"pieces":[{"id":"a","data":{"x":"` + strings.Repeat("y", 200<<10) + `"}}]}`
		w := h.send(t, "/v1/sources/src-1/pieces", "k", body)
		require.Equal(t, 200, w.Code, w.Body.String())
	})
	t.Run("GET is not allowed", func(t *testing.T) {
		h := sourcesFixture(t, false, false)
		w := httptest.NewRecorder()
		h.handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/sources/src-1/pieces", nil))
		require.Equal(t, 405, w.Code)
		assert.Equal(t, "POST", w.Header().Get("Allow"))
	})
}

// A partner app's token needs foundry.write for both routes, and no other scope reaches them.
func TestHTTPSourceScopes(t *testing.T) {
	assert.Equal(t, []string{HTTPScopeWrite}, HTTPScopes(HTTPListSourcesTool))
	assert.Equal(t, []string{HTTPScopeWrite}, HTTPScopes(HTTPSendPiecesTool))
	for _, route := range httpRoutes {
		if route.tool != HTTPListSourcesTool && route.tool != HTTPSendPiecesTool {
			assert.NotContains(t, route.scopes, HTTPScopeWrite, route.tool)
		}
	}
}
