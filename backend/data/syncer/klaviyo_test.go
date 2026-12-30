package syncer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/data/snapshot"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// klaviyoAccount is a Klaviyo account a test edits between syncs: its
// profiles by id, one list holding the first, one Placed Order metric with
// an event this week, the paths it refuses, and what it was asked for by
// path: reports, coupons' codes, and what it refused.
type klaviyoAccount struct {
	mu               sync.Mutex
	profiles         map[string]klaviyoProfile
	refused          map[string]bool
	reports          map[string]int
	failTemplatePage bool
	failVersionPage  bool
}

type klaviyoProfile struct {
	email            string
	created, updated time.Time
}

// klaviyoPassing says whether attributes pass every term of a Klaviyo GET
// filter, op(field,value) joined by commas, comparing times; equals
// compares text.
func klaviyoPassing(filter string, attributes map[string]any) bool {
	for _, term := range strings.Split(strings.ReplaceAll(filter, "),", ")\n"), "\n") {
		if term == "" {
			continue
		}
		op, rest, _ := strings.Cut(strings.TrimSuffix(term, ")"), "(")
		field, value, _ := strings.Cut(rest, ",")
		got := fmt.Sprint(attributes[field])
		if op == "equals" {
			if got != strings.Trim(value, `"`) {
				return false
			}
			continue
		}
		at, err := time.Parse(time.RFC3339, got)
		bound, err2 := time.Parse(time.RFC3339, value)
		if err != nil || err2 != nil || !map[string]bool{"greater-than": at.After(bound), "less-than": at.Before(bound),
			"greater-or-equal": !at.Before(bound)}[op] {
			return false
		}
	}
	return true
}

