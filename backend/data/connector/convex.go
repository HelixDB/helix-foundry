package connector

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/helixdb/helix-foundry/backend/data/snapshot"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
)

// The convex kind reads the tables of a Convex deployment's app (its root
// component), on Convex Cloud or self-hosted, through two of the
// deployment's own endpoints, as a deploy key with the permission to view data
// (deployment:data:view) sent as "Authorization: Convex <key>":
//
//   - GET /api/json_schemas lists the tables and the shape Convex keeps of
//     every document of each (its table shapes), so a table's columns are
//     its documents' top-level fields with no sample read. Each table is
//     keyed by _id; a field of v.id("t") is a foreign key to t's _id.
//   - POST /api/v1/data/sync, the Data Sync API (streaming export), pages
//     through the chosen tables (its selection) from a cursor. A sync from
//     no cursor traverses every document, which may come more than once at
//     successive revisions, deletes too, until a page says it is upToDate.
//     Its last page's cursor is where the next change read starts: every
//     later write, delete or truncate is in the pages after it.
//
// Each page is spooled to disk before any of it is applied, so a page that
// breaks off is never half applied, and its truncates apply before its
// values, as Convex asks. A full read keeps each table's newest revision of
// each document on disk (convexSpool) and writes the table once the sync is
// up to date; a change read writes each value as an upsert or, deleted, a
// delete, and a truncate makes the syncer read that table again in full.
//
// A full read holds no more than one table may (convexRead): its spools
// together keep at most the syncer's MaxRows documents (about 40 bytes of
// memory each) and twice its MaxBytes on disk, in its TempDir. A table past
// either fails alone (snapshot.ErrRowLimit, ErrByteLimit); one that would
// take the read past them is let go and read alone when it is written.
//
// Convex Cloud offers streaming export on its Pro plan only: elsewhere both
// endpoints answer 403 StreamingExportNotEnabled, which Discover words. A
// self-hosted deployment has it, and is reached through the guard like
// every deployment.
var (
	_ Targeted     = (*convexKind)(nil)
	_ ChangeReader = (*convexKind)(nil)
)

const (
	// convexMaxKey bounds a deploy key's length.
	convexMaxKey = 4096
	// convexMaxPageBytes bounds one page's spooled values: Convex aims at
	// 64 MiB, overrunning it only for one transaction larger than that.
	convexMaxPageBytes = 1 << 30
)

// convexDefaultLimits are a read's limits outside a sync (Source.Limits
// unset): the defaults of foundry.sync.max_rows_per_table and
// max_table_bytes. Tests lower them.
var convexDefaultLimits = Limits{MaxRows: 2_000_000, MaxBytes: 2 << 30}

// convexMaxPages bounds one data sync. Convex's pages hold up to 20,000
// documents, so this is far past any table the syncer stores. Tests lower it.
var convexMaxPages = 50_000

// ConvexSettings are a Convex connector's settings; the deploy key is its
// credential.
type ConvexSettings struct {
	// URL is the deployment's https origin, as convexURL writes it.
	URL string `json:"url"`
	// Tables limits the sync to these tables; empty reads every table.
	Tables []string `json:"tables,omitempty"`
}

type convexKind struct {
	// origin replaces every deployment's URL when set: tests point it at a fake.
	origin string
	http   *http.Client
}

func (k *convexKind) Name() string        { return "convex" }
func (k *convexKind) DisplayName() string { return "Convex" }

// Prepare checks the URL, the deploy key and the chosen tables. A key that
// names its deployment (prod:<name>|…, dev:<name>|…) must name the URL's,
// for a Convex Cloud URL.
func (k *convexKind) Prepare(src Source) (json.RawMessage, error) {
	var s ConvexSettings
	decoder := json.NewDecoder(bytes.NewReader(orEmpty(src.Settings)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&s); err != nil {
		return nil, invalid("this connector takes only its deployment URL, deploy key and tables")
	}
	origin, err := convexURL(s.URL)
	if err != nil {
		return nil, err
	}
	key := strings.TrimSpace(src.Secret)
	if key == "" || len(key) > convexMaxKey || strings.ContainsFunc(key, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return nil, invalid("enter a deploy key with the deployment:data:view permission, from the Deploy keys of the deployment's Settings")
	}
	name := convexKeyDeployment(key)
	if host := strings.TrimPrefix(origin, "https://"); name != "" && strings.HasSuffix(host, ".convex.cloud") {
		if deployment := strings.TrimSuffix(host, ".convex.cloud"); deployment != name {
			return nil, invalid("this deploy key is for deployment %s, not %s; make one in %s's settings", name, deployment, deployment)
		}
	}
	var tables []string
	for _, t := range s.Tables {
		if t = strings.TrimSpace(t); t != "" && !slices.Contains(tables, t) {
			tables = append(tables, t)
		}
	}
	return json.Marshal(ConvexSettings{URL: origin, Tables: tables})
}

// convexURL is a deployment's URL as its https origin, the host in lower
// case; a bare host is taken as https. Convex Cloud's HTTP actions host
// (.convex.site) serves no deployment API, so it is refused with the right one.
func convexURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", invalid("enter the deployment's URL, such as https://happy-otter-123.convex.cloud")
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	switch {
	case err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Trim(u.Path, "/") != "":
		return "", invalid("enter the deployment's URL, such as https://happy-otter-123.convex.cloud")
	case u.Scheme != "https":
		return "", invalid("Helix sends the deploy key over HTTPS only: enter the deployment's https:// URL")
	case strings.HasSuffix(strings.ToLower(u.Hostname()), ".convex.site"):
		return "", invalid("enter the deployment's URL, which ends in .convex.cloud (on its Settings page), not its HTTP actions URL (.convex.site)")
	}
	return "https://" + strings.ToLower(u.Host), nil
}

