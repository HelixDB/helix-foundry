package syncer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/connector"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

type reportingPass struct{ *fakeKind }

var _ connector.PassKind = reportingPass{}

func (k reportingPass) Streams(connector.Source) []connector.Stream { return nil }

func (k reportingPass) SyncDocuments(ctx context.Context, src connector.Source, table connector.Table, rows connector.RowWriter, _ connector.DocumentWriter) (connector.Table, error) {
	return k.Sync(ctx, src, table, rows)
}

func (k reportingPass) SyncPass(ctx context.Context, src connector.Source, tables []connector.Table, rows map[string]connector.RowWriter, _ connector.DocumentWriter) ([]connector.Table, error) {
	for _, table := range tables {
		if _, err := k.Sync(ctx, src, table, rows[table.Name]); err != nil {
			return nil, err
		}
	}
	return tables, nil
}

func TestTripleWhalePublicationGate(t *testing.T) {
	for _, scenario := range []string{"missing-control", "mismatched-control", "http", "invalid-reply", "truncation", "attribution-row-limit"} {
		t.Run(scenario, func(t *testing.T) {
			k := &fakeKind{
				discovery: connector.Discovery{Tables: []connector.Table{
					{Name: "spend", PrimaryKey: []string{"id"}},
					{Name: "attribution", PrimaryKey: []string{"order_id", "model"}},
				}},
				rows:     map[string][]string{"spend": {`{"id":1}`}, "attribution": {`{"order_id":"order","model":"First Click","day":"2026-01-01","credit":1}`}},
				failOnce: map[string]error{},
			}
			f := newChangeFixture(t, reportingPass{k}, "pro")
			ctx := context.Background()
			now := time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)
			f.syncer.Now = func() time.Time { return now }
			run := func(id string) (Result, error) {
				return f.syncer.Run(ctx, newSync(id))
			}
			if _, err := run("sync-1"); err != nil {
				t.Fatal(err)
			}
			c := f.store.connectors["conn-1"]
			priorSpend, priorAttrib := f.store.tables["spend"].S3Key, f.store.tables["attribution"].S3Key
			now = now.Add(time.Hour)
			first := `{"order_id":"order","model":"First Click","day":"2026-01-01","credit":1}`
			last := `{"order_id":"order","model":"Last Click","day":"2026-01-01","credit":2}`
			missed := `{"order_id":"other","model":"First Click","day":"2026-01-02","credit":3}`
			k.rows["spend"], k.rows["attribution"] = []string{`{"id":2}`}, []string{first, last, missed}
			isTableLimit := scenario == "attribution-row-limit"
			if isTableLimit {
				f.syncer.MaxRows = 1
			} else {
				c.ChangeCursor = json.RawMessage(`"prior"`)
				k.failOnce["attribution"] = errors.New(scenario)
			}
			k.synced = nil
			res, err := run("sync-2")
			if err == nil || res.Mode != model.ConnectorSyncFull || len(k.synced) < 2 || !slices.Equal(k.synced[:2], []string{"spend", "attribution"}) {
				t.Fatalf("expected a late attribution failure in a pass: mode=%s reads=%v err=%v", res.Mode, k.synced, err)
			}
			fl := failure(t, err)
			if f.store.tables["attribution"].S3Key != priorAttrib || fl.TablesFailed != isTableLimit {
				t.Fatalf("attribution snapshot or failure classification changed: %+v", fl)
			}
			if !isTableLimit {
				if f.store.tables["spend"].S3Key != priorSpend || string(c.ChangeCursor) != `"prior"` {
					t.Fatal("source failure changed spend or checkpoint")
				}
				return
			}
			if !strings.Contains(fl.Message, "table attribution") || !slices.Equal(f.store.stopped, []string{"attribution"}) ||
				!overLimit(f.store.tables["attribution"]) || !slices.Equal(f.snapshotRows(t, "spend"), []string{`{"id":2}`}) {
				t.Fatalf("expected spend progress and tableOverInFull attribution failure: %+v", fl)
			}

			// A new scheduled sync before the plan's reconcile interval must
			// recover all days in the window, not just changes since sync-2.
			now = now.Add(time.Minute)
			f.syncer.MaxRows = 4
			res, err = run("sync-3")
			if err != nil || res.Mode != model.ConnectorSyncFull || overLimit(f.store.tables["attribution"]) ||
				!slices.Equal(f.snapshotRows(t, "attribution"), []string{first, last, missed}) || c.ChangeCursor != nil {
				t.Fatalf("new sync did not recover all attribution days: mode=%s rows=%v err=%v", res.Mode, f.snapshotRows(t, "attribution"), err)
			}
			corrected := `{"order_id":"order","model":"Last Click","day":"2026-01-01","credit":4}`
			k.rows["attribution"][1] = corrected
			if res, err := run("sync-4"); err != nil || !slices.Equal(res.Changed, []string{"attribution"}) ||
				!slices.Equal(f.snapshotRows(t, "attribution"), []string{first, corrected, missed}) {
				t.Fatalf("correction was not limited to its model: rows=%v err=%v", f.snapshotRows(t, "attribution"), err)
			}
			if res, err := run("sync-5"); err != nil || len(res.Changed) != 0 {
				t.Fatalf("the same source rows changed a repeated read: changed=%v err=%v", res.Changed, err)
			}
		})
	}
}

