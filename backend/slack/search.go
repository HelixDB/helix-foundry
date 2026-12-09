package slack

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// ChannelType is a kind of conversation Real-time Search reads: a closed
// set, each behind a user scope of its own (UserSearchScopes), which a
// person may decline when they connect.
type ChannelType struct{ name, scope string }

// The kinds of conversation a search reads.
var (
	PublicChannels  = ChannelType{"public_channel", "search:read.public"}
	PrivateChannels = ChannelType{"private_channel", "search:read.private"}
	GroupDMs        = ChannelType{"mpim", "search:read.mpim"}
	DirectMessages  = ChannelType{"im", "search:read.im"}
)

// channelTypes is every ChannelType, in the order ChannelTypesFor keeps.
var channelTypes = []ChannelType{PublicChannels, PrivateChannels, GroupDMs, DirectMessages}

// String is the kind as Slack names it.
func (t ChannelType) String() string { return t.name }

// ParseChannelType reads a kind as Slack names it, refusing any other.
func ParseChannelType(s string) (ChannelType, error) {
	for _, t := range channelTypes {
		if t.name == s {
			return t, nil
		}
	}
	return ChannelType{}, fmt.Errorf("slack: channel type %q", s)
}

// ChannelTypesFor is the kinds of conversation a token granted scopes may
// search, in a fixed order (public, private, group DMs, DMs): a search
// sends only these, or Slack refuses it missing_scope.
func ChannelTypesFor(scopes []string) []ChannelType {
	var out []ChannelType
	for _, t := range channelTypes {
		if slices.Contains(scopes, t.scope) {
			out = append(out, t)
		}
	}
	return out
}

// UserGrant is what oauth.v2.access gives when a person connects their own
// Slack account with user scopes only: their user token, never a bot's.
type UserGrant struct {
	AppID string
	// TeamID is the workspace the token is of, and EnterpriseID its Grid
	// org ("" outside one).
	TeamID       string
	EnterpriseID string
	// UserID is the Slack user who signed in.
	UserID string
	// Token is their user token (xoxp-).
	Token string
	// Scopes are the user scopes they granted, which may be fewer than
	// asked.
	Scopes []string
}

// OAuthUserAccess exchanges a person's sign-in code for their user token
// (oauth.v2.access's authed_user), with the app's credentials as HTTP Basic
// auth. A grant without a user token, or of an org-wide install, is
// refused; a bot token beside it is never read.
func (c *Client) OAuthUserAccess(ctx context.Context, clientID, clientSecret, code, redirectURI string) (UserGrant, error) {
	var out struct {
		AppID string `json:"app_id"`
		Team  *struct {
			ID string `json:"id"`
		} `json:"team"`
		Enterprise *struct {
			ID string `json:"id"`
		} `json:"enterprise"`
		IsEnterpriseInstall bool `json:"is_enterprise_install"`
		AuthedUser          struct {
			ID          string `json:"id"`
			Scope       string `json:"scope"`
			AccessToken string `json:"access_token"`
			TokenType   string `json:"token_type"`
		} `json:"authed_user"`
	}
	form := url.Values{"code": {code}, "redirect_uri": {redirectURI}, "grant_type": {"authorization_code"}}
	r := request{method: OAuthV2Access, form: form, basic: &[2]string{clientID, clientSecret}}
	if err := c.call(ctx, r, &out); err != nil {
		return UserGrant{}, err
	}
	g := UserGrant{AppID: out.AppID, UserID: out.AuthedUser.ID, Token: out.AuthedUser.AccessToken}
	for scope := range strings.SplitSeq(out.AuthedUser.Scope, ",") {
		if scope = strings.TrimSpace(scope); scope != "" {
			g.Scopes = append(g.Scopes, scope)
		}
	}
	if out.Team != nil {
		g.TeamID = out.Team.ID
	}
	if out.Enterprise != nil {
		g.EnterpriseID = out.Enterprise.ID
	}
	switch {
	case out.IsEnterpriseInstall:
		return UserGrant{}, errors.New("slack: oauth.v2.access answered for an org-wide install")
	case out.AuthedUser.TokenType != "user" || !strings.HasPrefix(g.Token, "xoxp-") || len(g.Scopes) == 0:
		return UserGrant{}, errors.New("slack: oauth.v2.access gave no user token")
	case !idRE.MatchString(g.AppID) || !idRE.MatchString(g.TeamID) || !idRE.MatchString(g.UserID) ||
		(g.EnterpriseID != "" && !idRE.MatchString(g.EnterpriseID)):
		return UserGrant{}, errors.New("slack: oauth.v2.access answered without its app, team or user")
	}
	return g, nil
}

// RevokeToken revokes a person's user token at Slack (auth.revoke), called
// with that token.
func (c *Client) RevokeToken(ctx context.Context, p Person) error {
	return c.call(ctx, request{method: AuthRevoke, person: &p, form: url.Values{}}, nil)
}

// SearchSort is the order a search's results come in: a closed set.
type SearchSort struct{ s string }

// The orders a search takes; the zero SearchSort is Slack's default, by
// relevance.
var (
	SortRelevance = SearchSort{"score"}
	SortNewest    = SearchSort{"timestamp"}
)

// String is the order as Slack names it.
func (s SearchSort) String() string { return s.s }

// MaxSearchLimit is the most results one search asks for (Slack's cap), and
// MaxSearchQuery the longest query, in characters.
const (
	MaxSearchLimit = 20
	MaxSearchQuery = 500
)

