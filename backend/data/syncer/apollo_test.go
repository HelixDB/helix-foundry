package syncer

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// apolloTeam is an Apollo team a test edits between syncs: each endpoint's
// records as Apollo answers them. Every endpoint but the contacts, accounts
// and deals searches and the team's profile answers empty.
type apolloTeam struct {
	mu      sync.Mutex
	records map[string][]map[string]any
	total   map[string]int
	asked   []string
}

func (a *apolloTeam) put(path string, row map[string]any) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.records[path] = slices.DeleteFunc(a.records[path], func(r map[string]any) bool { return r["id"] == row["id"] })
	a.records[path] = append(a.records[path], row)
}

func (a *apolloTeam) remove(path, id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.records[path] = slices.DeleteFunc(a.records[path], func(r map[string]any) bool { return r["id"] == id })
}

var apolloLists = map[string]string{
	"/api/v1/contacts/search": "contacts", "/api/v1/accounts/search": "accounts", "/api/v1/opportunities/search": "opportunities",
	"/api/v1/opportunity_stages": "opportunity_stages", "/api/v1/contact_stages": "contact_stages",
	"/api/v1/account_stages": "account_stages", "/api/v1/users/search": "users",
	"/api/v1/emailer_campaigns/search": "emailer_campaigns", "/api/v1/emailer_messages/search": "emailer_messages",
	"/api/v1/tasks/search": "tasks", "/api/v1/typed_custom_fields": "typed_custom_fields",
}

func (a *apolloTeam) serve(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.asked = append(a.asked, r.URL.Path)
		answer := func(v any) {
			out, _ := json.Marshal(v)
			_, _ = w.Write(out)
		}
		if r.Header.Get("X-Api-Key") != "sk_test_abc" {
			t.Errorf("%s: X-Api-Key = %q", r.URL.Path, r.Header.Get("X-Api-Key"))
		}
		params := map[string]any{}
		if r.Method == http.MethodPost {
			_ = json.NewDecoder(r.Body).Decode(&params)
		}
		param := func(name string) string {
			if v, ok := params[name]; ok {
				return fmt.Sprint(v)
			}
			return r.URL.Query().Get(name)
		}
		switch r.URL.Path {
		case "/api/v1/users/api_profile":
			answer(map[string]any{"id": "user-1", "team_id": "team-1"})
			return
		case "/api/v1/labels":
			answer([]any{})
			return
		}
		field, ok := apolloLists[r.URL.Path]
		if !ok {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		rows := append([]map[string]any{}, a.records[r.URL.Path]...)
		if day := r.URL.Query().Get("opportunity_updated_at[min]"); day != "" {
			rows = slices.DeleteFunc(rows, func(row map[string]any) bool { return fmt.Sprint(row["updated"]) < day })
		}
		sortBy := map[string]string{"contact_created_at": "created_at", "account_created_at": "created_at",
			"opportunity_created_at": "created_at", "contact_updated_at": "updated_at"}[param("sort_by_field")]
		if sortBy != "" {
			slices.SortStableFunc(rows, func(x, y map[string]any) int {
				c := cmp.Compare(fmt.Sprint(x[sortBy]), fmt.Sprint(y[sortBy]))
				if param("sort_ascending") != "true" {
					c = -c
				}
				return c
			})
		}
		total := len(rows)
		if n, ok := a.total[r.URL.Path]; ok {
			total = n
		}
		page, _ := strconv.Atoi(param("page"))
		perPage, _ := strconv.Atoi(param("per_page"))
		if perPage > 0 {
			start := min((max(page, 1)-1)*perPage, len(rows))
			rows = rows[start:min(start+perPage, len(rows))]
		}
		answer(map[string]any{field: rows, "pagination": map[string]any{"page": page, "per_page": perPage, "total_entries": total},
			"partial_results_only": false})
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func apolloFixture(t *testing.T, code string, team *apolloTeam) fixture {
	t.Helper()
	f := newFixture(t, "http://unused", "apollo", `{}`, plan{code: code})
	endpoints := connector.DefaultEndpoints()
	endpoints.Apollo = team.serve(t)
	f.syncer.Catalog = connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})
	return f
}

func apolloTestContact(id, updated string, lists ...string) map[string]any {
	labels := []any{}
	for _, l := range lists {
		labels = append(labels, l)
	}
	return map[string]any{"id": id, "name": "Grace " + id, "email": id + "@example.com", "label_ids": labels,
		"contact_campaign_statuses": []any{}, "emailer_campaign_ids": []any{}, "created_at": "2026-01-01T00:00:00.000Z",
		"updated_at": updated}
}

