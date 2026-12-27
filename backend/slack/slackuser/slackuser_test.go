package slackuser_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/agent"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/pkg/secretbox"
	"github.com/helixdb/helix-foundry/backend/slack"
	"github.com/helixdb/helix-foundry/backend/slack/slackuser"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// tokens is the store: one install of ws-1, and its people's tokens by
// Foundry user.
type tokens struct {
	install *model.SlackInstall
	held    map[string]*model.SlackUserToken
	deleted []string
	// fail fails every read of the install, readFail the token's, and
	// deleteFail its delete.
	fail, readFail, deleteFail error
}

func (s *tokens) GetFoundrySlackInstall(_ context.Context, ws string) (*model.SlackInstall, error) {
	if s.fail != nil {
		return nil, s.fail
	}
	if s.install == nil || s.install.WorkspaceID != ws {
		return nil, store.ErrNotFound
	}
	return s.install, nil
}

func (s *tokens) GetFoundrySlackUserToken(_ context.Context, installID, userID string) (*model.SlackUserToken, error) {
	if s.readFail != nil {
		return nil, s.readFail
	}
	t, ok := s.held[userID]
	if !ok || t.InstallID != installID {
		return nil, store.ErrNotFound
	}
	return t, nil
}

// DeleteFoundrySlackUserToken deletes t only while the row holds that very
// token, as the store does.
func (s *tokens) DeleteFoundrySlackUserToken(_ context.Context, t *model.SlackUserToken) error {
	if s.deleteFail != nil {
		return s.deleteFail
	}
	held, ok := s.held[t.UserID]
	if !ok || held.InstallID != t.InstallID || held.SlackUserID != t.SlackUserID || held.Token.KeyID != t.Token.KeyID ||
		!bytes.Equal(held.Token.Sealed, t.Token.Sealed) {
		return store.ErrNotFound
	}
	delete(s.held, t.UserID)
	s.deleted = append(s.deleted, t.InstallID+"/"+t.UserID)
	return nil
}

// people is the workspace's members.
type people struct {
	roles map[string]ports.Role
	err   error
}

func (people) MayManageAI(context.Context, string, string) bool    { return false }
func (people) DisplayName(context.Context, string) (string, error) { return "", nil }
func (p people) Member(_ context.Context, _, userID string) (ports.Member, error) {
	return ports.Member{Role: p.roles[userID]}, p.err
}

func fixture(t *testing.T) (*tokens, people, *secretbox.Keyring) {
	t.Helper()
	keys, err := secretbox.NewKeyring("k1", map[string][]byte{"k1": bytes.Repeat([]byte{7}, 32)})
	require.NoError(t, err)
	sealed, keyID, err := keys.Seal([]byte("xoxp-grace"), model.SlackUserTokenContext("inst-1", "U0GRACE01"))
	require.NoError(t, err)
	db := &tokens{install: &model.SlackInstall{ID: "inst-1", WorkspaceID: "ws-1"}, held: map[string]*model.SlackUserToken{
		"user-2": {InstallID: "inst-1", SlackUserID: "U0GRACE01", UserID: "user-2", Token: model.SlackSealedToken{Sealed: sealed, KeyID: keyID},
			Scopes: []string{"search:read.public", "search:read.im", "users:read"}},
	}}
	return db, people{roles: map[string]ports.Role{"user-2": ports.RoleMember}}, keys
}

