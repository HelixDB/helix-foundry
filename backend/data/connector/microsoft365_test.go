package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/workspace/access"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"golang.org/x/text/encoding/unicode"
)

const (
	m365TestSecret = "abC8Q~0123456789abcdefghijklmnopqrstuv"
	m365TestSite   = "contoso.sharepoint.com,11111111-1111-1111-1111-111111111111,22222222-2222-2222-2222-222222222222"
)

var m365TestSettings = json.RawMessage(`{"tenant_id":"contoso.onmicrosoft.com","client_id":"00000000-0000-0000-0000-000000000001","sites":[],"one_drive":false}`)

func m365Source(oneDrive bool) Source {
	settings := m365TestSettings
	if oneDrive {
		settings = json.RawMessage(strings.Replace(string(settings), `"one_drive":false`, `"one_drive":true`, 1))
	}
	return Source{Secret: m365TestSecret, Settings: settings}
}

// m365Reply is one answer of the fake: a status, a body and headers.
type m365Reply struct {
	status int
	body   string
	header map[string]string
}

func m365OK(body string) func(*http.Request) m365Reply {
	return func(*http.Request) m365Reply { return m365Reply{status: http.StatusOK, body: body} }
}

func m365Fail(status int, code string) func(*http.Request) m365Reply {
	return func(*http.Request) m365Reply {
		return m365Reply{status: status, body: fmt.Sprintf(`{"error":{"code":%q,"message":"%s refused"}}`, code, code)}
	}
}

// m365Page is a page of items, with a next link when next isn't empty and a
// delta link when delta isn't.
func m365Page(base string, items []string, next, delta string) string {
	page := map[string]any{"value": json.RawMessage("[" + strings.Join(items, ",") + "]")}
	if next != "" {
		page["@odata.nextLink"] = base + next
	}
	if delta != "" {
		page["@odata.deltaLink"] = base + delta
	}
	b, _ := json.Marshal(page)
	return string(b)
}

// m365Fake plays Entra and Graph for a test: its token endpoint takes the
// test's client secret and answers numbered tokens (or token, when set);
// Graph's routes answer by path, every request carrying a token it gave,
// and $batch answers each request by its route. Downloads, at /download/,
// carry no token.
type m365Fake struct {
	t      *testing.T
	token  func(r *http.Request) m365Reply
	routes map[string]func(r *http.Request) m365Reply

	mu     sync.Mutex
	tokens int
	asked  []string
	url    string
	// batches counts the JSON batches posted.
	batches int
}

func (f *m365Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var reply m365Reply
	switch {
	case strings.HasPrefix(r.URL.Path, "/login/"):
		reply = f.exchange(r)
	case strings.HasPrefix(r.URL.Path, "/download/"):
		reply = f.route(r, r.URL.Path)
	case r.URL.Path == "/v1.0/$batch":
		reply = f.batch(r)
	case strings.HasPrefix(r.URL.Path, "/v1.0/"):
		if got := r.Header.Get("Authorization"); !strings.HasPrefix(got, "Bearer tok-") {
			f.t.Errorf("%s: Authorization = %q", r.URL, got)
		}
		reply = f.route(r, strings.TrimPrefix(r.URL.Path, "/v1.0"))
	default:
		f.t.Errorf("unexpected request %s", r.URL)
		reply = m365Reply{status: http.StatusNotFound}
	}
	if reply.status == 0 {
		conn, _, _ := w.(http.Hijacker).Hijack()
		_ = conn.Close()
		return
	}
	w.Header().Set("Content-Type", "application/json")
	for k, v := range reply.header {
		w.Header().Set(k, v)
	}
	w.WriteHeader(reply.status)
	_, _ = w.Write([]byte(reply.body))
}

func (f *m365Fake) route(r *http.Request, path string) m365Reply {
	f.mu.Lock()
	f.asked = append(f.asked, path+"?"+r.URL.RawQuery)
	handler, ok := f.routes[path]
	f.mu.Unlock()
	if !ok {
		f.t.Errorf("unexpected request %s", r.URL)
		return m365Reply{status: http.StatusNotFound, body: `{"error":{"code":"itemNotFound"}}`}
	}
	return handler(r)
}

func (f *m365Fake) exchange(r *http.Request) m365Reply {
	if err := r.ParseForm(); err != nil || r.PostForm.Get("grant_type") != "client_credentials" ||
		r.PostForm.Get("scope") != m365Scope || r.PostForm.Get("client_id") != "00000000-0000-0000-0000-000000000001" ||
		r.URL.Path != "/login/contoso.onmicrosoft.com/oauth2/v2.0/token" {
		f.t.Errorf("token request %s = %v, %v", r.URL.Path, r.PostForm, err)
	}
	if f.token != nil {
		return f.token(r)
	}
	if r.PostForm.Get("client_secret") != m365TestSecret {
		return m365Reply{status: http.StatusUnauthorized, body: `{"error":"invalid_client","error_description":"AADSTS7000215: Invalid client secret provided."}`}
	}
	f.mu.Lock()
	f.tokens++
	n := f.tokens
	f.mu.Unlock()
	return m365Reply{status: http.StatusOK, body: fmt.Sprintf(`{"access_token":"tok-%d","token_type":"Bearer","expires_in":3599}`, n)}
}

