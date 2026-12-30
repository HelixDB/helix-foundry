package connector

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"github.com/helixdb/helix-foundry/backend/config"
)

// hsToken is a token in the shape Prepare takes, built here so no scanner
// takes the fixture for a real one.
var hsToken = "pat-" + "na1-" + "test0000-0000-0000-0000-00000000abcd"

// hsPortal is the fake account's id.
const hsPortal = "4242"

// hsAPI is a path of HubSpot's API at the version the kind reads.
func hsAPI(parts ...string) string {
	switch parts[0] {
	case "objects", "properties", "associations", "owners", "pipelines":
		return "/crm/" + parts[0] + "/" + hubspotVersion + strings.TrimSuffix("/"+strings.Join(parts[1:], "/"), "/")
	case "schemas":
		return "/crm-object-schemas/" + hubspotVersion + "/schemas"
	}
	return "/account-info/" + hubspotVersion + "/details"
}

// hsRec is one record of the fake account.
type hsRec struct {
	id, created, archivedAt string
	props                   map[string]string
}

// hsObject is one object of the fake account: its property catalogue, and
// its records and archived records in id order.
type hsObject struct {
	props    []map[string]any
	records  []hsRec
	archived []hsRec
	// noBin refuses to list archived records, as HubSpot does meetings.
	noBin bool
}

// hsAccount is a fake HubSpot account: it answers what the kind asks with
// HubSpot's shapes, paging, caps and errors.
type hsAccount struct {
	t  *testing.T
	mu sync.Mutex
	// token is the one the account takes, hsToken unless a test signs in;
	// expires, when above 0, counts down the requests before it runs out,
	// as a signed-in token does 30 minutes on, and next takes its place.
	token, next string
	expires     int
	rejected    int
	// header is sent with every answer but a search's, as HubSpot sends its
	// rate-limit headers.
	header  http.Header
	objects map[string]*hsObject
	// assoc are each pair's associations, by from and to object and from id.
	assoc map[[2]string]map[string][]hsLink
	// schemas is the schemas' answer; owners and pipelines as HubSpot gives them.
	schemas   string
	owners    []string
	archOwner []string
	pipelines map[string]string
	// denied refuses each path (no query) with 403 MISSING_SCOPES naming scopes.
	denied map[string][]string
	// limited answers the next n requests with a 10-second 429; daily
	// answers every request with the daily limit's.
	limited int
	daily   bool
	// paths are the requests, method and path; searches each search's
	// filters; afterSearch, when set, runs after each search is answered.
	paths       []string
	searches    []string
	afterSearch func(n int)
}

// hsLink is one association of a record.
type hsLink struct {
	to     string
	typeID int
	label  string
	// category is the type's, HUBSPOT_DEFINED when empty; "omit" leaves
	// it out of the answer.
	category string
}

func newHSAccount(t *testing.T) *hsAccount {
	return &hsAccount{t: t, token: hsToken, objects: map[string]*hsObject{}, assoc: map[[2]string]map[string][]hsLink{},
		schemas: `{"results":[]}`, pipelines: map[string]string{}, denied: map[string][]string{}}
}

// object adds an object with props (name and type) and its records.
func (a *hsAccount) object(api string, props map[string]string, records ...hsRec) *hsObject {
	o := &hsObject{records: records}
	for _, name := range slices.Sorted(maps.Keys(props)) {
		o.props = append(o.props, map[string]any{"name": name, "type": props[name]})
	}
	a.objects[api] = o
	return o
}

func (a *hsAccount) link(from, to, fromID string, links ...hsLink) {
	key := [2]string{from, to}
	if a.assoc[key] == nil {
		a.assoc[key] = map[string][]hsLink{}
	}
	a.assoc[key][fromID] = append(a.assoc[key][fromID], links...)
}

func (r hsRec) json(props []string) map[string]any {
	values := map[string]any{"hs_object_id": r.id}
	for _, name := range props {
		if v, ok := r.props[name]; ok {
			values[name] = v
		} else {
			values[name] = nil
		}
	}
	out := map[string]any{"id": r.id, "properties": values, "createdAt": r.created, "updatedAt": r.created,
		"archived": r.archivedAt != ""}
	if r.archivedAt != "" {
		out["archivedAt"] = r.archivedAt
	}
	return out
}

