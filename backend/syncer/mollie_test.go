package syncer

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"

	"github.com/helixdb/helix-foundry/backend/connector"
)

func TestMollieReplaysNewAndRecentPayments(t *testing.T) {
	now := time.Now().UTC()
	stamp := func(days int) string { return now.AddDate(0, 0, days).Format(time.RFC3339) }
	var later atomic.Bool
	var deepReads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/permissions":
			fmt.Fprint(w, `{"_embedded":{"permissions":[{"id":"payments.read","granted":true},{"id":"profiles.read","granted":true}]},"_links":{}}`)
		case "/v2/profiles":
			fmt.Fprint(w, `{"_embedded":{"profiles":[{"id":"pfl_a"}]},"_links":{}}`)
		case "/v2/payments":
			switch r.URL.Query().Get("from") {
			case "":
				if later.Load() {
					fmt.Fprintf(w, `{"_embedded":{"payments":[{"id":"tr_new","createdAt":%q,"status":"paid"},{"id":"tr_recent","createdAt":%q,"status":"paid"},{"id":"tr_old","createdAt":%q,"status":"paid"}]},"_links":{"next":{"href":"?from=tr_deep"}}}`, stamp(0), stamp(-2), stamp(-30))
				} else {
					fmt.Fprintf(w, `{"_embedded":{"payments":[{"id":"tr_recent","createdAt":%q,"status":"pending"},{"id":"tr_old","createdAt":%q,"status":"paid"}]},"_links":{"next":{"href":"?from=tr_deep"}}}`, stamp(-2), stamp(-30))
				}
			case "tr_deep":
				deepReads.Add(1)
				fmt.Fprintf(w, `{"_embedded":{"payments":[{"id":"tr_deep","createdAt":%q,"status":"paid"}]},"_links":{}}`, stamp(-40))
			default:
				t.Errorf("unexpected cursor")
			}
		default:
			t.Errorf("unexpected Mollie path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	f := newFixture(t, "http://unused", "mollie", `{}`, plan{code: "pro"})
	f.store.connectors["conn-1"].ExcludedTables = []string{"captures", "chargebacks"}
	endpoints := connector.DefaultEndpoints()
	endpoints.Mollie = server.URL + "/v2"
	f.syncer.Catalog = connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})
	if res := f.run(t, "mollie-full"); res.Mode != model.ConnectorSyncFull || deepReads.Load() != 1 {
		t.Fatalf("initial mode = %s, deep reads = %d", res.Mode, deepReads.Load())
	}
	later.Store(true)
	if res := f.run(t, "mollie-change"); res.Mode != model.ConnectorSyncChanges || deepReads.Load() != 1 {
		t.Fatalf("incremental mode = %s, deep reads = %d", res.Mode, deepReads.Load())
	}
	var statuses = map[string]string{}
	for _, raw := range f.snapshotRows(t, "payments") {
		var row struct{ ID, Status string }
		if err := json.Unmarshal([]byte(raw), &row); err != nil {
			t.Fatal(err)
		}
		statuses[row.ID] = row.Status
	}
	if want := map[string]string{"tr_new": "paid", "tr_recent": "paid", "tr_old": "paid", "tr_deep": "paid"}; !reflect.DeepEqual(statuses, want) {
		t.Fatalf("payments snapshot: %v", statuses)
	}
}

func TestMollieFailedPageKeepsLastSnapshot(t *testing.T) {
	var fail atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v2/permissions":
			fmt.Fprint(w, `{"_embedded":{"permissions":[{"id":"settlements.read","granted":true}]},"_links":{}}`)
		case r.URL.Path == "/v2/settlements" && r.URL.Query().Get("from") == "":
			amount := "1.00"
			if fail.Load() {
				amount = "9.00"
			}
			fmt.Fprintf(w, `{"_embedded":{"settlements":[{"id":"stl_first","status":"paidout","amount":{"value":%q,"currency":"EUR"}}]},"_links":{"next":{"href":"?from=stl_last"}}}`, amount)
		case r.URL.Path == "/v2/settlements" && r.URL.Query().Get("from") == "stl_last":
			if fail.Load() {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			fmt.Fprint(w, `{"_embedded":{"settlements":[{"id":"stl_last","status":"paidout","amount":{"value":"2.00","currency":"EUR"}}]},"_links":{"next":null}}`)
		case r.URL.Path == "/v2/settlements/open" || r.URL.Path == "/v2/settlements/next":
			fmt.Fprint(w, `{"id":"stl_current","status":"pending","amount":{"value":"3.00","currency":"EUR"}}`)
		default:
			t.Errorf("unexpected Mollie read %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	f := newFixture(t, "http://unused", "mollie", `{}`, plan{code: "free"})
	endpoints := connector.DefaultEndpoints()
	endpoints.Mollie = server.URL + "/v2"
	f.syncer.Catalog = connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})
	f.run(t, "mollie-1")
	before := f.snapshotRows(t, "settlements")
	if len(before) != 2 {
		t.Fatalf("first snapshot: %v", before)
	}
	if res := f.run(t, "mollie-replay"); len(res.Changed) != 0 {
		t.Fatalf("unchanged data changed %v", res.Changed)
	}
	if got := f.snapshotRows(t, "settlements"); !reflect.DeepEqual(got, before) {
		t.Fatalf("replayed snapshot: %v", got)
	}
	fail.Store(true)
	if _, err := f.syncer.Run(context.Background(), newSync("mollie-failed")); err == nil {
		t.Fatal("sync accepted a failed page")
	}
	if got := f.snapshotRows(t, "settlements"); !reflect.DeepEqual(got, before) {
		t.Fatalf("published partial snapshot: %v", got)
	}
}
