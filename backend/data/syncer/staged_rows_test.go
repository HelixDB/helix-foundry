package syncer

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// watchRows has f write its progress at every row it counts, the clock
// moving progressEvery at each look, and forgets what it wrote before.
func watchRows(f fixture) {
	start := f.syncer.now() // no sync starts before the last one ended
	var looks atomic.Int64
	f.syncer.Now = func() time.Time { return start.Add(time.Duration(looks.Add(1)) * progressEvery) }
	f.store.states, f.store.progress = nil, nil
}

// rowsRead is what the sync's last write of progress says it read.
func (f fixture) rowsRead() int64 {
	if len(f.store.states) == 0 {
		return 0
	}
	return f.store.states[len(f.store.states)-1].RowsRead
}

// publishedRows is how many rows the connector's tables hold.
func (f fixture) publishedRows(t *testing.T) int64 {
	t.Helper()
	var n int64
	for table := range f.store.tables {
		n += int64(len(f.snapshotRows(t, table)))
	}
	return n
}

// Triple Whale stages its whole read before a table's writer gets a row:
// the staging counts each row, and writing them out counts none again.
func TestTripleWhaleStagingProgress(t *testing.T) {
	t.Parallel() // its queries are paced as a shop's are
	day := time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	var broken atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Query string }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		row := tripleWhaleFinanceFixture(req.Query, day)
		switch {
		case strings.Contains(req.Query, "'Linear All'") && broken.Load():
			w.WriteHeader(http.StatusNotImplemented)
			return
		case strings.Contains(req.Query, "row_count"):
			row = json.RawMessage(fmt.Sprintf(`{"day":%q,"row_count":1}`, day))
		case row != nil:
		case strings.Contains(req.Query, "pixel_joined_tvf"):
			row = json.RawMessage(fmt.Sprintf(`{"day":%q,"spend_account":"a","spend_channel":"search","amount":1}`, day))
		default:
			row = json.RawMessage(fmt.Sprintf(`{"day":%q,"order_id":"o","channel":"search","order_revenue":1,"orders_quantity":1,"order_currency":"JPY"}`, day))
		}
		if err := json.NewEncoder(w).Encode([]json.RawMessage{row}); err != nil {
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
	c.Config = json.RawMessage(fmt.Sprintf(`{"shop_id":"example.myshopify.com","currency":"JPY","timezone":"UTC","history_start":%q,"order_costs":true,"ad_bids":true}`, day))

	// A read that breaks while it stages wrote no table a row.
	broken.Store(true)
	watchRows(f)
	if _, err := f.syncer.Run(context.Background(), newSync("sync-1")); err == nil || len(f.store.tables) != 0 {
		t.Fatalf("Run = %v, tables %v", err, f.store.tables)
	}
	if f.rowsRead() == 0 || len(f.store.progress) == 0 {
		t.Fatalf("no progress while staging: %+v", f.store.states)
	}

	broken.Store(false)
	watchRows(f)
	f.run(t, "sync-2")
	if got, want := f.rowsRead(), f.publishedRows(t); got == 0 || got != want {
		t.Fatalf("rows read = %d, want each of the %d published once", got, want)
	}

	// The next sync sizes the tables it is to follow, writing none of what
	// it reads for that, and then reads them again in full.
	sized := int64(len(f.snapshotRows(t, "daily_spend")) + len(f.snapshotRows(t, "order_attribution")))
	watchRows(f)
	f.run(t, "sync-3")
	if got, want := f.rowsRead(), f.publishedRows(t)+sized; got != want {
		t.Fatalf("rows read = %d, want %d: %d to size the tables, then every table's", got, want, sized)
	}
}

