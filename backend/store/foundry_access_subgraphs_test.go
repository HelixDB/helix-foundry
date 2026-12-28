package store_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

// subgraphRefsOf lists p's subgraph grants' refs, oldest first.
func subgraphRefsOf(t *testing.T, db store.Store, workspaceID string, p access.Principal) []model.SubgraphRef {
	t.Helper()
	grants, err := db.ListFoundryAccessSubgraphGrants(context.Background(), workspaceID, []access.Principal{p})
	require.NoError(t, err)
	var out []model.SubgraphRef
	for _, g := range grants {
		assert.Equal(t, p, g.Principal)
		assert.Equal(t, workspaceID, g.WorkspaceID)
		out = append(out, g.Ref)
	}
	return out
}

// subgraphGrantRows counts the workspace's subgraph grants as stored.
func subgraphGrantRows(t *testing.T, workspaceID string) int {
	t.Helper()
	var n int
	require.NoError(t, testDB.QueryRow(`SELECT COUNT(*) FROM foundry_access_subgraph_grants WHERE workspace_id=?`, workspaceID).Scan(&n))
	return n
}

// A principal's subgraph grants are replaced whole, only of the workspace's
// live ontologies and valid names, keep their id and creation while kept,
// and are the workspace's alone. Source grants are left as they are.
func TestFoundryAccessSubgraphGrants(t *testing.T) {
	ctx := context.Background()
	f := newFoundryFixture(t, "SGG")
	ws := f.ontology.WorkspaceID
	o := f.ontology.ID
	second := sampleOntology(t, f.db, ws, "SGG-2").ID
	agent := access.Principal{Kind: access.PrincipalServiceCredential, ID: id26("SC-SGG")}
	team := access.Principal{Kind: access.PrincipalTeam, ID: id26("TEAM-SGG")}
	by := id26("U-SGG")
	billing, core := model.SubgraphRef{OntologyID: o, Subgraph: "billing"}, model.SubgraphRef{OntologyID: o, Subgraph: "core"}
	usage := model.SubgraphRef{OntologyID: second, Subgraph: "usage"}

	empty, err := f.db.ListFoundryAccessSubgraphGrants(ctx, ws, nil)
	require.NoError(t, err)
	assert.Empty(t, empty)

	require.NoError(t, f.db.SetFoundryAccessSubgraphGrants(ctx, ws, agent, []model.SubgraphRef{billing, usage, billing}, &by))
	require.NoError(t, f.db.SetFoundryAccessSubgraphGrants(ctx, ws, team, []model.SubgraphRef{core}, nil))
	assert.ElementsMatch(t, []model.SubgraphRef{billing, usage}, subgraphRefsOf(t, f.db, ws, agent), "a ref named twice is stored once")
	first, err := f.db.ListFoundryAccessSubgraphGrants(ctx, ws, []access.Principal{agent})
	require.NoError(t, err)
	for _, g := range first {
		assert.Equal(t, &by, g.CreatedByUserID)
		assert.NotEmpty(t, g.ID)
		assert.False(t, g.CreatedAt.IsZero())
	}
	teamGrants, err := f.db.ListFoundryAccessSubgraphGrants(ctx, ws, []access.Principal{team})
	require.NoError(t, err)
	require.Len(t, teamGrants, 1)
	assert.Nil(t, teamGrants[0].CreatedByUserID)
	everyone, err := f.db.ListFoundryAccessSubgraphGrants(ctx, ws, nil)
	require.NoError(t, err)
	assert.Len(t, everyone, 3, "no principals named lists the workspace")
	both, err := f.db.ListFoundryAccessSubgraphGrants(ctx, ws, []access.Principal{agent, team})
	require.NoError(t, err)
	assert.Len(t, both, 3)
	other, err := f.db.ListFoundryAccessSubgraphGrants(ctx, id26("SGG-OTHER"), nil)
	require.NoError(t, err)
	assert.Empty(t, other, "grants are the workspace's")
	assert.Empty(t, targetsOf(t, f.db, ws, agent), "nothing is stored as source grants")

	t.Run("a second save of the same keeps every row as it was", func(t *testing.T) {
		require.NoError(t, f.db.SetFoundryAccessSubgraphGrants(ctx, ws, agent, []model.SubgraphRef{usage, billing}, nil))
		again, err := f.db.ListFoundryAccessSubgraphGrants(ctx, ws, []access.Principal{agent})
		require.NoError(t, err)
		assert.Equal(t, first, again, "ids, creators and times kept")
	})
	t.Run("replaced whole: dropped rows go, kept rows stay, new rows come", func(t *testing.T) {
		require.NoError(t, f.db.SetFoundryAccessSubgraphGrants(ctx, ws, agent, []model.SubgraphRef{billing, core}, nil))
		assert.ElementsMatch(t, []model.SubgraphRef{billing, core}, subgraphRefsOf(t, f.db, ws, agent))
		now, err := f.db.ListFoundryAccessSubgraphGrants(ctx, ws, []access.Principal{agent})
		require.NoError(t, err)
		for _, g := range now {
			if g.Ref == billing {
				assert.Contains(t, first, g, "billing kept its row")
			} else {
				assert.Nil(t, g.CreatedByUserID, "core is new, by no one")
			}
		}
		assert.Equal(t, []model.SubgraphRef{core}, subgraphRefsOf(t, f.db, ws, team), "another principal's are its own")
	})
	t.Run("only of the workspace's live ontologies, writing nothing otherwise", func(t *testing.T) {
		gone := sampleOntology(t, f.db, ws, "SGG-GONE")
		require.NoError(t, f.db.DeleteFoundryOntology(ctx, ws, gone.ID, id26("FJ-SGG-GONE")))
		elsewhere := sampleOntology(t, f.db, id26("SGG-ELSEWHERE"), "SGG-ELSE").ID
		for name, ontology := range map[string]string{"deleted": gone.ID, "another workspace's": elsewhere, "unknown": id26("FO-SGG-NONE")} {
			err := f.db.SetFoundryAccessSubgraphGrants(ctx, ws, agent, []model.SubgraphRef{billing, {OntologyID: ontology, Subgraph: "billing"}}, nil)
			assert.ErrorIs(t, err, store.ErrOntologyNotFound, name)
			assert.NotErrorIs(t, err, store.ErrNotFound, "%s: not a source's not found", name)
		}
		assert.ElementsMatch(t, []model.SubgraphRef{billing, core}, subgraphRefsOf(t, f.db, ws, agent), "a refused save changes nothing")
	})
	// A deleted ontology keeps live_key while its loads drain: deleted is
	// deleted_at, whatever live_key says.
	t.Run("a deleted ontology whose loads still drain", func(t *testing.T) {
		draining := foundryFixture{db: f.db, ontology: sampleOntology(t, f.db, ws, "SGG-DRAIN")}
		draining.load(t, "SGG-DRAIN")
		require.NoError(t, f.db.DeleteFoundryOntology(ctx, ws, draining.ontology.ID, id26("FJ-SGG-DRAIN-DEL")))
		var live sql.NullInt64
		require.NoError(t, testDB.QueryRow(`SELECT live_key FROM foundry_ontologies WHERE id=?`, draining.ontology.ID).Scan(&live))
		require.True(t, live.Valid, "the fixture's ontology still holds its database")
		err := f.db.SetFoundryAccessSubgraphGrants(ctx, ws, agent, []model.SubgraphRef{billing, core, {OntologyID: draining.ontology.ID, Subgraph: "billing"}}, nil)
		assert.ErrorIs(t, err, store.ErrOntologyNotFound)
		assert.ElementsMatch(t, []model.SubgraphRef{billing, core}, subgraphRefsOf(t, f.db, ws, agent))
	})
	// A save racing a delete waits for the ontology's lock the delete holds,
	// then reads it deleted: no grant row is left that the delete didn't see.
	t.Run("a save waits for a delete holding the ontology", func(t *testing.T) {
		racing := sampleOntology(t, f.db, ws, "SGG-RACE")
		tx, err := testDB.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback() }()
		var locked string
		require.NoError(t, tx.QueryRowContext(ctx, `SELECT id FROM foundry_ontologies WHERE id=? FOR UPDATE`, racing.ID).Scan(&locked))
		done := make(chan error, 1)
		go func() {
			done <- f.db.SetFoundryAccessSubgraphGrants(ctx, ws, agent, []model.SubgraphRef{billing, core, {OntologyID: racing.ID, Subgraph: "billing"}}, nil)
		}()
		select {
		case err := <-done:
			t.Fatalf("the save ended while the delete held the ontology: %v", err)
		case <-time.After(500 * time.Millisecond):
		}
		// As DeleteFoundryOntology does, its database still held (live_key).
		_, err = tx.ExecContext(ctx, `UPDATE foundry_ontologies SET deleted_at=NOW(6), current_load_id=NULL WHERE id=?`, racing.ID)
		require.NoError(t, err)
		require.NoError(t, tx.Commit())
		assert.ErrorIs(t, <-done, store.ErrOntologyNotFound)
		var n int
		require.NoError(t, testDB.QueryRow(`SELECT COUNT(*) FROM foundry_access_subgraph_grants WHERE ontology_id=?`, racing.ID).Scan(&n))
		assert.Zero(t, n, "no grant of the deleted ontology")
		assert.ElementsMatch(t, []model.SubgraphRef{billing, core}, subgraphRefsOf(t, f.db, ws, agent))
	})
	t.Run("only valid subgraph names", func(t *testing.T) {
		for _, ref := range []model.SubgraphRef{{OntologyID: o, Subgraph: ""}, {OntologyID: o, Subgraph: "Billing"},
			{OntologyID: o, Subgraph: "all"}, {OntologyID: o, Subgraph: "foundry_x"}, {OntologyID: "", Subgraph: "billing"}} {
			err := f.db.SetFoundryAccessSubgraphGrants(ctx, ws, agent, []model.SubgraphRef{ref}, nil)
			require.Error(t, err, "%+v", ref)
			assert.NotErrorIs(t, err, store.ErrOntologyNotFound)
		}
		assert.ElementsMatch(t, []model.SubgraphRef{billing, core}, subgraphRefsOf(t, f.db, ws, agent))
	})
	t.Run("a principal of no kind or id is refused, not skipped", func(t *testing.T) {
		for _, p := range []access.Principal{{ID: id26("SC-SGG-NOKIND")}, {Kind: access.PrincipalUser}} {
			assert.Error(t, f.db.SetFoundryAccessSubgraphGrants(ctx, ws, p, []model.SubgraphRef{billing}, nil), "%+v", p)
		}
		assert.Equal(t, 3, subgraphGrantRows(t, ws))
	})
	t.Run("source grants are their own", func(t *testing.T) {
		require.NoError(t, f.db.SetFoundryAccessGrants(ctx, ws, agent, []access.Target{access.EnrichmentTarget()}, nil))
		require.NoError(t, f.db.SetFoundryAccessSubgraphGrants(ctx, ws, agent, nil, nil))
		assert.Empty(t, subgraphRefsOf(t, f.db, ws, agent))
		assert.Equal(t, []access.Target{access.EnrichmentTarget()}, targetsOf(t, f.db, ws, agent), "clearing subgraphs keeps sources")
		require.NoError(t, f.db.SetFoundryAccessSubgraphGrants(ctx, ws, agent, []model.SubgraphRef{usage}, nil))
		require.NoError(t, f.db.SetFoundryAccessGrants(ctx, ws, agent, nil, nil))
		assert.Equal(t, []model.SubgraphRef{usage}, subgraphRefsOf(t, f.db, ws, agent), "clearing sources keeps subgraphs")
	})
	t.Run("in one transaction with a source save, one audit row", func(t *testing.T) {
		p := audit.NewPending(audit.Event{WorkspaceID: ws, Action: audit.ActionAccessGrantsSet,
			Actor: audit.User{ID: by, Source: audit.UserApp}, Resource: audit.Resource{Type: audit.ResourceTypePrincipal, ID: agent.ID}}, 0)
		pctx := audit.WithPending(ctx, p)
		require.NoError(t, f.db.WithTx(pctx, func(tx store.Store) error {
			if err := tx.SetFoundryAccessGrants(pctx, ws, agent, []access.Target{access.EnrichmentTarget()}, &by); err != nil {
				return err
			}
			return tx.SetFoundryAccessSubgraphGrants(pctx, ws, agent, []model.SubgraphRef{billing}, &by)
		}))
		var n int
		require.NoError(t, testDB.QueryRow(`SELECT COUNT(*) FROM foundry_audit_events WHERE workspace_id=?`, ws).Scan(&n))
		assert.Equal(t, 1, n)
		assert.Equal(t, []model.SubgraphRef{billing}, subgraphRefsOf(t, f.db, ws, agent))

		// Rolled back with the transaction: neither save stays.
		require.Error(t, f.db.WithTx(ctx, func(tx store.Store) error {
			if err := tx.SetFoundryAccessSubgraphGrants(ctx, ws, agent, []model.SubgraphRef{core}, nil); err != nil {
				return err
			}
			return tx.SetFoundryAccessSubgraphGrants(ctx, ws, agent, []model.SubgraphRef{{OntologyID: id26("FO-SGG-NONE"), Subgraph: "x"}}, nil)
		}))
		assert.Equal(t, []model.SubgraphRef{billing}, subgraphRefsOf(t, f.db, ws, agent))
	})
}

