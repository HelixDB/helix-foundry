package connector

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// The apollo kind reads an Apollo.io team with an API key, sent in the
// x-api-key header: its contacts, accounts and deals, their stages, lists
// and who is on each, users, sequences and who is in each, outreach emails
// (their metadata and status, never a body), tasks and custom field
// definitions.
//
// The kind calls only the endpoints in apolloEndpoints, each of which
// spends no Apollo credits, and its client refuses any other path before
// it is sent: never enrichment, Apollo's people or company database, email
// or phone reveals, conversations (whose details spend a credit each) or
// email accounts (whose answer holds the team's mail provider secrets). The
// guide asks for a scoped key ticking exactly those endpoints, so a key
// can't spend credits either.
//
// Apollo limits each endpoint per team, by the minute, hour and day, shared
// with every other app and key of the team (Free: 600 requests a day). A
// minute's limit is waited out; an hour's or a day's is refused at once,
// with when it lifts, so a sync never spends a window the team's other
// Apollo apps need waiting on it, and the worker tries again later. So
// every plan syncs at most once a day (MinInterval). Before a sync reads
// past each source's first page it checks every source's requests left
// this hour and today (Apollo's X-Hourly-Requests-Left and
// X-24-Hour-Requests-Left, which count the team's other apps' requests
// too) cover its full read, and waits for the window to reset when one
// doesn't, having spent one page of each.
//
// Apollo's searches show at most apolloSearchCap records (500 pages of
// 100), and contacts and accounts can't be filtered by date to read past
// that: a table over it is unavailable, saying so, and is never published
// partly read. Outreach emails' search counts nothing, so its records are
// counted by finding its last page, halving the pages it may have (count).
//
// A full read of contacts, accounts or deals pages them oldest first, so a
// record created mid-read comes last and is read; one deleted moves the
// next ones back a place, one of them past the page read, which the read
// tells by the count falling, or, beside records created as it read, by
// the count growing less than the records it read that were created after
// it began: either fails the read. Users, sequences, emails and tasks are
// paged in the search's own order, which Apollo doesn't document, so a
// record created ahead of the read repeats one already read: their read
// fails only when the count fell, or it read fewer than its first page
// counted. A record moved ahead of the read by an edit, at the same time
// as one is created after it, can still be missed until the next read.
//
// Plans that follow changes read contacts updated since the last sync
// (newest first, down to the cursor) with their list and sequence links,
// and deals updated since the day before it; the other tables are read in
// full. Apollo lists no deletes or merges: they show at the daily
// reconcile.
var (
	_ PassKind      = (*apolloKind)(nil)
	_ ChangeReader  = (*apolloKind)(nil)
	_ IntervalFloor = (*apolloKind)(nil)
)

// apolloMinInterval is the least time between two scheduled syncs of one
// connector: Apollo's daily limits are small and shared by the whole team.
const apolloMinInterval = 24 * time.Hour

// apolloPage is the records a search page asks for, Apollo's most.
const apolloPage = 100

// apolloSearchCap is the most records one Apollo search shows (its display
// limit: 500 pages of 100). A search's own partial_results_limit lowers it.
// Tests lower it.
var apolloSearchCap = 50_000

// apolloMinuteWait is how long a request waits once Apollo says the
// endpoint's minute has no request left, or answers a platform rate limit
// without saying how long. Tests shorten it.
var apolloMinuteWait = 60 * time.Second

// apolloChangedCap bounds the contacts or deals one change read takes:
// past it the table is read in full instead. Tests lower it.
var apolloChangedCap = 5_000

// apolloEndpoint is one endpoint the kind may call: its method and the
// key permission that allows it, as Apollo's API keys page names it.
type apolloEndpoint struct{ method, scope string }

// apolloEndpoints are the only paths the kind calls, every one free of
// credits. The client refuses any other (apolloClient.do).
var apolloEndpoints = map[string]apolloEndpoint{
	"/api/v1/users/api_profile":        {http.MethodGet, "api/v1/users/api_profile"},
	"/api/v1/contacts/search":          {http.MethodPost, "api/v1/contacts/search"},
	"/api/v1/accounts/search":          {http.MethodPost, "api/v1/accounts/search"},
	"/api/v1/opportunities/search":     {http.MethodGet, "deals/api/v1/opportunities/search"},
	"/api/v1/opportunity_stages":       {http.MethodGet, "deals/api/v1/opportunity_stages/index"},
	"/api/v1/contact_stages":           {http.MethodGet, "api/v1/contact_stages/index"},
	"/api/v1/account_stages":           {http.MethodGet, "api/v1/account_stages/index"},
	"/api/v1/labels":                   {http.MethodGet, "api/v1/labels/index"},
	"/api/v1/users/search":             {http.MethodGet, "api/v1/users/search"},
	"/api/v1/emailer_campaigns/search": {http.MethodPost, "api/v1/emailer_campaigns/search"},
	"/api/v1/emailer_messages/search":  {http.MethodGet, "api/v1/emailer_messages/search"},
	"/api/v1/tasks/search":             {http.MethodPost, "api/v1/tasks/search"},
	"/api/v1/typed_custom_fields":      {http.MethodGet, "api/v1/typed_custom_fields/index"},
}

const apolloProfilePath = "/api/v1/users/api_profile"

// apolloSource is one endpoint's read: the tables it fills, the field its
// answer lists records under (empty for a bare array), whether it pages,
// what it is called in messages, and the query a full read sends.
type apolloSource struct {
	path, field string
	tables      []string
	paged       bool
	// capped is a search Apollo shows only apolloSearchCap records of.
	capped bool
	what   string
	// sort is the stable order a full read pages in (oldest first), as
	// the search names it; empty for the search's own.
	sort string
}

