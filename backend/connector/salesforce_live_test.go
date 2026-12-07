package connector

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// The live test reads a real Salesforce org as Foundry does, and edits it
// through Salesforce's REST API between reads. It runs only when
// FOUNDRY_LIVE_SALESFORCE holds the org as JSON (other fields are ignored):
//
//	{"my_domain": "https://<name>.my.salesforce.com",
//	 "consumer_key": "...", "consumer_secret": "...",
//	 "writer_consumer_key": "...", "writer_consumer_secret": "..."}
//
// consumer_* is the External Client App the site's guide makes: client
// credentials, scope api, its Run As user an integration user (Salesforce
// Integration licence, Minimum Access - API Only Integrations profile, the
// Salesforce API Integration permission set licence) with a permission set
// that reads Account, Contact, Lead, Opportunity, Case, Campaign, Contract,
// Order, Product2, Pricebook2 and Foundry_Test__c, every field of them and
// of the objects whose access follows theirs (line items, case comments,
// campaign members, price book entries), and no other object.
// writer_* is a second app, run as an admin, that the test edits the org
// with. The org holds the seed the test expects: 8 accounts with billing
// addresses, each with 3 contacts, 2 opportunities and 2 cases, 6 leads, and
// the custom object Foundry_Test__c with 6 records ("Foundry test 0".."5"),
// one field of each type the connector reads (picklist, multi-select
// picklist, currency, geolocation, long text, rich text, number, percent,
// checkbox, date, datetime, time, URL, email, a lookup to Account and two
// formulas), the last record with every field empty. The test deletes
// whatever it creates.

// salesforceLiveOrg is FOUNDRY_LIVE_SALESFORCE.
type salesforceLiveOrg struct {
	MyDomain             string `json:"my_domain"`
	ConsumerKey          string `json:"consumer_key"`
	ConsumerSecret       string `json:"consumer_secret"`
	WriterConsumerKey    string `json:"writer_consumer_key"`
	WriterConsumerSecret string `json:"writer_consumer_secret"`
}

// salesforceLive edits the live org through the writer app.
type salesforceLive struct {
	org     salesforceLiveOrg
	http    *http.Client
	session string
}

// token is a session of app key and secret, or the token endpoint's answer
// when it refuses one.
func (l *salesforceLive) token(t *testing.T, key, secret string) (string, map[string]any) {
	t.Helper()
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {key}, "client_secret": {secret}}
	resp, err := l.http.PostForm(l.org.MyDomain+"/services/oauth2/token", form)
	if err != nil {
		t.Fatalf("token: %v", err)
	}
	defer resp.Body.Close()
	var answer map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
		t.Fatalf("token: %v", err)
	}
	session, _ := answer["access_token"].(string)
	return session, answer
}

// call sends method path (under the data root) with body as JSON as the
// writer, decodes the answer into out when given, and returns the status
// and headers.
func (l *salesforceLive) call(t *testing.T, method, path string, body, out any) (int, http.Header) {
	t.Helper()
	var payload io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		payload = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, l.org.MyDomain+salesforceData+path, payload)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+l.session)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := l.http.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		t.Logf("%s %s: HTTP %d %s", method, path, resp.StatusCode, raw)
		return resp.StatusCode, resp.Header
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("%s %s: decode %s: %v", method, path, raw, err)
		}
	}
	return resp.StatusCode, resp.Header
}

// must is call that fails the test on anything but want.
func (l *salesforceLive) must(t *testing.T, want int, method, path string, body, out any) {
	t.Helper()
	if got, _ := l.call(t, method, path, body, out); got != want {
		t.Fatalf("%s %s: HTTP %d, want %d", method, path, got, want)
	}
}

// salesforceEventually retries check until it holds or three minutes pass:
// getDeleted covers a delete only once its latestDateCovered, which lags
// the clock by a minute or two, has passed it.
func salesforceEventually(t *testing.T, what string, check func() (bool, string)) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Minute)
	for {
		ok, why := check()
		if ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: never seen: %s", what, why)
		}
		time.Sleep(10 * time.Second)
	}
}