func (f *m365Fake) batch(r *http.Request) m365Reply {
	f.mu.Lock()
	f.batches++
	f.mu.Unlock()
	var in struct {
		Requests []struct{ ID, Method, URL string }
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || len(in.Requests) == 0 || len(in.Requests) > m365BatchSize {
		f.t.Errorf("batch = %+v, %v", in, err)
	}
	var out []map[string]any
	for _, req := range in.Requests {
		if req.Method != http.MethodGet {
			f.t.Errorf("batch request %+v", req)
		}
		sub := httptest.NewRequest(http.MethodGet, "/v1.0"+req.URL, nil)
		reply := f.route(sub, sub.URL.Path[len("/v1.0"):])
		body := json.RawMessage(reply.body)
		if !json.Valid(body) {
			body = json.RawMessage(`null`)
		}
		out = append(out, map[string]any{"id": req.ID, "status": reply.status, "headers": reply.header, "body": body})
	}
	b, _ := json.Marshal(map[string]any{"responses": out})
	return m365Reply{status: http.StatusOK, body: string(b)}
}

func (f *m365Fake) requested(prefix string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, a := range f.asked {
		if strings.HasPrefix(a, prefix) {
			out = append(out, a)
		}
	}
	return out
}

// m365At serves f and returns the kind reading from it, unpaced, without backoff.
func m365At(t *testing.T, f *m365Fake) *m365Kind {
	t.Helper()
	saved := m365Interval
	m365Interval = 0
	t.Cleanup(func() { m365Interval = saved })
	noBackoff(t)
	f.t = t
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	f.url = server.URL
	return kindOf(t, NewCatalog(Endpoints{MicrosoftGraph: server.URL + "/v1.0", MicrosoftLogin: server.URL + "/login"},
		Guard{AllowPrivate: true}, S3Options{}, EventsOptions{}), "microsoft365").(*m365Kind)
}

// m365Tenant is the routes of a small tenant: Ada, Grace (no mail), a guest
// and a disabled user; the Sales group of Ada and Grace; the Sales site
// (and a personal site getAllSites lists), whose Documents library belongs
// to the group and holds Contracts/Acme MSA.docx, notes.md, a PDF over the
// cap and a photo over two delta pages; its Customers list (beside its
// library, a hidden and a system list); and Ada's OneDrive with plan.txt.
func m365Tenant(f *m365Fake) {
	f.routes = map[string]func(*http.Request) m365Reply{
		"/users": func(r *http.Request) m365Reply {
			return m365Reply{status: 200, body: m365Page(f.url+"/v1.0", []string{
				`{"id":"u1","displayName":"Ada Lovelace","mail":"Ada@Contoso.com","userPrincipalName":"ada@contoso.com","accountEnabled":true,"userType":"Member","createdDateTime":"2024-01-01T00:00:00Z"}`,
				`{"id":"u2","displayName":"Grace Hopper","userPrincipalName":"grace@contoso.com","accountEnabled":true,"userType":"Member"}`,
			}, "/users?page=2", "")}
		},
		"/groups": m365OK(`{"value":[{"id":"g1","displayName":"Sales","mail":"sales@contoso.com","mailEnabled":true,"securityEnabled":false,"groupTypes":["Unified"],"visibility":"Private","createdDateTime":"2024-01-02T00:00:00Z"}]}`),
		"/groups/g1/members": m365OK(`{"value":[{"@odata.type":"#microsoft.graph.user","id":"u1","displayName":"Ada Lovelace","mail":"ada@contoso.com"},` +
			`{"@odata.type":"#microsoft.graph.group","id":"g2","displayName":"Nested"}]}`),
		"/sites/getAllSites": m365OK(`{"value":[{"id":"` + m365TestSite + `","name":"sales","displayName":"Sales","webUrl":"https://contoso.sharepoint.com/sites/sales","createdDateTime":"2024-01-03T00:00:00Z"},` +
			`{"id":"contoso-my.sharepoint.com,3,4","displayName":"Ada","webUrl":"https://contoso-my.sharepoint.com/personal/ada","isPersonalSite":true}]}`),
		"/sites/" + m365TestSite + "/drives": m365OK(`{"value":[{"id":"b!sales","name":"Documents","driveType":"documentLibrary","webUrl":"https://contoso.sharepoint.com/sites/sales/Shared%20Documents","owner":{"group":{"id":"g1","displayName":"Sales Owners"}}}]}`),
		"/drives/b!sales/root/delta": func(r *http.Request) m365Reply {
			if r.URL.Query().Get("token") == "latest" {
				return m365Reply{status: 200, body: m365Page(f.url+"/v1.0", nil, "", "/drives/b!sales/root/delta?token=d1")}
			}
			if r.URL.Query().Get("page") == "2" {
				return m365Reply{status: 200, body: m365Page(f.url+"/v1.0", []string{
					m365TestFile("i-md", "notes.md", "root", 11, "2026-11-02T00:00:00Z"),
					m365TestFile("i-pdf", "scan.pdf", "root", 4<<20, "2026-11-04T00:00:00Z"),
					m365TestFile("i-png", "photo.png", "f1", 10, "2026-11-05T00:00:00Z"),
				}, "", "/drives/b!sales/root/delta?token=d1")}
			}
			return m365Reply{status: 200, body: m365Page(f.url+"/v1.0", []string{
				`{"id":"root","name":"root","root":{},"folder":{"childCount":3}}`,
				`{"id":"f1","name":"Contracts","folder":{"childCount":2},"parentReference":{"id":"root"},"eTag":"\"{F1},1\""}`,
				m365TestFile("i-docx", "Acme MSA.docx", "f1", 2048, "2026-11-03T00:00:00Z"),
			}, "/drives/b!sales/root/delta?page=2", "")}
		},
		"/drives/b!sales/items/i-docx/content": func(r *http.Request) m365Reply {
			if r.URL.Query().Get("format") != "pdf" {
				f.t.Errorf("docx content asked as %q", r.URL.RawQuery)
			}
			return m365Reply{status: http.StatusFound, header: map[string]string{"Location": f.url + "/download/docx.pdf"}}
		},
		"/download/docx.pdf":                 m365OK("%PDF-1.7 the MSA"),
		"/drives/b!sales/items/i-md/content": m365OK("\uFEFF# Notes\r\nTwo years.\r\n"),
		"/sites/" + m365TestSite + "/lists": m365OK(`{"value":[` +
			`{"id":"l1","name":"Customers","displayName":"Customers","list":{"template":"genericList","hidden":false}},` +
			`{"id":"l2","name":"Shared Documents","displayName":"Documents","list":{"template":"documentLibrary"}},` +
			`{"id":"l3","name":"Hidden","displayName":"Hidden","list":{"template":"genericList","hidden":true}},` +
			`{"id":"l4","name":"Style","displayName":"Style Library","list":{"template":"genericList"},"system":{}}]}`),
		"/sites/" + m365TestSite + "/lists/l1/columns": m365OK(`{"value":[` +
			`{"name":"Title","text":{}},{"name":"Region","choice":{"choices":["EMEA","US"]}},{"name":"AnnualRevenue","currency":{}},` +
			`{"name":"_x0032_026_x0020_Budget","number":{}},{"name":"_x65e5__x4ed8_","dateTime":{}},{"name":"_Contact","personOrGroup":{}},` +
			`{"name":"Active","boolean":{}},{"name":"AccountOwner","personOrGroup":{}},{"name":"Secret","hidden":true,"text":{}},` +
			`{"name":"_ModerationStatus","text":{}},{"name":"ID","number":{}},{"name":"Created","dateTime":{}},{"name":"web_url","text":{}}]}`),
		"/sites/" + m365TestSite + "/lists/l1/items": m365OK(`{"value":[{"id":"1","webUrl":"https://contoso.sharepoint.com/sites/sales/Lists/Customers/1_.000",` +
			`"createdDateTime":"2026-10-01T00:00:00Z","lastModifiedDateTime":"2026-10-02T00:00:00Z","createdBy":{"user":{"email":"Ada@contoso.com"}},` +
			`"fields":{"Title":"Acme","Region":"EMEA","AnnualRevenue":1200000,"Active":true,"AccountOwnerLookupId":"7","Secret":"x","web_url":"mine",` +
			`"_x0032_026_x0020_Budget":7,"OData__x65e5__x4ed8_":"2026-11-03T00:00:00Z","OData__ContactLookupId":"8","_ModerationStatus":"0"}}]}`),
		"/users/u1/drive": m365OK(`{"id":"b!ada","name":"OneDrive","driveType":"business","owner":{"user":{"id":"u1","email":"ada@contoso.com"}}}`),
		"/users/u2/drive": m365Fail(http.StatusNotFound, "ResourceNotFound"),
		"/drives/b!ada/root/delta": func(r *http.Request) m365Reply {
			if r.URL.Query().Get("token") == "latest" {
				return m365Reply{status: 200, body: m365Page(f.url+"/v1.0", nil, "", "/drives/b!ada/root/delta?token=a1")}
			}
			return m365Reply{status: 200, body: m365Page(f.url+"/v1.0", []string{
				`{"id":"aroot","root":{},"folder":{}}`,
				m365TestFile("i-plan", "plan.txt", "aroot", 5, "2026-11-06T00:00:00Z"),
			}, "", "/drives/b!ada/root/delta?token=a1")}
		},
		"/drives/b!ada/items/i-plan/content": m365OK("Ship"),
	}
	// The second page of users: a guest, and a disabled account.
	users := f.routes["/users"]
	f.routes["/users"] = func(r *http.Request) m365Reply {
		if r.URL.Query().Get("page") == "2" {
			return m365OK(`{"value":[{"id":"u3","displayName":"Bob","mail":"bob@partner.com","userPrincipalName":"bob_partner.com#EXT#@contoso.onmicrosoft.com","accountEnabled":true,"userType":"Guest"},` +
				`{"id":"u4","displayName":"Old","mail":"old@contoso.com","accountEnabled":false,"userType":"Member"}]}`)(r)
		}
		return users(r)
	}
}

// m365TestFile is a drive item that is a file of name under parent.
func m365TestFile(id, name, parent string, size int, modified string) string {
	return fmt.Sprintf(`{"id":%q,"name":%q,"size":%d,"eTag":"\"{%s},2\"","webUrl":"https://contoso.sharepoint.com/f/%s","file":{"mimeType":"application/octet-stream"},`+
		`"parentReference":{"id":%q,"driveId":"b!x"},"createdDateTime":"2026-10-01T00:00:00Z","lastModifiedDateTime":%q,`+
		`"createdBy":{"user":{"email":"ada@contoso.com","displayName":"Ada Lovelace"}},"lastModifiedBy":{"user":{"email":"Grace@contoso.com","displayName":"Grace Hopper"}}}`,
		id, name, size, id, id, parent, modified)
}

// A list column SharePoint had to encode at its start is named as people
// wrote it; one cut off at SharePoint's 32 characters loses the cut one.
func TestMicrosoft365Column(t *testing.T) {
	for name, want := range map[string]string{
		"_x0031_st":                        "1st",
		"_x0025__x0020_complete":           "complete",
		"_x00c4_nderung":                   "änderung",
		"_x0421__x0443__x043c__x043c__x04": "сумм_x04",
		"_xd83d__xde00_Mood":               "mood",
		"_xd83d_Mood":                      "mood",
		"_Contact":                         "contact",
		"_x_":                              "x",
		"_x0024_":                          "",
	} {
		if got := m365Column(name); got != want {
			t.Errorf("m365Column(%q) = %q, want %q", name, got, want)
		}
	}
}

func m365Refusal(err error) string {
	var r *RefusedError
	if errors.As(err, &r) {
		return r.Message
	}
	return ""
}

func TestMicrosoft365Prepare(t *testing.T) {
	k := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}), "microsoft365")
	prepare := func(settings string) (string, error) {
		out, err := k.Prepare(Source{Secret: " " + m365TestSecret + "\n", Settings: json.RawMessage(settings)})
		return string(out), err
	}
	got, err := prepare(`{"tenant_id":" 72F988BF-86F1-41AF-91AB-2D7CD011DB47 ","client_id":"00000000-0000-0000-0000-00000000000A",` +
		`"sites":["https://Contoso.SharePoint.com/sites/Sales/","https://contoso.sharepoint.com/sites/sales","https://contoso.sharepoint.com",` +
		`"CONTOSO.sharepoint.com,11111111-1111-1111-1111-111111111111,22222222-2222-2222-2222-222222222222"],"one_drive":true}`)
	want := `{"tenant_id":"72f988bf-86f1-41af-91ab-2d7cd011db47","client_id":"00000000-0000-0000-0000-00000000000a","sites":` +
		`["https://contoso.sharepoint.com/sites/sales","https://contoso.sharepoint.com","` + m365TestSite + `"],"one_drive":true}`
	if err != nil || got != want {
		t.Fatalf("prepare = %s, %v", got, err)
	}
	if got, err := prepare(`{"tenant_id":"contoso.onmicrosoft.com","client_id":"00000000-0000-0000-0000-000000000001"}`); err != nil ||
		got != `{"tenant_id":"contoso.onmicrosoft.com","client_id":"00000000-0000-0000-0000-000000000001","sites":[],"one_drive":false}` {
		t.Fatalf("prepare without sites = %s, %v", got, err)
	}
	ok := `"tenant_id":"contoso.onmicrosoft.com","client_id":"00000000-0000-0000-0000-000000000001"`
	tooMany := make([]string, m365MaxNamedSites+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf(`"https://contoso.sharepoint.com/sites/s%d"`, i)
	}
	for name, settings := range map[string]string{
		"an unknown field":  `{` + ok + `,"subject":"ada"}`,
		"no tenant":         `{"client_id":"00000000-0000-0000-0000-000000000001"}`,
		"a bad tenant":      `{"tenant_id":"contoso","client_id":"00000000-0000-0000-0000-000000000001"}`,
		"a bad client":      `{"tenant_id":"contoso.onmicrosoft.com","client_id":"my-app"}`,
		"an http site":      `{` + ok + `,"sites":["http://contoso.sharepoint.com/sites/a"]}`,
		"a site query":      `{` + ok + `,"sites":["https://contoso.sharepoint.com/sites/a?x=1"]}`,
		"another host":      `{` + ok + `,"sites":["https://contoso.example.com/sites/a"]}`,
		"a OneDrive site":   `{` + ok + `,"sites":["https://contoso-my.sharepoint.com/personal/ada"]}`,
		"a port":            `{` + ok + `,"sites":["https://contoso.sharepoint.com:8443/sites/a"]}`,
		"a colon in a path": `{` + ok + `,"sites":["https://contoso.sharepoint.com/sites/a:b"]}`,
		"a word":            `{` + ok + `,"sites":["sales"]}`,
		"too many sites":    `{` + ok + `,"sites":[` + strings.Join(tooMany, ",") + `]}`,
		"not an object":     `[]`,
	} {
		if _, err := prepare(settings); err == nil {
			t.Errorf("%s: Prepare took %s", name, settings)
		}
	}
	for _, secret := range []string{"", "short", strings.Repeat("a", 257), "abC8Q~0123456789 abcdefgh", "abC8Q~0123456789abcdé"} {
		if _, err := k.Prepare(Source{Secret: secret, Settings: json.RawMessage(`{` + ok + `}`)}); err == nil {
			t.Errorf("Prepare took the secret %q", secret)
		}
	}
	if hint := k.Hint(m365TestSecret); hint != "abC…" || k.Hint("short") != "…" || k.DisplayName() != "Microsoft 365" {
		t.Fatalf("hint = %q", hint)
	}
	target, err := k.(Targeted).Target(json.RawMessage(`{` + ok + `}`))
	if err != nil || target != "contoso.onmicrosoft.com/00000000-0000-0000-0000-000000000001" {
		t.Fatalf("target = %q, %v", target, err)
	}
	if _, err := k.(Targeted).Target(json.RawMessage(`[]`)); err == nil {
		t.Fatal("Target read malformed settings")
	}
	streams := func(oneDrive bool) []string {
		var names []string
		for _, s := range k.(DocumentKind).Streams(m365Source(oneDrive)) {
			names = append(names, s.Name)
		}
		return names
	}
	if got := streams(false); !slices.Equal(got, []string{"files", "files_text"}) {
		t.Fatalf("streams = %v", got)
	}
	if got := streams(true); !slices.Equal(got, []string{"files", "files_text", "onedrive", "onedrive_text"}) {
		t.Fatalf("streams with OneDrive = %v", got)
	}
	if m365SitePath(m365TestSite) != "/sites/"+m365TestSite || m365SitePath("https://contoso.sharepoint.com") != "/sites/contoso.sharepoint.com" ||
		m365SitePath("https://contoso.sharepoint.com/sites/sales") != "/sites/contoso.sharepoint.com:/sites/sales" {
		t.Fatal("site paths")
	}
}

