package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/slack"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// slackGrace is the Slack user of user-2, a plain member, who signs in for
// Founder's search in these tests.
const slackGrace = "U0GRACE01"

// The store's rules for members' sign-ins, in memory (the store's own tests
// hold them on MySQL).

func (s *slackStore) CreateFoundrySlackConnectState(_ context.Context, ws, userID, hash string, ttl time.Duration) error {
	if s.fail != nil {
		return s.fail
	}
	s.states[hash] = &slackState{SlackInstallState: model.SlackInstallState{StateHash: hash, WorkspaceID: ws, UserID: userID,
		Purpose: model.SlackStateConnect, ExpiresAt: time.Now().Add(ttl)}, ttl: ttl}
	return nil
}

func (s *slackStore) ConnectFoundrySlackUser(ctx context.Context, ws string, t *model.SlackUserToken) (*model.SlackUserToken, error) {
	if err := t.Validate(); err != nil {
		return nil, err
	}
	if s.refusal != nil {
		return nil, s.refusal
	}
	if _, err := s.live(func(i *model.SlackInstall) bool { return i.ID == t.InstallID && i.WorkspaceID == ws }); err != nil {
		return nil, err
	}
	held, err := s.GetFoundrySlackLink(ctx, t.InstallID, t.SlackUserID)
	switch {
	case err == nil && (held.UserID != t.UserID || held.Access != model.SlackFullAccess{}):
		return nil, model.SlackRefusal{Reason: model.SlackUserTaken}
	case slices.ContainsFunc(s.links, func(l *model.SlackLink) bool {
		return l.InstallID == t.InstallID && l.UserID == t.UserID && l.SlackUserID != t.SlackUserID && l.Access == model.SlackFullAccess{}
	}):
		return nil, model.SlackRefusal{Reason: model.SlackLinkedElsewhere}
	}
	if held == nil {
		s.links = append(s.links, &model.SlackLink{InstallID: t.InstallID, SlackUserID: t.SlackUserID, UserID: t.UserID, Access: model.SlackFullAccess{},
			CreatedAt: time.Now()})
	}
	for key, held := range s.userTokens {
		if held.InstallID == t.InstallID && (held.SlackUserID == t.SlackUserID || held.UserID == t.UserID) {
			delete(s.userTokens, key)
		}
	}
	stored := *t
	stored.CreatedAt, stored.UpdatedAt = time.Now(), time.Now()
	s.userTokens[t.InstallID+"/"+t.SlackUserID] = &stored
	out := stored
	return &out, nil
}

func (s *slackStore) GetFoundrySlackUserToken(_ context.Context, installID, userID string) (*model.SlackUserToken, error) {
	if s.fail != nil {
		return nil, s.fail
	}
	for _, t := range s.userTokens {
		linked := slices.ContainsFunc(s.links, func(l *model.SlackLink) bool {
			return l.InstallID == installID && l.SlackUserID == t.SlackUserID && l.UserID == userID && l.Access == model.SlackFullAccess{}
		})
		if t.InstallID == installID && t.UserID == userID && linked {
			out := *t
			return &out, nil
		}
	}
	return nil, foundrystore.ErrNotFound
}

func (s *slackStore) GetFoundrySlackUserTokenBySlackUser(_ context.Context, installID, slackUserID string) (*model.SlackUserToken, error) {
	if s.fail != nil {
		return nil, s.fail
	}
	t, ok := s.userTokens[installID+"/"+slackUserID]
	if !ok {
		return nil, foundrystore.ErrNotFound
	}
	out := *t
	return &out, nil
}

// DeleteFoundrySlackUserToken deletes t only while its row holds that very
// token, as the store does.
func (s *slackStore) DeleteFoundrySlackUserToken(_ context.Context, t *model.SlackUserToken) error {
	key := t.InstallID + "/" + t.SlackUserID
	held, ok := s.userTokens[key]
	if !ok || held.UserID != t.UserID || held.Token.KeyID != t.Token.KeyID || !bytes.Equal(held.Token.Sealed, t.Token.Sealed) {
		return foundrystore.ErrNotFound
	}
	delete(s.userTokens, key)
	return nil
}

func (s *slackStore) DeleteFoundrySlackUserTokens(_ context.Context, installID string, slackUserIDs []string, revokedAt time.Time) (int64, error) {
	if s.fail != nil {
		return 0, s.fail
	}
	var n int64
	for _, id := range slackUserIDs {
		if t, ok := s.userTokens[installID+"/"+id]; ok && !t.UpdatedAt.Truncate(time.Second).After(revokedAt) {
			delete(s.userTokens, installID+"/"+id)
			n++
		}
	}
	return n, nil
}

// signedIn gives user-2 (slackGrace) a sign-in to the fixtures' install with
// the scopes, sealed as the API seals it.
func (f slackFixture) signedIn(t *testing.T, scopes ...string) {
	t.Helper()
	sealed, keyID, err := f.keys.Seal([]byte("xoxp-grace"), model.SlackUserTokenContext("inst-1", slackGrace))
	require.NoError(t, err)
	f.db.links = append(f.db.links, &model.SlackLink{InstallID: "inst-1", SlackUserID: slackGrace, UserID: "user-2", Access: model.SlackFullAccess{}})
	f.db.userTokens["inst-1/"+slackGrace] = &model.SlackUserToken{InstallID: "inst-1", SlackUserID: slackGrace, UserID: "user-2", SlackName: "Grace",
		Token: model.SlackSealedToken{Sealed: sealed, KeyID: keyID}, Scopes: scopes,
		CreatedAt: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), UpdatedAt: time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)}
}

// userSearchFixture is a fixture whose deployment offers sign-ins, with the
// fixtures' install, and users.info answering Grace.
func userSearchFixture(t *testing.T) slackFixture {
	t.Helper()
	f := newSlackFixture(t)
	f.cfg.Foundry.Slack.UserSearch = config.SlackUserSearchRealtime
	f.db.install(t, f.keys, model.SlackPerPerson{})
	f.slack.answer("users.info", http.StatusOK, slackUserJSON(slackGrace, "grace@acme.com", func(u map[string]any) {
		u["profile"] = map[string]any{"display_name": "Grace"}
	}))
	return f
}

