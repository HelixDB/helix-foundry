package api

import (
	"bytes"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/secretbox"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

// syncsService is accessService with connectors in ws-1 to sync: Stripe
// (conn-1), which the agent's key holds whole; Warehouse (conn-wh), of which
// it holds one table; Slack (conn-slack), which it holds whole but whose
// source narrows it to what it shares; and Payroll (conn-pg), which it holds
// none of. user-9 holds Stripe whole too.
func syncsService(t *testing.T) (*Service, *accessStore) {
	t.Helper()
	s, store := accessService(t)
	keyring, err := secretbox.NewKeyring("k1", map[string][]byte{"k1": bytes.Repeat([]byte{7}, 32)})
	if err != nil {
		t.Fatal(err)
	}
	s.deps.ConnectorKeys = keyring
	s.deps.ConnectorCatalog = connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})
	for _, c := range []struct{ id, kind, name string }{
		{"conn-1", "stripe", "Stripe"}, {"conn-wh", "stripe", "Warehouse"}, {"conn-slack", "slack", "Slack"}, {"conn-pg", "stripe", "Payroll"},
	} {
		store.rows[c.id] = &foundrymodel.Connector{ID: c.id, WorkspaceID: "ws-1", Kind: c.kind, Name: c.name, CreatedAt: time.Now()}
	}
	now := time.Now()
	store.sharing = map[string][]foundrymodel.FoundrySourceSharing{"agent": {{ConnectorID: "conn-slack", ReadAt: &now, Visible: []string{"C1"}}}}
	store.grants = append(store.grants,
		foundrymodel.FoundryAccessGrant{ID: "g-wh", WorkspaceID: "ws-1", Principal: agentKey, Target: access.TableTarget("conn-wh", "orders")},
		foundrymodel.FoundryAccessGrant{ID: "g-slack", WorkspaceID: "ws-1", Principal: agentKey, Target: access.ConnectorTarget("conn-slack")},
		foundrymodel.FoundryAccessGrant{ID: "g-9", WorkspaceID: "ws-1", Principal: access.Principal{Kind: access.PrincipalUser, ID: "user-9"},
			Target: access.ConnectorTarget("conn-1")},
	)
	return s, store
}