func TestTripleWhaleChangesPublication(t *testing.T) {
	t.Parallel() // its queries are paced as a shop's are
	now := time.Now().UTC()
	oldDay, newDay := now.AddDate(0, 0, -94).Format(time.DateOnly), now.AddDate(0, 0, -1).Format(time.DateOnly)
	var mode atomic.Value
	mode.Store("")
	cancelCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Query  string
			Period struct{ StartDate, EndDate string }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		control, spend := strings.Contains(req.Query, "row_count"), strings.Contains(req.Query, "pixel_joined_tvf")
		lastModel := strings.Contains(req.Query, "'Linear All'")
		state := mode.Load().(string)
		rows := []json.RawMessage{}
		for _, day := range []string{oldDay, newDay} {
			if day < req.Period.StartDate || day > req.Period.EndDate {
				continue
			}
			if lastModel && day == newDay && state == "cancel" && !control {
				cancel()
				return
			}
			if lastModel && day == newDay && state == "http" && !control {
				w.WriteHeader(501)
				return
			}
			if lastModel && day == newDay && state == "rate limited" {
				w.WriteHeader(http.StatusTooManyRequests)
				fmt.Fprint(w, "[]")
				return
			}
			if lastModel && day == newDay && state == "invalid" && !control {
				fmt.Fprint(w, "[")
				return
			}
			if lastModel && day == newDay && state == "corrected" {
				continue
			}
			amount := 1
			if day == newDay && strings.Contains(req.Query, "Last Click") && state == "corrected" {
				amount = 2
			}
			switch {
			case control:
				count := 1
				if lastModel && day == newDay && state == "mismatch" {
					count = 2
				}
				rows = append(rows, json.RawMessage(fmt.Sprintf(`{"day":%q,"row_count":%d}`, day, count)))
			case spend:
				rows = append(rows, json.RawMessage(fmt.Sprintf(`{"day":%q,"spend_account":"a","spend_channel":"search","amount":%d}`, day, amount)))
			default:
				rows = append(rows, json.RawMessage(fmt.Sprintf(`{"day":%q,"order_id":%q,"channel":"search","order_revenue":%d,"orders_quantity":1,"order_currency":"JPY"}`, day, day, amount)))
			}
		}
		if err := json.NewEncoder(w).Encode(rows); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	endpoints := connector.DefaultEndpoints()
	endpoints.TripleWhale = server.URL
	catalog := connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})
	k, err := catalog.Kind("triple_whale")
	if err != nil {
		t.Fatal(err)
	}
	f := newChangeFixture(t, k, "pro")
	c := f.store.connectors["conn-1"]
	c.Kind = "triple_whale"
	c.Config = json.RawMessage(fmt.Sprintf(`{"shop_id":"example.myshopify.com","currency":"JPY","timezone":"UTC","history_start":%q}`, oldDay))
	f.syncer.Now = func() time.Time { return now }
	run := func(id string) (Result, error) { return f.syncer.Run(context.Background(), newSync(id)) }
	if _, err := run("sync-1"); err != nil {
		t.Fatal(err)
	}
	priorCursor := string(c.ChangeCursor)
	priorSpend, priorAttrib := f.store.tables["daily_spend"].S3Key, f.store.tables["order_attribution"].S3Key
	if priorCursor == "" || len(f.snapshotRows(t, "order_attribution")) != 8 {
		t.Fatalf("full read missed history or cursor: %s", priorCursor)
	}
	now = now.Add(time.Hour)
	for _, state := range []string{"http", "invalid", "mismatch", "rate limited", "cancel"} {
		mode.Store(state)
		ctx := context.Background()
		if state == "cancel" {
			ctx = cancelCtx
		}
		res, err := f.syncer.Run(ctx, newSync("sync-"+state))
		if err == nil || string(c.ChangeCursor) != priorCursor || f.store.tables["daily_spend"].S3Key != priorSpend || f.store.tables["order_attribution"].S3Key != priorAttrib {
			t.Fatalf("%s changed a snapshot or cursor: %+v %v", state, res, err)
		}
	}
	mode.Store("corrected")
	res, err := run("sync-corrected")
	if err != nil || res.Mode != model.ConnectorSyncChanges {
		t.Fatalf("correction not applied by Changes: %+v %v", res, err)
	}
	rows := f.snapshotRows(t, "order_attribution")
	if len(rows) != 7 {
		t.Fatalf("source removal or old history lost: %v", rows)
	}
	for _, line := range rows {
		var row struct {
			Day, Model        string
			AttributedRevenue int `json:"attributed_revenue"`
			FullOrderRevenue  int `json:"full_order_revenue"`
		}
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		want := 1
		if row.Day == newDay && row.Model == "Last Click" {
			want = 2
		}
		if row.AttributedRevenue+row.FullOrderRevenue != want || row.FullOrderRevenue != 0 && row.Model != "Triple Attribution" || row.Day == newDay && row.Model == "Linear All" {
			t.Fatalf("wrong row after correction: %s", line)
		}
	}
	var cursor map[string]any
	if err := json.Unmarshal(c.ChangeCursor, &cursor); err != nil {
		t.Fatal(err)
	}
	cursor["through"] = oldDay
	c.ChangeCursor, _ = json.Marshal(cursor)
	if res, err := run("sync-outage"); err != nil || res.Mode != model.ConnectorSyncFull || !slices.Equal(f.snapshotRows(t, "order_attribution"), rows) {
		t.Fatalf("outage did not reread full history: %+v %v", res, err)
	}
}

