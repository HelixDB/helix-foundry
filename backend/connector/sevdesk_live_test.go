package connector

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// The live test reads a real sevdesk account as Foundry does, and makes a
// contact of its own to follow its change. It runs only when
// FOUNDRY_LIVE_SEVDESK holds the account as JSON (other fields are
// ignored):
//
//	{"token": "<32 hexadecimal characters>", "system": "2.0",
//	 "seeded": {"contacts": 5, "invoices": 4, "invoice_positions": 6, "vouchers": 2},
//	 "seeded_details": {"unavailable": ["transaction_bookings"],
//	   "dunning_invoice": "…", "recurring_invoice": "…"}}
//
// token is an administrator's API token (Erweiterungen › API) of an account
// on Buchhaltung Pro or a trial; the test makes a contact and deletes it.
// system is the account's bookkeeping system. seeded is the least rows
// each table holds; seeded_details the tables the account can't read
// (unavailable, each an unpublished list sevdesk no longer serves, say),
// and the ids of a dunning and a recurring invoice, which a read of
// invoices must hold. Each check of a detail is skipped when it is absent.
type sevdeskLiveAccount struct {
	Token   string         `json:"token"`
	System  string         `json:"system"`
	Seeded  map[string]int `json:"seeded"`
	Details struct {
		Unavailable      []string `json:"unavailable"`
		DunningInvoice   string   `json:"dunning_invoice"`
		RecurringInvoice string   `json:"recurring_invoice"`
	} `json:"seeded_details"`
}