// TestApolloSyncs runs Apollo through the syncer on each plan. Free reads
// every table in full once a day. Pro reads in full first, then follows
// contacts (with their lists) and deals: an edited contact replaces its
// lists, a new deal is added, and a contact Apollo deleted stays until the
// next full read, since Apollo lists no deletes. A table over Apollo's
// display limit fails alone.
func TestApolloSyncs(t *testing.T) {
	long := "2026-01-01T00:00:00.000Z"
	team := func() *apolloTeam {
		a := &apolloTeam{records: map[string][]map[string]any{}, total: map[string]int{}}
		a.put("/api/v1/contacts/search", apolloTestContact("c-1", long, "list-1", "list-2"))
		a.put("/api/v1/contacts/search", apolloTestContact("c-2", long))
		a.put("/api/v1/accounts/search", map[string]any{"id": "acc-1", "name": "Acme", "label_ids": []any{}, "created_at": long})
		a.put("/api/v1/opportunities/search", map[string]any{"id": "d-1", "name": "Renewal", "amount": 100,
			"currency": map[string]any{"iso_code": "USD"}, "created_at": long, "updated": "2026-01-01"})
		return a
	}
	snapshot := func(t *testing.T, f fixture, table string, columns ...string) []string {
		var out []string
		for _, line := range f.snapshotRows(t, table) {
			var row map[string]any
			if err := json.Unmarshal([]byte(line), &row); err != nil {
				t.Fatal(err)
			}
			var parts []string
			for _, c := range columns {
				parts = append(parts, fmt.Sprint(row[c]))
			}
			out = append(out, strings.Join(parts, " "))
		}
		return out
	}
	t.Run("free reads every table in full once a day", func(t *testing.T) {
		a := team()
		f := apolloFixture(t, "free", a)
		for _, id := range []string{"sync-1", "sync-2"} {
			if res := f.run(t, id); res.Mode != model.ConnectorSyncFull || res.MinEvery != 24*time.Hour {
				t.Fatalf("%s: mode = %s, min every = %s", id, res.Mode, res.MinEvery)
			}
		}
		want := []string{"account_lists", "account_stages", "accounts", "contact_lists", "contact_stages", "contacts", "custom_fields",
			"deal_stages", "deals", "emails", "lists", "sequence_contacts", "sequences", "tasks", "users"}
		if tables := slices.Sorted(maps.Keys(f.store.tables)); !slices.Equal(tables, want) {
			t.Fatalf("tables = %v", tables)
		}
		if got := snapshot(t, f, "contact_lists", "contact_id", "list_id"); !slices.Equal(got, []string{"c-1 list-1", "c-1 list-2"}) {
			t.Fatalf("contact_lists = %v", got)
		}
		if got := snapshot(t, f, "deals", "id", "currency", "amount"); !slices.Equal(got, []string{"d-1 USD 100"}) {
			t.Fatalf("deals = %v", got)
		}
	})
	t.Run("pro follows changed contacts and deals between full reads", func(t *testing.T) {
		a := team()
		f := apolloFixture(t, "pro", a)
		if res := f.run(t, "sync-1"); res.Mode != model.ConnectorSyncFull || f.store.connectors["conn-1"].ChangeCursor == nil {
			t.Fatalf("mode = %s, cursor = %v", res.Mode, f.store.connectors["conn-1"].ChangeCursor)
		}
		now := time.Now().UTC()
		a.put("/api/v1/contacts/search", apolloTestContact("c-1", now.Format("2006-01-02T15:04:05.000Z"), "list-3"))
		a.remove("/api/v1/contacts/search", "c-2")
		a.put("/api/v1/opportunities/search", map[string]any{"id": "d-2", "name": "Upsell", "amount": 50,
			"currency": map[string]any{"iso_code": "USD"}, "created_at": now.Format(time.RFC3339), "updated": now.Format(time.DateOnly)})
		a.mu.Lock()
		a.asked = nil
		a.mu.Unlock()
		res := f.run(t, "sync-2")
		if res.Mode != model.ConnectorSyncChanges || !slices.Contains(res.Changed, "contacts") || !slices.Contains(res.Changed, "deals") {
			t.Fatalf("mode = %s, changed = %v", res.Mode, res.Changed)
		}
		if got := snapshot(t, f, "contact_lists", "contact_id", "list_id"); !slices.Equal(got, []string{"c-1 list-3"}) {
			t.Fatalf("contact_lists = %v", got)
		}
		// A delete waits for the daily reconcile.
		if got := snapshot(t, f, "contacts", "id", "name"); !slices.Equal(got, []string{"c-1 Grace c-1", "c-2 Grace c-2"}) {
			t.Fatalf("contacts = %v", got)
		}
		if got := snapshot(t, f, "deals", "id"); !slices.Equal(got, []string{"d-1", "d-2"}) {
			t.Fatalf("deals = %v", got)
		}
		a.mu.Lock()
		contactReads := 0
		for _, path := range a.asked {
			if path == "/api/v1/contacts/search" {
				contactReads++
			}
		}
		a.mu.Unlock()
		// One probe by discovery and one page of changes, not a full read.
		if contactReads != 2 {
			t.Fatalf("%d contact reads, want 2", contactReads)
		}

		// The reconcile reads contacts in full, so the deleted one goes.
		old := time.Now().Add(-25 * time.Hour)
		f.store.tables["contacts"].ReconciledAt = &old
		f.run(t, "sync-3")
		if got := snapshot(t, f, "contacts", "id"); !slices.Equal(got, []string{"c-1"}) {
			t.Fatalf("contacts after the reconcile = %v", got)
		}
	})
	t.Run("a table over Apollo's display limit fails alone", func(t *testing.T) {
		a := team()
		f := apolloFixture(t, "free", a)
		f.run(t, "sync-1")
		a.mu.Lock()
		a.total["/api/v1/accounts/search"] = 50_001
		a.mu.Unlock()
		_, err := f.syncer.Run(context.Background(), newSync("sync-2"))
		fl := failure(t, err)
		if !fl.TablesFailed || fl.Permanent || !strings.Contains(fl.Message, "Apollo's API shows at most 50000 accounts") ||
			!strings.Contains(fl.Message, "accounts") || !strings.HasSuffix(fl.Message, "the other tables synced") {
			t.Fatalf("failure = %+v", fl)
		}
		if got := snapshot(t, f, "accounts", "id"); !slices.Equal(got, []string{"acc-1"}) {
			t.Fatalf("accounts = %v, want the snapshot kept", got)
		}
	})
}

