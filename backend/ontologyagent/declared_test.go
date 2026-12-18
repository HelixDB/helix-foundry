package ontologyagent

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

func discovered(table, columns, key, fks string) *model.ConnectorTable {
	return &model.ConnectorTable{ConnectorID: "conn-1", TableName: table, S3Key: "k-" + table + ".jsonl.gz",
		Columns: json.RawMessage(columns), PrimaryKey: json.RawMessage(key), ForeignKeys: json.RawMessage(fks)}
}

// in is rows as connectorID sends them, from its schema.
func in(connectorID, schema string, rows ...*model.ConnectorTable) []DeclaringTable {
	out := make([]DeclaringTable, len(rows))
	for i, row := range rows {
		out[i] = DeclaringTable{ConnectorID: connectorID, Schema: schema, Row: row}
	}
	return out
}

// Two tables of one connector: customers' unique key over its primary key's
// columns goes, its other goes in unique; orders' composite key into
// customers goes as its pairs by customers' source id, and its key into
// ledgers, which the request doesn't send, as that table's name.
func ExampleDeclaredSchemas() {
	declared := DeclaredSchemas([]DeclaringTable{
		{ConnectorID: "conn-1", Schema: "shop", Row: &model.ConnectorTable{
			TableName: "customers",
			Columns: json.RawMessage(`[{"name":"id","type":"integer","unique":[{"key":"customers_id_key","position":1}]},` +
				`{"name":"region","type":"text","unique":[{"key":"customers_region_code_key","position":1}]},` +
				`{"name":"code","type":"text","unique":[{"key":"customers_region_code_key","position":2}]}]`),
			PrimaryKey: json.RawMessage(`["id"]`),
		}},
		{ConnectorID: "conn-1", Schema: "shop", Row: &model.ConnectorTable{
			TableName:  "orders",
			Columns:    json.RawMessage(`[{"name":"id","type":"bigint"},{"name":"region","type":"text"},{"name":"code","type":"text"},{"name":"ledger_id","type":"bigint","nullable":true}]`),
			PrimaryKey: json.RawMessage(`["id"]`),
			ForeignKeys: json.RawMessage(`[{"constraint":"orders_customer_fk","column":"region","referenced_table":"customers","referenced_column":"region"},` +
				`{"constraint":"orders_customer_fk","column":"code","referenced_table":"customers","referenced_column":"code"},` +
				`{"constraint":"orders_ledger_fk","column":"ledger_id","referenced_table":"ledgers","referenced_column":"id"}]`),
		}},
	})
	for _, table := range []string{"customers", "orders"} {
		id := TableSourceID("conn-1", table)
		wire, _ := json.Marshal(declared[id])
		fmt.Printf("%s %s\n", id, wire)
	}
	// Output:
	// src_093a2e7cf27f9d93 {"columns":[{"name":"id","db_type":"integer","not_null":true},{"name":"region","db_type":"text","not_null":true},{"name":"code","db_type":"text","not_null":true}],"primary_key":["id"],"unique":[["region","code"]]}
	// src_4294952f8de387f3 {"columns":[{"name":"id","db_type":"bigint","not_null":true},{"name":"region","db_type":"text","not_null":true},{"name":"code","db_type":"text","not_null":true},{"name":"ledger_id","db_type":"bigint"}],"primary_key":["id"],"foreign_keys":[{"columns":[["region","region"],["code","code"]],"references":"src_093a2e7cf27f9d93"}],"outside_foreign_keys":[{"columns":["ledger_id"],"table":"shop.ledgers"}]}
}

