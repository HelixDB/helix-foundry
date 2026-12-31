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
			case !control && tripleWhaleFinanceFixture(req.Query, day) != nil:
				rows = append(rows, tripleWhaleFinanceFixture(req.Query, day))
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
	// The first change read sizes both tables, which are followed from then on.
	if res, err := run("sync-2"); err != nil || res.Mode != model.ConnectorSyncChanges || len(res.Changed) != 0 {
		t.Fatalf("the sync that sizes the tables: %+v %v", res, err)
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
	// After a long outage both tables are read in full again.
	sizedAgo(t, c, 94)
	if res, err := run("sync-outage"); err != nil || len(res.Changed) != 0 || string(c.ChangeCursor) != priorCursor ||
		!slices.Equal(f.snapshotRows(t, "order_attribution"), rows) {
		t.Fatalf("outage did not reread full history: %+v %v", res, err)
	}
}

// sizedAgo has the connector's tables sized some days ago, as time passing
// does. The kind tells their age by the real clock, not the syncer's Now,
// which a test may have moved into another day.
func sizedAgo(t *testing.T, c *model.Connector, days int) {
	t.Helper()
	var cursor map[string]json.RawMessage
	var sized map[string]map[string]any
	if err := json.Unmarshal(c.ChangeCursor, &cursor); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(cursor["sized"], &sized); err != nil {
		t.Fatal(err)
	}
	day := time.Now().UTC().AddDate(0, 0, -days).Format(time.DateOnly)
	for _, table := range sized {
		table["day"] = day
	}
	cursor["sized"], _ = json.Marshal(sized) // maps of decoded JSON always encode
	c.ChangeCursor, _ = json.Marshal(cursor) // as above
}

// A table over a limit keeps an old snapshot while the cursor moves on.
// Changes merged into it could fit though days between are missing, so it is
// read in full until it fits, and never published without them.
func TestTripleWhaleOverLimitLeavesNoGap(t *testing.T) {
	const roomy = 1 << 20
	for name, limits := range map[string]connector.Limits{
		// The grown shop has 24 rows; the 8 either side of the gap would fit.
		"rows": {MaxRows: 12, MaxBytes: roomy},
		// The day between has long ad names, about 70 KiB of them.
		"bytes": {MaxRows: roomy, MaxBytes: 40_000},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testTripleWhaleOverLimit(t, limits)
		})
	}
}

