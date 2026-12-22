package connector

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/helixdb/helix-foundry/backend/snapshot"
)

const (
	restReportMethod  = "REPORT_POST"
	restPageBudget    = 1000
	restMaxPageBudget = 10000
	restConfigLimit   = 64 << 10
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
	URL          string      `json:"url"`
	Auth         string      `json:"auth"`
	Root         restStream  `json:"root"`
	Child        *restStream `json:"child,omitempty"`
	Window       *restWindow `json:"window,omitempty"`
	RequestLimit int         `json:"request_limit,omitempty"`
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
	Project     map[string]string `json:"project,omitempty"`
	Pagination  *restPagination   `json:"pagination,omitempty"`
	TotalRows   string            `json:"total_rows,omitempty"`
	SkipMissing bool              `json:"skip_missing,omitempty"`
}

type restPagination struct {
	CursorParams         map[string]string `json:"cursor_params,omitempty"`
	HasMore              string            `json:"has_more,omitempty"`
	AllowBoundaryOverlap bool              `json:"allow_boundary_overlap,omitempty"`
	PageParam            string            `json:"page_param,omitempty"`
	PagePath             string            `json:"page_path,omitempty"`
	TotalPages           string            `json:"total_pages,omitempty"`
}

type restWindow struct {
	Days          int    `json:"days"`
	Column        string `json:"column"`
	Timezone      string `json:"timezone,omitempty"`
	CompletedDays bool   `json:"completed_days,omitempty"`
	location      *time.Location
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
	if s.RequestLimit < 0 || s.RequestLimit > restMaxPageBudget {
		return s, invalid("REST request_limit must not exceed %d pages", restMaxPageBudget)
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
			if slices.Contains(c.Key, "parent_"+key) || slices.Contains(c.columnNames(), "parent_"+key) {
				return s, invalid("REST child parent key columns must not be supplied")
			}
		}
	}
	if w := s.Window; w != nil {
		columns := s.Root.columnNames()
		if w.Days < 1 || w.Days > 366 || !restName.MatchString(w.Column) ||
			len(columns) > 0 && !slices.Contains(columns, w.Column) {
			return s, invalid("set a REST window of 1–366 days and its output date column")
		}
		w.location = time.UTC
		if w.Timezone != "" {
			w.location, err = time.LoadLocation(w.Timezone)
			if err != nil || w.Timezone == "Local" {
				return s, invalid("set a REST window timezone to an IANA timezone name")
			}
		}
		// Demand both bounds in the request, not just in the response check.
		bounds := restBounds{from: "{from}", to: "{to}", through: "{through}"}
		for _, value := range s.Root.Query {
			bounds.string(value)
		}
		bounds.body(s.Root.Body)
		if !bounds.foundFrom || !bounds.foundTo {
			return s, invalid("the REST root query or body needs {from} and {to} or {through} window bounds")
		}
		if s.Child != nil && len(s.Root.Key) != 1 {
			return s, invalid("REST windows with a child table require a single parent key column")
		}
	}
	return s, nil
}

