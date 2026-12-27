package api

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

// eventSourcesService is accessService with three API sources in ws-1: Leads, which the agent's key
// was given whole, Notes, given by its events table alone, and Secrets, given to no one; and Leads2
// of ws-2, which a grant of another workspace names.
func eventSourcesService(t *testing.T) (*Service, *accessStore) {
	t.Helper()
	s, store := accessService(t)
	for _, c := range []struct{ id, ws, name string }{{"src-leads", "ws-1", "Leads"}, {"src-notes", "ws-1", "Notes"}, {"src-secrets", "ws-1", "Secrets"}, {"src-other", "ws-2", "Leads2"}} {
		store.rows[c.id] = &foundrymodel.Connector{ID: c.id, WorkspaceID: c.ws, Kind: foundrymodel.ConnectorKindEvents, Name: c.name,
			Config: json.RawMessage(`{"description":"what it is"}`), CreatedAt: time.Now()}
	}
	store.grants = append(store.grants,
		foundrymodel.FoundryAccessGrant{ID: "g-leads", WorkspaceID: "ws-1", Principal: agentKey, Target: access.ConnectorTarget("src-leads")},
		foundrymodel.FoundryAccessGrant{ID: "g-notes", WorkspaceID: "ws-1", Principal: agentKey,
			Target: access.TableTarget("src-notes", foundrymodel.EventSourceTable)},
		foundrymodel.FoundryAccessGrant{ID: "g-other", WorkspaceID: "ws-2", Principal: agentKey, Target: access.ConnectorTarget("src-other")},
		// user-9 holds Leads too, but a restricted member sends nothing and lists no connector.
		foundrymodel.FoundryAccessGrant{ID: "g-member", WorkspaceID: "ws-1", Principal: access.Principal{Kind: access.PrincipalUser, ID: "user-9"},
			Target: access.ConnectorTarget("src-leads")},
	)
	return s, store
}

// A partner app's install (a service credential's grantee, access.Sources) lists the API sources it
// was given and sends only to them; a restricted member is refused both.
func TestGranteeEventSources(t *testing.T) {
	s, _ := eventSourcesService(t)
	conn, as := served(t, s)
	client := foundryv1.NewFoundryServiceClient(conn)
	events := foundryv1.NewFoundryEventsServiceClient(conn)
	// install is the agent's key as a partner app's install whose front end lets it send; agent is
	// the same key read-only.
	install := agent
	install.SendsToSources = true

	t.Run("a read-only key, its front end not vouching it may send, is refused both", func(t *testing.T) {
		_, err := client.ListConnectors(as(agent), &foundryv1.ListConnectorsRequest{WorkspaceId: "ws-1"})
		if status.Code(err) != codes.PermissionDenied {
			t.Fatal(err)
		}
		_, err = events.SendFoundryEvents(as(agent), &foundryv1.SendFoundryEventsRequest{WorkspaceId: "ws-1", ConnectorId: "src-leads"})
		if status.Code(err) != codes.PermissionDenied {
			t.Fatal(err)
		}
	})
	t.Run("a front end can't vouch for anyone but a service credential's grantee", func(t *testing.T) {
		for name, a := range map[string]ports.Actor{
			"a member's grantee": {Source: ports.SourceGrantee, UserID: "user-9", WorkspaceID: "ws-1", SendsToSources: true},
			"a person":           {Source: ports.SourceUser, UserID: "user-1", WorkspaceID: "ws-1", SendsToSources: true},
			"a key over MCP":     {Source: ports.SourceMCP, ServiceCredentialID: "cred-1", WorkspaceID: "ws-1", SendsToSources: true},
		} {
			_, err := client.ListConnectors(as(a), &foundryv1.ListConnectorsRequest{WorkspaceId: "ws-1"})
			if status.Code(err) != codes.Unauthenticated {
				t.Errorf("%s: %v", name, err)
			}
		}
	})

	t.Run("it lists only the API sources its grants cover", func(t *testing.T) {
		got, err := client.ListConnectors(as(install), &foundryv1.ListConnectorsRequest{WorkspaceId: "ws-1"})
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, c := range got.GetConnectors() {
			ids = append(ids, c.GetId())
		}
		slices.Sort(ids)
		// Stripe (conn-1) is given whole, but is no API source.
		if !slices.Equal(ids, []string{"src-leads", "src-notes"}) {
			t.Fatalf("listed %v", ids)
		}
	})
	t.Run("only in its own workspace", func(t *testing.T) {
		_, err := client.ListConnectors(as(install), &foundryv1.ListConnectorsRequest{WorkspaceId: "ws-2"})
		if status.Code(err) != codes.PermissionDenied {
			t.Fatal(err)
		}
	})
	t.Run("a restricted member is refused", func(t *testing.T) {
		_, err := client.ListConnectors(as(member), &foundryv1.ListConnectorsRequest{WorkspaceId: "ws-1"})
		if status.Code(err) != codes.PermissionDenied {
			t.Fatal(err)
		}
		_, err = events.SendFoundryEvents(as(member), &foundryv1.SendFoundryEventsRequest{WorkspaceId: "ws-1", ConnectorId: "src-leads"})
		if status.Code(err) != codes.PermissionDenied {
			t.Fatal(err)
		}
	})
	t.Run("a send to a source it wasn't given is not found", func(t *testing.T) {
		for _, id := range []string{"src-secrets", "src-other", "conn-1", "src-404", ""} {
			_, err := events.SendFoundryEvents(as(install), &foundryv1.SendFoundryEventsRequest{WorkspaceId: "ws-1", ConnectorId: id})
			if status.Code(err) != codes.NotFound {
				t.Errorf("%q: %v", id, err)
			}
		}
	})
	t.Run("a send to a source it was given reaches the handler", func(t *testing.T) {
		for _, id := range []string{"src-leads", "src-notes"} {
			// The service has no bucket for API sources, which the handler says first.
			_, err := events.SendFoundryEvents(as(install), &foundryv1.SendFoundryEventsRequest{WorkspaceId: "ws-1", ConnectorId: id})
			if status.Code(err) != codes.Unavailable {
				t.Errorf("%q: %v", id, err)
			}
		}
	})
}

