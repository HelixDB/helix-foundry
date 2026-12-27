package sourceaccess_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/data/sourceaccess"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

// A snapshot holds every principal's grants of both kinds: each principal
// once, what one reads by its own grants alone, and what all read together.
func TestSnapshotReadsEveryPrincipal(t *testing.T) {
	ctx := context.Background()
	s := splitStore(t)
	s.grants = []model.FoundryAccessGrant{{Principal: ada, Target: invoices}, {Principal: key, Target: access.EnrichmentTarget()}}
	s.grant(ada, "ont-1", "billing")
	s.grant(team, "ont-1", "core")
	s.grant(key, "ont-1", "usage")
	snap, err := sourceaccess.ReadSnapshot(ctx, s, "ws-1", nil)
	require.NoError(t, err)
	assert.Equal(t, []access.Principal{ada, key, team}, snap.Principals())
	assert.Equal(t, []access.Target{invoices, setOrders}, snap.Of(ada), "its source grant, then billing's, each once")
	assert.Equal(t, []access.Target{setDeals}, snap.Of(team))
	assert.Equal(t, []access.Target{access.EnrichmentTarget(), events, setNotes}, snap.Of(key))
	assert.Empty(t, snap.Of(bob))
	assert.Equal(t, []access.Target{invoices, access.EnrichmentTarget(), events, customers, setDeals, setNotes, setOrders}, snap.All())
	assert.Len(t, snap.Grants(), 2)
	assert.Len(t, snap.States(), 3)
	assert.Equal(t, []access.Target{events, customers, invoices, setDeals, setNotes, setOrders},
		snap.Claims("ont-1").Expand(access.Subgraphs("billing", "core", "usage")))
	assert.Empty(t, snap.Claims("ont-9").By, "an ontology the snapshot doesn't read claims nothing")

	t.Run("read failures", func(t *testing.T) {
		for _, step := range []string{"subgraph grants", "current", "documents", "generation"} {
			s := splitStore(t)
			s.grant(ada, "ont-1", "billing")
			s.err[step] = errors.New("down")
			_, err := sourceaccess.ReadSnapshot(ctx, s, "ws-1", nil)
			assert.Error(t, err, step)
		}
	})
}

// A version made current: a subgraph it lacks stops its grants (and one
// whose subgraphs can't be read stops every one), and a subgraph that
// claims more gives it to its holders; the snapshot it came from is as it
// was.
func TestSnapshotWithVersion(t *testing.T) {
	ctx := context.Background()
	withoutBilling := strings.Replace(strings.Replace(splitOntology, "[subgraphs.billing]\ndescription = \"Invoices.\"\nuses = [\"core\"]\n", "", 1),
		`subgraph = "billing"`, `subgraph = "core"`, -1)
	setup := func(t *testing.T) (*fakeStore, *sourceaccess.Snapshot) {
		s := splitStore(t)
		s.versions["v2"] = splitVersion(t, "v2", "ont-1", "gen-1", splitOntology, splitMappings("core"))
		s.versions["v3"] = splitVersion(t, "v3", "ont-1", "gen-1", withoutBilling, splitMappings("billing"))
		s.grant(ada, "ont-1", "billing")
		s.grant(bob, "ont-1", "core")
		snap, err := sourceaccess.ReadSnapshot(ctx, s, "ws-1", nil)
		require.NoError(t, err)
		return s, snap
	}

	t.Run("invoices moved to core", func(t *testing.T) {
		s, snap := setup(t)
		next, err := snap.WithVersion(ctx, s, "ont-1", "v2")
		require.NoError(t, err)
		assert.Empty(t, snap.Stops(next), "billing is still declared")
		assert.NotContains(t, next.Of(ada), invoices)
		gains := snap.Gains(next)
		require.Len(t, gains, 1)
		assert.Equal(t, bob, gains[0].Grant.Principal)
		assert.Equal(t, []access.Target{invoices}, gains[0].Added)
		assert.Equal(t, []access.Target{setDeals}, snap.Of(bob), "the snapshot it came from is unchanged")
	})
	t.Run("billing gone", func(t *testing.T) {
		s, snap := setup(t)
		next, err := snap.WithVersion(ctx, s, "ont-1", "v3")
		require.NoError(t, err)
		stops := snap.Stops(next)
		require.Len(t, stops, 1)
		assert.Equal(t, ada, stops[0].Principal)
		assert.Equal(t, []access.SubgraphState{access.SubgraphNotInVersion{}, access.SubgraphActive{}}, statesOf(next.States()))
		gains := snap.Gains(next)
		require.Len(t, gains, 1)
		assert.Equal(t, bob, gains[0].Grant.Principal)
		assert.ElementsMatch(t, []access.Target{customers, invoices, setOrders}, gains[0].Added, "core holds what billing and it shared")
		assert.True(t, slices.IsSortedFunc(gains[0].Added, access.CompareTargets), "sorted")
	})
	t.Run("a version whose subgraphs can't be read", func(t *testing.T) {
		s, snap := setup(t)
		next, err := snap.WithVersion(ctx, s, "ont-1", "v-missing")
		require.NoError(t, err)
		assert.Len(t, snap.Stops(next), 2)
		assert.Equal(t, []access.SubgraphState{access.SubgraphUnreadable{}, access.SubgraphUnreadable{}}, statesOf(next.States()))
		assert.Empty(t, next.All())
		assert.Empty(t, snap.Gains(next))
	})
	t.Run("another ontology's version", func(t *testing.T) {
		s, snap := setup(t)
		next, err := snap.WithVersion(ctx, s, "ont-2", "v9")
		require.NoError(t, err)
		assert.Equal(t, snap.States(), next.States())
		assert.Empty(t, snap.Stops(next))
		assert.Empty(t, snap.Gains(next))
	})
	t.Run("a version read fails", func(t *testing.T) {
		s, snap := setup(t)
		sourceaccess.ForgetVersions()
		s.err["version"] = errors.New("down")
		_, err := snap.WithVersion(ctx, s, "ont-1", "v2")
		assert.Error(t, err)
	})
}

// A table file moved, and a connector deleted, change what subgraphs give
// in the snapshot they make, and only there.
func TestSnapshotWithMoveAndWithoutConnector(t *testing.T) {
	ctx := context.Background()
	s := splitStore(t)
	s.grants = []model.FoundryAccessGrant{{Principal: ada, Target: access.ConnectorTarget("stripe")}, {Principal: bob, Target: events}}
	s.grant(ada, "ont-1", "billing")
	s.grant(bob, "ont-1", "core")
	snap, err := sourceaccess.ReadSnapshot(ctx, s, "ws-1", nil)
	require.NoError(t, err)

	moved := snap.WithMove("doc-orders", "set-contracts")
	assert.Equal(t, []access.Target{events}, moved.Of(bob), "set-contracts is billing's and core's now")
	assert.NotContains(t, moved.Of(ada), setOrders)
	assert.Equal(t, []access.Target{events, setDeals}, snap.Of(bob), "the snapshot it came from is unchanged")
	assert.Empty(t, snap.Gains(moved))
	assert.Empty(t, snap.Stops(moved))

	gone := snap.WithoutConnector("stripe", []string{"set-orders"})
	assert.Empty(t, gone.Of(ada), "its connector grant and every target billing gives are gone")
	assert.Equal(t, []access.Target{events, setDeals}, gone.Of(bob))
	assert.Len(t, gone.Grants(), 1)
	assert.Len(t, snap.Grants(), 2)
	assert.Empty(t, snap.Stops(gone), "billing is still declared")
}
