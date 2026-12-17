package ontologyagent

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

func bridgeTable(name, columns, fks string) *model.ConnectorTable {
	return &model.ConnectorTable{TableName: name, Columns: json.RawMessage(columns), ForeignKeys: json.RawMessage(fks)}
}

// The keys a request declares, by source id with their constraints: within
// a connector, into another schema of its database through another
// connector, a composite key, an unnamed one; none from a table that
// declares no columns, a connector that declares no keys or one not given,
// and a table sent twice once.
func TestForeignKeyEdges(t *testing.T) {
	connectors := []*model.Connector{
		{ID: "conn-shop", Kind: "postgres", Config: json.RawMessage(`{"host":"DB.example","port":5432,"database":"main","schema":"shop"}`)},
		{ID: "conn-billing", Kind: "postgres", Config: json.RawMessage(`{"host":"db.example","port":5432,"database":"main","schema":"billing"}`)},
		{ID: "conn-crm", Kind: "mysql", Config: json.RawMessage(`{"host":"crm","port":3306,"database":"crm"}`)},
		{ID: "conn-stripe", Kind: "stripe"},
	}
	orders := bridgeTable("orders", `[{"name":"id"},{"name":"account_id"},{"name":"customer_id"},{"name":"region"},{"name":"zone"}]`,
		`[{"constraint":"orders_account_fk","column":"account_id","referenced_table":"accounts","referenced_column":"id","referenced_schema":"billing"},`+
			`{"column":"customer_id","referenced_table":"customers","referenced_column":"id"},`+
			`{"constraint":"orders_area_fk","column":"region","referenced_table":"areas","referenced_column":"region"},`+
			`{"constraint":"orders_area_fk","column":"zone","referenced_table":"areas","referenced_column":"zone"}]`)
	customers := bridgeTable("customers", `[{"name":"id"}]`, `[]`)
	areas := bridgeTable("areas", `[{"name":"region"},{"name":"zone"}]`, `[]`)
	accounts := bridgeTable("accounts", `[{"name":"id"}]`, `[]`)
	contacts := bridgeTable("contacts", `[{"name":"id"},{"name":"lead_id"}]`,
		`[{"constraint":"contacts_lead_fk","column":"lead_id","referenced_table":"leads","referenced_column":"id"}]`)
	leads := bridgeTable("leads", `[{"name":"id"}]`, `[]`)
	undeclared := bridgeTable("raw", `[]`, `[{"column":"x","referenced_table":"customers","referenced_column":"id"}]`)
	charges := bridgeTable("charges", `[{"name":"customer"}]`, `[{"column":"customer","referenced_table":"customers","referenced_column":"id"}]`)
	got := ForeignKeyEdges(connectors, []SentTable{
		{"conn-shop", orders}, {"conn-shop", customers}, {"conn-shop", areas}, {"conn-billing", accounts},
		{"conn-crm", contacts}, {"conn-crm", leads}, {"conn-shop", undeclared}, {"conn-stripe", charges},
		{"conn-gone", customers}, {"conn-shop", orders},
	})
	want := []ForeignKeyEdge{
		{From: TableSourceID("conn-shop", "orders"), To: TableSourceID("conn-billing", "accounts"), Columns: [][2]string{{"account_id", "id"}}, Constraint: "orders_account_fk"},
		{From: TableSourceID("conn-shop", "orders"), To: TableSourceID("conn-shop", "customers"), Columns: [][2]string{{"customer_id", "id"}}},
		{From: TableSourceID("conn-shop", "orders"), To: TableSourceID("conn-shop", "areas"), Columns: [][2]string{{"region", "region"}, {"zone", "zone"}},
			Constraint: "orders_area_fk"},
		{From: TableSourceID("conn-crm", "contacts"), To: TableSourceID("conn-crm", "leads"), Columns: [][2]string{{"lead_id", "id"}}, Constraint: "contacts_lead_fk"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ForeignKeyEdges = %+v", got)
	}
	if none := ForeignKeyEdges(nil, []SentTable{{"conn-shop", orders}}); none != nil {
		t.Fatalf("without connectors = %+v", none)
	}
}

func ExampleForeignKeyEdges() {
	shop := &model.Connector{ID: "conn-1", Kind: "postgres", Config: json.RawMessage(`{"host":"db","database":"shop","schema":"public"}`)}
	orders := &model.ConnectorTable{TableName: "orders", Columns: json.RawMessage(`[{"name":"id"},{"name":"customer_id"}]`),
		ForeignKeys: json.RawMessage(`[{"constraint":"orders_customer_id_fkey","column":"customer_id","referenced_table":"customers","referenced_column":"id"}]`)}
	customers := &model.ConnectorTable{TableName: "customers", Columns: json.RawMessage(`[{"name":"id"}]`)}
	for _, e := range ForeignKeyEdges([]*model.Connector{shop}, []SentTable{{"conn-1", orders}, {"conn-1", customers}}) {
		fmt.Println(e.From == TableSourceID("conn-1", "orders"), e.To == TableSourceID("conn-1", "customers"), e.Columns, e.Constraint)
	}
	// Output: true true [[customer_id id]] orders_customer_id_fkey
}
