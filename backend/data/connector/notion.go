package connector

import (
	"bytes"
	"cmp"
	"container/heap"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"golang.org/x/text/unicode/norm"
	"golang.org/x/time/rate"

	"github.com/helixdb/helix-foundry/backend/config"
)

var _ PassKind = (*notionKind)(nil)

// notionSecretRE takes an internal integration's secret: ntn_ since
// September 2024, secret_ before.
var notionSecretRE = regexp.MustCompile(`^(ntn|secret)_[A-Za-z0-9]+$`)

const (
	// notionVersion is the API version every request asks for. Since
	// 2025-09-03 a database holds data sources, whose rows are pages.
	notionVersion = "2026-03-11"
	// notionPageSize is the most any Notion list returns per page, and
	// notionPreviewRows the rows a test shows of each of the first
	// notionPreviews data sources.
	notionPageSize    = 100
	notionPreviewRows = 5
	notionPreviews    = 20
	// notionMinPageSize is the fewest results list asks for of a page Notion
	// could not build in time.
	notionMinPageSize = 10
	// notionMinWindow is the shortest span of creation time rows splits a
	// data source's query into.
	notionMinWindow = time.Second
	// maxNotionName is the longest name, in bytes, a table or column takes
	// from a Notion title, before any suffix that makes it unique.
	maxNotionName = 63
)

// notionInterval spaces one read's requests to start with, and its data
// source queries always: Notion allows a connection an average of 3
// requests a second, Business and Enterprise workspaces' 10
// (notionFastInterval), and data source queries about 3 a second of their
// own. A read that has sent notionStepUp requests, a minute's worth at 3 a
// second, without a rate limit steps up to 10; any rate limit steps it back
// to 3 for the rest of the read. Tests set both intervals to 0.
var (
	notionInterval     = time.Second / 3
	notionFastInterval = time.Second / 10
)

const notionStepUp = 180

// maxNotionPages bounds one list, at 100 results a page. Tests lower it.
var maxNotionPages = 20_000

// notionWait is how long do waits before a retry: the Retry-After Notion
// asks for, up to a minute, as Notion's own SDK waits (an integration's
// limit asks for at most a minute; a workspace's may ask for more, up to
// maxRetryWait, which the retries wait out a minute at a time), else
// retryBackoff's doubling. Tests replace it.
var notionWait = func(attempt int, retryAfter string) time.Duration {
	if seconds, err := strconv.Atoi(retryAfter); err == nil && seconds > 0 {
		return min(time.Duration(seconds)*time.Second, time.Minute)
	}
	return retryBackoff(attempt, "")
}

// notionReread is how often a page's document is read again though the
// page shows no edit, and notionNow the clock a page's document is
// versioned by when its Markdown is read, which tests replace.
const notionReread = 7 * 24 * time.Hour

var notionNow = time.Now

// errNotionSlow is a page of results Notion could not build in time, and
// errNotionEnough a list read as far as it needs.
var (
	errNotionSlow   = errors.New("notion could not answer in time")
	errNotionEnough = errors.New("notion list read far enough")
)

// notionShownReferences is the most ids of a relation or people value a
// page shows, and maxNotionReferences the most references reads of one.
const (
	notionShownReferences = 25
	maxNotionReferences   = 1000
)

// The fixed tables' columns, and those every data source's table starts
// with. Columns are typed by the JSON they hold, as an API source's are;
// every time is an RFC 3339 string in UTC.
var (
	notionUserColumns = []Column{{Name: "user_id", Type: "string"}, {Name: "type", Type: "string"},
		{Name: "name", Type: "string", Nullable: true}, {Name: "email", Type: "string", Nullable: true}}
	notionPageColumns = []Column{{Name: "page_id", Type: "string"}, {Name: "title", Type: "string", Nullable: true},
		{Name: "url", Type: "string", Nullable: true}, {Name: "parent_type", Type: "string", Nullable: true},
		{Name: "parent_id", Type: "string", Nullable: true}, {Name: "data_source_id", Type: "string", Nullable: true},
		{Name: "created_at", Type: "string"}, {Name: "last_edited_at", Type: "string"},
		{Name: "created_by_id", Type: "string", Nullable: true}, {Name: "last_edited_by_id", Type: "string", Nullable: true}}
	notionRowColumns = []Column{{Name: "page_id", Type: "string"}, {Name: "url", Type: "string", Nullable: true},
		{Name: "created_at", Type: "string"}, {Name: "last_edited_at", Type: "string"}}
)

// notionTypes are the property types a data source's table has a column
// for, and the JSON type of its values; a formula's and a rollup's follow
// their result, and a unique id's its prefix, so they have none.
// Place and verification are projected separately after the existing columns.
// Buttons and unknown types have no column.
var notionTypes = map[string]string{
	"title": "string", "rich_text": "string", "number": "number", "checkbox": "boolean",
	"select": "string", "status": "string", "multi_select": "array", "date": "string",
	"people": "array", "relation": "array", "files": "array",
	"url": "string", "email": "string", "phone_number": "string", "formula": "", "rollup": "",
	"created_by": "string", "last_edited_by": "string", "created_time": "string", "last_edited_time": "string",
	"unique_id": "",
}

// notionPagesStream is every shared page's Markdown, kept on the pages
// table; under NotionDatabaseRows, the chosen databases' rows' alone
// (notionRowsStream).
var (
	notionPagesStream = Stream{Name: "pages", Table: "pages", Title: "Pages", Format: Markdown,
		Description: "Each Notion page shared with the integration, database rows included, as Markdown: its title and " +
			"page id, then the page's content as Notion exports it."}
	notionRowsStream = Stream{Name: notionPagesStream.Name, Table: notionPagesStream.Table, Title: notionPagesStream.Title, Format: Markdown,
		Description: "Each row of the Notion databases the connection syncs, as Markdown: its title and page id, then the " +
			"row's page content as Notion exports it. Pages outside those databases are not read."}
)

// NotionSettings are a Notion connector's settings: the tables it syncs,
// as Discover names them (users, pages and a table per shared data
// source), none meaning every table; and which pages the pages table, and
// its stream with it, holds. Every page and every table is stored as {}.
type NotionSettings struct {
	Tables []string    `json:"tables,omitempty"`
	Pages  NotionPages `json:"pages,omitempty"`
}

// NotionPages is which pages the pages table holds.
type NotionPages string

const (
	// NotionEveryPage is every page shared with the integration: every
	// shared data source's rows, chosen or not, and every other page a
	// search lists.
	NotionEveryPage NotionPages = ""
	// NotionDatabaseRows is the rows of the chosen data sources alone (of
	// every shared one when no table is chosen); no other page is listed.
	NotionDatabaseRows NotionPages = "database_rows"
)

// notionSettingsOf reads settings Prepare wrote; settings it can't read
// are every table and every page, as a connection's from before the
// choice.
func notionSettingsOf(raw json.RawMessage) NotionSettings {
	var s NotionSettings
	_ = json.Unmarshal(orEmpty(raw), &s) // stored by Prepare
	return s
}

// rowsOf says whether the pages table holds the rows of the data source
// whose table is named table. It reads the connector's stored choice,
// never the tables one read passes: a change read passes only those it
// reads in full, and a pages table read alone must still hold every
// chosen data source's rows.
func (s NotionSettings) rowsOf(table string) bool {
	return s.Pages != NotionDatabaseRows || len(s.Tables) == 0 || slices.Contains(s.Tables, table)
}

// unlisted is the first data source's table the settings choose under
// NotionDatabaseRows that sources names none of, "" when each is named. A
// table is named by its data source's title, so one renamed or unshared in
// Notion leaves its name in the choice: a pages table read without it
// would lose that data source's rows and their documents, unasked.
func (s NotionSettings) unlisted(sources []notionSource) string {
	if s.Pages != NotionDatabaseRows {
		return ""
	}
	for _, t := range s.Tables {
		if !notionFixedTable(t) && !slices.ContainsFunc(sources, func(src notionSource) bool { return src.table.Name == t }) {
			return t
		}
	}
	return ""
}

// notionUnlisted refuses a read of the pages table whose chosen database
// Notion no longer names so: it keeps what the table and its stream hold
// until the choice is made again.
func notionUnlisted(table string) error {
	return refused(nil, "the chosen Notion database of table %s is no longer shared with this integration, or was renamed: "+
		"choose the connection's tables again", table)
}

// notionFixedTable says a table is users or pages, not a data source's.
func notionFixedTable(name string) bool { return name == "users" || name == "pages" }