// userGrantJSON is oauth.v2.access's answer to Grace's sign-in.
func userGrantJSON(mutate func(g, user map[string]any)) string {
	user := map[string]any{"id": slackGrace, "scope": strings.Join(slack.RealtimeSearch.UserScopes(), ","), "access_token": "xoxp-grace", "token_type": "user"}
	g := map[string]any{"ok": true, "app_id": "A0FOUNDRY", "team": map[string]any{"id": slackTeam}, "enterprise": nil,
		"is_enterprise_install": false, "authed_user": user}
	if mutate != nil {
		mutate(g, user)
	}
	b, _ := json.Marshal(g)
	return string(b)
}

func TestStartFoundrySlackUserSearch(t *testing.T) {
	start := func(f slackFixture, user string) (*foundryv1.StartFoundrySlackUserSearchResponse, error) {
		return f.s.StartFoundrySlackUserSearch(as(user), &foundryv1.StartFoundrySlackUserSearchRequest{WorkspaceId: slackWS})
	}
	t.Run("sends a member to Slack for user scopes alone, with a sign-in state of theirs", func(t *testing.T) {
		f := userSearchFixture(t)
		resp, err := start(f, "user-2")
		require.NoError(t, err)
		u, err := url.Parse(resp.GetAuthorizeUrl())
		require.NoError(t, err)
		assert.Equal(t, f.slack.URL+"/oauth/v2/authorize", u.Scheme+"://"+u.Host+u.Path)
		q := u.Query()
		assert.Equal(t, "1.2", q.Get("client_id"))
		assert.Equal(t, "search:read.public,search:read.private,search:read.im,search:read.mpim,users:read", q.Get("user_scope"))
		assert.False(t, q.Has("scope"), "no bot scope")
		assert.Equal(t, "https://foundry.example.com/slack/connected", q.Get("redirect_uri"))
		assert.Equal(t, slackTeam, q.Get("team"), "the installed Slack workspace")
		state := q.Get("state")
		assert.Len(t, state, 43, "32 random bytes")
		st := f.db.states[hashToken(state)]
		require.NotNil(t, st, "only its hash is kept")
		assert.Equal(t, model.SlackStateConnect, st.Purpose)
		assert.Equal(t, slackWS, st.WorkspaceID)
		assert.Equal(t, "user-2", st.UserID)
		assert.Equal(t, 10*time.Minute, st.ttl)
		assert.Empty(t, f.slack.called(), "Slack isn't called")
	})
	t.Run("asks for search.messages's one scope where the deployment searches with it", func(t *testing.T) {
		f := userSearchFixture(t)
		f.cfg.Foundry.Slack.UserSearch = config.SlackUserSearchLegacy
		resp, err := start(f, "user-2")
		require.NoError(t, err)
		u, err := url.Parse(resp.GetAuthorizeUrl())
		require.NoError(t, err)
		assert.Equal(t, "search:read", u.Query().Get("user_scope"))
	})
	t.Run("refused", func(t *testing.T) {
		for name, c := range map[string]struct {
			mutate func(f slackFixture)
			user   string
			reason string
			code   codes.Code
		}{
			"the flag off": {mutate: func(f slackFixture) { f.cfg.Foundry.Slack.UserSearch = config.SlackUserSearchOff }, reason: "FOUNDRY_SLACK_USER_SEARCH_DISABLED",
				code: codes.FailedPrecondition},
			"a standalone install": {mutate: func(f slackFixture) { f.cfg.Host.Local = true }, reason: "FOUNDRY_SLACK_USER_SEARCH_DISABLED",
				code: codes.FailedPrecondition},
			"Slack off":              {mutate: func(f slackFixture) { f.cfg.Foundry.Slack.Enabled = false }, reason: "FOUNDRY_SLACK_DISABLED", code: codes.FailedPrecondition},
			"Founder off":            {mutate: func(f slackFixture) { f.cfg.Foundry.Agent.Enabled = false }, reason: "FOUNDRY_AGENT_DISABLED", code: codes.FailedPrecondition},
			"no install":             {mutate: func(f slackFixture) { f.db.installs = nil }, reason: "FOUNDRY_SLACK_APP_NOT_INSTALLED", code: codes.FailedPrecondition},
			"no member":              {user: "user-9", code: codes.PermissionDenied},
			"members unreadable":     {mutate: func(f slackFixture) { f.s.deps.People = slackPeople{err: errors.New("down")} }, code: codes.Unavailable},
			"no keyring":             {mutate: func(f slackFixture) { f.s.deps.ConnectorKeys = nil }, code: codes.Unavailable},
			"the store down":         {mutate: func(f slackFixture) { f.db.fail = errors.New("down") }, code: codes.Internal},
			"no one to ask (People)": {mutate: func(f slackFixture) { f.s.deps.People = nil }, code: codes.PermissionDenied},
		} {
			f := userSearchFixture(t)
			if c.mutate != nil {
				c.mutate(f)
			}
			user := c.user
			if user == "" {
				user = "user-2"
			}
			_, err := start(f, user)
			assert.Equal(t, c.code, status.Code(err), name)
			reason, _ := slackReason(t, err)
			assert.Equal(t, c.reason, reason, name)
			assert.Empty(t, f.db.states, name)
		}
		f := userSearchFixture(t)
		_, err := f.s.StartFoundrySlackUserSearch(as("user-2"), &foundryv1.StartFoundrySlackUserSearchRequest{})
		assert.Equal(t, codes.InvalidArgument, status.Code(err))
		_, err = f.s.StartFoundrySlackUserSearch(ports.WithActor(context.Background(), ports.Actor{Source: ports.SourceMCP, UserID: "user-2"}),
			&foundryv1.StartFoundrySlackUserSearchRequest{WorkspaceId: slackWS})
		assert.Equal(t, codes.PermissionDenied, status.Code(err), "an agent")
	})
}