var apolloSources = []apolloSource{
	{path: "/api/v1/contacts/search", field: "contacts", tables: []string{"contacts", "contact_lists", "sequence_contacts"},
		paged: true, capped: true, what: "contacts", sort: "contact_created_at"},
	{path: "/api/v1/accounts/search", field: "accounts", tables: []string{"accounts", "account_lists"},
		paged: true, capped: true, what: "accounts", sort: "account_created_at"},
	{path: "/api/v1/opportunities/search", field: "opportunities", tables: []string{"deals"},
		paged: true, capped: true, what: "deals", sort: "opportunity_created_at"},
	{path: "/api/v1/opportunity_stages", field: "opportunity_stages", tables: []string{"deal_stages"}, what: "deal stages"},
	{path: "/api/v1/contact_stages", field: "contact_stages", tables: []string{"contact_stages"}, what: "contact stages"},
	{path: "/api/v1/account_stages", field: "account_stages", tables: []string{"account_stages"}, what: "account stages"},
	{path: "/api/v1/labels", tables: []string{"lists"}, what: "lists"},
	{path: "/api/v1/users/search", field: "users", tables: []string{"users"}, paged: true, what: "users"},
	{path: "/api/v1/emailer_campaigns/search", field: "emailer_campaigns", tables: []string{"sequences"}, paged: true, what: "sequences"},
	{path: "/api/v1/emailer_messages/search", field: "emailer_messages", tables: []string{"emails"},
		paged: true, capped: true, what: "outreach emails"},
	{path: "/api/v1/tasks/search", field: "tasks", tables: []string{"tasks"}, paged: true, capped: true, what: "tasks"},
	{path: "/api/v1/typed_custom_fields", field: "typed_custom_fields", tables: []string{"custom_fields"}, what: "custom fields"},
}

// apolloSourceOf is the source that fills table.
func apolloSourceOf(table string) (apolloSource, bool) {
	for _, s := range apolloSources {
		if slices.Contains(s.tables, table) {
			return s, true
		}
	}
	return apolloSource{}, false
}

// apolloTable is one table: its key and its columns, each the field of
// Apollo's record of the same name unless the table derives it. Columns
// not listed (secrets, credit limits, settings, embedded copies of other
// records, email bodies) are never stored.
type apolloTable struct {
	name    string
	key     []string
	columns []Column
}

// apolloColumns are columns by name, each "name" (a nullable string),
// "name:type" ("number", "boolean", "object", "array" or "any") or, for a
// key column, a name with a trailing "!".
func apolloColumns(specs ...string) []Column {
	columns := make([]Column, 0, len(specs))
	for _, spec := range specs {
		name, typ, _ := strings.Cut(spec, ":")
		key := strings.HasSuffix(name, "!")
		name = strings.TrimSuffix(name, "!")
		switch typ {
		case "":
			typ = "string"
		case "any":
			typ = ""
		}
		columns = append(columns, Column{Name: name, Type: typ, Nullable: !key})
	}
	return columns
}

var apolloTables = []apolloTable{
	{"contacts", []string{"id"}, apolloColumns("id!", "first_name", "last_name", "name", "title", "headline", "email",
		"email_status", "email_unsubscribed:any", "linkedin_url", "twitter_url", "organization_name", "organization_id",
		"account_id", "owner_id", "creator_id", "contact_stage_id", "person_id", "source", "original_source",
		"present_raw_address", "sanitized_phone", "phone_numbers:array", "last_activity_date", "salesforce_contact_id",
		"salesforce_lead_id", "hubspot_vid", "crm_id", "typed_custom_fields:object", "created_at", "updated_at")},
	{"accounts", []string{"id"}, apolloColumns("id!", "name", "domain", "linkedin_url", "phone",
		"sanitized_phone", "organization_id", "account_stage_id", "owner_id", "creator_id", "parent_account_id",
		"source", "original_source", "num_contacts:number", "last_activity_date", "salesforce_id", "hubspot_id",
		"typed_custom_fields:object", "created_at")},
	{"deals", []string{"id"}, apolloColumns("id!", "name", "account_id", "owner_id", "created_by_id",
		"opportunity_stage_id", "opportunity_pipeline_id", "stage_name", "amount:number", "amount_in_team_currency:number",
		"currency", "exchange_rate_code", "is_closed:boolean", "is_won:boolean", "closed_date", "actual_close_date",
		"forecast_category", "deal_probability:number", "probability:number", "forecasted_revenue:number", "description",
		"next_step", "next_step_date", "closed_lost_reason", "closed_won_reason", "deal_source", "source",
		"stage_updated_at", "last_activity_date", "salesforce_id", "crm_id", "typed_custom_fields:object", "created_at")},
	{"deal_stages", []string{"id"}, apolloColumns("id!", "name", "opportunity_pipeline_id", "display_order:number",
		"forecast_category_cd", "is_won:boolean", "is_closed:boolean", "probability:number", "description", "type")},
	{"contact_stages", []string{"id"}, apolloColumns("id!", "name", "display_name", "display_order:number", "category")},
	{"account_stages", []string{"id"}, apolloColumns("id!", "name", "display_name", "display_order:number", "category")},
	{"lists", []string{"id"}, apolloColumns("id!", "name", "modality", "cached_count:number", "user_id", "created_at", "updated_at")},
	{"contact_lists", []string{"contact_id", "list_id"}, apolloColumns("contact_id!", "list_id!")},
	{"account_lists", []string{"account_id", "list_id"}, apolloColumns("account_id!", "list_id!")},
	{"users", []string{"id"}, apolloColumns("id!", "name", "first_name", "last_name", "title", "email", "deleted:boolean", "created_at")},
	{"sequences", []string{"id"}, apolloColumns("id!", "name", "active:boolean", "archived:boolean", "user_id",
		"creation_type", "num_steps:number", "unique_scheduled:number", "unique_delivered:number", "unique_bounced:number",
		"unique_opened:number", "unique_replied:number", "unique_clicked:number", "unique_unsubscribed:number",
		"unique_demoed:number", "bounce_rate:number", "open_rate:number", "click_rate:number", "reply_rate:number",
		"opt_out_rate:number", "demo_rate:number", "last_used_at", "created_at")},
	{"sequence_contacts", []string{"contact_id", "sequence_id"}, apolloColumns("contact_id!", "sequence_id!", "status",
		"added_at", "added_by_user_id", "finished_at", "paused_at", "failure_reason", "inactive_reason", "current_step_id",
		"current_step_position:number", "send_email_from_user_id")},
	{"emails", []string{"id"}, apolloColumns("id!", "contact_id", "account_id", "user_id", "emailer_campaign_id",
		"emailer_step_id", "emailer_touch_id", "email_account_id", "type", "status", "subject", "to_email", "to_name",
		"from_email", "from_name", "campaign_position:number", "due_at", "completed_at", "failed_at", "failure_reason",
		"not_sent_reason", "bounce:any", "spam_blocked:any", "replied:any", "reply_class", "demoed:any", "created_at")},
	{"tasks", []string{"id"}, apolloColumns("id!", "type", "status", "priority", "title", "subject", "note", "contact_id",
		"account_id", "opportunity_id", "emailer_campaign_id", "user_id", "creator_id", "adherence_status", "due_at",
		"completed_at", "skipped_at", "created_at")},
	{"custom_fields", []string{"id"}, apolloColumns("id!", "name", "modality", "type", "picklist_options:array", "system_name")},
}

