package api

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

// Subgraph grant saves on the store itself (the test MySQL server): what
// the API checks before the transaction and what the store refuses in it
// say the same things the fake does, and a grant kept since its ontology
// stopped being loaded is listed with its state and survives a save that
// doesn't name it.
func TestSubgraphGrantsOnTheStore(t *testing.T) {
	db, st := auditTxStore(t)
	ctx := context.Background()
	ws := id.New()
	_, err := db.Exec(`INSERT INTO workspaces (id) VALUES (?)`, ws)
	require.NoError(t, err)
	o := &foundrymodel.FoundryOntology{ID: id.New(), WorkspaceID: ws, Name: "Split", ProjectID: id.New(), TenantID: id.New(), ClientToken: id.New()}
	require.NoError(t, st.CreateFoundryOntology(ctx, o))
	s, _ := accessService(t)
	s.deps.DB = st
	s.deps.Cfg.Foundry.Ontology.SplitSubgraphs = true
	key := access.Principal{Kind: access.PrincipalServiceCredential, ID: id.New()}
	save := func(list *foundryv1.FoundrySubgraphGrantList, targets ...*foundryv1.FoundryAccessTarget) (*foundryv1.SetFoundryAccessGrantsResponse, error) {
		return s.SetFoundryAccessGrants(ports.WithActor(ctx, person), &foundryv1.SetFoundryAccessGrantsRequest{WorkspaceId: ws,
			Principal: principalToProto(key), Targets: targets, SubgraphGrants: list})
	}
	held := func() []foundrymodel.FoundryAccessSubgraphGrant {
		rows, err := st.ListFoundryAccessSubgraphGrants(ctx, ws, []access.Principal{key})
		require.NoError(t, err)
		return rows
	}

	_, err = save(sgRefs(o.ID + "/billing"))
	assert.Equal(t, "FOUNDRY_SUBGRAPH_NOT_LOADED", reason(err), "no current load")
	assert.Equal(t, `the ontology's current load has no subgraph "billing"`, status.Convert(err).Message())
	_, err = save(sgRefs(id.New() + "/billing"))
	assert.Equal(t, codes.NotFound, status.Code(err))
	assert.Equal(t, ontologyGoneWords, status.Convert(err).Message())
	assert.Empty(t, held())

	// A grant made while the ontology was loaded, kept since.
	require.NoError(t, st.SetFoundryAccessSubgraphGrants(ctx, ws, key, []foundrymodel.SubgraphRef{{OntologyID: o.ID, Subgraph: "billing"}}, nil))
	listed, err := s.ListFoundryAccess(ports.WithActor(ctx, person), &foundryv1.ListFoundryAccessRequest{WorkspaceId: ws})
	require.NoError(t, err)
	require.Len(t, listed.GetSubgraphGrants(), 1)
	assert.Equal(t, foundryv1.FoundrySubgraphGrantState_FOUNDRY_SUBGRAPH_GRANT_STATE_NO_CURRENT_LOAD, listed.GetSubgraphGrants()[0].GetState())
	assert.Equal(t, "KIND_SERVICE_CREDENTIAL", listed.GetSubgraphGrants()[0].GetPrincipal().GetKind().String())

	_, err = save(nil)
	require.NoError(t, err)
	assert.Len(t, held(), 1, "a save without the list leaves it")
	s.deps.Cfg.Foundry.Ontology.SplitSubgraphs = false
	got, err := save(sgRefs(o.ID + "/billing"))
	require.NoError(t, err, "a kept grant is never checked again")
	assert.Len(t, got.GetSubgraphGrants(), 1)
	_, err = save(nil, &foundryv1.FoundryAccessTarget{Kind: foundryv1.FoundryAccessTarget_KIND_CONNECTOR, ConnectorId: id.New()})
	assert.Equal(t, codes.NotFound, status.Code(err))
	assert.Equal(t, "a connector or document set to grant is not in the workspace", status.Convert(err).Message())

	// An empty list takes it away, splitting off or not.
	got, err = save(sgRefs())
	require.NoError(t, err)
	assert.Empty(t, got.GetSubgraphGrants())
	assert.Empty(t, held())

	// The ontology deleted takes its grants with it, and granting it again
	// is refused in the ontology's words.
	s.deps.Cfg.Foundry.Ontology.SplitSubgraphs = true
	require.NoError(t, st.SetFoundryAccessSubgraphGrants(ctx, ws, key, []foundrymodel.SubgraphRef{{OntologyID: o.ID, Subgraph: "billing"}}, nil))
	require.NoError(t, st.DeleteFoundryOntology(ctx, ws, o.ID, id.New()))
	assert.Empty(t, held())
	_, err = save(sgRefs(o.ID + "/billing"))
	assert.Equal(t, codes.NotFound, status.Code(err))
	assert.Equal(t, ontologyGoneWords, status.Convert(err).Message())
}