func TestFinishFoundrySlackUserSearch(t *testing.T) {
	started := func(t *testing.T, f slackFixture, user string) string {
		t.Helper()
		resp, err := f.s.StartFoundrySlackUserSearch(as(user), &foundryv1.StartFoundrySlackUserSearchRequest{WorkspaceId: slackWS})
		require.NoError(t, err)
		u, _ := url.Parse(resp.GetAuthorizeUrl())
		return u.Query().Get("state")
	}
	finishIn := func(f slackFixture, ws, user, state string) (*foundryv1.FoundrySlackUserSearch, error) {
		resp, err := f.s.FinishFoundrySlackUserSearch(as(user), &foundryv1.FinishFoundrySlackUserSearchRequest{WorkspaceId: ws,
			Answer: &foundryv1.FinishFoundrySlackUserSearchRequest_Code{Code: "the code"}, State: state})
		return resp.GetSearch(), err
	}
	finish := func(f slackFixture, user, state string) (*foundryv1.FoundrySlackUserSearch, error) {
		return finishIn(f, slackWS, user, state)
	}
	// revoked is whether Slack was asked to revoke Grace's new token.
	revoked := func(f slackFixture) bool {
		return f.slack.call("auth.revoke").auth == "Bearer xoxp-grace"
	}
	t.Run("keeps the token sealed under the install and Slack user, and links them", func(t *testing.T) {
		f := userSearchFixture(t)
		f.slack.answer("oauth.v2.access", http.StatusOK, userGrantJSON(nil))
		state := started(t, f, "user-2")
		got, err := finish(f, "user-2", state)
		require.NoError(t, err)
		assert.True(t, got.GetAvailable())
		assert.True(t, got.GetConnected())
		assert.Equal(t, slackGrace, got.GetSlackUserId())
		assert.Equal(t, "Grace", got.GetSlackName(), "users.info's display name")
		assert.Equal(t, slack.RealtimeSearch.UserScopes(), got.GetScopes())
		assert.Equal(t, []foundryv1.FoundrySlackConversationType{
			foundryv1.FoundrySlackConversationType_FOUNDRY_SLACK_CONVERSATION_TYPE_PUBLIC_CHANNEL,
			foundryv1.FoundrySlackConversationType_FOUNDRY_SLACK_CONVERSATION_TYPE_PRIVATE_CHANNEL,
			foundryv1.FoundrySlackConversationType_FOUNDRY_SLACK_CONVERSATION_TYPE_GROUP_DM,
			foundryv1.FoundrySlackConversationType_FOUNDRY_SLACK_CONVERSATION_TYPE_DIRECT_MESSAGE,
		}, got.GetConversationTypes())
		held := f.db.userTokens["inst-1/"+slackGrace]
		require.NotNil(t, held)
		assert.Equal(t, "user-2", held.UserID)
		assert.Equal(t, "Grace", held.SlackName, "kept, so Get asks Slack nothing")
		token, err := f.keys.Open(held.Token.Sealed, held.Token.KeyID, model.SlackUserTokenContext("inst-1", slackGrace))
		require.NoError(t, err)
		assert.Equal(t, "xoxp-grace", string(token))
		_, err = f.keys.Open(held.Token.Sealed, held.Token.KeyID, "inst-1")
		assert.Error(t, err, "never opens as the bot's token")
		link, err := f.db.GetFoundrySlackLink(context.Background(), "inst-1", slackGrace)
		require.NoError(t, err)
		assert.Equal(t, "user-2", link.UserID, "the sign-in links them")
		call := f.slack.call("oauth.v2.access")
		form, err := url.ParseQuery(string(call.body))
		require.NoError(t, err)
		assert.Equal(t, "the code", form.Get("code"))
		assert.Equal(t, "https://foundry.example.com/slack/connected", form.Get("redirect_uri"))
		assert.True(t, strings.HasPrefix(call.auth, "Basic "), "the app's credentials")
		assert.Equal(t, "Bearer xoxb-live", f.slack.call("users.info").auth, "asked with the bot")
		assert.NotContains(t, f.slack.called(), "auth.revoke")
		// The state is spent.
		_, err = finish(f, "user-2", state)
		assert.Equal(t, "FOUNDRY_SLACK_CONNECT_EXPIRED", reasonOf(err))
	})
	t.Run("with search.messages, its one scope searches every kind", func(t *testing.T) {
		f := userSearchFixture(t)
		f.cfg.Foundry.Slack.UserSearch = config.SlackUserSearchLegacy
		f.slack.answer("oauth.v2.access", http.StatusOK, userGrantJSON(func(_, u map[string]any) { u["scope"] = "search:read" }))
		got, err := finish(f, "user-2", started(t, f, "user-2"))
		require.NoError(t, err)
		assert.Equal(t, []string{"search:read"}, got.GetScopes())
		assert.Len(t, got.GetConversationTypes(), 4)
		assert.NotNil(t, f.db.userTokens["inst-1/"+slackGrace])
	})
	t.Run("a grant of the other method's scopes is refused", func(t *testing.T) {
		f := userSearchFixture(t)
		f.cfg.Foundry.Slack.UserSearch = config.SlackUserSearchLegacy
		f.slack.answer("oauth.v2.access", http.StatusOK, userGrantJSON(nil))
		_, err := finish(f, "user-2", started(t, f, "user-2"))
		assert.Equal(t, "FOUNDRY_SLACK_SCOPES", reasonOf(err))
		assert.Empty(t, f.db.userTokens)
		assert.True(t, revoked(f))
	})
	t.Run("signing in again replaces the token and keeps the link", func(t *testing.T) {
		f := userSearchFixture(t)
		f.signedIn(t, "search:read.public")
		f.slack.answer("oauth.v2.access", http.StatusOK, userGrantJSON(func(_, u map[string]any) {
			u["scope"], u["access_token"] = "search:read.public,search:read.im", "xoxp-grace-2"
		}))
		got, err := finish(f, "user-2", started(t, f, "user-2"))
		require.NoError(t, err)
		assert.Equal(t, []string{"search:read.public", "search:read.im"}, got.GetScopes())
		assert.Equal(t, []foundryv1.FoundrySlackConversationType{
			foundryv1.FoundrySlackConversationType_FOUNDRY_SLACK_CONVERSATION_TYPE_PUBLIC_CHANNEL,
			foundryv1.FoundrySlackConversationType_FOUNDRY_SLACK_CONVERSATION_TYPE_DIRECT_MESSAGE,
		}, got.GetConversationTypes(), "only what was granted")
		assert.Len(t, f.db.links, 1)
		held := f.db.userTokens["inst-1/"+slackGrace]
		token, err := f.keys.Open(held.Token.Sealed, held.Token.KeyID, model.SlackUserTokenContext("inst-1", slackGrace))
		require.NoError(t, err)
		assert.Equal(t, "xoxp-grace-2", string(token))
	})
	t.Run("a sign-in again that fails leaves the token kept working", func(t *testing.T) {
		// Slack gives the same token to a person who authorizes again.
		for name, c := range map[string]struct {
			userInfo func(f slackFixture)
			refusal  error
		}{
			"users.info down":   {userInfo: func(f slackFixture) { f.slack.answer("users.info", http.StatusBadGateway, `{}`) }},
			"the store refuses": {refusal: model.SlackRefusal{Reason: model.SlackLinkedElsewhere}},
			"the store down":    {refusal: errors.New("down")},
		} {
			f := userSearchFixture(t)
			f.signedIn(t, "search:read.public")
			f.slack.answer("oauth.v2.access", http.StatusOK, userGrantJSON(nil))
			if c.userInfo != nil {
				c.userInfo(f)
			}
			state := started(t, f, "user-2")
			f.db.refusal = c.refusal
			_, err := finish(f, "user-2", state)
			require.Error(t, err, name)
			assert.NotContains(t, f.slack.called(), "auth.revoke", name)
			assert.Contains(t, f.db.userTokens, "inst-1/"+slackGrace, name)
		}
		// Someone else signing in as a Slack user whose token is kept
		// leaves that person's token working too.
		f := userSearchFixture(t)
		f.signedIn(t, "search:read.public")
		f.slack.answer("oauth.v2.access", http.StatusOK, userGrantJSON(nil))
		_, err := finish(f, "user-3", started(t, f, "user-3"))
		assert.Equal(t, "FOUNDRY_SLACK_USER_TAKEN", reasonOf(err))
		assert.NotContains(t, f.slack.called(), "auth.revoke")
		// A different token than the one kept is revoked.
		f = userSearchFixture(t)
		f.signedIn(t, "search:read.public")
		f.slack.answer("oauth.v2.access", http.StatusOK, userGrantJSON(func(_, u map[string]any) { u["access_token"] = "xoxp-grace-2" }))
		f.slack.answer("users.info", http.StatusBadGateway, `{}`)
		_, err = finish(f, "user-2", started(t, f, "user-2"))
		require.Error(t, err)
		assert.Equal(t, "Bearer xoxp-grace-2", f.slack.call("auth.revoke").auth)
		// Whether it is kept can't be read: left live at Slack.
		f = userSearchFixture(t)
		f.slack.answer("oauth.v2.access", http.StatusOK, userGrantJSON(nil))
		f.slack.answer("users.info", http.StatusBadGateway, `{}`)
		state := started(t, f, "user-2")
		f.s.deps.DB = keptUnreadable{f.db}
		_, err = finish(f, "user-2", state)
		require.Error(t, err)
		assert.NotContains(t, f.slack.called(), "auth.revoke")
	})
	t.Run("inside a Grid org, a member of the installed workspace signed in to another of its workspaces", func(t *testing.T) {
		f := userSearchFixture(t)
		f.db.installs[0].EnterpriseID = "E0ORG0001"
		f.slack.answer("oauth.v2.access", http.StatusOK, userGrantJSON(func(g, _ map[string]any) {
			g["team"], g["enterprise"] = map[string]any{"id": "T0OTHER01"}, map[string]any{"id": "E0ORG0001"}
		}))
		f.slack.answer("users.info", http.StatusOK, slackUserJSON(slackGrace, "", func(u map[string]any) {
			u["team_id"], u["enterprise_user"] = "T0OTHER01", map[string]any{"enterprise_id": "E0ORG0001", "teams": []string{"T0OTHER01", slackTeam}}
		}))
		got, err := finish(f, "user-2", started(t, f, "user-2"))
		require.NoError(t, err)
		assert.True(t, got.GetConnected())
	})
	t.Run("a state that isn't this sign-in's to spend", func(t *testing.T) {
		f := userSearchFixture(t)
		f.slack.answer("oauth.v2.access", http.StatusOK, userGrantJSON(nil))
		state := started(t, f, "user-2")
		_, err := finish(f, "user-2", "nope")
		assert.Equal(t, "FOUNDRY_SLACK_CONNECT_EXPIRED", reasonOf(err), "unknown")
		_, err = finish(f, "user-3", state)
		assert.Equal(t, "FOUNDRY_SLACK_CONNECT_EXPIRED", reasonOf(err), "another's")
		_, err = f.s.FinishFoundrySlackInstall(as("user-2"), &foundryv1.FinishFoundrySlackInstallRequest{Answer: finishCode("the code"), State: state})
		assert.Equal(t, "FOUNDRY_SLACK_INSTALL_EXPIRED", reasonOf(err), "an install's finish never spends a sign-in")
		assert.False(t, f.db.states[hashToken(state)].used)
		f.db.states[hashToken(state)].ExpiresAt = time.Now().Add(-time.Second)
		_, err = finish(f, "user-2", state)
		assert.Equal(t, "FOUNDRY_SLACK_CONNECT_EXPIRED", reasonOf(err), "expired")
		for name, st := range map[string]model.SlackInstallState{
			"an install's":        {WorkspaceID: slackWS, UserID: "user-2", Purpose: model.SlackStateInstall},
			"another workspace's": {WorkspaceID: "ws-other", UserID: "user-2", Purpose: model.SlackStateConnect},
		} {
			st.StateHash, st.ExpiresAt = hashToken(name), time.Now().Add(time.Minute)
			f.db.states[st.StateHash] = &slackState{SlackInstallState: st}
			_, err = finish(f, "user-2", name)
			assert.Equal(t, "FOUNDRY_SLACK_CONNECT_EXPIRED", reasonOf(err), name)
		}
		assert.NotContains(t, f.slack.called(), "oauth.v2.access", "Slack isn't asked")
		assert.Empty(t, f.db.userTokens)
	})
	t.Run("a cancel spends the state", func(t *testing.T) {
		f := userSearchFixture(t)
		state := started(t, f, "user-2")
		_, err := f.s.FinishFoundrySlackUserSearch(as("user-2"), &foundryv1.FinishFoundrySlackUserSearchRequest{WorkspaceId: slackWS,
			Answer: &foundryv1.FinishFoundrySlackUserSearchRequest_Error{Error: "access_denied"}, State: state})
		assert.Equal(t, "FOUNDRY_SLACK_CANCELLED", reasonOf(err))
		assert.True(t, f.db.states[hashToken(state)].used)
		assert.Empty(t, f.slack.called())
	})
	t.Run("someone no longer allowed to before Slack returns", func(t *testing.T) {
		for name, mutate := range map[string]func(f slackFixture){
			"no longer a member":  func(f slackFixture) { f.s.deps.People = slackPeople{roles: map[string]ports.Role{}} },
			"the flag turned off": func(f slackFixture) { f.cfg.Foundry.Slack.UserSearch = config.SlackUserSearchOff },
			"the install removed": func(f slackFixture) { f.db.installs = nil },
		} {
			f := userSearchFixture(t)
			f.slack.answer("oauth.v2.access", http.StatusOK, userGrantJSON(nil))
			state := started(t, f, "user-2")
			mutate(f)
			_, err := finish(f, "user-2", state)
			assert.Error(t, err, name)
			assert.NotContains(t, f.slack.called(), "oauth.v2.access", name)
			assert.Empty(t, f.db.userTokens, name)
		}
	})
	t.Run("Slack refuses the code, or can't be reached: there is no token to revoke", func(t *testing.T) {
		for name, c := range map[string]struct {
			code   int
			answer string
			reason string
			grpc   codes.Code
		}{
			"a code Slack refuses": {http.StatusOK, `{"ok":false,"error":"invalid_code"}`, "FOUNDRY_SLACK_REFUSED", codes.FailedPrecondition},
			"Slack down":           {http.StatusBadGateway, `{}`, "", codes.Unavailable},
			"an install's grant":   {http.StatusOK, grantJSON(nil), "", codes.Unavailable},
			"an org-wide install": {http.StatusOK, userGrantJSON(func(g, _ map[string]any) { g["is_enterprise_install"] = true }),
				"", codes.Unavailable},
		} {
			f := userSearchFixture(t)
			f.slack.answer("oauth.v2.access", c.code, c.answer)
			_, err := finish(f, "user-2", started(t, f, "user-2"))
			assert.Equal(t, c.grpc, status.Code(err), name)
			assert.Equal(t, c.reason, reasonOf(err), name)
			assert.Empty(t, f.db.userTokens, name)
			assert.NotContains(t, f.slack.called(), "auth.revoke", name)
		}
	})
	t.Run("a token refused is revoked at Slack", func(t *testing.T) {
		for name, c := range map[string]struct {
			grant    func(g, user map[string]any)
			userInfo func(f slackFixture)
			refusal  error
			reason   string
			code     codes.Code
		}{
			"another app": {grant: func(g, _ map[string]any) { g["app_id"] = "A0OTHER" }, code: codes.Internal},
			"another Slack workspace": {grant: func(g, _ map[string]any) { g["team"] = map[string]any{"id": "T0OTHER01"} },
				reason: "FOUNDRY_SLACK_CONNECT_TEAM", code: codes.FailedPrecondition},
			"another Grid org's workspace": {grant: func(g, _ map[string]any) {
				g["team"], g["enterprise"] = map[string]any{"id": "T0OTHER01"}, map[string]any{"id": "E0OTHER01"}
			}, reason: "FOUNDRY_SLACK_CONNECT_TEAM", code: codes.FailedPrecondition},
			"a guest": {userInfo: func(f slackFixture) {
				f.slack.answer("users.info", http.StatusOK, slackUserJSON(slackGrace, "", func(u map[string]any) { u["is_restricted"] = true }))
			}, reason: "FOUNDRY_SLACK_CONNECT_NOT_A_MEMBER", code: codes.FailedPrecondition},
			"someone Slack doesn't know": {userInfo: func(f slackFixture) {
				f.slack.answer("users.info", http.StatusOK, `{"ok":false,"error":"user_not_found"}`)
			}, reason: "FOUNDRY_SLACK_CONNECT_NOT_A_MEMBER", code: codes.FailedPrecondition},
			"users.info down": {userInfo: func(f slackFixture) { f.slack.answer("users.info", http.StatusBadGateway, `{}`) }, code: codes.Unavailable},
			"no kind of conversation granted": {grant: func(_, u map[string]any) { u["scope"] = "users:read" },
				reason: "FOUNDRY_SLACK_SCOPES", code: codes.FailedPrecondition},
			"a Slack user linked to someone else": {refusal: model.SlackRefusal{Reason: model.SlackUserTaken},
				reason: "FOUNDRY_SLACK_USER_TAKEN", code: codes.FailedPrecondition},
			"someone linked to another Slack user": {refusal: model.SlackRefusal{Reason: model.SlackLinkedElsewhere},
				reason: "FOUNDRY_SLACK_LINKED_ELSEWHERE", code: codes.FailedPrecondition},
			"the install gone meanwhile": {refusal: foundrystore.ErrNotFound, reason: "FOUNDRY_SLACK_APP_NOT_INSTALLED", code: codes.FailedPrecondition},
			"a refusal unheard of":       {refusal: model.SlackRefusal{Reason: "unheard of"}, code: codes.Internal},
			"the store down":             {refusal: errors.New("down"), code: codes.Internal},
		} {
			f := userSearchFixture(t)
			f.slack.answer("oauth.v2.access", http.StatusOK, userGrantJSON(c.grant))
			if c.userInfo != nil {
				c.userInfo(f)
			}
			state := started(t, f, "user-2")
			f.db.refusal = c.refusal
			_, err := finish(f, "user-2", state)
			assert.Equal(t, c.code, status.Code(err), name)
			assert.Equal(t, c.reason, reasonOf(err), name)
			assert.Empty(t, f.db.userTokens, name)
			assert.True(t, revoked(f), name)
		}
	})
	t.Run("the store's own rules on links", func(t *testing.T) {
		f := userSearchFixture(t)
		f.slack.answer("oauth.v2.access", http.StatusOK, userGrantJSON(nil))
		f.db.links = []*model.SlackLink{{InstallID: "inst-1", SlackUserID: slackGrace, UserID: "user-1", Access: model.SlackFullAccess{}}}
		_, err := finish(f, "user-2", started(t, f, "user-2"))
		assert.Equal(t, "FOUNDRY_SLACK_USER_TAKEN", reasonOf(err))
		f.db.links = []*model.SlackLink{{InstallID: "inst-1", SlackUserID: "U0OTHER01", UserID: "user-2", Access: model.SlackFullAccess{}}}
		_, err = finish(f, "user-2", started(t, f, "user-2"))
		assert.Equal(t, "FOUNDRY_SLACK_LINKED_ELSEWHERE", reasonOf(err))
		assert.Empty(t, f.db.userTokens)
	})
	t.Run("malformed", func(t *testing.T) {
		f := userSearchFixture(t)
		for name, req := range map[string]*foundryv1.FinishFoundrySlackUserSearchRequest{
			"no workspace": {Answer: &foundryv1.FinishFoundrySlackUserSearchRequest_Code{Code: "c"}, State: "s"},
			"no code":      {WorkspaceId: slackWS, State: "s"},
			"no state":     {WorkspaceId: slackWS, Answer: &foundryv1.FinishFoundrySlackUserSearchRequest_Code{Code: "c"}},
			"long state": {WorkspaceId: slackWS, Answer: &foundryv1.FinishFoundrySlackUserSearchRequest_Code{Code: "c"},
				State: strings.Repeat("s", maxSlackArg+1)},
			"long code": {WorkspaceId: slackWS, Answer: &foundryv1.FinishFoundrySlackUserSearchRequest_Code{Code: strings.Repeat("c", maxSlackArg+1)},
				State: "s"},
			"an error of no form": {WorkspaceId: slackWS, Answer: &foundryv1.FinishFoundrySlackUserSearchRequest_Error{Error: "Access Denied!"}, State: "s"},
		} {
			_, err := f.s.FinishFoundrySlackUserSearch(as("user-2"), req)
			assert.Equal(t, codes.InvalidArgument, status.Code(err), name)
		}
		f.s.deps.DB = spendFails{f.db}
		_, err := finish(f, "user-2", "s")
		assert.Equal(t, codes.Internal, status.Code(err), "the store down")
		f.s.deps.DB = f.db
		f.cfg.Foundry.Slack.Enabled = false
		_, err = finish(f, "user-2", "s")
		assert.Equal(t, "FOUNDRY_SLACK_DISABLED", reasonOf(err))
	})
}