// A subgraph grant restricts as a source grant does, and "holds any grant"
// counts subgraph grants wherever it is asked: lifting a member's
// restriction (their own or a team's), a team's new members and a synced
// directory team's.
func TestFoundryAccessSubgraphGrantsRestrict(t *testing.T) {
	ctx := context.Background()
	f := newFoundryFixture(t, "SGR")
	ws := f.ontology.WorkspaceID
	ref := []model.SubgraphRef{{OntologyID: f.ontology.ID, Subgraph: "billing"}}
	by := id26("U-SGR-OWNER")
	isRestricted := func(userID string) bool {
		t.Helper()
		r, err := f.db.IsFoundryMemberRestricted(ctx, ws, userID)
		require.NoError(t, err)
		return r
	}

	t.Run("a member given a subgraph", func(t *testing.T) {
		ada := id26("U-SGR-ADA")
		require.NoError(t, f.db.SetFoundryAccessSubgraphGrants(ctx, ws, access.Principal{Kind: access.PrincipalUser, ID: ada}, nil, &by))
		assert.False(t, isRestricted(ada), "holding nothing restricts no one")
		require.NoError(t, f.db.SetFoundryAccessSubgraphGrants(ctx, ws, access.Principal{Kind: access.PrincipalUser, ID: ada}, ref, &by))
		assert.True(t, isRestricted(ada))
		assert.ErrorIs(t, f.db.SetFoundryMemberRestricted(ctx, ws, ada, false, &by), store.ErrConflict, "holding a subgraph, it can't be lifted")
		require.NoError(t, f.db.SetFoundryAccessSubgraphGrants(ctx, ws, access.Principal{Kind: access.PrincipalUser, ID: ada}, nil, &by))
		assert.True(t, isRestricted(ada), "its last grant taken away, it reads nothing, not everything")
		require.NoError(t, f.db.SetFoundryMemberRestricted(ctx, ws, ada, false, &by), "holding nothing now, it can be lifted")
	})
	t.Run("a team given a subgraph", func(t *testing.T) {
		grace, later := id26("U-SGR-GRACE"), id26("U-SGR-LATER")
		crew := &model.FoundryTeam{ID: id26("TEAM-SGR"), WorkspaceID: ws, Name: "Crew", MemberUserIDs: []string{grace}}
		require.NoError(t, f.db.CreateFoundryTeam(ctx, crew))
		require.NoError(t, f.db.SetFoundryAccessSubgraphGrants(ctx, ws, access.Principal{Kind: access.PrincipalTeam, ID: crew.ID}, ref, &by))
		assert.True(t, isRestricted(grace), "a team given a subgraph restricts its members")
		assert.ErrorIs(t, f.db.SetFoundryMemberRestricted(ctx, ws, grace, false, &by), store.ErrConflict, "nor while on a team holding one")
		require.NoError(t, f.db.UpdateFoundryTeam(ctx, ws, crew.ID, "Crew", []string{grace, later}))
		assert.True(t, isRestricted(later), "whoever joins a team holding only subgraphs")
		require.NoError(t, f.db.SetFoundryAccessSubgraphGrants(ctx, ws, access.Principal{Kind: access.PrincipalTeam, ID: crew.ID}, nil, &by))
		newcomer := id26("U-SGR-NEW")
		require.NoError(t, f.db.UpdateFoundryTeam(ctx, ws, crew.ID, "Crew", []string{grace, later, newcomer}))
		assert.False(t, isRestricted(newcomer), "a team that holds none any more restricts no one new")
		assert.True(t, isRestricted(grace), "taking it away widens nothing")
	})
	t.Run("a synced directory team holding a subgraph", func(t *testing.T) {
		ada, querying, joined := id26("U-SGR-DADA"), id26("U-SGR-DQUERY"), id26("U-SGR-DJOIN")
		member := func(id string, unconfinable bool) model.FoundryDirectoryTeamMember {
			return model.FoundryDirectoryTeamMember{UserID: id, Unconfinable: unconfinable}
		}
		synced, err := f.db.SyncFoundryDirectoryTeams(ctx, ws, "directory_sgr", "Okta", []model.FoundryDirectoryTeam{
			{GroupID: "group_finance", Name: "Finance", Members: []model.FoundryDirectoryTeamMember{member(ada, false), member(querying, true)}},
		})
		require.NoError(t, err)
		assert.Empty(t, synced.LeftOut, "a team holding nothing has its whole group")
		finance := access.Principal{Kind: access.PrincipalTeam, ID: synced.TeamIDs["group_finance"]}
		require.NoError(t, f.db.LeaveOutFoundryTeamMembers(ctx, ws, finance.ID, []string{querying}))
		require.NoError(t, f.db.SetFoundryAccessSubgraphGrants(ctx, ws, finance, ref, nil))
		assert.True(t, isRestricted(ada))

		synced, err = f.db.SyncFoundryDirectoryTeams(ctx, ws, "directory_sgr", "Okta", []model.FoundryDirectoryTeam{
			{GroupID: "group_finance", Name: "Finance", Members: []model.FoundryDirectoryTeamMember{member(ada, false), member(querying, true),
				member(joined, false)}},
		})
		require.NoError(t, err)
		assert.Equal(t, map[string][]string{"group_finance": {querying}}, synced.LeftOut, "holding a subgraph, the unconfinable stay out")
		assert.True(t, isRestricted(joined), "joining a synced team that holds a subgraph restricts")
		assert.False(t, isRestricted(querying), "left out, so not restricted")
	})
}

