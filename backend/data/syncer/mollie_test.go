package syncer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"

	"github.com/helixdb/helix-foundry/backend/data/connector"
)

func TestMollieReplaysNewAndRecentPayments(t *testing.T) {
	now := time.Now().UTC()
	stamp := func(days int) string { return now.AddDate(0, 0, days).Format(time.RFC3339) }
	var later atomic.Bool
	var deepReads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/permissions":
			fmt.Fprint(w, `{"_embedded":{"permissions":[{"id":"payments.read","granted":true},{"id":"profiles.read","granted":true}]},"_links":{}}`)
		case "/v2/profiles":
			fmt.Fprint(w, `{"_embedded":{"profiles":[{"id":"pfl_a"}]},"_links":{}}`)
		case "/v2/payments":
			switch r.URL.Query().Get("from") {
			case "":
				if later.Load() {
					fmt.Fprintf(w, `{"_embedded":{"payments":[{"id":"tr_new","createdAt":%q,"status":"paid"},{"id":"tr_recent","createdAt":%q,"status":"paid"},{"id":"tr_old","createdAt":%q,"status":"paid"}]},"_links":{"next":{"href":"?from=tr_deep"}}}`, stamp(0), stamp(-2), stamp(-30))
				} else {
					fmt.Fprintf(w, `{"_embedded":{"payments":[{"id":"tr_recent","createdAt":%q,"status":"pending"},{"id":"tr_old","createdAt":%q,"status":"paid"}]},"_links":{"next":{"href":"?from=tr_deep"}}}`, stamp(-2), stamp(-30))
				}
			case "tr_deep":
				deepReads.Add(1)
				fmt.Fprintf(w, `{"_embedded":{"payments":[{"id":"tr_deep","createdAt":%q,"status":"paid"}]},"_links":{}}`, stamp(-40))
			default:
				t.Errorf("unexpected cursor")
			}
		default:
			t.Errorf("unexpected Mollie path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	f := newFixture(t, "http://unused", "mollie", `{}`, plan{code: "pro"})
	f.store.connectors["conn-1"].ExcludedTables = []string{"captures", "chargebacks"}
	endpoints := connector.DefaultEndpoints()
	endpoints.Mollie = server.URL + "/v2"
	f.syncer.Catalog = connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})
	if res := f.run(t, "mollie-full"); res.Mode != model.ConnectorSyncFull || deepReads.Load() != 1 {
		t.Fatalf("initial mode = %s, deep reads = %d", res.Mode, deepReads.Load())
	}
	later.Store(true)
	if res := f.run(t, "mollie-change"); res.Mode != model.ConnectorSyncChanges || deepReads.Load() != 1 {
		t.Fatalf("incremental mode = %s, deep reads = %d", res.Mode, deepReads.Load())
	}
	var statuses = map[string]string{}
	for _, raw := range f.snapshotRows(t, "payments") {
		var row struct{ ID, Status string }
		if err := json.Unmarshal([]byte(raw), &row); err != nil {
			t.Fatal(err)
		}
		statuses[row.ID] = row.Status
	}
	if want := map[string]string{"tr_new": "paid", "tr_recent": "paid", "tr_old": "paid", "tr_deep": "paid"}; !reflect.DeepEqual(statuses, want) {
		t.Fatalf("payments snapshot: %v", statuses)
	}
}