// apolloForeignKeys are the references whose both ends are tables.
var apolloForeignKeys = map[string][]ForeignKey{
	"contacts": {foreignKey("account_id", "accounts", "id"), foreignKey("owner_id", "users", "id"),
		foreignKey("contact_stage_id", "contact_stages", "id")},
	"accounts": {foreignKey("parent_account_id", "accounts", "id"), foreignKey("owner_id", "users", "id"),
		foreignKey("account_stage_id", "account_stages", "id")},
	"deals": {foreignKey("account_id", "accounts", "id"), foreignKey("owner_id", "users", "id"),
		foreignKey("opportunity_stage_id", "deal_stages", "id")},
	"lists":             {foreignKey("user_id", "users", "id")},
	"contact_lists":     {foreignKey("contact_id", "contacts", "id"), foreignKey("list_id", "lists", "id")},
	"account_lists":     {foreignKey("account_id", "accounts", "id"), foreignKey("list_id", "lists", "id")},
	"sequences":         {foreignKey("user_id", "users", "id")},
	"sequence_contacts": {foreignKey("contact_id", "contacts", "id"), foreignKey("sequence_id", "sequences", "id")},
	"emails": {foreignKey("contact_id", "contacts", "id"), foreignKey("account_id", "accounts", "id"),
		foreignKey("user_id", "users", "id"), foreignKey("emailer_campaign_id", "sequences", "id")},
	"tasks": {foreignKey("contact_id", "contacts", "id"), foreignKey("account_id", "accounts", "id"),
		foreignKey("opportunity_id", "deals", "id"), foreignKey("emailer_campaign_id", "sequences", "id"),
		foreignKey("user_id", "users", "id")},
}

func apolloTableOf(name string) (apolloTable, bool) {
	i := slices.IndexFunc(apolloTables, func(t apolloTable) bool { return t.name == name })
	if i < 0 {
		return apolloTable{}, false
	}
	return apolloTables[i], true
}

type apolloKind struct {
	base string
	http *http.Client
}

func (k *apolloKind) Name() string        { return "apollo" }
func (k *apolloKind) DisplayName() string { return "Apollo" }

func (k *apolloKind) Hint(secret string) string { return keyHint(strings.TrimSpace(secret), 0) }

// MinInterval keeps every Apollo connector to one scheduled sync a day.
func (k *apolloKind) MinInterval(Source) time.Duration { return apolloMinInterval }

// Prepare takes a key with no space or control character, of a sane
// length (Apollo publishes no format), and no settings.
func (k *apolloKind) Prepare(src Source) (json.RawMessage, error) {
	key := strings.TrimSpace(src.Secret)
	if len(key) < 12 || len(key) > 200 ||
		strings.ContainsFunc(key, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) || r > unicode.MaxASCII }) {
		return nil, invalid("enter an Apollo API key, from Settings › Integrations › API Keys in Apollo")
	}
	if err := emptySettings(src.Settings); err != nil {
		return nil, err
	}
	return json.RawMessage(`{}`), nil
}

// apolloProbe is what one source's first page said: its rows, its count
// (-1 for a list that gives none), why the key can't read it, the day's
// requests left of its endpoint (-1 unsaid) against its limit, and the
// endpoint's hourly limit (0 unsaid). Apollo counts each endpoint apart.
type apolloProbe struct {
	rows              []map[string]any
	total             int
	reason            string
	dayLeft, dayLimit int
	hourLimit         int
	// asked is the requests the probe spent, its count's included.
	asked int
}

// apolloWindow is what an answer's headers say of its endpoint's limits:
// the requests left this hour and today, and their limits; -1 unsaid.
type apolloWindow struct{ hourLeft, hourLimit, dayLeft, dayLimit int }

func apolloWindowOf(header http.Header) apolloWindow {
	read := func(name string) int {
		if n, err := strconv.Atoi(header.Get(name)); err == nil {
			return n
		}
		return -1
	}
	return apolloWindow{hourLeft: read("X-Hourly-Requests-Left"), hourLimit: read("X-Rate-Limit-Hourly"),
		dayLeft: read("X-24-Hour-Requests-Left"), dayLimit: read("X-Rate-Limit-24-Hour")}
}

// Discover proves the key on the team's profile, then asks each source for
// its first page (a test's five records, its preview; a sync's one): a
// source the key may not call, or that the team's plan doesn't serve, and
// a search over Apollo's display limit, is unavailable with why, so a sync
// never publishes it partly read. So is a search whose full read takes more
// requests than its endpoint's hourly limit: an hour's limit fails the sync,
// and its retry would start the read over, never finishing. A key that may
// read nothing is refused. A test warns when a source's daily requests left
// won't cover a full read.
func (k *apolloKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	c := k.client(src)
	if _, err := c.team(ctx); err != nil {
		return Discovery{}, err
	}
	limit := 1
	if !src.ForSync {
		limit = 5
	}
	reasons := map[string]string{}
	previews := map[string][]json.RawMessage{}
	var warnings []string
	for _, s := range apolloSources {
		p, err := c.probe(ctx, s, limit)
		if err != nil {
			return Discovery{}, err
		}
		pages := apolloPages(s, p.total)
		// A sync spends this probe, then its own first page and count, then
		// the rest of the pages, within one hour.
		if need := pages + p.asked*2 - 1; p.reason == "" && p.hourLimit > 0 && need > p.hourLimit {
			p.reason = fmt.Sprintf("a full read of this team's %s takes %d requests to %s, more than the %d an hour Apollo allows this team, so it could never finish",
				s.what, need, apolloEndpoints[s.path].scope, p.hourLimit)
		}
		for _, table := range s.tables {
			if p.reason != "" {
				reasons[table] = p.reason
				continue
			}
			for _, raw := range p.rows {
				for _, row := range apolloRows(table, raw) {
					if len(previews[table]) < 5 {
						previews[table] = append(previews[table], encodeJSON(row))
					}
				}
			}
		}
		if p.reason == "" && p.dayLeft >= 0 {
			if p.dayLeft < pages || p.dayLimit > 0 && p.dayLeft*10 < p.dayLimit {
				warnings = append(warnings, fmt.Sprintf("Apollo allows this team %d more requests to %s today, shared with its other Apollo apps; a full read of its %s takes about %d",
					p.dayLeft, apolloEndpoints[s.path].scope, s.what, pages))
			}
		}
	}
	objects := make([]saasTable, 0, len(apolloTables))
	for _, t := range apolloTables {
		objects = append(objects, saasTable{t.name, t.key[0]})
	}
	readable := func(name string) bool { _, out := reasons[name]; return !out }
	d := saasDiscovery(objects, readable, apolloForeignKeys)
	if len(d.Tables) == 0 {
		return Discovery{}, refused(nil, "this Apollo key may read none of the endpoints Helix reads: %s", reasons["contacts"])
	}
	for i := range d.Tables {
		t, _ := apolloTableOf(d.Tables[i].Name)
		d.Tables[i].PrimaryKey = slices.Clone(t.key)
		d.Tables[i].Columns = slices.Clone(t.columns)
		d.Tables[i].Dense = true
		if !src.ForSync {
			d.Tables[i].Preview = previews[t.name]
		}
	}
	for i, u := range d.Unavailable {
		d.Unavailable[i].Reason = reasons[u.Name]
	}
	if !src.ForSync {
		d.Warnings = warnings
	}
	return d, nil
}

