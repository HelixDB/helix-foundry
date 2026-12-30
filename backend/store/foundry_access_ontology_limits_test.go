package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

// A principal's ontology limit names live ontologies of the workspace when
// they are added, keeps those deleted since, is never emptied into no limit,
// and is taken away only by lifting it or revoking the principal.
func TestFoundryAccessOntologyLimits(t *testing.T) {
	ctx := context.Background()
	f := newFoundryFixture(t, "AOL")
	ws, first := f.ontology.WorkspaceID, f.ontology.ID
	second := sampleOntology(t, f.db, ws, "AOL-2").ID
	elsewhere := sampleOntology(t, f.db, id26("AOL-ELSEWHERE"), "AOL-ELSE").ID
	agent := access.Principal{Kind: access.PrincipalServiceCredential, ID: id26("SC-AOL")}
	user := access.Principal{Kind: access.PrincipalUser, ID: id26("U-AOL")}
	team := access.Principal{Kind: access.PrincipalTeam, ID: id26("TEAM-AOL")}
	by := id26("U-AOL-ADMIN")
	limitOf := func(p access.Principal) (model.FoundryAccessOntologyLimit, bool) {
		t.Helper()
		limits, err := f.db.ListFoundryAccessOntologyLimits(ctx, ws)
		require.NoError(t, err)
		for _, l := range limits {
			if l.Principal == p {
				return l, true
			}
		}
		return model.FoundryAccessOntologyLimit{}, false
	}

	_, limited := limitOf(agent)
	assert.False(t, limited, "none until set")
	require.NoError(t, f.db.LimitFoundryAccessOntologies(ctx, ws, agent, []string{second, first, second}, &by))
	was, limited := limitOf(agent)
	assert.True(t, limited)
	assert.ElementsMatch(t, []string{first, second}, was.OntologyIDs, "each once")
	others, err := f.db.ListFoundryAccessOntologyLimits(ctx, id26("AOL-OTHER"))
	require.NoError(t, err)
	assert.Empty(t, others, "another workspace's")
	_, limited = limitOf(user)
	assert.False(t, limited, "another principal's")

	for name, id := range map[string]string{"another workspace's": elsewhere, "no such": id26("NOPE")} {
		assert.ErrorIs(t, f.db.LimitFoundryAccessOntologies(ctx, ws, agent, []string{first, id}, nil), store.ErrOntologyNotFound, name)
	}
	kept, _ := limitOf(agent)
	assert.Equal(t, was, kept, "a refused limit writes nothing")

	// Only taking an ontology away moves NarrowedAt.
	time.Sleep(2 * time.Millisecond)
	require.NoError(t, f.db.LimitFoundryAccessOntologies(ctx, ws, agent, []string{first}, nil))
	narrowed, _ := limitOf(agent)
	assert.Equal(t, []string{first}, narrowed.OntologyIDs)
	assert.True(t, narrowed.NarrowedAt.After(was.NarrowedAt))
	require.NoError(t, f.db.LimitFoundryAccessOntologies(ctx, ws, agent, []string{first, second}, nil))
	widened, _ := limitOf(agent)
	assert.Equal(t, narrowed.NarrowedAt, widened.NarrowedAt)

	// A deleted ontology stays named, so the limit still holds, and may be kept, not added.
	require.NoError(t, f.db.LimitFoundryAccessOntologies(ctx, ws, agent, []string{first}, nil))
	require.NoError(t, f.db.LimitFoundryAccessOntologies(ctx, ws, user, nil, &by))
	require.NoError(t, f.db.DeleteFoundryOntology(ctx, ws, first, id26("FJ-AOL-GONE")))
	gone, limited := limitOf(agent)
	assert.True(t, limited)
	assert.Equal(t, []string{first}, gone.OntologyIDs)
	require.NoError(t, f.db.LimitFoundryAccessOntologies(ctx, ws, agent, []string{first, second}, nil), "kept")
	assert.ErrorIs(t, f.db.LimitFoundryAccessOntologies(ctx, ws, user, []string{first}, nil), store.ErrOntologyNotFound, "added")
	none, limited := limitOf(user)
	assert.True(t, limited, "a limit to no ontology is a limit")
	assert.Empty(t, none.OntologyIDs)

	for _, p := range []access.Principal{team, {Kind: access.PrincipalServiceCredential}} {
		assert.Error(t, f.db.LimitFoundryAccessOntologies(ctx, ws, p, []string{second}, nil), "%+v can't have one", p)
		require.NoError(t, f.db.UnlimitFoundryAccessOntologies(ctx, ws, p), "%+v: lifting is always allowed", p)
	}

	// Leaving the workspace keeps a member's limit, as their restriction.
	require.NoError(t, f.db.RemoveFoundryAccessMember(ctx, ws, user.ID))
	_, limited = limitOf(user)
	assert.True(t, limited)
	require.NoError(t, f.db.UnlimitFoundryAccessOntologies(ctx, ws, user))
	_, limited = limitOf(user)
	assert.False(t, limited)
	require.NoError(t, f.db.DeleteFoundryAccessPrincipal(ctx, ws, agent))
	_, limited = limitOf(agent)
	assert.False(t, limited, "revoking the credential takes it away")
}

// The Sync status permission is off for every principal until turned on,
// only a service credential may have it (the table's check), it leaves the
// Syncs permission alone, and revoking the credential takes it away.
func TestFoundryAccessSyncStatusOn(t *testing.T) {
	ctx := context.Background()
	f := newFoundryFixture(t, "ASS")
	ws := f.ontology.WorkspaceID
	agent := access.Principal{Kind: access.PrincipalServiceCredential, ID: id26("SC-ASS")}
	other := access.Principal{Kind: access.PrincipalServiceCredential, ID: id26("SC-ASS-2")}
	user := access.Principal{Kind: access.PrincipalUser, ID: id26("U-ASS")}
	on := func(principals ...access.Principal) []access.Principal {
		t.Helper()
		out, err := f.db.ListFoundryAccessSyncStatusOn(ctx, ws, principals)
		require.NoError(t, err)
		return out
	}

	assert.Empty(t, on())
	require.NoError(t, f.db.SetFoundryAccessSyncStatus(ctx, ws, agent, true, nil))
	require.NoError(t, f.db.SetFoundryAccessSyncStatus(ctx, ws, agent, true, nil), "turning it on twice")
	require.NoError(t, f.db.SetFoundryAccessSyncStatus(ctx, ws, other, true, nil))
	assert.Equal(t, []access.Principal{agent, other}, on())
	assert.Equal(t, []access.Principal{other}, on(user, other))
	syncs, err := f.db.ListFoundryAccessSyncsOn(ctx, ws, nil)
	require.NoError(t, err)
	assert.Empty(t, syncs, "it starts no sync")

	for _, p := range []access.Principal{user, {Kind: access.PrincipalTeam, ID: id26("TEAM-ASS")}, {Kind: access.PrincipalServiceCredential}} {
		assert.Error(t, f.db.SetFoundryAccessSyncStatus(ctx, ws, p, true, nil), "%+v can't have it", p)
		require.NoError(t, f.db.SetFoundryAccessSyncStatus(ctx, ws, p, false, nil), "%+v: off is always allowed", p)
	}
	require.NoError(t, f.db.SetFoundryAccessSyncStatus(ctx, ws, other, false, nil))
	assert.Equal(t, []access.Principal{agent}, on())
	require.NoError(t, f.db.DeleteFoundryAccessPrincipal(ctx, ws, agent))
	assert.Empty(t, on())
}
