package connector

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"
)

var linearKeyRE = regexp.MustCompile(`^lin_api_[A-Za-z0-9]+$`)

const (
	linearPageSize = 100
	maxLinearPages = 20_000
)

var linearObjects = []saasTable{
	{"teams", "team_id"},
	{"users", "user_id"},
	{"projects", "project_id"},
	{"cycles", "cycle_id"},
	{"workflow_states", "workflow_state_id"},
	{"issue_labels", "label_id"},
	{"issues", "issue_id"},
	{"comments", "comment_id"},
}

// linearQueries is each table's root connection, the arguments it takes
// beyond paging and archived nodes, and the node fields it reads; a nested
// object is read as its id alone, which keeps a page's complexity low.
//
// users includes disabled and suspended accounts, which Linear leaves out by
// default, so people who left still own their issues and comments. Issues
// and projects read trashed: a deleted one is trashed (and archived) for a
// grace period before Linear purges it, and a trashed node is no row.
var linearQueries = map[string]struct{ root, args, fields string }{
	"teams": {"teams", "", "id key name description timezone createdAt updatedAt archivedAt parent { id }"},
	"users": {"users", "includeDisabled: true, ", "id name displayName email active admin guest title timezone createdAt updatedAt archivedAt"},
	"projects": {"projects", "", "id name description url priority progress startDate targetDate startedAt completedAt " +
		"canceledAt createdAt updatedAt archivedAt trashed status { name type } lead { id } creator { id }"},
	"cycles":          {"cycles", "", "id number name description startsAt endsAt completedAt progress createdAt updatedAt archivedAt team { id }"},
	"workflow_states": {"workflowStates", "", "id name type position color description createdAt updatedAt archivedAt team { id }"},
	"issue_labels": {"issueLabels", "", "id name color description isGroup createdAt updatedAt archivedAt " +
		"team { id } parent { id } creator { id }"},
	"issues": {"issues", "", "id identifier number title description priority estimate url dueDate labelIds createdAt " +
		"updatedAt startedAt completedAt canceledAt archivedAt trashed team { id } state { id } assignee { id } creator { id } " +
		"project { id } cycle { id } parent { id }"},
	"comments": {"comments", "", "id body url createdAt updatedAt archivedAt issue { id } user { id } parent { id }"},
}

// linearReferences is the column a nested object's id lands in; parent always
// points at a row of the same table.
var linearReferences = map[string]string{
	"team": "team_id", "state": "workflow_state_id", "assignee": "assignee_id", "creator": "creator_id",
	"project": "project_id", "cycle": "cycle_id", "lead": "lead_id", "issue": "issue_id", "user": "user_id",
	"parent": "parent_id",
}

var linearForeignKeys = map[string][]ForeignKey{
	"teams":           {foreignKey("parent_id", "teams", "team_id")},
	"projects":        {foreignKey("lead_id", "users", "user_id"), foreignKey("creator_id", "users", "user_id")},
	"cycles":          {foreignKey("team_id", "teams", "team_id")},
	"workflow_states": {foreignKey("team_id", "teams", "team_id")},
	"issue_labels": {foreignKey("team_id", "teams", "team_id"), foreignKey("parent_id", "issue_labels", "label_id"),
		foreignKey("creator_id", "users", "user_id")},
	"issues": {foreignKey("team_id", "teams", "team_id"), foreignKey("workflow_state_id", "workflow_states", "workflow_state_id"),
		foreignKey("assignee_id", "users", "user_id"), foreignKey("creator_id", "users", "user_id"),
		foreignKey("project_id", "projects", "project_id"), foreignKey("cycle_id", "cycles", "cycle_id"),
		foreignKey("parent_id", "issues", "issue_id")},
	"comments": {foreignKey("issue_id", "issues", "issue_id"), foreignKey("user_id", "users", "user_id"),
		foreignKey("parent_id", "comments", "comment_id")},
}

func foreignKey(column, table, referenced string) ForeignKey {
	return ForeignKey{Column: column, ReferencedTable: table, ReferencedColumn: referenced}
}

type linearKind struct {
	base string
	http *http.Client
}

var _ Identifier = (*linearKind)(nil)

func (k *linearKind) Name() string        { return "linear" }
func (k *linearKind) DisplayName() string { return "Linear" }

