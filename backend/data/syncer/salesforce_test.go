package syncer

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// salesforceOrg is a Salesforce org a test edits between syncs: its
// accounts by id, each with a name and a SystemModstamp, the ids getDeleted
// answers, and every SOQL query it was sent.
type salesforceOrg struct {
	mu       sync.Mutex
	accounts map[string]salesforceAccount
	deleted  []string
	queries  []string
}

type salesforceAccount struct {
	name  string
	stamp time.Time
}

var salesforceSinceRE = regexp.MustCompile(`SystemModstamp > (\S+)`)

func (o *salesforceOrg) serve(t *testing.T) string {
	t.Helper()
	stamp := func(at time.Time) string { return at.UTC().Format("2006-01-02T15:04:05.000-0700") }
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		o.mu.Lock()
		defer o.mu.Unlock()
		w.Header().Set("Sforce-Limit-Info", "api-usage=10/15000")
		if r.URL.Path == "/services/oauth2/token" {
			if err := r.ParseForm(); err != nil || r.Form.Get("client_secret") != "sk_test_abc" {
				t.Errorf("token form = %v, %v", r.Form, err)
			}
			_, _ = w.Write([]byte(`{"access_token":"00Dfake!session","token_type":"Bearer"}`))
			return
		}
		if r.Header.Get("Authorization") != "Bearer 00Dfake!session" {
			t.Errorf("%s: Authorization = %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		switch strings.TrimPrefix(r.URL.Path, "/services/data/v62.0") {
		case "/sobjects":
			_, _ = w.Write([]byte(`{"sobjects":[{"name":"Account","queryable":true,"retrieveable":true,"replicateable":true}]}`))
		case "/sobjects/Account/describe":
			_, _ = w.Write([]byte(`{"name":"Account","fields":[{"name":"Id","type":"id"},{"name":"Name","type":"string","nillable":true},` +
				`{"name":"SystemModstamp","type":"datetime"}]}`))
		case "/sobjects/Account/deleted/":
			ids := make([]string, len(o.deleted))
			for i, id := range o.deleted {
				ids[i] = fmt.Sprintf(`{"id":%q,"deletedDate":%q}`, id, stamp(time.Now()))
			}
			_, _ = fmt.Fprintf(w, `{"deletedRecords":[%s],"earliestDateAvailable":%q,"latestDateCovered":%q}`,
				strings.Join(ids, ","), stamp(time.Now().AddDate(0, 0, -15)), stamp(time.Now()))
		case "/query":
			q := r.URL.Query().Get("q")
			o.queries = append(o.queries, q)
			var since time.Time
			if m := salesforceSinceRE.FindStringSubmatch(q); m != nil {
				since, _ = time.Parse(time.RFC3339, m[1])
			}
			var records []string
			for _, id := range slices.Sorted(maps.Keys(o.accounts)) {
				a := o.accounts[id]
				if a.stamp.After(since) {
					records = append(records, fmt.Sprintf(`{"attributes":{"type":"Account"},"Id":%q,"Name":%q,"SystemModstamp":%q}`, id, a.name, stamp(a.stamp)))
				}
			}
			_, _ = fmt.Fprintf(w, `{"done":true,"totalSize":%d,"records":[%s]}`, len(records), strings.Join(records, ","))
		default:
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// took are the queries asked since the last call.
func (o *salesforceOrg) took() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	asked := o.queries
	o.queries = nil
	return asked
}

func salesforceFixture(t *testing.T, code string, org *salesforceOrg) fixture {
	t.Helper()
	f := newFixture(t, "http://unused", "salesforce", `{"my_domain":"https://acme.my.salesforce.com","consumer_key":"3MVG9key"}`, plan{code: code})
	endpoints := connector.DefaultEndpoints()
	endpoints.Salesforce = org.serve(t)
	f.syncer.Catalog = connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})
	return f
}

// TestSalesforceSyncs runs Salesforce through the syncer on each plan. Free
// reads every object in full on every sync. Pro reads in full first, then
// follows each object by SystemModstamp and getDeleted: a changed account
// is replaced, a new one joins and a deleted one leaves.
func TestSalesforceSyncs(t *testing.T) {
	long := time.Now().Add(-48 * time.Hour)
	accounts := func() map[string]salesforceAccount {
		return map[string]salesforceAccount{"001000000000000001": {"Acme", long}, "001000000000000002": {"Globex", long}}
	}
	t.Run("free reads every object in full on every sync", func(t *testing.T) {
		org := &salesforceOrg{accounts: accounts()}
		f := salesforceFixture(t, "free", org)
		for _, id := range []string{"sync-1", "sync-2"} {
			res := f.run(t, id)
			if res.Mode != model.ConnectorSyncFull || len(f.store.tables) != 1 {
				t.Fatalf("%s: mode = %s, tables = %v", id, res.Mode, f.store.tables)
			}
			if asked := org.took(); len(asked) != 1 || strings.Contains(asked[0], "SystemModstamp >") {
				t.Fatalf("%s: asked %v", id, asked)
			}
		}
		if rows := f.snapshotRows(t, "Account"); len(rows) != 2 || !strings.HasPrefix(rows[0], `{"Id":"001000000000000001","Name":"Acme",`) {
			t.Fatalf("accounts = %v", rows)
		}
	})

	t.Run("pro follows changes and deletes between full reads", func(t *testing.T) {
		org := &salesforceOrg{accounts: accounts()}
		f := salesforceFixture(t, "pro", org)
		if res := f.run(t, "sync-1"); res.Mode != model.ConnectorSyncFull {
			t.Fatalf("mode = %s", res.Mode)
		}
		org.took()
		if f.store.connectors["conn-1"].ChangeCursor == nil {
			t.Fatal("the full read stored no change cursor")
		}

		org.mu.Lock()
		org.accounts["001000000000000001"] = salesforceAccount{"Acme Corp", time.Now()}
		org.accounts["001000000000000003"] = salesforceAccount{"Initech", time.Now()}
		delete(org.accounts, "001000000000000002")
		org.deleted = []string{"001000000000000002"}
		org.mu.Unlock()
		res := f.run(t, "sync-2")
		if res.Mode != model.ConnectorSyncChanges || !slices.Contains(res.Changed, "Account") {
			t.Fatalf("mode = %s, changed = %v", res.Mode, res.Changed)
		}
		if asked := org.took(); len(asked) != 1 || !strings.Contains(asked[0], "WHERE SystemModstamp > ") {
			t.Fatalf("asked %v", asked)
		}
		rows := f.snapshotRows(t, "Account")
		var names []string
		for _, row := range rows {
			var a struct{ Id, Name string }
			if err := json.Unmarshal([]byte(row), &a); err != nil {
				t.Fatal(err)
			}
			names = append(names, a.Id+" "+a.Name)
		}
		if !slices.Equal(names, []string{"001000000000000001 Acme Corp", "001000000000000003 Initech"}) {
			t.Fatalf("accounts = %v", rows)
		}
	})
}