func TestOpen(t *testing.T) {
	t.Run("a member's token, and what it may search", func(t *testing.T) {
		db, p, keys := fixture(t)
		got, err := slackuser.Open(context.Background(), db, p, keys, slack.RealtimeSearch, "ws-1", "user-2")
		require.NoError(t, err)
		assert.Equal(t, slack.Person{InstallID: "inst-1", SlackUserID: "U0GRACE01", Token: "xoxp-grace"}, got.Person)
		assert.Equal(t, []slack.ChannelType{slack.PublicChannels, slack.DirectMessages}, got.ChannelTypes)
		assert.Empty(t, db.deleted)
	})
	t.Run("what it may search depends on the method", func(t *testing.T) {
		db, p, keys := fixture(t)
		got, err := slackuser.Open(context.Background(), db, p, keys, slack.LegacySearch, "ws-1", "user-2")
		require.NoError(t, err, "another method's token still opens")
		assert.Empty(t, got.ChannelTypes, "but searches nothing")
		db.held["user-2"].Scopes = []string{"search:read"}
		got, err = slackuser.Open(context.Background(), db, p, keys, slack.LegacySearch, "ws-1", "user-2")
		require.NoError(t, err)
		assert.Equal(t, []slack.ChannelType{slack.PublicChannels, slack.PrivateChannels, slack.GroupDMs, slack.DirectMessages}, got.ChannelTypes)
		got, err = slackuser.Open(context.Background(), db, p, keys, slack.RealtimeSearch, "ws-1", "user-2")
		require.NoError(t, err)
		assert.Empty(t, got.ChannelTypes)
	})
	t.Run("a grantee or admin is a member too", func(t *testing.T) {
		for _, role := range []ports.Role{ports.RoleAdmin, ports.RoleOwner} {
			db, _, keys := fixture(t)
			_, err := slackuser.Open(context.Background(), db, people{roles: map[string]ports.Role{"user-2": role}}, keys, slack.RealtimeSearch, "ws-1", "user-2")
			require.NoError(t, err)
		}
	})
	t.Run("someone no longer a member has their token deleted", func(t *testing.T) {
		db, _, keys := fixture(t)
		_, err := slackuser.Open(context.Background(), db, people{}, keys, slack.RealtimeSearch, "ws-1", "user-2")
		assert.ErrorIs(t, err, slackuser.ErrNotMember)
		assert.Equal(t, []string{"inst-1/user-2"}, db.deleted)
		_, err = slackuser.Open(context.Background(), db, people{}, keys, slack.RealtimeSearch, "ws-1", "user-2")
		assert.ErrorIs(t, err, slackuser.ErrNotConnected, "gone")
	})
	t.Run("nothing to search with", func(t *testing.T) {
		db, p, keys := fixture(t)
		_, err := slackuser.Open(context.Background(), db, p, keys, slack.RealtimeSearch, "ws-1", "user-1")
		assert.ErrorIs(t, err, slackuser.ErrNotConnected, "never signed in")
		_, err = slackuser.Open(context.Background(), db, p, keys, slack.RealtimeSearch, "ws-2", "user-2")
		assert.ErrorIs(t, err, slackuser.ErrNotConnected, "no install")
	})
	t.Run("any doubt refuses", func(t *testing.T) {
		db, p, keys := fixture(t)
		_, err := slackuser.Open(context.Background(), db, nil, keys, slack.RealtimeSearch, "ws-1", "user-2")
		assert.Error(t, err, "no one to ask")
		_, err = slackuser.Open(context.Background(), db, p, nil, slack.RealtimeSearch, "ws-1", "user-2")
		assert.Error(t, err, "no keyring")
		_, err = slackuser.Open(context.Background(), db, people{err: errors.New("down")}, keys, slack.RealtimeSearch, "ws-1", "user-2")
		assert.Error(t, err, "members unreadable")
		assert.Empty(t, db.deleted, "kept while it can't be told")
		other, err := secretbox.NewKeyring("k1", map[string][]byte{"k1": bytes.Repeat([]byte{8}, 32)})
		require.NoError(t, err)
		_, err = slackuser.Open(context.Background(), db, p, other, slack.RealtimeSearch, "ws-1", "user-2")
		assert.Error(t, err, "another key")
		db.held["user-2"].SlackUserID = "U0OTHER01"
		_, err = slackuser.Open(context.Background(), db, p, keys, slack.RealtimeSearch, "ws-1", "user-2")
		assert.Error(t, err, "sealed for another Slack user: never opens")
		db.deleteFail = errors.New("down")
		_, err = slackuser.Open(context.Background(), db, people{}, keys, slack.RealtimeSearch, "ws-1", "user-2")
		assert.Error(t, err, "a former member's token that can't be deleted")
		assert.NotErrorIs(t, err, slackuser.ErrNotMember)
		for _, fail := range []*error{&db.readFail, &db.fail} {
			*fail = errors.New("down")
			_, err = slackuser.Open(context.Background(), db, p, keys, slack.RealtimeSearch, "ws-1", "user-2")
			assert.Error(t, err)
			assert.NotErrorIs(t, err, slackuser.ErrNotConnected)
		}
	})
}