// Convex's Start stages every followed table before any is written.
func TestConvexStagingProgress(t *testing.T) {
	d := newConvexDeployment()
	f := convexFixture(t, "pro", d)
	watchRows(f)
	f.run(t, "sync-1")
	// No table is being read yet while Start stages them.
	var staging int64
	for _, st := range f.store.states {
		if st.TablesTotal == 0 {
			staging = st.RowsRead
		}
	}
	if staging != 3 || f.rowsRead() != 3 || f.publishedRows(t) != 3 {
		t.Fatalf("rows read = %d staging, %d in all, published %d; want 3 of each", staging, f.rowsRead(), f.publishedRows(t))
	}

	// users takes Start's read past the limit: it is let go, then read again
	// alone. Its documents count each time Convex gave them, though none is
	// written; messages' once, though they are written from Start's read.
	d.mu.Lock()
	d.put("users", "u3", `"name":"Alan"`)
	d.put("messages", "m2", `"author":"u3","body":"again"`)
	d.mu.Unlock()
	f.syncer.MaxRows = 2
	f.store.connectors["conn-1"].ChangeCursor = json.RawMessage(`{"deployment":"cloud:1:2:3","tables":["messages","users"],"cursor":"c999"}`)
	watchRows(f)
	_, err := f.syncer.Run(t.Context(), newSync("sync-2"))
	if fl := failure(t, err); !fl.TablesFailed || f.rowsRead() != 2+3+3 {
		t.Fatalf("rows read = %d, want 8; failure = %+v", f.rowsRead(), fl)
	}
}

// Slack's change read holds the messages it reads until it knows which days
// changed: a day that didn't change writes none of them.
func TestSlackHeldProgress(t *testing.T) {
	_, at, ts, _ := slackClock()
	account := newSlackAccount(map[string]string{ts(at(1, 9*time.Hour)): "Standup", ts(at(0, 0)): "Midnight"})
	f, _ := newSlackFixture(t, account, `{"history_days":7}`, "pro")
	f.run(t, "sync-1")
	f.run(t, "sync-2") // leaves the cursor the days' digests

	watchRows(f)
	if res := f.run(t, "sync-3"); res.Mode != model.ConnectorSyncChanges || len(res.Changed) != 0 {
		t.Fatalf("mode = %s, changed = %v", res.Mode, res.Changed)
	}
	held := f.rowsRead()
	if held == 0 || len(f.store.progress) == 0 {
		t.Fatalf("no progress while Slack's messages are held: %+v", f.store.states)
	}

	// One more message: today's rows are written, and none counts twice. The
	// other changes are today's day row and the two deletes of the day.
	account.edit(func() { account.messages["C1"][ts(at(0, time.Second))] = "And again" })
	watchRows(f)
	if res := f.run(t, "sync-4"); !slices.Contains(res.Changed, "messages") {
		t.Fatalf("changed = %v", res.Changed)
	}
	if got, want := f.rowsRead(), held+1+3; got != want {
		t.Fatalf("rows read = %d, want %d", got, want)
	}
}

// Shopify's bulk reads show as a report waited for until their rows arrive.
func TestShopifyBulkWait(t *testing.T) {
	at := time.Now().UTC().Add(-48 * time.Hour)
	s := &shopifyFakeStore{orders: map[int]shopifyObject{1: {name: "#1", at: at}}, customers: map[int]shopifyObject{1: {name: "Ada", at: at}},
		products: map[int]shopifyObject{1: {name: "Mug", at: at}}}
	f := shopifyFixture(t, "free", s)
	watchRows(f)
	f.run(t, "sync-1")
	waited, rows := 0, int64(0)
	for _, st := range f.store.states {
		if st.WaitingOnReport {
			waited++
			if st.RowsRead != rows {
				t.Fatalf("a row arrived while it waited: %+v", f.store.states)
			}
		}
		rows = st.RowsRead
	}
	if last := f.store.states[len(f.store.states)-1]; waited == 0 || rows == 0 || last.WaitingOnReport {
		t.Fatalf("waited %d times for %d rows, last %+v", waited, rows, last)
	}
}
