package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// sevdeskTestToken has a token's shape (32 hexadecimal characters) and is
// built at runtime, so no fixture reads as a credential.
var sevdeskTestToken = strings.Repeat("0a1b", 8)

// sevdeskAccount is a sevdesk account a test reads and edits: each list's
// rows as sevdesk writes them, and how its answers misbehave.
type sevdeskAccount struct {
	t       *testing.T
	mu      sync.Mutex
	version string
	lists   map[string][]map[string]any
	// status answers a path with that status instead.
	status map[string]int
	// inclusive filters keep rows on their bounds (createAfter, createBefore,
	// updateAfter); exclusive ones leave them out.
	inclusive bool
	// ignoresCreate lists ignore createAfter and createBefore.
	ignoresCreate bool
	// uncounted paths answer no total.
	uncounted map[string]bool
	// one answers a path of one row by id (AccountDatev/{id}), which no
	// list need hold; any other such path but a listed invoice's is not found.
	one map[string]map[string]any
	// answers answers a path as given, whatever the lists hold.
	answers map[string]sevdeskAnswered
	// limited and failing answer the next requests 429 and 500.
	limited, failing int
	// nullBalance answers every balance null.
	nullBalance bool
	// files answers a download path with that content.
	files map[string]string
	// before runs before each list answer, under the lock: a test edits the
	// account mid-read there.
	before func(path string, query url.Values)
	calls  []string
}

type sevdeskAnswered struct {
	status int
	body   any
}

func newSevdeskAccount(t *testing.T) *sevdeskAccount {
	return &sevdeskAccount{t: t, version: "2.0", lists: map[string][]map[string]any{}, status: map[string]int{},
		uncounted: map[string]bool{}, one: map[string]map[string]any{}}
}

// sevdeskAt is a time sevdesk writes, in Berlin's winter offset.
func sevdeskAt(unix int64) string {
	return time.Unix(unix, 0).In(time.FixedZone("CET", 3600)).Format(time.RFC3339)
}

// sevdeskDoc is a row of objectName with id, created and updated at unix
// seconds, in client 77, with fields.
func sevdeskDoc(objectName string, id int, created, updated int64, fields map[string]any) map[string]any {
	row := map[string]any{"id": strconv.Itoa(id), "objectName": objectName, "create": sevdeskAt(created), "update": sevdeskAt(updated),
		"sevClient": map[string]any{"id": "77", "objectName": "SevClient"}}
	for k, v := range fields {
		row[k] = v
	}
	return row
}

func sevdeskRef(id, objectName string) map[string]any {
	return map[string]any{"id": id, "objectName": objectName}
}

func (a *sevdeskAccount) put(path string, rows ...map[string]any) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.lists[path] = append(a.lists[path], rows...)
}

// requests is how many requests asked path.
func (a *sevdeskAccount) requests(path string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := 0
	for _, c := range a.calls {
		if c == path || strings.HasPrefix(c, path+"?") {
			n++
		}
	}
	return n
}

func (a *sevdeskAccount) serve() string {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		path, q := strings.TrimPrefix(r.URL.Path, "/api/v1"), r.URL.Query()
		a.calls = append(a.calls, path+"?"+r.URL.RawQuery)
		answer := func(status int, v any) {
			b, _ := json.Marshal(v)
			w.WriteHeader(status)
			_, _ = w.Write(b)
		}
		switch {
		case r.Header.Get("Authorization") != sevdeskTestToken:
			answer(http.StatusUnauthorized, map[string]any{"status": 401, "message": "Authentication required"})
			return
		case r.Header.Get("User-Agent") != "Helix Foundry" || r.Header.Get("Accept") != "application/json":
			a.t.Errorf("%s: User-Agent %q, Accept %q", path, r.Header.Get("User-Agent"), r.Header.Get("Accept"))
		case a.limited > 0:
			a.limited--
			w.Header().Set("Retry-After", "1")
			answer(http.StatusTooManyRequests, map[string]any{"error": map[string]any{"message": "Too many requests"}})
			return
		case a.failing > 0:
			a.failing--
			answer(http.StatusInternalServerError, map[string]any{"error": map[string]any{"message": "Internal error"}})
			return
		case a.status[path] != 0:
			answer(a.status[path], map[string]any{"error": map[string]any{"message": "refused"}})
			return
		case path == "/Tools/bookkeepingSystemVersion":
			answer(http.StatusOK, map[string]any{"objects": map[string]any{"version": a.version}})
			return
		}
		if a.before != nil {
			a.before(path, q)
		}
		if given, ok := a.answers[path]; ok {
			answer(given.status, given.body)
			return
		}
		if file, ok := a.files[path]; ok {
			answer(http.StatusOK, map[string]any{"objects": map[string]any{"content": []byte(file)}})
			return
		}
		// A balance is the sum of the account's transactions to the day.
		if m := sevdeskBalancePathRE.FindStringSubmatch(path); m != nil {
			if q.Get("date") == "" {
				a.t.Errorf("%s asked without a date", r.URL)
			}
			sum := 0.0
			for _, row := range a.lists["/CheckAccountTransaction"] {
				ref, _ := row["checkAccount"].(map[string]any)
				if ref != nil && ref["id"] == m[1] && fmt.Sprint(row["valueDate"])[:10] <= q.Get("date") {
					f, _ := strconv.ParseFloat(fmt.Sprint(row["amount"]), 64)
					sum += f
				}
			}
			if a.nullBalance {
				answer(http.StatusOK, map[string]any{"objects": nil})
				return
			}
			answer(http.StatusOK, map[string]any{"objects": strconv.FormatFloat(sum, 'f', -1, 64)})
			return
		}
		// One row by id, as AccountDatev/{id} answers.
		if row, ok := a.one[path]; ok {
			answer(http.StatusOK, map[string]any{"objects": []any{row}})
			return
		}
		if id, ok := strings.CutPrefix(path, "/Invoice/"); ok {
			for _, row := range a.lists["/Invoice"] {
				if fmt.Sprint(row["id"]) == id {
					answer(http.StatusOK, map[string]any{"objects": []any{row}})
					return
				}
			}
		}
		if sevdeskOnePathRE.MatchString(path) {
			answer(http.StatusNotFound, map[string]any{"error": map[string]any{"message": "not found"}})
			return
		}
		rows, ok := a.lists[path]
		if !ok {
			a.t.Errorf("unexpected request %s", r.URL)
			answer(http.StatusNotFound, map[string]any{"error": map[string]any{"message": "not found"}})
			return
		}
		if path == "/ReceiptGuidance/forAllAccounts" {
			answer(http.StatusOK, map[string]any{"objects": rows})
			return
		}
		if q.Get("limit") == "" {
			a.t.Errorf("%s asked without a limit", r.URL)
		}
		matched := slices.DeleteFunc(slices.Clone(rows), func(row map[string]any) bool {
			// sevdesk lists archived check accounts (status 0) with status=0 only.
			archived := path == "/CheckAccount" && q.Get("status") != "0" && row["status"] == "0"
			return archived || !a.matches(row, q)
		})
		// sevdesk sorts by date; ids descending stand in for it here.
		sort.SliceStable(matched, func(i, j int) bool { return atoi(matched[i]["id"]) > atoi(matched[j]["id"]) })
		limit, _ := strconv.Atoi(q.Get("limit"))
		offset, _ := strconv.Atoi(q.Get("offset"))
		page := append([]map[string]any{}, matched[min(offset, len(matched)):min(offset+limit, len(matched))]...)
		body := map[string]any{"objects": page}
		if q.Get("countAll") == "true" && !a.uncounted[path] {
			body["total"] = strconv.Itoa(len(matched))
		}
		answer(http.StatusOK, body)
	}))
	a.t.Cleanup(server.Close)
	return server.URL + "/api/v1"
}

var (
	sevdeskBalancePathRE = regexp.MustCompile(`^/CheckAccount/([0-9]+)/getBalanceAtDate$`)
	sevdeskOnePathRE     = regexp.MustCompile(`^/[A-Za-z]+/[0-9]+$`)
)

func atoi(v any) int {
	n, _ := strconv.Atoi(fmt.Sprint(v))
	return n
}

// matches says row passes q's filters: times by creation and last update,
// and a parent by [id].
func (a *sevdeskAccount) matches(row map[string]any, q url.Values) bool {
	at := func(field string) int64 {
		ts, err := time.Parse(time.RFC3339, row[field].(string))
		if err != nil {
			a.t.Fatal(err)
		}
		return ts.Unix()
	}
	after := func(v int64, bound string) bool {
		b, _ := strconv.ParseInt(bound, 10, 64)
		return v > b || a.inclusive && v == b
	}
	before := func(v int64, bound string) bool {
		b, _ := strconv.ParseInt(bound, 10, 64)
		return v < b || a.inclusive && v == b
	}
	for name, values := range q {
		v := values[0]
		switch {
		case name == "createAfter" && !a.ignoresCreate && !after(at("create"), v),
			name == "createBefore" && !a.ignoresCreate && !before(at("create"), v),
			name == "updateAfter" && !after(at("update"), v):
			return false
		case strings.HasSuffix(name, "[id]"):
			ref, _ := row[strings.TrimSuffix(name, "[id]")].(map[string]any)
			if ref == nil || ref["id"] != v {
				return false
			}
		}
	}
	return true
}

// sevdeskTestKind is the sevdesk kind reading url, unpaced and without
// retry waits.
func sevdeskTestKind(t *testing.T, url string) *sevdeskKind {
	t.Helper()
	noBackoff(t)
	every := sevdeskEvery
	sevdeskEvery = 0
	t.Cleanup(func() { sevdeskEvery = every })
	k := kindOf(t, NewCatalog(Endpoints{Sevdesk: url}, Guard{AllowPrivate: true}, S3Options{}, EventsOptions{}), "sevdesk")
	return k.(*sevdeskKind)
}

// sevdeskSmallPages shrinks a page to n rows.
func sevdeskSmallPages(t *testing.T, n int) {
	t.Helper()
	page := sevdeskPage
	sevdeskPage = n
	t.Cleanup(func() { sevdeskPage = page })
}

