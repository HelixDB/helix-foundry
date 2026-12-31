package store_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// userToken is Slack user slackUser's token for Foundry user user in the
// install, sealed as tag.
func userToken(installID, slackUser, user, tag string) *model.SlackUserToken {
	return &model.SlackUserToken{InstallID: installID, SlackUserID: slackUser, UserID: user, SlackName: "Name of " + slackUser,
		Token:  model.SlackSealedToken{Sealed: []byte(tag), KeyID: "k1"},
		Scopes: []string{"search:read.public", "search:read.im", "users:read"}}
}

// A sign-in's state is spent only by the sign-in's finish, and an install's
// only by the install's: either finish trying the other's leaves it unspent.
func TestFoundrySlackConnectStates(t *testing.T) {
	ctx := context.Background()
	f := newSlackFixture(t, "connectstates")
	for _, bad := range []error{
		f.db.CreateFoundrySlackConnectState(ctx, "", agentUser, sha("c"), time.Minute),
		f.db.CreateFoundrySlackConnectState(ctx, f.workspaceID, "", sha("c"), time.Minute),
		f.db.CreateFoundrySlackConnectState(ctx, f.workspaceID, agentUser, "state", time.Minute),
		f.db.CreateFoundrySlackConnectState(ctx, f.workspaceID, agentUser, sha("c"), 0),
	} {
		assert.Error(t, bad)
	}
	require.NoError(t, f.db.CreateFoundrySlackConnectState(ctx, f.workspaceID, agentUser, sha("c1"), time.Minute))
	assert.ErrorIs(t, f.db.CreateFoundrySlackConnectState(ctx, f.workspaceID, agentUser, sha("c1"), time.Minute), store.ErrConflict)
	assert.ErrorIs(t, f.db.CreateFoundrySlackInstallState(ctx, f.workspaceID, agentUser, sha("c1"), "", time.Minute), store.ErrConflict,
		"one hash space for both")
	require.NoError(t, f.db.CreateFoundrySlackInstallState(ctx, f.workspaceID, agentUser, sha("i1"), "", time.Minute))

	_, err := f.db.SpendFoundrySlackInstallState(ctx, sha("c1"), agentUser, model.SlackStatePurpose("other"))
	assert.ErrorContains(t, err, "unknown Slack state purpose")
	_, err = f.db.SpendFoundrySlackInstallState(ctx, sha("c1"), agentUser, model.SlackStateInstall)
	assert.ErrorIs(t, err, store.ErrNotFound, "an install's finish never spends a sign-in")
	_, err = f.db.SpendFoundrySlackInstallState(ctx, sha("i1"), agentUser, model.SlackStateConnect)
	assert.ErrorIs(t, err, store.ErrNotFound, "nor a sign-in's an install")

	st, err := f.db.SpendFoundrySlackInstallState(ctx, sha("c1"), agentUser, model.SlackStateConnect)
	require.NoError(t, err, "the wrong finish left it unspent")
	assert.Equal(t, model.SlackStateConnect, st.Purpose)
	assert.Equal(t, f.workspaceID, st.WorkspaceID)
	assert.Equal(t, model.SlackServesWorkspace{}, st.Destination)
	_, err = f.db.SpendFoundrySlackInstallState(ctx, sha("c1"), agentUser, model.SlackStateConnect)
	assert.ErrorIs(t, err, store.ErrNotFound, "once")
	st, err = f.db.SpendFoundrySlackInstallState(ctx, sha("i1"), agentUser, model.SlackStateInstall)
	require.NoError(t, err)
	assert.Equal(t, model.SlackStateInstall, st.Purpose)

	// Expired, and another member's, as an install's.
	require.NoError(t, f.db.CreateFoundrySlackConnectState(ctx, f.workspaceID, agentUser, sha("c2"), time.Minute))
	_, err = f.db.SpendFoundrySlackInstallState(ctx, sha("c2"), "user-eve", model.SlackStateConnect)
	assert.ErrorIs(t, err, store.ErrNotFound)
	dbExec(t, `UPDATE foundry_slack_install_states SET expires_at=NOW(6) - INTERVAL 1 SECOND WHERE state_hash=?`, sha("c2"))
	_, err = f.db.SpendFoundrySlackInstallState(ctx, sha("c2"), agentUser, model.SlackStateConnect)
	assert.ErrorIs(t, err, store.ErrNotFound)

	// A row no binary knows fails closed.
	require.NoError(t, f.db.CreateFoundrySlackConnectState(ctx, f.workspaceID, agentUser, sha("c3"), time.Minute))
	dbExec(t, `UPDATE foundry_slack_install_states SET purpose='email' WHERE state_hash=?`, sha("c3"))
	for _, p := range []model.SlackStatePurpose{model.SlackStateInstall, model.SlackStateConnect} {
		_, err = f.db.SpendFoundrySlackInstallState(ctx, sha("c3"), agentUser, p)
		assert.ErrorIs(t, err, store.ErrNotFound)
	}
}