// A key with the Syncs permission (access.Syncs) syncs a connector its
// grants hold whole, and reads and cancels that connector's syncs;
// anything else is refused or not found.
func TestGranteeSyncs(t *testing.T) {
	s, store := syncsService(t)
	conn, as := served(t, s)
	client := foundryv1.NewFoundryServiceClient(conn)
	key := as(agent)
	syncOf := func(caller ports.Actor, connectorID string) (*foundryv1.ConnectorSync, error) {
		resp, err := client.SyncConnector(as(caller), &foundryv1.SyncConnectorRequest{WorkspaceId: "ws-1", Id: connectorID, Full: true, FollowUp: true})
		return resp.GetSync(), err
	}
	setSyncs := func(principal access.Principal, on bool) (*foundryv1.SetFoundryAccessGrantsResponse, error) {
		held, err := store.ListFoundryAccessGrants(t.Context(), "ws-1", []access.Principal{principal})
		if err != nil {
			t.Fatal(err)
		}
		var targets []*foundryv1.FoundryAccessTarget
		for _, g := range held {
			targets = append(targets, grantToProto(g).GetTarget())
		}
		return client.SetFoundryAccessGrants(as(person), &foundryv1.SetFoundryAccessGrantsRequest{WorkspaceId: "ws-1", Principal: principalToProto(principal),
			Targets: targets, Syncs: &on})
	}
	ownersSync, err := s.SyncConnector(ports.WithActor(t.Context(), person), &foundryv1.SyncConnectorRequest{WorkspaceId: "ws-1", Id: "conn-wh"})
	if err != nil {
		t.Fatal(err)
	}

	t.Run("off, the key is refused", func(t *testing.T) {
		if _, err := syncOf(agent, "conn-1"); status.Code(err) != codes.PermissionDenied || status.Convert(err).Message() != status.Convert(errSyncsOff).Message() {
			t.Fatalf("sync = %v", err)
		}
		if _, err := client.GetConnectorSync(key, &foundryv1.GetConnectorSyncRequest{WorkspaceId: "ws-1", Id: ownersSync.GetSync().GetId()}); status.Code(err) != codes.PermissionDenied {
			t.Fatalf("get = %v", err)
		}
	})

	t.Run("only a service credential may have it", func(t *testing.T) {
		user := access.Principal{Kind: access.PrincipalUser, ID: "user-9"}
		if _, err := setSyncs(user, true); status.Code(err) != codes.InvalidArgument {
			t.Fatalf("a member's = %v", err)
		}
		if _, err := setSyncs(access.Principal{Kind: access.PrincipalTeam, ID: "team-1"}, true); status.Code(err) != codes.InvalidArgument {
			t.Fatalf("a team's = %v", err)
		}
		resp, err := setSyncs(user, false)
		if err != nil || resp.GetSyncs() {
			t.Fatalf("off for a member = %+v, %v", resp, err)
		}
	})

	resp, err := setSyncs(agentKey, true)
	if err != nil || !resp.GetSyncs() || !resp.GetWorkflows() {
		t.Fatalf("turned on = %+v, %v", resp, err)
	}
	listed, err := client.ListFoundryAccess(as(person), &foundryv1.ListFoundryAccessRequest{WorkspaceId: "ws-1"})
	if err != nil || len(listed.GetSyncsOn()) != 1 || listed.GetSyncsOn()[0].GetId() != agentKey.ID ||
		listed.GetSyncsOn()[0].GetKind() != foundryv1.FoundryPrincipal_KIND_SERVICE_CREDENTIAL {
		t.Fatalf("listed = %+v, %v", listed.GetSyncsOn(), err)
	}

	var started *foundryv1.ConnectorSync
	t.Run("on, the key syncs a connector it holds whole and reads that sync", func(t *testing.T) {
		started, err = syncOf(agent, "conn-1")
		if err != nil || started.GetConnectorId() != "conn-1" || started.GetMode() != "full" {
			t.Fatalf("sync = %+v, %v", started, err)
		}
		stored, err := store.GetConnectorSync(t.Context(), "ws-1", started.GetId())
		if err != nil || stored.RequestedByUserID != nil {
			t.Fatalf("stored = %+v, %v: a key is no person", stored, err)
		}
		again, err := syncOf(agent, "conn-1")
		if err != nil || again.GetId() != started.GetId() {
			t.Fatalf("again = %+v, %v", again, err)
		}
		got, err := client.GetConnectorSync(key, &foundryv1.GetConnectorSyncRequest{WorkspaceId: "ws-1", Id: started.GetId()})
		if err != nil || got.GetSync().GetId() != started.GetId() {
			t.Fatalf("get = %+v, %v", got, err)
		}
		plain, err := client.SyncConnector(key, &foundryv1.SyncConnectorRequest{WorkspaceId: "ws-1", Id: "conn-1"})
		if status.Code(err) != codes.AlreadyExists {
			t.Fatalf("a plain sync while one is live = %+v, %v", plain, err)
		}
	})

	t.Run("anything it doesn't hold whole is not found", func(t *testing.T) {
		for name, id := range map[string]string{"one table of it": "conn-wh", "narrowed by its source": "conn-slack", "none of it": "conn-pg", "no such": "conn-x"} {
			if _, err := syncOf(agent, id); status.Code(err) != codes.NotFound || status.Convert(err).Message() != "connector not found" {
				t.Errorf("%s: %v", name, err)
			}
		}
		for name, id := range map[string]string{"another connector's": ownersSync.GetSync().GetId(), "no such": "sync-x"} {
			if _, err := client.GetConnectorSync(key, &foundryv1.GetConnectorSyncRequest{WorkspaceId: "ws-1", Id: id}); status.Code(err) != codes.NotFound ||
				status.Convert(err).Message() != "sync not found" {
				t.Errorf("%s: %v", name, err)
			}
			if _, err := client.CancelConnectorSync(key, &foundryv1.CancelConnectorSyncRequest{WorkspaceId: "ws-1", Id: id}); status.Code(err) != codes.NotFound {
				t.Errorf("cancel %s: %v", name, err)
			}
		}
	})

	t.Run("never the list of syncs, another workspace or a member", func(t *testing.T) {
		if _, err := client.ListConnectorSyncs(key, &foundryv1.ListConnectorSyncsRequest{WorkspaceId: "ws-1", ConnectorId: "conn-1"}); status.Code(err) != codes.PermissionDenied {
			t.Errorf("list = %v", err)
		}
		if _, err := client.SyncConnector(key, &foundryv1.SyncConnectorRequest{WorkspaceId: "ws-2", Id: "conn-pg"}); status.Code(err) != codes.PermissionDenied {
			t.Errorf("another workspace = %v", err)
		}
		if _, err := syncOf(member, "conn-1"); status.Code(err) != codes.PermissionDenied {
			t.Errorf("a member holding it whole = %v", err)
		}
	})

	t.Run("a workspace grant holds every live connector whole but a narrowed one", func(t *testing.T) {
		store.grants = append(store.grants, foundrymodel.FoundryAccessGrant{ID: "g-ws", WorkspaceID: "ws-1", Principal: agentKey, Target: access.WorkspaceTarget()})
		t.Cleanup(func() { store.grants = store.grants[:len(store.grants)-1] })
		if got, err := syncOf(agent, "conn-pg"); err != nil || got.GetConnectorId() != "conn-pg" {
			t.Fatalf("conn-pg = %+v, %v", got, err)
		}
		if _, err := client.GetConnectorSync(key, &foundryv1.GetConnectorSyncRequest{WorkspaceId: "ws-1", Id: ownersSync.GetSync().GetId()}); err != nil {
			t.Fatalf("Warehouse's sync = %v", err)
		}
		if _, err := syncOf(agent, "conn-slack"); status.Code(err) != codes.NotFound {
			t.Fatalf("conn-slack = %v", err)
		}
	})

	t.Run("on, the key cancels its connector's sync", func(t *testing.T) {
		got, err := client.CancelConnectorSync(key, &foundryv1.CancelConnectorSyncRequest{WorkspaceId: "ws-1", Id: started.GetId()})
		if err != nil || got.GetSync().GetStatus() != foundryv1.ConnectorSyncStatus_CONNECTOR_SYNC_STATUS_CANCELLED {
			t.Fatalf("cancel = %+v, %v", got, err)
		}
	})

	t.Run("off again, or revoked, it is refused", func(t *testing.T) {
		if resp, err := setSyncs(agentKey, false); err != nil || resp.GetSyncs() {
			t.Fatalf("off = %+v, %v", resp, err)
		}
		if _, err := client.GetConnectorSync(key, &foundryv1.GetConnectorSyncRequest{WorkspaceId: "ws-1", Id: started.GetId()}); status.Code(err) != codes.PermissionDenied {
			t.Fatalf("get = %v", err)
		}
		if _, err := client.CancelConnectorSync(key, &foundryv1.CancelConnectorSyncRequest{WorkspaceId: "ws-1", Id: started.GetId()}); status.Code(err) != codes.PermissionDenied {
			t.Fatalf("cancel = %v", err)
		}
		listed, err := client.ListFoundryAccess(as(person), &foundryv1.ListFoundryAccessRequest{WorkspaceId: "ws-1"})
		if err != nil || len(listed.GetSyncsOn()) != 0 {
			t.Fatalf("listed = %+v, %v", listed.GetSyncsOn(), err)
		}
	})
}