// Sync and SyncDocuments read one table through SyncPass. The syncer reads
// a PassKind's tables in one pass and calls neither.
func (k *apolloKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	return k.SyncDocuments(ctx, src, table, w, noDocuments{})
}

func (k *apolloKind) SyncDocuments(ctx context.Context, src Source, table Table, rows RowWriter, docs DocumentWriter) (Table, error) {
	written, err := k.SyncPass(ctx, src, []Table{table}, map[string]RowWriter{table.Name: rows}, docs)
	return written[0], err
}

// Streams: Apollo's records carry no documents.
func (k *apolloKind) Streams(Source) []Stream { return nil }

// SyncPass reads each source the tables need once, writing every table it
// fills: one read of contacts writes contacts and their list and sequence
// links. It first asks each source for its first page (and counts a search
// that counts nothing), and reads no further when any source's requests
// left this hour or today won't cover its full read: then it waits for that
// window to reset (RateLimitError), having spent one page of each. A
// search's records are read oldest first where the search can order them
// so; one over Apollo's display limit fails the read rather than publish
// part of it.
func (k *apolloKind) SyncPass(ctx context.Context, src Source, tables []Table, rows map[string]RowWriter, _ DocumentWriter) ([]Table, error) {
	written := slices.Clone(tables)
	for _, t := range tables {
		if _, ok := apolloTableOf(t.Name); !ok {
			return written, invalid("Apollo has no table %q", t.Name)
		}
	}
	c := k.client(src)
	var sources []apolloSource
	firsts := map[string]apolloFirst{}
	for _, s := range apolloSources {
		if !slices.ContainsFunc(tables, func(t Table) bool { return slices.Contains(s.tables, t.Name) }) {
			continue
		}
		first, err := c.first(ctx, s)
		if err != nil {
			return written, err
		}
		if err := first.covered(s); err != nil {
			return written, err
		}
		sources = append(sources, s)
		firsts[s.path] = first
	}
	for _, s := range sources {
		first := firsts[s.path]
		err := c.read(ctx, s, nil, &first, func(raw map[string]any) error {
			for _, table := range s.tables {
				w := rows[table]
				if w == nil {
					continue
				}
				for _, row := range apolloRows(table, raw) {
					if err := w.Write(row); err != nil {
						return err
					}
				}
			}
			return nil
		})
		if err != nil {
			return written, err
		}
	}
	return written, nil
}

// apolloFirst is a full read's first page of a source: its answer, when
// Apollo answered it, the pages the whole read takes, and what the last
// request to its endpoint said of its windows.
type apolloFirst struct {
	answer apolloAnswer
	at     time.Time
	pages  int
	window apolloWindow
	// counted is the records count found of a search whose answers count
	// none, -1 for any other.
	counted int
}

// first asks source s for the first page of its full read, counting the
// records of a search whose answer counts none.
func (c *apolloClient) first(ctx context.Context, s apolloSource) (apolloFirst, error) {
	status, header, a, err := c.page(ctx, s, 1, apolloPage, nil)
	if err != nil {
		return apolloFirst{}, err
	}
	if status != http.StatusOK {
		return apolloFirst{}, apolloStatus(s, status, nil)
	}
	if why := s.cap(a); why != "" {
		return apolloFirst{}, refused(fmt.Errorf("%d %s, partial %v", a.total, s.what, a.partial), "%s", why)
	}
	first := apolloFirst{answer: a, window: apolloWindowOf(header), pages: apolloPages(s, a.total), counted: -1}
	if at, err := http.ParseTime(header.Get("Date")); err == nil {
		first.at = at
	}
	if s.paged && a.total < 0 && len(a.rows) >= apolloPage {
		n, over, last, _, err := c.count(ctx, s, len(a.rows))
		switch {
		case err != nil:
			return apolloFirst{}, err
		case over:
			return apolloFirst{}, refused(fmt.Errorf("a full last page of %s", s.what), "%s", s.cap(apolloAnswer{total: -1, partial: true}))
		}
		// Uncounted, a read ends at a page short of apolloPage, so a
		// last page that is full takes one more, empty.
		first.pages, first.counted = n/apolloPage+1, n
		if last != nil {
			first.window = apolloWindowOf(last)
		}
	}
	return first, nil
}

// covered is why the requests left of s's endpoint this hour or today,
// shared with the team's other Apollo apps, can't cover the rest of its
// full read: a RateLimitError until the window resets. Nil when they can,
// or when Apollo didn't say.
func (f apolloFirst) covered(s apolloSource) error {
	rest := f.pages - 1
	scope := apolloEndpoints[s.path].scope
	switch {
	case f.window.hourLeft >= 0 && rest > f.window.hourLeft:
		return refused(&RateLimitError{Until: time.Now().Add(time.Hour)},
			"Apollo allows this team %d more requests to %s this hour, shared with its other Apollo apps, and a full read of its %s "+
				"takes %d more; Helix will try again when the hour's limit resets", f.window.hourLeft, scope, s.what, rest)
	case f.window.dayLeft >= 0 && rest > f.window.dayLeft:
		return refused(&RateLimitError{Until: time.Now().Add(24 * time.Hour)},
			"Apollo allows this team %d more requests to %s today, shared with its other Apollo apps, and a full read of its %s "+
				"takes %d more; Helix will try again when the day's limit resets", f.window.dayLeft, scope, s.what, rest)
	}
	return nil
}