func TestGetFoundrySlackUserSearch(t *testing.T) {
	get := func(f slackFixture, user string) (*foundryv1.FoundrySlackUserSearch, error) {
		resp, err := f.s.GetFoundrySlackUserSearch(as(user), &foundryv1.GetFoundrySlackUserSearchRequest{WorkspaceId: slackWS})
		return resp.GetSearch(), err
	}
	t.Run("offered, not signed in", func(t *testing.T) {
		f := userSearchFixture(t)
		got, err := get(f, "user-2")
		require.NoError(t, err)
		assert.True(t, got.GetAvailable())
		assert.False(t, got.GetConnected())
		assert.Empty(t, got.GetSlackUserId())
		assert.Empty(t, f.slack.called(), "Slack isn't asked")
	})
	t.Run("signed in", func(t *testing.T) {
		f := userSearchFixture(t)
		f.signedIn(t, "search:read.private", "users:read")
		got, err := get(f, "user-2")
		require.NoError(t, err)
		assert.True(t, got.GetConnected())
		assert.Equal(t, slackGrace, got.GetSlackUserId())
		assert.Equal(t, "Grace", got.GetSlackName())
		assert.Equal(t, []string{"search:read.private", "users:read"}, got.GetScopes())
		assert.Equal(t, []foundryv1.FoundrySlackConversationType{foundryv1.FoundrySlackConversationType_FOUNDRY_SLACK_CONVERSATION_TYPE_PRIVATE_CHANNEL},
			got.GetConversationTypes())
		assert.Equal(t, time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC), got.GetConnectedAt().AsTime(), "the last sign-in")
		mine, err := get(f, "user-1")
		require.NoError(t, err)
		assert.False(t, mine.GetConnected(), "another's sign-in is theirs")
		assert.Empty(t, f.slack.called(), "the name kept at the sign-in: Slack isn't asked")
	})
	t.Run("signed in to the other method's scopes: connected, searching nothing", func(t *testing.T) {
		f := userSearchFixture(t)
		f.signedIn(t, "search:read.private", "users:read")
		f.cfg.Foundry.Slack.UserSearch = config.SlackUserSearchLegacy
		got, err := get(f, "user-2")
		require.NoError(t, err)
		assert.True(t, got.GetAvailable())
		assert.True(t, got.GetConnected(), "so they can connect again, or remove it")
		assert.Empty(t, got.GetConversationTypes())
	})
	t.Run("a sign-in kept while it isn't offered", func(t *testing.T) {
		f := userSearchFixture(t)
		f.signedIn(t, "search:read.public")
		f.cfg.Foundry.Slack.UserSearch = config.SlackUserSearchOff
		got, err := get(f, "user-2")
		require.NoError(t, err)
		assert.False(t, got.GetAvailable())
		assert.True(t, got.GetConnected(), "so it can be removed")
		assert.Empty(t, got.GetConversationTypes(), "no method to search with")
		f.cfg.Foundry.Slack.UserSearch, f.cfg.Foundry.Agent.Enabled = config.SlackUserSearchRealtime, false
		got, err = get(f, "user-2")
		require.NoError(t, err)
		assert.False(t, got.GetAvailable(), "Founder off")
	})
	t.Run("no install", func(t *testing.T) {
		f := userSearchFixture(t)
		f.db.installs = nil
		got, err := get(f, "user-2")
		require.NoError(t, err)
		assert.False(t, got.GetAvailable())
		assert.False(t, got.GetConnected())
	})
	t.Run("refused", func(t *testing.T) {
		f := userSearchFixture(t)
		_, err := f.s.GetFoundrySlackUserSearch(as("user-2"), &foundryv1.GetFoundrySlackUserSearchRequest{})
		assert.Equal(t, codes.InvalidArgument, status.Code(err))
		_, err = get(f, "user-9")
		assert.Equal(t, codes.PermissionDenied, status.Code(err), "no member")
		f.db.fail = errors.New("down")
		_, err = get(f, "user-2")
		assert.Equal(t, codes.Internal, status.Code(err))
		f.db.fail = nil
		f.s.deps.People = slackPeople{err: errors.New("down")}
		_, err = get(f, "user-2")
		assert.Equal(t, codes.Unavailable, status.Code(err))
		f.cfg.Foundry.Slack.Enabled = false
		_, err = get(f, "user-2")
		assert.Equal(t, "FOUNDRY_SLACK_DISABLED", reasonOf(err))
	})
}