type notionKind struct {
	base string
	http *http.Client
	// listings are by connector id (notionListing), under mu.
	mu       sync.Mutex
	listings map[string]notionListing
}

func (k *notionKind) Name() string        { return "notion" }
func (k *notionKind) DisplayName() string { return "Notion" }

var _ Identifier = (*notionKind)(nil)

func (k *notionKind) Prepare(src Source) (json.RawMessage, error) {
	// A token the broker vended has no format of ours to check.
	if !src.SignIn && !notionSecretRE.MatchString(strings.TrimSpace(src.Secret)) {
		return nil, invalid("enter a Notion integration secret (ntn_…)")
	}
	var s NotionSettings
	decoder := json.NewDecoder(bytes.NewReader(orEmpty(src.Settings)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&s); err != nil {
		return nil, invalid("this connector takes only its secret, its tables and which pages it reads")
	}
	if s.Pages != NotionEveryPage && s.Pages != NotionDatabaseRows {
		return nil, invalid("read every shared page, or only the rows of the chosen databases")
	}
	var tables []string
	for _, t := range s.Tables {
		if t = strings.TrimSpace(t); t != "" && !slices.Contains(tables, t) {
			tables = append(tables, t)
		}
	}
	// Database rows only narrows the pages table to the chosen databases'
	// rows: a choice without pages, or without a database, would leave it
	// unread or empty.
	if s.Pages == NotionDatabaseRows && len(tables) > 0 {
		switch {
		case !slices.Contains(tables, "pages"):
			return nil, invalid("database rows only keeps the pages table to the chosen databases' rows: choose the pages table too")
		case !slices.ContainsFunc(tables, func(t string) bool { return !notionFixedTable(t) }):
			return nil, invalid("database rows only keeps the pages table to the chosen databases' rows: choose a database's table too")
		}
	}
	return json.Marshal(NotionSettings{Tables: tables, Pages: s.Pages})
}

// Streams are the pages: every shared page's, or the chosen databases'
// rows' under NotionDatabaseRows.
func (k *notionKind) Streams(src Source) []Stream {
	if notionSettingsOf(src.Settings).Pages == NotionDatabaseRows {
		return []Stream{notionRowsStream}
	}
	return []Stream{notionPagesStream}
}

func (k *notionKind) Hint(secret string) string { return keyHint(strings.TrimSpace(secret), 1) }

// Identity is the name of the workspace the integration's bot belongs to,
// from /v1/users/me: a public integration signed in to one workspace. Its
// id is the workspace's, else the bot's: never a name, which another
// workspace may share.
func (k *notionKind) Identity(ctx context.Context, src Source) (string, string, error) {
	status, raw, err := k.client(src.Secret).do(ctx, "/v1/users/me", nil, nil)
	if err != nil {
		return "", "", err
	}
	if err := notionStatus(status, "/v1/users/me"); err != nil {
		return "", "", err
	}
	var me struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Bot  struct {
			WorkspaceID   string `json:"workspace_id"`
			WorkspaceName string `json:"workspace_name"`
		} `json:"bot"`
	}
	if err := json.Unmarshal(raw, &me); err != nil {
		return "", "", fmt.Errorf("decode notion /v1/users/me: %w", err)
	}
	if name := cmp.Or(me.Bot.WorkspaceName, me.Name); name != "" {
		return name, cmp.Or(me.Bot.WorkspaceID, me.ID), nil
	}
	return "", "", errors.New("notion /v1/users/me names no workspace")
}

// Discover proves the secret on the integration's own user, lists the
// shared data sources, then probes the users list (a page of it) and, when
// no data source is shared, a search of pages (one result). A secret that
// may not read users makes the users table unavailable, and one that lists
// people without an email warns that emails need the capability that
// includes them; one shared with nothing is refused. Every shared data
// source is a table, its columns from its schema; a test shows a few rows
// of each of the oldest 20. A sync's reads use the data sources it listed
// (remember).
func (k *notionKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	c := k.client(src.Secret)
	status, _, err := c.do(ctx, "/v1/users/me", nil, nil)
	if err != nil {
		return Discovery{}, err
	}
	if err := notionStatus(status, "/v1/users/me"); err != nil {
		return Discovery{}, err
	}
	listed, err := c.listSources(ctx)
	if err != nil {
		return Discovery{}, err
	}
	probes := []string{"users"}
	if len(listed) == 0 {
		probes = append(probes, "page")
	}
	emailless := false // people are listed, none with an email
	found, err := probeAll(ctx, probes, func(ctx context.Context, probe string) (bool, error) {
		if probe == "page" {
			l, err := c.page(ctx, "/v1/search", nil, map[string]any{"filter": map[string]any{"property": "object", "value": probe}, "page_size": 1})
			return len(l.Results) > 0, err
		}
		l, err := c.page(ctx, "/v1/users", url.Values{"page_size": {strconv.Itoa(notionPageSize)}}, nil)
		var status notionHTTPError
		switch {
		case errors.As(err, &status) && status == http.StatusForbidden:
			return false, nil
		case err != nil:
			return false, err
		}
		people := slices.DeleteFunc(l.Results, func(u map[string]any) bool { return u["type"] != "person" })
		emailless = len(people) > 0 && !slices.ContainsFunc(people, func(u map[string]any) bool {
			person, _ := u["person"].(map[string]any)
			email, _ := person["email"].(string)
			return email != ""
		})
		return true, nil
	})
	if err != nil {
		return Discovery{}, err
	}
	if len(listed) == 0 && !found["page"] {
		return Discovery{}, refused(nil, "nothing is shared with this integration yet: in Notion, add it to a page or database "+
			"from its ••• menu › Connections, then test again")
	}
	var d Discovery
	pages := Table{Name: "pages", Columns: notionPageColumns, PrimaryKey: []string{"page_id"}, Dense: true}
	if found["users"] {
		d.Tables = append(d.Tables, Table{Name: "users", Columns: notionUserColumns, PrimaryKey: []string{"user_id"}, Dense: true})
		pages.ForeignKeys = []ForeignKey{foreignKey("created_by_id", "users", "user_id"), foreignKey("last_edited_by_id", "users", "user_id")}
		if emailless {
			d.Warnings = append(d.Warnings, "Notion shares no one's email with this integration, so the users table has no emails: "+
				"choose User information with email addresses on the connection's Configuration tab to sync them, then test again")
		}
	} else {
		d.Unavailable = append(d.Unavailable, Unavailable{Name: "users", Reason: "choose User information with email addresses on the connection's Configuration tab"})
	}
	d.Tables = append(d.Tables, pages)
	for i, s := range notionSources(listed) {
		t := s.table
		if !src.ForSync && i < notionPreviews {
			l, err := c.page(ctx, s.path(), nil, map[string]any{"page_size": notionPreviewRows, "result_type": "page"})
			if err != nil {
				return Discovery{}, err
			}
			for _, item := range l.Results[:min(len(l.Results), notionPreviewRows)] {
				p, err := notionPageOf(s.path(), item)
				if err != nil {
					return Discovery{}, err
				}
				values, _ := s.row(p, item)    // a preview shows the references a row shows
				row, _ := json.Marshal(values) // values decoded from JSON always encode
				t.Preview = append(t.Preview, row)
			}
		}
		d.Tables = append(d.Tables, t)
	}
	// A table the choice names that Notion no longer lists (its database
	// renamed or unshared) is unavailable, whichever pages the connector
	// holds: the syncer then fails it and keeps what it holds, rather than
	// read on without it and drop it.
	for _, t := range notionSettingsOf(src.Settings).Tables {
		if !notionFixedTable(t) && !slices.ContainsFunc(d.Tables, func(listed Table) bool { return listed.Name == t }) {
			d.Unavailable = append(d.Unavailable, Unavailable{Name: t, Reason: "Notion no longer shares a database of this name with this integration, " +
				"or it was renamed: choose the connection's tables again"})
		}
	}
	if src.ForSync && src.ConnectorID != "" {
		k.remember(src.ConnectorID, c.secret, listed)
	}
	return d, nil
}

// Sync and SyncDocuments read one table through SyncPass. The syncer
// reads a PassKind's tables in one pass and calls neither.
func (k *notionKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	return k.SyncDocuments(ctx, src, table, w, noDocuments{})
}

