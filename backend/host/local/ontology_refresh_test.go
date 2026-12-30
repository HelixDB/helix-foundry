package local

import (
	"context"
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
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// The owner holds one ontology's refreshes through the install's API, as
// local/README.md says: off forgets the refresh a sync owed it and later
// syncs owe it none, while another ontology reading the same table refreshes
// as before; on again, the next sync owes it one. An agent's key can't
// change it.
func TestOwnerHoldsAnOntologysRefreshes(t *testing.T) {
	f := newRebuildFixture(t)
	ctx := context.Background()
	reads := func(tag string) string {
		o := f.ontology(t, tag, false)
		input, err := json.Marshal(model.OntologyGenerationInput{Tables: []model.OntologyGenerationTable{{ConnectorID: tagID("FC"), Table: "orders"}}})
		require.NoError(t, err)
		_, err = f.db.Exec(`INSERT INTO foundry_ontology_generations (id, workspace_id, ontology_id, status, input) VALUES (?, ?, ?, 'succeeded', ?)`,
			tagID("FG"+tag), f.ws, o, string(input))
		require.NoError(t, err)
		_, err = f.db.Exec(`UPDATE foundry_ontology_versions SET generation_id = ? WHERE id = ?`, tagID("FG"+tag), tagID("FV"+tag))
		require.NoError(t, err)
		return o
	}
	held, other := reads("A"), reads("B")
	synced := func() {
		t.Helper()
		require.NoError(t, f.st.OweFoundryRefreshes(ctx, f.ws, tagID("FC"), "", []string{"orders"}, 0))
	}
	due := func() []string {
		t.Helper()
		// Due at the sync's own time: a moment later, as the sync worker reads it.
		time.Sleep(10 * time.Millisecond)
		list, err := f.st.ListDueFoundryRefreshes(ctx, time.Time{}, "", 10)
		require.NoError(t, err)
		ids := []string{}
		for _, o := range list {
			ids = append(ids, o.ID)
		}
		return ids
	}
	synced()
	require.ElementsMatch(t, []string{held, other}, due(), "a changed table owes both a refresh")

	dir := directory.NewStore(f.db)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	auth, err := NewAuthenticator(token, dir, f.st, logger)
	require.NoError(t, err)
	cfg := config.Defaults()
	cfg.Host.Local = true
	svc, err := api.New(api.Deps{Cfg: &cfg, DB: f.st, Logger: logger, People: People{Directory: dir}, Databases: Databases{Directory: dir}})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, svc.Close()) })
	server := grpc.NewServer(grpc.UnaryInterceptor(auth.Unary()))
	svc.Register(server)
	directoryv1.RegisterDirectoryServiceServer(server, directory.NewService(dir, "http://helix", http.DefaultClient))
	listener := bufconn.Listen(1 << 20)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient("passthrough:///refresh", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })
	client := foundryv1.NewFoundryServiceClient(conn)
	owner := metadata.NewOutgoingContext(ctx, metadata.Pairs("authorization", "Bearer "+token))
	set := func(caller context.Context, ontologyID string, on bool) (*foundryv1.FoundryOntology, error) {
		resp, err := client.UpdateFoundryOntology(caller, &foundryv1.UpdateFoundryOntologyRequest{WorkspaceId: f.ws, OntologyId: ontologyID, AutoRefresh: &on})
		return resp.GetOntology(), err
	}

	// An agent's key reads the ontology and can't change its refresh.
	made, err := directoryv1.NewDirectoryServiceClient(conn).CreateServiceCredential(owner,
		&directoryv1.CreateServiceCredentialRequest{WorkspaceId: f.ws, Name: "Reader"})
	require.NoError(t, err)
	_, err = set(metadata.NewOutgoingContext(ctx, metadata.Pairs("authorization", "Bearer "+made.GetToken())), held, false)
	require.Equal(t, codes.PermissionDenied, status.Code(err), "a key: %v", err)
	// Nothing to change, an unknown ontology and another workspace's are refused.
	_, err = client.UpdateFoundryOntology(owner, &foundryv1.UpdateFoundryOntologyRequest{WorkspaceId: f.ws, OntologyId: held})
	require.Equal(t, codes.InvalidArgument, status.Code(err), "no auto_refresh: %v", err)
	_, err = set(owner, id.New(), false)
	require.Equal(t, codes.NotFound, status.Code(err), "an unknown ontology: %v", err)
	_, err = client.UpdateFoundryOntology(owner, &foundryv1.UpdateFoundryOntologyRequest{WorkspaceId: id.New(), OntologyId: held, AutoRefresh: new(bool)})
	require.Equal(t, codes.NotFound, status.Code(err), "another workspace: %v", err)

	// Off: the owed refresh is forgotten, and a sync owes it none.
	got, err := set(owner, held, false)
	require.NoError(t, err)
	require.False(t, got.GetAutoRefresh())
	require.Nil(t, got.GetRefreshDueAt(), "off forgets the owed refresh")
	read, err := client.GetFoundryOntology(owner, &foundryv1.GetFoundryOntologyRequest{WorkspaceId: f.ws, OntologyId: held})
	require.NoError(t, err)
	require.False(t, read.GetOntology().GetAutoRefresh())
	require.Equal(t, []string{other}, due())
	synced()
	require.Equal(t, []string{other}, due(), "a later sync owes the held ontology nothing")
	queued, err := f.st.QueueFoundryRefresh(ctx, f.ws, held, &model.FoundryGraphJob{ID: id.New(), Kind: model.FoundryGraphJobLoad})
	require.NoError(t, err)
	require.False(t, queued, "the held ontology queues no refresh")
	job, _ := f.live(t, held)
	require.Empty(t, job)
	queued, err = f.st.QueueFoundryRefresh(ctx, f.ws, other, &model.FoundryGraphJob{ID: id.New(), Kind: model.FoundryGraphJobLoad})
	require.NoError(t, err)
	require.True(t, queued, "the other ontology refreshes as before")
	read, err = client.GetFoundryOntology(owner, &foundryv1.GetFoundryOntologyRequest{WorkspaceId: f.ws, OntologyId: other})
	require.NoError(t, err)
	require.True(t, read.GetOntology().GetAutoRefresh())

	// On again: it owes nothing until the next sync, which owes it a refresh.
	got, err = set(owner, held, true)
	require.NoError(t, err)
	require.True(t, got.GetAutoRefresh())
	require.Nil(t, got.GetRefreshDueAt(), "turning it on owes nothing by itself")
	synced()
	require.Contains(t, due(), held, "on again, a sync owes it a refresh")
}