// sevdeskEveryList gives each list path the account's tables read one row.
func sevdeskEveryList(a *sevdeskAccount) {
	for _, t := range sevdeskTables {
		if _, ok := a.lists[t.path]; ok {
			continue
		}
		switch t.read {
		case sevdeskOneAnswer:
			a.put(t.path, map[string]any{"accountDatevId": json.Number("3400"), "accountNumber": "3400",
				"accountName": "Wareneingang 19 % Vorsteuer", "allowedReceiptTypes": []any{"EXPENSE"}})
		default:
			a.put(t.path, sevdeskDoc(strings.TrimPrefix(t.path, "/"), 1, 1_700_000_000, 1_700_000_000, nil))
		}
	}
}

// sevdeskLateAsks checks calls are that many bookkeeping system versions
// and one row of each late list once (a balance's after its check
// account's), but those of 2.0 alone on legacy: what a sync of recorded
// settings asks.
func sevdeskLateAsks(t *testing.T, calls []string, versions int, legacy bool) {
	t.Helper()
	var lists, want []string
	for _, call := range calls {
		switch {
		case strings.HasPrefix(call, "/Tools/bookkeepingSystemVersion"):
			versions--
		case !strings.Contains(call, "/getBalanceAtDate?"):
			lists = append(lists, call)
		}
	}
	for _, t := range sevdeskTables {
		if t.late && (!legacy || t.system2 == "") {
			want = append(want, t.path+"?")
		}
	}
	ok := versions == 0 && len(lists) == len(want)
	for i := 0; ok && i < len(lists); i++ {
		ok = strings.HasPrefix(lists[i], want[i]) && strings.Contains(lists[i], "limit=1&")
	}
	if !ok {
		t.Fatalf("a sync asked %v, not one row of each of %v", calls, want)
	}
}

func sevdeskSyncTable(t *testing.T, k *sevdeskKind, table string) ([]map[string]any, error) {
	t.Helper()
	sink := &rowSink{}
	_, err := k.Sync(context.Background(), Source{Secret: sevdeskTestToken}, Table{Name: table}, sink)
	return sink.rows, err
}

func sevdeskIDs(rows []map[string]any) []string {
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, fmt.Sprint(row["id"]))
	}
	slices.Sort(ids)
	return ids
}

func TestSevdeskPrepare(t *testing.T) {
	k := sevdeskTestKind(t, "http://unused")
	settings, err := k.Prepare(Source{Secret: " " + sevdeskTestToken + "\n", Settings: json.RawMessage(`{}`)})
	if err != nil || string(settings) != `{}` {
		t.Fatalf("Prepare = %s, %v", settings, err)
	}
	if _, err := k.Prepare(Source{Secret: strings.ToUpper(sevdeskTestToken)}); err != nil {
		t.Fatalf("an upper-case token: %v", err)
	}
	for _, secret := range []string{"", sevdeskTestToken[:31], sevdeskTestToken + "0", strings.Repeat("g", 32), "Token " + sevdeskTestToken} {
		_, err := k.Prepare(Source{Secret: secret})
		var invalidErr *InvalidError
		if !errors.As(err, &invalidErr) ||
			invalidErr.Message != "a sevdesk API token is 32 hexadecimal characters; copy it from Erweiterungen › API" {
			t.Fatalf("Prepare(%q) = %v", secret, err)
		}
	}
	for _, raw := range []string{`{"unreadable":{}}`, `{"tables":["vouchers"],"unreadable":{"vouchers":"no"}}`, `{"other":1}`, `[]`} {
		if _, err := k.Prepare(Source{Secret: sevdeskTestToken, Settings: json.RawMessage(raw)}); err == nil {
			t.Fatalf("Prepare took settings a person can't give: %s", raw)
		}
	}
	// A choice is kept in sevdeskTables' order, trimmed and once each; none,
	// or an empty one, is every table.
	for raw, want := range map[string]string{
		`{"tables":[" voucher_positions","vouchers","vouchers "]}`: `{"tables":["vouchers","voucher_positions"]}`,
		`{"tables":[],"unreadable":null}`:                          `{}`,
		`{"tables":[" "]}`:                                         `{}`,
	} {
		if got, err := k.Prepare(Source{Secret: sevdeskTestToken, Settings: json.RawMessage(raw)}); err != nil || string(got) != want {
			t.Fatalf("Prepare(%s) = %s, %v", raw, got, err)
		}
	}
	_, err = k.Prepare(Source{Secret: sevdeskTestToken, Settings: json.RawMessage(`{"tables":["vouchers","Vouchers"]}`)})
	var invalidErr *InvalidError
	if !errors.As(err, &invalidErr) || invalidErr.Message != `sevdesk has no table "Vouchers"; test the connection and choose among its tables` {
		t.Fatalf("an unknown table: %v", err)
	}
	if got := k.Hint(" " + sevdeskTestToken + " "); got != "…0a1b" {
		t.Fatalf("Hint = %q", got)
	}
	if k.Name() != "sevdesk" || k.DisplayName() != "sevdesk" || k.MinInterval(Source{}) != time.Hour {
		t.Fatalf("%s %s %s", k.Name(), k.DisplayName(), k.MinInterval(Source{}))
	}
}

// TestSevdeskSettingsStrict pins what a rollback runs into: settings with a
// field the binary doesn't know are refused for good, while settings with
// the field removed (the rollback's step) read as every table.
func TestSevdeskSettingsStrict(t *testing.T) {
	_, err := sevdeskSettingsOf(json.RawMessage(`{"tables":["vouchers"],"later":1,"unreadable":{}}`))
	var invalidErr *InvalidError
	if !errors.As(err, &invalidErr) || invalidErr.Message != "these sevdesk settings can't be read; enter the API token again" {
		t.Fatalf("a field it doesn't know: %v", err)
	}
	s, err := sevdeskSettingsOf(json.RawMessage(`{"unreadable":{"accounts":"bookkeeping system 1.0"}}`))
	if err != nil || len(s.Tables) != 0 || !s.chosen("vouchers") || !s.chosen("accounts") {
		t.Fatalf("settings without tables = %+v, %v", s, err)
	}
	s, err = sevdeskSettingsOf(json.RawMessage(`{"tables":["vouchers"],"unreadable":{}}`))
	if err != nil || !s.chosen("vouchers") || s.chosen("accounts") {
		t.Fatalf("settings with tables = %+v, %v", s, err)
	}
}