func (k *notionKind) SyncDocuments(ctx context.Context, src Source, table Table, rows RowWriter, docs DocumentWriter) (Table, error) {
	written, err := k.SyncPass(ctx, src, []Table{table}, map[string]RowWriter{table.Name: rows}, docs)
	return written[0], err
}

// SyncPass reads users from their list, and each data source's table from
// a query of its rows. The pages table is the rows of every shared data
// source, from those queries (of their titles alone where the table isn't
// read), and every other page from a search, which Notion doesn't promise
// is complete; one Markdown read per page whose document is wanted. A table
// names its data source only by the name Discover gave it, so the pass
// names the data sources its sync's Discover listed the same way, or, past
// notionListingFresh, searches them again; a data source renamed in
// Notion is a new table, and its old one goes. Each data source's table is
// returned with the columns of the schema that listing read.
//
// Under NotionDatabaseRows the pages table is the rows of the data sources
// the settings choose (rowsOf), whichever of their tables this pass reads,
// and no search lists the other pages; a pass of it is refused while a
// chosen data source's table names none Notion lists (unlisted).
func (k *notionKind) SyncPass(ctx context.Context, src Source, tables []Table, rows map[string]RowWriter, docs DocumentWriter) ([]Table, error) {
	settings := notionSettingsOf(src.Settings)
	c := k.client(src.Secret)
	written := slices.Clone(tables)
	var pages *notionPages
	read := map[string]int{} // the data sources' tables read, by name, at their place in tables
	for i, table := range tables {
		switch table.Name {
		case "users":
			if err := c.users(ctx, rows[table.Name]); err != nil {
				return written, err
			}
		case "pages":
			pages = &notionPages{w: rows[table.Name]}
		default:
			read[table.Name] = i
		}
	}
	if pages == nil && len(read) == 0 {
		return written, nil
	}
	listed, err := k.listed(ctx, c, src)
	if err != nil {
		return written, err
	}
	sources := notionSources(listed)
	for _, table := range tables {
		if _, ok := read[table.Name]; ok && !slices.ContainsFunc(sources, func(s notionSource) bool { return s.table.Name == table.Name }) {
			return written, refused(nil, "Notion no longer shares the database of table %s with this integration; try again", table.Name)
		}
	}
	if t := settings.unlisted(sources); pages != nil && t != "" {
		return written, notionUnlisted(t)
	}
	queried := map[string]bool{}
	for _, s := range sources {
		i, ok := read[s.table.Name]
		toPages := pages != nil && settings.rowsOf(s.table.Name)
		if !ok && !toPages {
			continue
		}
		queried[s.id] = true
		var w RowWriter
		query := url.Values{"filter_properties": {"title"}}
		if ok {
			written[i], w, query = s.table, rows[s.table.Name], nil
		}
		err := c.rows(ctx, s, query, time.Time{}, func(p notionPage, item map[string]any) error {
			if toPages {
				if err := pages.add(p); err != nil {
					return err
				}
			}
			if w == nil {
				return nil
			}
			row, err := c.tableRow(ctx, s, p, item)
			if err != nil {
				return err
			}
			return w.Write(row)
		})
		if err != nil {
			return written, err
		}
	}
	switch {
	case pages == nil:
		return written, nil
	case settings.Pages == NotionDatabaseRows:
		return written, c.offer(ctx, pages, docs)
	}
	return written, c.pages(ctx, pages, queried, docs)
}

// notionClient is one read's requests, paced together under Notion's rate
// limits (notionInterval): pace spaces every request and queries the data
// source queries besides. calm counts the requests answered without a rate
// limit while held is false; held is a rate limit met, under mu.
type notionClient struct {
	k       *notionKind
	secret  string
	pace    *rate.Limiter
	queries *rate.Limiter
	mu      sync.Mutex
	calm    int
	held    bool
}

func (k *notionKind) client(secret string) *notionClient {
	return &notionClient{k: k, secret: strings.TrimSpace(secret),
		pace: rate.NewLimiter(rate.Every(notionInterval), 1), queries: rate.NewLimiter(rate.Every(notionInterval), 1)}
}

// paced steps the pace up once notionStepUp requests have had no rate
// limit, and back for good at the first that has one.
func (c *notionClient) paced(limited bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case limited:
		c.held = true
		c.pace.SetLimit(rate.Every(notionInterval))
	case !c.held:
		if c.calm++; c.calm == notionStepUp {
			c.pace.SetLimit(rate.Every(notionFastInterval))
		}
	}
}

// notionRateLimit is what a 429's body says of it: which limit, and the
// wait its Retry-After header gives, in whole seconds.
type notionRateLimit struct {
	AdditionalData struct {
		Reason     string `json:"rate_limit_reason"`
		RetryAfter string `json:"retry_after"`
	} `json:"additional_data"`
}

// do sends one Notion request, paced: a GET of path with query, or with
// body a POST of it as JSON. It retries a rate limit and an outage up to
// maxRetries times, waiting notionWait (its Retry-After, else the body's).
// A connection whose API access Notion has blocked (rate_limit_reason
// public_api_request_blocked) is not retried: Notion says retrying won't
// help, only its support. A request for more than notionMinPageSize
// results that Notion could not answer in time (503, 504) is not retried
// here: Notion's remedy is a smaller page_size, which list asks for
// (errNotionSlow). A rate limit that outlasts the retries, or asks for a
// wait longWait won't sleep (past maxRetryWait, or past an Interactive
// call's bound), is refused at once with when to try again (rateLimitOf),
// so the sync retries then rather than failing for good, and a person's
// Test hears it before the site gives up; Notion's Retry-After is in
// seconds. An answer Notion could not give (5xx) is an outage, like no
// answer.
func (c *notionClient) do(ctx context.Context, path string, query url.Values, body map[string]any) (int, []byte, error) {
	target := c.k.base + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	method, payload := http.MethodGet, []byte(nil)
	size, _ := strconv.Atoi(query.Get("page_size"))
	if body != nil {
		method = http.MethodPost
		payload, _ = json.Marshal(body) // strings, numbers and maps of them always encode
		size, _ = body["page_size"].(int)
	}
	isQuery := strings.HasPrefix(path, "/v1/data_sources/") && strings.HasSuffix(path, "/query")
	for attempt := 0; ; attempt++ {
		if isQuery {
			if err := c.queries.Wait(ctx); err != nil {
				return 0, nil, refused(err, "could not reach Notion; try again")
			}
		}
		if err := c.pace.Wait(ctx); err != nil {
			return 0, nil, refused(err, "could not reach Notion; try again")
		}
		req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(payload))
		if err != nil {
			return 0, nil, err
		}
		req.Header = http.Header{"Authorization": {"Bearer " + c.secret}, "Notion-Version": {notionVersion}}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := c.k.http.Do(req)
		if err != nil {
			return 0, nil, refused(err, "could not reach Notion; try again")
		}
		raw, err := io.ReadAll(io.LimitReader(res.Body, maxPageBytes))
		res.Body.Close()
		if err != nil {
			return 0, nil, refused(err, "could not reach Notion; try again")
		}
		status, retryAfter := res.StatusCode, res.Header.Get("Retry-After")
		c.paced(status == http.StatusTooManyRequests)
		var limit notionRateLimit
		if status == http.StatusTooManyRequests && json.Unmarshal(raw, &limit) == nil {
			retryAfter = cmp.Or(retryAfter, limit.AdditionalData.RetryAfter)
		}
		switch {
		case limit.AdditionalData.Reason == "public_api_request_blocked":
			return 0, nil, invalid("Notion has blocked this integration's API access; contact Notion support, then test again")
		case (status == http.StatusServiceUnavailable || status == http.StatusGatewayTimeout) && size > notionMinPageSize:
			return 0, nil, refused(fmt.Errorf("HTTP %d for %s: %w", status, path, errNotionSlow), "could not reach Notion; try again")
		case (status == http.StatusTooManyRequests || status >= 500) && attempt < maxRetries && !longWait(ctx, retryAfter):
			select {
			case <-ctx.Done():
				return 0, nil, refused(ctx.Err(), "could not reach Notion; try again")
			case <-time.After(notionWait(attempt, retryAfter)):
			}
			continue
		case status == http.StatusTooManyRequests:
			when := "in a few minutes"
			if seconds, err := strconv.Atoi(retryAfter); err == nil && seconds > 0 {
				when = "after " + time.Now().Add(time.Duration(seconds)*time.Second).UTC().Format("15:04 UTC")
			}
			return 0, nil, refused(rateLimitOf(http.Header{"Retry-After": {retryAfter}}), "this integration has used up its Notion rate limit; try again %s", when)
		case status >= 500:
			return 0, nil, refused(fmt.Errorf("HTTP %d for %s", status, path), "could not reach Notion; try again")
		}
		return status, raw, nil
	}
}

