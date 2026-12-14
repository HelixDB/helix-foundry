package slack

import (
	"cmp"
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

// ChannelType is a kind of conversation a search reads: a closed set. Under
// RealtimeSearch each is behind a user scope of its own, which a person may
// decline when they connect; under LegacySearch one scope covers them all.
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

// SearchAPI is the Web API method a person's search calls, chosen by
// foundry.slack.user_search: a closed set (SearchAPIs). A person's token is
// granted the user scopes of the API in force when they connected, so a
// change of API has them connect again (ChannelTypesFor reads none).
type SearchAPI struct {
	method Method
	// scope is the one user scope that searches every kind of
	// conversation; "" where each kind needs its own (ChannelType.scope).
	scope string
}

var (
	// LegacySearch is search.messages, which any app's user token may call
	// with search:read: every conversation the person is in, by keyword.
	// Slack calls it legacy and asks apps to move to RealtimeSearch, which
	// only an app listed in its Marketplace (or a workspace's internal app)
	// may call.
	LegacySearch = SearchAPI{method: SearchMessages, scope: "search:read"}
	// RealtimeSearch is assistant.search.context, Slack's Real-time Search:
	// a scope per kind of conversation, and users:read for who a result's
	// author is.
	RealtimeSearch = SearchAPI{method: AssistantSearchContext}
)

// SearchAPIs is every SearchAPI.
var SearchAPIs = []SearchAPI{LegacySearch, RealtimeSearch}

// String is the API's method, as foundry.slack.user_search names it.
func (a SearchAPI) String() string { return a.method.name }

// ParseSearchAPI reads an API by its method's name, refusing any other.
func ParseSearchAPI(s string) (SearchAPI, error) {
	for _, a := range SearchAPIs {
		if a.method.name == s {
			return a, nil
		}
	}
	return SearchAPI{}, fmt.Errorf("slack: search API %q", s)
}

// UserScopes are the user scopes a person grants the app when they connect
// their own Slack account for a: never a bot scope, and never part of
// Required (an install asks for none of them). The slice is the caller's
// own.
func (a SearchAPI) UserScopes() []string {
	if a.scope != "" {
		return []string{a.scope}
	}
	return []string{PublicChannels.scope, PrivateChannels.scope, DirectMessages.scope, GroupDMs.scope, "users:read"}
}

// ChannelTypesFor is the kinds of conversation a token granted scopes may
// search with a, in a fixed order (public, private, group DMs, DMs): a
// search reads only these. A token granted another API's scopes reads none.
func (a SearchAPI) ChannelTypesFor(scopes []string) []ChannelType {
	var out []ChannelType
	for _, t := range channelTypes {
		if slices.Contains(scopes, cmp.Or(a.scope, t.scope)) {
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

// MaxSearchLimit is the most results one search asks for (Real-time
// Search's cap), and MaxSearchQuery the longest query, in characters.
const (
	MaxSearchLimit = 20
	MaxSearchQuery = 500
)

// legacyPage is how many matches LegacySearch asks for when it must leave
// some out (a kind or a time it can't ask for exactly): search.messages's
// most a page.
const legacyPage = 100

// SearchQuery is one search of messages, its results in Slack's order (by
// relevance).
type SearchQuery struct {
	Query string
	// ChannelTypes are the kinds of conversation to search: at least one,
	// each once, only those the token's scopes cover (ChannelTypesFor).
	ChannelTypes []ChannelType
	// After and Before bound the messages' times; zero is unbounded.
	After, Before time.Time
	// Limit is how many results, 1 to MaxSearchLimit.
	Limit int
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
	AuthorName  string
	AuthorIsBot bool
	Content     string
	// Permalink is the message's link (ParsePermalink), "" when Slack's
	// wasn't a message permalink.
	Permalink string
}

// Search searches Slack's messages live as the person whose user token p
// holds, with api. A message without a channel or ts is left out. Slack's
// refusals are an *APIError (missing_scope, token_revoked, invalid_auth,
// restricted_action for a guest, query_too_long, ...).
func (c *Client) Search(ctx context.Context, p Person, api SearchAPI, q SearchQuery) ([]SearchMessage, error) {
	if err := q.check(); err != nil {
		return nil, err
	}
	switch api {
	case LegacySearch:
		return c.searchMessages(ctx, p, q)
	case RealtimeSearch:
		return c.searchContext(ctx, p, q)
	}
	return nil, fmt.Errorf("slack: search API %q", api.method.name)
}

// searchContext is RealtimeSearch (assistant.search.context), with no
// action token, which a user token needs none of.
func (c *Client) searchContext(ctx context.Context, p Person, q SearchQuery) ([]SearchMessage, error) {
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
	if !q.After.IsZero() {
		form.Set("after", strconv.FormatInt(q.After.Unix(), 10))
	}
	if !q.Before.IsZero() {
		form.Set("before", strconv.FormatInt(q.Before.Unix(), 10))
	}
	var out struct {
		Results struct {
			Messages []struct {
				AuthorName  string `json:"author_name"`
				ChannelID   string `json:"channel_id"`
				ChannelName string `json:"channel_name"`
				MessageTS   string `json:"message_ts"`
				Content     string `json:"content"`
				IsAuthorBot bool   `json:"is_author_bot"`
				Permalink   string `json:"permalink"`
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
		link, _ := ParsePermalink(m.Permalink)
		found = append(found, SearchMessage{ChannelID: m.ChannelID, ChannelName: m.ChannelName, TS: m.MessageTS,
			AuthorName: m.AuthorName, AuthorIsBot: m.IsAuthorBot, Content: m.Content, Permalink: link})
	}
	return found, nil
}

// searchMessages is LegacySearch (search.messages), by relevance, without
// highlight marks. It can't ask for a kind of conversation, and its after:
// and before: modifiers are whole days in the person's time zone, so it asks
// for a page wide enough (two days either side, any zone) and leaves out the
// matches q doesn't: of another kind, or outside q's times, to the ts. Even
// so it may find fewer than q.Limit where more exist past the page. Direct
// messages are most of most people's matches, so a search of them alone adds
// is:dm and one without them -is:dm, Slack's one modifier of a kind (it has
// none for channels or group messages), to keep the page to the kinds asked
// for. A
// match's kind is read from its channel's flags, whichever Slack sends (its
// documented example has is_private and is_mpim only), and its id: a D… is
// a direct message.
func (c *Client) searchMessages(ctx context.Context, p Person, q SearchQuery) ([]SearchMessage, error) {
	query, count := q.Query, q.Limit
	if !q.After.IsZero() {
		query += " after:" + q.After.UTC().AddDate(0, 0, -2).Format(time.DateOnly)
	}
	if !q.Before.IsZero() {
		query += " before:" + q.Before.UTC().AddDate(0, 0, 2).Format(time.DateOnly)
	}
	switch {
	case slices.Equal(q.ChannelTypes, []ChannelType{DirectMessages}):
		query += " is:dm"
	case !slices.Contains(q.ChannelTypes, DirectMessages):
		query += " -is:dm"
	}
	if len(q.ChannelTypes) < len(channelTypes) || !q.After.IsZero() || !q.Before.IsZero() {
		count = legacyPage
	}
	form := url.Values{
		"query":     {query},
		"count":     {strconv.Itoa(count)},
		"sort":      {"score"},
		"sort_dir":  {"desc"},
		"highlight": {"false"},
	}
	var out struct {
		Messages struct {
			Matches []struct {
				Channel struct {
					ID        string `json:"id"`
					Name      string `json:"name"`
					IsChannel bool   `json:"is_channel"`
					IsGroup   bool   `json:"is_group"`
					IsIM      bool   `json:"is_im"`
					IsMPIM    bool   `json:"is_mpim"`
					IsPrivate bool   `json:"is_private"`
				} `json:"channel"`
				Username  string `json:"username"`
				BotID     string `json:"bot_id"`
				TS        string `json:"ts"`
				Text      string `json:"text"`
				Permalink string `json:"permalink"`
			} `json:"matches"`
		} `json:"messages"`
	}
	if err := c.call(ctx, request{method: SearchMessages, person: &p, form: form}, &out); err != nil {
		return nil, err
	}
	found := make([]SearchMessage, 0, q.Limit)
	for _, m := range out.Messages.Matches {
		var kind ChannelType
		switch ch := m.Channel; {
		case ch.IsIM || strings.HasPrefix(ch.ID, "D"):
			kind = DirectMessages
		case ch.IsMPIM:
			kind = GroupDMs
		case ch.IsPrivate || ch.IsGroup:
			kind = PrivateChannels
		default:
			kind = PublicChannels
		}
		if !slices.Contains(q.ChannelTypes, kind) || !idRE.MatchString(m.Channel.ID) || !tsRE.MatchString(m.TS) {
			continue
		}
		// tsRE holds the ts as seconds, a dot and 1 to 9 digits.
		whole, frac, _ := strings.Cut(m.TS, ".")
		secs, _ := strconv.ParseInt(whole, 10, 64)
		nanos, _ := strconv.ParseInt((frac + "00000000")[:9], 10, 64)
		at := time.Unix(secs, nanos)
		if (!q.After.IsZero() && !at.After(q.After)) || (!q.Before.IsZero() && !at.Before(q.Before)) {
			continue
		}
		link, _ := ParsePermalink(m.Permalink)
		found = append(found, SearchMessage{ChannelID: m.Channel.ID, ChannelName: m.Channel.Name, TS: m.TS,
			AuthorName: m.Username, AuthorIsBot: m.BotID != "", Content: m.Text, Permalink: link})
		if len(found) == q.Limit {
			break
		}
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
