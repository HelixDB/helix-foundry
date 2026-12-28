package api

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/data/gateway"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
)

// gatewayStore records what CallFoundryGateway hands the store, and answers
// with err when set, beside eventStore's connectors and tokens.
type gatewayStore struct {
	*eventStore
	err     error
	writes  []foundrymodel.FoundryGatewayWrite
	upserts [][]gateway.Document
	deletes [][]string
	parts   []gateway.AudiencePart
	maxDocs int
}

func (s *gatewayStore) UpsertGatewayDocuments(_ context.Context, w foundrymodel.FoundryGatewayWrite, docs []gateway.Document, maxDocuments int) (
	gateway.DocumentsAnswer, error) {
	s.writes, s.upserts, s.maxDocs = append(s.writes, w), append(s.upserts, docs), maxDocuments
	return gateway.DocumentsAnswer{Seq: 7, Stored: len(docs), Documents: len(docs)}, s.err
}

func (s *gatewayStore) DeleteGatewayDocuments(_ context.Context, w foundrymodel.FoundryGatewayWrite, ids []string) (gateway.DeleteAnswer, error) {
	s.writes, s.deletes = append(s.writes, w), append(s.deletes, ids)
	return gateway.DeleteAnswer{Seq: 8, Deleted: len(ids)}, s.err
}

func (s *gatewayStore) PutGatewayAudiencePart(_ context.Context, w foundrymodel.FoundryGatewayWrite, part gateway.AudiencePart, _ []byte) (
	gateway.AudiencesAnswer, error) {
	s.writes, s.parts = append(s.writes, w), append(s.parts, part)
	return gateway.AudiencesAnswer{Generation: part.Generation, Received: 1, Parts: part.Parts, Complete: part.Parts == 1}, s.err
}

func (s *gatewayStore) GatewayHandshake(context.Context, string, string) (gateway.HandshakeAnswer, error) {
	return gateway.HandshakeAnswer{Seq: 3, Documents: []gateway.Held{{ExternalID: "d1", Version: "v1"}}}, s.err
}

// newGatewayHarness is a Free workspace ws-1 with one SharePoint Server
// connection and a live send token of it, tok-live.
func newGatewayHarness(t *testing.T, tune func(*config.Config)) (*Service, *gatewayStore, string) {
	t.Helper()
	h := newEventHarness(t, tune)
	store := &gatewayStore{eventStore: h.store}
	h.s.deps.DB = store
	h.s.deps.GatewayLimits = newGatewayLimits(h.s.deps.Cfg.Foundry.Events)
	resp, err := h.s.CreateConnector(ports.WithActor(context.Background(), person), &foundryv1.CreateConnectorRequest{
		WorkspaceId: "ws-1", Name: "Finance farm", Config: sharepointConfig("Finance's libraries"),
	})
	if err != nil {
		t.Fatal(err)
	}
	id := resp.GetConnector().GetId()
	store.tokens = append(store.tokens, &foundrymodel.FoundryEventSourceToken{ID: "tok-live", WorkspaceID: "ws-1", ConnectorID: id})
	return h.s, store, id
}

func sharepointConfig(description string) *foundryv1.ConnectorConfig {
	return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_SharepointServer{SharepointServer: &foundryv1.SharePointServerConnectorConfig{
		Description: description}}}
}

var gatewaySender = ports.Actor{Source: ports.SourceEventSource, EventSourceTokenID: "tok-live", WorkspaceID: "ws-1"}

const upsertBody = `{"client_token":"6f1d0a4e-0000-4000-8000-000000000001","documents":[{"external_id":"spdoc:1","version":"1.0",
"library":"Shared Documents","title":"Q3 plan.docx","url":"https://sp.corp.example/q3.docx","modified_at":"2026-11-30T14:02:11Z",
"item":"scope:root","text":"# Q3 plan"}]}`