func TestDeclaredSchemas(t *testing.T) {
	customers, orders, regions := TableSourceID("conn-1", "customers"), TableSourceID("conn-1", "orders"), TableSourceID("conn-1", "regions")
	rows := []*model.ConnectorTable{
		discovered("customers",
			`[{"name":"c_id","type":"integer"},{"name":"c_nm","type":"character varying","nullable":true},{"name":"c_id","type":"text"},{"name":"rgn","type":"character(2)","nullable":true}]`,
			`["c_id"]`,
			`[{"column":"rgn","referenced_table":"regions","referenced_column":"cd"},{"column":"c_id","referenced_table":"accounts","referenced_column":"id"}]`),
		discovered("orders",
			`[{"name":"o_id","type":"bigint"},{"name":"c_ref","type":"integer","nullable":true},{"name":"parent","nullable":true}]`,
			`["o_id","nope"]`,
			`[{"column":"c_ref","referenced_table":"customers","referenced_column":"c_id"},{"column":"gone","referenced_table":"customers","referenced_column":"c_id"},{"column":"parent","referenced_table":"orders","referenced_column":"o_id"}]`),
		// A key to a column its table doesn't declare is left out.
		discovered("refunds", `[{"name":"r_id","type":"integer"},{"name":"o_ref","type":"bigint"}]`, `["r_id"]`,
			`[{"column":"o_ref","referenced_table":"orders","referenced_column":"missing"}]`),
		// Discovery that says nothing about columns declares nothing, and is still sent.
		discovered("regions", `[]`, `["cd"]`, `null`),
		discovered("broken", `{`, `[]`, `[]`),
		discovered("nameless", `[{"name":"","type":"text"}]`, `[]`, `[]`),
		// Two rows into one table naming two of its columns: one composite
		// key or two single ones, so neither goes. Two rows into one column
		// are two keys.
		discovered("legs",
			`[{"name":"from_cd"},{"name":"to_cd"},{"name":"o_id"},{"name":"o_line"},{"name":"note","type":"enum('`+strings.Repeat("x", 120)+`')"}]`,
			`[]`,
			`[{"column":"from_cd","referenced_table":"regions","referenced_column":"cd"},{"column":"to_cd","referenced_table":"regions","referenced_column":"cd"},`+
				`{"column":"o_id","referenced_table":"orders","referenced_column":"o_id"},{"column":"o_line","referenced_table":"orders","referenced_column":"c_ref"}]`),
	}
	got := DeclaredSchemas(in("conn-1", "shop", rows...))
	want := map[string]*Declared{
		customers: {
			Columns: []DeclaredColumn{
				{Name: "c_id", DBType: "integer", NotNull: true},
				{Name: "c_nm", DBType: "character varying"},
				{Name: "rgn", DBType: "character(2)"},
			},
			PrimaryKey: []string{"c_id"},
			// regions is sent and declares no columns, so it is taken at its word.
			ForeignKeys: []DeclaredForeignKey{{Columns: [][2]string{{"rgn", "cd"}}, References: regions}},
			// accounts isn't sent: named in the connection's schema.
			OutsideForeignKeys: []OutsideForeignKey{{Columns: []string{"c_id"}, Table: "shop.accounts"}},
		},
		TableSourceID("conn-1", "refunds"): {
			Columns:    []DeclaredColumn{{Name: "r_id", DBType: "integer", NotNull: true}, {Name: "o_ref", DBType: "bigint", NotNull: true}},
			PrimaryKey: []string{"r_id"},
		},
		TableSourceID("conn-1", "legs"): {
			Columns: []DeclaredColumn{
				{Name: "from_cd", NotNull: true}, {Name: "to_cd", NotNull: true}, {Name: "o_id", NotNull: true}, {Name: "o_line", NotNull: true},
				{Name: "note", DBType: "enum('" + strings.Repeat("x", MaxDBTypeBytes-6) + "…", NotNull: true},
			},
			ForeignKeys: []DeclaredForeignKey{
				{Columns: [][2]string{{"from_cd", "cd"}}, References: regions},
				{Columns: [][2]string{{"to_cd", "cd"}}, References: regions},
			},
		},
		orders: {
			Columns: []DeclaredColumn{
				{Name: "o_id", DBType: "bigint", NotNull: true},
				{Name: "c_ref", DBType: "integer"},
				{Name: "parent"},
			},
			// The key names a column it doesn't declare: left out whole.
			ForeignKeys: []DeclaredForeignKey{
				{Columns: [][2]string{{"c_ref", "c_id"}}, References: customers},
				{Columns: [][2]string{{"parent", "o_id"}}, References: orders},
			},
		},
	}
	if !reflect.DeepEqual(got, want) {
		gotJSON, _ := json.Marshal(got)
		wantJSON, _ := json.Marshal(want)
		t.Fatalf("declared = %s\nwant %s", gotJSON, wantJSON)
	}
	// On the wire: empty keys and false flags are left out.
	wire, _ := json.Marshal(Source{ID: orders, Declared: got[orders]})
	var sent struct {
		Declared json.RawMessage `json:"declared"`
	}
	_ = json.Unmarshal(wire, &sent)
	wantWire := `{"columns":[{"name":"o_id","db_type":"bigint","not_null":true},{"name":"c_ref","db_type":"integer"},{"name":"parent"}],` +
		`"foreign_keys":[{"columns":[["c_ref","c_id"]],"references":"` + customers + `"},{"columns":[["parent","o_id"]],"references":"` + orders + `"}]}`
	if string(sent.Declared) != wantWire {
		t.Fatalf("declared on the wire = %s\nwant %s", sent.Declared, wantWire)
	}
	if wire, _ := json.Marshal(Source{ID: "x"}); bytes.Contains(wire, []byte("declared")) {
		t.Fatalf("a source without a declaration sends one: %s", wire)
	}
}

