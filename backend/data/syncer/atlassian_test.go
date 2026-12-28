package syncer

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// atlassianSite is an Atlassian Cloud site a test edits between syncs: one
// Jira project's issues by id, each with its comments, and one Confluence
// space's pages by id, and the ids of the pages in its trash. Every list
// fits one page. It counts each page body read, by page id.
type atlassianSite struct {
	mu     sync.Mutex
	issues map[string]atlassianTestIssue
	pages  map[string]atlassianTestPage
	trash  []string
	bodies map[string]int
}

type atlassianTestIssue struct {
	summary, updated string
	comments         []string
}

type atlassianTestPage struct {
	title, modified, body string
	version               int
}

// atlassianSince is the time a change search's "updated >= -Nm" names.
var atlassianSince = regexp.MustCompile(`updated >= "-(\d+)m"`)

func (s *atlassianSite) serve(t *testing.T) string {
	t.Helper()
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte("ada@acme.com:sk_test_abc"))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if r.Header.Get("Authorization") != auth {
			t.Errorf("%s: Authorization = %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		var body string
		switch path := r.URL.Path; {
		case path == "/rest/api/3/myself":
			body = `{"accountId":"acc-ada"}`
		case path == "/rest/api/3/project/search":
			body = `{"values":[{"id":"10000","key":"ENG","name":"Engineering"}],"isLast":true}`
		case path == "/rest/api/3/field":
			body = `[{"id":"customfield_10016","name":"Story Points","custom":true}]`
		case path == "/rest/api/3/users/search":
			body = `[{"accountId":"acc-ada","displayName":"Ada","active":true}]`
			if r.URL.Query().Get("startAt") != "0" && r.URL.Query().Get("maxResults") != "1" {
				body = `[]`
			}
		case path == "/rest/api/3/search/jql":
			var req struct{ JQL string }
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("search: %v", err)
			}
			after := time.Time{}
			if m := atlassianSince.FindStringSubmatch(req.JQL); m != nil {
				minutes, _ := strconv.Atoi(m[1])
				after = time.Now().Add(-time.Duration(minutes) * time.Minute)
			}
			var issues []string
			for _, id := range slices.Sorted(maps.Keys(s.issues)) {
				issue := s.issues[id]
				if updated, _ := time.Parse(time.RFC3339, issue.updated); updated.Before(after) {
					continue
				}
				var comments []string
				for i, c := range issue.comments {
					comments = append(comments, fmt.Sprintf(`{"id":"%s-c%d","author":{"accountId":"acc-ada"},"body":%q,
						"created":"2026-10-01T10:00:00.000+0000"}`, id, i, c))
				}
				issues = append(issues, fmt.Sprintf(`{"id":%q,"key":"ENG-%s","fields":{"summary":%q,"project":{"id":"10000","key":"ENG"},
					"updated":%q,"customfield_10016":3,"comment":{"comments":[%s],"total":%d},"issuelinks":[]}}`,
					id, id, issue.summary, issue.updated, strings.Join(comments, ","), len(comments)))
			}
			body = `{"issues":[` + strings.Join(issues, ",") + `],"isLast":true}`
		case path == "/wiki/api/v2/spaces":
			body = `{"results":[{"id":"1","key":"DOCS","name":"Docs"}],"_links":{}}`
		case path == "/wiki/api/v2/pages" && r.URL.Query().Get("status") == "trashed,deleted":
			var pages []string
			for _, id := range s.trash {
				pages = append(pages, fmt.Sprintf(`{"id":%q,"status":"trashed"}`, id))
			}
			body = `{"results":[` + strings.Join(pages, ",") + `],"_links":{}}`
		case path == "/wiki/api/v2/pages":
			ids := slices.SortedFunc(maps.Keys(s.pages), func(a, b string) int { return strings.Compare(s.pages[b].modified, s.pages[a].modified) })
			if named := r.URL.Query().Get("id"); named != "" {
				ids = slices.DeleteFunc(ids, func(id string) bool { return !slices.Contains(strings.Split(named, ","), id) })
			}
			var pages []string
			for _, id := range ids {
				p := s.pages[id]
				pages = append(pages, fmt.Sprintf(`{"id":%q,"status":"current","title":%q,"spaceId":"1","version":{"number":%d,"createdAt":%q},
					"_links":{"webui":"/spaces/DOCS/pages/%s"}}`, id, p.title, p.version, p.modified, id))
			}
			body = `{"results":[` + strings.Join(pages, ",") + `],"_links":{}}`
		case strings.HasPrefix(path, "/wiki/api/v2/pages/"):
			id := strings.TrimPrefix(path, "/wiki/api/v2/pages/")
			s.bodies[id]++
			body = fmt.Sprintf(`{"id":%q,"body":{"storage":{"value":%q}}}`, id, s.pages[id].body)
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

// read are the page bodies read since the last call, by page id.
func (s *atlassianSite) read() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	read := s.bodies
	s.bodies = map[string]int{}
	return read
}

func (s *atlassianSite) edit(change func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change()
}

// TestAtlassianSyncs runs Atlassian through the syncer on Pro, which
// follows issues, their comments and links, and pages from a first full
// read: the first sync writes every table and a document per page with a
// body; an unchanged sync reads no page body and changes nothing; an
// edited issue, a comment gone and an edited page change their rows and
// the page's document, and a page trashed goes with its document and
// comes back with it once restored; and a full read, as the reconcile
// runs, drops an issue and a page deleted at the source.
func TestAtlassianSyncs(t *testing.T) {
	site := &atlassianSite{bodies: map[string]int{},
		issues: map[string]atlassianTestIssue{
			"1": {"Fix login", "2026-10-01T10:00:00Z", []string{"Seen it", "Fixed"}},
			"2": {"Write docs", "2026-10-02T10:00:00Z", nil},
		},
		pages: map[string]atlassianTestPage{
			"p1": {"Runbook", "2026-10-03T10:00:00Z", `<p>Restart <strong>it</strong>.</p>`, 1},
			"p2": {"Blank", "2026-10-04T10:00:00Z", `<p></p>`, 1},
			"p3": {"Old plan", "2026-09-01T10:00:00Z", `<p>Ship it in May.</p>`, 1},
		}}
	settings := `{"site":"https://acme.atlassian.net","email":"ada@acme.com","jira":{},"confluence":{}}`
	f := newFixture(t, "http://unused", "atlassian", settings, plan{code: "pro"})
	endpoints := connector.DefaultEndpoints()
	endpoints.Atlassian = site.serve(t)
	f.syncer.Catalog = connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})

	res := f.run(t, "sync-1")
	want := []string{"issue_comments", "issue_links", "issues", "pages", "projects", "spaces", "users"}
	if res.Mode != model.ConnectorSyncFull || !slices.Equal(slices.Sorted(maps.Keys(f.store.tables)), want) {
		t.Fatalf("mode = %s, tables = %v", res.Mode, slices.Sorted(maps.Keys(f.store.tables)))
	}
	pages := f.held(t, "pages")
	if len(pages) != 2 || pages["p1"] != "# Runbook\n\nRestart **it**.\n" || pages["p3"] == "" {
		t.Fatalf("pages = %q", pages)
	}
	if set := f.store.setOf("pages"); set == nil || set.Name != "Pages" || set.Owner.ConnectorID != "conn-1" {
		t.Fatalf("pages set = %+v", set)
	}
	for table, want := range map[string][]string{
		"issues":         {`"key":"ENG-1"`, `"story_points":3`, `"summary":"Fix login"`},
		"issue_comments": {`"comment_id":"1-c1"`, `"body":"Fixed"`},
		"pages":          {`"page_id":"p1"`, `"url":"https://acme.atlassian.net/wiki/spaces/DOCS/pages/p1"`},
		"users":          {`"account_id":"acc-ada"`},
		"projects":       {`"key":"ENG"`},
		"spaces":         {`"key":"DOCS"`},
	} {
		rows := strings.Join(f.snapshotRows(t, table), "\n")
		for _, w := range want {
			if !strings.Contains(rows, w) {
				t.Fatalf("%s = %s; want %s", table, rows, w)
			}
		}
	}
	if read := site.read(); fmt.Sprint(read) != "map[p1:1 p2:1 p3:1]" {
		t.Fatalf("bodies read = %v", read)
	}
	kept := f.liveID("pages", "p1")

	// Nothing changed since the cursor: no body is read and nothing changes.
	if res := f.run(t, "sync-2"); res.Mode != model.ConnectorSyncChanges || len(res.Changed) != 0 {
		t.Fatalf("mode = %s, changed = %v", res.Mode, res.Changed)
	}
	if read := site.read(); len(read) != 0 {
		t.Fatalf("bodies read = %v", read)
	}

	// An issue edited with a comment gone, and a page edited, after the
	// cursor, which is the wall clock's; and a page trashed, which keeps
	// its last edit's time.
	later := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	site.edit(func() {
		site.issues["1"] = atlassianTestIssue{"Fix login for good", later, []string{"Seen it"}}
		site.pages["p1"] = atlassianTestPage{"Runbook", later, `<p>Restart it twice.</p>`, 2}
		delete(site.pages, "p3")
		site.trash = []string{"p3"}
	})
	res = f.run(t, "sync-3")
	if res.Mode != model.ConnectorSyncChanges || !slices.Contains(res.Changed, "issues") || !slices.Contains(res.Changed, "issue_comments") ||
		!slices.Contains(res.Changed, "pages") {
		t.Fatalf("mode = %s, changed = %v", res.Mode, res.Changed)
	}
	if read := site.read(); fmt.Sprint(read) != "map[p1:1]" {
		t.Fatalf("bodies read = %v", read)
	}
	if got := f.held(t, "pages")["p1"]; got != "# Runbook\n\nRestart it twice.\n" || f.liveID("pages", "p1") == kept {
		t.Fatalf("p1 = %q", got)
	}
	if _, held := f.held(t, "pages")["p3"]; held || strings.Contains(strings.Join(f.snapshotRows(t, "pages"), "\n"), `"page_id":"p3"`) {
		t.Fatalf("the trashed page stays: %v", f.snapshotRows(t, "pages"))
	}
	comments := f.snapshotRows(t, "issue_comments")
	if len(comments) != 1 || !strings.Contains(comments[0], `"comment_id":"1-c0"`) {
		t.Fatalf("comments = %v", comments)
	}
	if issues := strings.Join(f.snapshotRows(t, "issues"), "\n"); !strings.Contains(issues, "Fix login for good") {
		t.Fatalf("issues = %s", issues)
	}

	// The trashed page restored, as it was: its row and document come
	// back, though its last edit is older than the cursor.
	site.edit(func() {
		site.pages["p3"] = atlassianTestPage{"Old plan", "2026-09-01T10:00:00Z", `<p>Ship it in May.</p>`, 1}
		site.trash = nil
	})
	if res = f.run(t, "sync-4"); res.Mode != model.ConnectorSyncChanges || !slices.Contains(res.Changed, "pages") {
		t.Fatalf("mode = %s, changed = %v", res.Mode, res.Changed)
	}
	if got := f.held(t, "pages")["p3"]; got != "# Old plan\n\nShip it in May.\n" ||
		!strings.Contains(strings.Join(f.snapshotRows(t, "pages"), "\n"), `"page_id":"p3"`) {
		t.Fatalf("p3 = %q, rows = %v", got, f.snapshotRows(t, "pages"))
	}

	// A full read, as the reconcile, drops what the source deleted.
	site.edit(func() {
		delete(site.issues, "2")
		delete(site.pages, "p1")
	})
	full := newSync("sync-5")
	full.Mode = model.ConnectorSyncFull
	if _, err := f.syncer.Run(context.Background(), full); err != nil {
		t.Fatal(err)
	}
	if pages := f.held(t, "pages"); len(pages) != 1 || pages["p3"] == "" {
		t.Fatalf("pages = %q", pages)
	}
	if issues := f.snapshotRows(t, "issues"); len(issues) != 1 {
		t.Fatalf("issues = %v", issues)
	}
}