// apolloPages is how many pages a full read of s takes when it holds total
// records (-1 unknown: one).
func apolloPages(s apolloSource, total int) int {
	if !s.paged || total <= 0 {
		return 1
	}
	return (total + apolloPage - 1) / apolloPage
}

// count is how many records a search holds whose answer counts none
// (outreach emails'), by finding its last page among the apolloSearchCap
// it may show: Apollo's last page first, then halving. firstLen is how
// many records its first page of apolloPage holds, -1 when unasked. over
// says Apollo's last page is full, so the search holds more than it shows.
// last is the headers of the last answer, and asked the requests spent.
func (c *apolloClient) count(ctx context.Context, s apolloSource, firstLen int) (n int, over bool, last http.Header, asked int, err error) {
	at := func(page int) (int, error) {
		asked++
		status, header, a, err := c.page(ctx, s, page, apolloPage, nil)
		if err != nil {
			return 0, err
		}
		if status != http.StatusOK {
			return 0, apolloStatus(s, status, nil)
		}
		last = header
		return len(a.rows), nil
	}
	maxPage := max(apolloSearchCap/apolloPage, 1)
	if firstLen < 0 {
		if firstLen, err = at(1); err != nil {
			return 0, false, nil, asked, err
		}
	}
	if firstLen < apolloPage || maxPage == 1 {
		return firstLen, firstLen >= apolloPage, last, asked, nil
	}
	got, err := at(maxPage)
	switch {
	case err != nil:
		return 0, false, nil, asked, err
	case got >= apolloPage:
		return 0, true, last, asked, nil
	case got > 0:
		return (maxPage-1)*apolloPage + got, false, last, asked, nil
	}
	// Page lo is full, page hi empty.
	lo, hi := 1, maxPage
	for hi-lo > 1 {
		mid := (lo + hi) / 2
		got, err := at(mid)
		switch {
		case err != nil:
			return 0, false, nil, asked, err
		case got == 0:
			hi = mid
		case got < apolloPage:
			return (mid-1)*apolloPage + got, false, last, asked, nil
		default:
			lo = mid
		}
	}
	return lo * apolloPage, false, last, asked, nil
}

// apolloRows are the rows table holds of one record of its source: the
// record's listed columns for its own table, one row a list it is on for a
// list link table, and one a sequence it is in for sequence_contacts.
func apolloRows(table string, raw map[string]any) []map[string]any {
	t, _ := apolloTableOf(table)
	switch table {
	case "contact_lists", "account_lists":
		ref := strings.TrimSuffix(table, "_lists") + "_id"
		var out []map[string]any
		for _, id := range apolloIDs(raw["label_ids"]) {
			out = append(out, map[string]any{ref: raw["id"], "list_id": id})
		}
		return out
	case "sequence_contacts":
		return apolloSequenceContacts(raw)
	}
	row := make(map[string]any, len(t.columns))
	for _, col := range t.columns {
		row[col.Name] = raw[col.Name]
	}
	switch table {
	case "deals":
		// Apollo sends a deal's currency as an object; the table keeps its code.
		currency, _ := raw["currency"].(map[string]any)
		row["currency"] = currency["iso_code"]
	case "lists":
		// A list's id is in both id and _id; an older answer may carry only _id.
		if row["id"] == nil {
			row["id"] = raw["_id"]
		}
	}
	return []map[string]any{row}
}

// apolloSequenceContacts are a contact's sequences, one row each: its
// status in each (the latest time it was added, where it was added more
// than once), and any sequence it lists with no status.
func apolloSequenceContacts(raw map[string]any) []map[string]any {
	contact := raw["id"]
	bySequence := map[string]map[string]any{}
	var order []string
	statuses, _ := raw["contact_campaign_statuses"].([]any)
	for _, s := range statuses {
		status, ok := s.(map[string]any)
		if !ok {
			continue
		}
		sequence, _ := status["emailer_campaign_id"].(string)
		if sequence == "" {
			continue
		}
		if prev, seen := bySequence[sequence]; seen && fmt.Sprint(prev["added_at"]) >= fmt.Sprint(status["added_at"]) {
			continue
		} else if !seen {
			order = append(order, sequence)
		}
		row := map[string]any{"contact_id": contact, "sequence_id": sequence}
		for _, col := range []string{"status", "added_at", "added_by_user_id", "finished_at", "paused_at", "failure_reason",
			"inactive_reason", "current_step_id", "current_step_position", "send_email_from_user_id"} {
			row[col] = status[col]
		}
		bySequence[sequence] = row
	}
	for _, sequence := range apolloIDs(raw["emailer_campaign_ids"]) {
		if _, seen := bySequence[sequence]; seen {
			continue
		}
		order = append(order, sequence)
		row := map[string]any{"contact_id": contact, "sequence_id": sequence}
		for _, col := range []string{"status", "added_at", "added_by_user_id", "finished_at", "paused_at", "failure_reason",
			"inactive_reason", "current_step_id", "current_step_position", "send_email_from_user_id"} {
			row[col] = nil
		}
		bySequence[sequence] = row
	}
	out := make([]map[string]any, 0, len(order))
	for _, sequence := range order {
		out = append(out, bySequence[sequence])
	}
	return out
}