// convexKeyDeployment is the deployment a production or development deploy
// key names before its "|"; empty for any other credential.
func convexKeyDeployment(key string) string {
	head, _, ok := strings.Cut(key, "|")
	if !ok {
		return ""
	}
	for _, prefix := range []string{"prod:", "dev:"} {
		if name, found := strings.CutPrefix(head, prefix); found && name != "" && !strings.Contains(name, ":") {
			return name
		}
	}
	return ""
}

// Hint keeps what a deploy key says before its "|" (its type and
// deployment, which are no secret) and its last four characters.
func (k *convexKind) Hint(secret string) string {
	key := strings.TrimSpace(secret)
	head, rest, ok := strings.Cut(key, "|")
	if !ok || len(rest) < 8 {
		return keyHint(key, 0)
	}
	return head + "|…" + rest[len(rest)-4:]
}

func (k *convexKind) Target(settings json.RawMessage) (string, error) {
	var s ConvexSettings
	if err := json.Unmarshal(settings, &s); err != nil {
		return "", err
	}
	return s.URL, nil
}

// Capture follows every table by the data sync's cursor where the plan
// follows change events: the stream is Convex's change feed, as Stripe's
// events are Stripe's.
func (k *convexKind) Capture(src Source, _ string) Capture {
	if src.Allows(CaptureEvents) {
		return CaptureEvents
	}
	return CaptureFull
}

// convexClient sends one connector's requests.
type convexClient struct {
	k *convexKind
	// url is the deployment as stored; origin is where requests go, the
	// same unless a test replaces it.
	url, origin, key string
	// limits bound its reads (convexRead).
	limits Limits
}

func (k *convexKind) client(src Source) (*convexClient, error) {
	var s ConvexSettings
	if err := json.Unmarshal(src.Settings, &s); err != nil || s.URL == "" {
		return nil, invalid("Convex settings are malformed; enter them again")
	}
	origin := s.URL
	if k.origin != "" {
		origin = k.origin
	}
	limits := src.Limits
	if limits.MaxRows <= 0 {
		limits.MaxRows = convexDefaultLimits.MaxRows
	}
	if limits.MaxBytes <= 0 {
		limits.MaxBytes = convexDefaultLimits.MaxBytes
	}
	return &convexClient{k: k, url: s.URL, origin: origin, key: strings.TrimSpace(src.Secret), limits: limits}, nil
}

func (c *convexClient) header() http.Header {
	return http.Header{"Authorization": {"Convex " + c.key}, "Accept": {"application/json"}}
}

// convexAPIError is a deployment's refusal: {"code", "message"}.
type convexAPIError struct {
	status        int
	Code, Message string
}

func (e *convexAPIError) Error() string {
	return fmt.Sprintf("HTTP %d %s: %s", e.status, e.Code, e.Message)
}

// expired says Convex no longer resumes the cursor sent: past its data
// retention, or one it can't read (another deployment's).
func (e *convexAPIError) expired() bool {
	return e.status == http.StatusBadRequest && (e.Code == "DataSyncCursorExpired" || e.Code == "InvalidDataSyncCursor")
}

// refusal words a request the deployment answered with status. A cursor
// it won't resume is ErrCursorExpired.
func (c *convexClient) refusal(status int, header http.Header, body []byte) error {
	e := &convexAPIError{status: status}
	_ = json.Unmarshal(body, e) // a body that isn't Convex's error is worded by its status
	msg := strings.TrimSpace(e.Message)
	if msg == "" {
		msg = fmt.Sprintf("HTTP %d", status)
	}
	switch {
	case e.expired():
		return fmt.Errorf("%w: %s", ErrCursorExpired, msg)
	case status == http.StatusUnauthorized || e.Code == "BadDeployKey" || strings.HasPrefix(e.Code, "LegacyAdminKey"):
		return rejectedCredential("Convex", e, "Convex rejected the deploy key (%s); make a new one under Deploy keys in the deployment's Settings", msg)
	case e.Code == "OperationNotPermitted":
		return refused(e, "the deploy key may not read the deployment's data (%s); make one with the deployment:data:view permission", msg)
	case e.Code == "StreamingExportNotEnabled":
		return refused(e, "Convex offers streaming export, which Helix reads through, on its Pro plan only (%s); upgrade the team under Team settings › Billing in the Convex dashboard", msg)
	case status == http.StatusNotFound:
		return refused(e, "no Convex deployment API answered at %s; check the deployment's URL on its Settings page", c.url)
	case status == http.StatusTooManyRequests:
		return refused(errors.Join(e, rateLimitOf(header)), "the Convex deployment limited Helix's requests (%s); Helix will retry", msg)
	}
	return refused(e, "the Convex deployment refused a request (%s)", msg)
}