// searcher is Slack's search: it answers found, or err, and records what
// it was asked; during runs while it searches.
type searcher struct {
	found  []slack.SearchMessage
	err    error
	asked  []slack.SearchQuery
	as     []slack.Person
	with   []slack.SearchAPI
	during func()
}

func (s *searcher) Search(_ context.Context, p slack.Person, api slack.SearchAPI, q slack.SearchQuery) ([]slack.SearchMessage, error) {
	s.asked, s.as, s.with = append(s.asked, q), append(s.as, p), append(s.with, api)
	if s.during != nil {
		s.during()
	}
	return s.found, s.err
}

// The agent's search checks what it asks as Slack's would: its caps and
// the kinds it names are Slack's.
func TestAgentLimitsAreSlacks(t *testing.T) {
	assert.Equal(t, slack.MaxSearchLimit, agent.MaxSlackResults)
	assert.Equal(t, slack.MaxSearchQuery, agent.MaxSlackQueryChars)
	kinds := make([]slack.ChannelType, len(agent.SlackChannelKinds))
	for i, name := range agent.SlackChannelKinds {
		kind, err := slack.ParseChannelType(name)
		require.NoError(t, err, name)
		kinds[i] = kind
	}
	for _, api := range slack.SearchAPIs {
		assert.ElementsMatch(t, api.ChannelTypesFor(api.UserScopes()), kinds, "every kind a full sign-in to %s grants, and only those", api)
	}
}

func TestConnected(t *testing.T) {
	db, p, keys := fixture(t)
	s := slackuser.Search{DB: db, People: p, Keys: keys, Slack: &searcher{}}
	got, err := s.Connected(context.Background(), "ws-1", "user-2")
	require.NoError(t, err)
	assert.Equal(t, "U0GRACE01", got)
	_, err = s.Connected(context.Background(), "ws-1", "user-1")
	assert.ErrorIs(t, err, agent.ErrSlackNotConnected, "never signed in")
	_, err = s.Connected(context.Background(), "ws-2", "user-2")
	assert.ErrorIs(t, err, agent.ErrSlackNotConnected, "no install")
	db.readFail = errors.New("down")
	_, err = s.Connected(context.Background(), "ws-1", "user-2")
	assert.Error(t, err)
	assert.NotErrorIs(t, err, agent.ErrSlackNotConnected)
	db.fail = errors.New("down")
	_, err = s.Connected(context.Background(), "ws-1", "user-2")
	assert.Error(t, err)
	assert.NotErrorIs(t, err, agent.ErrSlackNotConnected)
}