func (a *hsAccount) serve() string {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.paths = append(a.paths, r.Method+" "+r.URL.Path)
		status, body := a.answer(r)
		if !strings.HasSuffix(r.URL.Path, "/search") {
			for name, values := range a.header {
				w.Header()[name] = values
			}
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	a.t.Cleanup(server.Close)
	return server.URL
}

func encodeHS(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func (a *hsAccount) answer(r *http.Request) (int, string) {
	if a.expires > 0 {
		if a.expires--; a.expires == 0 {
			a.token = a.next
		}
	}
	if r.Header.Get("Authorization") != "Bearer "+a.token {
		a.rejected++
		return http.StatusUnauthorized, `{"status":"error","category":"INVALID_AUTHENTICATION","message":"Authentication credentials not found."}`
	}
	if a.daily {
		return http.StatusTooManyRequests, `{"status":"error","message":"You have reached your daily limit.","errorType":"RATE_LIMIT","policyName":"DAILY"}`
	}
	if a.limited > 0 {
		a.limited--
		return http.StatusTooManyRequests, `{"status":"error","message":"You have reached your ten_secondly_rolling limit.","errorType":"RATE_LIMIT","policyName":"TEN_SECONDLY_ROLLING"}`
	}
	if scopes, ok := a.denied[r.URL.Path]; ok {
		return http.StatusForbidden, encodeHS(map[string]any{"status": "error", "category": "MISSING_SCOPES",
			"message": "This app hasn't been granted all required scopes to make this call.",
			"errors":  []any{map[string]any{"message": "One or more of the following scopes are required.", "context": map[string]any{"requiredGranularScopes": scopes}}}})
	}
	var body map[string]any
	if r.Method == http.MethodPost {
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &body); err != nil {
			a.t.Errorf("%s: body %s", r.URL.Path, raw)
		}
	}
	path := r.URL.Path
	q := r.URL.Query()
	switch {
	case path == hsAPI("account"):
		return http.StatusOK, `{"portalId":4242,"portalName":" Acme EU ","accountType":"STANDARD","timeZone":"UTC","uiDomain":"app-eu1.hubspot.com"}`
	case path == hsAPI("schemas"):
		return http.StatusOK, a.schemas
	case path == hsAPI("owners"):
		owners := a.owners
		if q.Get("archived") == "true" {
			owners = a.archOwner
		}
		start, _ := strconv.Atoi(cmp.Or(q.Get("after"), "0"))
		end := min(start+1, len(owners)) // a page of one, to follow paging
		page := `{"results":[` + strings.Join(owners[start:end], ",") + `]`
		if end < len(owners) {
			page += fmt.Sprintf(`,"paging":{"next":{"after":"%d"}}`, end)
		}
		return http.StatusOK, page + "}"
	case strings.HasPrefix(path, hsAPI("pipelines")+"/"):
		return http.StatusOK, cmp.Or(a.pipelines[strings.TrimPrefix(path, hsAPI("pipelines")+"/")], `{"results":[]}`)
	case strings.HasPrefix(path, hsAPI("properties")+"/"):
		o, ok := a.objects[strings.TrimPrefix(path, hsAPI("properties")+"/")]
		if !ok {
			return http.StatusNotFound, `{"status":"error","category":"OBJECT_NOT_FOUND","message":"Unable to infer object type"}`
		}
		return http.StatusOK, encodeHS(map[string]any{"results": o.props})
	case strings.HasPrefix(path, hsAPI("associations")+"/"):
		parts := strings.Split(strings.TrimPrefix(path, hsAPI("associations")+"/"), "/")
		return a.associations([2]string{parts[0], parts[1]}, body)
	case strings.HasPrefix(path, hsAPI("objects")+"/"):
		parts := strings.Split(strings.TrimPrefix(path, hsAPI("objects")+"/"), "/")
		o, ok := a.objects[parts[0]]
		if !ok {
			return http.StatusNotFound, `{"status":"error","category":"OBJECT_NOT_FOUND","message":"Unable to infer object type"}`
		}
		switch {
		case len(parts) == 1 && r.Method == http.MethodGet:
			return a.list(o, q)
		case len(parts) == 3 && parts[1] == "batch" && parts[2] == "read":
			return a.batchRead(o, body)
		case len(parts) == 2 && parts[1] == "search":
			a.searches = append(a.searches, encodeHS(body["filterGroups"]))
			status, out := a.search(o, body)
			if a.afterSearch != nil {
				a.afterSearch(len(a.searches))
			}
			return status, out
		}
	}
	a.t.Errorf("unexpected request %s %s", r.Method, r.URL)
	return http.StatusNotFound, `{}`
}

func (a *hsAccount) list(o *hsObject, q map[string][]string) (int, string) {
	records := o.records
	if first(q["archived"]) == "true" {
		if o.noBin {
			return http.StatusBadRequest, `{"status":"error","message":"Paging through deleted objects is not yet supported for object type 0-47 (MEETING_EVENT)","category":"VALIDATION_ERROR"}`
		}
		records = o.archived
	}
	limit, _ := strconv.Atoi(first(q["limit"]))
	if limit < 1 || limit > 100 {
		return http.StatusBadRequest, `{"status":"error","category":"VALIDATION_ERROR","message":"bad limit"}`
	}
	start, _ := strconv.Atoi(cmp.Or(first(q["after"]), "0"))
	end := min(start+limit, len(records))
	results := []any{}
	for _, r := range records[start:end] {
		results = append(results, r.json(nil))
	}
	page := map[string]any{"results": results}
	if end < len(records) {
		page["paging"] = map[string]any{"next": map[string]any{"after": strconv.Itoa(end)}}
	}
	return http.StatusOK, encodeHS(page)
}

func first(v []string) string {
	if len(v) == 0 {
		return ""
	}
	return v[0]
}

func hsStrings(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

func (a *hsAccount) batchRead(o *hsObject, body map[string]any) (int, string) {
	inputs := body["inputs"].([]any)
	if len(inputs) > 100 {
		return http.StatusBadRequest, `{"status":"error","category":"VALIDATION_ERROR","message":"too many inputs"}`
	}
	props := hsStrings(body["properties"])
	results, missing := []any{}, 0
	// HubSpot answers in no particular order: backwards here.
	for i := len(inputs) - 1; i >= 0; i-- {
		id := inputs[i].(map[string]any)["id"].(string)
		j := slices.IndexFunc(o.records, func(r hsRec) bool { return r.id == id })
		if j < 0 {
			missing++
			continue
		}
		results = append(results, o.records[j].json(props))
	}
	if missing > 0 {
		return http.StatusMultiStatus, encodeHS(map[string]any{"status": "COMPLETE", "results": results, "numErrors": missing,
			"errors": []any{map[string]any{"status": "error", "category": "OBJECT_NOT_FOUND"}}})
	}
	return http.StatusOK, encodeHS(map[string]any{"status": "COMPLETE", "results": results})
}

// hsNumber is a property's value as a search compares it: a time's
// milliseconds, or the number.
func hsNumber(v string) int64 {
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		return n
	}
	return hubspotTime(v).UnixMilli()
}

func (a *hsAccount) search(o *hsObject, body map[string]any) (int, string) {
	if len(encodeHS(body)) > 3000 {
		return http.StatusBadRequest, `{"status":"error","category":"VALIDATION_ERROR","message":"body too long"}`
	}
	groups := body["filterGroups"].([]any)
	filters := groups[0].(map[string]any)["filters"].([]any)
	value := func(r hsRec, name string) int64 {
		if name == "hs_object_id" {
			n, _ := strconv.ParseInt(r.id, 10, 64)
			return n
		}
		return hsNumber(r.props[name])
	}
	var found []hsRec
	for _, r := range o.records {
		ok := true
		for _, f := range filters {
			f := f.(map[string]any)
			v, want := value(r, f["propertyName"].(string)), hsNumber(f["value"].(string))
			switch f["operator"] {
			case "GTE":
				ok = ok && v >= want
			case "GT":
				ok = ok && v > want
			case "EQ":
				ok = ok && v == want
			default:
				a.t.Errorf("search operator %v", f["operator"])
			}
		}
		if ok {
			found = append(found, r)
		}
	}
	sort := body["sorts"].([]any)[0].(map[string]any)["propertyName"].(string)
	slices.SortStableFunc(found, func(x, y hsRec) int { return cmp.Compare(value(x, sort), value(y, sort)) })
	// The kind pages by key: an offset skips records that move meanwhile.
	if body["after"] != nil {
		a.t.Errorf("a search paged by offset: %v", body["after"])
		return http.StatusBadRequest, `{"status":"error","category":"VALIDATION_ERROR","message":"paged by offset"}`
	}
	after := 0
	limit := int(body["limit"].(float64))
	end := min(after+limit, len(found))
	results := []any{}
	for _, r := range found[after:end] {
		results = append(results, r.json(hsStrings(body["properties"])))
	}
	page := map[string]any{"total": len(found), "results": results}
	if end < len(found) {
		page["paging"] = map[string]any{"next": map[string]any{"after": strconv.Itoa(end)}}
	}
	return http.StatusOK, encodeHS(page)
}

// associations answers a batch read, two associations a page per record.
func (a *hsAccount) associations(pair [2]string, body map[string]any) (int, string) {
	inputs := body["inputs"].([]any)
	if len(inputs) > 1000 {
		return http.StatusBadRequest, `{"status":"error","category":"VALIDATION_ERROR","message":"too many inputs"}`
	}
	results := []any{}
	for _, in := range inputs {
		in := in.(map[string]any)
		id := in["id"].(string)
		start := 0
		if after, ok := in["after"].(string); ok {
			start, _ = strconv.Atoi(after)
		}
		links := a.assoc[pair][id]
		end := min(start+2, len(links))
		to := []any{}
		for _, l := range links[start:end] {
			var label any
			if l.label != "" {
				label = l.label
			}
			n, _ := strconv.ParseInt(l.to, 10, 64)
			typ := map[string]any{"category": cmp.Or(l.category, "HUBSPOT_DEFINED"), "typeId": l.typeID, "label": label}
			if l.category == "omit" {
				delete(typ, "category")
			}
			to = append(to, map[string]any{"toObjectId": n, "associationTypes": []any{typ}})
		}
		fromID, _ := strconv.ParseInt(id, 10, 64)
		result := map[string]any{"from": map[string]any{"id": strconv.FormatInt(fromID, 10)}, "to": to}
		if end < len(links) {
			result["paging"] = map[string]any{"next": map[string]any{"after": strconv.Itoa(end)}}
		}
		results = append(results, result)
	}
	return http.StatusOK, encodeHS(map[string]any{"status": "COMPLETE", "results": results})
}

// hsNoPace lifts the kind's pacing and retry waits for a test.
func hsNoPace(t *testing.T) {
	t.Helper()
	noBackoff(t)
	pace, search := hubspotPace, hubspotSearchPace
	hubspotPace, hubspotSearchPace = rate.Inf, rate.Inf
	t.Cleanup(func() { hubspotPace, hubspotSearchPace = pace, search })
}

func hsKind(t *testing.T, url string) *hubspotKind {
	t.Helper()
	hsNoPace(t)
	return kindOf(t, NewCatalog(Endpoints{HubSpot: url}, Guard{AllowPrivate: true}, S3Options{}, EventsOptions{}), "hubspot").(*hubspotKind)
}

func hsSource() Source { return Source{Secret: hsToken, Settings: json.RawMessage(`{}`)} }

// hsCRM is a small account: contacts, companies, a deal, notes and the
// associations between them, owners and pipelines.
func hsCRM(t *testing.T) *hsAccount {
	a := newHSAccount(t)
	a.object("contacts", map[string]string{"firstname": "string", "lastname": "string", "email": "string",
		"num_notes": "number", "hs_is_unworked": "bool", "lastmodifieddate": "datetime", "hubspot_owner_id": "enumeration"},
		hsRec{id: "101", created: "2026-01-01T00:00:00Z", props: map[string]string{"firstname": "Ada", "lastname": "Lovelace",
			"email": "ada@acme.test", "num_notes": "3", "hs_is_unworked": "false", "lastmodifieddate": "2026-02-01T00:00:00.000Z",
			"hubspot_owner_id": "7"}},
		hsRec{id: "102", created: "2026-01-02T00:00:00Z", props: map[string]string{"firstname": "Grace", "email": "grace@acme.test",
			"num_notes": "", "hs_is_unworked": "true", "lastmodifieddate": "2026-02-02T00:00:00.000Z"}},
		hsRec{id: "103", created: "2026-01-03T00:00:00Z", props: map[string]string{"email": "alan@acme.test", "num_notes": "n/a"}})
	a.objects["contacts"].props = append(a.objects["contacts"].props,
		map[string]any{"name": "hs_ssn", "type": "string", "dataSensitivity": "highly_sensitive"},
		map[string]any{"name": "id", "type": "string"})
	a.object("companies", map[string]string{"name": "string", "domain": "string", "hs_lastmodifieddate": "datetime"},
		hsRec{id: "201", created: "2026-01-01T00:00:00Z", props: map[string]string{"name": "Acme [EU]", "domain": "acme.test"}})
	a.object("deals", map[string]string{"dealname": "string", "amount": "number", "pipeline": "enumeration", "dealstage": "enumeration"},
		hsRec{id: "301", created: "2026-01-05T00:00:00Z", props: map[string]string{"dealname": "Renewal", "amount": "1500.00"}})
	a.object("tickets", map[string]string{"subject": "string"})
	a.object("notes", map[string]string{"hs_note_body": "string", "hs_timestamp": "datetime", "hubspot_owner_id": "enumeration",
		"hs_lastmodifieddate": "datetime"},
		hsRec{id: "401", created: "2026-03-01T00:00:00Z", props: map[string]string{
			"hs_note_body": "<p>Call went <strong>well</strong>.</p><ul><li>Renewal in May</li></ul><img src=\"https://x.test/a.png\">",
			"hs_timestamp": "2026-03-01T10:00:00.000Z", "hubspot_owner_id": "7"}},
		hsRec{id: "402", created: "2026-03-02T00:00:00Z", props: map[string]string{"hs_note_body": "  ", "hs_timestamp": "2026-03-02T10:00:00.000Z"}},
		hsRec{id: "403", created: "2026-03-03T00:00:00Z", props: map[string]string{"hs_note_body": "<h2>Pricing</h2><p>Asked for 10%.</p>"}})
	for _, api := range []string{"tasks", "emails", "calls", "meetings", "products", "line_items", "quotes"} {
		a.object(api, map[string]string{"hs_timestamp": "datetime"})
	}
	a.link("contacts", "companies", "101", hsLink{"201", 279, "", ""}, hsLink{"201", 1, "Primary", ""})
	a.link("contacts", "companies", "102", hsLink{"201", 279, "", ""})
	a.link("deals", "contacts", "301", hsLink{"101", 3, "", ""}, hsLink{"102", 3, "", ""}, hsLink{"103", 3, "", ""},
		hsLink{"103", 3, "Decision maker", "USER_DEFINED"})
	a.link("notes", "contacts", "401", hsLink{"101", 202, "", ""})
	a.link("notes", "companies", "401", hsLink{"201", 190, "", ""})
	a.link("notes", "deals", "403", hsLink{"301", 214, "", ""})
	a.owners = []string{`{"id":"7","email":"oat@acme.test","firstName":"Oat","lastName":"Benson","userId":11,"archived":false,` +
		`"teams":[{"id":"1","name":"Sales","primary":true}],"createdAt":"2025-01-01T00:00:00Z","updatedAt":"2025-02-01T00:00:00Z"}`,
		`{"id":"8","email":"raisin@acme.test","archived":false}`}
	a.archOwner = []string{`{"id":"9","email":"gone@acme.test","firstName":"Gone","archived":true}`}
	a.pipelines["deals"] = `{"results":[{"id":"default","label":"Sales","displayOrder":0,"archived":false,"createdAt":"2025-01-01T00:00:00Z",` +
		`"stages":[{"id":"appointmentscheduled","label":"Appointment","displayOrder":0,"archived":false,"metadata":{"probability":"0.2","isClosed":"false"}},` +
		`{"id":"closedwon","label":"Won","displayOrder":1,"archived":false,"metadata":{"probability":"1.0","isClosed":"true"}}]}]}`
	a.pipelines["tickets"] = `{"results":[{"id":"0","label":"Support","displayOrder":0,"archived":false,` +
		`"stages":[{"id":"1","label":"New","displayOrder":0,"archived":false,"metadata":{"ticketState":"OPEN"}}]}]}`
	return a
}

func TestHubSpotPrepare(t *testing.T) {
	k := kindOf(t, catalogFor("http://unused"), "hubspot")
	if got, err := k.Prepare(Source{Secret: " " + hsToken + "\n"}); err != nil || string(got) != `{}` {
		t.Fatalf("Prepare = %s, %v", got, err)
	}
	if hint := k.Hint(" " + hsToken + " "); hint != "…abcd" {
		t.Fatalf("Hint = %q", hint)
	}
	var invalidErr *InvalidError
	for _, bad := range []string{"", "pat-na1-short", strings.Replace(hsToken, "pat-", "pak-", 1), hsToken + "0",
		strings.Replace(hsToken, "na1", "NA1", 1), strings.Replace(hsToken, "test0000", "test 000", 1)} {
		if _, err := k.Prepare(Source{Secret: bad}); !errors.As(err, &invalidErr) || !strings.Contains(invalidErr.Message, "pat-") {
			t.Errorf("Prepare(%q) = %v", bad, err)
		}
	}
	if _, err := k.Prepare(Source{Secret: strings.Replace(hsToken, "na1", "eu1", 1)}); err != nil {
		t.Fatalf("an EU token: %v", err)
	}
	if _, err := k.Prepare(Source{Secret: hsToken, Settings: json.RawMessage(`{"portal":"1"}`)}); !errors.As(err, &invalidErr) {
		t.Fatalf("settings = %v", err)
	}
	if k.(DocumentKind).Streams(Source{})[0].Name != "notes" || len(k.(DocumentKind).Streams(Source{})) != 4 {
		t.Fatal("streams")
	}
}

func TestHubSpotDiscover(t *testing.T) {
	ctx := context.Background()

	t.Run("lists each object's properties as columns, its owners, pipelines and associations", func(t *testing.T) {
		a := hsCRM(t)
		d, err := hsKind(t, a.serve()).Discover(ctx, hsSource())
		if err != nil {
			t.Fatal(err)
		}
		names := tableNames(d)
		if !slices.Equal(names[:15], []string{"contacts", "companies", "deals", "tickets", "tasks", "notes", "emails", "calls", "meetings",
			"products", "line_items", "quotes", "owners", "pipelines", "pipeline_stages"}) || len(names) != 15+len(hubspotPairs) || len(d.Unavailable) != 0 {
			t.Fatalf("tables = %v, unavailable = %v", names, d.Unavailable)
		}
		contacts := findTable(t, d, "contacts")
		// Sensitive properties and one named as a fixed column are left out;
		// numbers and booleans are typed.
		want := []Column{{Name: "id", Type: "string"}, {Name: "created_at", Type: "string", Nullable: true},
			{Name: "updated_at", Type: "string", Nullable: true}, {Name: "email", Type: "string", Nullable: true},
			{Name: "firstname", Type: "string", Nullable: true}, {Name: "hs_is_unworked", Type: "boolean", Nullable: true},
			{Name: "hubspot_owner_id", Type: "string", Nullable: true}, {Name: "lastmodifieddate", Type: "string", Nullable: true},
			{Name: "lastname", Type: "string", Nullable: true}, {Name: "num_notes", Type: "number", Nullable: true}}
		if !reflect.DeepEqual(contacts.Columns, want) || !slices.Equal(contacts.PrimaryKey, []string{"id"}) || !contacts.Dense ||
			!slices.Equal(contacts.ForeignKeys, []ForeignKey{foreignKey("hubspot_owner_id", "owners", "id")}) {
			t.Fatalf("contacts = %+v", contacts)
		}
		// A test previews each object's first rows, typed as its columns.
		if len(contacts.Preview) != 3 || !strings.Contains(string(contacts.Preview[0]), `"num_notes":3`) ||
			!strings.Contains(string(contacts.Preview[1]), `"hs_is_unworked":true`) || !strings.Contains(string(contacts.Preview[2]), `"num_notes":null`) {
			t.Fatalf("preview = %s", contacts.Preview)
		}
		pair := findTable(t, d, "deal_contacts")
		if !slices.Equal(pair.PrimaryKey, []string{"deal_id", "contact_id", "category", "type_id"}) ||
			!slices.Equal(pair.ForeignKeys, []ForeignKey{foreignKey("deal_id", "deals", "id"), foreignKey("contact_id", "contacts", "id")}) {
			t.Fatalf("deal_contacts = %+v", pair)
		}
		if self := findTable(t, d, "company_companies"); !slices.Equal(self.PrimaryKey, []string{"company_id", "associated_company_id", "category", "type_id"}) {
			t.Fatalf("company_companies = %+v", self)
		}
		for _, name := range []string{"note_contacts", "email_tickets", "call_deals", "meeting_companies", "task_tickets", "quote_line_items"} {
			findTable(t, d, name)
		}
	})
	t.Run("a sync's discovery previews nothing", func(t *testing.T) {
		a := hsCRM(t)
		src := hsSource()
		src.ForSync = true
		d, err := hsKind(t, a.serve()).Discover(ctx, src)
		if err != nil {
			t.Fatal(err)
		}
		if p := findTable(t, d, "contacts").Preview; p != nil {
			t.Fatalf("preview = %s", p)
		}
		if slices.Contains(a.paths, "POST "+hsAPI("objects", "contacts", "batch", "read")) {
			t.Fatal("read records for no preview")
		}
	})
	t.Run("a table the token's scopes can't read is unavailable, naming the scope", func(t *testing.T) {
		a := hsCRM(t)
		a.denied[hsAPI("properties", "quotes")] = []string{"crm.objects.quotes.read", "crm.schemas.quotes.read"}
		// HubSpot names scopes any one of which would do: the one expected, else the first.
		a.denied[hsAPI("objects", "emails")] = []string{"crm.objects.emails.read", "sales-email-read"}
		a.denied[hsAPI("objects", "tickets")] = []string{"tickets"}
		a.denied[hsAPI("owners")] = []string{"crm.objects.owners.read"}
		a.denied[hsAPI("pipelines", "deals")] = []string{"crm.objects.deals.read"}
		d, err := hsKind(t, a.serve()).Discover(ctx, hsSource())
		if err != nil {
			t.Fatal(err)
		}
		why := map[string]string{}
		for _, u := range d.Unavailable {
			why[u.Name] = u.Reason
		}
		if why["quotes"] != "the token lacks the crm.objects.quotes.read scope" || why["emails"] != "the token lacks the sales-email-read scope" ||
			why["tickets"] != "the token lacks the tickets scope" || why["owners"] != "the token lacks the crm.objects.owners.read scope" ||
			why["ticket_contacts"] != "the tickets table can't be read: the token lacks the tickets scope" ||
			why["quote_deals"] != "the quotes table can't be read: the token lacks the crm.objects.quotes.read scope" ||
			why["email_contacts"] == "" || why["deal_contacts"] != "" {
			t.Fatalf("unavailable = %v", why)
		}
		// Ticket pipelines are readable, so the pipelines are.
		findTable(t, d, "pipeline_stages")
		if fks := findTable(t, d, "contacts").ForeignKeys; fks != nil {
			t.Fatalf("a key into owners it can't read: %v", fks)
		}
	})
	t.Run("lists custom objects from their schemas, a table each, with their associations", func(t *testing.T) {
		a := hsCRM(t)
		a.schemas = `{"results":[` +
			`{"id":"1","objectTypeId":"2-7","name":"pets","labels":{"singular":"Pet","plural":"Pets"},"primaryDisplayProperty":"pet_name",` +
			`"associations":[{"fromObjectTypeId":"2-7","toObjectTypeId":"0-1"},{"fromObjectTypeId":"0-1","toObjectTypeId":"2-7"},` +
			`{"fromObjectTypeId":"2-7","toObjectTypeId":"2-8"},{"fromObjectTypeId":"2-7","toObjectTypeId":"0-999"}]},` +
			`{"id":"2","objectTypeId":"2-8","name":"deals","labels":{"singular":"Deal"},` +
			`"associations":[{"fromObjectTypeId":"2-8","toObjectTypeId":"2-7"},{"fromObjectTypeId":"2-8","toObjectTypeId":"0-1"}]},` +
			`{"id":"3","objectTypeId":"2-9","name":"old","archived":true},` +
			`{"id":"4","objectTypeId":"2-10","name":"animals","labels":{"singular":"Pet"},` +
			`"associations":[{"fromObjectTypeId":"2-10","toObjectTypeId":"2-7"}]}]}`
		a.object("2-7", map[string]string{"pet_name": "string"}, hsRec{id: "901", created: "2026-01-01T00:00:00Z", props: map[string]string{"pet_name": "Rex"}})
		a.object("2-8", map[string]string{"size": "number"})
		a.object("2-10", map[string]string{"kind": "string"})
		d, err := hsKind(t, a.serve()).Discover(ctx, hsSource())
		if err != nil {
			t.Fatal(err)
		}
		pets := findTable(t, d, "pets")
		if len(pets.Preview) != 1 || !strings.Contains(string(pets.Preview[0]), `"pet_name":"Rex"`) {
			t.Fatalf("pets = %+v", pets)
		}
		// A custom object never takes a fixed table's name.
		findTable(t, d, "deals_2_8")
		pair := findTable(t, d, "pet_contacts")
		if !slices.Equal(pair.PrimaryKey, []string{"pet_id", "contact_id", "category", "type_id"}) {
			t.Fatalf("pet_contacts = %+v", pair)
		}
		findTable(t, d, "pet_deals_2_8")
		// A custom pair whose name a fixed one has is named by its types.
		if p := findTable(t, d, "deal_contacts_2_8_0_1"); !slices.Equal(p.PrimaryKey, []string{"deal_id", "contact_id", "category", "type_id"}) ||
			p.ForeignKeys[0] != foreignKey("deal_id", "deals_2_8", "id") {
			t.Fatalf("deal_contacts_2_8_0_1 = %+v", p)
		}
		if p := findTable(t, d, "deal_contacts"); p.ForeignKeys[0] != foreignKey("deal_id", "deals", "id") {
			t.Fatalf("deal_contacts = %+v", p)
		}
		// Two objects with one singular keep both ends of their pairs apart.
		if p := findTable(t, d, "pet_pets"); !slices.Equal(p.PrimaryKey, []string{"pet_id", "associated_pet_id", "category", "type_id"}) {
			t.Fatalf("pet_pets = %+v", p)
		}
		if n := strings.Count(strings.Join(a.paths, "\n"), "GET "+hsAPI("schemas")); n != 1 {
			t.Fatalf("%d reads of the schemas", n)
		}
		for _, name := range tableNames(d) {
			if strings.HasPrefix(name, "deal_pets") || name == "old" {
				t.Fatalf("listed %s", name)
			}
		}
	})
	t.Run("names a custom pair it can't name apart unavailable", func(t *testing.T) {
		a := hsCRM(t)
		a.schemas = `{"results":[{"objectTypeId":"2-8","name":"deals","labels":{"singular":"Deal"},` +
			`"associations":[{"fromObjectTypeId":"2-8","toObjectTypeId":"0-1"}]},` +
			`{"objectTypeId":"2-11","name":"deal_contacts_2_8_0_1","labels":{"singular":"Thing"}}]}`
		a.object("2-8", map[string]string{"size": "number"})
		a.object("2-11", map[string]string{"size": "number"})
		d, err := hsKind(t, a.serve()).Discover(ctx, hsSource())
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(d.Unavailable, Unavailable{Name: "associations of deals_2_8 to contacts",
			Reason: "another table already has the name deal_contacts_2_8_0_1"}) {
			t.Fatalf("unavailable = %v", d.Unavailable)
		}
	})
	t.Run("an account without custom objects says so", func(t *testing.T) {
		a := hsCRM(t)
		a.denied[hsAPI("schemas")] = []string{"crm.schemas.custom.read", "crm.objects.custom.read"}
		d, err := hsKind(t, a.serve()).Discover(ctx, hsSource())
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(d.Unavailable, Unavailable{Name: "custom objects",
			Reason: "the token lacks the crm.schemas.custom.read scope, or the account's plan has no custom objects"}) {
			t.Fatalf("unavailable = %v", d.Unavailable)
		}
	})
	t.Run("a rejected token is an AuthError", func(t *testing.T) {
		src := hsSource()
		src.Secret = strings.Replace(hsToken, "abcd", "ffff", 1)
		_, err := hsKind(t, hsCRM(t).serve()).Discover(ctx, src)
		var authErr *AuthError
		var refusedErr *RefusedError
		if !errors.As(err, &authErr) || !errors.As(err, &refusedErr) || !strings.Contains(refusedErr.Message, "HubSpot rejected this token") {
			t.Fatalf("Discover = %v", err)
		}
	})
	t.Run("a token that reads nothing is refused", func(t *testing.T) {
		a := hsCRM(t)
		for api := range a.objects {
			a.denied[hsAPI("properties", api)] = []string{"crm.objects." + api + ".read"}
		}
		a.denied[hsAPI("owners")] = []string{"crm.objects.owners.read"}
		a.denied[hsAPI("pipelines", "deals")] = []string{"crm.objects.deals.read"}
		a.denied[hsAPI("pipelines", "tickets")] = []string{"tickets"}
		_, err := hsKind(t, a.serve()).Discover(ctx, hsSource())
		var refusedErr *RefusedError
		if !errors.As(err, &refusedErr) || !strings.Contains(refusedErr.Message, "none of the read scopes") {
			t.Fatalf("Discover = %v", err)
		}
	})
}

// hsSync reads table, as discovered, into rows.
func hsSync(t *testing.T, k *hubspotKind, d Discovery, name string, docs DocumentWriter) []map[string]any {
	t.Helper()
	sink := &rowSink{}
	if _, err := k.SyncDocuments(context.Background(), hsSource(), findTable(t, d, name), sink, docs); err != nil {
		t.Fatalf("sync %s: %v", name, err)
	}
	return sink.rows
}

func hsDiscover(t *testing.T, k *hubspotKind) Discovery {
	t.Helper()
	src := hsSource()
	src.ForSync = true
	d, err := k.Discover(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestHubSpotSync(t *testing.T) {
	ctx := context.Background()

	t.Run("pages every record, reads its properties in batches, and types them", func(t *testing.T) {
		a := hsCRM(t)
		for i := range 150 {
			a.objects["companies"].records = append(a.objects["companies"].records,
				hsRec{id: strconv.Itoa(1000 + i), props: map[string]string{"name": fmt.Sprintf("Co %d", i)}})
		}
		k := hsKind(t, a.serve())
		d := hsDiscover(t, k)
		rows := hsSync(t, k, d, "contacts", noDocuments{})
		if len(rows) != 3 || rows[0]["id"] != "101" || rows[0]["num_notes"] != 3.0 || rows[0]["hs_is_unworked"] != false ||
			rows[0]["firstname"] != "Ada" || rows[1]["num_notes"] != nil || rows[1]["lastname"] != nil ||
			rows[2]["num_notes"] != nil || rows[0]["created_at"] != "2026-01-01T00:00:00Z" {
			t.Fatalf("rows = %v", rows)
		}
		if _, ok := rows[0]["hs_ssn"]; ok {
			t.Fatal("read a sensitive property")
		}
		// 151 companies: two list pages, two batch reads, kept in list order.
		a.paths = nil
		companies := hsSync(t, k, d, "companies", noDocuments{})
		if len(companies) != 151 || companies[0]["id"] != "201" || companies[150]["name"] != "Co 149" {
			t.Fatalf("companies = %d, %v", len(companies), companies[150])
		}
		count := func(path string) (n int) {
			for _, p := range a.paths {
				if p == path {
					n++
				}
			}
			return n
		}
		if count("GET "+hsAPI("objects", "companies")) != 2 || count("POST "+hsAPI("objects", "companies", "batch", "read")) != 2 {
			t.Fatalf("paths = %v", a.paths)
		}
	})
	t.Run("retries a rate limit of the 10-second window, not the daily one", func(t *testing.T) {
		a := hsCRM(t)
		k := hsKind(t, a.serve())
		d := hsDiscover(t, k)
		a.limited = 2
		if rows := hsSync(t, k, d, "deals", noDocuments{}); len(rows) != 1 || rows[0]["amount"] != 1500.0 {
			t.Fatalf("rows = %v", rows)
		}
		a.daily, a.paths = true, nil
		_, err := k.Sync(ctx, hsSource(), findTable(t, d, "deals"), &rowSink{})
		var refusedErr *RefusedError
		if !errors.As(err, &refusedErr) || !strings.Contains(refusedErr.Message, "daily API limit") || len(a.paths) != 1 {
			t.Fatalf("Sync = %v after %d requests", err, len(a.paths))
		}
	})
	t.Run("writes each association, following a record's pages", func(t *testing.T) {
		a := hsCRM(t)
		k := hsKind(t, a.serve())
		d := hsDiscover(t, k)
		rows := hsSync(t, k, d, "deal_contacts", noDocuments{})
		got := encodeHS(rows)
		want := `[{"category":"HUBSPOT_DEFINED","contact_id":"101","deal_id":"301","label":null,"type_id":3},` +
			`{"category":"HUBSPOT_DEFINED","contact_id":"102","deal_id":"301","label":null,"type_id":3},` +
			`{"category":"HUBSPOT_DEFINED","contact_id":"103","deal_id":"301","label":null,"type_id":3},` +
			`{"category":"USER_DEFINED","contact_id":"103","deal_id":"301","label":"Decision maker","type_id":3}]`
		if got != want {
			t.Fatalf("rows = %s", got)
		}
		if rows := hsSync(t, k, d, "contact_companies", noDocuments{}); len(rows) != 3 || rows[1]["label"] != "Primary" {
			t.Fatalf("contact_companies = %v", rows)
		}
	})
	t.Run("keys an association by its type's category and id, which a label may share with HubSpot's", func(t *testing.T) {
		a := hsCRM(t)
		k := hsKind(t, a.serve())
		d := hsDiscover(t, k)
		table := findTable(t, d, "deal_contacts")
		keys := map[string]bool{}
		for _, row := range hsSync(t, k, d, "deal_contacts", noDocuments{}) {
			var key []string
			for _, col := range table.PrimaryKey {
				key = append(key, fmt.Sprint(row[col]))
			}
			if keys[strings.Join(key, "|")] {
				t.Fatalf("two rows share the key %v", key)
			}
			keys[strings.Join(key, "|")] = true
		}
		if len(keys) != 4 {
			t.Fatalf("keys = %v", keys)
		}
		if i := slices.IndexFunc(table.Columns, func(c Column) bool { return c.Name == "category" }); i < 0 || table.Columns[i].Nullable {
			t.Fatalf("columns = %+v", table.Columns)
		}
	})
	t.Run("refuses an association type without a category", func(t *testing.T) {
		a := hsCRM(t)
		a.link("deals", "contacts", "301", hsLink{"104", 3, "", "omit"})
		k := hsKind(t, a.serve())
		d := hsDiscover(t, k)
		if _, err := k.Sync(ctx, hsSource(), findTable(t, d, "deal_contacts"), &rowSink{}); err == nil ||
			!strings.Contains(err.Error(), "without a category") {
			t.Fatalf("Sync = %v", err)
		}
	})
	t.Run("lists an object once for its table and every association table it is the from end of", func(t *testing.T) {
		a := hsCRM(t)
		a.schemas = `{"results":[{"objectTypeId":"2-7","name":"pets","labels":{"singular":"Pet"},` +
			`"associations":[{"fromObjectTypeId":"2-7","toObjectTypeId":"0-1"}]}]}`
		a.object("2-7", map[string]string{"pet_name": "string"}, hsRec{id: "901", props: map[string]string{"pet_name": "Rex"}})
		a.link("2-7", "contacts", "901", hsLink{"101", 5, "", ""})
		k := hsKind(t, a.serve())
		d := hsDiscover(t, k)
		names := []string{"notes", "note_contacts", "note_companies", "note_deals", "pets", "pet_contacts", "owners"}
		var tables []Table
		sinks := map[string]*rowSink{}
		writers := map[string]RowWriter{}
		for _, name := range names {
			tables = append(tables, findTable(t, d, name))
			sinks[name] = &rowSink{}
			writers[name] = sinks[name]
		}
		a.paths = nil
		docs := &hsDocs{}
		if _, err := k.SyncPass(ctx, hsSource(), tables, writers, docs); err != nil {
			t.Fatal(err)
		}
		count := func(path string) int { return strings.Count(strings.Join(a.paths, "\n")+"\n", path+"\n") }
		if count("GET "+hsAPI("objects", "notes")) != 1 || count("GET "+hsAPI("objects", "2-7")) != 1 || count("GET "+hsAPI("schemas")) != 1 {
			t.Fatalf("paths = %v", a.paths)
		}
		if len(sinks["notes"].rows) != 3 || len(sinks["note_contacts"].rows) != 1 || len(sinks["note_companies"].rows) != 1 ||
			len(sinks["note_deals"].rows) != 1 || len(sinks["pets"].rows) != 1 || len(sinks["pet_contacts"].rows) != 1 ||
			len(sinks["owners"].rows) != 3 || len(docs.puts) != 2 {
			t.Fatalf("rows = %v, puts = %d", sinks, len(docs.puts))
		}
	})
	// A signed-in token lives 30 minutes, which a large account's pass
	// outlasts: the read asks for a fresh one and goes on, where starting
	// the pass again would run past the next token too.
	t.Run("renews a signed-in token that runs out mid-pass, once a request", func(t *testing.T) {
		a := hsCRM(t)
		k := hsKind(t, a.serve())
		d := hsDiscover(t, k)
		a.mu.Lock()
		a.token, a.next, a.expires, a.paths = hsToken, "hs-oauth-fake-renewed", 4, nil
		a.mu.Unlock()
		renewals := 0
		src := hsSource()
		src.SignIn = true
		src.Renew = NewRenewal(src.Secret, func(context.Context) (string, error) {
			renewals++
			return " hs-oauth-fake-renewed\n", nil
		})
		names := []string{"contacts", "companies", "deals", "notes", "owners"}
		var tables []Table
		sinks := map[string]*rowSink{}
		writers := map[string]RowWriter{}
		for _, name := range names {
			tables = append(tables, findTable(t, d, name))
			sinks[name] = &rowSink{}
			writers[name] = sinks[name]
		}
		if _, err := k.SyncPass(ctx, src, tables, writers, &hsDocs{}); err != nil {
			t.Fatal(err)
		}
		if renewals != 1 || a.rejected != 1 || len(sinks["contacts"].rows) != 3 || len(sinks["notes"].rows) != 3 || len(sinks["owners"].rows) != 3 {
			t.Fatalf("renewals = %d, rejected = %d, rows = %v", renewals, a.rejected, sinks)
		}
		// A later client of the same read starts at the renewed token: it is
		// neither rejected nor renewed again.
		if _, err := k.SyncPass(ctx, src, tables, writers, &hsDocs{}); err != nil || renewals != 1 || a.rejected != 1 {
			t.Fatalf("err = %v, renewals = %d, rejected = %d", err, renewals, a.rejected)
		}

		// A fresh token that is refused too, the same token again, no token
		// or a broker that can't give one is a rejection, for the sync's own
		// once-more and then the account's break.
		for name, renew := range map[string]func(context.Context) (string, error){
			"refused":   func(context.Context) (string, error) { return "hs-oauth-fake-other", nil },
			"the same":  func(context.Context) (string, error) { return "hs-oauth-fake-renewed", nil },
			"empty":     func(context.Context) (string, error) { return " ", nil },
			"no broker": func(context.Context) (string, error) { return "", errors.New("broker unavailable") },
		} {
			a.mu.Lock()
			a.token, a.next, a.expires, a.rejected = "hs-oauth-fake-renewed", "hs-oauth-fake-third", 2, 0
			a.mu.Unlock()
			src.Secret, src.Renew = "hs-oauth-fake-renewed", NewRenewal("hs-oauth-fake-renewed", renew)
			_, err := k.SyncPass(ctx, src, tables, writers, &hsDocs{})
			var authErr *AuthError
			if !errors.As(err, &authErr) || name == "refused" && a.rejected != 2 || name != "refused" && a.rejected != 1 {
				t.Fatalf("%s: err = %v after %d rejections", name, err, a.rejected)
			}
		}

		// A key a person entered has no broker to ask.
		a.mu.Lock()
		a.token, a.expires, a.rejected = "pat-na1-other", 0, 0
		a.mu.Unlock()
		var authErr *AuthError
		if _, err := k.SyncPass(ctx, hsSource(), tables, writers, &hsDocs{}); !errors.As(err, &authErr) || a.rejected != 1 {
			t.Fatalf("err = %v after %d rejections", err, a.rejected)
		}
	})
	// HubSpot says the token's limit in its answers' headers: 190 in 10
	// seconds on Professional and Enterprise, more with its API add-on.
	t.Run("paces a read by the limit HubSpot says the token has", func(t *testing.T) {
		a := hsCRM(t)
		a.header = http.Header{"X-Hubspot-Ratelimit-Max": {"190"}, "X-Hubspot-Ratelimit-Interval-Milliseconds": {"10000"}}
		k := hsKind(t, a.serve())
		c := k.client(hsSource())
		paced := func() bool { return math.Abs(float64(c.pace.Limit())-17.1) < 1e-9 }
		if _, _, err := c.do(ctx, http.MethodGet, hsAPI("account"), nil, nil); err != nil || !paced() {
			t.Fatalf("limit = %v, err = %v", c.pace.Limit(), err)
		}
		// An answer that says no limit, as a search's, leaves the pace as it is.
		a.header = nil
		if _, _, err := c.do(ctx, http.MethodGet, hsAPI("account"), nil, nil); err != nil || !paced() {
			t.Fatalf("limit = %v, err = %v", c.pace.Limit(), err)
		}
	})
	t.Run("writes owners, active and deactivated, and the pipelines and their stages", func(t *testing.T) {
		a := hsCRM(t)
		a.denied[hsAPI("pipelines", "tickets")] = []string{"tickets"}
		k := hsKind(t, a.serve())
		d := hsDiscover(t, k)
		owners := hsSync(t, k, d, "owners", noDocuments{})
		if len(owners) != 3 || owners[0]["first_name"] != "Oat" || owners[0]["user_id"] != 11.0 || owners[0]["archived"] != false ||
			owners[1]["teams"] != nil || owners[2]["id"] != "9" || owners[2]["archived"] != true {
			t.Fatalf("owners = %v", owners)
		}
		if teams := owners[0]["teams"].([]any); len(teams) != 1 {
			t.Fatalf("teams = %v", teams)
		}
		// Ticket pipelines the token can't read are left out.
		if p := hsSync(t, k, d, "pipelines", noDocuments{}); len(p) != 1 || p[0]["pipeline_id"] != "default" || p[0]["display_order"] != 0.0 {
			t.Fatalf("pipelines = %v", p)
		}
		stages := hsSync(t, k, d, "pipeline_stages", noDocuments{})
		if len(stages) != 2 || stages[1]["stage_id"] != "closedwon" || stages[1]["probability"] != 1.0 || stages[1]["is_closed"] != true ||
			stages[0]["ticket_state"] != nil {
			t.Fatalf("stages = %v", stages)
		}
	})
	t.Run("reads a custom object, and refuses one gone since", func(t *testing.T) {
		a := hsCRM(t)
		a.schemas = `{"results":[{"objectTypeId":"2-7","name":"pets","labels":{"singular":"Pet"},` +
			`"associations":[{"fromObjectTypeId":"2-7","toObjectTypeId":"0-1"}]}]}`
		a.object("2-7", map[string]string{"pet_name": "string"}, hsRec{id: "901", props: map[string]string{"pet_name": "Rex"}})
		a.link("2-7", "contacts", "901", hsLink{"101", 5, "", ""})
		k := hsKind(t, a.serve())
		d := hsDiscover(t, k)
		if rows := hsSync(t, k, d, "pets", noDocuments{}); len(rows) != 1 || rows[0]["pet_name"] != "Rex" {
			t.Fatalf("pets = %v", rows)
		}
		if rows := hsSync(t, k, d, "pet_contacts", noDocuments{}); len(rows) != 1 || rows[0]["pet_id"] != "901" || rows[0]["contact_id"] != "101" {
			t.Fatalf("pet_contacts = %v", rows)
		}
		a.schemas = `{"results":[]}`
		_, err := k.Sync(ctx, hsSource(), findTable(t, d, "pets"), &rowSink{})
		var refusedErr *RefusedError
		if !errors.As(err, &refusedErr) || !strings.Contains(refusedErr.Message, "no longer exists") {
			t.Fatalf("Sync = %v", err)
		}
	})
}

// hsDocs is a DocumentWriter that holds versions, records each offer, Put
// and Drop, and says yes to a version it doesn't hold.
type hsDocs struct {
	held   map[string]string
	paused bool
	offers []string
	puts   []Document
	drops  []string
}

func (d *hsDocs) Want(stream, id, version string) bool {
	d.offers = append(d.offers, stream+" "+id)
	return d.held[id] != version
}

func (d *hsDocs) Put(_ context.Context, _ string, doc Document) error {
	d.puts = append(d.puts, doc)
	return nil
}

func (d *hsDocs) Drop(_, id string) error {
	d.drops = append(d.drops, id)
	return nil
}

func (d *hsDocs) Missed(_, id string, _ MissReason) error {
	return fmt.Errorf("a Missed of document %s", id)
}

func (d *hsDocs) Held(_, id string) (string, bool) {
	v, ok := d.held[id]
	return v, ok
}

func (d *hsDocs) Paused(string) bool { return d.paused }

func TestHubSpotDocuments(t *testing.T) {
	t.Run("writes each note as Markdown with when, owner and records, newest first", func(t *testing.T) {
		a := hsCRM(t)
		k := hsKind(t, a.serve())
		d := hsDiscover(t, k)
		docs := &hsDocs{}
		rows := hsSync(t, k, d, "notes", docs)
		if len(rows) != 3 {
			t.Fatalf("rows = %v", rows)
		}
		// The blank note has no document; the newest comes first.
		if len(docs.puts) != 2 || docs.puts[0].ExternalID != "403" || docs.puts[1].ExternalID != "401" || len(docs.drops) != 0 {
			t.Fatalf("puts = %+v", docs.puts)
		}
		note := docs.puts[1]
		want := "# Call went well.\n\n- When: 2026-03-01 10:00 UTC\n- Owner: Oat Benson\n" +
			"- Contacts: [Ada Lovelace](https://app-eu1.hubspot.com/contacts/4242/record/0-1/101)\n" +
			"- Companies: [Acme \\[EU\\]](https://app-eu1.hubspot.com/contacts/4242/record/0-2/201)\n\n" +
			"Call went **well**.\n\n- Renewal in May\n"
		if string(note.Text) != want || note.Title != "Call went well." || note.URL != "https://app-eu1.hubspot.com/contacts/4242/record/0-1/101" ||
			!note.At.Equal(time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)) || !strings.HasPrefix(note.Version, "1|") || len(note.Version) != 34 {
			t.Fatalf("note = %+v\n%s", note, note.Text)
		}
		// A note with no time is at its creation, titled by its first line.
		pricing := docs.puts[0]
		if pricing.Title != "Pricing" || !pricing.At.Equal(time.Date(2026, 3, 3, 0, 0, 0, 0, time.UTC)) ||
			pricing.URL != "https://app-eu1.hubspot.com/contacts/4242/record/0-3/301" ||
			!strings.Contains(string(pricing.Text), "- Deals: [Renewal](https://app-eu1.hubspot.com/contacts/4242/record/0-3/301)\n\n## Pricing\n\nAsked for 10%.") {
			t.Fatalf("pricing = %s", pricing.Text)
		}
		// The same note renders the same: a held version isn't Put again.
		again := &hsDocs{held: map[string]string{"401": note.Version, "403": pricing.Version}}
		hsSync(t, k, d, "notes", again)
		if len(again.puts) != 0 || len(again.offers) != 2 {
			t.Fatalf("offers = %v, puts = %v", again.offers, again.puts)
		}
	})
	t.Run("titles a note by its first line of text, with no Markdown", func(t *testing.T) {
		for body, want := range map[string]string{
			"<p><strong>Discovery call recap.</strong> They run three clusters.</p>": "Discovery call recap. They run three clusters.",
			"<h2>Pricing</h2><p>Asked for 10%.</p>":                                  "Pricing",
			"<blockquote><p>Quoted <em>here</em></p></blockquote>":                   "Quoted here",
			"<ol><li>First step</li><li>Second</li></ol>":                            "First step",
			"<ul><li><strong>Pain:</strong> billing</li></ul>":                       "Pain: billing",
			"<hr><p>After the rule</p>":                                              "After the rule",
			`<p>See <a href="https://example.com/x">the [draft]</a> \o/ *now*</p>`:   `See the [draft] \o/ *now*`,
			"<div>First<br>Second</div>":                                             "First",
			"<style>p{}</style><p>Styled &amp; <code>kept</code></p>":                "Styled & kept",
			"Plain   text\nnext line":                                                "Plain text",
			"<p>&nbsp;</p><p> </p>":                                                  "Note",
			"":                                                                       "Note",
		} {
			if got := hubspotStreams[0].title(hubspotProps{"hs_note_body": body}); got != want {
				t.Errorf("title(%q) = %q, want %q", body, got, want)
			}
		}
	})
	t.Run("escapes a title's Markdown in its heading, and cuts it at 120 runes", func(t *testing.T) {
		a := &hubspotActivity{id: "1", at: time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC),
			props: hubspotProps{"hs_note_body": "<p>A *b* [c](d) `e` _f_ &lt;g&gt; \\h</p>"}}
		doc := hubspotStreams[0].document(a, "", nil)
		if doc.Title != "A *b* [c](d) `e` _f_ <g> \\h" ||
			!strings.HasPrefix(string(doc.Text), "# A \\*b\\* \\[c\\](d) \\`e\\` \\_f\\_ \\<g> \\\\h\n\n") {
			t.Fatalf("title %q, text:\n%s", doc.Title, doc.Text)
		}
		long := &hubspotActivity{id: "2", at: a.at, props: hubspotProps{"hs_note_body": "<p>" + strings.Repeat("é", 130) + "</p>"}}
		if title := hubspotStreams[0].document(long, "", nil).Title; title != strings.Repeat("é", 119)+"…" {
			t.Fatalf("title = %q", title)
		}
	})
	t.Run("takes back the document of a note whose body was emptied, and makes none while paused", func(t *testing.T) {
		a := hsCRM(t)
		k := hsKind(t, a.serve())
		d := hsDiscover(t, k)
		docs := &hsDocs{held: map[string]string{"402": "1|old"}}
		hsSync(t, k, d, "notes", docs)
		if !slices.Equal(docs.drops, []string{"402"}) {
			t.Fatalf("drops = %v", docs.drops)
		}
		paused := &hsDocs{paused: true}
		a.paths = nil
		if rows := hsSync(t, k, d, "notes", paused); len(rows) != 3 || len(paused.offers) != 0 {
			t.Fatalf("offers = %v", paused.offers)
		}
		for _, p := range a.paths {
			if strings.Contains(p, "/associations/") {
				t.Fatalf("read what a paused stream's documents name: %v", a.paths)
			}
		}
	})
	t.Run("renders emails, calls and meetings", func(t *testing.T) {
		a := hsCRM(t)
		a.object("emails", map[string]string{"hs_email_subject": "string", "hs_email_text": "string", "hs_email_html": "string",
			"hs_email_direction": "enumeration", "hs_email_status": "enumeration", "hs_email_from_email": "string",
			"hs_email_from_firstname": "string", "hs_email_to_email": "string", "hs_timestamp": "datetime"},
			hsRec{id: "501", created: "2026-04-01T00:00:00Z", props: map[string]string{"hs_email_subject": "Quote",
				"hs_email_html": "<p>See <a href=\"https://acme.test/q\">the quote</a>.</p>", "hs_email_direction": "INCOMING_EMAIL",
				"hs_email_status": "SENT", "hs_email_from_email": "ada@acme.test", "hs_email_from_firstname": "Ada",
				"hs_email_to_email": "oat@acme.test;raisin@acme.test", "hs_timestamp": "2026-04-01T09:30:00Z"}},
			hsRec{id: "502", created: "2026-04-02T00:00:00Z", props: map[string]string{"hs_email_text": "Plain\r\nthanks",
				"hs_email_html": "<p>ignored</p>"}})
		a.object("calls", map[string]string{"hs_call_title": "string", "hs_call_body": "string", "hs_call_duration": "number",
			"hs_call_direction": "enumeration", "hs_call_recording_url": "string"},
			hsRec{id: "601", created: "2026-04-03T00:00:00Z", props: map[string]string{"hs_call_body": "<p>Left a voicemail</p>",
				"hs_call_duration": "3725000", "hs_call_direction": "OUTBOUND", "hs_call_recording_url": "https://rec.test/1"}})
		a.object("meetings", map[string]string{"hs_meeting_title": "string", "hs_meeting_body": "string",
			"hs_internal_meeting_notes": "string", "hs_meeting_start_time": "datetime", "hs_meeting_outcome": "enumeration"},
			hsRec{id: "701", created: "2026-04-04T00:00:00Z", props: map[string]string{"hs_meeting_title": "Kickoff",
				"hs_meeting_body": "<p>Agenda</p>", "hs_internal_meeting_notes": "<p>Bring <em>pricing</em></p>",
				"hs_meeting_start_time": "2026-04-05T14:00:00Z", "hs_meeting_outcome": "COMPLETED"}})
		k := hsKind(t, a.serve())
		d := hsDiscover(t, k)
		emails := &hsDocs{}
		hsSync(t, k, d, "emails", emails)
		if len(emails.puts) != 2 || string(emails.puts[1].Text) != "# Quote\n\n- When: 2026-04-01 09:30 UTC\n- Direction: Received\n"+
			"- Status: Sent\n- From: Ada <ada@acme.test>\n- To: oat@acme.test, raisin@acme.test\n\nSee [the quote](https://acme.test/q).\n" ||
			!strings.HasSuffix(string(emails.puts[0].Text), "\n\nPlain\nthanks\n") || emails.puts[0].Title != "Email" {
			t.Fatalf("emails = %q", emails.puts)
		}
		calls := &hsDocs{}
		hsSync(t, k, d, "calls", calls)
		if len(calls.puts) != 1 || string(calls.puts[0].Text) != "# Call\n\n- When: 2026-04-03 00:00 UTC\n- Direction: Outbound\n"+
			"- Length: 1:02:05\n- Recording: https://rec.test/1\n\nLeft a voicemail\n" {
			t.Fatalf("calls = %q", calls.puts)
		}
		meetings := &hsDocs{}
		hsSync(t, k, d, "meetings", meetings)
		if len(meetings.puts) != 1 || string(meetings.puts[0].Text) != "# Kickoff\n\n- When: 2026-04-04 00:00 UTC\n- Start: 2026-04-05 14:00 UTC\n"+
			"- Outcome: Completed\n\nAgenda\n\n## Internal notes\n\nBring *pricing*\n" {
			t.Fatalf("meetings = %q", meetings.puts)
		}
	})
	t.Run("offers the newest documents up to the cap", func(t *testing.T) {
		a := hsCRM(t)
		notes := a.objects["notes"]
		notes.records = nil
		base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		for i := range config.MaxDocumentsPerStream + 5 {
			notes.records = append(notes.records, hsRec{id: strconv.Itoa(10_000 + i), created: base.Format(time.RFC3339),
				props: map[string]string{"hs_note_body": fmt.Sprintf("Note %d", i), "hs_timestamp": base.Add(time.Duration(i) * time.Minute).Format(time.RFC3339)}})
		}
		k := hsKind(t, a.serve())
		d := hsDiscover(t, k)
		docs := &hsDocs{}
		if rows := hsSync(t, k, d, "notes", docs); len(rows) != config.MaxDocumentsPerStream+5 {
			t.Fatalf("rows = %d", len(rows))
		}
		last := strconv.Itoa(10_000 + config.MaxDocumentsPerStream + 4)
		if len(docs.puts) != config.MaxDocumentsPerStream || docs.puts[0].ExternalID != last || docs.puts[len(docs.puts)-1].ExternalID != "10005" {
			t.Fatalf("puts = %d, first %s, last %s", len(docs.puts), docs.puts[0].ExternalID, docs.puts[len(docs.puts)-1].ExternalID)
		}
	})
}

func TestHubSpotPaceOf(t *testing.T) {
	for name, tc := range map[string]struct {
		header http.Header
		want   rate.Limit
		ok     bool
	}{
		"Free and Starter":          {http.Header{"X-Hubspot-Ratelimit-Max": {"100"}, "X-Hubspot-Ratelimit-Interval-Milliseconds": {"10000"}}, 9, true},
		"Professional":              {http.Header{"X-Hubspot-Ratelimit-Max": {"190"}, "X-Hubspot-Ratelimit-Interval-Milliseconds": {"10000"}}, 17.1, true},
		"Secondly, not enforced":    {http.Header{"X-Hubspot-Ratelimit-Max": {"250"}, "X-Hubspot-Ratelimit-Interval-Milliseconds": {"10000"}, "X-Hubspot-Ratelimit-Secondly": {"10"}}, 22.5, true},
		"a search, which says none": {http.Header{}, 0, false},
		"a window of nothing":       {http.Header{"X-Hubspot-Ratelimit-Max": {"100"}, "X-Hubspot-Ratelimit-Interval-Milliseconds": {"0"}}, 0, false},
		"a limit that isn't one":    {http.Header{"X-Hubspot-Ratelimit-Max": {"many"}, "X-Hubspot-Ratelimit-Interval-Milliseconds": {"10000"}}, 0, false},
	} {
		got, ok := hubspotPaceOf(tc.header)
		if ok != tc.ok || math.Abs(float64(got-tc.want)) > 1e-9 {
			t.Errorf("%s: pace = %v, %t; want %v", name, got, ok, tc.want)
		}
	}
}

func TestHubSpotIdentity(t *testing.T) {
	a := hsCRM(t)
	label, id, err := hsKind(t, a.serve()).Identity(context.Background(), hsSource())
	if err != nil || label != "Acme EU" || id != hsPortal {
		t.Fatalf("Identity = %q, %q, %v", label, id, err)
	}
}
