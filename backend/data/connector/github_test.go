package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const githubTestToken = "github_pat_11ABCDEFG0123456789_abcdefghijklmnopqrstuvwxyz"

func githubSource(t *testing.T, settings string) Source {
	t.Helper()
	prepared, err := kindOf(t, catalogFor("http://unused"), "github").Prepare(Source{Secret: githubTestToken, Settings: json.RawMessage(settings)})
	if err != nil {
		t.Fatal(err)
	}
	return Source{Secret: githubTestToken, Settings: prepared}
}

// githubPages serves a list as GitHub does: 100 a page, the next one named by
// a cursor in the Link header, no page number taken past lastNumbered (0:
// every one), and the rows under field where the list is an object's.
func githubPages(t *testing.T, w http.ResponseWriter, r *http.Request, rows []string, lastNumbered int, field string) {
	t.Helper()
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	if after := q.Get("after"); lastNumbered > 0 && page > lastNumbered && after != fmt.Sprintf("c%d", page) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		return
	}
	if start := (page - 1) * 100; start+100 < len(rows) {
		q.Set("page", strconv.Itoa(page+1))
		q.Set("after", fmt.Sprintf("c%d", page+1))
		w.Header().Set("Link", fmt.Sprintf(`<http://%s%s?%s>; rel="next", <http://%s%s?page=1>; rel="first"`, r.Host, r.URL.Path, q.Encode(), r.Host, r.URL.Path))
	}
	body := "[" + strings.Join(rows[min((page-1)*100, len(rows)):min(page*100, len(rows))], ",") + "]"
	if field != "" {
		body = fmt.Sprintf(`{"total_count":%d,%q:%s}`, len(rows), field, body)
	}
	_, _ = w.Write([]byte(body))
}

// manyRepos is GitHub with repositories acme/r001 on, listed at a path, each
// pushed to later than the one before; pushed moves one to the front, and
// read counts the requests of each repository.
type manyRepos struct {
	url    string
	mu     sync.Mutex
	pushed map[int]string
	read   map[string]int
	lists  int
}