func TestDeleteFoundrySlackUserSearch(t *testing.T) {
	remove := func(f slackFixture, user string) (*foundryv1.FoundrySlackUserSearch, error) {
		resp, err := f.s.DeleteFoundrySlackUserSearch(as(user), &foundryv1.DeleteFoundrySlackUserSearchRequest{WorkspaceId: slackWS})
		return resp.GetSearch(), err
	}
	t.Run("revokes the token at Slack, deletes it and keeps the link", func(t *testing.T) {
		f := userSearchFixture(t)
		f.signedIn(t, "search:read.public")
		got, err := remove(f, "user-2")
		require.NoError(t, err)
		assert.False(t, got.GetConnected())
		assert.Equal(t, "Bearer xoxp-grace", f.slack.call("auth.revoke").auth, "revoked with its own token")
		assert.Empty(t, f.db.userTokens)
		assert.Len(t, f.db.links, 1, "the link stays")
		_, err = remove(f, "user-2")
		assert.Equal(t, codes.NotFound, status.Code(err), "gone")
	})
	t.Run("deleted whatever Slack says, and wherever it isn't offered", func(t *testing.T) {
		for name, answer := range map[string][2]any{
			"revoked already": {http.StatusOK, `{"ok":false,"error":"token_revoked"}`},
			"Slack down":      {http.StatusBadGateway, `{}`},
		} {
			f := userSearchFixture(t)
			f.cfg.Foundry.Slack.UserSearch = config.SlackUserSearchOff
			f.signedIn(t, "search:read.public")
			f.slack.answer("auth.revoke", answer[0].(int), answer[1].(string))
			_, err := remove(f, "user-2")
			require.NoError(t, err, name)
			assert.Empty(t, f.db.userTokens, name)
		}
		f := userSearchFixture(t)
		f.signedIn(t, "search:read.public")
		f.s.deps.ConnectorKeys = nil
		_, err := remove(f, "user-2")
		require.NoError(t, err, "no keyring to open it: deleted unrevoked")
		assert.NotContains(t, f.slack.called(), "auth.revoke")
		assert.Empty(t, f.db.userTokens)
		f = userSearchFixture(t)
		f.signedIn(t, "search:read.public")
		f.db.userTokens["inst-1/"+slackGrace].Token.Sealed = []byte("not what was sealed")
		_, err = remove(f, "user-2")
		require.NoError(t, err, "a token that doesn't open: deleted unrevoked")
		assert.NotContains(t, f.slack.called(), "auth.revoke")
		assert.Empty(t, f.db.userTokens)
	})
	t.Run("refused", func(t *testing.T) {
		f := userSearchFixture(t)
		_, err := remove(f, "user-2")
		assert.Equal(t, codes.NotFound, status.Code(err), "never signed in")
		_, err = f.s.DeleteFoundrySlackUserSearch(as("user-2"), &foundryv1.DeleteFoundrySlackUserSearchRequest{})
		assert.Equal(t, codes.InvalidArgument, status.Code(err))
		f.signedIn(t, "search:read.public")
		f.s.deps.DB = userTokenReplaced{f.db}
		got, err := remove(f, "user-2")
		require.NoError(t, err, "signed in again meanwhile")
		assert.True(t, got.GetConnected(), "the new sign-in stays")
		f.s.deps.DB = userTokenDeleteFails{f.db}
		_, err = remove(f, "user-2")
		assert.Equal(t, codes.Internal, status.Code(err))
		f.s.deps.DB = f.db
		f.db.fail = errors.New("down")
		_, err = remove(f, "user-2")
		assert.Equal(t, codes.Internal, status.Code(err))
		f.db.fail = nil
		f.db.installs = nil
		_, err = remove(f, "user-2")
		assert.Equal(t, codes.NotFound, status.Code(err), "no install")
	})
}

