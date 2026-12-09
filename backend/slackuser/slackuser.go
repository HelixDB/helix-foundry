// Package slackuser opens a workspace member's own Slack user token, which
// Founder searches Slack with as them (foundry.slack.user_search). It is the
// one place that decides whether a member may still use the token they
// signed in with: their Slack user's full link must still name them (the
// store's GetFoundrySlackUserToken), and they must still be a member of the
// workspace, asked now, since no hook purges a person who leaves it.
package slackuser

import (
	"context"
	"errors"
	"fmt"

	"github.com/helixdb/helix-foundry/backend/pkg/secretbox"
	"github.com/helixdb/helix-foundry/backend/ports"
	"github.com/helixdb/helix-foundry/backend/slack"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

var (
	// ErrNotConnected is a member with no token to search with: the
	// workspace has no install of its own, or they haven't signed in, or
	// the link their token was kept under is gone.
	ErrNotConnected = errors.New("slackuser: not signed in to Slack")
	// ErrNotMember is a token whose Foundry user is no longer a member of
	// the workspace: Open deleted it.
	ErrNotMember = errors.New("slackuser: no longer a member of the workspace")
)

// Store is what Open reads and deletes.
type Store interface {
	GetFoundrySlackInstall(ctx context.Context, workspaceID string) (*model.SlackInstall, error)
	GetFoundrySlackUserToken(ctx context.Context, installID, userID string) (*model.SlackUserToken, error)
	DeleteFoundrySlackUserToken(ctx context.Context, installID, userID string) error
}

// Token is a member's opened user token and the kinds of conversation its
// granted scopes let a search read (slack.ChannelTypesFor): a search sends
// only those.
type Token struct {
	Person       slack.Person
	ChannelTypes []slack.ChannelType
}

// Open returns userID's user token for workspaceID's own install (never a
// relayed one), asking people whether they are still a member: a token of
// someone who isn't is deleted, and Open answers ErrNotMember. ErrNotConnected
// when there is no token to use. Any doubt refuses: with no one to ask
// (people nil), or no keyring, it fails rather than opening the token.
func Open(ctx context.Context, db Store, people ports.People, keys *secretbox.Keyring, workspaceID, userID string) (Token, error) {
	if people == nil || keys == nil {
		return Token{}, errors.New("slackuser: no one to ask who is a member, or no keyring to open the token")
	}
	install, err := db.GetFoundrySlackInstall(ctx, workspaceID)
	if errors.Is(err, store.ErrNotFound) {
		return Token{}, ErrNotConnected
	}
	if err != nil {
		return Token{}, fmt.Errorf("read the Slack install: %w", err)
	}
	t, err := db.GetFoundrySlackUserToken(ctx, install.ID, userID)
	if errors.Is(err, store.ErrNotFound) {
		return Token{}, ErrNotConnected
	}
	if err != nil {
		return Token{}, fmt.Errorf("read the Slack user token: %w", err)
	}
	m, err := people.Member(ctx, workspaceID, userID)
	if err != nil {
		return Token{}, fmt.Errorf("read the workspace's members: %w", err)
	}
	if m.Role == ports.RoleNone {
		if err := db.DeleteFoundrySlackUserToken(ctx, install.ID, userID); err != nil && !errors.Is(err, store.ErrNotFound) {
			return Token{}, fmt.Errorf("delete a former member's Slack user token: %w", err)
		}
		return Token{}, ErrNotMember
	}
	raw, err := keys.Open(t.Token.Sealed, t.Token.KeyID, model.SlackUserTokenContext(t.InstallID, t.SlackUserID))
	if err != nil {
		return Token{}, fmt.Errorf("open the Slack user token: %w", err)
	}
	return Token{
		Person:       slack.Person{InstallID: t.InstallID, SlackUserID: t.SlackUserID, Token: string(raw)},
		ChannelTypes: slack.ChannelTypesFor(t.Scopes),
	}, nil
}