func manyGitHubRepos(t *testing.T, count int, listedAt, field string) *manyRepos {
	t.Helper()
	m := &manyRepos{pushed: map[int]string{}, read: map[string]int{}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		switch {
		case r.URL.Path == "/user":
			_, _ = w.Write([]byte(`{"login":"ada-l","id":583231}`))
		case r.URL.Path == "/user/installations":
			_, _ = w.Write([]byte(`{"total_count":1,"installations":[{"id":7}]}`))
		case r.URL.Path == listedAt:
			if r.URL.Query().Get("page") == "1" {
				m.lists++
			}
			var rows []string
			for i := 1; i <= count; i++ {
				at := m.pushed[i]
				if at == "" {
					at = time.Date(2026, 1, 1, 0, i, 0, 0, time.UTC).Format(time.RFC3339)
				}
				rows = append(rows, fmt.Sprintf(`{"id":%d,"full_name":"acme/r%03d","pushed_at":%q}`, i, i, at))
			}
			githubPages(t, w, r, rows, 0, field)
		case strings.HasPrefix(r.URL.Path, "/repos/acme/r"):
			m.read[strings.Split(r.URL.Path, "/")[3]]++
			_, _ = w.Write([]byte(`[]`))
		default:
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	m.url = server.URL
	return m
}

func TestGitHubConnector(t *testing.T) {
	t.Run("rejects something that is not a github token", func(t *testing.T) {
		_, err := kindOf(t, catalogFor("http://unused"), "github").Prepare(Source{Secret: "sk_live_abc"})
		var invalidErr *InvalidError
		if !errors.As(err, &invalidErr) {
			t.Fatalf("Prepare error = %v, want InvalidError", err)
		}
	})
	t.Run("keeps each repository once and defaults review days", func(t *testing.T) {
		settings := githubSource(t, `{"repos":[" acme/api ","Acme/API","acme/web"]}`).Settings
		if string(settings) != `{"repos":["acme/api","acme/web"],"review_days":90}` {
			t.Fatalf("settings = %s", settings)
		}
	})
	t.Run("refuses a repository not written as owner/name", func(t *testing.T) {
		_, err := kindOf(t, catalogFor("http://unused"), "github").Prepare(Source{Secret: githubTestToken, Settings: json.RawMessage(`{"repos":["api"]}`)})
		var invalidErr *InvalidError
		if !errors.As(err, &invalidErr) {
			t.Fatalf("Prepare error = %v, want InvalidError", err)
		}
	})
	t.Run("refuses review days past a year", func(t *testing.T) {
		_, err := kindOf(t, catalogFor("http://unused"), "github").Prepare(Source{Secret: githubTestToken, Settings: json.RawMessage(`{"review_days":400}`)})
		var invalidErr *InvalidError
		if !errors.As(err, &invalidErr) {
			t.Fatalf("Prepare error = %v, want InvalidError", err)
		}
	})
	// A fine-grained token reads pull requests under their own permission; without it they are reported, not fatal.
	t.Run("reports objects the token's permissions leave out", func(t *testing.T) {
		api := newAPIServer(t, map[string]int{"/repos/acme/api/pulls": http.StatusForbidden},
			map[string]string{"/repos/acme/api": `{"id":1,"full_name":"acme/api"}`})
		d, err := kindOf(t, catalogFor(api.url), "github").Discover(context.Background(), githubSource(t, `{"repos":["acme/api"]}`))
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(d.Unavailable, []Unavailable{{Name: "pull_requests"}, {Name: "pull_request_reviews"}}) {
			t.Fatalf("unavailable = %v", d.Unavailable)
		}
		issues := findTable(t, d, "issues")
		if !slices.Equal(issues.PrimaryKey, []string{"issue_key"}) || len(issues.ForeignKeys) != 4 ||
			issues.ForeignKeys[3] != (ForeignKey{Column: "parent_issue_key", ReferencedTable: "issues", ReferencedColumn: "issue_key"}) {
			t.Fatalf("issues = %+v", issues)
		}
		comments := findTable(t, d, "issue_comments")
		if comments.ForeignKeys[0] != (ForeignKey{Column: "issue_key", ReferencedTable: "issues", ReferencedColumn: "issue_key"}) {
			t.Fatalf("issue_comments = %+v", comments)
		}
	})
	// GitHub answers 410 for the issues of a repository that turned them
	// off: a setting of that repository, not the token's permission, so the
	// first repository's must not take issues away from every other.
	t.Run("reads issues when the first repository turned them off", func(t *testing.T) {
		api := newAPIServer(t, map[string]int{"/repos/acme/docs/issues": http.StatusGone, "/repos/acme/docs/issues/comments": http.StatusGone},
			map[string]string{"/repos/acme/docs": `{"id":1,"full_name":"acme/docs"}`, "/repos/acme/web": `{"id":2,"full_name":"acme/web"}`,
				"/repos/acme/docs/issues": `{"message":"Issues are disabled"}`, "/repos/acme/docs/issues/comments": `{"message":"Issues are disabled"}`})
		d, err := kindOf(t, catalogFor(api.url), "github").Discover(context.Background(), githubSource(t, `{"repos":["acme/docs","acme/web"]}`))
		if err != nil {
			t.Fatal(err)
		}
		if len(d.Unavailable) != 0 || !slices.Contains(tableNames(d), "issues") || !slices.Contains(tableNames(d), "issue_comments") {
			t.Fatalf("tables = %v, unavailable = %v", tableNames(d), d.Unavailable)
		}
	})
	t.Run("refuses a chosen repository the token cannot read", func(t *testing.T) {
		api := newAPIServer(t, map[string]int{"/repos/acme/secret": http.StatusNotFound}, nil)
		_, err := kindOf(t, catalogFor(api.url), "github").Discover(context.Background(), githubSource(t, `{"repos":["acme/secret"]}`))
		var invalidErr *InvalidError
		if !errors.As(err, &invalidErr) || !strings.Contains(invalidErr.Message, "acme/secret") {
			t.Fatalf("Discover error = %v, want InvalidError naming the repository", err)
		}
	})
	// Without a list, a token that reads more repositories than one connector
	// syncs reads the ones pushed to last, on whichever page they list, and
	// says what it leaves out.
	t.Run("reads the repositories pushed to last when the token reads too many", func(t *testing.T) {
		api := manyGitHubRepos(t, 250, "/user/repos", "")
		k := kindOf(t, catalogFor(api.url), "github").(*githubKind)
		src := githubSource(t, `{}`)
		d, err := k.Discover(context.Background(), src)
		if err != nil {
			t.Fatal(err)
		}
		if len(d.Tables) != 8 || len(d.Warnings) != 1 || !strings.Contains(d.Warnings[0], "can read 250 repositories") ||
			!strings.Contains(d.Warnings[0], "the 100 pushed to last") {
			t.Fatalf("tables = %v, warnings = %q", tableNames(d), d.Warnings)
		}
		_, repos, err := k.resolve(context.Background(), src)
		if err != nil || len(repos) != 100 || repos[0].FullName != "acme/r151" || repos[99].FullName != "acme/r250" {
			t.Fatalf("read %d repositories from %v, %v", len(repos), repos[:1], err)
		}
	})
	t.Run("says nothing of repositories when the token reads them all", func(t *testing.T) {
		d, err := kindOf(t, catalogFor(manyGitHubRepos(t, 100, "/user/repos", "").url), "github").Discover(context.Background(), githubSource(t, `{}`))
		if err != nil || len(d.Warnings) != 0 {
			t.Fatalf("warnings = %q, %v", d.Warnings, err)
		}
	})
	// A spent rate limit answers 403; it must read as a wait, not as a missing permission.
	t.Run("reports a spent rate limit with its reset time", func(t *testing.T) {
		noBackoff(t)
		reset := time.Date(2026, 10, 21, 14, 5, 0, 0, time.UTC)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", fmt.Sprint(reset.Unix()))
			w.WriteHeader(http.StatusForbidden)
		}))
		t.Cleanup(server.Close)
		_, err := kindOf(t, catalogFor(server.URL), "github").Discover(context.Background(), githubSource(t, `{"repos":["acme/api"]}`))
		var refusedErr *RefusedError
		if !errors.As(err, &refusedErr) || !strings.Contains(refusedErr.Message, "resets at 14:05 UTC") {
			t.Fatalf("Discover error = %v, want the reset time", err)
		}
	})
	// A secondary limit that outlasts the retries is refused for a later retry; marking
	// the table unavailable would fail the sync for good.
	for name, limit := range map[string]func(http.ResponseWriter){
		"with Retry-After": func(w http.ResponseWriter) {
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusForbidden)
		},
		"by its message": func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"You have exceeded a secondary rate limit."}`))
		},
	} {
		t.Run("refuses a secondary rate limit announced "+name, func(t *testing.T) {
			noBackoff(t)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/acme/api":
					_, _ = w.Write([]byte(`{"id":1,"full_name":"acme/api"}`))
				case "/repos/acme/api/pulls":
					limit(w)
				default:
					_, _ = w.Write([]byte(`[]`))
				}
			}))
			t.Cleanup(server.Close)
			_, err := kindOf(t, catalogFor(server.URL), "github").Discover(context.Background(), githubSource(t, `{"repos":["acme/api"]}`))
			var refusedErr *RefusedError
			if !errors.As(err, &refusedErr) || !strings.Contains(refusedErr.Message, "limiting how fast") {
				t.Fatalf("Discover error = %v, want a secondary rate limit", err)
			}
		})
	}
}

func TestGitHubSync(t *testing.T) {
	repo := func(*http.Request) (int, string) { return http.StatusOK, `{"id":1,"full_name":"acme/api"}` }

	// A repository's issues take no page number past 10,000 of them, only the
	// cursor in the Link header; a pull request also lists as an issue.
	t.Run("pages issues past GitHub's last page number and keys them by repository and number", func(t *testing.T) {
		rows := make([]string, 0, 300)
		for i := 1; i < 300; i++ {
			rows = append(rows, fmt.Sprintf(`{"id":%d,"number":%d,"title":"t"}`, 1000+i, i))
		}
		rows = append(rows, `{"id":2000,"number":300,"title":"Fix login","comments_url":"x","html_url":"h",
			"user":{"id":7,"login":"ada"},"labels":[{"id":3,"name":"bug"}],"milestone":{"id":9},
			"assignees":[{"login":"bob"}],"pull_request":{"url":"x"},"parent_issue_url":"https://api.github.com/repos/acme/api/issues/7"}`)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/repos/acme/api" {
				_, _ = w.Write([]byte(`{"id":1,"full_name":"acme/api"}`))
				return
			}
			if r.URL.Path != "/repos/acme/api/issues" || r.URL.Query().Get("state") != "all" {
				t.Errorf("request = %s", r.URL)
			}
			githubPages(t, w, r, rows, 1, "")
		}))
		t.Cleanup(server.Close)
		url := server.URL
		sink := &rowSink{}
		if _, err := kindOf(t, catalogFor(url), "github").Sync(context.Background(), githubSource(t, `{"repos":["acme/api"]}`), Table{Name: "issues"}, sink); err != nil {
			t.Fatal(err)
		}
		if len(sink.rows) != 300 {
			t.Fatalf("rows = %d", len(sink.rows))
		}
		last := sink.rows[299]
		want := map[string]any{
			"issue_key": "1#300", "issue_id": 2000.0, "repository_id": 1.0, "number": 300.0, "title": "Fix login",
			"html_url": "h", "user_id": 7.0, "user_login": "ada", "label_ids": []any{3.0}, "label_names": []any{"bug"},
			"milestone_id": 9.0, "assignee_logins": []any{"bob"}, "is_pull_request": true, "parent_issue_key": "1#7",
		}
		if fmt.Sprint(last) != fmt.Sprint(want) {
			t.Fatalf("row = %v", last)
		}
	})
	t.Run("ties a comment to its issue through the issue url", func(t *testing.T) {
		url := routeServer(t, map[string]func(*http.Request) (int, string){
			"/repos/acme/api": repo,
			"/repos/acme/api/issues/comments": func(*http.Request) (int, string) {
				return http.StatusOK, `[{"id":5,"issue_url":"https://api.github.com/repos/acme/api/issues/42","body":"+1","user":{"id":7,"login":"ada"}}]`
			},
		})
		sink := &rowSink{}
		if _, err := kindOf(t, catalogFor(url), "github").Sync(context.Background(), githubSource(t, `{"repos":["acme/api"]}`), Table{Name: "issue_comments"}, sink); err != nil {
			t.Fatal(err)
		}
		if len(sink.rows) != 1 || sink.rows[0]["issue_key"] != "1#42" || sink.rows[0]["comment_id"] != 5.0 {
			t.Fatalf("rows = %v", sink.rows)
		}
	})
	t.Run("never follows a next page off GitHub", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/repos/acme/api" {
				_, _ = w.Write([]byte(`{"id":1,"full_name":"acme/api"}`))
				return
			}
			w.Header().Set("Link", `<https://elsewhere.example/issues?page=2>; rel="next"`)
			_, _ = w.Write([]byte(`[{"id":1,"number":1}]`))
		}))
		t.Cleanup(server.Close)
		_, err := kindOf(t, catalogFor(server.URL), "github").Sync(context.Background(), githubSource(t, `{"repos":["acme/api"]}`), Table{Name: "issues"}, &rowSink{})
		if err == nil || !strings.Contains(err.Error(), "another host") {
			t.Fatalf("Sync error = %v, want a link off GitHub refused", err)
		}
	})
	// GitHub refuses comments past page 300 whatever the cursor, so a full read
	// lists them by update time, and holds each once though two pages meet on it.
	t.Run("reads every comment once without turning past a page", func(t *testing.T) {
		start := time.Date(2026, 10, 1, 8, 0, 0, 0, time.UTC)
		url := routeServer(t, map[string]func(*http.Request) (int, string){
			"/repos/acme/api": repo,
			"/repos/acme/api/issues/comments": func(r *http.Request) (int, string) {
				q := r.URL.Query()
				since, err := time.Parse(time.RFC3339, q.Get("since"))
				if err != nil || q.Get("sort") != "updated" || q.Get("direction") != "asc" {
					t.Errorf("query = %s", r.URL.RawQuery)
				}
				if q.Get("page") != "1" {
					return http.StatusUnprocessableEntity, `{"message":"pagination is limited for this resource"}`
				}
				var rows []string
				for i := 0; i < 450 && len(rows) < 100; i++ {
					if at := start.Add(time.Duration(i) * time.Second); !at.Before(since) {
						rows = append(rows, fmt.Sprintf(`{"id":%d,"updated_at":%q,"issue_url":"https://api.github.com/repos/acme/api/issues/1"}`, i+1, at.Format(time.RFC3339)))
					}
				}
				return http.StatusOK, "[" + strings.Join(rows, ",") + "]"
			},
		})
		sink := &rowSink{}
		if _, err := kindOf(t, catalogFor(url), "github").Sync(context.Background(), githubSource(t, `{"repos":["acme/api"]}`), Table{Name: "issue_comments"}, sink); err != nil {
			t.Fatal(err)
		}
		ids := map[any]bool{}
		for _, row := range sink.rows {
			ids[row["comment_id"]] = true
		}
		if len(sink.rows) != 450 || len(ids) != 450 {
			t.Fatalf("wrote %d rows of %d comments, want 450 of 450", len(sink.rows), len(ids))
		}
	})
	// Reviews are listed per pull request, so only recently updated ones are read.
	t.Run("reads reviews of pull requests updated within review days", func(t *testing.T) {
		recent, old := time.Now().Add(-24*time.Hour).Format(time.RFC3339), time.Now().AddDate(0, 0, -40).Format(time.RFC3339)
		url := routeServer(t, map[string]func(*http.Request) (int, string){
			"/repos/acme/api": repo,
			"/repos/acme/api/pulls": func(r *http.Request) (int, string) {
				if r.URL.Query().Get("sort") != "updated" || r.URL.Query().Get("direction") != "desc" {
					t.Errorf("query = %s", r.URL.RawQuery)
				}
				return http.StatusOK, fmt.Sprintf(`[{"number":8,"updated_at":%q},{"number":3,"updated_at":%q}]`, recent, old)
			},
			"/repos/acme/api/pulls/8/reviews": func(*http.Request) (int, string) {
				return http.StatusOK, `[{"id":11,"state":"APPROVED","user":{"id":7,"login":"ada"},"pull_request_url":"x"}]`
			},
		})
		sink := &rowSink{}
		if _, err := kindOf(t, catalogFor(url), "github").Sync(context.Background(), githubSource(t, `{"repos":["acme/api"],"review_days":30}`), Table{Name: "pull_request_reviews"}, sink); err != nil {
			t.Fatal(err)
		}
		want := []map[string]any{{"review_id": 11.0, "issue_key": "1#8", "repository_id": 1.0, "state": "APPROVED", "user_id": 7.0, "user_login": "ada"}}
		if fmt.Sprint(sink.rows) != fmt.Sprint(want) {
			t.Fatalf("rows = %v", sink.rows)
		}
	})
	t.Run("lists no issues for a repository that turned them off", func(t *testing.T) {
		url := routeServer(t, map[string]func(*http.Request) (int, string){
			"/repos/acme/api":        repo,
			"/repos/acme/api/issues": func(*http.Request) (int, string) { return http.StatusGone, `{"message":"Issues are disabled"}` },
		})
		sink := &rowSink{}
		if _, err := kindOf(t, catalogFor(url), "github").Sync(context.Background(), githubSource(t, `{"repos":["acme/api"]}`), Table{Name: "issues"}, sink); err != nil {
			t.Fatal(err)
		}
		if len(sink.rows) != 0 {
			t.Fatalf("rows = %v", sink.rows)
		}
	})
	t.Run("writes a person assignable in two repositories once", func(t *testing.T) {
		assignees := func(*http.Request) (int, string) { return http.StatusOK, `[{"id":7,"login":"ada","avatar_url":"x"}]` }
		url := routeServer(t, map[string]func(*http.Request) (int, string){
			"/repos/acme/api":           repo,
			"/repos/acme/web":           func(*http.Request) (int, string) { return http.StatusOK, `{"id":2,"full_name":"acme/web"}` },
			"/repos/acme/api/assignees": assignees,
			"/repos/acme/web/assignees": assignees,
		})
		sink := &rowSink{}
		if _, err := kindOf(t, catalogFor(url), "github").Sync(context.Background(), githubSource(t, `{"repos":["acme/api","acme/web"]}`), Table{Name: "users"}, sink); err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(sink.rows) != fmt.Sprint([]map[string]any{{"user_id": 7.0, "login": "ada"}}) {
			t.Fatalf("rows = %v", sink.rows)
		}
	})
	// GitHub answers a renamed repository's old name with a redirect to its id.
	t.Run("follows a renamed repository to its new name", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("/repos/acme/old", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/repositories/1", http.StatusMovedPermanently)
		})
		mux.HandleFunc("/repositories/1", func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+githubTestToken {
				t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
			}
			_, _ = w.Write([]byte(`{"id":1,"full_name":"acme/new"}`))
		})
		mux.HandleFunc("/repos/acme/new/labels", func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`[{"id":3,"name":"bug"}]`))
		})
		server := httptest.NewServer(mux)
		t.Cleanup(server.Close)
		sink := &rowSink{}
		if _, err := kindOf(t, catalogFor(server.URL), "github").Sync(context.Background(), githubSource(t, `{"repos":["acme/old"]}`), Table{Name: "labels"}, sink); err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(sink.rows) != fmt.Sprint([]map[string]any{{"label_id": 3.0, "name": "bug", "repository_id": 1.0}}) {
			t.Fatalf("rows = %v", sink.rows)
		}
	})
	t.Run("never follows a redirect to another host", func(t *testing.T) {
		elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			t.Errorf("the token followed a redirect to %s", r.URL)
		}))
		t.Cleanup(elsewhere.Close)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, elsewhere.URL+r.URL.Path, http.StatusMovedPermanently)
		}))
		t.Cleanup(server.Close)
		_, err := kindOf(t, catalogFor(server.URL), "github").Sync(context.Background(), githubSource(t, `{"repos":["acme/api"]}`), Table{Name: "labels"}, &rowSink{})
		var refusedErr *RefusedError
		if !errors.As(err, &refusedErr) {
			t.Fatalf("Sync error = %v, want a refusal", err)
		}
	})
}

// A sub-issue's parent is keyed as issues are, by repository id and number,
// which this repository's row knows only for a parent in it.
func TestGitHubParentKey(t *testing.T) {
	repo := githubRepo{ID: 1, FullName: "acme/api"}
	for parent, want := range map[any]any{
		"https://api.github.com/repos/acme/api/issues/7":  "1#7",
		"https://api.github.com/repos/Acme/API/issues/12": "1#12",
		"https://api.github.com/repos/acme/web/issues/7":  nil,
		"https://api.github.com/repos/acme/api/pulls/7":   nil,
		"https://api.github.com/repos/acme/api/issues/x":  nil,
		nil: nil,
	} {
		if got := githubParentKey(repo, parent); got != want {
			t.Errorf("githubParentKey(%v) = %v, want %v", parent, got, want)
		}
	}
}
