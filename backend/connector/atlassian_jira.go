package connector

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Jira Cloud's REST API v3. Issues come from the enhanced JQL search
// (POST /rest/api/3/search/jql, paged by nextPageToken), which takes no
// unbounded query, so every search names its projects.

// jiraIssueFields are the issue fields a search asks for besides the
// custom fields: the issues table's, comments and links.
var jiraIssueFields = []string{"summary", "description", "issuetype", "status", "priority", "assignee", "reporter", "creator",
	"labels", "components", "fixVersions", "parent", "created", "updated", "resolutiondate", "duedate", "resolution", "project",
	"comment", "issuelinks"}

// jiraIssueColumns are the issues table's own columns: a custom field
// whose name makes one of these is suffixed.
var jiraIssueColumns = []string{"issue_id", "key", "project_id", "project_key", "type", "status", "status_category", "priority",
	"summary", "description", "assignee_id", "reporter_id", "creator_id", "labels", "components", "fix_versions", "parent_id",
	"parent_key", "resolution", "created_at", "updated_at", "resolved_at", "due_date", "url"}

// discoverJira proves the account on Jira and marks its readable tables.
// A 403 or 404 on /myself is a site where the account has no Jira; users
// needs the Browse users and groups global permission.
func (c *atlassianClient) discoverJira(ctx context.Context, j AtlassianJira, readable map[string]bool) ([]Unavailable, error) {
	status, raw, err := c.do(ctx, http.MethodGet, "/rest/api/3/myself", nil, nil)
	switch {
	case err != nil:
		return nil, err
	case status == http.StatusForbidden || status == http.StatusNotFound:
		return productDenied(jiraObjects, "this account has no access to Jira on this site"), nil
	case status != http.StatusOK:
		return nil, atlassianRefusal(status, raw, "/rest/api/3/myself")
	}
	_, missing, err := c.jiraProjects(ctx, j)
	if err != nil {
		return nil, err
	}
	var out []Unavailable
	for _, key := range missing {
		out = append(out, Unavailable{Name: "Jira project " + key, Reason: "the account can't browse it, or no project has this key"})
	}
	for _, o := range jiraObjects {
		readable[o.name] = o.name != "users"
	}
	status, raw, err = c.do(ctx, http.MethodGet, "/rest/api/3/users/search", url.Values{"maxResults": {"1"}}, nil)
	switch {
	case err != nil:
		return nil, err
	case status == http.StatusForbidden:
		out = append(out, Unavailable{Name: "users", Reason: "give the account the Browse users and groups global permission"})
	case status != http.StatusOK:
		return nil, atlassianRefusal(status, raw, "/rest/api/3/users/search")
	default:
		readable["users"] = true
	}
	return out, nil
}

// syncJira writes the Jira tables rows asks for: users and projects from
// their lists, then issues, their comments and their links from one search
// of every project's issues, oldest first. A link shows on both its issues
// and is written once.
func (c *atlassianClient) syncJira(ctx context.Context, j AtlassianJira, rows map[string]RowWriter) error {
	if w := rows["users"]; w != nil {
		if err := c.jiraUsers(ctx, w); err != nil {
			return err
		}
	}
	issues, comments, links := rows["issues"], rows["issue_comments"], rows["issue_links"]
	if rows["projects"] == nil && issues == nil && comments == nil && links == nil {
		return nil
	}
	projects, _, err := c.jiraProjects(ctx, j)
	if err != nil {
		return err
	}
	if w := rows["projects"]; w != nil {
		for _, p := range projects {
			if err := w.Write(p.row); err != nil {
				return err
			}
		}
	}
	if len(projects) == 0 || issues == nil && comments == nil && links == nil {
		return nil
	}
	var custom []jiraColumn
	if issues != nil {
		if custom, err = c.jiraFields(ctx); err != nil {
			return err
		}
	}
	written := map[string]bool{}
	return c.jiraSearch(ctx, projects, time.Time{}, "created ASC", custom, func(issue jiraIssue) error {
		if issues != nil {
			if err := issues.Write(issue.row(c.site, custom)); err != nil {
				return err
			}
		}
		if comments != nil {
			got, err := c.jiraComments(ctx, issue)
			if err != nil {
				return err
			}
			for _, row := range got {
				if err := comments.Write(row); err != nil {
					return err
				}
			}
		}
		if links != nil {
			for _, row := range issue.links() {
				if id := row["link_id"].(string); !written[id] {
					written[id] = true
					if err := links.Write(row); err != nil {
						return err
					}
				}
			}
		}
		return nil
	})
}

