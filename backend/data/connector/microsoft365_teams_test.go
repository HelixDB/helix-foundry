package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

const (
	m365General  = "19:general@thread.tacv2"
	m365Deals    = "19:deals@thread.tacv2"
	m365Partners = "19:partners@thread.tacv2"
)

// m365TeamsSource is m365Source with Teams on.
func m365TeamsSource() Source {
	src := m365Source(false)
	src.Settings = json.RawMessage(strings.Replace(string(src.Settings), `"one_drive":false`, `"one_drive":false,"teams":true`, 1))
	return src
}

// m365TeamsClock sets the clock the window is counted from.
func m365TeamsClock(t *testing.T, now string) {
	t.Helper()
	at, err := time.Parse(time.RFC3339, now)
	if err != nil {
		t.Fatal(err)
	}
	saved := m365Now
	m365Now = func() time.Time { return at }
	t.Cleanup(func() { m365Now = saved })
}

// m365Msg is a channel message as Graph lists it: sent by a user at sent,
// last modified then too, with an HTML body.
func m365Msg(id, sent, user, html string) map[string]any {
	return map[string]any{"id": id, "messageType": "message", "createdDateTime": sent, "lastModifiedDateTime": sent,
		"deletedDateTime": nil, "subject": nil, "importance": "normal", "webUrl": "https://teams.microsoft.com/l/message/" + id,
		"from":    map[string]any{"user": map[string]any{"id": "u-" + strings.ToLower(strings.Fields(user)[0]), "displayName": user}},
		"body":    map[string]any{"contentType": "html", "content": html},
		"replies": []any{}}
}

// m365Threads is a page of threads, with a next link when next isn't empty.
func m365Threads(base string, next string, threads ...map[string]any) string {
	page := map[string]any{"value": append([]map[string]any{}, threads...)}
	if next != "" {
		page["@odata.nextLink"] = base + next
	}
	b, _ := json.Marshal(page)
	return string(b)
}

// m365TeamsTenant adds Teams to m365Tenant: Sales, which the app is in,
// with General (standard), Deals (private, the app added) and Partners
// (shared, the app not added), and Board, which the app isn't in, listed
// on a second page. General holds a thread of 18 November with a subject,
// two replies (one sent the next day) and a deleted one; a thread of 19
// November with a mention, an emoji and an attachment, beside an event
// Teams posted; today's thread; and, on its second page, a thread from
// before the window, after which the listing stops. Deals holds a thread
// of 17 November.
func m365TeamsTenant(f *m365Fake) {
	m365Tenant(f)
	base := func() string { return f.url + "/v1.0" }
	general := "/teams/t-sales/channels/" + m365General
	f.routes["/teams"] = func(r *http.Request) m365Reply {
		if r.URL.Query().Get("page") == "2" {
			return m365OK(`{"value":[{"id":"t-board","displayName":"Board","visibility":"private"}]}`)(r)
		}
		return m365Reply{status: 200, body: `{"value":[{"id":"t-sales","displayName":"Sales","description":"The sales team","visibility":"public"}],` +
			`"@odata.nextLink":"` + base() + `/teams?page=2"}`}
	}
	f.routes["/teams/t-sales/channels"] = func(r *http.Request) m365Reply {
		if r.Header.Get("Prefer") != "include-unknown-enum-members" {
			f.t.Errorf("channels asked without Prefer: %v", r.Header)
		}
		return m365OK(`{"value":[` +
			`{"id":"` + m365Partners + `","displayName":"Partners","membershipType":"shared","webUrl":"https://teams.microsoft.com/l/channel/partners"},` +
			`{"id":"` + m365General + `","displayName":"General","membershipType":"standard","webUrl":"https://teams.microsoft.com/l/channel/general","createdDateTime":"2024-01-01T00:00:00Z"},` +
			`{"id":"` + m365Deals + `","displayName":"Deals","membershipType":"private","webUrl":"https://teams.microsoft.com/l/channel/deals"}]}`)(r)
	}
	f.routes["/teams/t-board/channels"] = m365Fail(http.StatusForbidden, "Forbidden")
	f.routes["/teams/t-sales"] = m365OK(`{"webUrl":"https://teams.microsoft.com/l/team/sales","createdDateTime":"2024-01-01T00:00:00Z","isArchived":false}`)
	f.routes["/teams/t-sales/members"] = m365OK(`{"value":[{"userId":"u1","email":"Ada@Contoso.com","displayName":"Ada Lovelace","roles":["owner"]},` +
		`{"userId":"u2","email":"grace@contoso.com","displayName":"Grace Hopper","roles":[]},{"displayName":"Anonymous","roles":["guest"]}]}`)
	// A channel's allMembers refuses $top, as Graph does.
	f.routes["/teams/t-sales/channels/"+m365Deals+"/allMembers"] = func(r *http.Request) m365Reply {
		if r.URL.Query().Has("$top") {
			return m365Reply{status: http.StatusBadRequest, body: `{"error":{"code":"","message":"The query specified in the URI is not valid. Query option 'Top' is not allowed."}}`}
		}
		return m365OK(`{"value":[{"userId":"u1","email":"ada@contoso.com","displayName":"Ada Lovelace","roles":["owner"]}]}`)(r)
	}
	f.routes["/teams/t-sales/channels/"+m365Partners+"/allMembers"] = m365Fail(http.StatusForbidden, "Forbidden")
	f.routes["/teams/t-sales/channels/"+m365Partners+"/messages"] = m365Fail(http.StatusForbidden, "Forbidden")

	planned := m365Msg("1001", "2026-11-18T09:00:00Z", "Ada Lovelace", "<p>Let's plan Q4.</p>")
	planned["subject"] = "Q4 plan"
	deleted := m365Msg("1004", "2026-11-18T09:40:00Z", "Grace Hopper", "")
	deleted["deletedDateTime"] = "2026-11-18T09:41:00Z"
	deleted["lastModifiedDateTime"] = "2026-11-18T09:41:00Z"
	planned["replies"] = []any{
		m365Msg("1002", "2026-11-18T09:30:00Z", "Grace Hopper", "<p>Agreed.</p><p>Two lines.</p>"),
		m365Msg("1003", "2026-11-19T10:00:00Z", "Ada Lovelace", "Done."), deleted}
	planned["replies"].([]any)[1].(map[string]any)["body"] = map[string]any{"contentType": "text", "content": "Done."}
	thanks := m365Msg("2001", "2026-11-19T08:15:00Z", "Grace Hopper",
		`<p>Thanks <at id="0">Ada   Lovelace</at> <emoji id="1f44d" alt="👍" title="Thumbs up"></emoji></p><attachment id="a1"></attachment><img src="https://x/y.png">`)
	event := m365Msg("2002", "2026-11-19T08:00:00Z", "Ada Lovelace", "<systemEventMessage/>")
	event["messageType"], event["from"] = "systemEventMessage", nil
	today := m365Msg("3001", "2026-11-20T08:00:00Z", "Ada Lovelace", "<p>Morning.</p>")
	old := m365Msg("4001", "2026-07-01T08:00:00Z", "Ada Lovelace", "<p>Old news.</p>")
	f.routes[general+"/messages"] = func(r *http.Request) m365Reply {
		switch q := r.URL.Query(); {
		case q.Get("$top") == "1":
			return m365OK(m365Threads(base(), "", today))(r)
		case q.Get("page") == "3":
			f.t.Errorf("General's third page was read")
			return m365OK(`{"value":[]}`)(r)
		case q.Get("page") == "2":
			return m365OK(m365Threads(base(), general+"/messages?page=3", old))(r)
		case q.Get("$expand") != "replies":
			f.t.Errorf("General's messages asked as %q", r.URL.RawQuery)
		}
		return m365OK(m365Threads(base(), general+"/messages?page=2", today, thanks, event, planned))(r)
	}
	deal := m365Msg("5001", "2026-11-17T15:00:00Z", "Ada Lovelace", "<p>Initech signs Monday.</p>")
	deal["replies@odata.nextLink"] = "more"
	f.routes["/teams/t-sales/channels/"+m365Deals+"/messages"] = func(r *http.Request) m365Reply {
		if r.URL.Query().Get("$top") == "1" {
			return m365OK(m365Threads(base(), "", deal))(r)
		}
		return m365OK(m365Threads(base(), "", deal))(r)
	}
	f.routes["/teams/t-sales/channels/"+m365Deals+"/messages/5001/replies"] = func(r *http.Request) m365Reply {
		if r.URL.Query().Get("page") == "2" {
			return m365OK(m365Threads(base(), "", m365Msg("5003", "2026-11-17T16:00:00Z", "Ada Lovelace", "<p>Confirmed.</p>")))(r)
		}
		return m365OK(m365Threads(base(), "/teams/t-sales/channels/"+m365Deals+"/messages/5001/replies?page=2",
			m365Msg("5002", "2026-11-17T15:30:00Z", "Grace Hopper", "<p>Great.</p>")))(r)
	}
}

