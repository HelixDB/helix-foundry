package local

import (
	"bytes"
	"context"
	"database/sql"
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

	"github.com/helixdb/helix-foundry/backend/api"
	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/local/directory"
	directoryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/directory/v1"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// deleteFixture is a standalone install's front end, its directory and
// Foundry's API, as cmd/foundry serves them, on a fresh database.
type deleteFixture struct {
	st        store.Store
	dir       *directory.Store
	foundry   foundryv1.FoundryServiceClient
	directory directoryv1.DirectoryServiceClient
	owner     context.Context
}

func newDeleteFixture(t *testing.T) deleteFixture {
	t.Helper()
	db := freshDB(t)
	ctx := context.Background()
	require.NoError(t, Migrate(ctx, db))
	dir := directory.NewStore(db)
	require.NoError(t, dir.SeedOwner(ctx))
	st := store.NewMySQL(db, Workspaces{})
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	auth, err := NewAuthenticator(token, dir, st, logger)
	require.NoError(t, err)
	cfg := config.Defaults()
	cfg.Host.Local = true
	cfg.Foundry.Connectors.CurrentKeyID = "k1"
	cfg.Foundry.Connectors.CurrentKey = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	svc, err := api.New(api.Deps{Cfg: &cfg, DB: st, Logger: logger, People: People{Directory: dir}, Databases: Databases{Directory: dir}})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, svc.Close()) })
	server := grpc.NewServer(grpc.UnaryInterceptor(auth.Unary()))
	svc.Register(server)
	directorySvc := directory.NewService(dir, "http://helix", http.DefaultClient)
	directorySvc.EnableDeletes(FoundryWorkspaces{Store: st})
	directoryv1.RegisterDirectoryServiceServer(server, directorySvc)
	listener := bufconn.Listen(1 << 20)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient("passthrough:///delete", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })
	return deleteFixture{st: st, dir: dir, foundry: foundryv1.NewFoundryServiceClient(conn),
		directory: directoryv1.NewDirectoryServiceClient(conn), owner: metadata.NewOutgoingContext(ctx, metadata.Pairs("authorization", "Bearer "+token))}
}

// workspace makes a workspace through the API, as the site does, with a
// Stripe connector named "Stripe".
func (f deleteFixture) workspace(t *testing.T, slug string) (workspaceID, connectorID string) {
	t.Helper()
	w, err := f.directory.CreateWorkspace(f.owner, &directoryv1.CreateWorkspaceRequest{Slug: slug, Region: directory.Region})
	require.NoError(t, err)
	connectorID = id.New()
	require.NoError(t, f.st.CreateConnector(context.Background(), &model.Connector{ID: connectorID, WorkspaceID: w.GetId(), Kind: "stripe",
		Name: "Stripe", Config: json.RawMessage(`{}`), SecretCiphertext: []byte("sealed"), SecretKeyID: "k1"}))
	return w.GetId(), connectorID
}

