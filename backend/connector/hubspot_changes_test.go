package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// hsChanges records a change read's writes in order, and its documents.
type hsChanges struct {
	*hsDocs
	ops    []string
	resets []string
}

func newHSChanges() *hsChanges { return &hsChanges{hsDocs: &hsDocs{}} }

// Upsert records a record's row by its id, an association's by its ids.
func (c *hsChanges) Upsert(table string, row map[string]any) error {
	id, ok := row["id"].(string)
	if !ok {
		var ids []string
		for _, k := range slices.Sorted(maps.Keys(row)) {
			if strings.HasSuffix(k, "_id") {
				ids = append(ids, fmt.Sprint(row[k]))
			}
		}
		id = strings.Join(ids, "/")
	}
	c.ops = append(c.ops, "upsert "+table+" "+id)
	return nil
}

func (c *hsChanges) UpsertJSON(table string, _ []byte) error {
	return fmt.Errorf("unexpected encoded upsert to %s", table)
}

func (c *hsChanges) Delete(table string, key map[string]any) error {
	c.ops = append(c.ops, fmt.Sprintf("delete %s %v", table, key["id"]))
	return nil
}

func (c *hsChanges) DeleteWhere(table, column string, value any) error {
	c.ops = append(c.ops, fmt.Sprintf("delete %s where %s = %v", table, column, value))
	return nil
}

func (c *hsChanges) Reset(table, _ string) { c.resets = append(c.resets, table) }

func hsCursor(t *testing.T, portal string, tables map[string]time.Time) json.RawMessage {
	return json.RawMessage(encode(t, hubspotCursor{Portal: portal, Tables: tables}))
}

// hsStamp is a time as HubSpot gives a last change.
func hsStamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

