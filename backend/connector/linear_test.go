package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

const linearTestKey = "lin_api_0123456789abcdefghij"

// linearServer answers GraphQL posts with answer, given the query and its variables.
func linearServer(t *testing.T, answer func(query string, variables map[string]any) (int, string)) string {
	t.Helper()
	return routeServer(t, map[string]func(*http.Request) (int, string){
		"/graphql": func(r *http.Request) (int, string) {
			if r.Header.Get("Authorization") != linearTestKey {
				t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
			}
			var body struct {
				Query     string         `json:"query"`
				Variables map[string]any `json:"variables"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			return answer(body.Query, body.Variables)
		},
	})
}

func TestLinearConnector(t *testing.T) {
	t.Run("rejects something that is not a linear key", func(t *testing.T) {
		_, err := kindOf(t, catalogFor("http://unused"), "linear").Prepare(Source{Secret: "lin_oauth_abc"})
		var invalidErr *InvalidError
		if !errors.As(err, &invalidErr) {
			t.Fatalf("Prepare error = %v, want InvalidError", err)
		}
	})
	t.Run("lists every object once the key works", func(t *testing.T) {
		url := linearServer(t, func(string, map[string]any) (int, string) {
			return http.StatusOK, `{"data":{"viewer":{"id":"u1"}}}`
		})
		d, err := kindOf(t, catalogFor(url), "linear").Discover(context.Background(), Source{Secret: linearTestKey})
		if err != nil {
			t.Fatal(err)
		}
		if names := tableNames(d); len(names) != 8 || len(d.Unavailable) != 0 {
			t.Fatalf("tables = %v, unavailable = %v", names, d.Unavailable)
		}
		issues := findTable(t, d, "issues")
		if len(issues.ForeignKeys) != 7 || issues.ForeignKeys[2] != (ForeignKey{Column: "assignee_id", ReferencedTable: "users", ReferencedColumn: "user_id"}) {
			t.Fatalf("issues = %+v", issues)
		}
	})
	// Linear answers a bad key with a GraphQL error, not an HTTP 401.
	t.Run("reports a rejected key", func(t *testing.T) {
		url := linearServer(t, func(string, map[string]any) (int, string) {
			return http.StatusBadRequest, `{"errors":[{"message":"Authentication required","extensions":{"code":"AUTHENTICATION_ERROR"}}]}`
		})
		_, err := kindOf(t, catalogFor(url), "linear").Discover(context.Background(), Source{Secret: linearTestKey})
		var refusedErr *RefusedError
		if !errors.As(err, &refusedErr) || !strings.Contains(refusedErr.Message, "rejected this key") {
			t.Fatalf("Discover error = %v, want a rejected key", err)
		}
	})
}

func TestLinearSync(t *testing.T) {
	t.Run("pages issues by cursor and keeps nested ids", func(t *testing.T) {
		var afters []any
		url := linearServer(t, func(query string, variables map[string]any) (int, string) {
			if !strings.Contains(query, "issues(first: 100, after: $after, includeArchived: true, orderBy: createdAt)") {
				t.Errorf("query = %s", query)
			}
			afters = append(afters, variables["after"])
			if variables["after"] == nil {
				return http.StatusOK, `{"data":{"issues":{"nodes":[{"id":"i1","identifier":"ENG-1","labelIds":["l1"],
					"state":{"id":"s1"},"assignee":null,"team":{"id":"t1"}}],"pageInfo":{"hasNextPage":true,"endCursor":"c1"}}}}`
			}
			return http.StatusOK, `{"data":{"issues":{"nodes":[{"id":"i2","identifier":"ENG-2"}],"pageInfo":{"hasNextPage":false,"endCursor":"c2"}}}}`
		})
		sink := &rowSink{}
		if _, err := kindOf(t, catalogFor(url), "linear").Sync(context.Background(), Source{Secret: linearTestKey}, Table{Name: "issues"}, sink); err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(afters) != "[<nil> c1]" || len(sink.rows) != 2 {
			t.Fatalf("afters = %v, rows = %v", afters, sink.rows)
		}
		want := map[string]any{"issue_id": "i1", "identifier": "ENG-1", "label_ids": []any{"l1"},
			"workflow_state_id": "s1", "assignee_id": nil, "team_id": "t1"}
		if fmt.Sprint(sink.rows[0]) != fmt.Sprint(want) {
			t.Fatalf("row = %v", sink.rows[0])
		}
	})
	t.Run("keeps a project's status as its name and type", func(t *testing.T) {
		url := linearServer(t, func(string, map[string]any) (int, string) {
			return http.StatusOK, `{"data":{"projects":{"nodes":[{"id":"p1","status":{"name":"In Progress","type":"started"},"lead":{"id":"u1"}}],
				"pageInfo":{"hasNextPage":false}}}}`
		})
		sink := &rowSink{}
		if _, err := kindOf(t, catalogFor(url), "linear").Sync(context.Background(), Source{Secret: linearTestKey}, Table{Name: "projects"}, sink); err != nil {
			t.Fatal(err)
		}
		want := map[string]any{"project_id": "p1", "status_name": "In Progress", "status_type": "started", "lead_id": "u1"}
		if fmt.Sprint(sink.rows[0]) != fmt.Sprint(want) {
			t.Fatalf("row = %v", sink.rows[0])
		}
	})
	// Ending early on an incomplete page would replace the snapshot with part of the table.
	for name, response := range map[string]string{
		"lacks its connection":                 `{"data":{}}`,
		"lacks its page info":                  `{"data":{"teams":{"nodes":[{"id":"t1"}]}}}`,
		"says more follow but gives no cursor": `{"data":{"teams":{"nodes":[{"id":"t1"}],"pageInfo":{"hasNextPage":true}}}}`,
	} {
		t.Run("fails a page that "+name, func(t *testing.T) {
			url := linearServer(t, func(string, map[string]any) (int, string) { return http.StatusOK, response })
			sink := &rowSink{}
			_, err := kindOf(t, catalogFor(url), "linear").Sync(context.Background(), Source{Secret: linearTestKey}, Table{Name: "teams"}, sink)
			if err == nil || len(sink.rows) != 0 {
				t.Fatalf("Sync error = %v, rows = %v; want a failure before any row", err, sink.rows)
			}
		})
	}
	// Linear answers a spent rate limit with HTTP 429, Retry-After and a
	// RATELIMITED error: it is retried, and once the retries run out the
	// attempt fails with a message the syncer retries on.
	t.Run("retries a rate limit, then reports it spent", func(t *testing.T) {
		noBackoff(t)
		for name, limited := range map[string]int{"retried": 2, "spent": maxRetries + 1} {
			t.Run(name, func(t *testing.T) {
				calls := 0
				url := routeServer(t, map[string]func(*http.Request) (int, string){
					"/graphql": func(*http.Request) (int, string) {
						calls++
						if calls <= limited {
							return http.StatusTooManyRequests, `{"errors":[{"message":"Rate limit exceeded","extensions":{"code":"RATELIMITED"}}]}`
						}
						return http.StatusOK, `{"data":{"teams":{"nodes":[{"id":"t1"}],"pageInfo":{"hasNextPage":false}}}}`
					},
				})
				sink := &rowSink{}
				_, err := kindOf(t, catalogFor(url), "linear").Sync(context.Background(), Source{Secret: linearTestKey}, Table{Name: "teams"}, sink)
				if limited <= maxRetries {
					if err != nil || len(sink.rows) != 1 || calls != limited+1 {
						t.Fatalf("rows = %v, calls = %d, err = %v", sink.rows, calls, err)
					}
					return
				}
				var refusedErr *RefusedError
				if !errors.As(err, &refusedErr) || refusedErr.Message != "this key has used up its Linear rate limit; try again later" ||
					calls != maxRetries+1 || len(sink.rows) != 0 {
					t.Fatalf("calls = %d, Sync error = %v, want a spent rate limit", calls, err)
				}
			})
		}
	})
	// Linear leaves disabled and suspended users out unless asked; they
	// still own issues and comments, so they are read, inactive.
	t.Run("reads disabled users", func(t *testing.T) {
		url := linearServer(t, func(query string, _ map[string]any) (int, string) {
			if !strings.Contains(query, "users(first: 100, after: $after, includeArchived: true, includeDisabled: true, orderBy: createdAt)") {
				t.Errorf("query = %s", query)
			}
			return http.StatusOK, `{"data":{"users":{"nodes":[{"id":"u1","active":true},{"id":"u2","active":false}],"pageInfo":{"hasNextPage":false}}}}`
		})
		sink := &rowSink{}
		if _, err := kindOf(t, catalogFor(url), "linear").Sync(context.Background(), Source{Secret: linearTestKey}, Table{Name: "users"}, sink); err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(sink.rows) != "[map[active:true user_id:u1] map[active:false user_id:u2]]" {
			t.Fatalf("rows = %v", sink.rows)
		}
	})
	// Deleting an issue or project in Linear trashes it: archived, to be
	// purged later. A full read leaves it out, and no row carries trashed.
	t.Run("leaves trashed issues and projects out", func(t *testing.T) {
		for _, table := range []string{"issues", "projects"} {
			root, key := table, map[string]string{"issues": "issue_id", "projects": "project_id"}[table]
			url := linearServer(t, func(query string, _ map[string]any) (int, string) {
				if !strings.Contains(query, " trashed ") {
					t.Errorf("query = %s", query)
				}
				return http.StatusOK, `{"data":{"` + root + `":{"nodes":[{"id":"a","trashed":null},{"id":"b","trashed":true,"archivedAt":"2026-10-21T00:00:00.000Z"},` +
					`{"id":"c","trashed":false}],"pageInfo":{"hasNextPage":false}}}}`
			})
			sink := &rowSink{}
			if _, err := kindOf(t, catalogFor(url), "linear").Sync(context.Background(), Source{Secret: linearTestKey}, Table{Name: table}, sink); err != nil {
				t.Fatal(err)
			}
			if fmt.Sprint(sink.rows) != "[map["+key+":a] map["+key+":c]]" {
				t.Fatalf("%s rows = %v", table, sink.rows)
			}
		}
	})
}