// TestApolloLiveSyncs runs the real team of FOUNDRY_LIVE_APOLLO
// (connector's TestApolloLive says its JSON) through the syncer on Pro: a
// full read stores every readable table, then a change read follows
// contacts and deals. It changes nothing in the team.
func TestApolloLiveSyncs(t *testing.T) {
	raw := os.Getenv("FOUNDRY_LIVE_APOLLO")
	if raw == "" {
		t.Skip("FOUNDRY_LIVE_APOLLO is not set")
	}
	var team struct {
		Key    string         `json:"key"`
		Seeded map[string]int `json:"seeded"`
	}
	if err := json.Unmarshal([]byte(raw), &team); err != nil || team.Key == "" {
		t.Fatalf("FOUNDRY_LIVE_APOLLO: %v", err)
	}
	f := newFixture(t, "http://unused", "apollo", "{}", plan{code: "pro"})
	f.syncer.Catalog = connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	f.syncer.MaxRows, f.syncer.MaxBytes = 100_000, 256<<20
	conn := f.store.connectors["conn-1"]
	var err error
	if conn.SecretCiphertext, conn.SecretKeyID, err = f.syncer.Keys.Seal([]byte(team.Key), connector.SecretContext("conn-1")); err != nil {
		t.Fatal(err)
	}
	res := f.run(t, "sync-1")
	if res.Mode != model.ConnectorSyncFull || f.store.connectors["conn-1"].ChangeCursor == nil || res.MinEvery != 24*time.Hour {
		t.Fatalf("mode = %s, cursor = %v, min every = %s", res.Mode, f.store.connectors["conn-1"].ChangeCursor, res.MinEvery)
	}
	for table, least := range team.Seeded {
		if f.store.tables[table] == nil {
			t.Errorf("%s wasn't synced", table)
		} else if got := len(f.snapshotRows(t, table)); got < least {
			t.Errorf("%s holds %d rows, seeded %d", table, got, least)
		}
	}
	if res := f.run(t, "sync-2"); res.Mode != model.ConnectorSyncChanges {
		t.Fatalf("mode = %s", res.Mode)
	}
}