func (k *linearKind) Prepare(src Source) (json.RawMessage, error) {
	// A token the broker vended has no format of ours to check.
	if !src.SignIn && !linearKeyRE.MatchString(strings.TrimSpace(src.Secret)) {
		return nil, invalid("enter a Linear personal API key (lin_api_…)")
	}
	if err := emptySettings(src.Settings); err != nil {
		return nil, err
	}
	return json.RawMessage(`{}`), nil
}

// Discover proves the key; a personal key reads everything its user can, so
// every object is readable once the key works. A signed-in connector's
// token reads with the read scope, which covers them all too.
func (k *linearKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	var viewer struct {
		Viewer struct {
			ID string `json:"id"`
		} `json:"viewer"`
	}
	if err := k.query(ctx, src, `query { viewer { id } }`, nil, &viewer); err != nil {
		return Discovery{}, err
	}
	return saasDiscovery(linearObjects, func(string) bool { return true }, linearForeignKeys), nil
}

// Identity is the name of the Linear user the credential reads as, and of
// their workspace; its id is the workspace's and the user's.
func (k *linearKind) Identity(ctx context.Context, src Source) (string, string, error) {
	var viewer struct {
		Viewer struct {
			ID           string `json:"id"`
			Name         string `json:"name"`
			Organization struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"organization"`
		} `json:"viewer"`
	}
	if err := k.query(ctx, src, `query { viewer { id name organization { id name } } }`, nil, &viewer); err != nil {
		return "", "", err
	}
	v := viewer.Viewer
	id := ""
	if v.ID != "" && v.Organization.ID != "" {
		id = v.Organization.ID + "/" + v.ID
	}
	if v.Organization.Name == "" {
		return v.Name, id, nil
	}
	return v.Name + " in " + v.Organization.Name, id, nil
}

func (k *linearKind) Hint(secret string) string { return keyHint(strings.TrimSpace(secret), 2) }

// Sync pages a table's root connection in creation order, archived rows
// included and trashed ones left out.
func (k *linearKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	return table, k.read(ctx, src, table.Name, nil, w.Write, func(map[string]any) error { return nil })
}

// read pages table's root connection, archived rows included, and writes each
// node normalized, or passes a trashed node's key to trash: every node in
// creation order, or with since set only those updated after it, in update
// order.
func (k *linearKind) read(ctx context.Context, src Source, table string, since *time.Time,
	write, trash func(map[string]any) error) error {
	q, ok := linearQueries[table]
	if !ok {
		return invalid("Linear has no object %q", table)
	}
	var object saasTable
	for _, o := range linearObjects {
		if o.name == table {
			object = o
		}
	}
	params, args, variables := "$after: String", "orderBy: createdAt", map[string]any{}
	if since != nil {
		params += ", $since: DateTimeOrDuration!"
		args = "orderBy: updatedAt, filter: {updatedAt: {gt: $since}}"
		variables["since"] = since.UTC().Format(time.RFC3339)
	}
	query := fmt.Sprintf(`query(%s) { %s(first: %d, after: $after, includeArchived: true, %s%s) `+
		`{ nodes { %s } pageInfo { hasNextPage endCursor } } }`, params, q.root, linearPageSize, q.args, args, q.fields)
	var after any
	for page := 0; ; page++ {
		if page == maxLinearPages {
			return fmt.Errorf("linear %s: more than %d pages", q.root, maxLinearPages)
		}
		var data map[string]*struct {
			Nodes    []map[string]any `json:"nodes"`
			PageInfo *struct {
				HasNextPage bool   `json:"hasNextPage"`
				EndCursor   string `json:"endCursor"`
			} `json:"pageInfo"`
		}
		variables["after"] = after
		if err := k.query(ctx, src, query, variables, &data); err != nil {
			return err
		}
		// An incomplete page fails the attempt; ending early would publish a partial table.
		connection := data[q.root]
		switch {
		case connection == nil || connection.PageInfo == nil:
			return fmt.Errorf("linear %s: the response has no %s page", q.root, q.root)
		case connection.PageInfo.HasNextPage && connection.PageInfo.EndCursor == "":
			return fmt.Errorf("linear %s: a page says more follow but gives no cursor", q.root)
		}
		for _, node := range connection.Nodes {
			trashed := node["trashed"] == true
			delete(node, "trashed")
			row := normalizeLinear(object, node)
			var err error
			if trashed {
				err = trash(map[string]any{object.key: row[object.key]})
			} else {
				err = write(row)
			}
			if err != nil {
				return err
			}
		}
		if !connection.PageInfo.HasNextPage {
			return nil
		}
		after = connection.PageInfo.EndCursor
	}
}

// linearAuthorization is the Authorization header that carries src's
// credential: a personal API key as it is, and a token a signed-in
// connector's broker vended as the Bearer token it is, whatever it looks
// like (Linear's OAuth tokens may carry no lin_oauth_ prefix).
func linearAuthorization(src Source) string {
	secret := strings.TrimSpace(src.Secret)
	if src.SignIn {
		return "Bearer " + secret
	}
	return secret
}

// query posts one GraphQL request and decodes its data into out. Linear
// reports a bad key and a spent rate limit as GraphQL errors.
func (k *linearKind) query(ctx context.Context, src Source, query string, variables map[string]any, out any) error {
	payload, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		return err
	}
	status, header, body, err := fetchWithHeader(ctx, k.http, func() (*http.Request, error) {
		req, err := http.NewRequest(http.MethodPost, k.base+"/graphql", bytes.NewReader(payload))
		if err == nil {
			req.Header = http.Header{"Authorization": {linearAuthorization(src)}, "Content-Type": {"application/json"}}
			readOnly(req) // every request here is a GraphQL query
		}
		return req, err
	})
	if err != nil {
		return refused(err, "could not reach Linear; try again")
	}
	var resp struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message    string `json:"message"`
			Extensions struct {
				Code string `json:"code"`
			} `json:"extensions"`
		} `json:"errors"`
	}
	_ = json.Unmarshal(body, &resp) // a body that is not GraphQL is judged by its status below
	credential := "key"
	rejected := refused(&AuthError{Provider: "Linear"}, "Linear rejected this key; check it and enter it again")
	if src.SignIn {
		credential = "sign-in"
		rejected = refused(&AuthError{Provider: "Linear"}, "Linear rejected the access this connector signed in with; sign it in again")
	}
	for _, e := range resp.Errors {
		switch e.Extensions.Code {
		case "AUTHENTICATION_ERROR":
			return rejected
		case "RATELIMITED":
			return refused(rateLimitOf(header), "this %s has used up its Linear rate limit; try again later", credential)
		}
	}
	switch {
	case status == http.StatusUnauthorized:
		return rejected
	case len(resp.Errors) > 0 && src.SignIn:
		// A signed-in connector's messages reach its sign-in and agents:
		// they carry Foundry's words only, and Linear's go to the log.
		return refused(fmt.Errorf("linear: %s", resp.Errors[0].Message), "Linear refused the request; try again")
	case len(resp.Errors) > 0:
		message := resp.Errors[0].Message
		if len(message) > 200 {
			message = message[:200]
		}
		return refused(nil, "Linear refused the request: %s", message)
	case status >= 300:
		return refused(nil, "Linear returned HTTP %d; try again", status)
	}
	if err := json.Unmarshal(resp.Data, out); err != nil {
		return fmt.Errorf("decode linear response: %w", err)
	}
	return nil
}

// normalizeLinear renames id to the table's key, keeps nested objects' ids
// and writes field names in snake_case.
func normalizeLinear(object saasTable, node map[string]any) map[string]any {
	out := make(map[string]any, len(node))
	for field, value := range node {
		column, isReference := linearReferences[field]
		switch {
		case field == "id":
			out[object.key] = value
		case field == "status":
			out["status_name"], out["status_type"] = nil, nil
			if s, ok := value.(map[string]any); ok {
				out["status_name"], out["status_type"] = s["name"], s["type"]
			}
		case isReference:
			out[column] = nil
			if ref, ok := value.(map[string]any); ok {
				out[column] = ref["id"]
			}
		default:
			out[snakeCase(field)] = value
		}
	}
	return out
}

// snakeCase turns a GraphQL field name such as labelIds into label_ids.
func snakeCase(field string) string {
	var b strings.Builder
	for i, r := range field {
		if unicode.IsUpper(r) {
			if i > 0 {
				b.WriteByte('_')
			}
			r = unicode.ToLower(r)
		}
		b.WriteRune(r)
	}
	return b.String()
}