func TestSharePointServerConnection(t *testing.T) {
	ctx := ports.WithActor(context.Background(), person)
	// A connection is made like any connector, with no key: it is pushed,
	// so it syncs once its gateway writes, and it has one table.
	t.Run("is created with a description and no key, and waits for its gateway", func(t *testing.T) {
		s, store, id := newGatewayHarness(t, nil)
		row := store.rows[id]
		if row.Kind != "sharepoint_server" || !row.Pushed || row.NextSyncAt != nil || string(row.Config) != `{"description":"Finance's libraries"}` {
			t.Fatalf("connection = %+v, config %s", row, row.Config)
		}
		got, err := s.GetConnector(ctx, &foundryv1.GetConnectorRequest{WorkspaceId: "ws-1", Id: id})
		if err != nil || got.GetConnector().GetConfig().GetSharepointServer().GetDescription() != "Finance's libraries" {
			t.Fatalf("config = %v, %v", got.GetConnector().GetConfig(), err)
		}
		tokens, err := s.ListFoundryEventSourceTokens(ctx, &foundryv1.ListFoundryEventSourceTokensRequest{WorkspaceId: "ws-1", ConnectorId: id})
		if err != nil || len(tokens.GetTokens()) != 1 {
			t.Fatalf("tokens = %v, %v", tokens, err)
		}
		long := sharepointConfig(strings.Repeat("x", 1001))
		if _, err := s.CreateConnector(ctx, &foundryv1.CreateConnectorRequest{WorkspaceId: "ws-1", Name: "Too long", Config: long}); status.Code(err) != codes.InvalidArgument {
			t.Fatalf("a long description = %v", err)
		}
	})
}