// A token that reads only balances still follows their transactions: a change
// read stops at the replay window, and the daily full read brings in what
// Mollie listed out of order.
func TestMollieFollowsBalanceTransactions(t *testing.T) {
	now := time.Now().UTC()
	stamp := func(days int) string { return now.AddDate(0, 0, days).Format(time.RFC3339) }
	var later atomic.Bool
	var deepReads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/permissions":
			fmt.Fprint(w, `{"_embedded":{"permissions":[{"id":"balances.read","granted":true}]},"_links":{}}`)
		case "/v2/balances":
			amount := "1.00"
			if later.Load() {
				amount = "2.00"
			}
			fmt.Fprintf(w, `{"_embedded":{"balances":[{"id":"bal_a","availableAmount":{"value":%q,"currency":"EUR"}}]},"_links":{}}`, amount)
		case "/v2/balances/bal_a/transactions":
			if r.URL.Query().Get("from") == "baltr_deep" {
				deepReads.Add(1)
				late := ""
				if later.Load() {
					late = fmt.Sprintf(`,{"id":"baltr_late","createdAt":%q}`, stamp(0))
				}
				fmt.Fprintf(w, `{"_embedded":{"balance_transactions":[{"id":"baltr_deep","createdAt":%q}%s]},"_links":{}}`, stamp(-40), late)
				return
			}
			fresh := ""
			if later.Load() {
				fresh = fmt.Sprintf(`{"id":"baltr_new","createdAt":%q},`, stamp(0))
			}
			fmt.Fprintf(w, `{"_embedded":{"balance_transactions":[%s{"id":"baltr_old","createdAt":%q}]},"_links":{"next":{"href":"?from=baltr_deep"}}}`, fresh, stamp(-30))
		default:
			t.Errorf("unexpected Mollie path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	f := newFixture(t, "http://unused", "mollie", `{}`, plan{code: "pro"})
	f.syncer.Now = func() time.Time { return now }
	endpoints := connector.DefaultEndpoints()
	endpoints.Mollie = server.URL + "/v2"
	f.syncer.Catalog = connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})
	ids := func() []string {
		var out []string
		for _, raw := range f.snapshotRows(t, "balance_transactions") {
			var row struct{ ID string }
			if err := json.Unmarshal([]byte(raw), &row); err != nil {
				t.Fatal(err)
			}
			out = append(out, row.ID)
		}
		slices.Sort(out)
		return out
	}
	f.run(t, "mollie-full")
	if got := ids(); deepReads.Load() != 1 || !slices.Equal(got, []string{"baltr_deep", "baltr_old"}) {
		t.Fatalf("full read: %v, deep reads = %d", got, deepReads.Load())
	}
	later.Store(true)
	now = now.Add(time.Hour)
	res := f.run(t, "mollie-change")
	if res.Mode != model.ConnectorSyncChanges || deepReads.Load() != 1 || !slices.Equal(ids(), []string{"baltr_deep", "baltr_new", "baltr_old"}) ||
		!slices.Contains(res.Changed, "balances") {
		t.Fatalf("change read: %+v, %v, deep reads = %d", res, ids(), deepReads.Load())
	}
	now = now.Add(24 * time.Hour)
	f.run(t, "mollie-reconcile")
	if got := ids(); deepReads.Load() != 2 || !slices.Contains(got, "baltr_late") {
		t.Fatalf("daily full read: %v, deep reads = %d", got, deepReads.Load())
	}
}

func TestMollieFailedPageKeepsLastSnapshot(t *testing.T) {
	var fail atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v2/permissions":
			fmt.Fprint(w, `{"_embedded":{"permissions":[{"id":"settlements.read","granted":true}]},"_links":{}}`)
		case r.URL.Path == "/v2/settlements" && r.URL.Query().Get("from") == "":
			amount := "1.00"
			if fail.Load() {
				amount = "9.00"
			}
			fmt.Fprintf(w, `{"_embedded":{"settlements":[{"id":"stl_first","status":"paidout","amount":{"value":%q,"currency":"EUR"}}]},"_links":{"next":{"href":"?from=stl_last"}}}`, amount)
		case r.URL.Path == "/v2/settlements" && r.URL.Query().Get("from") == "stl_last":
			if fail.Load() {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			fmt.Fprint(w, `{"_embedded":{"settlements":[{"id":"stl_last","status":"paidout","amount":{"value":"2.00","currency":"EUR"}}]},"_links":{"next":null}}`)
		case r.URL.Path == "/v2/settlements/open" || r.URL.Path == "/v2/settlements/next":
			fmt.Fprint(w, `{"id":"stl_current","status":"pending","amount":{"value":"3.00","currency":"EUR"}}`)
		default:
			t.Errorf("unexpected Mollie read %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	f := newFixture(t, "http://unused", "mollie", `{}`, plan{code: "free"})
	endpoints := connector.DefaultEndpoints()
	endpoints.Mollie = server.URL + "/v2"
	f.syncer.Catalog = connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})
	f.run(t, "mollie-1")
	before := f.snapshotRows(t, "settlements")
	if len(before) != 2 {
		t.Fatalf("first snapshot: %v", before)
	}
	if res := f.run(t, "mollie-replay"); len(res.Changed) != 0 {
		t.Fatalf("unchanged data changed %v", res.Changed)
	}
	if got := f.snapshotRows(t, "settlements"); !reflect.DeepEqual(got, before) {
		t.Fatalf("replayed snapshot: %v", got)
	}
	fail.Store(true)
	if _, err := f.syncer.Run(context.Background(), newSync("mollie-failed")); err == nil {
		t.Fatal("sync accepted a failed page")
	}
	if got := f.snapshotRows(t, "settlements"); !reflect.DeepEqual(got, before) {
		t.Fatalf("published partial snapshot: %v", got)
	}
}