func TestHubSpotChanges(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	since := now.Add(-2 * time.Hour).Truncate(time.Millisecond)

	t.Run("follows objects and associations, and reads owners and pipelines in full", func(t *testing.T) {
		k := &hubspotKind{}
		for table, want := range map[string]Capture{"contacts": CaptureCursor, "pets": CaptureCursor, "deal_contacts": CaptureCursor,
			"owners": CaptureFull, "pipelines": CaptureFull, "pipeline_stages": CaptureFull} {
			if got := k.Capture(Source{}, table); got != want {
				t.Errorf("Capture(%s) = %s", table, got)
			}
		}
	})
	t.Run("starts each table before the full read, less five minutes", func(t *testing.T) {
		a := hsCRM(t)
		before := time.Now()
		start, err := hsKind(t, a.serve()).Start(ctx, hsSource(), []Table{{Name: "contacts"}, {Name: "notes"}})
		after := time.Now()
		var cursor hubspotCursor
		if err != nil || json.Unmarshal(start.Cursor, &cursor) != nil || cursor.Portal != hsPortal || len(cursor.Tables) != 2 {
			t.Fatalf("Start = %s, %v", start.Cursor, err)
		}
		if at := cursor.Tables["notes"]; at.Before(before.Add(-hubspotOverlap).Truncate(time.Millisecond)) || at.After(after.Add(-hubspotOverlap)) {
			t.Fatalf("cursor = %s, want %s before the read", at, hubspotOverlap)
		}
	})
	// Deletes come first, so a record deleted and restored since stays.
	t.Run("deletes records archived since, then writes those changed since and drops those merged into them", func(t *testing.T) {
		a := hsCRM(t)
		contacts := a.objects["contacts"]
		contacts.records[0].props["lastmodifieddate"] = hsStamp(since.Add(time.Minute))
		contacts.records[0].props["hs_merged_object_ids"] = "101;150;151"
		contacts.records[1].props["lastmodifieddate"] = hsStamp(since.Add(-time.Minute))
		contacts.records[2].props["lastmodifieddate"] = hsStamp(since)
		contacts.archived = []hsRec{{id: "160", archivedAt: hsStamp(since.Add(time.Hour))}, {id: "161", archivedAt: hsStamp(since.Add(-time.Hour))},
			{id: "103", archivedAt: hsStamp(since.Add(time.Minute))}}
		k := hsKind(t, a.serve())
		d := hsDiscover(t, k)
		changes := newHSChanges()
		before := time.Now()
		raw, err := k.Changes(ctx, hsSource(), []Table{findTable(t, d, "contacts"), findTable(t, d, "companies")},
			hsCursor(t, hsPortal, map[string]time.Time{"contacts": since}), changes)
		after := time.Now()
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"delete contacts 160", "delete contacts 103", "upsert contacts 103", "delete contacts 150",
			"delete contacts 151", "upsert contacts 101"}
		if !slices.Equal(changes.ops, want) || !slices.Equal(changes.resets, []string{"companies"}) {
			t.Fatalf("ops = %v, resets = %v", changes.ops, changes.resets)
		}
		if got := a.searches[0]; got != fmt.Sprintf(`[{"filters":[{"operator":"GTE","propertyName":"lastmodifieddate","value":"%d"}]}]`, since.UnixMilli()) {
			t.Fatalf("search = %s", got)
		}
		var cursor hubspotCursor
		if err := json.Unmarshal(raw, &cursor); err != nil || cursor.Portal != hsPortal {
			t.Fatalf("cursor = %s", raw)
		}
		for _, name := range []string{"contacts", "companies"} {
			if at := cursor.Tables[name]; at.Before(before.Add(-hubspotOverlap).Truncate(time.Millisecond)) || at.After(after.Add(-hubspotOverlap)) {
				t.Fatalf("%s cursor = %s", name, at)
			}
		}
	})
	t.Run("replaces the associations of changed records, and drops those of deleted ones", func(t *testing.T) {
		a := hsCRM(t)
		a.objects["deals"].records[0].props["hs_lastmodifieddate"] = hsStamp(since.Add(time.Minute))
		a.objects["deals"].archived = []hsRec{{id: "399", archivedAt: hsStamp(since.Add(time.Minute))}}
		a.objects["contacts"].archived = []hsRec{{id: "199", archivedAt: hsStamp(since.Add(time.Minute))}}
		k := hsKind(t, a.serve())
		d := hsDiscover(t, k)
		changes := newHSChanges()
		_, err := k.Changes(ctx, hsSource(), []Table{findTable(t, d, "deals"), findTable(t, d, "deal_contacts")},
			hsCursor(t, hsPortal, map[string]time.Time{"deals": since, "deal_contacts": since}), changes)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"delete deals 399", "upsert deals 301",
			"delete deal_contacts where deal_id = 399", "delete deal_contacts where contact_id = 199",
			"delete deal_contacts where deal_id = 301", "upsert deal_contacts 101/301/3", "upsert deal_contacts 102/301/3", "upsert deal_contacts 103/301/3",
			"upsert deal_contacts 103/301/3"}
		if !slices.Equal(changes.ops, want) {
			t.Fatalf("ops = %v", changes.ops)
		}
		// The deals' archived list and search are read once for both tables.
		if n := strings.Count(strings.Join(a.paths, "\n"), "POST "+hsAPI("objects", "deals", "search")); n != 1 {
			t.Fatalf("%d searches of deals", n)
		}
	})
	t.Run("puts the documents of changed notes", func(t *testing.T) {
		a := hsCRM(t)
		notes := a.objects["notes"]
		notes.records[0].props["hs_lastmodifieddate"] = hsStamp(since.Add(time.Minute))
		notes.records[1].props["hs_lastmodifieddate"] = hsStamp(since.Add(2 * time.Minute))
		k := hsKind(t, a.serve())
		d := hsDiscover(t, k)
		changes := newHSChanges()
		changes.held = map[string]string{"402": "1|old"}
		_, err := k.Changes(ctx, hsSource(), []Table{findTable(t, d, "notes")}, hsCursor(t, hsPortal, map[string]time.Time{"notes": since}), changes)
		if err != nil {
			t.Fatal(err)
		}
		if len(changes.puts) != 1 || changes.puts[0].ExternalID != "401" || !strings.Contains(string(changes.puts[0].Text), "Oat Benson") ||
			!slices.Equal(changes.drops, []string{"402"}) {
			t.Fatalf("puts = %+v, drops = %v", changes.puts, changes.drops)
		}
	})
	t.Run("replaces the associations of changed records, and drops those of records merged away", func(t *testing.T) {
		a := hsCRM(t)
		contacts := a.objects["contacts"]
		contacts.records[0].props["lastmodifieddate"] = hsStamp(since.Add(time.Minute))
		contacts.records[0].props["hs_merged_object_ids"] = "101;150;151"
		k := hsKind(t, a.serve())
		d := hsDiscover(t, k)
		a.paths = nil
		changes := newHSChanges()
		_, err := k.Changes(ctx, hsSource(), []Table{findTable(t, d, "contact_companies"), findTable(t, d, "deal_contacts")},
			hsCursor(t, hsPortal, map[string]time.Time{"contact_companies": since, "deal_contacts": since}), changes)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"delete contact_companies where contact_id = 150", "delete contact_companies where contact_id = 151",
			"delete contact_companies where contact_id = 101", "upsert contact_companies 201/101/279", "upsert contact_companies 201/101/1",
			"delete deal_contacts where contact_id = 150", "delete deal_contacts where contact_id = 151"}
		if !slices.Equal(changes.ops, want) {
			t.Fatalf("ops = %v", changes.ops)
		}
		// The contacts' merges are read once for both tables.
		if n := strings.Count(strings.Join(a.paths, "\n"), "POST "+hsAPI("objects", "contacts", "batch", "read")); n != 1 {
			t.Fatalf("%d batch reads of contacts", n)
		}
	})
	t.Run("pages a window by key, never by offset", func(t *testing.T) {
		a := hsCRM(t)
		companies := a.objects["companies"]
		companies.records = nil
		for i := range 1000 {
			at := since.Add(time.Duration(i/2) * time.Millisecond)
			companies.records = append(companies.records, hsRec{id: strconv.Itoa(100_000 + i), props: map[string]string{"hs_lastmodifieddate": hsStamp(at)}})
		}
		ids, ok, err := hsKind(t, a.serve()).client(hsSource()).changedSince(ctx, hubspotObjects[1], since)
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		if len(ids) != 1000 || len(slices.Compact(slices.Sorted(slices.Values(ids)))) != 1000 ||
			a.searches[1] != fmt.Sprintf(`[{"filters":[{"operator":"GTE","propertyName":"hs_lastmodifieddate","value":"%d"}]}]`, since.Add(99*time.Millisecond).UnixMilli()) {
			t.Fatalf("%d ids, searches %v", len(ids), a.searches)
		}
	})
	t.Run("finds every record when records it read change or are archived while it pages", func(t *testing.T) {
		a := hsCRM(t)
		companies := a.objects["companies"]
		companies.records = nil
		for i := range 500 {
			at := since.Add(time.Duration(i) * time.Millisecond)
			companies.records = append(companies.records, hsRec{id: strconv.Itoa(100_000 + i), props: map[string]string{"hs_lastmodifieddate": hsStamp(at)}})
		}
		// After the first page, one record it read changes again and another is archived.
		a.afterSearch = func(n int) {
			if n == 1 {
				companies.records[10].props["hs_lastmodifieddate"] = hsStamp(since.Add(time.Hour))
				companies.records = slices.Delete(companies.records, 20, 21)
			}
		}
		ids, ok, err := hsKind(t, a.serve()).client(hsSource()).changedSince(ctx, hubspotObjects[1], since)
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		for i := range 500 {
			if !slices.Contains(ids, strconv.Itoa(100_000+i)) {
				t.Fatalf("lost %d of %d ids", 100_000+i, len(ids))
			}
		}
		if len(ids) != 500 {
			t.Fatalf("%d ids", len(ids))
		}
	})
	t.Run("reads records changed in one millisecond past a page by id", func(t *testing.T) {
		a := hsCRM(t)
		companies := a.objects["companies"]
		companies.records = nil
		for i := range hubspotSearchPage + 30 {
			companies.records = append(companies.records, hsRec{id: strconv.Itoa(100_000 + i), props: map[string]string{"hs_lastmodifieddate": hsStamp(since)}})
		}
		companies.records = append(companies.records, hsRec{id: "99", props: map[string]string{"hs_lastmodifieddate": hsStamp(since.Add(time.Second))}})
		ids, ok, err := hsKind(t, a.serve()).client(hsSource()).changedSince(ctx, hubspotObjects[1], since)
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		if len(ids) != hubspotSearchPage+31 || ids[len(ids)-1] != "99" {
			t.Fatalf("%d ids, last %s", len(ids), ids[len(ids)-1])
		}
		ms := since.UnixMilli()
		want := []string{
			fmt.Sprintf(`[{"filters":[{"operator":"GTE","propertyName":"hs_lastmodifieddate","value":"%d"}]}]`, ms),
			fmt.Sprintf(`[{"filters":[{"operator":"EQ","propertyName":"hs_lastmodifieddate","value":"%d"},{"operator":"GT","propertyName":"hs_object_id","value":"0"}]}]`, ms),
			fmt.Sprintf(`[{"filters":[{"operator":"EQ","propertyName":"hs_lastmodifieddate","value":"%d"},{"operator":"GT","propertyName":"hs_object_id","value":"100199"}]}]`, ms),
			fmt.Sprintf(`[{"filters":[{"operator":"GT","propertyName":"hs_lastmodifieddate","value":"%d"}]}]`, ms),
		}
		if !slices.Equal(a.searches, want) {
			t.Fatalf("searches = %v", a.searches)
		}
	})
	t.Run("resets the tables of an object with too many changes, to read them in full", func(t *testing.T) {
		saved := hubspotChangedCap
		hubspotChangedCap = 2
		t.Cleanup(func() { hubspotChangedCap = saved })
		a := hsCRM(t)
		for i, r := range a.objects["contacts"].records {
			r.props["lastmodifieddate"] = hsStamp(since.Add(time.Duration(i) * time.Minute))
		}
		k := hsKind(t, a.serve())
		d := hsDiscover(t, k)
		changes := newHSChanges()
		_, err := k.Changes(ctx, hsSource(), []Table{findTable(t, d, "contacts"), findTable(t, d, "contact_companies"), findTable(t, d, "deal_contacts")},
			hsCursor(t, hsPortal, map[string]time.Time{"contacts": since, "contact_companies": since, "deal_contacts": since}), changes)
		if err != nil {
			t.Fatal(err)
		}
		if len(changes.ops) != 0 || !slices.Equal(changes.resets, []string{"contacts", "contact_companies", "deal_contacts"}) {
			t.Fatalf("ops = %v, resets = %v", changes.ops, changes.resets)
		}
	})
	t.Run("leaves deletes past the archived cap to the full reads, and stops listing them", func(t *testing.T) {
		saved := hubspotArchivedCap
		hubspotArchivedCap = 2
		t.Cleanup(func() { hubspotArchivedCap = saved })
		a := hsCRM(t)
		for i := range 5 {
			a.objects["contacts"].archived = append(a.objects["contacts"].archived, hsRec{id: strconv.Itoa(170 + i), archivedAt: hsStamp(since.Add(time.Minute))})
		}
		k := hsKind(t, a.serve())
		d := hsDiscover(t, k)
		changes := newHSChanges()
		raw, err := k.Changes(ctx, hsSource(), []Table{findTable(t, d, "contacts")}, hsCursor(t, hsPortal, map[string]time.Time{"contacts": since}), changes)
		if err != nil {
			t.Fatal(err)
		}
		var cursor hubspotCursor
		if err := json.Unmarshal(raw, &cursor); err != nil || !slices.Equal(cursor.ArchivedOver, []string{"contacts"}) ||
			!slices.Equal(changes.ops, []string{"delete contacts 170", "delete contacts 171"}) {
			t.Fatalf("ops = %v, cursor = %s", changes.ops, raw)
		}
		a.paths = nil
		again := newHSChanges()
		raw, err = k.Changes(ctx, hsSource(), []Table{findTable(t, d, "contacts")}, raw, again)
		if err != nil || slices.Contains(a.paths, "GET "+hsAPI("objects", "contacts")) || len(again.ops) != 0 ||
			!strings.Contains(string(raw), `"archived_over":["contacts"]`) {
			t.Fatalf("listed the recycle bin again: %v, ops = %v, cursor = %s, %v", a.paths, again.ops, raw, err)
		}
		// A full read's cursor starts afresh.
		start, err := k.Start(ctx, hsSource(), []Table{{Name: "contacts"}})
		if err != nil || strings.Contains(string(start.Cursor), "archived_over") {
			t.Fatalf("Start = %s, %v", start.Cursor, err)
		}
	})
	t.Run("leaves deletes of an object whose archived records HubSpot can't list to the full reads", func(t *testing.T) {
		a := hsCRM(t)
		a.objects["meetings"].noBin = true
		a.objects["meetings"].records = []hsRec{{id: "701", created: "2026-04-04T00:00:00Z",
			props: map[string]string{"hs_lastmodifieddate": hsStamp(since.Add(time.Minute))}}}
		k := hsKind(t, a.serve())
		d := hsDiscover(t, k)
		tables := []Table{findTable(t, d, "meetings"), findTable(t, d, "meeting_contacts")}
		cursor := hsCursor(t, hsPortal, map[string]time.Time{"meetings": since, "meeting_contacts": since})
		changes := newHSChanges()
		raw, err := k.Changes(ctx, hsSource(), tables, cursor, changes)
		if err != nil {
			t.Fatal(err)
		}
		var next hubspotCursor
		if err := json.Unmarshal(raw, &next); err != nil || !slices.Equal(next.ArchivedOver, []string{"meetings"}) ||
			!slices.Equal(changes.ops, []string{"upsert meetings 701", "delete meeting_contacts where meeting_id = 701"}) {
			t.Fatalf("ops = %v, cursor = %s", changes.ops, raw)
		}
		a.paths = nil
		if _, err := k.Changes(ctx, hsSource(), tables, raw, newHSChanges()); err != nil ||
			slices.Contains(a.paths, "GET "+hsAPI("objects", "meetings")) {
			t.Fatalf("listed the recycle bin again: %v, %v", a.paths, err)
		}
	})
	for name, cursor := range map[string]json.RawMessage{
		"another account's": hsCursor(t, "999", map[string]time.Time{"contacts": since}),
		"an unreadable":     json.RawMessage(`[]`),
		"a too old":         hsCursor(t, hsPortal, map[string]time.Time{"contacts": now.Add(-hubspotDeletedWindow - time.Hour)}),
	} {
		t.Run("expires "+name+" cursor", func(t *testing.T) {
			a := hsCRM(t)
			_, err := hsKind(t, a.serve()).Changes(ctx, hsSource(), []Table{{Name: "contacts"}}, cursor, newHSChanges())
			if !errors.Is(err, ErrCursorExpired) {
				t.Fatalf("Changes = %v", err)
			}
		})
	}
}