// Discovery that names constraints sends each key whole: a composite key as
// its pairs, two keys into one table as two, and a key into a table the
// request leaves out, or into another schema, by that table's name. Unique
// keys other than the primary key go as declared.
func TestDeclaredSchemasNamedKeys(t *testing.T) {
	customers, orders, lines := TableSourceID("conn-1", "customers"), TableSourceID("conn-1", "orders"), TableSourceID("conn-1", "lines")
	fk := func(constraint, column, table, referenced, schema string) string {
		out, _ := json.Marshal(map[string]string{"constraint": constraint, "column": column, "referenced_table": table, "referenced_column": referenced, "referenced_schema": schema})
		return string(out)
	}
	keys := func(fks ...string) string { return "[" + strings.Join(fks, ",") + "]" }
	rows := []*model.ConnectorTable{
		discovered("customers",
			`[{"name":"id","unique":[{"key":"customers_id_again","position":1}]},`+
				`{"name":"code","unique":[{"key":"customers_code_key","position":2},{"key":"customers_code_idx","position":2}]},`+
				`{"name":"region","unique":[{"key":"customers_code_key","position":1},{"key":"customers_code_idx","position":1}]},`+
				`{"name":"email","unique":[{"key":"customers_email_key","position":1},{"key":"customers_gap","position":2}]}]`,
			`["id"]`, `[]`),
		discovered("orders",
			`[{"name":"id"},{"name":"region"},{"name":"code"},{"name":"email"},{"name":"ledger_a"},{"name":"ledger_b"},{"name":"billed_to"}]`,
			`["id"]`,
			keys(
				// A composite key in key order.
				fk("orders_customer_fk", "region", "customers", "region", ""),
				fk("orders_customer_fk", "code", "customers", "code", ""),
				// A second key into the same table.
				fk("orders_email_fk", "email", "customers", "email", ""),
				// The same key declared twice goes once.
				fk("orders_email_fk2", "email", "customers", "email", ""),
				// A composite key into a table the request leaves out.
				fk("orders_ledger_fk", "ledger_a", "ledgers", "a", ""),
				fk("orders_ledger_fk", "ledger_b", "ledgers", "b", ""),
				// A key into another schema, though a table of that name is sent.
				fk("orders_billed_fk", "billed_to", "customers", "id", "billing"),
			)),
		discovered("lines",
			`[{"name":"order_id","unique":[{"key":"lines_code_order","position":2}]},{"name":"region"},{"name":"code","unique":[{"key":"lines_code_order","position":1}]},{"name":"note"}]`,
			`["order_id","code"]`,
			keys(
				fk("lines_order_fk", "order_id", "orders", "id", ""),
				// A composite key naming a column its table doesn't declare
				// goes whole, not as its other pair.
				fk("lines_customer_fk", "region", "customers", "region", ""),
				fk("lines_customer_fk", "code", "customers", "missing", ""),
				// One from a column it doesn't declare goes too.
				fk("lines_gone_fk", "gone", "orders", "id", ""),
				fk("lines_gone_fk", "note", "orders", "email", ""),
			)),
	}
	got := DeclaredSchemas(in("conn-1", "shop", rows...))
	want := map[string]*Declared{
		customers: {
			Columns: []DeclaredColumn{{Name: "id", NotNull: true}, {Name: "code", NotNull: true}, {Name: "region", NotNull: true}, {Name: "email", NotNull: true}},
			// The constraint and the index over the same columns are one key;
			// the primary key's columns, and a key with a gap, are none.
			PrimaryKey: []string{"id"},
			Unique:     [][]string{{"region", "code"}, {"email"}},
		},
		orders: {
			Columns: []DeclaredColumn{
				{Name: "id", NotNull: true}, {Name: "region", NotNull: true}, {Name: "code", NotNull: true}, {Name: "email", NotNull: true},
				{Name: "ledger_a", NotNull: true}, {Name: "ledger_b", NotNull: true}, {Name: "billed_to", NotNull: true},
			},
			PrimaryKey: []string{"id"},
			ForeignKeys: []DeclaredForeignKey{
				{Columns: [][2]string{{"region", "region"}, {"code", "code"}}, References: customers},
				{Columns: [][2]string{{"email", "email"}}, References: customers},
			},
			OutsideForeignKeys: []OutsideForeignKey{
				{Columns: []string{"ledger_a", "ledger_b"}, Table: "shop.ledgers"},
				{Columns: []string{"billed_to"}, Table: "billing.customers"},
			},
		},
		lines: {
			Columns: []DeclaredColumn{{Name: "order_id", NotNull: true}, {Name: "region", NotNull: true}, {Name: "code", NotNull: true}, {Name: "note", NotNull: true}},
			// A unique key over the primary key's columns, in another order, is the primary key.
			PrimaryKey:  []string{"order_id", "code"},
			ForeignKeys: []DeclaredForeignKey{{Columns: [][2]string{{"order_id", "id"}}, References: orders}},
		},
	}
	if !reflect.DeepEqual(got, want) {
		gotJSON, _ := json.Marshal(got)
		wantJSON, _ := json.Marshal(want)
		t.Fatalf("declared = %s\nwant %s", gotJSON, wantJSON)
	}
	wire, _ := json.Marshal(got[orders])
	if !bytes.Contains(wire, []byte(`"outside_foreign_keys":[{"columns":["ledger_a","ledger_b"],"table":"shop.ledgers"},{"columns":["billed_to"],"table":"billing.customers"}]`)) ||
		bytes.Contains(wire, []byte(`"unique"`)) {
		t.Fatalf("orders on the wire = %s", wire)
	}
	if wire, _ := json.Marshal(got[customers]); !bytes.Contains(wire, []byte(`"unique":[["region","code"],["email"]]`)) {
		t.Fatalf("customers on the wire = %s", wire)
	}
}