// A subgraph grant goes with its principal (the host's revoke, a member who
// leaves, a team deleted) and with its ontology; nothing else's go.
func TestFoundryAccessSubgraphGrantsCleanup(t *testing.T) {
	ctx := context.Background()
	f := newFoundryFixture(t, "SGC")
	ws := f.ontology.WorkspaceID
	kept := sampleOntology(t, f.db, ws, "SGC-KEPT").ID
	agent := access.Principal{Kind: access.PrincipalServiceCredential, ID: id26("SC-SGC")}
	ada := access.Principal{Kind: access.PrincipalUser, ID: id26("U-SGC-ADA")}
	crew := &model.FoundryTeam{ID: id26("TEAM-SGC"), WorkspaceID: ws, Name: "Crew", MemberUserIDs: []string{ada.ID}}
	require.NoError(t, f.db.CreateFoundryTeam(ctx, crew))
	team := access.Principal{Kind: access.PrincipalTeam, ID: crew.ID}
	bystander := access.Principal{Kind: access.PrincipalUser, ID: id26("U-SGC-BY")}
	both := []model.SubgraphRef{{OntologyID: f.ontology.ID, Subgraph: "billing"}, {OntologyID: kept, Subgraph: "core"}}
	for _, p := range []access.Principal{agent, ada, team, bystander} {
		require.NoError(t, f.db.SetFoundryAccessSubgraphGrants(ctx, ws, p, both, nil))
	}
	require.Equal(t, 8, subgraphGrantRows(t, ws))

	t.Run("the host revokes a key", func(t *testing.T) {
		require.NoError(t, f.db.DeleteFoundryAccessPrincipal(ctx, ws, agent))
		assert.Empty(t, subgraphRefsOf(t, f.db, ws, agent))
		require.NoError(t, store.DeleteFoundryAccessPrincipal(ctx, testDB, ws, agent), "again, on the host's database, changes nothing")
		assert.Equal(t, 6, subgraphGrantRows(t, ws))
	})
	t.Run("a member who leaves", func(t *testing.T) {
		require.NoError(t, f.db.RemoveFoundryAccessMember(ctx, ws, ada.ID))
		assert.Empty(t, subgraphRefsOf(t, f.db, ws, ada))
		assert.Len(t, subgraphRefsOf(t, f.db, ws, team), 2, "their team keeps its own")
		assert.Equal(t, 4, subgraphGrantRows(t, ws))
	})
	t.Run("a team deleted", func(t *testing.T) {
		require.NoError(t, f.db.DeleteFoundryTeam(ctx, ws, crew.ID))
		assert.Empty(t, subgraphRefsOf(t, f.db, ws, team))
		assert.Equal(t, 2, subgraphGrantRows(t, ws))
	})
	t.Run("an ontology deleted", func(t *testing.T) {
		require.NoError(t, f.db.DeleteFoundryOntology(ctx, ws, f.ontology.ID, id26("FJ-SGC-DEL")))
		assert.Equal(t, []model.SubgraphRef{{OntologyID: kept, Subgraph: "core"}}, subgraphRefsOf(t, f.db, ws, bystander),
			"another ontology's stay")
	})
}

