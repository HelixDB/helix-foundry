package connector

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// The live test reads a real Atlassian Cloud site as Foundry does, and
// edits it through Atlassian's API between reads. It runs only when
// FOUNDRY_LIVE_ATLASSIAN holds the account as JSON:
//
//	{"site": "https://<site>.atlassian.net", "email": "...", "api_token": "..."}
//
// The site holds the seed the connector tests expect: Jira project FTEST
// with issues FTEST-1..15 (comments, two links, the custom select
// "Customer Impact") and Confluence space FTEST with its home page and
// eight pages. The test deletes whatever it creates.

// atlassianLiveAccount is FOUNDRY_LIVE_ATLASSIAN.
type atlassianLiveAccount struct {
	Site     string `json:"site"`
	Email    string `json:"email"`
	APIToken string `json:"api_token"`
}

// atlassianLive edits the live site through Atlassian's API.
type atlassianLive struct {
	account atlassianLiveAccount
	http    *http.Client
}

// call sends method path with body as JSON, decodes the answer into out
// when given, and returns the status.
func (l *atlassianLive) call(t *testing.T, method, path string, body, out any) int {
	t.Helper()
	var payload io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		payload = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, strings.TrimSuffix(l.account.Site, "/")+path, payload)
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth(l.account.Email, l.account.APIToken)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := l.http.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		t.Logf("%s %s: HTTP %d %s", method, path, resp.StatusCode, raw)
		return resp.StatusCode
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("%s %s: decode %s: %v", method, path, raw, err)
		}
	}
	return resp.StatusCode
}

// must is call that fails the test on anything but want.
func (l *atlassianLive) must(t *testing.T, want int, method, path string, body, out any) {
	t.Helper()
	if got := l.call(t, method, path, body, out); got != want {
		t.Fatalf("%s %s: HTTP %d, want %d", method, path, got, want)
	}
}

// adf is text as an Atlassian Document Format paragraph.
func adf(text string) map[string]any {
	return map[string]any{"type": "doc", "version": 1, "content": []any{
		map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": text}}}}}
}

// atlassianEventually retries check until it holds or a minute and a half
// passes: Jira's search and Confluence's lists see an edit a few seconds
// after it is made.
func atlassianEventually(t *testing.T, what string, check func() (bool, string)) {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for {
		ok, why := check()
		if ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: never seen: %s", what, why)
		}
		time.Sleep(5 * time.Second)
	}
}

// checkLiveDocument checks doc against the Document contract the syncer stores by.
func checkLiveDocument(t *testing.T, doc Document) {
	t.Helper()
	printable := func(s string, most int) bool {
		return len(s) >= 1 && len(s) <= most && !strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r > '~' })
	}
	if !printable(doc.ExternalID, 255) || !printable(doc.Version, 128) || doc.At.IsZero() ||
		!strings.HasPrefix(doc.URL, "https://") || len(doc.Text) == 0 || !utf8.Valid(doc.Text) || doc.Title == "" {
		t.Errorf("document breaks the contract: %+v", doc)
	}
}

// liveRows indexes rows by column.
func liveRows(rows []map[string]any, column string) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, row := range rows {
		out[fmt.Sprint(row[column])] = row
	}
	return out
}