// A refused, limited or unavailable read of one optional list leaves its
// published rows. A missing scope or a refusal fails that table alone; a bad
// key, a rate limit or an outage ends the run, so later tables keep their rows too.
func TestMollieFailedOptionalListKeepsPublishedRows(t *testing.T) {
	lists := []struct{ table, path, embedded string }{
		{"disputes", "/v2/disputes", "disputes"},
		{"payouts", "/v2/payouts", "payouts"},
		{"unmatched_credit_transfers", "/v2/unmatched-credit-transfers", "unmatched-credit-transfers"},
	}
	for _, failing := range lists {
		// status 0 stands for a read scope taken from the token, -1 for a dropped connection.
		for _, status := range []int{-1, 0, http.StatusUnauthorized, http.StatusForbidden, http.StatusUnprocessableEntity, http.StatusTooManyRequests, http.StatusInternalServerError} {
			// The client's retries make a drop slow and it is not list-specific.
			if status < 0 && failing.table != "payouts" {
				continue
			}
			t.Run(fmt.Sprintf("%s/%d", failing.table, status), func(t *testing.T) {
				var later atomic.Bool
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					value := "1"
					if later.Load() {
						value = "2"
					}
					if r.URL.Path == "/v2/permissions" {
						scopes := `{"id":"balances.read","granted":true}`
						for _, l := range lists {
							if later.Load() && status == 0 && l == failing {
								continue
							}
							scopes += fmt.Sprintf(`,{"id":"%s.read","granted":true}`, strings.TrimPrefix(l.path, "/v2/"))
						}
						fmt.Fprintf(w, `{"_embedded":{"permissions":[%s]},"_links":{}}`, scopes)
						return
					}
					if r.URL.Path == "/v2/balances" {
						fmt.Fprintf(w, `{"_embedded":{"balances":[{"id":"bal_a","status":%q}]},"_links":{}}`, value)
						return
					}
					if r.URL.Path == "/v2/balances/bal_a/transactions" {
						fmt.Fprint(w, `{"_embedded":{"balance_transactions":[]},"_links":{}}`)
						return
					}
					for _, l := range lists {
						if r.URL.Path != l.path {
							continue
						}
						if later.Load() && l == failing && status != 0 {
							if status < 0 {
								panic(http.ErrAbortHandler)
							}
							// Longer than a sync waits, so the read is refused at once.
							w.Header().Set("Retry-After", "3600")
							w.WriteHeader(status)
							fmt.Fprint(w, `{"error":"synthetic"}`)
							return
						}
						fmt.Fprintf(w, `{"_embedded":{%q:[{"id":"row_a","status":%q}]},"_links":{}}`, l.embedded, value)
						return
					}
					t.Errorf("unexpected Mollie path %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}))
				defer server.Close()
				f := newFixture(t, "http://unused", "mollie", `{}`, plan{code: "pro"})
				endpoints := connector.DefaultEndpoints()
				endpoints.Mollie = server.URL + "/v2"
				f.syncer.Catalog = connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})
				f.run(t, "mollie-1")
				if res := f.run(t, "mollie-unchanged"); len(res.Changed) != 0 {
					t.Fatalf("unchanged data changed %v", res.Changed)
				}
				before := f.snapshotRows(t, failing.table)
				if len(before) != 1 {
					t.Fatalf("first snapshot: %v", before)
				}
				later.Store(true)
				if _, err := f.syncer.Run(context.Background(), newSync("mollie-2")); err == nil {
					t.Fatal("the failed read was not reported")
				}
				if got := f.snapshotRows(t, failing.table); !reflect.DeepEqual(got, before) {
					t.Fatalf("%s lost its published rows: %v", failing.table, got)
				}
				endsRun := status < 0 || status == http.StatusUnauthorized || status == http.StatusTooManyRequests || status == http.StatusInternalServerError
				want := map[string]string{"balances": "2"}
				after := false
				for _, l := range lists {
					switch {
					case l == failing:
						after = true
					case after && endsRun:
						want[l.table] = "1"
					default:
						want[l.table] = "2"
					}
				}
				for table, value := range want {
					if got := f.snapshotRows(t, table); len(got) != 1 || !strings.Contains(got[0], `"status":"`+value+`"`) {
						t.Errorf("%s: want status %s, published %v", table, value, got)
					}
				}
			})
		}
	}
}

