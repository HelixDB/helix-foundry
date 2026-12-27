package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	sfKey    = "3MVG9fakeConsumerKey.example"
	sfSecret = "0123456789ABCDEF0123456789ABCDEF0123456789ABCDEF0123456789ABCDEF"
	sfDomain = "https://acme.my.salesforce.com"
)

var sfSettings = json.RawMessage(`{"my_domain":"` + sfDomain + `","consumer_key":"` + sfKey + `"}`)

// sfOrg is a fake Salesforce org: describeGlobal's objects, each object's
// fields and records, the deletes getDeleted answers, and every SOQL query
// it was sent ("ALL " before one sent to queryAll). It runs the queries the
// kind writes (salesforceSOQL) over the records, and answers batch records
// per response, following with a nextRecordsUrl. As Salesforce does, query
// leaves out records whose IsDeleted or IsArchived is true; queryAll
// returns them.
type sfOrg struct {
	t        *testing.T
	mu       sync.Mutex
	objects  []map[string]any
	fields   map[string][]map[string]any
	records  map[string][]map[string]any
	deleted  map[string][]string
	earliest string
	covered  string
	usage    string
	batch    int
	// tokens counts sessions issued; expire makes the next n data calls 401.
	tokens, expire int
	session        string
	queries        []string
	paths          []string
	pending        map[string][]map[string]any
	// answer, when it returns ok, answers a request in place of the org.
	answer func(r *http.Request) (status int, body string, ok bool)
}

func newSFOrg(t *testing.T) *sfOrg {
	return &sfOrg{t: t, fields: map[string][]map[string]any{}, records: map[string][]map[string]any{},
		deleted: map[string][]string{}, pending: map[string][]map[string]any{}, usage: "api-usage=10/15000"}
}

// object adds an object with the given fields (name:type, a type of
// reference=Target|Other) and its records.
func (o *sfOrg) object(name string, replicateable bool, fields []string, records ...map[string]any) {
	o.objects = append(o.objects, map[string]any{"name": name, "label": name, "queryable": true, "retrieveable": true,
		"replicateable": replicateable, "deprecatedAndHidden": false})
	for _, f := range fields {
		field, kind, _ := strings.Cut(f, ":")
		desc := map[string]any{"name": field, "type": kind, "nillable": field != "Id", "referenceTo": []string{}}
		if target, ok := strings.CutPrefix(kind, "reference="); ok {
			desc["type"], desc["referenceTo"] = "reference", strings.Split(target, "|")
		}
		if parent, ok := strings.CutPrefix(kind, "component="); ok {
			desc["type"], desc["compoundFieldName"] = "string", parent
		}
		o.fields[name] = append(o.fields[name], desc)
	}
	o.records[name] = records
}

func (o *sfOrg) serve() string {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		o.mu.Lock()
		defer o.mu.Unlock()
		o.paths = append(o.paths, r.URL.Path)
		status, body := o.handle(r)
		w.Header().Set("Sforce-Limit-Info", o.usage)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	o.t.Cleanup(server.Close)
	return server.URL
}

func (o *sfOrg) handle(r *http.Request) (int, string) {
	if o.answer != nil {
		if status, body, ok := o.answer(r); ok {
			return status, body
		}
	}
	data := "/services/data/v62.0"
	if r.URL.Path == "/services/oauth2/token" {
		_ = r.ParseForm()
		if r.Form.Get("grant_type") != "client_credentials" || r.Form.Get("client_id") != sfKey || r.Form.Get("client_secret") != sfSecret {
			return http.StatusBadRequest, `{"error":"invalid_client","error_description":"invalid client credentials"}`
		}
		o.tokens++
		o.session = fmt.Sprintf("00Dfake!session%d", o.tokens)
		return http.StatusOK, fmt.Sprintf(`{"access_token":%q,"instance_url":%q,"token_type":"Bearer"}`, o.session, sfDomain)
	}
	if r.Header.Get("Authorization") != "Bearer "+o.session || o.expire > 0 {
		o.expire = max(o.expire-1, 0)
		return http.StatusUnauthorized, `[{"message":"Session expired or invalid","errorCode":"INVALID_SESSION_ID"}]`
	}
	switch path := strings.TrimPrefix(r.URL.Path, data); {
	case path == "/sobjects":
		return http.StatusOK, encode(o.t, map[string]any{"encoding": "UTF-8", "sobjects": o.objects})
	case strings.HasSuffix(path, "/describe"):
		name := strings.TrimSuffix(strings.TrimPrefix(path, "/sobjects/"), "/describe")
		fields, ok := o.fields[name]
		if !ok {
			return http.StatusNotFound, `[{"message":"The requested resource does not exist","errorCode":"NOT_FOUND"}]`
		}
		return http.StatusOK, encode(o.t, map[string]any{"name": name, "fields": fields})
	case strings.HasSuffix(path, "/deleted/"):
		name := strings.TrimSuffix(strings.TrimPrefix(path, "/sobjects/"), "/deleted/")
		deleted := []map[string]any{}
		for _, id := range o.deleted[name] {
			deleted = append(deleted, map[string]any{"id": id, "deletedDate": "2026-11-02T10:00:00.000+0000"})
		}
		return http.StatusOK, encode(o.t, map[string]any{"deletedRecords": deleted,
			"earliestDateAvailable": o.earliest, "latestDateCovered": o.covered})
	case path == "/limits/recordCount":
		var counts []map[string]any
		for _, name := range strings.Split(r.URL.Query().Get("sObjects"), ",") {
			counts = append(counts, map[string]any{"name": name, "count": len(o.records[name])})
		}
		return http.StatusOK, encode(o.t, map[string]any{"sObjects": counts})
	case path == "/query" || path == "/queryAll":
		soql := r.URL.Query().Get("q")
		all := path == "/queryAll"
		if all {
			o.queries = append(o.queries, "ALL "+soql)
		} else {
			o.queries = append(o.queries, soql)
		}
		return o.respond(path, "q"+strconv.Itoa(len(o.queries)), o.run(soql, all))
	case strings.HasPrefix(path, "/query/") || strings.HasPrefix(path, "/queryAll/"):
		resource, locator, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
		rows, ok := o.pending[locator]
		if !ok {
			return http.StatusBadRequest, `[{"message":"invalid query locator","errorCode":"INVALID_QUERY_LOCATOR"}]`
		}
		delete(o.pending, locator)
		return o.respond("/"+resource, locator+"x", rows)
	}
	o.t.Errorf("unexpected request %s", r.URL)
	return http.StatusNotFound, `[]`
}

