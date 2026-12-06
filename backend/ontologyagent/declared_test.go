package ontologyagent

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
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
	got := DeclaredSchemas("conn-1", rows)
	want := map[string]*Declared{
		customers: {
			Columns: []DeclaredColumn{
				{Name: "c_id", DBType: "integer", NotNull: true},
				{Name: "c_nm", DBType: "character varying"},
				{Name: "rgn", DBType: "character(2)"},
			},
			PrimaryKey: []string{"c_id"},
			// regions is sent and declares no columns, so it is taken at its word.
			ForeignKeys:        []DeclaredForeignKey{{Columns: [][2]string{{"rgn", "cd"}}, References: regions}},
			ForeignKeysOutside: 1,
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

// A generation's tables carry what their discovery declares, with foreign
// keys only to tables it sends; a load's pinned tables carry none.
func TestSourcesDeclared(t *testing.T) {
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	_, _ = w.Write([]byte(snapshotRows))
	_ = w.Close()
	stripe := &model.ConnectorTable{ConnectorID: "conn-2", TableName: "charges", S3Key: "k-charges.jsonl.gz",
		Columns: json.RawMessage(`[{"name":"id","type":"string"}]`), PrimaryKey: json.RawMessage(`["id"]`)}
	store := &memStore{workspace: &workspace{ID: "ws-1"}, connectors: []*model.Connector{
		{ID: "conn-1", WorkspaceID: "ws-1", Kind: "postgres", Name: "Shop DB"},
		{ID: "conn-2", WorkspaceID: "ws-1", Kind: "stripe", Name: "Stripe"},
	}, tables: []*model.ConnectorTable{
		stripe,
		discovered("customers", `[{"name":"id","type":"integer"}]`, `["id"]`, `[]`),
		discovered("orders", `[{"name":"id","type":"integer"},{"name":"customer_id","type":"integer","nullable":true},{"name":"note_id","type":"integer","nullable":true}]`, `["id"]`,
			`[{"column":"customer_id","referenced_table":"customers","referenced_column":"id"},{"column":"note_id","referenced_table":"notes","referenced_column":"id"}]`),
		discovered("notes", `[{"name":"id","type":"integer"}]`, `["id"]`, `[]`),
	}}
	objects := map[string][]byte{}
	for _, table := range []string{"customers", "orders", "notes", "charges"} {
		objects["k-"+table+".jsonl.gz"] = gz.Bytes()
	}
	cache := &SnapshotCache{DB: store, Snapshots: &memSnapshots{objects: objects}, WorkDir: t.TempDir(), Dir: GenerationCache,
		MaxBytes: 1 << 20, Now: func() time.Time { return testNow }}
	tables := []model.OntologyGenerationTable{{ConnectorID: "conn-1", Table: "customers"}, {ConnectorID: "conn-1", Table: "orders"}, {ConnectorID: "conn-2", Table: "charges"}}
	sources, err := cache.Sources(context.Background(), "ws-1", tables, nil)
	if err != nil {
		t.Fatal(err)
	}
	// A database's tables declare; a connector whose schema its own code
	// writes doesn't.
	if len(sources) != 3 || sources[0].Declared == nil || sources[1].Declared == nil || sources[2].Declared != nil {
		t.Fatalf("sources = %+v", sources)
	}
	orders := sources[1].Declared
	wantKeys := []DeclaredForeignKey{{Columns: [][2]string{{"customer_id", "id"}}, References: TableSourceID("conn-1", "customers")}}
	if !reflect.DeepEqual(orders.ForeignKeys, wantKeys) || orders.ForeignKeysOutside != 1 {
		t.Fatalf("orders declares %+v", orders)
	}
	// A load's first attempt (no pins yet, its read recorded) and its retries
	// (pinned) send none.
	cache.Dir = GraphCache
	first, pins, err := cache.Pinned(context.Background(), "ws-1", tables[:1], nil, nil, func([]model.FoundryLoadSource) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	again, _, err := cache.Pinned(context.Background(), "ws-1", tables[:1], nil, pins, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, loaded := range [][]Source{first, again} {
		if len(loaded) != 1 || loaded[0].Declared != nil {
			t.Fatalf("a load's source declares %+v", loaded)
		}
	}
}