// unreachable words a request that got no answer.
func (c *convexClient) unreachable(err error) error {
	switch {
	case errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded):
		return err
	case errors.Is(err, ErrPrivateAddress):
		return invalid("%s is not on the public internet; Helix can only reach public deployments", c.url)
	}
	return refused(err, "could not reach the Convex deployment at %s; check its URL, then test again", c.url)
}

// get is one GET of path, retried as fetch retries.
func (c *convexClient) get(ctx context.Context, path string, query url.Values) (int, []byte, error) {
	target := c.origin + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	status, header, body, err := fetchWithHeader(ctx, c.k.http, func() (*http.Request, error) {
		req, err := http.NewRequest(http.MethodGet, target, nil)
		if err == nil {
			req.Header = c.header()
		}
		return req, err
	})
	if err != nil {
		return 0, nil, c.unreachable(err)
	}
	if status != http.StatusOK && status != http.StatusNotFound {
		return status, nil, c.refusal(status, header, body)
	}
	return status, body, nil
}

// identity names the deployment the key reads: Convex Cloud's team,
// project and deployment ids, else "selfHosted". A deployment older than
// /api/v1/deployment_info (404), one of another kind, or one that won't
// tell a key with data:view alone (403, whose key it hasn't rejected) is
// named by its URL: a change read's cursor only needs a name that stays.
func (c *convexClient) identity(ctx context.Context) (string, error) {
	status, body, err := c.get(ctx, "/api/v1/deployment_info", nil)
	var refusal *convexAPIError
	switch {
	case errors.As(err, &refusal) && refusal.status == http.StatusForbidden && refusal.Code != "BadDeployKey" &&
		!strings.HasPrefix(refusal.Code, "LegacyAdminKey"):
		return "url:" + c.url, nil
	case err != nil:
		return "", err
	case status == http.StatusNotFound:
		return "url:" + c.url, nil
	}
	var info *struct {
		Kind      string `json:"kind"`
		TeamID    *int64 `json:"teamId"`
		ProjectID *int64 `json:"projectId"`
		ID        *int64 `json:"id"`
	}
	if err := json.Unmarshal(body, &info); err != nil || info == nil {
		return "", refused(err, "the server at %s doesn't answer as a Convex deployment; check its URL", c.url)
	}
	switch {
	case info.Kind == "cloud" && info.TeamID != nil && info.ProjectID != nil && info.ID != nil:
		return fmt.Sprintf("cloud:%d:%d:%d", *info.TeamID, *info.ProjectID, *info.ID), nil
	case info.Kind == "selfHosted":
		return "selfHosted:" + c.url, nil
	}
	return "url:" + c.url, nil
}

// Discover checks the key on the deployment's identity, then lists the
// app's tables from their shapes. A component's table is unavailable: the
// data sync reads it under its component's path, which a table's name
// doesn't hold. A chosen table the deployment no longer has is unavailable
// too, so its sync fails rather than drops it.
func (k *convexKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	c, err := k.client(src)
	if err != nil {
		return Discovery{}, err
	}
	var s ConvexSettings
	_ = json.Unmarshal(src.Settings, &s) // client read it
	if _, err := c.identity(ctx); err != nil {
		return Discovery{}, err
	}
	status, body, err := c.get(ctx, "/api/json_schemas", url.Values{
		"format": {"export_json"}, "byComponent": {"true"}, "includeExportSizes": {"true"}})
	if err != nil {
		return Discovery{}, err
	}
	if status == http.StatusNotFound {
		return Discovery{}, c.refusal(status, nil, body)
	}
	root, components, err := convexSchemas(body)
	if err != nil {
		return Discovery{}, refused(err, "the Convex deployment's table shapes couldn't be read; Helix will retry")
	}
	var d Discovery
	for _, name := range slices.Sorted(maps.Keys(root)) {
		d.Tables = append(d.Tables, convexTable(name, root[name], root))
	}
	for _, path := range slices.Sorted(maps.Keys(components)) {
		for _, table := range components[path] {
			d.Unavailable = append(d.Unavailable, Unavailable{Name: path + "/" + table,
				Reason: "a table of the " + path + " component; Helix reads the app's own tables"})
		}
	}
	if len(d.Tables) == 0 {
		return Discovery{}, refused(nil, "the Convex deployment has no tables of its own yet; add the app's tables, then test again")
	}
	for _, t := range s.Tables {
		if root[t] == nil && !slices.ContainsFunc(d.Unavailable, func(u Unavailable) bool { return u.Name == t }) {
			d.Unavailable = append(d.Unavailable, Unavailable{Name: t, Reason: "the deployment has no table " + t + "; choose the tables again"})
		}
	}
	return d, nil
}

