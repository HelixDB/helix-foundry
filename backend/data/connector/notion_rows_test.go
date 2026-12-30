package connector

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestNotionDatabaseRows reads the pages table under NotionDatabaseRows:
// the rows of the data sources the stored settings choose, whatever tables
// the syncer passes one read, and no other page.
func TestNotionDatabaseRows(t *testing.T) {
	ctx := context.Background()
	before, after := "2026-01-07T23:00:00.000Z", "2026-01-08T10:00:00.000Z"
	since := time.Date(2026, 1, 8, 0, 0, 0, 0, time.UTC)
	title := func(name string) string {
		return fmt.Sprintf(`{"title":{"id":"title","type":"title","title":[{"plain_text":%q}]}}`, name)
	}
	// workspace shares three data sources, Accounts (two rows), Deals (one)
	// and Projects (one), and a page that is no row, each with a body; edits
	// replace or add pages.
	workspace := func(t *testing.T, edits map[string]notionEdit) *notionEdits {
		e := &notionEdits{t: t, sources: map[string]string{
			"ds_1": notionTestSource("ds_1", "Accounts", "2026-01-01T00:00:00.000Z", `{}`),
			"ds_2": notionTestSource("ds_2", "Deals", "2026-01-02T00:00:00.000Z", `{}`),
			"ds_3": notionTestSource("ds_3", "Projects", "2026-01-03T00:00:00.000Z", `{}`),
		}, pages: map[string]notionEdit{
			"row_a1": {edited: before, source: "ds_1", properties: title("Acme")},
			"row_a2": {edited: before, source: "ds_1", properties: title("Globex")},
			"row_d1": {edited: before, source: "ds_2", properties: title("Big deal")},
			"row_p1": {edited: before, source: "ds_3", properties: title("Launch")},
			"pg_1":   {edited: before, properties: title("Roadmap")},
		}, bodies: map[string]string{}}
		for id := range e.pages {
			e.bodies[id] = "Body of " + id
		}
		for id, edit := range edits {
			e.pages[id] = edit
			e.bodies[id] = "Body of " + id
		}
		return e
	}
	// The connector's stored choice: users, pages, accounts and deals, not
	// projects, with database rows only.
	chosen := Source{Secret: notionTestSecret, Settings: json.RawMessage(`{"tables":["users","pages","accounts","deals"],"pages":"database_rows"}`)}
	pageIDs := func(sink *rowSink) []string {
		var ids []string
		for _, row := range sink.rows {
			ids = append(ids, fmt.Sprint(row["page_id"]))
		}
		slices.Sort(ids)
		return ids
	}
	pass := func(t *testing.T, e *notionEdits, src Source, names ...string) (map[string]*rowSink, *granolaDocs) {
		t.Helper()
		var tables []Table
		sinks, writers := map[string]*rowSink{}, map[string]RowWriter{}
		for _, name := range names {
			tables = append(tables, Table{Name: name})
			sinks[name] = &rowSink{}
			writers[name] = sinks[name]
		}
		docs := &granolaDocs{want: map[string]bool{"pages": true}}
		if _, err := e.kind(nil).SyncPass(ctx, src, tables, writers, docs); err != nil {
			t.Fatal(err)
		}
		return sinks, docs
	}
	chosenRows := []string{"row_a1", "row_a2", "row_d1"}
	chosenDocs := []string{"pages row_a1", "pages row_a2", "pages row_d1"}
	sorted := func(s []string) []string { return slices.Sorted(slices.Values(s)) }

	// A full read, a lone reconcile of pages ([users pages]) and a read of a
	// table just chosen beside it ([users deals pages]) are the passes the
	// syncer makes: each pages table holds every chosen data source's rows.
	for name, tables := range map[string][]string{
		"a full read":                 {"users", "pages", "accounts", "deals"},
		"a lone reconcile of pages":   {"users", "pages"},
		"a new table read with pages": {"users", "deals", "pages"},
	} {
		t.Run("holds the chosen data sources' rows in "+name, func(t *testing.T) {
			e := workspace(t, nil)
			sinks, docs := pass(t, e, chosen, tables...)
			if got := pageIDs(sinks["pages"]); !slices.Equal(got, chosenRows) {
				t.Fatalf("pages = %q, want %q", got, chosenRows)
			}
			if got := sorted(docs.putNames()); !slices.Equal(got, chosenDocs) || len(docs.drops) != 0 {
				t.Fatalf("documents = %q, drops = %q, want %q", got, docs.drops, chosenDocs)
			}
			asked := e.took()
			for _, request := range asked {
				if strings.HasPrefix(request, "search pages") || strings.HasPrefix(request, "query ds_3") || request == "markdown row_p1" ||
					request == "markdown pg_1" {
					t.Errorf("requests = %q: read %q", asked, request)
				}
			}
			// A table the pass reads is queried whole, the other chosen ones for their titles.
			for _, table := range []struct{ name, query string }{{"accounts", "query ds_1 since ever"}, {"deals", "query ds_2 since ever"}} {
				want := table.query + " title"
				if slices.Contains(tables, table.name) {
					want = table.query + " whole"
				}
				if !slices.Contains(asked, want) {
					t.Errorf("requests = %q, want %q", asked, want)
				}
			}
			if sinks["users"] == nil || len(sinks["users"].rows) != 1 {
				t.Errorf("users = %v", sinks["users"])
			}
		})
	}
	t.Run("holds every data source's rows, and no other page, when no table is chosen", func(t *testing.T) {
		e := workspace(t, nil)
		sinks, docs := pass(t, e, Source{Secret: notionTestSecret, Settings: json.RawMessage(`{"pages":"database_rows"}`)}, "users", "pages")
		want := []string{"row_a1", "row_a2", "row_d1", "row_p1"}
		if got := pageIDs(sinks["pages"]); !slices.Equal(got, want) || len(docs.puts) != 4 {
			t.Fatalf("pages = %q, documents = %q", got, docs.putNames())
		}
	})
	// A chosen database renamed in Notion (Accounts to Customers) leaves its
	// old table name in the choice, and the syncer passes only the tables it
	// still discovers: the pass is refused rather than empty the pages table
	// of that database's rows and their documents.
	renamed := func(t *testing.T) *notionEdits {
		e := workspace(t, nil)
		e.sources["ds_1"] = notionTestSource("ds_1", "Customers", "2026-01-01T00:00:00.000Z", `{}`)
		return e
	}
	for name, tables := range map[string][]string{
		"a full read":               {"users", "pages", "deals"},
		"a lone reconcile of pages": {"users", "pages"},
	} {
		t.Run("refuses "+name+" once a chosen database is renamed", func(t *testing.T) {
			e := renamed(t)
			var in []Table
			sinks, writers := map[string]*rowSink{}, map[string]RowWriter{}
			for _, name := range tables {
				in = append(in, Table{Name: name})
				sinks[name] = &rowSink{}
				writers[name] = sinks[name]
			}
			docs := &granolaDocs{want: map[string]bool{"pages": true}}
			_, err := e.kind(nil).SyncPass(ctx, chosen, in, writers, docs)
			if msg := refusedMessage(t, err); !strings.Contains(msg, "table accounts") {
				t.Fatalf("refusal = %q", msg)
			}
			if len(sinks["pages"].rows) != 0 || len(docs.puts) != 0 || len(docs.drops) != 0 {
				t.Fatalf("pages = %v, documents = %q, drops = %q", sinks["pages"].rows, docs.putNames(), docs.drops)
			}
		})
	}
	// A database the choice leaves out may be renamed: its rows were never
	// the pages table's.
	t.Run("reads on once a database left out is renamed", func(t *testing.T) {
		e := workspace(t, nil)
		e.sources["ds_3"] = notionTestSource("ds_3", "Launches", "2026-01-03T00:00:00.000Z", `{}`)
		sinks, docs := pass(t, e, chosen, "users", "pages")
		if got := pageIDs(sinks["pages"]); !slices.Equal(got, chosenRows) || len(docs.drops) != 0 {
			t.Fatalf("pages = %q, drops = %q", got, docs.drops)
		}
	})
	// Discover lists a chosen database's table it no longer finds as
	// unavailable in either mode, so the syncer fails that table and keeps
	// what it holds rather than read on without it and drop it.
	for name, settings := range map[string]string{
		"database rows only": `{"tables":["users","pages","accounts"],"pages":"database_rows"}`,
		"every page":         `{"tables":["users","pages","accounts"]}`,
	} {
		t.Run("discovers a renamed chosen database as unavailable under "+name, func(t *testing.T) {
			d, err := renamed(t).kind(nil).Discover(ctx, Source{Secret: notionTestSecret, ForSync: true, Settings: json.RawMessage(settings)})
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(d.Unavailable, func(u Unavailable) bool { return u.Name == "accounts" })
			if i < 0 || !strings.Contains(d.Unavailable[i].Reason, "choose the connection's tables again") {
				t.Fatalf("unavailable = %+v", d.Unavailable)
			}
			if slices.ContainsFunc(d.Unavailable, func(u Unavailable) bool { return u.Name == "deals" || u.Name == "pages" }) {
				t.Fatalf("unavailable = %+v", d.Unavailable)
			}
		})
	}
	// Every page needs no database by name: a rename there loses nothing.
	t.Run("reads every shared page once a chosen database is renamed", func(t *testing.T) {
		e := renamed(t)
		sinks, _ := pass(t, e, Source{Secret: notionTestSecret, Settings: json.RawMessage(`{"tables":["users","pages","accounts"]}`)},
			"users", "pages")
		if got := len(sinks["pages"].rows); got != 5 {
			t.Fatalf("pages = %d rows, want 5", got)
		}
	})

	// Every shared page, as before the choice: an unchosen data source's
	// rows too, and the page that is no row.
	t.Run("holds every shared page without database rows only", func(t *testing.T) {
		e := workspace(t, nil)
		sinks, docs := pass(t, e, Source{Secret: notionTestSecret, Settings: json.RawMessage(`{"tables":["users","pages","accounts"]}`)},
			"users", "pages")
		want := []string{"pg_1", "row_a1", "row_a2", "row_d1", "row_p1"}
		if got := pageIDs(sinks["pages"]); !slices.Equal(got, want) || len(docs.puts) != 5 {
			t.Fatalf("pages = %q, documents = %q", got, docs.putNames())
		}
	})

	// cursorOf is Start's cursor over tables, at since.
	cursorOf := func(t *testing.T, e *notionEdits, tables []Table) json.RawMessage {
		t.Helper()
		start, err := e.kind(nil).Start(ctx, chosen, tables)
		if err != nil {
			t.Fatal(err)
		}
		var c notionCursor
		if err := json.Unmarshal(start.Cursor, &c); err != nil {
			t.Fatal(err)
		}
		c.Since, c.Full = since, since
		b, _ := json.Marshal(c)
		e.took()
		return b
	}
	followed := []Table{{Name: "pages"}, {Name: "accounts"}, {Name: "deals"}}
	// A change read follows the tables the syncer passes: all three, pages
	// alone, or pages with a table just chosen, which it resets.
	for name, read := range map[string]struct{ was, tables []Table }{
		"every followed table":      {followed, followed},
		"pages alone":               {followed, []Table{{Name: "pages"}}},
		"pages and a table it adds": {[]Table{{Name: "pages"}, {Name: "accounts"}}, []Table{{Name: "pages"}, {Name: "deals"}}},
	} {
		t.Run("follows the chosen data sources' rows with "+name, func(t *testing.T) {
			e := workspace(t, map[string]notionEdit{
				"row_a1": {edited: after, source: "ds_1", properties: title("Acme Corp")},
				"row_d2": {edited: after, source: "ds_2", properties: title("Bigger deal"), created: after},
				"row_p2": {edited: after, source: "ds_3", properties: title("Relaunch"), created: after},
				"pg_2":   {edited: after, properties: title("Notes"), created: after},
				// Trashed since: a chosen data source's row, and a page that is no row.
				"row_a2": {edited: after, source: "ds_1", properties: title("Globex"), trashed: true},
				"pg_1":   {edited: after, properties: title("Roadmap"), trashed: true},
			})
			cursor := cursorOf(t, e, read.was)
			w := newNotionChanges()
			w.held = map[string]bool{"row_a1": true, "row_a2": true, "row_d1": true}
			if _, err := e.kind(nil).Changes(ctx, chosen, read.tables, cursor, w); err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"upsert pages row_a1", "upsert pages row_d2", "delete pages row_a2"} {
				if !slices.Contains(w.log, want) {
					t.Errorf("changes = %q, want %q", w.log, want)
				}
			}
			for _, unwanted := range []string{"upsert pages row_p2", "upsert pages pg_2", "delete pages pg_1"} {
				if slices.Contains(w.log, unwanted) {
					t.Errorf("changes = %q: %q", w.log, unwanted)
				}
			}
			if puts := sorted(w.putNames()); !slices.Equal(puts, []string{"pages row_a1", "pages row_d2"}) || len(w.drops) != 0 {
				t.Errorf("documents = %q, drops = %q", puts, w.drops)
			}
			asked := e.took()
			for _, request := range asked {
				if request == "search pages descending" || strings.HasPrefix(request, "query ds_3") {
					t.Errorf("requests = %q: read %q", asked, request)
				}
			}
		})
	}
	// A change read of pages is refused as a full read is once a chosen
	// database is renamed: none of its rows is upserted or deleted.
	t.Run("refuses a change read of pages once a chosen database is renamed", func(t *testing.T) {
		e := workspace(t, nil)
		cursor := cursorOf(t, e, followed)
		e.sources["ds_1"] = notionTestSource("ds_1", "Customers", "2026-01-01T00:00:00.000Z", `{}`)
		w := newNotionChanges()
		w.held = map[string]bool{"row_a1": true, "row_a2": true, "row_d1": true}
		_, err := e.kind(nil).Changes(ctx, chosen, []Table{{Name: "pages"}, {Name: "deals"}}, cursor, w)
		if msg := refusedMessage(t, err); !strings.Contains(msg, "table accounts") {
			t.Fatalf("refusal = %q", msg)
		}
		if len(w.log) != 0 || len(w.drops) != 0 {
			t.Fatalf("changes = %q, drops = %q", w.log, w.drops)
		}
	})
}