func TestSevdeskDiscover(t *testing.T) {
	ctx := context.Background()
	t.Run("a test lists every table with previews and records what it read", func(t *testing.T) {
		a := newSevdeskAccount(t)
		sevdeskEveryList(a)
		for i := 2; i <= 7; i++ {
			a.put("/Invoice", sevdeskDoc("Invoice", i, 1_700_000_000, 1_700_000_000, map[string]any{"invoiceDate": "2024-04-08T00:00:00+02:00"}))
		}
		k := sevdeskTestKind(t, a.serve())
		d, err := k.Discover(ctx, Source{Secret: sevdeskTestToken})
		if err != nil {
			t.Fatal(err)
		}
		var want []string
		for _, t := range sevdeskTables {
			want = append(want, t.name)
		}
		if !slices.Equal(tableNames(d), want) || len(d.Unavailable) != 0 || len(d.Warnings) != 0 {
			t.Fatalf("tables = %v, unavailable = %v, warnings = %v", tableNames(d), d.Unavailable, d.Warnings)
		}
		if string(d.Settings) != `{"unreadable":{}}` {
			t.Fatalf("settings = %s", d.Settings)
		}
		invoices := findTable(t, d, "invoices")
		if len(invoices.Preview) != 5 || !slices.Equal(invoices.PrimaryKey, []string{"id"}) ||
			!slices.Contains(invoices.ForeignKeys, foreignKey("contact_id", "contacts", "id")) {
			t.Fatalf("invoices = %+v", invoices)
		}
		if !strings.Contains(string(invoices.Preview[0]), `"invoice_date":"2024-04-08"`) {
			t.Fatalf("preview = %s", invoices.Preview[0])
		}
		if accounts := findTable(t, d, "accounts"); !slices.Equal(accounts.PrimaryKey, []string{"account_datev_id"}) {
			t.Fatalf("accounts = %+v", accounts)
		}
		for _, name := range []string{"invoices", "credit_notes", "orders", "vouchers"} {
			if fks := findTable(t, d, name).ForeignKeys; !slices.Contains(fks, foreignKey("tax_rule_id", "tax_rules", "id")) {
				t.Fatalf("%s names no tax rule: %v", name, fks)
			}
		}
		if rules := findTable(t, d, "tax_rules"); !slices.Equal(rules.PrimaryKey, []string{"id"}) || len(rules.Preview) != 1 {
			t.Fatalf("tax_rules = %+v", rules)
		}
		positions := findTable(t, d, "voucher_positions")
		if !slices.Contains(positions.ForeignKeys, foreignKey("account_datev_id", "accounts", "account_datev_id")) ||
			!slices.Contains(positions.ForeignKeys, foreignKey("accounting_type_id", "accounting_types", "id")) {
			t.Fatalf("voucher_positions = %+v", positions.ForeignKeys)
		}
		for _, call := range a.calls {
			if strings.Contains(call, "Export") || strings.Contains(call, "Report") {
				t.Fatalf("asked %s", call)
			}
		}
	})
	t.Run("lists the token can't read are unavailable, saying why, and recorded", func(t *testing.T) {
		a := newSevdeskAccount(t)
		sevdeskEveryList(a)
		a.status["/CheckAccountTransactionLog"] = http.StatusNotFound
		a.status["/AccountingType"] = http.StatusBadRequest
		a.status["/CheckAccountTransaction"] = http.StatusForbidden
		k := sevdeskTestKind(t, a.serve())
		d, err := k.Discover(ctx, Source{Secret: sevdeskTestToken})
		if err != nil {
			t.Fatal(err)
		}
		want := []Unavailable{
			{"check_account_transactions", "the sevdesk user this token belongs to may not read check account transactions; use an administrator's API token"},
			{"transaction_bookings", "sevdesk no longer serves /CheckAccountTransactionLog, which is not part of its published API"},
			{"accounting_types", "sevdesk no longer serves /AccountingType, which is not part of its published API"},
		}
		if !slices.Equal(d.Unavailable, want) {
			t.Fatalf("unavailable = %v", d.Unavailable)
		}
		// A foreign key to a table it can't read is left out.
		if fks := findTable(t, d, "voucher_positions").ForeignKeys; slices.Contains(fks, foreignKey("accounting_type_id", "accounting_types", "id")) {
			t.Fatalf("voucher_positions = %v", fks)
		}
		var settings SevdeskSettings
		if err := json.Unmarshal(d.Settings, &settings); err != nil || len(settings.Unreadable) != 3 ||
			settings.Unreadable["transaction_bookings"] != want[1].Reason {
			t.Fatalf("settings = %s", d.Settings)
		}

		// A sync of those settings asks the version and one row of each late
		// list (readable ones are named nowhere in settings), no other list,
		// so none answers an error; it keeps what the test recorded.
		before := len(a.calls)
		synced, err := k.Discover(ctx, Source{Secret: sevdeskTestToken, ForSync: true, Settings: d.Settings})
		if err != nil {
			t.Fatal(err)
		}
		sevdeskLateAsks(t, a.calls[before:], 1, false)
		if !slices.Equal(synced.Unavailable, want) || string(synced.Settings) != string(d.Settings) || synced.Tables[0].Preview != nil {
			t.Fatalf("sync discovery = %+v", synced)
		}
		// Settings that name the late lists unreadable never ask them.
		var recorded SevdeskSettings
		if err := json.Unmarshal(d.Settings, &recorded); err != nil {
			t.Fatal(err)
		}
		for _, t := range sevdeskTables {
			if t.late {
				recorded.Unreadable[t.name] = "the sevdesk user this token belongs to may not read " + t.name + "; use an administrator's API token"
			}
		}
		before = len(a.calls)
		if synced, err = k.Discover(ctx, Source{Secret: sevdeskTestToken, ForSync: true, Settings: encodeJSON(recorded)}); err != nil ||
			len(a.calls)-before != 1 || synced.Settings != nil || !slices.Contains(unavailableNames(synced), "tax_rules") {
			t.Fatalf("sync = %+v, %v, calls = %v", synced, err, a.calls[before:])
		}
	})
	t.Run("a sync of settings no test recorded asks the lists itself", func(t *testing.T) {
		a := newSevdeskAccount(t)
		sevdeskEveryList(a)
		a.status["/AccountingType"] = http.StatusNotFound
		k := sevdeskTestKind(t, a.serve())
		d, err := k.Discover(ctx, Source{Secret: sevdeskTestToken, ForSync: true, Settings: json.RawMessage(`{}`)})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(unavailableNames(d), []string{"accounting_types"}) || d.Tables[0].Preview != nil || d.Settings == nil {
			t.Fatalf("discovery = %+v", d)
		}
		if a.requests("/Invoice") != 1 || !strings.Contains(a.calls[slices.IndexFunc(a.calls, func(c string) bool {
			return strings.HasPrefix(c, "/Invoice?")
		})], "limit=1&") {
			t.Fatalf("calls = %v", a.calls)
		}
	})
	t.Run("a choice asks only the chosen lists, and its settings keep it", func(t *testing.T) {
		// The account holds only vouchers and their positions: any other list
		// asked fails the test (serve's unexpected request).
		a := newSevdeskAccount(t)
		a.put("/Voucher", sevdeskDoc("Voucher", 1, 1_700_000_000, 1_700_000_000, nil))
		a.put("/VoucherPos", sevdeskDoc("VoucherPos", 11, 1_700_000_000, 1_700_000_000, map[string]any{"voucher": sevdeskRef("1", "Voucher")}),
			sevdeskDoc("VoucherPos", 12, 1_700_000_000, 1_700_000_000, map[string]any{"voucher": sevdeskRef("1", "Voucher")}))
		k := sevdeskTestKind(t, a.serve())
		choice := json.RawMessage(`{"tables":["vouchers","voucher_positions"]}`)
		d, err := k.Discover(ctx, Source{Secret: sevdeskTestToken, Settings: choice})
		if err != nil {
			t.Fatal(err)
		}
		if a.requests("/Tools/bookkeepingSystemVersion") != 1 || a.requests("/Voucher") != 1 || a.requests("/VoucherPos") != 1 || len(a.calls) != 3 {
			t.Fatalf("calls = %v", a.calls)
		}
		if string(d.Settings) != `{"tables":["vouchers","voucher_positions"],"unreadable":{}}` || len(d.Unavailable) != 0 {
			t.Fatalf("settings = %s, unavailable = %v", d.Settings, d.Unavailable)
		}
		// Every table is listed to choose from; only the chosen were read.
		if len(d.Tables) != len(sevdeskTables) || findTable(t, d, "invoices").Preview != nil {
			t.Fatalf("tables = %v", tableNames(d))
		}
		positions := findTable(t, d, "voucher_positions")
		if len(positions.Preview) != 2 || !strings.Contains(string(positions.Preview[0]), `"voucher_id":"1"`) ||
			!slices.Contains(positions.ForeignKeys, foreignKey("voucher_id", "vouchers", "id")) {
			t.Fatalf("voucher_positions = %+v", positions)
		}

		// A sync of settings no test recorded reads one row of each chosen list.
		before := len(a.calls)
		synced, err := k.Discover(ctx, Source{Secret: sevdeskTestToken, ForSync: true, Settings: choice})
		if err != nil || string(synced.Settings) != string(d.Settings) || len(a.calls)-before != 3 {
			t.Fatalf("sync = %s, %v, calls = %v", synced.Settings, err, a.calls[before:])
		}
		// A sync of recorded settings asks the version alone.
		before = len(a.calls)
		if synced, err = k.Discover(ctx, Source{Secret: sevdeskTestToken, ForSync: true, Settings: d.Settings}); err != nil ||
			synced.Settings != nil || len(a.calls)-before != 1 {
			t.Fatalf("sync = %+v, %v, calls = %v", synced, err, a.calls[before:])
		}

		// A chosen list the token can't read is unavailable and recorded.
		a.status["/VoucherPos"] = http.StatusForbidden
		if d, err = k.Discover(ctx, Source{Secret: sevdeskTestToken, Settings: choice}); err != nil ||
			!slices.Equal(unavailableNames(d), []string{"voucher_positions"}) ||
			!strings.HasPrefix(string(d.Settings), `{"tables":["vouchers","voucher_positions"],"unreadable":{"voucher_positions":`) {
			t.Fatalf("discovery = %+v, %v", d, err)
		}
	})
	t.Run("bookkeeping system 1.0 has no accounts or tax rules and says so", func(t *testing.T) {
		a := newSevdeskAccount(t)
		a.version = "1.0"
		sevdeskEveryList(a)
		k := sevdeskTestKind(t, a.serve())
		d, err := k.Discover(ctx, Source{Secret: sevdeskTestToken})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(d.Unavailable, []Unavailable{{"accounts", sevdeskLegacyAccounts}, {"tax_rules", sevdeskLegacyTaxRules}}) ||
			!slices.Equal(d.Warnings, []string{"this account still uses sevdesk's bookkeeping system 1.0; booking accounts come from accounting types"}) {
			t.Fatalf("unavailable = %v, warnings = %v", d.Unavailable, d.Warnings)
		}
		if a.requests("/ReceiptGuidance/forAllAccounts") != 0 || a.requests("/TaxRule") != 0 || string(d.Settings) != `{"unreadable":{}}` {
			t.Fatalf("asked for accounts or tax rules, or recorded %s", d.Settings)
		}
		if fks := findTable(t, d, "voucher_positions").ForeignKeys; slices.Contains(fks, foreignKey("account_datev_id", "accounts", "account_datev_id")) {
			t.Fatalf("voucher_positions = %v", fks)
		}
		if fks := findTable(t, d, "vouchers").ForeignKeys; slices.Contains(fks, foreignKey("tax_rule_id", "tax_rules", "id")) {
			t.Fatalf("vouchers = %v", fks)
		}
		// A sync of those settings, or of a choice of tax rules alone, asks the version only.
		before := len(a.calls)
		for _, settings := range []string{string(d.Settings), `{"tables":["tax_rules"]}`} {
			synced, err := k.Discover(ctx, Source{Secret: sevdeskTestToken, ForSync: true, Settings: json.RawMessage(settings)})
			if err != nil || !slices.Equal(unavailableNames(synced), []string{"accounts", "tax_rules"}) {
				t.Fatalf("a sync of %s: %+v, %v", settings, synced.Unavailable, err)
			}
		}
		// The first asks one row of each late list but tax rules, the second none.
		sevdeskLateAsks(t, a.calls[before:], 2, true)
		if a.requests("/TaxRule") != 0 {
			t.Fatalf("a sync asked %v", a.calls[before:])
		}
	})
	t.Run("a wrong token, no API access or an outage fails", func(t *testing.T) {
		a := newSevdeskAccount(t)
		k := sevdeskTestKind(t, a.serve())
		_, err := k.Discover(ctx, Source{Secret: strings.Repeat("f", 32)})
		var authErr *AuthError
		var refusedErr *RefusedError
		if !errors.As(err, &authErr) || !errors.As(err, &refusedErr) ||
			refusedErr.Message != "sevdesk rejected the API token; copy the current one from Erweiterungen › API" {
			t.Fatalf("wrong token: %v", err)
		}
		a.status["/Tools/bookkeepingSystemVersion"] = http.StatusForbidden
		if _, err := k.Discover(ctx, Source{Secret: sevdeskTestToken}); !errors.As(err, &refusedErr) ||
			refusedErr.Message != "sevdesk refused API access; the API needs the Buchhaltung Pro tariff or higher" {
			t.Fatalf("no API access: %v", err)
		}
		a.status["/Tools/bookkeepingSystemVersion"] = http.StatusNotFound
		if _, err := k.Discover(ctx, Source{Secret: sevdeskTestToken}); !errors.As(err, &refusedErr) ||
			refusedErr.Message != "sevdesk answered HTTP 404 for /Tools/bookkeepingSystemVersion; try again" {
			t.Fatalf("not found: %v", err)
		}
		if _, err := k.Discover(ctx, Source{Secret: sevdeskTestToken, Settings: json.RawMessage(`{"tables":1}`)}); err == nil {
			t.Fatal("read settings it doesn't know")
		}
	})
	t.Run("a late list that gives no answer is unavailable for now, and recorded nowhere", func(t *testing.T) {
		balance := "/CheckAccount/1/getBalanceAtDate"
		for name, tc := range map[string]struct {
			path   string
			status int
			before func(a *sevdeskAccount)
			table  string
			reason string
		}{
			"a balance answering 500":  {path: balance, status: 500, table: "check_account_balances", reason: "sevdesk failed to answer; Helix will retry"},
			"a balance answering 404":  {path: balance, status: 404, table: "check_account_balances", reason: "sevdesk answered HTTP 404 for a check account's balance; try again"},
			"a balance answering null": {path: balance, table: "check_account_balances", reason: "its source gave no answer Helix could read; Helix will read it again"},
			"documents answering 500":  {path: "/Document", status: 500, table: "documents", reason: "sevdesk failed to answer; Helix will retry"},
			"rules answering 404":      {path: "/PrivateTransactionRule", status: 404, table: "private_transaction_rules", reason: "sevdesk answered HTTP 404 for /PrivateTransactionRule; try again"},
		} {
			for _, sync := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, sync %v", name, sync), func(t *testing.T) {
					a := newSevdeskAccount(t)
					sevdeskEveryList(a)
					if a.status[tc.path] = tc.status; tc.status == 0 {
						a.nullBalance = true
					}
					src := Source{Secret: sevdeskTestToken}
					if sync {
						src.ForSync, src.Settings = true, json.RawMessage(`{"unreadable":{"parts":"may not read parts"}}`)
					}
					d, err := sevdeskTestKind(t, a.serve()).Discover(ctx, src)
					if err != nil {
						t.Fatal(err)
					}
					want := []Unavailable{{tc.table, tc.reason}}
					if sync {
						want = append(want, Unavailable{"parts", "may not read parts"})
					}
					if !slices.Equal(d.Unavailable, want) || !slices.Equal(d.Passing, []string{tc.table}) {
						t.Fatalf("unavailable = %v, passing %v", d.Unavailable, d.Passing)
					}
					var settings SevdeskSettings
					if err := json.Unmarshal(d.Settings, &settings); err != nil || len(settings.Unreadable) != len(want)-1 {
						t.Fatalf("settings = %s, %v", d.Settings, err)
					}
					if n := a.requests(tc.path); tc.status == 500 && n != 1+sevdeskServerRetries {
						t.Fatalf("asked %s %d times", tc.path, n)
					}
				})
			}
		}
	})
	t.Run("an outage asks each late list after the first once, and a rate limit or a rejected token fails", func(t *testing.T) {
		a := newSevdeskAccount(t)
		sevdeskEveryList(a)
		for _, t := range sevdeskTables {
			if t.late && t.read != sevdeskBalances {
				a.status[t.path] = http.StatusBadGateway
			}
		}
		k := sevdeskTestKind(t, a.serve())
		src := Source{Secret: sevdeskTestToken, ForSync: true, Settings: json.RawMessage(`{"unreadable":{"parts":"may not read parts"}}`)}
		d, err := k.Discover(ctx, src)
		if err != nil || len(d.Passing) != len(a.status) {
			t.Fatalf("passing %v, %v", d.Passing, err)
		}
		asked := 0
		for path := range a.status {
			asked += a.requests(path)
		}
		if asked != len(a.status)+sevdeskServerRetries {
			t.Fatalf("%d requests that failed, of %d lists", asked, len(a.status))
		}
		for _, status := range []int{http.StatusUnauthorized, http.StatusTooManyRequests} {
			a = newSevdeskAccount(t)
			sevdeskEveryList(a)
			a.status["/Document"] = status
			if _, err := sevdeskTestKind(t, a.serve()).Discover(ctx, src); err == nil {
				t.Fatalf("HTTP %d passed", status)
			}
		}
	})
	t.Run("an official list answering an error fails the test", func(t *testing.T) {
		a := newSevdeskAccount(t)
		sevdeskEveryList(a)
		a.status["/Invoice"] = http.StatusNotFound
		_, err := sevdeskTestKind(t, a.serve()).Discover(ctx, Source{Secret: sevdeskTestToken})
		var refusedErr *RefusedError
		if !errors.As(err, &refusedErr) || refusedErr.Message != "sevdesk answered HTTP 404 for /Invoice; try again" {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestSevdeskRow(t *testing.T) {
	row := sevdeskRow(map[string]any{
		"id": "9", "objectName": "Invoice", "sevClient": sevdeskRef("77", "SevClient"),
		"create": "2024-04-08T10:11:12+02:00", "update": "2024-04-09T08:00:00+02:00",
		"invoiceDate": "2024-04-08T00:00:00+02:00", "deliveryDateUntil": "2024-04-30T00:00:00+02:00",
		"payDate": "2024-04-10T00:00:00+02:00", "creditNoteDate": "2024-04-08T13:45:00+02:00",
		"valueDate": "2024-04-01T01:00:00+02:00", "sendDate": "2024-04-11T00:00:00+02:00",
		"reminderDeadline": "2024-04-20T09:30:00+02:00", "sumGross": "119.00", "sumNetAccounting": "-100.5", "paidAmount": "0",
		"quantity": "1.5", "taxRate": "19", "customerNumber": "00123", "sumNote": "n/a", "contact": sevdeskRef("5", "Contact"),
		"origin": sevdeskRef("3", "Order"), "taxRule": sevdeskRef("1", "TaxRule"), "addressCountry": map[string]any{"code": "DE"},
		"enshrined": nil, "showNet": true, "paymtPurpose": "RE-1000",
	})
	want := map[string]any{
		"id": "9", "created_at": "2024-04-08T10:11:12+02:00", "updated_at": "2024-04-09T08:00:00+02:00",
		"invoice_date": "2024-04-08", "delivery_date_until": "2024-04-30", "pay_date": "2024-04-10",
		// A day keeps its day whatever its time; any other time stays as sent.
		"credit_note_date": "2024-04-08", "value_date": "2024-04-01", "send_date": "2024-04-11T00:00:00+02:00",
		"reminder_deadline": "2024-04-20T09:30:00+02:00", "sum_gross": json.Number("119.00"), "sum_net_accounting": json.Number("-100.5"), "paid_amount": json.Number("0"),
		"quantity": json.Number("1.5"), "tax_rate": json.Number("19"), "customer_number": "00123", "sum_note": "n/a",
		"contact_id": "5", "origin_id": "3", "origin_type": "Order", "tax_rule_id": "1",
		"address_country": map[string]any{"code": "DE"}, "enshrined": nil, "show_net": true, "paymt_purpose": "RE-1000",
	}
	if fmt.Sprint(row) != fmt.Sprint(want) {
		t.Fatalf("row =\n%v\nwant\n%v", row, want)
	}
}

func TestSevdeskSync(t *testing.T) {
	// invoices holds n invoices, one every 30 days from 2023.
	invoices := func(a *sevdeskAccount, n int) {
		for i := 1; i <= n; i++ {
			at := int64(1_672_531_200 + i*30*86_400)
			a.put("/Invoice", sevdeskDoc("Invoice", 100+i, at, at, map[string]any{"contact": sevdeskRef("5", "Contact"),
				"invoiceDate": "2024-04-08T00:00:00+02:00", "sumGross": "119.00"}))
		}
	}
	for _, inclusive := range []bool{false, true} {
		t.Run(fmt.Sprintf("reads invoices by windows of creation time, filters inclusive %v", inclusive), func(t *testing.T) {
			sevdeskSmallPages(t, 10)
			a := newSevdeskAccount(t)
			a.inclusive = inclusive
			invoices(a, 37)
			k := sevdeskTestKind(t, a.serve())
			rows, err := sevdeskSyncTable(t, k, "invoices")
			if err != nil {
				t.Fatal(err)
			}
			if ids := sevdeskIDs(rows); len(ids) != 37 || len(slices.Compact(ids)) != 37 {
				t.Fatalf("read %d rows: %v", len(rows), ids)
			}
			if rows[0]["contact_id"] != "5" || rows[0]["invoice_date"] != "2024-04-08" || rows[0]["sum_gross"] != 119.0 {
				t.Fatalf("row = %v", rows[0])
			}
			for _, call := range a.calls {
				q, _ := url.ParseQuery(strings.SplitN(call, "?", 2)[1])
				if strings.HasPrefix(call, "/Invoice?") && (q.Get("showAll") != "true" || q.Get("offset") != "0") {
					t.Fatalf("asked %s: a windowed read never pages by offset", call)
				}
			}
		})
	}
	t.Run("pages one second that holds more than a page", func(t *testing.T) {
		sevdeskSmallPages(t, 10)
		a := newSevdeskAccount(t)
		for i := 1; i <= 23; i++ {
			a.put("/Voucher", sevdeskDoc("Voucher", i, 1_700_000_000, 1_700_000_000, nil))
		}
		a.put("/Voucher", sevdeskDoc("Voucher", 99, 1_700_000_500, 1_700_000_500, nil))
		rows, err := sevdeskSyncTable(t, sevdeskTestKind(t, a.serve()), "vouchers")
		if err != nil || len(rows) != 24 {
			t.Fatalf("read %d rows: %v", len(rows), err)
		}
	})
	t.Run("a list with rows before sevdesk existed, or ignoring the filter, fails before reading", func(t *testing.T) {
		for name, edit := range map[string]func(*sevdeskAccount){
			"before": func(a *sevdeskAccount) { a.put("/Order", sevdeskDoc("Order", 1, 1_000_000_000, 1_000_000_000, nil)) },
			"ignored": func(a *sevdeskAccount) {
				a.ignoresCreate = true
				a.put("/Order", sevdeskDoc("Order", 1, 1_700_000_000, 1_700_000_000, nil))
			},
		} {
			a := newSevdeskAccount(t)
			edit(a)
			rows, err := sevdeskSyncTable(t, sevdeskTestKind(t, a.serve()), "orders")
			var refusedErr *RefusedError
			if !errors.As(err, &refusedErr) || len(rows) != 0 ||
				refusedErr.Message != "sevdesk listed orders created before sevdesk existed; Helix can't read orders by creation time" {
				t.Fatalf("%s: %d rows, %v", name, len(rows), err)
			}
		}
	})
	t.Run("a window whose page holds fewer rows than its count fails", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("createAfter") != "" {
				_, _ = w.Write([]byte(`{"objects":[{"id":"1","create":"2024-01-01T00:00:00+01:00"}],"total":"2"}`))
				return
			}
			_, _ = w.Write([]byte(`{"objects":[],"total":"0"}`))
		}))
		t.Cleanup(server.Close)
		_, err := sevdeskSyncTable(t, sevdeskTestKind(t, server.URL), "invoices")
		var refusedErr *RefusedError
		if !errors.As(err, &refusedErr) || refusedErr.Message != "sevdesk returned invoices incompletely (1 of 2); Helix will read it again" {
			t.Fatalf("err = %v", err)
		}
	})
	// positions is a list of 25 positions, ids 1 to 25, which sevdesk lists newest first.
	positions := func(t *testing.T) *sevdeskAccount {
		a := newSevdeskAccount(t)
		for i := 1; i <= 25; i++ {
			a.put("/InvoicePos", sevdeskDoc("InvoicePos", i, 1_700_000_000, 1_700_000_000,
				map[string]any{"invoice": sevdeskRef("101", "Invoice"), "priceNet": "10.00"}))
		}
		return a
	}
	t.Run("pages a whole list, reading it again when a row added mid-read hid one", func(t *testing.T) {
		sevdeskSmallPages(t, 10)
		a := positions(t)
		added := false
		a.before = func(path string, q url.Values) {
			// Once the first page is read, a new position comes first: every
			// later row moves down one, and the second page repeats the first's last.
			if q.Get("offset") == "10" && !added {
				added = true
				a.lists[path] = append(a.lists[path], sevdeskDoc("InvoicePos", 26, 1_700_000_100, 1_700_000_100, nil))
			}
		}
		rows, err := sevdeskSyncTable(t, sevdeskTestKind(t, a.serve()), "invoice_positions")
		if err != nil {
			t.Fatal(err)
		}
		if ids := sevdeskIDs(rows); len(ids) != 26 || len(slices.Compact(ids)) != 26 {
			t.Fatalf("rows = %v", ids)
		}
		if rows[0]["invoice_id"] != "101" || rows[0]["price_net"] != 10.0 {
			t.Fatalf("row = %v", rows[0])
		}
		// One read at 10 a page, then one at 9.
		if got := a.requests("/InvoicePos"); got != 3+3 {
			t.Fatalf("asked the list %d times", got)
		}
	})
	// The limit the kind's comment names: a row deleted before the page a
	// live row was on moves that row onto a page already read, and the
	// count, down one too, can't tell. The next read finds it.
	t.Run("a delete mid-read can hide a live row from that read", func(t *testing.T) {
		sevdeskSmallPages(t, 10)
		a := positions(t)
		a.before = func(path string, q url.Values) {
			if q.Get("offset") == "10" {
				a.lists[path] = slices.DeleteFunc(a.lists[path], func(row map[string]any) bool { return row["id"] == "25" })
			}
		}
		rows, err := sevdeskSyncTable(t, sevdeskTestKind(t, a.serve()), "invoice_positions")
		if ids := sevdeskIDs(rows); err != nil || len(ids) != 24 || slices.Contains(ids, "15") {
			t.Fatalf("rows = %v, %v", ids, err)
		}
	})
	t.Run("a list whose count its pages never reach fails", func(t *testing.T) {
		sevdeskSmallPages(t, 10)
		// sevdesk counts 13 tags but lists 12.
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			var objects []string
			for i := offset; i < min(offset+limit, 12); i++ {
				objects = append(objects, fmt.Sprintf(`{"id":"%d"}`, i+1))
			}
			_, _ = fmt.Fprintf(w, `{"objects":[%s],"total":"13"}`, strings.Join(objects, ","))
		}))
		t.Cleanup(server.Close)
		rows, err := sevdeskSyncTable(t, sevdeskTestKind(t, server.URL), "tags")
		var refusedErr *RefusedError
		if !errors.As(err, &refusedErr) || refusedErr.Message != "sevdesk returned tags incompletely (12 of 13); Helix will read it again" {
			t.Fatalf("err = %v", err)
		}
		if len(rows) != 12 {
			t.Fatalf("wrote %d rows", len(rows))
		}
	})
	t.Run("an official list without a count fails; an unpublished one is read to its last page", func(t *testing.T) {
		sevdeskSmallPages(t, 10)
		a := newSevdeskAccount(t)
		for i := 1; i <= 15; i++ {
			a.put("/AccountingType", sevdeskDoc("AccountingType", i, 1_700_000_000, 1_700_000_000,
				map[string]any{"skr03": "3400", "skr04": "5400", "parent": sevdeskRef("1", "AccountingType")}))
			a.put("/Part", sevdeskDoc("Part", i, 1_700_000_000, 1_700_000_000, nil))
		}
		a.uncounted["/AccountingType"], a.uncounted["/Part"] = true, true
		a.lists["/VoucherPos"] = nil
		k := sevdeskTestKind(t, a.serve())
		rows, err := sevdeskSyncTable(t, k, "accounting_types")
		if err != nil || len(rows) != 15 || rows[0]["parent_id"] != "1" || rows[0]["skr03"] != "3400" {
			t.Fatalf("accounting_types: %v, %v", rows, err)
		}
		if _, err := sevdeskSyncTable(t, k, "parts"); err == nil || !strings.Contains(err.Error(), "no count") {
			t.Fatalf("parts: %v", err)
		}
	})
	t.Run("reads accounts in one answer", func(t *testing.T) {
		a := newSevdeskAccount(t)
		sevdeskEveryList(a)
		rows, err := sevdeskSyncTable(t, sevdeskTestKind(t, a.serve()), "accounts")
		if err != nil || len(rows) != 1 || rows[0]["account_datev_id"] != 3400.0 || rows[0]["account_number"] != "3400" {
			t.Fatalf("accounts = %v, %v", rows, err)
		}
	})
	t.Run("rate limits wait, server errors retry twice, and neither names the token", func(t *testing.T) {
		a := newSevdeskAccount(t)
		sevdeskEveryList(a)
		a.limited = 3
		k := sevdeskTestKind(t, a.serve())
		if rows, err := sevdeskSyncTable(t, k, "tags"); err != nil || len(rows) != 1 {
			t.Fatalf("after a rate limit: %v, %v", rows, err)
		}
		a.limited = maxRetries + 1
		_, err := sevdeskSyncTable(t, k, "tags")
		var refusedErr *RefusedError
		var limit *RateLimitError
		if !errors.As(err, &refusedErr) || !errors.As(err, &limit) ||
			refusedErr.Message != "sevdesk is limiting requests; Helix will try again when it allows more" {
			t.Fatalf("a lasting rate limit: %v", err)
		}
		a.limited = 0
		a.failing = 2
		if _, err := sevdeskSyncTable(t, k, "tags"); err != nil {
			t.Fatalf("after two server errors: %v", err)
		}
		before := len(a.calls)
		a.failing = 3
		_, err = sevdeskSyncTable(t, k, "tags")
		if !errors.As(err, &refusedErr) || refusedErr.Message != "sevdesk failed to answer; Helix will retry" || len(a.calls)-before != 3 {
			t.Fatalf("three server errors: %v after %d requests", err, len(a.calls)-before)
		}
		if strings.Contains(err.Error(), sevdeskTestToken) {
			t.Fatal("the error names the token")
		}
	})
	t.Run("a list that becomes unreadable fails its sync saying why", func(t *testing.T) {
		a := newSevdeskAccount(t)
		sevdeskEveryList(a)
		a.status["/CheckAccountTransactionLog"] = http.StatusNotFound
		a.status["/Contact"] = http.StatusForbidden
		k := sevdeskTestKind(t, a.serve())
		_, err := sevdeskSyncTable(t, k, "transaction_bookings")
		var refusedErr *RefusedError
		if !errors.As(err, &refusedErr) ||
			refusedErr.Message != "sevdesk no longer serves /CheckAccountTransactionLog, which is not part of its published API" {
			t.Fatalf("transaction_bookings: %v", err)
		}
		if _, err := sevdeskSyncTable(t, k, "contacts"); !errors.As(err, &refusedErr) ||
			refusedErr.Message != "the sevdesk user this token belongs to may not read contacts; use an administrator's API token" {
			t.Fatalf("contacts: %v", err)
		}
		a.status["/Part"] = http.StatusBadRequest
		if _, err := sevdeskSyncTable(t, k, "parts"); err == nil || errors.As(err, &refusedErr) {
			t.Fatalf("a query sevdesk refuses is ours to fix: %v", err)
		}
		if _, err := sevdeskSyncTable(t, k, "nothing"); err == nil {
			t.Fatal("read a table sevdesk has none of")
		}
	})
	t.Run("an unreachable sevdesk is refused without its address", func(t *testing.T) {
		server := httptest.NewServer(http.NotFoundHandler())
		server.Close()
		_, err := sevdeskSyncTable(t, sevdeskTestKind(t, server.URL), "tags")
		var refusedErr *RefusedError
		if !errors.As(err, &refusedErr) || refusedErr.Message != "could not reach sevdesk; try again" || strings.Contains(err.Error(), server.URL) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a malformed answer or row fails", func(t *testing.T) {
		for body, want := range map[string]string{
			`{"total":"0"}`:                          "has no objects",
			`{"objects":[1],"total":"1"}`:            "not an object",
			`{"objects":[{"id":"x"}],"total":"1"}`:   "is not an id",
			`{"objects":[],"total":"many"}`:          "not a count",
			`not json`:                               "decode sevdesk",
			`{"objects":[{"name":"a"}],"total":"1"}`: "is not an id",
		} {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(body))
			}))
			k := sevdeskTestKind(t, server.URL)
			_, err := sevdeskSyncTable(t, k, "tags")
			server.Close()
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("%s: %v", body, err)
			}
		}
	})
}