// convexSchemas reads json_schemas' answer: by component path, each table's
// JSON Schema. The root component's tables come back by name; every other
// component's names are listed. A deployment that ignores byComponent
// answers with the root's tables alone.
func convexSchemas(body []byte) (root map[string]json.RawMessage, components map[string][]string, err error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		return nil, nil, err
	}
	if _, byComponent := top[""]; !byComponent && convexFlat(top) {
		return top, nil, nil
	}
	components = map[string][]string{}
	for path, raw := range top {
		var tables map[string]json.RawMessage
		if err := json.Unmarshal(raw, &tables); err != nil {
			return nil, nil, fmt.Errorf("component %q: %w", path, err)
		}
		if path == "" {
			root = tables
			continue
		}
		components[path] = slices.Sorted(maps.Keys(tables))
	}
	return root, components, nil
}

// convexFlat says top is json_schemas' answer without components: a table
// to its schema, an object with a "type", where a component maps tables.
func convexFlat(top map[string]json.RawMessage) bool {
	for _, raw := range top {
		var schema struct {
			Type *string `json:"type"`
		}
		if json.Unmarshal(raw, &schema) == nil && schema.Type != nil {
			return true
		}
	}
	return false
}

// convexSchema is the part of a JSON Schema json_schemas writes that
// columns read.
type convexSchema struct {
	Type        string                     `json:"type"`
	Description string                     `json:"$description"`
	Properties  map[string]json.RawMessage `json:"properties"`
	Required    []string                   `json:"required"`
	AnyOf       []json.RawMessage          `json:"anyOf"`
	// DocumentCount is includeExportSizes's count of the table's documents.
	DocumentCount *int64 `json:"documentCount"`
}

// convexTable is a table from its schema: keyed by _id, its columns its
// top-level fields (_id and _creationTime first, then by name), each typed
// by convexType, and a foreign key for each field of ids of a table in
// tables. A table whose shape isn't an object (none yet) has the two
// system fields.
func convexTable(name string, raw json.RawMessage, tables map[string]json.RawMessage) Table {
	t := Table{Name: name, PrimaryKey: []string{"_id"}}
	var schema convexSchema
	_ = json.Unmarshal(raw, &schema) // a shape that isn't an object reads as one with no fields
	t.EstimatedRows = schema.DocumentCount
	t.Columns = []Column{{Name: "_id", Type: "id"}, {Name: "_creationTime", Type: "float64"}}
	for _, f := range slices.Sorted(maps.Keys(schema.Properties)) {
		if f == "_id" || f == "_creationTime" {
			continue
		}
		typ, ref, nullable := convexType(schema.Properties[f])
		t.Columns = append(t.Columns, Column{Name: f, Type: typ, Nullable: nullable || !slices.Contains(schema.Required, f)})
		if ref != "" && tables[ref] != nil {
			t.ForeignKeys = append(t.ForeignKeys, foreignKey(f, ref, "_id"))
		}
	}
	return t
}

// convexType is a field's column type in Convex's own words (id, string,
// int64, float64, boolean, bytes, object, array, null), the table its ids
// reference, and whether it may be null. A union of one type and null is
// that type, nullable; of int64 and float64, float64 (both are JSON
// numbers); of anything else, any, as is a field of any shape. Values are
// kept as the data sync writes them (Convex's export JSON), so no column
// loses a value to its type.
func convexType(raw json.RawMessage) (typ, ref string, nullable bool) {
	var s convexSchema
	if json.Unmarshal(raw, &s) != nil {
		return "any", "", true
	}
	if len(s.AnyOf) > 0 {
		if s.Description == "float64" {
			return "float64", "", false
		}
		var types []string
		for _, member := range s.AnyOf {
			t, r, null := convexType(member)
			switch {
			case null && t == "null":
				nullable = true
			case !slices.Contains(types, t):
				types, ref = append(types, t), r
			}
		}
		switch {
		case len(types) == 0:
			return "null", "", true
		case len(types) == 1:
			return types[0], ref, nullable
		case len(types) == 2 && slices.Contains(types, "int64") && slices.Contains(types, "float64"):
			return "float64", "", nullable
		}
		return "any", "", nullable
	}
	switch {
	case s.Type == "string" && strings.HasPrefix(s.Description, "Id(") && strings.HasSuffix(s.Description, ")"):
		return "id", strings.TrimSuffix(strings.TrimPrefix(s.Description, "Id("), ")"), false
	case s.Type == "string", s.Type == "boolean", s.Type == "array":
		return s.Type, "", false
	case s.Type == "number" && s.Description == "int64":
		return "int64", "", false
	case s.Type == "number":
		return "float64", "", false
	case s.Type == "object" && s.Description == "base64 bytes":
		return "bytes", "", false
	case s.Type == "object":
		return "object", "", false
	case s.Type == "null":
		return "null", "", true
	}
	return "any", "", true
}