func testTripleWhaleOverLimit(t *testing.T, limits connector.Limits) {
	now := time.Now().UTC()
	day := func(ago int) string { return now.AddDate(0, 0, -ago).Format(time.DateOnly) }
	oldDay, gapDay, newDay := day(125), day(110), day(1)
	// orders are each day's, the same under every model.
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
			case !strings.Contains(req.Query, "row_count") && tripleWhaleFinanceFixture(req.Query, d) != nil:
				rows = append(rows, tripleWhaleFinanceFixture(req.Query, d))
			case strings.Contains(req.Query, "products_info.") && strings.Contains(req.Query, "row_count"):
				rows = append(rows, json.RawMessage(fmt.Sprintf(`{"day":%q,"row_count":1}`, d)))
			case strings.Contains(req.Query, "pixel_joined_tvf") && strings.Contains(req.Query, "row_count"):
				rows = append(rows, json.RawMessage(fmt.Sprintf(`{"day":%q,"row_count":1}`, d)))
			case strings.Contains(req.Query, "pixel_joined_tvf"):
				rows = append(rows, json.RawMessage(fmt.Sprintf(`{"day":%q,"spend_account":"a","spend_channel":"search","amount":%d}`, d, n)))
			case strings.Contains(req.Query, "row_count"):
				rows = append(rows, json.RawMessage(fmt.Sprintf(`{"day":%q,"row_count":%d}`, d, n)))
			default:
				ad := "ad"
				if d == gapDay {
					ad = strings.Repeat("a", 2_000)
				}
				for i := range n {
					rows = append(rows, json.RawMessage(fmt.Sprintf(`{"day":%q,"order_id":"%s-%d","channel":"search","ad_name":%q,"order_revenue":1,"orders_quantity":1}`, d, d, i, ad)))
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
	attributed := func() int { return len(f.snapshotRows(t, "order_attribution")) }
	for _, id := range []string{"sync-1", "sync-2"} {
		if _, err := run(id); err != nil || attributed() != 4 {
			t.Fatalf("%s: %d rows, %v", id, attributed(), err)
		}
	}
	// The shop grows through a long outage.
	sizedAgo(t, c, 100)
	orders[gapDay], orders[newDay] = 4, 1
	f.syncer.MaxRows, f.syncer.MaxBytes = limits.MaxRows, limits.MaxBytes
	for _, id := range []string{"sync-3", "sync-4"} {
		_, err := run(id)
		if fl := failure(t, err); !fl.TablesFailed || !strings.HasPrefix(fl.Message, "table order_attribution ") ||
			!strings.HasSuffix(fl.Message, "the most one table may hold; the other tables synced") {
			t.Fatalf("%s = %+v, want order_attribution over the limit", id, fl)
		}
		if attributed() != 4 {
			t.Fatalf("%s published order_attribution with %d rows, days missing", id, attributed())
		}
		if n := len(f.snapshotRows(t, "daily_spend")); n != 3 {
			t.Fatalf("%s left daily_spend with %d rows, want 3", id, n)
		}
	}
	// It fits again: the first sync brings every day back.
	f.syncer.MaxRows, f.syncer.MaxBytes = 1<<20, 1<<20
	if _, err := run("sync-5"); err != nil || attributed() != 24 {
		t.Fatalf("%d rows once it fits, want 24: %v", attributed(), err)
	}
	// Sized again the next day, it is followed.
	sizedAgo(t, c, 1)
	if _, err := run("sync-6"); err != nil || strings.Contains(string(c.ChangeCursor), `"fits":false`) {
		t.Fatalf("after it fits: cursor %s, %v", c.ChangeCursor, err)
	}
	if res, err := run("sync-7"); err != nil || res.Mode != model.ConnectorSyncChanges || len(res.Changed) != 0 || attributed() != 24 {
		t.Fatalf("followed again: %+v, %v", res, err)
	}
}

func tripleWhaleFinanceFixture(query, day string) json.RawMessage {
	switch {
	case strings.Contains(query, "products_info."):
		return json.RawMessage(fmt.Sprintf(`{"day":%q,"order_id":%q,"discount_amount":2,"discount_amount_for_shipping":0,"discount_amount_for_product":2,"fees":0,"handling_fees":0,"refund_money":null,"products_discount_amount_for_product":[2],"products_net_discount_amount_for_product":[2],"products_product_name_quantity_sold":[1],"products_single_product_cost":[5]}`, day, "order-"+day))
	case strings.Contains(query, "ad_bid_amount"):
		return json.RawMessage(fmt.Sprintf(`{"day":%q,"spend_account":"a","spend_channel":"search","bid_adset":"s","bid_ad":"ad","ad_bid":"15","adset_bid":null}`, day))
	}
	return nil
}

func TestTripleWhaleFinancePublication(t *testing.T) {
	t.Parallel()
	day := time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	var status atomic.Int32
	var failBids atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Query string }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		row := tripleWhaleFinanceFixture(req.Query, day)
		code := int(status.Load())
		if code != 0 && row != nil && failBids.Load() == strings.Contains(req.Query, "ad_bid_amount") {
			if code == http.StatusRequestTimeout { // no answer in time
				<-r.Context().Done()
				return
			}
			if code == http.StatusTooManyRequests {
				w.Header().Set("Retry-After", "3600")
			}
			w.WriteHeader(code)
			return
		}
		amount := 1 + code
		// The report still read answers other figures at every sync.
		row = json.RawMessage(strings.NewReplacer(`"discount_amount":2`, fmt.Sprintf(`"discount_amount":%d`, amount),
			`"ad_bid":"15"`, fmt.Sprintf(`"ad_bid":"%d"`, amount)).Replace(string(row)))
		if len(row) == 0 && strings.Contains(req.Query, "pixel_joined_tvf") {
			row = json.RawMessage(fmt.Sprintf(`{"day":%q,"spend_account":"a","spend_channel":"search","amount":%d}`, day, amount))
		} else if len(row) == 0 {
			row = json.RawMessage(fmt.Sprintf(`{"day":%q,"order_id":"o","channel":"search","order_revenue":%d,"orders_quantity":1,"order_currency":"JPY"}`, day, amount))
		}
		if strings.Contains(req.Query, "row_count") {
			row = json.RawMessage(fmt.Sprintf(`{"day":%q,"row_count":1}`, day))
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
	if _, err := f.syncer.Run(context.Background(), newSync("sync-1")); err != nil {
		t.Fatal(err)
	}
	if len(f.snapshotRows(t, "order_costs")) != 1 || len(f.snapshotRows(t, "ad_bids")) != 1 {
		t.Fatal("missing optional snapshots")
	}
	for _, failureCase := range []struct {
		failed, kept string
		bids         bool
	}{
		{"order_costs", "ad_bids", false}, {"ad_bids", "order_costs", true},
	} {
		failBids.Store(failureCase.bids)
		prior := f.store.tables[failureCase.failed].S3Key
		for _, code := range []int{http.StatusBadRequest, http.StatusTooManyRequests, http.StatusServiceUnavailable, http.StatusRequestTimeout} {
			status.Store(int32(code))
			ctx, cancel := context.Background(), func() {}
			if code == http.StatusRequestTimeout {
				ctx, cancel = context.WithTimeout(ctx, 12*time.Second)
			}
			_, err = f.syncer.Run(ctx, newSync(fmt.Sprintf("sync-%s-%d", failureCase.failed, code)))
			spent := ctx.Err()
			cancel()
			if spent != nil {
				t.Fatalf("%s: the slow report left no time to publish in", failureCase.failed)
			}
			if fl := failure(t, err); !fl.TablesFailed || f.store.tables[failureCase.failed].S3Key != prior || len(f.snapshotRows(t, failureCase.kept)) != 1 {
				t.Fatalf("%s HTTP %d: %+v", failureCase.failed, code, fl)
			}
			for table, value := range map[string]string{"daily_spend": `"amount":%d`, "order_attribution": `"full_order_revenue":%d`,
				failureCase.kept: map[bool]string{false: `"ad_bid_amount":"%d"`, true: `"discount_amount":%d`}[failureCase.bids]} {
				if got := strings.Join(f.snapshotRows(t, table), " "); !strings.Contains(got, fmt.Sprintf(value, 1+code)) {
					t.Fatalf("%s HTTP %d: %s did not publish new rows: %s", failureCase.failed, code, table, got)
				}
			}
		}
	}
}

// The reports ask for their whole history at each read, so a sync that
// follows changes leaves them alone until six hours after their last one.
func TestTripleWhaleReportsSpaced(t *testing.T) {
	t.Parallel()
	day := time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	var asked atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Query string }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		if !strings.Contains(req.Query, "custom_spend_table") {
			fmt.Fprint(w, "[]")
			return
		}
		if strings.Contains(req.Query, "row_count") {
			fmt.Fprintf(w, `[{"day":%q,"row_count":1}]`, day)
			return
		}
		fmt.Fprintf(w, `[{"day":%q,"key_channel":"","key_category":"","key_title":"Rent","key_is_ad_spend":"false","sum_amount":%d}]`, day, asked.Add(1))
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
	c.Config = json.RawMessage(fmt.Sprintf(`{"shop_id":"example.myshopify.com","currency":"JPY","timezone":"UTC","history_start":%q,"reports":true}`, day))
	now := time.Now().UTC()
	f.syncer.Now = func() time.Time { return now }
	for i, sync := range []struct {
		after time.Duration
		reads int32
	}{{0, 1}, {time.Hour, 1}, {4 * time.Hour, 1}, {time.Hour, 2}, {time.Hour, 2}} {
		now = now.Add(sync.after)
		if _, err := f.syncer.Run(context.Background(), newSync(fmt.Sprintf("sync-%d", i))); err != nil {
			t.Fatal(err)
		}
		if rows := strings.Join(f.snapshotRows(t, "custom_spend"), " "); asked.Load() != sync.reads || !strings.Contains(rows, fmt.Sprintf(`"amount":%d`, sync.reads)) {
			t.Fatalf("sync %d: %d reads, %s", i, asked.Load(), rows)
		}
	}
}