func TestMicrosoft365TeamsPrepare(t *testing.T) {
	k := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}), "microsoft365").(*m365Kind)
	for settings, want := range map[string]string{
		`{"tenant_id":"contoso.onmicrosoft.com","client_id":"00000000-0000-0000-0000-000000000001","teams":true}`: `{"tenant_id":"contoso.onmicrosoft.com","client_id":"00000000-0000-0000-0000-000000000001","sites":[],"one_drive":false,"teams":true}`,
		// Off is left out, so a connection stored before Teams keeps its settings.
		`{"tenant_id":"contoso.onmicrosoft.com","client_id":"00000000-0000-0000-0000-000000000001","teams":false}`: `{"tenant_id":"contoso.onmicrosoft.com","client_id":"00000000-0000-0000-0000-000000000001","sites":[],"one_drive":false}`,
	} {
		got, err := k.Prepare(Source{Secret: m365TestSecret, Settings: json.RawMessage(settings)})
		if err != nil || string(got) != want {
			t.Errorf("prepare %s = %s, %v", settings, got, err)
		}
	}
	if _, err := k.Prepare(Source{Secret: m365TestSecret, Settings: json.RawMessage(`{"tenant_id":"contoso.onmicrosoft.com","client_id":"00000000-0000-0000-0000-000000000001","chats":true}`)}); err == nil ||
		!strings.Contains(err.Error(), "OneDrive and Teams") {
		t.Fatalf("err = %v", err)
	}
	streams := func(src Source) (names []string) {
		for _, s := range k.Streams(src) {
			if s.Problem() != "" {
				t.Errorf("stream %s: %s", s.Name, s.Problem())
			}
			names = append(names, s.Name)
		}
		return names
	}
	if got := streams(m365TeamsSource()); !slices.Equal(got, []string{"files", "files_text", "teams"}) {
		t.Fatalf("streams = %v", got)
	}
	if got := streams(m365Source(false)); slices.Contains(got, "teams") {
		t.Fatalf("streams = %v", got)
	}
	if got := streams(Source{Settings: json.RawMessage(`[`)}); !slices.Equal(got, []string{"files", "files_text"}) {
		t.Fatalf("streams = %v", got)
	}
	if !WindowedTable("microsoft365", "messages") || !WindowedTable("microsoft365", "channel_days") || WindowedTable("microsoft365", "files") {
		t.Fatal("windowed tables")
	}
}