// notionStatus refuses an answer that is not a success, with its status.
func notionStatus(status int, path string) error {
	switch {
	case status == http.StatusUnauthorized:
		return rejectedCredential("Notion", notionHTTPError(status), "Notion rejected this secret; check it and enter it again")
	case status == http.StatusForbidden:
		// Notion refuses a read with 403 when the integration lacks the capability.
		return refused(notionHTTPError(status), "this integration may not read %s: give it the Read content capability in Notion, then test again", path)
	case status == http.StatusNotFound:
		return refused(notionHTTPError(status), "this integration cannot read %s; check its capabilities in Notion and test again", path)
	case status >= 300:
		return refused(notionHTTPError(status), "Notion returned HTTP %d for %s", status, path)
	}
	return nil
}

// notionHTTPError is the status of an answer notionStatus refused.
type notionHTTPError int

func (e notionHTTPError) Error() string { return "HTTP " + strconv.Itoa(int(e)) }

// notionOneRefused says Notion refused the one object a request asked
// for, not the read: a 4xx but 401, the secret's, and 429, which do
// refuses first.
func notionOneRefused(status int) bool {
	return status >= 400 && status < 500 && status != http.StatusUnauthorized && status != http.StatusTooManyRequests
}

// notionList is one page of a Notion list. Notion says a list it stopped
// at its result limit is incomplete, on a last page.
type notionList struct {
	Results       []map[string]any `json:"results"`
	HasMore       *bool            `json:"has_more"`
	NextCursor    *string          `json:"next_cursor"`
	RequestStatus struct {
		Type string `json:"type"`
	} `json:"request_status"`
}

// page reads one page of a list: a GET of path with query, or a POST of body.
func (c *notionClient) page(ctx context.Context, path string, query url.Values, body map[string]any) (notionList, error) {
	status, raw, err := c.do(ctx, path, query, body)
	if err != nil {
		return notionList{}, err
	}
	if err := notionStatus(status, path); err != nil {
		return notionList{}, err
	}
	var l notionList
	if json.Unmarshal(raw, &l) != nil || l.Results == nil || l.HasMore == nil {
		return notionList{}, fmt.Errorf("notion %s: the response has no complete page of results", path)
	}
	return l, nil
}

// list pages through a Notion list, a GET with its cursor in query without
// body, else a POST with it in body, and passes each result to each. It
// says whether Notion cut the list at its result limit. An incomplete page
// fails the attempt: ending early would publish a partial table. A page
// Notion could not build in time is asked for again with half the results,
// down to notionMinPageSize, for the rest of the list.
func (c *notionClient) list(ctx context.Context, path string, query url.Values, body map[string]any, each func(map[string]any) error) (cut bool, err error) {
	query, body = maps.Clone(query), maps.Clone(body)
	if query == nil {
		query = url.Values{}
	}
	set := func(key string, value any) {
		if body == nil {
			query.Set(key, fmt.Sprint(value))
		} else {
			body[key] = value
		}
	}
	size, cursor := notionPageSize, ""
	set("page_size", size)
	for page := 0; ; page++ {
		if page == maxNotionPages {
			return false, fmt.Errorf("notion %s: more than %d pages", path, maxNotionPages)
		}
		l, err := c.page(ctx, path, query, body)
		if errors.Is(err, errNotionSlow) {
			size = max(size/2, notionMinPageSize)
			set("page_size", size)
			page--
			continue
		}
		if err != nil {
			return false, err
		}
		next := ""
		if l.NextCursor != nil {
			next = *l.NextCursor
		}
		if *l.HasMore && (next == "" || next == cursor) {
			return false, fmt.Errorf("notion %s: a page says more follow but gives no new cursor", path)
		}
		for _, item := range l.Results {
			if err := each(item); err != nil {
				return false, err
			}
		}
		if !*l.HasMore {
			return l.RequestStatus.Type == "incomplete", nil
		}
		cursor = next
		set("start_cursor", cursor)
	}
}

// search lists every object filter names, of a type (its value: "page" or
// "data_source"), by last edit in direction, "ascending" or "descending",
// and passes each to each: one edited while an ascending search is paged
// moves to its end rather than out of it, so it may come twice. A partial
// object, its id alone, is read whole first, with query
// (filter_properties), and left out if Notion refuses it
// (notionOneRefused). Notion lists no trashed object unless the filter
// asks for the trash (in_trash), but its search is eventually consistent:
// an object whose in_trash is not what the filter asked, just trashed or
// restored, is left out. cut says Notion stopped the search at its result
// limit, which its docs give no number for (about 10,000 results): what it
// left out is the caller's to find.
func (c *notionClient) search(ctx context.Context, filter map[string]any, direction string, query url.Values, each func(item map[string]any) error) (cut bool, _ error) {
	object, _ := filter["value"].(string)
	trash := filter["in_trash"] == true
	listed := func(item map[string]any) error {
		if trashed, _ := item["in_trash"].(bool); trashed != trash {
			return nil
		}
		return each(item)
	}
	return c.list(ctx, "/v1/search", query, map[string]any{
		"filter": filter,
		"sort":   map[string]any{"timestamp": "last_edited_time", "direction": direction},
	}, func(item map[string]any) error {
		id, _ := item["id"].(string)
		if id == "" {
			return fmt.Errorf("notion /v1/search: a listed %s has no id", object)
		}
		if _, full := item["properties"]; full {
			return listed(item)
		}
		whole, ok, err := c.object(ctx, object, id, query)
		if err != nil || !ok {
			return err
		}
		return listed(whole)
	})
}

// object reads one page or data source (object) whole by id, with query
// (filter_properties): ok is false when Notion refuses it (notionOneRefused).
func (c *notionClient) object(ctx context.Context, object, id string, query url.Values) (_ map[string]any, ok bool, _ error) {
	path := "/v1/" + object + "s/" + url.PathEscape(id)
	status, raw, err := c.do(ctx, path, query, nil)
	switch {
	case err != nil:
		return nil, false, err
	case notionOneRefused(status):
		return nil, false, nil
	}
	if err := notionStatus(status, path); err != nil {
		return nil, false, err
	}
	var whole map[string]any
	if json.Unmarshal(raw, &whole) != nil || whole["id"] != id {
		return nil, false, fmt.Errorf("notion %s: the response is not the %s", path, strings.ReplaceAll(object, "_", " "))
	}
	return whole, true, nil
}

// everything lists every object filter names (search) by last edit,
// ascending. When Notion cuts that at its result limit, it searches again
// descending, from the newest edit back to where the first search stopped,
// so a workspace of up to about twice the limit is listed whole.
//
// An edit since notionSearchLag before the searches began places nothing:
// Notion's index may not have sorted the object by it yet, and a result
// read whole (search), or edited while the searches are paged, carries its
// edit now. final is the last settled edit the ascending search listed,
// about where it stopped. The searches meet once the descending one lists
// notionMeet objects in a row (as many as there are, when fewer) that the
// ascending search listed, each edited before final: Notion keeps an edit
// to the minute, so the minute of final may hold objects the ascending
// search didn't reach, and one object whose place in the index moved
// between the searches can't end the second. Two searches that don't meet
// fail the read: what was last edited between them is not listed, and a
// table or stream published without it would drop the rows and documents
// it holds. An object edited while they are paged may come twice.
func (c *notionClient) everything(ctx context.Context, filter map[string]any, query url.Values, each func(item map[string]any) error) error {
	settled := notionNow().Add(-notionSearchLag)
	edits := map[string]time.Time{} // the settled edits the ascending search listed, by id
	var final time.Time
	cut, err := c.search(ctx, filter, "ascending", query, func(item map[string]any) error {
		id, _ := item["id"].(string)
		if edited, err := notionTime(item["last_edited_time"]); err == nil && edited.Before(settled) {
			edits[id], final = edited, edited
		}
		return each(item)
	})
	if err != nil || !cut {
		return err
	}
	meet := 0
	for _, edited := range edits {
		if edited.Before(final) {
			meet++
		}
	}
	meet = max(1, min(notionMeet, meet))
	run := 0 // the objects in a row that meet the ascending search
	cut, err = c.search(ctx, filter, "descending", query, func(item map[string]any) error {
		id, _ := item["id"].(string)
		_, listed := edits[id]
		if edited, err := notionTime(item["last_edited_time"]); err == nil && listed && edited.Before(final) {
			if run++; run == meet {
				return errNotionEnough
			}
		} else {
			run = 0
		}
		return each(item)
	})
	switch {
	case errors.Is(err, errNotionEnough):
		return nil
	case err != nil:
		return err
	case cut:
		object, _ := filter["value"].(string)
		notionSearchesCut.WithLabelValues(object).Inc()
		return invalid("Notion stopped listing the %ss shared with this integration at its result limit; share fewer with it",
			strings.ReplaceAll(object, "_", " "))
	}
	return nil
}