type spendFails struct{ *slackStore }

func (spendFails) SpendFoundrySlackInstallState(context.Context, string, string, model.SlackStatePurpose) (*model.SlackInstallState, error) {
	return nil, errors.New("down")
}

type userTokenDeleteFails struct{ *slackStore }

func (userTokenDeleteFails) DeleteFoundrySlackUserToken(context.Context, *model.SlackUserToken) error {
	return errors.New("down")
}

// userTokenReplaced is a sign-in again landing just before the delete.
type userTokenReplaced struct{ *slackStore }

func (s userTokenReplaced) DeleteFoundrySlackUserToken(ctx context.Context, t *model.SlackUserToken) error {
	renewed := *s.userTokens[t.InstallID+"/"+t.SlackUserID]
	renewed.Token.Sealed = append([]byte("renewed"), renewed.Token.Sealed...)
	s.userTokens[t.InstallID+"/"+t.SlackUserID] = &renewed
	return s.slackStore.DeleteFoundrySlackUserToken(ctx, t)
}

type keptUnreadable struct{ *slackStore }

func (keptUnreadable) GetFoundrySlackUserTokenBySlackUser(context.Context, string, string) (*model.SlackUserToken, error) {
	return nil, errors.New("down")
}

// Unlinking someone revokes the token of their sign-in at Slack, and the
// store deletes it with the link.
func TestDeleteFoundrySlackLinkRevokesTheSignIn(t *testing.T) {
	f := userSearchFixture(t)
	f.signedIn(t, "search:read.public")
	_, err := f.s.DeleteFoundrySlackLink(as("user-3"), &foundryv1.DeleteFoundrySlackLinkRequest{WorkspaceId: slackWS, SlackUserId: slackGrace})
	require.NoError(t, err)
	assert.Equal(t, "Bearer xoxp-grace", f.slack.call("auth.revoke").auth)
	assert.Empty(t, f.db.userTokens)
	assert.Empty(t, f.db.links)
	// Without a sign-in nothing is revoked.
	f = userSearchFixture(t)
	f.db.links = []*model.SlackLink{{InstallID: "inst-1", SlackUserID: slackGrace, UserID: "user-2", Access: model.SlackFullAccess{}}}
	_, err = f.s.DeleteFoundrySlackLink(as("user-2"), &foundryv1.DeleteFoundrySlackLinkRequest{WorkspaceId: slackWS, SlackUserId: slackGrace})
	require.NoError(t, err)
	assert.NotContains(t, f.slack.called(), "auth.revoke")
}