func TestParseSlackStatePurpose(t *testing.T) {
	for _, p := range []model.SlackStatePurpose{model.SlackStateInstall, model.SlackStateConnect} {
		got, err := model.ParseSlackStatePurpose(string(p))
		require.NoError(t, err)
		assert.Equal(t, p, got)
	}
	_, err := model.ParseSlackStatePurpose("")
	assert.Error(t, err)
}

// A sign-in proves who the member is in Slack: it links an unlinked Slack
// user, keeps a link of their own, and refuses a Slack user linked to
// someone else or a member linked to another Slack user. A token is one per
// Slack user and one per member, read only while its full link names them.
func TestFoundrySlackUserTokens(t *testing.T) {
	ctx := context.Background()
	f := newSlackFixture(t, "usertokens")
	i := f.installed(t)

	for name, bad := range map[string]*model.SlackUserToken{
		"no install":        userToken("", "UADA", agentUser, "x"),
		"no member":         userToken(i.ID, "UADA", "", "x"),
		"a bad Slack user":  userToken(i.ID, "@ada", agentUser, "x"),
		"nothing sealed":    {InstallID: i.ID, SlackUserID: "UADA", UserID: agentUser, Token: model.SlackSealedToken{KeyID: "k1"}, Scopes: []string{"users:read"}},
		"no key":            {InstallID: i.ID, SlackUserID: "UADA", UserID: agentUser, Token: model.SlackSealedToken{Sealed: []byte("x")}, Scopes: []string{"users:read"}},
		"no scopes":         {InstallID: i.ID, SlackUserID: "UADA", UserID: agentUser, Token: model.SlackSealedToken{Sealed: []byte("x"), KeyID: "k1"}},
		"a scope with a ,":  {InstallID: i.ID, SlackUserID: "UADA", UserID: agentUser, Token: model.SlackSealedToken{Sealed: []byte("x"), KeyID: "k1"}, Scopes: []string{"a,b"}},
		"an empty scope":    {InstallID: i.ID, SlackUserID: "UADA", UserID: agentUser, Token: model.SlackSealedToken{Sealed: []byte("x"), KeyID: "k1"}, Scopes: []string{""}},
		"a too long sealed": {InstallID: i.ID, SlackUserID: "UADA", UserID: agentUser, Token: model.SlackSealedToken{Sealed: make([]byte, 513), KeyID: "k1"}, Scopes: []string{"users:read"}},
		"a too long name": {InstallID: i.ID, SlackUserID: "UADA", UserID: agentUser, SlackName: strings.Repeat("é", 256),
			Token: model.SlackSealedToken{Sealed: []byte("x"), KeyID: "k1"}, Scopes: []string{"users:read"}},
		"a name not UTF-8": {InstallID: i.ID, SlackUserID: "UADA", UserID: agentUser, SlackName: "\xff",
			Token: model.SlackSealedToken{Sealed: []byte("x"), KeyID: "k1"}, Scopes: []string{"users:read"}},
	} {
		_, err := f.db.ConnectFoundrySlackUser(ctx, f.workspaceID, bad)
		assert.Error(t, err, name)
	}
	_, err := f.db.ConnectFoundrySlackUser(ctx, id26("SWS-usertokens-other"), userToken(i.ID, "UADA", agentUser, "x"))
	assert.ErrorIs(t, err, store.ErrNotFound, "another workspace's install")
	_, err = f.db.ConnectFoundrySlackUser(ctx, f.workspaceID, userToken(f.installID(9), "UADA", agentUser, "x"))
	assert.ErrorIs(t, err, store.ErrNotFound, "no install")
	_, err = f.db.GetFoundrySlackUserToken(ctx, i.ID, agentUser)
	assert.ErrorIs(t, err, store.ErrNotFound)

	// Ada, unlinked, signs in: she is linked in full, and her request to
	// use the app goes.
	_, err = f.db.RequestFoundrySlackAccess(ctx, &model.SlackAccessRequest{InstallID: i.ID, SlackUserID: "UADA", SlackName: "Ada"})
	require.NoError(t, err)
	got, err := f.db.ConnectFoundrySlackUser(ctx, f.workspaceID, userToken(i.ID, "UADA", agentUser, "xoxp-1"))
	require.NoError(t, err)
	assert.Equal(t, model.SlackUserToken{InstallID: i.ID, SlackUserID: "UADA", UserID: agentUser, SlackName: "Name of UADA",
		Token: model.SlackSealedToken{Sealed: []byte("xoxp-1"), KeyID: "k1"}, Scopes: []string{"search:read.public", "search:read.im", "users:read"},
		CreatedAt: got.CreatedAt, UpdatedAt: got.UpdatedAt}, *got)
	link, err := f.db.GetFoundrySlackLink(ctx, i.ID, "UADA")
	require.NoError(t, err)
	assert.Equal(t, agentUser, link.UserID)
	assert.Equal(t, model.SlackFullAccess{}, link.Access)
	requests, err := f.db.ListFoundrySlackAccessRequests(ctx, i.ID)
	require.NoError(t, err)
	assert.Empty(t, requests)

	longest := userToken(i.ID, "UADA", agentUser, "xoxp-1")
	longest.SlackName = strings.Repeat("é", 255)
	got, err = f.db.ConnectFoundrySlackUser(ctx, f.workspaceID, longest)
	require.NoError(t, err)
	assert.Equal(t, longest.SlackName, got.SlackName, "255 characters, whatever their bytes")

	// Signing in again replaces the token and keeps the link: a delete of
	// the token read before deletes nothing.
	before, err := f.db.GetFoundrySlackUserToken(ctx, i.ID, agentUser)
	require.NoError(t, err)
	again, err := f.db.ConnectFoundrySlackUser(ctx, f.workspaceID, userToken(i.ID, "UADA", agentUser, "xoxp-2"))
	require.NoError(t, err)
	assert.Equal(t, []byte("xoxp-2"), again.Token.Sealed)
	assert.True(t, dbTrue(t, `SELECT COUNT(*)=1 FROM foundry_slack_user_tokens WHERE install_id=?`, i.ID))
	assert.ErrorIs(t, f.db.DeleteFoundrySlackUserToken(ctx, before), store.ErrNotFound, "replaced since it was read")
	for name, other := range map[string]func(t *model.SlackUserToken){
		"another key":        func(t *model.SlackUserToken) { t.Token.KeyID = "k2" },
		"another member":     func(t *model.SlackUserToken) { t.UserID = "user-grace" },
		"another Slack user": func(t *model.SlackUserToken) { t.SlackUserID = "UGRACE" },
		"another install":    func(t *model.SlackUserToken) { t.InstallID = f.installID(9) },
	} {
		stale := *again
		other(&stale)
		assert.ErrorIs(t, f.db.DeleteFoundrySlackUserToken(ctx, &stale), store.ErrNotFound, name)
	}
	_, err = f.db.GetFoundrySlackUserToken(ctx, i.ID, agentUser)
	require.NoError(t, err, "the sign-in since stays")

	// Grace signs in as Ada's Slack user, and Ada as Grace's: both refused.
	_, err = f.db.ConnectFoundrySlackUser(ctx, f.workspaceID, userToken(i.ID, "UADA", "user-grace", "x"))
	assert.Equal(t, model.SlackUserTaken, slackRefusal(t, err))
	_, err = f.db.ConnectFoundrySlackUser(ctx, f.workspaceID, userToken(i.ID, "UGRACE", agentUser, "x"))
	assert.Equal(t, model.SlackLinkedElsewhere, slackRefusal(t, err))
	tok, err := f.db.GetFoundrySlackUserToken(ctx, i.ID, agentUser)
	require.NoError(t, err)
	assert.Equal(t, []byte("xoxp-2"), tok.Token.Sealed, "a refusal changes nothing")
	_, err = f.db.GetFoundrySlackLink(ctx, i.ID, "UGRACE")
	assert.ErrorIs(t, err, store.ErrNotFound)

	// A read-only link (a local owner's colleague) is no Slack user of the
	// member's own.
	_, err = f.db.AllowFoundrySlackUser(ctx, i.ID, "UBEA", "user-grace")
	require.NoError(t, err)
	_, err = f.db.ConnectFoundrySlackUser(ctx, f.workspaceID, userToken(i.ID, "UBEA", "user-grace", "x"))
	assert.Equal(t, model.SlackUserTaken, slackRefusal(t, err))

	// By Slack user, the token kept is read whoever's it is, whatever its
	// link: whether a token Slack gave is one Foundry keeps.
	bySlack, err := f.db.GetFoundrySlackUserTokenBySlackUser(ctx, i.ID, "UADA")
	require.NoError(t, err)
	assert.Equal(t, again, bySlack)
	dbExec(t, `UPDATE foundry_slack_links SET access='read' WHERE install_id=? AND slack_user_id='UADA'`, i.ID)
	_, err = f.db.GetFoundrySlackUserTokenBySlackUser(ctx, i.ID, "UADA")
	require.NoError(t, err)
	dbExec(t, `UPDATE foundry_slack_links SET access='full' WHERE install_id=? AND slack_user_id='UADA'`, i.ID)
	_, err = f.db.GetFoundrySlackUserTokenBySlackUser(ctx, i.ID, "UNOBODY")
	assert.ErrorIs(t, err, store.ErrNotFound)
	_, err = f.db.GetFoundrySlackUserTokenBySlackUser(ctx, f.installID(9), "UADA")
	assert.ErrorIs(t, err, store.ErrNotFound)

	// Grace, linked already, signs in as herself: her link stays as it was.
	require.NoError(t, f.db.CreateFoundrySlackLinkToken(ctx, i.ID, "UGRACE", sha("g"), time.Minute))
	graceLink, err := f.db.LinkFoundrySlackUser(ctx, f.workspaceID, sha("g"), "user-grace")
	require.NoError(t, err)
	_, err = f.db.ConnectFoundrySlackUser(ctx, f.workspaceID, userToken(i.ID, "UGRACE", "user-grace", "xoxp-g"))
	require.NoError(t, err)
	link, err = f.db.GetFoundrySlackLink(ctx, i.ID, "UGRACE")
	require.NoError(t, err)
	assert.Equal(t, graceLink.CreatedAt, link.CreatedAt)

	// A token is read only with the full link that names its member.
	dbExec(t, `UPDATE foundry_slack_links SET access='read' WHERE install_id=? AND slack_user_id='UGRACE'`, i.ID)
	_, err = f.db.GetFoundrySlackUserToken(ctx, i.ID, "user-grace")
	assert.ErrorIs(t, err, store.ErrNotFound)
	dbExec(t, `UPDATE foundry_slack_links SET access='full' WHERE install_id=? AND slack_user_id='UGRACE'`, i.ID)
	_, err = f.db.GetFoundrySlackUserToken(ctx, i.ID, "user-grace")
	require.NoError(t, err)

	// Disconnecting deletes the token and keeps the link.
	grace, err := f.db.GetFoundrySlackUserToken(ctx, i.ID, "user-grace")
	require.NoError(t, err)
	require.NoError(t, f.db.DeleteFoundrySlackUserToken(ctx, grace))
	assert.ErrorIs(t, f.db.DeleteFoundrySlackUserToken(ctx, grace), store.ErrNotFound)
	_, err = f.db.GetFoundrySlackLink(ctx, i.ID, "UGRACE")
	require.NoError(t, err)

	// Slack revoking tokens deletes the listed Slack users' only, kept
	// before the event's second or in it: a sign-in since stays.
	_, err = f.db.ConnectFoundrySlackUser(ctx, f.workspaceID, userToken(i.ID, "UGRACE", "user-grace", "xoxp-g"))
	require.NoError(t, err)
	revoked := time.Now().Add(time.Minute)
	n, err := f.db.DeleteFoundrySlackUserTokens(ctx, i.ID, nil, revoked)
	require.NoError(t, err)
	assert.Zero(t, n)
	n, err = f.db.DeleteFoundrySlackUserTokens(ctx, i.ID, []string{"UGRACE"}, time.Now().Add(-time.Minute))
	require.NoError(t, err)
	assert.Zero(t, n, "kept after the revocation")
	dbExec(t, `UPDATE foundry_slack_user_tokens SET updated_at='2026-12-01 09:00:00.900000' WHERE install_id=? AND slack_user_id='UGRACE'`, i.ID)
	n, err = f.db.DeleteFoundrySlackUserTokens(ctx, i.ID, []string{"UGRACE"}, time.Date(2026, 12, 1, 8, 59, 59, 0, time.UTC))
	require.NoError(t, err)
	assert.Zero(t, n, "kept in a later second")
	n, err = f.db.DeleteFoundrySlackUserTokens(ctx, i.ID, []string{"UGRACE", "UNOBODY"}, time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)
	_, err = f.db.GetFoundrySlackUserToken(ctx, i.ID, "user-grace")
	assert.ErrorIs(t, err, store.ErrNotFound)
	_, err = f.db.GetFoundrySlackUserToken(ctx, i.ID, agentUser)
	require.NoError(t, err, "Ada's stays")
	n, err = f.db.DeleteFoundrySlackUserTokens(ctx, f.installID(9), []string{"UADA"}, revoked)
	require.NoError(t, err)
	assert.Zero(t, n, "another install's Slack users")
}