// The version of each named live ontology's servable current load, in one
// read: an ontology with none, deleted or of another workspace is left out.
func TestFoundryCurrentLoadVersions(t *testing.T) {
	ctx := context.Background()
	f := newFoundryFixture(t, "SGV")
	ws := f.ontology.WorkspaceID
	unloaded := sampleOntology(t, f.db, ws, "SGV-NONE").ID
	elsewhere := sampleOntology(t, f.db, id26("SGV-ELSEWHERE"), "SGV-ELSE").ID

	versions, err := f.db.ListFoundryCurrentLoadVersions(ctx, ws, nil)
	require.NoError(t, err)
	assert.Empty(t, versions, "naming none reads nothing")
	versions, err = f.db.ListFoundryCurrentLoadVersions(ctx, ws, []string{f.ontology.ID, unloaded})
	require.NoError(t, err)
	assert.Empty(t, versions, "no current load yet")

	f.load(t, "SGV")
	versions, err = f.db.ListFoundryCurrentLoadVersions(ctx, ws, []string{f.ontology.ID})
	require.NoError(t, err)
	assert.Empty(t, versions, "a load still writing is not current")
	f.loaded(t, "w-SGV")
	versions, err = f.db.ListFoundryCurrentLoadVersions(ctx, ws, []string{f.ontology.ID, unloaded, f.ontology.ID, elsewhere})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{f.ontology.ID: id26("FV-SGV")}, versions)
	versions, err = f.db.ListFoundryCurrentLoadVersions(ctx, id26("SGV-ELSEWHERE"), []string{f.ontology.ID})
	require.NoError(t, err)
	assert.Empty(t, versions, "another workspace's ontology")

	require.NoError(t, f.db.DeleteFoundryOntology(ctx, ws, f.ontology.ID, id26("FJ-SGV-DEL")))
	versions, err = f.db.ListFoundryCurrentLoadVersions(ctx, ws, []string{f.ontology.ID})
	require.NoError(t, err)
	assert.Empty(t, versions, "a deleted ontology has none")
}

