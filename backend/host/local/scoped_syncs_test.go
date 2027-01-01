package local

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/host/local/directory"
	directoryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/directory/v1"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/server/api"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// A publisher's scoped credential (local/README.md, "Start a sync from your
// own pipeline") syncs the connection it holds whole once its Syncs
// permission is on, through the install's real authentication and access
// check, and nothing more: not another connection, not the list of syncs,
// not once the permission is off or the credential revoked.
func TestScopedCredentialSyncs(t *testing.T) {
	db := freshDB(t)
	ctx := context.Background()
	require.NoError(t, Migrate(ctx, db))
	dir := directory.NewStore(db)
	require.NoError(t, dir.SeedOwner(ctx))
	ws := id.New()
	require.NoError(t, dir.CreateWorkspace(ctx, directory.Workspace{ID: ws, Slug: "publisher", DisplayName: "Publisher", Region: directory.Region}))
	st := store.NewMySQL(db, Workspaces{})
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	auth, err := NewAuthenticator(token, dir, st, logger)
	require.NoError(t, err)
	cfg := config.Defaults()
	cfg.Host.Local = true
	cfg.Foundry.Connectors.CurrentKeyID = "k1"
	cfg.Foundry.Connectors.CurrentKey = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	cfg.Foundry.Connectors.Kinds = []string{"stripe"}
	svc, err := api.New(api.Deps{Cfg: &cfg, DB: st, Logger: logger, People: People{Directory: dir}, Databases: Databases{Directory: dir}})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, svc.Close()) })
	server := grpc.NewServer(grpc.UnaryInterceptor(auth.Unary()))
	svc.Register(server)
	directoryv1.RegisterDirectoryServiceServer(server, directory.NewService(dir, "http://helix", http.DefaultClient))
	listener := bufconn.Listen(1 << 20)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient("passthrough:///syncs", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })
	client := foundryv1.NewFoundryServiceClient(conn)
	directoryClient := directoryv1.NewDirectoryServiceClient(conn)
	owner := metadata.NewOutgoingContext(ctx, metadata.Pairs("authorization", "Bearer "+token))

	made, err := directoryClient.CreateServiceCredential(owner, &directoryv1.CreateServiceCredentialRequest{WorkspaceId: ws, Name: "Publisher"})
	require.NoError(t, err)
	key := metadata.NewOutgoingContext(ctx, metadata.Pairs("authorization", "Bearer "+made.GetToken()))
	principal := &foundryv1.FoundryPrincipal{Kind: foundryv1.FoundryPrincipal_KIND_SERVICE_CREDENTIAL, Id: made.GetCredential().GetId()}
	warehouse, other := id.New(), id.New()
	for _, c := range []string{warehouse, other} {
		require.NoError(t, st.CreateConnector(ctx, &model.Connector{ID: c, WorkspaceID: ws, Kind: "stripe", Name: "Warehouse " + c[:4], Config: json.RawMessage(`{}`),
			SecretCiphertext: []byte("sealed"), SecretKeyID: "k1"}))
	}
	follow := &foundryv1.SyncConnectorRequest{WorkspaceId: ws, Id: warehouse, Full: true, FollowUp: true}
	on, off := true, false
	grant := func(syncs *bool) *foundryv1.SetFoundryAccessGrantsResponse {
		t.Helper()
		resp, err := client.SetFoundryAccessGrants(owner, &foundryv1.SetFoundryAccessGrantsRequest{WorkspaceId: ws, Principal: principal,
			Targets: []*foundryv1.FoundryAccessTarget{{Kind: foundryv1.FoundryAccessTarget_KIND_CONNECTOR, ConnectorId: warehouse}}, Syncs: syncs})
		require.NoError(t, err)
		return resp
	}

	require.False(t, grant(nil).GetSyncs(), "a new credential may not sync")
	_, err = client.SyncConnector(key, follow)
	require.Equal(t, codes.PermissionDenied, status.Code(err), "Syncs is off until an owner turns it on")

	require.True(t, grant(&on).GetSyncs())
	synced, err := client.SyncConnector(key, follow)
	require.NoError(t, err)
	require.Equal(t, warehouse, synced.GetSync().GetConnectorId())
	require.Equal(t, "full", synced.GetSync().GetMode())
	again, err := client.SyncConnector(key, follow)
	require.NoError(t, err)
	require.Equal(t, synced.GetSync().GetId(), again.GetSync().GetId(), "a sync that hasn't started answers every request")
	_, err = client.SyncConnector(key, &foundryv1.SyncConnectorRequest{WorkspaceId: ws, Id: warehouse})
	require.Equal(t, codes.AlreadyExists, status.Code(err), "without followUp a live sync still refuses")
	read, err := client.GetConnectorSync(key, &foundryv1.GetConnectorSyncRequest{WorkspaceId: ws, Id: synced.GetSync().GetId()})
	require.NoError(t, err)
	require.Equal(t, foundryv1.ConnectorSyncStatus_CONNECTOR_SYNC_STATUS_QUEUED, read.GetSync().GetStatus())

	// Once the sync has started reading, a request gets the follow-up.
	claimed, err := st.ClaimConnectorSync(ctx, "worker", time.Minute, 1)
	require.NoError(t, err)
	require.Equal(t, synced.GetSync().GetId(), claimed.ID)
	followUp, err := client.SyncConnector(key, follow)
	require.NoError(t, err)
	require.NotEqual(t, synced.GetSync().GetId(), followUp.GetSync().GetId())
	_, err = client.GetConnectorSync(key, &foundryv1.GetConnectorSyncRequest{WorkspaceId: ws, Id: followUp.GetSync().GetId()})
	require.NoError(t, err)

	_, err = client.SyncConnector(key, &foundryv1.SyncConnectorRequest{WorkspaceId: ws, Id: other, FollowUp: true})
	require.Equal(t, codes.NotFound, status.Code(err), "a connection it doesn't hold")
	ownerSync, err := client.SyncConnector(owner, &foundryv1.SyncConnectorRequest{WorkspaceId: ws, Id: other})
	require.NoError(t, err)
	_, err = client.GetConnectorSync(key, &foundryv1.GetConnectorSyncRequest{WorkspaceId: ws, Id: ownerSync.GetSync().GetId()})
	require.Equal(t, codes.NotFound, status.Code(err), "another connection's sync")
	_, err = client.ListConnectorSyncs(key, &foundryv1.ListConnectorSyncsRequest{WorkspaceId: ws, ConnectorId: warehouse})
	require.Equal(t, codes.PermissionDenied, status.Code(err), "never the list, which Sync status gives")

	require.False(t, grant(&off).GetSyncs())
	_, err = client.SyncConnector(key, follow)
	require.Equal(t, codes.PermissionDenied, status.Code(err), "off again")

	// Sync status alone reads the connection it holds and its syncs, and
	// starts and cancels none.
	statusOnly, err := client.SetFoundryAccessGrants(owner, &foundryv1.SetFoundryAccessGrantsRequest{WorkspaceId: ws, Principal: principal,
		Targets: []*foundryv1.FoundryAccessTarget{{Kind: foundryv1.FoundryAccessTarget_KIND_CONNECTOR, ConnectorId: warehouse}}, SyncStatus: &on})
	require.NoError(t, err)
	require.True(t, statusOnly.GetSyncStatus())
	require.False(t, statusOnly.GetSyncs())
	connectors, err := client.ListConnectors(key, &foundryv1.ListConnectorsRequest{WorkspaceId: ws})
	require.NoError(t, err)
	require.Len(t, connectors.GetConnectors(), 1)
	require.Equal(t, warehouse, connectors.GetConnectors()[0].GetId())
	require.Equal(t, followUp.GetSync().GetId(), connectors.GetConnectors()[0].GetLastSync().GetId())
	require.Nil(t, connectors.GetConnectors()[0].GetConfig())
	history, err := client.ListConnectorSyncs(key, &foundryv1.ListConnectorSyncsRequest{WorkspaceId: ws, ConnectorId: warehouse})
	require.NoError(t, err)
	require.Len(t, history.GetSyncs(), 2)
	_, err = client.ListConnectorSyncs(key, &foundryv1.ListConnectorSyncsRequest{WorkspaceId: ws, ConnectorId: other})
	require.Equal(t, codes.NotFound, status.Code(err), "a connection it doesn't hold")
	_, err = client.SyncConnector(key, follow)
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	_, err = client.CancelConnectorSync(key, &foundryv1.CancelConnectorSyncRequest{WorkspaceId: ws, Id: followUp.GetSync().GetId()})
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	require.True(t, grant(&on).GetSyncs())
	_, err = directoryClient.RevokeServiceCredential(owner, &directoryv1.RevokeServiceCredentialRequest{WorkspaceId: ws, Id: principal.GetId()})
	require.NoError(t, err)
	_, err = client.SyncConnector(key, follow)
	require.Equal(t, codes.Unauthenticated, status.Code(err))
	var left int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM foundry_access_syncs_on WHERE principal_id=?) + (SELECT COUNT(*) FROM foundry_access_sync_status_on WHERE principal_id=?)`,
		principal.GetId(), principal.GetId()).Scan(&left))
	require.Zero(t, left, "revoking the credential takes its permissions away")
}
