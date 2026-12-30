package syncer

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// sevdeskBooks is a sevdesk account a test edits between syncs: its
// contacts, invoices and invoice positions as sevdesk lists them, each
// with its creation and last update. The connector's last test found the
// token can read nothing else (sevdeskSettings), so a sync never asks.
type sevdeskBooks struct {
	mu    sync.Mutex
	lists map[string][]map[string]any
	asked []string
	// refuse answers a list's path with its status instead.
	refuse map[string]int
	// answers are paths' objects that are no list.
	answers map[string]any
}

// sevdeskSettings record every table but contacts, invoices and their
// positions as unreadable.
func sevdeskSettings(t *testing.T) string {
	t.Helper()
	unreadable := map[string]string{}
	for _, name := range []string{"contact_addresses", "communication_ways", "accounting_contacts", "credit_notes",
		"credit_note_positions", "orders", "order_positions", "vouchers", "voucher_positions", "check_accounts",
		"check_account_transactions", "transaction_bookings", "accounts", "accounting_types", "tax_rules", "parts", "tags", "tag_relations",
		"communication_way_keys", "contact_custom_field_settings", "contact_custom_fields", "categories", "documents",
		"check_account_balances", "private_transaction_rules", "datev_accounts", "tenant"} {
		unreadable[name] = "the sevdesk user this token belongs to may not read it; use an administrator's API token"
	}
	raw, err := json.Marshal(connector.SevdeskSettings{Unreadable: unreadable})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func sevdeskRecord(objectName string, id int, created, updated time.Time, fields map[string]any) map[string]any {
	row := map[string]any{"id": strconv.Itoa(id), "objectName": objectName, "create": created.Format(time.RFC3339),
		"update": updated.Format(time.RFC3339), "sevClient": map[string]any{"id": "77", "objectName": "SevClient"}}
	for k, v := range fields {
		row[k] = v
	}
	return row
}

func (b *sevdeskBooks) put(path string, row map[string]any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lists[path] = slices.DeleteFunc(b.lists[path], func(r map[string]any) bool { return r["id"] == row["id"] })
	b.lists[path] = append(b.lists[path], row)
}

func (b *sevdeskBooks) remove(path, id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lists[path] = slices.DeleteFunc(b.lists[path], func(r map[string]any) bool { return r["id"] == id })
}

func (b *sevdeskBooks) serve(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.asked = append(b.asked, r.URL.Path)
		answer := func(v any) {
			out, _ := json.Marshal(v)
			_, _ = w.Write(out)
		}
		if r.Header.Get("Authorization") != "sk_test_abc" {
			t.Errorf("%s: Authorization = %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		if r.URL.Path == "/Tools/bookkeepingSystemVersion" {
			answer(map[string]any{"objects": map[string]any{"version": "2.0"}})
			return
		}
		if status := b.refuse[r.URL.Path]; status != 0 {
			w.WriteHeader(status)
			answer(map[string]any{"error": map[string]any{"message": "refused"}})
			return
		}
		if objects, ok := b.answers[r.URL.Path]; ok {
			answer(map[string]any{"objects": objects})
			return
		}
		rows, ok := b.lists[r.URL.Path]
		if !ok {
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		q := r.URL.Query()
		unix := func(row map[string]any, field string) int64 {
			at, _ := time.Parse(time.RFC3339, row[field].(string))
			return at.Unix()
		}
		bound := func(name string) int64 {
			n, _ := strconv.ParseInt(q.Get(name), 10, 64)
			return n
		}
		matched := []map[string]any{}
		for _, row := range rows {
			switch {
			case q.Has("createAfter") && unix(row, "create") <= bound("createAfter"),
				q.Has("createBefore") && unix(row, "create") >= bound("createBefore"),
				q.Has("updateAfter") && unix(row, "update") <= bound("updateAfter"),
				q.Has("invoice[id]") && row["invoice"].(map[string]any)["id"] != q.Get("invoice[id]"),
				q.Has("voucher[id]") && row["voucher"].(map[string]any)["id"] != q.Get("voucher[id]"):
				continue
			}
			matched = append(matched, row)
		}
		sort.Slice(matched, func(i, j int) bool { return matched[i]["id"].(string) > matched[j]["id"].(string) })
		limit, _ := strconv.Atoi(q.Get("limit"))
		offset, _ := strconv.Atoi(q.Get("offset"))
		answer(map[string]any{"objects": matched[min(offset, len(matched)):min(offset+limit, len(matched))],
			"total": strconv.Itoa(len(matched))})
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func sevdeskFixture(t *testing.T, code string, books *sevdeskBooks) fixture {
	t.Helper()
	return sevdeskFixtureOf(t, code, sevdeskSettings(t), books)
}

func sevdeskFixtureOf(t *testing.T, code, settings string, books *sevdeskBooks) fixture {
	t.Helper()
	f := newFixture(t, "http://unused", "sevdesk", settings, plan{code: code})
	endpoints := connector.DefaultEndpoints()
	endpoints.Sevdesk = books.serve(t)
	f.syncer.Catalog = connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})
	return f
}

// TestSevdeskSyncs runs sevdesk through the syncer on each plan. Free reads
// every table in full on every sync. Pro reads in full first, then follows
// contacts and invoices by their last update: an edited invoice and a new
// one replace their positions, and a contact sevdesk deleted stays until
// the next full read, since sevdesk lists no deletes.
func TestSevdeskSyncs(t *testing.T) {
	long := time.Date(2024, time.March, 1, 9, 0, 0, 0, time.FixedZone("CET", 3600))
	books := func() *sevdeskBooks {
		b := &sevdeskBooks{lists: map[string][]map[string]any{}}
		b.put("/Contact", sevdeskRecord("Contact", 5, long, long, map[string]any{"name": "Acme GmbH"}))
		b.put("/Contact", sevdeskRecord("Contact", 6, long, long, map[string]any{"name": "Globex AG"}))
		b.put("/Invoice", sevdeskRecord("Invoice", 101, long, long, map[string]any{"status": "200", "sumGross": "119.00",
			"invoiceDate": "2024-03-01T00:00:00+01:00", "contact": map[string]any{"id": "5", "objectName": "Contact"}}))
		for _, id := range []int{201, 202} {
			b.put("/InvoicePos", sevdeskRecord("InvoicePos", id, long, long, map[string]any{"name": "Beratung",
				"invoice": map[string]any{"id": "101", "objectName": "Invoice"}}))
		}
		return b
	}
	snapshot := func(t *testing.T, f fixture, table string) []string {
		var out []string
		for _, line := range f.snapshotRows(t, table) {
			var row map[string]any
			if err := json.Unmarshal([]byte(line), &row); err != nil {
				t.Fatal(err)
			}
			switch table {
			case "contacts":
				out = append(out, fmt.Sprint(row["id"], " ", row["name"]))
			case "invoices":
				out = append(out, fmt.Sprint(row["id"], " ", row["status"], " ", row["sum_gross"], " ", row["invoice_date"], " ", row["contact_id"]))
			default:
				out = append(out, fmt.Sprint(row["id"], " ", row["invoice_id"]))
			}
		}
		return out
	}
	t.Run("free reads every table in full on every sync", func(t *testing.T) {
		b := books()
		f := sevdeskFixture(t, "free", b)
		for _, id := range []string{"sync-1", "sync-2"} {
			if res := f.run(t, id); res.Mode != model.ConnectorSyncFull || res.MinEvery != time.Hour {
				t.Fatalf("%s: mode = %s, min every = %s", id, res.Mode, res.MinEvery)
			}
		}
		if tables := slices.Sorted(maps.Keys(f.store.tables)); !slices.Equal(tables, []string{"contacts", "invoice_positions", "invoices"}) {
			t.Fatalf("tables = %v", tables)
		}
		if got := snapshot(t, f, "invoices"); !slices.Equal(got, []string{"101 200 119 2024-03-01 5"}) {
			t.Fatalf("invoices = %v", got)
		}
		if got := snapshot(t, f, "invoice_positions"); !slices.Equal(got, []string{"201 101", "202 101"}) {
			t.Fatalf("invoice_positions = %v", got)
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		for _, path := range b.asked {
			if !slices.Contains([]string{"/Tools/bookkeepingSystemVersion", "/Contact", "/Invoice", "/InvoicePos"}, path) {
				t.Fatalf("asked %s, which the settings say the token can't read", path)
			}
		}
	})
	t.Run("pro follows changed documents between full reads", func(t *testing.T) {
		b := books()
		f := sevdeskFixture(t, "pro", b)
		if res := f.run(t, "sync-1"); res.Mode != model.ConnectorSyncFull || f.store.connectors["conn-1"].ChangeCursor == nil {
			t.Fatalf("mode = %s, cursor = %v", res.Mode, f.store.connectors["conn-1"].ChangeCursor)
		}
		now := time.Now()
		b.put("/Invoice", sevdeskRecord("Invoice", 101, long, now, map[string]any{"status": "1000", "sumGross": "119.00",
			"invoiceDate": "2024-03-01T00:00:00+01:00", "contact": map[string]any{"id": "5", "objectName": "Contact"}}))
		b.remove("/InvoicePos", "202")
		b.put("/Invoice", sevdeskRecord("Invoice", 103, now, now, map[string]any{"status": "100", "sumGross": "59.50",
			"invoiceDate": "2024-12-01T00:00:00+01:00", "contact": map[string]any{"id": "6", "objectName": "Contact"}}))
		b.put("/InvoicePos", sevdeskRecord("InvoicePos", 203, now, now, map[string]any{"invoice": map[string]any{"id": "103", "objectName": "Invoice"}}))
		b.put("/Contact", sevdeskRecord("Contact", 5, long, now, map[string]any{"name": "Acme Holding GmbH"}))
		b.remove("/Contact", "6")
		res := f.run(t, "sync-2")
		if res.Mode != model.ConnectorSyncChanges || !slices.Contains(res.Changed, "invoices") {
			t.Fatalf("mode = %s, changed = %v", res.Mode, res.Changed)
		}
		if got := snapshot(t, f, "invoices"); !slices.Equal(got, []string{"101 1000 119 2024-03-01 5", "103 100 59.5 2024-12-01 6"}) {
			t.Fatalf("invoices = %v", got)
		}
		if got := snapshot(t, f, "invoice_positions"); !slices.Equal(got, []string{"201 101", "203 103"}) {
			t.Fatalf("invoice_positions = %v", got)
		}
		// A delete waits for the daily reconcile.
		if got := snapshot(t, f, "contacts"); !slices.Equal(got, []string{"5 Acme Holding GmbH", "6 Globex AG"}) {
			t.Fatalf("contacts = %v", got)
		}
	})
}

// TestSevdeskChosenTables syncs a connector that chose vouchers and their
// positions: sevdesk is asked the bookkeeping system version and those two
// lists alone, in the full read and the change read after it, and only the
// two tables are stored, each position naming its voucher.
func TestSevdeskChosenTables(t *testing.T) {
	long := time.Date(2024, time.March, 1, 9, 0, 0, 0, time.FixedZone("CET", 3600))
	b := &sevdeskBooks{lists: map[string][]map[string]any{}}
	b.put("/Voucher", sevdeskRecord("Voucher", 1, long, long, map[string]any{"sumGross": "119.00"}))
	for _, id := range []int{11, 12} {
		b.put("/VoucherPos", sevdeskRecord("VoucherPos", id, long, long, map[string]any{"voucher": map[string]any{"id": "1", "objectName": "Voucher"}}))
	}
	// Collections the connector didn't choose, which no read may ask.
	b.put("/Contact", sevdeskRecord("Contact", 5, long, long, map[string]any{"name": "Acme GmbH"}))
	b.put("/Invoice", sevdeskRecord("Invoice", 101, long, long, nil))
	b.put("/CheckAccountTransaction", sevdeskRecord("CheckAccountTransaction", 301, long, long, nil))
	f := sevdeskFixtureOf(t, "pro", `{"tables":["vouchers","voucher_positions"]}`, b)
	positions := func() []string {
		var out []string
		for _, line := range f.snapshotRows(t, "voucher_positions") {
			var row map[string]any
			if err := json.Unmarshal([]byte(line), &row); err != nil {
				t.Fatal(err)
			}
			out = append(out, fmt.Sprint(row["id"], " ", row["voucher_id"]))
		}
		slices.Sort(out)
		return out
	}
	asked := func() {
		t.Helper()
		b.mu.Lock()
		defer b.mu.Unlock()
		for _, path := range b.asked {
			if !slices.Contains([]string{"/Tools/bookkeepingSystemVersion", "/Voucher", "/VoucherPos"}, path) {
				t.Fatalf("asked %s, which the connector didn't choose", path)
			}
		}
		b.asked = nil
	}

	if res := f.run(t, "sync-1"); res.Mode != model.ConnectorSyncFull {
		t.Fatalf("mode = %s", res.Mode)
	}
	asked()
	if tables := slices.Sorted(maps.Keys(f.store.tables)); !slices.Equal(tables, []string{"voucher_positions", "vouchers"}) {
		t.Fatalf("tables = %v", tables)
	}
	if got := positions(); !slices.Equal(got, []string{"11 1", "12 1"}) {
		t.Fatalf("voucher_positions = %v", got)
	}

	// An edited voucher replaces its positions in the change read.
	now := time.Now()
	b.put("/Voucher", sevdeskRecord("Voucher", 1, long, now, map[string]any{"sumGross": "238.00"}))
	b.remove("/VoucherPos", "12")
	b.put("/VoucherPos", sevdeskRecord("VoucherPos", 13, now, now, map[string]any{"voucher": map[string]any{"id": "1", "objectName": "Voucher"}}))
	if res := f.run(t, "sync-2"); res.Mode != model.ConnectorSyncChanges || !slices.Contains(res.Changed, "voucher_positions") {
		t.Fatalf("mode = %s, changed = %v", res.Mode, res.Changed)
	}
	asked()
	if tables := slices.Sorted(maps.Keys(f.store.tables)); !slices.Equal(tables, []string{"voucher_positions", "vouchers"}) {
		t.Fatalf("tables = %v", tables)
	}
	if got := positions(); !slices.Equal(got, []string{"11 1", "13 1"}) {
		t.Fatalf("voucher_positions = %v", got)
	}
}

// TestSevdeskFilesOfOddRows syncs the files of vouchers and invoices whose
// fields hold what no document may: a refused document would pause the
// connection, so each is stored as near as it can be, or left out alone.
func TestSevdeskFilesOfOddRows(t *testing.T) {
	long := time.Date(2024, time.March, 1, 9, 0, 0, 0, time.FixedZone("CET", 3600))
	pdf := func(text string) any {
		return map[string]any{"content": base64.StdEncoding.EncodeToString([]byte("%PDF-1.7 " + text))}
	}
	b := &sevdeskBooks{lists: map[string][]map[string]any{}, answers: map[string]any{}}
	day := func(s string) string { return s + "T00:00:00+01:00" }
	odd := strings.Repeat("ü/", 200)
	for id, row := range map[int]map[string]any{
		1:  {"Date": day("2024-02-01"), "title": "RE-1"},
		2:  {"Date": day("0024-05-03"), "title": "RE-2"},
		3:  {"Date": day("12024-05-03"), "title": "RE-3"},
		4:  {"Date": "03.05.12024", "title": "RE-4"},
		5:  {"Date": day("2024-02-01"), "title": odd},
		6:  {"Date": day("2024-02-01"), "title": " \n\x00\t "},
		7:  {"Date": day("2024-02-01"), "title": "RE-7", "version": "Beleg ü"},
		8:  {"Date": day("2024-02-01"), "title": "RE-8", "version": strings.Repeat("8", 200)},
		9:  {"Date": day("2024-02-01"), "title": "too large"},
		10: {"Date": day("2024-02-01"), "title": "empty"},
	} {
		doc, path := fmt.Sprint("d", id), fmt.Sprint("/Invoice/", id)
		invoice := map[string]any{"invoiceDate": row["Date"], "invoiceNumber": row["title"], "status": "200", "sendDate": day("2024-02-02")}
		if v, ok := row["version"].(string); ok {
			doc, invoice["update"] = v, v
		}
		b.put("/Voucher", sevdeskRecord("Voucher", id, long, long, map[string]any{"voucherDate": row["Date"], "description": row["title"],
			"document": map[string]any{"id": doc, "objectName": "Document"}}))
		b.put("/Invoice", sevdeskRecord("Invoice", id, long, long, invoice))
		content := pdf(fmt.Sprint(id))
		switch id {
		case 9:
			content = pdf(strings.Repeat("9", 2<<10)) // over the fixture's MaxPDFBytes
		case 10:
			content = map[string]any{"content": ""}
		}
		b.answers["/Document/"+doc+"/download"], b.answers[path+"/getPdf"] = content, content
		b.answers[path] = []any{sevdeskRecord("Invoice", id, long, long, invoice)}
	}
	f := sevdeskFixtureOf(t, "free", `{"tables":["vouchers","invoices"],"files":true}`, b)
	f.run(t, "sync-1")
	name := map[string]string{"5": strings.Repeat("ü-", 127) + "ü", "6": "6"}
	at := map[string]string{"2": "2024-03-01", "3": "2024-03-01", "4": "2024-03-01"}
	for _, stream := range []string{"voucher_files", "invoice_files"} {
		held := f.held(t, stream)
		if ids := slices.Sorted(maps.Keys(held)); !slices.Equal(ids, []string{"1", "2", "3", "4", "5", "6", "7", "8"}) {
			t.Errorf("%s holds %v", stream, ids)
			continue
		}
		for id, text := range held {
			doc := f.store.docs[f.liveID(stream, id)]
			if text != "%PDF-1.7 "+id || doc.Name != cmp.Or(name[id], "RE-"+id) ||
				doc.Source.At.Format(time.DateOnly) != cmp.Or(at[id], "2024-02-01") {
				t.Errorf("%s %s: %q named %q at %v", stream, id, text, doc.Name, doc.Source.At)
			}
		}
	}
	if rows := len(f.snapshotRows(t, "invoices")) + len(f.snapshotRows(t, "vouchers")); rows != 20 {
		t.Errorf("%d rows stored, want 20", rows)
	}
}

// TestSevdeskTaxRules syncs a connector that chose vouchers, their
// positions and the tax rules: both rules are stored by id though a voucher
// names only the first, the voucher's tax_rule_id is a key to them (so its
// position resolves to the first rule through its voucher), and a rule
// renamed at sevdesk is the same row after the next sync, a change read
// that reads the rules in full.
func TestSevdeskTaxRules(t *testing.T) {
	long := time.Date(2024, time.March, 1, 9, 0, 0, 0, time.FixedZone("CET", 3600))
	rule := func(id, code, name string) map[string]any {
		return map[string]any{"id": id, "objectName": "TaxRule", "additionalInformation": nil, "name": name, "description": name,
			"code": code, "countryClient": map[string]any{"id": "1", "objectName": "StaticCountry"}, "countryContactType": "DE"}
	}
	b := &sevdeskBooks{lists: map[string][]map[string]any{}}
	b.put("/TaxRule", rule("1", "USTPFL_UMS_EINN", "Umsatzsteuerpflichtige Umsätze"))
	b.put("/TaxRule", rule("9", "VORST_ABZUGSF_AUFW", "Vorsteuerabziehbare Aufwendungen"))
	b.put("/Voucher", sevdeskRecord("Voucher", 1, long, long, map[string]any{"sumGross": "119.00",
		"taxRule": map[string]any{"id": "1", "objectName": "TaxRule"}}))
	b.put("/VoucherPos", sevdeskRecord("VoucherPos", 11, long, long, map[string]any{"taxRate": "19",
		"voucher": map[string]any{"id": "1", "objectName": "Voucher"}}))
	f := sevdeskFixtureOf(t, "pro", `{"tables":["vouchers","voucher_positions","tax_rules"]}`, b)
	rows := func(table string) map[string]map[string]any {
		out := map[string]map[string]any{}
		for _, line := range f.snapshotRows(t, table) {
			var row map[string]any
			if err := json.Unmarshal([]byte(line), &row); err != nil {
				t.Fatal(err)
			}
			out[fmt.Sprint(row["id"])] = row
		}
		return out
	}
	check := func(name string) {
		t.Helper()
		rules := rows("tax_rules")
		if ids := slices.Sorted(maps.Keys(rules)); !slices.Equal(ids, []string{"1", "9"}) {
			t.Fatalf("tax rules = %v", ids)
		}
		if rules["1"]["name"] != name || rules["1"]["code"] != "USTPFL_UMS_EINN" {
			t.Fatalf("rule 1 = %v", rules["1"])
		}
		position := rows("voucher_positions")["11"]
		voucher := rows("vouchers")[fmt.Sprint(position["voucher_id"])]
		if got := rules[fmt.Sprint(voucher["tax_rule_id"])]; got == nil || got["code"] != "USTPFL_UMS_EINN" {
			t.Fatalf("position 11 resolves to rule %v (voucher %v)", got, voucher)
		}
		var fks []connector.ForeignKey
		if err := json.Unmarshal(f.store.tables["vouchers"].ForeignKeys, &fks); err != nil ||
			!slices.ContainsFunc(fks, func(fk connector.ForeignKey) bool {
				return fk.Column == "tax_rule_id" && fk.ReferencedTable == "tax_rules"
			}) {
			t.Fatalf("vouchers' keys = %s, %v", f.store.tables["vouchers"].ForeignKeys, err)
		}
	}

	if res := f.run(t, "sync-1"); res.Mode != model.ConnectorSyncFull {
		t.Fatalf("mode = %s", res.Mode)
	}
	if tables := slices.Sorted(maps.Keys(f.store.tables)); !slices.Equal(tables, []string{"tax_rules", "voucher_positions", "vouchers"}) {
		t.Fatalf("tables = %v", tables)
	}
	check("Umsatzsteuerpflichtige Umsätze")

	b.put("/TaxRule", rule("1", "USTPFL_UMS_EINN", "Steuerpflichtige Umsätze"))
	res := f.run(t, "sync-2")
	if res.Mode != model.ConnectorSyncChanges || !slices.Contains(res.Changed, "tax_rules") {
		t.Fatalf("mode = %s, changed = %v", res.Mode, res.Changed)
	}
	check("Steuerpflichtige Umsätze")
}

// TestSevdeskTaxRulesOfRecordedSettings syncs a connector whose settings a
// test recorded before tax rules existed, so they say nothing of them: each
// sync asks sevdesk for one rule first. Readable, the rules are stored; a
// list sevdesk then refuses fails that table alone, the other tables
// syncing, and a connector whose first sync finds them refused syncs the
// rest without them.
func TestSevdeskTaxRulesOfRecordedSettings(t *testing.T) {
	long := time.Date(2024, time.March, 1, 9, 0, 0, 0, time.FixedZone("CET", 3600))
	settings := func(t *testing.T) string {
		var s connector.SevdeskSettings
		if err := json.Unmarshal([]byte(sevdeskSettings(t)), &s); err != nil {
			t.Fatal(err)
		}
		delete(s.Unreadable, "tax_rules")
		raw, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	books := func() *sevdeskBooks {
		b := &sevdeskBooks{lists: map[string][]map[string]any{}, refuse: map[string]int{}}
		b.put("/Contact", sevdeskRecord("Contact", 5, long, long, map[string]any{"name": "Acme GmbH"}))
		b.put("/Invoice", sevdeskRecord("Invoice", 101, long, long, map[string]any{"status": "200",
			"taxRule": map[string]any{"id": "1", "objectName": "TaxRule"}, "contact": map[string]any{"id": "5", "objectName": "Contact"}}))
		b.put("/InvoicePos", sevdeskRecord("InvoicePos", 201, long, long, map[string]any{"invoice": map[string]any{"id": "101", "objectName": "Invoice"}}))
		b.put("/TaxRule", map[string]any{"id": "1", "objectName": "TaxRule", "name": "Umsatzsteuerpflichtige Umsätze", "code": "USTPFL_UMS_EINN",
			"countryClient": map[string]any{"id": "1", "objectName": "StaticCountry"}, "countryContactType": "DE"})
		return b
	}
	taxRuleAsks := func(b *sevdeskBooks) int {
		b.mu.Lock()
		defer b.mu.Unlock()
		n := 0
		for _, path := range b.asked {
			if path == "/TaxRule" {
				n++
			}
		}
		b.asked = nil
		return n
	}

	t.Run("readable rules are stored, and a refusal later fails them alone", func(t *testing.T) {
		b := books()
		f := sevdeskFixtureOf(t, "pro", settings(t), b)
		if res := f.run(t, "sync-1"); res.Mode != model.ConnectorSyncFull {
			t.Fatalf("mode = %s", res.Mode)
		}
		if tables := slices.Sorted(maps.Keys(f.store.tables)); !slices.Equal(tables, []string{"contacts", "invoice_positions", "invoices", "tax_rules"}) {
			t.Fatalf("tables = %v", tables)
		}
		// The ask for one rule, then the read of them all.
		if n := taxRuleAsks(b); n != 2 {
			t.Fatalf("asked /TaxRule %d times", n)
		}

		b.refuse["/TaxRule"] = http.StatusNotFound
		b.put("/Contact", sevdeskRecord("Contact", 5, long, time.Now(), map[string]any{"name": "Acme Holding GmbH"}))
		res, err := f.syncer.Run(context.Background(), newSync("sync-2"))
		if fl := failure(t, err); fl.Permanent || !fl.TablesFailed || fl.Message !=
			"table tax_rules can't be synced: sevdesk no longer serves /TaxRule, which is not part of its published API; the other tables synced" {
			t.Fatalf("failure = %+v", fl)
		}
		if !slices.Contains(res.Changed, "contacts") || !strings.Contains(strings.Join(f.snapshotRows(t, "contacts"), ""), "Acme Holding GmbH") {
			t.Fatalf("changed = %v, contacts = %v", res.Changed, f.snapshotRows(t, "contacts"))
		}
		// Asked once, never read, and its stored rows stay.
		if n := taxRuleAsks(b); n != 1 || f.store.tables["tax_rules"] == nil {
			t.Fatalf("asked /TaxRule %d times, tables = %v", n, slices.Sorted(maps.Keys(f.store.tables)))
		}
	})
	for name, status := range map[string]int{"refused": http.StatusForbidden, "empty": 0} {
		empty := status == 0
		t.Run("a first sync whose ask finds them "+name+" syncs the rest", func(t *testing.T) {
			b := books()
			b.refuse["/TaxRule"] = status
			if empty {
				b.lists["/TaxRule"] = nil
			}
			f := sevdeskFixtureOf(t, "pro", settings(t), b)
			if res := f.run(t, "sync-1"); res.Mode != model.ConnectorSyncFull {
				t.Fatalf("mode = %s", res.Mode)
			}
			if tables := slices.Sorted(maps.Keys(f.store.tables)); !slices.Equal(tables, []string{"contacts", "invoice_positions", "invoices"}) {
				t.Fatalf("tables = %v", tables)
			}
			if n := taxRuleAsks(b); n != 1 {
				t.Fatalf("asked /TaxRule %d times", n)
			}
		})
	}
}

// TestSevdeskBalanceWithoutAnswer syncs a connector whose settings a test
// recorded before balances existed, while sevdesk gives none: the tables it
// synced before sync as they did, and the balances join once sevdesk
// answers and keep their rows when it stops again. Nothing is recorded.
func TestSevdeskBalanceWithoutAnswer(t *testing.T) {
	const balance = "/CheckAccount/3/getBalanceAtDate"
	long := time.Date(2024, time.March, 1, 9, 0, 0, 0, time.FixedZone("CET", 3600))
	for name, c := range map[string]struct {
		status  int
		objects any
	}{"500": {status: http.StatusInternalServerError}, "404": {status: http.StatusNotFound}, "null": {}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := &sevdeskBooks{lists: map[string][]map[string]any{}, refuse: map[string]int{}, answers: map[string]any{}}
			b.put("/Contact", sevdeskRecord("Contact", 5, long, long, map[string]any{"name": "Acme GmbH"}))
			b.put("/Invoice", sevdeskRecord("Invoice", 101, long, long, map[string]any{"status": "200"}))
			b.put("/InvoicePos", sevdeskRecord("InvoicePos", 201, long, long, map[string]any{"invoice": map[string]any{"id": "101", "objectName": "Invoice"}}))
			b.put("/CheckAccount", sevdeskRecord("CheckAccount", 3, long, long, map[string]any{"currency": "EUR"}))
			b.lists["/CheckAccountTransaction"] = nil
			fail := func(on bool) {
				b.mu.Lock()
				defer b.mu.Unlock()
				if b.refuse[balance], b.answers[balance] = c.status, c.objects; !on {
					b.refuse[balance], b.answers[balance] = 0, "12.5"
				}
			}
			var s connector.SevdeskSettings
			if err := json.Unmarshal([]byte(sevdeskSettings(t)), &s); err != nil {
				t.Fatal(err)
			}
			delete(s.Unreadable, "check_account_balances")
			settings, err := json.Marshal(s)
			if err != nil {
				t.Fatal(err)
			}
			f := sevdeskFixtureOf(t, "pro", string(settings), b)
			old := []string{"contacts", "invoice_positions", "invoices"}

			fail(true)
			for _, id := range []string{"sync-1", "sync-2"} {
				if f.run(t, id); !slices.Equal(slices.Sorted(maps.Keys(f.store.tables)), old) {
					t.Fatalf("%s: tables = %v", id, slices.Sorted(maps.Keys(f.store.tables)))
				}
			}
			fail(false)
			if f.run(t, "sync-3"); len(f.store.tables) != len(old)+1 || len(f.snapshotRows(t, "check_account_balances")) != 1 {
				t.Fatalf("tables = %v", slices.Sorted(maps.Keys(f.store.tables)))
			}
			fail(true)
			_, err = f.syncer.Run(context.Background(), newSync("sync-4"))
			if fl := failure(t, err); !fl.TablesFailed || fl.Permanent || !strings.HasPrefix(fl.Message, "table check_account_balances can't be synced: ") {
				t.Fatalf("%+v", fl)
			}
			if len(f.snapshotRows(t, "check_account_balances")) != 1 {
				t.Fatal("the balances lost their rows")
			}

			// The only table synced: the outage is retried, not the connection paused.
			f = sevdeskFixtureOf(t, "pro", `{"tables":["check_account_balances"],"unreadable":{"parts":"no"}}`, b)
			_, err = f.syncer.Run(context.Background(), newSync("sync-1"))
			if fl := failure(t, err); fl.TablesFailed || fl.Permanent {
				t.Fatalf("%+v", fl)
			}
		})
	}
}

// TestSevdeskLiveSyncs runs the real account of FOUNDRY_LIVE_SEVDESK
// (connector's TestSevdeskLive says its JSON) through the syncer on Pro: a
// full read stores every readable table, then a contact this test makes
// (and deletes) is followed by a change read. connector's TestSevdeskLive,
// which go test may run at once, makes a contact of its own.
func TestSevdeskLiveSyncs(t *testing.T) {
	raw := os.Getenv("FOUNDRY_LIVE_SEVDESK")
	if raw == "" {
		t.Skip("FOUNDRY_LIVE_SEVDESK is not set")
	}
	var account struct {
		Token  string         `json:"token"`
		Seeded map[string]int `json:"seeded"`
	}
	if err := json.Unmarshal([]byte(raw), &account); err != nil || account.Token == "" {
		t.Fatalf("FOUNDRY_LIVE_SEVDESK: %v", err)
	}
	f := newFixture(t, "http://unused", "sevdesk", "{}", plan{code: "pro"})
	f.syncer.Catalog = connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	f.syncer.MaxRows, f.syncer.MaxBytes = 100_000, 256<<20
	conn := f.store.connectors["conn-1"]
	var err error
	if conn.SecretCiphertext, conn.SecretKeyID, err = f.syncer.Keys.Seal([]byte(account.Token), connector.SecretContext("conn-1")); err != nil {
		t.Fatal(err)
	}

	res := f.run(t, "sync-1")
	if res.Mode != model.ConnectorSyncFull || f.store.connectors["conn-1"].ChangeCursor == nil {
		t.Fatalf("mode = %s, cursor = %v", res.Mode, f.store.connectors["conn-1"].ChangeCursor)
	}
	for table, least := range account.Seeded {
		if got := len(f.snapshotRows(t, table)); got < least {
			t.Errorf("%s holds %d rows, seeded %d", table, got, least)
		}
	}

	name := fmt.Sprintf("Foundry syncer live test %d", time.Now().UnixNano())
	id := sevdeskLiveContact(t, account.Token, name)
	res = f.run(t, "sync-2")
	if res.Mode != model.ConnectorSyncChanges {
		t.Fatalf("mode = %s", res.Mode)
	}
	found := slices.ContainsFunc(f.snapshotRows(t, "contacts"), func(line string) bool {
		return strings.Contains(line, `"id":"`+id+`"`) && strings.Contains(line, name)
	})
	if !found {
		t.Fatalf("the change read missed contact %s", id)
	}
}

// sevdeskLiveContact makes an organisation named name in the live account,
// deleted when the test ends, and returns its id.
func sevdeskLiveContact(t *testing.T, token, name string) string {
	t.Helper()
	api := func(method, path string, body any) map[string]any {
		t.Helper()
		var encoded []byte
		if body != nil {
			encoded, _ = json.Marshal(body)
		}
		for attempt := 0; ; attempt++ {
			req, _ := http.NewRequest(method, connector.DefaultEndpoints().Sevdesk+path, strings.NewReader(string(encoded)))
			req.Header.Set("Authorization", token)
			req.Header.Set("Content-Type", "application/json")
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			var out map[string]any
			_ = json.NewDecoder(res.Body).Decode(&out)
			res.Body.Close()
			if res.StatusCode == http.StatusTooManyRequests && attempt < 5 {
				time.Sleep(2 * time.Second)
				continue
			}
			if res.StatusCode >= 300 {
				t.Fatalf("%s %s: HTTP %d", method, path, res.StatusCode)
			}
			return out
		}
	}
	created := api(http.MethodPost, "/Contact", map[string]any{"name": name, "status": 100,
		"category": map[string]any{"id": 3, "objectName": "Category"}})
	object, _ := created["objects"].(map[string]any)
	id := fmt.Sprint(object["id"])
	if object == nil || id == "" {
		t.Fatalf("sevdesk made no contact: %v", created)
	}
	t.Cleanup(func() { api(http.MethodDelete, "/Contact/"+id, nil) })
	return id
}