func (s restStream) validate(parentKey []string) error {
	columns := s.columnNames()
	if !restName.MatchString(s.Name) || len(s.Key) == 0 || !restNames(s.Key) || !restNames(columns) {
		return invalid("give each REST table a name and a non-empty key of unique column names")
	}
	if len(s.Columns) != 0 && len(s.Project) != 0 {
		return invalid("REST columns and project cannot be used together")
	}
	for _, path := range s.Project {
		if path == "" {
			return invalid("REST projected columns need a response row path")
		}
	}
	for _, col := range s.Key {
		if len(columns) > 0 && !slices.Contains(columns, col) {
			return invalid("REST mapped rows must name every key column")
		}
	}
	if s.SkipMissing && len(parentKey) == 0 {
		return invalid("REST skip_missing applies only to child reads")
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
	if p := s.Pagination; p != nil {
		paged := p.PageParam != "" || p.PagePath != "" || p.TotalPages != ""
		cursored := len(p.CursorParams) != 0 || p.HasMore != "" || p.AllowBoundaryOverlap
		if s.CursorParam != "" || paged == cursored ||
			paged && (p.PageParam == "" || p.PagePath == "" || p.TotalPages == "") ||
			cursored && (len(p.CursorParams) == 0 || p.HasMore == "") {
			return invalid("choose one complete REST pagination mode")
		}
		if _, used := s.Query[p.PageParam]; paged && used {
			return invalid("the REST page parameter must not also be in the fixed query")
		}
		for name, path := range p.CursorParams {
			if _, used := s.Query[name]; name == "" || path == "" || used {
				return invalid("REST cursor parameters need unique non-fixed query names and response paths")
			}
		}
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

func (s restStream) columnNames() []string {
	if len(s.Project) != 0 {
		return slices.Sorted(maps.Keys(s.Project))
	}
	return s.Columns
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
	user, _, basic := strings.Cut(src.Secret, ":")
	if src.Secret == "" || len(src.Secret) > 4096 || strings.ContainsFunc(src.Secret, unicode.IsControl) ||
		s.Auth == "basic" && (!basic || user == "") ||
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
	root := Table{Name: s.Root.Name, PrimaryKey: s.Root.Key, Columns: restColumns(s.Root.columnNames())}
	if s.Child == nil {
		return []Table{root}
	}
	child := Table{Name: s.Child.Name, Columns: restColumns(s.Child.columnNames())}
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
	page, err := r.page(ctx, s.Root, s.Root.Path, 1, nil)
	rows := page.rows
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
		page, err := r.page(ctx, *s.Child, target, 1, nil)
		if err != nil {
			return Discovery{}, err
		}
		for _, child := range page.rows {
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
		y, m, d := time.Now().In(s.Window.location).Date()
		// Store calendar labels at UTC midnight, like the snapshot writer's
		// date-only columns. The timezone picks the dates, not the instants.
		r.to = time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
		if !s.Window.CompletedDays {
			r.to = r.to.AddDate(0, 0, 1)
		}
		r.from = r.to.AddDate(0, 0, -s.Window.Days)
	}
	return r
}

func (r restRead) checkDate(raw json.RawMessage) error {
	date := restScalar(raw)
	at, err := time.Parse(time.DateOnly, date)
	if err != nil && r.settings.Window.Timezone == "" {
		at, err = time.Parse(time.RFC3339, date)
	}
	if err != nil || at.Before(r.from) || !at.Before(r.to) {
		return invalid("REST row has an invalid or out-of-window date")
	}
	return nil
}

func (r *restRead) walk(ctx context.Context, stream restStream, path string, emit func(restRow) error) error {
	var cursor url.Values
	var previous restRow
	var totalPages, totalRows int
	overlap := stream.Pagination != nil && stream.Pagination.AllowBoundaryOverlap
	cursors, keys := map[string]bool{}, map[[16]byte]bool{}
	for number := 1; ; number++ {
		page, err := r.page(ctx, stream, path, number, cursor)
		if err != nil {
			return err
		}
		if number == 1 {
			totalRows, totalPages = page.totalRows, page.totalPages
		} else if page.totalRows != totalRows {
			return invalid("REST total row count changed during pagination")
		} else if page.totalPages != totalPages {
			return invalid("REST total page count changed during pagination")
		}
		var last restRow
		for i, row := range page.rows {
			values := make(map[string]any, len(stream.Key))
			for _, col := range stream.Key {
				values[col] = row[col]
			}
			key, err := snapshot.KeyHash(stream.Key, values)
			if err != nil {
				return invalid("REST response has an invalid key")
			}
			if keys[key] {
				if overlap && i == 0 && maps.EqualFunc(previous, row, func(a, b json.RawMessage) bool { return bytes.Equal(a, b) }) {
					continue
				}
				return invalid("REST response repeats a row key")
			}
			keys[key] = true
			if overlap && i == len(page.rows)-1 {
				last = maps.Clone(row) // A child writer may add parent columns.
			}
			if err := emit(row); err != nil {
				return err
			}
		}
		previous = last
		if totalRows >= 0 && (len(keys) > totalRows || !page.more && len(keys) != totalRows) {
			return invalid("REST total row count does not match the read")
		}
		if !page.more {
			return nil
		}
		if next := page.cursor.Encode(); next != "" {
			if cursors[next] {
				return invalid("REST pagination repeats a cursor")
			}
			cursors[next] = true
		}
		cursor = page.cursor
	}
}

type restPage struct {
	rows       []restRow
	cursor     url.Values
	more       bool
	totalRows  int
	totalPages int
}

func (r *restRead) page(ctx context.Context, s restStream, path string, number int, cursor url.Values) (restPage, error) {
	page := restPage{totalRows: -1}
	limit := r.settings.RequestLimit
	if limit == 0 {
		limit = restPageBudget
	}
	if r.pages >= limit {
		return page, invalid("REST page budget exhausted before the read finished")
	}
	r.pages++
	bounds := restBounds{from: r.from.Format(time.DateOnly), to: r.to.Format(time.DateOnly), through: r.to.AddDate(0, 0, -1).Format(time.DateOnly)}
	q := url.Values{}
	for name, value := range s.Query {
		if r.settings.Window != nil {
			value = bounds.string(value)
		}
		q.Set(name, value)
	}
	maps.Copy(q, cursor)
	if p := s.Pagination; p != nil && p.PageParam != "" {
		q.Set(p.PageParam, strconv.Itoa(number))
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
		return page, ctx.Err()
	case errors.Is(err, ErrPrivateAddress):
		return page, invalid("REST destination is not public")
	case err != nil:
		// Transport errors can include the full URL, including query values
		// and provider cursors. Do not copy them into the sync status.
		return page, refused(nil, "REST request could not be completed")
	case status == http.StatusTooManyRequests || status == http.StatusForbidden && (header.Get("Retry-After") != "" || spent(header)):
		lift := rateLimitOf(header)
		if lift == nil {
			lift = &RateLimitError{Until: time.Now().Add(time.Minute)}
		}
		return page, refused(lift, "REST source rate limited the read")
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return page, rejectedCredential("REST source", nil, "REST source denied access; check the credential and read scope")
	case status == http.StatusNotFound && s.SkipMissing && number == 1:
		return page, nil
	case status != http.StatusOK:
		return page, refused(nil, "REST read returned HTTP %d", status)
	case len(response) >= maxPageBytes || !json.Valid(response):
		return page, invalid("REST response is not a complete JSON page within the size limit")
	}
	var raw []json.RawMessage
	if json.Unmarshal(restValue(response, s.Rows), &raw) != nil || raw == nil {
		return page, invalid("REST response did not contain the configured rows array")
	}
	page.rows = make([]restRow, 0, len(raw))
	for _, item := range raw {
		var row restRow
		switch {
		case len(s.Project) > 0:
			row = make(restRow, len(s.Project))
			for column, path := range s.Project {
				value := restValue(item, path)
				if value == nil {
					return page, invalid("REST response is missing a projected column")
				}
				row[column] = value
			}
		case len(s.Columns) > 0:
			var values []json.RawMessage
			if json.Unmarshal(item, &values) != nil || len(values) != len(s.Columns) {
				return page, invalid("REST response row does not match the configured array columns")
			}
			row = make(restRow, len(values))
			for i, column := range s.Columns {
				row[column] = values[i]
			}
		default:
			if json.Unmarshal(item, &row) != nil || row == nil {
				return page, invalid("REST response row is not a JSON object")
			}
		}
		for _, column := range s.Key {
			if restScalar(row[column]) == "" {
				return page, invalid("REST response has a missing or invalid key")
			}
		}
		page.rows = append(page.rows, row)
	}
	if err := page.pagination(s, response, number); err != nil {
		return page, err
	}
	if s.TotalRows != "" {
		page.totalRows = restCount(response, s.TotalRows)
		if page.totalRows < 0 || len(page.rows) > page.totalRows || number == 1 && !page.more && len(page.rows) != page.totalRows {
			return page, invalid("REST total row count is missing, invalid, or does not match the read")
		}
	}
	return page, nil
}

func (page *restPage) pagination(s restStream, response json.RawMessage, number int) error {
	switch p := s.Pagination; {
	case p != nil && p.PageParam != "":
		page.totalPages = restCount(response, p.TotalPages)
		if restCount(response, p.PagePath) != number || page.totalPages < 0 ||
			number > page.totalPages && !(number == 1 && page.totalPages == 0 && len(page.rows) == 0) ||
			len(page.rows) == 0 && (page.totalPages > 1 || number > 1) {
			return invalid("REST response does not match the requested page number or total pages")
		}
		page.more = number < page.totalPages
	case p != nil:
		switch string(restValue(response, p.HasMore)) {
		case "false":
			return nil
		case "true":
		default:
			return invalid("REST pagination requires a boolean has_more marker")
		}
		page.cursor = make(url.Values, len(p.CursorParams))
		size := 0
		for param, path := range p.CursorParams {
			value := restScalar(restValue(response, path))
			if value == "" || len(value) > 4096-size {
				return invalid("REST pagination requires a valid cursor in every configured field")
			}
			size += len(value)
			page.cursor.Set(param, value)
		}
		page.more = true
	case s.CursorPath != "":
		token := restValue(response, s.CursorPath)
		if string(token) != "null" {
			next := restScalar(token)
			if next == "" || len(next) > 4096 {
				return invalid("REST pagination requires a valid cursor or explicit null")
			}
			page.more = true
			page.cursor = url.Values{s.CursorParam: {next}}
		}
	}
	return nil
}

// Counts and page numbers are non-negative JSON integers, not strings or null.
func restCount(value json.RawMessage, path string) int {
	raw := restValue(value, path)
	if len(raw) != 0 && raw[0] >= '0' && raw[0] <= '9' {
		if n, err := strconv.Atoi(string(raw)); err == nil {
			return n
		}
	}
	return -1
}

func restValue(value json.RawMessage, path string) json.RawMessage {
	if path == "" {
		return value
	}
	value = bytes.TrimSpace(value)
	for _, segment := range strings.Split(path, ".") {
		if len(value) > 0 && value[0] == '[' {
			i, err := strconv.Atoi(segment)
			var items []json.RawMessage
			if err != nil || i < 0 || json.Unmarshal(value, &items) != nil || i >= len(items) {
				return nil
			}
			value = items[i]
		} else {
			var fields map[string]json.RawMessage
			if json.Unmarshal(value, &fields) != nil {
				return nil
			}
			value = fields[segment]
		}
	}
	return value
}

// Bounds replace whole values, never keys, substrings or fixed numbers in a
// report. The same walk validates that the prepared request uses both bounds.
type restBounds struct {
	from, to, through  string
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
	case "{through}":
		b.foundTo = true
		return b.through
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