// The issue's acceptance case: two disposable workspaces with connectors
// of one name; the owner deletes one; its connector syncs no more and is
// gone, the other workspace and its connector are as they were, and no
// agent's key can delete a workspace.
func TestDeleteWorkspace(t *testing.T) {
	f := newDeleteFixture(t)
	ctx := context.Background()
	gone, goneConnector := f.workspace(t, "connector-test-1")
	kept, keptConnector := f.workspace(t, "connector-test-2")
	keptBefore, err := f.st.GetConnector(ctx, kept, keptConnector)
	require.NoError(t, err)

	// Neither workspace's agent key may delete a workspace, its own or another.
	for _, ws := range []string{gone, kept} {
		made, err := f.directory.CreateServiceCredential(f.owner, &directoryv1.CreateServiceCredentialRequest{WorkspaceId: ws, Name: "Agent"})
		require.NoError(t, err)
		key := metadata.NewOutgoingContext(ctx, metadata.Pairs("authorization", "Bearer "+made.GetToken()))
		for _, target := range []string{gone, kept} {
			_, err := f.directory.DeleteWorkspace(key, &directoryv1.DeleteWorkspaceRequest{Id: target})
			require.Equal(t, codes.PermissionDenied, status.Code(err), "a key of %s deleting %s", ws, target)
		}
	}
	// Nor may a caller without the site token.
	_, err = f.directory.DeleteWorkspace(metadata.NewOutgoingContext(ctx, metadata.Pairs("authorization", "Bearer not-the-token")),
		&directoryv1.DeleteWorkspaceRequest{Id: gone})
	require.Equal(t, codes.Unauthenticated, status.Code(err))

	deleted, err := f.directory.DeleteWorkspace(f.owner, &directoryv1.DeleteWorkspaceRequest{Id: gone})
	require.NoError(t, err)
	require.Equal(t, gone, deleted.GetId())
	require.Equal(t, "connector-test-1", deleted.GetSlug())
	require.Equal(t, directoryv1.ResourceStatus_RESOURCE_STATUS_DELETED, deleted.GetStatus())
	require.NotNil(t, deleted.GetTimestamps().GetDeletedAt())

	// Its connector can't sync, by the API or by Foundry's own syncer and
	// scheduler: it is deleted, and so is the workspace.
	_, err = f.foundry.SyncConnector(f.owner, &foundryv1.SyncConnectorRequest{WorkspaceId: gone, Id: goneConnector})
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	_, err = f.foundry.ListConnectors(f.owner, &foundryv1.ListConnectorsRequest{WorkspaceId: gone})
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	_, err = f.st.GetConnector(ctx, gone, goneConnector)
	require.ErrorIs(t, err, store.ErrNotFound)
	deleting, err := f.st.WorkspaceDeleting(ctx, gone)
	require.NoError(t, err)
	require.True(t, deleting)
	_, err = f.foundry.GetFoundryAI(f.owner, &foundryv1.GetFoundryAIRequest{WorkspaceId: gone})
	require.Equal(t, codes.PermissionDenied, status.Code(err), "every call naming it is refused")

	// The other workspace is listed alone and works: its connector, of the
	// same name, is as it was and syncs.
	list, err := f.directory.ListWorkspaces(f.owner, &directoryv1.ListWorkspacesRequest{})
	require.NoError(t, err)
	require.Len(t, list.GetWorkspaces(), 1)
	require.Equal(t, kept, list.GetWorkspaces()[0].GetId())
	keptAfter, err := f.st.GetConnector(ctx, kept, keptConnector)
	require.NoError(t, err)
	require.Equal(t, keptBefore.Name, keptAfter.Name)
	require.Equal(t, keptBefore.SyncEverySeconds, keptAfter.SyncEverySeconds)
	require.Equal(t, keptBefore.NextSyncAt, keptAfter.NextSyncAt, "its schedule is untouched")
	connectors, err := f.foundry.ListConnectors(f.owner, &foundryv1.ListConnectorsRequest{WorkspaceId: kept})
	require.NoError(t, err)
	require.Len(t, connectors.GetConnectors(), 1)
	require.Equal(t, "Stripe", connectors.GetConnectors()[0].GetName())
	synced, err := f.foundry.SyncConnector(f.owner, &foundryv1.SyncConnectorRequest{WorkspaceId: kept, Id: keptConnector})
	require.NoError(t, err)
	require.Equal(t, keptConnector, synced.GetSync().GetConnectorId())

	// Deleting it again is refused; its slug is free for a new workspace.
	_, err = f.directory.DeleteWorkspace(f.owner, &directoryv1.DeleteWorkspaceRequest{Id: gone})
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
	again, err := f.directory.CreateWorkspace(f.owner, &directoryv1.CreateWorkspaceRequest{Slug: "connector-test-1", Region: directory.Region})
	require.NoError(t, err)
	require.NotEqual(t, gone, again.GetId())

	// While the kept workspace's sync is queued, deleting it is refused,
	// and changes nothing.
	_, err = f.directory.DeleteWorkspace(f.owner, &directoryv1.DeleteWorkspaceRequest{Id: kept})
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
	require.Contains(t, status.Convert(err).Message(), `"Stripe" is queued or running`)
	deleting, err = f.st.WorkspaceDeleting(ctx, kept)
	require.NoError(t, err)
	require.False(t, deleting)
}

