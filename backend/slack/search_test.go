package slack_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/slack"
)

var adaPerson = slack.Person{InstallID: "I1", SlackUserID: "UADA", Token: "xoxp-ada"}

// A person's calls are paced by their own bucket, 10 a minute with a burst
// of 5, apart from everyone else's; a refusal takes nothing; Slack's 429
// holds them alone; a method with no per-person limit is paced per install.
func TestLimiterPerson(t *testing.T) {
	l := newLimiter(t, 0.5)
	for i := range 5 {
		require.Zero(t, l.TakePerson("I1", "UADA", slack.AssistantSearchContext, t0), i)
	}
	wait := l.TakePerson("I1", "UADA", slack.AssistantSearchContext, t0)
	require.InDelta(t, 6, wait.Seconds(), 0.01, "one every 6 s, whatever the share")
	require.Equal(t, wait, l.TakePerson("I1", "UADA", slack.AssistantSearchContext, t0))
	require.Zero(t, l.TakePerson("I1", "UGRACE", slack.AssistantSearchContext, t0), "Grace has her own")
	require.Zero(t, l.TakePerson("I2", "UADA", slack.AssistantSearchContext, t0), "and so has another install's Ada")
	require.Zero(t, l.TakePerson("I1", "UADA", slack.AssistantSearchContext, t0.Add(wait)))

	l.BlockPerson("I1", "UGRACE", slack.AssistantSearchContext, t0, 30*time.Second)
	l.BlockPerson("I1", "UGRACE", slack.AssistantSearchContext, t0, 10*time.Second)
	require.Equal(t, 30*time.Second, l.TakePerson("I1", "UGRACE", slack.AssistantSearchContext, t0))
	require.Zero(t, l.TakePerson("I1", "UBEA", slack.AssistantSearchContext, t0), "a person's 429 holds them alone")
	require.Zero(t, l.TakePerson("I1", "UGRACE", slack.AssistantSearchContext, t0.Add(30*time.Second)))

	// auth.revoke has no per-person limit: the install's Tier 3 paces it,
	// and a 429 holds the install's.
	for i := range 4 {
		require.Zero(t, l.TakePerson("I1", "UADA", slack.AuthRevoke, t0), i)
	}
	require.NotZero(t, l.TakePerson("I1", "UGRACE", slack.AuthRevoke, t0), "one bucket for the install")
	l.BlockPerson("I3", "UADA", slack.AuthRevoke, t0, time.Minute)
	require.Equal(t, time.Minute, l.Take("I3", slack.AuthRevoke, "", t0))
}

func TestChannelTypes(t *testing.T) {
	require.Equal(t, []slack.ChannelType{slack.PublicChannels, slack.PrivateChannels, slack.GroupDMs, slack.DirectMessages},
		slack.ChannelTypesFor(slack.UserSearchScopes))
	require.Equal(t, []slack.ChannelType{slack.PublicChannels, slack.DirectMessages},
		slack.ChannelTypesFor([]string{"search:read.im", "users:read", "search:read.public"}))
	require.Empty(t, slack.ChannelTypesFor([]string{"users:read", "search:read"}), "the legacy scope reads nothing")
	for _, ct := range []slack.ChannelType{slack.PublicChannels, slack.PrivateChannels, slack.GroupDMs, slack.DirectMessages} {
		got, err := slack.ParseChannelType(ct.String())
		require.NoError(t, err)
		require.Equal(t, ct, got)
	}
	_, err := slack.ParseChannelType("channel")
	require.Error(t, err)
	require.Equal(t, "timestamp", slack.SortNewest.String())
}

func ExampleChannelTypesFor() {
	fmt.Println(slack.ChannelTypesFor([]string{"search:read.public", "search:read.im"}))
	// Output: [public_channel im]
}