// An optional list with a bad row id, page link or field shape fails alone:
// it keeps its published rows and the lists read after it publish.
func TestMollieUnreadableOptionalListFailsAlone(t *testing.T) {
	page := func(rows, next string) string {
		links := "{}"
		if next != "" {
			links = fmt.Sprintf(`{"next":{"href":%q}}`, next)
		}
		return fmt.Sprintf(`{"_embedded":{"disputes":[%s]},"_links":%s}`, rows, links)
	}
	transfers := func(ids string) string {
		return `{"_embedded":{"unmatched-credit-transfers":[{"id":"row_a","paymentIds":` + ids + `}]},"_links":{}}`
	}
	for name, bad := range map[string]struct{ first, second string }{
		"invalid id on the second page":   {page(`{"id":"row_a"}`, "?from=row_b"), page(`{"id":"../x"}`, "")},
		"invalid link on the second page": {page(`{"id":"row_a"}`, "?from=row_b"), page(`{"id":"row_b"}`, "https://other.example/v2/disputes?from=row_c")},
		"link without a cursor":           {page(`{"id":"row_a"}`, "?limit=1"), ""},
		"repeated page":                   {page(`{"id":"row_a"}`, "?from=row_b"), page(`{"id":"row_b"}`, "?from=row_b")},
		"amount as text":                  {page(`{"id":"row_a","amount":"15.00"}`, ""), ""},
		"amount value as a number":        {page(`{"id":"row_a","amount":{"value":15,"currency":"EUR"}}`, ""), ""},
		"amount value not numeric":        {page(`{"id":"row_a","amount":{"value":"x","currency":"EUR"}}`, ""), ""},
		"reason as text":                  {page(`{"id":"row_a","reason":"x"}`, ""), ""},
		"status as an object":             {page(`{"id":"row_a","status":{}}`, ""), ""},
		"amount value padded":             {page(`{"id":"row_a","amount":{"value":" 15 ","currency":"EUR"}}`, ""), ""},
		"amount value null as text":       {page(`{"id":"row_a","amount":{"value":"null","currency":"EUR"}}`, ""), ""},
		"amount value not finite":         {page(`{"id":"row_a","amount":{"value":"1e999","currency":"EUR"}}`, ""), ""},
		"null payment id":                 {transfers(`[null]`), ""},
	} {
		t.Run(name, func(t *testing.T) {
			table, path := "disputes", "/v2/disputes"
			good := page(`{"id":"row_a","amount":{"value":"9.00","currency":"EUR"}}`, "")
			if name == "null payment id" {
				table, path, good = "unmatched_credit_transfers", "/v2/unmatched-credit-transfers", transfers(`["tr_a"]`)
			}
			var later atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				value := "9.00"
				if later.Load() {
					value = "15.00"
				}
				switch r.URL.Path {
				case "/v2/permissions":
					fmt.Fprint(w, `{"_embedded":{"permissions":[{"id":"disputes.read","granted":true},{"id":"payouts.read","granted":true},{"id":"unmatched-credit-transfers.read","granted":true}]},"_links":{}}`)
				case path:
					switch {
					case !later.Load():
						fmt.Fprint(w, good)
					case r.URL.Query().Get("from") == "":
						fmt.Fprint(w, bad.first)
					default:
						fmt.Fprint(w, bad.second)
					}
				case "/v2/disputes":
					fmt.Fprint(w, page("", ""))
				case "/v2/unmatched-credit-transfers":
					fmt.Fprint(w, `{"_embedded":{"unmatched-credit-transfers":[]},"_links":{}}`)
				case "/v2/payouts":
					fmt.Fprintf(w, `{"_embedded":{"payouts":[{"id":"row_a","amount":{"value":%q,"currency":"EUR"}}]},"_links":{}}`, value)
				default:
					t.Errorf("unexpected Mollie path %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			f := newFixture(t, "http://unused", "mollie", `{}`, plan{code: "pro"})
			endpoints := connector.DefaultEndpoints()
			endpoints.Mollie = server.URL + "/v2"
			f.syncer.Catalog = connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})
			f.run(t, "mollie-1")
			before := f.snapshotRows(t, table)
			later.Store(true)
			if _, err := f.syncer.Run(context.Background(), newSync("mollie-2")); err == nil {
				t.Fatal("the unreadable list was not reported")
			}
			if got := f.snapshotRows(t, table); !reflect.DeepEqual(got, before) {
				t.Errorf("%s lost its published rows: %v", table, got)
			}
			if got := f.snapshotRows(t, "payouts"); len(got) != 1 || !strings.Contains(got[0], `"amount_value":15`) || !strings.Contains(got[0], `"amount_currency":"EUR"`) {
				t.Errorf("payouts did not publish: %v", got)
			}
			// Once the list is readable again, the next sync publishes it.
			later.Store(false)
			f.run(t, "mollie-3")
			if got := f.snapshotRows(t, table); !reflect.DeepEqual(got, before) {
				t.Errorf("%s did not publish again: %v", table, got)
			}
		})
	}
}