// notionMeet is how many objects in a row end the descending search of
// everything. Tests lower it.
var notionMeet = notionPageSize

// notionSearchesCut counts the reads Notion's searches couldn't list whole:
// both cut at its result limit before they met, so the read failed.
var notionSearchesCut = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "foundry_connector_notion_searches_cut_total",
	Help: "Reads of Notion pages or data sources (object) that failed because Notion cut both searches at its result limit before they met.",
}, []string{"object"})

// users writes the users table. Notion lists the workspace's people and
// bots, not its guests, and a person's email only when the integration may
// read emails.
func (c *notionClient) users(ctx context.Context, w RowWriter) error {
	_, err := c.list(ctx, "/v1/users", nil, nil, func(u map[string]any) error { // the users list has no result limit
		id, _ := u["id"].(string)
		if id == "" {
			return fmt.Errorf("notion /v1/users: a listed user has no id")
		}
		person, _ := u["person"].(map[string]any)
		return w.Write(map[string]any{"user_id": id, "type": u["type"], "name": u["name"], "email": person["email"]})
	})
	return err
}

// notionPage is a listed page: what its row and document need, and
// whether it is in the trash.
type notionPage struct {
	id, title, url                     string
	parentType, parentID, dataSourceID string
	createdBy, editedBy                string
	created, edited                    time.Time
	trashed                            bool
}

// version is the version of the page's document read at now: a render
// revision, to bump whenever its text changes for the same page; the
// page's last edit; the week of its re-read; and "|provisional" when its
// text may not have settled. A page shows content from elsewhere (a synced
// block, a child page's title, a mention) that changes no edit of its own,
// so its version also moves once every notionReread, at an offset its id
// sets so a workspace's pages are not all read again in one sync; read
// again unchanged, its document is updated in place, not extracted again.
//
// Notion keeps an edit's time to the minute, so text edited later in the
// minute of a read, or that Notion's export had not caught up with, keeps
// the page's last edit: a read before a minute and ChangeOverlap have
// passed since it is provisional. The next read lists the page again (its
// cursor reaches back ChangeOverlap from this read's start, to the minute)
// and, once settled, reads it once more; the same bytes update in place.
func (p notionPage) version(now time.Time) string {
	sum := sha256.Sum256([]byte(p.id))
	period := int64(notionReread / time.Second)
	offset := int64(binary.BigEndian.Uint64(sum[:8]) % uint64(period))
	version := fmt.Sprintf("2|%s|%d", p.edited.UTC().Format(time.RFC3339Nano), (now.Unix()+offset)/period)
	if now.Before(p.edited.Add(time.Minute + ChangeOverlap)) {
		version += "|provisional"
	}
	return version
}

// notionPageOf reads a listed page, or a data source's row. One without
// both times fails the read: they order the read and version the page's document.
func notionPageOf(path string, item map[string]any) (notionPage, error) {
	p := notionPage{title: notionTitle(item["properties"])}
	p.id, _ = item["id"].(string)
	if p.id == "" {
		return p, fmt.Errorf("notion %s: a listed page has no id", path)
	}
	var errCreated, errEdited error
	p.created, errCreated = notionTime(item["created_time"])
	p.edited, errEdited = notionTime(item["last_edited_time"])
	if errCreated != nil || errEdited != nil {
		return p, fmt.Errorf("notion %s: page %s is listed without its created_time and last_edited_time", path, p.id)
	}
	p.url, _ = item["url"].(string)
	p.trashed, _ = item["in_trash"].(bool)
	parent, _ := item["parent"].(map[string]any)
	kind, _ := parent["type"].(string)
	// workspace, page_id, data_source_id or block_id; a workspace's value is true.
	p.parentType = strings.TrimSuffix(kind, "_id")
	p.parentID, _ = parent[kind].(string)
	p.dataSourceID, _ = parent["data_source_id"].(string)
	createdBy, _ := item["created_by"].(map[string]any)
	editedBy, _ := item["last_edited_by"].(map[string]any)
	p.createdBy, _ = createdBy["id"].(string)
	p.editedBy, _ = editedBy["id"].(string)
	return p, nil
}

// row is the page's row of the pages table.
func (p notionPage) row() map[string]any {
	return map[string]any{
		"page_id": p.id, "title": orNull(p.title), "url": orNull(p.url),
		"parent_type": orNull(p.parentType), "parent_id": orNull(p.parentID), "data_source_id": orNull(p.dataSourceID),
		"created_at": p.created.UTC().Format(time.RFC3339), "last_edited_at": p.edited.UTC().Format(time.RFC3339),
		"created_by_id": orNull(p.createdBy), "last_edited_by_id": orNull(p.editedBy),
	}
}

// notionPages is the pages table of one read, its rows written as their
// pages are listed, but for the candidates for a document: the first
// config.MaxDocumentsPerStream in notionOrder, the most a full read keeps,
// held in a heap whose top is the last, and written once their Markdown is
// read (offer). So a read holds that many pages, not all of them.
type notionPages struct {
	w          RowWriter
	candidates notionHeap
	listed     int
}

func (ps *notionPages) add(p notionPage) error {
	ps.listed++
	switch {
	case len(ps.candidates) < config.MaxDocumentsPerStream:
		heap.Push(&ps.candidates, p)
		return nil
	case notionOrder(p, ps.candidates[0]) > 0:
		return ps.w.Write(p.row())
	}
	last := ps.candidates[0]
	ps.candidates[0] = p
	heap.Fix(&ps.candidates, 0)
	return ps.w.Write(last.row())
}

// notionOrder is the order a read offers its pages' documents in: pages
// that aren't database rows first, since a row more often has an empty
// body, which takes a place under the cap and is read on every sync, as it
// has no document to hold its version; then the newest edit, since a full
// read keeps the first documents it offers up to its cap; then the lower id.
func notionOrder(a, b notionPage) int {
	if aRow, bRow := a.parentType == "data_source", b.parentType == "data_source"; aRow != bRow {
		if aRow {
			return 1
		}
		return -1
	}
	return cmp.Or(b.edited.Compare(a.edited), strings.Compare(a.id, b.id))
}

// notionHeap is a heap of pages, the last in notionOrder on top.
type notionHeap []notionPage

func (h notionHeap) Len() int           { return len(h) }
func (h notionHeap) Less(i, j int) bool { return notionOrder(h[i], h[j]) > 0 }
func (h notionHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *notionHeap) Push(p any)        { *h = append(*h, p.(notionPage)) }
func (h *notionHeap) Pop() any {
	p := (*h)[len(*h)-1]
	*h = (*h)[:len(*h)-1]
	return p
}

// notionPagesRead counts the bodies of Notion pages syncs read.
var notionPagesRead = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "foundry_connector_notion_pages_total",
	Help: "Notion pages whose Markdown a sync read, by outcome: read, empty, gone (Notion no longer finds it) or refused (Notion refused that page's body).",
}, []string{"outcome"})

// pages adds every page a search lists to ps but the rows of the data
// sources the read queried, which their queries listed, then offers their
// documents. listed is the ids passed, so a page listed twice is added
// once, at its first listing; its next sync reads the edit that moved it.
// A workspace of more pages than Notion's searches list (everything) fails
// the read, so the pages table and the stream keep what they hold.
func (c *notionClient) pages(ctx context.Context, ps *notionPages, queried map[string]bool, docs DocumentWriter) error {
	listed := map[string]bool{}
	err := c.everything(ctx, map[string]any{"property": "object", "value": "page"}, url.Values{"filter_properties": {"title"}}, func(item map[string]any) error {
		p, err := notionPageOf("/v1/search", item)
		switch {
		case err != nil:
			return err
		case queried[p.dataSourceID] || listed[p.id]:
			return nil
		}
		listed[p.id] = true
		return ps.add(p)
	})
	if err != nil {
		return err
	}
	return c.offer(ctx, ps, docs)
}