// respond answers rows of a query sent to resource (/query or /queryAll),
// batch at a time.
func (o *sfOrg) respond(resource, locator string, rows []map[string]any) (int, string) {
	page := map[string]any{"totalSize": len(rows), "done": true, "records": rows}
	if o.batch > 0 && len(rows) > o.batch {
		o.pending[locator] = rows[o.batch:]
		page["done"], page["records"], page["nextRecordsUrl"] = false, rows[:o.batch], "/services/data/v62.0"+resource+"/"+locator
	}
	return http.StatusOK, encode(o.t, page)
}

var (
	sfSelectRE  = regexp.MustCompile(`^SELECT (.+) FROM (\w+)(?: WHERE (.+?))?(?: ORDER BY (.+?))?(?: LIMIT (\d+))?$`)
	sfAfterIDRE = regexp.MustCompile(`^Id > '(\w+)'$`)
	sfInRE      = regexp.MustCompile(`^Id IN \('([\w',]+)'\)$`)
	sfSinceRE   = regexp.MustCompile(`^SystemModstamp > (\S+)$`)
	sfAfterRE   = regexp.MustCompile(`^\(SystemModstamp > (\S+) OR \(SystemModstamp = (\S+) AND Id > '(\w+)'\)\)$`)
)

// run is the records a query of the kind's selects, with their attributes;
// all is a query sent to queryAll.
func (o *sfOrg) run(soql string, all bool) []map[string]any {
	m := sfSelectRE.FindStringSubmatch(soql)
	if m == nil {
		o.t.Errorf("unexpected SOQL %s", soql)
		return nil
	}
	fields, object, where, order := strings.Split(m[1], ","), m[2], m[3], m[4]
	flag := func(r map[string]any, name string) bool { return r[name] == true }
	// The kind puts IsDeleted first, then the page's own condition.
	deleted := ""
	for _, value := range []string{"true", "false"} {
		cond := "IsDeleted = " + value
		switch rest, ok := strings.CutPrefix(where, cond+" AND "); {
		case ok:
			deleted, where = value, rest
		case where == cond:
			deleted, where = value, ""
		}
	}
	stamp := func(r map[string]any) time.Time {
		t, _ := salesforceTime(fmt.Sprint(r["SystemModstamp"]))
		return t
	}
	literal := func(s string) time.Time {
		t, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			o.t.Errorf("SOQL datetime %q: %v", s, err)
		}
		return t
	}
	keep := func(map[string]any) bool { return true }
	switch {
	case where == "":
	case sfAfterIDRE.MatchString(where):
		after := sfAfterIDRE.FindStringSubmatch(where)[1]
		keep = func(r map[string]any) bool { return r["Id"].(string) > after }
	case sfInRE.MatchString(where):
		ids := strings.Split(sfInRE.FindStringSubmatch(where)[1], "','")
		keep = func(r map[string]any) bool { return slices.Contains(ids, r["Id"].(string)) }
	case sfSinceRE.MatchString(where):
		since := literal(sfSinceRE.FindStringSubmatch(where)[1])
		keep = func(r map[string]any) bool { return stamp(r).After(since) }
	case sfAfterRE.MatchString(where):
		g := sfAfterRE.FindStringSubmatch(where)
		since, same := literal(g[1]), literal(g[2])
		keep = func(r map[string]any) bool {
			return stamp(r).After(since) || stamp(r).Equal(same) && r["Id"].(string) > g[3]
		}
	default:
		o.t.Errorf("unexpected WHERE %s", where)
	}
	var rows []map[string]any
	for _, r := range o.records[object] {
		gone := flag(r, "IsDeleted") || flag(r, "IsArchived")
		if keep(r) && (all || !gone) && (deleted == "" || fmt.Sprint(flag(r, "IsDeleted")) == deleted) {
			rows = append(rows, r)
		}
	}
	slices.SortStableFunc(rows, func(a, b map[string]any) int {
		if order == "SystemModstamp, Id" {
			if c := stamp(a).Compare(stamp(b)); c != 0 {
				return c
			}
		}
		return strings.Compare(a["Id"].(string), b["Id"].(string))
	})
	if m[5] != "" {
		limit, _ := strconv.Atoi(m[5])
		rows = rows[:min(limit, len(rows))]
	}
	out := make([]map[string]any, len(rows))
	for i, r := range rows {
		row := map[string]any{"attributes": map[string]any{"type": object, "url": "/services/data/v62.0/sobjects/" + object + "/x"}}
		for _, f := range fields {
			row[f] = r[f]
		}
		out[i] = row
	}
	return out
}