// What Settings › Access says of each named live ontology's subgraphs, in
// one read and no definition: whether its current load's version declares
// any, and its current version's number when that one declares them and the
// load isn't at it. One with no servable current load, or deleted, is left
// out.
func TestFoundryOntologySplits(t *testing.T) {
	ctx := context.Background()
	f := newFoundryFixture(t, "SGS")
	ws, o := f.ontology.WorkspaceID, f.ontology.ID
	splits := func() map[string]model.FoundryOntologySplits {
		t.Helper()
		got, err := f.db.ListFoundryOntologySplits(ctx, ws, []string{o, o})
		require.NoError(t, err)
		return got
	}
	setSubgraphs := func(versionID, raw string) {
		t.Helper()
		_, err := testDB.Exec(`UPDATE foundry_ontology_versions SET subgraphs=? WHERE id=?`, raw, versionID)
		require.NoError(t, err)
	}
	setCurrent := func(versionID string) {
		t.Helper()
		_, err := testDB.Exec(`UPDATE foundry_ontologies SET current_version_id=? WHERE id=?`, versionID, o)
		require.NoError(t, err)
	}

	none, err := f.db.ListFoundryOntologySplits(ctx, ws, nil)
	require.NoError(t, err)
	assert.Empty(t, none, "naming none reads nothing")
	assert.Empty(t, splits(), "no current load yet")
	f.load(t, "SGS")
	f.loaded(t, "w-SGS")
	loaded, ahead := id26("FV-SGS"), f.version(t, "SGS-2")
	setCurrent(loaded)
	assert.Equal(t, map[string]model.FoundryOntologySplits{o: {}}, splits(), "a whole version")
	setSubgraphs(loaded, `[{"name":"billing"},{"name":"core"}]`)
	assert.Equal(t, model.FoundryOntologySplits{LoadSplit: true}, splits()[o])
	setCurrent(ahead)
	assert.Equal(t, model.FoundryOntologySplits{LoadSplit: true}, splits()[o], "a current version that declares none")
	setSubgraphs(ahead, `[{"name":"billing"}]`)
	v, err := f.db.GetOntologyVersion(ctx, o, ahead)
	require.NoError(t, err)
	assert.Equal(t, model.FoundryOntologySplits{LoadSplit: true, SplitVersion: v.Version}, splits()[o])
	setSubgraphs(loaded, `[]`)
	assert.Equal(t, model.FoundryOntologySplits{SplitVersion: v.Version}, splits()[o], "an empty list declares none")
	other, err := f.db.ListFoundryOntologySplits(ctx, id26("SGS-ELSEWHERE"), []string{o})
	require.NoError(t, err)
	assert.Empty(t, other, "another workspace's ontology")
	require.NoError(t, f.db.DeleteFoundryOntology(ctx, ws, o, id26("FJ-SGS-DEL")))
	assert.Empty(t, splits(), "a deleted ontology")
}