// The handler takes a service credential's send only as the grantee the access check admitted:
// a credential's actor that never passed it is refused, whatever it names.
func TestSendFoundryEventsAsGrantee(t *testing.T) {
	h := newEventHarness(t, nil)
	key := ports.Actor{Source: ports.SourceGrantee, ServiceCredentialID: "cred-1", WorkspaceID: "ws-1", SendsToSources: true}
	req := func() *foundryv1.SendFoundryEventsRequest {
		return &foundryv1.SendFoundryEventsRequest{WorkspaceId: "ws-1", ConnectorId: h.source, ClientToken: "zapier-run-0001-abcd",
			Pieces: []*foundryv1.FoundryEventPiece{{Id: "lead-1", DataJson: `{"name":"Ada"}`}}}
	}
	t.Run("unadmitted, it is refused", func(t *testing.T) {
		_, err := h.s.SendFoundryEvents(ports.WithActor(context.Background(), key), req())
		if status.Code(err) != codes.PermissionDenied {
			t.Fatal(err)
		}
	})
	t.Run("admitted but not vouched for, it is refused", func(t *testing.T) {
		readOnly := key
		readOnly.SendsToSources = false
		ctx := access.WithCaller(ports.WithActor(context.Background(), readOnly),
			access.Grantee{WorkspaceID: "ws-1", Principal: access.Principal{Kind: access.PrincipalServiceCredential, ID: "cred-1"}})
		_, err := h.s.SendFoundryEvents(ctx, req())
		if status.Code(err) != codes.PermissionDenied {
			t.Fatal(err)
		}
	})
	t.Run("admitted, it sends", func(t *testing.T) {
		ctx := access.WithCaller(ports.WithActor(context.Background(), key),
			access.Grantee{WorkspaceID: "ws-1", Principal: access.Principal{Kind: access.PrincipalServiceCredential, ID: "cred-1"}})
		resp, err := h.s.SendFoundryEvents(ctx, req())
		if err != nil {
			t.Fatal(err)
		}
		if resp.GetBatch().GetPieces() != 1 || resp.GetBatch().GetSeq() != 1 {
			t.Fatalf("%+v", resp)
		}
		again, err := h.s.SendFoundryEvents(ctx, req())
		if err != nil || !again.GetReplayed() {
			t.Fatalf("a retry with its client token: %+v, %v", again, err)
		}
	})
}