func TestSearch(t *testing.T) {
	q := agent.SlackQuery{Query: "Globex", Limit: 5, After: time.Unix(1765000000, 0)}
	open := func(t *testing.T) (*tokens, *searcher, slackuser.Search) {
		db, p, keys := fixture(t)
		slackAPI := &searcher{found: []slack.SearchMessage{{ChannelID: "C0SALES01", ChannelName: "sales", TS: "1765000000.000100",
			AuthorName: "Ada", Content: "Globex renews in March", Permalink: "https://acme.slack.com/archives/C0SALES01/p1765000000000100"}}}
		return db, slackAPI, slackuser.Search{DB: db, People: p, Keys: keys, Slack: slackAPI, API: slack.RealtimeSearch}
	}
	refusal := func(t *testing.T, err error) string {
		t.Helper()
		var r agent.SlackRefusal
		require.ErrorAs(t, err, &r)
		return r.Message
	}
	t.Run("as the member, in every kind they granted", func(t *testing.T) {
		_, slackAPI, s := open(t)
		got, err := s.Search(context.Background(), "ws-1", "user-2", "U0GRACE01", q)
		require.NoError(t, err)
		assert.Equal(t, []agent.SlackMessage{{ChannelID: "C0SALES01", ChannelName: "sales", TS: "1765000000.000100", AuthorName: "Ada",
			Text: "Globex renews in March", Permalink: "https://acme.slack.com/archives/C0SALES01/p1765000000000100"}}, got)
		assert.Equal(t, []slack.SearchQuery{{Query: "Globex", ChannelTypes: []slack.ChannelType{slack.PublicChannels, slack.DirectMessages}, After: q.After,
			Limit: 5}}, slackAPI.asked)
		assert.Equal(t, []slack.Person{{InstallID: "inst-1", SlackUserID: "U0GRACE01", Token: "xoxp-grace"}}, slackAPI.as)
		assert.Equal(t, []slack.SearchAPI{slack.RealtimeSearch}, slackAPI.with)
	})
	t.Run("with search.messages, every kind its one scope grants", func(t *testing.T) {
		db, slackAPI, s := open(t)
		db.held["user-2"].Scopes = []string{"search:read"}
		s.API = slack.LegacySearch
		_, err := s.Search(context.Background(), "ws-1", "user-2", "U0GRACE01", q)
		require.NoError(t, err)
		assert.Equal(t, []slack.ChannelType{slack.PublicChannels, slack.PrivateChannels, slack.GroupDMs, slack.DirectMessages}, slackAPI.asked[0].ChannelTypes)
		assert.Equal(t, []slack.SearchAPI{slack.LegacySearch}, slackAPI.with)
	})
	t.Run("a sign-in to the other method's scopes connects again", func(t *testing.T) {
		db, slackAPI, s := open(t)
		s.API = slack.LegacySearch
		_, err := s.Search(context.Background(), "ws-1", "user-2", "U0GRACE01", q)
		assert.Contains(t, refusal(t, err), "connect their Slack account again")
		assert.Empty(t, slackAPI.asked)
		assert.Empty(t, db.deleted, "kept: switching back reads it again")
	})
	t.Run("in the kinds asked, each granted", func(t *testing.T) {
		_, slackAPI, s := open(t)
		asked := q
		asked.Kinds = []string{"im"}
		_, err := s.Search(context.Background(), "ws-1", "user-2", "U0GRACE01", asked)
		require.NoError(t, err)
		assert.Equal(t, []slack.ChannelType{slack.DirectMessages}, slackAPI.asked[0].ChannelTypes)
		for _, kinds := range [][]string{{"private_channel"}, {"im", "mpim"}, {"files"}} {
			asked.Kinds = kinds
			_, err := s.Search(context.Background(), "ws-1", "user-2", "U0GRACE01", asked)
			assert.Equal(t, "The person let Foundry search only public_channel, im in Slack: search those.", refusal(t, err), kinds)
		}
		assert.Len(t, slackAPI.asked, 1, "a kind not granted asks Slack nothing")
	})
	t.Run("a token of another Slack user than the one asking", func(t *testing.T) {
		_, slackAPI, s := open(t)
		_, err := s.Search(context.Background(), "ws-1", "user-2", "U0BOB0001", q)
		assert.Contains(t, refusal(t, err), "changed")
		assert.Empty(t, slackAPI.asked)
	})
	t.Run("not connected, or no longer a member", func(t *testing.T) {
		db, slackAPI, s := open(t)
		_, err := s.Search(context.Background(), "ws-1", "user-1", "U0GRACE01", q)
		assert.Contains(t, refusal(t, err), "connect it again")
		s.People = people{}
		_, err = s.Search(context.Background(), "ws-1", "user-2", "U0GRACE01", q)
		assert.Contains(t, refusal(t, err), "no longer a member")
		assert.Equal(t, []string{"inst-1/user-2"}, db.deleted)
		assert.Empty(t, slackAPI.asked)
		s.People = nil
		_, err = s.Search(context.Background(), "ws-1", "user-2", "U0GRACE01", q)
		var r agent.SlackRefusal
		assert.False(t, errors.As(err, &r), "any doubt fails the call")
	})
	t.Run("a token Slack refuses is deleted", func(t *testing.T) {
		for _, code := range []string{"invalid_auth", "account_inactive", "token_revoked", "token_expired", "not_authed"} {
			db, slackAPI, s := open(t)
			slackAPI.err = &slack.APIError{Method: "assistant.search.context", Code: code}
			_, err := s.Search(context.Background(), "ws-1", "user-2", "U0GRACE01", q)
			assert.Contains(t, refusal(t, err), "connect it again", code)
			assert.Equal(t, []string{"inst-1/user-2"}, db.deleted, code)
		}
		db, slackAPI, s := open(t)
		slackAPI.err = &slack.APIError{Method: "assistant.search.context", Code: "token_revoked"}
		// The member signs in again while the search runs: Slack's refusal
		// was of the token before, and the new one stays.
		renewed := *db.held["user-2"]
		renewed.Token.Sealed = append([]byte(nil), renewed.Token.Sealed...)
		renewed.Token.Sealed[0] ^= 1
		slackAPI.during = func() { db.held["user-2"] = &renewed }
		_, err := s.Search(context.Background(), "ws-1", "user-2", "U0GRACE01", q)
		assert.Contains(t, refusal(t, err), "connect it again")
		assert.Empty(t, db.deleted, "a sign-in since stays")
		assert.Same(t, &renewed, db.held["user-2"])

		db, slackAPI, s = open(t)
		slackAPI.err = &slack.APIError{Method: "assistant.search.context", Code: "token_revoked"}
		db.deleteFail = errors.New("down")
		_, err = s.Search(context.Background(), "ws-1", "user-2", "U0GRACE01", q)
		var r agent.SlackRefusal
		assert.False(t, errors.As(err, &r), "a token that couldn't be deleted fails the call")
	})
	t.Run("Slack's other refusals, in words", func(t *testing.T) {
		for err, want := range map[error]string{
			&slack.RateLimitedError{Method: "assistant.search.context", RetryAfter: 1500 * time.Millisecond}: "wait 2 seconds",
			&slack.RateLimitedError{Method: "assistant.search.context", RetryAfter: time.Millisecond}:        "wait 1 seconds",
			&slack.APIError{Code: "missing_scope"}:                                                           "no longer covers",
			&slack.APIError{Code: "restricted_action"}:                                                       "guests",
			&slack.APIError{Code: "assistant_search_context_disabled"}:                                       "isn't available",
			&slack.APIError{Code: "feature_not_enabled"}:                                                     "isn't available",
			&slack.APIError{Code: "query_too_long"}:                                                          "fewer words",
		} {
			db, slackAPI, s := open(t)
			slackAPI.err = err
			_, got := s.Search(context.Background(), "ws-1", "user-2", "U0GRACE01", q)
			assert.Contains(t, refusal(t, got), want, err.Error())
			assert.Empty(t, db.deleted, err.Error())
		}
		_, slackAPI, s := open(t)
		slackAPI.err = &slack.APIError{Method: "assistant.search.context", Status: 503}
		_, err := s.Search(context.Background(), "ws-1", "user-2", "U0GRACE01", q)
		var r agent.SlackRefusal
		assert.False(t, errors.As(err, &r), "an outage fails the call")
		assert.Error(t, err)
	})
}