// Whatever list holds a row Mollie garbles fails alone, on a connection's
// first sync as in a change read: every other table syncs, the sync says
// which didn't, and a stored table keeps its rows until the list reads again.
func TestMollieOddRowFailsItsTableAlone(t *testing.T) {
	recent := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	settlement := `{"id":"stl_a","status":"paidout","settledAt":"` + recent + `","amount":{"value":"1.00","currency":"EUR"}}`
	lists := map[string]struct{ embedded, row string }{
		"/v2/settlements":                   {"settlements", settlement},
		"/v2/settlements/stl_a/payments":    {"payments", `{"id":"tr_a","profileId":"pfl_a"}`},
		"/v2/settlements/stl_a/captures":    {"captures", `{"id":"cpt_a","paymentId":"tr_a","_embedded":{"payment":{"id":"tr_a","method":"klarna"}}}`},
		"/v2/settlements/stl_a/refunds":     {"refunds", `{"id":"re_a","paymentId":"tr_a"}`},
		"/v2/settlements/stl_a/chargebacks": {"chargebacks", `{"id":"chb_a","paymentId":"tr_a"}`},
		"/v2/payments":                      {"payments", `{"id":"tr_a","profileId":"pfl_a","captureMode":"manual","createdAt":"` + recent + `"}`},
		"/v2/payments/tr_a/captures":        {"captures", `{"id":"cpt_a","paymentId":"tr_a"}`},
		"/v2/refunds":                       {"refunds", `{"id":"re_a","profileId":"pfl_a","createdAt":"` + recent + `"}`},
		"/v2/chargebacks":                   {"chargebacks", `{"id":"chb_a","profileId":"pfl_a","createdAt":"` + recent + `"}`},
		"/v2/balances":                      {"balances", `{"id":"bal_a"}`},
		"/v2/balances/bal_a/transactions":   {"balance_transactions", `{"id":"baltr_a","createdAt":"` + recent + `"}`},
		"/v2/invoices":                      {"invoices", `{"id":"inv_a"}`},
		"/v2/disputes":                      {"disputes", `{"id":"dsp_a"}`},
	}
	all := []string{"settlements", "current_settlements", "settlement_payments", "settlement_captures", "settlement_refunds", "settlement_chargebacks",
		"payments", "captures", "refunds", "chargebacks", "balances", "balance_transactions", "invoices", "disputes"}
	for _, c := range []struct {
		table, path, row string
		first            bool // fails from the first sync on, too
	}{
		{"settlement_payments", "/v2/settlements/stl_a/payments", `{"id":"tr_a","profileId":"pfl_a","settlementId":"stl_other"}`, true},
		{"settlement_captures", "/v2/settlements/stl_a/captures", `{"id":"cpt_a","paymentId":"../x"}`, true},
		{"settlement_captures", "/v2/settlements/stl_a/captures", `{"id":"cpt_a","paymentId":"tr_a","_embedded":{"payment":{"id":"tr_b"}}}`, true},
		{"settlement_refunds", "/v2/settlements/stl_a/refunds", `{"id":"re_a","amount":"1.00"}`, true},
		{"settlement_chargebacks", "/v2/settlements/stl_a/chargebacks", `{"id":"chb_a","reason":"x"}`, true},
		{"captures", "/v2/payments/tr_a/captures", `{"id":"cpt_a","status":{}}`, true},
		{"refunds", "/v2/refunds", `{"id":"re_a","profileId":"pfl_other","createdAt":"` + recent + `"}`, true},
		{"chargebacks", "/v2/chargebacks", `{"id":"../x"}`, true},
		{"invoices", "/v2/invoices", `{"id":"inv_a","netAmount":"1.00"}`, true},
		{"payments", "/v2/payments", `{"id":"tr_a","profileId":"pfl_a","captureMode":"manual","amount":"1.00","createdAt":"` + recent + `"}`, false},
		{"balance_transactions", "/v2/balances/bal_a/transactions", `{"id":"baltr_a","context":"x","createdAt":"` + recent + `"}`, false},
	} {
		for _, first := range []bool{true, false} {
			if first && !c.first {
				continue
			}
			t.Run(fmt.Sprintf("%s first %v", c.row, first), func(t *testing.T) {
				var odd atomic.Bool
				odd.Store(first)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch list, ok := lists[r.URL.Path]; {
					case r.URL.Path == "/v2/permissions":
						fmt.Fprint(w, `{"_embedded":{"permissions":[{"id":"payments.read","granted":true},{"id":"profiles.read","granted":true},{"id":"settlements.read","granted":true},`+
							`{"id":"refunds.read","granted":true},{"id":"balances.read","granted":true},{"id":"invoices.read","granted":true},{"id":"disputes.read","granted":true}]},"_links":{}}`)
					case r.URL.Path == "/v2/profiles":
						fmt.Fprint(w, `{"_embedded":{"profiles":[{"id":"pfl_a"}]},"_links":{}}`)
					case r.URL.Path == "/v2/settlements/open" || r.URL.Path == "/v2/settlements/next":
						fmt.Fprint(w, settlement)
					case !ok:
						t.Errorf("unexpected Mollie path %s", r.URL.Path)
						w.WriteHeader(http.StatusNotFound)
					case odd.Load() && r.URL.Path == c.path:
						fmt.Fprintf(w, `{"_embedded":{%q:[%s]},"_links":{}}`, list.embedded, c.row)
					default:
						fmt.Fprintf(w, `{"_embedded":{%q:[%s]},"_links":{}}`, list.embedded, list.row)
					}
				}))
				defer server.Close()
				f := newFixture(t, "http://unused", "mollie", `{}`, plan{code: "pro"})
				endpoints := connector.DefaultEndpoints()
				endpoints.Mollie = server.URL + "/v2"
				f.syncer.Catalog = connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})
				if !first {
					f.run(t, "mollie-1")
					odd.Store(true)
				}
				_, err := f.syncer.Run(context.Background(), newSync("mollie-odd"))
				var failure *Failure
				if !errors.As(err, &failure) || !failure.TablesFailed || !strings.HasPrefix(failure.Message, "table "+c.table+" can't be synced: Mollie returned ") {
					t.Fatalf("the sync = %v", err)
				}
				for _, table := range all {
					stored := f.store.tables[table]
					switch {
					case table == c.table && first && stored != nil:
						t.Errorf("%s was published from a list that can't be read", table)
					case table == c.table && first:
					case stored == nil || stored.RowCount != 1:
						t.Errorf("%s holds %+v", table, stored)
					}
				}
				// Once the row is right again the table is in, and followed.
				odd.Store(false)
				f.run(t, "mollie-again")
				if stored := f.store.tables[c.table]; stored == nil || stored.RowCount != 1 {
					t.Errorf("%s holds %+v", c.table, stored)
				}
				if res := f.run(t, "mollie-after"); res.Mode != model.ConnectorSyncChanges {
					t.Errorf("the next sync reads %s", res.Mode)
				}
			})
		}
	}
}
