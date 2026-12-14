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

// Real-time Search reads a kind per scope granted; search.messages reads
// every kind with its one scope; neither reads with the other's scopes.
func TestChannelTypes(t *testing.T) {
	every := []slack.ChannelType{slack.PublicChannels, slack.PrivateChannels, slack.GroupDMs, slack.DirectMessages}
	require.Equal(t, every, slack.RealtimeSearch.ChannelTypesFor(slack.RealtimeSearch.UserScopes()))
	require.Equal(t, []slack.ChannelType{slack.PublicChannels, slack.DirectMessages},
		slack.RealtimeSearch.ChannelTypesFor([]string{"search:read.im", "users:read", "search:read.public"}))
	require.Empty(t, slack.RealtimeSearch.ChannelTypesFor([]string{"users:read", "search:read"}), "search.messages's scope reads nothing")
	require.Equal(t, []string{"search:read.public", "search:read.private", "search:read.im", "search:read.mpim", "users:read"},
		slack.RealtimeSearch.UserScopes())
	require.Equal(t, every, slack.LegacySearch.ChannelTypesFor([]string{"search:read"}))
	require.Equal(t, []string{"search:read"}, slack.LegacySearch.UserScopes())
	require.Empty(t, slack.LegacySearch.ChannelTypesFor(slack.RealtimeSearch.UserScopes()), "Real-time Search's scopes read nothing")
	scopes := slack.LegacySearch.UserScopes()
	scopes[0] = "changed"
	require.Equal(t, []string{"search:read"}, slack.LegacySearch.UserScopes(), "the caller's own slice")
	for _, api := range slack.SearchAPIs {
		got, err := slack.ParseSearchAPI(api.String())
		require.NoError(t, err)
		require.Equal(t, api, got)
	}
	require.Equal(t, []string{"search.messages", "assistant.search.context"}, []string{slack.LegacySearch.String(), slack.RealtimeSearch.String()})
	for _, bad := range []string{"", "true", "search"} {
		_, err := slack.ParseSearchAPI(bad)
		require.Error(t, err, bad)
	}
	for _, ct := range []slack.ChannelType{slack.PublicChannels, slack.PrivateChannels, slack.GroupDMs, slack.DirectMessages} {
		got, err := slack.ParseChannelType(ct.String())
		require.NoError(t, err)
		require.Equal(t, ct, got)
	}
	_, err := slack.ParseChannelType("channel")
	require.Error(t, err)
}

