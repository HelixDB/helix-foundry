package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// dbxDescribe is Databricks's DESCRIBE TABLE EXTENDED … AS JSON of a metric
// view defined by definition, with columns as "name type" and, for a
// measure, " measure".
func dbxDescribe(definition string, columns ...string) string {
	type column struct {
		Name string         `json:"name"`
		Type map[string]any `json:"type"`
		// Databricks sets it on measures only.
		IsMeasure bool   `json:"is_measure,omitempty"`
		Comment   string `json:"comment,omitempty"`
		Nullable  bool   `json:"nullable"`
	}
	listed := make([]column, len(columns))
	for i, c := range columns {
		parts := strings.Fields(c)
		listed[i] = column{Name: parts[0], Type: map[string]any{"name": parts[1]}, IsMeasure: len(parts) == 3, Nullable: true}
	}
	b, err := json.Marshal(map[string]any{"table_name": "x", "type": "METRIC_VIEW", "language": "YAML", "view_text": definition, "columns": listed,
		"last_access": "UNKNOWN"})
	if err != nil {
		panic(err)
	}
	return string(b)
}

const dbxKPIsYAML = `version: 1.1
comment: What finance reports
source: main.sales.orders
filter: total > 0
joins:
  - name: customer
    source: main.sales.customers
    on: source.customer_id = customer.id AND customer.id <= 9
    joins:
      - name: region
        source: main.sales.regions
        using: [region_id]
dimensions:
  - name: day
    expr: date_trunc('DAY', at)
    comment: Day of the order
    display_name: Order day
    synonyms: [date, order date]
    format:
      type: date
      date_format: year_month_day
  - name: plan
    expr: customer.plan
measures:
  - name: revenue
    expr: SUM(total)
    comment: Paid orders only
    display_name: Revenue
    synonyms:
      - sales
    format:
      type: currency
      currency_code: USD
  - name: Active_Users
    expr: COUNT(DISTINCT customer_id)
  - name: weekly_users
    expr: MEASURE(Active_Users)
    window:
      - order: day
        range: trailing 7 day
        semiadditive: last
`

var dbxKPIs = dbxDescribe(dbxKPIsYAML, "day date", "plan string", "revenue decimal measure", "active_users bigint measure", "weekly_users bigint measure")

// dbxMetricRows reads the metric views' tables as one sync does: Discover,
// then each table; and by table, each row by its key.
func dbxMetricRows(t *testing.T, kind Kind, src Source) (map[string]map[string]map[string]any, error) {
	t.Helper()
	src.ForSync = true
	d, err := kind.Discover(context.Background(), src)
	if err != nil {
		return nil, err
	}
	out := map[string]map[string]map[string]any{}
	for _, table := range d.Tables {
		if !databricksMetricTable(table.Name) {
			continue
		}
		rows := &dbxMapRows{}
		if _, err := kind.Sync(context.Background(), src, table, rows); err != nil {
			return nil, err
		}
		out[table.Name] = map[string]map[string]any{}
		columns := make([]string, len(table.Columns))
		for i, c := range table.Columns {
			columns[i] = c.Name
		}
		slices.Sort(columns)
		for _, row := range rows.rows {
			// Each row fills exactly the columns discovery lists.
			if got := slices.Sorted(maps.Keys(row)); !slices.Equal(got, columns) {
				t.Errorf("%s row has %v, want %v", table.Name, got, columns)
			}
			key := make([]string, len(table.PrimaryKey))
			for i, k := range table.PrimaryKey {
				key[i] = fmt.Sprint(row[k])
			}
			id := strings.Join(key, "/")
			if out[table.Name][id] != nil {
				t.Errorf("%s has two rows %s", table.Name, id)
			}
			out[table.Name][id] = row
		}
	}
	return out, nil
}

type dbxMapRows struct{ rows []map[string]any }

func (r *dbxMapRows) Write(row map[string]any) error { r.rows = append(r.rows, row); return nil }
func (r *dbxMapRows) WriteJSON([]byte) error {
	return errors.New("metric views' rows arrive as values")
}