// jiraProject is a project the account can browse, and its row.
type jiraProject struct {
	id, key string
	row     map[string]any
}

// jiraProjects lists the projects the account can browse, archived ones
// aside, keeping those the settings name, if any; missing are the keys
// named that the account can't browse.
func (c *atlassianClient) jiraProjects(ctx context.Context, j AtlassianJira) (projects []jiraProject, missing []string, err error) {
	for start, page := 0, 0; ; page++ {
		if page == maxAtlassianPages {
			return nil, nil, fmt.Errorf("atlassian /rest/api/3/project/search: more than %d pages", maxAtlassianPages)
		}
		var resp struct {
			Values []map[string]any `json:"values"`
			IsLast *bool            `json:"isLast"`
		}
		query := url.Values{"startAt": {strconv.Itoa(start)}, "maxResults": {strconv.Itoa(jiraPageSize)}, "expand": {"description,lead"}}
		if err := c.get(ctx, "/rest/api/3/project/search", query, &resp); err != nil {
			return nil, nil, err
		}
		if resp.Values == nil || resp.IsLast == nil {
			return nil, nil, fmt.Errorf("atlassian /rest/api/3/project/search: a page without its values or isLast")
		}
		for _, v := range resp.Values {
			p := jiraProject{key: jiraString(v, "key")}
			p.id = jiraString(v, "id")
			if p.id == "" || p.key == "" {
				return nil, nil, fmt.Errorf("atlassian /rest/api/3/project/search: a project without its id or key")
			}
			if len(j.Projects) > 0 && !slices.Contains(j.Projects, p.key) {
				continue
			}
			var description any
			if d := strings.TrimSpace(jiraString(v, "description")); d != "" {
				description = d
			}
			p.row = map[string]any{"project_id": p.id, "key": p.key, "name": v["name"], "type": v["projectTypeKey"], "style": v["style"],
				"category": jiraPath(v, "projectCategory", "name"), "lead_id": jiraPath(v, "lead", "accountId"),
				"description": description, "private": v["isPrivate"], "url": c.site + "/browse/" + p.key}
			projects = append(projects, p)
		}
		if *resp.IsLast || len(resp.Values) == 0 {
			break
		}
		start += len(resp.Values)
	}
	for _, key := range j.Projects {
		if !slices.ContainsFunc(projects, func(p jiraProject) bool { return p.key == key }) {
			missing = append(missing, key)
		}
	}
	return projects, missing, nil
}

// jiraColumn is a custom field's column in the issues table.
type jiraColumn struct{ id, name string }

// jiraFields names a column for each custom field, by its name: in lower
// case with underscores (notionSlug), "field" for a name with no ASCII
// letter or digit, suffixed by its id where the issues table or another
// field holds that name. Fields are named in the order of their ids, so a
// name stays with the field that held it first.
func (c *atlassianClient) jiraFields(ctx context.Context) ([]jiraColumn, error) {
	type field struct {
		ID     string `json:"id"`
		Name   string `json:"name"`
		Custom bool   `json:"custom"`
	}
	var fields []field
	if err := c.get(ctx, "/rest/api/3/field", nil, &fields); err != nil {
		return nil, err
	}
	// customfield_9999 before customfield_10000.
	slices.SortFunc(fields, func(a, b field) int { return cmp.Or(cmp.Compare(len(a.ID), len(b.ID)), cmp.Compare(a.ID, b.ID)) })
	taken := map[string]bool{}
	for _, column := range jiraIssueColumns {
		taken[column] = true
	}
	var out []jiraColumn
	for _, f := range fields {
		if !f.Custom || f.ID == "" {
			continue
		}
		name := cmp.Or(notionSlug(f.Name), "field")
		if taken[name] {
			name = notionSuffixed(taken, name, f.ID)
		}
		taken[name] = true
		out = append(out, jiraColumn{id: f.ID, name: name})
	}
	return out, nil
}