// salesforceTyped says whether v, a decoded JSON value, fits a column of type kind.
func salesforceTyped(kind string, v any) bool {
	switch v.(type) {
	case nil:
		return true
	case string:
		return kind == "string" || kind == ""
	case float64:
		return kind == "number" || kind == ""
	case bool:
		return kind == "boolean" || kind == ""
	case map[string]any:
		return kind == "object" || kind == ""
	}
	return kind == ""
}

func TestSalesforceLive(t *testing.T) {
	raw := os.Getenv("FOUNDRY_LIVE_SALESFORCE")
	if raw == "" {
		t.Skip("FOUNDRY_LIVE_SALESFORCE holds no Salesforce org")
	}
	var org salesforceLiveOrg
	if err := json.Unmarshal([]byte(raw), &org); err != nil || org.MyDomain == "" || org.ConsumerKey == "" || org.ConsumerSecret == "" ||
		org.WriterConsumerKey == "" || org.WriterConsumerSecret == "" {
		t.Fatal("FOUNDRY_LIVE_SALESFORCE is not {my_domain, consumer_key, consumer_secret, writer_consumer_key, writer_consumer_secret}")
	}
	live := &salesforceLive{org: org, http: &http.Client{Timeout: 60 * time.Second}}
	if live.session, _ = live.token(t, org.WriterConsumerKey, org.WriterConsumerSecret); live.session == "" {
		t.Fatal("the writer app gives no session")
	}
	ctx := context.Background()
	k := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}), "salesforce").(*salesforceKind)

	// Prepare takes the My Domain as a person pastes it: a bare host, with
	// a trailing slash and the secret with a newline.
	prepare := func(domain, key, secret string) (Source, error) {
		settings, err := k.Prepare(Source{Secret: secret + "\n",
			Settings: json.RawMessage(fmt.Sprintf(`{"my_domain":%q,"consumer_key":%q}`, domain, " "+key+" "))})
		return Source{Secret: secret, Settings: settings}, err
	}
	host := strings.TrimPrefix(org.MyDomain, "https://")
	src, err := prepare(strings.ToUpper(host)+"/", org.ConsumerKey, org.ConsumerSecret)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if want := fmt.Sprintf(`{"my_domain":%q,"consumer_key":%q}`, org.MyDomain, org.ConsumerKey); string(src.Settings) != want {
		t.Fatalf("Prepare stored %s, want %s", src.Settings, want)
	}
	if target, err := k.Target(src.Settings); err != nil || target != org.MyDomain+" "+org.ConsumerKey {
		t.Errorf("Target = %q, %v", target, err)
	}

	// sync reads each table in full, as the syncer does.
	sync := func(src Source, tables []Table) map[string][]map[string]any {
		t.Helper()
		out := map[string][]map[string]any{}
		for _, table := range tables {
			sink := &rowSink{}
			if _, err := k.Sync(ctx, src, table, sink); err != nil {
				t.Fatalf("Sync %s: %v", table.Name, err)
			}
			out[table.Name] = sink.rows
		}
		return out
	}

	discovery, err := k.Discover(ctx, src)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	tables := map[string]Table{}
	var names []string
	for _, table := range discovery.Tables {
		tables[table.Name] = table
		names = append(names, table.Name)
		rows := "?"
		if table.EstimatedRows != nil {
			rows = fmt.Sprint(*table.EstimatedRows)
		}
		t.Logf("table %s: %d columns, %d foreign keys, ~%s rows, %d previewed, problem %q", table.Name, len(table.Columns),
			len(table.ForeignKeys), rows, len(table.Preview), table.Problem)
	}
	for _, u := range discovery.Unavailable {
		t.Logf("unavailable %s: %s", u.Name, u.Reason)
	}
	// The integration user reads what its permission set grants, the
	// objects whose sharing follows a granted parent (an opportunity's line
	// items, a case's comments) and users; the connector lists exactly
	// those, the standard ones in its order first.
	want := []string{"Account", "Contact", "Lead", "Opportunity", "OpportunityContactRole", "OpportunityLineItem", "Case", "CaseComment", "User",
		"Campaign", "CampaignMember", "Contract", "Order", "OrderItem", "Product2", "Pricebook2", "PricebookEntry", "Foundry_Test__c"}
	if !slices.Equal(names, want) {
		t.Fatalf("Discover tables = %v, want %v", names, want)
	}
	unavailable := map[string]string{}
	for _, u := range discovery.Unavailable {
		unavailable[u.Name] = u.Reason
	}
	if !slices.Equal(slices.Sorted(maps.Keys(unavailable)), []string{"Event", "Quote", "Task"}) {
		t.Errorf("unavailable = %v", discovery.Unavailable)
	}
	seeded := []string{"Account", "Contact", "Lead", "Opportunity", "Case", "User", "Product2", "Foundry_Test__c"}
	for _, table := range discovery.Tables {
		if table.Problem != "" || len(table.Preview) == 0 && slices.Contains(seeded, table.Name) ||
			len(table.Preview) > salesforcePreviewRows {
			t.Errorf("%s: problem %q, %d preview rows", table.Name, table.Problem, len(table.Preview))
		}
		if !slices.Equal(table.PrimaryKey, []string{"Id"}) || !table.Dense {
			t.Errorf("%s: key %v, dense %v", table.Name, table.PrimaryKey, table.Dense)
		}
	}

	columns := func(table string) map[string]Column {
		out := map[string]Column{}
		for _, c := range tables[table].Columns {
			out[c.Name] = c
		}
		return out
	}
	t.Run("describes each field type as its JSON", func(t *testing.T) {
		custom := columns("Foundry_Test__c")
		for name, kind := range map[string]string{
			"Id": "string", "Name": "string", "Stage__c": "string", "Tags__c": "string", "Price__c": "number", "Site_Location__c": "object",
			"Notes__c": "string", "Body__c": "string", "Score__c": "number", "Ratio__c": "number", "Is_Active__c": "boolean", "Due__c": "string",
			"Seen_At__c": "string", "Start_Time__c": "string", "Home_Page__c": "string", "Contact_Email__c": "string", "Account__c": "string",
			"Price_With_Tax__c": "number", "Summary__c": "string", "SystemModstamp": "string", "IsDeleted": "boolean",
		} {
			if c, ok := custom[name]; !ok || c.Type != kind {
				t.Errorf("Foundry_Test__c.%s = %+v, want type %s", name, c, kind)
			}
		}
		for _, name := range []string{"Site_Location__Latitude__s", "Site_Location__Longitude__s"} {
			if _, ok := custom[name]; ok {
				t.Errorf("Foundry_Test__c has the location's component %s", name)
			}
		}
		if custom["Id"].Nullable || !custom["Price__c"].Nullable {
			t.Errorf("nullability: Id %v, Price__c %v", custom["Id"].Nullable, custom["Price__c"].Nullable)
		}
		if !slices.Contains(tables["Foundry_Test__c"].ForeignKeys, foreignKey("Account__c", "Account", "Id")) {
			t.Errorf("Foundry_Test__c foreign keys = %v", tables["Foundry_Test__c"].ForeignKeys)
		}
		account := columns("Account")
		if account["BillingAddress"].Type != "object" || account["AnnualRevenue"].Type != "number" || account["NumberOfEmployees"].Type != "number" {
			t.Errorf("Account columns: %+v %+v %+v", account["BillingAddress"], account["AnnualRevenue"], account["NumberOfEmployees"])
		}
		for _, name := range []string{"BillingCity", "BillingStreet", "BillingLatitude", "ShippingCountry"} {
			if _, ok := account[name]; ok {
				t.Errorf("Account has the address component %s", name)
			}
		}
		// Every lookup to one readable object is a foreign key, an owner
		// (a user or a queue, Group, which isn't read) too; one to several
		// readable objects (a campaign member's lead or contact) is none.
		fks := map[string]string{}
		for _, table := range discovery.Tables {
			for _, fk := range table.ForeignKeys {
				fks[table.Name+"."+fk.Column] = fk.ReferencedTable
				if _, ok := tables[fk.ReferencedTable]; !ok {
					t.Errorf("%s.%s references %s, which isn't read", table.Name, fk.Column, fk.ReferencedTable)
				}
			}
		}
		for column, target := range map[string]string{"Contact.AccountId": "Account", "Opportunity.AccountId": "Account", "Case.AccountId": "Account",
			"Case.ContactId": "Contact", "Opportunity.CampaignId": "Campaign", "Account.OwnerId": "User", "Foundry_Test__c.CreatedById": "User"} {
			if fks[column] != target {
				t.Errorf("foreign key %s = %q, want %s", column, fks[column], target)
			}
		}
		if fks["Case.OwnerId"] != "User" {
			t.Errorf("Case.OwnerId = %q, want User", fks["Case.OwnerId"])
		}
		if _, ok := fks["CampaignMember.LeadOrContactId"]; ok {
			t.Errorf("CampaignMember.LeadOrContactId, an account, contact or lead, is a foreign key")
		}
	})

	var full map[string][]map[string]any
	t.Run("syncs every table", func(t *testing.T) {
		full = sync(Source{Secret: src.Secret, Settings: src.Settings, ForSync: true}, discovery.Tables)
		for _, table := range discovery.Tables {
			rows := full[table.Name]
			t.Logf("%s: %d rows", table.Name, len(rows))
			cols := columns(table.Name)
			ids := map[any]bool{}
			for _, row := range rows {
				ids[row["Id"]] = true
				for field, v := range row {
					c, ok := cols[field]
					if !ok {
						t.Errorf("%s row %v has %s, which no column lists", table.Name, row["Id"], field)
					} else if !salesforceTyped(c.Type, v) {
						t.Errorf("%s.%s = %#v, not a %s", table.Name, field, v, c.Type)
					}
				}
				if len(row) != len(cols) {
					t.Errorf("%s row %v has %d fields of %d columns", table.Name, row["Id"], len(row), len(cols))
				}
			}
			if len(ids) != len(rows) {
				t.Errorf("%s: %d rows, %d ids", table.Name, len(rows), len(ids))
			}
		}
		for table, n := range map[string]int{"Account": 8, "Contact": 24, "Opportunity": 16, "Case": 16, "Lead": 6, "Foundry_Test__c": 6} {
			if len(full[table]) < n {
				t.Errorf("%s: %d rows, the seed has %d", table, len(full[table]), n)
			}
		}
		if len(full["Product2"]) == 0 {
			t.Errorf("Product2: no rows")
		}
		accounts := liveRows(full["Account"], "Name")
		northwind := accounts["Northwind Traders"]
		if northwind == nil {
			t.Fatalf("Account Northwind Traders not synced: %v", full["Account"])
		}
		address, _ := northwind["BillingAddress"].(map[string]any)
		if address["city"] != "London" || address["countryCode"] != "GB" || address["street"] != "1 Main St\nSuite 000" ||
			northwind["AnnualRevenue"] != 1e6 || northwind["NumberOfEmployees"] != 50.0 {
			t.Errorf("Northwind Traders = %v", northwind)
		}
		tests := liveRows(full["Foundry_Test__c"], "Name")
		first, empty := tests["Foundry test 0"], tests["Foundry test 5"]
		if first == nil || empty == nil {
			t.Fatalf("Foundry_Test__c seed not synced: %v", full["Foundry_Test__c"])
		}
		location, _ := first["Site_Location__c"].(map[string]any)
		if first["Stage__c"] != "Draft" || first["Tags__c"] != "Red;Blue" || first["Price__c"] != 19.99 || first["Price_With_Tax__c"] != 23.99 ||
			location["latitude"] != 51.5 || location["longitude"] != -0.12 || first["Score__c"] != 0.0 || first["Ratio__c"] != 0.0 ||
			first["Is_Active__c"] != true || first["Due__c"] != "2026-12-10" || first["Seen_At__c"] != "2026-11-01T10:30:00.000+0000" ||
			first["Start_Time__c"] != "13:45:00.000Z" || first["Home_Page__c"] != "https://example.com/0" || first["Body__c"] != "<p>Hello <b>world</b> 0</p>" ||
			first["Summary__c"] != "Foundry test 0 / Draft" || liveRows(full["Account"], "Id")[fmt.Sprint(first["Account__c"])] == nil {
			t.Errorf("Foundry test 0 = %v", first)
		}
		if notes, _ := first["Notes__c"].(string); !strings.HasPrefix(notes, "Line one — ünïcödé ✓\nLine two\n") || len(notes) < 400 {
			t.Errorf("Foundry test 0 Notes__c = %q", notes)
		}
		for _, field := range []string{"Stage__c", "Tags__c", "Price__c", "Site_Location__c", "Notes__c", "Score__c", "Due__c", "Account__c"} {
			if empty[field] != nil {
				t.Errorf("Foundry test 5 %s = %#v, want null", field, empty[field])
			}
		}
		if empty["Is_Active__c"] != false || empty["Price_With_Tax__c"] != 0.0 {
			t.Errorf("Foundry test 5 = %v", empty)
		}
	})

	t.Run("reads changes made since its start, deletes included", func(t *testing.T) {
		tables := []Table{tables["Foundry_Test__c"], tables["Account"]}
		start, err := k.Start(ctx, src, tables)
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		stamp := time.Now().UTC().Format("20060102T150405")
		type created struct{ ID string }
		create := func(name string, fields map[string]any) string {
			var c created
			fields["Name"] = name
			live.must(t, http.StatusCreated, http.MethodPost, "/sobjects/Foundry_Test__c", fields, &c)
			return c.ID
		}
		kept := create("Foundry live "+stamp, map[string]any{"Stage__c": "Live", "Tags__c": "Green;Blue", "Price__c": 42.5,
			"Site_Location__Latitude__s": 48.85, "Site_Location__Longitude__s": 2.35})
		t.Cleanup(func() { live.call(t, http.MethodDelete, "/sobjects/Foundry_Test__c/"+kept, nil, nil) })
		dropped := create("Foundry live trash "+stamp, map[string]any{"Stage__c": "Draft"})
		live.must(t, http.StatusNoContent, http.MethodDelete, "/sobjects/Foundry_Test__c/"+dropped, nil, nil)
		// An edit of a seed record, set back once the test is done.
		var seed struct {
			Records []struct {
				ID    string  `json:"Id"`
				Score float64 `json:"Score__c"`
			} `json:"records"`
		}
		live.must(t, http.StatusOK, http.MethodGet, "/query?q="+url.QueryEscape("SELECT Id, Score__c FROM Foundry_Test__c WHERE Name = 'Foundry test 1'"), nil, &seed)
		if len(seed.Records) != 1 {
			t.Fatalf("Foundry test 1: %v", seed)
		}
		edited := seed.Records[0].ID
		live.must(t, http.StatusNoContent, http.MethodPatch, "/sobjects/Foundry_Test__c/"+edited, map[string]any{"Score__c": 777}, nil)
		t.Cleanup(func() {
			live.call(t, http.MethodPatch, "/sobjects/Foundry_Test__c/"+edited, map[string]any{"Score__c": seed.Records[0].Score}, nil)
		})

		cursor := start.Cursor
		salesforceEventually(t, "the edits in a change read", func() (bool, string) {
			w := &sfLiveChanges{}
			next, err := k.Changes(ctx, src, tables, cursor, w)
			if err != nil {
				t.Fatalf("Changes: %v", err)
			}
			if len(w.resets) != 0 {
				t.Fatalf("resets = %v", w.resets)
			}
			var c salesforceCursor
			if err := json.Unmarshal(next, &c); err != nil || c.Org != org.MyDomain || len(c.Changed) != 2 || len(c.Deleted) != 2 {
				t.Fatalf("next cursor = %s", next)
			}
			upserts := liveRows(w.rows["Foundry_Test__c"], "Id")
			switch {
			case upserts[kept] == nil || upserts[kept]["Price__c"] != 42.5 || upserts[kept]["Tags__c"] != "Green;Blue" ||
				upserts[kept]["Price_With_Tax__c"] != 51.0:
				return false, fmt.Sprintf("created record: %v", upserts[kept])
			case upserts[edited] == nil || upserts[edited]["Score__c"] != 777.0:
				return false, fmt.Sprintf("edited record: %v", upserts[edited])
			case upserts[dropped] != nil:
				t.Fatalf("the deleted record was upserted: %v", upserts[dropped])
			case !slices.Contains(w.deletes["Foundry_Test__c"], dropped):
				return false, fmt.Sprintf("deletes %v", w.deletes)
			}
			if len(w.rows["Account"]) != 0 || len(w.deletes["Account"]) != 0 {
				t.Errorf("Account changed meanwhile: %v, %v", w.rows["Account"], w.deletes["Account"])
			}
			// The next cursor reads on from there.
			if _, err := k.Changes(ctx, src, tables, next, &sfLiveChanges{}); err != nil {
				t.Fatalf("Changes from the next cursor: %v", err)
			}
			return true, ""
		})
	})

	t.Run("expires a cursor of another org or past getDeleted's window", func(t *testing.T) {
		tables := []Table{tables["Foundry_Test__c"]}
		for what, cursor := range map[string]salesforceCursor{
			"another org": {Org: "https://other.my.salesforce.com", Changed: map[string]time.Time{"Foundry_Test__c": time.Now()},
				Deleted: map[string]time.Time{"Foundry_Test__c": time.Now()}},
			"31 days old": {Org: org.MyDomain, Changed: map[string]time.Time{"Foundry_Test__c": time.Now().Add(-31 * 24 * time.Hour)},
				Deleted: map[string]time.Time{"Foundry_Test__c": time.Now().Add(-31 * 24 * time.Hour)}},
		} {
			raw, _ := json.Marshal(cursor)
			w := &sfLiveChanges{}
			if _, err := k.Changes(ctx, src, tables, raw, w); !errors.Is(err, ErrCursorExpired) || len(w.rows) != 0 {
				t.Errorf("a cursor of %s: %v, rows %v", what, err, w.rows)
			}
		}
		// A table the cursor doesn't know is reset, read in full by the syncer.
		raw, _ := json.Marshal(salesforceCursor{Org: org.MyDomain, Changed: map[string]time.Time{}, Deleted: map[string]time.Time{}})
		w := &sfLiveChanges{}
		if _, err := k.Changes(ctx, src, tables, raw, w); err != nil || !slices.Equal(w.resets, []string{"Foundry_Test__c"}) {
			t.Errorf("a cursor without the table: %v, resets %v", err, w.resets)
		}
	})

	// Every answer says the org's daily API use, which the connector reads
	// to leave a reserve: the header must be as salesforceUsageRE reads it.
	t.Run("reads the org's API usage", func(t *testing.T) {
		_, header := live.call(t, http.MethodGet, "/limits", nil, nil)
		m := salesforceUsageRE.FindStringSubmatch(header.Get("Sforce-Limit-Info"))
		if m == nil {
			t.Fatalf("Sforce-Limit-Info = %q", header.Get("Sforce-Limit-Info"))
		}
		t.Logf("API usage %s of %s", m[1], m[2])
		if err := salesforceUsage(header.Get("Sforce-Limit-Info")); err != nil {
			t.Errorf("the org is within its reserve, yet: %v", err)
		}
	})

	t.Run("refuses a rejected key or secret as an AuthError", func(t *testing.T) {
		for _, c := range []struct{ what, key, secret, words string }{
			{"secret", org.ConsumerKey, strings.Repeat("0", 64), "rejected the consumer key or secret (invalid client credentials)"},
			{"key", "3MVG9" + strings.Repeat("x", 80), org.ConsumerSecret, "rejected the consumer key or secret (client identifier invalid)"},
			// The writer's secret is a real one, of another app.
			{"other app's secret", org.ConsumerKey, org.WriterConsumerSecret, "rejected the consumer key or secret"},
		} {
			bad, err := prepare(org.MyDomain, c.key, c.secret)
			if err != nil {
				t.Fatalf("Prepare: %v", err)
			}
			cursor, _ := json.Marshal(salesforceCursor{Org: org.MyDomain, Changed: map[string]time.Time{"Account": time.Now()},
				Deleted: map[string]time.Time{"Account": time.Now()}})
			_, discoverErr := k.Discover(ctx, bad)
			sink := &rowSink{}
			_, syncErr := k.Sync(ctx, bad, tables["Account"], sink)
			changes := &sfLiveChanges{}
			_, changesErr := k.Changes(ctx, bad, []Table{tables["Account"]}, cursor, changes)
			for read, err := range map[string]error{"Discover": discoverErr, "Sync": syncErr, "Changes": changesErr} {
				var auth *AuthError
				if !errors.As(err, &auth) || !strings.Contains(err.Error(), c.words) {
					t.Errorf("a wrong %s: %s error = %v, want an AuthError saying %q", c.what, read, err, c.words)
				}
			}
			if len(sink.rows) != 0 || len(changes.rows) != 0 {
				t.Errorf("a wrong %s read rows: %v, %v", c.what, sink.rows, changes.rows)
			}
		}
	})

	t.Run("refuses a My Domain that isn't the org's", func(t *testing.T) {
		for _, domain := range []string{"https://login.salesforce.com", "https://acme.lightning.force.com", "https://acme.my.salesforce.com.evil.com",
			"http://" + host} {
			if _, err := prepare(domain, org.ConsumerKey, org.ConsumerSecret); err == nil {
				t.Errorf("Prepare took %s", domain)
			}
		}
		// A My Domain no org has doesn't resolve: a refusal saying to check it.
		bad, err := prepare("https://helix-foundry-no-such-org-31337.my.salesforce.com", org.ConsumerKey, org.ConsumerSecret)
		if err != nil {
			t.Fatalf("Prepare: %v", err)
		}
		_, err = k.Discover(ctx, bad)
		var refusal *RefusedError
		if !errors.As(err, &refusal) || !strings.Contains(err.Error(), "check the My Domain URL") {
			t.Errorf("an unknown My Domain: %v", err)
		}
	})
}

// sfLiveChanges keeps a change read's rows and deletes by table.
type sfLiveChanges struct {
	noDocuments
	rows    map[string][]map[string]any
	deletes map[string][]string
	resets  []string
}

func (c *sfLiveChanges) Upsert(table string, row map[string]any) error {
	return fmt.Errorf("unexpected decoded upsert to %s", table)
}

func (c *sfLiveChanges) UpsertJSON(table string, raw []byte) error {
	var row map[string]any
	if err := json.Unmarshal(raw, &row); err != nil {
		return err
	}
	if c.rows == nil {
		c.rows = map[string][]map[string]any{}
	}
	c.rows[table] = append(c.rows[table], row)
	return nil
}

func (c *sfLiveChanges) Delete(table string, key map[string]any) error {
	if c.deletes == nil {
		c.deletes = map[string][]string{}
	}
	c.deletes[table] = append(c.deletes[table], fmt.Sprint(key["Id"]))
	return nil
}

func (c *sfLiveChanges) DeleteWhere(table, _ string, _ any) error {
	return fmt.Errorf("unexpected cascade on %s", table)
}

func (c *sfLiveChanges) Reset(table, _ string) { c.resets = append(c.resets, table) }