// Rows stored before discovery named constraints keep their reading, beside
// named ones into the same table: rows without a name into one table that
// name two of its columns go, wherever that table is, while a named key
// into it is sent.
func TestDeclaredSchemasUnnamedBesideNamed(t *testing.T) {
	regions := TableSourceID("conn-1", "regions")
	rows := []*model.ConnectorTable{
		discovered("regions", `[{"name":"cd"},{"name":"iso"}]`, `["cd"]`, `[]`),
		discovered("legs", `[{"name":"from_cd"},{"name":"to_iso"},{"name":"via"},{"name":"acct"},{"name":"acct_no"}]`, `[]`,
			`[{"column":"from_cd","referenced_table":"regions","referenced_column":"cd"},{"column":"to_iso","referenced_table":"regions","referenced_column":"iso"},`+
				`{"constraint":"legs_via_fk","column":"via","referenced_table":"regions","referenced_column":"iso"},`+
				`{"column":"acct","referenced_table":"accounts","referenced_column":"id"},{"column":"acct_no","referenced_table":"accounts","referenced_column":"no"}]`),
	}
	legs := DeclaredSchemas(in("conn-1", "shop", rows...))[TableSourceID("conn-1", "legs")]
	if !reflect.DeepEqual(legs.ForeignKeys, []DeclaredForeignKey{{Columns: [][2]string{{"via", "iso"}}, References: regions}}) || legs.OutsideForeignKeys != nil {
		t.Fatalf("legs declares %+v", legs)
	}
}