// offer offers each candidate's document to docs in notionOrder (document)
// and writes its row. A page Notion no longer finds is left out, and so is
// its document. Notion finding none of the pages it listed is Notion
// failing, not every page going between the two: an empty table would drop
// them all.
func (c *notionClient) offer(ctx context.Context, ps *notionPages, docs DocumentWriter) error {
	missing := 0
	for _, p := range slices.SortedFunc(slices.Values(ps.candidates), notionOrder) {
		gone, err := c.document(ctx, p, docs)
		switch {
		case err != nil:
			return err
		case gone:
			missing++
			continue
		}
		if err := ps.w.Write(p.row()); err != nil {
			return err
		}
	}
	if missing > 0 && missing == ps.listed {
		return refused(nil, "Notion listed %d pages but returned none of them; try again", missing)
	}
	return nil
}

// document offers p's document to docs, reads its Markdown only when docs
// wants it, and Puts it. gone is a page Notion no longer finds, unshared or
// deleted since it was listed, which has no row. One whose body Notion
// refuses (another notionOneRefused: past a limit of Notion's, say) keeps
// its document as held, and the read goes on. A body empty has no
// document, and takes back the one held.
func (c *notionClient) document(ctx context.Context, p notionPage, docs DocumentWriter) (gone bool, _ error) {
	// Taken before the read, so a read the clock puts at the edge of p's
	// settling is provisional.
	version := p.version(notionNow())
	if !docs.Want(notionPagesStream.Name, p.id, version) {
		return false, nil
	}
	md, refusal, err := c.markdown(ctx, p.id)
	switch {
	case err != nil:
		return false, err
	case refusal == http.StatusNotFound:
		notionPagesRead.WithLabelValues("gone").Inc()
		return true, nil
	case refusal != 0:
		notionPagesRead.WithLabelValues("refused").Inc()
		return false, nil
	}
	doc, ok := notionDocument(p, *md, version)
	if !ok {
		notionPagesRead.WithLabelValues("empty").Inc()
		if _, held := docs.Held(notionPagesStream.Name, p.id); held {
			return false, docs.Drop(notionPagesStream.Name, p.id)
		}
		return false, nil
	}
	notionPagesRead.WithLabelValues("read").Inc()
	return false, docs.Put(ctx, notionPagesStream.Name, doc)
}

// notionMarkdown is a page's body as Notion exports it. Notion cuts a page
// of more than about 20,000 blocks short and says so.
type notionMarkdown struct {
	Markdown  *string `json:"markdown"`
	Truncated bool    `json:"truncated"`
}

// markdown reads a page's body, or the status of Notion's refusing it
// (notionOneRefused): 404 for a page it no longer finds.
func (c *notionClient) markdown(ctx context.Context, id string) (_ *notionMarkdown, refusal int, _ error) {
	path := "/v1/pages/" + url.PathEscape(id) + "/markdown"
	status, raw, err := c.do(ctx, path, nil, nil)
	switch {
	case err != nil:
		return nil, 0, err
	case notionOneRefused(status):
		return nil, status, nil
	}
	if err := notionStatus(status, path); err != nil {
		return nil, 0, err
	}
	var md notionMarkdown
	if json.Unmarshal(raw, &md) != nil || md.Markdown == nil {
		return nil, 0, fmt.Errorf("notion %s: the response has no markdown", path)
	}
	return &md, 0, nil
}

// notionDocument is a page's document at version: its title and id, then
// its body, and a line saying so when Notion cut the body short. Its last
// edit is its At and its row's, not its text, so an edit of the row's
// properties alone leaves the text as it was. ok is false for an empty
// body, which has no document.
func notionDocument(p notionPage, md notionMarkdown, version string) (_ Document, ok bool) {
	body := strings.TrimSpace(*md.Markdown)
	if body == "" {
		return Document{}, false
	}
	title := strings.Join(strings.Fields(p.title), " ")
	var text strings.Builder
	fmt.Fprintf(&text, "# %s\n\nPage id: %s\n\n%s\n", cmp.Or(title, "Untitled"), p.id, body)
	if md.Truncated {
		text.WriteString("\nNotion cut this page short at its block limit; the rest of it is not here.\n")
	}
	return Document{ExternalID: p.id, Version: version, At: p.edited, Title: title, URL: p.url, Text: []byte(text.String())}, true
}

// notionSource is a shared data source and its table. schema is a
// fingerprint of what its table's columns and their values derive from:
// each column's property id and type, the column's name (and its end's),
// and the settings a formula, rollup or unique id computes its value from.
// A change that keeps it keeps every stored row as a full read would write it.
type notionSource struct {
	id      string
	table   Table
	columns []notionColumn
	schema  string
}

// notionColumn is a property's column: rows give its value under the
// property's id, and a date's end goes to a column of its own.
type notionColumn struct {
	id, name, end, hrefs, mentions string
}

func (s notionSource) path() string { return "/v1/data_sources/" + url.PathEscape(s.id) + "/query" }

// notionListed is a shared data source as Notion lists it, before it is named.
type notionListed struct {
	id, title  string
	created    time.Time
	properties map[string]any
}

func notionListedOf(item map[string]any) notionListed {
	l := notionListed{title: notionText(item["title"])}
	l.id, _ = item["id"].(string)
	l.created, _ = notionTime(item["created_time"]) // none sorts first
	l.properties, _ = item["properties"].(map[string]any)
	return l
}

// listSources lists every shared data source; one listed twice keeps its
// last listing. More than Notion's searches list (everything) fails the
// read: a data source left out would hand its table's name to another.
func (c *notionClient) listSources(ctx context.Context) ([]notionListed, error) {
	var all []notionListed
	at := map[string]int{}
	err := c.everything(ctx, map[string]any{"property": "object", "value": "data_source"}, nil, func(item map[string]any) error {
		l := notionListedOf(item)
		if i, ok := at[l.id]; ok {
			all[i] = l
			return nil
		}
		at[l.id] = len(all)
		all = append(all, l)
		return nil
	})
	return all, err
}

// dataSource reads one data source by id, as a search lists it: ok is
// false when Notion no longer shares it (404 or 403) or it is in the trash.
func (c *notionClient) dataSource(ctx context.Context, id string) (_ notionListed, ok bool, _ error) {
	path := "/v1/data_sources/" + url.PathEscape(id)
	status, raw, err := c.do(ctx, path, nil, nil)
	switch {
	case err != nil:
		return notionListed{}, false, err
	case status == http.StatusNotFound || status == http.StatusForbidden:
		return notionListed{}, false, nil
	}
	if err := notionStatus(status, path); err != nil {
		return notionListed{}, false, err
	}
	var item map[string]any
	if json.Unmarshal(raw, &item) != nil || item["id"] != id {
		return notionListed{}, false, fmt.Errorf("notion %s: the response is not the data source", path)
	}
	if item["in_trash"] == true {
		return notionListed{}, false, nil
	}
	return notionListedOf(item), true, nil
}

// notionListing is the data sources a sync's Discover listed, which the
// same sync's Start, Changes and SyncPass read rather than searching
// again, for notionListingFresh: a sync searches its data sources once,
// and names its tables as its discovery did.
type notionListing struct {
	// secret is the SHA-256 of the secret it was listed with: the kind
	// serves every connector, so it keeps no secret past a read.
	secret [sha256.Size]byte
	at     time.Time
	listed []notionListed
}

// notionListingFresh is how long a sync's discovered data sources serve
// its reads: past it, as after a long change read, a read searches again,
// so a data source unshared meanwhile isn't queried.
const notionListingFresh = time.Minute

// remember keeps what a sync's Discover listed for the connector, and
// forgets the listings no read may use any longer.
func (k *notionKind) remember(connectorID, secret string, listed []notionListed) {
	k.mu.Lock()
	defer k.mu.Unlock()
	now := time.Now()
	maps.DeleteFunc(k.listings, func(_ string, l notionListing) bool { return now.Sub(l.at) >= notionListingFresh })
	if k.listings == nil {
		k.listings = map[string]notionListing{}
	}
	k.listings[connectorID] = notionListing{secret: sha256.Sum256([]byte(secret)), at: now, listed: listed}
}