// jiraIssue is one issue a search found: its id, key and fields.
type jiraIssue struct {
	id, key string
	fields  map[string]any
}

// atlassianNow is the clock a change read measures its window by; tests
// move it.
var atlassianNow = time.Now

// jiraSearch passes each issue of projects updated from since (all of them
// for a zero since) to each, in order, a chunk of projects at a time. A
// change's window is relative ("-Nm", the site's clock), so each chunk
// measures it when its search starts: one measured once would start later
// for every chunk searched after it. A page without its issues fails the
// read: ending early would publish part of a table.
func (c *atlassianClient) jiraSearch(ctx context.Context, projects []jiraProject, since time.Time, order string, custom []jiraColumn,
	each func(jiraIssue) error) error {
	fields := slices.Clone(jiraIssueFields)
	for _, col := range custom {
		fields = append(fields, col.id)
	}
	for chunk := range slices.Chunk(projects, jiraProjectChunk) {
		ids := make([]string, len(chunk))
		for i, p := range chunk {
			ids[i] = p.id
		}
		jql := "project in (" + strings.Join(ids, ",") + ")"
		if !since.IsZero() {
			jql += fmt.Sprintf(` AND updated >= "-%dm"`, int(atlassianNow().Sub(since)/time.Minute)+1)
		}
		jql += " ORDER BY " + order
		token := ""
		for page := 0; ; page++ {
			if page == maxAtlassianPages {
				return fmt.Errorf("atlassian issue search: more than %d pages", maxAtlassianPages)
			}
			body := map[string]any{"jql": jql, "maxResults": jiraPageSize, "fields": fields}
			if token != "" {
				body["nextPageToken"] = token
			}
			status, raw, err := c.do(ctx, http.MethodPost, "/rest/api/3/search/jql", nil, body)
			if err != nil {
				return err
			}
			if status != http.StatusOK {
				return atlassianRefusal(status, raw, "/rest/api/3/search/jql")
			}
			var resp struct {
				Issues        []map[string]any `json:"issues"`
				NextPageToken string           `json:"nextPageToken"`
				IsLast        bool             `json:"isLast"`
			}
			if err := json.Unmarshal(raw, &resp); err != nil || resp.Issues == nil {
				return fmt.Errorf("atlassian issue search: a page without its issues")
			}
			for _, item := range resp.Issues {
				issue := jiraIssue{id: jiraString(item, "id"), key: jiraString(item, "key")}
				issue.fields, _ = item["fields"].(map[string]any)
				if issue.id == "" || issue.key == "" || issue.fields == nil {
					return fmt.Errorf("atlassian issue search: an issue without its id, key or fields")
				}
				if err := each(issue); err != nil {
					return err
				}
			}
			if resp.IsLast || resp.NextPageToken == "" {
				break
			}
			token = resp.NextPageToken
		}
	}
	return nil
}

// row is the issue's row in the issues table: its own columns, then each
// custom field with a value, by its column (jiraValue).
func (i jiraIssue) row(site string, custom []jiraColumn) map[string]any {
	f := i.fields
	var description any
	if d := f["description"]; d != nil {
		description = adfText(d)
	}
	row := map[string]any{
		"issue_id": i.id, "key": i.key,
		"project_id": jiraPath(f, "project", "id"), "project_key": jiraPath(f, "project", "key"),
		"type": jiraPath(f, "issuetype", "name"), "status": jiraPath(f, "status", "name"),
		"status_category": jiraPath(f, "status", "statusCategory", "name"), "priority": jiraPath(f, "priority", "name"),
		"summary": f["summary"], "description": description,
		"assignee_id": jiraPath(f, "assignee", "accountId"), "reporter_id": jiraPath(f, "reporter", "accountId"),
		"creator_id": jiraPath(f, "creator", "accountId"),
		"labels":     jiraList(f["labels"], ""), "components": jiraList(f["components"], "name"),
		"fix_versions": jiraList(f["fixVersions"], "name"),
		"parent_id":    jiraPath(f, "parent", "id"), "parent_key": jiraPath(f, "parent", "key"),
		"resolution": jiraPath(f, "resolution", "name"),
		"created_at": atlassianTime(f["created"]), "updated_at": atlassianTime(f["updated"]),
		"resolved_at": atlassianTime(f["resolutiondate"]), "due_date": f["duedate"],
		"url": site + "/browse/" + i.key,
	}
	for _, col := range custom {
		if v := f[col.id]; v != nil {
			row[col.name] = jiraValue(v)
		}
	}
	return row
}

