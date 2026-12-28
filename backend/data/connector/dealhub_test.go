package connector

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/helixdb/helix-foundry/backend/config"
)

// dealhubTestID and dealhubTestSecret have an API token's parts' shapes and
// are built at runtime, so no fixture reads as a credential.
var (
	dealhubTestID     = "cid" + strings.Repeat("7", 9)
	dealhubTestSecret = strings.Repeat("s9", 16)
)

func dealhubTestSource(forSync bool) Source {
	return Source{Secret: dealhubTestSecret, ForSync: forSync,
		Settings: json.RawMessage(`{"host":"service-us2.dealhub.io","client_id":"` + dealhubTestID + `"}`)}
}

// dealhubSchemas are DealHub's response schemas (testdata/dealhub_schemas.json,
// copied from its OpenAPI definitions), each object that lists its
// properties closed to them: an answer the fake gives with a field DealHub
// doesn't document fails, as one of a wrong type does.
var dealhubSchemas = sync.OnceValues(func() (map[string]*jsonschema.Resolved, error) {
	raw, err := os.ReadFile("testdata/dealhub_schemas.json")
	if err != nil {
		return nil, err
	}
	var file struct {
		Sources map[string]string `json:"sources"`
		Schemas map[string]any    `json:"schemas"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, err
	}
	var closeObjects func(v any)
	closeObjects = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			if _, listed := v["properties"]; listed {
				if _, open := v["additionalProperties"]; !open {
					v["additionalProperties"] = false
				}
			}
			for _, child := range v {
				closeObjects(child)
			}
		case []any:
			for _, child := range v {
				closeObjects(child)
			}
		}
	}
	closeObjects(file.Schemas)
	b, err := json.Marshal(file.Schemas)
	if err != nil {
		return nil, err
	}
	var defs map[string]*jsonschema.Schema
	if err := json.Unmarshal(bytes.ReplaceAll(b, []byte("#/components/schemas/"), []byte("#/$defs/")), &defs); err != nil {
		return nil, err
	}
	resolved := map[string]*jsonschema.Resolved{}
	for name := range defs {
		r, err := (&jsonschema.Schema{Ref: "#/$defs/" + name, Defs: defs}).Resolve(nil)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		resolved[name] = r
	}
	return resolved, nil
})

// dealhubCheck says what is wrong with body as DealHub's schema name
// describes its answers; nil when it fits.
func dealhubCheck(name string, body []byte) error {
	schemas, err := dealhubSchemas()
	if err != nil {
		return err
	}
	schema, ok := schemas[name]
	if !ok {
		return fmt.Errorf("no schema %s", name)
	}
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return err
	}
	return schema.Validate(v)
}

// dealhubInstance is a DealHub instance a test reads and edits, answering
// as DealHub's references say: every JSON answer it gives is checked
// against DealHub's schema for it.
type dealhubInstance struct {
	t  *testing.T
	mu sync.Mutex
	// auth is the Authorization DealHub takes.
	auth string
	// quotes are as getQuoteById answers each, with every feature.
	quotes []map[string]any
	// ghosts are listed quotes that are gone by the time they are read.
	ghosts          []string
	users, versions []map[string]any
	products        map[string][]map[string]any
	docs            map[string][]byte
	// refuse answers a path with a status and DealHub's words for it.
	refuse map[string]dealhubRefusal
	// limited and failing answer the next requests 429 (with retryAfter)
	// and 500.
	limited, failing int
	retryAfter       string
	// topMore lists quotes with the paging on top, as DealHub's guide
	// shows it (its reference nests it in info).
	topMore bool
	// partial is the products answer's info.error.
	partial string
	// before runs before each answer, under the lock.
	before func(path string)
	calls  []string
	// slow delays each quote's details, outside the lock, and running and
	// most count the detail requests answered at once.
	slow          time.Duration
	running, most atomic.Int32
}

type dealhubRefusal struct {
	status int
	words  string
}

func (d *dealhubInstance) serve() string {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/v2/quote/") {
			n := d.running.Add(1)
			defer d.running.Add(-1)
			for most := d.most.Load(); n > most && !d.most.CompareAndSwap(most, n); most = d.most.Load() {
			}
			time.Sleep(d.slow)
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		path, q := r.URL.Path, r.URL.Query()
		d.calls = append(d.calls, path+"?"+r.URL.RawQuery)
		if d.before != nil {
			d.before(path)
		}
		answer := func(status int, schema string, v any) {
			b, _ := json.Marshal(v)
			if schema != "" {
				if err := dealhubCheck(schema, b); err != nil {
					d.t.Errorf("the fake's %s answer for %s isn't DealHub's: %v\n%s", schema, path, err, b)
				}
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write(b)
		}
		refuse := func(status int, words string) {
			answer(status, "ErrorResponse", map[string]any{"error": words, "code": status})
		}
		switch {
		case r.Method != http.MethodGet:
			d.t.Errorf("%s %s: the kind only reads", r.Method, path)
		case r.Header.Get("Authorization") != d.auth:
			refuse(http.StatusForbidden, "Unauthenticated")
			return
		case r.Header.Get("User-Agent") != "Helix Foundry" || r.Header.Get("Accept") != "application/json":
			d.t.Errorf("%s: User-Agent %q, Accept %q", path, r.Header.Get("User-Agent"), r.Header.Get("Accept"))
		case d.limited > 0:
			d.limited--
			w.Header().Set("Retry-After", d.retryAfter)
			refuse(http.StatusTooManyRequests, "Too many requests")
			return
		case d.failing > 0:
			d.failing--
			refuse(http.StatusInternalServerError, "Internal server error")
			return
		case d.refuse[path].status != 0:
			refuse(d.refuse[path].status, d.refuse[path].words)
			return
		}
		number := func(name string, most int) int {
			n, err := strconv.Atoi(q.Get(name))
			if err != nil || n < 0 || n > most {
				d.t.Errorf("%s: %s=%q", path, name, q.Get(name))
			}
			return n
		}
		switch parts := strings.Split(strings.Trim(path, "/"), "/"); {
		case path == "/api/v2/quotes":
			offset, limit := number("offset", 10_000), number("limit", 50)
			listed := make([]map[string]any, 0, len(d.quotes)+len(d.ghosts))
			for _, quote := range d.quotes {
				listed = append(listed, map[string]any{"dealhub_quote_id": quote["dealhub_quote_id"], "status": quote["status"],
					"quote_upgrade_required": quote["quote_upgrade_required"]})
			}
			for _, id := range d.ghosts {
				listed = append(listed, map[string]any{"dealhub_quote_id": id, "status": "Submitted", "quote_upgrade_required": false})
			}
			page := listed[min(offset, len(listed)):min(offset+limit, len(listed))]
			more := offset+limit < len(listed)
			if d.topMore {
				// The guide's shape, which DealHub's schema doesn't describe.
				answer(http.StatusOK, "", map[string]any{"more_results_matching_the_request": more, "quotes": page})
				return
			}
			answer(http.StatusOK, "PaginatedQuotesResponse", map[string]any{"quotes": page,
				"info": map[string]any{"more_results_matching_the_request": more, "offset": q.Get("offset"), "limit": q.Get("limit")}})
		case len(parts) == 4 && parts[1] == "v2" && parts[2] == "quote":
			features := q["feature"]
			for _, f := range []string{"info", "summary", "deal_room_info"} {
				if !slices.Contains(features, f) {
					d.t.Errorf("%s: features %v lack %s", path, features, f)
				}
			}
			i := slices.IndexFunc(d.quotes, func(quote map[string]any) bool { return quote["dealhub_quote_id"] == parts[3] })
			if i < 0 {
				refuse(http.StatusBadRequest, "Entity (ID = "+parts[3]+") not found")
				return
			}
			quote := map[string]any{}
			for field, v := range d.quotes[i] {
				if !slices.Contains([]string{"line_items", "answers", "approvals"}, field) || slices.Contains(features, field) {
					quote[field] = v
				}
			}
			answer(http.StatusOK, "Quote", quote)
		case len(parts) == 5 && parts[1] == "v1" && parts[2] == "quote" && parts[4] == "document":
			if q.Get("document_type") != "PDF" {
				d.t.Errorf("%s: document_type=%q", path, q.Get("document_type"))
			}
			doc, ok := d.docs[parts[3]]
			if !ok {
				refuse(http.StatusBadRequest, "The quote does not have a template specified.")
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(doc)
		case path == "/api/v1/users":
			answer(http.StatusOK, "Users", d.users)
		case path == "/api/v1/versions":
			answer(http.StatusOK, "Versions", d.versions)
		case len(parts) == 5 && parts[1] == "v1" && parts[2] == "version" && parts[4] == "products":
			if q.Get("product_option") != "ALL" {
				d.t.Errorf("%s: product_option=%q", path, q.Get("product_option"))
			}
			offset, limit := number("offset", 10_000), min(number("limit", 1_000_000), 1000)
			all := d.products[parts[3]]
			info := map[string]any{"version_id": parts[3], "version_status": "ACTIVE", "offset": q.Get("offset"),
				"limit": strconv.Itoa(limit), "more_results_matching_the_request": offset+limit < len(all)}
			if d.partial != "" {
				info["error"] = d.partial
			}
			answer(http.StatusOK, "VersionProductsResponse", map[string]any{"info": info,
				"products": all[min(offset, len(all)):min(offset+limit, len(all))]})
		default:
			d.t.Errorf("unexpected request %s", r.URL)
			refuse(http.StatusNotFound, "Not found")
		}
	}))
	d.t.Cleanup(server.Close)
	return server.URL
}

// requests is how many requests asked a path starting with prefix.
func (d *dealhubInstance) requests(prefix string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for _, c := range d.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

// dealhubWon is a quote won, with every feature, as DealHub writes it.
func dealhubWon() map[string]any {
	return map[string]any{
		"dealhub_quote_id": "q_won", "status": "Won", "quote_upgrade_required": false,
		"info": map[string]any{
			"external_opportunity_id": "006Hs00001", "external_quote_id": "", "external_customer_id": "001Hs00001",
			"customer_id": "c_acme", "account_name": "Acme Corp", "contact_name": "Ada Lovelace", "contact_email": "ada@example.com",
			"dealhub_opportunity_id": "o_1", "dealhub_quote_name": "  Acme   renewal ", "dealhub_quote_number": "Q-1001",
			"primary_quote": true, "created_by": "rep@example.com", "creation_date": "2024-03-01 09:15:00",
			"submitted_by": "rep@example.com", "submission_date": "2024-03-02 10:00:00", "expiration_date": "2024-04-01",
			"won_date": "2024-03-05 16:30:00", "geo_code": "US", "currency": "USD", "playbook": "Enterprise",
			"quote_url": "https://service-us2.dealhub.io/quote/q_won", "version_id": "v_live",
		},
		"summary":        map[string]any{"currency": "EUR", "total_list_price": 1000, "total_net_price": 900, "total_discount": 10, "sales_discount": 5},
		"deal_room_info": map[string]any{"url": "https://service-us2.dealhub.io/dealroom/o_1"},
		"line_items": []any{
			map[string]any{"id": "li_1", "sku": "PLAT", "name": "Platform", "ordinal": 1, "list_price": 800, "net_price": 720,
				"partner_discounts": []any{map[string]any{"name": "Reseller", "discount": 5, "price": 684}},
				"attributes":        map[string]any{"term": "12 months"}, "product_factors": map[string]any{"seats": "40"}},
			map[string]any{"id": "li_2", "sku": "SUP", "bundle_ref": "PLAT", "name": "Support", "ordinal": 2, "list_price": 200, "net_price": 180},
		},
		"answers": []any{
			map[string]any{"group_id": "g_1", "group_name": "Terms", "question_id": "qq_1", "question": "<p>Contract &amp; <b>term</b>?</p>", "answer": "24 months"},
			map[string]any{"group_id": "g_1", "group_name": "Terms", "question_id": "qq_2", "question": "Region", "answer": ""},
		},
		// The same reviewer at the same step twice: the quote was recalled
		// and submitted again.
		"approvals": []any{
			map[string]any{"reviewer": "boss@example.com", "step": 1, "reason": "Discount over 5%", "status": "rejected",
				"review_date": "2024-03-02 11:00:00", "reviewer_comment": "Too deep"},
			map[string]any{"reviewer": "boss@example.com", "step": 1, "reason": "Discount over 5%", "status": "approved",
				"review_date": "2024-03-03 09:00:00"},
		},
	}
}

// dealhubSubmitted is a submitted quote with its info and nothing else.
func dealhubSubmitted(id, status, submitted string) map[string]any {
	return map[string]any{"dealhub_quote_id": id, "status": status, "quote_upgrade_required": false,
		"info": map[string]any{"dealhub_quote_name": "Quote " + id, "submission_date": submitted,
			"quote_url": "http://service-us2.dealhub.io/quote/" + id, "version_id": "v_live"}}
}

// newDealhubInstance is an instance with a quote won, one submitted, one
// submitted as Word, one archived, a draft DealHub refuses the details of,
// and one listed that is gone; two users, an active version and an old
// one, and the active version's two products.
func newDealhubInstance(t *testing.T) *dealhubInstance {
	return &dealhubInstance{t: t, auth: "Bearer " + dealhubTestID + "." + dealhubTestSecret,
		quotes: []map[string]any{
			dealhubWon(),
			dealhubSubmitted("q_sent", "Submitted", "2024-04-01 08:00:00"),
			dealhubSubmitted("q_word", "Submitted", "2024-02-01 08:00:00"),
			dealhubSubmitted("q_archived", "Archived", "2024-01-01 08:00:00"),
			{"dealhub_quote_id": "q_draft", "status": "Draft", "quote_upgrade_required": true},
		},
		ghosts: []string{"q_gone"},
		users: []map[string]any{
			{"login": "admin@example.com", "id": "u_1", "email": "admin@example.com", "name": "Ada Admin", "position": "Admin",
				"phone": "+1 555 0100", "mobile": "+1 555 0101", "fax": "+1 555 0102", "street": "1 Main St", "city": "Springfield",
				"state": "IL", "postal_code": "62701", "country": "US", "company": "Acme", "is_active": true},
			{"login": "rep@example.com", "id": "u_2", "email": "rep@example.com", "name": "Rob Rep", "user_manager_login": "admin@example.com",
				"is_active": false},
		},
		versions: []map[string]any{
			{"name": "2024 catalog", "comment": "", "status": "ACTIVE", "version_id": "v_live"},
			{"name": "2023 catalog", "comment": "Retired", "status": "INACTIVE", "version_id": "v_old"},
		},
		products: map[string][]map[string]any{
			"v_live": {
				{"sku": "PLAT", "name": "Platform", "type": "BUNDLE", "description": "The platform", "price": map[string]any{"USD": "800.00", "EUR": "740.00"},
					"attributes": []any{map[string]any{"color": "blue"}, map[string]any{"tier": "gold"}}, "bundle_items": []any{"SUP"}},
				{"sku": "SUP", "name": "Support", "type": "PRODUCT", "price": map[string]any{"USD": "200.00"}},
			},
			"v_old": {{"sku": "OLD", "name": "Retired", "type": "PRODUCT"}},
		},
		docs: map[string][]byte{"q_won": []byte("%PDF-1.7 won"), "q_sent": []byte("%PDF-1.4 sent"), "q_archived": []byte("%PDF-1.4 archived")},
		refuse: map[string]dealhubRefusal{
			"/api/v2/quote/q_draft":         {http.StatusBadRequest, "The quote is in Draft status, or the requested document type is not supported"},
			"/api/v1/quote/q_word/document": {http.StatusBadRequest, "Cannot generate PDF for the submitted quote (submitted with WORD)"},
		},
	}
}

// dealhubTestKind is the dealhub kind reading url on every host, unpaced
// and without retry waits.
func dealhubTestKind(t *testing.T, url string) *dealhubKind {
	t.Helper()
	noBackoff(t)
	every := dealhubEvery
	dealhubEvery = 0
	t.Cleanup(func() { dealhubEvery = every })
	return kindOf(t, NewCatalog(Endpoints{Dealhub: url}, Guard{AllowPrivate: true}, S3Options{}, EventsOptions{}), "dealhub").(*dealhubKind)
}

// dealhubShrink sets one of the kind's paging limits for a test.
func dealhubShrink(t *testing.T, limit *int, n int) {
	t.Helper()
	saved := *limit
	*limit = n
	t.Cleanup(func() { *limit = saved })
}

// dealhubPass reads tables in one pass, with docs, and returns each
// table's rows.
func dealhubPass(k *dealhubKind, src Source, docs DocumentWriter, tables ...string) (map[string][]map[string]any, error) {
	sinks, writers, asked := map[string]*rowSink{}, map[string]RowWriter{}, []Table{}
	for _, name := range tables {
		sinks[name] = &rowSink{}
		writers[name] = sinks[name]
		asked = append(asked, Table{Name: name})
	}
	_, err := k.SyncPass(context.Background(), src, asked, writers, docs)
	rows := map[string][]map[string]any{}
	for name, sink := range sinks {
		rows[name] = sink.rows
	}
	return rows, err
}

func dealhubColumn(rows []map[string]any, column string) []string {
	var out []string
	for _, row := range rows {
		out = append(out, fmt.Sprint(row[column]))
	}
	return out
}

// dealhubJSON decodes v as a row comes back from the sink.
func dealhubJSON(t *testing.T, v string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(v), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestDealhubSchemas(t *testing.T) {
	raw, err := os.ReadFile("testdata/dealhub_schemas.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Sources map[string]string `json:"sources"`
		Schemas map[string]any    `json:"schemas"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	for name := range file.Schemas {
		if src := file.Sources[name]; !strings.HasPrefix(src, "https://developers.dealhub.io/reference/") {
			t.Errorf("schema %s has source %q", name, src)
		}
	}
	if _, err := dealhubSchemas(); err != nil {
		t.Fatal(err)
	}
	quote, _ := json.Marshal(dealhubWon())
	if err := dealhubCheck("Quote", quote); err != nil {
		t.Fatalf("a quote as the tests give it: %v", err)
	}
	// The checks the fake's answers pass do refuse what DealHub doesn't
	// write: a field it doesn't document, a type it doesn't give, a value
	// out of its enum or past its length.
	for name, bad := range map[string]struct{ schema, body string }{
		"an undocumented field": {"Quote", `{"dealhub_quote_id":"q","owner_id":"u_1"}`},
		"a nested one":          {"Quote", `{"info":{"account_name":"Acme","account_tier":"gold"}}`},
		"a number as text":      {"Quote", `{"summary":{"total_net_price":"900"}}`},
		"a status not listed":   {"Quote", `{"approvals":[{"status":"pending"}]}`},
		"a long phone":          {"Users", `[{"id":"u","phone":"` + strings.Repeat("1", 51) + `"}]`},
		"paging as a number":    {"PaginatedQuotesResponse", `{"info":{"offset":0}}`},
		"a product type":        {"VersionProductsResponse", `{"products":[{"sku":"A","type":"SERVICE"}]}`},
	} {
		if err := dealhubCheck(bad.schema, []byte(bad.body)); err == nil {
			t.Errorf("%s passed %s", name, bad.schema)
		}
	}
}

func TestDealhubPrepare(t *testing.T) {
	k := dealhubTestKind(t, "http://unused")
	prepare := func(settings, secret string) (string, error) {
		out, err := k.Prepare(Source{Secret: secret, Settings: json.RawMessage(settings)})
		return string(out), err
	}
	for typed, want := range map[string]string{
		"service-us2.dealhub.io":                        "service-us2.dealhub.io",
		"  SERVICE-EU2.DealHub.io ":                     "service-eu2.dealhub.io",
		"https://acme-sandbox.dealhub.io/":              "acme-sandbox.dealhub.io",
		"https://api.dealhub.io/api/v2/quotes?limit=50": "api.dealhub.io",
	} {
		got, err := prepare(`{"host":`+strconv.Quote(typed)+`,"client_id":" `+dealhubTestID+` "}`, " "+dealhubTestSecret+"\n")
		if err != nil || got != `{"host":"`+want+`","client_id":"`+dealhubTestID+`"}` {
			t.Errorf("host %q: %s, %v", typed, got, err)
		}
	}
	// A token that is one secret has no client ID.
	if got, err := prepare(`{"host":"api.dealhub.io","client_id":""}`, dealhubTestSecret); err != nil || got != `{"host":"api.dealhub.io"}` {
		t.Errorf("a secret alone: %s, %v", got, err)
	}
	var inv *InvalidError
	for name, c := range map[string]struct{ settings, secret string }{
		"no secret":              {`{"host":"api.dealhub.io"}`, "  "},
		"a secret with a space":  {`{"host":"api.dealhub.io"}`, "abc def"},
		"no host":                {`{"client_id":"a"}`, dealhubTestSecret},
		"another domain":         {`{"host":"api.dealhub.com"}`, dealhubTestSecret},
		"a domain ending so":     {`{"host":"dealhub.io.example.com"}`, dealhubTestSecret},
		"a name past dealhub.io": {`{"host":"acme.dealhub.io.example.com"}`, dealhubTestSecret},
		"two names":              {`{"host":"a.b.dealhub.io"}`, dealhubTestSecret},
		"dealhub.io itself":      {`{"host":"dealhub.io"}`, dealhubTestSecret},
		"http":                   {`{"host":"http://api.dealhub.io"}`, dealhubTestSecret},
		"a port":                 {`{"host":"api.dealhub.io:8443"}`, dealhubTestSecret},
		"https's own port":       {`{"host":"https://api.dealhub.io:443/quotes"}`, dealhubTestSecret},
		"an empty port":          {`{"host":"api.dealhub.io:"}`, dealhubTestSecret},
		"a user":                 {`{"host":"https://me@api.dealhub.io"}`, dealhubTestSecret},
		"a dotted client ID":     {`{"host":"api.dealhub.io","client_id":"a.b"}`, dealhubTestSecret},
		"a spaced client ID":     {`{"host":"api.dealhub.io","client_id":"a b"}`, dealhubTestSecret},
		"an unknown setting":     {`{"host":"api.dealhub.io","region":"eu"}`, dealhubTestSecret},
	} {
		if _, err := prepare(c.settings, c.secret); !errors.As(err, &inv) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if host, err := k.Target(json.RawMessage(`{"host":"service-eu2.dealhub.io"}`)); err != nil || host != "service-eu2.dealhub.io" {
		t.Errorf("Target = %q, %v", host, err)
	}
	if _, err := k.Target(json.RawMessage(`{"host":"evil.example.com"}`)); !errors.As(err, &inv) {
		t.Errorf("Target of another host: %v", err)
	}
	if hint := k.Hint(" " + dealhubTestSecret + " "); hint == dealhubTestSecret || !strings.HasSuffix(hint, "s9s9") {
		t.Errorf("Hint = %q", hint)
	}
	if k.MinInterval(Source{}) != 24*time.Hour {
		t.Errorf("MinInterval = %v", k.MinInterval(Source{}))
	}
	if streams := k.Streams(Source{}); len(streams) != 1 || streams[0].Name != "quote_documents" || streams[0].Format != PDF ||
		streams[0].Table != "quotes" {
		t.Errorf("Streams = %+v", streams)
	}
}

func TestDealhubDiscover(t *testing.T) {
	ctx := context.Background()
	names := func(d Discovery) ([]string, []string) {
		var tables, out []string
		for _, t := range d.Tables {
			tables = append(tables, t.Name)
		}
		for _, u := range d.Unavailable {
			out = append(out, u.Name+": "+u.Reason)
		}
		return tables, out
	}
	t.Run("lists every table, with previews from five quotes read whole", func(t *testing.T) {
		d := newDealhubInstance(t)
		k := dealhubTestKind(t, d.serve())
		got, err := k.Discover(ctx, dealhubTestSource(false))
		if err != nil {
			t.Fatal(err)
		}
		tables, out := names(got)
		if !slices.Equal(tables, []string{"quotes", "quote_line_items", "quote_answers", "quote_approvals", "users", "versions", "products"}) ||
			len(out) != 0 {
			t.Fatalf("tables %v, unavailable %v", tables, out)
		}
		byName := map[string]Table{}
		for _, table := range got.Tables {
			byName[table.Name] = table
		}
		if !slices.Equal(byName["quote_approvals"].PrimaryKey, []string{"dealhub_quote_id", "position"}) ||
			!reflect.DeepEqual(byName["quotes"].ForeignKeys, []ForeignKey{foreignKey("version_id", "versions", "version_id")}) ||
			!reflect.DeepEqual(byName["products"].PrimaryKey, []string{"version_id", "sku"}) {
			t.Fatalf("tables = %+v", got.Tables)
		}
		// Five quotes listed: the draft keeps its listed row.
		if n := len(byName["quotes"].Preview); n != 5 || !strings.Contains(string(byName["quotes"].Preview[0]), `"account_name":"Acme Corp"`) {
			t.Fatalf("quotes preview = %s", byName["quotes"].Preview)
		}
		if n := len(byName["quote_line_items"].Preview); n != 2 {
			t.Fatalf("line items preview = %s", byName["quote_line_items"].Preview)
		}
		if p := byName["users"].Preview; len(p) != 2 || strings.Contains(string(p[0]), "phone") || strings.Contains(string(p[0]), "street") {
			t.Fatalf("users preview = %s", p)
		}
		if p := byName["products"].Preview; len(p) != 2 || !strings.Contains(string(p[0]), `"attributes":{"color":"blue","tier":"gold"}`) {
			t.Fatalf("products preview = %s", p)
		}
		if d.requests("/api/v2/quotes?") != 1 || !slices.Contains(d.calls, "/api/v2/quotes?limit=5&offset=0") {
			t.Fatalf("calls = %v", d.calls)
		}
	})
	t.Run("a sync's discovery reads one quote id and no details", func(t *testing.T) {
		d := newDealhubInstance(t)
		got, err := dealhubTestKind(t, d.serve()).Discover(ctx, dealhubTestSource(true))
		if err != nil || len(got.Tables) != 7 || got.Tables[0].Preview != nil {
			t.Fatalf("%+v, %v", got, err)
		}
		if !slices.Equal(d.calls, []string{"/api/v2/quotes?limit=1&offset=0", "/api/v1/versions?",
			"/api/v1/version/v_live/products?limit=1&offset=0&product_option=ALL", "/api/v1/users?"}) {
			t.Fatalf("calls = %v", d.calls)
		}
	})
	t.Run("a token DealHub doesn't let read users and versions leaves them, and products, out", func(t *testing.T) {
		d := newDealhubInstance(t)
		d.refuse["/api/v1/users"] = dealhubRefusal{http.StatusForbidden, "The token does not match the user"}
		d.refuse["/api/v1/versions"] = dealhubRefusal{http.StatusForbidden, "The token does not match the user"}
		got, err := dealhubTestKind(t, d.serve()).Discover(ctx, dealhubTestSource(false))
		if err != nil {
			t.Fatal(err)
		}
		tables, out := names(got)
		why := "DealHub doesn't let this token read %s (The token does not match the user); use a token an administrator made"
		if !slices.Equal(tables, []string{"quotes", "quote_line_items", "quote_answers", "quote_approvals"}) ||
			!slices.Equal(out, []string{"users: " + fmt.Sprintf(why, "users"), "versions: " + fmt.Sprintf(why, "versions"),
				"products: " + fmt.Sprintf(why, "versions")}) {
			t.Fatalf("tables %v, unavailable %q", tables, out)
		}
		if len(got.Tables[0].ForeignKeys) != 0 {
			t.Fatalf("quotes keep a key to versions: %+v", got.Tables[0].ForeignKeys)
		}
	})
	t.Run("no active version leaves products out", func(t *testing.T) {
		d := newDealhubInstance(t)
		d.versions[0]["status"] = "INACTIVE"
		got, err := dealhubTestKind(t, d.serve()).Discover(ctx, dealhubTestSource(false))
		tables, out := names(got)
		if err != nil || slices.Contains(tables, "products") || !slices.Contains(tables, "versions") ||
			!slices.Equal(out, []string{"products: DealHub has no active version, so it has no product catalog to read; activate a version in DealHub"}) {
			t.Fatalf("tables %v, unavailable %q, %v", tables, out, err)
		}
	})
	t.Run("products the token may not read are left out alone", func(t *testing.T) {
		d := newDealhubInstance(t)
		d.refuse["/api/v1/version/v_live/products"] = dealhubRefusal{http.StatusForbidden, "Forbidden: missing permission"}
		got, err := dealhubTestKind(t, d.serve()).Discover(ctx, dealhubTestSource(false))
		tables, out := names(got)
		if err != nil || len(tables) != 6 || len(out) != 1 || !strings.HasPrefix(out[0], "products: DealHub doesn't let this token read products") {
			t.Fatalf("tables %v, unavailable %q, %v", tables, out, err)
		}
	})
	t.Run("a token DealHub rejects is the credential, naming the host", func(t *testing.T) {
		for name, edit := range map[string]func(*dealhubInstance){
			"Unauthenticated":     func(d *dealhubInstance) { d.auth = "Bearer another" },
			"a 403 with no words": func(d *dealhubInstance) { d.refuse["/api/v2/quotes"] = dealhubRefusal{http.StatusForbidden, ""} },
		} {
			d := newDealhubInstance(t)
			edit(d)
			_, err := dealhubTestKind(t, d.serve()).Discover(ctx, dealhubTestSource(false))
			var auth *AuthError
			var ref *RefusedError
			if !errors.As(err, &auth) || !errors.As(err, &ref) || !strings.HasPrefix(ref.Message,
				"DealHub rejected the API token on service-us2.dealhub.io;") || strings.Contains(err.Error(), dealhubTestSecret) {
				t.Errorf("%s: %v", name, err)
			}
		}
	})
	t.Run("a token that is one secret is sent alone", func(t *testing.T) {
		d := newDealhubInstance(t)
		d.auth = "Bearer " + dealhubTestSecret
		src := Source{Secret: dealhubTestSecret, Settings: json.RawMessage(`{"host":"api.dealhub.io"}`), ForSync: true}
		if _, err := dealhubTestKind(t, d.serve()).Discover(ctx, src); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a token that reads nothing is refused", func(t *testing.T) {
		d := newDealhubInstance(t)
		d.quotes, d.ghosts = nil, nil
		d.refuse["/api/v1/users"] = dealhubRefusal{http.StatusForbidden, "Not allowed"}
		d.refuse["/api/v1/versions"] = dealhubRefusal{http.StatusForbidden, "Not allowed"}
		_, err := dealhubTestKind(t, d.serve()).Discover(ctx, dealhubTestSource(false))
		var ref *RefusedError
		var auth *AuthError
		if !errors.As(err, &ref) || errors.As(err, &auth) || ref.Message != "this DealHub token reads no quotes, users or versions on "+
			"service-us2.dealhub.io; use a token an administrator made on your instance's host" {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a 400 is DealHub's words, never the credential or a setting", func(t *testing.T) {
		for words, want := range map[string]string{
			"Cannot complete request execution as there is no active Version configured.": "DealHub refused to read its quotes because no version is active; activate a version in DealHub",
			"Request failed: something else":                                              "DealHub refused to read its quotes: Request failed: something else",
		} {
			d := newDealhubInstance(t)
			d.refuse["/api/v2/quotes"] = dealhubRefusal{http.StatusBadRequest, words}
			_, err := dealhubTestKind(t, d.serve()).Discover(ctx, dealhubTestSource(false))
			var ref *RefusedError
			var auth *AuthError
			var inv *InvalidError
			if !errors.As(err, &ref) || errors.As(err, &auth) || errors.As(err, &inv) || ref.Message != want {
				t.Errorf("%q: %v", words, err)
			}
		}
	})
}

func TestDealhubSync(t *testing.T) {
	everything := []string{"quotes", "quote_line_items", "quote_answers", "quote_approvals", "users", "versions", "products"}
	t.Run("reads every table in one pass", func(t *testing.T) {
		d := newDealhubInstance(t)
		k := dealhubTestKind(t, d.serve())
		rows, err := dealhubPass(k, dealhubTestSource(true), noDocuments{}, everything...)
		if err != nil {
			t.Fatal(err)
		}
		// The quote gone since it was listed is left out; the draft keeps
		// the row the list gave it.
		if ids := dealhubColumn(rows["quotes"], "dealhub_quote_id"); !slices.Equal(ids, []string{"q_won", "q_sent", "q_word", "q_archived", "q_draft"}) {
			t.Fatalf("quotes = %v", ids)
		}
		won := dealhubJSON(t, `{"dealhub_quote_id":"q_won","status":"Won","quote_upgrade_required":false,
			"external_opportunity_id":"006Hs00001","external_quote_id":null,"external_customer_id":"001Hs00001","customer_id":"c_acme",
			"account_name":"Acme Corp","contact_name":"Ada Lovelace","contact_email":"ada@example.com","dealhub_opportunity_id":"o_1",
			"dealhub_quote_name":"  Acme   renewal ","dealhub_quote_number":"Q-1001","primary_quote":true,"created_by":"rep@example.com",
			"creation_date":"2024-03-01T09:15:00Z","submitted_by":"rep@example.com","submission_date":"2024-03-02T10:00:00Z",
			"expiration_date":"2024-04-01","won_date":"2024-03-05T16:30:00Z","geo_code":"US","currency":"USD","playbook":"Enterprise",
			"quote_url":"https://service-us2.dealhub.io/quote/q_won","version_id":"v_live","total_list_price":1000,"total_net_price":900,
			"total_discount":10,"sales_discount":5,"deal_room_url":"https://service-us2.dealhub.io/dealroom/o_1"}`)
		if !reflect.DeepEqual(rows["quotes"][0], won) {
			t.Fatalf("q_won = %v", rows["quotes"][0])
		}
		if draft := rows["quotes"][4]; !reflect.DeepEqual(draft, map[string]any{"dealhub_quote_id": "q_draft", "status": "Draft",
			"quote_upgrade_required": true}) {
			t.Fatalf("draft = %v", draft)
		}
		if items := rows["quote_line_items"]; len(items) != 2 || !reflect.DeepEqual(items[0], dealhubJSON(t, `{"dealhub_quote_id":"q_won",
			"id":"li_1","sku":"PLAT","name":"Platform","ordinal":1,"list_price":800,"net_price":720,
			"partner_discounts":[{"name":"Reseller","discount":5,"price":684}],"attributes":{"term":"12 months"},
			"product_factors":{"seats":"40"}}`)) || items[1]["bundle_ref"] != "PLAT" {
			t.Fatalf("line items = %v", items)
		}
		if answers := rows["quote_answers"]; len(answers) != 2 || !reflect.DeepEqual(answers[0], dealhubJSON(t, `{"dealhub_quote_id":"q_won",
			"position":1,"group_id":"g_1","group_name":"Terms","question_id":"qq_1","question":"Contract & term?","answer":"24 months"}`)) ||
			answers[1]["position"] != 2.0 || answers[1]["answer"] != nil {
			t.Fatalf("answers = %v", answers)
		}
		if approvals := rows["quote_approvals"]; len(approvals) != 2 || approvals[0]["position"] != 1.0 || approvals[1]["position"] != 2.0 ||
			approvals[0]["review_date"] != "2024-03-02T11:00:00Z" || approvals[1]["status"] != "approved" || approvals[1]["reviewer_comment"] != nil {
			t.Fatalf("approvals = %v", approvals)
		}
		if users := rows["users"]; len(users) != 2 || !reflect.DeepEqual(users[0], dealhubJSON(t, `{"login":"admin@example.com","id":"u_1",
			"email":"admin@example.com","name":"Ada Admin","position":"Admin","country":"US","company":"Acme","is_active":true}`)) {
			t.Fatalf("users = %v", users)
		}
		if versions := dealhubColumn(rows["versions"], "version_id"); !slices.Equal(versions, []string{"v_live", "v_old"}) ||
			rows["versions"][0]["comment"] != nil {
			t.Fatalf("versions = %v", rows["versions"])
		}
		if products := rows["products"]; len(products) != 2 || !reflect.DeepEqual(products[0], dealhubJSON(t, `{"version_id":"v_live",
			"sku":"PLAT","name":"Platform","type":"BUNDLE","description":"The platform","price":{"USD":"800.00","EUR":"740.00"},
			"attributes":{"color":"blue","tier":"gold"},"bundle_items":["SUP"]}`)) || products[1]["attributes"] != nil {
			t.Fatalf("products = %v", products)
		}
		// Only the active version's products are read, and a sync without
		// its documents' table asks for none.
		if d.requests("/api/v1/version/v_old") != 0 || d.requests("/api/v1/quote/") != 0 {
			t.Fatalf("calls = %v", d.calls)
		}
	})
	t.Run("asks a quote's details only for the tables read", func(t *testing.T) {
		d := newDealhubInstance(t)
		k := dealhubTestKind(t, d.serve())
		if _, err := dealhubPass(k, dealhubTestSource(true), noDocuments{}, "quote_line_items"); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(d.calls, "/api/v2/quote/q_won?feature=deal_room_info&feature=info&feature=line_items&feature=summary") ||
			d.requests("/api/v1/") != 0 {
			t.Fatalf("calls = %v", d.calls)
		}
	})
	t.Run("lists quotes the guide's way too", func(t *testing.T) {
		dealhubShrink(t, &dealhubQuotePage, 2)
		d := newDealhubInstance(t)
		d.topMore = true
		rows, err := dealhubPass(dealhubTestKind(t, d.serve()), dealhubTestSource(true), noDocuments{}, "quotes")
		// Each page starts at the one before's last quote: offsets 0 to 4
		// of six listed.
		if err != nil || len(rows["quotes"]) != 5 || d.requests("/api/v2/quotes?") != 5 {
			t.Fatalf("%d quotes, %v; calls %v", len(rows["quotes"]), err, d.calls)
		}
	})
	t.Run("reads a quote listed on two pages once", func(t *testing.T) {
		dealhubShrink(t, &dealhubQuotePage, 2)
		d := newDealhubInstance(t)
		added := false
		d.before = func(path string) {
			// Once the first page is read, a new quote comes first: the
			// second page repeats the first's last.
			if path == "/api/v2/quotes" && len(d.calls) > 1 && !added {
				added = true
				d.quotes = append([]map[string]any{dealhubSubmitted("q_new", "Submitted", "2024-05-01 08:00:00")}, d.quotes...)
			}
		}
		rows, err := dealhubPass(dealhubTestKind(t, d.serve()), dealhubTestSource(true), noDocuments{}, "quotes")
		ids := dealhubColumn(rows["quotes"], "dealhub_quote_id")
		if err != nil || len(ids) != 5 || slices.Contains(ids, "q_new") || len(slices.Compact(slices.Sorted(slices.Values(ids)))) != 5 {
			t.Fatalf("quotes %v, %v", ids, err)
		}
	})
	t.Run("lists again when a quote leaves the list ahead of the page read", func(t *testing.T) {
		dealhubShrink(t, &dealhubQuotePage, 2)
		d := newDealhubInstance(t)
		lists := 0
		d.before = func(path string) {
			// Once the first page is read, q_won leaves the list: every quote
			// after it moves back a place, q_word onto the page just read.
			if path == "/api/v2/quotes" {
				if lists++; lists == 2 {
					d.quotes = d.quotes[1:]
				}
			}
		}
		rows, err := dealhubPass(dealhubTestKind(t, d.serve()), dealhubTestSource(true), noDocuments{}, "quotes")
		ids := dealhubColumn(rows["quotes"], "dealhub_quote_id")
		if err != nil || !slices.Equal(ids, []string{"q_sent", "q_word", "q_archived", "q_draft"}) {
			t.Fatalf("quotes %v, %v", ids, err)
		}
		// The first list stopped at its second page; the second read it all.
		if n := d.requests("/api/v2/quotes?"); n != 2+4 {
			t.Fatalf("%d list requests; calls %v", n, d.calls)
		}
	})
	t.Run("a list that keeps moving fails before any quote is read", func(t *testing.T) {
		dealhubShrink(t, &dealhubQuotePage, 2)
		d := newDealhubInstance(t)
		for i := range 10 {
			d.quotes = append(d.quotes, dealhubSubmitted(fmt.Sprintf("q_%d", i), "Submitted", "2024-01-01 08:00:00"))
		}
		d.before = func(path string) {
			// Every second page of a list finds the first quote gone.
			if path == "/api/v2/quotes" && strings.HasSuffix(d.calls[len(d.calls)-1], "offset=1") {
				d.quotes = d.quotes[1:]
			}
		}
		rows, err := dealhubPass(dealhubTestKind(t, d.serve()), dealhubTestSource(true), noDocuments{}, "quotes")
		var ref *RefusedError
		if !errors.As(err, &ref) || len(rows["quotes"]) != 0 || d.requests("/api/v2/quote/") != 0 ||
			ref.Message != "DealHub's list of quotes kept changing while Helix read it; Helix will read it again" {
			t.Fatalf("%v, %d rows", err, len(rows["quotes"]))
		}
		if n := d.requests("/api/v2/quotes?"); n != 2*dealhubListTries {
			t.Fatalf("%d list requests, want two a try", n)
		}
	})
	t.Run("waits on a few quotes at once and writes them in the list's order", func(t *testing.T) {
		d := newDealhubInstance(t)
		d.ghosts = nil
		for i := range 12 {
			d.quotes = append(d.quotes, dealhubSubmitted(fmt.Sprintf("q_%02d", i), "Submitted", "2024-01-01 08:00:00"))
		}
		d.slow = 30 * time.Millisecond
		rows, err := dealhubPass(dealhubTestKind(t, d.serve()), dealhubTestSource(true), noDocuments{}, "quotes")
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"q_won", "q_sent", "q_word", "q_archived", "q_draft"}
		for i := range 12 {
			want = append(want, fmt.Sprintf("q_%02d", i))
		}
		if ids := dealhubColumn(rows["quotes"], "dealhub_quote_id"); !slices.Equal(ids, want) {
			t.Fatalf("quotes = %v", ids)
		}
		if most := d.most.Load(); most < 2 || most > int32(dealhubInFlight) {
			t.Fatalf("%d quotes' details asked at once, want 2 to %d", most, dealhubInFlight)
		}
	})
	t.Run("one at a time when the window is one", func(t *testing.T) {
		dealhubShrink(t, &dealhubInFlight, 1)
		d := newDealhubInstance(t)
		d.slow = 10 * time.Millisecond
		if _, err := dealhubPass(dealhubTestKind(t, d.serve()), dealhubTestSource(true), noDocuments{}, "quotes"); err != nil {
			t.Fatal(err)
		}
		if most := d.most.Load(); most != 1 {
			t.Fatalf("%d quotes' details asked at once", most)
		}
	})
	t.Run("a quote's details that fail stop the rest and fail the read", func(t *testing.T) {
		d := newDealhubInstance(t)
		d.refuse["/api/v2/quote/q_won"] = dealhubRefusal{http.StatusBadRequest, "Invalid feature requested"}
		rows, err := dealhubPass(dealhubTestKind(t, d.serve()), dealhubTestSource(true), noDocuments{}, "quotes")
		var ref *RefusedError
		if !errors.As(err, &ref) || len(rows["quotes"]) != 0 {
			t.Fatalf("%v, rows %v", err, rows["quotes"])
		}
	})
	t.Run("an instance with more quotes than DealHub lists fails before writing any", func(t *testing.T) {
		dealhubShrink(t, &dealhubQuotePage, 2)
		dealhubShrink(t, &dealhubMaxOffset, 4)
		d := newDealhubInstance(t)
		// Seven listed: the page at offset 4 says more follow.
		d.quotes = append(d.quotes, dealhubSubmitted("q_6", "Submitted", "2024-01-01 08:00:00"))
		rows, err := dealhubPass(dealhubTestKind(t, d.serve()), dealhubTestSource(true), noDocuments{}, "quotes", "quote_line_items")
		var ref *RefusedError
		if !errors.As(err, &ref) || len(rows["quotes"]) != 0 || len(rows["quote_line_items"]) != 0 || d.requests("/api/v2/quote/") != 0 ||
			ref.Message != "this DealHub instance has more quotes than DealHub's API lists (at most 6), so Helix can't read every quote "+
				"and reads none rather than part of them" {
			t.Fatalf("%v, %d rows", err, len(rows["quotes"]))
		}
		// Six listed reach the last page DealHub serves.
		d = newDealhubInstance(t)
		rows, err = dealhubPass(dealhubTestKind(t, d.serve()), dealhubTestSource(true), noDocuments{}, "quotes")
		if err != nil || len(rows["quotes"]) != 5 {
			t.Fatalf("%v, %d rows", err, len(rows["quotes"]))
		}
	})
	t.Run("a list that says more follow after an empty page fails", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"info":{"more_results_matching_the_request":true},"quotes":[]}`))
		}))
		t.Cleanup(server.Close)
		_, err := dealhubPass(dealhubTestKind(t, server.URL), dealhubTestSource(true), noDocuments{}, "quotes")
		var ref *RefusedError
		if !errors.As(err, &ref) || ref.Message != "DealHub's list of quotes ended early; Helix will read it again" {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("answers that aren't DealHub's fail", func(t *testing.T) {
		for body, want := range map[string]string{
			`{"info":{}}`:   "an answer without its quotes",
			`{"quotes":[]}`: "an answer that doesn't say whether more quotes follow",
			`{"info":{"more_results_matching_the_request":false},"quotes":[{"status":"Won"}]}`: "a quote without its id",
		} {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(body)) }))
			_, err := dealhubPass(dealhubTestKind(t, server.URL), dealhubTestSource(true), noDocuments{}, "quotes")
			server.Close()
			if err == nil || !strings.HasSuffix(err.Error(), want) {
				t.Errorf("%s: %v", body, err)
			}
		}
	})
	t.Run("a quote's details refused for good fail the read in DealHub's words, never as the credential", func(t *testing.T) {
		d := newDealhubInstance(t)
		d.refuse["/api/v2/quote/q_sent"] = dealhubRefusal{http.StatusBadRequest, "Invalid feature requested"}
		_, err := dealhubPass(dealhubTestKind(t, d.serve()), dealhubTestSource(true), noDocuments{}, "quotes")
		var ref *RefusedError
		var auth *AuthError
		var inv *InvalidError
		if !errors.As(err, &ref) || errors.As(err, &auth) || errors.As(err, &inv) ||
			ref.Message != "DealHub refused to read quote q_sent: Invalid feature requested" {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a 403 of other words is a refusal; Unauthenticated is the credential", func(t *testing.T) {
		for words, rejected := range map[string]bool{"The token does not match the user": false, "Unauthenticated": true} {
			d := newDealhubInstance(t)
			d.refuse["/api/v2/quote/q_sent"] = dealhubRefusal{http.StatusForbidden, words}
			_, err := dealhubPass(dealhubTestKind(t, d.serve()), dealhubTestSource(true), noDocuments{}, "quotes")
			var auth *AuthError
			if err == nil || errors.As(err, &auth) != rejected {
				t.Errorf("%q: %v", words, err)
			}
		}
	})
	t.Run("waits out a rate limit and retries a server error", func(t *testing.T) {
		d := newDealhubInstance(t)
		d.limited, d.failing, d.retryAfter = 2, 2, "1"
		rows, err := dealhubPass(dealhubTestKind(t, d.serve()), dealhubTestSource(true), noDocuments{}, "users")
		if err != nil || len(rows["users"]) != 2 || d.requests("/api/v1/users") != 5 {
			t.Fatalf("%v, calls %v", err, d.calls)
		}
	})
	t.Run("a rate limit that asks too long is refused with when it lifts", func(t *testing.T) {
		d := newDealhubInstance(t)
		d.limited, d.retryAfter = 1, "3600"
		_, err := dealhubPass(dealhubTestKind(t, d.serve()), dealhubTestSource(true), noDocuments{}, "users")
		var limit *RateLimitError
		if !errors.As(err, &limit) || time.Until(limit.Until) < 59*time.Minute || d.requests("/api/v1/users") != 1 {
			t.Fatalf("%v, calls %v", err, d.calls)
		}
	})
	t.Run("a server that keeps failing is refused after three retries", func(t *testing.T) {
		d := newDealhubInstance(t)
		d.failing = 10
		_, err := dealhubPass(dealhubTestKind(t, d.serve()), dealhubTestSource(true), noDocuments{}, "users")
		var ref *RefusedError
		var auth *AuthError
		if !errors.As(err, &ref) || errors.As(err, &auth) || ref.Message != "DealHub failed to answer; Helix will retry" ||
			d.requests("/api/v1/users") != 4 {
			t.Fatalf("%v, calls %v", err, d.calls)
		}
	})
	t.Run("pages products, and fails on an answer DealHub says is short", func(t *testing.T) {
		dealhubShrink(t, &dealhubProductPage, 1)
		d := newDealhubInstance(t)
		rows, err := dealhubPass(dealhubTestKind(t, d.serve()), dealhubTestSource(true), noDocuments{}, "products")
		if err != nil || !slices.Equal(dealhubColumn(rows["products"], "sku"), []string{"PLAT", "SUP"}) ||
			d.requests("/api/v1/version/v_live/products") != 2 {
			t.Fatalf("%v, rows %v, calls %v", err, rows["products"], d.calls)
		}
		d = newDealhubInstance(t)
		d.partial = "Timeout while reading attributes"
		_, err = dealhubPass(dealhubTestKind(t, d.serve()), dealhubTestSource(true), noDocuments{}, "products")
		var ref *RefusedError
		if !errors.As(err, &ref) || ref.Message != "DealHub returned the products of version v_live incompletely; Helix will read them again" {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a version with more products than DealHub lists fails", func(t *testing.T) {
		dealhubShrink(t, &dealhubProductPage, 1)
		dealhubShrink(t, &dealhubMaxOffset, 0)
		_, err := dealhubPass(dealhubTestKind(t, newDealhubInstance(t).serve()), dealhubTestSource(true), noDocuments{}, "products")
		var ref *RefusedError
		if !errors.As(err, &ref) || ref.Message != "version v_live has more products than DealHub's API lists (at most 1), so Helix "+
			"reads none rather than part of them" {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("products without an active version, and users or versions refused, fail", func(t *testing.T) {
		d := newDealhubInstance(t)
		d.versions[0]["status"] = "INACTIVE"
		_, err := dealhubPass(dealhubTestKind(t, d.serve()), dealhubTestSource(true), noDocuments{}, "products")
		var ref *RefusedError
		if !errors.As(err, &ref) || !strings.HasPrefix(ref.Message, "DealHub has no active version") {
			t.Fatalf("err = %v", err)
		}
		for _, table := range []string{"users", "versions"} {
			d := newDealhubInstance(t)
			d.refuse["/api/v1/"+table] = dealhubRefusal{http.StatusForbidden, "Not allowed"}
			_, err := dealhubPass(dealhubTestKind(t, d.serve()), dealhubTestSource(true), noDocuments{}, table)
			if !errors.As(err, &ref) || !strings.HasPrefix(ref.Message, "DealHub doesn't let this token read "+table) {
				t.Errorf("%s: %v", table, err)
			}
		}
	})
	t.Run("a table DealHub has none of is a setting", func(t *testing.T) {
		_, err := dealhubPass(dealhubTestKind(t, "http://unused"), dealhubTestSource(true), noDocuments{}, "contacts")
		var inv *InvalidError
		if !errors.As(err, &inv) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a token's requests share one pace", func(t *testing.T) {
		d := newDealhubInstance(t)
		k := dealhubTestKind(t, d.serve())
		dealhubEvery = 40 * time.Millisecond
		if a, again, b := k.pace("a"), k.pace("a"), k.pace("b"); a != again || a == b {
			t.Fatal("a token's limiter isn't its own")
		}
		start := time.Now()
		if _, err := k.Discover(context.Background(), dealhubTestSource(true)); err != nil {
			t.Fatal(err)
		}
		// Four requests, one every 40ms.
		if took := time.Since(start); took < 120*time.Millisecond {
			t.Fatalf("four requests took %v", took)
		}
	})
}

// dealhubPaused is granolaDocs with its stream paused.
type dealhubPaused struct{ *granolaDocs }

func (dealhubPaused) Paused(string) bool { return true }

func TestDealhubDocuments(t *testing.T) {
	ctx := context.Background()
	stream := "quote_documents"
	version := func(status, submitted, won string) string {
		row := map[string]any{"dealhub_quote_id": "q", "status": status, "submission_date": submitted}
		if won != "" {
			row["won_date"] = won
		}
		return dealhubDocOf(row).version
	}
	t.Run("offers submitted quotes' PDFs newest first, dropping those DealHub has none of", func(t *testing.T) {
		d := newDealhubInstance(t)
		docs := &granolaDocs{want: map[string]bool{stream: true}}
		sink := &rowSink{}
		if _, err := dealhubTestKind(t, d.serve()).SyncDocuments(ctx, dealhubTestSource(true), Table{Name: "quotes"}, sink, docs); err != nil {
			t.Fatal(err)
		}
		if len(sink.rows) != 5 {
			t.Fatalf("rows = %v", sink.rows)
		}
		// Neither the draft nor the archived quote is offered; the one
		// generated as Word is dropped.
		won := version("Won", "2024-03-02T10:00:00Z", "2024-03-05T16:30:00Z")
		if !slices.Equal(docs.offers, []string{
			stream + " q_sent " + version("Submitted", "2024-04-01T08:00:00Z", ""),
			stream + " q_won " + won,
			stream + " q_word " + version("Submitted", "2024-02-01T08:00:00Z", ""),
		}) || !slices.Equal(docs.putNames(), []string{stream + " q_sent", stream + " q_won"}) ||
			!slices.Equal(docs.drops, []string{stream + " q_word"}) {
			t.Fatalf("offers %q, puts %v, drops %v", docs.offers, docs.putNames(), docs.drops)
		}
		got := docs.puts[1].doc
		if got.ExternalID != "q_won" || got.Version != won || !strings.HasPrefix(won, "1|") ||
			!got.At.Equal(time.Date(2024, 3, 5, 16, 30, 0, 0, time.UTC)) || got.Title != "Acme renewal (Q-1001)" ||
			got.URL != "https://service-us2.dealhub.io/quote/q_won" || string(got.Text) != "%PDF-1.7 won" {
			t.Fatalf("document = %+v", got)
		}
		// A link that isn't https is none.
		if sent := docs.puts[0].doc; sent.URL != "" || sent.Title != "Quote q_sent" ||
			!sent.At.Equal(time.Date(2024, 4, 1, 8, 0, 0, 0, time.UTC)) {
			t.Fatalf("sent = %+v", sent)
		}
		if version("Won", "2024-03-02T10:00:00Z", "2024-03-05T16:30:00Z") == version("Submitted", "2024-03-02T10:00:00Z", "") {
			t.Fatal("a quote won keeps its submitted version")
		}
	})
	t.Run("asks for no PDF the stream holds or doesn't want, and none while it's paused", func(t *testing.T) {
		d := newDealhubInstance(t)
		docs := &granolaDocs{want: map[string]bool{}}
		if _, err := dealhubTestKind(t, d.serve()).SyncDocuments(ctx, dealhubTestSource(true), Table{Name: "quotes"}, &rowSink{}, docs); err != nil {
			t.Fatal(err)
		}
		if len(docs.offers) != 3 || d.requests("/api/v1/quote/") != 0 {
			t.Fatalf("offers %q, calls %v", docs.offers, d.calls)
		}
		d = newDealhubInstance(t)
		paused := dealhubPaused{&granolaDocs{want: map[string]bool{stream: true}}}
		if _, err := dealhubTestKind(t, d.serve()).SyncDocuments(ctx, dealhubTestSource(true), Table{Name: "quotes"}, &rowSink{}, paused); err != nil {
			t.Fatal(err)
		}
		if len(paused.offers) != 0 || d.requests("/api/v1/quote/") != 0 {
			t.Fatalf("offers %q, calls %v", paused.offers, d.calls)
		}
	})
	t.Run("drops an answer that is no PDF, or one past the size a document takes", func(t *testing.T) {
		d := newDealhubInstance(t)
		d.docs["q_sent"] = []byte("<html>Sign in</html>")
		d.docs["q_won"] = append([]byte("%PDF-1.7 "), bytes.Repeat([]byte("x"), config.MaxDocumentBytes)...)
		docs := &granolaDocs{want: map[string]bool{stream: true}}
		if _, err := dealhubTestKind(t, d.serve()).SyncDocuments(ctx, dealhubTestSource(true), Table{Name: "quotes"}, &rowSink{}, docs); err != nil {
			t.Fatal(err)
		}
		if len(docs.puts) != 0 || !slices.Equal(docs.drops, []string{stream + " q_sent", stream + " q_won", stream + " q_word"}) {
			t.Fatalf("puts %v, drops %v", docs.putNames(), docs.drops)
		}
	})
	t.Run("drops the PDF DealHub says a quote has none of, and keeps the one held on other words", func(t *testing.T) {
		for words, dropped := range map[string]bool{
			"Cannot retrieve the document for the quote in 'Draft' status.":               true,
			"Entity (ID = q_sent) not found":                                              true,
			"EXCEL is not supported by the quote playbook.":                               true,
			"Cannot generate PDF for the submitted quote (submitted with EXCEL)":          true,
			"The quote does not have a template specified.":                               true,
			"Cannot complete request execution as there is no active Version configured.": false,
			"Unexpected error": false,
		} {
			d := newDealhubInstance(t)
			d.refuse["/api/v1/quote/q_sent/document"] = dealhubRefusal{http.StatusBadRequest, words}
			docs := &granolaDocs{want: map[string]bool{stream: true}}
			sink := &rowSink{}
			_, err := dealhubTestKind(t, d.serve()).SyncDocuments(ctx, dealhubTestSource(true), Table{Name: "quotes"}, sink, docs)
			switch {
			case err != nil || len(sink.rows) != 5:
				t.Errorf("%q: %v, %d rows", words, err, len(sink.rows))
			case dropped && !slices.Contains(docs.drops, stream+" q_sent"):
				t.Errorf("%q: drops %v", words, docs.drops)
			case !dropped && (slices.Contains(docs.drops, stream+" q_sent") || slices.Contains(docs.putNames(), stream+" q_sent") ||
				!slices.Contains(docs.putNames(), stream+" q_won")):
				// Neither put nor dropped: the stream keeps the version it holds.
				t.Errorf("%q: puts %v, drops %v", words, docs.putNames(), docs.drops)
			}
		}
	})
	t.Run("a PDF DealHub fails to give is left as held, and the tables still publish", func(t *testing.T) {
		d := newDealhubInstance(t)
		d.refuse["/api/v1/quote/q_sent/document"] = dealhubRefusal{http.StatusInternalServerError, "Internal server error"}
		docs := &granolaDocs{want: map[string]bool{stream: true}}
		rows, err := dealhubPass(dealhubTestKind(t, d.serve()), dealhubTestSource(true), docs, "quotes", "quote_line_items")
		if err != nil || len(rows["quotes"]) != 5 || len(rows["quote_line_items"]) != 2 {
			t.Fatalf("%v, %d quotes", err, len(rows["quotes"]))
		}
		if !slices.Equal(docs.putNames(), []string{stream + " q_won"}) || !slices.Equal(docs.drops, []string{stream + " q_word"}) {
			t.Fatalf("puts %v, drops %v", docs.putNames(), docs.drops)
		}
		// Asked once and retried dealhubServerRetries times.
		if n := d.requests("/api/v1/quote/q_sent/document"); n != 1+dealhubServerRetries {
			t.Fatalf("%d requests for q_sent's PDF", n)
		}
	})
	t.Run("asks for no more PDFs once DealHub failed to give several in a row", func(t *testing.T) {
		dealhubShrink(t, &dealhubDocFailures, 2)
		dealhubShrink(t, &dealhubInFlight, 1)
		d := newDealhubInstance(t)
		for _, id := range []string{"q_sent", "q_won", "q_word"} {
			d.refuse["/api/v1/quote/"+id+"/document"] = dealhubRefusal{http.StatusBadRequest, "Unexpected error"}
		}
		docs := &granolaDocs{want: map[string]bool{stream: true}}
		rows, err := dealhubPass(dealhubTestKind(t, d.serve()), dealhubTestSource(true), docs, "quotes")
		if err != nil || len(rows["quotes"]) != 5 || len(docs.puts) != 0 || len(docs.drops) != 0 {
			t.Fatalf("%v, puts %v, drops %v", err, docs.putNames(), docs.drops)
		}
		// q_sent and q_won failed; q_word was never asked for.
		if d.requests("/api/v1/quote/q_word/document") != 0 || d.requests("/api/v1/quote/") != 2 {
			t.Fatalf("calls %v", d.calls)
		}
	})
	t.Run("a token rejected on a PDF fails the read as the credential", func(t *testing.T) {
		d := newDealhubInstance(t)
		d.refuse["/api/v1/quote/q_sent/document"] = dealhubRefusal{http.StatusForbidden, "Unauthenticated"}
		docs := &granolaDocs{want: map[string]bool{stream: true}}
		_, err := dealhubPass(dealhubTestKind(t, d.serve()), dealhubTestSource(true), docs, "quotes")
		var auth *AuthError
		if !errors.As(err, &auth) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a read that ends stops asking for PDFs and fails", func(t *testing.T) {
		d := newDealhubInstance(t)
		ctx, cancel := context.WithCancel(ctx)
		t.Cleanup(cancel)
		d.before = func(path string) {
			if strings.HasPrefix(path, "/api/v1/quote/") {
				cancel()
			}
		}
		docs := &granolaDocs{want: map[string]bool{stream: true}}
		_, err := dealhubTestKind(t, d.serve()).SyncDocuments(ctx, dealhubTestSource(true), Table{Name: "quotes"}, &rowSink{}, docs)
		if !errors.Is(err, context.Canceled) || len(docs.puts) != 0 {
			t.Fatalf("%v, puts %v", err, docs.putNames())
		}
	})
	t.Run("offers only the newest documents a stream keeps", func(t *testing.T) {
		d := newDealhubInstance(t)
		d.quotes, d.ghosts, d.docs = nil, nil, map[string][]byte{}
		base := time.Date(2023, 1, 1, 0, 0, 0, 0, time.UTC)
		for i := range config.MaxDocumentsPerStream + 3 {
			id := fmt.Sprintf("q_%04d", i)
			d.quotes = append(d.quotes, dealhubSubmitted(id, "Submitted", base.Add(time.Duration(i)*time.Hour).Format(time.DateTime)))
			d.docs[id] = []byte("%PDF-1.4")
		}
		docs := &granolaDocs{want: map[string]bool{stream: true}}
		if _, err := dealhubTestKind(t, d.serve()).SyncDocuments(ctx, dealhubTestSource(true), Table{Name: "quotes"}, &rowSink{}, docs); err != nil {
			t.Fatal(err)
		}
		names := docs.putNames()
		if len(names) != config.MaxDocumentsPerStream || names[0] != stream+" q_1002" || names[len(names)-1] != stream+" q_0003" {
			t.Fatalf("%d puts, first %s, last %s", len(names), names[0], names[len(names)-1])
		}
	})
}

func TestDealhubValues(t *testing.T) {
	for in, want := range map[any]any{
		"2024-03-01 09:15:00": "2024-03-01T09:15:00Z",
		"2024-02-30 09:15:00": "2024-02-30 09:15:00",
		"2024-03-01":          "2024-03-01",
		"":                    nil,
		"text":                "text",
		true:                  true,
		json.Number("1.5"):    json.Number("1.5"),
	} {
		if got := dealhubValue("f", in); got != want {
			t.Errorf("dealhubValue(%v) = %v", in, got)
		}
	}
	if got := dealhubMessage([]byte(`"plain words"`)); got != "plain words" {
		t.Errorf("a JSON string: %q", got)
	}
	if got := dealhubMessage([]byte(`{"message":"Unauthenticated"}`)); got != "Unauthenticated" {
		t.Errorf("the export's shape: %q", got)
	}
	if got := dealhubMessage([]byte("<html>\n  Bad gateway\n</html>")); got != "<html> Bad gateway </html>" {
		t.Errorf("text: %q", got)
	}
	if got := dealhubMessage([]byte(strings.Repeat("x", 400))); len(got) != 300+len("…") {
		t.Errorf("long words are cut: %d", len(got))
	}
	// A field of a shape DealHub doesn't name is left out.
	row := map[string]any{}
	dealhubFlatten(row, map[string]any{"ok_field": 1, "Bad-Field": 2, "1st": 3})
	if !reflect.DeepEqual(row, map[string]any{"ok_field": 1}) {
		t.Errorf("row = %v", row)
	}
	// A quote has a document only once submitted or won, past draft and
	// not archived, under an id a document can take.
	for name, row := range map[string]map[string]any{
		"a draft":         {"dealhub_quote_id": "q", "status": "Draft", "submission_date": "2024-01-01T00:00:00Z"},
		"archived":        {"dealhub_quote_id": "q", "status": "archived", "submission_date": "2024-01-01T00:00:00Z"},
		"never submitted": {"dealhub_quote_id": "q", "status": "ReadyToBeSent"},
		"a spaced id":     {"dealhub_quote_id": "q 1", "status": "Won", "won_date": "2024-01-01T00:00:00Z"},
	} {
		if dealhubDocOf(row) != nil {
			t.Errorf("%s has a document", name)
		}
	}
}