// A person's sign-in gives their user token and the scopes they granted;
// anything else is refused.
func TestOAuthUserAccess(t *testing.T) {
	fake, client, _ := newFake(t)
	ctx := context.Background()
	fake.answers["oauth.v2.access"] = answer(200, `{"ok":true,"app_id":"A0KRD7HC3","team":{"id":"T9TK3CUKW","name":"Acme"},
		"enterprise":{"id":"E12345678"},"is_enterprise_install":false,
		"authed_user":{"id":"U1234","scope":"search:read.public, search:read.im,users:read","access_token":"xoxp-1234","token_type":"user"}}`)
	g, err := client.OAuthUserAccess(ctx, "client-id", "client-secret", "code-1", "https://foundry.helix-db.com/slack/connected")
	require.NoError(t, err)
	require.Equal(t, slack.UserGrant{AppID: "A0KRD7HC3", TeamID: "T9TK3CUKW", EnterpriseID: "E12345678", UserID: "U1234", Token: "xoxp-1234",
		Scopes: []string{"search:read.public", "search:read.im", "users:read"}}, g)
	c := fake.last()
	require.Equal(t, "oauth.v2.access", c.method)
	user, pass, ok := (&http.Request{Header: http.Header{"Authorization": {c.auth}}}).BasicAuth()
	require.True(t, ok)
	require.Equal(t, [2]string{"client-id", "client-secret"}, [2]string{user, pass})
	require.Equal(t, url.Values{"code": {"code-1"}, "redirect_uri": {"https://foundry.helix-db.com/slack/connected"}, "grant_type": {"authorization_code"}},
		c.form)

	// A bot token beside it is never read.
	fake.answers["oauth.v2.access"] = answer(200, `{"ok":true,"app_id":"A1","team":{"id":"T1"},"access_token":"xoxb-1","token_type":"bot",
		"authed_user":{"id":"U1","scope":"search:read.public","access_token":"xoxp-1","token_type":"user"}}`)
	g, err = client.OAuthUserAccess(ctx, "c", "s", "x", "r")
	require.NoError(t, err)
	require.Equal(t, "xoxp-1", g.Token)
	require.Empty(t, g.EnterpriseID)

	for name, body := range map[string]string{
		"a bot grant": `{"ok":true,"app_id":"A1","team":{"id":"T1"},"access_token":"xoxb-1","token_type":"bot","authed_user":{"id":"U1"}}`,
		"a bot token as the user's": `{"ok":true,"app_id":"A1","team":{"id":"T1"},
			"authed_user":{"id":"U1","scope":"search:read.public","access_token":"xoxb-1","token_type":"user"}}`,
		"no token type": `{"ok":true,"app_id":"A1","team":{"id":"T1"},"authed_user":{"id":"U1","scope":"search:read.public","access_token":"xoxp-1"}}`,
		"no scopes":     `{"ok":true,"app_id":"A1","team":{"id":"T1"},"authed_user":{"id":"U1","scope":"","access_token":"xoxp-1","token_type":"user"}}`,
		"org-wide": `{"ok":true,"app_id":"A1","team":null,"enterprise":{"id":"E1"},"is_enterprise_install":true,
			"authed_user":{"id":"U1","scope":"search:read.public","access_token":"xoxp-1","token_type":"user"}}`,
		"no team": `{"ok":true,"app_id":"A1","authed_user":{"id":"U1","scope":"search:read.public","access_token":"xoxp-1","token_type":"user"}}`,
		"no app":  `{"ok":true,"team":{"id":"T1"},"authed_user":{"id":"U1","scope":"search:read.public","access_token":"xoxp-1","token_type":"user"}}`,
		"no user": `{"ok":true,"app_id":"A1","team":{"id":"T1"},"authed_user":{"scope":"search:read.public","access_token":"xoxp-1","token_type":"user"}}`,
		"bad org": `{"ok":true,"app_id":"A1","team":{"id":"T1"},"enterprise":{"id":"e-1"},
			"authed_user":{"id":"U1","scope":"search:read.public","access_token":"xoxp-1","token_type":"user"}}`,
		"refused": `{"ok":false,"error":"invalid_code"}`,
	} {
		fake.answers["oauth.v2.access"] = answer(200, body)
		_, err := client.OAuthUserAccess(ctx, "c", "s", "x", "r")
		require.Error(t, err, name)
	}
}

