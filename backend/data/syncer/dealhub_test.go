package syncer

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// dealhubTestID is the client ID the fixture's settings name; the fixture
// seals sk_test_abc as the client secret.
var dealhubTestID = "cid" + strings.Repeat("7", 9)

// dealhubResponseSchema is DealHub's schema name for its answers (the
// connector package's testdata, copied from DealHub's OpenAPI
// definitions), resolved with every object that lists its properties
// closed to them.
func dealhubResponseSchema(t *testing.T, name string) *jsonschema.Resolved {
	t.Helper()
	raw, err := os.ReadFile("../connector/testdata/dealhub_schemas.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Schemas map[string]any `json:"schemas"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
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
	b, _ := json.Marshal(file.Schemas)
	var defs map[string]*jsonschema.Schema
	if err := json.Unmarshal(bytes.ReplaceAll(b, []byte("#/components/schemas/"), []byte("#/$defs/")), &defs); err != nil {
		t.Fatal(err)
	}
	resolved, err := (&jsonschema.Schema{Ref: "#/$defs/" + name, Defs: defs}).Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

// dealhubDesk is a DealHub instance a test edits between syncs: its quotes
// as getQuoteById answers them, and each one's PDF. Its users, versions and
// products stay as they are. Every JSON answer is checked against DealHub's
// schema for it.
type dealhubDesk struct {
	mu     sync.Mutex
	quotes []map[string]any
	pdfs   map[string]string
	asked  []string
}

func dealhubDeskQuote(id, status, submitted, won string) map[string]any {
	info := map[string]any{"dealhub_quote_name": "Quote " + id, "account_name": "Acme Corp", "submission_date": submitted,
		"quote_url": "https://service-us2.dealhub.io/quote/" + id, "version_id": "v_live"}
	if won != "" {
		info["won_date"] = won
	}
	return map[string]any{"dealhub_quote_id": id, "status": status, "quote_upgrade_required": false, "info": info,
		"summary":    map[string]any{"currency": "USD", "total_net_price": 900},
		"line_items": []any{map[string]any{"id": "li_1", "sku": "PLAT", "name": "Platform", "net_price": 900}},
		"answers":    []any{map[string]any{"question_id": "qq_1", "question": "Term?", "answer": "12 months"}},
		"approvals":  []any{map[string]any{"reviewer": "boss@example.com", "step": 1, "status": "approved"}},
	}
}

func (d *dealhubDesk) serve(t *testing.T) string {
	schemas := map[string]*jsonschema.Resolved{}
	for _, name := range []string{"PaginatedQuotesResponse", "Quote", "Users", "Versions", "VersionProductsResponse", "ErrorResponse"} {
		schemas[name] = dealhubResponseSchema(t, name)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.asked = append(d.asked, r.URL.Path)
		answer := func(status int, schema string, v any) {
			b, _ := json.Marshal(v)
			var decoded any
			_ = json.Unmarshal(b, &decoded)
			if err := schemas[schema].Validate(decoded); err != nil {
				t.Errorf("the fake's %s answer isn't DealHub's: %v", schema, err)
			}
			w.WriteHeader(status)
			_, _ = w.Write(b)
		}
		if r.Header.Get("Authorization") != "Bearer "+dealhubTestID+".sk_test_abc" {
			answer(http.StatusForbidden, "ErrorResponse", map[string]any{"error": "Unauthenticated", "code": 403})
			return
		}
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		switch {
		case r.URL.Path == "/api/v2/quotes":
			offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			var page []map[string]any
			for _, q := range d.quotes[min(offset, len(d.quotes)):min(offset+limit, len(d.quotes))] {
				page = append(page, map[string]any{"dealhub_quote_id": q["dealhub_quote_id"], "status": q["status"],
					"quote_upgrade_required": false})
			}
			answer(http.StatusOK, "PaginatedQuotesResponse", map[string]any{"quotes": page, "info": map[string]any{
				"more_results_matching_the_request": offset+limit < len(d.quotes), "offset": strconv.Itoa(offset), "limit": strconv.Itoa(limit)}})
		case len(parts) == 4 && parts[2] == "quote":
			for _, q := range d.quotes {
				if q["dealhub_quote_id"] == parts[3] {
					answer(http.StatusOK, "Quote", q)
					return
				}
			}
			answer(http.StatusBadRequest, "ErrorResponse", map[string]any{"error": "Entity (ID = " + parts[3] + ") not found", "code": 400})
		case len(parts) == 5 && parts[4] == "document":
			pdf, ok := d.pdfs[parts[3]]
			if !ok {
				answer(http.StatusBadRequest, "ErrorResponse", map[string]any{"error": "The quote does not have a template specified.", "code": 400})
				return
			}
			_, _ = w.Write([]byte(pdf))
		case r.URL.Path == "/api/v1/users":
			answer(http.StatusOK, "Users", []any{map[string]any{"id": "u_1", "login": "admin@example.com", "name": "Ada Admin",
				"phone": "+1 555 0100", "is_active": true}})
		case r.URL.Path == "/api/v1/versions":
			answer(http.StatusOK, "Versions", []any{map[string]any{"version_id": "v_live", "name": "2024", "status": "ACTIVE"}})
		case len(parts) == 5 && parts[4] == "products":
			answer(http.StatusOK, "VersionProductsResponse", map[string]any{
				"info":     map[string]any{"version_id": parts[3], "more_results_matching_the_request": false},
				"products": []any{map[string]any{"sku": "PLAT", "name": "Platform", "type": "PRODUCT", "price": map[string]any{"USD": "900.00"}}},
			})
		default:
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// TestDealhubSyncs runs DealHub through the syncer on Free, which includes
// it: every sync reads every table in full, no more than once a day, and
// keeps each submitted quote's PDF. Once a quote is won and another
// deleted, the next sync replaces the first's PDF and drops the second's
// row and document.
func TestDealhubSyncs(t *testing.T) {
	desk := &dealhubDesk{
		quotes: []map[string]any{
			dealhubDeskQuote("q_1", "Submitted", "2024-03-02 10:00:00", ""),
			dealhubDeskQuote("q_2", "Submitted", "2024-04-01 08:00:00", ""),
			dealhubDeskQuote("q_3", "Draft", "", ""),
		},
		pdfs: map[string]string{"q_1": "%PDF-1.7 submitted", "q_2": "%PDF-1.7 two"},
	}
	f := newFixture(t, "http://unused", "dealhub", `{"host":"service-us2.dealhub.io","client_id":"`+dealhubTestID+`"}`, plan{code: "free"})
	endpoints := connector.DefaultEndpoints()
	endpoints.Dealhub = desk.serve(t)
	f.syncer.Catalog = connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})

	res := f.run(t, "sync-1")
	tables := []string{"products", "quote_answers", "quote_approvals", "quote_line_items", "quotes", "users", "versions"}
	if res.Mode != model.ConnectorSyncFull || res.MinEvery != 24*time.Hour || !slices.Equal(slices.Sorted(maps.Keys(f.store.tables)), tables) {
		t.Fatalf("mode = %s, floor = %s, tables = %v", res.Mode, res.MinEvery, slices.Sorted(maps.Keys(f.store.tables)))
	}
	if docs := f.held(t, "quote_documents"); len(docs) != 2 || docs["q_1"] != "%PDF-1.7 submitted" || docs["q_2"] != "%PDF-1.7 two" {
		t.Fatalf("documents = %q", docs)
	}
	if set := f.store.setOf("quote_documents"); set == nil || set.Name != "Quote documents" || set.Owner.ConnectorID != "conn-1" {
		t.Fatalf("set = %+v", set)
	}
	for table, want := range map[string]string{
		"quotes":           `"submission_date":"2024-03-02T10:00:00Z"`,
		"quote_line_items": `"dealhub_quote_id":"q_1","id":"li_1"`,
		"quote_answers":    `"position":1`,
		"quote_approvals":  `"reviewer":"boss@example.com"`,
		"products":         `"version_id":"v_live"`,
	} {
		if rows := strings.Join(f.snapshotRows(t, table), "\n"); !strings.Contains(rows, want) {
			t.Fatalf("%s = %s; want %s", table, rows, want)
		}
	}
	if users := strings.Join(f.snapshotRows(t, "users"), "\n"); strings.Contains(users, "phone") || !strings.Contains(users, `"id":"u_1"`) {
		t.Fatalf("users = %s", users)
	}

	desk.mu.Lock()
	desk.quotes = []map[string]any{
		dealhubDeskQuote("q_1", "Won", "2024-03-02 10:00:00", "2024-05-01 12:00:00"),
		dealhubDeskQuote("q_3", "Draft", "", ""),
	}
	desk.pdfs = map[string]string{"q_1": "%PDF-1.7 won"}
	desk.asked = nil
	desk.mu.Unlock()
	if res := f.run(t, "sync-2"); res.Mode != model.ConnectorSyncFull {
		t.Fatalf("mode = %s", res.Mode)
	}
	if docs := f.held(t, "quote_documents"); len(docs) != 1 || docs["q_1"] != "%PDF-1.7 won" {
		t.Fatalf("documents = %q", docs)
	}
	if quotes := f.snapshotRows(t, "quotes"); len(quotes) != 2 || strings.Contains(strings.Join(quotes, ""), "q_2") {
		t.Fatalf("quotes = %v", quotes)
	}
	// Only the won quote's PDF changed, so only it was asked for again.
	desk.mu.Lock()
	defer desk.mu.Unlock()
	if documents := slices.DeleteFunc(slices.Clone(desk.asked), func(p string) bool { return !strings.HasSuffix(p, "/document") }); !slices.Equal(documents, []string{"/api/v1/quote/q_1/document"}) {
		t.Fatalf("asked for %v", documents)
	}
}

// TestDealhubLiveSyncs runs the real instance of FOUNDRY_LIVE_DEALHUB
// (connector's TestDealhubLive says its JSON) through the syncer on Free:
// one full read stores every table the token reads and keeps its
// submitted quotes' PDFs. It reads only; it makes and changes nothing.
func TestDealhubLiveSyncs(t *testing.T) {
	raw := os.Getenv("FOUNDRY_LIVE_DEALHUB")
	if raw == "" {
		t.Skip("FOUNDRY_LIVE_DEALHUB is not set")
	}
	var instance struct {
		Host         string `json:"host"`
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
	}
	if err := json.Unmarshal([]byte(raw), &instance); err != nil || instance.Host == "" || instance.ClientSecret == "" {
		t.Fatalf("FOUNDRY_LIVE_DEALHUB is not an instance: %v", err)
	}
	settings, _ := json.Marshal(connector.DealhubSettings{Host: instance.Host, ClientID: instance.ClientID})
	f := newFixture(t, "http://unused", "dealhub", string(settings), plan{code: "free"})
	sealed, keyID, err := f.syncer.Keys.Seal([]byte(instance.ClientSecret), connector.SecretContext("conn-1"))
	if err != nil {
		t.Fatal(err)
	}
	f.store.connectors["conn-1"].SecretCiphertext, f.store.connectors["conn-1"].SecretKeyID = sealed, keyID
	f.syncer.Catalog = connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	f.syncer.MaxRows, f.syncer.MaxBytes, f.syncer.MaxPDFBytes = 1_000_000, 1<<30, 3<<20
	res := f.run(t, "sync-1")
	if res.Mode != model.ConnectorSyncFull || !slices.Contains(slices.Collect(maps.Keys(f.store.tables)), "quotes") {
		t.Fatalf("mode = %s, tables = %v", res.Mode, slices.Collect(maps.Keys(f.store.tables)))
	}
	for _, row := range f.snapshotRows(t, "quotes") {
		if !strings.Contains(row, `"dealhub_quote_id":"`) {
			t.Fatalf("a quote without its id: %s", row)
		}
	}
	for id, pdf := range f.held(t, "quote_documents") {
		if !strings.HasPrefix(pdf, "%PDF-") {
			t.Fatalf("the document of quote %s is no PDF", id)
		}
	}
}