func (a *klaviyoAccount) serve(t *testing.T) string {
	t.Helper()
	recent := time.Now().UTC().Add(-48 * time.Hour).Format(time.RFC3339)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		if r.Header.Get("Authorization") != "Klaviyo-API-Key sk_test_abc" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		type resource struct {
			Type          string         `json:"type"`
			ID            string         `json:"id"`
			Attributes    map[string]any `json:"attributes"`
			Relationships map[string]any `json:"relationships,omitempty"`
		}
		var data []resource
		if a.refused[r.URL.Path] {
			a.reports[r.URL.Path]++
			w.WriteHeader(http.StatusConflict)
			return
		}
		switch r.URL.Path {
		case "/api/accounts":
			data = []resource{{"account", "ACCT1", map[string]any{"contact_information": map[string]any{"organization_name": "Acme"},
				"timezone": "UTC", "preferred_currency": "USD"}, nil}}
		case "/api/profiles":
			for _, id := range slices.Sorted(maps.Keys(a.profiles)) {
				p := a.profiles[id]
				data = append(data, resource{"profile", id, map[string]any{"email": p.email,
					"created": p.created.Format(time.RFC3339), "updated": p.updated.Format(time.RFC3339)}, nil})
			}
		case "/api/lists":
			name := "Newsletter"
			if a.failTemplatePage {
				name = "Updated newsletter"
			}
			data = []resource{{"list", "L1", map[string]any{"name": name}, nil}}
		case "/api/lists/L1/profiles":
			data = []resource{{"profile", "P1", map[string]any{"joined_group_at": "2024-01-01T00:00:00+00:00"}, nil}}
		case "/api/metrics":
			data = []resource{{"metric", "MSHOP", map[string]any{"name": "Placed Order",
				"integration": map[string]any{"name": "Shopify", "category": "ecommerce"}}, nil}}
		case "/api/events":
			data = []resource{{"event", "E1", map[string]any{"datetime": recent, "metric_id": "MSHOP", "event_properties": map[string]any{"$value": 12.5}},
				map[string]any{"metric": map[string]any{"data": map[string]string{"type": "metric", "id": "MSHOP"}},
					"profile": map[string]any{"data": map[string]string{"type": "profile", "id": "P1"}}}}}
		case "/api/templates":
			if r.URL.Query().Get("page[cursor]") == "next" {
				if a.failTemplatePage {
					w.WriteHeader(http.StatusConflict)
					return
				}
				data = []resource{{"template", "T2", map[string]any{"html": "<p>Second</p>", "text": "Second"}, nil}}
				break
			}
			if a.failTemplatePage {
				_, _ = w.Write([]byte(fmt.Sprintf(`{"data":[{"type":"template","id":"T1","attributes":{"text":"Incomplete"}}],"links":{"next":"http://%s/api/templates?page%%5Bcursor%%5D=next"}}`, r.Host)))
				return
			}
			data = []resource{{"template", "T1", map[string]any{"html": "<p>First</p>", "text": "First"}, nil}}
		case "/api/coupons":
			data = []resource{{"coupon", "SPRING", map[string]any{"external_id": "SPRING"}, nil}}
		case "/api/coupons/SPRING/coupon-codes":
			a.reports[r.URL.Path]++
			data = []resource{{"coupon-code", "ABC-SPRING", map[string]any{"unique_code": "ABC", "status": "USED"},
				map[string]any{"profile": map[string]any{"data": map[string]string{"type": "profile", "id": "P1"}}}}}
		case "/api/forms":
			data = []resource{{"form", "F1", map[string]any{"name": "Popup"}, nil}}
		case "/api/forms/F1/form-versions":
			if r.URL.Query().Get("page[cursor]") == "next" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if a.failVersionPage {
				_, _ = w.Write([]byte(fmt.Sprintf(`{"data":[{"type":"form-version","id":"V2","attributes":{}}],"links":{"next":"http://%s/api/forms/F1/form-versions?page%%5Bcursor%%5D=next"}}`, r.Host)))
				return
			}
			data = []resource{{"form-version", "V1", map[string]any{"form_type": "popup"}, nil}}
		case "/api/segments", "/api/campaigns", "/api/campaign-messages", "/api/flows", "/api/coupon-codes",
			"/api/custom-metrics", "/api/mapped-metrics", "/api/tracking-settings":
		case "/api/metric-aggregates", "/api/flow-series-reports", "/api/campaign-values-reports", "/api/segment-series-reports", "/api/flow-values-reports",
			"/api/form-series-reports":
			a.reports[r.URL.Path]++
			_, _ = w.Write([]byte(`{"data":{"attributes":{"dates":[],"date_times":[],"data":[],"results":[]}}}`))
			return
		default:
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		passing := []resource{}
		for _, res := range data {
			if klaviyoPassing(r.URL.Query().Get("filter"), res.Attributes) {
				passing = append(passing, res)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": passing, "links": map[string]any{}})
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// took are the reports asked since the last call, by path.
func (a *klaviyoAccount) took() map[string]int {
	a.mu.Lock()
	defer a.mu.Unlock()
	asked := a.reports
	a.reports = map[string]int{}
	return asked
}

func klaviyoFixture(t *testing.T, code string, account *klaviyoAccount) fixture {
	t.Helper()
	// Twenty days of history: one report a table, which the kind paces at
	// two a minute.
	history := time.Now().UTC().AddDate(0, 0, -20).Format(time.DateOnly)
	f := newFixture(t, "http://unused", "klaviyo", `{"history_start":"`+history+`","event_metric_ids":["MSHOP"],"conversion_metric_id":"MSHOP"}`,
		plan{code: code})
	endpoints := connector.DefaultEndpoints()
	endpoints.Klaviyo = account.serve(t)
	f.syncer.Catalog = connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})
	return f
}

// klaviyoTableNames are the tables a key that reads everything stores
// without chosen segments: segment_members waits for them.
var klaviyoTableNames = []string{
	"account", "campaign_audiences", "campaign_message_stats", "campaign_messages", "campaign_variations",
	"campaigns", "coupon_codes", "coupons", "custom_metrics", "events", "flow_actions", "flow_message_daily",
	"flow_message_monthly", "flow_messages", "flows", "form_daily", "form_versions", "forms", "list_members",
	"lists", "mapped_metrics", "metric_channel_daily", "metric_daily", "metric_message_monthly", "metrics",
	"profiles", "segment_daily", "segments", "templates", "tracking_settings"}

// TestKlaviyoSyncs runs Klaviyo through the syncer on each plan. Free reads
// every table in full on every sync. Pro reads every table in full first,
// then follows profiles by their updated time: a changed profile is
// replaced and a new one joins, while the metrics' days are read again and
// the Reporting API's tables, read under six hours ago, are not.
func TestKlaviyoSyncs(t *testing.T) {
	long := time.Now().UTC().Add(-30 * 24 * time.Hour).Truncate(time.Second)
	account := func() *klaviyoAccount {
		return &klaviyoAccount{profiles: map[string]klaviyoProfile{"P1": {"ada@example.com", long, long}}, reports: map[string]int{}}
	}
	t.Run("free reads every table in full on every sync", func(t *testing.T) {
		a := account()
		f := klaviyoFixture(t, "free", a)
		for _, id := range []string{"sync-1", "sync-2"} {
			res := f.run(t, id)
			if res.Mode != model.ConnectorSyncFull || !slices.Equal(slices.Sorted(maps.Keys(f.store.tables)), klaviyoTableNames) {
				t.Fatalf("%s: mode = %s, tables = %v", id, res.Mode, slices.Sorted(maps.Keys(f.store.tables)))
			}
			if took := a.took(); took["/api/metric-aggregates"] == 0 || took["/api/flow-series-reports"] == 0 {
				t.Fatalf("%s: reports = %v", id, took)
			}
		}
		if rows := f.snapshotRows(t, "events"); len(rows) != 1 || !strings.Contains(rows[0], `"value":12.5`) || !strings.Contains(rows[0], `"profile_id":"P1"`) {
			t.Fatalf("events = %v", rows)
		}
		if rows := f.snapshotRows(t, "list_members"); fmt.Sprint(rows) != `[{"joined_group_at":"2024-01-01T00:00:00+00:00","list_id":"L1","profile_id":"P1"}]` {
			t.Fatalf("list members = %v", rows)
		}
		if rows := f.snapshotRows(t, "coupon_codes"); len(rows) != 1 || !strings.Contains(rows[0], `"coupon_id":"SPRING"`) ||
			!strings.Contains(rows[0], `"profile_id":"P1"`) {
			t.Fatalf("coupon codes = %v", rows)
		}
	})

	t.Run("pro follows profiles between full reads and spares the reports", func(t *testing.T) {
		a := account()
		f := klaviyoFixture(t, "pro", a)
		if res := f.run(t, "sync-1"); res.Mode != model.ConnectorSyncFull || len(f.store.tables) != len(klaviyoTableNames) {
			t.Fatalf("mode = %s, tables = %v", res.Mode, slices.Sorted(maps.Keys(f.store.tables)))
		}
		a.took()
		if f.store.connectors["conn-1"].ChangeCursor == nil {
			t.Fatal("the full read stored no change cursor")
		}
		now := time.Now().UTC().Add(time.Second).Truncate(time.Second)
		a.mu.Lock()
		a.profiles["P1"] = klaviyoProfile{"ada.lovelace@example.com", long, now}
		a.profiles["P2"] = klaviyoProfile{"grace@example.com", now, now}
		a.mu.Unlock()
		res := f.run(t, "sync-2")
		if res.Mode != model.ConnectorSyncChanges || !slices.Contains(res.Changed, "profiles") {
			t.Fatalf("mode = %s, changed = %v", res.Mode, res.Changed)
		}
		var emails []string
		for _, row := range f.snapshotRows(t, "profiles") {
			var p struct {
				ID    string `json:"id"`
				Email string `json:"email"`
			}
			if err := json.Unmarshal([]byte(row), &p); err != nil {
				t.Fatal(err)
			}
			emails = append(emails, p.ID+" "+p.Email)
		}
		if slices.Sort(emails); !slices.Equal(emails, []string{"P1 ada.lovelace@example.com", "P2 grace@example.com"}) {
			t.Fatalf("profiles = %v", emails)
		}
		if took := a.took(); took["/api/metric-aggregates"] == 0 || took["/api/flow-series-reports"] != 0 {
			t.Fatalf("reports = %v; want the metrics' days and no Reporting API report", took)
		}
		if rows := f.snapshotRows(t, "events"); len(rows) != 1 {
			t.Fatalf("events = %v", rows)
		}
	})

	t.Run("a later form version page's 404 leaves the published versions intact", func(t *testing.T) {
		a := account()
		f := klaviyoFixture(t, "free", a)
		f.store.connectors["conn-1"].ExcludedTables = slices.DeleteFunc(append([]string{"segment_members"}, klaviyoTableNames...),
			func(name string) bool { return name == "lists" || name == "form_versions" })
		f.run(t, "sync-1")
		before := f.snapshotRows(t, "form_versions")
		if len(before) != 1 || !strings.Contains(before[0], `"id":"V1"`) {
			t.Fatalf("form versions: %v", before)
		}
		a.mu.Lock()
		a.failVersionPage = true
		a.mu.Unlock()
		_, err := f.syncer.Run(context.Background(), newSync("sync-2"))
		if fl := failure(t, err); !fl.TablesFailed || !strings.Contains(fl.Message, "table form_versions") {
			t.Fatalf("failure: %+v", fl)
		}
		if got := f.snapshotRows(t, "form_versions"); !slices.Equal(before, got) {
			t.Fatalf("form versions after partial read: %v", got)
		}
	})

	t.Run("later template page failure leaves the published template rows intact", func(t *testing.T) {
		a := account()
		f := klaviyoFixture(t, "free", a)
		f.store.connectors["conn-1"].ExcludedTables = slices.DeleteFunc(append([]string{"segment_members"}, klaviyoTableNames...),
			func(name string) bool { return name == "lists" || name == "templates" })
		f.run(t, "sync-1")
		before := f.snapshotRows(t, "templates")
		if len(before) != 1 || !strings.Contains(before[0], `"text":"First"`) {
			t.Fatalf("templates: %v", before)
		}
		a.mu.Lock()
		a.failTemplatePage = true
		a.mu.Unlock()
		_, err := f.syncer.Run(context.Background(), newSync("sync-2"))
		if fl := failure(t, err); !fl.TablesFailed || !strings.Contains(fl.Message, "table templates") {
			t.Fatalf("failure: %+v", fl)
		}
		if got := f.snapshotRows(t, "templates"); !slices.Equal(before, got) {
			t.Fatalf("templates after partial read: %v", got)
		}
		if got := f.snapshotRows(t, "lists"); len(got) != 1 || !strings.Contains(got[0], `"name":"Updated newsletter"`) {
			t.Fatalf("lists: %v", got)
		}
	})

	extras := []string{"metric_channel_daily", "metric_message_monthly", "flow_message_monthly", "coupons", "coupon_codes", "templates",
		"forms", "form_versions", "form_daily", "custom_metrics", "mapped_metrics", "tracking_settings"}
	const codes = "/api/coupons/SPRING/coupon-codes"
	reporting := []string{"/api/flow-series-reports", "/api/campaign-values-reports", "/api/segment-series-reports"}
	// before is a Pro connection that synced before Foundry read the extras.
	before := func(t *testing.T) (*klaviyoAccount, fixture) {
		a := account()
		f := klaviyoFixture(t, "pro", a)
		f.run(t, "sync-1")
		for _, name := range extras {
			delete(f.store.tables, name)
		}
		a.took()
		return a, f
	}

	t.Run("a connection that syncs already gains the new tables without reading the others again", func(t *testing.T) {
		t.Parallel()
		a, f := before(t)
		if res := f.run(t, "sync-2"); res.Mode != model.ConnectorSyncChanges || !slices.Equal(slices.Sorted(maps.Keys(f.store.tables)), klaviyoTableNames) {
			t.Fatalf("mode = %s, tables = %v", res.Mode, slices.Sorted(maps.Keys(f.store.tables)))
		}
		took := a.took()
		if slices.ContainsFunc(reporting, func(p string) bool { return took[p] != 0 }) || took[codes] != 1 {
			t.Fatalf("asked for %v", took)
		}
	})

	const refusal = "table coupon_codes can't be synced: Klaviyo returned HTTP 409 for " + codes
	t.Run("a new table Klaviyo won't give fails alone, whatever the plan, and spends no report", func(t *testing.T) {
		type step struct {
			after   time.Duration
			refused bool
			reads   int // of the codes
			stored  bool
		}
		for code, steps := range map[string][]step{
			// Free reads every table on every sync.
			"free": {{0, true, 1, false}, {time.Minute, true, 1, false}, {time.Minute, false, 1, true}},
			// Pro tries it again an hour after one refusal, and once a day after more.
			"pro": {{0, true, 1, false}, {30 * time.Minute, true, 0, false}, {31 * time.Minute, true, 1, false}, {2 * time.Hour, false, 0, false},
				{23 * time.Hour, false, 1, true}, {time.Hour, true, 0, true}},
		} {
			t.Run(code, func(t *testing.T) {
				t.Parallel()
				a, f := account(), fixture{}
				if code == "pro" {
					a, f = before(t)
				} else {
					f = klaviyoFixture(t, code, a)
				}
				at := time.Now()
				f.syncer.Now = func() time.Time { return at }
				for i, step := range steps {
					at = at.Add(step.after)
					a.mu.Lock()
					a.refused = map[string]bool{codes: step.refused}
					a.mu.Unlock()
					a.took()
					_, err := f.syncer.Run(context.Background(), newSync(fmt.Sprint("sync-", i+2)))
					if step.refused && step.reads > 0 {
						if fl := failure(t, err); !fl.TablesFailed || fl.Permanent || fl.Message != refusal+"; the other tables synced" {
							t.Fatalf("step %d: %+v", i, fl)
						}
					} else if err != nil {
						t.Fatalf("step %d: %v", i, err)
					}
					want := len(klaviyoTableNames)
					if !step.stored {
						want--
					}
					if len(f.store.tables) != want {
						t.Fatalf("step %d: tables %v", i, slices.Sorted(maps.Keys(f.store.tables)))
					}
					took := a.took()
					if took[codes] != step.reads {
						t.Fatalf("step %d: %d reads of the codes, want %d", i, took[codes], step.reads)
					}
					// The reports' own six hours have passed by the fifth.
					for _, path := range reporting {
						if code == "free" && took[path] > 1 || code == "pro" && i < 4 && took[path] > 0 {
							t.Fatalf("step %d asked for %v", i, took)
						}
					}
				}
			})
		}
	})

	t.Run("a new table over its share is read up to it once an interval, though it stored nothing", func(t *testing.T) {
		t.Parallel()
		_, f := before(t)
		kind := &overShare{spacedPass: klaviyoOf(t, f), over: []string{"metric_message_monthly", "coupon_codes"}}
		f.syncer.Catalog = connector.NewCatalogOf(kind)
		at := time.Now()
		f.syncer.Now = func() time.Time { return at }
		for i, step := range []struct {
			after time.Duration
			mode  model.ConnectorSyncMode
			tried []string
		}{
			{0, "", kind.over},
			{time.Hour, "", nil},
			{2 * time.Hour, "", nil},
			{4 * time.Hour, "", []string{"metric_message_monthly"}},
			// Settings that changed may have changed what they hold.
			{time.Minute, model.ConnectorSyncFull, kind.over},
			{time.Hour, "", nil},
		} {
			at, kind.tried = at.Add(step.after), nil
			sync := newSync(fmt.Sprint("sync-", i+2))
			sync.Mode = step.mode
			_, err := f.syncer.Run(context.Background(), sync)
			if len(step.tried) > 0 {
				if fl := failure(t, err); !fl.TablesFailed || fl.Permanent {
					t.Fatalf("step %d: %+v", i, fl)
				}
			} else if err != nil {
				t.Fatalf("step %d: %v", i, err)
			}
			if !slices.Equal(kind.tried, step.tried) || len(f.store.tables) != len(klaviyoTableNames)-2 {
				t.Fatalf("step %d tried %v, want %v; tables %v", i, kind.tried, step.tried, slices.Sorted(maps.Keys(f.store.tables)))
			}
		}
		at, kind.over = at.Add(25*time.Hour), nil
		if f.run(t, "sync-9"); len(f.store.tables) != len(klaviyoTableNames) {
			t.Fatalf("tables %v", slices.Sorted(maps.Keys(f.store.tables)))
		}
		if tries := connector.FullReadTries(f.store.connectors["conn-1"].ChangeCursor); len(tries) != 0 {
			t.Fatalf("the cursor still keeps %v", tries)
		}
	})

	t.Run("a connection of the new tables alone", func(t *testing.T) {
		// only is a Pro connection that leaves out every table but names.
		only := func(t *testing.T, names ...string) (*klaviyoAccount, fixture) {
			a := account()
			f := klaviyoFixture(t, "pro", a)
			f.store.connectors["conn-1"].ExcludedTables = slices.DeleteFunc(append([]string{"segment_members"}, klaviyoTableNames...),
				func(name string) bool { return slices.Contains(names, name) })
			return a, f
		}
		t.Run("waits after a refusal that may pass, and is paused by a limit", func(t *testing.T) {
			t.Parallel()
			a, f := only(t, "coupon_codes")
			at := time.Now()
			f.syncer.Now = func() time.Time { return at }
			a.refused = map[string]bool{codes: true}
			_, err := f.syncer.Run(context.Background(), newSync("sync-1"))
			// TablesFailed: the worker doesn't retry, and the try is stored.
			if fl := failure(t, err); fl.Permanent || !fl.TablesFailed || fl.Message != refusal {
				t.Fatalf("%+v", fl)
			}
			if tries := connector.FullReadTries(f.store.connectors["conn-1"].ChangeCursor); !tries["coupon_codes"].Soon {
				t.Fatalf("tries %v", tries)
			}
			at = at.Add(time.Hour)
			f.syncer.Catalog = connector.NewCatalogOf(&overShare{spacedPass: klaviyoOf(t, f), over: []string{"coupon_codes"}})
			a.refused = nil
			if _, err = f.syncer.Run(context.Background(), newSync("sync-2")); !failure(t, err).Permanent {
				t.Fatalf("%v", err)
			}
		})
		t.Run("is read once an interval after it worked", func(t *testing.T) {
			t.Parallel()
			a, f := only(t, "coupon_codes")
			at := time.Now()
			f.syncer.Now = func() time.Time { return at }
			f.run(t, "sync-1")
			a.took()
			at = at.Add(time.Hour)
			if f.run(t, "sync-2"); a.took()[codes] != 0 || len(f.store.tables) != 1 {
				t.Fatalf("tables %v", slices.Sorted(maps.Keys(f.store.tables)))
			}
			at = at.Add(24 * time.Hour)
			if f.run(t, "sync-3"); a.took()[codes] != 1 {
				t.Fatal("not read once due")
			}
		})
		t.Run("spares the one that failed", func(t *testing.T) {
			t.Parallel()
			a, f := only(t, "coupons", "coupon_codes")
			a.refused = map[string]bool{codes: true}
			if _, err := f.syncer.Run(context.Background(), newSync("sync-1")); !failure(t, err).TablesFailed {
				t.Fatalf("%v", err)
			}
			a.took()
			// Its cursor holds that failure alone, which is no place to read changes from.
			if res := f.run(t, "sync-2"); res.Mode != model.ConnectorSyncFull || a.took()[codes] != 0 || len(f.store.tables) != 1 {
				t.Fatalf("mode = %s, tables %v", res.Mode, slices.Sorted(maps.Keys(f.store.tables)))
			}
			a.refused = nil
			sync := newSync("sync-3")
			sync.Mode = model.ConnectorSyncFull
			if _, err := f.syncer.Run(context.Background(), sync); err != nil || len(f.store.tables) != 2 || f.store.connectors["conn-1"].ChangeCursor != nil {
				t.Fatalf("%v, tables %v, cursor %s", err, slices.Sorted(maps.Keys(f.store.tables)), f.store.connectors["conn-1"].ChangeCursor)
			}
		})
	})

	t.Run("a coupon listing that gives no answer fails no sync that wouldn't read it", func(t *testing.T) {
		t.Parallel()
		a, f := before(t)
		at := time.Now()
		f.syncer.Now = func() time.Time { return at }
		refuse := func(refused bool) {
			a.mu.Lock()
			defer a.mu.Unlock()
			a.refused = map[string]bool{"/api/coupons": refused}
		}
		refuse(true)
		if f.run(t, "sync-2"); len(f.store.tables) != len(klaviyoTableNames)-2 {
			t.Fatalf("tables %v", slices.Sorted(maps.Keys(f.store.tables)))
		}
		refuse(false)
		f.run(t, "sync-3")
		refuse(true)
		at = at.Add(time.Hour)
		if f.run(t, "sync-4"); len(f.store.tables) != len(klaviyoTableNames) {
			t.Fatalf("tables %v", slices.Sorted(maps.Keys(f.store.tables)))
		}
		at = at.Add(6 * time.Hour)
		_, err := f.syncer.Run(context.Background(), newSync("sync-5"))
		if fl := failure(t, err); !fl.TablesFailed || !strings.HasPrefix(fl.Message, "table coupons can't be synced: ") || strings.Contains(fl.Message, "coupon_codes") {
			t.Fatalf("%+v", fl)
		}
		if len(f.store.tables) != len(klaviyoTableNames) {
			t.Fatalf("tables %v", slices.Sorted(maps.Keys(f.store.tables)))
		}
	})

	t.Run("pro reads every code once a day, and what it can't read again keeps its rows", func(t *testing.T) {
		t.Parallel()
		a := account()
		f := klaviyoFixture(t, "pro", a)
		at := time.Now()
		f.syncer.Now = func() time.Time { return at }
		f.run(t, "sync-1")
		a.took()
		for i, step := range []struct {
			after time.Duration
			reads int
		}{{time.Hour, 0}, {22 * time.Hour, 0}, {2 * time.Hour, 1}} {
			at = at.Add(step.after)
			f.run(t, fmt.Sprint("sync-", i+2))
			if took := a.took(); took[codes] != step.reads {
				t.Fatalf("step %d: %d reads of the codes, want %d", i, took[codes], step.reads)
			}
			if _, ok := f.store.tables["coupon_codes"]; !ok {
				t.Fatalf("step %d dropped the codes", i)
			}
		}
		at = at.Add(25 * time.Hour)
		a.refused = map[string]bool{codes: true}
		if _, err := f.syncer.Run(context.Background(), newSync("sync-9")); !failure(t, err).TablesFailed {
			t.Fatalf("err = %v", err)
		}
		if rows := f.snapshotRows(t, "coupon_codes"); len(rows) != 1 {
			t.Fatalf("codes = %v", rows)
		}
	})
}

// spacedPass is a kind that reads its tables in one pass, follows changes
// and spaces its full reads, as Klaviyo does.
type spacedPass interface {
	connector.PassKind
	connector.FullReadSpacer
}

func klaviyoOf(t *testing.T, f fixture) spacedPass {
	t.Helper()
	kind, err := f.syncer.Catalog.Kind("klaviyo")
	if err != nil {
		t.Fatal(err)
	}
	return kind.(spacedPass)
}

// overShare is a kind some of whose tables take more than their share of a
// sync, whenever a pass tries them.
type overShare struct {
	spacedPass
	over, tried []string
}

func (k *overShare) SyncPass(ctx context.Context, src connector.Source, tables []connector.Table, rows map[string]connector.RowWriter,
	docs connector.DocumentWriter) ([]connector.Table, error) {
	rows = maps.Clone(rows)
	for _, name := range k.over {
		if w := rows[name]; w != nil {
			k.tried = append(k.tried, name)
			if err := w.(connector.TableFailer).FailTable(&connector.TableLimitError{Message: "table " + name + " takes too many requests"}); err != nil {
				return tables, err
			}
			delete(rows, name)
		}
	}
	return k.spacedPass.SyncPass(ctx, src, tables, rows, docs)
}

// TestFailTable says which table a pass's FailTable stops: its own, unless
// the writer broke on something no table can be read past.
func TestFailTable(t *testing.T) {
	why, broke := &connector.TableLimitError{Message: "the source won't give it"}, errors.New("disk full")
	for name, c := range map[string]struct{ writer, stops, kept error }{
		"a table read whole so far":    {nil, nil, why},
		"one already over a limit":     {snapshot.ErrRowLimit, nil, snapshot.ErrRowLimit},
		"one whose writer can't write": {broke, broke, broke},
	} {
		w := &passWriter{err: c.writer}
		if err := w.FailTable(why); !errors.Is(err, c.stops) || !errors.Is(w.err, c.kept) {
			t.Errorf("%s: %v, kept %v", name, err, w.err)
		}
	}
	if err := (&discard{}).FailTable(why); err != nil {
		t.Errorf("a table already published: %v", err)
	}
}

// TestKlaviyoLiveSyncs runs the real account of FOUNDRY_LIVE_KLAVIYO
// (connector's TestKlaviyoLive says its JSON) through the syncer on Pro,
// with its seeded segments, event metrics and history start: a full read
// stores every seeded table, then a change read follows. With a write_key,
// the test sets a property on the oldest profile first and expects the
// change read to bring it.
func TestKlaviyoLiveSyncs(t *testing.T) {
	raw := os.Getenv("FOUNDRY_LIVE_KLAVIYO")
	if raw == "" {
		t.Skip("FOUNDRY_LIVE_KLAVIYO is not set")
	}
	var account struct {
		Key      string         `json:"key"`
		WriteKey string         `json:"write_key"`
		Seeded   map[string]int `json:"seeded"`
		Details  struct {
			SegmentIDs     []string `json:"segment_ids,omitempty"`
			EventMetricIDs []string `json:"event_metric_ids,omitempty"`
			HistoryStart   string   `json:"history_start,omitempty"`
		} `json:"seeded_details"`
	}
	if err := json.Unmarshal([]byte(raw), &account); err != nil || account.Key == "" {
		t.Fatalf("FOUNDRY_LIVE_KLAVIYO: %v", err)
	}
	settings, err := json.Marshal(account.Details)
	if err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, "http://unused", "klaviyo", string(settings), plan{code: "pro"})
	f.syncer.Catalog = connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	f.syncer.MaxRows, f.syncer.MaxBytes = 100_000, 256<<20
	conn := f.store.connectors["conn-1"]
	if conn.SecretCiphertext, conn.SecretKeyID, err = f.syncer.Keys.Seal([]byte(account.Key), connector.SecretContext("conn-1")); err != nil {
		t.Fatal(err)
	}
	if res := f.run(t, "sync-1"); res.Mode != model.ConnectorSyncFull || f.store.connectors["conn-1"].ChangeCursor == nil {
		t.Fatalf("mode = %s", res.Mode)
	}
	for table, least := range account.Seeded {
		if rows := f.snapshotRows(t, table); len(rows) < least {
			t.Errorf("%s: %d rows stored, want at least %d", table, len(rows), least)
		}
	}
	mark := ""
	if account.WriteKey != "" {
		var profile struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal([]byte(f.snapshotRows(t, "profiles")[0]), &profile); err != nil {
			t.Fatal(err)
		}
		mark = time.Now().UTC().Format(time.RFC3339Nano)
		body, _ := json.Marshal(map[string]any{"data": map[string]any{"type": "profile", "id": profile.ID,
			"attributes": map[string]any{"properties": map[string]any{"foundry_live": mark}}}})
		req, _ := http.NewRequest(http.MethodPatch, connector.DefaultEndpoints().Klaviyo+"/api/profiles/"+profile.ID, bytes.NewReader(body))
		req.Header.Set("Authorization", "Klaviyo-API-Key "+account.WriteKey)
		req.Header.Set("Revision", "2026-10-15")
		req.Header.Set("Content-Type", "application/vnd.api+json")
		req.Header.Set("Accept", "application/vnd.api+json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode >= 300 {
			t.Fatalf("update the profile: HTTP %d: %s", res.StatusCode, got)
		}
	}
	res := f.run(t, "sync-2")
	if res.Mode != model.ConnectorSyncChanges {
		t.Fatalf("mode = %s", res.Mode)
	}
	if mark != "" && !slices.ContainsFunc(f.snapshotRows(t, "profiles"), func(row string) bool { return strings.Contains(row, mark) }) {
		t.Fatal("the change read missed the updated profile")
	}
}