// listed is the data sources a sync of src reads: those its Discover
// listed (remember), while fresh and for the same secret, else a search.
func (k *notionKind) listed(ctx context.Context, c *notionClient, src Source) ([]notionListed, error) {
	if src.ForSync && src.ConnectorID != "" {
		k.mu.Lock()
		l, ok := k.listings[src.ConnectorID]
		k.mu.Unlock()
		if ok && l.secret == sha256.Sum256([]byte(c.secret)) && time.Since(l.at) < notionListingFresh {
			return slices.Clone(l.listed), nil
		}
	}
	return c.listSources(ctx)
}

// notionSources names each listed data source's table from its title
// (notionSlug), or data_source for a title with no letter or digit Helix
// keeps. A name is never users or pages, and is held by the oldest data
// source by creation, then id; any other that would take it takes it with
// its id's suffix (notionSuffixed) instead, so sharing a newer one moves
// no table.
func notionSources(listed []notionListed) []notionSource {
	all := slices.SortedFunc(slices.Values(listed), func(a, b notionListed) int {
		return cmp.Or(a.created.Compare(b.created), strings.Compare(a.id, b.id))
	})
	tables := map[string]bool{"users": true, "pages": true}
	sources := make([]notionSource, len(all))
	for i, l := range all {
		name := cmp.Or(notionSlug(l.title), "data_source")
		if tables[name] {
			name = notionSuffixed(tables, name, l.id)
		}
		tables[name] = true
		s := notionSource{id: l.id, table: Table{Name: name, Columns: slices.Clone(notionRowColumns), PrimaryKey: []string{"page_id"}, Dense: true}}
		// A property's column is named from its name, and a date's end
		// column from its name and _end. Properties have no creation time
		// to settle a name two of them would take, so each of those takes it
		// with its id's suffix, as a property would that takes a fixed
		// column's name: no column ever takes another's name.
		type property struct {
			id, kind, name string
			computed       any // a formula's, rollup's or unique id's settings
		}
		var properties, objects []property
		claims := map[string]int{}
		for _, name := range slices.Sorted(maps.Keys(l.properties)) {
			schema, _ := l.properties[name].(map[string]any)
			p := property{name: cmp.Or(notionSlug(name), "property")}
			p.kind, _ = schema["type"].(string)
			p.id, _ = schema["id"].(string)
			if p.kind == "place" || p.kind == "verification" {
				objects = append(objects, p)
				continue
			}
			if _, ok := notionTypes[p.kind]; !ok {
				continue
			}
			if p.kind == "formula" || p.kind == "rollup" || p.kind == "unique_id" {
				p.computed = schema[p.kind]
			}
			properties = append(properties, p)
			claims[p.name]++
			if p.kind == "date" {
				claims[p.name+"_end"]++
			}
		}
		columns := map[string]bool{"page_id": true, "url": true, "created_at": true, "last_edited_at": true}
		column := func(name, id string) string {
			if claims[name] > 1 || columns[name] {
				return notionSuffixed(columns, name, id)
			}
			columns[name] = true
			return name
		}
		schema := sha256.New()
		for _, p := range properties {
			col := notionColumn{id: p.id, name: column(p.name, p.id)}
			s.table.Columns = append(s.table.Columns, Column{Name: col.name, Type: notionTypes[p.kind], Nullable: true})
			if p.kind == "date" {
				col.end = column(p.name+"_end", p.id)
				s.table.Columns = append(s.table.Columns, Column{Name: col.end, Type: "string", Nullable: true})
			}
			s.columns = append(s.columns, col)
			computed, _ := json.Marshal(p.computed) // decoded JSON always encodes
			fmt.Fprintf(schema, "%q %q %q %q %s\n", p.id, p.kind, col.name, col.end, computed)
		}
		// Allocate additions after the old names so a projection cannot rename
		// an existing column, including a user property named e.g. Notes Hrefs.
		add := func(base, suffix, id, typ string) string {
			name := strings.TrimRight(base[:min(len(base), maxNotionName-len(suffix))], "_") + suffix
			if columns[name] {
				name = notionSuffixed(columns, name, id+suffix)
			} else {
				columns[name] = true
			}
			s.table.Columns = append(s.table.Columns, Column{Name: name, Type: typ, Nullable: true})
			fmt.Fprintf(schema, "projection %q %q %q\n", id, name, typ)
			return name
		}
		for i, p := range properties {
			col := &s.columns[i]
			switch p.kind {
			case "rich_text":
				col.hrefs = add(col.name, "_hrefs", p.id, "array")
				col.mentions = add(col.name, "_mentions", p.id, "array")
			case "formula", "rollup":
				col.end = add(col.name, "_end", p.id, "string")
			}
		}
		for _, p := range objects {
			// Include the vendor kind in the fingerprint: both use object columns.
			fmt.Fprintf(schema, "object %q %q\n", p.id, p.kind)
			s.columns = append(s.columns, notionColumn{id: p.id, name: add(p.name, "", p.id, "object")})
		}
		s.schema = hex.EncodeToString(schema.Sum(nil)[:8])
		sources[i] = s
	}
	return sources
}

// rows reads every row of a data source, oldest first by creation, and
// passes each to each. Notion answers at most 10,000 rows per query and
// says when it cut one short; the read then queries again from the last
// row's creation time, which Notion shows to the minute, skipping the rows
// of that minute it has. A minute of more rows than one query answers, as
// an import or a duplicated database makes, is read in windows of it,
// halved until each answers whole, since Notion compares a filter's time
// to the millisecond; a window of a second or less that one query can't
// answer fails the read. query is the queries' own (filter_properties),
// and a non-zero edited reads only the rows last edited at or after it. A
// wiki's query also lists the data sources under it, which are not rows,
// and a row in the trash, which Notion may list while it catches up, is
// left out.
func (c *notionClient) rows(ctx context.Context, s notionSource, query url.Values, edited time.Time,
	each func(p notionPage, item map[string]any) error) error {
	body := map[string]any{"result_type": "page", "sorts": []any{map[string]any{"timestamp": "created_time", "direction": "ascending"}}}
	var since time.Time
	at := map[string]bool{} // the rows created at since
	// windows are the spans of creation time [from, until) left to read,
	// the next one last; a zero time is no bound.
	windows := [][2]time.Time{{}}
	for len(windows) > 0 {
		from, until := windows[len(windows)-1][0], windows[len(windows)-1][1]
		windows = windows[:len(windows)-1]
		var filter []any
		bound := func(timestamp, op string, t time.Time) {
			if !t.IsZero() {
				filter = append(filter, map[string]any{"timestamp": timestamp, timestamp: map[string]any{op: t.UTC().Format(time.RFC3339Nano)}})
			}
		}
		bound("last_edited_time", "on_or_after", edited)
		bound("created_time", "on_or_after", from)
		bound("created_time", "before", until)
		switch len(filter) {
		case 0:
			delete(body, "filter")
		case 1:
			body["filter"] = filter[0]
		default:
			body["filter"] = map[string]any{"and": filter}
		}
		cut, err := c.list(ctx, s.path(), query, body, func(item map[string]any) error {
			p, err := notionPageOf(s.path(), item)
			switch {
			case err != nil:
				return err
			case p.created.Equal(since) && at[p.id]:
				return nil
			case !p.created.Equal(since):
				since, at = p.created, map[string]bool{}
			}
			at[p.id] = true
			if p.trashed {
				return nil
			}
			return each(p, item)
		})
		switch {
		case err != nil:
			return err
		case !cut:
			continue
		case since.After(from):
			// Every row created before since's minute is read.
			windows = append(windows, [2]time.Time{since, until})
			continue
		}
		// One query can't answer the rows of the window's first minute, or
		// of the part of a minute the window is.
		end := until
		if minute := from.Add(time.Minute); until.IsZero() || until.After(minute) {
			windows, end = append(windows, [2]time.Time{minute, until}), minute
		}
		if end.Sub(from) <= notionMinWindow {
			return invalid("Notion answers at most 10,000 rows of a database at a time, and more rows of %s were created within one second; "+
				"Helix can't read them all", s.table.Name)
		}
		mid := from.Add(end.Sub(from) / 2)
		windows = append(windows, [2]time.Time{mid, end}, [2]time.Time{from, mid})
	}
	return nil
}