func encode(t *testing.T, v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func sfKind(t *testing.T, url string) *salesforceKind {
	t.Helper()
	k := kindOf(t, NewCatalog(Endpoints{Salesforce: url}, Guard{AllowPrivate: true}, S3Options{}, EventsOptions{}), "salesforce")
	return k.(*salesforceKind)
}

func sfSource() Source { return Source{Settings: sfSettings, Secret: sfSecret} }

// sfID is the nth fake record id of an object, 18 characters, sorted by n.
func sfID(prefix string, n int) string { return fmt.Sprintf("%s%015d", prefix, n) }

// sfStamp is a SystemModstamp as Salesforce writes it.
func sfStamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000-0700") }

func TestSalesforcePrepare(t *testing.T) {
	k := sfKind(t, "")
	settings := func(domain, key string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"my_domain":%q,"consumer_key":%q}`, domain, key))
	}
	for _, tc := range []struct{ domain, want string }{
		{"https://acme.my.salesforce.com", sfDomain},
		{" acme.my.salesforce.com/ ", sfDomain},
		{"HTTPS://Acme.My.Salesforce.com", sfDomain},
		{"acme--uat.sandbox.my.salesforce.com", "https://acme--uat.sandbox.my.salesforce.com"},
		{"acme-dev-ed.develop.my.salesforce.com", "https://acme-dev-ed.develop.my.salesforce.com"},
		{"agency.my.salesforce.mil", "https://agency.my.salesforce.mil"},
	} {
		got, err := k.Prepare(Source{Settings: settings(tc.domain, " "+sfKey+"\n"), Secret: sfSecret})
		if err != nil || string(got) != `{"my_domain":"`+tc.want+`","consumer_key":"`+sfKey+`"}` {
			t.Errorf("Prepare(%q) = (%s, %v)", tc.domain, got, err)
		}
	}
	for name, tc := range map[string]struct {
		settings json.RawMessage
		secret   string
	}{
		"http":                  {settings("http://acme.my.salesforce.com", sfKey), sfSecret},
		"a lightning address":   {settings("https://acme.lightning.force.com", sfKey), sfSecret},
		"another host":          {settings("https://acme.my.salesforce.com.evil.example", sfKey), sfSecret},
		"the bare suffix":       {settings("https://my.salesforce.com", sfKey), sfSecret},
		"a dotless suffix":      {settings("https://acmemy.salesforce.com", sfKey), sfSecret},
		"a bad label":           {settings("https://-acme.my.salesforce.com", sfKey), sfSecret},
		"an empty label":        {settings("https://acme..my.salesforce.com", sfKey), sfSecret},
		"a path":                {settings("https://acme.my.salesforce.com/lightning", sfKey), sfSecret},
		"a port":                {settings("https://acme.my.salesforce.com:8443", sfKey), sfSecret},
		"credentials":           {settings("https://u:p@acme.my.salesforce.com", sfKey), sfSecret},
		"a query":               {settings("https://acme.my.salesforce.com?x=1", sfKey), sfSecret},
		"a fragment":            {settings("https://acme.my.salesforce.com#x", sfKey), sfSecret},
		"no domain":             {settings("", sfKey), sfSecret},
		"no consumer key":       {settings(sfDomain, " "), sfSecret},
		"a key with a space":    {settings(sfDomain, "3MVG9 abc"), sfSecret},
		"a key too long":        {settings(sfDomain, strings.Repeat("k", 256)), sfSecret},
		"no secret":             {settings(sfDomain, sfKey), "  "},
		"a secret with a space": {settings(sfDomain, sfKey), "abc def"},
		"a secret with a tab":   {settings(sfDomain, sfKey), "abc\tdef"},
		"an unknown setting":    {json.RawMessage(`{"my_domain":"` + sfDomain + `","consumer_key":"k","tables":["Account"]}`), sfSecret},
		"malformed settings":    {json.RawMessage(`[`), sfSecret},
	} {
		_, err := k.Prepare(Source{Settings: tc.settings, Secret: tc.secret})
		var invalidErr *InvalidError
		if !errors.As(err, &invalidErr) {
			t.Errorf("%s: Prepare error = %v, want InvalidError", name, err)
		}
	}
	if hint := k.Hint(" " + sfSecret + " "); hint != "…CDEF" {
		t.Fatalf("hint = %q", hint)
	}
	// A new org, or a new app's key, sends the secret elsewhere: it must be entered again.
	was, _ := k.Target(sfSettings)
	for _, other := range []json.RawMessage{settings("https://other.my.salesforce.com", sfKey), settings(sfDomain, "3MVG9other")} {
		if now, err := k.Target(other); err != nil || now == was {
			t.Fatalf("Target(%s) = (%q, %v), same as %q", other, now, err, was)
		}
	}
	if _, err := k.Target(json.RawMessage(`[`)); err == nil {
		t.Fatal("Target read malformed settings")
	}
}

// acmeOrg holds the standard objects a small org has, a custom one, and
// objects the connector leaves out.
func acmeOrg(t *testing.T) *sfOrg {
	o := newSFOrg(t)
	at := sfStamp(time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC))
	o.object("Account", true, []string{"Id:id", "Name:string", "AnnualRevenue:currency", "IsPartner:boolean", "NumberOfEmployees:int",
		"BillingAddress:address", "BillingCity:component=BillingAddress", "Logo:base64", "Extra:anyType", "OwnerId:reference=Group|User",
		"SystemModstamp:datetime"},
		map[string]any{"Id": sfID("001", 1), "Name": "Acme", "AnnualRevenue": 1.5e6, "IsPartner": true, "NumberOfEmployees": 12,
			"BillingAddress": map[string]any{"city": "Leeds", "country": "UK"}, "OwnerId": sfID("005", 1), "SystemModstamp": at})
	o.object("Contact", true, []string{"Id:id", "AccountId:reference=Account", "Email:email", "SystemModstamp:datetime"},
		map[string]any{"Id": sfID("003", 1), "AccountId": sfID("001", 1), "Email": "ada@acme.example", "SystemModstamp": at})
	o.object("Lead", true, []string{"Id:id", "Company:string", "SystemModstamp:datetime"})
	o.object("Task", true, []string{"Id:id", "WhoId:reference=Contact|Lead", "Subject:string", "SystemModstamp:datetime"})
	o.object("User", true, []string{"Id:id", "Name:string", "SystemModstamp:datetime"},
		map[string]any{"Id": sfID("005", 1), "Name": "Ada", "SystemModstamp": at})
	o.object("Campaign", true, []string{"Id:id"})
	delete(o.fields, "Campaign") // describing it is refused
	o.object("Invoice__c", true, []string{"Id:id", "Account__c:reference=Account", "Amount__c:double", "SystemModstamp:datetime"})
	for _, noise := range []string{"AccountHistory", "AccountShare", "AccountFeed", "AccountChangeEvent", "Invoice__Share",
		"Invoice__History", "Invoice__ChangeEvent", "Invoice__Tag", "Setting__mdt", "Signal__e", "Archive__b", "Remote__x"} {
		o.object(noise, true, []string{"Id:id"})
	}
	o.objects = append(o.objects, map[string]any{"name": "Contract", "queryable": false, "retrieveable": true},
		map[string]any{"name": "Hidden__c", "queryable": true, "retrieveable": true, "deprecatedAndHidden": true},
		map[string]any{"name": "Bad Name__c", "queryable": true, "retrieveable": true})
	return o
}

func TestSalesforceDiscover(t *testing.T) {
	ctx := context.Background()
	t.Run("lists the standard objects the org has, then custom objects", func(t *testing.T) {
		o := acmeOrg(t)
		d, err := sfKind(t, o.serve()).Discover(ctx, sfSource())
		if err != nil {
			t.Fatal(err)
		}
		if names := tableNames(d); !slices.Equal(names, []string{"Account", "Contact", "Lead", "User", "Task", "Invoice__c"}) {
			t.Fatalf("tables = %v", names)
		}
		reasons := map[string]string{}
		for _, u := range d.Unavailable {
			reasons[u.Name] = u.Reason
		}
		if len(reasons) != len(salesforceStandard)-5 || !strings.Contains(reasons["Quote"], "permission set") ||
			!strings.Contains(reasons["Contract"], "doesn't let the API query") || reasons["Campaign"] != "The requested resource does not exist" {
			t.Fatalf("unavailable = %v", d.Unavailable)
		}
		account := findTable(t, d, "Account")
		want := []Column{{Name: "Id", Type: "string"}, {Name: "Name", Type: "string", Nullable: true},
			{Name: "AnnualRevenue", Type: "number", Nullable: true}, {Name: "IsPartner", Type: "boolean", Nullable: true},
			{Name: "NumberOfEmployees", Type: "number", Nullable: true}, {Name: "BillingAddress", Type: "object", Nullable: true},
			{Name: "Extra", Nullable: true}, {Name: "OwnerId", Type: "string", Nullable: true},
			{Name: "SystemModstamp", Type: "string", Nullable: true}}
		if !reflect.DeepEqual(account.Columns, want) || !slices.Equal(account.PrimaryKey, []string{"Id"}) || !account.Dense {
			t.Fatalf("Account = %+v", account)
		}
		// A lookup to one readable object is a foreign key; WhoId may be a contact or a lead, so it is none.
		fks := map[string][]ForeignKey{}
		for _, tbl := range d.Tables {
			fks[tbl.Name] = tbl.ForeignKeys
		}
		if fmt.Sprint(fks) != "map[Account:[{ OwnerId User Id }] Contact:[{ AccountId Account Id }] Invoice__c:[{ Account__c Account Id }] Lead:[] Task:[] User:[]]" {
			t.Fatalf("foreign keys = %v", fks)
		}
		if *account.EstimatedRows != 1 || *findTable(t, d, "Lead").EstimatedRows != 0 {
			t.Fatalf("estimates = %d", *account.EstimatedRows)
		}
		if len(account.Preview) != 1 || string(account.Preview[0]) != `{"AnnualRevenue":1500000,"BillingAddress":{"city":"Leeds","country":"UK"},`+
			`"Extra":null,"Id":"001000000000000001","IsPartner":true,"Name":"Acme","NumberOfEmployees":12,"OwnerId":"005000000000000001",`+
			`"SystemModstamp":"2026-11-02T10:00:00.000+0000"}` {
			t.Fatalf("preview = %s", account.Preview)
		}
	})
	// A sync's Discover lists the tables only: no counts, no previews.
	t.Run("reads no counts or previews for a sync", func(t *testing.T) {
		o := acmeOrg(t)
		src := sfSource()
		src.ForSync = true
		d, err := sfKind(t, o.serve()).Discover(ctx, src)
		if err != nil || len(d.Tables) != 6 || d.Tables[0].EstimatedRows != nil || d.Tables[0].Preview != nil {
			t.Fatalf("discover = (%+v, %v)", d.Tables, err)
		}
		if slices.Contains(o.paths, "/services/data/v62.0/limits/recordCount") || len(o.queries) != 0 {
			t.Fatalf("asked %v and %v", o.paths, o.queries)
		}
	})
	t.Run("refuses an org whose Run As user reads nothing", func(t *testing.T) {
		o := newSFOrg(t)
		o.object("AccountHistory", true, []string{"Id:id"})
		_, err := sfKind(t, o.serve()).Discover(ctx, sfSource())
		var refusedErr *RefusedError
		var authErr *AuthError
		if !errors.As(err, &refusedErr) || errors.As(err, &authErr) || !strings.Contains(refusedErr.Message, "none of the objects") {
			t.Fatalf("Discover error = %v", err)
		}
	})
	// An object whose describe has no Id can't be keyed.
	t.Run("leaves out an object without an Id", func(t *testing.T) {
		o := newSFOrg(t)
		o.object("Account", true, []string{"Id:id"})
		o.object("Odd__c", true, []string{"Name:string"})
		d, err := sfKind(t, o.serve()).Discover(ctx, sfSource())
		if err != nil || !slices.Equal(tableNames(d), []string{"Account"}) ||
			!slices.Contains(d.Unavailable, Unavailable{Name: "Odd__c", Reason: "the object has no Id field"}) {
			t.Fatalf("discover = (%v, %v, %v)", tableNames(d), d.Unavailable, err)
		}
	})
}

func TestSalesforceRefusals(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct{ name, body, says string }{
		{"a wrong secret", `{"error":"invalid_client","error_description":"invalid client credentials"}`, "rejected the consumer key or secret"},
		{"an unknown key", `{"error":"invalid_client_id","error_description":"client identifier invalid"}`, "rejected the consumer key or secret"},
		{"no Run As user", `{"error":"invalid_grant","error_description":"no client credentials user enabled"}`, "choose its Run As user"},
		{"the flow off", `{"error":"unsupported_grant_type","error_description":"grant type not supported"}`, "doesn't allow the client credentials flow"},
		// As a Developer Edition org answers an app without the api scope
		// (Full access alone) and a disabled app.
		{"no api scope", `{"error":"invalid_grant","error_description":"no valid scopes defined"}`, "add the Manage user data via APIs (api) scope"},
		{"a disabled app", `{"error":"oauth_flow_disabled","error_description":"The external client app or the OAuth plugin is disabled."}`,
			"the External Client App is disabled (The external client app or the OAuth plugin is disabled.); enable it in Setup › External Client App Manager"},
		{"another refusal", `{"error":"inactive_org"}`, "refused to sign in (inactive_org)"},
	} {
		t.Run("rejects "+tc.name, func(t *testing.T) {
			o := newSFOrg(t)
			o.answer = func(r *http.Request) (int, string, bool) {
				return http.StatusBadRequest, tc.body, r.URL.Path == "/services/oauth2/token"
			}
			_, err := sfKind(t, o.serve()).Discover(ctx, sfSource())
			var refusedErr *RefusedError
			var authErr *AuthError
			if !errors.As(err, &refusedErr) || !errors.As(err, &authErr) || !strings.Contains(refusedErr.Message, tc.says) {
				t.Fatalf("Discover error = %v", err)
			}
		})
	}
	t.Run("signs in again once when a session expires", func(t *testing.T) {
		o := acmeOrg(t)
		o.expire = 1
		src := sfSource()
		src.ForSync = true
		if _, err := sfKind(t, o.serve()).Discover(ctx, src); err != nil || o.tokens != 2 {
			t.Fatalf("Discover = %v after %d sessions", err, o.tokens)
		}
	})
	t.Run("rejects a session refused twice", func(t *testing.T) {
		o := acmeOrg(t)
		o.expire = 2
		_, err := sfKind(t, o.serve()).Discover(ctx, sfSource())
		var authErr *AuthError
		if !errors.As(err, &authErr) || o.tokens != 2 {
			t.Fatalf("Discover error = %v after %d sessions", err, o.tokens)
		}
	})
	t.Run("retries a rate limit after its Retry-After", func(t *testing.T) {
		var waited []string
		saved := retryBackoff
		retryBackoff = func(_ int, retryAfter string) time.Duration { waited = append(waited, retryAfter); return 0 }
		t.Cleanup(func() { retryBackoff = saved })
		o := acmeOrg(t)
		limited := 2
		o.answer = func(r *http.Request) (int, string, bool) {
			if r.URL.Path == "/services/data/v62.0/sobjects" && limited > 0 {
				limited--
				return http.StatusTooManyRequests, `[]`, true
			}
			return 0, "", false
		}
		src := sfSource()
		src.ForSync = true
		if _, err := sfKind(t, o.serve()).Discover(ctx, src); err != nil || len(waited) != 2 {
			t.Fatalf("Discover = %v, waited %v", err, waited)
		}
	})
	for _, tc := range []struct {
		name, usage, code string
		status            int
		auth              bool
		says              string
	}{
		{"its daily limit spent", "", "REQUEST_LIMIT_EXCEEDED", http.StatusForbidden, false, "TotalRequests Limit exceeded"},
		{"no API access", "", "API_DISABLED_FOR_ORG", http.StatusForbidden, true, "API Enabled permission"},
		{"a user without the API", "", "API_CURRENTLY_DISABLED", http.StatusForbidden, true, "API Enabled permission"},
		{"another error", "", "UNKNOWN_EXCEPTION", http.StatusBadRequest, false, "refused a request"},
		{"few requests left", "api-usage=13500/15000", "", http.StatusOK, false, "13500 of its 15000 API requests"},
	} {
		t.Run("refuses "+tc.name, func(t *testing.T) {
			o := acmeOrg(t)
			if tc.usage != "" {
				o.usage = tc.usage
			}
			o.answer = func(r *http.Request) (int, string, bool) {
				return tc.status, `[{"message":"TotalRequests Limit exceeded.","errorCode":"` + tc.code + `"}]`,
					tc.code != "" && r.URL.Path == "/services/data/v62.0/sobjects"
			}
			_, err := sfKind(t, o.serve()).Discover(ctx, sfSource())
			var refusedErr *RefusedError
			var authErr *AuthError
			if !errors.As(err, &refusedErr) || errors.As(err, &authErr) != tc.auth || !strings.Contains(refusedErr.Message, tc.says) {
				t.Fatalf("Discover error = %v", err)
			}
		})
	}
	t.Run("refuses an org it can't reach", func(t *testing.T) {
		_, err := sfKind(t, "http://127.0.0.1:1").Discover(ctx, sfSource())
		var refusedErr *RefusedError
		if !errors.As(err, &refusedErr) || !strings.Contains(refusedErr.Message, "could not reach Salesforce") {
			t.Fatalf("Discover error = %v", err)
		}
	})
	// A refusal past the attempts the sign-in retries, or an answer without a token, fails; neither is a rejected key.
	for name, answer := range map[string]struct {
		status int
		body   string
	}{"an outage": {http.StatusServiceUnavailable, `oops`}, "no token": {http.StatusOK, `{}`}} {
		t.Run("fails a sign-in with "+name, func(t *testing.T) {
			noBackoff(t)
			o := newSFOrg(t)
			o.answer = func(r *http.Request) (int, string, bool) { return answer.status, answer.body, true }
			_, err := sfKind(t, o.serve()).Discover(ctx, sfSource())
			var authErr *AuthError
			if err == nil || errors.As(err, &authErr) {
				t.Fatalf("Discover error = %v", err)
			}
		})
	}
	for name, body := range map[string]string{
		"describeGlobal that isn't JSON": `<html>`,
		"describeGlobal without objects": `{}`,
	} {
		t.Run("fails "+name, func(t *testing.T) {
			o := acmeOrg(t)
			o.answer = func(r *http.Request) (int, string, bool) {
				return http.StatusOK, body, r.URL.Path == "/services/data/v62.0/sobjects"
			}
			if _, err := sfKind(t, o.serve()).Discover(ctx, sfSource()); err == nil {
				t.Fatal("Discover read a malformed answer")
			}
		})
	}
	t.Run("fails a describe without fields", func(t *testing.T) {
		o := acmeOrg(t)
		o.answer = func(r *http.Request) (int, string, bool) {
			return http.StatusOK, `{"name":"Lead"}`, strings.HasSuffix(r.URL.Path, "/Lead/describe")
		}
		if _, err := sfKind(t, o.serve()).Discover(ctx, sfSource()); err == nil {
			t.Fatal("Discover read a malformed describe")
		}
	})
	// Counts are a hint, and a sample Salesforce refuses is the table's
	// problem: the test still lists every object.
	t.Run("shows no counts, and a refused sample as its table's problem", func(t *testing.T) {
		o := acmeOrg(t)
		o.answer = func(r *http.Request) (int, string, bool) {
			switch {
			case r.URL.Path == "/services/data/v62.0/limits/recordCount":
				return http.StatusForbidden, `[{"message":"no","errorCode":"INSUFFICIENT_ACCESS"}]`, true
			case strings.Contains(r.URL.Query().Get("q"), "FROM Lead"):
				return http.StatusBadRequest, `[{"message":"Implementation restriction","errorCode":"MALFORMED_QUERY"}]`, true
			}
			return 0, "", false
		}
		d, err := sfKind(t, o.serve()).Discover(ctx, sfSource())
		if err != nil || len(d.Tables) != 6 || d.Tables[0].EstimatedRows != nil {
			t.Fatalf("Discover = (%v, %v)", tableNames(d), err)
		}
		if lead := findTable(t, d, "Lead"); lead.Problem != "Salesforce refused to read it: Implementation restriction" || lead.Preview != nil {
			t.Fatalf("Lead = %+v", lead)
		}
		if len(findTable(t, d, "Account").Preview) != 1 {
			t.Fatal("a refused sample kept the others from showing")
		}
	})
	t.Run("fails malformed record counts", func(t *testing.T) {
		o := acmeOrg(t)
		o.answer = func(r *http.Request) (int, string, bool) {
			return http.StatusOK, `[`, r.URL.Path == "/services/data/v62.0/limits/recordCount"
		}
		if _, err := sfKind(t, o.serve()).Discover(ctx, sfSource()); err == nil {
			t.Fatal("Discover read malformed counts")
		}
	})
}

func TestSalesforceSync(t *testing.T) {
	ctx := context.Background()
	table := Table{Name: "Lead", Columns: []Column{{Name: "Id"}, {Name: "Company"}, {Name: "SystemModstamp"}}}
	leads := func(o *sfOrg, n int) {
		o.object("Lead", true, nil)
		for i := range n {
			o.records["Lead"] = append(o.records["Lead"], map[string]any{"Id": sfID("00Q", i+1), "Company": fmt.Sprintf("Co %d", i+1),
				"SystemModstamp": sfStamp(time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC))})
		}
	}
	t.Run("pages by Id to the end, through batches smaller than a page", func(t *testing.T) {
		o := newSFOrg(t)
		o.batch = 700
		leads(o, 4500)
		sink := &rowSink{}
		if _, err := sfKind(t, o.serve()).Sync(ctx, sfSource(), table, sink); err != nil {
			t.Fatal(err)
		}
		if len(sink.rows) != 4500 || sink.rows[4499]["Company"] != "Co 4500" || sink.rows[0]["attributes"] != nil {
			t.Fatalf("rows = %d, last = %v", len(sink.rows), sink.rows[len(sink.rows)-1])
		}
		want := []string{
			"SELECT Id,SystemModstamp,Company FROM Lead ORDER BY Id LIMIT 2000",
			"SELECT Id,SystemModstamp,Company FROM Lead WHERE Id > '00Q000000000002000' ORDER BY Id LIMIT 2000",
			"SELECT Id,SystemModstamp,Company FROM Lead WHERE Id > '00Q000000000004000' ORDER BY Id LIMIT 2000",
		}
		if !slices.Equal(o.queries, want) {
			t.Fatalf("queries = %q", o.queries)
		}
	})
	// A full page ends where the next begins; an empty next page ends the read.
	t.Run("ends on an empty page after a full one", func(t *testing.T) {
		o := newSFOrg(t)
		leads(o, 2000)
		sink := &rowSink{}
		if _, err := sfKind(t, o.serve()).Sync(ctx, sfSource(), table, sink); err != nil || len(sink.rows) != 2000 || len(o.queries) != 2 {
			t.Fatalf("Sync = %v, rows = %d, queries = %d", err, len(sink.rows), len(o.queries))
		}
	})
	t.Run("reads an empty object", func(t *testing.T) {
		o := newSFOrg(t)
		leads(o, 0)
		sink := &rowSink{}
		if _, err := sfKind(t, o.serve()).Sync(ctx, sfSource(), table, sink); err != nil || len(sink.rows) != 0 {
			t.Fatalf("Sync = %v, rows = %v", err, sink.rows)
		}
	})
	// Fields past one URL's budget are read by further queries of the page's
	// ids; a record one of them no longer finds was deleted mid-read.
	t.Run("reads a wide object in several queries a page", func(t *testing.T) {
		o := newSFOrg(t)
		columns := []Column{{Name: "Id"}}
		record := func(n int) map[string]any { return map[string]any{"Id": sfID("a01", n)} }
		var records []map[string]any
		for i := range 450 {
			records = append(records, record(i+1))
		}
		for i := range 400 {
			name := fmt.Sprintf("Field_%03d_%s__c", i, strings.Repeat("x", 30))
			columns = append(columns, Column{Name: name})
			for _, r := range records {
				r[name] = i
			}
		}
		o.object("Wide__c", true, nil, records...)
		gone := sfID("a01", 150)
		o.answer = func(r *http.Request) (int, string, bool) {
			q := r.URL.Query().Get("q")
			if strings.Contains(q, "Field_399") && strings.Contains(q, gone) {
				o.records["Wide__c"] = slices.DeleteFunc(o.records["Wide__c"], func(r map[string]any) bool { return r["Id"] == gone })
			}
			return 0, "", false
		}
		sink := &rowSink{}
		if _, err := sfKind(t, o.serve()).Sync(ctx, sfSource(), Table{Name: "Wide__c", Columns: columns}, sink); err != nil {
			t.Fatal(err)
		}
		if len(sink.rows) != 449 || len(sink.rows[0]) != 401 || sink.rows[0]["Field_399_"+strings.Repeat("x", 30)+"__c"] != float64(399) {
			t.Fatalf("rows = %d, first has %d columns", len(sink.rows), len(sink.rows[0]))
		}
		for _, q := range o.queries {
			if len(url.Values{"q": {q}}.Encode()) > 16_000 {
				t.Fatalf("a query's URL is %d bytes", len(q))
			}
		}
		if !strings.HasSuffix(o.queries[0], "ORDER BY Id LIMIT 200") || len(o.queries) != 3*3 {
			t.Fatalf("queries = %d, first %q", len(o.queries), o.queries[0][len(o.queries[0])-40:])
		}
	})
	for name, body := range map[string]string{
		"a page that isn't JSON":            `<html>`,
		"a page without done":               `{"records":[]}`,
		"more without a next page":          `{"done":false,"records":[]}`,
		"a next page elsewhere":             `{"done":false,"records":[],"nextRecordsUrl":"https://evil.example/services/data/v62.0/query/x"}`,
		"a record without an Id":            `{"done":true,"records":[{"Company":"Acme"}]}`,
		"a record with a bad Id":            `{"done":true,"records":[{"Id":"001' OR Id != '"}]}`,
		"more records than a page asks for": `{"done":true,"records":[` + strings.Repeat(`{"Id":"00Q000000000000001"},`, 2000) + `{"Id":"00Q000000000000002"}]}`,
	} {
		t.Run("fails "+name, func(t *testing.T) {
			o := newSFOrg(t)
			leads(o, 1)
			o.answer = func(r *http.Request) (int, string, bool) {
				return http.StatusOK, body, r.URL.Path == "/services/data/v62.0/query"
			}
			sink := &rowSink{}
			if _, err := sfKind(t, o.serve()).Sync(ctx, sfSource(), table, sink); err == nil || len(sink.rows) != 0 {
				t.Fatalf("Sync = %v, rows = %v", err, sink.rows)
			}
		})
	}
	t.Run("fails a page that ends where the one before did", func(t *testing.T) {
		o := newSFOrg(t)
		page := `{"done":true,"records":[` + strings.Repeat(`{"Id":"00Q000000000000001"},`, 1999) + `{"Id":"00Q000000000000001"}]}`
		o.answer = func(r *http.Request) (int, string, bool) {
			return http.StatusOK, page, r.URL.Path == "/services/data/v62.0/query"
		}
		if _, err := sfKind(t, o.serve()).Sync(ctx, sfSource(), table, &rowSink{}); err == nil || !strings.Contains(err.Error(), "ends where") {
			t.Fatalf("Sync error = %v", err)
		}
	})
	// query leaves out a task or event Salesforce archived (a year past),
	// and a full read through it would drop them from the table: one that
	// archives is read through queryAll, which returns them, without the
	// deleted ones it returns besides.
	t.Run("reads an object that archives through queryAll, without its deleted records", func(t *testing.T) {
		o := newSFOrg(t)
		o.batch = 700
		o.object("Task", true, nil)
		for i := range 2003 {
			o.records["Task"] = append(o.records["Task"], map[string]any{"Id": sfID("00T", i+1), "Subject": fmt.Sprintf("Call %d", i+1),
				"IsArchived": i%2 == 0, "IsDeleted": i == 2002, "SystemModstamp": sfStamp(time.Date(2024, 1, 2, 10, 0, 0, 0, time.UTC))})
		}
		task := Table{Name: "Task", Columns: []Column{{Name: "Id"}, {Name: "Subject"}, {Name: "IsArchived"}, {Name: "IsDeleted"},
			{Name: "SystemModstamp"}}}
		sink := &rowSink{}
		if _, err := sfKind(t, o.serve()).Sync(ctx, sfSource(), task, sink); err != nil {
			t.Fatal(err)
		}
		if len(sink.rows) != 2002 || sink.rows[0]["IsArchived"] != true || sink.rows[2001]["Subject"] != "Call 2002" {
			t.Fatalf("rows = %d, first %v", len(sink.rows), sink.rows[0])
		}
		want := []string{
			"ALL SELECT Id,SystemModstamp,Subject,IsArchived,IsDeleted FROM Task WHERE IsDeleted = false ORDER BY Id LIMIT 2000",
			"ALL SELECT Id,SystemModstamp,Subject,IsArchived,IsDeleted FROM Task WHERE IsDeleted = false AND Id > '00T000000000002000' ORDER BY Id LIMIT 2000",
		}
		if !slices.Equal(o.queries, want) {
			t.Fatalf("queries = %q", o.queries)
		}

		// A wide one reads its other fields through queryAll too.
		o.queries = nil
		wide := task
		for i := range 400 {
			wide.Columns = append(wide.Columns, Column{Name: fmt.Sprintf("Field_%03d_%s__c", i, strings.Repeat("x", 30))})
		}
		sink = &rowSink{}
		if _, err := sfKind(t, o.serve()).Sync(ctx, sfSource(), wide, sink); err != nil || len(sink.rows) != 2002 {
			t.Fatalf("Sync = %v, rows = %d", err, len(sink.rows))
		}
		for _, q := range o.queries {
			if !strings.HasPrefix(q, "ALL ") || !strings.Contains(q, " WHERE IsDeleted = false") {
				t.Fatalf("query = %.120s", q)
			}
		}
	})
	t.Run("fails settings it never stored", func(t *testing.T) {
		if _, err := sfKind(t, "").Sync(ctx, Source{Settings: json.RawMessage(`{}`)}, table, &rowSink{}); err == nil {
			t.Fatal("Sync read settings without an org")
		}
	})
}

// A query may run 120 seconds before Salesforce answers: a client that
// gave up sooner would fail the sync and start it again from scratch.
func TestSalesforceTimeout(t *testing.T) {
	k := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}), "salesforce").(*salesforceKind)
	if k.http.Timeout <= 120*time.Second || k.http.CheckRedirect == nil {
		t.Fatalf("timeout = %s, redirects followed = %t", k.http.Timeout, k.http.CheckRedirect == nil)
	}
}

func TestSalesforceChunks(t *testing.T) {
	if got := salesforceChunks([]Column{{Name: "Name"}, {Name: "Id"}}); fmt.Sprint(got) != "[[Id Name]]" {
		t.Fatalf("chunks = %v", got)
	}
	var columns []Column
	for i := range 1000 {
		columns = append(columns, Column{Name: fmt.Sprintf("F%04d__c", i)})
	}
	columns = append(columns, Column{Name: "SystemModstamp"}, Column{Name: "Id"})
	chunks := salesforceChunks(columns)
	seen := 0
	for i, chunk := range chunks {
		if len(strings.Join(chunk, ",")) > salesforceFieldBudget || chunk[0] != "Id" || i == 0 && chunk[1] != "SystemModstamp" {
			t.Fatalf("chunk %d = %v", i, chunk[:2])
		}
		seen += len(chunk) - 1
	}
	if len(chunks) != 2 || seen != 1001 {
		t.Fatalf("%d chunks hold %d fields", len(chunks), seen)
	}
}