// Sync writes every document of table: from the read a Start made, else
// (a table Start let go, one it didn't follow, a Reset, a reconcile) from a
// data sync of table alone. Convex lists that sync among the deployment's
// active ones and offers no way to end it; it is left to Convex.
func (k *convexKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	if src.convex != nil {
		if spool, ok := src.convex.tables[table.Name]; ok {
			return table, stagingOf(ctx).Replay(func() error { return spool.replay(table.Name, w) })
		}
	}
	c, err := k.client(src)
	if err != nil {
		return table, err
	}
	read, _, err := c.read(ctx, []string{table.Name})
	if err != nil {
		return table, err
	}
	defer read.close()
	// A read of one table lets none go: a table past the read's limits is
	// past its own.
	return table, stagingOf(ctx).Replay(func() error { return read.tables[table.Name].replay(table.Name, w) })
}

// convexCursor is where a change read starts: the data sync's cursor, the
// tables it selects, and the deployment it reads (identity), so a cursor of
// another deployment is never sent.
type convexCursor struct {
	Deployment string   `json:"deployment"`
	Tables     []string `json:"tables"`
	Cursor     string   `json:"cursor"`
}

// Start reads tables in full, now, and binds the read to the Source it
// returns, so the full read after it writes what this read saw: the cursor
// it returns follows exactly that read. Close removes the read's files.
func (k *convexKind) Start(ctx context.Context, src Source, tables []Table) (Start, error) {
	c, err := k.client(src)
	if err != nil {
		return Start{}, err
	}
	deployment, err := c.identity(ctx)
	if err != nil {
		return Start{}, err
	}
	names := convexNames(tables)
	read, next, err := c.read(ctx, names)
	if err != nil {
		return Start{}, err
	}
	cursor, err := json.Marshal(convexCursor{Deployment: deployment, Tables: names, Cursor: next})
	if err != nil {
		read.close()
		return Start{}, err
	}
	bound := src
	bound.convex = read
	return Start{Cursor: cursor, Source: &bound, Close: read.close}, nil
}

