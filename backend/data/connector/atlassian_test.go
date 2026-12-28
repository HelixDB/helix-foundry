package connector

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/time/rate"
)

const (
	atlassianTestToken = "ATATT3xFfGF0-test_token=abcdef"
	atlassianTestEmail = "ada@acme.com"
	atlassianTestSite  = "https://acme.atlassian.net"
)

// atlassianFake is an Atlassian Cloud site for tests: its Jira and
// Confluence, each list paged two items at a time, and every request
// counted by method and path. status forces an answer for a method and
// path, and raw the body of a path's; limited answers that many 429s with
// Retry-After 3 first.
type atlassianFake struct {
	mu       sync.Mutex
	projects []string
	fields   string
	issues   []string
	comments map[string][]string // all of an issue's comments, by issue id
	users    []string
	spaces   []string
	pages    []string // newest edit first, as the list sorts them
	trash    []string // the pages in the trash or deleted, listed by status
	bodies   map[string]string
	status   map[string]int
	raw      map[string]string // a path's answer, as it is
	limited  map[string]int
	near     bool
	asked    map[string]int
	searches []map[string]any
	lists    []string // each v2 pages list's query
}

func (f *atlassianFake) serve(t *testing.T) string {
	t.Helper()
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte(atlassianTestEmail+":"+atlassianTestToken))
	pageOf := func(items []string, start int) (page []string, last bool) {
		end := min(start+2, len(items))
		return items[min(start, len(items)):end], end >= len(items)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		route := r.Method + " " + r.URL.Path
		f.asked[route]++
		if r.Header.Get("Authorization") != auth {
			// Atlassian answers a rejected email and token as it answers
			// anyone signed out: only Jira's /myself says 401.
			switch path := r.URL.Path; {
			case path == "/rest/api/3/myself":
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte("Client must be authenticated to access this resource."))
			case path == "/rest/api/3/project/search":
				_, _ = w.Write([]byte(`{"values":[],"isLast":true,"total":0}`))
			case path == "/rest/api/3/search/jql":
				_, _ = w.Write([]byte(`{"issues":[],"isLast":true}`))
			case path == "/rest/api/3/field":
				_, _ = w.Write([]byte(f.fields))
			case path == "/rest/api/3/users/search":
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"errorMessages":["error.no-permission"],"errors":{}}`))
			case strings.HasPrefix(path, "/wiki/"):
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"errors":[{"status":404,"code":"NOT_FOUND","title":"Not Found","detail":null}]}`))
			default:
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"errorMessages":["Issue does not exist or you do not have permission to see it."],"errors":{}}`))
			}
			return
		}
		if f.limited[route] > 0 {
			f.limited[route]--
			w.Header().Set("Retry-After", "3")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		if f.near {
			w.Header().Set("X-RateLimit-NearLimit", "true")
		}
		if raw, ok := f.raw[r.URL.Path]; ok {
			_, _ = w.Write([]byte(raw))
			return
		}
		if code := f.status[route]; code != 0 {
			w.WriteHeader(code)
			_, _ = w.Write([]byte(`{"errorMessages":["Forced by the test."],"errors":{}}`))
			return
		}
		q := r.URL.Query()
		start, _ := strconv.Atoi(q.Get("startAt"))
		cursor, _ := strconv.Atoi(q.Get("cursor"))
		var body string
		switch path := r.URL.Path; {
		case path == "/rest/api/3/myself":
			body = `{"accountId":"acc-ada","timeZone":"Europe/London"}`
		case path == "/rest/api/3/project/search":
			page, last := pageOf(f.projects, start)
			body = fmt.Sprintf(`{"values":[%s],"isLast":%t}`, strings.Join(page, ","), last)
		case path == "/rest/api/3/field":
			body = f.fields
		case path == "/rest/api/3/search/jql":
			var req map[string]any
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("search body: %v", err)
			}
			f.searches = append(f.searches, req)
			token, _ := req["nextPageToken"].(string)
			at, _ := strconv.Atoi(token)
			page, last := pageOf(f.issues, at)
			next := ""
			if !last {
				next = strconv.Itoa(at + 2)
			}
			body = fmt.Sprintf(`{"issues":[%s],"nextPageToken":%q,"isLast":%t}`, strings.Join(page, ","), next, last)
		case strings.HasPrefix(path, "/rest/api/3/issue/") && strings.HasSuffix(path, "/comment"):
			all := f.comments[strings.TrimSuffix(strings.TrimPrefix(path, "/rest/api/3/issue/"), "/comment")]
			page, _ := pageOf(all, start)
			body = fmt.Sprintf(`{"comments":[%s],"startAt":%d,"total":%d}`, strings.Join(page, ","), start, len(all))
		case path == "/rest/api/3/users/search":
			if q.Get("maxResults") == "1" {
				page, _ := pageOf(f.users, 0)
				body = "[" + strings.Join(page[:min(1, len(page))], ",") + "]"
				break
			}
			page, _ := pageOf(f.users, start)
			body = "[" + strings.Join(page, ",") + "]"
		case path == "/wiki/api/v2/spaces" || path == "/wiki/api/v2/pages":
			items := f.spaces
			if path == "/wiki/api/v2/pages" {
				items = f.pages
				switch status := q.Get("status"); status {
				case "trashed,deleted":
					items = f.trash
				case "current":
				default:
					t.Errorf("pages listed with status %q", status)
				}
				if ids := q.Get("id"); ids != "" {
					var named []string
					for _, item := range items {
						var p struct {
							ID string `json:"id"`
						}
						if json.Unmarshal([]byte(item), &p) == nil && slices.Contains(strings.Split(ids, ","), p.ID) {
							named = append(named, item)
						}
					}
					items = named
				}
				f.lists = append(f.lists, q.Encode())
			}
			page, last := pageOf(items, cursor)
			next := ""
			if !last {
				q.Set("cursor", strconv.Itoa(cursor+2))
				next = path + "?" + q.Encode()
			}
			body = fmt.Sprintf(`{"results":[%s],"_links":{"next":%q,"base":"https://acme.atlassian.net/wiki"}}`, strings.Join(page, ","), next)
		case strings.HasPrefix(path, "/wiki/api/v2/pages/"):
			id := strings.TrimPrefix(path, "/wiki/api/v2/pages/")
			storage, ok := f.bodies[id]
			if !ok || q.Get("body-format") != "storage" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			body = fmt.Sprintf(`{"id":%q,"body":{"storage":{"value":%q,"representation":"storage"}}}`, id, storage)
		default:
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// took are the requests since the last call, by method and path.
func (f *atlassianFake) took() map[string]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	asked := f.asked
	f.asked = map[string]int{}
	return asked
}

func fakeProject(id, key string) string {
	return fmt.Sprintf(`{"id":%q,"key":%q,"name":"Project %s","projectTypeKey":"software","style":"next-gen","isPrivate":false,
		"lead":{"accountId":"acc-ada","avatarUrls":{}},"projectCategory":{"name":"Product"},"description":"About %s"}`, id, key, key, key)
}

// fakeIssue is an issue of project 10000, with its comments embedded
// (total says how many it has) and its links.
func fakeIssue(id, key, updated, comments string, total int, links string) string {
	return fmt.Sprintf(`{"id":%q,"key":%q,"fields":{"summary":"Summary of %s","description":{"type":"doc","version":1,
		"content":[{"type":"paragraph","content":[{"type":"text","text":"Fix "},{"type":"mention","attrs":{"id":"acc-ada","text":"@Ada"}}]}]},
		"issuetype":{"name":"Bug"},"status":{"name":"In Progress","statusCategory":{"name":"In Progress"}},"priority":{"name":"High"},
		"assignee":{"accountId":"acc-ada","displayName":"Ada"},"reporter":{"accountId":"acc-grace"},"creator":{"accountId":"acc-grace"},
		"labels":["backend"],"components":[{"name":"API"}],"fixVersions":[{"name":"1.0","self":"x"}],"parent":{"id":"9","key":"ENG-9"},
		"project":{"id":"10000","key":"ENG"},"resolution":null,"resolutiondate":null,"duedate":"2026-11-30",
		"created":"2026-10-01T10:00:00.000+0100","updated":%q,
		"customfield_10016":5,"customfield_10020":[{"id":1,"name":"Sprint 1","state":"active","boardId":2}],
		"customfield_10030":{"self":"x","value":"Gold","id":"1","child":{"value":"Plus"}},"customfield_10031":null,
		"customfield_10040":{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Notes"}]}]},
		"customfield_10050":{"accountId":"acc-grace","avatarUrls":{}},"customfield_10060":"plain",
		"comment":{"comments":[%s],"maxResults":2,"total":%d,"startAt":0},"issuelinks":[%s]}}`,
		id, key, key, updated, comments, total, links)
}

func fakeComment(id, text string) string {
	return fmt.Sprintf(`{"id":%q,"author":{"accountId":"acc-grace"},"body":{"type":"doc","content":[{"type":"paragraph",
		"content":[{"type":"text","text":%q}]}]},"created":"2026-10-02T09:00:00.000+0000","updated":"2026-10-02T09:30:00.000+0000"}`, id, text)
}

func fakeUser(id, name, email string) string {
	if email == "" {
		return fmt.Sprintf(`{"accountId":%q,"accountType":"atlassian","displayName":%q,"active":true}`, id, name)
	}
	return fmt.Sprintf(`{"accountId":%q,"accountType":"atlassian","displayName":%q,"emailAddress":%q,"active":true}`, id, name, email)
}

func fakeSpace(id, key string) string {
	return fmt.Sprintf(`{"id":%q,"key":%q,"name":"Space %s","type":"global","status":"current","authorId":"acc-ada",
		"homepageId":"1","createdAt":"2024-01-01T00:00:00.000Z"}`, id, key, key)
}

func fakePage(id, space, title string, version int, modified string) string {
	return fmt.Sprintf(`{"id":%q,"status":"current","title":%q,"spaceId":%q,"parentId":null,"parentType":null,"authorId":"acc-ada",
		"ownerId":"acc-ada","createdAt":"2024-02-01T00:00:00.000Z","version":{"number":%d,"createdAt":%q,"authorId":"acc-grace"},
		"_links":{"webui":"/spaces/DOCS/pages/%s/Page"}}`, id, title, space, version, modified, id)
}

const atlassianTestFields = `[{"id":"summary","name":"Summary","custom":false},{"id":"customfield_10016","name":"Story Points","custom":true},
	{"id":"customfield_10020","name":"Sprint","custom":true},{"id":"customfield_10030","name":"Tier","custom":true},
	{"id":"customfield_10031","name":"Empty","custom":true},{"id":"customfield_10040","name":"Notes","custom":true},
	{"id":"customfield_10050","name":"Reviewer","custom":true},{"id":"customfield_10060","name":"Status","custom":true},
	{"id":"customfield_9000","name":"Status","custom":true},{"id":"customfield_10070","name":"日本","custom":true}]`

// newAtlassianFake is a site with one project, three issues (the second
// links the first and has three comments, one past those embedded), two
// users, two spaces and three pages, the newest blank.
func newAtlassianFake() *atlassianFake {
	link := `{"id":"500","type":{"name":"Blocks","inward":"is blocked by","outward":"blocks"},"outwardIssue":{"id":"101","key":"ENG-1"}}`
	back := `{"id":"500","type":{"name":"Blocks","inward":"is blocked by","outward":"blocks"},"inwardIssue":{"id":"102","key":"ENG-2"}}`
	return &atlassianFake{
		projects: []string{fakeProject("10000", "ENG")},
		fields:   atlassianTestFields,
		issues: []string{
			fakeIssue("101", "ENG-1", "2026-10-03T10:00:00.000+0000", fakeComment("c1", "First"), 1, back),
			fakeIssue("102", "ENG-2", "2026-10-04T10:00:00.000+0000", fakeComment("c2", "A")+","+fakeComment("c3", "B"), 3, link),
			fakeIssue("103", "ENG-3", "2026-10-05T10:00:00.000+0000", "", 0, ""),
		},
		comments: map[string][]string{"102": {fakeComment("c2", "A"), fakeComment("c3", "B"), fakeComment("c4", "C")}},
		users:    []string{fakeUser("acc-ada", "Ada", "ada@acme.com"), fakeUser("acc-grace", "Grace", ""), fakeUser("acc-ada", "Ada", "")},
		spaces:   []string{fakeSpace("1", "DOCS"), fakeSpace("2", "~acc-ada")},
		pages: []string{
			fakePage("p3", "1", "Blank", 1, "2026-10-09T10:00:00.000Z"),
			fakePage("p2", "1", "Runbook", 4, "2026-10-08T10:00:00.000Z"),
			fakePage("p1", "2", "Notes", 2, "2026-10-07T10:00:00.000Z"),
		},
		bodies: map[string]string{
			"p1": `<p>Personal notes</p>`,
			"p2": `<h2>Deploy</h2><ac:structured-macro ac:name="code"><ac:parameter ac:name="language">bash</ac:parameter>` +
				`<ac:plain-text-body><![CDATA[make deploy && echo "<done>"]]></ac:plain-text-body></ac:structured-macro>`,
			"p3": `<p> </p><ac:structured-macro ac:name="toc"/>`,
		},
		status:  map[string]int{},
		limited: map[string]int{},
		asked:   map[string]int{},
	}
}

// atlassianTest is the kind wired to fake, with no pacing or backoff, and
// a source of settings, which every test reads with the fake's credential.
func atlassianTest(t *testing.T, fake *atlassianFake, settings string) (*atlassianKind, Source) {
	t.Helper()
	noBackoff(t)
	savedInterval, savedNear, savedPages := atlassianInterval, atlassianNearInterval, maxAtlassianPages
	atlassianInterval, atlassianNearInterval = 0, 0
	t.Cleanup(func() {
		atlassianInterval, atlassianNearInterval, maxAtlassianPages = savedInterval, savedNear, savedPages
	})
	catalog := NewCatalog(Endpoints{Atlassian: fake.serve(t)}, Guard{AllowPrivate: true}, S3Options{}, EventsOptions{})
	return kindOf(t, catalog, "atlassian").(*atlassianKind), Source{Secret: atlassianTestToken, Settings: json.RawMessage(settings)}
}

const atlassianBoth = `{"site":"https://acme.atlassian.net","email":"ada@acme.com","jira":{},"confluence":{}}`

func TestAtlassianPrepare(t *testing.T) {
	k := kindOf(t, catalogFor("http://unused"), "atlassian")
	t.Run("normalizes the site, email and keys", func(t *testing.T) {
		for _, site := range []string{"acme", "ACME.atlassian.net", " https://acme.atlassian.net/jira/software/projects/ENG/boards/1?x=1 "} {
			settings := fmt.Sprintf(`{"site":%q,"email":" ada@acme.com ","jira":{"projects":[" eng","OPS","ENG"]},"confluence":{"spaces":["DOCS","~acc-1:2"]}}`, site)
			got, err := k.Prepare(Source{Secret: " " + atlassianTestToken + "\n", Settings: json.RawMessage(settings)})
			want := `{"site":"https://acme.atlassian.net","email":"ada@acme.com","jira":{"projects":["ENG","OPS"]},"confluence":{"spaces":["DOCS","~acc-1:2"]}}`
			if err != nil || string(got) != want {
				t.Fatalf("Prepare(%s) = (%s, %v)", site, got, err)
			}
		}
		got, err := k.Prepare(Source{Secret: atlassianTestToken, Settings: json.RawMessage(`{"site":"acme","email":"ada@acme.com","confluence":{}}`)})
		if err != nil || string(got) != `{"site":"https://acme.atlassian.net","email":"ada@acme.com","confluence":{}}` {
			t.Fatalf("Prepare(Confluence alone) = (%s, %v)", got, err)
		}
	})
	tooMany := make([]string, atlassianMaxKeys+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("P%d", i)
	}
	many, _ := json.Marshal(tooMany)
	for name, c := range map[string]struct{ secret, settings, want string }{
		"a short token":               {"abc", atlassianBoth, "API token"},
		"a token with a space":        {"ATATT3x abcdefghijklmnop", atlassianBoth, "API token"},
		"an unknown setting":          {atlassianTestToken, `{"site":"acme","email":"ada@acme.com","jira":{},"cloud_id":"x"}`, "takes a site"},
		"settings that are no object": {atlassianTestToken, `[]`, "takes a site"},
		"no site":                     {atlassianTestToken, `{"email":"ada@acme.com","jira":{}}`, "Cloud site"},
		"http":                        {atlassianTestToken, `{"site":"http://acme.atlassian.net","email":"ada@acme.com","jira":{}}`, "Cloud site"},
		"another domain":              {atlassianTestToken, `{"site":"https://acme.example.com","email":"ada@acme.com","jira":{}}`, "Cloud sites only"},
		"a lookalike domain":          {atlassianTestToken, `{"site":"https://acme.atlassian.net.evil.com","email":"ada@acme.com","jira":{}}`, "Cloud sites only"},
		"a port":                      {atlassianTestToken, `{"site":"https://acme.atlassian.net:8443","email":"ada@acme.com","jira":{}}`, "Cloud site"},
		"a user in the URL":           {atlassianTestToken, `{"site":"https://u:p@acme.atlassian.net","email":"ada@acme.com","jira":{}}`, "Cloud site"},
		"a name ending in a dash":     {atlassianTestToken, `{"site":"acme-","email":"ada@acme.com","jira":{}}`, "Cloud sites only"},
		"a nested site":               {atlassianTestToken, `{"site":"a.b.atlassian.net","email":"ada@acme.com","jira":{}}`, "Cloud sites only"},
		"no email":                    {atlassianTestToken, `{"site":"acme","jira":{}}`, "email"},
		"a named email":               {atlassianTestToken, `{"site":"acme","email":"Ada <ada@acme.com>","jira":{}}`, "email"},
		"neither product":             {atlassianTestToken, `{"site":"acme","email":"ada@acme.com"}`, "Jira, Confluence or both"},
		"a bad project key":           {atlassianTestToken, `{"site":"acme","email":"ada@acme.com","jira":{"projects":["1ENG"]}}`, "not a Jira project key"},
		"a bad space key":             {atlassianTestToken, `{"site":"acme","email":"ada@acme.com","confluence":{"spaces":["my space"]}}`, "not a Confluence space key"},
		"too many projects":           {atlassianTestToken, `{"site":"acme","email":"ada@acme.com","jira":{"projects":` + string(many) + `}}`, "at most 100"},
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			_, err := k.Prepare(Source{Secret: c.secret, Settings: json.RawMessage(c.settings)})
			var invalidErr *InvalidError
			if !errors.As(err, &invalidErr) || !strings.Contains(invalidErr.Message, c.want) {
				t.Fatalf("Prepare error = %v, want an InvalidError saying %q", err, c.want)
			}
		})
	}
	t.Run("targets the site and hints the token", func(t *testing.T) {
		target, err := k.(Targeted).Target(json.RawMessage(atlassianBoth))
		if err != nil || target != atlassianTestSite || k.Hint(atlassianTestToken) != "…cdef" {
			t.Fatalf("target = (%q, %v), hint = %q", target, err, k.Hint(atlassianTestToken))
		}
		if _, err := k.(Targeted).Target(json.RawMessage(`{}`)); err == nil {
			t.Fatal("Target read settings without a site")
		}
	})
	t.Run("streams Confluence's pages only while it is on", func(t *testing.T) {
		dk := k.(DocumentKind)
		if s := dk.Streams(Source{Settings: json.RawMessage(atlassianBoth)}); len(s) != 1 || s[0].Name != "pages" || s[0].Format != Markdown {
			t.Fatalf("streams = %+v", s)
		}
		if s := dk.Streams(Source{Settings: json.RawMessage(`{"site":"https://acme.atlassian.net","email":"a@b.c","jira":{}}`)}); s != nil {
			t.Fatalf("streams without Confluence = %+v", s)
		}
	})
}

func TestAtlassianDiscover(t *testing.T) {
	t.Run("lists both products' tables and their foreign keys", func(t *testing.T) {
		fake := newAtlassianFake()
		k, src := atlassianTest(t, fake, atlassianBoth)
		d, err := k.Discover(context.Background(), src)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"projects", "issues", "issue_comments", "issue_links", "users", "spaces", "pages"}
		if names := tableNames(d); !slices.Equal(names, want) || len(d.Unavailable) != 0 {
			t.Fatalf("tables = %v, unavailable = %v", names, d.Unavailable)
		}
		if pages := findTable(t, d, "pages"); len(pages.ForeignKeys) != 4 || pages.PrimaryKey[0] != "page_id" ||
			pages.ForeignKeys[2] != foreignKey("author_id", "users", "account_id") {
			t.Fatalf("pages = %+v", pages)
		}
		if issues := findTable(t, d, "issues"); len(issues.ForeignKeys) != 5 {
			t.Fatalf("issues = %+v", issues)
		}
	})
	t.Run("says why what the account can't read is unavailable", func(t *testing.T) {
		fake := newAtlassianFake()
		fake.status["GET /rest/api/3/users/search"] = http.StatusForbidden
		k, src := atlassianTest(t, fake, `{"site":"https://acme.atlassian.net","email":"ada@acme.com","jira":{"projects":["ENG","OPS"]},
			"confluence":{"spaces":["DOCS","HR"]}}`)
		d, err := k.Discover(context.Background(), src)
		if err != nil {
			t.Fatal(err)
		}
		want := "[{Jira project OPS the account can't browse it, or no project has this key} " +
			"{users give the account the Browse users and groups global permission} " +
			"{Confluence space HR the account can't view it, or no space has this key}]"
		if fmt.Sprint(d.Unavailable) != want || slices.Contains(tableNames(d), "users") {
			t.Fatalf("tables = %v, unavailable = %v", tableNames(d), d.Unavailable)
		}
		// Without users, nothing joins them.
		if pages := findTable(t, d, "pages"); len(pages.ForeignKeys) != 2 {
			t.Fatalf("pages = %+v", pages)
		}
	})
	t.Run("leaves out a product the account has no access to", func(t *testing.T) {
		fake := newAtlassianFake()
		fake.status["GET /rest/api/3/myself"] = http.StatusNotFound
		k, src := atlassianTest(t, fake, atlassianBoth)
		d, err := k.Discover(context.Background(), src)
		if err != nil || !slices.Equal(tableNames(d), []string{"spaces", "pages"}) || len(d.Unavailable) != 5 ||
			d.Unavailable[1] != (Unavailable{Name: "issues", Reason: "this account has no access to Jira on this site"}) {
			t.Fatalf("Discover = (%v, %v, %v)", tableNames(d), d.Unavailable, err)
		}
	})
	t.Run("refuses a site where the account reads neither product", func(t *testing.T) {
		fake := newAtlassianFake()
		fake.status["GET /rest/api/3/myself"] = http.StatusForbidden
		fake.status["GET /wiki/api/v2/spaces"] = http.StatusNotFound
		k, src := atlassianTest(t, fake, atlassianBoth)
		_, err := k.Discover(context.Background(), src)
		var refusedErr *RefusedError
		if !errors.As(err, &refusedErr) || !strings.Contains(refusedErr.Message, "neither Jira nor Confluence on https://acme.atlassian.net") {
			t.Fatalf("Discover error = %v", err)
		}
	})
	t.Run("reports a rejected email and token as a rejected credential", func(t *testing.T) {
		fake := newAtlassianFake()
		k, src := atlassianTest(t, fake, `{"site":"https://acme.atlassian.net","email":"grace@acme.com","confluence":{}}`)
		_, err := k.Discover(context.Background(), src)
		var refusedErr *RefusedError
		var authErr *AuthError
		if !errors.As(err, &refusedErr) || !errors.As(err, &authErr) || authErr.Provider != "Atlassian" ||
			!strings.Contains(refusedErr.Message, "rejected this email and API token") {
			t.Fatalf("Discover error = %v", err)
		}
	})
	t.Run("reports a rejected token as a rejected credential with either product alone", func(t *testing.T) {
		for _, products := range []string{`"jira":{}`, `"confluence":{}`} {
			fake := newAtlassianFake()
			k, src := atlassianTest(t, fake, `{"site":"https://acme.atlassian.net","email":"ada@acme.com",`+products+`}`)
			src.Secret = "ATATT3xFfGF0-revoked_token"
			_, err := k.Discover(context.Background(), src)
			var authErr *AuthError
			if !errors.As(err, &authErr) {
				t.Fatalf("%s: Discover error = %v", products, err)
			}
			if took := fake.took(); len(took) != 1 || took["GET /rest/api/3/myself"] != 1 {
				t.Fatalf("%s: requests = %v; nothing but /myself should be asked", products, took)
			}
		}
	})
	t.Run("words a failure with Atlassian's messages", func(t *testing.T) {
		fake := newAtlassianFake()
		fake.status["GET /rest/api/3/myself"] = http.StatusBadRequest
		k, src := atlassianTest(t, fake, atlassianBoth)
		_, err := k.Discover(context.Background(), src)
		if err == nil || !strings.Contains(err.Error(), "HTTP 400 for /rest/api/3/myself: Forced by the test.") {
			t.Fatalf("Discover error = %v", err)
		}
	})
	t.Run("refuses settings it can't read", func(t *testing.T) {
		k, src := atlassianTest(t, newAtlassianFake(), `{"jira":{}}`)
		if _, err := k.Discover(context.Background(), src); err == nil {
			t.Fatal("Discover read settings without a site")
		}
	})
}

// atlassianSync reads tables through SyncPass with docs, returning each
// table's rows.
func atlassianSync(t *testing.T, k *atlassianKind, src Source, docs DocumentWriter, tables ...string) (map[string][]map[string]any, error) {
	t.Helper()
	rows := map[string]RowWriter{}
	sinks := map[string]*rowSink{}
	var asked []Table
	for _, name := range tables {
		sinks[name] = &rowSink{}
		rows[name] = sinks[name]
		asked = append(asked, Table{Name: name})
	}
	_, err := k.SyncPass(context.Background(), src, asked, rows, docs)
	out := map[string][]map[string]any{}
	for name, s := range sinks {
		out[name] = s.rows
	}
	return out, err
}

func TestAtlassianSync(t *testing.T) {
	t.Run("reads every table, paging each list to its end", func(t *testing.T) {
		fake := newAtlassianFake()
		fake.projects = append(fake.projects, fakeProject("10001", "OPS"), fakeProject("10002", "WEB"))
		k, src := atlassianTest(t, fake, atlassianBoth)
		docs := &googleDocs{}
		got, err := atlassianSync(t, k, src, docs, "projects", "issues", "issue_comments", "issue_links", "users", "spaces", "pages")
		if err != nil {
			t.Fatal(err)
		}
		for table, n := range map[string]int{"projects": 3, "issues": 3, "issue_comments": 4, "issue_links": 1, "users": 2, "spaces": 2, "pages": 3} {
			if len(got[table]) != n {
				t.Errorf("%s = %d rows, want %d: %v", table, len(got[table]), n, got[table])
			}
		}
		took := fake.took()
		// Three pages of projects (two a page), two of issues, users until an
		// empty page, the one issue with more comments than embedded paged.
		if took["GET /rest/api/3/project/search"] != 2 || took["POST /rest/api/3/search/jql"] != 2 ||
			took["GET /rest/api/3/users/search"] != 3 || took["GET /rest/api/3/issue/102/comment"] != 2 ||
			took["GET /rest/api/3/issue/101/comment"] != 0 || took["GET /wiki/api/v2/pages"] != 2 || took["GET /wiki/api/v2/spaces"] != 1 {
			t.Fatalf("requests = %v", took)
		}
		if jql := fake.searches[0]["jql"]; jql != "project in (10000,10001,10002) ORDER BY created ASC" || fake.searches[1]["nextPageToken"] != "2" {
			t.Fatalf("searches = %v", fake.searches)
		}
		issue := got["issues"][1]
		want := map[string]any{"issue_id": "102", "key": "ENG-2", "project_id": "10000", "project_key": "ENG", "type": "Bug",
			"status": "In Progress", "status_category": "In Progress", "priority": "High", "summary": "Summary of ENG-2",
			"description": "Fix @Ada", "assignee_id": "acc-ada", "reporter_id": "acc-grace", "creator_id": "acc-grace",
			"labels": []any{"backend"}, "components": []any{"API"}, "fix_versions": []any{"1.0"}, "parent_id": "9", "parent_key": "ENG-9",
			"resolution": nil, "created_at": "2026-10-01T09:00:00Z", "updated_at": "2026-10-04T10:00:00Z", "resolved_at": nil,
			"due_date": "2026-11-30", "url": "https://acme.atlassian.net/browse/ENG-2",
			// Custom fields by name: Status (customfield_9000) came first,
			// so the issues table's own status and the later Status take
			// a suffix of their ids; a name with no ASCII is "field".
			"story_points": 5.0, "sprint": []any{"Sprint 1"}, "tier": "Gold / Plus", "notes": "Notes", "reviewer": "acc-grace",
			"status__" + suffixOf("customfield_10060"): "plain"}
		if fmt.Sprint(issue) != fmt.Sprint(want) {
			t.Fatalf("issue = %v\nwant    %v", issue, want)
		}
		if comments := got["issue_comments"]; comments[0]["body"] != "First" || comments[3]["comment_id"] != "c4" ||
			comments[3]["issue_id"] != "102" || comments[3]["created_at"] != "2026-10-02T09:00:00Z" {
			t.Fatalf("comments = %v", comments)
		}
		link := map[string]any{"link_id": "500", "type": "Blocks", "outward": "blocks", "inward": "is blocked by",
			"from_issue_id": "102", "from_issue_key": "ENG-2", "to_issue_id": "101", "to_issue_key": "ENG-1"}
		if fmt.Sprint(got["issue_links"][0]) != fmt.Sprint(link) {
			t.Fatalf("links = %v", got["issue_links"])
		}
		users := got["users"]
		if users[0]["email"] != "ada@acme.com" || users[1]["email"] != nil || users[1]["display_name"] != "Grace" {
			t.Fatalf("users = %v", users)
		}
		project := got["projects"][0]
		if project["lead_id"] != "acc-ada" || project["category"] != "Product" || project["url"] != "https://acme.atlassian.net/browse/ENG" {
			t.Fatalf("project = %v", project)
		}
		if page := got["pages"][1]; page["page_id"] != "p2" || page["version"] != 4.0 || page["parent_id"] != nil ||
			page["url"] != "https://acme.atlassian.net/wiki/spaces/DOCS/pages/p2/Page" || page["modified_at"] != "2026-10-08T10:00:00Z" {
			t.Fatalf("page = %v", page)
		}
		if space := got["spaces"][1]; space["key"] != "~acc-ada" || space["url"] != "https://acme.atlassian.net/wiki/spaces/~acc-ada" {
			t.Fatalf("space = %v", space)
		}
		// Documents newest first; the blank page has none.
		if fmt.Sprint(docs.offers) != "[pages p3 1|1 pages p2 1|4 pages p1 1|2]" || fmt.Sprint(docs.drops) != "[p3]" || len(docs.puts) != 2 {
			t.Fatalf("offers = %v, drops = %v, puts = %d", docs.offers, docs.drops, len(docs.puts))
		}
		runbook := docs.puts[0]
		wantText := "# Runbook\n\n## Deploy\n\n```bash\nmake deploy && echo \"<done>\"\n```\n"
		if runbook.ExternalID != "p2" || runbook.Version != "1|4" || string(runbook.Text) != wantText || runbook.Title != "Runbook" ||
			runbook.URL != "https://acme.atlassian.net/wiki/spaces/DOCS/pages/p2/Page" || !runbook.At.Equal(time.Date(2026, 10, 8, 10, 0, 0, 0, time.UTC)) {
			t.Fatalf("runbook = %+v, text %q", runbook, runbook.Text)
		}
	})
	t.Run("reads only the projects and spaces the settings name", func(t *testing.T) {
		fake := newAtlassianFake()
		fake.projects = append(fake.projects, fakeProject("10001", "OPS"))
		k, src := atlassianTest(t, fake, `{"site":"https://acme.atlassian.net","email":"ada@acme.com","jira":{"projects":["OPS"]},
			"confluence":{"spaces":["DOCS"]}}`)
		got, err := atlassianSync(t, k, src, noDocuments{}, "projects", "issues", "spaces", "pages")
		if err != nil {
			t.Fatal(err)
		}
		if len(got["projects"]) != 1 || got["projects"][0]["key"] != "OPS" || len(got["spaces"]) != 1 ||
			fake.searches[0]["jql"] != "project in (10001) ORDER BY created ASC" || !strings.Contains(fake.lists[0], "space-id=1&") {
			t.Fatalf("projects = %v, spaces = %v, searches = %v, lists = %v", got["projects"], got["spaces"], fake.searches, fake.lists)
		}
	})
	t.Run("reads an empty site without searching", func(t *testing.T) {
		fake := &atlassianFake{fields: `[]`, status: map[string]int{}, limited: map[string]int{}, asked: map[string]int{}}
		k, src := atlassianTest(t, fake, atlassianBoth)
		got, err := atlassianSync(t, k, src, &googleDocs{}, "projects", "issues", "issue_comments", "issue_links", "users", "spaces", "pages")
		if err != nil {
			t.Fatal(err)
		}
		for table, rows := range got {
			if len(rows) != 0 {
				t.Errorf("%s = %v", table, rows)
			}
		}
		if took := fake.took(); took["POST /rest/api/3/search/jql"] != 0 || took["GET /rest/api/3/field"] != 0 {
			t.Fatalf("requests = %v", took)
		}
	})
	t.Run("asks for no body the stream doesn't want", func(t *testing.T) {
		fake := newAtlassianFake()
		k, src := atlassianTest(t, fake, atlassianBoth)
		docs := &googleDocs{held: map[string]string{"pages p1": "1|2", "pages p2": "1|4", "pages p3": "1|1"}}
		if _, err := atlassianSync(t, k, src, docs, "pages"); err != nil {
			t.Fatal(err)
		}
		if took := fake.took(); took["GET /wiki/api/v2/pages/p2"] != 0 || len(docs.puts) != 0 {
			t.Fatalf("requests = %v, puts = %v", took, docs.puts)
		}
	})
	t.Run("drops the document of a page gone or denied before its body is read", func(t *testing.T) {
		fake := newAtlassianFake()
		delete(fake.bodies, "p1")
		fake.status["GET /wiki/api/v2/pages/p2"] = http.StatusForbidden
		k, src := atlassianTest(t, fake, atlassianBoth)
		docs := &googleDocs{}
		if _, err := atlassianSync(t, k, src, docs, "pages"); err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(docs.drops) != "[p3 p2 p1]" || len(docs.puts) != 0 {
			t.Fatalf("drops = %v, puts = %v", docs.drops, docs.puts)
		}
	})
	t.Run("waits out a rate limit as Atlassian asks", func(t *testing.T) {
		fake := newAtlassianFake()
		fake.limited["GET /rest/api/3/users/search"] = 2
		k, src := atlassianTest(t, fake, atlassianBoth)
		var waits []string
		retryBackoff = func(_ int, retryAfter string) time.Duration {
			waits = append(waits, retryAfter)
			return 0
		}
		got, err := atlassianSync(t, k, src, noDocuments{}, "users")
		if err != nil || len(got["users"]) != 2 || fmt.Sprint(waits) != "[3 3]" {
			t.Fatalf("users = %v, err = %v, waits = %v", got["users"], err, waits)
		}
	})
	t.Run("fails once the rate limit outlasts its retries", func(t *testing.T) {
		fake := newAtlassianFake()
		fake.limited["GET /rest/api/3/users/search"] = maxRetries + 1
		k, src := atlassianTest(t, fake, atlassianBoth)
		if _, err := atlassianSync(t, k, src, noDocuments{}, "users"); err == nil || !strings.Contains(err.Error(), "HTTP 429") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("slows down once Atlassian says the account is near its limit", func(t *testing.T) {
		fake := newAtlassianFake()
		fake.near = true
		k, _ := atlassianTest(t, fake, atlassianBoth)
		atlassianNearInterval = time.Hour
		c, err := k.client(AtlassianSettings{Site: atlassianTestSite, Email: atlassianTestEmail}, atlassianTestToken)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := c.do(context.Background(), http.MethodGet, "/rest/api/3/myself", nil, nil); err != nil || c.pace.Limit() != rate.Every(time.Hour) {
			t.Fatalf("limit = %v, err = %v", c.pace.Limit(), err)
		}
	})
	// A rejected token reads as an account that sees nothing everywhere
	// but /myself: a read that listed first would publish empty tables.
	t.Run("refuses a rejected token before it lists anything", func(t *testing.T) {
		fake := newAtlassianFake()
		k, src := atlassianTest(t, fake, atlassianBoth)
		src.Secret = "ATATT3xFfGF0-revoked_token"
		got, err := atlassianSync(t, k, src, &googleDocs{}, "projects", "issues", "spaces", "pages")
		var authErr *AuthError
		if !errors.As(err, &authErr) {
			t.Fatalf("err = %v", err)
		}
		for table, rows := range got {
			if len(rows) != 0 {
				t.Errorf("%s = %v", table, rows)
			}
		}
		if took := fake.took(); len(took) != 1 || took["GET /rest/api/3/myself"] != 1 {
			t.Fatalf("requests = %v", took)
		}
	})
	// Jira lists no projects to an account without Jira, as it lists none
	// to anyone signed out: a read would publish its tables empty.
	t.Run("refuses an account that lost Jira before it lists anything", func(t *testing.T) {
		fake := newAtlassianFake()
		fake.status["GET /rest/api/3/myself"] = http.StatusForbidden
		fake.projects = nil
		k, src := atlassianTest(t, fake, atlassianBoth)
		got, err := atlassianSync(t, k, src, &googleDocs{}, "projects", "issues", "spaces", "pages")
		var refusedErr *RefusedError
		if !errors.As(err, &refusedErr) || refusedErr.Message != "this account has no access to Jira on https://acme.atlassian.net any more; "+
			"give it Jira back, or edit the connection to read Confluence alone" {
			t.Fatalf("err = %v", err)
		}
		for table, rows := range got {
			if len(rows) != 0 {
				t.Errorf("%s = %v", table, rows)
			}
		}
		if took := fake.took(); len(took) != 1 || took["GET /rest/api/3/myself"] != 1 {
			t.Fatalf("requests = %v", took)
		}

		// A connector that reads Confluence alone doesn't need Jira.
		k, src = atlassianTest(t, fake, `{"site":"https://acme.atlassian.net","email":"ada@acme.com","confluence":{}}`)
		if got, err := atlassianSync(t, k, src, noDocuments{}, "spaces"); err != nil || len(got["spaces"]) != 2 {
			t.Fatalf("spaces = %v, err = %v", got["spaces"], err)
		}
	})
	t.Run("refuses a table the settings don't read", func(t *testing.T) {
		k, src := atlassianTest(t, newAtlassianFake(), `{"site":"https://acme.atlassian.net","email":"ada@acme.com","jira":{}}`)
		if _, err := k.Sync(context.Background(), src, Table{Name: "pages"}, &rowSink{}); err == nil || !strings.Contains(err.Error(), `no table "pages"`) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("reads one table through Sync", func(t *testing.T) {
		k, src := atlassianTest(t, newAtlassianFake(), atlassianBoth)
		sink := &rowSink{}
		if _, err := k.Sync(context.Background(), src, Table{Name: "issue_links"}, sink); err != nil || len(sink.rows) != 1 {
			t.Fatalf("rows = %v, err = %v", sink.rows, err)
		}
	})
	t.Run("fails a read that runs past its pages", func(t *testing.T) {
		fake := newAtlassianFake()
		k, src := atlassianTest(t, fake, atlassianBoth)
		maxAtlassianPages = 1
		for _, table := range []string{"projects", "issues", "users", "spaces", "issue_comments"} {
			fake.projects = []string{fakeProject("1", "A"), fakeProject("2", "B"), fakeProject("3", "C")}
			if table != "projects" {
				fake.projects = fake.projects[:1]
			}
			if table == "spaces" {
				fake.spaces = append(fake.spaces, fakeSpace("3", "C"))
			}
			if _, err := atlassianSync(t, k, src, noDocuments{}, table); err == nil || !strings.Contains(err.Error(), "more than 1 pages") {
				t.Errorf("%s: err = %v", table, err)
			}
		}
	})
}

// suffixOf is the suffix notionSuffixed gives a name for id.
func suffixOf(id string) string {
	taken := map[string]bool{}
	return strings.TrimPrefix(notionSuffixed(taken, "", id), "__")
}

func TestAtlassianSyncRefusesMalformedAnswers(t *testing.T) {
	for name, c := range map[string]struct {
		table string
		edit  func(f *atlassianFake)
		want  string
	}{
		"a project without its key":    {"projects", func(f *atlassianFake) { f.projects = []string{`{"id":"1"}`} }, "without its id or key"},
		"an issue without its fields":  {"issues", func(f *atlassianFake) { f.issues = []string{`{"id":"1","key":"A-1"}`} }, "without its id, key or fields"},
		"a comment without its id":     {"issue_comments", func(f *atlassianFake) { f.issues = []string{fakeIssue("1", "A-1", "x", `{"body":"x"}`, 1, "")} }, "a comment without its id"},
		"a user without its accountId": {"users", func(f *atlassianFake) { f.users = []string{`{"displayName":"Ada"}`} }, "without its accountId"},
		"a space without its key":      {"spaces", func(f *atlassianFake) { f.spaces = []string{`{"id":"1"}`} }, "without its id or key"},
		"a page without its version":   {"pages", func(f *atlassianFake) { f.pages = []string{`{"id":"p1","title":"x"}`} }, "without its id or version"},
		"fields that are no list":      {"issues", func(f *atlassianFake) { f.fields = `{}` }, "decode atlassian /rest/api/3/field"},
	} {
		t.Run("fails "+name, func(t *testing.T) {
			fake := newAtlassianFake()
			c.edit(fake)
			k, src := atlassianTest(t, fake, atlassianBoth)
			_, err := atlassianSync(t, k, src, &googleDocs{}, c.table)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
	for name, c := range map[string]struct{ path, body, table, want string }{
		"a project page without isLast": {"/rest/api/3/project/search", `{"values":[]}`, "projects", "without its values or isLast"},
		"a search page without issues":  {"/rest/api/3/search/jql", `{"isLast":true}`, "issues", "a page without its issues"},
		"a comment page without them":   {"/rest/api/3/issue/102/comment", `{"total":3}`, "issue_comments", "a page without its comments"},
		"a list page without results":   {"/wiki/api/v2/spaces", `{"_links":{}}`, "spaces", "a page without its results"},
		"a next link off the list":      {"/wiki/api/v2/spaces", `{"results":[],"_links":{"next":"https://evil.example/wiki/api/v2/spaces"}}`, "spaces", "a next link off the list"},
		"a next link to another list":   {"/wiki/api/v2/spaces", `{"results":[],"_links":{"next":"/wiki/api/v2/pages?cursor=1"}}`, "spaces", "a next link off the list"},
		"a body without its storage":    {"/wiki/api/v2/pages/p2", `{"body":{}}`, "pages", "without its storage body"},
		"users that are no list":        {"/rest/api/3/users/search", `{"values":[]}`, "users", "decode atlassian /rest/api/3/users/search"},
	} {
		t.Run("fails "+name, func(t *testing.T) {
			fake := newAtlassianFake()
			fake.raw = map[string]string{c.path: c.body}
			k, src := atlassianTest(t, fake, atlassianBoth)
			_, err := atlassianSync(t, k, src, &googleDocs{}, c.table)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
}

// atlassianChanges is a ChangeWriter that logs each change, keeps the rows
// upserted, and takes documents as googleDocs.
type atlassianChanges struct {
	googleDocs
	log    []string
	rows   map[string][]map[string]any
	resets map[string]string
}

var atlassianRowKeys = map[string]string{"issues": "issue_id", "issue_comments": "comment_id", "issue_links": "link_id", "pages": "page_id"}

func (c *atlassianChanges) Upsert(table string, row map[string]any) error {
	b, err := json.Marshal(row)
	if err != nil {
		return err
	}
	return c.UpsertJSON(table, b)
}

func (c *atlassianChanges) UpsertJSON(table string, b []byte) error {
	var row map[string]any
	if err := json.Unmarshal(b, &row); err != nil {
		return err
	}
	if c.rows == nil {
		c.rows = map[string][]map[string]any{}
	}
	c.rows[table] = append(c.rows[table], row)
	c.log = append(c.log, fmt.Sprint("upsert ", table, " ", row[atlassianRowKeys[table]]))
	return nil
}

func (c *atlassianChanges) Delete(table string, key map[string]any) error {
	c.log = append(c.log, fmt.Sprint("delete ", table, " ", key))
	return nil
}

func (c *atlassianChanges) DeleteWhere(table, column string, value any) error {
	c.log = append(c.log, fmt.Sprintf("cascade %s %s=%v", table, column, value))
	return nil
}

func (c *atlassianChanges) Reset(table, reason string) {
	if c.resets == nil {
		c.resets = map[string]string{}
	}
	c.resets[table] = reason
}

var atlassianJQLSince = regexp.MustCompile(`^project in \(10000\) AND updated >= "-(\d+)m" ORDER BY updated ASC$`)

func TestAtlassianChanges(t *testing.T) {
	tables := []Table{{Name: "projects"}, {Name: "issues"}, {Name: "issue_comments"}, {Name: "issue_links"}, {Name: "users"},
		{Name: "spaces"}, {Name: "pages"}}
	t.Run("follows issues and pages, and reads the rest in full", func(t *testing.T) {
		k, _ := atlassianTest(t, newAtlassianFake(), atlassianBoth)
		for _, table := range tables {
			want := CaptureFull
			if atlassianFollowed[table.Name] {
				want = CaptureCursor
			}
			if got := k.Capture(Source{}, table.Name); got != want {
				t.Errorf("Capture(%s) = %s", table.Name, got)
			}
		}
	})
	t.Run("starts from now, less the overlap", func(t *testing.T) {
		k, src := atlassianTest(t, newAtlassianFake(), atlassianBoth)
		start, err := k.Start(context.Background(), src, tables[1:2])
		var c atlassianCursor
		if err != nil || json.Unmarshal(start.Cursor, &c) != nil || !slices.Equal(c.Tables, []string{"issues"}) ||
			time.Since(c.Since) < ChangeOverlap || time.Since(c.Since) > ChangeOverlap+time.Minute {
			t.Fatalf("start = %s, %v", start.Cursor, err)
		}
	})
	// Each chunk of projects measures its window when it searches: one
	// measured before the first would start after the cursor by the time a
	// later chunk searched, and miss what changed in between.
	t.Run("measures each chunk's window when it searches", func(t *testing.T) {
		fake := newAtlassianFake()
		k, src := atlassianTest(t, fake, atlassianBoth)
		since := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
		clock := since.Add(30 * time.Minute)
		saved := atlassianNow
		atlassianNow = func() time.Time {
			now := clock
			clock = clock.Add(20 * time.Minute) // each chunk's search takes 20 minutes
			return now
		}
		t.Cleanup(func() { atlassianNow = saved })
		s, err := k.settings(src)
		if err != nil {
			t.Fatal(err)
		}
		c, err := k.client(s, src.Secret)
		if err != nil {
			t.Fatal(err)
		}
		projects := make([]jiraProject, jiraProjectChunk+1)
		for i := range projects {
			projects[i] = jiraProject{id: strconv.Itoa(10000 + i), key: fmt.Sprintf("P%d", i)}
		}
		err = c.jiraSearch(context.Background(), projects, since, "updated ASC", nil, func(jiraIssue) error { return nil })
		if err != nil || len(fake.searches) < 2 {
			t.Fatalf("searches = %d, %v", len(fake.searches), err)
		}
		var windows []string
		for _, search := range fake.searches {
			if search["nextPageToken"] == nil {
				m := regexp.MustCompile(`updated >= "-(\d+)m"`).FindStringSubmatch(fmt.Sprint(search["jql"]))
				windows = append(windows, m[1])
			}
		}
		if !slices.Equal(windows, []string{"31", "51"}) {
			t.Fatalf("windows = %v", windows)
		}
	})

	t.Run("writes what changed since the cursor and moves it", func(t *testing.T) {
		fake := newAtlassianFake()
		k, src := atlassianTest(t, fake, atlassianBoth)
		since := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
		cursor, _ := atlassianCursorAt(since, tables)
		w := &atlassianChanges{googleDocs: googleDocs{held: map[string]string{"pages p2": "1|3"}}}
		next, err := k.Changes(context.Background(), src, tables, cursor, w)
		if err != nil {
			t.Fatal(err)
		}
		var moved atlassianCursor
		if json.Unmarshal(next, &moved) != nil || !moved.Since.After(since) || len(moved.Tables) != len(tables) {
			t.Fatalf("next = %s", next)
		}
		m := atlassianJQLSince.FindStringSubmatch(fmt.Sprint(fake.searches[0]["jql"]))
		if m == nil {
			t.Fatalf("jql = %v", fake.searches[0]["jql"])
		}
		if minutes, _ := strconv.Atoi(m[1]); time.Duration(minutes)*time.Minute < time.Since(since) {
			t.Fatalf("the search reaches back %s minutes, less than the cursor", m[1])
		}
		want := []string{
			"upsert issues 101", "cascade issue_comments issue_id=101", "upsert issue_comments c1",
			"cascade issue_links from_issue_id=101", "cascade issue_links to_issue_id=101", "upsert issue_links 500",
			"upsert issues 102", "cascade issue_comments issue_id=102", "upsert issue_comments c2", "upsert issue_comments c3",
			"upsert issue_comments c4", "cascade issue_links from_issue_id=102", "cascade issue_links to_issue_id=102", "upsert issue_links 500",
			"upsert issues 103", "cascade issue_comments issue_id=103", "cascade issue_links from_issue_id=103", "cascade issue_links to_issue_id=103",
			// Pages edited since the cursor, newest first; p1 is older.
			"upsert pages p3", "upsert pages p2",
		}
		if !slices.Equal(w.log, want) {
			t.Fatalf("log = %q", w.log)
		}
		if fmt.Sprint(w.offers) != "[pages p3 1|1 pages p2 1|4]" || len(w.puts) != 1 || w.puts[0].ExternalID != "p2" || fmt.Sprint(w.drops) != "[p3]" {
			t.Fatalf("offers = %v, puts = %v, drops = %v", w.offers, w.puts, w.drops)
		}
		// The trash's list, then two of the edits' list, which stops at the cursor.
		if took := fake.took(); took["GET /wiki/api/v2/pages"] != 3 {
			t.Fatalf("requests = %v; the page list should stop at the cursor", took)
		}
	})
	t.Run("stops a page list at the cursor", func(t *testing.T) {
		fake := newAtlassianFake()
		k, src := atlassianTest(t, fake, `{"site":"https://acme.atlassian.net","email":"ada@acme.com","confluence":{}}`)
		cursor, _ := atlassianCursorAt(time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC), tables[5:])
		w := &atlassianChanges{}
		if _, err := k.Changes(context.Background(), src, tables[5:], cursor, w); err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(w.log) != "[upsert pages p3]" {
			t.Fatalf("log = %v", w.log)
		}
		if took := fake.took(); took["GET /wiki/api/v2/pages"] != 2 || took["POST /rest/api/3/search/jql"] != 0 {
			t.Fatalf("requests = %v", took)
		}
	})
	t.Run("resets a table the cursor doesn't follow", func(t *testing.T) {
		fake := newAtlassianFake()
		k, src := atlassianTest(t, fake, atlassianBoth)
		cursor, _ := atlassianCursorAt(time.Now(), tables[:1])
		w := &atlassianChanges{}
		if _, err := k.Changes(context.Background(), src, tables[:3], cursor, w); err != nil {
			t.Fatal(err)
		}
		if len(w.resets) != 2 || w.resets["issues"] != "the table has no change cursor yet" || len(w.log) != 0 {
			t.Fatalf("resets = %v, log = %v", w.resets, w.log)
		}
	})
	for name, cursor := range map[string]string{"undecodable": `[`, "without its time": `{"tables":["issues"]}`} {
		t.Run("expires a cursor "+name, func(t *testing.T) {
			k, src := atlassianTest(t, newAtlassianFake(), atlassianBoth)
			if _, err := k.Changes(context.Background(), src, tables, json.RawMessage(cursor), &atlassianChanges{}); !errors.Is(err, ErrCursorExpired) {
				t.Fatalf("err = %v", err)
			}
		})
	}
	t.Run("reads nothing of a site without projects", func(t *testing.T) {
		fake := newAtlassianFake()
		fake.projects = nil
		k, src := atlassianTest(t, fake, `{"site":"https://acme.atlassian.net","email":"ada@acme.com","jira":{}}`)
		cursor, _ := atlassianCursorAt(time.Now(), tables[:5])
		w := &atlassianChanges{}
		if _, err := k.Changes(context.Background(), src, tables[:5], cursor, w); err != nil || len(w.log) != 0 {
			t.Fatalf("log = %v, err = %v", w.log, err)
		}
		if took := fake.took(); took["POST /rest/api/3/search/jql"] != 0 || took["GET /rest/api/3/field"] != 0 {
			t.Fatalf("requests = %v", took)
		}
	})
	t.Run("fails when a changed page's body can't be read", func(t *testing.T) {
		fake := newAtlassianFake()
		fake.status["GET /wiki/api/v2/pages/p3"] = http.StatusBadRequest
		k, src := atlassianTest(t, fake, atlassianBoth)
		cursor, _ := atlassianCursorAt(time.Now().Add(-24*time.Hour*365), tables[5:])
		if _, err := k.Changes(context.Background(), src, tables[5:], cursor, &atlassianChanges{}); err == nil ||
			!strings.Contains(err.Error(), "HTTP 400 for /wiki/api/v2/pages/p3") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("refuses an account that lost Jira before it reads a change", func(t *testing.T) {
		fake := newAtlassianFake()
		fake.status["GET /rest/api/3/myself"] = http.StatusNotFound
		fake.projects = nil
		k, src := atlassianTest(t, fake, atlassianBoth)
		cursor, _ := atlassianCursorAt(time.Now().Add(-time.Hour), tables)
		w := &atlassianChanges{}
		_, err := k.Changes(context.Background(), src, tables, cursor, w)
		var refusedErr *RefusedError
		if !errors.As(err, &refusedErr) || !strings.Contains(refusedErr.Message, "no access to Jira") || len(w.log) != 0 || len(w.offers) != 0 {
			t.Fatalf("err = %v, log = %v, offers = %v", err, w.log, w.offers)
		}
		if took := fake.took(); len(took) != 1 {
			t.Fatalf("requests = %v", took)
		}
	})
	// Trashing or restoring a page makes no new version: the change read
	// lists the whole trash, deleting each page newly in it before the edits
	// are written, and reads again by id the pages that left it.
	t.Run("deletes the pages in the trash", func(t *testing.T) {
		fake := newAtlassianFake()
		trashed := strings.Replace(fakePage("p0", "1", "Old", 3, "2026-01-01T10:00:00.000Z"), `"status":"current"`, `"status":"trashed"`, 1)
		fake.trash = []string{trashed, `{"id":"p9","status":"deleted"}`, `{"id":"p3","status":"trashed"}`}
		k, src := atlassianTest(t, fake, `{"site":"https://acme.atlassian.net","email":"ada@acme.com","confluence":{"spaces":["DOCS"]}}`)
		cursor, _ := atlassianCursorAt(time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC), tables[5:])
		w := &atlassianChanges{}
		next, err := k.Changes(context.Background(), src, tables[5:], cursor, w)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"delete pages map[page_id:p0]", "delete pages map[page_id:p9]", "delete pages map[page_id:p3]", "upsert pages p3"}
		if !slices.Equal(w.log, want) {
			t.Fatalf("log = %q", w.log)
		}
		if len(fake.lists) != 3 || !strings.Contains(fake.lists[0], "space-id=1") || !strings.Contains(fake.lists[0], "status=trashed%2Cdeleted") {
			t.Fatalf("lists = %q", fake.lists)
		}
		var moved atlassianCursor
		if json.Unmarshal(next, &moved) != nil || fmt.Sprint(moved.Trashed) != "[p0 p9 p3]" {
			t.Fatalf("next = %s", next)
		}

		// The same trash again changes nothing: the pages table's change
		// set stays empty, so the syncer keeps its snapshot.
		w = &atlassianChanges{}
		if next, err = k.Changes(context.Background(), src, tables[5:], next, w); err != nil || len(w.log) != 0 {
			t.Fatalf("log = %q, err = %v", w.log, err)
		}
		// p0 is restored, as it was, and p7 trashed: p7 is deleted, and p0,
		// whose version is older than the cursor, is written again with its
		// document.
		fake.trash = []string{`{"id":"p9","status":"deleted"}`, `{"id":"p3","status":"trashed"}`, `{"id":"p7","status":"trashed"}`}
		fake.pages = append(fake.pages, fakePage("p0", "1", "Old", 3, "2026-01-01T10:00:00.000Z"))
		fake.bodies["p0"] = `<p>Back from the trash</p>`
		w = &atlassianChanges{}
		if next, err = k.Changes(context.Background(), src, tables[5:], next, w); err != nil ||
			fmt.Sprint(w.log) != "[delete pages map[page_id:p7] upsert pages p0]" {
			t.Fatalf("log = %q, err = %v", w.log, err)
		}
		if len(w.puts) != 1 || w.puts[0].ExternalID != "p0" || !strings.Contains(string(w.puts[0].Text), "Back from the trash") {
			t.Fatalf("puts = %+v", w.puts)
		}
		if last := fake.lists[len(fake.lists)-1]; !strings.Contains(last, "id=p0&") || !strings.Contains(last, "status=current") {
			t.Fatalf("lists = %q", fake.lists)
		}
		// p0 is trashed again, so it is deleted again.
		fake.pages = fake.pages[:3]
		fake.trash = append(fake.trash, trashed)
		w = &atlassianChanges{}
		if _, err = k.Changes(context.Background(), src, tables[5:], next, w); err != nil || fmt.Sprint(w.log) != "[delete pages map[page_id:p0]]" {
			t.Fatalf("log = %q, err = %v", w.log, err)
		}

		fake.trash = []string{`{"status":"trashed"}`}
		if _, err := k.Changes(context.Background(), src, tables[5:], cursor, &atlassianChanges{}); err == nil ||
			!strings.Contains(err.Error(), "a trashed page without its id") {
			t.Fatalf("err = %v", err)
		}
	})
	// A page restored is written again only when it is current in the
	// spaces read, once, and a page purged from the trash isn't written.
	t.Run("writes the pages restored from the trash", func(t *testing.T) {
		fake := newAtlassianFake()
		fake.trash = []string{`{"id":"p6","status":"trashed"}`}
		fake.pages = append(fake.pages, fakePage("p0", "1", "Old", 3, "2026-01-01T10:00:00.000Z"))
		fake.bodies["p0"] = `<p>Back from the trash</p>`
		k, src := atlassianTest(t, fake, `{"site":"https://acme.atlassian.net","email":"ada@acme.com","confluence":{"spaces":["DOCS"]}}`)
		// p0 is restored, p1 too but in a space not read, p2 restored and
		// edited since, p5 purged, and p6 still in the trash.
		cursor, _ := atlassianCursorWith(time.Date(2026, 10, 8, 9, 0, 0, 0, time.UTC), tables[5:],
			confluenceTrash{kept: []string{"p0", "p1", "p2", "p5", "p6"}, digest: "before"})
		w := &atlassianChanges{}
		next, err := k.Changes(context.Background(), src, tables[5:], cursor, w)
		if err != nil || fmt.Sprint(w.log) != "[upsert pages p3 upsert pages p2 upsert pages p0]" {
			t.Fatalf("log = %q, err = %v", w.log, err)
		}
		if last := fake.lists[len(fake.lists)-1]; !strings.Contains(last, "id=p0%2Cp1%2Cp5&") {
			t.Fatalf("lists = %q", fake.lists)
		}
		var moved atlassianCursor
		if json.Unmarshal(next, &moved) != nil || fmt.Sprint(moved.Trashed) != "[p6]" || moved.TrashDigest != confluenceTrashDigest([]string{"p6"}) {
			t.Fatalf("next = %s", next)
		}
	})
	// A trash larger than the cursor keeps is deleted again only once it
	// changes: the same pages listed in any order change nothing.
	t.Run("deletes the pages past what the cursor keeps once the trash changes", func(t *testing.T) {
		kept := atlassianTrashedKept
		atlassianTrashedKept = 2
		t.Cleanup(func() { atlassianTrashedKept = kept })
		fake := newAtlassianFake()
		fake.trash = []string{`{"id":"p7","status":"trashed"}`, `{"id":"p8","status":"trashed"}`, `{"id":"p9","status":"deleted"}`}
		k, src := atlassianTest(t, fake, `{"site":"https://acme.atlassian.net","email":"ada@acme.com","confluence":{}}`)
		cursor, _ := atlassianCursorAt(time.Now(), tables[5:])
		w := &atlassianChanges{}
		next, err := k.Changes(context.Background(), src, tables[5:], cursor, w)
		if err != nil || len(w.log) != 3 {
			t.Fatalf("log = %q, err = %v", w.log, err)
		}
		slices.Reverse(fake.trash)
		w = &atlassianChanges{}
		if next, err = k.Changes(context.Background(), src, tables[5:], next, w); err != nil || len(w.log) != 0 {
			t.Fatalf("log = %q, err = %v", w.log, err)
		}
		// The cursor keeps p9 and p8 now: p7, past them, is deleted again.
		fake.trash = append(fake.trash, `{"id":"p6","status":"trashed"}`)
		w = &atlassianChanges{}
		if next, err = k.Changes(context.Background(), src, tables[5:], next, w); err != nil ||
			fmt.Sprint(w.log) != "[delete pages map[page_id:p7] delete pages map[page_id:p6]]" {
			t.Fatalf("log = %q, err = %v", w.log, err)
		}
		w = &atlassianChanges{}
		if _, err := k.Changes(context.Background(), src, tables[5:], next, w); err != nil || len(w.log) != 0 {
			t.Fatalf("log = %q, err = %v", w.log, err)
		}
	})
	t.Run("refuses a rejected token before it reads a change", func(t *testing.T) {
		fake := newAtlassianFake()
		k, src := atlassianTest(t, fake, atlassianBoth)
		src.Secret = "ATATT3xFfGF0-revoked_token"
		cursor, _ := atlassianCursorAt(time.Now().Add(-time.Hour), tables)
		w := &atlassianChanges{}
		_, err := k.Changes(context.Background(), src, tables, cursor, w)
		var authErr *AuthError
		if !errors.As(err, &authErr) || len(w.log) != 0 || len(w.offers) != 0 {
			t.Fatalf("err = %v, log = %v, offers = %v", err, w.log, w.offers)
		}
	})
	t.Run("fails with the source's refusal", func(t *testing.T) {
		fake := newAtlassianFake()
		fake.status["POST /rest/api/3/search/jql"] = http.StatusBadRequest
		k, src := atlassianTest(t, fake, atlassianBoth)
		cursor, _ := atlassianCursorAt(time.Now(), tables)
		if _, err := k.Changes(context.Background(), src, tables, cursor, &atlassianChanges{}); err == nil ||
			!strings.Contains(err.Error(), "HTTP 400 for /rest/api/3/search/jql: Forced by the test.") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestAtlassianRefusal(t *testing.T) {
	for name, c := range map[string]struct {
		body string
		want string
	}{
		"Jira's messages and field errors": {`{"errorMessages":["Bad JQL."],"errors":{"jql":"unknown field","b":"two"}}`,
			"Atlassian returned HTTP 400 for /x: Bad JQL.; b: two; jql: unknown field"},
		"Confluence's errors": {`{"errors":[{"status":400,"code":"INVALID","title":"Invalid cursor","detail":"cursor expired"},
			{"title":"Bad limit"}]}`, "Atlassian returned HTTP 400 for /x: cursor expired; Bad limit"},
		"a gateway's message": {`{"message":"Rate limited"}`, "Atlassian returned HTTP 400 for /x: Rate limited"},
		"nothing to say":      {`<html>`, "Atlassian returned HTTP 400 for /x; try again"},
	} {
		t.Run(name, func(t *testing.T) {
			var refusedErr *RefusedError
			if err := atlassianRefusal(http.StatusBadRequest, []byte(c.body), "/x"); !errors.As(err, &refusedErr) || refusedErr.Message != c.want {
				t.Fatalf("refusal = %v", err)
			}
		})
	}
}

func TestConfluencePageURL(t *testing.T) {
	p := &confluencePage{ID: "12 3"}
	if got := p.url(atlassianTestSite); got != "https://acme.atlassian.net/wiki/pages/viewpage.action?pageId=12+3" {
		t.Fatalf("url = %s", got)
	}
}
