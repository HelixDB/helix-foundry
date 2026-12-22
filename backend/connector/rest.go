package connector

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/helixdb/helix-foundry/backend/snapshot"
)

const (
	restReportMethod = "REPORT_POST"
	restPageBudget   = 1000
	restConfigLimit  = 64 << 10
)

var (
	restName                 = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
	restKeyNumber            = regexp.MustCompile(`^-?[1-9][0-9]*$|^0$`)
	restPathSegment          = regexp.MustCompile(`^[a-zA-Z0-9_.~:@!$&'()*+,;=-]+$`)
	_               Targeted = (*restKind)(nil)
	_               PassKind = (*restKind)(nil)
)

// restSettings are a declarative read from one HTTPS origin. Authentication
// goes in Source.Secret, never in the definition.
type restSettings struct {
	URL    string      `json:"url"`
	Auth   string      `json:"auth"`
	Root   restStream  `json:"root"`
	Child  *restStream `json:"child,omitempty"`
	Window *restWindow `json:"window,omitempty"`
}

type restStream struct {
	Name        string            `json:"name"`
	Path        string            `json:"path"`
	Method      string            `json:"method,omitempty"`
	Rows        string            `json:"rows"`
	Key         []string          `json:"key"`
	Columns     []string          `json:"columns,omitempty"`
	CursorPath  string            `json:"cursor_path,omitempty"`
	CursorParam string            `json:"cursor_param,omitempty"`
	Query       map[string]string `json:"query,omitempty"`
	Body        json.RawMessage   `json:"body,omitempty"`
}

type restWindow struct {
	Days   int    `json:"days"`
	Column string `json:"column"`
}

type restKind struct{ http *http.Client }

func (*restKind) Name() string        { return "rest" }
func (*restKind) DisplayName() string { return "REST API" }
func (*restKind) Hint(string) string  { return "Configured" }

func parseRESTSettings(raw json.RawMessage) (restSettings, error) {
	var s restSettings
	if len(raw) > restConfigLimit || !json.Valid(raw) {
		return s, invalid("enter a valid REST definition (up to 64 KiB)")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&s); err != nil {
		return s, invalid("invalid REST definition; check the supported fields and types")
	}
	u, err := url.Parse(strings.TrimSpace(s.URL))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return s, invalid("enter an HTTPS origin without a path, query or credentials")
	}
	s.URL = "https://" + strings.ToLower(u.Host)
	if s.Auth != "bearer" && s.Auth != "basic" {
		return s, invalid("set REST auth to bearer or basic")
	}
	if err := s.Root.validate(nil); err != nil {
		return s, err
	}
	if c := s.Child; c != nil {
		if c.Name == s.Root.Name {
			return s, invalid("REST root and child need different table names")
		}
		if err := c.validate(s.Root.Key); err != nil {
			return s, err
		}
		for _, key := range s.Root.Key {
			if slices.Contains(c.Key, "parent_"+key) || slices.Contains(c.Columns, "parent_"+key) {
				return s, invalid("REST child parent key columns must not be supplied")
			}
		}
	}
	if w := s.Window; w != nil {
		if w.Days < 1 || w.Days > 366 || !restName.MatchString(w.Column) ||
			len(s.Root.Columns) > 0 && !slices.Contains(s.Root.Columns, w.Column) {
			return s, invalid("set a REST window of 1–366 days and its output date column")
		}
		// Demand both bounds in the request, not just in the response check.
		bounds := restBounds{from: "{from}", to: "{to}"}
		for _, value := range s.Root.Query {
			bounds.string(value)
		}
		bounds.body(s.Root.Body)
		if !bounds.foundFrom || !bounds.foundTo {
			return s, invalid("the REST root query or body needs both {from} and {to} window bounds")
		}
		if s.Child != nil && len(s.Root.Key) != 1 {
			return s, invalid("REST windows with a child table require a single parent key column")
		}
	}
	return s, nil
}