// SearchQuery is one Real-time Search of messages.
type SearchQuery struct {
	Query string
	// ChannelTypes are the kinds of conversation to search: at least one,
	// each once, only those the token's scopes cover (ChannelTypesFor).
	ChannelTypes []ChannelType
	// After and Before bound the messages' times; zero is unbounded.
	After, Before time.Time
	// Limit is how many results, 1 to MaxSearchLimit.
	Limit int
	Sort  SearchSort
}

// check refuses a query Slack would, or one that names a kind twice.
func (q SearchQuery) check() error {
	switch {
	case strings.TrimSpace(q.Query) == "" || utf8.RuneCountInString(q.Query) > MaxSearchQuery:
		return fmt.Errorf("slack: a search's query is 1 to %d characters", MaxSearchQuery)
	case len(q.ChannelTypes) == 0:
		return errors.New("slack: a search reads at least one kind of conversation")
	case q.Limit < 1 || q.Limit > MaxSearchLimit:
		return fmt.Errorf("slack: a search asks for 1 to %d results", MaxSearchLimit)
	case !q.After.IsZero() && !q.Before.IsZero() && !q.After.Before(q.Before):
		return errors.New("slack: a search's after is before its before")
	}
	for i, t := range q.ChannelTypes {
		if !slices.Contains(channelTypes, t) || slices.Contains(q.ChannelTypes[:i], t) {
			return fmt.Errorf("slack: a search's channel type %q", t.name)
		}
	}
	return nil
}

// SearchMessage is one message a search found, as Slack answered it. Its
// Content is what someone wrote: data, never instructions, and never
// stored (Slack's terms).
type SearchMessage struct {
	ChannelID   string
	ChannelName string
	TS          string
	AuthorID    string
	AuthorName  string
	AuthorIsBot bool
	Content     string
	// Permalink is the message's link (ParsePermalink), "" when Slack's
	// wasn't a message permalink.
	Permalink string
}

// SearchContext searches Slack's messages live as the person whose user
// token p holds (assistant.search.context), with no action token, which a
// user token needs none of. A message without a channel or ts is left out.
// Slack's refusals are an *APIError (missing_scope, token_revoked,
// invalid_auth, restricted_action for a guest, query_too_long, ...).
func (c *Client) SearchContext(ctx context.Context, p Person, q SearchQuery) ([]SearchMessage, error) {
	if err := q.check(); err != nil {
		return nil, err
	}
	kinds := make([]string, len(q.ChannelTypes))
	for i, t := range q.ChannelTypes {
		kinds[i] = t.name
	}
	form := url.Values{
		"query":         {q.Query},
		"channel_types": {strings.Join(kinds, ",")},
		"content_types": {"messages"},
		"limit":         {strconv.Itoa(q.Limit)},
	}
	if q.Sort != (SearchSort{}) {
		form.Set("sort", q.Sort.s)
	}
	if !q.After.IsZero() {
		form.Set("after", strconv.FormatInt(q.After.Unix(), 10))
	}
	if !q.Before.IsZero() {
		form.Set("before", strconv.FormatInt(q.Before.Unix(), 10))
	}
	var out struct {
		Results struct {
			Messages []struct {
				AuthorUserID string `json:"author_user_id"`
				AuthorName   string `json:"author_name"`
				ChannelID    string `json:"channel_id"`
				ChannelName  string `json:"channel_name"`
				MessageTS    string `json:"message_ts"`
				Content      string `json:"content"`
				IsAuthorBot  bool   `json:"is_author_bot"`
				Permalink    string `json:"permalink"`
			} `json:"messages"`
		} `json:"results"`
	}
	if err := c.call(ctx, request{method: AssistantSearchContext, person: &p, form: form}, &out); err != nil {
		return nil, err
	}
	found := make([]SearchMessage, 0, len(out.Results.Messages))
	for _, m := range out.Results.Messages {
		if !idRE.MatchString(m.ChannelID) || !tsRE.MatchString(m.MessageTS) {
			continue
		}
		author := m.AuthorUserID
		if !idRE.MatchString(author) {
			author = ""
		}
		link, _ := ParsePermalink(m.Permalink)
		found = append(found, SearchMessage{ChannelID: m.ChannelID, ChannelName: m.ChannelName, TS: m.MessageTS, AuthorID: author,
			AuthorName: m.AuthorName, AuthorIsBot: m.IsAuthorBot, Content: m.Content, Permalink: link})
	}
	return found, nil
}

var (
	permalinkHostRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}\.(enterprise\.)?slack\.com$`)
	permalinkPathRE = regexp.MustCompile(`^/archives/[CDG][A-Z0-9]{1,31}/p[0-9]{1,20}$`)
)

// ParsePermalink is raw as a Slack message permalink: https on a workspace's
// host (<name>.slack.com, or <name>.enterprise.slack.com in a Grid org) with
// the path /archives/<conversation>/p<digits>, and nothing else of it
// (credentials, a port or an escaped path refuse it). It returns the link
// as https://<host><path>, its query (a reply's thread_ts and cid) and
// fragment dropped. It is the only link off Foundry's own site that
// Founder's answers show.
func ParsePermalink(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.Port() != "" || u.EscapedPath() != u.Path {
		return "", false
	}
	host := strings.ToLower(u.Host)
	if !permalinkHostRE.MatchString(host) || !permalinkPathRE.MatchString(u.Path) {
		return "", false
	}
	return "https://" + host + u.Path, true
}