// A table of no known read mode is refused, never read as some other mode.
func TestSevdeskReadUnknown(t *testing.T) {
	r := (&sevdeskClient{}).reader(sevdeskTable{name: "ghosts", read: sevdeskRead(9)}, nil)
	if err := r.all(context.Background()); err == nil || !strings.Contains(err.Error(), "no way to read it") {
		t.Fatalf("all = %v", err)
	}
}

// sevdeskTaxRule is a tax rule as sevdesk lists it: its own list, the same
// for every account of a country, so a rule names no client and has no
// creation or update time.
func sevdeskTaxRule(id, code, name string) map[string]any {
	return map[string]any{"id": id, "objectName": "TaxRule", "additionalInformation": nil, "name": name, "description": name,
		"code": code, "countryClient": sevdeskRef("1", "StaticCountry"), "countryContactType": "DE"}
}

// TestSevdeskTaxRules reads sevdesk's tax rules: every rule by its id,
// whether or not a document names it, which a voucher (and so each of its
// positions) reaches by its tax_rule_id; a renamed rule keeps its id.
func TestSevdeskTaxRules(t *testing.T) {
	ctx := context.Background()
	books := func(t *testing.T) *sevdeskAccount {
		a := newSevdeskAccount(t)
		a.put("/TaxRule", sevdeskTaxRule("1", "USTPFL_UMS_EINN", "Umsatzsteuerpflichtige Umsätze"),
			sevdeskTaxRule("9", "VORST_ABZUGSF_AUFW", "Vorsteuerabziehbare Aufwendungen"))
		a.put("/Voucher", sevdeskDoc("Voucher", 1, 1_700_000_000, 1_700_000_000, map[string]any{"taxRule": sevdeskRef("1", "TaxRule"), "taxType": nil}))
		a.put("/VoucherPos", sevdeskDoc("VoucherPos", 11, 1_700_000_000, 1_700_000_000,
			map[string]any{"voucher": sevdeskRef("1", "Voucher"), "taxRate": "19", "sumNet": "100"}))
		return a
	}
	byID := func(rows []map[string]any) map[string]map[string]any {
		out := map[string]map[string]any{}
		for _, row := range rows {
			out[fmt.Sprint(row["id"])] = row
		}
		return out
	}

	t.Run("a position resolves to its voucher's rule, and every rule is read", func(t *testing.T) {
		a := books(t)
		k := sevdeskTestKind(t, a.serve())
		rules, err := sevdeskSyncTable(t, k, "tax_rules")
		if err != nil {
			t.Fatal(err)
		}
		if got := sevdeskIDs(rules); !slices.Equal(got, []string{"1", "9"}) {
			t.Fatalf("tax rules = %v", got)
		}
		first := byID(rules)["1"]
		want := map[string]any{"id": "1", "name": "Umsatzsteuerpflichtige Umsätze", "description": "Umsatzsteuerpflichtige Umsätze",
			"code": "USTPFL_UMS_EINN", "country_client_id": "1", "country_contact_type": "DE", "additional_information": nil}
		if fmt.Sprint(first) != fmt.Sprint(want) {
			t.Fatalf("rule 1 = %v", first)
		}
		vouchers, err := sevdeskSyncTable(t, k, "vouchers")
		if err != nil || len(vouchers) != 1 || vouchers[0]["tax_rule_id"] != "1" {
			t.Fatalf("vouchers = %v, %v", vouchers, err)
		}
		positions, err := sevdeskSyncTable(t, k, "voucher_positions")
		if err != nil || len(positions) != 1 || positions[0]["voucher_id"] != "1" {
			t.Fatalf("voucher_positions = %v, %v", positions, err)
		}
		// The position's rule, by its voucher, is the first, never by name.
		if rule := byID(rules)[fmt.Sprint(byID(vouchers)[fmt.Sprint(positions[0]["voucher_id"])]["tax_rule_id"])]; rule["code"] != "USTPFL_UMS_EINN" {
			t.Fatalf("position 11 resolves to %v", rule)
		}

		// A renamed rule is the same row: one per id, the new name.
		a.mu.Lock()
		a.lists["/TaxRule"][0]["name"] = "Steuerpflichtige Umsätze"
		a.mu.Unlock()
		if rules, err = sevdeskSyncTable(t, k, "tax_rules"); err != nil || !slices.Equal(sevdeskIDs(rules), []string{"1", "9"}) ||
			byID(rules)["1"]["name"] != "Steuerpflichtige Umsätze" {
			t.Fatalf("after a rename: %v, %v", rules, err)
		}
	})
	t.Run("rules are paged by their count", func(t *testing.T) {
		sevdeskSmallPages(t, 2)
		a := newSevdeskAccount(t)
		for i := 1; i <= 5; i++ {
			a.put("/TaxRule", sevdeskTaxRule(strconv.Itoa(i), "R"+strconv.Itoa(i), "Rule "+strconv.Itoa(i)))
		}
		rows, err := sevdeskSyncTable(t, sevdeskTestKind(t, a.serve()), "tax_rules")
		if err != nil || !slices.Equal(sevdeskIDs(rows), []string{"1", "2", "3", "4", "5"}) {
			t.Fatalf("tax rules = %v, %v", sevdeskIDs(rows), err)
		}
		if a.requests("/TaxRule") != 3 {
			t.Fatalf("asked /TaxRule %d times", a.requests("/TaxRule"))
		}
	})
	t.Run("an empty list, or one short of its count, fails", func(t *testing.T) {
		a := newSevdeskAccount(t)
		a.put("/TaxRule")
		k := sevdeskTestKind(t, a.serve())
		// sevdesk always has rules: none read means the read went wrong, and
		// publishing it would empty the table.
		var refusedErr *RefusedError
		if _, err := sevdeskSyncTable(t, k, "tax_rules"); !errors.As(err, &refusedErr) ||
			refusedErr.Message != "sevdesk listed no tax rules; Helix will read them again" {
			t.Fatalf("an empty list: %v", err)
		}
		// A page that holds fewer rules than sevdesk counts, at every page size.
		// (A rule listed twice, which sevdesk counts but no read can tell apart.)
		sevdeskSmallPages(t, 10)
		for i := 1; i <= 12; i++ {
			a.put("/TaxRule", sevdeskTaxRule(strconv.Itoa(i), "R", "R"))
		}
		a.put("/TaxRule", sevdeskTaxRule("1", "R", "R"))
		if _, err := sevdeskSyncTable(t, k, "tax_rules"); !errors.As(err, &refusedErr) || !strings.Contains(refusedErr.Message, "incompletely") {
			t.Fatalf("a short read: %v", err)
		}
	})
	t.Run("a test says when the token can't read them or sevdesk dropped the list", func(t *testing.T) {
		for status, reason := range map[int]string{
			http.StatusNotFound:   "sevdesk no longer serves /TaxRule, which is not part of its published API",
			http.StatusBadRequest: "sevdesk no longer serves /TaxRule, which is not part of its published API",
			http.StatusForbidden:  "the sevdesk user this token belongs to may not read tax rules; use an administrator's API token",
		} {
			a := books(t)
			a.status["/TaxRule"] = status
			k := sevdeskTestKind(t, a.serve())
			d, err := k.Discover(ctx, Source{Secret: sevdeskTestToken, Settings: json.RawMessage(`{"tables":["vouchers","voucher_positions","tax_rules"]}`)})
			if err != nil || !slices.Equal(d.Unavailable, []Unavailable{{"tax_rules", reason}}) {
				t.Fatalf("HTTP %d: %v, %v", status, d.Unavailable, err)
			}
			// The voucher keeps its rule's id, with no key to a table it can't read.
			if fks := findTable(t, d, "vouchers").ForeignKeys; slices.Contains(fks, foreignKey("tax_rule_id", "tax_rules", "id")) {
				t.Fatalf("vouchers = %v", fks)
			}
			var refusedErr *RefusedError
			if _, err := sevdeskSyncTable(t, k, "tax_rules"); !errors.As(err, &refusedErr) || refusedErr.Message != reason {
				t.Fatalf("a sync of HTTP %d: %v", status, err)
			}
		}
	})
	t.Run("a choice of tax rules alone asks no list for the account", func(t *testing.T) {
		a := newSevdeskAccount(t)
		a.put("/TaxRule", sevdeskTaxRule("1", "A", "A"))
		k := sevdeskTestKind(t, a.serve())
		src := Source{Secret: sevdeskTestToken, Settings: json.RawMessage(`{"tables":["tax_rules"]}`)}
		d, err := k.Discover(ctx, src)
		if err != nil || len(d.Unavailable) != 0 || len(findTable(t, d, "tax_rules").Preview) != 1 {
			t.Fatalf("discovery = %+v, %v", d, err)
		}
		if k.Capture(src, "tax_rules") != CaptureFull {
			t.Fatal("tax rules have no change filter; they are read in full")
		}
		if _, err := k.Start(ctx, src, []Table{{Name: "tax_rules"}}); err != nil {
			t.Fatal(err)
		}
		for _, call := range a.calls {
			if !strings.HasPrefix(call, "/Tools/bookkeepingSystemVersion") && !strings.HasPrefix(call, "/TaxRule?") {
				t.Fatalf("asked %s", call)
			}
		}
	})
	t.Run("a test that finds no rules says so, and its settings keep syncs off them", func(t *testing.T) {
		a := books(t)
		a.lists["/TaxRule"] = nil
		k := sevdeskTestKind(t, a.serve())
		d, err := k.Discover(ctx, Source{Secret: sevdeskTestToken, Settings: json.RawMessage(`{"tables":["vouchers","tax_rules"]}`)})
		if err != nil || !slices.Equal(d.Unavailable, []Unavailable{{"tax_rules", "sevdesk lists no tax rules for this account"}}) ||
			string(d.Settings) != `{"tables":["vouchers","tax_rules"],"unreadable":{"tax_rules":"sevdesk lists no tax rules for this account"}}` {
			t.Fatalf("discovery = %+v, %s, %v", d.Unavailable, d.Settings, err)
		}
		before := a.requests("/TaxRule")
		if synced, err := k.Discover(ctx, Source{Secret: sevdeskTestToken, ForSync: true, Settings: d.Settings}); err != nil ||
			!slices.Equal(unavailableNames(synced), []string{"tax_rules"}) || a.requests("/TaxRule") != before {
			t.Fatalf("a sync: %+v, %v, asked /TaxRule %d more", synced.Unavailable, err, a.requests("/TaxRule")-before)
		}
	})
	// Settings a test recorded before tax rules existed say nothing of them:
	// a sync asks for one rule, so a list sevdesk refuses, or holds none of,
	// is unavailable for that sync rather than failing it.
	t.Run("a sync of settings recorded before tax rules asks one rule", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			status int
			empty  bool
			reason string
		}{
			{"readable", 0, false, ""},
			{"dropped", http.StatusNotFound, false, "sevdesk no longer serves /TaxRule, which is not part of its published API"},
			{"refused", http.StatusBadRequest, false, "sevdesk no longer serves /TaxRule, which is not part of its published API"},
			{"forbidden", http.StatusForbidden, false, "the sevdesk user this token belongs to may not read tax rules; use an administrator's API token"},
			{"empty", 0, true, "sevdesk lists no tax rules for this account"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				a := books(t)
				sevdeskEveryList(a)
				a.status["/TaxRule"] = tc.status
				if tc.empty {
					a.lists["/TaxRule"] = nil
				}
				k := sevdeskTestKind(t, a.serve())
				old := `{"unreadable":{"transaction_bookings":"sevdesk no longer serves /CheckAccountTransactionLog, which is not part of its published API"}}`
				d, err := k.Discover(ctx, Source{Secret: sevdeskTestToken, ForSync: true, Settings: json.RawMessage(old)})
				if err != nil {
					t.Fatal(err)
				}
				sevdeskLateAsks(t, a.calls, 1, false)
				want := []Unavailable{{"transaction_bookings", "sevdesk no longer serves /CheckAccountTransactionLog, which is not part of its published API"}}
				if tc.reason != "" {
					want = append(want, Unavailable{"tax_rules", tc.reason})
				}
				if !slices.Equal(d.Unavailable, want) || findTable(t, d, "vouchers").Preview != nil {
					t.Fatalf("unavailable = %v", d.Unavailable)
				}
				// The sync goes on with what it found; the next test records it.
				var settings SevdeskSettings
				if err := json.Unmarshal(d.Settings, &settings); err != nil || len(settings.Unreadable) != len(want) ||
					settings.Unreadable["tax_rules"] != tc.reason {
					t.Fatalf("settings = %s, %v", d.Settings, err)
				}
				if fks := findTable(t, d, "vouchers").ForeignKeys; slices.Contains(fks, foreignKey("tax_rule_id", "tax_rules", "id")) != (tc.reason == "") {
					t.Fatalf("vouchers = %v", fks)
				}
			})
		}
	})
}