// A table over the row limit keeps an old snapshot while the cursor moves
// on. Once that snapshot is over 90 days old, changes merged into it could
// fit though the days between are missing, so the table is read in full
// until it fits, and never published without them.
func TestTripleWhaleOverLimitLeavesNoGap(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	day := func(ago int) string { return now.AddDate(0, 0, -ago).Format(time.DateOnly) }
	oldDay, gapDay, newDay := day(200), day(120), day(1)
	// orders are each day's, the same under every model: the grown shop's
	// 4 and 4 rows either side of the gap fit under the limit of 12, its 24 don't.
	orders := map[string]int{oldDay: 1}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Query  string
			Period struct{ StartDate, EndDate string }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		rows := []json.RawMessage{}
		for d, n := range orders {
			switch {
			case d < req.Period.StartDate || d > req.Period.EndDate:
			case strings.Contains(req.Query, "pixel_joined_tvf") && strings.Contains(req.Query, "row_count"):
				rows = append(rows, json.RawMessage(fmt.Sprintf(`{"day":%q,"row_count":1}`, d)))
			case strings.Contains(req.Query, "pixel_joined_tvf"):
				rows = append(rows, json.RawMessage(fmt.Sprintf(`{"day":%q,"spend_account":"a","spend_channel":"search","amount":%d}`, d, n)))
			case strings.Contains(req.Query, "row_count"):
				rows = append(rows, json.RawMessage(fmt.Sprintf(`{"day":%q,"row_count":%d}`, d, n)))
			default:
				for i := range n {
					rows = append(rows, json.RawMessage(fmt.Sprintf(`{"day":%q,"order_id":"%s-%d","channel":"search","order_revenue":1,"orders_quantity":1}`, d, d, i)))
				}
			}
		}
		if err := json.NewEncoder(w).Encode(rows); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	endpoints := connector.DefaultEndpoints()
	endpoints.TripleWhale = server.URL
	k, err := connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{}).Kind("triple_whale")
	if err != nil {
		t.Fatal(err)
	}
	f := newChangeFixture(t, k, "pro")
	c := f.store.connectors["conn-1"]
	c.Kind = "triple_whale"
	c.Config = json.RawMessage(fmt.Sprintf(`{"shop_id":"example.myshopify.com","currency":"JPY","timezone":"UTC","history_start":%q}`, oldDay))
	f.syncer.Now = func() time.Time { return now }
	run := func(id string) (Result, error) {
		now = now.Add(time.Hour)
		return f.syncer.Run(context.Background(), newSync(id))
	}
	if _, err := run("sync-1"); err != nil || len(f.snapshotRows(t, "order_attribution")) != 4 {
		t.Fatalf("first read: %v", err)
	}
	orders[gapDay], orders[newDay] = 4, 1
	f.syncer.MaxRows = 12
	for _, id := range []string{"sync-2", "sync-3"} {
		_, err := run(id)
		if fl := failure(t, err); !fl.TablesFailed || !strings.Contains(fl.Message, "table order_attribution has more than 12 rows") {
			t.Fatalf("%s = %+v, want order_attribution over the limit", id, fl)
		}
		if n := len(f.snapshotRows(t, "order_attribution")); n != 4 {
			t.Fatalf("%s published order_attribution with %d rows, days missing", id, n)
		}
		// The other table goes on: here the day between came later than a change read looks back.
		if n := len(f.snapshotRows(t, "daily_spend")); n != 2 {
			t.Fatalf("%s left daily_spend with %d rows, want 2", id, n)
		}
	}
	// It fits again: the first sync brings every day back, the next follows changes.
	f.syncer.MaxRows = 100
	if _, err := run("sync-4"); err != nil || len(f.snapshotRows(t, "order_attribution")) != 24 {
		t.Fatalf("%d rows once it fits, want 24: %v", len(f.snapshotRows(t, "order_attribution")), err)
	}
	if res, err := run("sync-5"); err != nil || res.Mode != model.ConnectorSyncChanges || len(res.Changed) != 0 || strings.Contains(string(c.ChangeCursor), "over") {
		t.Fatalf("after it fits = %+v, cursor %s, %v", res, c.ChangeCursor, err)
	}
}