// A workspace holding an ontology, or a deleted one still deleting what its
// loads wrote to the install's one HelixDB, isn't deleted: the ontology's
// own delete removes that data.
func TestDeleteWorkspaceWaitsForItsOntologies(t *testing.T) {
	f := newDeleteFixture(t)
	ctx := context.Background()
	ws, _ := f.workspace(t, "with-ontology")
	project, err := f.dir.CreateProject(ctx, ws, "default", "Default")
	require.NoError(t, err)
	tenant, err := f.dir.CreateTenant(ctx, project, "sales", "sales")
	require.NoError(t, err)
	o := &model.FoundryOntology{ID: id.New(), WorkspaceID: ws, Name: "Sales graph", ProjectID: project.ID, TenantID: tenant.ID, ClientToken: "ontology"}
	require.NoError(t, f.st.CreateFoundryOntology(ctx, o))

	refused := func(why string) {
		t.Helper()
		_, err := f.directory.DeleteWorkspace(f.owner, &directoryv1.DeleteWorkspaceRequest{Id: ws})
		require.Equal(t, codes.FailedPrecondition, status.Code(err))
		require.Contains(t, status.Convert(err).Message(), why)
		deleting, err := f.st.WorkspaceDeleting(ctx, ws)
		require.NoError(t, err)
		require.False(t, deleting, "a refused delete changes nothing")
		connectors, err := f.st.ListConnectors(ctx, ws)
		require.NoError(t, err)
		require.Len(t, connectors, 1)
	}
	refused(`such as "Sales graph": delete them first`)

	// Deleted with a load, it holds its database until that load's data is
	// deleted.
	v := &model.OntologyVersion{ID: id.New(), WorkspaceID: ws, OntologyID: o.ID, Source: model.OntologySourceGenerated,
		Format: model.OntologyFormatAgentBundle, Definition: json.RawMessage(`{}`), DocumentSetIDs: &[]string{}}
	require.NoError(t, f.st.CreateOntologyVersion(ctx, v))
	load, loadToken := id.New(), "load"
	require.NoError(t, f.st.CreateFoundryLoad(ctx, &model.FoundryGraphJob{ID: load, WorkspaceID: ws, OntologyID: o.ID, VersionID: v.ID, LoadID: load,
		Kind: model.FoundryGraphJobLoad, Phase: model.FoundryGraphJobProvisioning, ClientToken: &loadToken}))
	_, err = f.foundry.DeleteFoundryOntology(f.owner, &foundryv1.DeleteFoundryOntologyRequest{WorkspaceId: ws, OntologyId: o.ID})
	require.NoError(t, err)
	refused("still deleting what their loads wrote")

	// Once the graph worker has deleted the load's data, nothing holds the
	// database, and the workspace goes, with its connector.
	job, err := f.st.ClaimFoundryGraphJob(ctx, "w", time.Minute)
	require.NoError(t, err)
	require.NotNil(t, job)
	require.Equal(t, model.FoundryGraphJobDelete, job.Kind)
	_, err = f.st.FinishFoundryGraphJob(ctx, job.ID, "w", model.FoundryGraphJobOutcome{Status: model.FoundryGraphJobSucceeded,
		Next: model.FoundryGraphNext{ExtractID: id.New(), DeleteID: id.New(), ResendID: id.New(), RetainLoads: 5}})
	require.NoError(t, err)
	_, err = f.st.GetFoundryOntologyByTenant(ctx, tenant.ID)
	require.ErrorIs(t, err, store.ErrNotFound)

	deleted, err := f.directory.DeleteWorkspace(f.owner, &directoryv1.DeleteWorkspaceRequest{Id: ws})
	require.NoError(t, err)
	require.Equal(t, directoryv1.ResourceStatus_RESOURCE_STATUS_DELETED, deleted.GetStatus())
	connectors, err := f.st.ListConnectors(ctx, ws)
	require.NoError(t, err)
	require.Empty(t, connectors)
}

// A delete that stopped once the workspace was marked deleting (a sync that
// started meanwhile was still live) goes on when it is sent again.
func TestDeleteWorkspaceGoesOn(t *testing.T) {
	f := newDeleteFixture(t)
	ctx := context.Background()
	ws, connector := f.workspace(t, "half-deleted")
	_, err := f.dir.StartDeletingWorkspace(ctx, ws, func(*sql.Tx, []string) error { return nil })
	require.NoError(t, err)
	// A workspace being deleted is gone from lists, though its delete isn't
	// done.
	list, err := f.directory.ListWorkspaces(f.owner, &directoryv1.ListWorkspacesRequest{})
	require.NoError(t, err)
	require.Empty(t, list.GetWorkspaces())

	deleted, err := f.directory.DeleteWorkspace(f.owner, &directoryv1.DeleteWorkspaceRequest{Id: ws})
	require.NoError(t, err)
	require.Equal(t, directoryv1.ResourceStatus_RESOURCE_STATUS_DELETED, deleted.GetStatus())
	_, err = f.st.GetConnector(ctx, ws, connector)
	require.ErrorIs(t, err, store.ErrNotFound)
}