func (s restStream) validate(parentKey []string) error {
	if !restName.MatchString(s.Name) || len(s.Key) == 0 || !restNames(s.Key) || !restNames(s.Columns) {
		return invalid("give each REST table a name and a non-empty key of unique column names")
	}
	for _, col := range s.Key {
		if len(s.Columns) > 0 && !slices.Contains(s.Columns, col) {
			return invalid("REST array rows must name every key column")
		}
	}
	if !strings.HasPrefix(s.Path, "/") {
		return invalid("REST endpoints must be paths on the configured origin")
	}
	keys := slices.Clone(parentKey)
	segments := strings.Split(strings.TrimPrefix(s.Path, "/"), "/")
	for at, segment := range segments {
		if segment == "" && at == len(segments)-1 {
			break // root path or a significant trailing slash
		}
		i := slices.Index(keys, strings.TrimSuffix(strings.TrimPrefix(segment, "{"), "}"))
		if i >= 0 && strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}") {
			keys = slices.Delete(keys, i, i+1)
		} else if !restPathSegment.MatchString(segment) || segment == "." || segment == ".." {
			return invalid("REST endpoint paths need literal segments or whole parent key placeholders")
		}
	}
	if len(keys) != 0 {
		return invalid("the REST child path needs each parent key once")
	}
	if (s.CursorParam == "") != (s.CursorPath == "") {
		return invalid("REST cursor pagination needs a cursor path and query parameter")
	}
	if _, used := s.Query[s.CursorParam]; s.CursorParam != "" && used {
		return invalid("the REST cursor parameter must not also be in the fixed query")
	}
	switch s.Method {
	case "", http.MethodGet:
		if len(s.Body) == 0 {
			return nil
		}
	case restReportMethod:
		var body map[string]json.RawMessage
		if len(parentKey) == 0 && json.Unmarshal(s.Body, &body) == nil && body != nil {
			return nil
		}
	}
	return invalid("REST supports GET without a body or an explicitly read-only root REPORT_POST with a JSON object")
}

func restNames(names []string) bool {
	for i, name := range names {
		if !restName.MatchString(name) || slices.Contains(names[:i], name) {
			return false
		}
	}
	return true
}

func (*restKind) Prepare(src Source) (json.RawMessage, error) {
	s, err := parseRESTSettings(src.Settings)
	if err != nil {
		return nil, err
	}
	user, password, basic := strings.Cut(src.Secret, ":")
	if src.Secret == "" || len(src.Secret) > 4096 || strings.ContainsFunc(src.Secret, unicode.IsControl) ||
		s.Auth == "basic" && (!basic || user == "" || password == "") ||
		s.Auth == "bearer" && strings.ContainsFunc(src.Secret, unicode.IsSpace) {
		return nil, invalid("enter a read-only bearer token or a basic username:password credential")
	}
	return json.Marshal(s)
}

func (*restKind) Target(settings json.RawMessage) (string, error) {
	s, err := parseRESTSettings(settings)
	return s.URL + " " + s.Auth, err
}

// RESTWindowed reports whether a REST definition retains rows from older reads.
func RESTWindowed(settings json.RawMessage) bool {
	s, _ := parseRESTSettings(settings)
	return s.Window != nil
}

func (s restSettings) tables() []Table {
	root := Table{Name: s.Root.Name, PrimaryKey: s.Root.Key, Columns: restColumns(s.Root.Columns)}
	if s.Child == nil {
		return []Table{root}
	}
	child := Table{Name: s.Child.Name, Columns: restColumns(s.Child.Columns)}
	for _, key := range root.PrimaryKey {
		column := "parent_" + key
		child.PrimaryKey = append(child.PrimaryKey, column)
		child.ForeignKeys = append(child.ForeignKeys, ForeignKey{Constraint: root.Name, Column: column, ReferencedTable: root.Name, ReferencedColumn: key})
	}
	child.PrimaryKey = append(child.PrimaryKey, s.Child.Key...)
	if len(child.Columns) > 0 {
		child.Columns = append(child.Columns, restColumns(child.PrimaryKey[:len(root.PrimaryKey)])...)
	}
	return []Table{root, child}
}

func restColumns(names []string) []Column {
	var out []Column
	for _, name := range names {
		out = append(out, Column{Name: name})
	}
	return out
}

func (k *restKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	s, err := parseRESTSettings(src.Settings)
	if err != nil {
		return Discovery{}, err
	}
	tables := s.tables()
	if src.ForSync {
		return Discovery{Tables: tables}, nil
	}
	// Probe one root page and (if there is a parent) one child page.
	r := k.read(src, s)
	rows, _, err := r.page(ctx, s.Root, s.Root.Path, "")
	if err != nil {
		return Discovery{}, err
	}
	if s.Window != nil {
		for _, row := range rows {
			if err := r.checkDate(row[s.Window.Column]); err != nil {
				return Discovery{}, err
			}
		}
	}
	if len(rows) > 0 && s.Child != nil {
		target, err := restChildPath(*s.Child, s.Root.Key, rows[0])
		if err != nil {
			return Discovery{}, err
		}
		children, _, err := r.page(ctx, *s.Child, target, "")
		if err != nil {
			return Discovery{}, err
		}
		for _, child := range children {
			if err := child.withParent(s.Root.Key, rows[0]); err != nil {
				return Discovery{}, err
			}
		}
	}
	return Discovery{Tables: tables}, nil
}

func (*restKind) Streams(Source) []Stream { return nil }

func (k *restKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	_, err := k.SyncPass(ctx, src, []Table{table}, map[string]RowWriter{table.Name: w}, nil)
	return table, err
}