// A database's connectors send its tables together: a key into another
// schema finds its table when another connector of the database sends it,
// one into the connector's own schema prefers its own table, and one into a
// table no connector sends is outside, by its schema.
func TestDeclaredSchemasAcrossSchemas(t *testing.T) {
	table := func(connectorID, name, columns, fks string) *model.ConnectorTable {
		return &model.ConnectorTable{ConnectorID: connectorID, TableName: name, Columns: json.RawMessage(columns), ForeignKeys: json.RawMessage(fks)}
	}
	var tables []DeclaringTable
	tables = append(tables, in("conn-1", "shop",
		table("conn-1", "orders", `[{"name":"id"},{"name":"account_id"},{"name":"customer_id"},{"name":"ledger_id"},{"name":"plan_code"}]`,
			`[{"constraint":"orders_account_fk","column":"account_id","referenced_table":"accounts","referenced_column":"id","referenced_schema":"billing"},`+
				`{"constraint":"orders_customer_fk","column":"customer_id","referenced_table":"customers","referenced_column":"id"},`+
				`{"constraint":"orders_ledger_fk","column":"ledger_id","referenced_table":"ledgers","referenced_column":"id","referenced_schema":"billing"},`+
				`{"constraint":"orders_plan_fk","column":"plan_code","referenced_table":"plans","referenced_column":"missing","referenced_schema":"billing"}]`),
		table("conn-1", "customers", `[{"name":"id"}]`, `[]`))...)
	tables = append(tables, in("conn-2", "billing",
		table("conn-2", "accounts", `[{"name":"id"}]`, `[]`),
		table("conn-2", "plans", `[{"name":"code"}]`, `[]`),
		table("conn-2", "invoices", `[{"name":"order_id"},{"name":"customer_id"}]`,
			`[{"constraint":"invoices_order_fk","column":"order_id","referenced_table":"orders","referenced_column":"id","referenced_schema":"shop"},`+
				`{"constraint":"invoices_customer_fk","column":"customer_id","referenced_table":"customers","referenced_column":"id"}]`))...)
	// A second connection to shop, sending customers again and refunds.
	tables = append(tables, in("conn-3", "shop",
		table("conn-3", "customers", `[{"name":"id"}]`, `[]`),
		table("conn-3", "refunds", `[{"name":"order_id"},{"name":"customer_id"}]`,
			`[{"constraint":"refunds_order_fk","column":"order_id","referenced_table":"orders","referenced_column":"id"},`+
				`{"constraint":"refunds_customer_fk","column":"customer_id","referenced_table":"customers","referenced_column":"id"}]`))...)
	got := DeclaredSchemas(tables)
	key := func(column, referenced, connectorID, table string) DeclaredForeignKey {
		return DeclaredForeignKey{Columns: [][2]string{{column, referenced}}, References: TableSourceID(connectorID, table)}
	}
	for _, c := range []struct {
		connectorID, table string
		keys               []DeclaredForeignKey
		outside            []OutsideForeignKey
	}{
		// plans doesn't declare missing: left out.
		{"conn-1", "orders", []DeclaredForeignKey{key("account_id", "id", "conn-2", "accounts"), key("customer_id", "id", "conn-1", "customers")},
			[]OutsideForeignKey{{Columns: []string{"ledger_id"}, Table: "billing.ledgers"}}},
		// billing.customers isn't shop.customers.
		{"conn-2", "invoices", []DeclaredForeignKey{key("order_id", "id", "conn-1", "orders")},
			[]OutsideForeignKey{{Columns: []string{"customer_id"}, Table: "billing.customers"}}},
		// conn-3 doesn't send orders, conn-1 does; it sends customers itself.
		{"conn-3", "refunds", []DeclaredForeignKey{key("order_id", "id", "conn-1", "orders"), key("customer_id", "id", "conn-3", "customers")}, nil},
	} {
		d := got[TableSourceID(c.connectorID, c.table)]
		if d == nil || !reflect.DeepEqual(d.ForeignKeys, c.keys) || !reflect.DeepEqual(d.OutsideForeignKeys, c.outside) {
			t.Errorf("%s.%s declares %+v, want keys %+v and outside %+v", c.connectorID, c.table, d, c.keys, c.outside)
		}
	}
}