func TestAtlassianLive(t *testing.T) {
	raw := os.Getenv("FOUNDRY_LIVE_ATLASSIAN")
	if raw == "" {
		t.Skip("FOUNDRY_LIVE_ATLASSIAN holds no Atlassian account")
	}
	var account atlassianLiveAccount
	if err := json.Unmarshal([]byte(raw), &account); err != nil || account.Site == "" || account.Email == "" || account.APIToken == "" {
		t.Fatal("FOUNDRY_LIVE_ATLASSIAN is not {site, email, api_token}")
	}
	live := &atlassianLive{account: account, http: &http.Client{Timeout: 30 * time.Second}}
	ctx := context.Background()
	k := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}), "atlassian").(*atlassianKind)

	// Prepare takes the site as a person types it: its bare name.
	name := strings.TrimSuffix(strings.TrimPrefix(account.Site, "https://"), ".atlassian.net")
	prepare := func(products string) Source {
		t.Helper()
		settings, err := k.Prepare(Source{Secret: account.APIToken + "\n",
			Settings: json.RawMessage(fmt.Sprintf(`{"site":%q,"email":%q,%s}`, name, account.Email, products))})
		if err != nil {
			t.Fatalf("Prepare: %v", err)
		}
		return Source{Secret: account.APIToken, Settings: settings}
	}
	src := prepare(`"jira":{},"confluence":{}`)

	// sync reads tables in one pass, as the syncer reads a PassKind.
	sync := func(src Source, docs DocumentWriter, tables []Table) map[string][]map[string]any {
		t.Helper()
		rows := map[string]RowWriter{}
		sinks := map[string]*rowSink{}
		for _, table := range tables {
			sinks[table.Name] = &rowSink{}
			rows[table.Name] = sinks[table.Name]
		}
		if _, err := k.SyncPass(ctx, src, tables, rows, docs); err != nil {
			t.Fatalf("SyncPass: %v", err)
		}
		out := map[string][]map[string]any{}
		for name, sink := range sinks {
			out[name] = sink.rows
		}
		return out
	}

	discovery, err := k.Discover(ctx, src)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	var names []string
	for _, table := range discovery.Tables {
		names = append(names, table.Name)
	}
	if want := []string{"issue_comments", "issue_links", "issues", "pages", "projects", "spaces", "users"}; !slices.Equal(slices.Sorted(slices.Values(names)), want) ||
		len(discovery.Unavailable) != 0 {
		t.Fatalf("Discover = tables %v, unavailable %v", names, discovery.Unavailable)
	}

	t.Run("syncs every table and document", func(t *testing.T) {
		docs := &googleDocs{}
		got := sync(src, docs, discovery.Tables)
		for table, rows := range got {
			t.Logf("%s: %d rows", table, len(rows))
		}
		projects := liveRows(got["projects"], "key")
		ftest := projects["FTEST"]
		if ftest == nil || ftest["project_id"] != "10002" || ftest["style"] != "classic" || ftest["url"] != account.Site+"/browse/FTEST" ||
			projects["KAN"] == nil || projects["KAN"]["description"] != nil {
			t.Errorf("projects = %v", got["projects"])
		}
		issues := liveRows(got["issues"], "key")
		impact := 0
		for i := 1; i <= 15; i++ {
			issue := issues[fmt.Sprintf("FTEST-%d", i)]
			if issue == nil {
				t.Errorf("FTEST-%d not synced", i)
				continue
			}
			if issue["project_id"] != "10002" || issue["summary"] == nil || issue["status"] == nil || issue["status_category"] == nil ||
				issue["priority"] == nil || issue["reporter_id"] == nil || len(issue["labels"].([]any)) == 0 {
				t.Errorf("FTEST-%d = %v", i, issue)
			}
			for _, column := range []string{"created_at", "updated_at"} {
				if _, err := time.Parse(time.RFC3339Nano, fmt.Sprint(issue[column])); err != nil {
					t.Errorf("FTEST-%d %s = %v", i, column, issue[column])
				}
			}
			switch v := issue["customer_impact"]; v {
			case nil:
			case "High", "Medium", "Low":
				impact++
			default:
				t.Errorf("FTEST-%d customer_impact = %#v", i, v)
			}
		}
		if impact != 11 {
			t.Errorf("customer_impact set on %d issues, want 11", impact)
		}
		types := map[any]int{}
		for i := 1; i <= 15; i++ {
			if issue := issues[fmt.Sprintf("FTEST-%d", i)]; issue != nil {
				types[issue["type"]]++
			}
		}
		if types["Epic"] != 1 || types["Story"] != 4 || types["Task"] != 5 || types["Bug"] != 4 || types["Sub-task"] != 1 {
			t.Errorf("issue types = %v", types)
		}
		subtask := 0
		for _, issue := range got["issues"] {
			if issue["type"] == "Sub-task" && issue["project_key"] == "FTEST" {
				subtask++
				if issues[fmt.Sprint(issue["parent_key"])] == nil || issue["parent_id"] != issues[fmt.Sprint(issue["parent_key"])]["issue_id"] {
					t.Errorf("sub-task %v has no parent among the issues", issue["key"])
				}
			}
		}
		// Each FTEST issue's comments are those Jira lists for it.
		synced := map[any][]string{}
		for _, c := range got["issue_comments"] {
			if c["body"] == nil || c["author_id"] == nil || c["created_at"] == nil {
				t.Errorf("comment = %v", c)
			}
			synced[c["issue_id"]] = append(synced[c["issue_id"]], fmt.Sprint(c["comment_id"]))
		}
		comments := 0
		for i := 1; i <= 15; i++ {
			issue := issues[fmt.Sprintf("FTEST-%d", i)]
			if issue == nil {
				continue
			}
			var listed struct{ Comments []struct{ ID string } }
			live.must(t, http.StatusOK, http.MethodGet, fmt.Sprintf("/rest/api/3/issue/%v/comment", issue["issue_id"]), nil, &listed)
			var ids []string
			for _, c := range listed.Comments {
				ids = append(ids, c.ID)
			}
			if !slices.Equal(synced[issue["issue_id"]], ids) {
				t.Errorf("FTEST-%d comments = %v, Jira lists %v", i, synced[issue["issue_id"]], ids)
			}
			comments += len(ids)
		}
		if comments < 9 {
			t.Errorf("FTEST has %d comments, the seed more", comments)
		}
		links := map[string]map[string]any{}
		for _, l := range got["issue_links"] {
			links[fmt.Sprintf("%v %v %v", l["from_issue_key"], l["type"], l["to_issue_key"])] = l
		}
		if links["FTEST-10 Blocks FTEST-2"] == nil || (links["FTEST-13 Relates FTEST-6"] == nil && links["FTEST-6 Relates FTEST-13"] == nil) ||
			len(got["issue_links"]) != 2 {
			t.Errorf("links = %v", got["issue_links"])
		}
		users := liveRows(got["users"], "email")
		if me := users[account.Email]; me == nil || me["account_type"] != "atlassian" || me["active"] != true {
			t.Errorf("users = %v", got["users"])
		}
		spaces := liveRows(got["spaces"], "key")
		if s := spaces["FTEST"]; s == nil || s["space_id"] != "65921" || s["homepage_id"] != "66028" || s["url"] != account.Site+"/wiki/spaces/FTEST" {
			t.Errorf("spaces = %v", got["spaces"])
		}
		pages := liveRows(got["pages"], "title")
		for _, title := range []string{"Engineering Handbook", "New Engineer Onboarding", "Laptop Setup Checklist", "Deployment Runbook",
			"Service Ownership", "Architecture Overview", "Meeting Notes 2026-12-01"} {
			p := pages[title]
			if p == nil || p["space_id"] != "65921" || p["status"] != "current" || !strings.HasPrefix(fmt.Sprint(p["url"]), account.Site+"/wiki/spaces/FTEST/pages/") {
				t.Errorf("page %q = %v", title, p)
			}
		}
		if onboarding, handbook := pages["New Engineer Onboarding"], pages["Engineering Handbook"]; onboarding == nil || handbook == nil ||
			onboarding["parent_id"] != handbook["page_id"] || handbook["parent_id"] != "66028" {
			t.Errorf("nesting: onboarding %v, handbook %v", onboarding, handbook)
		}
		byTitle := map[string]string{}
		for _, doc := range docs.puts {
			checkLiveDocument(t, doc)
			byTitle[doc.Title] = string(doc.Text)
			t.Logf("document %s (%s):\n%s", doc.Title, doc.ExternalID, doc.Text)
		}
		if len(docs.puts)+len(docs.drops) != len(got["pages"]) || len(docs.puts) < 8 {
			t.Errorf("documents: %d put, %d dropped, of %d pages", len(docs.puts), len(docs.drops), len(got["pages"]))
		}
		for title, want := range map[string]string{
			"Deployment Runbook":      "```bash\n",
			"Service Ownership":       "| ",
			"Laptop Setup Checklist":  "- [x] Install Homebrew\n- [ ] Clone the monorepo",
			"New Engineer Onboarding": "> ",
		} {
			if !strings.Contains(byTitle[title], want) {
				t.Errorf("%s's document has no %q:\n%s", title, want, byTitle[title])
			}
		}
	})

	t.Run("reads only the projects and spaces the settings name", func(t *testing.T) {
		src := prepare(`"jira":{"projects":["ftest","NOPE"]},"confluence":{"spaces":["FTEST","NOPE"]}`)
		d, err := k.Discover(ctx, src)
		if err != nil {
			t.Fatalf("Discover: %v", err)
		}
		if len(d.Unavailable) != 2 || d.Unavailable[0].Name != "Jira project NOPE" || d.Unavailable[1].Name != "Confluence space NOPE" {
			t.Errorf("unavailable = %v", d.Unavailable)
		}
		got := sync(src, &googleDocs{}, []Table{{Name: "projects"}, {Name: "issues"}, {Name: "spaces"}, {Name: "pages"}})
		if len(got["projects"]) != 1 || len(got["spaces"]) != 1 || len(got["pages"]) < 9 {
			t.Errorf("projects %d, spaces %d, pages %d", len(got["projects"]), len(got["spaces"]), len(got["pages"]))
		}
		for _, issue := range got["issues"] {
			if issue["project_key"] != "FTEST" {
				t.Errorf("issue of another project: %v", issue["key"])
			}
		}
		for _, page := range got["pages"] {
			if page["space_id"] != "65921" {
				t.Errorf("page of another space: %v", page)
			}
		}
	})

	t.Run("reads changes made since its start", func(t *testing.T) {
		start, err := k.Start(ctx, src, discovery.Tables)
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		stamp := time.Now().UTC().Format("20060102T150405")

		// Jira: an issue with two comments, its summary edited and its
		// first comment deleted.
		var issue struct{ ID, Key string }
		live.must(t, http.StatusCreated, http.MethodPost, "/rest/api/3/issue", map[string]any{"fields": map[string]any{
			"project": map[string]any{"id": "10002"}, "issuetype": map[string]any{"name": "Task"},
			"summary": "Foundry live " + stamp, "description": adf("Made by the live test"), "labels": []string{"foundry-live"}}}, &issue)
		issueGone := false
		t.Cleanup(func() {
			if !issueGone {
				live.call(t, http.MethodDelete, "/rest/api/3/issue/"+issue.ID+"?deleteSubtasks=true", nil, nil)
			}
		})
		var dropped, kept struct{ ID string }
		live.must(t, http.StatusCreated, http.MethodPost, "/rest/api/3/issue/"+issue.ID+"/comment", map[string]any{"body": adf("to delete")}, &dropped)
		live.must(t, http.StatusCreated, http.MethodPost, "/rest/api/3/issue/"+issue.ID+"/comment", map[string]any{"body": adf("to keep")}, &kept)
		live.must(t, http.StatusNoContent, http.MethodPut, "/rest/api/3/issue/"+issue.ID, map[string]any{"fields": map[string]any{"summary": "Foundry live " + stamp + " edited"}}, nil)
		live.must(t, http.StatusNoContent, http.MethodDelete, "/rest/api/3/issue/"+issue.ID+"/comment/"+dropped.ID, nil, nil)

		// Confluence: a page made then edited, and another made then trashed.
		type page struct {
			ID      string `json:"id"`
			Version struct {
				Number int `json:"number"`
			} `json:"version"`
		}
		newPage := func(title, body string) page {
			var p page
			live.must(t, http.StatusOK, http.MethodPost, "/wiki/api/v2/pages", map[string]any{"spaceId": "65921", "status": "current", "title": title,
				"body": map[string]any{"representation": "storage", "value": body}}, &p)
			t.Cleanup(func() {
				live.call(t, http.MethodDelete, "/wiki/api/v2/pages/"+p.ID, nil, nil)
				live.call(t, http.MethodDelete, "/wiki/api/v2/pages/"+p.ID+"?purge=true", nil, nil)
			})
			return p
		}
		edited := newPage("Foundry live "+stamp, "<p>First draft</p>")
		live.must(t, http.StatusOK, http.MethodPut, "/wiki/api/v2/pages/"+edited.ID, map[string]any{"id": edited.ID, "status": "current",
			"title": "Foundry live " + stamp + " edited", "body": map[string]any{"representation": "storage", "value": "<p>Second draft</p>"},
			"version": map[string]any{"number": edited.Version.Number + 1}}, nil)
		trashed := newPage("Foundry live trash "+stamp, "<p>Short-lived</p>")
		live.must(t, http.StatusNoContent, http.MethodDelete, "/wiki/api/v2/pages/"+trashed.ID, nil, nil)

		atlassianEventually(t, "the edits in a change read", func() (bool, string) {
			w := &atlassianChanges{}
			if _, err := k.Changes(ctx, src, discovery.Tables, start.Cursor, w); err != nil {
				t.Fatalf("Changes: %v", err)
			}
			if len(w.resets) != 0 {
				t.Fatalf("resets = %v", w.resets)
			}
			issues := liveRows(w.rows["issues"], "issue_id")
			comments := liveRows(w.rows["issue_comments"], "comment_id")
			pages := liveRows(w.rows["pages"], "page_id")
			var doc *Document
			for i := range w.puts {
				if w.puts[i].ExternalID == edited.ID {
					doc = &w.puts[i]
				}
			}
			cascaded := slices.Contains(w.log, fmt.Sprintf("cascade issue_comments issue_id=%s", issue.ID))
			switch {
			case issues[issue.ID] == nil || issues[issue.ID]["summary"] != "Foundry live "+stamp+" edited":
				return false, fmt.Sprintf("issue %s: %v", issue.Key, issues[issue.ID])
			case !cascaded || comments[kept.ID] == nil || comments[dropped.ID] != nil:
				return false, fmt.Sprintf("comments %v, log %v", comments, w.log)
			case pages[edited.ID] == nil || pages[edited.ID]["version"] != 2.0:
				return false, fmt.Sprintf("page %s: %v", edited.ID, pages[edited.ID])
			case doc == nil || !strings.Contains(string(doc.Text), "Second draft") || doc.Version != "1|2":
				return false, fmt.Sprintf("documents %v", w.puts)
			case pages[trashed.ID] != nil:
				return false, fmt.Sprintf("trashed page in the change read: %v", pages[trashed.ID])
			case !slices.Contains(w.log, fmt.Sprintf("delete pages map[page_id:%s]", trashed.ID)):
				return false, fmt.Sprintf("the change read didn't delete the trashed page: %v", w.log)
			}
			checkLiveDocument(t, *doc)
			return true, ""
		})

		// A deleted issue goes at the reconcile's full read, and the trashed page stays gone.
		live.must(t, http.StatusNoContent, http.MethodDelete, "/rest/api/3/issue/"+issue.ID, nil, nil)
		issueGone = true
		atlassianEventually(t, "the deletions in a full read", func() (bool, string) {
			got := sync(src, &googleDocs{}, []Table{{Name: "issues"}, {Name: "issue_comments"}, {Name: "pages"}})
			if liveRows(got["issues"], "issue_id")[issue.ID] != nil || liveRows(got["issue_comments"], "comment_id")[kept.ID] != nil {
				return false, "the deleted issue is still read"
			}
			if liveRows(got["pages"], "page_id")[trashed.ID] != nil {
				return false, "the trashed page is still read"
			}
			if liveRows(got["pages"], "page_id")[edited.ID] == nil {
				t.Fatalf("the edited page is gone from the full read")
			}
			return true, ""
		})
	})

	// Atlassian answers a rejected email and token as it answers anyone
	// signed out, so every read must refuse them before it lists anything.
	t.Run("refuses a rejected credential as an AuthError", func(t *testing.T) {
		for _, c := range []struct{ what, email, token, products string }{
			{"token", account.Email, "ATATT3xFfGF0" + strings.Repeat("x", 40), `"jira":{}`},
			{"token", account.Email, "ATATT3xFfGF0" + strings.Repeat("x", 40), `"confluence":{}`},
			{"email", "nobody@testmail.helix-db.com", account.APIToken, `"jira":{}`},
			{"email", "nobody@testmail.helix-db.com", account.APIToken, `"confluence":{}`},
		} {
			settings, err := k.Prepare(Source{Secret: c.token,
				Settings: json.RawMessage(fmt.Sprintf(`{"site":%q,"email":%q,%s}`, name, c.email, c.products))})
			if err != nil {
				t.Fatalf("Prepare: %v", err)
			}
			bad := Source{Secret: c.token, Settings: settings}
			tables := []Table{{Name: "projects"}, {Name: "issues"}}
			if c.products == `"confluence":{}` {
				tables = []Table{{Name: "spaces"}, {Name: "pages"}}
			}
			cursor, err := atlassianCursorAt(time.Now().Add(-time.Hour), tables)
			if err != nil {
				t.Fatal(err)
			}
			_, discoverErr := k.Discover(ctx, bad)
			sink := &rowSink{}
			_, syncErr := k.SyncPass(ctx, bad, tables[:1], map[string]RowWriter{tables[0].Name: sink}, &googleDocs{})
			changes := &atlassianChanges{}
			_, changesErr := k.Changes(ctx, bad, tables, cursor, changes)
			for read, err := range map[string]error{"Discover": discoverErr, "SyncPass": syncErr, "Changes": changesErr} {
				var auth *AuthError
				if !errors.As(err, &auth) {
					t.Errorf("a wrong %s with %s: %s error = %v, want an AuthError", c.what, c.products, read, err)
				}
			}
			if len(sink.rows) != 0 || len(changes.log) != 0 {
				t.Errorf("a wrong %s with %s read rows: %v, %v", c.what, c.products, sink.rows, changes.log)
			}
		}
	})
}