func (k *restKind) SyncDocuments(ctx context.Context, src Source, table Table, w RowWriter, _ DocumentWriter) (Table, error) {
	return k.Sync(ctx, src, table, w)
}

func (k *restKind) SyncPass(ctx context.Context, src Source, tables []Table, writers map[string]RowWriter, _ DocumentWriter) ([]Table, error) {
	s, err := parseRESTSettings(src.Settings)
	if err != nil {
		return nil, err
	}
	root := writers[s.Root.Name]
	var child RowWriter
	if s.Child != nil {
		child = writers[s.Child.Name]
	}
	r := k.read(src, s)
	if s.Window != nil {
		if root != nil {
			if err := keepUnwrittenBefore(root, r.from, s.Window.Column); err != nil {
				return nil, err
			}
		}
		if child != nil {
			if root == nil {
				return nil, invalid("REST windowed child rows need the root table in the same read")
			}
			if err := keepUnwrittenOf(child, root, "parent_"+s.Root.Key[0]); err != nil {
				return nil, err
			}
		}
	}
	err = r.walk(ctx, s.Root, s.Root.Path, func(row restRow) error {
		if s.Window != nil {
			if err := r.checkDate(row[s.Window.Column]); err != nil {
				return err
			}
		}
		if root != nil {
			if err := writeRESTRow(root, row); err != nil {
				return err
			}
		}
		if child == nil {
			return nil
		}
		target, err := restChildPath(*s.Child, s.Root.Key, row)
		if err != nil {
			return err
		}
		return r.walk(ctx, *s.Child, target, func(item restRow) error {
			if err := item.withParent(s.Root.Key, row); err != nil {
				return err
			}
			return writeRESTRow(child, item)
		})
	})
	return tables, err
}

type restRow map[string]json.RawMessage

func (row restRow) withParent(keys []string, parent restRow) error {
	for _, key := range keys {
		name := "parent_" + key
		if _, ok := row[name]; ok {
			return invalid("REST response uses a reserved parent column")
		}
		row[name] = parent[key]
	}
	return nil
}

func writeRESTRow(w RowWriter, row restRow) error {
	return w.WriteJSON(encodeJSON(row))
}

func restChildPath(child restStream, keys []string, row restRow) (string, error) {
	path := child.Path
	for _, key := range keys {
		value := restScalar(row[key])
		if value == "" || value == "." || value == ".." || strings.ContainsAny(value, "/\\") ||
			strings.ContainsFunc(value, unicode.IsControl) {
			return "", invalid("REST parent key is not a usable path segment")
		}
		path = strings.ReplaceAll(path, "{"+key+"}", url.PathEscape(value))
	}
	return path, nil
}

func restScalar(raw json.RawMessage) string {
	var s string
	if len(raw) > 0 && raw[0] == '"' && json.Unmarshal(raw, &s) == nil {
		return s
	}
	if restKeyNumber.Match(raw) {
		return string(raw)
	}
	return ""
}

type restRead struct {
	k        *restKind
	src      Source
	settings restSettings
	from, to time.Time
	pages    int
}

func (k *restKind) read(src Source, s restSettings) restRead {
	r := restRead{k: k, src: src, settings: s}
	if s.Window != nil {
		r.to = time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, 1)
		r.from = r.to.AddDate(0, 0, -s.Window.Days)
	}
	return r
}

func (r restRead) checkDate(raw json.RawMessage) error {
	date := restScalar(raw)
	at, err := time.Parse(time.DateOnly, date)
	if err != nil {
		at, err = time.Parse(time.RFC3339, date)
	}
	if err != nil || at.Before(r.from) || !at.Before(r.to) {
		return invalid("REST row has an invalid or out-of-window date")
	}
	return nil
}

func (r *restRead) walk(ctx context.Context, stream restStream, path string, emit func(restRow) error) error {
	cursor := ""
	cursors, keys := map[string]bool{}, map[[16]byte]bool{}
	for {
		rows, next, err := r.page(ctx, stream, path, cursor)
		if err != nil {
			return err
		}
		for _, row := range rows {
			values := make(map[string]any, len(stream.Key))
			for _, col := range stream.Key {
				values[col] = row[col]
			}
			key, err := snapshot.KeyHash(stream.Key, values)
			if err != nil {
				return invalid("REST response has an invalid key")
			}
			if keys[key] {
				return invalid("REST response repeats a row key")
			}
			keys[key] = true
			if err := emit(row); err != nil {
				return err
			}
		}
		if next == "" {
			return nil
		}
		if cursors[next] {
			return invalid("REST pagination repeats a cursor")
		}
		cursors[next], cursor = true, next
	}
}

