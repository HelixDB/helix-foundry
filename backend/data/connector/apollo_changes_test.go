package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

// apolloChanges is the ChangeWriter an Apollo change read fills.
type apolloChanges struct {
	cursorChanges
	cascades []string
}

func (c *apolloChanges) DeleteWhere(table, column string, value any) error {
	c.cascades = append(c.cascades, fmt.Sprint(table, " ", column, "=", value))
	return nil
}

func (c *apolloChanges) ids(table string) []string {
	var ids []string
	key, _ := apolloTableOf(table)
	for _, row := range c.upserts[table] {
		id := ""
		for _, col := range key.key {
			id += fmt.Sprint(row[col])
		}
		ids = append(ids, id)
	}
	return ids
}

func apolloFollowedTables() []Table {
	var tables []Table
	for _, name := range apolloFollowed {
		tables = append(tables, Table{Name: name})
	}
	return tables
}

func apolloAt(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

func TestApolloCapture(t *testing.T) {
	k := &apolloKind{}
	for _, table := range apolloTables {
		want := CaptureFull
		if slices.Contains(apolloFollowed, table.name) {
			want = CaptureCursor
		}
		if got := k.Capture(Source{}, table.name); got != want {
			t.Errorf("Capture(%s) = %s, want %s", table.name, got, want)
		}
	}
}

func TestApolloChanges(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	clock := apolloNow
	apolloNow = func() time.Time { return now }
	t.Cleanup(func() { apolloNow = clock })
	ctx := context.Background()

	f, k := apolloTeamFake(t)
	start, err := k.Start(ctx, apolloTestSource(), apolloFollowedTables())
	if err != nil {
		t.Fatal(err)
	}
	var cursor apolloCursor
	if err := json.Unmarshal(start.Cursor, &cursor); err != nil || cursor.Team != "team-1" || len(cursor.Tables) != len(apolloFollowed) ||
		!cursor.Tables["contacts"].Equal(now.Add(-ChangeOverlap)) {
		t.Fatalf("start cursor = %s, %v", start.Cursor, err)
	}

	// A day on: c-2 was updated and joined a list, c-3 is new, deal d-2 was
	// updated yesterday; c-1 and d-1 are as they were.
	later := now.Add(24 * time.Hour)
	apolloNow = func() time.Time { return later }
	f.records["/api/v1/contacts/search"][1] = apolloContact("c-2", "2026-01-02T00:00:00.000Z", apolloAt(now.Add(time.Hour)),
		[]string{"list-1"}, nil, nil)
	f.put("/api/v1/contacts/search", apolloContact("c-3", apolloAt(now.Add(2*time.Hour)), apolloAt(now.Add(2*time.Hour)),
		nil, []map[string]any{apolloCampaignStatus("seq-1", "paused", "2026-12-17T13:00:00Z")}, nil))
	f.put("/api/v1/opportunities/search", apolloDeal("d-2", "2026-05-01T00:00:00.000Z", "2026-12-17"))
	f.calls = nil
	w := &apolloChanges{}
	next, err := k.Changes(ctx, apolloTestSource(), apolloFollowedTables(), start.Cursor, w)
	if err != nil {
		t.Fatal(err)
	}
	if got := w.ids("contacts"); !slices.Equal(got, []string{"c-3", "c-2"}) {
		t.Fatalf("contacts upserted = %v", got)
	}
	if got := w.ids("contact_lists"); !slices.Equal(got, []string{"c-2list-1"}) {
		t.Fatalf("contact_lists upserted = %v", got)
	}
	if got := w.ids("sequence_contacts"); !slices.Equal(got, []string{"c-3seq-1"}) {
		t.Fatalf("sequence_contacts upserted = %v", got)
	}
	wantCascades := []string{"contact_lists contact_id=c-3", "sequence_contacts contact_id=c-3",
		"contact_lists contact_id=c-2", "sequence_contacts contact_id=c-2"}
	if !slices.Equal(w.cascades, wantCascades) || len(w.resets) != 0 {
		t.Fatalf("cascades %v, resets %v", w.cascades, w.resets)
	}
	if got := w.ids("deals"); !slices.Equal(got, []string{"d-2"}) {
		t.Fatalf("deals upserted = %v", got)
	}
	contactCalls := f.callsTo("/api/v1/contacts/search")
	if len(contactCalls) != 1 || contactCalls[0].body["sort_by_field"] != "contact_updated_at" || contactCalls[0].body["sort_ascending"] != false {
		t.Fatalf("contact change read = %v", contactCalls)
	}
	// Deals are filtered from the day before the cursor's.
	if q := f.callsTo("/api/v1/opportunities/search")[0].query; q.Get("opportunity_updated_at[min]") != "2026-12-16" ||
		q.Get("sort_by_field") != "opportunity_created_at" {
		t.Fatalf("deal change read = %v", q)
	}
	var out apolloCursor
	if err := json.Unmarshal(next, &out); err != nil || !out.Tables["deals"].Equal(later.Add(-ChangeOverlap)) || out.Team != "team-1" {
		t.Fatalf("next cursor = %s", next)
	}

	t.Run("another team", func(t *testing.T) {
		f.team = "team-2"
		t.Cleanup(func() { f.team = "team-1" })
		if _, err := k.Changes(ctx, apolloTestSource(), apolloFollowedTables(), next, &apolloChanges{}); !errors.Is(err, ErrCursorExpired) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("an unreadable cursor", func(t *testing.T) {
		if _, err := k.Changes(ctx, apolloTestSource(), apolloFollowedTables(), json.RawMessage(`[`), &apolloChanges{}); !errors.Is(err, ErrCursorExpired) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("tables without a cursor, or not followed", func(t *testing.T) {
		w := &apolloChanges{}
		tables := append(apolloFollowedTables(), Table{Name: "tasks"})
		if _, err := k.Changes(ctx, apolloTestSource(), tables, json.RawMessage(`{"team":"team-1","tables":{"deals":"2026-12-17T00:00:00Z"}}`), w); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(w.resets, []string{"contacts", "contact_lists", "sequence_contacts", "tasks"}) {
			t.Fatalf("resets = %v", w.resets)
		}
		if len(f.callsTo("/api/v1/tasks/search")) != 0 {
			t.Fatal("a change read read tasks")
		}
	})
	t.Run("too many changes", func(t *testing.T) {
		changed := apolloChangedCap
		apolloChangedCap = 1
		f.put("/api/v1/opportunities/search", apolloDeal("d-3", "2026-06-01T00:00:00.000Z", "2026-12-18"))
		t.Cleanup(func() { apolloChangedCap = changed; f.remove("/api/v1/opportunities/search", "d-3") })
		w := &apolloChanges{}
		if _, err := k.Changes(ctx, apolloTestSource(), apolloFollowedTables(), start.Cursor, w); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(w.resets, []string{"contacts", "contact_lists", "sequence_contacts", "deals"}) {
			t.Fatalf("resets = %v", w.resets)
		}
	})
	t.Run("a contact with no update time", func(t *testing.T) {
		f.put("/api/v1/contacts/search", apolloContact("c-4", apolloAt(later), "2099-not-a-time", nil, nil, nil))
		t.Cleanup(func() { f.remove("/api/v1/contacts/search", "c-4") })
		w := &apolloChanges{}
		if _, err := k.Changes(ctx, apolloTestSource(), apolloFollowedTables(), start.Cursor, w); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(w.resets, "contacts") || slices.Contains(w.resets, "deals") {
			t.Fatalf("resets = %v", w.resets)
		}
	})
	t.Run("a refused read fails the change read", func(t *testing.T) {
		f.status["/api/v1/opportunities/search"] = apolloRefusal{status: 403, body: `{"error_details":{"code":"AUTH.AUTHORIZATION.ENDPOINT_ACCESS_DENIED"}}`}
		t.Cleanup(func() { delete(f.status, "/api/v1/opportunities/search") })
		if _, err := k.Changes(ctx, apolloTestSource(), apolloFollowedTables(), start.Cursor, &apolloChanges{}); err == nil {
			t.Fatal("a refused deal read passed")
		}
	})
}