func ExampleSearchAPI_ChannelTypesFor() {
	fmt.Println(slack.RealtimeSearch.ChannelTypesFor([]string{"search:read.public", "search:read.im"}))
	fmt.Println(slack.LegacySearch.ChannelTypesFor([]string{"search:read"}))
	// Output:
	// [public_channel im]
	// [public_channel private_channel mpim im]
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
	found, err := client.Search(ctx, adaPerson, slack.RealtimeSearch, slack.SearchQuery{Query: "renewal acme", ChannelTypes: []slack.ChannelType{slack.PublicChannels,
		slack.DirectMessages}, After: after, Before: before, Limit: 10})
	require.NoError(t, err)
	require.Equal(t, []slack.SearchMessage{
		{ChannelID: "C0SALES", ChannelName: "sales", TS: "1795000000.000100", AuthorName: "Grace", Content: "Renewal is on track",
			Permalink: "https://acme.slack.com/archives/C0SALES/p1795000000000100"},
		{ChannelID: "G0OPS", ChannelName: "ops", TS: "1795000001.000200", AuthorName: "Deploys", AuthorIsBot: true, Content: "deployed"},
		{ChannelID: "D0DM", TS: "1795000003.000400", AuthorName: "x", Content: "dm", Permalink: "https://acme.slack.com/archives/D0DM/p1795000003000400"},
	}, found)
	c := fake.last()
	require.Equal(t, "assistant.search.context", c.method)
	require.Equal(t, "Bearer xoxp-ada", c.auth)
	require.Equal(t, url.Values{"query": {"renewal acme"}, "channel_types": {"public_channel,im"}, "content_types": {"messages"}, "limit": {"10"},
		"after": {"1794000000"}, "before": {"1795000100"}}, c.form)

	// Unbounded: neither bound sent.
	*now = now.Add(time.Minute)
	found, err = client.Search(ctx, adaPerson, slack.RealtimeSearch, slack.SearchQuery{Query: "q", ChannelTypes: []slack.ChannelType{slack.PrivateChannels}, Limit: 20})
	require.NoError(t, err)
	require.Len(t, found, 3)
	require.Equal(t, url.Values{"query": {"q"}, "channel_types": {"private_channel"}, "content_types": {"messages"}, "limit": {"20"}}, fake.last().form)

	// Slack's refusals come back as they are.
	fake.answers["assistant.search.context"] = answer(200, `{"ok":false,"error":"token_revoked"}`)
	_, err = client.Search(ctx, adaPerson, slack.RealtimeSearch, slack.SearchQuery{Query: "q", ChannelTypes: []slack.ChannelType{slack.PublicChannels}, Limit: 1})
	require.True(t, slack.IsCode(err, "token_revoked"))
	fake.answers["assistant.search.context"] = answer(200, `{"ok":false,"error":"missing_scope","needed":"search:read.private"}`)
	_, err = client.Search(ctx, adaPerson, slack.RealtimeSearch, slack.SearchQuery{Query: "q", ChannelTypes: []slack.ChannelType{slack.PublicChannels}, Limit: 1})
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
		for _, api := range slack.SearchAPIs {
			_, err := client.Search(context.Background(), adaPerson, api, q)
			require.Error(t, err, "%s: %s", api, name)
		}
	}
	_, err := client.Search(context.Background(), adaPerson, slack.SearchAPI{}, slack.SearchQuery{Query: "q", ChannelTypes: public, Limit: 1})
	require.Error(t, err, "no method")
	require.Zero(t, fake.count())
	_, err = client.Search(context.Background(), adaPerson, slack.RealtimeSearch, slack.SearchQuery{Query: strings.Repeat("é", slack.MaxSearchQuery), ChannelTypes: public,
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
		_, err := client.Search(ctx, adaPerson, slack.RealtimeSearch, q)
		require.NoError(t, err, i)
	}
	var limited *slack.RateLimitedError
	_, err := client.Search(ctx, adaPerson, slack.RealtimeSearch, q)
	require.ErrorAs(t, err, &limited)
	require.True(t, limited.Deferred)
	require.Equal(t, 5, fake.count(), "deferred, not sent")

	grace := slack.Person{InstallID: "I1", SlackUserID: "UGRACE", Token: "xoxp-grace"}
	fake.answers["assistant.search.context"] = answer(429, `{"ok":false,"error":"ratelimited"}`, "Retry-After", "42")
	_, err = client.Search(ctx, grace, slack.RealtimeSearch, q)
	require.ErrorAs(t, err, &limited)
	require.False(t, limited.Deferred)
	require.Equal(t, 42*time.Second, limited.RetryAfter)
	_, err = client.Search(ctx, grace, slack.RealtimeSearch, q)
	require.ErrorAs(t, err, &limited)
	require.True(t, limited.Deferred, "held for Slack's Retry-After")
	*now = now.Add(42 * time.Second)
	delete(fake.answers, "assistant.search.context")
	_, err = client.Search(ctx, grace, slack.RealtimeSearch, q)
	require.NoError(t, err)
}