func (r *restRead) page(ctx context.Context, s restStream, path, cursor string) ([]restRow, string, error) {
	if r.pages >= restPageBudget {
		return nil, "", invalid("REST page budget exhausted before the read finished")
	}
	r.pages++
	bounds := restBounds{from: r.from.Format(time.DateOnly), to: r.to.Format(time.DateOnly)}
	q := url.Values{}
	for name, value := range s.Query {
		if r.settings.Window != nil {
			value = bounds.string(value)
		}
		q.Set(name, value)
	}
	if cursor != "" {
		q.Set(s.CursorParam, cursor)
	}
	target := r.settings.URL + path
	if len(q) > 0 {
		target += "?" + q.Encode()
	}
	method, body := http.MethodGet, s.Body
	if s.Method == restReportMethod {
		method = http.MethodPost
		if r.settings.Window != nil {
			body = bounds.body(body)
		}
	}
	status, header, response, err := fetchLimited(ctx, r.k.http, time.Minute, nil, func() (*http.Request, error) {
		req, err := http.NewRequest(method, target, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/json")
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/json")
			readOnly(req)
		}
		if r.settings.Auth == "basic" {
			user, password, _ := strings.Cut(r.src.Secret, ":")
			req.SetBasicAuth(user, password)
		} else {
			req.Header.Set("Authorization", "Bearer "+r.src.Secret)
		}
		return req, nil
	})
	switch {
	case ctx.Err() != nil:
		return nil, "", ctx.Err()
	case errors.Is(err, ErrPrivateAddress):
		return nil, "", invalid("REST destination is not public")
	case err != nil:
		// Transport errors can include the full URL, including query values
		// and provider cursors. Do not copy them into the sync status.
		return nil, "", refused(nil, "REST request could not be completed")
	case status == http.StatusTooManyRequests || status == http.StatusForbidden && (header.Get("Retry-After") != "" || spent(header)):
		lift := rateLimitOf(header)
		if lift == nil {
			lift = &RateLimitError{Until: time.Now().Add(time.Minute)}
		}
		return nil, "", refused(lift, "REST source rate limited the read")
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return nil, "", rejectedCredential("REST source", nil, "REST source denied access; check the credential and read scope")
	case status != http.StatusOK:
		return nil, "", refused(nil, "REST read returned HTTP %d", status)
	case len(response) >= maxPageBytes || !json.Valid(response):
		return nil, "", invalid("REST response is not a complete JSON page within the size limit")
	}
	var raw []json.RawMessage
	if json.Unmarshal(restValue(response, s.Rows), &raw) != nil || raw == nil {
		return nil, "", invalid("REST response did not contain the configured rows array")
	}
	rows := make([]restRow, 0, len(raw))
	for _, item := range raw {
		var row restRow
		if len(s.Columns) == 0 {
			if json.Unmarshal(item, &row) != nil || row == nil {
				return nil, "", invalid("REST response row is not a JSON object")
			}
		} else {
			var values []json.RawMessage
			if json.Unmarshal(item, &values) != nil || len(values) != len(s.Columns) {
				return nil, "", invalid("REST response row does not match the configured array columns")
			}
			row = make(restRow, len(values))
			for i, column := range s.Columns {
				row[column] = values[i]
			}
		}
		for _, column := range s.Key {
			if restScalar(row[column]) == "" {
				return nil, "", invalid("REST response has a missing or invalid key")
			}
		}
		rows = append(rows, row)
	}
	var next string
	if s.CursorPath != "" {
		token := restValue(response, s.CursorPath)
		if string(token) != "null" {
			next = restScalar(token)
			if next == "" || len(next) > 4096 {
				return nil, "", invalid("REST pagination requires a valid cursor or explicit null")
			}
		}
	}
	return rows, next, nil
}

func restValue(value json.RawMessage, path string) json.RawMessage {
	if path == "" {
		return value
	}
	for _, segment := range strings.Split(path, ".") {
		var fields map[string]json.RawMessage
		if json.Unmarshal(value, &fields) != nil {
			return nil
		}
		value = fields[segment]
	}
	return value
}

// Bounds replace whole values, never keys, substrings or fixed numbers in a
// report. The same walk validates that the prepared request uses both bounds.
type restBounds struct {
	from, to           string
	foundFrom, foundTo bool
}

func (b *restBounds) string(value string) string {
	switch value {
	case "{from}":
		b.foundFrom = true
		return b.from
	case "{to}":
		b.foundTo = true
		return b.to
	default:
		return value
	}
}

func (b *restBounds) replace(value any) any {
	switch v := value.(type) {
	case string:
		return b.string(v)
	case []any:
		for i, item := range v {
			v[i] = b.replace(item)
		}
	case map[string]any:
		for key, item := range v {
			v[key] = b.replace(item)
		}
	}
	return value
}

func (b *restBounds) body(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var body any
	// The method and JSON object are already checked by restStream.validate.
	if d.Decode(&body) != nil {
		return nil
	}
	return encodeJSON(b.replace(body))
}
