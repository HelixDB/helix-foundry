package syncer

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/connector"
)

var ebayWindow = regexp.MustCompile(`:\[(\S+)\.\.(\S+)\]$`)

// Every table keeps the rows the default window no longer reaches, and drops
// one inside it that eBay stopped listing, or before a first day of history.
func TestEbayKeepsRowsPastItsWindow(t *testing.T) {
	now := time.Now().UTC()
	// Each table's rows, one a page, by how many days ago they are dated.
	const aged, gone, listed = 150, 20, 10
	lists := map[string]struct {
		name, key, dated, more string
		years                  int
	}{
		"/sell/finances/v1/transaction": {"transactions", "transactionId", "transactionDate", `,"transactionType":"SALE","bookingEntry":"CREDIT"`, 5},
		"/sell/finances/v1/payout":      {"payouts", "payoutId", "payoutDate", "", 5},
		"/sell/fulfillment/v1/order":    {"orders", "orderId", "creationDate", "", 2},
	}
	var later, broken atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/identity/v1/oauth2/token" {
			fmt.Fprint(w, `{"access_token":"synthetic","token_type":"Bearer","expires_in":7200}`)
			return
		}
		if r.URL.Path == "/sell/finances/v1/payout" && broken.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		list, known := lists[r.URL.Path]
		window := ebayWindow.FindStringSubmatch(r.URL.Query().Get("filter"))
		if !known || window == nil {
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		from, _ := time.Parse(time.RFC3339, window[1])
		to, _ := time.Parse(time.RFC3339, window[2])
		if from.Before(now.AddDate(-list.years, 0, 0)) {
			t.Errorf("%s asked for %s, before what eBay keeps", list.name, from)
		}
		var rows []string
		for _, days := range []int{aged, gone, listed} {
			at := now.AddDate(0, 0, -days)
			if at.Before(from) || at.After(to) || days == gone && later.Load() {
				continue
			}
			rows = append(rows, fmt.Sprintf(`{%q:"%d",%q:%q%s}`, list.key, days, list.dated, at.Format("2006-01-02T15:04:05.000Z"), list.more))
		}
		if len(rows) == 0 {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var offset int
		_, _ = fmt.Sscan(r.URL.Query().Get("offset"), &offset)
		// A page holds every row left: a short one reads as a list that moved.
		fmt.Fprintf(w, `{"total":%d,%q:[%s]}`, len(rows), list.name, strings.Join(rows[offset:], ","))
	}))
	defer server.Close()
	settings := func(start string) string {
		return fmt.Sprintf(`{"client_id":"app","marketplace_id":"EBAY_US","history_start":%q}`, start)
	}
	// Older than eBay keeps any of them.
	f := newFixture(t, "http://unused", "ebay", settings(now.AddDate(-6, 0, 0).Format(time.DateOnly)), plan{code: "free"})
	c := f.store.connectors["conn-1"]
	var err error
	if c.SecretCiphertext, c.SecretKeyID, err = f.syncer.Keys.Seal([]byte(`{"client_secret":"synthetic-secret","refresh_token":"synthetic-refresh"}`),
		connector.SecretContext("conn-1")); err != nil {
		t.Fatal(err)
	}
	endpoints := connector.DefaultEndpoints()
	endpoints.Ebay, endpoints.EbayFinances = server.URL, server.URL
	f.syncer.Catalog = connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})
	check := func(want ...int) {
		t.Helper()
		for _, list := range lists {
			rows := f.snapshotRows(t, list.name)
			for _, days := range want {
				if !slices.ContainsFunc(rows, func(row string) bool { return strings.Contains(row, fmt.Sprintf(`_id":"%d"`, days)) }) {
					t.Errorf("%s lost the row of %d days ago: %v", list.name, days, rows)
				}
			}
			if len(rows) != len(want) {
				t.Errorf("%s holds %d rows, want %v", list.name, len(rows), want)
			}
		}
	}
	f.run(t, "ebay-history")
	check(aged, gone, listed)
	// The default window is the last 90 days.
	later.Store(true)
	c.Config = json.RawMessage(settings(""))
	f.run(t, "ebay-window")
	check(aged, listed)
	c.Config = json.RawMessage(settings(now.AddDate(0, 0, -60).Format(time.DateOnly)))
	f.run(t, "ebay-shorter")
	check(listed)
	// A list eBay fails costs only its own table, which keeps its rows.
	broken.Store(true)
	later.Store(false)
	_, err = f.syncer.Run(t.Context(), newSync("ebay-broken"))
	var failure *Failure
	if !errors.As(err, &failure) || !failure.TablesFailed || !strings.Contains(failure.Message, "table payouts can't be synced") {
		t.Fatalf("sync: %v", err)
	}
	for name, want := range map[string]int{"transactions": 2, "orders": 2, "payouts": 1} {
		if rows := f.snapshotRows(t, name); len(rows) != want {
			t.Errorf("%s holds %v, want %d rows", name, rows, want)
		}
	}
}
