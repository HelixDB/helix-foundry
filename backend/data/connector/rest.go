package connector

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/helixdb/helix-foundry/backend/data/filesource"
	"github.com/helixdb/helix-foundry/backend/data/snapshot"
	"github.com/tidwall/gjson"
	"golang.org/x/sync/errgroup"
)

const (
	restReportMethod = "REPORT_POST"
	restPageBudget   = 1000
	// restChildren is how many parents' children are read at once.
	restChildren      = 4
	restMaxPageBudget = 10000
	restConfigLimit   = 64 << 10
	// restMaxColumns bounds the columns one table's definition names, and
	// restMaxFields the ones a table of plain objects may hold: a server
	// chooses those, and every name is kept in memory and stored.
	restMaxColumns = 200
	restMaxFields  = 1000
	// restMaxFieldName bounds each of those names, in the bytes it is stored
	// in: a count alone lets a few pages fill the sync worker's memory.
	restMaxFieldName = 255
	// restMaxName is connector_tables.table_name's length.
	restMaxName = 255
	// restMaxPath bounds a path inside a response, and restMaxTarget a
	// child's path, held with its parent's key until the root is read.
	restMaxPath   = 255
	restMaxTarget = 8 << 10
	// restMaxSteps bounds the fields a response path goes through, each
	// another pass over the page, and restMaxCursors a page's cursor_params.
	restMaxSteps   = 16
	restMaxCursors = 8
	// restMinInterval is the least time between two scheduled syncs: each
	// reads the whole definition again, on a quota the customer's other
	// tools share.
	restMinInterval = time.Hour
	// restHistoryProbes and restHistoryProbeTime bound how far back a test
	// looks for a history's first row: a person waits on it, and the site
	// gives up on its answer after a minute, the child's page included.
	restHistoryProbes    = 24
	restHistoryProbeTime = 30 * time.Second
)

var (
	restName                      = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
	restKeyNumber                 = regexp.MustCompile(`^-?[1-9][0-9]*$|^0$`)
	restPathSegment               = regexp.MustCompile(`^[a-zA-Z0-9_.~:@!$&'()*+,;=-]+$`)
	_               Targeted      = (*restKind)(nil)
	_               PassKind      = (*restKind)(nil)
	_               IntervalFloor = (*restKind)(nil)
)

// restSettings are a declarative read from one HTTPS origin. Authentication
// goes in Source.Secret, never in the definition.
type restSettings struct {
	URL          string         `json:"url"`
	Auth         string         `json:"auth"`
	Signature    *restSignature `json:"signature,omitempty"`
	Token        *restToken     `json:"token,omitempty"`
	Root         restStream     `json:"root"`
	Child        *restStream    `json:"child,omitempty"`
	Window       *restWindow    `json:"window,omitempty"`
	RequestLimit int            `json:"request_limit,omitempty"`
	// AllowEmpty takes a root with no rows as the answer. Otherwise it is
	// refused, since some APIs answer a credential that lost its scope so.
	AllowEmpty bool `json:"allow_empty,omitempty"`
}

// restToken is where and how oauth2 exchanges the credential for an access
// token. It stays on the definition's origin.
type restToken struct {
	Path       string `json:"path"`
	Grant      string `json:"grant"`
	Scope      string `json:"scope,omitempty"`
	ClientAuth string `json:"client_auth,omitempty"`
}

func (t restToken) valid() bool {
	if t.Grant != "client_credentials" && t.Grant != "refresh_token" ||
		t.ClientAuth != "" && t.ClientAuth != "basic" && t.ClientAuth != "body" ||
		!strings.HasPrefix(t.Path, "/") || len(t.Path) > restMaxTarget {
		return false
	}
	// As in a table's path, a trailing slash is significant.
	for _, segment := range strings.Split(strings.TrimSuffix(t.Path[1:], "/"), "/") {
		if !restPathSegment.MatchString(segment) || segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

type restStream struct {
	Name        string            `json:"name"`
	Path        string            `json:"path"`
	Method      string            `json:"method,omitempty"`
	Rows        string            `json:"rows"`
	Key         []string          `json:"key"`
	EmptyKeys   []string          `json:"empty_keys,omitempty"`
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
	OffsetParam          string            `json:"offset_param,omitempty"`
	OffsetBodyPath       string            `json:"offset_body_path,omitempty"`
	NextLink             string            `json:"next_link,omitempty"`
}

type restWindow struct {
	Days          int    `json:"days"`
	Column        string `json:"column"`
	Timezone      string `json:"timezone,omitempty"`
	CompletedDays bool   `json:"completed_days,omitempty"`
	// HistoryStart makes every sync read from this date on, days at a time.
	HistoryStart string `json:"history_start,omitempty"`
	// BackfillFrom makes each sync also read the days before those the cursor
	// says were read, down to this date, and keep what earlier syncs read.
	BackfillFrom string `json:"backfill_from,omitempty"`
	history      time.Time
	backfill     time.Time
	location     *time.Location
	// endless is a root whose request takes {from} alone. It gives every row
	// from there on, oldest first by Column (restSlice).
	endless bool
	// Format "rfc3339" writes the bounds as date-times instead of dates.
	Format string `json:"format,omitempty"`
}

// keepBefore is the time the stored rows kept by a window are older than.
func (w *restWindow) keepBefore(from time.Time) time.Time {
	if w.Format != "" {
		return w.instant(from)
	}
	return from
}

// instant is midnight of a calendar date in the window's timezone.
func (w *restWindow) instant(day time.Time) time.Time {
	y, m, d := day.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, w.location)
}

// askFrom is the {from} of an endless root that brings every row from at on: a
// day or second before it, as an API may leave out the rows of the very one it
// is asked for. It is never before the backfill's start.
func (w *restWindow) askFrom(at time.Time) time.Time {
	first := w.keepBefore(w.backfill)
	if w.Format != "" {
		at = at.Add(-time.Second).Truncate(time.Second).In(w.location)
	} else {
		at = at.Add(-24 * time.Hour).Truncate(24 * time.Hour)
	}
	if at.Before(first) {
		return first
	}
	return at
}

// unread is where a sync up to to of an endless root begins to be read again:
// the source may still add rows to its last day.
func (w *restWindow) unread(to time.Time) time.Time { return w.keepBefore(to.AddDate(0, 0, -1)) }

// ParseRowTime reads a date-time of a row, with the offset as RFC 3339 writes
// it or without its colon (+0000), as PayPal does.
func ParseRowTime(text string) (time.Time, error) {
	at, err := time.Parse(time.RFC3339, text)
	if err != nil {
		at, err = time.Parse("2006-01-02T15:04:05Z0700", text)
	}
	return at, err
}

type restKind struct{ http *http.Client }

func (*restKind) Name() string        { return "rest" }
func (*restKind) DisplayName() string { return "REST API" }
func (*restKind) Hint(string) string  { return "Configured" }

// MinInterval keeps every REST connector to one scheduled sync an hour,
// whatever its plan allows.
func (*restKind) MinInterval(Source) time.Duration { return restMinInterval }

func parseRESTSettings(raw json.RawMessage) (restSettings, error) {
	var s restSettings
	if !json.Valid(raw) {
		return s, invalid("enter a valid REST definition")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&s); err != nil {
		return s, restFieldError(err)
	}
	u, err := url.Parse(strings.TrimSpace(s.URL))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return s, invalid("REST definition field url must be an HTTPS origin without a path, query or credentials")
	}
	s.URL = "https://" + strings.ToLower(u.Host)
	if s.Auth != "bearer" && s.Auth != "basic" && s.Auth != "oauth2" && s.Auth != "hmac_sha256" {
		return s, invalid("REST definition field auth must be bearer, basic, oauth2 or hmac_sha256")
	}
	if (s.Auth == "oauth2") != (s.Token != nil) || s.Token != nil && !s.Token.valid() {
		return s, invalid("REST definition field token goes with auth oauth2 and needs a path on the origin in url, a grant of client_credentials or refresh_token and, optionally, client_auth basic or body")
	}
	if (s.Auth == "hmac_sha256") != (s.Signature != nil) || s.Signature != nil && !s.Signature.valid() {
		return s, invalid("REST definition field signature goes with auth hmac_sha256 and needs three different header names: key_header, timestamp_header and signature_header")
	}
	if s.RequestLimit < 0 || s.RequestLimit > restMaxPageBudget {
		return s, invalid("REST request_limit must not exceed %d pages", restMaxPageBudget)
	}
	if err := s.Root.validate("root", nil); err != nil {
		return s, err
	}
	if c := s.Child; c != nil {
		// connector_tables names are unique whatever their case.
		if strings.EqualFold(c.Name, s.Root.Name) {
			return s, invalid("REST root and child need different table names, and upper and lower case don't tell them apart")
		}
		if err := c.validate("child", s.Root.Key); err != nil {
			return s, err
		}
		for _, key := range s.Root.Key {
			if slices.Contains(c.Key, "parent_"+key) || slices.Contains(c.columnNames(), "parent_"+key) {
				return s, invalid("REST child parent key columns must not be supplied")
			}
		}
	}
	// The body is put one way, as the database keeps neither the order of its
	// keys nor how its numbers were written: the same definition compares
	// (RESTWindowChanged) and measures (Prepare) the same. Its bounds stay.
	bounds := restBounds{from: "{from}", to: "{to}", through: "{through}"}
	s.Root.Body = bounds.body(s.Root.Body)
	if w := s.Window; w != nil {
		columns := s.Root.columnNames()
		if w.Days < 1 || w.Days > 366 || !restName.MatchString(w.Column) ||
			len(columns) > 0 && !slices.Contains(columns, w.Column) {
			return s, invalid("set a REST window of 1–366 days and its output date column")
		}
		if w.Format != "" && w.Format != "rfc3339" {
			return s, invalid("set a REST window format to rfc3339, or leave it out for dates")
		}
		w.location = time.UTC
		if w.Timezone != "" {
			w.location, err = time.LoadLocation(w.Timezone)
			if err != nil || w.Timezone == "Local" {
				return s, invalid("set a REST window timezone to an IANA timezone name")
			}
		}
		// Demand both bounds in the request, not just in the response check.
		for _, value := range s.Root.Query {
			bounds.string(value)
		}
		w.endless = bounds.foundFrom && !bounds.foundTo && w.BackfillFrom != ""
		if !w.endless && (!bounds.foundFrom || !bounds.foundTo) {
			return s, invalid("the REST root query or body needs {from} and {to} or {through} window bounds; {from} alone needs window.backfill_from")
		}
		// Today's rows would leave the window they are read in.
		if w.endless && w.CompletedDays {
			return s, invalid("window.completed_days needs a {to} or {through} bound in the REST root query or body")
		}
		// A row that changes or goes moves the rows after it up a place, and
		// the next page then leaves one out.
		if p := s.Root.Pagination; w.endless && p != nil && (p.PageParam != "" || p.OffsetParam != "" || p.OffsetBodyPath != "") {
			return s, invalid("a REST root with {from} alone needs cursor or next_link pagination: numbered and offset pages can skip a row when another changes")
		}
		if s.Child != nil && len(s.Root.Key) != 1 {
			return s, invalid("REST windows with a child table require a single parent key column")
		}
		if w.HistoryStart != "" {
			w.history, err = time.Parse(time.DateOnly, w.HistoryStart)
			if err != nil || !w.history.Before(w.today()) || !slices.Contains(s.Root.Key, w.Column) {
				return s, invalid("set window.history_start to a past date (YYYY-MM-DD) and put the window column in root.key")
			}
		}
		if w.BackfillFrom != "" {
			w.backfill, err = time.Parse(time.DateOnly, w.BackfillFrom)
			// A child's bounds would be one window's, not each parent's.
			var child restBounds
			if s.Child != nil {
				for _, value := range s.Child.Query {
					child.string(value)
				}
				child.body(s.Child.Body)
			}
			if err != nil || !w.backfill.Before(w.today()) || w.HistoryStart != "" || child.foundFrom || child.foundTo {
				return s, invalid("set window.backfill_from to a past date (YYYY-MM-DD), without history_start or window bounds in the child")
			}
			// Today is read again tomorrow, which a window of today alone can't.
			if w.Days == 1 && !w.CompletedDays {
				return s, invalid("window.backfill_from needs window.days of at least 2, or completed_days")
			}
		}
	}
	return s, nil
}