// An install never takes a user token: it asks for none.
func TestOAuthAccessRefusesUserToken(t *testing.T) {
	fake, client, _ := newFake(t)
	fake.answers["oauth.v2.access"] = answer(200, `{"ok":true,"access_token":"xoxb-1","token_type":"bot","scope":"chat:write","bot_user_id":"U1",
		"app_id":"A1","team":{"id":"T1","name":"Acme"},"authed_user":{"id":"U2","scope":"search:read.public","access_token":"xoxp-2","token_type":"user"}}`)
	_, err := client.OAuthAccess(context.Background(), "c", "s", "x", "r")
	require.ErrorContains(t, err, "user token")
}

// auth.revoke goes with the token it revokes, paced per install.
func TestRevokeToken(t *testing.T) {
	fake, client, _ := newFake(t)
	require.NoError(t, client.RevokeToken(context.Background(), adaPerson))
	c := fake.last()
	require.Equal(t, "auth.revoke", c.method)
	require.Equal(t, "Bearer xoxp-ada", c.auth)
	require.Equal(t, "application/x-www-form-urlencoded", c.contentType)
	fake.answers["auth.revoke"] = answer(200, `{"ok":false,"error":"invalid_auth"}`)
	require.True(t, slack.IsCode(client.RevokeToken(context.Background(), adaPerson), "invalid_auth"))
}

// A search goes as a form with the person's token and no action token,
// reading messages only; what comes back is mapped, a message without its
// channel or ts left out, and a permalink kept only as a message link.
func TestSearchContext(t *testing.T) {
	fake, client, now := newFake(t)
	ctx := context.Background()
	fake.answers["assistant.search.context"] = answer(200, `{"ok":true,"results":{"messages":[
		{"author_user_id":"U0GRACE","author_name":"Grace","team_id":"T1","channel_id":"C0SALES","channel_name":"sales",
		 "message_ts":"1795000000.000100","content":"Renewal is on track","is_author_bot":false,
		 "permalink":"https://acme.slack.com/archives/C0SALES/p1795000000000100?thread_ts=1795000000.000001&cid=C0SALES"},
		{"author_user_id":"B0BOT","author_name":"Deploys","channel_id":"G0OPS","channel_name":"ops","message_ts":"1795000001.000200",
		 "content":"deployed","is_author_bot":true,"permalink":"https://evil.example/archives/G0OPS/p1"},
		{"author_user_id":"U0ADA","channel_id":"","message_ts":"1795000002.000300","content":"no channel"},
		{"author_user_id":"U0ADA","channel_id":"D0DM","message_ts":"yesterday","content":"no ts"},
		{"author_user_id":"<!channel>","author_name":"x","channel_id":"D0DM","channel_name":"","message_ts":"1795000003.000400","content":"dm",
		 "permalink":"https://acme.slack.com/archives/D0DM/p1795000003000400"}
	]},"response_metadata":{"next_cursor":"abc"}}`)
	after, before := time.Unix(1794000000, 0), time.Unix(1795000100, 0)
	found, err := client.SearchContext(ctx, adaPerson, slack.SearchQuery{Query: "renewal acme", ChannelTypes: []slack.ChannelType{slack.PublicChannels,
		slack.DirectMessages}, After: after, Before: before, Limit: 10, Sort: slack.SortNewest})
	require.NoError(t, err)
	require.Equal(t, []slack.SearchMessage{
		{ChannelID: "C0SALES", ChannelName: "sales", TS: "1795000000.000100", AuthorID: "U0GRACE", AuthorName: "Grace", Content: "Renewal is on track",
			Permalink: "https://acme.slack.com/archives/C0SALES/p1795000000000100"},
		{ChannelID: "G0OPS", ChannelName: "ops", TS: "1795000001.000200", AuthorID: "B0BOT", AuthorName: "Deploys", AuthorIsBot: true, Content: "deployed"},
		{ChannelID: "D0DM", TS: "1795000003.000400", AuthorName: "x", Content: "dm", Permalink: "https://acme.slack.com/archives/D0DM/p1795000003000400"},
	}, found)
	c := fake.last()
	require.Equal(t, "assistant.search.context", c.method)
	require.Equal(t, "Bearer xoxp-ada", c.auth)
	require.Equal(t, url.Values{"query": {"renewal acme"}, "channel_types": {"public_channel,im"}, "content_types": {"messages"}, "limit": {"10"},
		"sort": {"timestamp"}, "after": {"1794000000"}, "before": {"1795000100"}}, c.form)

	// Unbounded, by relevance: none of those sent.
	*now = now.Add(time.Minute)
	found, err = client.SearchContext(ctx, adaPerson, slack.SearchQuery{Query: "q", ChannelTypes: []slack.ChannelType{slack.PrivateChannels}, Limit: 20})
	require.NoError(t, err)
	require.Len(t, found, 3)
	require.Equal(t, url.Values{"query": {"q"}, "channel_types": {"private_channel"}, "content_types": {"messages"}, "limit": {"20"}}, fake.last().form)

	// Slack's refusals come back as they are.
	fake.answers["assistant.search.context"] = answer(200, `{"ok":false,"error":"token_revoked"}`)
	_, err = client.SearchContext(ctx, adaPerson, slack.SearchQuery{Query: "q", ChannelTypes: []slack.ChannelType{slack.PublicChannels}, Limit: 1})
	require.True(t, slack.IsCode(err, "token_revoked"))
	fake.answers["assistant.search.context"] = answer(200, `{"ok":false,"error":"missing_scope","needed":"search:read.private"}`)
	_, err = client.SearchContext(ctx, adaPerson, slack.SearchQuery{Query: "q", ChannelTypes: []slack.ChannelType{slack.PublicChannels}, Limit: 1})
	var apiErr *slack.APIError
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, "search:read.private", apiErr.Needed)
}

