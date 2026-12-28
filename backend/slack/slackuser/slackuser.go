// Package slackuser opens a workspace member's own Slack user token, which
// Founder searches Slack with as them (foundry.slack.user_search). It is the
// one place that decides whether a member may still use the token they
// signed in with: their Slack user's full link must still name them (the
// store's GetFoundrySlackUserToken), and they must still be a member of the
// workspace, asked now, since no hook purges a person who leaves it. Search
// is Founder's search with it (agent.SlackSearch).
package slackuser

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/helixdb/helix-foundry/backend/agent"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/pkg/secretbox"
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
	DeleteFoundrySlackUserToken(ctx context.Context, t *model.SlackUserToken) error
}

// Token is a member's opened user token and the kinds of conversation its
// granted scopes let a search with Open's API read (SearchAPI.ChannelTypesFor):
// a search reads only those, and none is a token of another API's scopes.
type Token struct {
	Person       slack.Person
	ChannelTypes []slack.ChannelType
	// stored is the row it was opened from, which a refusal deletes only
	// while it still holds this token.
	stored *model.SlackUserToken
}

// Open returns userID's user token for workspaceID's own install (never a
// relayed one), asking people whether they are still a member: a token of
// someone who isn't is deleted (that token: a sign-in since stays), and
// Open answers ErrNotMember. ErrNotConnected
// when there is no token to use. Any doubt refuses: with no one to ask
// (people nil), or no keyring, it fails rather than opening the token.
func Open(ctx context.Context, db Store, people ports.People, keys *secretbox.Keyring, api slack.SearchAPI, workspaceID, userID string) (Token, error) {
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
		if err := db.DeleteFoundrySlackUserToken(ctx, t); err != nil && !errors.Is(err, store.ErrNotFound) {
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
		ChannelTypes: api.ChannelTypesFor(t.Scopes),
		stored:       t,
	}, nil
}

// Searcher is Slack's search as a person; *slack.Client.
type Searcher interface {
	Search(ctx context.Context, p slack.Person, api slack.SearchAPI, q slack.SearchQuery) ([]slack.SearchMessage, error)
}

// Search is Founder's live search of Slack as a member (agent.SlackSearch),
// with the token they connected.
type Search struct {
	DB     Store
	People ports.People
	Keys   *secretbox.Keyring
	Slack  Searcher
	// API is the method searches call (foundry.slack.user_search).
	API slack.SearchAPI
}

var _ agent.SlackSearch = Search{}

// reconnect is what Founder is told of a member whose token is gone.
const reconnect = "The person's Slack account isn't connected to Foundry any more: they can connect it again in Foundry, under Data › Founder in Slack."

// Connected is the Slack user whose token userID connected to workspaceID's
// own install, from the store alone (membership is asked at Search);
// agent.ErrSlackNotConnected when there is none.
func (s Search) Connected(ctx context.Context, workspaceID, userID string) (string, error) {
	install, err := s.DB.GetFoundrySlackInstall(ctx, workspaceID)
	if errors.Is(err, store.ErrNotFound) {
		return "", agent.ErrSlackNotConnected
	}
	if err != nil {
		return "", fmt.Errorf("read the Slack install: %w", err)
	}
	t, err := s.DB.GetFoundrySlackUserToken(ctx, install.ID, userID)
	if errors.Is(err, store.ErrNotFound) {
		return "", agent.ErrSlackNotConnected
	}
	if err != nil {
		return "", fmt.Errorf("read the Slack user token: %w", err)
	}
	return t.SlackUserID, nil
}

// Search searches Slack's messages as userID (Open), whose token must be
// slackUserID's, in the kinds of conversation q names, each one their
// token's scopes cover, or every kind those cover when q names none. Slack
// refusing the token (revoked, expired, its account deactivated) deletes
// it, never a token a sign-in kept while the search ran. An agent.SlackRefusal says why a search didn't run, for Founder.
func (s Search) Search(ctx context.Context, workspaceID, userID, slackUserID string, q agent.SlackQuery) ([]agent.SlackMessage, error) {
	tok, err := Open(ctx, s.DB, s.People, s.Keys, s.API, workspaceID, userID)
	switch {
	case errors.Is(err, ErrNotConnected):
		return nil, agent.SlackRefusal{Message: reconnect}
	case errors.Is(err, ErrNotMember):
		return nil, agent.SlackRefusal{Message: "The person is no longer a member of this workspace, so their Slack account was disconnected."}
	case err != nil:
		return nil, err
	case tok.Person.SlackUserID != slackUserID:
		return nil, agent.SlackRefusal{Message: "The person's connected Slack account changed during this message: ask them to send it again."}
	case len(tok.ChannelTypes) == 0:
		return nil, agent.SlackRefusal{Message: "The person's Slack sign-in doesn't cover the search Foundry uses now: they can connect their Slack account again in Foundry, under Data › Founder in Slack."}
	}
	kinds := tok.ChannelTypes
	if len(q.Kinds) > 0 {
		kinds = nil
		for _, name := range q.Kinds {
			kind, err := slack.ParseChannelType(name)
			if err != nil || !slices.Contains(tok.ChannelTypes, kind) {
				granted := make([]string, len(tok.ChannelTypes))
				for i, t := range tok.ChannelTypes {
					granted[i] = t.String()
				}
				return nil, agent.SlackRefusal{Message: "The person let Foundry search only " + strings.Join(granted, ", ") + " in Slack: search those."}
			}
			kinds = append(kinds, kind)
		}
	}
	found, err := s.Slack.Search(ctx, tok.Person, s.API, slack.SearchQuery{Query: q.Query, ChannelTypes: kinds, After: q.After, Before: q.Before, Limit: q.Limit})
	var limited *slack.RateLimitedError
	switch {
	case slack.IsCode(err, "invalid_auth", "account_inactive", "token_revoked", "token_expired", "not_authed"):
		if err := s.DB.DeleteFoundrySlackUserToken(ctx, tok.stored); err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("delete a Slack user token Slack refused: %w", err)
		}
		return nil, agent.SlackRefusal{Message: reconnect}
	case errors.As(err, &limited):
		return nil, agent.SlackRefusal{Message: fmt.Sprintf("Slack is limiting searches just now: wait %d seconds before searching again, or answer with what you found.",
			int((limited.RetryAfter+time.Second-1)/time.Second))}
	case slack.IsCode(err, "missing_scope"):
		return nil, agent.SlackRefusal{Message: "The person's Slack sign-in no longer covers that search: they can connect their Slack account again in Foundry, under Data › Founder in Slack."}
	case slack.IsCode(err, "restricted_action"):
		return nil, agent.SlackRefusal{Message: "Slack doesn't let this person search: guests can't."}
	case slack.IsCode(err, "assistant_search_context_disabled", "feature_not_enabled", "not_allowed_token_type"):
		return nil, agent.SlackRefusal{Message: "Slack's search isn't available to Foundry in this Slack workspace."}
	case slack.IsCode(err, "query_too_long"):
		return nil, agent.SlackRefusal{Message: "Slack refused the query as too long: search with fewer words."}
	case err != nil:
		return nil, fmt.Errorf("search Slack: %w", err)
	}
	out := make([]agent.SlackMessage, len(found))
	for i, m := range found {
		out[i] = agent.SlackMessage{ChannelID: m.ChannelID, ChannelName: m.ChannelName, TS: m.TS, AuthorName: m.AuthorName, AuthorIsBot: m.AuthorIsBot,
			Text: m.Content, Permalink: m.Permalink}
	}
	return out, nil
}