// A token goes with the link it was kept under: an unlink, a link token
// moving its Slack user to another member, or its member linking another
// Slack user.
func TestFoundrySlackUserTokensFollowLinks(t *testing.T) {
	ctx := context.Background()
	f := newSlackFixture(t, "tokenlinks")
	i := f.installed(t)
	connect := func(slackUser, user string) {
		t.Helper()
		_, err := f.db.ConnectFoundrySlackUser(ctx, f.workspaceID, userToken(i.ID, slackUser, user, "xoxp-"+slackUser))
		require.NoError(t, err)
	}
	link := func(slackUser, user, token string) {
		t.Helper()
		require.NoError(t, f.db.CreateFoundrySlackLinkToken(ctx, i.ID, slackUser, sha(token), time.Minute))
		_, err := f.db.LinkFoundrySlackUser(ctx, f.workspaceID, sha(token), user)
		require.NoError(t, err)
	}
	has := func(slackUser string) bool {
		return dbTrue(t, `SELECT COUNT(*)=1 FROM foundry_slack_user_tokens WHERE install_id=? AND slack_user_id=?`, i.ID, slackUser)
	}

	connect("UADA", agentUser)
	link("UADA", agentUser, "relink-self")
	assert.True(t, has("UADA"), "a link token of the same pair keeps it")

	link("UADA", "user-grace", "move")
	assert.False(t, has("UADA"), "its Slack user now acts as Grace")

	_, err := f.db.ConnectFoundrySlackUser(ctx, f.workspaceID, userToken(i.ID, "UGRACE", "user-grace", "x"))
	assert.Equal(t, model.SlackLinkedElsewhere, slackRefusal(t, err), "UADA is Grace's now")
	require.NoError(t, f.db.DeleteFoundrySlackLink(ctx, i.ID, "UADA"))
	connect("UGRACE", "user-grace")
	link("UGRACE2", "user-grace", "other")
	assert.False(t, has("UGRACE"), "Grace linked another Slack user")

	link("UBEA", "user-bea", "bea")
	connect("UBEA", "user-bea")
	require.NoError(t, f.db.DeleteFoundrySlackLink(ctx, i.ID, "UBEA"))
	assert.False(t, has("UBEA"), "unlinked")
}