// links are the issue's links as issue_links rows, each from the issue
// whose outward description it reads as ("blocks") to the other.
func (i jiraIssue) links() []map[string]any {
	list, _ := i.fields["issuelinks"].([]any)
	var out []map[string]any
	for _, item := range list {
		l, _ := item.(map[string]any)
		id := jiraString(l, "id")
		if id == "" {
			continue
		}
		row := map[string]any{"link_id": id, "type": jiraPath(l, "type", "name"),
			"outward": jiraPath(l, "type", "outward"), "inward": jiraPath(l, "type", "inward")}
		if other, ok := l["outwardIssue"].(map[string]any); ok {
			row["from_issue_id"], row["from_issue_key"] = i.id, i.key
			row["to_issue_id"], row["to_issue_key"] = other["id"], other["key"]
		} else if other, ok := l["inwardIssue"].(map[string]any); ok {
			row["from_issue_id"], row["from_issue_key"] = other["id"], other["key"]
			row["to_issue_id"], row["to_issue_key"] = i.id, i.key
		} else {
			continue
		}
		out = append(out, row)
	}
	return out
}

// jiraComments are the issue's comments as rows: those the search
// returned with it when they are all of them, else every one, paged.
func (c *atlassianClient) jiraComments(ctx context.Context, issue jiraIssue) ([]map[string]any, error) {
	embedded, _ := issue.fields["comment"].(map[string]any)
	list, _ := embedded["comments"].([]any)
	total, counted := embedded["total"].(float64)
	if !counted || int(total) > len(list) {
		list = nil
		path := "/rest/api/3/issue/" + url.PathEscape(issue.id) + "/comment"
		for start, page := 0, 0; ; page++ {
			if page == maxAtlassianPages {
				return nil, fmt.Errorf("atlassian %s: more than %d pages", path, maxAtlassianPages)
			}
			query := url.Values{"startAt": {strconv.Itoa(start)}, "maxResults": {strconv.Itoa(jiraPageSize)}, "orderBy": {"created"}}
			status, raw, err := c.do(ctx, http.MethodGet, path, query, nil)
			switch {
			case err != nil:
				return nil, err
			case status == http.StatusNotFound: // deleted since the search
				return nil, nil
			case status != http.StatusOK:
				return nil, atlassianRefusal(status, raw, path)
			}
			var resp struct {
				Comments []any `json:"comments"`
				Total    int   `json:"total"`
			}
			if err := json.Unmarshal(raw, &resp); err != nil || resp.Comments == nil {
				return nil, fmt.Errorf("atlassian %s: a page without its comments", path)
			}
			list = append(list, resp.Comments...)
			start += len(resp.Comments)
			if len(resp.Comments) == 0 || start >= resp.Total {
				break
			}
		}
	}
	var rows []map[string]any
	for _, item := range list {
		m, _ := item.(map[string]any)
		id := jiraString(m, "id")
		if id == "" {
			return nil, fmt.Errorf("atlassian issue %s: a comment without its id", issue.key)
		}
		var body any
		if b := m["body"]; b != nil {
			body = adfText(b)
		}
		rows = append(rows, map[string]any{"comment_id": id, "issue_id": issue.id, "author_id": jiraPath(m, "author", "accountId"),
			"body": body, "created_at": atlassianTime(m["created"]), "updated_at": atlassianTime(m["updated"])})
	}
	return rows, nil
}