// restFieldError names the field of a definition that doesn't read, never
// what it holds: a credential may have been pasted there.
func restFieldError(err error) error {
	if name, unknown := strings.CutPrefix(err.Error(), "json: unknown field "); unknown {
		return invalid("REST definition has an unknown field %.100s; check its spelling and where it goes", name)
	}
	var mistyped *json.UnmarshalTypeError
	if !errors.As(err, &mistyped) {
		return invalid("invalid REST definition; check the supported fields and types")
	}
	want := "an object"
	switch mistyped.Type.Kind() {
	case reflect.String:
		want = "text"
	case reflect.Int:
		want = "a whole number"
	case reflect.Bool:
		want = "true or false"
	case reflect.Slice:
		want = "a list"
	}
	if mistyped.Field == "" {
		return invalid("a REST definition must be %s", want)
	}
	return invalid("REST definition field %s must be %s", mistyped.Field, want)
}

// validate checks one table's definition; at is where it stands in the
// document (root or child), for its messages.
func (s restStream) validate(at string, parentKey []string) error {
	columns := s.columnNames()
	if !restName.MatchString(s.Name) || len(s.Name) > restMaxName {
		return invalid("REST definition field %s.name must be a table name of letters, digits and underscores, at most %d", at, restMaxName)
	}
	if len(s.Key) == 0 || !restNames(s.Key) {
		return invalid("REST definition field %s.key must list one or more different column names", at)
	}
	// A child's rows are keyed by their parent's key too.
	if len(s.EmptyKeys) != 0 && (len(parentKey)+len(s.Key) < 2 || !restNames(s.EmptyKeys) ||
		slices.ContainsFunc(s.EmptyKeys, func(c string) bool { return !slices.Contains(s.Key, c) })) {
		return invalid("REST definition field %s.empty_keys must list different key columns of a composite key", at)
	}
	if len(s.Columns) != 0 && len(s.Project) != 0 {
		return invalid("REST columns and project cannot be used together")
	}
	if len(columns) > restMaxColumns || len(s.Key) > restMaxColumns {
		return invalid("REST table %s names more than %d columns", s.Name, restMaxColumns)
	}
	if !restNames(columns) {
		return invalid("REST table %s needs different column names of letters, digits and underscores in columns or project", s.Name)
	}
	for _, column := range slices.Sorted(maps.Keys(s.Project)) {
		if !restResponsePath(s.Project[column]) {
			return invalid("REST definition field %s.project.%s must be a path of at most %d steps inside a response row, such as metrics.0", at, column, restMaxSteps)
		}
	}
	fields := [][2]string{{"rows", s.Rows}, {"cursor_path", s.CursorPath}, {"total_rows", s.TotalRows}}
	if p := s.Pagination; p != nil {
		fields = append(fields, [2]string{"pagination.has_more", p.HasMore}, [2]string{"pagination.page_path", p.PagePath}, [2]string{"pagination.total_pages", p.TotalPages}, [2]string{"pagination.next_link", p.NextLink})
	}
	for _, field := range fields {
		if field[1] != "" && !restResponsePath(field[1]) {
			return invalid("REST definition field %s.%s must be a path of at most %d steps inside the response, such as data.items", at, field[0], restMaxSteps)
		}
	}
	for _, col := range s.Key {
		if len(columns) > 0 && !slices.Contains(columns, col) {
			return invalid("REST table %s must have its key column %s in columns or project", s.Name, col)
		}
	}
	if s.SkipMissing && len(parentKey) == 0 {
		return invalid("REST skip_missing applies only to child reads")
	}
	if !strings.HasPrefix(s.Path, "/") {
		return invalid("REST definition field %s.path must start with / and be a path on the origin in url", at)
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
		offset, linked := p.OffsetParam != "" || p.OffsetBodyPath != "", p.NextLink != ""
		if p.OffsetParam != "" && p.OffsetBodyPath != "" {
			return invalid("REST definition field %s.pagination takes one of offset_param and offset_body_path", at)
		}
		modes := 0
		for _, mode := range []bool{paged, cursored, offset, linked} {
			if mode {
				modes++
			}
		}
		if s.CursorParam != "" || modes != 1 || offset && s.TotalRows == "" ||
			paged && (p.PageParam == "" || p.PagePath == "" || p.TotalPages == "") ||
			cursored && (len(p.CursorParams) == 0 || p.HasMore == "") {
			return invalid("REST definition field %s.pagination needs one complete REST pagination mode: cursor_params with has_more, or page_param with page_path and total_pages, offset_param or offset_body_path with total_rows, or next_link", at)
		}
		if _, used := s.Query[p.OffsetParam]; p.OffsetParam != "" && used {
			return invalid("the REST offset parameter must not also be in the fixed query")
		}
		if path := p.OffsetBodyPath; path != "" {
			if _, ok := restBodyWithOffset(s.Body, path, "0"); s.Method != restReportMethod || !restResponsePath(path) || !ok {
				return invalid("REST definition field %s.pagination.offset_body_path must be a path in a REPORT_POST body that runs through only objects to a field the body doesn't set", at)
			}
		}
		if _, used := s.Query[p.PageParam]; paged && used {
			return invalid("the REST page parameter must not also be in the fixed query")
		}
		if len(p.CursorParams) > restMaxCursors {
			return invalid("REST definition field %s.pagination.cursor_params must name at most %d query parameters", at, restMaxCursors)
		}
		for name, path := range p.CursorParams {
			if _, used := s.Query[name]; name == "" || used {
				return invalid("REST cursor parameters need unique non-fixed query names")
			}
			if !restResponsePath(path) {
				return invalid("REST definition field %s.pagination.cursor_params must map each query name to a path of at most %d steps inside the response, such as next.id", at, restMaxSteps)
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

// restResponsePath reports a path of field names and array indices that
// restAt can follow.
func restResponsePath(path string) bool {
	steps := strings.Split(path, ".")
	return len(path) <= restMaxPath && len(steps) <= restMaxSteps && !slices.Contains(steps, "")
}

// restBodyWithOffset is the body raw with offset at path, making the objects on the
// way. It reports false where the field is set or the path leaves the objects.
func restBodyWithOffset(raw json.RawMessage, path string, offset json.Number) (json.RawMessage, bool) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var body map[string]any
	if d.Decode(&body) != nil || body == nil {
		return nil, false
	}
	steps := strings.Split(path, ".")
	at := body
	for _, step := range steps[:len(steps)-1] {
		if _, present := at[step]; !present {
			at[step] = map[string]any{}
		}
		next, ok := at[step].(map[string]any)
		if !ok {
			return nil, false
		}
		at = next
	}
	last := steps[len(steps)-1]
	if _, used := at[last]; used {
		return nil, false
	}
	at[last] = offset
	return encodeJSON(body), true
}

// responsePaths are the paths s reads out of a page beside its rows' own.
func (s restStream) responsePaths() []string {
	paths := []string{s.Rows, s.CursorPath, s.TotalRows}
	if p := s.Pagination; p != nil {
		paths = append(paths, p.HasMore, p.PagePath, p.TotalPages, p.NextLink)
		paths = slices.AppendSeq(paths, maps.Values(p.CursorParams))
	}
	return paths
}

func restNames(names []string) bool {
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if !restName.MatchString(name) || seen[name] {
			return false
		}
		seen[name] = true
	}
	return true
}

// Prepare alone measures a definition, as it writes it, so the same one
// measures the same however it was typed. What reads stored settings never
// refuses them for their size: the database spaces them out, so one that
// just fit is longer there.
func (*restKind) Prepare(src Source) (json.RawMessage, error) {
	tooLarge := invalid("the REST definition is over 64 KiB; shorten its longest lists or texts, such as those in root.body")
	// An escape spends six bytes on one, so text over that can't fit.
	if len(src.Settings) > 6*restConfigLimit {
		return nil, tooLarge
	}
	s, err := parseRESTSettings(src.Settings)
	if err != nil {
		return nil, err
	}
	settings, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	if len(settings) > restConfigLimit {
		return nil, tooLarge
	}
	// The database refuses a number past a double, as a token read does, and
	// more than 100 levels, which only the body, the third, can reach.
	for d, depth := json.NewDecoder(bytes.NewReader(settings)), 0; ; {
		token, err := d.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, invalid("REST definition field root.body holds a number too large to store; send it as text or use a smaller one")
		}
		switch token {
		case json.Delim('{'), json.Delim('['):
			depth++
		case json.Delim('}'), json.Delim(']'):
			depth--
		}
		if depth > 100 {
			return nil, invalid("REST definition field root.body may nest its objects and lists at most 98 levels deep")
		}
	}
	user, password, basic := strings.Cut(src.Secret, ":")
	if src.Secret == "" || len(src.Secret) > 4096 || strings.ContainsFunc(src.Secret, unicode.IsControl) ||
		(s.Auth == "basic" || s.Auth == "hmac_sha256") && (!basic || user == "") ||
		s.Auth == "hmac_sha256" && password == "" ||
		s.Auth == "bearer" && strings.ContainsFunc(src.Secret, unicode.IsSpace) {
		return nil, invalid("enter a read-only bearer token, a basic username:password credential or a signing key:secret")
	}
	if s.Token != nil && !s.Token.takes(src.Secret) {
		return nil, invalid("enter the oauth2 credential as client_id:client_secret, followed by :refresh_token for that grant")
	}
	return settings, nil
}

func (*restKind) Target(settings json.RawMessage) (string, error) {
	s, err := parseRESTSettings(settings)
	target := s.URL + " " + s.Auth
	if t := s.Token; t != nil {
		target += " " + t.Path + " " + t.Grant
	}
	return target, err
}

// RESTWindowChanged reports whether next would mix its rows with those a
// rolling window keeps from older reads under current: either has a window,
// and they differ in more than request_limit, allow_empty and the window's
// days, which change how much is read or refused and not what a row is.
func RESTWindowChanged(current, next json.RawMessage) bool {
	was, errWas := parseRESTSettings(current)
	now, errNow := parseRESTSettings(next)
	if was.Window == nil && now.Window == nil {
		return false
	}
	if errWas != nil || errNow != nil || was.Window == nil || now.Window == nil {
		return true
	}
	was.RequestLimit, was.AllowEmpty, was.Window.Days = now.RequestLimit, now.AllowEmpty, now.Window.Days
	return !bytes.Equal(encodeJSON(was), encodeJSON(now))
}

// RESTDefinition is stored settings as a person edits them: indented, and
// each field where the docs write it, an order the database doesn't keep.
func RESTDefinition(settings json.RawMessage) (string, error) {
	var s restSettings
	if err := json.Unmarshal(settings, &s); err != nil {
		return "", err
	}
	var out strings.Builder
	e := json.NewEncoder(&out)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	err := e.Encode(s)
	return strings.TrimSuffix(out.String(), "\n"), err
}

func (s restSettings) tables() []Table {
	root := Table{Name: s.Root.Name, PrimaryKey: s.Root.Key, Columns: restColumns(s.Root.columnNames())}
	root.Learned = len(root.Columns) == 0
	if s.Child == nil {
		return []Table{root}
	}
	child := Table{Name: s.Child.Name, Columns: restColumns(s.Child.columnNames())}
	child.Learned = len(child.Columns) == 0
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
	r.testing = true
	// A sync asks for every part of a history, more than a test looks at.
	if w := s.Window; w != nil && w.HistoryStart != "" {
		if days := int(r.to.Sub(w.history) / (24 * time.Hour)); (days+w.Days-1)/w.Days > r.budget {
			return Discovery{}, errRESTBudget
		}
	}
	var parent restRow
	probe := func(ctx context.Context) (restPage, error) {
		return r.page(ctx, s.Root, s.Root.Path, 1, nil, func(row restRow) error {
			if parent == nil {
				parent = row
			}
			return r.checkDate(row)
		})
	}
	looking, stop := context.WithTimeout(ctx, restHistoryProbeTime)
	defer stop()
	page, err := probe(ctx)
	// The newest rows of a history may lie in any of its parts.
	unseen, looked := false, err == nil
	if w := s.Window; w != nil && w.HistoryStart != "" {
		seen := r.from
		for probes := 1; probes < restHistoryProbes && err == nil && page.rows == 0 && !page.more && seen.After(w.history); probes++ {
			r.to = seen
			if r.from = r.to.AddDate(0, 0, -w.Days); r.from.Before(w.history) {
				r.from = w.history
			}
			if page, err = probe(looking); err == nil {
				seen = r.from
			}
		}
		// Time that ran out, or a source that takes no more requests for now,
		// ends the look and not the test: earlier parts were read.
		var limited *RateLimitError
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil || looked && errors.As(err, &limited) {
			err = nil
		}
		page.totalRows = -1
		unseen = seen.After(w.history)
	}
	if err != nil {
		return Discovery{}, err
	}
	warnings := page.unlinkedWarnings(s.Root.Name)
	switch {
	case page.rows > 0 || page.more:
	case unseen:
		// Not the whole history, so no word on whether it is empty: a sync reads
		// it all, and refuses one without a row unless allow_empty takes it.
		// Refusing here would only have allow_empty set to get past the test,
		// which ends that refusal too.
		warnings = append(warnings, "REST table "+s.Root.Name+" has no rows in the newest part of its history, all this test could read; "+
			"a sync reads from history_start on and checks its rows, and any child table, only then. To test more of it, raise the window's days")
	default:
		if err := r.checkEmpty(page.totalRows); err != nil {
			return Discovery{}, err
		}
	}
	if parent != nil && s.Child != nil {
		target, err := restChildPath(*s.Child, s.Root.Key, parent)
		if err != nil {
			return Discovery{}, err
		}
		page, err := r.page(ctx, *s.Child, target, 1, nil, func(row restRow) error {
			return row.withParent(s.Root.Key, parent)
		})
		if err != nil {
			return Discovery{}, err
		}
		warnings = append(warnings, page.unlinkedWarnings(s.Child.Name)...)
	}
	return Discovery{Tables: r.withFields(tables), Warnings: warnings}, nil
}

func (*restKind) Streams(Source) []Stream { return nil }

func (k *restKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	written, err := k.SyncPass(ctx, src, []Table{table}, map[string]RowWriter{table.Name: w}, nil)
	if err != nil {
		return table, err
	}
	return written[0], nil
}

func (k *restKind) SyncDocuments(ctx context.Context, src Source, table Table, w RowWriter, _ DocumentWriter) (Table, error) {
	return k.Sync(ctx, src, table, w)
}

func (k *restKind) SyncPass(ctx context.Context, src Source, tables []Table, writers map[string]RowWriter, _ DocumentWriter) ([]Table, error) {
	return k.syncPass(ctx, src, tables, writers, nil)
}

func (*restKind) ResumesPass(src Source) bool {
	s, err := parseRESTSettings(src.Settings)
	return err == nil && s.Window != nil && s.Window.BackfillFrom != ""
}

// restBackfillCursor is the range of dates read. Saving the connection drops
// it, so it is always one of the present definition.
type restBackfillCursor struct {
	Lower time.Time `json:"lower"`
	Upper time.Time `json:"upper"`
	// Retry is where the recent window began of a sync that may have published
	// only one of its tables; the next one reads from there again.
	Retry time.Time `json:"retry,omitzero"`
}

// restSlice is a backfill's part of an endless root, whose rows come oldest
// first. It takes as many as the sync's requests bring with their children,
// and its end is the time of the earliest row it left.
type restSlice struct {
	// first is the time of the first row the list gave.
	first time.Time
	// next is the time of the earliest row left, zero while there is none.
	next time.Time
	// parents and bytes are the rows held until their children are read.
	parents, bytes int
}

func (s *restSlice) leave(at time.Time) {
	if s.next.IsZero() || at.Before(s.next) {
		s.next = at
	}
}

func (k *restKind) ResumePass(ctx context.Context, src Source, tables []Table, writers map[string]RowWriter, _ DocumentWriter, prior json.RawMessage) (written []Table, retry, next json.RawMessage, err error) {
	state := restBackfillCursor{}
	if len(prior) > 0 {
		if err := json.Unmarshal(prior, &state); err != nil {
			return nil, nil, nil, invalid("invalid REST history cursor")
		}
	}
	again := state
	if written, err = k.syncPass(ctx, src, tables, writers, &state); err != nil {
		return nil, nil, nil, err
	}
	again.Retry, state.Retry = state.Retry, time.Time{}
	if retry, err = json.Marshal(again); err != nil {
		return nil, nil, nil, err
	}
	next, err = json.Marshal(state)
	return written, retry, next, err
}

func (k *restKind) syncPass(ctx context.Context, src Source, tables []Table, writers map[string]RowWriter, state *restBackfillCursor) ([]Table, error) {
	s, err := parseRESTSettings(src.Settings)
	if err != nil {
		return nil, err
	}
	root := writers[s.Root.Name]
	var child RowWriter
	if s.Child != nil {
		child = writers[s.Child.Name]
	}
	if state != nil && (root == nil || s.Child != nil && child == nil) {
		return nil, invalid("REST history needs all of its tables in the sync")
	}
	r := k.read(src, s)
	if state != nil {
		// Saving the connection drops a retry, so no row may be older than what
		// a backfill that starts again comes past.
		if r.from.Before(s.Window.backfill) {
			r.from = s.Window.backfill
		}
		if s.Window.endless {
			r.resume(state)
		} else if !state.Retry.IsZero() && state.Retry.Before(r.from) {
			r.from = state.Retry
		}
	}
	// A read with a history_start holds all there is, so it keeps no older row.
	if s.Window != nil && s.Window.HistoryStart == "" {
		if root != nil {
			keep := func() error { return keepUnwrittenBefore(root, s.Window.keepBefore(r.from), s.Window.Column) }
			if r.slice != nil {
				// A stored row the slice doesn't bring may only have moved on.
				keep = func() error { return keepUnwritten(root) }
			}
			if err := keep(); err != nil {
				return nil, err
			}
		}
		if child != nil {
			if root == nil {
				// The syncer reads again without a root that went over a table
				// limit. The child keeps its older rows by the root's, so it
				// fails alone too, and the sync's failure is the root's limit.
				why := &TableLimitError{Message: "table " + s.Child.Name + " can't be synced without table " + s.Root.Name + ", whose window decides which older rows it keeps"}
				if alone, ok := child.(TableFailer); ok {
					return tables, alone.FailTable(why)
				}
				return nil, why
			}
			if err := keepUnwrittenOf(child, root, "parent_"+s.Root.Key[0]); err != nil {
				return nil, err
			}
		}
	}
	// The root is read whole before any child: children take a request each,
	// and rows move between the root's pages the longer they stay open.
	type parentRow struct {
		path string
		key  restRow
		// at and row are a slice's, which writes a row with its children.
		at  time.Time
		row json.RawMessage
	}
	var parents []parentRow
	first, end := r.from, r.to
	err = r.walkRoot(ctx, state, func(row restRow) error {
		if err := r.checkDate(row); err != nil {
			return err
		}
		slice := r.slice
		if slice != nil && slice.first.IsZero() {
			slice.first = r.last
		}
		if s.Window != nil && s.Window.endless && r.last.Before(r.start) {
			return nil // an earlier sync read it, with its children
		}
		held := slice != nil && child != nil
		if held && (slice.parents >= r.budget || slice.bytes > maxPageBytes) {
			slice.leave(r.last)
			return nil
		}
		if root != nil && !held {
			if err := writeRESTRow(root, row); err != nil {
				return err
			}
		}
		if child == nil {
			return nil
		}
		if len(parents) >= r.budget {
			return errRESTBudget
		}
		target, err := restChildPath(*s.Child, s.Root.Key, row)
		if err != nil {
			return err
		}
		key := make(restRow, len(s.Root.Key))
		for _, column := range s.Root.Key {
			key[column] = row[column]
		}
		parent := parentRow{path: target, key: key}
		if held {
			parent.at, parent.row = r.last, encodeJSON(row)
			slice.parents++
			slice.bytes += len(parent.row)
		}
		parents = append(parents, parent)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if w := s.Window; w != nil && root != nil {
		last := w.instant(end.AddDate(0, 0, -1))
		switch {
		case state != nil && w.endless:
			// Said once its children are read, which may end its slice (settle).
		case state != nil:
			coversKeeping(root, w.instant(state.Lower), last, time.Time{})
		case w.HistoryStart != "":
			covers(root, w.instant(w.history), last)
		default:
			coversKeeping(root, w.instant(first), last, time.Time{})
		}
	}
	// A child that asks for a range has rows in any part of a history. With one
	// bound or none it is asked once, over all of it: parts would repeat rows.
	history := s.Window != nil && s.Window.HistoryStart != ""
	sliced := history && s.Child != nil && s.Child.ranged()
	if history && !sliced {
		r.from = s.Window.history
	}
	// A slice's requests may run out among a parent's children, so it holds
	// them until they are all there, and else leaves the parent.
	readHeld := func(ctx context.Context, r *restRead, parent parentRow) error {
		var items []byte // a line each
		err := r.walk(ctx, *s.Child, parent.path, func(item restRow) error {
			if err := item.withParent(s.Root.Key, parent.key); err != nil {
				return err
			}
			if items = append(append(items, encodeJSON(item)...), '\n'); len(items) > maxPageBytes {
				return invalid("REST table %s has more than %s of rows under one row of %s, too many to backfill; name fewer fields to keep with project", s.Child.Name, FormatBytes(maxPageBytes), s.Root.Name)
			}
			return nil
		})
		r.mu.Lock()
		defer r.mu.Unlock()
		if errors.Is(err, errRESTBudget) {
			r.slice.leave(parent.at)
			return nil
		}
		if err != nil {
			return err
		}
		if err := root.WriteJSON(parent.row); err != nil {
			return err
		}
		for item := range bytes.Lines(items) {
			if err := child.WriteJSON(bytes.TrimSuffix(item, []byte{'\n'})); err != nil {
				return err
			}
		}
		return nil
	}
	readChild := func(ctx context.Context, r *restRead, parent parentRow) error {
		if r.slice != nil {
			return readHeld(ctx, r, parent)
		}
		// The keys of this parent's rows, across the parts.
		seen := map[[16]byte]bool{}
		walk := func() error {
			return r.walk(ctx, *s.Child, parent.path, func(item restRow) error {
				if sliced {
					values := make(map[string]any, len(s.Child.Key))
					for _, column := range s.Child.Key {
						values[column] = item[column]
					}
					key, err := snapshot.KeyHash(s.Child.Key, values)
					if err != nil {
						return invalid("REST response has an invalid key")
					}
					if seen[key] {
						return restChanged(s.Child.Name, "it repeats a row key")
					}
					seen[key] = true
				}
				if err := item.withParent(s.Root.Key, parent.key); err != nil {
					return err
				}
				return writeRESTRow(child, item)
			})
		}
		if sliced {
			return r.parts(s.Window.history, end, walk)
		}
		return walk()
	}
	if sliced {
		// parts moves the read's window, so one parent at a time.
		for _, parent := range parents {
			if err := readChild(ctx, &r, parent); err != nil {
				return nil, err
			}
		}
		return r.withFields(tables), nil
	}
	r.childGate = &restChildGate{changed: make(chan struct{})}
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(restChildren)
	for _, parent := range parents {
		if gctx.Err() != nil {
			break
		}
		// The rows of a slice's first time go one by one, so that others don't
		// take the requests it needs to get past them.
		if r.slice != nil && parent.at.Equal(parents[0].at) {
			if err := readHeld(gctx, &r, parent); err != nil {
				return nil, err
			}
			continue
		}
		g.Go(func() error { return readChild(gctx, &r, parent) })
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if state != nil && s.Window.endless {
		if err := r.settle(state); err != nil {
			return nil, err
		}
		w, last := s.Window, end.AddDate(0, 0, -1)
		if r.slice != nil && !r.slice.next.IsZero() {
			// It left rows of the day it goes on from.
			next := state.Upper
			if w.Format != "" {
				next = next.In(w.location)
			}
			last = next.AddDate(0, 0, -1)
		}
		covers(root, w.instant(w.backfill), w.instant(last))
	}
	return r.withFields(tables), nil
}

// resume has a sync of an endless root go on from what the last one read: a
// slice up to the recent window, or that window once nothing before it is left.
func (r *restRead) resume(state *restBackfillCursor) {
	w := r.settings.Window
	start := state.Upper
	if start.IsZero() {
		start = w.keepBefore(w.backfill)
	}
	if !state.Retry.IsZero() && state.Retry.Before(start) {
		start = state.Retry
	}
	if window := w.keepBefore(r.from); start.Before(window) {
		r.slice = &restSlice{}
	} else {
		start = window
	}
	r.since, r.start, state.Retry = w.askFrom(start), start, start
}

// settle moves state to what a sync of an endless root read.
func (r *restRead) settle(state *restBackfillCursor) error {
	w := r.settings.Window
	state.Lower, state.Upper = w.backfill, w.unread(r.to)
	if r.slice == nil || r.slice.next.IsZero() {
		return nil
	}
	// The next slice would stop where this one does. Nor do rows of one time
	// alone show that the oldest come first.
	if !r.slice.next.After(r.start) || !r.slice.next.After(r.slice.first) {
		return invalid("the backfill of REST table %s can't get past one time in its window column %s: the rows of that time, or their children, take more requests than a sync has; raise request_limit (at most %d)", r.settings.Root.Name, w.Column, restMaxPageBudget)
	}
	// A row may be dated ahead, and days not read yet come before it.
	if r.slice.next.Before(state.Upper) {
		state.Upper = r.slice.next.UTC()
	}
	return nil
}

type restRow map[string]json.RawMessage

// hash identifies the row's columns and their values as the source sent them,
// so a page can be compared with the one before without keeping its rows.
func (r restRow) hash() (sum [sha256.Size]byte) {
	h := sha256.New()
	var size [8]byte
	write := func(b []byte) {
		binary.BigEndian.PutUint64(size[:], uint64(len(b)))
		h.Write(size[:])
		h.Write(b)
	}
	for _, name := range slices.Sorted(maps.Keys(r)) {
		write([]byte(name))
		write(r[name])
	}
	h.Sum(sum[:0])
	return sum
}

func (row restRow) withParent(keys []string, parent restRow) error {
	for _, key := range keys {
		name := "parent_" + key
		if _, ok := row[name]; ok {
			return invalid("REST child rows already have a field %s, which is a reserved parent column; name the fields to keep with project", name)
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
		if path = strings.ReplaceAll(path, "{"+key+"}", url.PathEscape(value)); len(path) > restMaxTarget {
			return "", invalid("REST parent key is too long for a child path")
		}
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

// restRead is one sync's or test's read of a definition.
type restRead struct {
	token    string // oauth2 only
	renew    time.Time
	k        *restKind
	src      Source
	settings restSettings
	from, to time.Time
	// since is what an endless root is asked from, start the time earlier syncs
	// read all its rows before, and last that of the latest row it gave. slice
	// is a backfill's part of it, nil once settled.
	since, start, last time.Time
	slice              *restSlice
	// mu guards budget, the token and, with the writers, each row, while
	// children are read at once.
	mu        *sync.Mutex
	childGate *restChildGate
	// budget is how many more pages the read may ask for.
	budget int
	// sliced is a read of a history in parts, any of which may hold no rows.
	sliced bool
	// unproven is set once a part held no rows without declaring so.
	unproven bool
	// testing is a test's read, which judges the definition (misfit).
	testing bool
	// fields holds the names the rows of each table of plain objects held
	// (withFields).
	fields map[string]map[string]bool
}

// restAgain is a page the source didn't answer whole, and restChanged one
// that contradicts the rest of the read, as when rows move between pages.
// The next read may well succeed, so the syncer retries both.
func restAgain(table, what string) error {
	return refused(nil, "REST table %s %s; Helix will read it again", table, what)
}

func restChanged(table, what string) error {
	return restAgain(table, "changed while Helix read it ("+what+")")
}

// misfit is a response without what the definition says it holds. In a test
// the definition is wrong, which only an edit fixes. A definition is saved
// once a test has read by it, so in a sync the source answered badly, as with
// an error sent as HTTP 200, and may not the next time.
func (r *restRead) misfit(table, what string) error {
	if r.testing {
		return invalid("REST table %s %s", table, what)
	}
	return restAgain(table, what)
}

var errRESTBudget = invalid("REST page budget exhausted before the read finished; raise request_limit (at most %d) or read less", restMaxPageBudget)

// checkEmpty refuses a root without a row, given its declared total (-1 for
// none), so an API that hides every row from a credential can't empty the
// tables.
func (r *restRead) checkEmpty(total int) error {
	r.unproven = r.unproven || total != 0
	if total == 0 || r.sliced || r.settings.AllowEmpty {
		return nil
	}
	return refused(nil, "REST table %s came back with no rows; Helix keeps the last read and will read it again. Check the credential's read scope, or set allow_empty in the definition if no rows is a real answer", r.settings.Root.Name)
}

// withFields is tables with the columns of those whose definition names
// none: their key's, and every field their rows held.
func (r *restRead) withFields(tables []Table) []Table {
	out := slices.Clone(tables)
	for i, t := range out {
		if !t.Learned {
			continue
		}
		names := maps.Clone(r.fields[t.Name])
		if names == nil {
			names = map[string]bool{}
		}
		for _, column := range t.PrimaryKey {
			names[column] = true
		}
		out[i].Columns = restColumns(slices.Sorted(maps.Keys(names)))
	}
	return out
}

func (k *restKind) read(src Source, s restSettings) restRead {
	r := restRead{k: k, src: src, settings: s, mu: &sync.Mutex{}, budget: s.RequestLimit, fields: map[string]map[string]bool{}}
	if r.budget == 0 {
		r.budget = restPageBudget
	}
	if s.Window != nil {
		r.to = s.Window.end()
		r.from = r.to.AddDate(0, 0, -s.Window.Days)
		// A history holds nothing older, and an API may refuse to be asked.
		if s.Window.HistoryStart != "" && r.from.Before(s.Window.history) {
			r.from = s.Window.history
		}
		if s.Window.endless {
			r.since = s.Window.keepBefore(s.Window.backfill) // as a first sync
		}
	}
	return r
}

// today is the calendar date in the window's timezone, stored at UTC midnight
// like the snapshot writer's date-only columns: the timezone picks the dates,
// not the instants.
func (w *restWindow) today() time.Time {
	y, m, d := time.Now().In(w.location).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// end is the day after the last one a read asks for now.
func (w *restWindow) end() time.Time {
	end := w.today()
	if !w.CompletedDays {
		end = end.AddDate(0, 0, 1)
	}
	return end
}

// checkDate checks a root row's date under a window: the read keeps older
// rows by it, so one outside the window would be kept for good.
func (r *restRead) checkDate(row restRow) error {
	window := r.settings.Window
	if window == nil {
		return nil
	}
	date := restScalar(row[window.Column])
	at, err := time.Parse(time.DateOnly, date)
	dated := err == nil
	from, to := r.from, r.to
	if err != nil && window.Format != "" {
		at, err = ParseRowTime(date)
		from, to = window.instant(from), window.instant(to)
	} else if err != nil && window.Timezone == "" {
		at, err = time.Parse(time.RFC3339, date)
	}
	if err != nil {
		return invalid("REST table %s has a row without a date in its window column %s", r.settings.Root.Name, window.Column)
	}
	if window.endless {
		if from = r.since; dated {
			// A date's rows may be from any time of that day.
			at, from = window.keepBefore(at), window.keepBefore(from)
		}
	}
	if at.Before(from) || !window.endless && !at.Before(to) {
		return restAgain(r.settings.Root.Name, "has a row dated outside the window it was asked for")
	}
	if window.endless {
		if at.Before(r.last) {
			return invalid("REST table %s isn't ordered by its window column %s, oldest first, so a backfill would miss rows; have the root query or body ask for that order", r.settings.Root.Name, window.Column)
		}
		r.last = at
	}
	return nil
}

// walkRoot reads the recent window and at most one historical slice.
func (r *restRead) walkRoot(ctx context.Context, state *restBackfillCursor, emit func(restRow) error) error {
	s := r.settings
	if state != nil && !s.Window.endless {
		w := s.Window
		from, to := r.from, r.to
		lower := state.Lower
		if lower.IsZero() || from.Before(lower) {
			lower = from
		}
		if !state.Upper.IsZero() && from.After(state.Upper) {
			return invalid("REST recent window no longer overlaps its last sync; raise window.days to cover the gap")
		}
		// A retry's window is longer than the API may take at once, and the
		// older slice waits for the next sync to leave it the requests.
		again := from.Before(to.AddDate(0, 0, -w.Days))
		if again {
			if err := r.walkParts(ctx, from, emit); err != nil {
				return err
			}
		} else if err := r.walk(ctx, s.Root, s.Root.Path, emit); err != nil {
			return err
		}
		if !again && lower.After(w.backfill) {
			r.from, r.to = lower.AddDate(0, 0, -w.Days), lower
			if r.from.Before(w.backfill) {
				r.from = w.backfill
			}
			r.sliced = true
			if err := r.walk(ctx, s.Root, s.Root.Path, emit); err != nil {
				return err
			}
			lower = r.from
			r.sliced = false
			r.from, r.to = from, to
		}
		// The source may still add rows to today, so that day isn't read yet.
		if !w.CompletedDays {
			to = to.AddDate(0, 0, -1)
		}
		state.Lower, state.Upper, state.Retry = lower, to, from
		return nil
	}
	if s.Window == nil || s.Window.HistoryStart == "" {
		return r.walk(ctx, s.Root, s.Root.Path, emit)
	}
	return r.walkParts(ctx, s.Window.history, emit)
}

// walkParts reads the root from start on in parts, which may not all be empty.
func (r *restRead) walkParts(ctx context.Context, start time.Time, emit func(restRow) error) error {
	s, rows := r.settings, 0
	r.sliced = true
	if err := r.parts(start, r.to, func() error {
		return r.walk(ctx, s.Root, s.Root.Path, func(row restRow) error {
			rows++
			return emit(row)
		})
	}); err != nil {
		return err
	}
	r.sliced = false
	if rows == 0 && (r.unproven || s.Window.HistoryStart != "") {
		return r.checkEmpty(-1)
	}
	return nil
}

// parts calls read for each span of at most window.days days from start up
// to end.
func (r *restRead) parts(start, end time.Time, read func() error) error {
	w := r.settings.Window
	for ; start.Before(end); start = r.to {
		r.from, r.to = start, start.AddDate(0, 0, w.Days)
		if r.to.After(end) {
			r.to = end
		}
		if err := read(); err != nil {
			return err
		}
	}
	return nil
}

// ranged says whether a stream's request holds both window bounds.
func (s restStream) ranged() bool {
	var bounds restBounds
	for _, value := range s.Query {
		bounds.string(value)
	}
	bounds.body(s.Body)
	return bounds.foundFrom && bounds.foundTo
}

func (r *restRead) walk(ctx context.Context, stream restStream, path string, emit func(restRow) error) error {
	var cursor url.Values
	var previous [][sha256.Size]byte // the rows of the last page that had any
	var totalPages, totalRows int
	overlap := stream.Pagination != nil && stream.Pagination.AllowBoundaryOverlap
	cursors, keys := map[string]bool{}, map[[16]byte]bool{}
	endless := r.settings.Window != nil && r.settings.Window.endless && stream.Name == r.settings.Root.Name
	times := map[[16]byte]time.Time{} // an endless root's rows'
	for number := 1; ; number++ {
		var current, remaining [][sha256.Size]byte
		page, err := r.page(ctx, stream, path, number, cursor, func(row restRow) error {
			values := make(map[string]any, len(stream.Key))
			for _, col := range stream.Key {
				values[col] = row[col]
			}
			key, err := snapshot.KeyHash(stream.Key, values)
			if err != nil {
				return invalid("REST response has an invalid key")
			}
			var content [sha256.Size]byte
			if overlap {
				content = row.hash()
				if keys[key] && len(current) == 0 {
					// A leading repeat must start an exact suffix of the previous page.
					if start := slices.Index(previous, content); start >= 0 {
						remaining = previous[start:]
					}
				}
				if len(remaining) != 0 && remaining[0] == content {
					remaining = remaining[1:]
					current = append(current, content)
					return nil
				}
			}
			if endless {
				if err := r.checkDate(row); err != nil {
					return err
				}
				if at, ok := times[key]; ok && r.last.After(at) && !r.last.Before(r.settings.Window.unread(r.to)) {
					return nil // It changed since it was read, and the next sync reads it again.
				}
				times[key] = r.last
			}
			if keys[key] || len(remaining) != 0 {
				return restChanged(stream.Name, "it repeats a row key")
			}
			keys[key] = true
			if overlap {
				current = append(current, content)
			}
			return emit(row)
		})
		if err != nil {
			return err
		}
		// Rows added while an endless root is read come at its end.
		if number == 1 || endless && page.totalRows > totalRows {
			totalRows, totalPages = page.totalRows, page.totalPages
		} else if page.totalRows != totalRows {
			return restChanged(stream.Name, "its total row count changed")
		} else if page.totalPages != totalPages {
			return restChanged(stream.Name, "its total page count changed")
		}
		if len(remaining) != 0 {
			return restChanged(stream.Name, "it repeats a row key")
		}
		if len(current) != 0 { // An empty page leaves the one before as the boundary.
			previous = current
		}
		if totalRows >= 0 && (len(keys) > totalRows || !page.more && len(keys) != totalRows) {
			return restChanged(stream.Name, "its total row count does not match its rows")
		}
		if !page.more {
			if len(keys) == 0 && stream.Name == r.settings.Root.Name {
				return r.checkEmpty(totalRows)
			}
			return nil
		}
		// A slice ends where only the requests its rows' children need are left.
		if slice := r.slice; endless && slice != nil && (!slice.next.IsZero() || r.budget <= slice.parents) {
			if r.last.IsZero() {
				return errRESTBudget // no page held a row to go on from
			}
			slice.leave(r.last)
			return nil
		}
		if next := page.cursor.Encode(); next != "" {
			if cursors[next] {
				return restChanged(stream.Name, "it repeats a cursor")
			}
			cursors[next] = true
		}
		cursor = page.cursor
	}
}

type restPage struct {
	rows       int
	cursor     url.Values
	more       bool
	totalRows  int
	totalPages int
	// unlinked is a page of rows without the field next_link names, with no total to
	// say whether it is the last or the path is mistyped.
	unlinked bool
}

// unlinkedWarnings are a test's of the first page of table: many APIs leave the
// link out of a last page, so a sync takes one without it as the whole table.
func (p restPage) unlinkedWarnings(table string) []string {
	if !p.unlinked {
		return nil
	}
	return []string{"the first page of REST table " + table + " has no field where next_link says, so a sync would store that page as the whole table; " +
		"if there are more pages, correct the path, and set total_rows if the API gives a total, so a short read fails"}
}

// page asks for one page and gives emit its rows one at a time, so a page
// packed with small rows never stands in memory as rows. A page that turns
// out wrong fails after its rows were given: a failed read publishes nothing.
func (r *restRead) page(ctx context.Context, s restStream, path string, number int, cursor url.Values, emit func(restRow) error) (restPage, error) {
	page := restPage{totalRows: -1}
	r.mu.Lock()
	spentBudget := r.budget == 0
	if !spentBudget {
		r.budget--
	}
	r.mu.Unlock()
	if spentBudget {
		return page, errRESTBudget
	}
	bounds := restBounds{from: r.from.Format(time.DateOnly), to: r.to.Format(time.DateOnly), through: r.to.AddDate(0, 0, -1).Format(time.DateOnly)}
	if w := r.settings.Window; w != nil && w.Format != "" {
		from, to := w.instant(r.from), w.instant(r.to)
		bounds = restBounds{from: from.Format(time.RFC3339), to: to.Format(time.RFC3339), through: to.Add(-time.Second).Format(time.RFC3339)}
		if w.endless {
			bounds.from = r.since.Format(time.RFC3339)
		}
	} else if w != nil && w.endless {
		bounds.from = r.since.Format(time.DateOnly)
	}
	q := url.Values{}
	for name, value := range s.Query {
		if r.settings.Window != nil {
			value = bounds.string(value)
		}
		q.Set(name, value)
	}
	var bodyOffset string
	if p := s.Pagination; p != nil && p.OffsetBodyPath != "" {
		bodyOffset = cursor.Get(p.OffsetBodyPath) // absent on the first page
	} else {
		maps.Copy(q, cursor)
	}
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
		if bodyOffset != "" {
			// validate has checked the path against this body.
			body, _ = restBodyWithOffset(body, s.Pagination.OffsetBodyPath, json.Number(bodyOffset))
		}
	}
	var gate func(context.Context) (func(time.Duration), bool, error)
	if r.childGate != nil {
		gate = r.childGate.acquire
	}
	// token is the one the last send used.
	var token string
	send := func() (int, http.Header, []byte, error) {
		return fetchLimitedGated(ctx, r.k.http, time.Minute, nil, func() (*http.Request, error) {
			req, err := http.NewRequest(method, target, bytes.NewReader(body))
			if err != nil {
				return nil, err
			}
			req.Header.Set("Accept", "application/json")
			// Some APIs' firewalls refuse Go's own name as a bot's, with the 403
			// a rejected credential gets.
			req.Header.Set("User-Agent", "Helix Foundry")
			if method == http.MethodPost {
				req.Header.Set("Content-Type", "application/json")
				readOnly(req)
			}
			switch r.settings.Auth {
			case "basic":
				user, password, _ := strings.Cut(r.src.Secret, ":")
				req.SetBasicAuth(user, password)
			case "oauth2":
				req.Header.Set("Authorization", "Bearer "+token)
			case "hmac_sha256":
				var signed []byte
				if method == http.MethodPost {
					signed = body
				}
				r.settings.Signature.sign(req, signed, r.src.Secret, time.Now())
			default:
				req.Header.Set("Authorization", "Bearer "+r.src.Secret)
			}
			return req, nil
		}, gate)
	}
	// signIn renews the token once it is due, or if stale is still the one.
	signIn := func(stale string) error {
		r.mu.Lock()
		defer r.mu.Unlock()
		if !time.Now().Before(r.renew) || stale != "" && stale == r.token {
			if err := r.signIn(ctx); err != nil {
				return err
			}
		}
		token = r.token
		return nil
	}
	if r.settings.Token != nil {
		if err := signIn(""); err != nil {
			return page, err
		}
	}
	status, header, response, err := send()
	// A token can be revoked before it expires: sign in again, once.
	if r.settings.Token != nil && err == nil && status == http.StatusUnauthorized {
		if err := signIn(token); err != nil {
			return page, err
		}
		status, header, response, err = send()
	}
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
	case len(response) >= maxPageBytes:
		return page, restAgain(s.Name, "gave a page over "+FormatBytes(maxPageBytes))
	case !json.Valid(response):
		return page, restAgain(s.Name, "gave a page that is not complete JSON")
	}
	at, err := restAt(ctx, gjson.ParseBytes(response), s.responsePaths()...)
	if err != nil {
		return page, err
	}
	rows := at[s.Rows]
	if !rows.IsArray() {
		return page, r.misfit(s.Name, "gave a response without an array of rows where rows says")
	}
	paths := restPathsOf(s.Project)
	projected := 0
	rows.ForEach(func(_, item gjson.Result) bool {
		if err = ctx.Err(); err != nil {
			return false
		}
		page.rows++
		r.mu.Lock()
		defer r.mu.Unlock()
		var row restRow
		if row, err = r.row(s, paths, item, &projected); err == nil {
			err = emit(row)
		}
		return err == nil
	})
	if err != nil {
		return page, err
	}
	if err := r.pagination(&page, s, at, number, path, cursor); err != nil {
		return page, err
	}
	// A linked page must not ask for other rows than the definition does.
	if p := s.Pagination; p != nil && p.NextLink != "" {
		for name := range s.Query {
			if next, ok := page.cursor[name]; ok && !slices.Equal(next, q[name]) {
				return page, r.misfit(s.Name, "gave a next_link that changes a parameter of the definition's query")
			}
		}
	}
	if s.TotalRows != "" {
		page.totalRows = restCount(at[s.TotalRows])
		if page.totalRows < 0 {
			return page, r.misfit(s.Name, "gave no whole number where total_rows says")
		}
		if number == 1 && !page.more && page.rows < page.totalRows {
			// One answer, so nothing changed between pages.
			return page, refused(nil, "REST table %s gave %d of its %d rows and no further page; set or correct its pagination, or ask for less at a time", s.Name, page.rows, page.totalRows)
		}
		if page.rows > page.totalRows {
			return page, restChanged(s.Name, "its total row count does not match its rows")
		}
	}
	return page, nil
}

// row is one item of a page as the definition lays it out. projected counts
// the bytes the page's projections took so far: columns may share a path, so
// they can take many times what the server sent. Its names and values are as
// the engine can read them (filesource.Normalize), so what is hashed, compared
// and followed to a child is what is stored.
func (r *restRead) row(s restStream, paths *restPaths, item gjson.Result, projected *int) (restRow, error) {
	row := restRow{}
	switch {
	case paths != nil:
		paths.read(item, func(column string, value gjson.Result) bool {
			if *projected += len(value.Raw); *projected > maxPageBytes {
				return false
			}
			row[column] = json.RawMessage(value.Raw)
			return true
		})
		if *projected > maxPageBytes {
			return nil, invalid("REST table %s projects more than %s out of one page; project fewer columns or ask for smaller pages", s.Name, FormatBytes(maxPageBytes))
		}
		for _, column := range s.columnNames() {
			if row[column] == nil {
				return nil, invalid("REST table %s has a row without its projected column %s", s.Name, column)
			}
		}
	case len(s.Columns) > 0:
		at := 0
		if item.IsArray() {
			item.ForEach(func(_, value gjson.Result) bool {
				if at++; at <= len(s.Columns) {
					row[s.Columns[at-1]] = json.RawMessage(value.Raw)
				}
				return at <= len(s.Columns)
			})
		}
		if at != len(s.Columns) {
			return nil, invalid("REST table %s has a row that is not an array of its %d columns", s.Name, len(s.Columns))
		}
	default:
		if !item.IsObject() {
			return nil, invalid("REST table %s has a row that is not a JSON object; name its values with columns or project", s.Name)
		}
		fields := r.fields[s.Name]
		if fields == nil {
			fields = map[string]bool{}
			r.fields[s.Name] = fields
		}
		long := false
		item.ForEach(func(name, value gjson.Result) bool {
			if strings.Contains(name.Raw, `\u`) || !utf8.ValidString(name.Str) {
				// gjson keeps invalid UTF-8, and drops the escape after a lone
				// surrogate. encoding/json reads names as Normalize does values.
				_ = json.Unmarshal([]byte(name.Raw), &name.Str) // the page is valid JSON
			}
			row[name.Str] = json.RawMessage(value.Raw)
			if long = len(name.Str) > restMaxFieldName; long {
				return false
			}
			if !fields[name.Str] {
				fields[strings.Clone(name.Str)] = true // Str is a slice of the page.
			}
			return len(fields) <= restMaxFields
		})
		if long {
			return nil, invalid("REST table %s has a field name longer than %d bytes; name the fields to keep with project", s.Name, restMaxFieldName)
		}
		if len(fields) > restMaxFields {
			return nil, invalid("REST table %s has more than %d different fields; name the ones to keep with project", s.Name, restMaxFields)
		}
	}
	for _, column := range s.Key {
		if restScalar(row[column]) == "" && !(string(row[column]) == `""` && slices.Contains(s.EmptyKeys, column)) {
			return nil, invalid("REST table %s has a row without a usable key: %s must be non-empty text or a whole number", s.Name, column)
		}
	}
	// After the keys: a number too large to keep as one is no key as text.
	for column, value := range row {
		var err error
		if row[column], err = filesource.Normalize(value); err != nil {
			// A plain object's name is the source's, and may be data itself.
			where := "one of its fields"
			if len(column) <= restMaxName && restName.MatchString(column) {
				where = "its field " + column
			}
			return nil, invalid("REST table %s has a value %v in %s; name the fields to keep with project", s.Name, err, where)
		}
	}
	return row, nil
}

// pagination reads what page says comes next, at being its response paths.
func (r *restRead) pagination(page *restPage, s restStream, at map[string]gjson.Result, number int, path string, cursor url.Values) error {
	switch p := s.Pagination; {
	case p != nil && (p.OffsetParam != "" || p.OffsetBodyPath != ""):
		name := p.OffsetParam + p.OffsetBodyPath // one of them is set
		total := restCount(at[s.TotalRows])
		if total < 0 {
			return r.misfit(s.Name, "gave no whole number where total_rows says")
		}
		seen, _ := strconv.Atoi(cursor.Get(name)) // absent on the first page
		if seen += page.rows; seen < total {
			if page.rows == 0 {
				return restChanged(s.Name, "it ran out of rows before its total row count")
			}
			page.more = true
			page.cursor = url.Values{name: {strconv.Itoa(seen)}}
		}
	case p != nil && p.NextLink != "":
		next, ok := r.nextLink(at[p.NextLink], path)
		if !ok {
			return r.misfit(s.Name, "gave a next_link that is not a link to the next page of the same path on this origin")
		}
		page.more, page.cursor = next != nil, next
		page.unlinked = page.rows > 0 && s.TotalRows == "" && !at[p.NextLink].Exists()
	case p != nil && p.PageParam != "":
		echo := restCount(at[p.PagePath])
		page.totalPages = restCount(at[p.TotalPages])
		if echo < 0 || page.totalPages < 0 {
			return r.misfit(s.Name, "gave no whole numbers where page_path and total_pages say")
		}
		if echo != number ||
			number > page.totalPages && !(number == 1 && page.totalPages == 0 && page.rows == 0) ||
			page.rows == 0 && (page.totalPages > 1 || number > 1) {
			return restChanged(s.Name, "a page does not match the requested page number or total pages")
		}
		page.more = number < page.totalPages
	case p != nil:
		switch at[p.HasMore].Raw {
		case "false":
			return nil
		case "true":
		default:
			return r.misfit(s.Name, "gave no true or false where has_more says")
		}
		page.cursor = make(url.Values, len(p.CursorParams))
		size := 0
		for param, path := range p.CursorParams {
			value := restScalar(json.RawMessage(at[path].Raw))
			if value == "" || len(value) > 4096-size {
				return r.misfit(s.Name, "gave no valid cursor in every configured field")
			}
			size += len(value)
			page.cursor.Set(param, value)
		}
		page.more = true
	case s.CursorPath != "":
		token := at[s.CursorPath].Raw
		if token != "null" {
			next := restScalar(json.RawMessage(token))
			if next == "" || len(next) > 4096 {
				return r.misfit(s.Name, "gave no valid cursor or explicit null where cursor_path says")
			}
			page.more = true
			page.cursor = url.Values{s.CursorParam: {next}}
		}
	}
	return nil
}

// nextLink reads the query of the next page from a link, or from a list of
// {rel, href} links, a rel being one relation or a list of them, in any case.
// No link ends the read. Only the query is followed: the credential goes to
// the definition's origin and path alone.
func (r *restRead) nextLink(value gjson.Result, path string) (url.Values, bool) {
	if value.IsArray() {
		list := value.Array()
		value = gjson.Result{}
		for _, link := range list {
			// A list of anything else, or a next without its href, is not the end.
			rels := []gjson.Result{link.Get("rel")}
			if rels[0].IsArray() {
				rels = rels[0].Array()
			}
			if slices.ContainsFunc(rels, func(rel gjson.Result) bool { return rel.Type != gjson.String }) {
				return nil, false
			}
			if slices.ContainsFunc(rels, func(rel gjson.Result) bool { return strings.EqualFold(rel.Str, "next") }) {
				if value = link.Get("href"); value.Str == "" {
					return nil, false
				}
				break
			}
		}
	}
	if value.Raw == "" || value.Raw == "null" || value.Type == gjson.String && value.Str == "" {
		return nil, true
	}
	if value.Type != gjson.String || len(value.Str) > restMaxTarget {
		return nil, false
	}
	base, err := url.Parse(r.settings.URL + path)
	if err != nil {
		return nil, false
	}
	link, err := base.Parse(value.Str)
	if err != nil || link.Scheme != "https" || !strings.EqualFold(link.Host, base.Host) || link.User != nil || link.EscapedPath() != base.EscapedPath() {
		return nil, false
	}
	query, err := url.ParseQuery(link.RawQuery)
	return query, err == nil && len(query) > 0
}

// Counts and page numbers are non-negative JSON integers, not strings or null.
func restCount(value gjson.Result) int {
	raw := value.Raw
	if len(raw) != 0 && raw[0] >= '0' && raw[0] <= '9' {
		if n, err := strconv.Atoi(raw); err == nil {
			return n
		}
	}
	return -1
}

// restAt is the value at each path, one with an empty Raw where there is none
// and the document itself at "". It steps over the answer in place: decoded, a
// page takes many times its size, as much as its server cares to pack into it.
// One pass finds every path, and ends once ctx does: a test runs in the API
// process.
func restAt(ctx context.Context, document gjson.Result, paths ...string) (map[string]gjson.Result, error) {
	at, named := map[string]gjson.Result{"": document}, map[string]string{}
	for _, path := range paths {
		if path != "" {
			named[path] = path
		}
	}
	restPathsOf(named).first(ctx, document, at)
	return at, ctx.Err()
}

// restPaths are a projection's paths as a tree, so one pass over a row finds
// every column however many there are, or a page's response paths (restAt), each
// its own column.
type restPaths struct {
	columns []string
	below   map[string]*restPaths
}

// restPathsOf is the tree of a projection, nil for none.
func restPathsOf(project map[string]string) *restPaths {
	if len(project) == 0 {
		return nil
	}
	tree := &restPaths{}
	for column, path := range project {
		at := tree
		for segment := range strings.SplitSeq(path, ".") {
			if at.below == nil {
				at.below = map[string]*restPaths{}
			}
			if at.below[segment] == nil {
				at.below[segment] = &restPaths{}
			}
			at = at.below[segment]
		}
		at.columns = append(at.columns, column)
	}
	return tree
}

// read gives found each column with its value in value, until it says no.
func (p *restPaths) read(value gjson.Result, found func(column string, value gjson.Result) bool) bool {
	more := true
	value.ForEach(func(name, v gjson.Result) bool {
		next := p.below[name.String()]
		if next == nil {
			return true
		}
		for _, column := range next.columns {
			if more = found(column, v); !more {
				return false
			}
		}
		if next.below != nil {
			more = next.read(v, found)
		}
		return more
	})
	return more
}

// first puts each path's value in value into at. Of a field the answer repeats
// it takes the first, so it drops each from p as it finds it, and is done once
// none is left.
func (p *restPaths) first(ctx context.Context, value gjson.Result, at map[string]gjson.Result) {
	if p == nil || len(p.below) == 0 || ctx.Err() != nil {
		return
	}
	value.ForEach(func(name, v gjson.Result) bool {
		segment := name.String()
		if next := p.below[segment]; next != nil {
			delete(p.below, segment)
			for _, path := range next.columns {
				at[path] = v
			}
			next.first(ctx, v, at)
		}
		return len(p.below) != 0 && ctx.Err() == nil
	})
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
	case json.Number:
		// As a database holds it: a whole number of 64 bits as it is, any
		// other as a double, which keeps its point (1.50 is 1.5, 1e2 100.0).
		if n, err := strconv.ParseInt(v.String(), 10, 64); err == nil {
			return n
		}
		if n, err := strconv.ParseUint(v.String(), 10, 64); err == nil {
			return n
		}
		if f, err := v.Float64(); err == nil {
			number := string(encodeJSON(f))
			if !strings.ContainsAny(number, ".e") {
				number += ".0"
			}
			return json.Number(number)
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