// Slack's tokens_revoked of people's user tokens deletes their sign-ins and
// keeps their links; of the bot's token it ends the install, sign-ins and
// all.
func TestSlackUserTokensRevoked(t *testing.T) {
	event := func(t *testing.T, mutate func(e map[string]any)) []byte {
		t.Helper()
		var e map[string]any
		require.NoError(t, json.Unmarshal(fixture(t, "events/tokens_revoked_user.json"), &e))
		inner := e["event"].(map[string]any)
		inner["tokens"] = map[string]any{"oauth": []string{slackGrace, "U0NOONE01", "not an id"}}
		// After signedIn's sign-in.
		e["event_time"] = time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC).Unix()
		if mutate != nil {
			mutate(e)
		}
		b, _ := json.Marshal(e)
		return b
	}
	// at moves the event to team, in the Grid org org.
	at := func(team, org string) func(map[string]any) {
		return func(e map[string]any) {
			delete(e, "context_team_id")
			delete(e, "context_enterprise_id")
			e["authorizations"] = []map[string]any{{"team_id": team, "enterprise_id": org, "user_id": "U0BOT0001", "is_bot": true}}
		}
	}
	t.Run("deletes the users' tokens", func(t *testing.T) {
		f := userSearchFixture(t)
		f.signedIn(t, "search:read.public")
		resp := receive(t, f, event(t, nil))
		assert.EqualValues(t, http.StatusOK, resp.GetHttpStatus())
		assert.Empty(t, f.db.userTokens)
		assert.Len(t, f.db.links, 1, "the link stays")
		assert.Empty(t, f.db.uninstalls)
		assert.Empty(t, f.slack.called(), "no call to Slack")
	})
	t.Run("a sign-in since the revocation stays", func(t *testing.T) {
		f := userSearchFixture(t)
		f.signedIn(t, "search:read.public")
		receive(t, f, event(t, func(e map[string]any) { e["event_time"] = time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC).Unix() }))
		assert.Len(t, f.db.userTokens, 1, "kept after the event: Slack gave it after revoking the one before")
	})
	t.Run("a Grid user's token of another of the org's workspaces", func(t *testing.T) {
		f := userSearchFixture(t)
		f.db.installs[0].EnterpriseID = "E0ORG0001"
		f.signedIn(t, "search:read.public")
		receive(t, f, event(t, at("T0OTHER01", "E0ORG0001")))
		assert.Empty(t, f.db.userTokens)
	})
	t.Run("a team with no install, or nothing named", func(t *testing.T) {
		f := userSearchFixture(t)
		f.signedIn(t, "search:read.public")
		assert.EqualValues(t, http.StatusOK, receive(t, f, event(t, at("T0OTHER01", ""))).GetHttpStatus())
		assert.EqualValues(t, http.StatusOK, receive(t, f, event(t, at("T0OTHER01", "E0OTHER01"))).GetHttpStatus())
		assert.EqualValues(t, http.StatusOK, receive(t, f, event(t, func(e map[string]any) {
			e["event"].(map[string]any)["tokens"] = map[string]any{"oauth": []string{"not an id"}}
		})).GetHttpStatus())
		assert.Len(t, f.db.userTokens, 1)
	})
	t.Run("with the bot's token too, the install ends", func(t *testing.T) {
		f := userSearchFixture(t)
		receive(t, f, event(t, func(e map[string]any) {
			e["event"].(map[string]any)["tokens"] = map[string]any{"oauth": []string{slackGrace}, "bot": []string{"U0BOT0001"}}
		}))
		assert.Len(t, f.db.uninstalls, 1)
	})
	t.Run("a store that fails is retried by Slack", func(t *testing.T) {
		f := userSearchFixture(t)
		f.db.fail = errors.New("down")
		_, err := f.s.ReceiveSlackRequest(door(), signed(foundryv1.SlackRoute_SLACK_ROUTE_EVENTS, event(t, nil)))
		assert.Equal(t, codes.Unavailable, status.Code(err))
	})
}
