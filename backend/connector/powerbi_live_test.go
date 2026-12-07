package connector

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestPowerBILive runs the powerbi kind against a real Power BI tenant, as
// the syncer does: Prepare, Discover, a full read of every table (one of
// them in pages, under a lowered page size), the measures' DAX, and the
// refusals of a wrong secret and a workspace the app isn't in. It runs
// only when FOUNDRY_LIVE_POWERBI holds the connector's app registration
// and the workspace it reads, as JSON (AWS Secrets Manager
// foundry-connector-tests/powerbi holds it):
//
//	{"tenant_id": "…", "client_id": "…", "client_secret": "…", "workspace_id": "…"}
//
// The tenant has no Power BI licence. Its tenant settings are as the
// site's Power BI guide says ("Service principals can call Fabric public
// APIs" and "Semantic Model Execute Queries REST API" on), and the app made
// the workspace itself, on shared capacity, through the Power BI API while
// "Service principals can create workspaces, connections, and deployment
// pipelines" was on for a group holding it, so it is the workspace's
// Admin. The test makes its fixture when the workspace lacks it, through
// the Fabric API as the app: the semantic model "Foundry live test"
// (powerbiLiveModel), whose calculated tables need no data source,
// refreshed once.
//
// It settled, against Power BI itself (2026-12-07), what the kind's design
// assumes:
//
//	(a) Execute Queries runs INFO.VIEW.TABLES, COLUMNS, RELATIONSHIPS and
//	    MEASURES for a service principal, though its documentation says it
//	    runs no INFO functions; INFO.MEASURES it refuses.
//	(b) INFO.VIEW.COLUMNS writes the DataType names Int64, Number (a
//	    double), Decimal, String and DateTime, which powerbiTypes reads.
//	(c) A model column comes back keyed Table[Column]; a fixed decimal as a
//	    JSON number, a date/time as text without an offset.
//	(d) TOPN … ORDER BY with a > filter pages a table exactly.
//	(e) INFO.VIEW.MEASURES leaves every measure's Expression null through
//	    Execute Queries, even for the workspace's Admin; Fabric's
//	    getDefinition (format TMSL) gives them.
func TestPowerBILive(t *testing.T) {
	raw := os.Getenv("FOUNDRY_LIVE_POWERBI")
	if raw == "" {
		t.Skip("FOUNDRY_LIVE_POWERBI is not set")
	}
	var live struct {
		TenantID     string `json:"tenant_id"`
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
		WorkspaceID  string `json:"workspace_id"`
	}
	if err := json.Unmarshal([]byte(raw), &live); err != nil || live.WorkspaceID == "" {
		t.Fatalf("FOUNDRY_LIVE_POWERBI is not the app and its workspace: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	kind, err := NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}).Kind("powerbi")
	if err != nil {
		t.Fatal(err)
	}
	k := kind.(*powerbiKind)
	powerbiLiveFixture(ctx, t, k, live.TenantID, live.ClientID, live.ClientSecret, live.WorkspaceID)

	settings, err := k.Prepare(Source{Secret: live.ClientSecret, Settings: json.RawMessage(fmt.Sprintf(
		`{"tenant_id":%q,"client_id":%q,"workspaces":[%q]}`, live.TenantID, live.ClientID, live.WorkspaceID))})
	if err != nil {
		t.Fatal(err)
	}
	src := Source{Secret: live.ClientSecret, Settings: settings}
	d, err := k.Discover(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	tables := map[string]Table{}
	for _, tbl := range d.Tables {
		tables[tbl.Name] = tbl
		t.Logf("table %s: key %v, columns %+v, foreign keys %+v", tbl.Name, tbl.PrimaryKey, tbl.Columns, tbl.ForeignKeys)
	}
	t.Logf("unavailable %+v, warnings %q", d.Unavailable, d.Warnings)
	var customers, orders Table
	for name, tbl := range tables {
		switch {
		case strings.HasPrefix(name, "foundry_live_test__") && strings.HasSuffix(name, ".Customers"):
			customers = tbl
		case strings.HasPrefix(name, "foundry_live_test__") && strings.HasSuffix(name, ".Orders"):
			orders = tbl
		}
	}
	if customers.Name == "" || orders.Name == "" {
		t.Fatalf("the fixture's tables are missing from %v", slices.Sorted(maps.Keys(tables)))
	}
	// (a) and (b): INFO.VIEW described the model.
	if _, ok := tables[powerbiMeasuresTable]; !ok || len(d.Warnings) != 0 {
		t.Errorf("(a) Power BI didn't describe the model with INFO.VIEW: warnings %q", d.Warnings)
	} else {
		typeOf := func(tbl Table, column string) string { return cursorColumnType(tbl, column) }
		if typeOf(orders, "OrderID") != "Int64" || typeOf(orders, "Amount") != "Decimal" || typeOf(orders, "Placed") != "DateTime" ||
			typeOf(customers, "Name") != "String" || typeOf(orders, "Score") != "Double" {
			t.Errorf("(b) column types are %+v, %+v", orders.Columns, customers.Columns)
		}
		if !slices.Equal(customers.PrimaryKey, []string{"CustomerID"}) ||
			!slices.Equal(orders.ForeignKeys, []ForeignKey{{Column: "CustomerID", ReferencedTable: customers.Name, ReferencedColumn: "CustomerID"}}) {
			t.Errorf("keys: customers %v, orders' foreign keys %+v", customers.PrimaryKey, orders.ForeignKeys)
		}
	}
	if orders.EstimatedRows == nil || *orders.EstimatedRows != powerbiLiveOrders {
		t.Errorf("orders' estimated rows = %v", orders.EstimatedRows)
	}

	// (c): one query reads the whole table.
	whole := &liveTableRows{}
	if _, err := k.Sync(ctx, src, orders, whole); err != nil {
		t.Fatal(err)
	}
	if len(whole.rows) != powerbiLiveOrders {
		t.Fatalf("orders = %d rows, want %d", len(whole.rows), powerbiLiveOrders)
	}
	t.Logf("(c) an order: %s", whole.rows[0])
	var first map[string]any
	if err := json.Unmarshal([]byte(whole.rows[0]), &first); err != nil {
		t.Fatal(err)
	}
	if _, ok := first["Amount"].(string); !ok {
		t.Errorf("(c) Amount is %T, want the fixed decimal's digits", first["Amount"])
	}
	if placed, _ := first["Placed"].(string); len(placed) < 19 || strings.ContainsAny(placed[19:], "Z+") {
		t.Errorf("(c) Placed is %q", first["Placed"])
	}

	// (d): pages of 40 read the same rows.
	saved := powerbiMaxRows
	powerbiMaxRows = 40
	paged := &liveTableRows{}
	_, err = k.Sync(ctx, src, orders, paged)
	powerbiMaxRows = saved
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(whole.rows)
	slices.Sort(paged.rows)
	if !slices.Equal(whole.rows, paged.rows) {
		t.Errorf("(d) %d paged rows differ from the %d read whole", len(paged.rows), len(whole.rows))
	}

	for _, name := range []string{powerbiModelsTable, powerbiMeasuresTable, customers.Name} {
		if _, ok := tables[name]; !ok {
			continue
		}
		rows := &liveTableRows{}
		if _, err := k.Sync(ctx, src, tables[name], rows); err != nil {
			t.Fatalf("sync %s: %v", name, err)
		}
		t.Logf("%s: %d rows, first %s", name, len(rows.rows), strings.Join(rows.rows[:min(1, len(rows.rows))], ""))
		if name == powerbiMeasuresTable && !slices.ContainsFunc(rows.rows, func(r string) bool { return strings.Contains(r, `"expression":"SUM(Orders[Amount])"`) }) {
			t.Errorf("measures = %v", rows.rows)
		}
	}

	bad := src
	bad.Secret = strings.Repeat("x", 40)
	var rejected *AuthError
	if _, err := k.Discover(ctx, bad); !errors.As(err, &rejected) {
		t.Errorf("a wrong secret = %v, want an AuthError", err)
	}
	other := src
	other.Settings = json.RawMessage(strings.Replace(string(settings), live.WorkspaceID, "00000000-0000-0000-0000-000000000000", 1))
	if _, err := k.Discover(ctx, other); err == nil || !strings.Contains(err.Error(), "isn't in workspace") {
		t.Errorf("a workspace the app isn't in = %v", err)
	}
}

// liveTableRows records what a live sync writes.
type liveTableRows struct{ rows []string }

func (r *liveTableRows) Write(row map[string]any) error {
	b, err := json.Marshal(row)
	r.rows = append(r.rows, string(b))
	return err
}

func (r *liveTableRows) WriteJSON(row []byte) error {
	r.rows = append(r.rows, string(row))
	return nil
}

// powerbiLiveOrders is the fixture's orders: more than one page of 40.
const powerbiLiveOrders = 250

// powerbiLiveModel is the fixture, a TMSL model of calculated tables:
// Customers (keyed), Orders of each customer with a fixed decimal amount, a
// date/time and a double, related many to one, and two measures.
var powerbiLiveModel = map[string]any{
	"compatibilityLevel": 1604,
	"model": map[string]any{
		"culture": "en-US", "defaultPowerBIDataSourceVersion": "powerBI_V3",
		"tables": []any{
			map[string]any{"name": "Customers",
				"columns": []any{
					map[string]any{"name": "CustomerID", "dataType": "int64", "isKey": true, "type": "calculatedTableColumn", "sourceColumn": "[CustomerID]"},
					map[string]any{"name": "Name", "dataType": "string", "type": "calculatedTableColumn", "sourceColumn": "[Name]"},
				},
				"partitions": []any{map[string]any{"name": "Customers", "mode": "import", "source": map[string]any{"type": "calculated",
					"expression": `DATATABLE("CustomerID", INTEGER, "Name", STRING, {{1, "Ada"}, {2, "Grace"}, {3, "O""Brien"}})`}}},
				"measures": []any{map[string]any{"name": "Customer count", "expression": "COUNTROWS(Customers)"}},
			},
			map[string]any{"name": "Orders",
				"columns": []any{
					map[string]any{"name": "OrderID", "dataType": "int64", "type": "calculatedTableColumn", "sourceColumn": "[OrderID]"},
					map[string]any{"name": "CustomerID", "dataType": "int64", "type": "calculatedTableColumn", "sourceColumn": "[CustomerID]"},
					map[string]any{"name": "Amount", "dataType": "decimal", "type": "calculatedTableColumn", "sourceColumn": "[Amount]"},
					map[string]any{"name": "Placed", "dataType": "dateTime", "type": "calculatedTableColumn", "sourceColumn": "[Placed]"},
					map[string]any{"name": "Score", "dataType": "double", "type": "calculatedTableColumn", "sourceColumn": "[Score]"},
				},
				"partitions": []any{map[string]any{"name": "Orders", "mode": "import", "source": map[string]any{"type": "calculated",
					"expression": fmt.Sprintf(`SELECTCOLUMNS(GENERATESERIES(1, %d, 1), "OrderID", [Value], "CustomerID", MOD([Value], 3) + 1, `+
						`"Amount", CURRENCY([Value] * 1.25), "Placed", DATE(2026, 1, 1) + TIME(MOD([Value], 24), 30, 0) + [Value], "Score", [Value] / 8)`,
						powerbiLiveOrders)}}},
				"measures": []any{map[string]any{"name": "Revenue", "expression": "SUM(Orders[Amount])", "formatString": `\$#,0.00`}},
			},
		},
		"relationships": []any{map[string]any{"name": "orders-customers", "fromTable": "Orders", "fromColumn": "CustomerID",
			"toTable": "Customers", "toColumn": "CustomerID"}},
	},
}

// powerbiLiveFixture makes the fixture model in workspace when it isn't
// there, through the Fabric API as the app, and refreshes it, waiting for
// both to end.
func powerbiLiveFixture(ctx context.Context, t *testing.T, k *powerbiKind, tenant, client, secret, workspace string) {
	t.Helper()
	fabric := newEntraApp("Power BI", k.login, k.http, tenant, client, secret, "https://api.fabric.microsoft.com/.default")
	powerBI := newEntraApp("Power BI", k.login, k.http, tenant, client, secret, powerbiScope)
	call := func(method, target string, body any) (int, http.Header, []byte) {
		t.Helper()
		app := fabric
		if strings.HasPrefix(target, k.api) {
			app = powerBI
		}
		token, err := app.tokenFor(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		var payload io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			payload = bytes.NewReader(b)
		}
		req, _ := http.NewRequestWithContext(ctx, method, target, payload)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		res, err := k.http.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		out, _ := io.ReadAll(res.Body)
		return res.StatusCode, res.Header, out
	}
	base := "https://api.fabric.microsoft.com/v1/workspaces/" + workspace + "/semanticModels"
	status, _, body := call(http.MethodGet, base, nil)
	if status != http.StatusOK {
		t.Fatalf("list the workspace's semantic models: %d %s", status, body)
	}
	var list struct {
		Value []struct{ ID, DisplayName string }
	}
	_ = json.Unmarshal(body, &list)
	for _, m := range list.Value {
		if m.DisplayName == "Foundry live test" {
			return
		}
	}
	bim, _ := json.Marshal(powerbiLiveModel)
	pbism := `{"version":"4.0","settings":{}}`
	status, header, body := call(http.MethodPost, base, map[string]any{"displayName": "Foundry live test", "definition": map[string]any{
		"format": "TMSL", "parts": []any{
			map[string]any{"path": "model.bim", "payload": base64.StdEncoding.EncodeToString(bim), "payloadType": "InlineBase64"},
			map[string]any{"path": "definition.pbism", "payload": base64.StdEncoding.EncodeToString([]byte(pbism)), "payloadType": "InlineBase64"},
		}}})
	var id string
	switch status {
	case http.StatusCreated:
		var made struct{ ID string }
		_ = json.Unmarshal(body, &made)
		id = made.ID
	case http.StatusAccepted:
		operation := header.Get("Location")
		for id == "" {
			time.Sleep(5 * time.Second)
			status, _, body := call(http.MethodGet, operation, nil)
			var op struct{ Status string }
			_ = json.Unmarshal(body, &op)
			switch {
			case status != http.StatusOK || op.Status == "Failed":
				t.Fatalf("create the fixture: %d %s", status, body)
			case op.Status == "Succeeded":
				_, _, body = call(http.MethodGet, operation+"/result", nil)
				var made struct{ ID string }
				_ = json.Unmarshal(body, &made)
				id = made.ID
			}
		}
	default:
		t.Fatalf("create the fixture: %d %s", status, body)
	}
	refreshes := k.api + "/groups/" + workspace + "/datasets/" + id + "/refreshes"
	if status, _, body := call(http.MethodPost, refreshes, map[string]any{"notifyOption": "NoNotification"}); status != http.StatusAccepted {
		t.Fatalf("refresh the fixture: %d %s", status, body)
	}
	for {
		time.Sleep(5 * time.Second)
		_, _, body := call(http.MethodGet, refreshes+"?$top=1", nil)
		var history struct{ Value []struct{ Status string } }
		_ = json.Unmarshal(body, &history)
		if len(history.Value) == 1 && history.Value[0].Status == "Completed" {
			return
		}
		if len(history.Value) == 1 && history.Value[0].Status == "Failed" {
			t.Fatalf("the fixture's refresh failed: %s", body)
		}
	}
}