// sevdeskAtNow fixes the time a read of balances takes as now.
func sevdeskAtNow(t *testing.T, now time.Time) {
	t.Helper()
	was := sevdeskNow
	sevdeskNow = func() time.Time { return now }
	t.Cleanup(func() { sevdeskNow = was })
}

func TestSevdeskBalances(t *testing.T) {
	ctx := context.Background()
	// Two check accounts (EUR, USD), three transactions on two days, and one
	// account with none; the day after New Year's Eve in UTC is still the
	// year's last day in Berlin, so its month is December.
	accounts := func(t *testing.T) *sevdeskAccount {
		a := newSevdeskAccount(t)
		a.put("/CheckAccount",
			sevdeskDoc("CheckAccount", 1, 1_700_000_000, 1_700_000_000, map[string]any{"currency": "EUR", "balance": "0"}),
			sevdeskDoc("CheckAccount", 2, 1_700_000_000, 1_700_000_000, map[string]any{"currency": "USD", "balance": nil}),
			sevdeskDoc("CheckAccount", 3, 1_700_000_000, 1_700_000_000, map[string]any{"currency": "EUR"}))
		tx := func(id int, account, day, amount string) map[string]any {
			return sevdeskDoc("CheckAccountTransaction", id, 1_700_000_000, 1_700_000_000, map[string]any{
				"checkAccount": sevdeskRef(account, "CheckAccount"), "valueDate": day + "T00:00:00+01:00", "amount": amount})
		}
		a.put("/CheckAccountTransaction",
			tx(1, "1", "2026-10-30", "100.10"), tx(2, "1", "2026-12-02", "-40.05"), tx(3, "2", "2026-12-02", "7"))
		return a
	}
	sevdeskAtNow(t, time.Date(2026, 12, 31, 23, 30, 0, 0, time.UTC).Add(-time.Hour))

	t.Run("each account's balance at each month's end from its first transaction's", func(t *testing.T) {
		a := accounts(t)
		k := sevdeskTestKind(t, a.serve())
		rows, err := sevdeskSyncTable(t, k, "check_account_balances")
		if err != nil {
			t.Fatal(err)
		}
		got := make([]string, 0, len(rows))
		for _, row := range rows {
			got = append(got, fmt.Sprintf("%v %v %v %v", row["check_account_id"], row["day"], row["balance"], row["currency"]))
		}
		want := []string{
			"1 2026-10-31 100.1 EUR", "1 2026-11-30 100.1 EUR", "1 2026-12-31 60.05 EUR",
			"2 2026-12-31 7 USD",
			"3 2026-12-31 0 EUR",
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("balances = %v", got)
		}
		// November had no transaction: it ends as October did, unasked.
		if n := a.requests("/CheckAccount/1/getBalanceAtDate"); n != 2 {
			t.Fatalf("%d balances asked of account 1", n)
		}
	})

	t.Run("a slip in a year, a day that is none and one to come cost nothing and lose no month", func(t *testing.T) {
		a := accounts(t)
		for i, day := range []string{"0024-05-01", "0000-00-00", "1970-01-01", "2204-02-01", "2026-02-30"} {
			a.put("/CheckAccountTransaction", sevdeskDoc("CheckAccountTransaction", 10+i, 1_700_000_000, 1_700_000_000, map[string]any{
				"checkAccount": sevdeskRef("1", "CheckAccount"), "valueDate": day, "amount": "1"}))
		}
		k := sevdeskTestKind(t, a.serve())
		rows, err := sevdeskSyncTable(t, k, "check_account_balances")
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, row := range rows {
			if row["check_account_id"] == "1" {
				got[fmt.Sprint(row["day"])] = fmt.Sprint(row["balance"])
			}
		}
		// The amounts sevdesk counts by then are in its balances.
		if want := map[string]string{"2026-10-31": "104.1", "2026-11-30": "104.1", "2026-12-31": "64.05"}; !maps.Equal(got, want) {
			t.Fatalf("balances = %v, want %v", got, want)
		}
		if n := a.requests("/CheckAccount/1/getBalanceAtDate"); n != 2 {
			t.Fatalf("%d balances asked of account 1", n)
		}
	})

	t.Run("an account whose only day is a slip has this month's row", func(t *testing.T) {
		a := accounts(t)
		a.put("/CheckAccountTransaction", sevdeskDoc("CheckAccountTransaction", 10, 1_700_000_000, 1_700_000_000, map[string]any{
			"checkAccount": sevdeskRef("3", "CheckAccount"), "valueDate": "0024-05-01", "amount": "5"}))
		rows, err := sevdeskSyncTable(t, sevdeskTestKind(t, a.serve()), "check_account_balances")
		if err != nil {
			t.Fatal(err)
		}
		rows = slices.DeleteFunc(rows, func(row map[string]any) bool { return row["check_account_id"] != "3" })
		if len(rows) != 1 || rows[0]["day"] != "2026-12-31" || fmt.Sprint(rows[0]["balance"]) != "5" {
			t.Fatalf("balances = %v", rows)
		}
	})

	t.Run("more balances than a sync's share fail the table alone, before one is asked", func(t *testing.T) {
		a := accounts(t)
		saved := sevdeskMaxBalances
		t.Cleanup(func() { sevdeskMaxBalances = saved })
		sevdeskMaxBalances = 3
		k := sevdeskTestKind(t, a.serve())
		var limit *TableLimitError
		if _, err := sevdeskSyncTable(t, k, "check_account_balances"); !errors.As(err, &limit) || !strings.Contains(limit.Message, "takes 4 balances, and a sync asks sevdesk for at most 3") {
			t.Fatalf("err = %v", err)
		}
		if n := a.requests("/CheckAccount/1/getBalanceAtDate"); n != 0 {
			t.Fatalf("%d balances asked", n)
		}
		sevdeskMaxBalances = 4
		if rows, err := sevdeskSyncTable(t, k, "check_account_balances"); err != nil || len(rows) != 5 {
			t.Fatalf("%v, %v", rows, err)
		}
	})

	t.Run("a test previews this month's balance and keys the table by account and day", func(t *testing.T) {
		a := accounts(t)
		sevdeskEveryList(a)
		k := sevdeskTestKind(t, a.serve())
		d, err := k.Discover(ctx, Source{Secret: sevdeskTestToken, Settings: json.RawMessage(`{"tables":["check_account_balances"]}`)})
		if err != nil {
			t.Fatal(err)
		}
		balances := findTable(t, d, "check_account_balances")
		if !slices.Equal(balances.PrimaryKey, []string{"check_account_id", "day"}) || len(balances.Preview) != 1 ||
			string(balances.Preview[0]) != `{"balance":0,"check_account_id":"3","currency":"EUR","day":"2026-12-31"}` {
			t.Fatalf("check_account_balances = %+v (%s)", balances, balances.Preview)
		}
	})

	t.Run("a token that may not read check accounts can't read their balances", func(t *testing.T) {
		for _, path := range []string{"/CheckAccount", "/CheckAccount/3/getBalanceAtDate"} {
			a := accounts(t)
			sevdeskEveryList(a)
			a.status[path] = http.StatusForbidden
			k := sevdeskTestKind(t, a.serve())
			d, err := k.Discover(ctx, Source{Secret: sevdeskTestToken, Settings: json.RawMessage(`{"tables":["check_account_balances"]}`)})
			want := []Unavailable{{"check_account_balances",
				"the sevdesk user this token belongs to may not read check account balances; use an administrator's API token"}}
			if err != nil || !slices.Equal(d.Unavailable, want) {
				t.Fatalf("%s: %+v, %v", path, d.Unavailable, err)
			}
			if path == "/CheckAccount" {
				continue
			}
			var limit *TableLimitError
			if _, err := sevdeskSyncTable(t, k, "check_account_balances"); !errors.As(err, &limit) || !strings.Contains(limit.Message, "may not read check account balances") {
				t.Fatalf("a sync: %v", err)
			}
		}
	})

	t.Run("an answer that is no balance fails", func(t *testing.T) {
		a := accounts(t)
		a.status["/CheckAccount/1/getBalanceAtDate"] = http.StatusInternalServerError
		k := sevdeskTestKind(t, a.serve())
		var limit *TableLimitError
		if _, err := sevdeskSyncTable(t, k, "check_account_balances"); !errors.As(err, &limit) || !strings.Contains(limit.Message, "failed to answer") {
			t.Fatalf("a failing balance: %v", err)
		}
		a.status["/CheckAccount/1/getBalanceAtDate"] = http.StatusConflict
		if _, err := sevdeskSyncTable(t, k, "check_account_balances"); err == nil || !strings.Contains(err.Error(), "HTTP 409 for a check account's balance") {
			t.Fatalf("a refused balance: %v", err)
		}
	})
}