func TestDatabricksMetricViews(t *testing.T) {
	ctx := context.Background()
	noDbxWaits(t)
	start := func(t *testing.T, change func(*dbxFake)) (*dbxFake, Kind) {
		f := newDbxFake(t)
		f.refuse = map[string]dbxRefusal{}
		dbxShop(f)
		if change != nil {
			change(f)
		}
		return f, dbxKindFor(t, f.serve(), Guard{AllowPrivate: true})
	}
	described := func(f *dbxFake) int {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(slices.DeleteFunc(slices.Clone(f.statements), func(s string) bool { return !strings.HasPrefix(s, "DESCRIBE ") }))
	}
	const kpis = "main.reports.kpis"

	t.Run("reads each measure and dimension with how it is computed", func(t *testing.T) {
		f, kind := start(t, nil)
		got, err := dbxMetricRows(t, kind, dbxSource(t, kind, dbxSettings+`}`, dbxToken))
		if err != nil {
			t.Fatal(err)
		}
		if want := (map[string]any{"name": kpis, "comment": "What finance reports", "owner": "finance", "source": "main.sales.orders", "filter": "total > 0",
			// The nested parts as JSON, conditions as they were written.
			"joins": `[{"joins":[{"name":"region","source":"main.sales.regions","using":["region_id"]}],"name":"customer",` +
				`"on":"source.customer_id = customer.id AND customer.id <= 9","source":"main.sales.customers"}]`,
			"yaml_version": "1.1", "definition": strings.TrimSpace(dbxKPIsYAML), "last_altered": "2026-12-04T10:00:00Z", "last_altered_by": "ada@example.com",
			"problem": nil}); !reflect.DeepEqual(got["metric_views"][kpis], want) || len(got["metric_views"]) != 1 {
			t.Fatalf("metric_views = %v", got["metric_views"])
		}
		measures := got["metric_view_measures"]
		if want := (map[string]any{"metric_view": kpis, "name": "revenue", "expression": "SUM(total)", "description": "Paid orders only", "display_name": "Revenue",
			"synonyms": "sales", "data_type": "DECIMAL", "format": `{"currency_code":"USD","type":"currency"}`, "window": nil, "partition": nil}); len(measures) != 3 ||
			!reflect.DeepEqual(measures[kpis+"/revenue"], want) {
			t.Fatalf("measures = %v", measures)
		}
		// Unity Catalog lower-cases the column a definition names in any case.
		if measures[kpis+"/active_users"]["expression"] != "COUNT(DISTINCT customer_id)" ||
			measures[kpis+"/weekly_users"]["window"] != `[{"order":"day","range":"trailing 7 day","semiadditive":"last"}]` {
			t.Fatalf("measures = %v", measures)
		}
		dimensions := got["metric_view_dimensions"]
		if want := (map[string]any{"metric_view": kpis, "name": "day", "expression": "date_trunc('DAY', at)", "description": "Day of the order",
			"display_name": "Order day", "synonyms": "date, order date", "data_type": "DATE", "format": `{"date_format":"year_month_day","type":"date"}`}); len(dimensions) != 2 ||
			!reflect.DeepEqual(dimensions[kpis+"/day"], want) {
			t.Fatalf("dimensions = %v", dimensions)
		}
		// One statement a view, whatever the tables read from it; and never
		// a value, which would be one grain's alone.
		if n := described(f); n != 1 {
			t.Fatalf("described %d times", n)
		}
		for _, s := range f.statements {
			if strings.Contains(s, "MEASURE(") || strings.Contains(s, "FROM `main`.`reports`.`kpis`") {
				t.Fatalf("a metric view was queried: %s", s)
			}
		}
	})

	t.Run("reads a view over a metric view as any view", func(t *testing.T) {
		_, kind := start(t, nil)
		src := dbxSource(t, kind, dbxSettings+`}`, dbxToken)
		rows := &mysqlRawRows{}
		if _, err := kind.Sync(ctx, src, dbxDiscovered(t, kind, src)["main.reports.revenue"], rows); err != nil {
			t.Fatal(err)
		}
		if got := dbxRows(rows); !slices.Equal(got, []string{`{"day":"2026-12-01","total":"22.09"}`}) {
			t.Fatalf("rows = %v", got)
		}
	})

	t.Run("sees a changed definition at the next sync", func(t *testing.T) {
		f, kind := start(t, nil)
		src := dbxSource(t, kind, dbxSettings+`}`, dbxToken)
		if _, err := dbxMetricRows(t, kind, src); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		f.tables[kpis].described = dbxDescribe(strings.Replace(dbxKPIsYAML, "SUM(total)", "SUM(total) / 100", 1), "revenue decimal measure")
		f.mu.Unlock()
		got, err := dbxMetricRows(t, kind, src)
		if err != nil || got["metric_view_measures"][kpis+"/revenue"]["expression"] != "SUM(total) / 100" || len(got["metric_view_measures"]) != 1 {
			t.Fatalf("measures = %v, %v", got["metric_view_measures"], err)
		}
	})

	t.Run("keeps two connections' definitions apart", func(t *testing.T) {
		_, kind := start(t, func(f *dbxFake) {
			f.tables["main.sales.other"] = &dbxTable{tableType: "METRIC_VIEW", described: dbxDescribe("version: 1.1\nsource: t", "n bigint measure")}
		})
		for schema, want := range map[string]string{"reports": kpis, "sales": "main.sales.other"} {
			got, err := dbxMetricRows(t, kind, dbxSource(t, kind, dbxSettings+`,"schemas":["`+schema+`"]}`, dbxToken))
			if err != nil || !slices.Equal(slices.Collect(maps.Keys(got["metric_views"])), []string{want}) {
				t.Fatalf("%s: metric_views = %v, %v", schema, got["metric_views"], err)
			}
		}
	})

	// What one view's definition may be: read as far as it goes, with the
	// rest said in its row, beside a view that reads whole.
	for name, c := range map[string]struct {
		described string
		fail      string
		refuse    dbxRefusal
		problem   string
		measures  map[string]any // each measure's expression
	}{
		"version 0.1": {described: dbxDescribe("version: 0.1\nsource: main.a.b\ndimensions:\n  - name: d\n    expr: d\nmeasures:\n  - name: n\n    expr: COUNT(1)\n", "d date", "n bigint measure"),
			measures: map[string]any{"n": "COUNT(1)"}},
		"fields in place of dimensions, one unnamed": {described: dbxDescribe("version: 1.1\nsource: main.a.b\nfields:\n  - expr: d\nmeasures:\n  - {name: n, expr: COUNT(1)}\n", "d date", "n bigint measure"),
			measures: map[string]any{"n": "COUNT(1)"}},
		"text in the dollar signs of its statement": {described: dbxDescribe("$$\nversion: 1.1\nmeasures: [{name: n, expr: COUNT(1)}]\n$$", "n bigint measure"),
			measures: map[string]any{"n": "COUNT(1)"}},
		"a source that is a query": {described: dbxDescribe("version: 1.1\nsource: |\n  SELECT * FROM a\n  WHERE x\nmeasures: [{name: n, expr: COUNT(1)}]", "n bigint measure"),
			measures: map[string]any{"n": "COUNT(1)"}},
		"measures Databricks doesn't flag": {described: dbxDescribe("version: 1.1\nmeasures: [{name: n, expr: COUNT(1)}]", "n bigint"),
			measures: map[string]any{"n": "COUNT(1)"}},
		"a measure its definition doesn't name": {described: dbxDescribe("version: 1.1\nsource: main.a.b", "n bigint measure"), measures: map[string]any{"n": nil}},
		"text that isn't YAML":                  {described: dbxDescribe("version: [", "n bigint measure"), problem: "doesn't read as metric view YAML", measures: map[string]any{"n": nil}},
		"YAML of another shape":                 {described: dbxDescribe("measures: 4", "n bigint measure"), problem: "doesn't read as metric view YAML", measures: map[string]any{"n": nil}},
		"one alias": {described: dbxDescribe("comment: &a x\nmeasures: [{name: n, expr: COUNT(1), comment: *a}]", "n bigint measure"),
			problem: "doesn't read as metric view YAML", measures: map[string]any{"n": nil}},
		"measures named by their expressions": {described: dbxDescribe("version: 1.1\nfields: [{expr: d}]\nmeasures: [{expr: SUM(a + b)}, {expr: source.`total`}]", "d date", "sum(a+b) bigint measure", "total bigint measure"),
			measures: map[string]any{"sum(a+b)": "SUM(a + b)", "total": "source.`total`"}},
		"a part JSON can't say": {described: dbxDescribe("joins: [{? [a, b] : c}]", "n bigint measure"), problem: "doesn't read as metric view YAML", measures: map[string]any{"n": nil}},
		"aliases that would fill the memory": {described: dbxDescribe("a: &a [x,x,x,x,x,x,x,x,x]\nb: &b [*a,*a,*a,*a,*a,*a,*a,*a,*a]\nc: &c [*b,*b,*b,*b,*b,*b,*b,*b,*b]\n"+
			"d: &d [*c,*c,*c,*c,*c,*c,*c,*c,*c]\ne: &e [*d,*d,*d,*d,*d,*d,*d,*d,*d]\nf: &f [*e,*e,*e,*e,*e,*e,*e,*e,*e]\ng: &g [*f,*f,*f,*f,*f,*f,*f,*f,*f]\njoins: [*g,*g,*g]", "n bigint measure"),
			problem: "doesn't read as metric view YAML", measures: map[string]any{"n": nil}},
		"a definition past the limit": {described: dbxDescribe("comment: "+strings.Repeat("x", databricksMaxDefinition), "n bigint measure"), problem: "over the 1024 KiB", measures: map[string]any{"n": nil}},
		"no definition":               {described: dbxDescribe("", "n bigint measure"), problem: "gave no definition", measures: map[string]any{"n": nil}},
		"a view the principal may not read": {fail: "[INSUFFICIENT_PERMISSIONS] Insufficient privileges:\nUser does not have SELECT on Table 'main.reports.odd'. SQLSTATE: 42501",
			problem: "SELECT on the tables"},
		"a refusal in Unity Catalog's words": {fail: "PERMISSION_DENIED: User does not have SELECT on Table 'main.reports.odd'.", problem: "SELECT on the tables"},
		"a view whose source is gone":        {fail: "[RequestId=1-2 ErrorClass=TABLE_OR_VIEW_NOT_FOUND] gone", problem: "check the name"},
		"a runtime that can't describe as JSON": {fail: "[PARSE_SYNTAX_ERROR] Syntax error at or near 'JSON'. SQLSTATE: 42601 (line 1, pos 9)",
			problem: "Syntax error"},
		"a scope that leaves the statement out": {refuse: dbxRefusal{http.StatusForbidden, `{"error_code":403,"message":"Provided access token does not have required scopes: sql"}`},
			problem: "sql scope"},
		"a statement the API refuses": {refuse: dbxRefusal{http.StatusBadRequest, `{"error_code":"INVALID_PARAMETER_VALUE","message":"Only SELECT is allowed."}`}, problem: "Only SELECT is allowed"},
	} {
		t.Run("reads what it can of "+name, func(t *testing.T) {
			_, kind := start(t, func(f *dbxFake) {
				f.tables["main.reports.odd"] = &dbxTable{tableType: "METRIC_VIEW", described: c.described}
				if c.fail != "" {
					f.fail["`odd`"] = c.fail
				}
				if c.refuse.status != 0 {
					f.refuse["`odd`"] = c.refuse
				}
			})
			got, err := dbxMetricRows(t, kind, dbxSource(t, kind, dbxSettings+`}`, dbxToken))
			if err != nil {
				t.Fatal(err)
			}
			problem, _ := got["metric_views"]["main.reports.odd"]["problem"].(string)
			if !strings.Contains(problem, c.problem) || (problem == "") != (c.problem == "") {
				t.Fatalf("problem = %q, want %q", problem, c.problem)
			}
			measures := map[string]any{}
			for _, row := range got["metric_view_measures"] {
				if row["metric_view"] == "main.reports.odd" {
					measures[row["name"].(string)] = row["expression"]
				}
			}
			if len(measures) != len(c.measures) || len(measures) > 0 && !reflect.DeepEqual(measures, c.measures) {
				t.Fatalf("measures = %v, want %v", measures, c.measures)
			}
			for _, row := range got["metric_view_dimensions"] {
				if row["metric_view"] == "main.reports.odd" && row["expression"] != "d" {
					t.Fatalf("dimension = %v", row)
				}
			}
			if got["metric_views"][kpis]["problem"] != nil || got["metric_view_measures"][kpis+"/revenue"] == nil {
				t.Fatalf("the other view = %v", got["metric_views"][kpis])
			}
		})
	}

	// An outage is never taken for definitions that are gone: the sync fails
	// and is tried again, and the tables keep what they held.
	// Only the metric views' tables fail, unless it is the credential.
	for name, change := range map[string]func(*dbxFake){
		"an internal error":    func(f *dbxFake) { f.fail["DESCRIBE"] = "[INTERNAL_ERROR] The Spark SQL phase failed. SQLSTATE: XX000" },
		"an error of no class": func(f *dbxFake) { f.fail["DESCRIBE"] = "Connection reset by peer" },
		"a cancelled operation": func(f *dbxFake) {
			f.fail["DESCRIBE"] = "[OPERATION_CANCELED] Operation has been canceled. SQLSTATE: HY008"
		},
		"a catalog service out of reach": func(f *dbxFake) { f.fail["DESCRIBE"] = "[UC_CONNECTION_ACCESS_FAILED] Try again. SQLSTATE: KD000" },
		"a limit without an SQLSTATE":    func(f *dbxFake) { f.fail["DESCRIBE"] = "[RequestId=1 ErrorClass=REQUEST_LIMIT_EXCEEDED] slow down" },
		"an IP access list that shuts out": func(f *dbxFake) {
			f.refuse["DESCRIBE"] = dbxRefusal{http.StatusForbidden, `{"error_code":403,"message":"Source IP address: 192.0.2.1 is blocked by Databricks IP ACL for workspace: 1"}`}
		},
		"a cluster out of room": func(f *dbxFake) { f.fail["DESCRIBE"] = "[INSUFFICIENT_RESOURCES_X] Try again. SQLSTATE: 53200" },
		"a service that is down": func(f *dbxFake) {
			f.refuse["DESCRIBE"] = dbxRefusal{http.StatusServiceUnavailable, `{"error_code":"TEMPORARILY_UNAVAILABLE","message":"try later"}`}
		},
		"a rate limit": func(f *dbxFake) {
			f.refuse["DESCRIBE"] = dbxRefusal{http.StatusTooManyRequests, `{"error_code":"REQUEST_LIMIT_EXCEEDED","message":"slow down"}`}
		},
		"a token that expired": func(f *dbxFake) {
			f.refuse["DESCRIBE"] = dbxRefusal{http.StatusForbidden, `{"error_code":403,"message":"Invalid access token."}`}
		},
		"a warehouse taken away": func(f *dbxFake) {
			f.refuse["DESCRIBE"] = dbxRefusal{http.StatusForbidden, `{"error_code":"PERMISSION_DENIED","message":"You do not have permission to use the SQL warehouse."}`}
		},
		"an answer that isn't JSON": func(f *dbxFake) { f.tables[kpis].described = "col_name" },
	} {
		t.Run("fails on "+name+", and recovers", func(t *testing.T) {
			f, kind := start(t, change)
			src := dbxSource(t, kind, dbxSettings+`}`, dbxToken)
			var alone *TableLimitError
			if got, err := dbxMetricRows(t, kind, src); err == nil {
				t.Fatalf("read %v", got)
			} else if errors.As(err, &alone) != (name != "a token that expired") {
				t.Fatalf("Sync = %v, alone: %v", err, alone != nil)
			} else if strings.Contains(err.Error(), dbxToken) {
				t.Fatalf("the error holds the token: %v", err)
			}
			f.mu.Lock()
			clear(f.fail)
			clear(f.refuse)
			f.tables[kpis].described = dbxKPIs
			f.mu.Unlock()
			// The same sync's next table reads them again: a failure isn't kept.
			rows := &dbxMapRows{}
			if _, err := kind.Sync(ctx, src, databricksMetricTables[1], rows); err != nil || len(rows.rows) != 3 {
				t.Fatalf("after it lifted: %d rows, %v", len(rows.rows), err)
			}
		})
	}

	t.Run("describes no more views than the limit, and says which it left", func(t *testing.T) {
		f, kind := start(t, func(f *dbxFake) {
			for i := range databricksMaxMetricViews + 1 {
				f.tables[fmt.Sprintf("main.many.v%03d", i)] = &dbxTable{tableType: "METRIC_VIEW", described: dbxKPIs}
			}
		})
		got, err := dbxMetricRows(t, kind, dbxSource(t, kind, dbxSettings+`,"schemas":["many"]}`, dbxToken))
		if err != nil {
			t.Fatal(err)
		}
		last, _ := got["metric_views"]["main.many.v200"]["problem"].(string)
		if len(got["metric_views"]) != 201 || described(f) != 200 || !strings.Contains(last, "past the 200 metric views") || got["metric_views"]["main.many.v199"]["problem"] != nil {
			t.Fatalf("%d views, %d described, the last: %q", len(got["metric_views"]), described(f), last)
		}
	})

	t.Run("lists the tables of a workspace with metric views, and of a connection that chose them", func(t *testing.T) {
		for name, c := range map[string]struct {
			settings string
			none     bool // no metric view in the workspace
			forSync  bool
			tables   []string
			listed   bool // looked for metric views
		}{
			"every table":                     {settings: `}`, tables: []string{"main.sales.orders", "metric_views"}, listed: true},
			"every table, none a metric view": {settings: `}`, none: true, tables: []string{"main.sales.orders"}, listed: true},
			"chosen tables, in a test":        {settings: `,"tables":["sales.orders"]}`, tables: []string{"main.sales.orders", "metric_views"}, listed: true},
			"chosen tables, in a sync":        {settings: `,"tables":["sales.orders"]}`, forSync: true, tables: []string{"main.sales.orders"}},
			"the measures alone":              {settings: `,"tables":["Metric_View_Measures"]}`, forSync: true, tables: []string{"metric_view_measures"}, listed: true},
			// The last one dropped, the table stays and empties.
			"the measures, once none is left": {settings: `,"tables":["metric_view_measures"]}`, none: true, forSync: true, tables: []string{"metric_view_measures"}, listed: true},
			"a schema of metric views alone":  {settings: `,"schemas":["kpis_only"]}`, tables: []string{"metric_views"}, listed: true},
		} {
			f, kind := start(t, func(f *dbxFake) {
				f.tables["main.kpis_only.v"] = &dbxTable{tableType: "METRIC_VIEW", described: dbxKPIs}
				if c.none {
					delete(f.tables, "main.kpis_only.v")
					delete(f.tables, kpis)
				}
			})
			src := dbxSource(t, kind, dbxSettings+c.settings, dbxToken)
			src.ForSync = c.forSync
			d, err := kind.Discover(ctx, src)
			if err != nil || len(d.Unavailable) != 0 {
				t.Errorf("%s: %+v, %v", name, d.Unavailable, err)
				continue
			}
			names := tableNames(d)
			for _, want := range c.tables {
				if !slices.Contains(names, want) {
					t.Errorf("%s: tables = %v, want %s", name, names, want)
				}
			}
			if slices.ContainsFunc(names, databricksMetricTable) != slices.ContainsFunc(c.tables, databricksMetricTable) {
				t.Errorf("%s: tables = %v", name, names)
			}
			if listed := slices.ContainsFunc(f.statements, func(s string) bool { return strings.Contains(s, "'METRIC_VIEW'") }); listed != c.listed {
				t.Errorf("%s: looked for metric views: %v", name, listed)
			}
			if c.listed && !c.none {
				if rows := databricksMetricTables[0]; findTable(t, d, "metric_view_measures").ForeignKeys[0].ReferencedTable != rows.Name {
					t.Errorf("%s: measures don't reference their view", name)
				}
			}
		}
	})

	t.Run("warns in a test when definitions can't be read, and still connects", func(t *testing.T) {
		for _, change := range []func(*dbxFake){
			func(f *dbxFake) {
				f.refuse["DESCRIBE"] = dbxRefusal{http.StatusForbidden, `{"error_code":403,"message":"Provided access token does not have required scopes: sql"}`}
			},
			func(f *dbxFake) { f.fail["DESCRIBE"] = "[INTERNAL_ERROR] The Spark SQL phase failed. SQLSTATE: XX000" },
		} {
			_, kind := start(t, change)
			d, err := kind.Discover(ctx, dbxSource(t, kind, dbxSettings+`}`, dbxToken))
			if err != nil || !slices.ContainsFunc(d.Warnings, func(w string) bool {
				return strings.HasPrefix(w, "Helix couldn't read the definition of metric view main.reports.kpis: ")
			}) {
				t.Fatalf("warnings = %v, %v", d.Warnings, err)
			}
		}
	})

	t.Run("takes its tables by name, in any case, once, and never as a cursor's", func(t *testing.T) {
		_, kind := start(t, nil)
		got, err := kind.Prepare(Source{Secret: dbxToken, Settings: json.RawMessage(dbxSettings +
			`,"schemas":["sales"],"tables":[" Metric_Views ","sales.orders","metric_views","metric_view_dimensions"]}`)})
		if err != nil || !strings.Contains(string(got), `"tables":["main.sales.orders","metric_view_dimensions","metric_views"]`) {
			t.Fatalf("Prepare = %s, %v", got, err)
		}
		// Prepared settings prepare to themselves.
		if again, err := kind.Prepare(Source{Secret: dbxToken, Settings: got}); err != nil || string(again) != string(got) {
			t.Fatalf("Prepare again = %s, %v", again, err)
		}
		var invalidErr *InvalidError
		if _, err := kind.Prepare(Source{Secret: dbxToken, Settings: json.RawMessage(dbxSettings + `,"cursor_columns":{"metric_views":"last_altered"}}`)}); !errors.As(err, &invalidErr) {
			t.Fatalf("Prepare with a cursor = %v", err)
		}
	})
}