// apolloIDs are the distinct non-empty strings of an array.
func apolloIDs(v any) []string {
	items, _ := v.([]any)
	var ids []string
	for _, item := range items {
		if id, ok := item.(string); ok && id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids
}

func (k *apolloKind) client(src Source) *apolloClient {
	return &apolloClient{base: k.base, http: k.http, key: strings.TrimSpace(src.Secret), minuteSpent: map[string]bool{}}
}

// apolloClient sends one read's requests with the key.
type apolloClient struct {
	base, key string
	http      *http.Client
	mu        sync.Mutex
	// minuteSpent are the paths whose last answer said their minute has no
	// request left: the next request waits it out.
	minuteSpent map[string]bool
}

// apolloError is the body of Apollo's refusals: the structured
// error_details, beside the legacy root fields some endpoints still send.
type apolloError struct {
	Details struct {
		Code        string `json:"code"`
		Message     string `json:"message"`
		Suggestions []struct {
			RetryAfterSeconds int `json:"retry_after_seconds"`
		} `json:"suggestions"`
		Context struct {
			Window struct {
				Value string `json:"value"`
			} `json:"window"`
		} `json:"context"`
	} `json:"error_details"`
	Message string `json:"message"`
	Error   string `json:"error"`
}

func apolloErrorOf(body []byte) apolloError {
	var e apolloError
	_ = json.Unmarshal(body, &e) // a body that isn't Apollo's error reads as none
	return e
}

// text is the refusal's words: the structured message, else the legacy one.
func (e apolloError) text() string {
	for _, s := range []string{e.Details.Message, e.Message, e.Error} {
		if s != "" {
			return s
		}
	}
	return ""
}

// do sends one request to an endpoint of apolloEndpoints, and refuses any
// other path before anything is sent: the kind never calls an endpoint
// that spends credits. A GET sends query; a POST sends body as JSON (and
// query). A rejected key is an AuthError, a deactivated workspace a
// refusal for good; a minute's rate limit and Apollo's platform limit are
// waited out, an hour's or a day's refused at once with when it lifts; a
// server error or a dropped connection (resend) is asked again. Any other
// answer comes back as it is, with its header.
func (c *apolloClient) do(ctx context.Context, method, path string, query url.Values, body any) (int, http.Header, []byte, error) {
	endpoint, ok := apolloEndpoints[path]
	if !ok || endpoint.method != method {
		return 0, nil, nil, fmt.Errorf("apollo: %s %s is not an endpoint Helix may call", method, path)
	}
	target := c.base + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var payload []byte
	if method == http.MethodPost {
		if body == nil {
			body = map[string]any{}
		}
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return 0, nil, nil, err
		}
	}
	for attempt := 0; ; attempt++ {
		c.mu.Lock()
		wait := c.minuteSpent[path]
		c.minuteSpent[path] = false
		c.mu.Unlock()
		if wait {
			if err := apolloSleep(ctx, apolloMinuteWait); err != nil {
				return 0, nil, nil, err
			}
		}
		req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(payload))
		if err != nil {
			return 0, nil, nil, err
		}
		req.Header = http.Header{"X-Api-Key": {c.key}, "Accept": {"application/json"}, "User-Agent": {"Helix Foundry"},
			"Cache-Control": {"no-cache"}}
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/json")
		}
		readOnly(req) // every POST here is a search
		res, err := c.http.Do(req)
		if err != nil {
			if err = resend(ctx, req, attempt, err); err == nil {
				continue
			}
			// The URL holds no secret, but an error never names more than it must.
			var ue *url.Error
			if errors.As(err, &ue) {
				err = ue.Err
			}
			return 0, nil, nil, refused(err, "could not reach Apollo; try again")
		}
		out, err := io.ReadAll(io.LimitReader(res.Body, maxPageBytes))
		res.Body.Close()
		if err != nil {
			if err = resend(ctx, req, attempt, err); err == nil {
				continue
			}
			return 0, nil, nil, refused(err, "could not read Apollo's answer; try again")
		}
		status, header := res.StatusCode, res.Header
		if header.Get("X-Minute-Requests-Left") == "0" {
			c.mu.Lock()
			c.minuteSpent[path] = true
			c.mu.Unlock()
		}
		switch {
		case status == http.StatusUnauthorized:
			e := apolloErrorOf(out)
			if e.Details.Code == "AUTH.AUTHENTICATION.WORKSPACE_DEACTIVATED" {
				return 0, nil, nil, invalid("Apollo turned off API access because this Apollo workspace is no longer active; " +
					"reactivate it in Apollo, then test the connection again")
			}
			return 0, nil, nil, rejectedCredential("Apollo", fmt.Errorf("HTTP 401 %s", e.Details.Code),
				"Apollo rejected the API key; make a new one in Settings › Integrations › API Keys and enter it")
		case status == http.StatusTooManyRequests:
			e := apolloErrorOf(out)
			window := e.Details.Context.Window.Value
			legacy := strings.ToLower(e.text())
			if window == "hour" || window == "day" || strings.Contains(legacy, "per hour") || strings.Contains(legacy, "per day") {
				return 0, nil, nil, refused(rateLimitOf(header),
					"Apollo's limit of requests to %s, shared with the team's other Apollo apps, is spent for now; Helix will try again when it resets",
					endpoint.scope)
			}
			pause := asked(header.Get("Retry-After"))
			if e.Details.Code == "USAGE.RATE_LIMIT.PLATFORM_RATE_LIMIT" {
				pause = apolloMinuteWait
				for _, s := range e.Details.Suggestions {
					if s.RetryAfterSeconds > 0 {
						pause = time.Duration(s.RetryAfterSeconds) * time.Second
					}
				}
			}
			if pause == 0 {
				pause = retryBackoff(attempt, "")
			}
			if attempt >= maxRetries || longWait(ctx, strconv.Itoa(int(pause.Seconds()))) {
				return 0, nil, nil, refused(&RateLimitError{Until: time.Now().Add(pause)},
					"Apollo is limiting requests to %s; Helix will try again when it allows more", endpoint.scope)
			}
			if err := apolloSleep(ctx, pause); err != nil {
				return 0, nil, nil, err
			}
			continue
		case status >= 500:
			if attempt >= maxRetries {
				return 0, nil, nil, refused(fmt.Errorf("HTTP %d for %s", status, path), "Apollo failed to answer; Helix will retry")
			}
			if err := apolloSleep(ctx, retryBackoff(attempt, "")); err != nil {
				return 0, nil, nil, err
			}
			continue
		}
		return status, header, out, nil
	}
}

func apolloSleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// team is the id of the Apollo team the key reads, from its profile. A key
// that may not read its profile is refused: Helix can't tell which team it
// reads, or a wrong key from an empty team.
func (c *apolloClient) team(ctx context.Context) (string, error) {
	status, _, body, err := c.do(ctx, http.MethodGet, apolloProfilePath, nil, nil)
	if err != nil {
		return "", err
	}
	if reason := apolloUnreadable(apolloProfilePath, status, body); reason != "" {
		return "", refused(fmt.Errorf("HTTP %d", status), "%s", reason)
	}
	if status != http.StatusOK {
		return "", refused(fmt.Errorf("HTTP %d: %.300s", status, body), "Apollo answered HTTP %d for the key's profile; try again", status)
	}
	var profile struct {
		TeamID string `json:"team_id"`
	}
	if err := json.Unmarshal(body, &profile); err != nil || profile.TeamID == "" {
		return "", refused(errors.New("no team_id in the profile"), "Apollo's profile of this key names no team; try again")
	}
	return profile.TeamID, nil
}

