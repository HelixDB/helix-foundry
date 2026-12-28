package syncer

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// powerbiTenant is a Power BI tenant with one workspace holding one model
// of one table, Customers, whose rows a test edits between syncs. rejected
// makes Entra refuse the client secret, as it does once it is deleted.
type powerbiTenant struct {
	mu        sync.Mutex
	customers []string
	rejected  bool
}

func (p *powerbiTenant) serve(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		answer := func(rows ...map[string]any) {
			_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{map[string]any{"tables": []any{map[string]any{"rows": append([]map[string]any{}, rows...)}}}}})
		}
		switch path := r.URL.Path; {
		case strings.HasPrefix(path, "/login/"):
			if p.rejected {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"invalid_client","error_description":"AADSTS7000215: Invalid client secret provided."}`))
				return
			}
			_, _ = w.Write([]byte(`{"access_token":"tok","token_type":"Bearer","expires_in":3600}`))
		case path == "/v1.0/myorg/groups":
			_, _ = w.Write([]byte(`{"value":[{"id":"aaaaaaaa-0000-0000-0000-000000000001","name":"Finance"}]}`))
		case path == "/v1.0/myorg/groups/aaaaaaaa-0000-0000-0000-000000000001/datasets":
			_, _ = w.Write([]byte(`{"value":[{"id":"11111111-2222-3333-4444-555555555555","name":"Sales","createdDate":"2026-01-01T00:00:00Z"}]}`))
		case strings.HasSuffix(path, "/executeQueries"):
			body, _ := io.ReadAll(r.Body)
			var req struct{ Queries []struct{ Query string } }
			_ = json.Unmarshal(body, &req)
			switch q := req.Queries[0].Query; q {
			case "EVALUATE INFO.VIEW.TABLES()":
				answer(map[string]any{"[Name]": "Customers", "[IsPrivate]": false})
			case "EVALUATE INFO.VIEW.COLUMNS()":
				answer(map[string]any{"[Table]": "Customers", "[Name]": "Name", "[DataType]": "String", "[IsKey]": true})
			case "EVALUATE INFO.VIEW.RELATIONSHIPS()":
				answer()
			case "EVALUATE INFO.VIEW.MEASURES()":
				answer(map[string]any{"[Table]": "Customers", "[Name]": "Count", "[Expression]": "COUNTROWS(Customers)"})
			case `EVALUATE ROW("rows", COUNTROWS('Customers'))`:
				answer(map[string]any{"[rows]": len(p.customers)})
			case "EVALUATE 'Customers'":
				var rows []map[string]any
				for _, name := range p.customers {
					rows = append(rows, map[string]any{"Customers[Name]": name})
				}
				answer(rows...)
			default:
				t.Errorf("unexpected query %s", q)
			}
		default:
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// TestPowerBISyncs runs Power BI through the syncer: every sync reads every
// table in full, at most hourly whatever the plan allows, and a client
// secret Entra rejects fails the sync for good without publishing anything
// over the tables it had.
func TestPowerBISyncs(t *testing.T) {
	tenant := &powerbiTenant{customers: []string{"Ada", "Grace"}}
	f := newFixture(t, "http://unused", "powerbi",
		`{"tenant_id":"contoso.onmicrosoft.com","client_id":"00000000-0000-0000-0000-0000000000b1","workspaces":[]}`, plan{code: "pro"})
	endpoints := connector.DefaultEndpoints()
	base := tenant.serve(t)
	endpoints.PowerBI, endpoints.MicrosoftLogin = base+"/v1.0/myorg", base+"/login"
	f.syncer.Catalog = connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})

	res := f.run(t, "sync-1")
	names := slices.Sorted(maps.Keys(f.store.tables))
	if res.Mode != model.ConnectorSyncFull || res.MinEvery != time.Hour ||
		!slices.Equal(names, []string{"measures", "sales__11111111.Customers", "semantic_models"}) {
		t.Fatalf("mode = %s, floor = %s, tables = %v", res.Mode, res.MinEvery, names)
	}
	if rows := f.snapshotRows(t, "sales__11111111.Customers"); !slices.Equal(rows, []string{`{"Name":"Ada"}`, `{"Name":"Grace"}`}) {
		t.Fatalf("customers = %v", rows)
	}
	if rows := f.snapshotRows(t, "measures"); len(rows) != 1 || !strings.Contains(rows[0], `"expression":"COUNTROWS(Customers)"`) {
		t.Fatalf("measures = %v", rows)
	}

	tenant.mu.Lock()
	tenant.customers = append(tenant.customers, "Katherine")
	tenant.mu.Unlock()
	if res := f.run(t, "sync-2"); res.Mode != model.ConnectorSyncFull {
		t.Fatalf("mode = %s", res.Mode)
	}
	if rows := f.snapshotRows(t, "sales__11111111.Customers"); len(rows) != 3 {
		t.Fatalf("customers = %v", rows)
	}

	published := f.published()
	tenant.mu.Lock()
	tenant.rejected = true
	tenant.mu.Unlock()
	_, err := f.syncer.Run(context.Background(), newSync("sync-3"))
	var failure *Failure
	var rejected *connector.AuthError
	if !errors.As(err, &failure) || !failure.Permanent || !errors.As(err, &rejected) {
		t.Fatalf("sync with a rejected secret = %v", err)
	}
	if !slices.Equal(f.published(), published) {
		t.Fatalf("published %v, then %v", published, f.published())
	}
}
