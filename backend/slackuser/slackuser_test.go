package slackuser_test

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/pkg/secretbox"
	"github.com/helixdb/helix-foundry/backend/ports"
	"github.com/helixdb/helix-foundry/backend/slack"
	"github.com/helixdb/helix-foundry/backend/slackuser"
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

func (s *tokens) DeleteFoundrySlackUserToken(_ context.Context, installID, userID string) error {
	if s.deleteFail != nil {
		return s.deleteFail
	}
	if _, ok := s.held[userID]; !ok {
		return store.ErrNotFound
	}
	delete(s.held, userID)
	s.deleted = append(s.deleted, installID+"/"+userID)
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
		got, err := slackuser.Open(context.Background(), db, p, keys, "ws-1", "user-2")
		require.NoError(t, err)
		assert.Equal(t, slack.Person{InstallID: "inst-1", SlackUserID: "U0GRACE01", Token: "xoxp-grace"}, got.Person)
		assert.Equal(t, []slack.ChannelType{slack.PublicChannels, slack.DirectMessages}, got.ChannelTypes)
		assert.Empty(t, db.deleted)
	})
	t.Run("a grantee or admin is a member too", func(t *testing.T) {
		for _, role := range []ports.Role{ports.RoleAdmin, ports.RoleOwner} {
			db, _, keys := fixture(t)
			_, err := slackuser.Open(context.Background(), db, people{roles: map[string]ports.Role{"user-2": role}}, keys, "ws-1", "user-2")
			require.NoError(t, err)
		}
	})
	t.Run("someone no longer a member has their token deleted", func(t *testing.T) {
		db, _, keys := fixture(t)
		_, err := slackuser.Open(context.Background(), db, people{}, keys, "ws-1", "user-2")
		assert.ErrorIs(t, err, slackuser.ErrNotMember)
		assert.Equal(t, []string{"inst-1/user-2"}, db.deleted)
		_, err = slackuser.Open(context.Background(), db, people{}, keys, "ws-1", "user-2")
		assert.ErrorIs(t, err, slackuser.ErrNotConnected, "gone")
	})
	t.Run("nothing to search with", func(t *testing.T) {
		db, p, keys := fixture(t)
		_, err := slackuser.Open(context.Background(), db, p, keys, "ws-1", "user-1")
		assert.ErrorIs(t, err, slackuser.ErrNotConnected, "never signed in")
		_, err = slackuser.Open(context.Background(), db, p, keys, "ws-2", "user-2")
		assert.ErrorIs(t, err, slackuser.ErrNotConnected, "no install")
	})
	t.Run("any doubt refuses", func(t *testing.T) {
		db, p, keys := fixture(t)
		_, err := slackuser.Open(context.Background(), db, nil, keys, "ws-1", "user-2")
		assert.Error(t, err, "no one to ask")
		_, err = slackuser.Open(context.Background(), db, p, nil, "ws-1", "user-2")
		assert.Error(t, err, "no keyring")
		_, err = slackuser.Open(context.Background(), db, people{err: errors.New("down")}, keys, "ws-1", "user-2")
		assert.Error(t, err, "members unreadable")
		assert.Empty(t, db.deleted, "kept while it can't be told")
		other, err := secretbox.NewKeyring("k1", map[string][]byte{"k1": bytes.Repeat([]byte{8}, 32)})
		require.NoError(t, err)
		_, err = slackuser.Open(context.Background(), db, p, other, "ws-1", "user-2")
		assert.Error(t, err, "another key")
		db.held["user-2"].SlackUserID = "U0OTHER01"
		_, err = slackuser.Open(context.Background(), db, p, keys, "ws-1", "user-2")
		assert.Error(t, err, "sealed for another Slack user: never opens")
		db.deleteFail = errors.New("down")
		_, err = slackuser.Open(context.Background(), db, people{}, keys, "ws-1", "user-2")
		assert.Error(t, err, "a former member's token that can't be deleted")
		assert.NotErrorIs(t, err, slackuser.ErrNotMember)
		for _, fail := range []*error{&db.readFail, &db.fail} {
			*fail = errors.New("down")
			_, err = slackuser.Open(context.Background(), db, p, keys, "ws-1", "user-2")
			assert.Error(t, err)
			assert.NotErrorIs(t, err, slackuser.ErrNotConnected)
		}
	})
}