// apolloPlanRefused is why a table is unavailable on a team whose plan has no
// API access to its endpoint.
const apolloPlanRefused = "Apollo serves %s through its API only to some Apollo plans, and not to this team's"

// apolloUnreadable is why path's answer of status means the key can't read
// it; empty when it says nothing of the kind.
func apolloUnreadable(path string, status int, body []byte) string {
	if status != http.StatusForbidden {
		return ""
	}
	scope := apolloEndpoints[path].scope
	e := apolloErrorOf(body)
	switch {
	case e.Details.Code == "AUTH.AUTHORIZATION.API_ACCESS_NOT_ENABLED" || strings.Contains(e.text(), "paid plans"):
		return fmt.Sprintf(apolloPlanRefused, scope)
	case e.Details.Code == "AUTH.AUTHORIZATION.ENDPOINT_ACCESS_DENIED":
		return fmt.Sprintf("the API key may not call %s; tick it for the key in Apollo › Settings › Integrations › API Keys", scope)
	}
	return fmt.Sprintf("Apollo refused the API key access to %s (%s)", scope, cmp.Or(e.Details.Code, "HTTP 403"))
}

// apolloAnswer is one answer of a source: its records and, for a search,
// its paging and whether Apollo cut it short.
type apolloAnswer struct {
	rows    []map[string]any
	total   int
	partial bool
	limit   int
}

// decode reads an answer of source s: records under its field (or a bare
// array), each an object, and a search's pagination.
func (s apolloSource) decode(body []byte) (apolloAnswer, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var items []any
	a := apolloAnswer{total: -1}
	if s.field == "" {
		if err := dec.Decode(&items); err != nil {
			return a, fmt.Errorf("decode Apollo %s: %w", s.path, err)
		}
	} else {
		var answer map[string]any
		if err := dec.Decode(&answer); err != nil {
			return a, fmt.Errorf("decode Apollo %s: %w", s.path, err)
		}
		raw, present := answer[s.field]
		list, ok := raw.([]any)
		if !ok && (!present || raw != nil) {
			return a, fmt.Errorf("apollo %s: the answer has no %s list", s.path, s.field)
		}
		items = list
		if p, _ := answer["partial_results_only"].(bool); p {
			a.partial = true
		}
		if n, ok := apolloInt(answer["partial_results_limit"]); ok {
			a.limit = n
		}
		// Outreach emails' answer, as Apollo publishes it, may count none:
		// then pages end at a short one.
		pagination, _ := answer["pagination"].(map[string]any)
		if n, ok := apolloInt(pagination["total_entries"]); ok && n >= 0 && s.paged {
			a.total = n
		}
	}
	for _, item := range items {
		row, ok := item.(map[string]any)
		if !ok {
			return a, fmt.Errorf("apollo %s: a record that is not an object", s.path)
		}
		id, _ := row["id"].(string)
		if id == "" {
			id, _ = row["_id"].(string)
		}
		if id == "" {
			return a, fmt.Errorf("apollo %s: a record with no id", s.path)
		}
		a.rows = append(a.rows, row)
	}
	return a, nil
}

// apolloInt reads a JSON number or a string of digits (Apollo sends some
// counts as strings).
func apolloInt(v any) (int, bool) {
	switch n := v.(type) {
	case json.Number:
		i, err := strconv.Atoi(n.String())
		return i, err == nil
	case string:
		i, err := strconv.Atoi(n)
		return i, err == nil
	}
	return 0, false
}

// cap is why answer a of source s is more than Apollo shows of one search,
// or empty: a search Apollo cut short, or one counting more records than
// its display limit.
func (s apolloSource) cap(a apolloAnswer) string {
	limit := apolloSearchCap
	if a.partial && a.limit > 0 {
		limit = min(limit, a.limit)
	}
	if !a.partial && (!s.capped || a.total <= limit) {
		return ""
	}
	if a.total < 0 || a.partial {
		return fmt.Sprintf("Apollo's API shows at most %d %s in one search and this team has more, so Helix can't read them all; "+
			"bring the team's %s under %d in Apollo to sync them", limit, s.what, s.what, limit)
	}
	return fmt.Sprintf("Apollo's API shows at most %d %s in one search and this team has %d, so Helix can't read them all; "+
		"bring the team's %s under %d in Apollo to sync them", limit, s.what, a.total, s.what, limit)
}

// request is one page's request of source s: its query and body.
func (s apolloSource) request(page, perPage int, extra url.Values) (url.Values, any) {
	query := url.Values{}
	for k, v := range extra {
		query[k] = v
	}
	if !s.paged {
		return query, nil
	}
	method := apolloEndpoints[s.path].method
	if method == http.MethodGet || s.path == "/api/v1/emailer_campaigns/search" || s.path == "/api/v1/tasks/search" {
		query.Set("page", strconv.Itoa(page))
		query.Set("per_page", strconv.Itoa(perPage))
		if s.sort != "" && query.Get("sort_by_field") == "" {
			query.Set("sort_by_field", s.sort)
			query.Set("sort_ascending", "true")
		}
		return query, nil
	}
	body := map[string]any{"page": page, "per_page": perPage}
	if s.sort != "" {
		body["sort_by_field"], body["sort_ascending"] = s.sort, true
	}
	for k, v := range extra {
		body[k] = v[0]
	}
	if extra.Get("sort_ascending") != "" {
		body["sort_ascending"] = extra.Get("sort_ascending") == "true"
	}
	return url.Values{}, body
}

// page asks for one page of source s.
func (c *apolloClient) page(ctx context.Context, s apolloSource, page, perPage int, extra url.Values) (int, http.Header, apolloAnswer, error) {
	query, body := s.request(page, perPage, extra)
	status, header, out, err := c.do(ctx, apolloEndpoints[s.path].method, s.path, query, body)
	if err != nil || status != http.StatusOK {
		return status, header, apolloAnswer{}, err
	}
	a, err := s.decode(out)
	return status, header, a, err
}