// convexNames is tables' names, sorted.
func convexNames(tables []Table) []string {
	names := make([]string, 0, len(tables))
	for _, t := range tables {
		names = append(names, t.Name)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// Changes reads the data sync from cursor until it is up to date: each
// value an upsert, or a delete when Convex deleted it, in the order Convex
// wrote them. A table the cursor didn't select, or one a page truncates
// (Convex replaced it whole, as an import does), is Reset, and its values
// are skipped: the syncer reads it again in full, and the stream follows it
// from the cursor returned. A cursor of another deployment, or one Convex
// no longer resumes, expires.
func (k *convexKind) Changes(ctx context.Context, src Source, tables []Table, cursor json.RawMessage, w ChangeWriter) (json.RawMessage, error) {
	var cur convexCursor
	if err := json.Unmarshal(cursor, &cur); err != nil || cur.Cursor == "" {
		return nil, ErrCursorExpired
	}
	c, err := k.client(src)
	if err != nil {
		return nil, err
	}
	deployment, err := c.identity(ctx)
	if err != nil {
		return nil, err
	}
	if deployment != cur.Deployment {
		return nil, fmt.Errorf("%w: the cursor is another deployment's", ErrCursorExpired)
	}
	names := convexNames(tables)
	skip := map[string]bool{}
	for _, name := range names {
		// The stream traverses a newly selected table's snapshot, whose
		// values are skipped: the syncer's full read of it (Sync) traverses
		// it again in a data sync of its own. A change read can't serve that
		// full read, and a table is newly selected once.
		if !slices.Contains(cur.Tables, name) {
			w.Reset(name, "newly selected")
			skip[name] = true
		}
	}
	next, err := c.stream(ctx, cur.Cursor, names, func(page *convexPage) error {
		for _, t := range page.truncates {
			if t.Component == "" && slices.Contains(names, t.Table) && !skip[t.Table] {
				w.Reset(t.Table, "Convex replaced the table")
				skip[t.Table] = true
			}
		}
		return page.each(func(e convexEntry) error {
			if e.Component != "" || skip[e.Table] || !slices.Contains(names, e.Table) {
				return nil
			}
			if e.Deleted {
				return w.Delete(e.Table, map[string]any{"_id": e.ID})
			}
			return w.UpsertJSON(e.Table, e.Value)
		})
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(convexCursor{Deployment: deployment, Tables: names, Cursor: next})
}

// read runs a data sync of tables from no cursor until it is up to date,
// keeping each table's documents in a spool, and returns them and the
// cursor after the read. On an error it holds nothing.
func (c *convexClient) read(ctx context.Context, tables []string) (*convexRead, string, error) {
	dir, err := os.MkdirTemp(c.limits.TempDir, "foundry-convex-*")
	if err != nil {
		return nil, "", err
	}
	read := &convexRead{dir: dir, tables: map[string]*convexSpool{}, limits: c.limits}
	for i, name := range tables {
		spool, err := newConvexSpool(filepath.Join(dir, fmt.Sprintf("table-%d", i)))
		if err != nil {
			read.close()
			return nil, "", err
		}
		read.tables[name] = spool
	}
	staging := stagingOf(ctx)
	next, err := c.stream(ctx, "", tables, func(page *convexPage) error {
		for _, t := range page.truncates {
			if t.Component == "" {
				if err := read.reset(t.Table); err != nil {
					return err
				}
			}
		}
		return page.each(func(e convexEntry) error {
			switch {
			case e.Component != "":
				return nil
			case e.Deleted:
				read.drop(e.Table, e.ID)
				return nil
			}
			staging.Staged()
			return read.put(e.Table, e.ID, e.Value)
		})
	})
	if err != nil {
		read.close()
		return nil, "", err
	}
	return read, next, nil
}

// stream pages through the data sync of tables from cursor ("" for none),
// handing each page to apply once it is spooled whole, until a page is
// upToDate, and returns the cursor after it. Each page is one request:
// Convex says hasMore on every page, so status alone says when to stop.
func (c *convexClient) stream(ctx context.Context, cursor string, tables []string, apply func(*convexPage) error) (string, error) {
	scratch, err := os.CreateTemp(c.limits.TempDir, "foundry-convex-page-*")
	if err != nil {
		return "", err
	}
	defer func() {
		_ = scratch.Close()
		_ = os.Remove(scratch.Name())
	}()
	selection := convexSelection(tables)
	for range convexMaxPages {
		page, err := c.page(ctx, cursor, selection, scratch)
		if err != nil {
			return "", err
		}
		if err := apply(page); err != nil {
			return "", err
		}
		cursor = page.next
		if page.status == "upToDate" {
			return cursor, nil
		}
	}
	return "", refused(nil, "the Convex deployment's data sync wasn't up to date after %d pages; Helix will retry", convexMaxPages)
}

// convexSelection selects tables of the root component, and nothing else.
// A table's name never starts with an underscore, so none is "_other".
func convexSelection(tables []string) map[string]any {
	root := map[string]any{"_other": "excluded"}
	for _, t := range tables {
		root[t] = map[string]string{"_other": "included"}
	}
	return map[string]any{"_other": "excluded", "": root}
}

// convexPage is one data sync page: its status, truncates and next cursor,
// and its values, spooled in a file one JSON object a line.
type convexPage struct {
	status    string
	truncates []convexTableRef
	next      string
	values    *os.File
}

type convexTableRef struct {
	Component string `json:"component"`
	Table     string `json:"table"`
}

// convexEntry is one value of a page: a document's revision, or with
// Deleted, its tombstone, whose Value holds only _id.
type convexEntry struct {
	Component string          `json:"component"`
	Table     string          `json:"table"`
	Deleted   bool            `json:"deleted"`
	Value     json.RawMessage `json:"value"`
	ID        string          `json:"-"`
}

// each hands every value of the page to fn in the order Convex wrote them.
func (p *convexPage) each(fn func(convexEntry) error) error {
	if _, err := p.values.Seek(0, io.SeekStart); err != nil {
		return err
	}
	r := bufio.NewReaderSize(p.values, 1<<20)
	for {
		line, err := r.ReadBytes('\n')
		if errors.Is(err, io.EOF) && len(line) == 0 {
			return nil
		}
		if err != nil {
			return err
		}
		var e convexEntry
		if err := json.Unmarshal(line, &e); err != nil {
			return err
		}
		var doc struct {
			ID string `json:"_id"`
		}
		if err := json.Unmarshal(e.Value, &doc); err != nil || doc.ID == "" {
			return refused(err, "the Convex deployment sent a document of %s without its _id", e.Table)
		}
		e.ID = doc.ID
		if err := fn(e); err != nil {
			return err
		}
	}
}

// page posts one data sync request and spools its values into scratch,
// retrying a rate limit, a server error, a request that got no answer and
// an answer that broke off as fetch does: the request only reads, and
// nothing of a page is applied until all of it is here.
//
// A request with a cursor that Convex refuses (any 4xx but a rejected key,
// 403 and 429) asks for a full read (ErrCursorExpired): Convex documents no
// words for a cursor it won't resume, and one full read too many is better
// than a connector stuck on a cursor.
func (c *convexClient) page(ctx context.Context, cursor string, selection map[string]any, scratch *os.File) (*convexPage, error) {
	args := map[string]any{"selection": selection}
	if cursor != "" {
		args["cursor"] = cursor
	}
	payload, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.origin+"/api/v1/data/sync", bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header = c.header()
		req.Header.Set("Content-Type", "application/json")
		readOnly(req)
		var status int
		var retryAfter string
		var failure error
		if res, err := c.k.http.Do(req); err != nil {
			failure = c.unreachable(err)
			if ctx.Err() != nil || errors.Is(err, ErrPrivateAddress) || attempt >= maxRetries {
				return nil, failure
			}
		} else if res.StatusCode == http.StatusOK {
			body := &convexBody{Reader: res.Body}
			page, err := convexDecodePage(body, scratch)
			res.Body.Close()
			if err == nil {
				return page, nil
			}
			failure = refused(err, "the Convex deployment's answer to a data sync request couldn't be read; Helix will retry")
			// Only an answer that broke off is asked again: one that came
			// whole and doesn't read would come the same.
			if body.err == nil || ctx.Err() != nil || attempt >= maxRetries {
				return nil, failure
			}
		} else {
			raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
			res.Body.Close()
			if err != nil {
				if err = resend(ctx, req, attempt, err); err == nil {
					continue
				}
				return nil, c.unreachable(err)
			}
			status, retryAfter = res.StatusCode, res.Header.Get("Retry-After")
			failure = c.refusal(status, res.Header, raw)
			var auth *AuthError
			if cursor != "" && status/100 == 4 && status != http.StatusForbidden && status != http.StatusTooManyRequests &&
				!errors.Is(failure, ErrCursorExpired) && !errors.As(failure, &auth) {
				log.From(ctx).Warn("convex: the deployment refused a data sync cursor; reading in full", "status", status, "err", failure)
				return nil, fmt.Errorf("%w: %w", ErrCursorExpired, failure)
			}
			retry := status == http.StatusTooManyRequests ||
				status >= 500 && status != http.StatusNotImplemented && status != http.StatusHTTPVersionNotSupported
			if !retry || attempt >= maxRetries || longWait(ctx, retryAfter) {
				return nil, failure
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(retryBackoff(attempt, retryAfter)):
		}
	}
}

// convexBody is an answer's body that keeps the error its reading broke off
// with, if any: the connection, not the JSON.
type convexBody struct {
	io.Reader
	err error
}

func (b *convexBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		b.err = err
	}
	return n, err
}

// convexDecodePage reads one page from body, its values one at a time into
// scratch, emptied first, so a page as large as Convex sends is never held
// whole. A page without a known status or a cursor is refused.
func convexDecodePage(body io.Reader, scratch *os.File) (*convexPage, error) {
	if err := scratch.Truncate(0); err != nil {
		return nil, err
	}
	if _, err := scratch.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	out := bufio.NewWriterSize(scratch, 1<<20)
	page := &convexPage{values: scratch}
	dec := json.NewDecoder(bufio.NewReaderSize(body, 1<<20))
	if err := convexDelim(dec, '{'); err != nil {
		return nil, err
	}
	var written int64
	var compact bytes.Buffer
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		switch key, _ := tok.(string); key {
		case "status":
			var status struct {
				Type string `json:"type"`
			}
			if err := dec.Decode(&status); err != nil {
				return nil, err
			}
			page.status = status.Type
		case "truncates":
			if err := dec.Decode(&page.truncates); err != nil {
				return nil, err
			}
		case "pagination":
			var p struct {
				NextCursor *string `json:"nextCursor"`
			}
			if err := dec.Decode(&p); err != nil {
				return nil, err
			}
			if p.NextCursor != nil {
				page.next = *p.NextCursor
			}
		case "values":
			if err := convexDelim(dec, '['); err != nil {
				return nil, err
			}
			for dec.More() {
				var value json.RawMessage
				if err := dec.Decode(&value); err != nil {
					return nil, err
				}
				compact.Reset()
				if err := json.Compact(&compact, value); err != nil {
					return nil, err
				}
				compact.WriteByte('\n')
				if written += int64(compact.Len()); written > convexMaxPageBytes {
					return nil, fmt.Errorf("a page holds more than %s of values", FormatBytes(convexMaxPageBytes))
				}
				if _, err := out.Write(compact.Bytes()); err != nil {
					return nil, err
				}
			}
			if err := convexDelim(dec, ']'); err != nil {
				return nil, err
			}
		default:
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return nil, err
			}
		}
	}
	if err := convexDelim(dec, '}'); err != nil {
		return nil, err
	}
	switch {
	case page.status != "snapshotting" && page.status != "stale" && page.status != "upToDate":
		return nil, fmt.Errorf("a page with status %q", page.status)
	case page.next == "":
		return nil, errors.New("a page without a cursor")
	}
	return page, out.Flush()
}

// convexDelim reads the delimiter want.
func convexDelim(dec *json.Decoder, want json.Delim) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok != want {
		return fmt.Errorf("got %v, want %v", tok, want)
	}
	return nil
}