// A query Slack would refuse never goes.
func TestSearchContextChecks(t *testing.T) {
	fake, client, _ := newFake(t)
	public := []slack.ChannelType{slack.PublicChannels}
	for name, q := range map[string]slack.SearchQuery{
		"no query":       {Query: "  ", ChannelTypes: public, Limit: 1},
		"a long query":   {Query: strings.Repeat("é", slack.MaxSearchQuery+1), ChannelTypes: public, Limit: 1},
		"no kinds":       {Query: "q", Limit: 1},
		"an unknown one": {Query: "q", ChannelTypes: []slack.ChannelType{{}}, Limit: 1},
		"a kind twice":   {Query: "q", ChannelTypes: []slack.ChannelType{slack.DirectMessages, slack.DirectMessages}, Limit: 1},
		"no results":     {Query: "q", ChannelTypes: public},
		"too many":       {Query: "q", ChannelTypes: public, Limit: slack.MaxSearchLimit + 1},
		"after before":   {Query: "q", ChannelTypes: public, Limit: 1, After: t0, Before: t0},
	} {
		_, err := client.SearchContext(context.Background(), adaPerson, q)
		require.Error(t, err, name)
	}
	require.Zero(t, fake.count())
	_, err := client.SearchContext(context.Background(), adaPerson, slack.SearchQuery{Query: strings.Repeat("é", slack.MaxSearchQuery), ChannelTypes: public,
		Limit: 1})
	require.NoError(t, err, "the longest query, in characters")
}