func TestSevdeskLive(t *testing.T) {
	raw := os.Getenv("FOUNDRY_LIVE_SEVDESK")
	if raw == "" {
		t.Skip("FOUNDRY_LIVE_SEVDESK is not set")
	}
	var account sevdeskLiveAccount
	if err := json.Unmarshal([]byte(raw), &account); err != nil || !sevdeskTokenRE.MatchString(account.Token) ||
		(account.System != "1.0" && account.System != "2.0") {
		t.Fatalf("FOUNDRY_LIVE_SEVDESK is not an account: %v", err)
	}
	ctx := context.Background()
	k := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}), "sevdesk").(*sevdeskKind)
	src := Source{Secret: account.Token}
	read := func(table string) ([]map[string]any, error) {
		sink := &rowSink{}
		_, err := k.Sync(ctx, src, Table{Name: table}, sink)
		return sink.rows, err
	}

	t.Run("a wrong token reads nothing", func(t *testing.T) {
		wrong := make([]byte, 16)
		_, _ = rand.Read(wrong)
		d, err := k.Discover(ctx, Source{Secret: hex.EncodeToString(wrong)})
		var authErr *AuthError
		if !errors.As(err, &authErr) || len(d.Tables) != 0 {
			t.Fatalf("a wrong token: %d tables, %v", len(d.Tables), err)
		}
	})

	var d Discovery
	t.Run("a test lists every table the account can read and records the rest", func(t *testing.T) {
		var err error
		if d, err = k.Discover(Interactive(ctx), src); err != nil {
			t.Fatal(err)
		}
		var want, unavailable []string
		for _, table := range sevdeskTables {
			switch {
			case slices.Contains(account.Details.Unavailable, table.name),
				table.system2 != "" && account.System == "1.0":
				unavailable = append(unavailable, table.name)
			default:
				want = append(want, table.name)
			}
		}
		if !slices.Equal(tableNames(d), want) || !slices.Equal(unavailableNames(d), unavailable) {
			t.Fatalf("tables = %v, unavailable = %v", tableNames(d), d.Unavailable)
		}
		var settings SevdeskSettings
		if err := json.Unmarshal(d.Settings, &settings); err != nil || len(settings.Unreadable) != len(account.Details.Unavailable) {
			t.Fatalf("settings = %s", d.Settings)
		}
		for table, least := range account.Seeded {
			if least > 0 && len(findTable(t, d, table).Preview) == 0 {
				t.Errorf("%s: no preview of a seeded table", table)
			}
		}
		// A sync of those settings asks the version and one tax rule, and lists the same tables.
		synced, err := k.Discover(ctx, Source{Secret: account.Token, ForSync: true, Settings: d.Settings})
		if err != nil || !slices.Equal(tableNames(synced), want) {
			t.Fatalf("a sync's tables = %v, %v", tableNames(synced), err)
		}
	})
	if t.Failed() {
		return
	}

	t.Run("reads every table completely, each row once", func(t *testing.T) {
		for _, table := range d.Tables {
			rows, err := read(table.Name)
			if err != nil {
				t.Fatalf("%s: %v", table.Name, err)
			}
			ids := sevdeskLiveKeys(rows, table.PrimaryKey...)
			if unique := len(slices.Compact(slices.Clone(ids))); unique != len(rows) || len(rows) < account.Seeded[table.Name] {
				t.Errorf("%s: %d rows, %d ids, seeded %d", table.Name, len(rows), unique, account.Seeded[table.Name])
			}
			// Every day reads as its day, whatever time sevdesk sent with it.
			for _, row := range rows {
				for field := range sevdeskDays {
					if day, ok := row[snakeCase(field)].(string); ok && !sevdeskLiveDayRE.MatchString(day) {
						t.Errorf("%s %v: %s = %q is not a day", table.Name, row[table.PrimaryKey[0]], snakeCase(field), day)
					}
				}
			}
			if table.Name == "invoices" {
				for _, id := range []string{account.Details.DunningInvoice, account.Details.RecurringInvoice} {
					if id != "" && !slices.Contains(ids, id) {
						t.Errorf("invoices: showAll left out invoice %s", id)
					}
				}
			}
		}
	})

	t.Run("every document's tax rule is a row of tax_rules, by id", func(t *testing.T) {
		if account.System == "1.0" {
			t.Skip("bookkeeping system 1.0 has no tax rules")
		}
		rules, err := read("tax_rules")
		if err != nil {
			t.Fatal(err)
		}
		ids := sevdeskLiveKeys(rules, "id")
		// sevdesk's own list: every rule, named or not, each with its code.
		if len(ids) < 2 || len(slices.Compact(slices.Clone(ids))) != len(ids) {
			t.Fatalf("tax rules = %v", ids)
		}
		for _, rule := range rules {
			if code, _ := rule["code"].(string); code == "" || rule["name"] == nil {
				t.Errorf("rule %v has no code or name", rule)
			}
		}
		named := map[string]bool{}
		for _, table := range []string{"invoices", "credit_notes", "orders", "vouchers"} {
			rows, err := read(table)
			if err != nil {
				t.Fatalf("%s: %v", table, err)
			}
			for _, row := range rows {
				if id, ok := row["tax_rule_id"]; ok && id != nil {
					named[fmt.Sprint(id)] = true
					if !slices.Contains(ids, fmt.Sprint(id)) {
						t.Errorf("%s %v names tax rule %v, which tax_rules lacks", table, row["id"], id)
					}
				}
			}
		}
		if len(named) == 0 || len(named) >= len(ids) {
			t.Errorf("documents name %d of %d rules; the account's seeded documents name some, not all", len(named), len(ids))
		}
		// Each voucher position reaches its voucher's rule.
		vouchers, err := read("vouchers")
		if err != nil {
			t.Fatal(err)
		}
		ruleOf := map[string]string{}
		for _, v := range vouchers {
			ruleOf[fmt.Sprint(v["id"])] = fmt.Sprint(v["tax_rule_id"])
		}
		positions, err := read("voucher_positions")
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range positions {
			if rule := ruleOf[fmt.Sprint(p["voucher_id"])]; !slices.Contains(ids, rule) {
				t.Errorf("voucher position %v resolves to no rule (%q)", p["id"], rule)
			}
		}
	})

	t.Run("balances, documents, the account and the lookups make the books' ids readable", func(t *testing.T) {
		rows := map[string][]map[string]any{}
		for _, table := range []string{"check_accounts", "check_account_transactions", "check_account_balances", "tenant", "documents",
			"vouchers", "voucher_positions", "accounts", "datev_accounts", "contacts", "categories", "communication_ways",
			"communication_way_keys", "contact_custom_fields", "contact_custom_field_settings", "private_transaction_rules"} {
			var err error
			if rows[table], err = read(table); err != nil {
				t.Fatalf("%s: %v", table, err)
			}
		}
		keys := func(table, column string) map[string]bool {
			set := map[string]bool{}
			for _, row := range rows[table] {
				set[fmt.Sprint(row[column])] = true
			}
			return set
		}
		// Each account's balance this month is the sum of its transactions
		// to the month's end, and every month from its first has a row.
		now := time.Now().In(sevdeskBooks)
		monthEnd := time.Date(now.Year(), now.Month()+1, 0, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
		sums, first := map[string]float64{}, map[string]string{}
		for _, tx := range rows["check_account_transactions"] {
			id, day := fmt.Sprint(tx["check_account_id"]), fmt.Sprint(tx["value_date"])
			if day <= monthEnd {
				var amount float64
				_, _ = fmt.Sscan(fmt.Sprint(tx["amount"]), &amount)
				sums[id] += amount
			}
			if first[id] == "" || day < first[id] {
				first[id] = day
			}
		}
		months := map[string]int{}
		for _, b := range rows["check_account_balances"] {
			id := fmt.Sprint(b["check_account_id"])
			months[id]++
			if b["day"] != monthEnd {
				continue
			}
			var balance float64
			_, _ = fmt.Sscan(fmt.Sprint(b["balance"]), &balance)
			if diff := balance - sums[id]; diff > 0.005 || diff < -0.005 {
				t.Errorf("account %s: balance %v at %s, transactions sum to %v", id, b["balance"], monthEnd, sums[id])
			}
		}
		for _, a := range rows["check_accounts"] {
			id := fmt.Sprint(a["id"])
			want := 1
			if f, err := time.Parse(time.DateOnly, first[id]); err == nil {
				want = (now.Year()-f.Year())*12 + int(now.Month()-f.Month()) + 1
			}
			if months[id] != want {
				t.Errorf("account %s: %d months of balances, want %d from %s", id, months[id], want, first[id])
			}
		}
		if len(rows["tenant"]) != 1 || rows["tenant"][0]["default_currency"] == nil {
			t.Errorf("tenant = %v", rows["tenant"])
		}
		// A voucher's receipt names it; each position's DATEV account, each
		// way's key and each contact's category is a row.
		vouchers := keys("vouchers", "id")
		for _, doc := range rows["documents"] {
			if doc["base_object_type"] == "Voucher" && !vouchers[fmt.Sprint(doc["base_object_id"])] {
				t.Errorf("document %v names voucher %v, which vouchers lacks", doc["id"], doc["base_object_id"])
			}
		}
		datev, receipts := keys("datev_accounts", "id"), keys("accounts", "account_datev_id")
		for _, p := range rows["voucher_positions"] {
			if id, ok := p["account_datev_id"]; ok && id != nil && !datev[fmt.Sprint(id)] {
				t.Errorf("voucher position %v names DATEV account %v, which datev_accounts lacks (accounts has it: %v)",
					p["id"], id, receipts[fmt.Sprint(id)])
			}
		}
		for table, ref := range map[string][2]string{"communication_ways": {"key_id", "communication_way_keys"}, "contacts": {"category_id", "categories"}} {
			set := keys(ref[1], "id")
			for _, row := range rows[table] {
				if id, ok := row[ref[0]]; ok && id != nil && !set[fmt.Sprint(id)] {
					t.Errorf("%s %v: %s %v is no row of %s", table, row["id"], ref[0], id, ref[1])
				}
			}
		}
		t.Logf("balances %d, documents %d, DATEV accounts %d, categories %d, keys %d, custom fields %d/%d, private rules %d",
			len(rows["check_account_balances"]), len(rows["documents"]), len(rows["datev_accounts"]), len(rows["categories"]),
			len(rows["communication_way_keys"]), len(rows["contact_custom_fields"]), len(rows["contact_custom_field_settings"]),
			len(rows["private_transaction_rules"]))
	})

	t.Run("small windows and pages read the same rows", func(t *testing.T) {
		// The contacts live tests make and delete come and go between reads
		// (the syncer's live test may run at once): they aren't compared.
		settled := func(rows []map[string]any) []map[string]any {
			return slices.DeleteFunc(rows, func(row map[string]any) bool {
				return strings.Contains(fmt.Sprint(row["name"]), " live test ")
			})
		}
		full := map[string][]string{}
		for _, name := range []string{"invoices", "credit_notes", "contacts", "invoice_positions"} {
			rows, err := read(name)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			full[name] = sevdeskLiveKeys(settled(rows), "id")
		}
		sevdeskSmallPages(t, 2)
		split := sevdeskSplit
		sevdeskSplit = 2
		t.Cleanup(func() { sevdeskSplit = split })
		for name, want := range full {
			if len(want) > 200 {
				continue // too many requests at two rows a page
			}
			rows, err := read(name)
			if got := sevdeskLiveKeys(settled(rows), "id"); err != nil || !slices.Equal(got, want) {
				t.Errorf("%s at two a page: %v, %v; want %v", name, got, err, want)
			}
		}
	})

	t.Run("a change read finds a contact made since its cursor", func(t *testing.T) {
		tables := []Table{{Name: "contacts", PrimaryKey: []string{"id"}}}
		start, err := k.Start(ctx, src, tables)
		if err != nil {
			t.Fatal(err)
		}
		name := fmt.Sprintf("Foundry connector live test %d", time.Now().UnixNano())
		id := sevdeskLiveContact(t, account.Token, name)
		deadline := time.Now().Add(30 * time.Second)
		for {
			w := &sevdeskChanges{}
			if _, err := k.Changes(ctx, src, tables, start.Cursor, w); err != nil {
				t.Fatal(err)
			}
			if slices.Contains(w.ops, "upsert contacts "+id) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("no change read found contact %s: %v", id, w.ops)
			}
			time.Sleep(3 * time.Second)
		}
	})
}

var sevdeskLiveDayRE = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)

// sevdeskLiveKeys are rows' key values (columns joined by a space), sorted.
func sevdeskLiveKeys(rows []map[string]any, key ...string) []string {
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		values := make([]string, 0, len(key))
		for _, column := range key {
			values = append(values, fmt.Sprint(row[column]))
		}
		ids = append(ids, strings.Join(values, " "))
	}
	slices.Sort(ids)
	return ids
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
			req, _ := http.NewRequest(method, DefaultEndpoints().Sevdesk+path, strings.NewReader(string(encoded)))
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
	if object == nil || fmt.Sprint(object["id"]) == "" {
		t.Fatalf("sevdesk made no contact: %v", created)
	}
	id := fmt.Sprint(object["id"])
	t.Cleanup(func() { api(http.MethodDelete, "/Contact/"+id, nil) })
	return id
}