// search.messages goes as a form with the person's token, by relevance and
// unhighlighted. Asked for every kind and no times it asks for the limit;
// otherwise a full page, with after: and before: days wide enough for any
// time zone, then leaves out what q doesn't ask for: another kind (a
// channel without flags is public, a D… one a direct message), a time
// outside q's (exclusive, to the ts), a message without its channel or ts.
// A bot's message is one with a bot_id.
func TestLegacySearch(t *testing.T) {
	fake, client, now := newFake(t)
	ctx := context.Background()
	fake.answers["search.messages"] = answer(200, `{"ok":true,"query":"renewal","messages":{"total":9,"matches":[
		{"channel":{"id":"C0SALES","name":"sales","is_channel":true,"is_private":false},"username":"grace","user":"U0GRACE",
		 "ts":"1795000000.000100","text":"Renewal is on track",
		 "permalink":"https://acme.slack.com/archives/C0SALES/p1795000000000100?thread_ts=1795000000.000001&cid=C0SALES"},
		{"channel":{"id":"G0OPS","name":"ops","is_channel":true,"is_group":true,"is_private":true},"username":"deploys","bot_id":"B0BOT",
		 "ts":"1795000001.000200","text":"renewal deployed","permalink":"https://evil.example/archives/G0OPS/p1"},
		{"channel":{"id":"G0MP","name":"mpdm-ada--grace-1","is_group":true,"is_mpim":true,"is_private":true},"username":"ada",
		 "ts":"1795000002.000300","text":"renewal, between us"},
		{"channel":{"id":"D0DM","name":"U0GRACE","is_im":true,"is_private":true},"username":"grace","ts":"1795000003.000400","text":"renewal dm",
		 "permalink":"https://acme.slack.com/archives/D0DM/p1795000003000400"},
		{"channel":{"id":"C0WHAT","name":"what"},"username":"x","ts":"1795000004.000500","text":"no flags"},
		{"channel":{"id":"D0BARE","name":"U0BEA","is_private":true},"username":"bea","ts":"1795000004.000600","text":"a bare dm"},
		{"channel":{"id":"","name":"none","is_channel":true},"username":"x","ts":"1795000005.000600","text":"no channel"},
		{"channel":{"id":"C0SALES","name":"sales","is_channel":true},"username":"x","ts":"yesterday","text":"no ts"},
		{"channel":{"id":"C0SALES","name":"sales","is_channel":true},"username":"x","ts":"1795000100.1","text":"at before"},
		{"channel":{"id":"C0SALES","name":"sales","is_channel":true},"username":"x","ts":"1794000000.000000","text":"at after"}
	]}}`)
	every := []slack.ChannelType{slack.PublicChannels, slack.PrivateChannels, slack.GroupDMs, slack.DirectMessages}
	found, err := client.Search(ctx, adaPerson, slack.LegacySearch, slack.SearchQuery{Query: "renewal", ChannelTypes: every, Limit: 20})
	require.NoError(t, err)
	require.Equal(t, []slack.SearchMessage{
		{ChannelID: "C0SALES", ChannelName: "sales", TS: "1795000000.000100", AuthorName: "grace", Content: "Renewal is on track",
			Permalink: "https://acme.slack.com/archives/C0SALES/p1795000000000100"},
		{ChannelID: "G0OPS", ChannelName: "ops", TS: "1795000001.000200", AuthorName: "deploys", AuthorIsBot: true, Content: "renewal deployed"},
		{ChannelID: "G0MP", ChannelName: "mpdm-ada--grace-1", TS: "1795000002.000300", AuthorName: "ada", Content: "renewal, between us"},
		{ChannelID: "D0DM", ChannelName: "U0GRACE", TS: "1795000003.000400", AuthorName: "grace", Content: "renewal dm",
			Permalink: "https://acme.slack.com/archives/D0DM/p1795000003000400"},
		{ChannelID: "C0WHAT", ChannelName: "what", TS: "1795000004.000500", AuthorName: "x", Content: "no flags"},
		{ChannelID: "D0BARE", ChannelName: "U0BEA", TS: "1795000004.000600", AuthorName: "bea", Content: "a bare dm"},
		{ChannelID: "C0SALES", ChannelName: "sales", TS: "1795000100.1", AuthorName: "x", Content: "at before"},
		{ChannelID: "C0SALES", ChannelName: "sales", TS: "1794000000.000000", AuthorName: "x", Content: "at after"},
	}, found)
	c := fake.last()
	require.Equal(t, "search.messages", c.method)
	require.Equal(t, "Bearer xoxp-ada", c.auth)
	require.Equal(t, url.Values{"query": {"renewal"}, "count": {"20"}, "sort": {"score"}, "sort_dir": {"desc"}, "highlight": {"false"}}, c.form)

	// Some kinds, between two times: a page, days either side, then cut to q.
	*now = now.Add(time.Minute)
	after, before := time.Unix(1794000000, 0), time.Unix(1795000100, 100_000_000)
	found, err = client.Search(ctx, adaPerson, slack.LegacySearch, slack.SearchQuery{Query: "renewal", ChannelTypes: []slack.ChannelType{
		slack.PublicChannels, slack.DirectMessages}, After: after, Before: before, Limit: 20})
	require.NoError(t, err)
	require.Equal(t, []string{"Renewal is on track", "renewal dm", "no flags", "a bare dm"}, contents(found))
	require.Equal(t, url.Values{"query": {"renewal after:2026-11-04 before:2026-11-20"}, "count": {"100"}, "sort": {"score"}, "sort_dir": {"desc"},
		"highlight": {"false"}}, fake.last().form)

	// One bound alone asks for a page too; the limit cuts in Slack's order.
	*now = now.Add(time.Minute)
	found, err = client.Search(ctx, adaPerson, slack.LegacySearch, slack.SearchQuery{Query: "renewal", ChannelTypes: every, After: after, Limit: 2})
	require.NoError(t, err)
	require.Equal(t, []string{"Renewal is on track", "renewal deployed"}, contents(found))
	require.Equal(t, "renewal after:2026-11-04", fake.last().form.Get("query"))
	require.Equal(t, "100", fake.last().form.Get("count"))
	*now = now.Add(time.Minute)
	found, err = client.Search(ctx, adaPerson, slack.LegacySearch, slack.SearchQuery{Query: "renewal", ChannelTypes: []slack.ChannelType{slack.GroupDMs},
		Before: before, Limit: 5})
	require.NoError(t, err)
	require.Equal(t, []string{"renewal, between us"}, contents(found))
	require.Equal(t, "renewal before:2026-11-20 -is:dm", fake.last().form.Get("query"), "no direct messages: Slack leaves them out")
	*now = now.Add(time.Minute)
	found, err = client.Search(ctx, adaPerson, slack.LegacySearch, slack.SearchQuery{Query: "renewal", ChannelTypes: []slack.ChannelType{
		slack.DirectMessages}, Limit: 5})
	require.NoError(t, err)
	require.Equal(t, []string{"renewal dm", "a bare dm"}, contents(found))
	require.Equal(t, url.Values{"query": {"renewal is:dm"}, "count": {"100"}, "sort": {"score"}, "sort_dir": {"desc"}, "highlight": {"false"}},
		fake.last().form, "direct messages alone: Slack's modifier for them")

	// Slack's refusals come back as they are.
	*now = now.Add(time.Minute)
	fake.answers["search.messages"] = answer(200, `{"ok":false,"error":"not_allowed_token_type"}`)
	_, err = client.Search(ctx, adaPerson, slack.LegacySearch, slack.SearchQuery{Query: "q", ChannelTypes: every, Limit: 1})
	require.True(t, slack.IsCode(err, "not_allowed_token_type"))
}