// row is a data source's row: every column, null where the page has no
// value. more are its relation and people columns whose value the page
// cut at notionShownReferences, for references to read whole: a relation
// says so with has_more, a people value doesn't.
func (s notionSource) row(p notionPage, item map[string]any) (row map[string]any, more []notionColumn) {
	row = map[string]any{"page_id": p.id, "url": orNull(p.url),
		"created_at": p.created.UTC().Format(time.RFC3339), "last_edited_at": p.edited.UTC().Format(time.RFC3339)}
	properties, _ := item["properties"].(map[string]any)
	byID := map[string]map[string]any{}
	for _, v := range properties {
		value, _ := v.(map[string]any)
		id, _ := value["id"].(string)
		byID[id] = value
	}
	for _, col := range s.columns {
		v := byID[col.id]
		value, end := notionValue(v)
		row[col.name] = value
		if col.end != "" {
			row[col.end] = end
		}
		if col.hrefs != "" {
			row[col.hrefs], row[col.mentions] = notionRichTextLinks(v["rich_text"])
		}
		if shown, _ := v["people"].([]any); v["has_more"] == true || v["type"] == "people" && len(shown) >= notionShownReferences {
			more = append(more, col)
		}
	}
	return row, more
}

// tableRow is a data source's row (row), its relation and people values
// that the page cut short read whole (references).
func (c *notionClient) tableRow(ctx context.Context, s notionSource, p notionPage, item map[string]any) (map[string]any, error) {
	row, more := s.row(p, item)
	for _, col := range more {
		switch ids, ok, err := c.references(ctx, p.id, col.id); {
		case err != nil:
			return nil, err
		case ok && len(ids) == 0:
			row[col.name] = nil
		case ok:
			row[col.name] = ids
		}
	}
	return row, nil
}

// references reads the ids of a relation's or people value of page whole,
// 100 a request, up to maxNotionReferences: one of more keeps its first.
// ok is false for a value Notion refused to read (notionOneRefused), such
// as one of a page deleted since its query; its row keeps the ids it showed.
func (c *notionClient) references(ctx context.Context, pageID, propertyID string) (ids []any, ok bool, err error) {
	// Notion gives a property's id URL-encoded (":UPp" as "%3AUPp"), so it
	// is decoded before it is escaped into the path, never encoded twice.
	if decoded, err := url.PathUnescape(propertyID); err == nil {
		propertyID = decoded
	}
	_, err = c.list(ctx, "/v1/pages/"+url.PathEscape(pageID)+"/properties/"+url.PathEscape(propertyID), nil, nil, func(item map[string]any) error {
		kind, _ := item["type"].(string)
		ref, _ := item[kind].(map[string]any)
		if id, _ := ref["id"].(string); id != "" {
			ids = append(ids, id)
		}
		if len(ids) == maxNotionReferences {
			return errNotionEnough
		}
		return nil
	})
	var status notionHTTPError
	switch {
	case errors.Is(err, errNotionEnough):
	case errors.As(err, &status) && notionOneRefused(int(status)):
		return nil, false, nil
	case err != nil:
		return nil, false, err
	}
	return ids, true, nil
}

// notionValue is a property value, or a formula's or rollup's result, as
// its column holds it: text plain, an option by its name, people and
// relations by id, files by name, a date by its start (and end), a unique
// id as PREFIX-n or n. Empty is null.
func notionValue(v map[string]any) (value, end any) {
	kind, _ := v["type"].(string)
	inner := v[kind]
	switch kind {
	case "title", "rich_text":
		return orNull(notionText(inner)), nil
	case "number", "checkbox", "boolean", "url", "email", "phone_number", "string":
		if s, ok := inner.(string); ok {
			return orNull(s), nil
		}
		return inner, nil
	case "select", "status":
		option, _ := inner.(map[string]any)
		return option["name"], nil
	case "multi_select", "files":
		return notionField(inner, "name"), nil
	case "people", "relation":
		return notionField(inner, "id"), nil
	case "date":
		date, _ := inner.(map[string]any)
		return date["start"], date["end"]
	case "created_by", "last_edited_by":
		user, _ := inner.(map[string]any)
		return user["id"], nil
	case "created_time", "last_edited_time":
		t, err := notionTime(inner)
		if err != nil {
			return nil, nil
		}
		return t.UTC().Format(time.RFC3339), nil
	case "place":
		place, _ := inner.(map[string]any)
		if place != nil {
			return map[string]any{"lat": place["lat"], "lon": place["lon"], "name": place["name"],
				"address": place["address"], "aws_place_id": place["aws_place_id"], "google_place_id": place["google_place_id"]}, nil
		}
	case "verification":
		verification, _ := inner.(map[string]any)
		if verification != nil {
			user, _ := verification["verified_by"].(map[string]any)
			return map[string]any{"state": verification["state"], "date": verification["date"], "verified_by_id": user["id"]}, nil
		}
	case "unique_id":
		id, _ := inner.(map[string]any)
		n, ok := id["number"].(float64)
		if !ok {
			return nil, nil
		}
		if prefix, _ := id["prefix"].(string); prefix != "" {
			return prefix + "-" + strconv.FormatFloat(n, 'f', -1, 64), nil
		}
		return n, nil
	case "formula", "rollup":
		result, _ := inner.(map[string]any)
		if result["type"] != "array" {
			return notionValue(result)
		}
		// A rollup that shows its pages' values: each one's plain value, lists flattened.
		items, _ := result["array"].([]any)
		var values []any
		for _, item := range items {
			m, _ := item.(map[string]any)
			switch value, _ := notionValue(m); value := value.(type) {
			case nil:
			case []any:
				values = append(values, value...)
			default:
				values = append(values, value)
			}
		}
		if len(values) == 0 {
			return nil, nil
		}
		return values, nil
	}
	return nil, nil
}

// notionRichTextLinks preserves links and typed page/user references without
// replacing the property's plain text or copying a mentioned user's profile.
func notionRichTextLinks(value any) (hrefs, mentions any) {
	items, _ := value.([]any)
	var refs []any
	for _, item := range items {
		text, _ := item.(map[string]any)
		mention, _ := text["mention"].(map[string]any)
		kind, _ := mention["type"].(string)
		if text["type"] != "mention" || (kind != "page" && kind != "user") {
			continue
		}
		ref, _ := mention[kind].(map[string]any)
		if id, _ := ref["id"].(string); id != "" {
			refs = append(refs, map[string]any{"type": kind, "id": id})
		}
	}
	if len(refs) != 0 {
		mentions = refs
	}
	return notionField(value, "href"), mentions
}

// notionField is each listed object's field, or null when none has it.
func notionField(list any, field string) any {
	items, _ := list.([]any)
	var values []any
	for _, item := range items {
		m, _ := item.(map[string]any)
		if s, _ := m[field].(string); s != "" {
			values = append(values, s)
		}
	}
	if len(values) == 0 {
		return nil
	}
	return values
}

// notionText is rich text as plain text.
func notionText(v any) string {
	items, _ := v.([]any)
	var text strings.Builder
	for _, item := range items {
		m, _ := item.(map[string]any)
		s, _ := m["plain_text"].(string)
		text.WriteString(s)
	}
	return text.String()
}

// notionTitle is a page's title: its one title property's text.
func notionTitle(properties any) string {
	props, _ := properties.(map[string]any)
	for _, v := range props {
		if p, _ := v.(map[string]any); p["type"] == "title" {
			return notionText(p["title"])
		}
	}
	return ""
}

func notionTime(v any) (time.Time, error) {
	s, _ := v.(string)
	return time.Parse(time.RFC3339, s)
}

// notionSlug names a table or column from a Notion title in snake case:
// ASCII letters and digits in lower case, accents dropped (é is e), every
// other run of characters one underscore, at most maxNotionName bytes;
// "Customer Accounts" is customer_accounts. A title with none of those is "".
func notionSlug(title string) string {
	var slug strings.Builder
	gap := false
	for _, r := range norm.NFD.String(title) {
		switch {
		case unicode.Is(unicode.Mn, r):
		case r < utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r)):
			if gap && slug.Len() > 0 {
				slug.WriteByte('_')
			}
			gap = false
			slug.WriteRune(unicode.ToLower(r))
		default:
			gap = true
		}
	}
	return strings.TrimRight(slug.String()[:min(slug.Len(), maxNotionName)], "_")
}

// notionSuffixed is name with a suffix of id that no name in taken holds,
// which it then holds: two underscores, which no slug has, and the first 4
// bytes of id's SHA-256 in hex, or more should another id's take that. It
// depends on id alone, so it never moves as other names come and go.
func notionSuffixed(taken map[string]bool, name, id string) string {
	sum := sha256.Sum256([]byte(id))
	for n := 4; ; n++ {
		if got := name + "__" + hex.EncodeToString(sum[:n]); !taken[got] {
			taken[got] = true
			return got
		}
	}
}
