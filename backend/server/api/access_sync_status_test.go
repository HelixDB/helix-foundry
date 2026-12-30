package api

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

// setPermissions saves principal's Syncs and Sync status, as they are where
// nil, over the grants it has.
func setPermissions(t *testing.T, client foundryv1.FoundryServiceClient, as func(ports.Actor) context.Context, store *accessStore,
	principal access.Principal, syncs, syncStatus *bool) (*foundryv1.SetFoundryAccessGrantsResponse, error) {
	t.Helper()
	held, err := store.ListFoundryAccessGrants(t.Context(), "ws-1", []access.Principal{principal})
	require.NoError(t, err)
	var targets []*foundryv1.FoundryAccessTarget
	for _, g := range held {
		targets = append(targets, grantToProto(g).GetTarget())
	}
	return client.SetFoundryAccessGrants(as(person), &foundryv1.SetFoundryAccessGrantsRequest{WorkspaceId: "ws-1", Principal: principalToProto(principal),
		Targets: targets, Syncs: syncs, SyncStatus: syncStatus})
}

// A key with the Sync status permission lists the connectors it holds whole,
// as their names and last syncs alone, and reads their syncs; it starts,
// cancels and changes nothing, and learns of no other connector.
func TestGranteeSyncStatus(t *testing.T) {
	s, store := syncsService(t)
	conn, as := served(t, s)
	client := foundryv1.NewFoundryServiceClient(conn)
	key := as(agent)
	on, off := true, false
	store.rows["conn-1"].Config = json.RawMessage(`{"tables":["customers"]}`)
	store.rows["conn-1"].SecretHint = "sk_live…4f2a"
	paused := "Stripe rejected this key"
	store.rows["conn-1"].SchedulePaused = &paused
	ofConnector := map[string]*foundryv1.ConnectorSync{}
	for _, id := range []string{"conn-1", "conn-wh", "conn-slack", "conn-pg"} {
		sync, err := s.SyncConnector(ports.WithActor(t.Context(), person), &foundryv1.SyncConnectorRequest{WorkspaceId: "ws-1", Id: id})
		require.NoError(t, err)
		ofConnector[id] = sync.GetSync()
	}
	list := func(who context.Context) ([]*foundryv1.Connector, error) {
		got, err := client.ListConnectors(who, &foundryv1.ListConnectorsRequest{WorkspaceId: "ws-1"})
		return got.GetConnectors(), err
	}
	syncsOf := func(who context.Context, id string) ([]*foundryv1.ConnectorSync, error) {
		got, err := client.ListConnectorSyncs(who, &foundryv1.ListConnectorSyncsRequest{WorkspaceId: "ws-1", ConnectorId: id})
		return got.GetSyncs(), err
	}
	get := func(who context.Context, id string) (*foundryv1.ConnectorSync, error) {
		got, err := client.GetConnectorSync(who, &foundryv1.GetConnectorSyncRequest{WorkspaceId: "ws-1", Id: id})
		return got.GetSync(), err
	}
	refused := func(t *testing.T, who context.Context) {
		t.Helper()
		_, err := list(who)
		assert.Equal(t, codes.PermissionDenied, status.Code(err), "ListConnectors")
		_, err = syncsOf(who, "conn-1")
		assert.Equal(t, codes.PermissionDenied, status.Code(err), "ListConnectorSyncs")
	}

	t.Run("off, the key is refused, with Syncs on too", func(t *testing.T) {
		refused(t, key)
		_, err := get(key, ofConnector["conn-1"].GetId())
		assert.Equal(t, codes.PermissionDenied, status.Code(err))
		resp, err := setPermissions(t, client, as, store, agentKey, &on, nil)
		require.NoError(t, err)
		assert.False(t, resp.GetSyncStatus())
		refused(t, key)
		got, err := get(key, ofConnector["conn-1"].GetId())
		require.NoError(t, err, "Syncs still reads a sync")
		assert.Equal(t, "manual", got.GetOrigin(), "as it did")
		_, err = setPermissions(t, client, as, store, agentKey, &off, nil)
		require.NoError(t, err)
	})

	t.Run("only a service credential may have it", func(t *testing.T) {
		for _, p := range []access.Principal{{Kind: access.PrincipalUser, ID: "user-9"}, {Kind: access.PrincipalTeam, ID: "team-1"}} {
			_, err := setPermissions(t, client, as, store, p, nil, &on)
			assert.Equal(t, codes.InvalidArgument, status.Code(err), p.ID)
		}
		refused(t, as(member))
	})

	resp, err := setPermissions(t, client, as, store, agentKey, nil, &on)
	require.NoError(t, err)
	assert.True(t, resp.GetSyncStatus())
	assert.False(t, resp.GetSyncs(), "it is no part of Syncs")
	listed, err := client.ListFoundryAccess(as(person), &foundryv1.ListFoundryAccessRequest{WorkspaceId: "ws-1"})
	require.NoError(t, err)
	require.Len(t, listed.GetSyncStatusOn(), 1)
	assert.Equal(t, agentKey.ID, listed.GetSyncStatusOn()[0].GetId())
	assert.Empty(t, listed.GetSyncsOn())

	t.Run("on, it lists what it holds whole, without settings", func(t *testing.T) {
		got, err := list(key)
		require.NoError(t, err)
		require.Len(t, got, 1, "not Warehouse, held in part, nor Slack, narrowed by its source, nor Payroll")
		last := got[0].GetLastSync()
		assert.Equal(t, ofConnector["conn-1"].GetId(), last.GetId())
		assert.Empty(t, last.GetOrigin(), "never who asked for it")
		// The whole of the answer: a field added to Connector stays out of it.
		assert.True(t, proto.Equal(&foundryv1.Connector{Id: "conn-1", WorkspaceId: "ws-1", Kind: "stripe", Name: "Stripe",
			CreatedAt: timestamppb.New(store.rows["conn-1"].CreatedAt), UpdatedAt: timestamppb.New(store.rows["conn-1"].UpdatedAt), LastSync: last}, got[0]), "%v", got[0])
	})

	t.Run("on, it reads those connectors' syncs", func(t *testing.T) {
		syncs, err := syncsOf(key, "conn-1")
		require.NoError(t, err)
		require.Len(t, syncs, 1)
		assert.Equal(t, foundryv1.ConnectorSyncStatus_CONNECTOR_SYNC_STATUS_QUEUED, syncs[0].GetStatus())
		assert.Empty(t, syncs[0].GetOrigin())
		got, err := get(key, syncs[0].GetId())
		require.NoError(t, err)
		assert.True(t, proto.Equal(syncs[0], got), "one sync reads as in the list")
	})

	t.Run("on, any other connector is not found", func(t *testing.T) {
		_, missing := syncsOf(key, "conn-x")
		_, missingSync := get(key, "sync-x")
		assert.Equal(t, codes.NotFound, status.Code(missing))
		for _, id := range []string{"conn-wh", "conn-slack", "conn-pg", ""} {
			_, err := syncsOf(key, id)
			assert.Equal(t, missing.Error(), err.Error(), id)
		}
		for _, id := range []string{"conn-wh", "conn-slack", "conn-pg"} {
			_, err := get(key, ofConnector[id].GetId())
			assert.Equal(t, missingSync.Error(), err.Error(), id)
		}
	})

	t.Run("on, it changes nothing and reaches no other workspace", func(t *testing.T) {
		for name, call := range map[string]func() error{
			"sync": func() error {
				_, err := client.SyncConnector(key, &foundryv1.SyncConnectorRequest{WorkspaceId: "ws-1", Id: "conn-1", FollowUp: true})
				return err
			},
			"cancel": func() error {
				_, err := client.CancelConnectorSync(key, &foundryv1.CancelConnectorSyncRequest{WorkspaceId: "ws-1", Id: ofConnector["conn-1"].GetId()})
				return err
			},
			"get": func() error {
				_, err := client.GetConnector(key, &foundryv1.GetConnectorRequest{WorkspaceId: "ws-1", Id: "conn-1"})
				return err
			},
			"update": func() error {
				_, err := client.UpdateConnector(key, &foundryv1.UpdateConnectorRequest{WorkspaceId: "ws-1", Id: "conn-1"})
				return err
			},
			"delete": func() error {
				_, err := client.DeleteConnector(key, &foundryv1.DeleteConnectorRequest{WorkspaceId: "ws-1", Id: "conn-1"})
				return err
			},
			"list elsewhere": func() error {
				_, err := client.ListConnectors(key, &foundryv1.ListConnectorsRequest{WorkspaceId: "ws-2"})
				return err
			},
			"syncs elsewhere": func() error {
				_, err := client.ListConnectorSyncs(key, &foundryv1.ListConnectorSyncsRequest{WorkspaceId: "ws-2", ConnectorId: "conn-1"})
				return err
			},
		} {
			assert.Equal(t, codes.PermissionDenied, status.Code(call()), name)
		}
	})

	t.Run("on, whose account needs signing in again is not its to read", func(t *testing.T) {
		got, err := client.ListConnectors(key, &foundryv1.ListConnectorsRequest{WorkspaceId: "ws-1", NeedsSignIn: true})
		require.NoError(t, err)
		assert.Empty(t, got.GetConnectors())
	})

	t.Run("a workspace grant holds every live connector whole but a narrowed one", func(t *testing.T) {
		store.grants = append(store.grants, foundrymodel.FoundryAccessGrant{ID: "g-ws", WorkspaceID: "ws-1", Principal: agentKey, Target: access.WorkspaceTarget()})
		t.Cleanup(func() { store.grants = store.grants[:len(store.grants)-1] })
		got, err := list(key)
		require.NoError(t, err)
		var ids []string
		for _, c := range got {
			ids = append(ids, c.GetId())
		}
		assert.ElementsMatch(t, []string{"conn-1", "conn-wh", "conn-pg"}, ids)
	})

	t.Run("its grants taken away, or it off, it reads none", func(t *testing.T) {
		held := store.grants
		store.grants = nil
		got, err := list(key)
		require.NoError(t, err)
		assert.Empty(t, got)
		_, err = syncsOf(key, "conn-1")
		assert.Equal(t, codes.NotFound, status.Code(err))
		store.grants = held
		resp, err := setPermissions(t, client, as, store, agentKey, nil, &off)
		require.NoError(t, err)
		assert.False(t, resp.GetSyncStatus())
		refused(t, key)
	})
}