// Every way an install ends deletes its people's tokens: a disconnect, an
// uninstall event and the workspace's purge.
func TestFoundrySlackUserTokensGoWithTheInstall(t *testing.T) {
	ctx := context.Background()
	for name, end := range map[string]func(f slackFixture, i *model.SlackInstall) error{
		"disconnect": func(f slackFixture, i *model.SlackInstall) error {
			return f.db.RevokeFoundrySlackInstall(ctx, f.workspaceID, i.ID, false)
		},
		"uninstall event": func(f slackFixture, i *model.SlackInstall) error {
			_, err := f.db.UninstallFoundrySlackTeam(ctx, "T1", id26("SN-"+f.tag), model.SlackEventDedupe("Ev"+f.tag), time.Now().Add(time.Minute))
			return err
		},
		"purge": func(f slackFixture, _ *model.SlackInstall) error { return f.db.PurgeFoundrySlack(ctx, f.workspaceID) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newSlackFixture(t, "tokenend"+map[string]string{"disconnect": "d", "uninstall event": "u", "purge": "p"}[name])
			i := f.installed(t)
			_, err := f.db.ConnectFoundrySlackUser(ctx, f.workspaceID, userToken(i.ID, "UADA", agentUser, "xoxp-1"))
			require.NoError(t, err)
			require.NoError(t, end(f, i))
			assert.True(t, dbTrue(t, `SELECT COUNT(*)=0 FROM foundry_slack_user_tokens WHERE install_id=?`, i.ID))
		})
	}
}