// probe asks source s for its first page of limit records: what it holds,
// or why the key can't read it.
func (c *apolloClient) probe(ctx context.Context, s apolloSource, limit int) (apolloProbe, error) {
	query, body := s.request(1, limit, nil)
	status, header, out, err := c.do(ctx, apolloEndpoints[s.path].method, s.path, query, body)
	if err != nil {
		return apolloProbe{}, err
	}
	p := apolloProbe{dayLeft: -1}
	if reason := apolloUnreadable(s.path, status, out); reason != "" {
		p.reason = reason
		return p, nil
	}
	if status != http.StatusOK {
		return p, apolloStatus(s, status, out)
	}
	a, err := s.decode(out)
	if err != nil {
		return p, err
	}
	p.rows, p.total, p.reason, p.asked = a.rows, a.total, s.cap(a), 1
	if len(p.rows) > limit {
		p.rows = p.rows[:limit]
	}
	// A search that counts nothing is counted: a full read of it must fit
	// the hour, as any other's.
	if s.paged && p.total < 0 && p.reason == "" && len(a.rows) >= limit {
		n, over, last, asked, err := c.count(ctx, s, -1)
		if err != nil {
			return p, err
		}
		p.asked += asked
		if over {
			p.reason = s.cap(apolloAnswer{total: -1, partial: true})
		}
		p.total = n
		if last != nil {
			header = last
		}
	}
	w := apolloWindowOf(header)
	p.dayLeft, p.dayLimit, p.hourLimit = w.dayLeft, max(w.dayLimit, 0), max(w.hourLimit, 0)
	return p, nil
}

// apolloStatus words an answer other than 200 of source s: a 403 the key
// can't read (a table in scope that became unreadable fails), a 422 a
// search refuses (past its display limit), or another status.
func apolloStatus(s apolloSource, status int, body []byte) error {
	if reason := apolloUnreadable(s.path, status, body); reason != "" {
		return refused(fmt.Errorf("HTTP %d", status), "%s", reason)
	}
	e := apolloErrorOf(body)
	if status == http.StatusUnprocessableEntity && strings.Contains(e.text(), "over threshold") {
		return refused(fmt.Errorf("HTTP 422: %s", e.text()),
			"Apollo's API shows only part of this team's %s to one search, so Helix can't read them all; bring them under %d in Apollo to sync them",
			s.what, apolloSearchCap)
	}
	return refused(fmt.Errorf("HTTP %d: %.300s", status, body), "Apollo answered HTTP %d for its %s; try again", status, s.what)
}

// read writes every record of source s, through emit, once each: a list in
// one answer, a search page by page, from first (its first page, already
// asked) when given. A search cut short or over Apollo's display limit on
// any page fails the read. So does a full read that may have missed a
// record: its count fell while it read (a deletion moved a record past a
// page); for a search read oldest first, it showed fewer records than it
// counted at its end, or its count grew less than the records it read that
// were created after it began (a deletion beside them); for any other, it
// showed fewer than its first page counted (or count, for a search whose
// answers count none). A change read (extra) takes
// what it finds: its next read starts from a day before, and reads it
// again.
func (c *apolloClient) read(ctx context.Context, s apolloSource, extra url.Values, first *apolloFirst, emit func(map[string]any) error) error {
	seen := map[string]struct{}{}
	counted := -1
	began := time.Time{}
	fresh := 0
	// uncounted is what count found of a search whose answers count none.
	uncounted := -1
	if first != nil {
		uncounted = first.counted
	}
	for page := 1; ; page++ {
		var a apolloAnswer
		if page == 1 && first != nil {
			a, began = first.answer, first.at
		} else {
			status, header, got, err := c.page(ctx, s, page, apolloPage, extra)
			if err != nil {
				return err
			}
			if status != http.StatusOK {
				return apolloStatus(s, status, nil)
			}
			a = got
			if page == 1 {
				if at, err := http.ParseTime(header.Get("Date")); err == nil {
					began = at
				}
			}
		}
		if why := s.cap(a); why != "" {
			return refused(fmt.Errorf("%d %s, partial %v", a.total, s.what, a.partial), "%s", why)
		}
		if counted < 0 {
			counted = a.total
		}
		full := extra == nil && a.total >= 0
		if full && a.total < counted {
			return refused(fmt.Errorf("%d %s, then %d", counted, s.what, a.total),
				"Apollo's %s changed while Helix read them; Helix will read them again", s.what)
		}
		for _, row := range a.rows {
			id, _ := row["id"].(string)
			if id == "" {
				id, _ = row["_id"].(string)
			}
			if _, done := seen[id]; done {
				continue
			}
			seen[id] = struct{}{}
			if apolloCreatedAfter(row, began) {
				fresh++
			}
			if err := emit(row); err != nil {
				return err
			}
		}
		if !s.paged {
			return nil
		}
		if len(a.rows) < apolloPage || a.total >= 0 && page*apolloPage >= a.total {
			if !full {
				if extra == nil && len(seen) < uncounted {
					return refused(fmt.Errorf("%d read of %d %s", len(seen), uncounted, s.what),
						"Apollo's %s changed while Helix read them; Helix will read them again", s.what)
				}
				return nil
			}
			short := len(seen) < counted
			if s.sort != "" {
				short = len(seen) < a.total || a.total-counted < fresh
			}
			if short {
				return refused(fmt.Errorf("%d read of %d %s, then %d, %d created since", len(seen), counted, s.what, a.total, fresh),
					"Apollo's %s changed while Helix read them; Helix will read them again", s.what)
			}
			return nil
		}
		if page*apolloPage >= apolloSearchCap {
			return refused(fmt.Errorf("past page %d", page), "Apollo's API shows at most %d %s in one search, so Helix can't read them all",
				apolloSearchCap, s.what)
		}
	}
}

// apolloCreatedSkew is how much later than a read's first answer a record
// must be created to count as created after the read began, so a clock
// of Apollo's a little ahead of another never makes a record counted at
// the start look new.
const apolloCreatedSkew = time.Minute

// apolloCreatedAfter says row was created after began (with
// apolloCreatedSkew to spare); false when either time is unknown.
func apolloCreatedAfter(row map[string]any, began time.Time) bool {
	if began.IsZero() {
		return false
	}
	created, ok := row["created_at"].(string)
	if !ok {
		return false
	}
	at, err := time.Parse(time.RFC3339Nano, created)
	return err == nil && at.After(began.Add(apolloCreatedSkew))
}
