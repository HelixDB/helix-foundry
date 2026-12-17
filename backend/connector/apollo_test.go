package connector

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
)

// apolloTestKey has no vendor's key shape and is built at runtime, so no
// fixture reads as a credential.
var apolloTestKey = strings.Repeat("Zq7", 8)

// apolloPublished is testdata/apollo/schemas.json: each endpoint the kind
// reads, its method, where Apollo publishes it, and its 200 answer's schema.
type apolloPublished struct {
	Source   string               `json:"source"`
	Method   string               `json:"method"`
	Server   []string             `json:"server"`
	Schema   *jsonschema.Schema   `json:"schema"`
	resolved *jsonschema.Resolved `json:"-"`
}

var apolloSchemas = sync.OnceValues(func() (map[string]*apolloPublished, error) {
	raw, err := os.ReadFile("testdata/apollo/schemas.json")
	if err != nil {
		return nil, err
	}
	var file struct {
		Endpoints map[string]*apolloPublished `json:"endpoints"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, err
	}
	for path, e := range file.Endpoints {
		if e.resolved, err = e.Schema.Resolve(nil); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	return file.Endpoints, nil
})

func apolloSchemasOf(t *testing.T) map[string]*apolloPublished {
	t.Helper()
	s, err := apolloSchemas()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// apolloListField is where each endpoint's answer lists its records, as
// Apollo's reference shows it; empty for a bare array.
var apolloListField = map[string]string{
	"/api/v1/contacts/search": "contacts", "/api/v1/accounts/search": "accounts",
	"/api/v1/opportunities/search": "opportunities", "/api/v1/opportunity_stages": "opportunity_stages",
	"/api/v1/contact_stages": "contact_stages", "/api/v1/account_stages": "account_stages", "/api/v1/labels": "",
	"/api/v1/users/search": "users", "/api/v1/emailer_campaigns/search": "emailer_campaigns",
	"/api/v1/emailer_messages/search": "emailer_messages", "/api/v1/tasks/search": "tasks",
	"/api/v1/typed_custom_fields": "typed_custom_fields",
}

// apolloRefusal is one answer the fake gives instead of the record's.
type apolloRefusal struct {
	status int
	header map[string]string
	body   string
}

type apolloCall struct {
	method, path string
	query        url.Values
	body         map[string]any
	at           time.Time
}

// apolloFake is an Apollo team a test reads and edits: each endpoint's
// records, as its published schema has them, and how it misbehaves. Every
// 200 it sends is checked against that schema, and a request to any path
// the kind may not call fails the test.
type apolloFake struct {
	t       *testing.T
	mu      sync.Mutex
	team    string
	records map[string][]map[string]any
	// status answers a path so instead, every time; next answers the next
	// requests so, whatever their path.
	status map[string]apolloRefusal
	next   []apolloRefusal
	// header is added to every 200.
	header map[string]string
	// total and partial override a search's count and partial_results_only.
	total   map[string]int
	partial map[string]bool
	// before runs before a page is answered, under the lock: a test edits
	// the team mid-read there.
	before func(path string, page int)
	calls  []apolloCall
}

func newApolloFake(t *testing.T) (*apolloFake, *apolloKind) {
	f := &apolloFake{t: t, team: "team-1", records: map[string][]map[string]any{}, status: map[string]apolloRefusal{},
		header: map[string]string{}, total: map[string]int{}, partial: map[string]bool{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, &apolloKind{base: srv.URL, http: srv.Client()}
}

func (f *apolloFake) put(path string, rows ...map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.records[path] = append(f.records[path], rows...)
}

func (f *apolloFake) remove(path, id string) {
	f.records[path] = slices.DeleteFunc(f.records[path], func(r map[string]any) bool { return r["id"] == id })
}

func (f *apolloFake) callsTo(path string) []apolloCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []apolloCall
	for _, c := range f.calls {
		if c.path == path {
			out = append(out, c)
		}
	}
	return out
}

func apolloWriteJSON(w http.ResponseWriter, status int, header map[string]string, body string) {
	for k, v := range header {
		w.Header().Set(k, v)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

func (f *apolloFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	published, ok := apolloSchemasOf(f.t)[r.URL.Path]
	if !ok || published.Method != r.Method {
		f.t.Errorf("the kind called %s %s, which it may not", r.Method, r.URL.Path)
		http.NotFound(w, r)
		return
	}
	body := map[string]any{}
	if r.Method == http.MethodPost {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			f.t.Errorf("POST %s sent no JSON body: %v", r.URL.Path, err)
		}
	}
	f.calls = append(f.calls, apolloCall{r.Method, r.URL.Path, r.URL.Query(), body, time.Now()})
	if r.Header.Get("X-Api-Key") != apolloTestKey {
		apolloWriteJSON(w, http.StatusUnauthorized, nil,
			`{"error_details":{"code":"AUTH.AUTHENTICATION.API_KEY_INVALID","message":"Invalid API key"}}`)
		return
	}
	if len(f.next) > 0 {
		a := f.next[0]
		f.next = f.next[1:]
		apolloWriteJSON(w, a.status, a.header, a.body)
		return
	}
	if a, ok := f.status[r.URL.Path]; ok {
		apolloWriteJSON(w, a.status, a.header, a.body)
		return
	}
	answer := f.answer(r, body)
	raw, err := json.Marshal(answer)
	if err != nil {
		f.t.Fatal(err)
	}
	var decoded any
	_ = json.Unmarshal(raw, &decoded)
	if err := published.resolved.Validate(decoded); err != nil {
		f.t.Errorf("the fake's answer to %s breaks Apollo's published schema (%s): %v", r.URL.Path, published.Source, err)
	}
	apolloWriteJSON(w, http.StatusOK, f.header, string(raw))
}

// param is a paging or sorting parameter, from the body or the query.
func apolloParam(r *http.Request, body map[string]any, name string) string {
	if v, ok := body[name]; ok {
		return fmt.Sprint(v)
	}
	return r.URL.Query().Get(name)
}

var apolloSortFields = map[string]string{"contact_created_at": "created_at", "account_created_at": "created_at",
	"opportunity_created_at": "created_at", "contact_updated_at": "updated_at"}

func (f *apolloFake) answer(r *http.Request, body map[string]any) any {
	path := r.URL.Path
	if path == apolloProfilePath {
		return map[string]any{"id": "user-1", "team_id": f.team, "email": "ada@example.com", "first_name": "Ada", "last_name": "Lovelace"}
	}
	rows := slices.Clone(f.records[path])
	if day := r.URL.Query().Get("opportunity_updated_at[min]"); day != "" {
		rows = slices.DeleteFunc(rows, func(row map[string]any) bool { return fmt.Sprint(row["fake_updated"]) < day })
	}
	if field := apolloSortFields[apolloParam(r, body, "sort_by_field")]; field != "" {
		ascending := apolloParam(r, body, "sort_ascending") == "true"
		slices.SortStableFunc(rows, func(a, b map[string]any) int {
			c := cmp.Compare(fmt.Sprint(a[field]), fmt.Sprint(b[field]))
			if !ascending {
				c = -c
			}
			return c
		})
	}
	total := len(rows)
	if n, ok := f.total[path]; ok {
		total = n
	}
	page, perPage := 1, len(rows)
	if p, err := strconv.Atoi(apolloParam(r, body, "page")); err == nil {
		page = p
	}
	if p, err := strconv.Atoi(apolloParam(r, body, "per_page")); err == nil {
		perPage = p
	}
	if f.before != nil {
		f.before(path, page)
		rows = slices.Clone(f.records[path])
		if field := apolloSortFields[apolloParam(r, body, "sort_by_field")]; field != "" {
			ascending := apolloParam(r, body, "sort_ascending") == "true"
			slices.SortStableFunc(rows, func(a, b map[string]any) int {
				c := cmp.Compare(fmt.Sprint(a[field]), fmt.Sprint(b[field]))
				if !ascending {
					c = -c
				}
				return c
			})
		}
		total = len(rows)
		if n, ok := f.total[path]; ok {
			total = n
		}
	}
	// Apollo pages every search by page and per_page, whether or not its
	// answer counts the records.
	paged := f.schemaHas(path, "pagination")
	if apolloParam(r, body, "per_page") != "" && perPage > 0 {
		start := min((page-1)*perPage, len(rows))
		rows = rows[start:min(start+perPage, len(rows))]
	}
	out := make([]any, 0, len(rows))
	for _, row := range rows {
		clean := map[string]any{}
		for k, v := range row {
			if !strings.HasPrefix(k, "fake_") {
				clean[k] = v
			}
		}
		out = append(out, clean)
	}
	field := apolloListField[path]
	if field == "" {
		return out
	}
	answer := map[string]any{field: out}
	if paged {
		pagination := map[string]any{"page": page, "per_page": perPage, "total_entries": total,
			"total_pages": (total + max(perPage, 1) - 1) / max(perPage, 1)}
		if path == "/api/v1/users/search" {
			// Apollo publishes users' page and per_page as strings.
			pagination["page"], pagination["per_page"] = strconv.Itoa(page), strconv.Itoa(perPage)
		}
		answer["pagination"] = pagination
	}
	if f.schemaHas(path, "partial_results_only") {
		answer["partial_results_only"] = f.partial[path]
		answer["partial_results_limit"] = 10000
	}
	return answer
}

func (f *apolloFake) schemaHas(path, property string) bool {
	_, ok := apolloSchemasOf(f.t)[path].Schema.Properties[property]
	return ok
}

// The records below carry the fields the kind keeps and a few it drops,
// each of the type Apollo's reference gives it.

func apolloContact(id, created, updated string, labels []string, statuses []map[string]any, sequences []string) map[string]any {
	return map[string]any{"id": id, "first_name": "Grace", "last_name": "Hopper " + id, "name": "Grace Hopper " + id,
		"title": "CTO", "email": id + "@example.com", "email_status": "verified", "organization_name": "Acme",
		"organization_id": "org-1", "account_id": "acc-1", "owner_id": "user-1", "creator_id": "user-1",
		"contact_stage_id": "cs-1", "source": "crm", "original_source": "crm", "label_ids": anySlice(labels),
		"contact_campaign_statuses": anySliceOf(statuses), "emailer_campaign_ids": anySlice(sequences),
		"phone_numbers": []any{}, "typed_custom_fields": map[string]any{"cf-1": "gold"},
		"organization": map[string]any{"name": "Acme"}, "account": map[string]any{"id": "acc-1"},
		"created_at": created, "updated_at": updated}
}

func apolloCampaignStatus(sequence, status, added string) map[string]any {
	return map[string]any{"id": "ccs-" + sequence + added, "emailer_campaign_id": sequence, "send_email_from_user_id": "user-1",
		"status": status, "added_at": added, "added_by_user_id": "user-1", "send_email_from_email_account_id": "ea-1",
		"current_step_position": 2}
}

func anySlice(ids []string) []any {
	out := []any{}
	for _, id := range ids {
		out = append(out, id)
	}
	return out
}

func anySliceOf(rows []map[string]any) []any {
	out := []any{}
	for _, row := range rows {
		out = append(out, row)
	}
	return out
}

func apolloAccount(id, created string, labels ...string) map[string]any {
	return map[string]any{"id": id, "name": "Acme " + id, "domain": id + ".example.com", "team_id": "team-1",
		"account_stage_id": "as-1", "owner_id": "user-1", "source": "crm", "original_source": "crm", "num_contacts": 3,
		"phone": "+1 555 0100", "sanitized_phone": "+15550100", "label_ids": anySlice(labels), "modality": "account",
		"typed_custom_fields": map[string]any{}, "created_at": created}
}

func apolloDeal(id, created, updatedDay string) map[string]any {
	return map[string]any{"id": id, "name": "Deal " + id, "account_id": "acc-1", "owner_id": "user-1", "created_by_id": "user-1",
		"opportunity_stage_id": "ds-1", "amount": 1200, "amount_in_team_currency": 1200, "is_closed": false, "is_won": false,
		"currency": map[string]any{"iso_code": "EUR", "name": "Euro", "symbol": "€"}, "exchange_rate_code": "EUR",
		"forecast_category": "pipeline", "deal_probability": 40, "forecasted_revenue": 480.0, "closed_date": "2027-01-31",
		"opportunity_contact_roles": []any{}, "typed_custom_fields": map[string]any{}, "team_id": "team-1",
		"account": map[string]any{"id": "acc-1"}, "created_at": created, "fake_updated": updatedDay}
}

func apolloUser(id string) map[string]any {
	return map[string]any{"id": id, "name": "Ada " + id, "email": id + "@example.com", "team_id": "team-1", "deleted": false,
		"referral_code": "never-stored", "password_needs_reset": false, "created_at": "2025-01-01T00:00:00Z"}
}

func apolloEmail(id string) map[string]any {
	return map[string]any{"id": id, "user_id": "user-1", "status": "completed", "contact_id": "c-1", "emailer_campaign_id": "seq-1",
		"type": "outreach_automatic_email", "subject": "Hello", "to_email": "grace@example.com", "to_name": "Grace",
		"from_email": "ada@example.com", "from_name": "Ada", "body_text": "never stored", "body_html": "<p>never stored</p>",
		"send_from_info": "never stored", "due_at": "2026-12-01T10:00:00.000+00:00", "created_at": "2026-12-01T09:00:00.000Z",
		"attachment_ids": []any{}, "bcc_emails": []any{}, "cc_emails": []any{}, "recipients": []any{}}
}

// apolloTeamFake is a team with records in every endpoint.
func apolloTeamFake(t *testing.T) (*apolloFake, *apolloKind) {
	f, k := newApolloFake(t)
	f.put("/api/v1/contacts/search",
		apolloContact("c-1", "2026-01-01T00:00:00.000Z", "2026-11-01T00:00:00.000Z", []string{"list-1", "list-2"},
			[]map[string]any{apolloCampaignStatus("seq-1", "finished", "2026-02-01T00:00:00Z"), apolloCampaignStatus("seq-1", "active", "2026-03-01T00:00:00Z")},
			[]string{"seq-1", "seq-2"}),
		apolloContact("c-2", "2026-01-02T00:00:00.000Z", "2026-11-02T00:00:00.000Z", nil, nil, nil))
	f.put("/api/v1/accounts/search", apolloAccount("acc-1", "2026-01-01T00:00:00.000Z", "list-3"))
	f.put("/api/v1/opportunities/search", apolloDeal("d-1", "2026-01-01T00:00:00.000Z", "2026-11-01"))
	f.put("/api/v1/opportunity_stages", map[string]any{"id": "ds-1", "name": "Qualify", "display_order": 1, "is_won": false,
		"is_closed": false, "probability": 10, "opportunity_pipeline_id": "pipe-1", "forecast_category_cd": "pipeline",
		"type": "open", "team_id": "team-1"})
	f.put("/api/v1/contact_stages", map[string]any{"id": "cs-1", "name": "New", "display_name": "New", "display_order": 0,
		"category": "in_progress", "team_id": "team-1"})
	f.put("/api/v1/account_stages", map[string]any{"id": "as-1", "name": "Cold", "display_name": "Cold", "display_order": 0,
		"team_id": "team-1"})
	f.put("/api/v1/labels", map[string]any{"_id": "list-1", "id": "list-1", "name": "Hot", "modality": "contacts",
		"cached_count": 1, "user_id": "user-1", "team_id": "team-1", "created_at": "2026-01-01T00:00:00Z", "updated_at": "2026-01-01T00:00:00Z"},
		map[string]any{"_id": "list-3", "name": "Targets", "modality": "accounts", "cached_count": 1, "team_id": "team-1"})
	f.put("/api/v1/users/search", apolloUser("user-1"))
	f.put("/api/v1/emailer_campaigns/search", map[string]any{"id": "seq-1", "name": "Intro", "active": true, "archived": false,
		"user_id": "user-1", "num_steps": 3, "unique_delivered": 10, "open_rate": 1, "created_at": "2026-01-01T00:00:00Z",
		"label_ids": []any{}})
	f.put("/api/v1/emailer_messages/search", apolloEmail("em-1"))
	f.put("/api/v1/tasks/search", map[string]any{"id": "task-1", "type": "call", "status": "scheduled", "priority": "high",
		"title": "Call Grace", "user_id": "user-1", "creator_id": "user-1", "adherence_status": "open", "opportunity_id": "d-1",
		"due_at": "2026-12-20T10:00:00.000+00:00", "due_date": "2026-12-20", "created_at": "2026-12-01T00:00:00.000Z"})
	f.put("/api/v1/typed_custom_fields", map[string]any{"id": "cf-1", "name": "Tier", "modality": "contact", "type": "picklist",
		"picklist_options": []any{}, "is_local": true, "mirrored": false})
	return f, k
}

func apolloTestSource() Source { return Source{Secret: apolloTestKey, Settings: json.RawMessage(`{}`)} }

func TestApolloEndpointsArePublished(t *testing.T) {
	published := apolloSchemasOf(t)
	if len(published) != len(apolloEndpoints) {
		t.Fatalf("the kind calls %d endpoints and testdata publishes %d", len(apolloEndpoints), len(published))
	}
	for path, e := range apolloEndpoints {
		p, ok := published[path]
		if !ok || p.Method != e.method || !slices.Equal(p.Server, []string{"https://api.apollo.io/api/v1"}) {
			t.Errorf("%s %s isn't an endpoint Apollo publishes so", e.method, path)
		}
	}
	for _, s := range apolloSources {
		if _, ok := apolloEndpoints[s.path]; !ok || apolloListField[s.path] != s.field {
			t.Errorf("source %s reads %q, Apollo lists its records under %q", s.path, s.field, apolloListField[s.path])
		}
	}
}

// Every column a table copies from its source's record is a field Apollo
// publishes for that record.
func TestApolloColumnsArePublished(t *testing.T) {
	published := apolloSchemasOf(t)
	derived := map[string]bool{"contact_lists": true, "account_lists": true, "sequence_contacts": true}
	for _, table := range apolloTables {
		if derived[table.name] {
			continue
		}
		s, ok := apolloSourceOf(table.name)
		if !ok {
			t.Fatalf("no source fills %s", table.name)
		}
		schema := published[s.path].Schema
		item := schema.Items
		if s.field != "" {
			item = schema.Properties[s.field].Items
		}
		for _, col := range table.columns {
			if _, ok := item.Properties[col.Name]; !ok {
				t.Errorf("%s.%s is no field of Apollo's %s record", table.name, col.Name, s.path)
			}
		}
	}
	statuses := published["/api/v1/contacts/search"].Schema.Properties["contacts"].Items.Properties["contact_campaign_statuses"].Items
	table, _ := apolloTableOf("sequence_contacts")
	for _, col := range table.columns[2:] {
		if _, ok := statuses.Properties[col.Name]; !ok {
			t.Errorf("sequence_contacts.%s is no field of Apollo's contact_campaign_statuses", col.Name)
		}
	}
	for _, s := range apolloSources {
		for _, name := range s.tables {
			if _, ok := apolloTableOf(name); !ok {
				t.Errorf("source %s fills %s, which is no table", s.path, name)
			}
		}
	}
}

// The client refuses any path the kind may not call, before anything is
// sent: credit-spending enrichment and search of Apollo's database, email
// accounts, conversations, and an allowed path with another method.
func TestApolloRefusesOtherEndpoints(t *testing.T) {
	f, k := newApolloFake(t)
	c := k.client(apolloTestSource())
	for _, call := range []struct{ method, path string }{
		{http.MethodPost, "/api/v1/people/match"},
		{http.MethodPost, "/api/v1/people/bulk_match"},
		{http.MethodPost, "/api/v1/organizations/enrich"},
		{http.MethodPost, "/api/v1/mixed_people/api_search"},
		{http.MethodPost, "/api/v1/mixed_companies/search"},
		{http.MethodGet, "/api/v1/email_accounts"},
		{http.MethodGet, "/api/v1/conversations/abc"},
		{http.MethodGet, "/api/v1/contacts/c-1"},
		{http.MethodPost, "/api/v1/contacts"},
		{http.MethodGet, "/api/v1/contacts/search"},
		{http.MethodDelete, "/api/v1/labels"},
		{http.MethodGet, "/api/v1/users/api_profile/../../people/match"},
	} {
		if _, _, _, err := c.do(context.Background(), call.method, call.path, nil, nil); err == nil ||
			!strings.Contains(err.Error(), "is not an endpoint Helix may call") {
			t.Errorf("%s %s: err = %v, want a refusal", call.method, call.path, err)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("the fake saw %d requests, want none", len(f.calls))
	}
}

func TestApolloPrepare(t *testing.T) {
	k := &apolloKind{}
	settings, err := k.Prepare(Source{Secret: " " + apolloTestKey + "\n", Settings: json.RawMessage(`{}`)})
	if err != nil || string(settings) != `{}` {
		t.Fatalf("Prepare = %s, %v", settings, err)
	}
	for _, secret := range []string{"", "short", apolloTestKey + " x", apolloTestKey + "\x00", apolloTestKey + "é", strings.Repeat("a", 201)} {
		var inv *InvalidError
		if _, err := k.Prepare(Source{Secret: secret}); !errors.As(err, &inv) {
			t.Errorf("Prepare(%q) = %v, want invalid", secret, err)
		}
	}
	if _, err := k.Prepare(Source{Secret: apolloTestKey, Settings: json.RawMessage(`{"x":1}`)}); err == nil {
		t.Fatal("Prepare took settings")
	}
	if got := k.Hint(apolloTestKey); got != "…"+apolloTestKey[len(apolloTestKey)-4:] {
		t.Fatalf("Hint = %q", got)
	}
	if k.MinInterval(Source{}) != 24*time.Hour || k.Name() != "apollo" || k.DisplayName() != "Apollo" || k.Streams(Source{}) != nil {
		t.Fatal("apollo's name, interval or streams changed")
	}
}

func TestApolloDiscover(t *testing.T) {
	f, k := apolloTeamFake(t)
	f.header["X-24-Hour-Requests-Left"] = "590"
	f.header["X-Rate-Limit-24-Hour"] = "600"
	f.header["X-Rate-Limit-Hourly"] = "200"
	d, err := k.Discover(context.Background(), apolloTestSource())
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Tables) != len(apolloTables) || len(d.Unavailable) != 0 || len(d.Warnings) != 0 {
		t.Fatalf("tables %d, unavailable %v, warnings %v", len(d.Tables), d.Unavailable, d.Warnings)
	}
	byName := map[string]Table{}
	for _, table := range d.Tables {
		byName[table.Name] = table
		if !table.Dense || len(table.Columns) == 0 {
			t.Errorf("%s: dense %v, %d columns", table.Name, table.Dense, len(table.Columns))
		}
	}
	if key := byName["sequence_contacts"].PrimaryKey; !slices.Equal(key, []string{"contact_id", "sequence_id"}) {
		t.Fatalf("sequence_contacts key = %v", key)
	}
	if fks := byName["tasks"].ForeignKeys; len(fks) != 5 {
		t.Fatalf("tasks foreign keys = %v", fks)
	}
	var contact map[string]any
	if len(byName["contacts"].Preview) != 2 || json.Unmarshal(byName["contacts"].Preview[0], &contact) != nil || contact["email"] != "c-1@example.com" {
		t.Fatalf("contacts preview = %s", byName["contacts"].Preview)
	}
	if _, kept := contact["organization"]; kept {
		t.Fatal("the preview kept the contact's embedded organization")
	}
	if n := len(byName["sequence_contacts"].Preview); n != 2 {
		t.Fatalf("sequence_contacts preview has %d rows, want seq-1 and seq-2", n)
	}
	// A test's probe asks five records of each, sorted where the search sorts.
	call := f.callsTo("/api/v1/contacts/search")[0]
	if call.body["per_page"] != 5.0 || call.body["page"] != 1.0 || call.body["sort_by_field"] != "contact_created_at" || call.body["sort_ascending"] != true {
		t.Fatalf("contacts probe body = %v", call.body)
	}
	if q := f.callsTo("/api/v1/opportunities/search")[0].query; q.Get("per_page") != "5" || q.Get("sort_by_field") != "opportunity_created_at" {
		t.Fatalf("deals probe query = %v", q)
	}

	// A sync's discovery asks one record of each and keeps no previews.
	f.calls = nil
	d, err = k.Discover(context.Background(), Source{Secret: apolloTestKey, ForSync: true})
	if err != nil || d.Tables[0].Preview != nil {
		t.Fatalf("for sync: %v, preview %v", err, d.Tables[0].Preview)
	}
	if q := f.callsTo("/api/v1/tasks/search")[0].query; q.Get("per_page") != "1" {
		t.Fatalf("tasks probe query = %v", q)
	}
}

func TestApolloDiscoverUnavailable(t *testing.T) {
	f, k := apolloTeamFake(t)
	f.status["/api/v1/tasks/search"] = apolloRefusal{status: 403,
		body: `{"error_details":{"code":"AUTH.AUTHORIZATION.ENDPOINT_ACCESS_DENIED","message":"API key does not have access to this endpoint","context":{"endpoint":{"value":"api/v1/tasks/search"}}}}`}
	f.status["/api/v1/emailer_campaigns/search"] = apolloRefusal{status: 403,
		body: `{"error_details":{"code":"AUTH.AUTHORIZATION.API_ACCESS_NOT_ENABLED","message":"API access is not enabled for your plan"}}`}
	f.status["/api/v1/emailer_messages/search"] = apolloRefusal{status: 403,
		body: `{"error":"This endpoint is only available to Apollo users on paid plans."}`}
	f.total["/api/v1/contacts/search"] = 50_001
	f.partial["/api/v1/accounts/search"] = true
	// Apollo's Free plan allows 200 requests an hour to each endpoint: a
	// read of 20,001 deals takes 201, which an hour's limit would cut short
	// at every retry.
	f.total["/api/v1/opportunities/search"] = 20_001
	f.header["X-Rate-Limit-Hourly"] = "200"
	f.header["X-24-Hour-Requests-Left"] = "40"
	f.header["X-Rate-Limit-24-Hour"] = "600"
	d, err := k.Discover(context.Background(), apolloTestSource())
	if err != nil {
		t.Fatal(err)
	}
	reasons := map[string]string{}
	for _, u := range d.Unavailable {
		reasons[u.Name] = u.Reason
	}
	// Deals take their probe, then a sync's 201 pages.
	want := map[string]string{
		"tasks":             "the API key may not call api/v1/tasks/search; tick it",
		"sequences":         "only to some Apollo plans, and not to this team's",
		"emails":            "Apollo serves api/v1/emailer_messages/search through its API only to some Apollo plans",
		"contacts":          "at most 50000 contacts in one search and this team has 50001",
		"contact_lists":     "at most 50000 contacts",
		"sequence_contacts": "at most 50000 contacts",
		"accounts":          "at most 10000 accounts",
		"account_lists":     "at most 10000 accounts",
		"deals":             "takes 202 requests to deals/api/v1/opportunities/search, more than the 200 an hour",
	}
	if len(reasons) != len(want) {
		t.Fatalf("unavailable = %v", reasons)
	}
	for name, part := range want {
		if !strings.Contains(reasons[name], part) {
			t.Errorf("%s: %q, want it to say %q", name, reasons[name], part)
		}
	}
	// The stages take one page each with 40 requests left of 600, under a tenth.
	if len(d.Warnings) == 0 || !strings.Contains(d.Warnings[0], "40 more requests") {
		t.Fatalf("warnings = %v", d.Warnings)
	}
}

func TestApolloDiscoverRefuses(t *testing.T) {
	t.Run("a key that reads nothing", func(t *testing.T) {
		f, k := apolloTeamFake(t)
		for _, s := range apolloSources {
			f.status[s.path] = apolloRefusal{status: 403, body: `{"error_details":{"code":"AUTH.AUTHORIZATION.ENDPOINT_ACCESS_DENIED"}}`}
		}
		var r *RefusedError
		if _, err := k.Discover(context.Background(), apolloTestSource()); !errors.As(err, &r) || !strings.Contains(r.Message, "may read none") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a key that may not read its profile", func(t *testing.T) {
		f, k := apolloTeamFake(t)
		f.status[apolloProfilePath] = apolloRefusal{status: 403, body: `{"error_details":{"code":"AUTH.AUTHORIZATION.ENDPOINT_ACCESS_DENIED"}}`}
		if _, err := k.Discover(context.Background(), apolloTestSource()); err == nil || !strings.Contains(err.Error(), "api/v1/users/api_profile") {
			t.Fatalf("err = %v", err)
		}
		if n := len(f.calls); n != 1 {
			t.Fatalf("%d requests after the profile was refused", n)
		}
	})
	t.Run("a rejected key", func(t *testing.T) {
		_, k := apolloTeamFake(t)
		var auth *AuthError
		_, err := k.Discover(context.Background(), Source{Secret: strings.Repeat("Xy9", 8)})
		if !errors.As(err, &auth) || !strings.Contains(err.Error(), "Apollo rejected the API key") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a deactivated workspace", func(t *testing.T) {
		f, k := apolloTeamFake(t)
		f.status[apolloProfilePath] = apolloRefusal{status: 401,
			body: `{"error_details":{"code":"AUTH.AUTHENTICATION.WORKSPACE_DEACTIVATED","message":"Workspace deactivated"}}`}
		var inv *InvalidError
		var auth *AuthError
		_, err := k.Discover(context.Background(), apolloTestSource())
		if !errors.As(err, &inv) || errors.As(err, &auth) || !strings.Contains(err.Error(), "no longer active") {
			t.Fatalf("err = %v", err)
		}
	})
}

// apolloShortWaits makes the kind's waits test-sized.
func apolloShortWaits(t *testing.T) {
	minute, backoff := apolloMinuteWait, retryBackoff
	apolloMinuteWait = 80 * time.Millisecond
	retryBackoff = func(int, string) time.Duration { return time.Millisecond }
	t.Cleanup(func() { apolloMinuteWait, retryBackoff = minute, backoff })
}

func TestApolloRateLimits(t *testing.T) {
	apolloShortWaits(t)
	ctx := context.Background()
	t.Run("a spent minute is waited out", func(t *testing.T) {
		f, k := apolloTeamFake(t)
		f.header["X-Minute-Requests-Left"] = "0"
		c := k.client(apolloTestSource())
		for range 2 {
			if _, err := c.team(ctx); err != nil {
				t.Fatal(err)
			}
		}
		calls := f.callsTo(apolloProfilePath)
		if gap := calls[1].at.Sub(calls[0].at); gap < apolloMinuteWait {
			t.Fatalf("the second request came %s after the first, want at least %s", gap, apolloMinuteWait)
		}
	})
	t.Run("a minute's and the platform's limits are retried", func(t *testing.T) {
		f, k := apolloTeamFake(t)
		f.next = []apolloRefusal{
			{status: 429, header: map[string]string{"Retry-After": "0"},
				body: `{"error_details":{"code":"USAGE.RATE_LIMIT.API_RATE_LIMIT_EXCEEDED","context":{"window":{"value":"minute"}}}}`},
			{status: 429, body: `{"error_details":{"code":"USAGE.RATE_LIMIT.PLATFORM_RATE_LIMIT"}}`},
			{status: 502, body: `{}`},
		}
		if team, err := k.client(apolloTestSource()).team(ctx); err != nil || team != "team-1" {
			t.Fatalf("team = %q, %v", team, err)
		}
		if n := len(f.callsTo(apolloProfilePath)); n != 4 {
			t.Fatalf("%d requests, want 4", n)
		}
	})
	for _, window := range []string{"hour", "day"} {
		t.Run("an "+window+"'s limit is refused at once", func(t *testing.T) {
			f, k := apolloTeamFake(t)
			f.next = []apolloRefusal{{status: 429, header: map[string]string{"Retry-After": "3600"},
				body: `{"error_details":{"code":"USAGE.RATE_LIMIT.API_RATE_LIMIT_EXCEEDED","context":{"window":{"value":"` + window + `"}}}}`}}
			_, err := k.client(apolloTestSource()).team(ctx)
			var limit *RateLimitError
			var r *RefusedError
			if !errors.As(err, &limit) || !errors.As(err, &r) || time.Until(limit.Until) < 59*time.Minute ||
				!strings.Contains(r.Message, "shared with the team's other Apollo apps") {
				t.Fatalf("err = %v", err)
			}
			if n := len(f.calls); n != 1 {
				t.Fatalf("%d requests, want 1", n)
			}
		})
	}
	t.Run("a long platform wait in a test is refused", func(t *testing.T) {
		f, k := apolloTeamFake(t)
		f.next = []apolloRefusal{{status: 429,
			body: `{"error_details":{"code":"USAGE.RATE_LIMIT.PLATFORM_RATE_LIMIT","suggestions":[{"retry_after_seconds":60}]}}`}}
		_, err := k.client(apolloTestSource()).team(Interactive(ctx))
		var limit *RateLimitError
		if !errors.As(err, &limit) || time.Until(limit.Until) < 55*time.Second || len(f.calls) != 1 {
			t.Fatalf("err = %v after %d requests", err, len(f.calls))
		}
	})
	t.Run("server errors give up after the retries", func(t *testing.T) {
		f, k := apolloTeamFake(t)
		f.status[apolloProfilePath] = apolloRefusal{status: 503, body: `{}`}
		var r *RefusedError
		if _, err := k.client(apolloTestSource()).team(ctx); !errors.As(err, &r) || len(f.calls) != maxRetries+1 {
			t.Fatalf("err = %v after %d requests", err, len(f.calls))
		}
	})
}

// apolloSyncAll reads every table in one pass and returns each table's rows.
func apolloSyncAll(t *testing.T, k *apolloKind) (map[string][]map[string]any, error) {
	t.Helper()
	tables := make([]Table, 0, len(apolloTables))
	sinks := map[string]*rowSink{}
	writers := map[string]RowWriter{}
	for _, table := range apolloTables {
		tables = append(tables, Table{Name: table.name})
		sinks[table.name] = &rowSink{}
		writers[table.name] = sinks[table.name]
	}
	_, err := k.SyncPass(context.Background(), apolloTestSource(), tables, writers, noDocuments{})
	out := map[string][]map[string]any{}
	for name, s := range sinks {
		out[name] = s.rows
	}
	return out, err
}

func TestApolloSyncPass(t *testing.T) {
	f, k := apolloTeamFake(t)
	// 230 more contacts take three pages; Apollo answers newest-created last.
	for i := range 230 {
		at := time.Date(2026, 3, 1, 0, 0, i, 0, time.UTC).Format("2006-01-02T15:04:05.000Z")
		f.put("/api/v1/contacts/search", apolloContact(fmt.Sprintf("p-%03d", i), at, at, nil, nil, nil))
	}
	rows, err := apolloSyncAll(t, k)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for name, r := range rows {
		counts[name] = len(r)
	}
	want := map[string]int{"contacts": 232, "accounts": 1, "deals": 1, "deal_stages": 1, "contact_stages": 1, "account_stages": 1,
		"lists": 2, "contact_lists": 2, "account_lists": 1, "users": 1, "sequences": 1, "sequence_contacts": 2, "emails": 1,
		"tasks": 1, "custom_fields": 1}
	for name, n := range want {
		if counts[name] != n {
			t.Errorf("%s: %d rows, want %d", name, counts[name], n)
		}
	}
	if n := len(f.callsTo("/api/v1/contacts/search")); n != 3 {
		t.Fatalf("%d contact pages, want 3", n)
	}
	for _, call := range f.callsTo("/api/v1/contacts/search") {
		if call.body["per_page"] != 100.0 || call.body["sort_by_field"] != "contact_created_at" || call.body["sort_ascending"] != true {
			t.Fatalf("contacts page body = %v", call.body)
		}
	}
	// Every row carries exactly its table's columns.
	for name, r := range rows {
		table, _ := apolloTableOf(name)
		for _, row := range r {
			if len(row) != len(table.columns) {
				t.Fatalf("%s row %v has %d columns, want %d", name, row, len(row), len(table.columns))
			}
		}
	}
	if rows["deals"][0]["currency"] != "EUR" {
		t.Fatalf("deal currency = %v", rows["deals"][0]["currency"])
	}
	if id := rows["lists"][1]["id"]; id != "list-3" {
		t.Fatalf("a list with only _id got id %v", id)
	}
	if _, kept := rows["users"][0]["referral_code"]; kept {
		t.Fatal("users kept referral_code")
	}
	if _, kept := rows["emails"][0]["body_text"]; kept {
		t.Fatal("emails kept a body")
	}
	seq := map[string]map[string]any{}
	for _, row := range rows["sequence_contacts"] {
		seq[row["sequence_id"].(string)] = row
	}
	if seq["seq-1"]["status"] != "active" || seq["seq-1"]["added_at"] != "2026-03-01T00:00:00Z" || seq["seq-2"]["status"] != nil ||
		seq["seq-1"]["current_step_position"] != 2.0 {
		t.Fatalf("sequence_contacts = %v", rows["sequence_contacts"])
	}
	if rows["contact_lists"][0]["contact_id"] != "c-1" || rows["contact_lists"][1]["list_id"] != "list-2" {
		t.Fatalf("contact_lists = %v", rows["contact_lists"])
	}
}

func TestApolloSyncRefusesPartialReads(t *testing.T) {
	t.Run("over the display limit mid-read", func(t *testing.T) {
		f, k := apolloTeamFake(t)
		f.before = func(path string, page int) {
			if path == "/api/v1/accounts/search" {
				f.total[path] = 50_001
			}
		}
		if _, err := apolloSyncAll(t, k); err == nil || !strings.Contains(err.Error(), "at most 50000 accounts") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("cut short", func(t *testing.T) {
		f, k := apolloTeamFake(t)
		f.partial["/api/v1/opportunities/search"] = true
		if _, err := apolloSyncAll(t, k); err == nil || !strings.Contains(err.Error(), "at most 10000 deals") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a record deleted mid-read", func(t *testing.T) {
		f, k := apolloTeamFake(t)
		for i := range 150 {
			at := time.Date(2026, 3, 1, 0, 0, i, 0, time.UTC).Format("2006-01-02T15:04:05.000Z")
			f.put("/api/v1/contacts/search", apolloContact(fmt.Sprintf("p-%03d", i), at, at, nil, nil, nil))
		}
		f.before = func(path string, page int) {
			if path == "/api/v1/contacts/search" && page == 2 {
				f.remove(path, "c-1")
			}
		}
		var r *RefusedError
		if _, err := apolloSyncAll(t, k); !errors.As(err, &r) || !strings.Contains(r.Message, "changed while Helix read them") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("past the display limit with no count", func(t *testing.T) {
		search := apolloSearchCap
		apolloSearchCap = 200
		t.Cleanup(func() { apolloSearchCap = search })
		f, k := apolloTeamFake(t)
		for i := range 250 {
			f.put("/api/v1/emailer_messages/search", apolloEmail(fmt.Sprintf("em-%03d", i)))
		}
		if _, err := apolloSyncAll(t, k); err == nil || !strings.Contains(err.Error(), "at most 200 outreach emails") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a record deleted mid-read beside one created", func(t *testing.T) {
		f, k := apolloTeamFake(t)
		for i := range 150 {
			at := time.Date(2026, 3, 1, 0, 0, i, 0, time.UTC).Format("2006-01-02T15:04:05.000Z")
			f.put("/api/v1/contacts/search", apolloContact(fmt.Sprintf("p-%03d", i), at, at, nil, nil, nil))
		}
		f.before = func(path string, page int) {
			// The count stays 152, but c-1's place goes to p-098, which
			// moves back onto the first page, already read.
			if path == "/api/v1/contacts/search" && page == 2 {
				f.remove(path, "c-1")
				f.records[path] = append(f.records[path], apolloContact("new-1", "2099-01-01T00:00:00.000Z", "2099-01-01T00:00:00.000Z", nil, nil, nil))
			}
		}
		var r *RefusedError
		if _, err := apolloSyncAll(t, k); !errors.As(err, &r) || !strings.Contains(r.Message, "contacts changed while Helix read them") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a table no source fills", func(t *testing.T) {
		_, k := apolloTeamFake(t)
		_, err := k.SyncPass(context.Background(), apolloTestSource(), []Table{{Name: "notes"}}, map[string]RowWriter{}, noDocuments{})
		var inv *InvalidError
		if !errors.As(err, &inv) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestApolloSyncOneTable(t *testing.T) {
	f, k := apolloTeamFake(t)
	sink := &rowSink{}
	if _, err := k.Sync(context.Background(), apolloTestSource(), Table{Name: "deal_stages"}, sink); err != nil || len(sink.rows) != 1 {
		t.Fatalf("rows %v, %v", sink.rows, err)
	}
	for _, c := range f.calls {
		if c.path != "/api/v1/opportunity_stages" {
			t.Fatalf("reading deal stages called %s", c.path)
		}
	}
}

// The fake's schema check catches an answer Apollo wouldn't send.
func TestApolloFakeChecksSchemas(t *testing.T) {
	published := apolloSchemasOf(t)["/api/v1/contacts/search"]
	for _, answer := range []string{
		`{"contacts":[{"id":"c-1","title":5}]}`,
		`{"contacts":[{"id":"c-1","contact_campaign_statuses":[{"id":"x"}]}]}`,
		`{"contacts":[],"pagination":{"total_entries":"many"}}`,
	} {
		var v any
		_ = json.Unmarshal([]byte(answer), &v)
		if err := published.resolved.Validate(v); err == nil {
			t.Errorf("%s passed Apollo's schema", answer)
		}
	}
}

func TestApolloDecode(t *testing.T) {
	contacts, _ := apolloSourceOf("contacts")
	lists, _ := apolloSourceOf("lists")
	for body, want := range map[string]string{
		`{"contacts":null,"pagination":{"total_entries":0}}`:           "",
		`{"contacts":[{"id":"c"}],"pagination":{"total_entries":"7"}}`: "",
		`{"pagination":{"total_entries":0}}`:                           "has no contacts list",
		`{"contacts":[{"name":"x"}]}`:                                  "a record with no id",
		`{"contacts":["c"]}`:                                           "not an object",
		`not json`:                                                     "decode Apollo",
	} {
		_, err := contacts.decode([]byte(body))
		if (want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", body, err, want)
		}
	}
	if a, err := contacts.decode([]byte(`{"contacts":[{"id":"c"}],"pagination":{"total_entries":"7"}}`)); err != nil || a.total != 7 {
		t.Fatalf("a count as a string: %+v, %v", a, err)
	}
	if a, err := lists.decode([]byte(`[{"_id":"l-1"}]`)); err != nil || len(a.rows) != 1 || a.total != -1 {
		t.Fatalf("a bare list: %+v, %v", a, err)
	}
}

// A record created mid-read comes last in an oldest-first read, and is read.
func TestApolloSyncTakesRecordsCreatedMidRead(t *testing.T) {
	f, k := apolloTeamFake(t)
	for i := range 150 {
		at := time.Date(2026, 3, 1, 0, 0, i, 0, time.UTC).Format("2006-01-02T15:04:05.000Z")
		f.put("/api/v1/contacts/search", apolloContact(fmt.Sprintf("p-%03d", i), at, at, nil, nil, nil))
	}
	f.before = func(path string, page int) {
		if path == "/api/v1/contacts/search" && page == 2 {
			f.records[path] = append(f.records[path], apolloContact("new-1", "2099-01-01T00:00:00.000Z", "2099-01-01T00:00:00.000Z", nil, nil, nil))
		}
	}
	rows, err := apolloSyncAll(t, k)
	if err != nil || len(rows["contacts"]) != 153 || rows["contacts"][152]["id"] != "new-1" {
		t.Fatalf("%d contacts, %v", len(rows["contacts"]), err)
	}
}

// Tasks are paged in the search's own order: one created ahead of the read
// repeats a task already read, and the read still takes every task it
// counted at its start; one deleted fails it.
func TestApolloSyncUnsortedSources(t *testing.T) {
	task := func(id string) map[string]any {
		return map[string]any{"id": id, "type": "call", "status": "scheduled", "user_id": "user-1",
			"due_at": "2026-12-20T10:00:00.000+00:00", "created_at": "2026-12-01T00:00:00.000Z"}
	}
	setup := func(t *testing.T) (*apolloFake, *apolloKind) {
		f, k := apolloTeamFake(t)
		f.records["/api/v1/tasks/search"] = nil
		for i := range 150 {
			f.put("/api/v1/tasks/search", task(fmt.Sprintf("t-%03d", i)))
		}
		return f, k
	}
	t.Run("one created ahead of the read", func(t *testing.T) {
		f, k := setup(t)
		f.before = func(path string, page int) {
			if path == "/api/v1/tasks/search" && page == 2 {
				f.records[path] = append([]map[string]any{task("t-new")}, f.records[path]...)
			}
		}
		rows, err := apolloSyncAll(t, k)
		if err != nil || len(rows["tasks"]) != 150 {
			t.Fatalf("%d tasks, %v", len(rows["tasks"]), err)
		}
		if call := f.callsTo("/api/v1/tasks/search")[0]; call.body["sort_by_field"] != nil {
			t.Fatalf("tasks sorted by %v", call.body["sort_by_field"])
		}
	})
	t.Run("one deleted", func(t *testing.T) {
		f, k := setup(t)
		f.before = func(path string, page int) {
			if path == "/api/v1/tasks/search" && page == 2 {
				f.remove(path, "t-000")
			}
		}
		var r *RefusedError
		if _, err := apolloSyncAll(t, k); !errors.As(err, &r) || !strings.Contains(r.Message, "tasks changed while Helix read them") {
			t.Fatalf("err = %v", err)
		}
	})
}

// A sync reads no source past its first page while one's requests left
// this hour or today, shared with the team's other apps, won't cover it.
func TestApolloSyncWaitsForWindows(t *testing.T) {
	for _, c := range []struct {
		header, word string
		wait         time.Duration
	}{{"X-Hourly-Requests-Left", "this hour", time.Hour}, {"X-24-Hour-Requests-Left", "today", 24 * time.Hour}} {
		t.Run(c.word, func(t *testing.T) {
			f, k := apolloTeamFake(t)
			for i := range 230 {
				at := time.Date(2026, 3, 1, 0, 0, i, 0, time.UTC).Format("2006-01-02T15:04:05.000Z")
				f.put("/api/v1/contacts/search", apolloContact(fmt.Sprintf("p-%03d", i), at, at, nil, nil, nil))
			}
			// Three pages of contacts: two more than the first.
			f.header[c.header] = "1"
			rows, err := apolloSyncAll(t, k)
			var limit *RateLimitError
			var r *RefusedError
			if !errors.As(err, &limit) || !errors.As(err, &r) || time.Until(limit.Until) < c.wait-time.Minute ||
				!strings.Contains(r.Message, "1 more requests to api/v1/contacts/search "+c.word) || len(rows["contacts"]) != 0 {
				t.Fatalf("err = %v, %d contacts", err, len(rows["contacts"]))
			}
			if n := len(f.callsTo("/api/v1/contacts/search")); n != 1 {
				t.Fatalf("%d contact pages asked", n)
			}
			// Two left covers it.
			f.calls = nil
			f.header[c.header] = "2"
			if rows, err := apolloSyncAll(t, k); err != nil || len(rows["contacts"]) != 232 {
				t.Fatalf("%v, %d contacts", err, len(rows["contacts"]))
			}
		})
	}
}

// Outreach emails' search counts nothing: count finds its last page.
func TestApolloCountsWhatASearchDoesntCount(t *testing.T) {
	search := apolloSearchCap
	apolloSearchCap = 1000
	t.Cleanup(func() { apolloSearchCap = search })
	emails, _ := apolloSourceOf("emails")
	for _, c := range []struct {
		n    int
		over bool
	}{{0, false}, {1, false}, {99, false}, {100, false}, {101, false}, {250, false}, {500, false}, {999, false}, {1000, true}, {1050, true}} {
		f, k := newApolloFake(t)
		for i := range c.n {
			f.put("/api/v1/emailer_messages/search", apolloEmail(fmt.Sprintf("em-%04d", i)))
		}
		n, over, _, asked, err := k.client(apolloTestSource()).count(context.Background(), emails, -1)
		switch {
		case err != nil:
			t.Fatalf("%d: %v", c.n, err)
		case over != c.over || !over && n != c.n:
			t.Errorf("%d emails: counted %d, over %v", c.n, n, over)
		case asked != len(f.calls) || asked > 2+4:
			// The first page, the last, then at most log2(10) halvings.
			t.Errorf("%d emails: %d requests, %d said", c.n, len(f.calls), asked)
		}
	}
	// A sync reads every page of what it counted.
	f, k := apolloTeamFake(t)
	f.records["/api/v1/emailer_messages/search"] = nil
	for i := range 250 {
		f.put("/api/v1/emailer_messages/search", apolloEmail(fmt.Sprintf("em-%04d", i)))
	}
	rows, err := apolloSyncAll(t, k)
	if err != nil || len(rows["emails"]) != 250 {
		t.Fatalf("%d emails, %v", len(rows["emails"]), err)
	}
	// One deleted mid-read moves one past the page read: the read fails.
	f.before = func(path string, page int) {
		if path == "/api/v1/emailer_messages/search" && page == 2 {
			f.remove(path, "em-0000")
		}
	}
	var r *RefusedError
	if _, err := apolloSyncAll(t, k); !errors.As(err, &r) || !strings.Contains(r.Message, "outreach emails changed while Helix read them") {
		t.Fatalf("err = %v", err)
	}
	f.before = nil
	// A discovery counts them too: their read must fit the hour.
	f.header["X-Rate-Limit-Hourly"] = "6"
	d, err := k.Discover(context.Background(), Source{Secret: apolloTestKey, ForSync: true})
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(d.Unavailable, func(u Unavailable) bool { return u.Name == "emails" }); i < 0 ||
		!strings.Contains(d.Unavailable[i].Reason, "a full read of this team's outreach emails takes") {
		t.Fatalf("unavailable = %v", d.Unavailable)
	}
}