// A Slack turn keeps who in Slack started it and whether only they read it;
// a continuation takes its action's turn's, whatever its caller says; and
// only a Slack turn names a Slack user.
func TestFoundryAgentTurnSlackAsker(t *testing.T) {
	ctx := context.Background()
	f := newSlackFixture(t, "slackasker")
	turn := func(n int, surface model.FoundryAgentSurface, asker *model.FoundryAgentTurnSlack) *model.FoundryAgentTurn {
		return &model.FoundryAgentTurn{ID: f.turnID(n), WorkspaceID: f.workspaceID, ThreadID: f.threadID(n), Principal: agentPerson,
			Kind: model.FoundryAgentTurnMessage, Surface: surface, Slack: asker, Input: "hi", MaxUSDMicros: 500_000}
	}
	thread := func(n int) *model.FoundryAgentThread {
		return &model.FoundryAgentThread{ID: f.threadID(n), WorkspaceID: f.workspaceID, Principal: agentPerson, Title: "Hi", Runtime: model.FoundryAgentRuntimeAPI}
	}
	assert.Error(t, f.db.CreateFoundryAgentTurn(ctx, turn(1, model.FoundryAgentSurfaceSite, &model.FoundryAgentTurnSlack{UserID: "UADA"}), thread(1),
		f.limits(), nil), "a site turn names no Slack user")
	assert.Error(t, f.db.CreateFoundryAgentTurn(ctx, turn(1, model.FoundryAgentSurfaceSlack, &model.FoundryAgentTurnSlack{UserID: "@ada"}), thread(1),
		f.limits(), nil), "a Slack id")

	require.NoError(t, f.db.CreateFoundryAgentTurn(ctx, turn(1, model.FoundryAgentSurfaceSlack, &model.FoundryAgentTurnSlack{UserID: "UADA", Private: true}),
		thread(1), f.limits(), nil))
	require.NoError(t, f.db.CreateFoundryAgentTurn(ctx, turn(2, model.FoundryAgentSurfaceSlack, &model.FoundryAgentTurnSlack{UserID: "UADA"}),
		thread(2), f.limits(), nil))
	require.NoError(t, f.db.CreateFoundryAgentTurn(ctx, turn(3, model.FoundryAgentSurfaceSite, nil), thread(3), f.limits(), nil))
	require.NoError(t, f.db.CreateFoundryAgentTurn(ctx, turn(4, model.FoundryAgentSurfaceSlack, nil), thread(4), f.limits(), nil))
	for n, want := range map[int]*model.FoundryAgentTurnSlack{
		1: {UserID: "UADA", Private: true}, 2: {UserID: "UADA"}, 3: nil, 4: nil,
	} {
		got, err := f.db.GetFoundryAgentTurn(ctx, f.workspaceID, f.turnID(n))
		require.NoError(t, err)
		assert.Equal(t, want, got.Slack, "turn %d", n)
	}

	// The claim reads it, and an action's continuation takes it, run from
	// anywhere.
	claimed := f.claimed(t)
	require.Equal(t, f.turnID(1), claimed.ID)
	assert.Equal(t, &model.FoundryAgentTurnSlack{UserID: "UADA", Private: true}, claimed.Slack)
	a, err := f.prepare(claimed, 1, time.Now().Add(time.Hour))
	require.NoError(t, err)
	f.settle(t, claimed)
	_, err = f.db.ClaimFoundryAgentAction(ctx, f.workspaceID, agentUser, a.ID, a.PayloadHash)
	require.NoError(t, err)
	next := &model.FoundryAgentTurn{ID: f.turnID(5), WorkspaceID: f.workspaceID, ThreadID: claimed.ThreadID, Principal: agentPerson,
		Kind: model.FoundryAgentTurnActionResult, Input: a.ID, MaxUSDMicros: 500_000}
	require.NoError(t, f.db.FinishFoundryAgentAction(ctx, a.ID, model.FoundryAgentActionEnd{Status: model.FoundryAgentActionSucceeded,
		Result: json.RawMessage(`{}`)}, next, json.RawMessage(`{"type":"action_result"}`)))
	assert.Equal(t, &model.FoundryAgentTurnSlack{UserID: "UADA", Private: true}, next.Slack, "the caller learns it")
	cont, err := f.db.GetFoundryAgentTurn(ctx, f.workspaceID, next.ID)
	require.NoError(t, err)
	assert.Equal(t, &model.FoundryAgentTurnSlack{UserID: "UADA", Private: true}, cont.Slack)
	f.settle(t, f.claimed(t))

	// A site turn's continuation names no one, whatever its caller said.
	for {
		c, err := f.db.ClaimFoundryAgentTurn(ctx, "w1", f.agentFixture.claim())
		require.NoError(t, err)
		if c == nil {
			t.Fatal("the site turn was never claimed")
		}
		if c.ID != f.turnID(3) {
			f.settle(t, c)
			continue
		}
		b, err := f.prepare(c, 2, time.Now().Add(time.Hour))
		require.NoError(t, err)
		f.settle(t, c)
		_, err = f.db.ClaimFoundryAgentAction(ctx, f.workspaceID, agentUser, b.ID, b.PayloadHash)
		require.NoError(t, err)
		siteNext := &model.FoundryAgentTurn{ID: f.turnID(6), WorkspaceID: f.workspaceID, ThreadID: c.ThreadID, Principal: agentPerson,
			Kind: model.FoundryAgentTurnActionResult, Slack: &model.FoundryAgentTurnSlack{UserID: "UEVE", Private: true}, Input: b.ID, MaxUSDMicros: 500_000}
		require.NoError(t, f.db.FinishFoundryAgentAction(ctx, b.ID, model.FoundryAgentActionEnd{Status: model.FoundryAgentActionSucceeded,
			Result: json.RawMessage(`{}`)}, siteNext, json.RawMessage(`{"type":"action_result"}`)))
		assert.Nil(t, siteNext.Slack)
		stored, err := f.db.GetFoundryAgentTurn(ctx, f.workspaceID, siteNext.ID)
		require.NoError(t, err)
		assert.Nil(t, stored.Slack)
		return
	}
}