// A partner app's install that sends to its API sources lists them as
// before; Sync status adds the connectors it holds whole, without settings.
func TestSourcesAndSyncStatus(t *testing.T) {
	s, store := syncsService(t)
	store.rows["conn-events"] = &foundrymodel.Connector{ID: "conn-events", WorkspaceID: "ws-1", Kind: foundrymodel.ConnectorKindEvents, Name: "Leads",
		Config: json.RawMessage(`{"description":"What sales hears"}`), CreatedAt: time.Now()}
	store.grants = append(store.grants, foundrymodel.FoundryAccessGrant{ID: "g-ev", WorkspaceID: "ws-1", Principal: agentKey, Target: access.ConnectorTarget("conn-events")})
	conn, as := served(t, s)
	client := foundryv1.NewFoundryServiceClient(conn)
	sender := agent
	sender.SendsToSources = true
	list := func(who ports.Actor) map[string]*foundryv1.Connector {
		t.Helper()
		got, err := client.ListConnectors(as(who), &foundryv1.ListConnectorsRequest{WorkspaceId: "ws-1"})
		require.NoError(t, err)
		out := map[string]*foundryv1.Connector{}
		for _, c := range got.GetConnectors() {
			out[c.GetId()] = c
		}
		return out
	}
	before := list(sender)
	require.Len(t, before, 1)
	assert.Equal(t, "What sales hears", before["conn-events"].GetConfig().GetEvents().GetDescription())

	on := true
	_, err := setPermissions(t, client, as, store, agentKey, nil, &on)
	require.NoError(t, err)
	both := list(sender)
	assert.Len(t, both, 2)
	assert.True(t, proto.Equal(before["conn-events"], both["conn-events"]), "its API source reads as before")
	assert.Nil(t, both["conn-1"].GetConfig())
	alone := list(agent)
	assert.Len(t, alone, 2)
	assert.Nil(t, alone["conn-events"].GetConfig(), "a key that doesn't send reads no settings of it")
}