func TestMicrosoft365TeamsDiscover(t *testing.T) {
	t.Run("lists the Teams tables, warning of what the app isn't in", func(t *testing.T) {
		f := &m365Fake{}
		k := m365At(t, f)
		m365TeamsTenant(f)
		d, err := k.Discover(context.Background(), m365TeamsSource())
		if err != nil {
			t.Fatal(err)
		}
		tables := map[string]Table{}
		for _, table := range d.Tables {
			tables[table.Name] = table
		}
		for _, name := range []string{"teams", "team_members", "channels", "channel_members", "messages", "channel_days"} {
			if _, ok := tables[name]; !ok {
				t.Fatalf("no %s in %v", name, tableNames(d))
			}
		}
		if !slices.Equal(tables["team_members"].PrimaryKey, []string{"team_id", "user_id"}) ||
			!slices.Equal(tables["channel_members"].PrimaryKey, []string{"channel_id", "user_id"}) ||
			!slices.Equal(tables["group_members"].PrimaryKey, []string{"group_id", "member_id"}) ||
			!tables["messages"].Windowed || !tables["channel_days"].Windowed || tables["channels"].Windowed ||
			!slices.Contains(tables["messages"].ForeignKeys, foreignKey("from_user_id", "users", "user_id")) {
			t.Fatalf("tables = %+v", tables)
		}
		want := []string{
			"The Helix Foundry app isn't in team Board: add it to each team to read (the team's ••• › Manage team › Apps), then test again",
			"The Helix Foundry app isn't in private or shared channel Sales › #Partners: add it to each private or shared channel to read (the channel's ••• › Manage channel › Apps), then test again",
		}
		if !slices.Equal(d.Warnings, want) {
			t.Fatalf("warnings = %q", d.Warnings)
		}
		// One probe of the team's standard channels, and one of each other.
		if n := len(f.requested("/teams/t-sales/channels/" + m365General + "/messages")); n != 1 {
			t.Fatalf("General probed %d times", n)
		}
	})
	t.Run("off, it reads no team", func(t *testing.T) {
		f := &m365Fake{}
		k := m365At(t, f)
		m365TeamsTenant(f)
		d, err := k.Discover(context.Background(), m365Source(false))
		if err != nil || slices.Contains(tableNames(d), "teams") || len(f.requested("/teams")) != 0 {
			t.Fatalf("tables = %v, %v", tableNames(d), err)
		}
	})
	t.Run("warns of a package that can't read messages, and of none added", func(t *testing.T) {
		f := &m365Fake{}
		k := m365At(t, f)
		m365TeamsTenant(f)
		f.routes["/teams/t-sales/channels/"+m365General+"/messages"] = m365Fail(http.StatusForbidden, "Forbidden")
		f.routes["/teams/t-sales/channels/"+m365Deals+"/messages"] = m365Fail(http.StatusForbidden, "Forbidden")
		d, err := k.Discover(context.Background(), m365TeamsSource())
		if err != nil || len(d.Warnings) != 3 || !strings.Contains(d.Warnings[1], "can't read the messages of team Sales: upload its current Teams package, which asks for ChannelMessage.Read.Group") ||
			!strings.Contains(d.Warnings[2], "2 private or shared channels (Sales › #Deals and Sales › #Partners)") {
			t.Fatalf("warnings = %q, %v", d.Warnings, err)
		}
		f.routes["/teams/t-sales/channels"] = m365Fail(http.StatusForbidden, "Forbidden")
		d, err = k.Discover(context.Background(), m365TeamsSource())
		if err != nil || len(d.Warnings) != 1 || !strings.Contains(d.Warnings[0], "is in no team yet") {
			t.Fatalf("warnings = %q, %v", d.Warnings, err)
		}
	})
	t.Run("refuses an app that can't list the teams", func(t *testing.T) {
		f := &m365Fake{}
		k := m365At(t, f)
		m365TeamsTenant(f)
		f.routes["/teams"] = m365Fail(http.StatusForbidden, "Authorization_RequestDenied")
		_, err := k.Discover(context.Background(), m365TeamsSource())
		if !strings.Contains(m365Refusal(err), "reading Teams needs the Team.ReadBasic.All application permission") {
			t.Fatalf("err = %v", err)
		}
		f.routes["/teams"] = m365Fail(http.StatusTeapot, "teapot")
		if _, err := k.Discover(context.Background(), m365TeamsSource()); !strings.Contains(m365Refusal(err), "HTTP 418") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestMicrosoft365Named(t *testing.T) {
	for _, c := range []struct {
		names []string
		want  string
	}{
		{[]string{"A"}, "team A"},
		{[]string{"A", "B"}, "2 teams (A and B)"},
		{[]string{"A", "B", "C"}, "3 teams (A, B and C)"},
		{[]string{"A", "B", "C", "D", "E", "F", "G"}, "7 teams (A, B, C, D, E and 2 more)"},
	} {
		if got := m365Named(c.names, "team", "teams"); got != c.want {
			t.Errorf("%v = %q", c.names, got)
		}
	}
}

func TestMicrosoft365TeamsMarkdown(t *testing.T) {
	for _, c := range []struct {
		body m365Body
		want string
	}{
		{m365Body{"text", "  plain\r\ntext "}, "plain\ntext"},
		{m365Body{"html", `<p>Hi <at id="0">Ada</at>, see <a href="https://x.example/doc">the doc</a></p>`}, "Hi @Ada, see [the doc](https://x.example/doc)"},
		{m365Body{"html", `<div><emoji alt="🎉"></emoji><emoji title="party"></emoji></div>`}, "🎉party"},
		{m365Body{"html", `<p><b>Bold</b> and <s>gone</s></p><ul><li>one</li><li>two</li></ul>`}, "**Bold** and ~~gone~~\n\n- one\n- two"},
		{m365Body{"html", `<attachment id="1"></attachment><img src="https://x/y.png" alt="photo"><systemEventMessage/>`}, ""},
		{m365Body{"HTML", "bad \xff byte"}, "bad � byte"},
		// A line break in one cell makes the table plugin give up on the table.
		{m365Body{"html", `<table><tr><td>Bolt</td><td></td><td>100</td></tr><tr><td>a<br>b</td><td><code>x|y</code></td><td>c|d</td></tr></table>`},
			"Bolt |  | 100\n\na b | `x|y` | c\\|d"},
	} {
		if got := m365TeamsMarkdown(c.body); got != c.want {
			t.Errorf("%q = %q, want %q", c.body.Content, got, c.want)
		}
	}
}

// m365TeamsTables are the Teams tables.
var m365TeamsTables = []string{"teams", "team_members", "channels", "channel_members", "messages", "channel_days"}

// A forwarded message's words are in its attachment alone, as in Graph's
// "Get a chat message with a forwarded message" example.
func TestMicrosoft365TeamsForwarded(t *testing.T) {
	var m m365Message
	if err := json.Unmarshal([]byte(`{"createdDateTime":"2026-11-18T09:00:00Z",`+
		`"from":{"user":{"displayName":"Ada"}},`+
		`"body":{"contentType":"html","content":"<p>FYI</p><attachment id=\"17\"></attachment>"},`+
		`"attachments":[{"id":"17","contentType":"forwardedMessageReference",`+
		`"content":"{\"originalMessageContent\":\"\\n<p>Initech signs Monday.</p>\\n\"}"}]}`), &m); err != nil {
		t.Fatal(err)
	}
	var line strings.Builder
	m365TeamsLine(&line, "", "", m, "2026-11-18")
	if want := "**Ada** 09:00: FYI\n\n> Initech signs Monday.\n"; line.String() != want {
		t.Errorf("line = %q, want %q", line.String(), want)
	}
	// Forwarded without a word of the sender's, it is still a quote.
	m.Body.Content = `<attachment id="17"></attachment>`
	for _, at := range []struct{ bullet, indent, want string }{
		{"", "", "**Ada** 09:00:\n\n> Initech signs Monday.\n"},
		{"  - ", "    ", "  - **Ada** 09:00:\n\n    > Initech signs Monday.\n"},
	} {
		line.Reset()
		m365TeamsLine(&line, at.bullet, at.indent, m, "2026-11-18")
		if line.String() != at.want {
			t.Errorf("line = %q, want %q", line.String(), at.want)
		}
	}
	// One of an image alone leaves nothing.
	words := m.Attachments[0].Content
	m.Attachments[0].Content = `{"originalMessageContent":"<p><img src=\"x\"></p>"}`
	if got := m.text(); got != "" {
		t.Errorf("text of a forwarded image = %q", got)
	}
	m.Attachments[0].Content = words
	// A thread keeps what it forwards and drops other attachments.
	card := m365Attachment{ID: "c", ContentType: "application/vnd.microsoft.card.adaptive", Content: "{}"}
	reply := m
	m.ID, reply.ID = "1", "2"
	m.Attachments, reply.Attachments = []m365Attachment{card, m.Attachments[0]}, []m365Attachment{m.Attachments[0], card}
	m.Replies = []m365Message{reply}
	thread, err := (*m365Client)(nil).thread(context.Background(), m365Channel{}, m)
	if err != nil {
		t.Fatal(err)
	}
	m = thread.root
	if len(m.Attachments) != 1 || len(thread.replies) != 1 || len(thread.replies[0].Attachments) != 1 || m.text() != thread.replies[0].text() || m.text() != "> Initech signs Monday." {
		t.Errorf("thread = %+v", thread)
	}
	// A tag left open in the forwarded words doesn't take the sender's.
	m.Body.Content = `<p>FYI</p><attachment class="x" id='17'></attachment><p>Call me</p>`
	m.Attachments[0].Content = `{"originalMessageContent":"<p>Signed</p></blockquote><b>now<!--"}`
	if got, want := m.text(), "FYI\n\n> Signed\n> \n> **now**\n\nCall me"; got != want {
		t.Errorf("text = %q, want %q", got, want)
	}
	// A file's place leaves nothing, in the middle of a line too.
	m.Attachments[0].ContentType = "reference"
	m.Body.Content = `<p><b>See <attachment id="17"></attachment> here</b></p>`
	if got, want := m.text(), "**See here**"; got != want {
		t.Errorf("text with a file = %q, want %q", got, want)
	}
}

func TestMicrosoft365TeamsSync(t *testing.T) {
	m365TeamsClock(t, "2026-11-20T12:00:00Z")
	f := &m365Fake{}
	k := m365At(t, f)
	m365TeamsTenant(f)
	docs := &googleDocs{held: map[string]string{}}
	sinks, err := m365Sync(t, k, m365TeamsSource(), docs, m365TeamsTables...)
	if err != nil {
		t.Fatal(err)
	}
	count := map[string]int{}
	for name, s := range sinks {
		count[name] = len(s.rows)
	}
	if fmt.Sprint(count) != "map[channel_days:4 channel_members:1 channels:3 messages:8 team_members:2 teams:1]" {
		t.Fatalf("rows = %v", count)
	}
	if team := sinks["teams"].rows[0]; team["team_id"] != "t-sales" || team["web_url"] != "https://teams.microsoft.com/l/team/sales" ||
		team["is_archived"] != false || team["description"] != "The sales team" || team["created_at"] != "2024-01-01T00:00:00Z" {
		t.Fatalf("team = %v", team)
	}
	if m := sinks["team_members"].rows[0]; m["team_id"] != "t-sales" || m["user_id"] != "u1" || m["email"] != "ada@contoso.com" {
		t.Fatalf("team members = %v", sinks["team_members"].rows)
	}
	if m := sinks["channel_members"].rows[0]; m["channel_id"] != m365Deals || m["user_id"] != "u1" {
		t.Fatalf("channel members = %v", sinks["channel_members"].rows)
	}
	messages := map[string]map[string]any{}
	for _, row := range sinks["messages"].rows {
		messages[row["message_id"].(string)] = row
	}
	reply, mention := messages[m365General+"|1003"], messages[m365General+"|2001"]
	if reply["parent_id"] != m365General+"|1001" || reply["channel_day_id"] != m365General+"|2026-11-18" || reply["text"] != "Done." ||
		reply["from_user_id"] != "u-ada" || reply["from_name"] != "Ada Lovelace" || reply["team_id"] != "t-sales" ||
		messages[m365General+"|1001"]["subject"] != "Q4 plan" || messages[m365General+"|1001"]["parent_id"] != nil ||
		mention["text"] != "Thanks @Ada Lovelace 👍" || messages[m365General+"|1004"] != nil || messages[m365General+"|2002"] != nil ||
		messages[m365General+"|4001"] != nil || messages[m365Deals+"|5003"]["parent_id"] != m365Deals+"|5001" {
		t.Fatalf("messages = %v", messages)
	}
	days := map[string]map[string]any{}
	for _, row := range sinks["channel_days"].rows {
		days[row["channel_day_id"].(string)] = row
	}
	if d := days[m365General+"|2026-11-18"]; d["message_count"] != float64(3) || d["thread_count"] != float64(1) ||
		d["first_message_at"] != "2026-11-18T09:00:00Z" || d["last_message_at"] != "2026-11-19T10:00:00Z" || d["team_id"] != "t-sales" {
		t.Fatalf("days = %v", days)
	}
	if days[m365General+"|2026-11-20"] == nil {
		t.Fatalf("today has no row: %v", days)
	}
	// Today's day has no document yet; the others are offered most recently active first.
	var offered []string
	for _, o := range docs.offers {
		offered = append(offered, strings.Fields(o)[1])
	}
	if want := []string{m365General + "|2026-11-18", m365General + "|2026-11-19", m365Deals + "|2026-11-17"}; !slices.Equal(offered, want) {
		t.Fatalf("offered = %v", offered)
	}
	doc := docs.puts[0]
	want := "# Sales › #General, 2026-11-18\n\nTeam: Sales\nChannel: #General (standard)\n\n" +
		"**Ada Lovelace** 09:00 [Q4 plan]: Let's plan Q4.\n" +
		"  - **Grace Hopper** 09:30: Agreed.\n\n    Two lines.\n" +
		"  - **Ada Lovelace** 2026-11-19 10:00: Done.\n"
	if string(doc.Text) != want || doc.Title != "Sales › #General, 2026-11-18" || doc.URL != "https://teams.microsoft.com/l/channel/general" ||
		!doc.At.Equal(time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)) || !strings.HasPrefix(doc.Version, "1|") || len(doc.Version) != 42 {
		t.Fatalf("doc = %+v\n%s", doc, doc.Text)
	}
	if !strings.Contains(string(docs.puts[2].Text), "**Ada Lovelace** 15:00: Initech signs Monday.\n  - **Grace Hopper** 15:30: Great.\n  - **Ada Lovelace** 16:00: Confirmed.\n") {
		t.Fatalf("deals = %s", docs.puts[2].Text)
	}
	// The listing stopped after the page of a thread from before the window.
	if len(f.requested("/teams/t-sales/channels/"+m365General+"/messages")) != 2 {
		t.Fatalf("General's messages = %v", f.requested("/teams/t-sales/channels/"+m365General+"/messages"))
	}

	t.Run("a day the stream holds as it is costs no text", func(t *testing.T) {
		held := &googleDocs{held: map[string]string{}}
		for _, p := range docs.puts {
			held.held["teams "+p.ExternalID] = p.Version
		}
		if _, err := m365Sync(t, k, m365TeamsSource(), held, "channel_days"); err != nil || len(held.puts) != 0 || len(held.offers) != 3 {
			t.Fatalf("puts = %d, offers = %v, %v", len(held.puts), held.offers, err)
		}
	})
	t.Run("past the text budget, the least active days wait", func(t *testing.T) {
		saved := m365TeamsTextBudget
		m365TeamsTextBudget = 700
		t.Cleanup(func() { m365TeamsTextBudget = saved })
		docs := &googleDocs{held: map[string]string{}}
		if _, err := m365Sync(t, k, m365TeamsSource(), docs, "channel_days"); err != nil || len(docs.puts) != 1 ||
			docs.puts[0].ExternalID != m365General+"|2026-11-18" {
			t.Fatalf("puts = %v, %v", docs.puts, err)
		}
	})
	t.Run("a day too long keeps its earliest threads", func(t *testing.T) {
		saved := m365TeamsDayBytes
		m365TeamsDayBytes = 10
		t.Cleanup(func() { m365TeamsDayBytes = saved })
		docs := &googleDocs{held: map[string]string{}}
		if _, err := m365Sync(t, k, m365TeamsSource(), docs, "channel_days"); err != nil ||
			!strings.HasSuffix(string(docs.puts[0].Text), "\n[Left out: 1 later threads of this day]\n") {
			t.Fatalf("puts = %v, %v", docs.puts, err)
		}
	})
	t.Run("a paused stream reads no document", func(t *testing.T) {
		docs := pausedDocs{&granolaDocs{}}
		if _, err := m365Sync(t, k, m365TeamsSource(), docs, "channel_days"); err != nil || len(docs.offers) != 0 || len(docs.puts) != 0 {
			t.Fatalf("offers = %v, %v", docs.offers, err)
		}
	})
	t.Run("off, the Teams tables are refused", func(t *testing.T) {
		if _, err := m365Sync(t, k, m365Source(false), &googleDocs{}, "teams"); !strings.Contains(m365Refusal(err), "doesn't read Microsoft Teams") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("an app that can't list the teams", func(t *testing.T) {
		f.routes["/teams"] = m365Fail(http.StatusForbidden, "Forbidden")
		t.Cleanup(func() { m365TeamsTenant(f) })
		if _, err := m365Sync(t, k, m365TeamsSource(), &googleDocs{}, "teams"); !strings.Contains(m365Refusal(err), "needs Team.ReadBasic.All") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestMicrosoft365TeamsThreads(t *testing.T) {
	f := &m365Fake{}
	k := m365At(t, f)
	m365TeamsTenant(f)
	c, err := k.client(m365TeamsSource())
	if err != nil {
		t.Fatal(err)
	}
	ch := m365Channel{ID: m365General, team: m365Team{ID: "t-sales"}}
	path := "/teams/t-sales/channels/" + m365General + "/messages"
	read := func() error {
		return c.threads(context.Background(), ch, func() time.Time { return time.Time{} }, func(m365Thread) error { return nil })
	}
	for name, reply := range map[string]func(*http.Request) m365Reply{
		"a page links to itself": func(r *http.Request) m365Reply {
			return m365OK(m365Threads(f.url+"/v1.0", path+"?$top=50&$expand=replies"))(r)
		},
		"the answer is not a page of messages": m365OK(`{"items":[]}`),
		"a listed message has no id":           m365OK(`{"value":[{"body":{}}]}`),
		"has no send time":                     m365OK(`{"value":[{"id":"1","createdDateTime":"soon"}]}`),
		"has no id of its own":                 m365OK(`{"value":[{"id":"1","createdDateTime":"2026-11-01T00:00:00Z","replies":[{"id":"1"}]}]}`),
	} {
		f.routes[path] = reply
		if err := read(); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	// Refused after its first page, the channel stopped listing.
	f.routes[path] = func(r *http.Request) m365Reply {
		if r.URL.Query().Get("page") == "2" {
			return m365Fail(http.StatusForbidden, "Forbidden")(r)
		}
		return m365OK(m365Threads(f.url+"/v1.0", path+"?page=2"))(r)
	}
	if err := read(); !strings.Contains(m365Refusal(err), "stopped listing the messages of channel") {
		t.Fatalf("err = %v", err)
	}
	// A thread gone since its page listed it is left out; a reply listed twice is one.
	gone := m365Msg("9", "2026-11-01T00:00:00Z", "Ada Lovelace", "x")
	gone["replies@odata.nextLink"] = "more"
	twice := m365Msg("8", "2026-11-02T00:00:00Z", "Ada Lovelace", "x")
	edited := m365Msg("81", "2026-11-02T01:00:00Z", "Ada Lovelace", "first")
	again := m365Msg("81", "2026-11-02T01:00:00Z", "Ada Lovelace", "edited")
	again["lastModifiedDateTime"] = "2026-11-03T00:00:00Z"
	twice["replies"] = []any{edited, again}
	f.routes[path] = m365OK(m365Threads(f.url+"/v1.0", "", gone, twice))
	f.routes[path+"/9/replies"] = m365Fail(http.StatusNotFound, "NotFound")
	var got []m365Thread
	err = c.threads(context.Background(), ch, func() time.Time { return time.Time{} }, func(t m365Thread) error {
		got = append(got, t)
		return nil
	})
	if err != nil || len(got) != 1 || len(got[0].replies) != 1 || m365TeamsMarkdown(got[0].replies[0].Body) != "edited" ||
		!got[0].changed.Equal(time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("threads = %+v, %v", got, err)
	}
	// A thread with as many replies as Graph expands is listed in full.
	full := m365Msg("7", "2026-11-04T00:00:00Z", "Ada Lovelace", "x")
	var replies []any
	for i := range m365TeamsExpanded {
		replies = append(replies, m365Msg(fmt.Sprint(700+i), "2026-11-04T01:00:00Z", "Ada Lovelace", "r"))
	}
	full["replies"] = replies
	f.routes[path] = m365OK(m365Threads(f.url+"/v1.0", "", full))
	f.routes[path+"/7/replies"] = m365OK(m365Threads(f.url+"/v1.0", "", m365Msg("701", "2026-11-04T01:00:00Z", "Ada Lovelace", "r")))
	got = nil
	if err := c.threads(context.Background(), ch, func() time.Time { return time.Time{} }, func(t m365Thread) error {
		got = append(got, t)
		return nil
	}); err != nil || len(got) != 1 || len(got[0].replies) != 1 || len(f.requested(path+"/7/replies")) != 1 {
		t.Fatalf("threads = %d, %v", len(got), err)
	}
}

// m365TeamsChange is m365TeamsTenant a day later, on 21 November: Grace
// replied to the thread of 18 November, which moves it to the top.
func m365TeamsChange(f *m365Fake) {
	m365TeamsTenant(f)
	base := func() string { return f.url + "/v1.0" }
	general := "/teams/t-sales/channels/" + m365General
	planned := m365Msg("1001", "2026-11-18T09:00:00Z", "Ada Lovelace", "<p>Let's plan Q4.</p>")
	planned["replies"] = []any{m365Msg("1005", "2026-11-21T08:00:00Z", "Grace Hopper", "<p>Shipped.</p>")}
	today := m365Msg("3001", "2026-11-20T08:00:00Z", "Ada Lovelace", "<p>Morning.</p>")
	thanks := m365Msg("2001", "2026-11-19T08:15:00Z", "Grace Hopper", "<p>Thanks</p>")
	older := m365Msg("1000", "2026-11-17T08:00:00Z", "Ada Lovelace", "<p>Older.</p>")
	f.routes[general+"/messages"] = func(r *http.Request) m365Reply {
		switch r.URL.Query().Get("page") {
		case "2":
			return m365OK(m365Threads(base(), general+"/messages?page=3", today, thanks))(r)
		case "3":
			return m365OK(m365Threads(base(), general+"/messages?page=4", older))(r)
		case "4":
			f.t.Errorf("General's fourth page was read")
		}
		return m365OK(m365Threads(base(), general+"/messages?page=2", planned))(r)
	}
}

// m365TeamsCursorf is a cursor of the Teams tables alone, as Start writes it.
func m365TeamsCursorf(since, today string, channels ...string) json.RawMessage {
	at, _ := time.Parse(time.RFC3339, since)
	b, _ := json.Marshal(m365Cursor{TenantID: "contoso.onmicrosoft.com", Sites: []string{}, Drives: map[string]string{},
		Teams: &m365TeamsCursor{Since: at, Today: today, Channels: append([]string{}, channels...)}})
	return b
}

func TestMicrosoft365TeamsChanges(t *testing.T) {
	k := kindOf(t, catalogFor("http://unused"), "microsoft365").(ChangeReader)
	for table, want := range map[string]Capture{"messages": CaptureCursor, "channel_days": CaptureCursor, "teams": CaptureFull,
		"channels": CaptureFull, "team_members": CaptureFull, "channel_members": CaptureFull} {
		if k.Capture(m365TeamsSource(), table) != want {
			t.Errorf("capture %s", table)
		}
	}
	t.Run("the start is now and the channels the app reads", func(t *testing.T) {
		m365TeamsClock(t, "2026-11-20T12:00:00Z")
		f := &m365Fake{}
		k := m365At(t, f)
		m365TeamsTenant(f)
		start, err := k.Start(context.Background(), m365TeamsSource(), []Table{{Name: "messages"}, {Name: "teams"}})
		if want := m365TeamsCursorf("2026-11-20T11:58:00Z", "2026-11-20", m365Deals, m365General); err != nil || string(start.Cursor) != string(want) {
			t.Fatalf("start = %s, %v", start.Cursor, err)
		}
		if len(f.requested("/drives/")) != 0 {
			t.Fatal("a Teams start read the drives")
		}
		start, err = k.Start(context.Background(), m365TeamsSource(), []Table{{Name: "teams"}})
		if err != nil || strings.Contains(string(start.Cursor), `"teams"`) {
			t.Fatalf("start = %s, %v", start.Cursor, err)
		}
		f.routes["/teams"] = m365Fail(http.StatusForbidden, "Forbidden")
		if _, err := k.Start(context.Background(), m365TeamsSource(), []Table{{Name: "channel_days"}}); !strings.Contains(m365Refusal(err), "Team.ReadBasic.All") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("reads the threads changed and the days now over", func(t *testing.T) {
		m365TeamsClock(t, "2026-11-21T12:00:00Z")
		f := &m365Fake{}
		k := m365At(t, f)
		m365TeamsChange(f)
		w := &googleChanges{googleDocs: googleDocs{held: map[string]string{}}}
		next, err := k.Changes(context.Background(), m365TeamsSource(), []Table{{Name: "messages"}, {Name: "channel_days"}},
			m365TeamsCursorf("2026-11-20T11:58:00Z", "2026-11-20", m365Deals, m365General), w)
		if err != nil {
			t.Fatal(err)
		}
		if want := m365TeamsCursorf("2026-11-21T11:58:00Z", "2026-11-21", m365Deals, m365General); string(next) != string(want) {
			t.Fatalf("next = %s", next)
		}
		// The thread of the 18th changed: its day is rewritten, and the 20th, now over, gets its document.
		want := []string{
			"cascade messages channel_day_id=" + m365General + "|2026-11-18",
			"upsert messages " + m365General + "|1001", "upsert messages " + m365General + "|1005",
			"upsert channel_days " + m365General + "|2026-11-18",
		}
		if !slices.Equal(w.log, want) {
			t.Fatalf("log = %q", w.log)
		}
		var offered []string
		for _, o := range w.offers {
			offered = append(offered, strings.Fields(o)[1])
		}
		if !slices.Equal(offered, []string{m365General + "|2026-11-18", m365General + "|2026-11-20"}) || len(w.puts) != 2 {
			t.Fatalf("offered = %v", offered)
		}
		if len(w.resets) != 0 {
			t.Fatalf("resets = %v", w.resets)
		}
	})
	t.Run("a day left with no message loses its row", func(t *testing.T) {
		m365TeamsClock(t, "2026-11-21T12:00:00Z")
		f := &m365Fake{}
		k := m365At(t, f)
		m365TeamsChange(f)
		general := "/teams/t-sales/channels/" + m365General + "/messages"
		gone := m365Msg("1001", "2026-11-18T09:00:00Z", "Ada Lovelace", "")
		gone["deletedDateTime"], gone["lastModifiedDateTime"] = "2026-11-21T09:00:00Z", "2026-11-21T09:00:00Z"
		f.routes[general] = m365OK(m365Threads(f.url+"/v1.0", "", gone))
		w := &googleChanges{}
		if _, err := k.Changes(context.Background(), m365TeamsSource(), []Table{{Name: "messages"}, {Name: "channel_days"}},
			m365TeamsCursorf("2026-11-20T11:58:00Z", "2026-11-20", m365Deals, m365General), w); err != nil {
			t.Fatal(err)
		}
		if want := []string{"cascade messages channel_day_id=" + m365General + "|2026-11-18", "delete channel_days " + m365General + "|2026-11-18"}; !slices.Equal(w.log, want) {
			t.Fatalf("log = %q", w.log)
		}
	})
	t.Run("a channel the app no longer reads loses its rows", func(t *testing.T) {
		m365TeamsClock(t, "2026-11-21T12:00:00Z")
		f := &m365Fake{}
		k := m365At(t, f)
		m365TeamsChange(f)
		f.routes["/teams/t-sales/channels/"+m365Deals+"/messages"] = m365Fail(http.StatusForbidden, "Forbidden")
		w := &googleChanges{}
		next, err := k.Changes(context.Background(), m365TeamsSource(), []Table{{Name: "channel_days"}},
			m365TeamsCursorf("2026-11-21T10:00:00Z", "2026-11-21", m365Deals, m365General), w)
		if err != nil || string(next) != string(m365TeamsCursorf("2026-11-21T11:58:00Z", "2026-11-21", m365General)) {
			t.Fatalf("next = %s, %v", next, err)
		}
		if want := []string{"cascade channel_days channel_id=" + m365Deals}; !slices.Equal(w.log, want) {
			t.Fatalf("log = %q", w.log)
		}
	})
	t.Run("resets for a channel it didn't read, and past the cascades", func(t *testing.T) {
		m365TeamsClock(t, "2026-11-21T12:00:00Z")
		f := &m365Fake{}
		k := m365At(t, f)
		m365TeamsChange(f)
		tables := []Table{{Name: "messages"}, {Name: "channel_days"}}
		w := &googleChanges{}
		next, err := k.Changes(context.Background(), m365TeamsSource(), tables, m365TeamsCursorf("2026-11-20T11:58:00Z", "2026-11-20", m365General), w)
		if err != nil || len(w.log) != 0 || w.resets["messages"] != "the app reads the messages of a channel it did not" || w.resets["channel_days"] == "" ||
			string(next) != string(m365TeamsCursorf("2026-11-21T11:58:00Z", "2026-11-21", m365Deals, m365General)) {
			t.Fatalf("next = %s, log = %v, resets = %v, %v", next, w.log, w.resets, err)
		}
		saved := m365TeamsCascades
		m365TeamsCascades = 0
		t.Cleanup(func() { m365TeamsCascades = saved })
		w = &googleChanges{}
		if _, err := k.Changes(context.Background(), m365TeamsSource(), tables, m365TeamsCursorf("2026-11-20T11:58:00Z", "2026-11-20", m365Deals, m365General), w); err != nil ||
			len(w.log) != 0 || w.resets["messages"] != "1 channels or days changed" {
			t.Fatalf("log = %v, resets = %v, %v", w.log, w.resets, err)
		}
	})
	t.Run("the cursor expires", func(t *testing.T) {
		m365TeamsClock(t, "2026-11-21T12:00:00Z")
		f := &m365Fake{}
		k := m365At(t, f)
		m365TeamsChange(f)
		tables := []Table{{Name: "messages"}}
		for name, c := range map[string]struct {
			src    Source
			cursor json.RawMessage
		}{
			"no Teams part":  {m365TeamsSource(), m365Cursorf("")},
			"Teams off":      {m365Source(false), m365TeamsCursorf("2026-11-20T11:58:00Z", "2026-11-20", m365General)},
			"a day mangled":  {m365TeamsSource(), m365TeamsCursorf("2026-11-20T11:58:00Z", "today", m365General)},
			"no since":       {m365TeamsSource(), m365TeamsCursorf("0001-01-01T00:00:00Z", "2026-11-20", m365General)},
			"another tenant": {m365TeamsSource(), json.RawMessage(strings.Replace(string(m365TeamsCursorf("2026-11-20T11:58:00Z", "2026-11-20")), "contoso", "fabrikam", 1))},
		} {
			if _, err := k.Changes(context.Background(), c.src, tables, c.cursor, &googleChanges{}); !errors.Is(err, ErrCursorExpired) {
				t.Errorf("%s: err = %v", name, err)
			}
		}
	})
	t.Run("an old cursor reads the window and no further", func(t *testing.T) {
		m365TeamsClock(t, "2026-11-21T12:00:00Z")
		f := &m365Fake{}
		k := m365At(t, f)
		m365TeamsTenant(f)
		w := &googleChanges{googleDocs: googleDocs{held: map[string]string{}}}
		if _, err := k.Changes(context.Background(), m365TeamsSource(), []Table{{Name: "channel_days"}},
			m365TeamsCursorf("2026-01-01T00:00:00Z", "2026-01-01", m365Deals, m365General), w); err != nil {
			t.Fatal(err)
		}
		// Every thread changed since the cursor: each day of the window is rewritten, and the third page never read.
		if len(w.log) != 4 || len(w.puts) != 4 {
			t.Fatalf("log = %q, puts = %d", w.log, len(w.puts))
		}
	})
}

func TestMicrosoft365TeamsAudiences(t *testing.T) {
	f := &m365Fake{}
	k := m365At(t, f)
	m365TeamsTenant(f)
	f.routes["/drives/b!sales/items/i-docx/permissions"] = m365OK(`{"value":[]}`)
	f.routes["/drives/b!sales/items/i-md/permissions"] = m365OK(`{"value":[]}`)
	a, err := k.Audiences(context.Background(), m365TeamsSource())
	if err != nil {
		t.Fatal(err)
	}
	members := func(item string) string {
		aud, ok := a.Items[item]
		if !ok {
			return "unknown"
		}
		var out []string
		for _, e := range aud.Members() {
			out = append(out, e.String())
		}
		return strings.Join(out, " ")
	}
	if members("t-sales") != "ada@contoso.com grace@contoso.com" || members(m365General) != "ada@contoso.com grace@contoso.com" ||
		members(m365Deals) != "ada@contoso.com" || members(m365Partners) != "unknown" || members("t-board") != "unknown" {
		t.Fatalf("items = %v", a.Items)
	}
	// Teams off reads no team; one the app can't list leaves them unknown.
	if a, err = k.Audiences(context.Background(), m365Source(false)); err != nil || members("t-sales") != "unknown" {
		t.Fatalf("items = %v, %v", a.Items, err)
	}
	f.routes["/teams"] = m365Fail(http.StatusForbidden, "Forbidden")
	if a, err = k.Audiences(context.Background(), m365TeamsSource()); err != nil || members(m365General) != "unknown" {
		t.Fatalf("items = %v, %v", a.Items, err)
	}
	f.routes["/teams"] = m365Fail(http.StatusTeapot, "teapot")
	if _, err = k.Audiences(context.Background(), m365TeamsSource()); err == nil {
		t.Fatal("a failed listing read the audiences")
	}

	kind := kindOf(t, catalogFor("http://unused"), "microsoft365").(Audienced)
	for doc, want := range map[access.DocumentRef]string{
		{Stream: "teams", ExternalID: m365General + "|2026-11-18"}: m365General,
		{Stream: "teams", ExternalID: m365General}:                 "",
		{Stream: "teams", ExternalID: "|2026-11-18"}:               "",
		{Stream: "files", ExternalID: "b!sales:i-docx"}:            "b!sales:i-docx",
	} {
		if got, ok := kind.ItemOfDocument(doc); got != want || ok != (want != "") {
			t.Errorf("item of %v = %q, %v", doc, got, ok)
		}
	}
	for table, want := range map[string]access.RowMatch{"teams": access.RowsByItem, "channels": access.RowsByItem, "team_members": access.RowsByItem,
		"channel_members": access.RowsByItem, "messages": access.RowsByItemPrefix, "channel_days": access.RowsByItemPrefix} {
		if kind.TableRows(table).Match() != want {
			t.Errorf("rows of %s", table)
		}
	}
}

// A day renders a deleted message's replies under it, names an app or
// Teams when no user sent a message, and has no row or document once
// nothing in it shows.
func TestMicrosoft365TeamsDay(t *testing.T) {
	sent := func(at string) time.Time {
		v, _ := time.Parse(time.RFC3339, at)
		return v
	}
	deleted := m365Message{ID: "1", MessageType: "message", Created: "2026-11-18T09:00:00Z", Deleted: "2026-11-18T09:05:00Z"}
	reply := m365Message{ID: "2", MessageType: "message", Created: "2026-11-18T09:10:00Z", Body: m365Body{"text", "Still here."}}
	reply.From = &struct {
		User        *m365Sender `json:"user"`
		Application *m365Sender `json:"application"`
	}{Application: &m365Sender{ID: "app", DisplayName: "Release bot"}}
	nobody := m365Message{ID: "3", Created: "2026-11-18T10:00:00Z", Body: m365Body{"text", "Line one\n\nLine two"}}
	d := &m365TeamsDay{channel: m365Channel{ID: m365General, DisplayName: "General", team: m365Team{ID: "t-sales"}}, day: "2026-11-18",
		threads: []m365Thread{
			{root: nobody, at: sent(nobody.Created), last: sent(nobody.Created)},
			{root: deleted, replies: []m365Message{reply}, at: sent(deleted.Created), last: sent(reply.Created)},
		}}
	text, ok := d.document()
	want := "# t-sales › #General, 2026-11-18\n\nTeam: t-sales\nChannel: #General (standard)\n\n" +
		"*A deleted message*\n  - **Release bot** 09:10: Still here.\n\n" +
		"**Microsoft Teams** 10:00: Line one\n\nLine two\n"
	if !ok || string(text) != want {
		t.Fatalf("document = %q", text)
	}
	rows := d.messageRows()
	if len(rows) != 2 || rows[0]["from_user_id"] != nil || rows[0]["from_name"] != "Release bot" || rows[0]["parent_id"] != m365General+"|1" {
		t.Fatalf("rows = %v", rows)
	}
	d.threads = d.threads[1:1]
	if _, ok := d.document(); ok || d.row() != nil {
		t.Fatal("an empty day has a document or a row")
	}
	w := &googleChanges{}
	if err := (m365Upserts{w: w, table: "channel_days"}).WriteJSON([]byte(`{"channel_day_id":"x"}`)); err != nil || w.log[0] != "upsert channel_days x" {
		t.Fatalf("log = %v, %v", w.log, err)
	}
}
