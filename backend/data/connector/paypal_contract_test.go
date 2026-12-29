package connector

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPayPalOptionalReporting(t *testing.T) {
	for _, details := range []bool{false, true} {
		t.Run(fmt.Sprint(details), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/reporting/transactions":
					if got := r.URL.Query().Get("fields"); got != "transaction_info,cart_info,incentive_info" {
						t.Errorf("fields = %q", got)
					}
					extra, cart := "", ""
					if details {
						extra = `,"discount_amount":{"value":".25","currency_code":"USD"}`
						cart = `,"cart_info":{"item_details":[{"item_code":"A","item_quantity":"2","item_name":"kept-name"},{"item_code":"B","item_quantity":"1","invoice_number":"kept-invoice"}]}`
					}
					_, _ = fmt.Fprintf(w, `{"page":1,"total_pages":1,"total_items":1,"transaction_details":[{"transaction_info":{"transaction_id":"TX","transaction_event_code":"T0000","transaction_updated_date":"2026-01-03T00:00:00Z","transaction_amount":{"value":"8.50","currency_code":"USD"}%s}%s,"payer_info":{"email_address":"omit-email","account_id":"omit-buyer"}}]}`, extra, cart)
				case paypalDisputePath + "/TEST":
					extra := ""
					if details {
						extra = `,"seller_response_due_date":"2026-01-09T01:00:00+01:00","fund_movements":[{"party":"SELLER","amount":{"value":"8.50","currency_code":"USD"},"initiated_time":"2026-01-04T00:00:00Z","type":"HOLD","reason":"DISPUTE"},{"party":"SELLER","type":"RELEASE"}]`
					}
					_, _ = fmt.Fprintf(w, `{"dispute_id":"TEST","create_time":"2026-01-04T00:00:00Z","update_time":"2026-01-04T00:00:00Z","status":"OPEN","reason":"OTHER","disputed_transactions":[{"seller_transaction_id":"TX","buyer_transaction_id":"BUY-TX","buyer":{"email":"omit-email","payer_id":"omit-payer"}}]%s}`, extra)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			k := &paypalKind{base: server.URL, http: server.Client()}
			auth := &paypalAuth{}
			start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			var previous []byte
			for range 2 {
				var transactions []map[string]any
				err := k.transactionWindow(t.Context(), PayPalSettings{StartDate: start.Format(time.RFC3339), EndDate: start.AddDate(0, 0, 7).Format(time.RFC3339)}, auth, func(row map[string]any) error {
					transactions = append(transactions, row)
					return nil
				}, nil, make(map[[2]string]string))
				if err != nil || len(transactions) != 1 || transactions[0]["amount"] != json.Number("8.50") {
					t.Fatalf("expected one unchanged transaction total: %v, %v", transactions, err)
				}
				dispute, err := k.dispute(t.Context(), auth, "TEST")
				if err != nil {
					t.Fatal(err)
				}
				encoded, err := json.Marshal([]map[string]any{transactions[0], dispute})
				if err != nil {
					t.Fatal(err)
				}
				if previous != nil && string(previous) != string(encoded) {
					t.Fatalf("replay changed rows: %s", encoded)
				}
				previous = encoded
				if strings.Contains(string(encoded), "omit-") {
					t.Fatalf("projected data outside the allowlist: %s", encoded)
				}
				want := []string{`"discount_amount":null`, `"cart_items":null`, `"seller_response_due_date":null`, `"fund_movements":null`}
				if details {
					want = []string{`"discount_amount":0.25`, `"discount_currency_code":"USD"`, `"cart_items":[{"item_code":"A","item_name":"kept-name","item_quantity":"2"},{"invoice_number":"kept-invoice","item_code":"B","item_quantity":"1"}]`, `"seller_response_due_date":"2026-01-09T00:00:00Z"`, `"fund_movements":[{"amount":8.50,"currency_code":"USD","initiated_time":"2026-01-04T00:00:00Z","party":"SELLER","reason":"DISPUTE","type":"HOLD"},{"party":"SELLER","type":"RELEASE"}]`}
				}
				for _, field := range want {
					if !strings.Contains(string(encoded), field) {
						t.Errorf("missing %s in %s", field, encoded)
					}
				}
			}
		})
	}
}