// A thread that searched Slack says so, for good, in its reads and lists.
func TestFoundryAgentThreadSlackSearched(t *testing.T) {
	ctx := context.Background()
	f := newSlackFixture(t, "slacksearched")
	require.NoError(t, f.send(1, 0))
	thread, err := f.db.GetFoundryAgentThread(ctx, f.workspaceID, f.threadID(1))
	require.NoError(t, err)
	assert.False(t, thread.SlackSearched)

	assert.ErrorIs(t, f.db.MarkFoundryAgentThreadSlackSearched(ctx, id26("AWS-slacksearched-other"), f.threadID(1)), store.ErrNotFound,
		"another workspace's")
	assert.ErrorIs(t, f.db.MarkFoundryAgentThreadSlackSearched(ctx, f.workspaceID, f.threadID(9)), store.ErrNotFound)
	dbExec(t, `UPDATE foundry_agent_threads SET kind='automation' WHERE id=?`, f.threadID(1))
	assert.ErrorIs(t, f.db.MarkFoundryAgentThreadSlackSearched(ctx, f.workspaceID, f.threadID(1)), store.ErrNotFound, "an automation run's")
	thread, err = f.db.GetFoundryAgentThread(ctx, f.workspaceID, f.threadID(1))
	require.NoError(t, err)
	assert.False(t, thread.SlackSearched)
	dbExec(t, `UPDATE foundry_agent_threads SET kind='chat' WHERE id=?`, f.threadID(1))
	require.NoError(t, f.db.MarkFoundryAgentThreadSlackSearched(ctx, f.workspaceID, f.threadID(1)))
	require.NoError(t, f.db.MarkFoundryAgentThreadSlackSearched(ctx, f.workspaceID, f.threadID(1)), "again")
	thread, err = f.db.GetFoundryAgentThread(ctx, f.workspaceID, f.threadID(1))
	require.NoError(t, err)
	assert.True(t, thread.SlackSearched)
	threads, _, err := f.db.ListFoundryAgentThreads(ctx, f.workspaceID, agentPerson, nil, "", 10)
	require.NoError(t, err)
	require.Len(t, threads, 1)
	assert.True(t, threads[0].SlackSearched)
}