// The person's calls are paced by their own bucket, and Slack's 429 holds
// them, and only them, for its Retry-After.
func TestSearchContextRateLimited(t *testing.T) {
	fake, client, now := newFake(t)
	ctx := context.Background()
	q := slack.SearchQuery{Query: "q", ChannelTypes: []slack.ChannelType{slack.PublicChannels}, Limit: 1}
	for i := range 5 {
		_, err := client.SearchContext(ctx, adaPerson, q)
		require.NoError(t, err, i)
	}
	var limited *slack.RateLimitedError
	_, err := client.SearchContext(ctx, adaPerson, q)
	require.ErrorAs(t, err, &limited)
	require.True(t, limited.Deferred)
	require.Equal(t, 5, fake.count(), "deferred, not sent")

	grace := slack.Person{InstallID: "I1", SlackUserID: "UGRACE", Token: "xoxp-grace"}
	fake.answers["assistant.search.context"] = answer(429, `{"ok":false,"error":"ratelimited"}`, "Retry-After", "42")
	_, err = client.SearchContext(ctx, grace, q)
	require.ErrorAs(t, err, &limited)
	require.False(t, limited.Deferred)
	require.Equal(t, 42*time.Second, limited.RetryAfter)
	_, err = client.SearchContext(ctx, grace, q)
	require.ErrorAs(t, err, &limited)
	require.True(t, limited.Deferred, "held for Slack's Retry-After")
	*now = now.Add(42 * time.Second)
	delete(fake.answers, "assistant.search.context")
	_, err = client.SearchContext(ctx, grace, q)
	require.NoError(t, err)
}

func TestParsePermalink(t *testing.T) {
	for raw, want := range map[string]string{
		"https://acme.slack.com/archives/C0123ABCD/p1795000000000100":                                "https://acme.slack.com/archives/C0123ABCD/p1795000000000100",
		"https://ACME.slack.com/archives/D0123ABCD/p1795000000000100#x":                              "https://acme.slack.com/archives/D0123ABCD/p1795000000000100",
		"https://acme.enterprise.slack.com/archives/G0123/p1795000000000100?thread_ts=1.2&cid=G0123": "https://acme.enterprise.slack.com/archives/G0123/p1795000000000100",
		"https://enterprise.slack.com/archives/C1/p1":                                                "https://enterprise.slack.com/archives/C1/p1",
	} {
		got, ok := slack.ParsePermalink(raw)
		require.True(t, ok, raw)
		require.Equal(t, want, got, raw)
	}
	for _, raw := range []string{
		"",
		"http://acme.slack.com/archives/C0123/p1",
		"https://slack.com/archives/C0123/p1",
		"https://acme.slack.com.evil.example/archives/C0123/p1",
		"https://evil.example/acme.slack.com/archives/C0123/p1",
		"https://a.b.slack.com/archives/C0123/p1",
		"https://user:pass@acme.slack.com/archives/C0123/p1",
		"https://acme.slack.com:8443/archives/C0123/p1",
		"https://acme.slack.com/archives/C0123/p1/x",
		"https://acme.slack.com/archives/U0123/p1",
		"https://acme.slack.com/archives/c0123/p1",
		"https://acme.slack.com/archives/C0123/1795",
		"https://acme.slack.com/archives/C0123/p",
		"https://acme.slack.com/archives/C%30123/p1",
		"https://acme.slack.com/files/U1/F1/x.pdf",
		"javascript:alert(1)//acme.slack.com/archives/C0123/p1",
		"https://-acme.slack.com/archives/C0123/p1",
	} {
		_, ok := slack.ParsePermalink(raw)
		require.False(t, ok, raw)
	}
}

func ExampleParsePermalink() {
	link, ok := slack.ParsePermalink("https://acme.slack.com/archives/C0SALES/p1795000000000100?thread_ts=1795000000.000001")
	fmt.Println(link, ok)
	_, ok = slack.ParsePermalink("https://evil.example/archives/C0SALES/p1")
	fmt.Println(ok)
	// Output:
	// https://acme.slack.com/archives/C0SALES/p1795000000000100 true
	// false
}