// A generation's tables carry what their discovery declares, with foreign
// keys only to tables it sends; a load's pinned tables carry none.
func TestSourcesDeclared(t *testing.T) {
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	_, _ = w.Write([]byte(snapshotRows))
	_ = w.Close()
	stripe := &model.ConnectorTable{ConnectorID: "conn-2", TableName: "charges", S3Key: "k-charges.jsonl.gz",
		Columns: json.RawMessage(`[{"name":"id","type":"string"}]`), PrimaryKey: json.RawMessage(`["id"]`)}
	contacts := &model.ConnectorTable{ConnectorID: "conn-3", TableName: "contacts", S3Key: "k-contacts.jsonl.gz",
		Columns: json.RawMessage(`[{"name":"id"},{"name":"company_id"}]`), PrimaryKey: json.RawMessage(`["id"]`),
		ForeignKeys: json.RawMessage(`[{"constraint":"contacts_ibfk_1","column":"company_id","referenced_table":"companies","referenced_column":"id"}]`)}
	store := &memStore{workspace: &workspace{ID: "ws-1"}, connectors: []*model.Connector{
		{ID: "conn-1", WorkspaceID: "ws-1", Kind: "postgres", Name: "Shop DB", Config: json.RawMessage(`{"host":"db","port":5432,"database":"app","schema":"shop"}`)},
		// The same database's billing schema, and billing on another server.
		{ID: "conn-4", WorkspaceID: "ws-1", Kind: "postgres", Name: "Billing", Config: json.RawMessage(`{"host":"DB","port":5432,"database":"app","schema":"billing"}`)},
		{ID: "conn-5", WorkspaceID: "ws-1", Kind: "postgres", Name: "Old billing", Config: json.RawMessage(`{"host":"old","port":5432,"database":"app","schema":"billing"}`)},
		{ID: "conn-2", WorkspaceID: "ws-1", Kind: "stripe", Name: "Stripe"},
		{ID: "conn-3", WorkspaceID: "ws-1", Kind: "mysql", Name: "CRM", Config: json.RawMessage(`{"host":"db","database":"crm"}`)},
	}, tables: []*model.ConnectorTable{
		stripe, contacts,
		{ConnectorID: "conn-4", TableName: "accounts", S3Key: "k-accounts.jsonl.gz", Columns: json.RawMessage(`[{"name":"id"}]`), PrimaryKey: json.RawMessage(`["id"]`)},
		{ConnectorID: "conn-5", TableName: "plans", S3Key: "k-plans.jsonl.gz", Columns: json.RawMessage(`[{"name":"code"}]`), PrimaryKey: json.RawMessage(`["code"]`)},
		discovered("customers", `[{"name":"id","type":"integer"}]`, `["id"]`, `[]`),
		discovered("orders", `[{"name":"id","type":"integer"},{"name":"customer_id","type":"integer","nullable":true},{"name":"note_id","type":"integer","nullable":true},`+
			`{"name":"account_id"},{"name":"plan_code"}]`, `["id"]`,
			`[{"column":"customer_id","referenced_table":"customers","referenced_column":"id"},{"column":"note_id","referenced_table":"notes","referenced_column":"id"},`+
				`{"constraint":"orders_account_fk","column":"account_id","referenced_table":"accounts","referenced_column":"id","referenced_schema":"billing"},`+
				`{"constraint":"orders_plan_fk","column":"plan_code","referenced_table":"plans","referenced_column":"code","referenced_schema":"billing"}]`),
		discovered("notes", `[{"name":"id","type":"integer"}]`, `["id"]`, `[]`),
	}}
	objects := map[string][]byte{}
	for _, table := range []string{"customers", "orders", "notes", "charges", "contacts", "accounts", "plans"} {
		objects["k-"+table+".jsonl.gz"] = gz.Bytes()
	}
	cache := &SnapshotCache{DB: store, Snapshots: &memSnapshots{objects: objects}, WorkDir: t.TempDir(), Dir: GenerationCache,
		MaxBytes: 1 << 20, Now: func() time.Time { return testNow }}
	tables := []model.OntologyGenerationTable{{ConnectorID: "conn-1", Table: "customers"}, {ConnectorID: "conn-1", Table: "orders"}, {ConnectorID: "conn-2", Table: "charges"},
		{ConnectorID: "conn-3", Table: "contacts"}, {ConnectorID: "conn-4", Table: "accounts"}, {ConnectorID: "conn-5", Table: "plans"}}
	sources, err := cache.Sources(context.Background(), "ws-1", tables, nil)
	if err != nil {
		t.Fatal(err)
	}
	// A database's tables declare; a connector whose schema its own code
	// writes doesn't.
	if len(sources) != 6 || sources[0].Declared == nil || sources[1].Declared == nil || sources[2].Declared != nil || sources[3].Declared == nil {
		t.Fatalf("sources = %+v", sources)
	}
	// A MySQL table names a table it references by its database.
	if got := sources[3].Declared.OutsideForeignKeys; !reflect.DeepEqual(got, []OutsideForeignKey{{Columns: []string{"company_id"}, Table: "crm.companies"}}) {
		t.Fatalf("contacts reference %+v", got)
	}
	orders := sources[1].Declared
	// A key into the database's billing schema reaches the connector that
	// sends it; one into billing on another server doesn't.
	wantKeys := []DeclaredForeignKey{
		{Columns: [][2]string{{"customer_id", "id"}}, References: TableSourceID("conn-1", "customers")},
		{Columns: [][2]string{{"account_id", "id"}}, References: TableSourceID("conn-4", "accounts")},
	}
	wantOutside := []OutsideForeignKey{{Columns: []string{"note_id"}, Table: "shop.notes"}, {Columns: []string{"plan_code"}, Table: "billing.plans"}}
	if !reflect.DeepEqual(orders.ForeignKeys, wantKeys) || !reflect.DeepEqual(orders.OutsideForeignKeys, wantOutside) {
		t.Fatalf("orders declares %+v", orders)
	}
	// A load's first attempt (no pins yet, its read recorded) and its retries
	// (pinned) send none.
	cache.Dir = GraphCache
	first, pins, err := cache.Pinned(context.Background(), "ws-1", tables[:1], nil, nil, nil, func([]model.FoundryLoadSource) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	again, _, err := cache.Pinned(context.Background(), "ws-1", tables[:1], nil, nil, pins, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, loaded := range [][]Source{first, again} {
		if len(loaded) != 1 || loaded[0].Declared != nil {
			t.Fatalf("a load's source declares %+v", loaded)
		}
	}
}