// search.messages is paced per person, 10 a minute with a burst of 5,
// whatever the worker's share; its workspace's limit is Slack's 429, which
// holds that person alone.
func TestLegacySearchRateLimited(t *testing.T) {
	ctx := context.Background()
	q := slack.SearchQuery{Query: "q", ChannelTypes: []slack.ChannelType{slack.PublicChannels, slack.PrivateChannels, slack.GroupDMs,
		slack.DirectMessages}, Limit: 1}
	var limited *slack.RateLimitedError
	// A replica's share of a half: many people search at once, each paced
	// alone.
	l := newLimiter(t, 0.5)
	for i := range 10 {
		require.Zero(t, l.TakePerson("I1", fmt.Sprintf("U%d", i), slack.SearchMessages, t0), i)
	}
	fake, client, now := newFake(t)
	for i := range 5 {
		_, err := client.Search(ctx, adaPerson, slack.LegacySearch, q)
		require.NoError(t, err, i)
	}
	_, err := client.Search(ctx, adaPerson, slack.LegacySearch, q)
	require.ErrorAs(t, err, &limited)
	require.True(t, limited.Deferred)
	require.Equal(t, 5, fake.count(), "deferred, not sent")

	grace := slack.Person{InstallID: "I1", SlackUserID: "UGRACE", Token: "xoxp-grace"}
	fake.answers["search.messages"] = answer(429, `{"ok":false,"error":"ratelimited"}`, "Retry-After", "30")
	_, err = client.Search(ctx, grace, slack.LegacySearch, q)
	require.ErrorAs(t, err, &limited)
	require.False(t, limited.Deferred)
	_, err = client.Search(ctx, grace, slack.LegacySearch, q)
	require.ErrorAs(t, err, &limited)
	require.True(t, limited.Deferred, "held for Slack's Retry-After")
	delete(fake.answers, "search.messages")
	bea := slack.Person{InstallID: "I1", SlackUserID: "UBEA", Token: "xoxp-bea"}
	_, err = client.Search(ctx, bea, slack.LegacySearch, q)
	require.NoError(t, err, "a 429 holds its person alone")
	*now = now.Add(30 * time.Second)
	_, err = client.Search(ctx, grace, slack.LegacySearch, q)
	require.NoError(t, err)
}

func contents(found []slack.SearchMessage) []string {
	out := make([]string, len(found))
	for i, m := range found {
		out[i] = m.Content
	}
	return out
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
