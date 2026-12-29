package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"
)

type mollieTestRows struct{ rows []map[string]any }

func (w *mollieTestRows) Write(row map[string]any) error {
	w.rows = append(w.rows, row)
	return nil
}

func (w *mollieTestRows) WriteJSON(row []byte) error {
	var v map[string]any
	if err := json.Unmarshal(row, &v); err != nil {
		return err
	}
	return w.Write(v)
}

func TestMollieReadsEachPaymentProfile(t *testing.T) {
	ctx := context.Background()
	foreign := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/permissions":
			fmt.Fprint(w, `{"_embedded":{"permissions":[{"id":"payments.read","granted":true},{"id":"profiles.read","granted":true},{"id":"settlements.read","granted":true}]},"_links":{}}`)
		case "/v2/profiles":
			fmt.Fprint(w, `{"_embedded":{"profiles":[{"id":"pfl_a"},{"id":"pfl_b"}]},"_links":{"next":null}}`)
		case "/v2/payments":
			p := r.URL.Query().Get("profileId")
			if p != "pfl_a" && p != "pfl_b" {
				w.WriteHeader(http.StatusUnprocessableEntity)
				return
			}
			captureMode := ""
			if p == "pfl_a" {
				captureMode = `,"captureMode":"manual"`
			}
			fmt.Fprintf(w, `{"_embedded":{"payments":[{"id":"tr_%s","profileId":%q,"method":"creditcard","amountRefunded":{"value":"0.75","currency":"EUR"}%s}]},"_links":{"next":null}}`, p, p, captureMode)
		case "/v2/settlements":
			fmt.Fprint(w, `{"_embedded":{"settlements":[{"id":"stl_a"}]},"_links":{"next":null}}`)
		case "/v2/settlements/stl_a/payments":
			fmt.Fprintf(w, `{"_embedded":{"payments":[{"id":"tr_a","profileId":"pfl_a"},{"id":"tr_b","profileId":"pfl_b"}%s]},"_links":{"next":null}}`, map[bool]string{true: `,{"id":"tr_c","profileId":"pfl_c"}`}[foreign])
		case "/v2/payments/tr_pfl_a/captures":
			fmt.Fprint(w, `{"_embedded":{"captures":[{"id":"cpt_a","paymentId":"tr_pfl_a","amount":{"value":"1.00","currency":"EUR"}}]},"_links":{"next":null}}`)
		default:
			t.Errorf("unexpected Mollie path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	k := kindOf(t, NewCatalog(Endpoints{Mollie: server.URL + "/v2"}, Guard{AllowPrivate: true}, S3Options{}, EventsOptions{}), "mollie")
	src := Source{Secret: "synthetic"}
	d, err := k.Discover(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	tables := map[string]Table{}
	for _, table := range d.Tables {
		tables[table.Name] = table
	}
	payments := new(mollieTestRows)
	if _, err := k.Sync(ctx, src, tables["payments"], payments); err != nil {
		t.Fatal(err)
	}
	if len(payments.rows) != 2 || payments.rows[0]["profile_id"] != "pfl_a" || payments.rows[1]["profile_id"] != "pfl_b" ||
		payments.rows[0]["amount_refunded_value"] != json.Number("0.75") || payments.rows[0]["amount_refunded_currency"] != "EUR" {
		t.Fatalf("payments: %#v", payments.rows)
	}
	settled := new(mollieTestRows)
	if _, err := k.Sync(ctx, src, tables["settlement_payments"], settled); err != nil {
		t.Fatal(err)
	}
	if len(settled.rows) != 2 || settled.rows[0]["id"] != "tr_a" || settled.rows[0]["profile_id"] != "pfl_a" ||
		settled.rows[1]["id"] != "tr_b" || settled.rows[1]["profile_id"] != "pfl_b" {
		t.Fatalf("settlement payments: %#v", settled.rows)
	}
	// A row of a profile the token doesn't list has no pass of its own.
	foreign = true
	if _, err := k.Sync(ctx, src, tables["settlement_payments"], new(mollieTestRows)); err == nil {
		t.Fatal("settlement payment of an unlisted profile was dropped")
	}
	foreign = false
	captures := new(mollieTestRows)
	if _, err := k.Sync(ctx, src, tables["captures"], captures); err != nil {
		t.Fatal(err)
	}
	if len(captures.rows) != 1 || captures.rows[0]["payment_id"] != "tr_pfl_a" {
		t.Fatalf("captures: %#v", captures.rows)
	}
}

func TestMollieSettlementRead(t *testing.T) {
	ctx := context.Background()
	failNext := false
	paid := false
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.URL.Path)
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer synthetic" {
			t.Errorf("unexpected method or authorization at %s", r.URL.Path)
		}
		page := func(key, rows, next string) {
			fmt.Fprintf(w, `{"_embedded":{"%s":[%s]},"_links":{"next":%s}}`, key, rows, next)
		}
		switch r.URL.Path {
		case "/v2/permissions":
			page("permissions", `{"id":"settlements.read","granted":true},{"id":"payments.read","granted":true},{"id":"refunds.read","granted":false},{"id":"balances.read","granted":true}`, "null")
		case "/v2/settlements":
			switch r.URL.Query().Get("from") {
			case "":
				page("settlements", `{"id":"stl_first","status":"paidout","balanceId":"bal_a","amount":{"value":"20.00","currency":"EUR"}}`, `{"href":"?from=stl_last&limit=2"}`)
			case "stl_last":
				if failNext {
					http.Error(w, "permission changed", http.StatusForbidden)
					return
				}
				page("settlements", `{"id":"stl_last","status":"paidout","amount":{"value":"11.00","currency":"EUR"}}`, "null")
			default:
				t.Errorf("unexpected cursor")
			}
		case "/v2/settlements/open", "/v2/settlements/next":
			if paid && r.URL.Path == "/v2/settlements/next" {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			fmt.Fprint(w, `{"id":"stl_last","status":"pending","amount":{"value":"11.00","currency":"EUR"}}`)
		case "/v2/settlements/stl_last/chargebacks":
			page("chargebacks", "", "null")
		case "/v2/settlements/stl_first/chargebacks":
			page("chargebacks", `{"id":"chb_a","paymentId":"tr_k","reason":{"code":"AC01","description":"Account identifier incorrect"},"reversedAt":"2026-03-21T09:13:37+00:00","amount":{"value":"6.01","currency":"EUR"}}`, "null")
		case "/v2/balances":
			page("balances", `{"id":"bal_a","availableAmount":{"value":"19.40","currency":"EUR"},"pendingAmount":{"value":"0.00","currency":"EUR"}}`, "null")
		case "/v2/balances/bal_a/transactions":
			page("balance_transactions", `{"id":"baltr_a","type":"capture","resultAmount":{"value":"5.99","currency":"EUR"},"initialAmount":{"value":"6.01","currency":"EUR"},"context":{"paymentId":"tr_k","captureId":"cpt_1"}}`, "null")
		case "/v2/settlements/stl_first/captures":
			if got := r.URL.Query().Get("embed"); got != "payment" {
				t.Errorf("embed = %q", got)
			}
			page("captures", `{"id":"cpt_1","paymentId":"tr_k","amount":{"value":"6.01","currency":"EUR"}},{"id":"cpt_2","paymentId":"tr_k","amount":null},{"id":"cpt_3","paymentId":"tr_c","amount":{"value":"7.97","currency":"EUR"},"_embedded":{"payment":{"id":"tr_c","method":"creditcard","amount":{"value":"50.00","currency":"EUR"}}}}`, "null")
		case "/v2/settlements/stl_last/captures":
			page("captures", "", "null")
		case "/v2/payments/tr_k":
			fmt.Fprint(w, `{"id":"tr_k","method":"klarna","amount":{"value":"100.00","currency":"EUR"}}`)
		default:
			t.Errorf("unexpected read %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	k := kindOf(t, NewCatalog(Endpoints{Mollie: server.URL + "/v2"}, Guard{AllowPrivate: true}, S3Options{}, EventsOptions{}), "mollie")
	src := Source{Secret: "synthetic"}
	var err error
	src.Settings, err = k.Prepare(src)
	if err != nil {
		t.Fatal(err)
	}
	d, err := k.Discover(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	tables := map[string]Table{}
	for _, table := range d.Tables {
		tables[table.Name] = table
	}
	if _, ok := tables["refunds"]; ok {
		t.Fatal("advertised a table without refunds.read")
	}
	read := func(name string) []map[string]any {
		t.Helper()
		w := new(mollieTestRows)
		if _, err := k.Sync(ctx, src, tables[name], w); err != nil {
			t.Fatal(err)
		}
		return w.rows
	}
	rows := read("settlements")
	if len(rows) != 2 || rows[1]["id"] != "stl_last" || rows[1]["amount_value"] != json.Number("11.00") {
		t.Fatalf("settlements: %#v", rows)
	}
	if tx := read("balance_transactions"); len(tx) != 1 || tx[0]["balance_id"] != "bal_a" ||
		tx[0]["capture_id"] != "cpt_1" || tx[0]["payment_id"] != "tr_k" ||
		tx[0]["initial_amount_value"] != json.Number("6.01") || tx[0]["result_amount_value"] != json.Number("5.99") {
		t.Fatalf("balance transactions: %#v", tx)
	}
	for range 2 {
		start := len(seen)
		captures := read("settlement_captures")
		var pairs []any
		for _, row := range captures {
			pairs = append(pairs, row["method"], row["amount_value"])
		}
		if want := []any{"klarna", json.Number("6.01"), "klarna", nil, "creditcard", json.Number("7.97")}; !reflect.DeepEqual(pairs, want) {
			t.Fatalf("captures: %#v", captures)
		}
		var payments []string
		for _, path := range seen[start:] {
			if path == "/v2/payments/tr_k" || path == "/v2/payments/tr_c" {
				payments = append(payments, path)
			}
		}
		if want := []string{"/v2/payments/tr_k"}; !reflect.DeepEqual(payments, want) {
			t.Fatalf("payment requests: %v", payments)
		}
	}
	if chargebacks := read("settlement_chargebacks"); len(chargebacks) != 1 ||
		chargebacks[0]["reversed_at"] != "2026-03-21T09:13:37+00:00" || chargebacks[0]["reason_code"] != "AC01" ||
		chargebacks[0]["reason_description"] != "Account identifier incorrect" {
		t.Fatalf("chargeback reversal: %#v", chargebacks)
	}
	current := read("current_settlements")
	if len(current) != 1 || current[0]["id"] != "stl_last" || current[0]["observation"] != "open,next" {
		t.Fatalf("overlap: %#v", current)
	}
	paid = true
	if current := read("current_settlements"); len(current) != 1 || current[0]["observation"] != "open" {
		t.Fatalf("transition: %#v", current)
	}
	failNext = true
	if _, err := k.Sync(ctx, src, tables["settlements"], new(mollieTestRows)); err == nil {
		t.Fatal("later page permission failure accepted")
	}
}

func TestMollieReadsOwnScopeStreams(t *testing.T) {
	ctx := context.Background()
	rows := map[string][2]string{
		"/v2/disputes":                   {"disputes", `{"id":"dsp_a","paymentId":"tr_a","responseDueBefore":"2026-01-09T00:00:00Z","reason":{"code":"4855"}}`},
		"/v2/payouts":                    {"payouts", `{"id":"payout_a","balanceId":"bal_a","completedAt":"2026-01-09T00:00:00Z","description":"x"}`},
		"/v2/sales-invoices":             {"invoices", `{"id":"invoice_a","isEInvoice":false,"totalAmount":{"value":"1.20","currency":"EUR"},"recipient":{"email":"x"}}`},
		"/v2/unmatched-credit-transfers": {"unmatched-credit-transfers", `{"id":"uct_a","paymentIds":["tr_a"],"source":{"format":"iban","iban":"x"}}`},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/permissions" {
			fmt.Fprint(w, `{"_embedded":{"permissions":[{"id":"disputes.read","granted":true},{"id":"payouts.read","granted":true},{"id":"sales-invoices.read","granted":true},{"id":"unmatched-credit-transfers.read","granted":true}]},"_links":{}}`)
			return
		}
		row, ok := rows[r.URL.Path]
		if !ok {
			t.Errorf("unexpected Mollie path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fmt.Fprintf(w, `{"_embedded":{%q:[%s]},"_links":{"next":null}}`, row[0], row[1])
	}))
	defer server.Close()
	k := kindOf(t, NewCatalog(Endpoints{Mollie: server.URL + "/v2"}, Guard{AllowPrivate: true}, S3Options{}, EventsOptions{}), "mollie")
	src := Source{Secret: "synthetic"}
	d, err := k.Discover(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]map[string]any{}
	for _, table := range d.Tables {
		w := new(mollieTestRows)
		if _, err := k.Sync(ctx, src, table, w); err != nil {
			t.Fatal(err)
		}
		got[table.Name] = w.rows[0]
	}
	raw := func(s string) json.RawMessage { return json.RawMessage(s) }
	want := map[string]map[string]any{
		"disputes": {"id": "dsp_a", "payment_id": "tr_a", "response_due_before": "2026-01-09T00:00:00Z", "reason_code": "4855"},
		"payouts":  {"id": "payout_a", "balance_id": "bal_a", "completed_at": "2026-01-09T00:00:00Z"},
		"sales_invoices": {"id": "invoice_a", "is_e_invoice": raw("false"),
			"total_amount_value": json.Number("1.20"), "total_amount_currency": "EUR"},
		"unmatched_credit_transfers": {"id": "uct_a", "payment_ids": raw(`["tr_a"]`), "source_format": "iban"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("rows: %#v", got)
	}
}

func TestMollieOffersEachStreamByItsOwnScope(t *testing.T) {
	for scope, table := range map[string]string{
		"disputes.read": "disputes", "payouts.read": "payouts", "sales-invoices.read": "sales_invoices",
		"unmatched-credit-transfers.read": "unmatched_credit_transfers",
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"_embedded":{"permissions":[{"id":%q,"granted":true}]},"_links":{}}`, scope)
		}))
		k := kindOf(t, NewCatalog(Endpoints{Mollie: server.URL + "/v2"}, Guard{AllowPrivate: true}, S3Options{}, EventsOptions{}), "mollie")
		d, err := k.Discover(context.Background(), Source{Secret: "synthetic"})
		server.Close()
		if err != nil {
			t.Fatal(err)
		}
		if len(d.Tables) != 1 || d.Tables[0].Name != table {
			t.Fatalf("%s offers %#v", scope, d.Tables)
		}
	}
}

func TestMollieLeavesOutSalesInvoicesWithoutInvoicing(t *testing.T) {
	const inactive = "You must activate Mollie Invoicing in the Mollie Dashboard before you can use the Sales Invoices API."
	for _, c := range []struct {
		status    int
		body      string
		available bool
	}{
		{422, `{"error":"` + inactive + `"}`, false},
		{422, `{"status":422,"title":"Unprocessable Entity","detail":"Invalid limit"}`, true},
		{500, `{"error":"` + inactive + `"}`, true},
		{200, `{"_embedded":{"invoices":[]},"_links":{}}`, true},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v2/permissions" {
				fmt.Fprint(w, `{"_embedded":{"permissions":[{"id":"sales-invoices.read","granted":true},{"id":"payouts.read","granted":true}]},"_links":{}}`)
				return
			}
			w.WriteHeader(c.status)
			fmt.Fprint(w, c.body)
		}))
		k := kindOf(t, NewCatalog(Endpoints{Mollie: server.URL + "/v2"}, Guard{AllowPrivate: true}, S3Options{}, EventsOptions{}), "mollie")
		d, err := k.Discover(t.Context(), Source{Secret: "synthetic"})
		server.Close()
		if err != nil {
			t.Fatal(err)
		}
		offered := slices.ContainsFunc(d.Tables, func(t Table) bool { return t.Name == "sales_invoices" })
		out := slices.ContainsFunc(d.Unavailable, func(u Unavailable) bool { return u.Name == "sales_invoices" && u.Reason != "" })
		if offered != c.available || out == c.available {
			t.Fatalf("HTTP %d %s: offered %v, unavailable %v", c.status, c.body, offered, out)
		}
	}
}

// Fields the source inventory excludes stay in the fixtures and must not appear.
func TestMollieProjectsNestedFields(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page := func(key, row string) {
			fmt.Fprintf(w, `{"_embedded":{%q:[%s]},"_links":{"next":null}}`, key, row)
		}
		switch r.URL.Path {
		case "/v2/profiles":
			page("profiles", `{"id":"pfl_a"}`)
		case "/v2/payments":
			page("payments", `{"id":"tr_a","captureMode":"manual","authorizedAt":"2026-01-02T03:04:05+00:00","dueDate":"2026-01-09","countryCode":"DE",`+
				`"metadata":{"k":"v"},"lines":[{"sku":"x"}],"statusReason":{"code":"c","message":"m"},"billingAddress":{"city":"Berlin"},`+
				`"details":{"dueDate":"2026-01-09","failureReason":"r","vouchers":[{"issuer":"i"}],"shippingAddress":{"country":"DE"},"cardSecurity":"3ds"}}`)
		case "/v2/balances":
			page("balances", `{"id":"bal_a","transferFrequency":"daily","transferDestination":{"type":"bank-account","bankAccount":"DE00"},"transferThreshold":{"value":"5.00","currency":"EUR"}}`)
		case "/v2/refunds":
			page("refunds", `{"id":"re_a","externalReference":{"type":"acquirer-reference","id":"x1"},"metadata":"m"}`)
		case "/v2/payments/tr_a/captures":
			page("captures", `{"id":"cpt_a","shipmentId":"shp_a","metadata":"m"}`)
		case "/v2/balances/bal_a/transactions":
			page("balance_transactions", `{"id":"baltr_a","context":{"feeType":"payment-fee"}}`)
		case "/v2/invoices":
			page("invoices", `{"id":"inv_a","lines":[{"count":1}]}`)
		default:
			t.Errorf("unexpected read %s", r.URL.Path)
		}
	}))
	defer server.Close()
	k := kindOf(t, NewCatalog(Endpoints{Mollie: server.URL + "/v2"}, Guard{AllowPrivate: true}, S3Options{}, EventsOptions{}), "mollie")
	read := func(name string) map[string]any {
		t.Helper()
		w := new(mollieTestRows)
		if _, err := k.Sync(t.Context(), Source{Secret: "synthetic"}, Table{Name: name}, w); err != nil || len(w.rows) != 1 {
			t.Fatalf("%s: %v, %v", name, w.rows, err)
		}
		got, err := json.Marshal(w.rows[0])
		if err != nil {
			t.Fatal(err)
		}
		var row map[string]any
		if err := json.Unmarshal(got, &row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	for name, want := range map[string]string{
		"payments": `{"id":"tr_a","profile_id":"pfl_a","authorized_at":"2026-01-02T03:04:05+00:00","due_date":"2026-01-09","country_code":"DE",` +
			`"status_reason_code":"c","details_due_date":"2026-01-09","details_failure_reason":"r"}`,
		"balances": `{"id":"bal_a","transfer_frequency":"daily","transfer_destination_type":"bank-account",` +
			`"transfer_threshold_value":5.00,"transfer_threshold_currency":"EUR"}`,
		"invoices":             `{"id":"inv_a"}`,
		"refunds":              `{"id":"re_a","profile_id":"pfl_a","external_reference_id":"x1","external_reference_type":"acquirer-reference"}`,
		"captures":             `{"id":"cpt_a","payment_id":"tr_a","shipment_id":"shp_a"}`,
		"balance_transactions": `{"id":"baltr_a","balance_id":"bal_a","context_fee_type":"payment-fee"}`,
	} {
		var expected map[string]any
		if err := json.Unmarshal([]byte(want), &expected); err != nil {
			t.Fatal(err)
		}
		if row := read(name); !reflect.DeepEqual(row, expected) {
			t.Errorf("%s: %#v", name, row)
		}
	}
}

// A short Retry-After is waited out; one longer than a retry sleeps goes to
// the sync worker, which tries again once the limit lifts.
func TestMollieHonoursRetryAfter(t *testing.T) {
	for _, c := range []struct {
		retryAfter string
		calls      int
		waits      []string
	}{{"30", 2, []string{"30"}}, {"600", 1, nil}} {
		waits := recordWaits(t)
		s := newLimitServer(t, func(call int, w http.ResponseWriter) {
			if call == 1 {
				w.Header().Set("Retry-After", c.retryAfter)
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			fmt.Fprint(w, `{"_embedded":{"balances":[{"id":"bal_a"}]},"_links":{"next":null}}`)
		})
		k := kindOf(t, NewCatalog(Endpoints{Mollie: s.url}, Guard{AllowPrivate: true}, S3Options{}, EventsOptions{}), "mollie")
		rows := new(mollieTestRows)
		_, err := k.Sync(t.Context(), Source{Secret: "synthetic"}, Table{Name: "balances"}, rows)
		if s.calls != c.calls || !reflect.DeepEqual(*waits, c.waits) {
			t.Fatalf("Retry-After %s: %d calls, waits %v", c.retryAfter, s.calls, *waits)
		}
		if c.waits != nil {
			if err != nil || len(rows.rows) != 1 {
				t.Fatalf("after the wait: %v, %v", rows.rows, err)
			}
			continue
		}
		var refusal *RefusedError
		var limit *RateLimitError
		if !errors.As(err, &refusal) || !errors.As(err, &limit) || time.Until(limit.Until).Round(time.Minute) != 10*time.Minute {
			t.Fatalf("error = %v", err)
		}
	}
}

func TestMollieValueKeepsRealNulls(t *testing.T) {
	for _, typ := range []string{"string", "number", "boolean", "array"} {
		for _, data := range []string{"", "null"} {
			if value, ok := mollieValue(json.RawMessage(data), typ); value != nil || !ok {
				t.Errorf("%s %q = %v, %v", typ, data, value, ok)
			}
		}
	}
}