// jiraUsers writes every user the account can browse, apps and customers
// included (account_type says which), each once. An email shows only
// where its owner's profile lets the account see it. The list ends at an
// empty page: Jira may return fewer than asked before the end.
func (c *atlassianClient) jiraUsers(ctx context.Context, w RowWriter) error {
	seen := map[string]bool{}
	for start, page := 0, 0; ; page++ {
		if page == maxAtlassianPages {
			return fmt.Errorf("atlassian /rest/api/3/users/search: more than %d pages", maxAtlassianPages)
		}
		var users []map[string]any
		query := url.Values{"startAt": {strconv.Itoa(start)}, "maxResults": {strconv.Itoa(jiraPageSize)}}
		if err := c.get(ctx, "/rest/api/3/users/search", query, &users); err != nil {
			return err
		}
		if len(users) == 0 {
			return nil
		}
		for _, u := range users {
			id := jiraString(u, "accountId")
			if id == "" {
				return fmt.Errorf("atlassian /rest/api/3/users/search: a user without its accountId")
			}
			if seen[id] {
				continue
			}
			seen[id] = true
			var email any
			if e := jiraString(u, "emailAddress"); e != "" {
				email = e
			}
			if err := w.Write(map[string]any{"account_id": id, "account_type": u["accountType"], "display_name": u["displayName"],
				"email": email, "active": u["active"]}); err != nil {
				return err
			}
		}
		start += len(users)
	}
}

// jiraChanges writes the issues updated from since, with their comments
// and links where those tables are followed: an issue's comments and links
// are replaced by those it has now, so one deleted since goes. A deleted
// issue isn't seen; the reconcile's full read drops it. The search's
// relative time ("-Nm") is the site's clock's, not the account's time
// zone, which an absolute time in JQL would be read in.
func (c *atlassianClient) jiraChanges(ctx context.Context, j AtlassianJira, since time.Time, follow map[string]bool, w ChangeWriter) error {
	projects, _, err := c.jiraProjects(ctx, j)
	if err != nil || len(projects) == 0 {
		return err
	}
	var custom []jiraColumn
	if follow["issues"] {
		if custom, err = c.jiraFields(ctx); err != nil {
			return err
		}
	}
	return c.jiraSearch(ctx, projects, since, "updated ASC", custom, func(issue jiraIssue) error {
		if follow["issues"] {
			if err := w.Upsert("issues", issue.row(c.site, custom)); err != nil {
				return err
			}
		}
		if follow["issue_comments"] {
			rows, err := c.jiraComments(ctx, issue)
			if err != nil {
				return err
			}
			if err := w.DeleteWhere("issue_comments", "issue_id", issue.id); err != nil {
				return err
			}
			for _, row := range rows {
				if err := w.Upsert("issue_comments", row); err != nil {
					return err
				}
			}
		}
		if follow["issue_links"] {
			for _, column := range []string{"from_issue_id", "to_issue_id"} {
				if err := w.DeleteWhere("issue_links", column, issue.id); err != nil {
					return err
				}
			}
			for _, row := range issue.links() {
				if err := w.Upsert("issue_links", row); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// jiraValue is a custom field's value as its column holds it: a rich text
// field's text, an option's value (a cascading select's "parent / child"),
// a user's account id, a named thing's name (a version, a sprint, a
// group), a list of each, and anything else as Jira gives it less its API
// links and avatars.
func jiraValue(v any) any {
	switch v := v.(type) {
	case []any:
		out := make([]any, 0, len(v))
		for _, e := range v {
			out = append(out, jiraValue(e))
		}
		return out
	case map[string]any:
		switch {
		case v["type"] == "doc":
			return adfText(v)
		case v["value"] != nil:
			if child, ok := v["child"].(map[string]any); ok && child["value"] != nil {
				return fmt.Sprint(v["value"]) + " / " + fmt.Sprint(child["value"])
			}
			return v["value"]
		case v["accountId"] != nil:
			return v["accountId"]
		case v["name"] != nil:
			return v["name"]
		}
		out := make(map[string]any, len(v))
		for k, e := range v {
			if k != "self" && k != "avatarUrls" && k != "iconUrl" {
				out[k] = jiraValue(e)
			}
		}
		return out
	}
	return v
}

// jiraPath is the value at path in nested objects, nil where any is missing.
func jiraPath(m map[string]any, path ...string) any {
	var v any = m
	for _, key := range path {
		obj, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = obj[key]
	}
	return v
}

// jiraString is m's key as a string, "" when it isn't one.
func jiraString(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

// jiraList is a list's items, or each item's field when field isn't "";
// an empty list for none.
func jiraList(v any, field string) []any {
	list, _ := v.([]any)
	out := make([]any, 0, len(list))
	for _, item := range list {
		if field == "" {
			out = append(out, item)
		} else if m, ok := item.(map[string]any); ok {
			out = append(out, m[field])
		}
	}
	return out
}