func TestMicrosoft365Discover(t *testing.T) {
	t.Run("lists every table the app may read", func(t *testing.T) {
		f := &m365Fake{}
		k := m365At(t, f)
		m365Tenant(f)
		d, err := k.Discover(context.Background(), m365Source(true))
		if err != nil {
			t.Fatal(err)
		}
		names := tableNames(d)
		list := names[len(names)-1]
		if !slices.Equal(names[:6], []string{"sites", "drives", "files", "users", "groups", "group_members"}) ||
			!strings.HasPrefix(list, "list_customers__") || len(names) != 7 || len(d.Unavailable) != 0 {
			t.Fatalf("tables = %v, unavailable = %v", names, d.Unavailable)
		}
		byName := map[string]Table{}
		for _, t := range d.Tables {
			byName[t.Name] = t
		}
		if !slices.Equal(byName["group_members"].PrimaryKey, []string{"group_id", "member_id"}) || len(byName["files"].ForeignKeys) != 2 {
			t.Fatalf("tables = %+v", d.Tables)
		}
		var columns []string
		for _, c := range byName[list].Columns {
			columns = append(columns, c.Name+":"+c.Type)
		}
		want := []string{"item_id:string", "site_id:string", "list_id:string", "web_url:string", "created_at:string", "created_by_email:string",
			"modified_at:string", "modified_by_email:string", "title:string", "region:", "annual_revenue:number", "active:boolean",
			"account_owner:"}
		// Those whose names start with an underscore come last, readable.
		underscored := []string{"2026_budget:number", "日付:string", "contact:"}
		if !slices.Equal(columns[:len(want)], want) || !strings.HasPrefix(columns[len(want)], "web_url__") || !slices.Equal(columns[len(want)+1:], underscored) ||
			!byName[list].Dense || !slices.Equal(byName[list].PrimaryKey, []string{"item_id"}) {
			t.Fatalf("list columns = %v", columns)
		}
		// The list's name doesn't move as other lists come and go.
		if again, _ := k.Discover(context.Background(), m365Source(true)); tableNames(again)[6] != list {
			t.Fatalf("the list's table moved: %v", tableNames(again))
		}
	})
	t.Run("a permission the app lacks makes its tables unavailable", func(t *testing.T) {
		f := &m365Fake{}
		k := m365At(t, f)
		m365Tenant(f)
		f.routes["/users"] = m365Fail(http.StatusForbidden, "Authorization_RequestDenied")
		f.routes["/groups"] = m365Fail(http.StatusForbidden, "Authorization_RequestDenied")
		d, err := k.Discover(context.Background(), m365Source(false))
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, u := range d.Unavailable {
			got[u.Name] = u.Reason
		}
		if len(got) != 3 || got["users"] != "needs User.Read.All" || got["groups"] != "needs GroupMember.Read.All" ||
			got["group_members"] != "needs GroupMember.Read.All" || len(d.Tables) != 4 {
			t.Fatalf("tables = %v, unavailable = %v", tableNames(d), got)
		}
		// Every site refused: an app granted Sites.Selected names its sites.
		f.routes["/sites/getAllSites"] = m365Fail(http.StatusForbidden, "accessDenied")
		_, err = k.Discover(context.Background(), m365Source(false))
		if !strings.Contains(m365Refusal(err), "grant it Sites.Read.All, User.Read.All and GroupMember.Read.All") {
			t.Fatalf("err = %v", err)
		}
		f.routes["/groups"] = m365OK(`{"value":[]}`)
		d, err = k.Discover(context.Background(), m365Source(false))
		if err != nil || !slices.Equal(tableNames(d), []string{"groups", "group_members"}) || len(d.Unavailable) != 4 ||
			!strings.Contains(d.Unavailable[0].Reason, "with Sites.Selected, name the sites it was granted") {
			t.Fatalf("tables = %v, unavailable = %v, %v", tableNames(d), d.Unavailable, err)
		}
	})
	t.Run("OneDrive needs the users and their files", func(t *testing.T) {
		f := &m365Fake{}
		k := m365At(t, f)
		m365Tenant(f)
		f.routes["/users/u1/drive"] = m365Fail(http.StatusForbidden, "accessDenied")
		_, err := k.Discover(context.Background(), m365Source(true))
		if !strings.Contains(m365Refusal(err), "reading OneDrive needs the Files.Read.All application permission") {
			t.Fatalf("err = %v", err)
		}
		// A first user without a OneDrive proves nothing.
		f.routes["/users/u1/drive"] = m365Fail(http.StatusNotFound, "ResourceNotFound")
		if _, err := k.Discover(context.Background(), m365Source(true)); err != nil {
			t.Fatal(err)
		}
		f.routes["/users"] = m365Fail(http.StatusForbidden, "Authorization_RequestDenied")
		_, err = k.Discover(context.Background(), m365Source(true))
		if !strings.Contains(m365Refusal(err), "needs the User.Read.All application permission") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("named sites", func(t *testing.T) {
		f := &m365Fake{}
		k := m365At(t, f)
		m365Tenant(f)
		site := m365OK(`{"id":"` + m365TestSite + `","displayName":"Sales"}`)
		f.routes["/sites/contoso.sharepoint.com:/sites/sales"] = site
		f.routes["/sites/"+m365TestSite] = site
		src := m365Source(false)
		src.Settings = json.RawMessage(`{"tenant_id":"contoso.onmicrosoft.com","client_id":"00000000-0000-0000-0000-000000000001",` +
			`"sites":["https://contoso.sharepoint.com/sites/sales","` + m365TestSite + `"]}`)
		d, err := k.Discover(context.Background(), src)
		if err != nil || len(d.Tables) != 7 || len(f.requested("/sites/getAllSites")) != 0 || len(f.requested("/sites/"+m365TestSite+"/lists?")) != 1 {
			t.Fatalf("tables = %v, %v, asked %v", tableNames(d), err, f.requested("/sites"))
		}
		f.routes["/sites/contoso.sharepoint.com:/sites/sales"] = m365Fail(http.StatusNotFound, "itemNotFound")
		_, err = k.Discover(context.Background(), src)
		if !strings.Contains(m365Refusal(err), "the app can't read site https://contoso.sharepoint.com/sites/sales") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("an empty tenant", func(t *testing.T) {
		f := &m365Fake{routes: map[string]func(*http.Request) m365Reply{
			"/users": m365OK(`{"value":[]}`), "/groups": m365OK(`{"value":[]}`), "/sites/getAllSites": m365OK(`{"value":[]}`),
		}}
		k := m365At(t, f)
		d, err := k.Discover(context.Background(), m365Source(true))
		if err != nil || len(d.Tables) != 6 {
			t.Fatalf("tables = %v, %v", tableNames(d), err)
		}
	})
	t.Run("past the lists one connection reads", func(t *testing.T) {
		f := &m365Fake{}
		k := m365At(t, f)
		m365Tenant(f)
		var lists []string
		for i := range m365MaxLists + 2 {
			lists = append(lists, fmt.Sprintf(`{"id":"x%d","displayName":"List %03d","list":{"template":"genericList"}}`, i, i))
			f.routes[fmt.Sprintf("/sites/%s/lists/x%d/columns", m365TestSite, i)] = m365OK(`{"value":[]}`)
		}
		f.routes["/sites/"+m365TestSite+"/lists"] = m365OK(`{"value":[` + strings.Join(lists, ",") + `]}`)
		d, err := k.Discover(context.Background(), m365Source(false))
		if err != nil || len(d.Tables) != 6+m365MaxLists || len(d.Unavailable) != 2 ||
			!strings.HasPrefix(d.Unavailable[1].Name, "list_list_201__") || !strings.Contains(d.Unavailable[0].Reason, "past the 200 lists") {
			t.Fatalf("tables = %d, unavailable = %v, %v", len(d.Tables), d.Unavailable, err)
		}
	})
	t.Run("more sites than a connection reads unnamed", func(t *testing.T) {
		f := &m365Fake{}
		k := m365At(t, f)
		m365Tenant(f)
		sites := make([]string, m365MaxSites+1)
		for i := range sites {
			sites[i] = fmt.Sprintf(`{"id":"contoso.sharepoint.com,%d,1"}`, i)
		}
		f.routes["/sites/getAllSites"] = m365OK(`{"value":[` + strings.Join(sites, ",") + `]}`)
		d, err := k.Discover(context.Background(), m365Source(false))
		if err != nil || len(d.Unavailable) != 3 || !strings.Contains(d.Unavailable[0].Reason, "more than 2000 sites") {
			t.Fatalf("unavailable = %v, %v", d.Unavailable, err)
		}
	})
}

func TestMicrosoft365Tokens(t *testing.T) {
	for _, c := range []struct {
		name, body, want string
		auth             bool
	}{
		{"a wrong secret", `{"error":"invalid_client","error_description":"AADSTS7000215: Invalid client secret provided."}`, "paste the secret's value, not its ID", true},
		{"an expired secret", `{"error":"invalid_client","error_description":"AADSTS7000222: The provided client secret keys are expired."}`, "this client secret has expired", true},
		{"another invalid client", `{"error":"invalid_client","error_description":"AADSTS7000000: no"}`, "Microsoft rejected this client secret", true},
		{"an unknown tenant", `{"error":"invalid_request","error_description":"AADSTS90002: Tenant 'x' not found."}`, "Microsoft has no tenant contoso.onmicrosoft.com", false},
		{"an unknown app", `{"error":"unauthorized_client","error_description":"AADSTS700016: Application not found."}`, "has no app with client ID", false},
		{"another refusal", `{"error":"invalid_scope","error_description":"AADSTS70011: bad scope"}`, "Microsoft refused the app a token (AADSTS70011)", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := &m365Fake{token: func(*http.Request) m365Reply { return m365Reply{status: http.StatusBadRequest, body: c.body} }}
			k := m365At(t, f)
			_, err := k.Discover(context.Background(), m365Source(false))
			var auth *AuthError
			if !strings.Contains(m365Refusal(err), c.want) || errors.As(err, &auth) != c.auth {
				t.Fatalf("err = %v", err)
			}
		})
	}
	t.Run("the exchange is retried, then the token reused until near its expiry", func(t *testing.T) {
		f := &m365Fake{}
		k := m365At(t, f)
		m365Tenant(f)
		calls := 0
		f.token = func(r *http.Request) m365Reply {
			if calls++; calls == 1 {
				return m365Reply{status: http.StatusServiceUnavailable}
			}
			return m365Reply{status: 200, body: `{"access_token":"tok-1","token_type":"Bearer","expires_in":3599}`}
		}
		if _, err := k.Discover(context.Background(), m365Source(false)); err != nil || calls != 2 {
			t.Fatalf("calls = %d, %v", calls, err)
		}
		f.token = func(*http.Request) m365Reply { return m365Reply{status: http.StatusServiceUnavailable} }
		if _, err := k.Discover(context.Background(), m365Source(false)); !strings.Contains(m365Refusal(err), "could not reach Microsoft's sign-in service") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a token Graph refuses is taken again once", func(t *testing.T) {
		f := &m365Fake{}
		k := m365At(t, f)
		m365Tenant(f)
		groups := f.routes["/groups"]
		refusedOnce := false
		f.routes["/groups"] = func(r *http.Request) m365Reply {
			if !refusedOnce {
				refusedOnce = true
				return m365Reply{status: http.StatusUnauthorized, body: `{"error":{"code":"InvalidAuthenticationToken"}}`}
			}
			if r.Header.Get("Authorization") != "Bearer tok-2" {
				t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
			}
			return groups(r)
		}
		if _, err := k.Discover(context.Background(), m365Source(false)); err != nil || f.tokens != 2 {
			t.Fatalf("tokens = %d, %v", f.tokens, err)
		}
		f.routes["/groups"] = func(*http.Request) m365Reply { return m365Reply{status: http.StatusUnauthorized} }
		if _, err := k.Discover(context.Background(), m365Source(false)); !strings.Contains(m365Refusal(err), "refused the app's access token for the groups") {
			t.Fatalf("err = %v", err)
		}
	})
	// An app whose permissions were added but never consented to gets a
	// token without roles, which Graph refuses on every call.
	t.Run("a token without roles asks for admin consent", func(t *testing.T) {
		f := &m365Fake{}
		k := m365At(t, f)
		m365Tenant(f)
		noRoles := func(*http.Request) m365Reply {
			return m365Reply{status: http.StatusUnauthorized,
				body: `{"error":{"code":"InvalidAuthenticationToken","message":"Either scp or roles claim need to be present in the token."}}`}
		}
		for path := range f.routes {
			f.routes[path] = noRoles
		}
		_, err := k.Discover(context.Background(), m365Source(false))
		if msg := m365Refusal(err); !strings.Contains(msg, "no Microsoft Graph application permission with admin consent") ||
			!strings.Contains(msg, "Grant admin consent") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestMicrosoft365RateLimits(t *testing.T) {
	f := &m365Fake{}
	k := m365At(t, f)
	m365Tenant(f)
	var waits []string
	retryBackoff = func(_ int, retryAfter string) time.Duration {
		waits = append(waits, retryAfter)
		return 0
	}
	groups := f.routes["/groups"]
	throttled := 2
	f.routes["/groups"] = func(r *http.Request) m365Reply {
		if throttled > 0 {
			throttled--
			return m365Reply{status: http.StatusTooManyRequests, header: map[string]string{"Retry-After": "7"}, body: `{"error":{"code":"TooManyRequests"}}`}
		}
		return groups(r)
	}
	if _, err := k.Discover(context.Background(), m365Source(false)); err != nil || !slices.Equal(waits, []string{"7", "7"}) {
		t.Fatalf("waits = %v, %v", waits, err)
	}
	f.routes["/groups"] = func(*http.Request) m365Reply {
		return m365Reply{status: http.StatusTooManyRequests, header: map[string]string{"Retry-After": "120"}}
	}
	_, err := k.Discover(context.Background(), m365Source(false))
	if !strings.Contains(m365Refusal(err), "Microsoft Graph is throttling this app; try again after ") {
		t.Fatalf("err = %v", err)
	}
	f.routes["/groups"] = func(*http.Request) m365Reply { return m365Reply{status: http.StatusBadGateway} }
	if _, err := k.Discover(context.Background(), m365Source(false)); !errors.Is(err, errM365Unreachable) {
		t.Fatalf("err = %v", err)
	}
	f.routes["/groups"] = func(*http.Request) m365Reply { return m365Reply{} }
	if _, err := k.Discover(context.Background(), m365Source(false)); !errors.Is(err, errM365Unreachable) {
		t.Fatalf("no answer: err = %v", err)
	}
	f.routes["/groups"] = func(*http.Request) m365Reply {
		return m365Reply{status: http.StatusTeapot, body: `{"error":{"message":"short and stout"}}`}
	}
	if _, err := k.Discover(context.Background(), m365Source(false)); !strings.Contains(m365Refusal(err), "HTTP 418 for the groups: short and stout") {
		t.Fatalf("err = %v", err)
	}
}

// m365Sync reads tables (all when none named) in one pass.
func m365Sync(t *testing.T, k *m365Kind, src Source, docs DocumentWriter, names ...string) (map[string]*rowSink, error) {
	t.Helper()
	if len(names) == 0 {
		d, err := k.Discover(context.Background(), src)
		if err != nil {
			t.Fatal(err)
		}
		names = tableNames(d)
	}
	var tables []Table
	rows := map[string]RowWriter{}
	sinks := map[string]*rowSink{}
	for _, name := range names {
		tables = append(tables, Table{Name: name})
		sinks[name] = &rowSink{}
		rows[name] = sinks[name]
	}
	_, err := k.SyncPass(context.Background(), src, tables, rows, docs)
	return sinks, err
}

// A text file saved as UTF-16 reads as its words, under a version that reads
// it again.
func TestMicrosoft365UTF16Text(t *testing.T) {
	for _, order := range []unicode.Endianness{unicode.LittleEndian, unicode.BigEndian} {
		body, err := unicode.UTF16(order, unicode.UseBOM).NewEncoder().String("Ship Café\t계약\r\n€5\r\n")
		if err != nil {
			t.Fatal(err)
		}
		f := &m365Fake{}
		k := m365At(t, f)
		m365Tenant(f)
		f.routes["/drives/b!ada/items/i-plan/content"] = m365OK(body)
		docs := &googleDocs{}
		if _, err := m365Sync(t, k, m365Source(true), docs); err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(docs.puts, func(d Document) bool { return d.ExternalID == "b!ada:i-plan" })
		if i < 0 || !strings.HasSuffix(string(docs.puts[i].Text), " UTC\n\nShip Café\t계약\n€5\n") || !strings.HasPrefix(docs.puts[i].Version, "2|") {
			t.Fatalf("%v: documents = %q", order, docs.puts)
		}
	}
}

func TestMicrosoft365Sync(t *testing.T) {
	t.Run("reads every table and its documents", func(t *testing.T) {
		f := &m365Fake{}
		k := m365At(t, f)
		m365Tenant(f)
		docs := &googleDocs{}
		sinks, err := m365Sync(t, k, m365Source(true), docs)
		if err != nil {
			t.Fatal(err)
		}
		count := map[string]int{}
		for name, s := range sinks {
			count[strings.Split(name, "__")[0]] = len(s.rows)
		}
		if fmt.Sprint(count) != "map[drives:2 files:6 group_members:2 groups:1 list_customers:1 sites:1 users:4]" {
			t.Fatalf("rows = %v", count)
		}
		files := map[string]map[string]any{}
		for _, row := range sinks["files"].rows {
			files[row["file_id"].(string)] = row
		}
		docx, folder := files["b!sales:i-docx"], files["b!sales:f1"]
		if docx["path"] != "/Contracts/Acme MSA.docx" || docx["parent_id"] != "b!sales:f1" || docx["site_id"] != m365TestSite ||
			docx["modified_by_email"] != "grace@contoso.com" || docx["size"] != float64(2048) || docx["is_folder"] != false ||
			folder["is_folder"] != true || folder["path"] != "/Contracts" || files["b!ada:i-plan"]["site_id"] != nil ||
			files["b!sales:i-md"]["path"] != "/notes.md" {
			t.Fatalf("files = %v", files)
		}
		for _, row := range sinks["drives"].rows {
			if row["drive_id"] == "b!sales" && (row["owner_group_id"] != "g1" || row["site_id"] != m365TestSite) ||
				row["drive_id"] == "b!ada" && row["owner_email"] != "ada@contoso.com" {
				t.Fatalf("drives = %v", sinks["drives"].rows)
			}
		}
		var list map[string]any
		for name, s := range sinks {
			if strings.HasPrefix(name, "list_") {
				list = s.rows[0]
			}
		}
		if list["title"] != "Acme" || list["account_owner"] != "7" || list["annual_revenue"] != float64(1200000) ||
			list["created_by_email"] != "ada@contoso.com" || list["modified_by_email"] != nil || list["secret"] != nil || len(list) != 17 ||
			list["2026_budget"] != float64(7) || list["日付"] != "2026-11-03T00:00:00Z" || list["contact"] != "8" {
			t.Fatalf("list row = %v", list)
		}
		if u := sinks["users"].rows[0]; u["email"] != "ada@contoso.com" || sinks["users"].rows[1]["email"] != "grace@contoso.com" {
			t.Fatalf("users = %v", sinks["users"].rows)
		}
		if m := sinks["group_members"].rows; m[1]["member_type"] != "group" || m[0]["email"] != "ada@contoso.com" {
			t.Fatalf("members = %v", m)
		}
		// Newest first: plan.txt, the MSA as a PDF, notes.md; the PDF over
		// the cap and the photo are no documents.
		var offered []string
		for _, o := range docs.offers {
			offered = append(offered, strings.Join(strings.Fields(o)[:2], " "))
		}
		if !slices.Equal(offered, []string{"onedrive_text b!ada:i-plan", "files b!sales:i-docx", "files_text b!sales:i-md"}) {
			t.Fatalf("offers = %v", docs.offers)
		}
		byID := map[string]Document{}
		for _, d := range docs.puts {
			byID[d.ExternalID] = d
		}
		msa, notes := byID["b!sales:i-docx"], byID["b!sales:i-md"]
		if string(msa.Text) != "%PDF-1.7 the MSA" || msa.Title != "Acme MSA.docx" || msa.URL != "https://contoso.sharepoint.com/f/i-docx" ||
			!msa.At.Equal(time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)) || !strings.HasPrefix(msa.Version, `1|"{i-docx},2"|2026-11-03T00:00:00Z|`) {
			t.Fatalf("MSA = %+v", msa)
		}
		if string(notes.Text) != "# notes.md\n\nPath: /notes.md\nLast modified by: grace@contoso.com\nLast modified: 2026-11-02 00:00 UTC\n\n# Notes\nTwo years.\n" {
			t.Fatalf("notes = %q", notes.Text)
		}
		if len(f.requested("/users/u4/drive")) != 0 || len(f.requested("/users/u3/drive")) != 0 {
			t.Fatal("a disabled user's or a guest's OneDrive was read")
		}
		// An unchanged document is not fetched again.
		held := map[string]string{}
		for _, d := range docs.puts {
			held[map[bool]string{true: "files", false: "files_text"}[strings.HasSuffix(d.ExternalID, "docx")]+" "+d.ExternalID] = d.Version
		}
		docs = &googleDocs{held: held}
		before := len(f.requested("/drives/b!sales/items/"))
		if _, err := m365Sync(t, k, m365Source(false), docs, "files"); err != nil || len(f.requested("/drives/b!sales/items/")) != before {
			t.Fatalf("fetched again: %v", err)
		}
	})
	t.Run("an empty tenant", func(t *testing.T) {
		f := &m365Fake{routes: map[string]func(*http.Request) m365Reply{
			"/users": m365OK(`{"value":[]}`), "/groups": m365OK(`{"value":[]}`), "/sites/getAllSites": m365OK(`{"value":[]}`),
		}}
		k := m365At(t, f)
		sinks, err := m365Sync(t, k, m365Source(true), &googleDocs{})
		if err != nil || len(sinks) != 6 {
			t.Fatalf("sinks = %v, %v", sinks, err)
		}
		// Sync reads one table alone, its documents none.
		one := &rowSink{}
		if _, err := k.Sync(context.Background(), m365Source(false), Table{Name: "groups"}, one); err != nil || len(one.rows) != 0 {
			t.Fatalf("groups = %v, %v", one.rows, err)
		}
		if got := m365StreamsOf(m365Drive{ID: "b!x"}); !slices.Equal(got, []string{"onedrive", "onedrive_text"}) {
			t.Fatalf("streams = %v", got)
		}
		for name, s := range sinks {
			if len(s.rows) != 0 {
				t.Fatalf("%s = %v", name, s.rows)
			}
		}
	})
	t.Run("malformed answers fail the read", func(t *testing.T) {
		for name, reply := range map[string]string{
			"no value":       `{"items":[]}`,
			"not JSON":       `<html>`,
			"a null item":    `{"value":[null]}`,
			"an item no id":  `{"value":[{"name":"x"}]}`,
			"a foreign link": `{"value":[],"@odata.nextLink":"https://evil.example/v1.0/users"}`,
		} {
			f := &m365Fake{}
			k := m365At(t, f)
			m365Tenant(f)
			f.routes["/users"] = m365OK(reply)
			if _, err := m365Sync(t, k, m365Source(false), &googleDocs{}, "users"); err == nil {
				t.Errorf("%s: the read took %s", name, reply)
			}
		}
		f := &m365Fake{}
		k := m365At(t, f)
		m365Tenant(f)
		f.routes["/users"] = func(r *http.Request) m365Reply {
			if r.URL.Query().Get("x") == "1" {
				return m365Fail(http.StatusForbidden, "accessDenied")(r)
			}
			return m365Reply{status: 200, body: m365Page(f.url+"/v1.0", nil, "/users?x=1", "")}
		}
		if _, err := m365Sync(t, k, m365Source(false), &googleDocs{}, "users"); !strings.Contains(m365Refusal(err), "stopped listing the users part way through") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a list gone or renamed since the discovery", func(t *testing.T) {
		f := &m365Fake{}
		k := m365At(t, f)
		m365Tenant(f)
		_, err := m365Sync(t, k, m365Source(false), &googleDocs{}, "list_customers__00000000")
		if !strings.Contains(m365Refusal(err), "no longer exists, or was renamed") {
			t.Fatalf("err = %v", err)
		}
		d, _ := k.Discover(context.Background(), m365Source(false))
		f.routes["/sites/"+m365TestSite+"/lists/l1/items"] = m365Fail(http.StatusNotFound, "itemNotFound")
		if _, err := m365Sync(t, k, m365Source(false), &googleDocs{}, tableNames(d)[6]); !strings.Contains(m365Refusal(err), "no longer exists") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("documents Graph refuses or fails to give", func(t *testing.T) {
		f := &m365Fake{}
		k := m365At(t, f)
		m365Tenant(f)
		// Graph can't convert the MSA: it is dropped. The notes fail once, and are skipped.
		f.routes["/drives/b!sales/items/i-docx/content"] = m365Fail(http.StatusNotAcceptable, "notSupported")
		f.routes["/drives/b!sales/items/i-md/content"] = m365Fail(http.StatusServiceUnavailable, "serviceNotAvailable")
		skipped := testutil.ToFloat64(m365DocsSkipped)
		docs := &googleDocs{}
		if _, err := m365Sync(t, k, m365Source(false), docs, "files"); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(docs.drops, []string{"b!sales:i-docx"}) || len(docs.puts) != 0 || testutil.ToFloat64(m365DocsSkipped) != skipped+1 {
			t.Fatalf("drops = %v, puts = %v", docs.drops, docs.puts)
		}
		if want := map[string]MissReason{"b!sales:i-md": MissUnanswered}; !maps.Equal(docs.missed, want) {
			t.Fatalf("missed %v, want %v", docs.missed, want)
		}
		// A download over the cap is dropped; a download that fails is skipped.
		f.routes["/drives/b!sales/items/i-docx/content"] = func(*http.Request) m365Reply {
			return m365Reply{status: http.StatusFound, header: map[string]string{"Location": f.url + "/download/big.pdf"}}
		}
		f.routes["/download/big.pdf"] = m365OK(strings.Repeat("x", m365PDFMaxBytes+1))
		f.routes["/drives/b!sales/items/i-md/content"] = m365OK("")
		docs = &googleDocs{}
		if _, err := m365Sync(t, k, m365Source(false), docs, "files"); err != nil || !slices.Equal(docs.drops, []string{"b!sales:i-docx", "b!sales:i-md"}) {
			t.Fatalf("drops = %v, %v", docs.drops, err)
		}
		// Three in a row Graph fails to give fail the read.
		for _, id := range []string{"i-docx", "i-md"} {
			f.routes["/drives/b!sales/items/"+id+"/content"] = m365Fail(http.StatusBadGateway, "x")
		}
		f.routes["/drives/b!ada/items/i-plan/content"] = m365Fail(http.StatusBadGateway, "x")
		if _, err := m365Sync(t, k, m365Source(true), &googleDocs{}, "files"); !errors.Is(err, errM365Unreachable) {
			t.Fatalf("err = %v", err)
		}
		f.routes["/drives/b!sales/items/i-docx/content"] = func(*http.Request) m365Reply {
			return m365Reply{status: http.StatusFound, header: map[string]string{"Location": f.url + "/download/gone.pdf"}}
		}
		f.routes["/download/gone.pdf"] = m365Fail(http.StatusForbidden, "expired")
		f.routes["/drives/b!sales/items/i-md/content"] = m365OK("ok")
		f.routes["/drives/b!ada/items/i-plan/content"] = m365OK("ok")
		docs = &googleDocs{}
		if _, err := m365Sync(t, k, m365Source(true), docs, "files"); err != nil || !slices.Equal(docs.drops, []string{"b!sales:i-docx"}) {
			t.Fatalf("drops = %v, %v", docs.drops, err)
		}
	})
}

// Each group's members are asked for in JSON batches, not a request per
// group, and a group with more members than a page pages on.
func TestMicrosoft365GroupMembers(t *testing.T) {
	f := &m365Fake{}
	k := m365At(t, f)
	m365Tenant(f)
	var groups []string
	for i := range 25 {
		id := fmt.Sprintf("g%02d", i)
		groups = append(groups, fmt.Sprintf(`{"id":%q,"displayName":"Group %d"}`, id, i))
		f.routes["/groups/"+id+"/members"] = m365OK(fmt.Sprintf(`{"value":[{"@odata.type":"#microsoft.graph.user","id":"u-%s"}]}`, id))
	}
	f.routes["/groups"] = m365OK(`{"value":[` + strings.Join(groups, ",") + `]}`)
	// g03 has a second page; g07 was deleted since the groups were listed.
	f.routes["/groups/g03/members"] = func(r *http.Request) m365Reply {
		if r.URL.Query().Get("page") == "2" {
			return m365OK(`{"value":[{"@odata.type":"#microsoft.graph.group","id":"g-nested"}]}`)(r)
		}
		return m365Reply{status: 200, body: m365Page(f.url+"/v1.0", []string{`{"@odata.type":"#microsoft.graph.user","id":"u-g03"}`}, "/groups/g03/members?page=2", "")}
	}
	f.routes["/groups/g07/members"] = m365Fail(http.StatusNotFound, "Request_ResourceNotFound")
	sinks, err := m365Sync(t, k, m365Source(false), &googleDocs{}, "groups", "group_members")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, row := range sinks["group_members"].rows {
		got = append(got, fmt.Sprint(row["group_id"], "/", row["member_id"]))
	}
	slices.Sort(got)
	if len(got) != 25 || !slices.Contains(got, "g03/g-nested") || slices.Contains(got, "g07/u-g07") || len(sinks["groups"].rows) != 25 {
		t.Fatalf("members = %v", got)
	}
	// Two batches of members, and only the second page asked on its own.
	if f.batches != 2 || len(f.requested("/groups/g03/members?page=2")) != 1 {
		t.Fatalf("batches = %d, asked %v", f.batches, f.requested("/groups/g"))
	}
	// A group whose members are refused fails the read.
	f.routes["/groups/g11/members"] = m365Fail(http.StatusForbidden, "Authorization_RequestDenied")
	if _, err := m365Sync(t, k, m365Source(false), &googleDocs{}, "group_members"); !errors.Is(err, errM365Denied) {
		t.Fatalf("err = %v", err)
	}
}

// A OneDrive restricted to a group (403), or a site or library an admin
// locked (423), is left out of the read, so one can't fail every sync;
// only when every one is refused does the read fail, for the permission.
func TestMicrosoft365UnreadableDrives(t *testing.T) {
	const site2 = "contoso.sharepoint.com,33333333-3333-3333-3333-333333333333,44444444-4444-4444-4444-444444444444"
	// tenant is m365Tenant with a second site, Legal, that an admin locked:
	// its libraries and lists answer 423.
	tenant := func(f *m365Fake) {
		m365Tenant(f)
		f.routes["/sites/getAllSites"] = m365OK(`{"value":[{"id":"` + m365TestSite + `","displayName":"Sales"},{"id":"` + site2 + `","displayName":"Legal"}]}`)
		f.routes["/sites/"+site2+"/drives"] = m365Fail(http.StatusLocked, "resourceLocked")
		f.routes["/sites/"+site2+"/lists"] = m365Fail(http.StatusLocked, "resourceLocked")
	}
	fileIDs := func(sinks map[string]*rowSink) []string {
		var ids []string
		for _, row := range sinks["files"].rows {
			ids = append(ids, row["file_id"].(string))
		}
		slices.Sort(ids)
		return ids
	}
	t.Run("one left out", func(t *testing.T) {
		f := &m365Fake{}
		k := m365At(t, f)
		tenant(f)
		f.routes["/users/u2/drive"] = m365Fail(http.StatusForbidden, "accessDenied")
		f.routes["/drives/b!sales/root/delta"] = m365Fail(http.StatusLocked, "resourceLocked")
		skipped := testutil.ToFloat64(m365DrivesSkipped)
		docs := &googleDocs{}
		sinks, err := m365Sync(t, k, m365Source(true), docs)
		if err != nil {
			t.Fatal(err)
		}
		if got := fileIDs(sinks); !slices.Equal(got, []string{"b!ada:i-plan"}) || len(sinks["drives"].rows) != 2 || len(docs.puts) != 1 {
			t.Fatalf("files = %v, drives = %v, documents = %d", got, sinks["drives"].rows, len(docs.puts))
		}
		// The read keeps what the tables hold of Legal and the Sales
		// library, which are there but unreadable, and with it their
		// documents; Grace's OneDrive, refused, has no id to keep it by.
		if !slices.Equal(sinks["drives"].kept, []string{"site_id=" + site2}) ||
			!slices.Equal(sinks["files"].kept, []string{"site_id=" + site2, "drive_id=b!sales"}) {
			t.Fatalf("kept drives %v, files %v", sinks["drives"].kept, sinks["files"].kept)
		}
		// Legal's libraries and Grace's OneDrive are left out of the
		// drives, and the Sales library's files out of the files.
		if got := testutil.ToFloat64(m365DrivesSkipped) - skipped; got != 3 {
			t.Fatalf("skipped %v, want 3", got)
		}
	})
	t.Run("all refused", func(t *testing.T) {
		for name, refuse := range map[string][]string{
			"every library's files": {"/drives/b!sales/root/delta", "/drives/b!ada/root/delta"},
			"every OneDrive":        {"/users/u1/drive", "/users/u2/drive"},
			"every site":            {"/sites/" + m365TestSite + "/drives"},
		} {
			f := &m365Fake{}
			k := m365At(t, f)
			tenant(f)
			for _, path := range refuse {
				f.routes[path] = m365Fail(http.StatusForbidden, "accessDenied")
			}
			// Discover still lists the tables; their read fails.
			if _, err := m365Sync(t, k, m365Source(true), &googleDocs{}, "drives", "files"); !errors.Is(err, errM365Denied) ||
				!strings.Contains(m365Refusal(err), "application permission with admin consent") {
				t.Errorf("%s: err = %v", name, err)
			}
		}
	})
	// One gone (404) has nothing to read and is no refusal: a refusal of
	// every other still says the app lacks the permission. Grace has no
	// OneDrive (404).
	t.Run("all but the gone refused", func(t *testing.T) {
		for name, routes := range map[string]map[string]int{
			"every OneDrive":        {"/users/u1/drive": http.StatusForbidden},
			"every library's files": {"/drives/b!sales/root/delta": http.StatusForbidden, "/drives/b!ada/root/delta": http.StatusNotFound},
			"every site":            {"/sites/" + m365TestSite + "/drives": http.StatusForbidden, "/sites/" + site2 + "/drives": http.StatusNotFound},
		} {
			f := &m365Fake{}
			k := m365At(t, f)
			tenant(f)
			for path, status := range routes {
				f.routes[path] = m365Fail(status, http.StatusText(status))
			}
			_, err := m365Sync(t, k, m365Source(true), &googleDocs{}, "drives", "files")
			if !errors.Is(err, errM365Denied) || !strings.Contains(m365Refusal(err), "application permission with admin consent") {
				t.Errorf("%s: err = %v", name, err)
			}
		}
	})
	t.Run("changes", func(t *testing.T) {
		f := &m365Fake{}
		k := m365At(t, f)
		m365ChangeTenant(f, []string{m365TestFile("i-new", "brief.md", "root", 20, "2026-11-11T00:00:00Z")}, nil)
		f.routes["/drives/b!sales/items/i-new/content"] = m365OK("Brief")
		f.routes["/drives/b!sales/items/root"] = m365OK(`{"id":"root","root":{}}`)
		latest := f.routes["/drives/b!ada/root/delta"]
		f.routes["/drives/b!ada/root/delta"] = m365Fail(http.StatusLocked, "resourceLocked")
		// The start leaves out a drive whose changes are unreadable, and a
		// change read with it still unreadable reads the others'.
		start, err := k.Start(context.Background(), m365Source(true), []Table{{Name: "files"}})
		want := `{"tenant_id":"contoso.onmicrosoft.com","sites":[],"one_drive":true,"drives":{"b!sales":"` + f.url + `/v1.0/drives/b!sales/root/delta?token=d1"}}`
		if err != nil || string(start.Cursor) != want {
			t.Fatalf("start = %s, %v", start.Cursor, err)
		}
		w := &googleChanges{}
		next, err := k.Changes(context.Background(), m365Source(true), []Table{{Name: "files"}}, start.Cursor, w)
		if err != nil || !strings.Contains(string(next), "token=d2") || strings.Join(w.log, "; ") != "upsert files b!sales:i-new" {
			t.Fatalf("next = %s, log = %v, %v", next, w.log, err)
		}
		// Readable again, it is new: the cursor expires for a full read.
		f.routes["/drives/b!ada/root/delta"] = latest
		if _, err := k.Changes(context.Background(), m365Source(true), []Table{{Name: "files"}}, start.Cursor, &googleChanges{}); !errors.Is(err, ErrCursorExpired) {
			t.Fatalf("err = %v, want the cursor expired", err)
		}
		// A followed drive whose changes are refused since expires it too.
		f.routes["/drives/b!sales/root/delta"] = m365Fail(http.StatusForbidden, "accessDenied")
		if _, err := k.Changes(context.Background(), m365Source(false), []Table{{Name: "files"}},
			m365Cursorf(`"b!sales":"`+f.url+`/v1.0/drives/b!sales/root/delta?token=d1"`), &googleChanges{}); !errors.Is(err, ErrCursorExpired) {
			t.Fatalf("err = %v, want the cursor expired", err)
		}
	})
}

// m365ChangeTenant is m365Tenant whose Documents library's delta link d1
// answers changes over two pages.
func m365ChangeTenant(f *m365Fake, changes ...[]string) {
	m365Tenant(f)
	full := f.routes["/drives/b!sales/root/delta"]
	f.routes["/drives/b!sales/root/delta"] = func(r *http.Request) m365Reply {
		q := r.URL.Query()
		switch {
		case q.Get("token") == "d1" && q.Get("page") == "":
			return m365Reply{status: 200, body: m365Page(f.url+"/v1.0", changes[0], "/drives/b!sales/root/delta?token=d1&page=2", "")}
		case q.Get("token") == "d1":
			return m365Reply{status: 200, body: m365Page(f.url+"/v1.0", changes[1], "", "/drives/b!sales/root/delta?token=d2")}
		}
		return full(r)
	}
}

func m365Cursorf(drives string) json.RawMessage {
	return json.RawMessage(`{"tenant_id":"contoso.onmicrosoft.com","sites":[],"one_drive":false,"drives":{` + drives + `}}`)
}

func TestMicrosoft365Changes(t *testing.T) {
	if k := kindOf(t, catalogFor("http://unused"), "microsoft365").(ChangeReader); k.Capture(Source{}, "files") != CaptureCursor ||
		k.Capture(Source{}, "users") != CaptureFull || k.Capture(Source{}, "list_x__1") != CaptureFull {
		t.Fatal("captures")
	}
	t.Run("the start takes each drive's latest delta link", func(t *testing.T) {
		f := &m365Fake{}
		k := m365At(t, f)
		m365Tenant(f)
		start, err := k.Start(context.Background(), m365Source(true), []Table{{Name: "files"}})
		want := `{"tenant_id":"contoso.onmicrosoft.com","sites":[],"one_drive":true,"drives":{"b!ada":"` + f.url +
			`/v1.0/drives/b!ada/root/delta?token=a1","b!sales":"` + f.url + `/v1.0/drives/b!sales/root/delta?token=d1"}}`
		if err != nil || string(start.Cursor) != want {
			t.Fatalf("start = %s, %v", start.Cursor, err)
		}
		start, err = k.Start(context.Background(), m365Source(false), []Table{{Name: "users"}})
		if err != nil || !strings.Contains(string(start.Cursor), `"drives":{}`) {
			t.Fatalf("start = %s, %v", start.Cursor, err)
		}
		f.routes["/drives/b!sales/root/delta"] = m365OK(`{"value":[]}`)
		if _, err := k.Start(context.Background(), m365Source(false), []Table{{Name: "files"}}); err == nil {
			t.Fatal("a delta without a link started")
		}
	})
	t.Run("reads what changed", func(t *testing.T) {
		f := &m365Fake{}
		k := m365At(t, f)
		m365ChangeTenant(f,
			[]string{
				m365TestFile("i-docx", "Acme MSA v2.docx", "f1", 3000, "2026-11-10T00:00:00Z"),
				`{"id":"i-old","deleted":{"state":"deleted"},"parentReference":{"id":"root"}}`,
				m365TestFile("i-new", "brief.md", "f9", 20, "2026-11-11T00:00:00Z"),
			},
			[]string{
				// notes.md is no longer text: its held document goes.
				m365TestFile("i-md", "notes.bin", "root", 11, "2026-11-12T00:00:00Z"),
				`{"id":"root","root":{},"folder":{}}`,
			})
		f.routes["/drives/b!sales/items/f1"] = m365OK(`{"id":"f1","name":"Contracts","parentReference":{"id":"root","path":"/drives/b!sales/root:"}}`)
		f.routes["/drives/b!sales/items/f9"] = m365OK(`{"id":"f9","name":"Q4 Plans","parentReference":{"id":"f1","path":"/drives/b!sales/root:/Contracts"}}`)
		f.routes["/drives/b!sales/items/root"] = m365OK(`{"id":"root","root":{}}`)
		f.routes["/drives/b!sales/items/i-new/content"] = m365OK("Brief")
		w := &googleChanges{googleDocs: googleDocs{held: map[string]string{"files_text b!sales:i-md": "1|old"}}}
		next, err := k.Changes(context.Background(), m365Source(false), []Table{{Name: "files"}},
			m365Cursorf(`"b!sales":"`+f.url+`/v1.0/drives/b!sales/root/delta?token=d1"`), w)
		if err != nil {
			t.Fatal(err)
		}
		if want := m365Cursorf(`"b!sales":"` + f.url + `/v1.0/drives/b!sales/root/delta?token=d2"`); string(next) != string(want) {
			t.Fatalf("next = %s", next)
		}
		if strings.Join(w.log, "; ") != "upsert files b!sales:i-docx; delete files b!sales:i-old; upsert files b!sales:i-new; upsert files b!sales:i-md" {
			t.Fatalf("log = %v", w.log)
		}
		paths := map[string]any{}
		for _, row := range w.rows["files"] {
			paths[row["file_id"].(string)] = row["path"]
		}
		if paths["b!sales:i-docx"] != "/Contracts/Acme MSA v2.docx" || paths["b!sales:i-new"] != "/Contracts/Q4 Plans/brief.md" || paths["b!sales:i-md"] != "/notes.bin" {
			t.Fatalf("paths = %v", paths)
		}
		if len(f.requested("/drives/b!sales/items/f1?")) != 1 {
			t.Fatalf("the folder's path was read %d times", len(f.requested("/drives/b!sales/items/f1?")))
		}
		var offered []string
		for _, o := range w.offers {
			offered = append(offered, strings.Join(strings.Fields(o)[:2], " "))
		}
		if !slices.Equal(offered, []string{"files_text b!sales:i-new", "files b!sales:i-docx", "files_text b!sales:i-md"}) ||
			!slices.Equal(w.drops, []string{"b!sales:i-md"}) || len(w.puts) != 2 {
			t.Fatalf("offers = %v, drops = %v, puts = %d", w.offers, w.drops, len(w.puts))
		}
	})
	t.Run("the cursor expires", func(t *testing.T) {
		f := &m365Fake{}
		k := m365At(t, f)
		m365ChangeTenant(f, []string{`{"id":"f1","folder":{},"deleted":{"state":"deleted"}}`}, nil)
		link := `"b!sales":"` + f.url + `/v1.0/drives/b!sales/root/delta?token=d1"`
		for name, c := range map[string]struct {
			src    Source
			cursor json.RawMessage
		}{
			"a malformed cursor":     {m365Source(false), json.RawMessage(`[`)},
			"other settings":         {m365Source(true), m365Cursorf(link)},
			"another drive":          {m365Source(false), m365Cursorf(link + `,"b!gone":"x"`)},
			"a folder deleted":       {m365Source(false), m365Cursorf(link)},
			"a link Graph no longer": {m365Source(false), m365Cursorf(`"b!sales":"` + f.url + `/v1.0/drives/b!sales/root/delta?token=old"`)},
		} {
			if name == "a link Graph no longer" {
				full := f.routes["/drives/b!sales/root/delta"]
				f.routes["/drives/b!sales/root/delta"] = func(r *http.Request) m365Reply {
					if r.URL.Query().Get("token") == "old" {
						return m365Fail(http.StatusGone, "resyncRequired")(r)
					}
					return full(r)
				}
			}
			if _, err := k.Changes(context.Background(), c.src, []Table{{Name: "files"}}, c.cursor, &googleChanges{}); !errors.Is(err, ErrCursorExpired) {
				t.Errorf("%s: err = %v", name, err)
			}
		}
		if _, err := k.Changes(context.Background(), m365Source(false), []Table{{Name: "users"}}, m365Cursorf(link), &googleChanges{}); err == nil {
			t.Fatal("a change read of users")
		}
	})
}

func TestMicrosoft365Audiences(t *testing.T) {
	f := &m365Fake{}
	k := m365At(t, f)
	m365Tenant(f)
	perms := func(p ...string) func(*http.Request) m365Reply {
		return m365OK(`{"value":[` + strings.Join(p, ",") + `]}`)
	}
	throttled := true
	f.routes["/drives/b!sales/items/i-docx/permissions"] = func(r *http.Request) m365Reply {
		if throttled {
			throttled = false
			return m365Reply{status: http.StatusTooManyRequests, header: map[string]string{"Retry-After": "1"}}
		}
		// The site's own groups, inherited: the Sales group's members and owners.
		return perms(`{"roles":["write"],"grantedToV2":{"siteGroup":{"id":"3","displayName":"Sales Members","loginName":"Sales Members"}},"inheritedFrom":{}}`,
			`{"roles":["read"],"grantedToV2":{"user":{"id":"u2","displayName":"Grace"}}}`)(r)
	}
	f.routes["/drives/b!sales/items/i-md/permissions"] = func(r *http.Request) m365Reply {
		return m365Reply{status: 200, body: `{"value":[{"grantedToIdentitiesV2":[{"user":{"email":"Partner@Other.com"}}],"link":{"scope":"users"}}],` +
			`"@odata.nextLink":"` + f.url + `/v1.0/drives/b!sales/items/i-md/permissions?page=2"}`}
	}
	f.routes["/drives/b!ada/items/i-plan/permissions"] = perms(`{"grantedToV2":{"siteUser":{"loginName":"c:0-.f|rolemanager|spo-grid-all-users/72f9"}}}`)
	f.routes["/groups/g1/transitiveMembers/microsoft.graph.user"] = m365OK(`{"value":[{"id":"u1"},{"id":"ux","mail":"x@contoso.com"}]}`)
	f.routes["/groups/g1/owners/microsoft.graph.user"] = m365OK(`{"value":[{"id":"uo","userPrincipalName":"owner@contoso.com"}]}`)
	md := f.routes["/drives/b!sales/items/i-md/permissions"]
	f.routes["/drives/b!sales/items/i-md/permissions"] = func(r *http.Request) m365Reply {
		if r.URL.Query().Get("page") == "2" {
			return perms(`{"grantedToV2":{"group":{"id":"g9"}}}`, `{"grantedToV2":{"group":{"id":"g1","displayName":"Sales Owners"},"siteUser":{"loginName":"c:0o.c|federateddirectoryclaimprovider|g1_o"}}}`,
				`{"grantedToV2":{"siteUser":{"loginName":"i:0#.f|membership|grace@contoso.com"}}}`)(r)
		}
		return md(r)
	}
	f.routes["/groups/g9/transitiveMembers/microsoft.graph.user"] = m365Fail(http.StatusNotFound, "Request_ResourceNotFound")
	a, err := k.Audiences(context.Background(), m365Source(true))
	if err != nil {
		t.Fatal(err)
	}
	if len(a.People) != 3 || a.People[m365Email(t, "bob@partner.com")] != (Person{Guest: true}) || a.People[m365Email(t, "ada@contoso.com")] != (Person{}) {
		t.Fatalf("people = %v", a.People)
	}
	members := func(item string) string {
		aud, ok := a.Items[item]
		if !ok {
			return "unknown"
		}
		if aud.Kind() == AudienceEveryone {
			return "everyone"
		}
		var out []string
		for _, e := range aud.Members() {
			out = append(out, e.String())
		}
		return strings.Join(out, " ")
	}
	if got := members("b!sales:i-docx"); got != "ada@contoso.com grace@contoso.com owner@contoso.com x@contoso.com" {
		t.Fatalf("MSA = %s", got)
	}
	// The group's owners' claim (_o) is its owners only, not its members,
	// though Graph names its group too, as a live tenant does.
	if got := members("b!sales:i-md"); got != "grace@contoso.com owner@contoso.com partner@other.com" {
		t.Fatalf("notes = %s", got)
	}
	if members("b!ada:i-plan") != "everyone" || len(a.Items) != 3 {
		t.Fatalf("items = %v", a.Items)
	}
	// One read of each group's members and owners, however many files name it.
	if n, o := len(f.requested("/groups/g1/transitiveMembers")), len(f.requested("/groups/g1/owners")); n != 1 || o != 1 {
		t.Fatalf("g1 read %d and %d times", n, o)
	}

	// A link to anyone is everyone; one to the organization only those who
	// opened it; a file gone stays unknown.
	f.routes["/drives/b!sales/items/i-docx/permissions"] = perms(`{"link":{"scope":"organization","type":"view"}}`)
	f.routes["/drives/b!sales/items/i-md/permissions"] = perms(`{"link":{"scope":"anonymous"}}`)
	f.routes["/drives/b!ada/items/i-plan/permissions"] = m365Fail(http.StatusNotFound, "itemNotFound")
	if a, err = k.Audiences(context.Background(), m365Source(true)); err != nil || members("b!sales:i-docx") != "" ||
		members("b!sales:i-md") != "everyone" || members("b!ada:i-plan") != "unknown" {
		t.Fatalf("items = %v, %v", a.Items, err)
	}
	f.routes["/drives/b!sales/items/i-docx/permissions"] = perms(`{"link":{"scope":"organization","type":"view"},"grantedToIdentitiesV2":[{"user":{"id":"u2"}}]}`)
	if a, err = k.Audiences(context.Background(), m365Source(true)); err != nil || members("b!sales:i-docx") != "grace@contoso.com" {
		t.Fatalf("items = %v, %v", a.Items, err)
	}

	// Of a group-connected site's own groups, Owners is the group's owners
	// and Members its members and owners; any other shares with no one.
	for group, want := range map[string]string{
		"Sales Owners":   "owner@contoso.com",
		"sales members":  "ada@contoso.com owner@contoso.com x@contoso.com",
		"Sales Visitors": "",
		"HR Reviewers":   "",
	} {
		f.routes["/drives/b!sales/items/i-docx/permissions"] = perms(`{"grantedToV2":{"siteGroup":{"id":"7","displayName":"` + group + `"}}}`)
		if a, err = k.Audiences(context.Background(), m365Source(true)); err != nil || members("b!sales:i-docx") != want {
			t.Errorf("%s: %q, %v, want %q", group, members("b!sales:i-docx"), err, want)
		}
	}

	// A disabled user (u4, old@contoso.com) is no one, whether named by id,
	// address, claim or through a group.
	f.routes["/groups/g1/transitiveMembers/microsoft.graph.user"] = m365OK(`{"value":[{"id":"u1"},{"id":"u4","mail":"old@contoso.com"}]}`)
	f.routes["/drives/b!sales/items/i-docx/permissions"] = perms(`{"grantedToV2":{"user":{"id":"u4","email":"old@contoso.com"}}}`,
		`{"grantedToV2":{"user":{"email":"Old@contoso.com"}}}`, `{"grantedToV2":{"siteUser":{"loginName":"i:0#.f|membership|old@contoso.com"}}}`,
		`{"grantedToV2":{"group":{"id":"g1"}}}`)
	if a, err = k.Audiences(context.Background(), m365Source(true)); err != nil || members("b!sales:i-docx") != "ada@contoso.com" {
		t.Fatalf("disabled: %q, %v", members("b!sales:i-docx"), err)
	}
	f.routes["/groups/g1/transitiveMembers/microsoft.graph.user"] = m365OK(`{"value":[{"id":"u1"},{"id":"ux","mail":"x@contoso.com"}]}`)

	// A site group of a site no group owns shares with no one.
	f.routes["/sites/"+m365TestSite+"/drives"] = m365OK(`{"value":[{"id":"b!sales","name":"Documents"}]}`)
	f.routes["/drives/b!sales/items/i-docx/permissions"] = perms(`{"grantedToV2":{"siteGroup":{"displayName":"Sales Members"}}}`)
	if a, err = k.Audiences(context.Background(), m365Source(false)); err != nil || members("b!sales:i-docx") != "" {
		t.Fatalf("items = %v, %v", a.Items, err)
	}
	f.routes["/groups/g1/transitiveMembers/microsoft.graph.user"] = m365Fail(http.StatusForbidden, "Authorization_RequestDenied")
	f.routes["/drives/b!sales/items/i-docx/permissions"] = perms(`{"grantedToV2":{"group":{"id":"g1"}}}`)
	if _, err = k.Audiences(context.Background(), m365Source(false)); !strings.Contains(m365Refusal(err), "needs the GroupMember.Read.All application permission") {
		t.Fatalf("err = %v", err)
	}
	f.routes["/drives/b!sales/items/i-docx/permissions"] = m365Fail(http.StatusForbidden, "accessDenied")
	if _, err = k.Audiences(context.Background(), m365Source(false)); !strings.Contains(m365Refusal(err), "Files.Read.All") {
		t.Fatalf("err = %v", err)
	}
	f.routes["/users"] = m365Fail(http.StatusForbidden, "Authorization_RequestDenied")
	if _, err = k.Audiences(context.Background(), m365Source(false)); !strings.Contains(m365Refusal(err), "needs the User.Read.All application permission") {
		t.Fatalf("err = %v", err)
	}

	for stream, want := range map[string]bool{"files": true, "files_text": true, "onedrive": true, "onedrive_text": true, "notes": false} {
		if item, ok := k.ItemOfDocument(access.DocumentRef{Stream: stream, ExternalID: "b!sales:i-docx"}); ok != want || ok && item != "b!sales:i-docx" {
			t.Errorf("ItemOfDocument(%s) = %q, %v", stream, item, ok)
		}
	}
	for _, id := range []string{"b!sales", ":i", "b!sales:"} {
		if _, ok := k.ItemOfDocument(access.DocumentRef{Stream: "files", ExternalID: id}); ok {
			t.Errorf("ItemOfDocument(%q) found an item", id)
		}
	}
	if k.TableRows("files").Match() != 1 || k.TableRows("users").Match() != 3 || k.TableRows("sites").Match() != 0 || k.TableRows("list_x__1").Match() != 0 {
		t.Fatal("table rows")
	}
}

func m365Email(t *testing.T, s string) Email {
	t.Helper()
	e, ok := ParseEmail(s)
	if !ok {
		t.Fatalf("email %q", s)
	}
	return e
}

func TestMicrosoft365Batch(t *testing.T) {
	f := &m365Fake{}
	k := m365At(t, f)
	m365Tenant(f)
	c, err := k.client(m365Source(false))
	if err != nil {
		t.Fatal(err)
	}
	var targets []string
	for i := range 45 {
		path := fmt.Sprintf("/things/%d", i)
		targets = append(targets, path+"?x=1")
		failed := i == 3
		f.routes[path] = func(r *http.Request) m365Reply {
			if r.URL.Query().Get("x") != "1" {
				t.Errorf("%s: query %q", path, r.URL.RawQuery)
			}
			if failed {
				failed = false
				return m365Reply{status: http.StatusServiceUnavailable}
			}
			return m365OK(fmt.Sprintf(`{"n":%d}`, i))(r)
		}
	}
	seen := map[int]bool{}
	err = c.batch(context.Background(), targets, func(i, status int, body json.RawMessage) error {
		if status != 200 || string(body) != fmt.Sprintf(`{"n":%d}`, i) || seen[i] {
			t.Errorf("answer %d = %d %s", i, status, body)
		}
		seen[i] = true
		return nil
	})
	if err != nil || len(seen) != 45 || len(f.requested("/things/3?")) != 2 {
		t.Fatalf("seen %d, %v", len(seen), err)
	}
	f.routes["/things/0"] = func(*http.Request) m365Reply { return m365Reply{status: http.StatusTooManyRequests} }
	if err := c.batch(context.Background(), targets[:1], func(int, int, json.RawMessage) error { return nil }); !strings.Contains(m365Refusal(err), "throttling") {
		t.Fatalf("err = %v", err)
	}
	f.routes["/things/0"] = func(*http.Request) m365Reply {
		return m365Reply{status: http.StatusTooManyRequests, header: map[string]string{"retry-after": "600"}}
	}
	liftsIn(t, c.batch(context.Background(), targets[:1], func(int, int, json.RawMessage) error { return nil }), 10*time.Minute)
	// An answer naming no request asked fails the batch.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasPrefix(r.URL.Path, "/login/") {
			_, _ = io.WriteString(w, `{"access_token":"tok-1","token_type":"Bearer","expires_in":3599}`)
			return
		}
		_, _ = io.WriteString(w, `{"responses":[{"id":"9","status":200,"body":{}}]}`)
	}))
	t.Cleanup(server.Close)
	odd := &m365Kind{graph: server.URL + "/v1.0", login: server.URL + "/login", http: server.Client(), files: server.Client()}
	c, _ = odd.client(m365Source(false))
	if err := c.batch(context.Background(), targets[:2], func(int, int, json.RawMessage) error { return nil }); err == nil {
		t.Fatal("a batch took an answer to no request")
	}
}