// Every branch of the allowlists, with payer data and free text beside it.
func TestPayPalOptionalFields(t *testing.T) {
	const money = `{"currency_code":"USD","value":".25","note":"omit-note"}`
	transaction := strings.ReplaceAll(`{
		"transaction_info":{"bank_reference_id":"BANK","instrument_type":"CARD","instrument_sub_type":"SUB","payment_method_type":"PAY",
			"protection_eligibility":"01","custom_field":"REF","payment_tracking_id":"TRACK","credit_term":"3 months","annual_percentage_rate":"1.5",
			"sales_tax_amount":$,"shipping_amount":$,"shipping_discount_amount":$,"shipping_tax_amount":$,"insurance_amount":$,
			"tip_amount":$,"other_amount":$,"credit_transactional_fee":$,"credit_promotional_fee":$,
			"transaction_subject":"omit-subject","transaction_note":"omit-note"},
		"cart_info":{"paypal_invoice_id":"INV","tax_inclusive":true,"item_details":[{"item_unit_price":$,"item_amount":$,
			"adjustment_amount":$,"discount_amount":$,"tax_percentage":"19","tax_amounts":[{"tax_amount":$,"tax_name":"omit-tax"}],
			"total_item_amount":$,"item_description":"omit-description","checkout_options":[{"checkout_option_value":"omit-option"}]}]},
		"incentive_info":{"incentive_details":[{"incentive_type":"COUPON","incentive_code":"CODE","incentive_program_code":"PROG","incentive_amount":$}]},
		"payer_info":{"email_address":"omit-email"},"shipping_info":{"name":"omit-name"}}`, "$", money)
	dispute := strings.ReplaceAll(`{
		"dispute_id":"TEST","buyer_response_due_date":"2026-01-09T01:00:00+01:00","external_reason_code":"X1",
		"dispute_outcome":{"outcome_reason":"WHY"},
		"adjudications":[{"type":"PAYOUT","adjudication_time":"t","reason":"r","dispute_life_cycle_stage":"s"}],
		"messages":[{"posted_by":"BUYER","time_posted":"t","content":"omit-content","documents":[{"name":"omit-doc"}]}],
		"supporting_info":[{"source":"SRC","notes":"omit-notes","documents":[{"name":"omit-doc"}]}],
		"allowed_response_options":{"accept_claim":{"accept_claim_types":["REFUND"]}},
		"offer":{"offer_type":"REFUND","seller_offered_amount":$,"history":[{"actor":"SELLER","offer_amount":$,"notes":"omit-notes"}]},
		"refund_details":{"allowed_refund_amount":$,"transactions":[{"id":"R1","gross_amount":$}]},
		"disputed_transactions":[{"seller_transaction_id":"TX","custom":"C","gross_amount":$,"buyer":{"name":"omit-name"},
			"seller":{"email":"omit-email"},"items":[{"item_id":"I","dispute_amount":$,"notes":"omit-notes"}]}],
		"evidences":[{"evidence_type":"PROOF","notes":"omit-notes","documents":[{"name":"omit-doc"}],
			"evidence_info":{"refund_ids":["R1"],"tracking_info":[{"carrier_name":"UPS","tracking_number":"1Z"}]}}],
		"extensions":{"merchant_contacted":true,"reported_source":{"email":"omit-object"},
			"billing_dispute_properties":{"duplicate_transaction":{"original_transaction":{"invoice_number":"OLD","buyer":{"email":"omit-email"}}},
				"payment_by_other_means":{"payment_method":"CASH","payment_instrument_suffix":"omit-suffix"}},
			"merchandize_dispute_properties":{"product_details":{"sub_reasons":["A","B"],"description":"omit-description"},
				"service_details":{"note":"omit-note","service_started":false}}},
		"communication_details":{"email":"omit-email","note":"omit-note"}}`, "$", money)

	var detail, raw map[string]any
	if paypalDecode([]byte(transaction), &detail) != nil || paypalDecode([]byte(dispute), &raw) != nil {
		t.Fatal("invalid fixture")
	}
	row, disputed := map[string]any{}, map[string]any{}
	paypalTransactionExtra(detail, row)
	paypalDisputeExtra(raw, disputed)
	for _, table := range []struct {
		columns []Column
		got     map[string]any
	}{{paypalTransactionExtraColumns(), row}, {paypalDisputeExtraColumns(), disputed}} {
		columns, got := table.columns, table.got
		for _, c := range columns {
			if c.Name != "discount_amount" && c.Name != "discount_currency_code" && got[c.Name] == nil {
				t.Errorf("column %s was not filled", c.Name)
			}
		}
		if len(got) != len(columns) {
			t.Errorf("%d values for %d columns", len(got), len(columns))
		}
	}
	encoded, err := json.Marshal([]any{row, disputed})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "omit-") {
		t.Fatalf("kept data outside the allowlist: %s", encoded)
	}
	for _, want := range []string{`"sales_tax_amount":0.25`, `"tax_amounts":[{"tax_amount":{"currency_code":"USD","value":".25"}}]`,
		`"sub_reasons":["A","B"]`, `"service_started":false`, `"refund_ids":["R1"]`, `"buyer_response_due_date":"2026-01-09T00:00:00Z"`} {
		if !strings.Contains(string(encoded), want) {
			t.Errorf("missing %s in %s", want, encoded)
		}
	}
}