// A thread says whether a Slack turn of it wasn't private (a channel
// thread's), and a thread that searched Slack takes no such turn after:
// that channel would read what the search found.
func TestFoundryAgentThreadSlackChannel(t *testing.T) {
	ctx := context.Background()
	f := newSlackFixture(t, "slackchannel")
	turn := func(n, thread int, asker *model.FoundryAgentTurnSlack) *model.FoundryAgentTurn {
		surface := model.FoundryAgentSurfaceSlack
		if asker == nil {
			surface = model.FoundryAgentSurfaceSite
		}
		return &model.FoundryAgentTurn{ID: f.turnID(n), WorkspaceID: f.workspaceID, ThreadID: f.threadID(thread), Principal: agentPerson,
			Kind: model.FoundryAgentTurnMessage, Surface: surface, Slack: asker, Input: "hi", MaxUSDMicros: 500_000}
	}
	newThread := func(n int) *model.FoundryAgentThread {
		return &model.FoundryAgentThread{ID: f.threadID(n), WorkspaceID: f.workspaceID, Principal: agentPerson, Title: "Hi", Runtime: model.FoundryAgentRuntimeAPI}
	}
	channel := func(n int) bool {
		t.Helper()
		thread, err := f.db.GetFoundryAgentThread(ctx, f.workspaceID, f.threadID(n))
		require.NoError(t, err)
		return thread.SlackChannel
	}
	private, public := &model.FoundryAgentTurnSlack{UserID: "UADA", Private: true}, &model.FoundryAgentTurnSlack{UserID: "UADA"}

	require.NoError(t, f.db.CreateFoundryAgentTurn(ctx, turn(1, 1, nil), newThread(1), f.limits(), nil))
	require.NoError(t, f.db.CreateFoundryAgentTurn(ctx, turn(2, 2, private), newThread(2), f.limits(), nil))
	require.NoError(t, f.db.CreateFoundryAgentTurn(ctx, turn(3, 3, public), newThread(3), f.limits(), nil))
	bot := turn(4, 4, nil)
	bot.Surface = model.FoundryAgentSurfaceSlack
	require.NoError(t, f.db.CreateFoundryAgentTurn(ctx, bot, newThread(4), f.limits(), nil))
	assert.False(t, channel(1), "the site")
	assert.False(t, channel(2), "a direct message")
	assert.True(t, channel(3), "a channel thread")
	assert.True(t, channel(4), "a Slack turn naming no asker")
	threads, _, err := f.db.ListFoundryAgentThreads(ctx, f.workspaceID, agentPerson, nil, "", 10)
	require.NoError(t, err)
	for _, thread := range threads {
		assert.Equal(t, thread.ID == f.threadID(3) || thread.ID == f.threadID(4), thread.SlackChannel, thread.ID)
	}

	// Threads 1 and 2 searched: a channel's turn is refused there, the
	// site's and a direct message's aren't.
	for range 4 {
		f.settle(t, f.claimed(t))
	}
	for _, n := range []int{1, 2} {
		require.NoError(t, f.db.MarkFoundryAgentThreadSlackSearched(ctx, f.workspaceID, f.threadID(n)))
	}
	for n, thread := range map[int]int{5: 1, 6: 2} {
		var refusal model.FoundryAgentRefusal
		require.ErrorAs(t, f.db.CreateFoundryAgentTurn(ctx, turn(n, thread, public), nil, f.limits(), nil), &refusal, "thread %d", thread)
		assert.Equal(t, model.FoundryAgentSlackSearched, refusal.Reason)
	}
	require.NoError(t, f.db.CreateFoundryAgentTurn(ctx, turn(7, 2, private), nil, f.limits(), nil))
	require.NoError(t, f.db.CreateFoundryAgentTurn(ctx, turn(8, 1, nil), nil, f.limits(), nil))
	assert.False(t, channel(1))
	assert.False(t, channel(2))
	// A thread that never searched takes a channel's turn.
	require.NoError(t, f.db.CreateFoundryAgentTurn(ctx, turn(9, 3, public), nil, f.limits(), nil))
}