// convexRead is a full read's tables, each in its spool, in one directory,
// which together hold no more than one table may: limits.MaxRows live
// documents (their index is in memory) and twice limits.MaxBytes on disk,
// revisions included. A table past either alone is over (its spool keeps
// only why); a table that takes the read past them is let go (its spool is
// removed), and Sync reads it alone, from a data sync newer than the
// read's cursor, which the next change read replays from where it starts.
// A read of one table lets none go: it is over first.
type convexRead struct {
	dir    string
	tables map[string]*convexSpool
	limits Limits
	// docs and bytes are what every spool holds together.
	docs, bytes int64
}

// close removes the read's files.
func (r *convexRead) close() {
	for _, spool := range r.tables {
		_ = spool.file.Close()
	}
	_ = os.RemoveAll(r.dir)
}

// put records a revision of document id of table, unless table is over or
// let go, or isn't the read's.
func (r *convexRead) put(table, id string, value json.RawMessage) error {
	spool := r.tables[table]
	if spool == nil || spool.over != nil {
		return nil
	}
	docs, bytes := len(spool.live), spool.bytes
	err := spool.put(id, value)
	r.docs += int64(len(spool.live) - docs)
	r.bytes += spool.bytes - bytes
	if err != nil {
		return err
	}
	switch {
	case int64(len(spool.live)) > r.limits.MaxRows:
		return r.exceed(table, fmt.Errorf("%w of %d", snapshot.ErrRowLimit, r.limits.MaxRows))
	case spool.bytes > 2*r.limits.MaxBytes:
		return r.exceed(table, fmt.Errorf("%w of %d", snapshot.ErrByteLimit, r.limits.MaxBytes))
	case r.docs > r.limits.MaxRows || r.bytes > 2*r.limits.MaxBytes:
		r.docs -= int64(len(spool.live))
		r.bytes -= spool.bytes
		_ = spool.file.Close()
		_ = os.Remove(spool.file.Name())
		delete(r.tables, table)
	}
	return nil
}