// brokenSink takes no row.
type brokenSink struct{ rowSink }

var errBrokenSink = errors.New("disk full")

func (brokenSink) Write(map[string]any) error { return errBrokenSink }

func TestSevdeskArchivedCheckAccounts(t *testing.T) {
	a := newSevdeskAccount(t)
	for id, status := range map[int]string{1: "100", 2: "0", 3: "100"} {
		a.put("/CheckAccount", sevdeskDoc("CheckAccount", id, 1_700_000_000, 1_700_000_000, map[string]any{"status": status}))
	}
	sevdeskSmallPages(t, 2)
	rows, err := sevdeskSyncTable(t, sevdeskTestKind(t, a.serve()), "check_accounts")
	if err != nil {
		t.Fatal(err)
	}
	if ids := sevdeskIDs(rows); !slices.Equal(ids, []string{"1", "2", "3"}) {
		t.Fatalf("check_accounts = %v, want the archived account 2 once beside 1 and 3", ids)
	}
}

func TestSevdeskReferenced(t *testing.T) {
	position := func(id int, fields map[string]any) map[string]any {
		return sevdeskDoc("VoucherPos", id, 1_700_000_000, 1_700_000_000, fields)
	}
	account := func(t *testing.T) *sevdeskAccount {
		a := newSevdeskAccount(t)
		// The list holds 10; positions name 10, 20 (outside it) and 30, which
		// sevdesk no longer has, and 1.0's accounting types 5 and 6.
		a.put("/AccountDatev", sevdeskDoc("AccountDatev", 10, 1_700_000_000, 1_700_000_000, map[string]any{"number": "6300"}))
		a.one["/AccountDatev/20"] = sevdeskDoc("AccountDatev", 20, 1_700_000_000, 1_700_000_000, map[string]any{"number": "6310"})
		a.put("/AccountingType", sevdeskDoc("AccountingType", 5, 1_700_000_000, 1_700_000_000, nil))
		a.put("/VoucherPos",
			position(1, map[string]any{"accountDatev": sevdeskRef("10", "AccountDatev"), "accountingType": sevdeskRef("5", "AccountingType")}),
			position(2, map[string]any{"accountDatev": sevdeskRef("20", "AccountDatev"), "accountingType": sevdeskRef("6", "AccountingType")}),
			position(3, map[string]any{"accountDatev": sevdeskRef("30", "AccountDatev")}),
			position(4, map[string]any{"accountDatev": sevdeskRef("20", "AccountDatev")}))
		return a
	}
	sync := func(t *testing.T, k *sevdeskKind, table, settings string) ([]map[string]any, error) {
		sink := &rowSink{}
		_, err := k.Sync(context.Background(), Source{Secret: sevdeskTestToken, Settings: json.RawMessage(settings)}, Table{Name: table}, sink)
		return sink.rows, err
	}

	t.Run("an account a position names outside the list is read on its own", func(t *testing.T) {
		a := account(t)
		k := sevdeskTestKind(t, a.serve())
		rows, err := sync(t, k, "datev_accounts", "")
		if err != nil || !slices.Equal(sevdeskIDs(rows), []string{"10", "20"}) {
			t.Fatalf("datev_accounts = %v, %v", rows, err)
		}
		if a.requests("/AccountDatev/20") != 1 || a.requests("/AccountDatev/30") != 1 || a.requests("/AccountDatev/10") != 0 {
			t.Fatalf("asked %v", a.calls)
		}
		types, err := sync(t, k, "accounting_types", "")
		if err != nil || !slices.Equal(sevdeskIDs(types), []string{"5"}) || a.requests("/AccountingType/6") != 1 {
			t.Fatalf("accounting_types = %v, %v (%v)", types, err, a.calls)
		}
	})

	t.Run("positions the settings leave out, or the token can't read, aren't asked", func(t *testing.T) {
		for _, settings := range []string{
			`{"tables":["datev_accounts"]}`,
			`{"unreadable":{"voucher_positions":"the sevdesk user this token belongs to may not read voucher positions"}}`,
		} {
			a := account(t)
			k := sevdeskTestKind(t, a.serve())
			if rows, err := sync(t, k, "datev_accounts", settings); err != nil || len(rows) != 1 || a.requests("/VoucherPos") != 0 {
				t.Fatalf("%s: %v, %v (%v)", settings, rows, err, a.calls)
			}
		}
	})

	t.Run("an account the token may not read, or a failing one, fails its table alone", func(t *testing.T) {
		a := account(t)
		a.status["/AccountDatev/20"], a.status["/AccountingType/6"] = http.StatusForbidden, http.StatusInternalServerError
		k := sevdeskTestKind(t, a.serve())
		for table, want := range map[string]string{"datev_accounts": "may not read datev accounts", "accounting_types": "sevdesk failed to answer"} {
			var limit *TableLimitError
			if _, err := sync(t, k, table, ""); !errors.As(err, &limit) || !limit.Passing || !strings.Contains(limit.Message, want) {
				t.Fatalf("%s: %v", table, err)
			}
		}
		// The list itself was synced before: its failure is the sync's.
		a.status["/AccountingType"] = http.StatusInternalServerError
		var limit *TableLimitError
		if _, err := sync(t, k, "accounting_types", ""); err == nil || errors.As(err, &limit) {
			t.Fatalf("the list: %v", err)
		}
	})

	t.Run("a late list that fails fails alone, but not a rejected token, an ended read or a writer", func(t *testing.T) {
		a := account(t)
		a.put("/Document", sevdeskDoc("Document", 1, 1_700_000_000, 1_700_000_000, nil))
		a.status["/Document"] = http.StatusConflict
		k := sevdeskTestKind(t, a.serve())
		var limit *TableLimitError
		if _, err := sync(t, k, "documents", ""); !errors.As(err, &limit) || !limit.Passing {
			t.Fatalf("a refused list: %v", err)
		}
		var auth *AuthError
		a.status["/Document"] = http.StatusUnauthorized
		if _, err := sync(t, k, "documents", ""); !errors.As(err, &auth) {
			t.Fatalf("a rejected token: %v", err)
		}
		delete(a.status, "/Document")
		ended, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := k.Sync(ended, Source{Secret: sevdeskTestToken}, Table{Name: "documents"}, &rowSink{}); !errors.Is(err, context.Canceled) || errors.As(err, &limit) {
			t.Fatalf("an ended read: %v", err)
		}
		if _, err := k.Sync(context.Background(), Source{Secret: sevdeskTestToken}, Table{Name: "documents"}, &brokenSink{}); !errors.Is(err, errBrokenSink) || errors.As(err, &limit) {
			t.Fatalf("a writer that broke: %v", err)
		}
	})
}