func TestCallFoundryGateway(t *testing.T) {
	ctx := ports.WithActor(context.Background(), gatewaySender)
	call := func(s *Service, ctx context.Context, id string, route foundryv1.GatewayRoute, body string) (map[string]any, error) {
		resp, err := s.CallFoundryGateway(ctx, &foundryv1.CallFoundryGatewayRequest{WorkspaceId: "ws-1", ConnectorId: id, Route: route, Body: []byte(body)})
		if err != nil {
			return nil, err
		}
		var out map[string]any
		if err := json.Unmarshal(resp.GetAnswerJson(), &out); err != nil {
			t.Fatal(err)
		}
		return out, nil
	}
	reasonOf := func(err error) string {
		for _, d := range status.Convert(err).Details() {
			if info, ok := d.(*errdetails.ErrorInfo); ok {
				return info.GetReason()
			}
		}
		return ""
	}
	// Only a live send token of the connection pushes: a person, a revoked
	// token or another connection's is refused before anything is read.
	t.Run("takes only a live send token of the connection", func(t *testing.T) {
		s, store, id := newGatewayHarness(t, nil)
		store.tokens = append(store.tokens, &foundrymodel.FoundryEventSourceToken{ID: "tok-revoked", WorkspaceID: "ws-1", ConnectorID: id, RevokedAt: &time.Time{}})
		for name, actor := range map[string]ports.Actor{
			"a person":        person,
			"a revoked token": {Source: ports.SourceEventSource, EventSourceTokenID: "tok-revoked", WorkspaceID: "ws-1"},
			"an unknown one":  {Source: ports.SourceEventSource, EventSourceTokenID: "tok-other", WorkspaceID: "ws-1"},
		} {
			if _, err := call(s, ports.WithActor(context.Background(), actor), id, foundryv1.GatewayRoute_GATEWAY_ROUTE_DOCUMENTS, upsertBody); status.Code(err) != codes.PermissionDenied {
				t.Errorf("%s: %v", name, err)
			}
		}
		if len(store.writes) != 0 {
			t.Fatalf("writes = %v", store.writes)
		}
	})
	// A body is checked before the store sees it, and the write carries
	// its client token, body hash and the sync spacing.
	t.Run("checks each route's body, then writes it", func(t *testing.T) {
		s, store, id := newGatewayHarness(t, nil)
		out, err := call(s, ctx, id, foundryv1.GatewayRoute_GATEWAY_ROUTE_DOCUMENTS, upsertBody)
		if err != nil || out["seq"] != float64(7) || out["stored"] != float64(1) {
			t.Fatalf("upsert = %v, %v", out, err)
		}
		w := store.writes[0]
		if w.ClientToken != "6f1d0a4e-0000-4000-8000-000000000001" || w.Request != gateway.Request([]byte(upsertBody)) || w.SyncAfter != time.Minute ||
			store.maxDocs != 1000 || store.upserts[0][0].Title != "Q3 plan.docx" {
			t.Fatalf("write = %+v, max %d, docs %+v", w, store.maxDocs, store.upserts[0])
		}
		if _, err := call(s, ctx, id, foundryv1.GatewayRoute_GATEWAY_ROUTE_DELETE, `{"client_token":"6f1d0a4e-0000-4000-8000-000000000002","external_ids":["spdoc:1"]}`); err != nil {
			t.Fatal(err)
		}
		out, err = call(s, ctx, id, foundryv1.GatewayRoute_GATEWAY_ROUTE_AUDIENCES,
			`{"client_token":"6f1d0a4e-0000-4000-8000-000000000003","generation":4,"part":1,"parts":1,"people":[{"email":"Ada@Corp.example"}],"items":[{"id":"scope:root","everyone":true}]}`)
		if err != nil || out["complete"] != true || store.parts[0].People[0].Email != "ada@corp.example" {
			t.Fatalf("audiences = %v, %v, %+v", out, err, store.parts)
		}
		out, err = call(s, ctx, id, foundryv1.GatewayRoute_GATEWAY_ROUTE_HANDSHAKE, "")
		limits, _ := out["limits"].(map[string]any)
		if err != nil || out["seq"] != float64(3) || limits["max_documents"] != float64(1000) || limits["max_text_bytes"] != float64(1<<20) ||
			limits["max_body_bytes"] != float64(2<<20) {
			t.Fatalf("handshake = %v, %v", out, err)
		}
		for name, tc := range map[string]struct {
			route foundryv1.GatewayRoute
			body  string
		}{
			"an upsert without a client token": {foundryv1.GatewayRoute_GATEWAY_ROUTE_DOCUMENTS, `{"documents":[]}`},
			"an empty delete":                  {foundryv1.GatewayRoute_GATEWAY_ROUTE_DELETE, `{"client_token":"6f1d0a4e-0000-4000-8000-000000000004","external_ids":[]}`},
			"a part past its parts":            {foundryv1.GatewayRoute_GATEWAY_ROUTE_AUDIENCES, `{"client_token":"6f1d0a4e-0000-4000-8000-000000000005","generation":1,"part":2,"parts":1}`},
			"no route":                         {foundryv1.GatewayRoute_GATEWAY_ROUTE_UNSPECIFIED, `{}`},
		} {
			if _, err := call(s, ctx, id, tc.route, tc.body); status.Code(err) != codes.InvalidArgument {
				t.Errorf("%s = %v", name, err)
			}
		}
		if len(store.writes) != 3 {
			t.Fatalf("writes = %d; the refused bodies reached the store", len(store.writes))
		}
	})
	// The store's refusals keep their reasons, for the door's 409s.
	t.Run("words the store's refusals with their reasons", func(t *testing.T) {
		s, store, id := newGatewayHarness(t, nil)
		for err, want := range map[error]struct {
			code   codes.Code
			reason string
		}{
			&foundrystore.GatewayFullError{Holds: 1001, Max: 1000}:         {codes.FailedPrecondition, reasonGatewayFull},
			&foundrystore.GatewayStaleError{Generation: 3, Held: 4}:        {codes.FailedPrecondition, reasonGatewayStaleSnapshot},
			&foundrystore.GatewayPausedError{Reason: "the sync failed"}:    {codes.FailedPrecondition, reasonGatewayPaused},
			foundrystore.ErrNotGatewaySource:                               {codes.FailedPrecondition, reasonNotGatewaySource},
			foundrystore.ErrGatewayTokenReused:                             {codes.InvalidArgument, ""},
			foundrystore.ErrNotFound:                                       {codes.NotFound, ""},
			&gateway.Refusal{Message: "snapshot 4 lists item \"a\" twice"}: {codes.InvalidArgument, ""},
			errors.New("connection reset"):                                 {codes.Unavailable, ""},
		} {
			store.err = err
			_, got := call(s, ctx, id, foundryv1.GatewayRoute_GATEWAY_ROUTE_DOCUMENTS, upsertBody)
			if status.Code(got) != want.code || reasonOf(got) != want.reason {
				t.Errorf("%v = %v (%s), want %v %s", err, got, reasonOf(got), want.code, want.reason)
			}
		}
	})
	// A connection takes an API source's rate: past its burst, a request
	// is told when to send again, and the store sees nothing.
	t.Run("keeps an API source's rate per connection", func(t *testing.T) {
		s, store, id := newGatewayHarness(t, func(c *config.Config) {
			c.Foundry.Events.SourceSendsBurst, c.Foundry.Events.SourceSendsPerSecond = 1, 1
		})
		if _, err := call(s, ctx, id, foundryv1.GatewayRoute_GATEWAY_ROUTE_HANDSHAKE, ""); err != nil {
			t.Fatal(err)
		}
		_, err := call(s, ctx, id, foundryv1.GatewayRoute_GATEWAY_ROUTE_DOCUMENTS, upsertBody)
		if status.Code(err) != codes.ResourceExhausted || len(store.writes) != 0 {
			t.Fatalf("second call = %v, writes %d", err, len(store.writes))
		}
	})
}