// exceed empties table's spool, keeping why it is over.
func (r *convexRead) exceed(table string, over error) error {
	spool := r.tables[table]
	r.docs -= int64(len(spool.live))
	r.bytes -= spool.bytes
	if err := spool.reset(); err != nil {
		return err
	}
	spool.over = over
	return nil
}

// drop forgets document id of table.
func (r *convexRead) drop(table, id string) {
	spool := r.tables[table]
	if spool == nil {
		return
	}
	docs := len(spool.live)
	delete(spool.live, convexIDKey(id))
	r.docs -= int64(docs - len(spool.live))
}

// reset empties table's spool, over or not: Convex replaced it whole.
func (r *convexRead) reset(table string) error {
	spool := r.tables[table]
	if spool == nil {
		return nil
	}
	r.docs -= int64(len(spool.live))
	r.bytes -= spool.bytes
	return spool.reset()
}

// convexSpool is one table's documents in a full read: every revision the
// sync sent, in a file, and in memory each live document's newest record,
// by a 128-bit hash of its _id. Over, it holds nothing and says why.
type convexSpool struct {
	file  *os.File
	out   *bufio.Writer
	n     int32
	bytes int64
	live  map[[16]byte]int32
	over  error
}

func newConvexSpool(path string) (*convexSpool, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	return &convexSpool{file: f, out: bufio.NewWriterSize(f, 1<<20), live: map[[16]byte]int32{}}, nil
}

func convexIDKey(id string) [16]byte {
	sum := sha256.Sum256([]byte(id))
	return [16]byte(sum[:16])
}

func (s *convexSpool) reset() error {
	s.out.Reset(s.file)
	if err := s.file.Truncate(0); err != nil {
		return err
	}
	if _, err := s.file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	s.n, s.bytes, s.live, s.over = 0, 0, map[[16]byte]int32{}, nil
	return nil
}

// put records a revision of document id: its key, its length, its value.
func (s *convexSpool) put(id string, value json.RawMessage) error {
	key := convexIDKey(id)
	var head [20]byte
	copy(head[:16], key[:])
	binary.LittleEndian.PutUint32(head[16:], uint32(len(value)))
	if _, err := s.out.Write(head[:]); err != nil {
		return err
	}
	if _, err := s.out.Write(value); err != nil {
		return err
	}
	s.bytes += int64(len(value)) + 20
	s.live[key] = s.n
	s.n++
	return nil
}

// replay writes each live document's newest revision to w, in the order
// the sync sent them; a spool over a limit returns why.
func (s *convexSpool) replay(table string, w RowWriter) error {
	if s.over != nil {
		return fmt.Errorf("table %s: %w", table, s.over)
	}
	if err := s.out.Flush(); err != nil {
		return err
	}
	r := bufio.NewReaderSize(io.NewSectionReader(s.file, 0, s.bytes), 1<<20)
	var head [20]byte
	var value []byte
	for i := int32(0); i < s.n; i++ {
		if _, err := io.ReadFull(r, head[:]); err != nil {
			return fmt.Errorf("read table %s's spool: %w", table, err)
		}
		size := binary.LittleEndian.Uint32(head[16:])
		if cap(value) < int(size) {
			value = make([]byte, size)
		}
		value = value[:size]
		if _, err := io.ReadFull(r, value); err != nil {
			return fmt.Errorf("read table %s's spool: %w", table, err)
		}
		if newest, ok := s.live[[16]byte(head[:16])]; !ok || newest != i {
			continue
		}
		if err := w.WriteJSON(value); err != nil {
			return err
		}
	}
	return nil
}