// TestSevdeskLookups reads documents, the account and the lookup lists:
// each row as sevdesk wrote it, references by id (and type, where it varies).
func TestSevdeskLookups(t *testing.T) {
	a := newSevdeskAccount(t)
	a.put("/Document", sevdeskDoc("Document", 9, 1_700_000_000, 1_700_000_000, map[string]any{
		"baseObject": sevdeskRef("4", "Voucher"), "object": sevdeskRef("8", "Contact"), "folder": sevdeskRef("2", "DocumentFolder"),
		"filename": "Beleg 4", "extension": "pdf", "mimeType": "application/pdf", "filesize": "100793"}))
	client := sevdeskDoc("SevClient", 77, 1_700_000_000, 1_700_000_000, map[string]any{"name": "Muster GmbH", "defaultCurrency": "EUR",
		"chartOfAccounts": "skr04", "accountingSystem": sevdeskRef("2", "AccountingSystem")})
	delete(client, "sevClient")
	a.put("/SevClient", client)
	a.put("/CommunicationWayKey", sevdeskDoc("CommunicationWayKey", 8, 1_700_000_000, 1_700_000_000, map[string]any{"name": "Rechnungsadresse"}))
	a.put("/Category", sevdeskDoc("Category", 2, 1_700_000_000, 1_700_000_000, map[string]any{"name": "Lieferant", "objectType": "Contact", "type": "S"}))
	a.put("/ContactCustomFieldSetting", sevdeskDoc("ContactCustomFieldSetting", 3, 1_700_000_000, 1_700_000_000, map[string]any{"name": "Kundennummer alt"}))
	a.put("/ContactCustomField", sevdeskDoc("ContactCustomField", 4, 1_700_000_000, 1_700_000_000, map[string]any{
		"contact": sevdeskRef("8", "Contact"), "contactCustomFieldSetting": sevdeskRef("3", "ContactCustomFieldSetting"), "value": "K-17"}))
	a.put("/PrivateTransactionRule", sevdeskDoc("PrivateTransactionRule", 5, 1_700_000_000, 1_700_000_000, map[string]any{
		"checkAccount": sevdeskRef("1", "CheckAccount"), "counterpartName": "Finanzamt"}))
	k := sevdeskTestKind(t, a.serve())
	for table, want := range map[string]map[string]any{
		"documents": {"id": "9", "base_object_id": "4", "base_object_type": "Voucher", "object_id": "8", "object_type": "Contact",
			"folder_id": "2", "filename": "Beleg 4"},
		"tenant":                        {"id": "77", "name": "Muster GmbH", "default_currency": "EUR", "chart_of_accounts": "skr04", "accounting_system_id": "2"},
		"communication_way_keys":        {"id": "8", "name": "Rechnungsadresse"},
		"categories":                    {"id": "2", "name": "Lieferant", "object_type": "Contact", "type": "S"},
		"contact_custom_field_settings": {"id": "3", "name": "Kundennummer alt"},
		"contact_custom_fields":         {"id": "4", "contact_id": "8", "contact_custom_field_setting_id": "3", "value": "K-17"},
		"private_transaction_rules":     {"id": "5", "check_account_id": "1", "counterpart_name": "Finanzamt"},
	} {
		rows, err := sevdeskSyncTable(t, k, table)
		if err != nil || len(rows) != 1 {
			t.Fatalf("%s: %v, %v", table, rows, err)
		}
		for column, value := range want {
			if rows[0][column] != value {
				t.Fatalf("%s.%s = %v, want %v (%v)", table, column, rows[0][column], value, rows[0])
			}
		}
	}
	// sevdesk's own lists are never empty: none is a read gone wrong.
	a.lists["/Category"] = nil
	if _, err := sevdeskSyncTable(t, k, "categories"); err == nil || !strings.Contains(err.Error(), "sevdesk listed no categories") {
		t.Fatalf("no categories: %v", err)
	}
	// A choice of the account's own lists alone takes the account from none of them.
	if client, err := k.client(Source{Secret: sevdeskTestToken}).account(context.Background(),
		SevdeskSettings{Tables: []string{"tenant", "categories", "communication_way_keys", "check_account_balances"}}); err != nil || client != "" {
		t.Fatalf("account = %q, %v", client, err)
	}
}