// PayPal's summary endpoints require a locale.
func TestPayPalSummariesSendLocale(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("locale") == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"currencies":[],"summaries":[],"balance_summary":{},"net_activity":{}}`)
	}))
	defer server.Close()
	k := &paypalKind{base: server.URL, http: server.Client()}
	for _, name := range []string{paypalBalanceSummary, paypalDailySummary} {
		if _, err := k.report(t.Context(), &paypalAuth{}, name, "2026-01-01", "2026-01-31"); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A start PayPal still serves is read as entered, to the hour.
func TestPayPalKeepsAServedStart(t *testing.T) {
	start := time.Now().UTC().AddDate(-3, 0, 0).Add(6 * time.Hour).Truncate(time.Second)
	got, _, err := PayPalSettings{StartDate: start.Format(time.RFC3339)}.window()
	if err != nil || !got.Equal(start) {
		t.Fatalf("start = %v, want %v, err = %v", got, start, err)
	}
}

func TestPayPalNamesAnAgedEndDate(t *testing.T) {
	old := time.Now().UTC().AddDate(-4, 0, 0).Truncate(time.Second)
	_, _, err := PayPalSettings{StartDate: old.Format(time.RFC3339), EndDate: old.AddDate(0, 1, 0).Format(time.RFC3339)}.window()
	if err == nil || !strings.Contains(err.Error(), "older than the three years") {
		t.Fatalf("err = %v", err)
	}
}

// A summary that fails for no named reason is left out alone.
func TestPayPalSummaryFailsAlone(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/oauth2/token":
			_, _ = io.WriteString(w, `{"access_token":"synthetic"}`)
		case "/v1/reporting/get-daily-summary":
			w.WriteHeader(http.StatusNotFound)
		case "/v1/reporting/get-balance-net-summary":
			_, _ = io.WriteString(w, `{"balance_summary":{},"net_activity":{}}`)
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer server.Close()
	k := &paypalKind{base: server.URL, http: server.Client()}
	settings, _ := json.Marshal(PayPalSettings{ClientID: "id", StartDate: time.Now().UTC().AddDate(0, -2, 0).Format(time.RFC3339)})
	d, err := k.Discover(t.Context(), Source{Settings: settings, Secret: "s"})
	if err != nil || len(d.Tables) != 1 || d.Tables[0].Name != paypalBalanceSummary || !slices.Equal(d.Passing, []string{paypalDailySummary}) {
		t.Fatalf("tables = %v, passing = %v, err = %v", d.Tables, d.Passing, err)
	}
}

// The seller dispute read is bounded to what PayPal serves, whatever the history
// start, and a stored dispute created before that cut is kept.
func TestPayPalClampsTheDisputeStart(t *testing.T) {
	cut := time.Now().UTC().AddDate(0, 0, -180)
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/oauth2/token":
			_, _ = io.WriteString(w, `{"access_token":"synthetic"}`)
		case paypalDisputePath:
			calls++
			after, err := time.Parse(time.RFC3339, r.URL.Query().Get("create_time_after"))
			before, err2 := time.Parse(time.RFC3339, r.URL.Query().Get("create_time_before"))
			if err != nil || err2 != nil || after.Before(cut) || !before.After(after) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = io.WriteString(w, `{"items":[],"links":[]}`)
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer server.Close()
	k := &paypalKind{base: server.URL, http: server.Client()}
	start := time.Now().UTC().AddDate(-2, 0, 0)
	for _, end := range []string{"", start.AddDate(0, 1, 0).Format(time.RFC3339)} {
		settings, _ := json.Marshal(PayPalSettings{ClientID: "id", StartDate: start.Format(time.RFC3339), EndDate: end})
		d, err := k.Discover(t.Context(), Source{Settings: settings, Secret: "s"})
		if err != nil || !slices.ContainsFunc(d.Tables, func(t Table) bool { return t.Name == paypalDisputes }) {
			t.Fatalf("end %q: tables = %v, unavailable = %v, err = %v", end, d.Tables, d.Unavailable, err)
		}
	}
	sink := &rowSink{}
	if err := k.disputes(t.Context(), &paypalAuth{}, start, time.Now().UTC(), sink); err != nil {
		t.Fatal(err)
	}
	kept := fmt.Sprint("before ", time.Now().UTC().AddDate(0, 0, -179).Format(time.DateOnly), " create_time")
	if sink.window != kept {
		t.Fatalf("kept %q, want %q", sink.window, kept)
	}
	// An end date older than the cut leaves nothing PayPal serves to ask for.
	calls, sink = 0, &rowSink{}
	if err := k.disputes(t.Context(), &paypalAuth{}, start, start.AddDate(0, 1, 0), sink); err != nil || calls != 0 || sink.window != kept {
		t.Fatalf("calls = %d, kept %q, err = %v", calls, sink.window, err)
	}
}

// PayPal's money pattern allows forms that are no JSON numbers.
func TestPayPalMoneyForms(t *testing.T) {
	for in, want := range map[string]string{".25": "0.25", "-.5": "-0.5", "007.10": "7.10", "0": "0", "-12": "-12"} {
		var m paypalMoney
		if err := json.Unmarshal([]byte(`{"value":"`+in+`","currency_code":"USD"}`), &m); err != nil || !m.valid() || m.Value != want {
			t.Errorf("%q = %q, %v", in, m.Value, err)
		}
	}
	for _, in := range []string{"", ".", "1.", "1e3", "a"} {
		var m paypalMoney
		if err := json.Unmarshal([]byte(`{"value":"`+in+`","currency_code":"USD"}`), &m); err != nil || m.valid() {
			t.Errorf("%q was taken", in)
		}
	}
}

// A token that runs out mid-read is replaced once and its request sent again;
// only the app's own credentials, or a fresh token, refused is permanent.
func TestPayPalRenewsAnExpiredToken(t *testing.T) {
	for _, c := range []struct {
		name       string
		good       string // the token reads take after the first
		issued     int    // tokens PayPal issues before it refuses the app
		ok         bool
		wantTokens int
	}{
		{name: "expired", good: "token-2", issued: 2, ok: true, wantTokens: 2},
		{name: "fresh token refused", good: "none", issued: 9, wantTokens: 2},
		{name: "app revoked", good: "token-2", issued: 1, wantTokens: 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			var tokens int
			var reads []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/oauth2/token" {
					if tokens++; tokens > c.issued {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					_, _ = fmt.Fprintf(w, `{"access_token":"token-%d"}`, tokens)
					return
				}
				reads = append(reads, r.URL.Query().Get("as_of_time"))
				if bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "); bearer != c.good && (bearer != "token-1" || len(reads) > 1) {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				_, _ = fmt.Fprintf(w, `{"as_of_time":%q,"balances":[{"currency":"USD","total_balance":{"currency_code":"USD","value":"1"}}]}`, r.URL.Query().Get("as_of_time"))
			}))
			defer server.Close()
			k := &paypalKind{base: server.URL, http: server.Client()}
			end := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -1)
			settings, _ := json.Marshal(PayPalSettings{ClientID: "id", StartDate: end.AddDate(0, 0, -3).Format(time.RFC3339), EndDate: end.Format(time.RFC3339)})
			w := &rowSink{}
			_, err := k.Sync(t.Context(), Source{Settings: settings, Secret: "s"}, Table{Name: paypalBalances}, w)
			var auth *AuthError
			if tokens != c.wantTokens || c.ok != (err == nil) || !c.ok && !errors.As(err, &auth) {
				t.Fatalf("tokens = %d, reads = %v, err = %v", tokens, reads, err)
			}
			if c.ok && (len(w.rows) != 4 || len(reads) != 5 || reads[1] != reads[2]) {
				t.Fatalf("rows = %d, reads = %v", len(w.rows), reads)
			}
		})
	}
}
