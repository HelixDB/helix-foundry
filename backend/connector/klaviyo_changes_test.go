package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

// klaviyoChanges records a change read's calls in order: an upsert by its
// row's id, or its *_id columns joined when it has none.
type klaviyoChanges struct {
	noDocuments
	calls []string
}

func (c *klaviyoChanges) Upsert(table string, row map[string]any) error {
	id, ok := row["id"].(string)
	if !ok {
		var ids []string
		for _, k := range slices.Sorted(maps.Keys(row)) {
			if strings.HasSuffix(k, "_id") {
				ids = append(ids, fmt.Sprint(row[k]))
			}
		}
		id = strings.Join(ids, "/")
		if date, ok := row["date"]; ok {
			id += "@" + fmt.Sprint(date)
		}
	}
	c.calls = append(c.calls, "upsert "+table+" "+id)
	return nil
}

func (c *klaviyoChanges) UpsertJSON(table string, _ []byte) error {
	return fmt.Errorf("unexpected encoded upsert to %s", table)
}

func (c *klaviyoChanges) Delete(table string, key map[string]any) error {
	return fmt.Errorf("unexpected delete from %s of %v", table, key)
}

func (c *klaviyoChanges) DeleteWhere(table, column string, value any) error {
	c.calls = append(c.calls, fmt.Sprintf("where %s %s=%v", table, column, value))
	return nil
}

func (c *klaviyoChanges) Reset(table, _ string) { c.calls = append(c.calls, "reset "+table) }

// klaviyoFollowed are the tables a change read follows.
var klaviyoFollowed = func() []Table {
	var out []Table
	for _, t := range klaviyoTables {
		if _, extra := klaviyoExtraOf(t.name); !extra && !slices.Contains(klaviyoWhole, t.name) {
			out = append(out, Table{Name: t.name})
		}
	}
	return out
}()

func TestKlaviyoCapture(t *testing.T) {
	k := &klaviyoKind{}
	for _, table := range klaviyoTables {
		want := CaptureCursor
		if slices.Contains(klaviyoWhole, table.name) || slices.Contains([]string{"metric_channel_daily", "metric_message_monthly", "flow_message_monthly", "coupons", "coupon_codes"}, table.name) {
			want = CaptureFull
		}
		if got := k.Capture(Source{}, table.name); got != want {
			t.Errorf("%s: capture %s, want %s", table.name, got, want)
		}
	}
}

func TestKlaviyoChanges(t *testing.T) {
	ctx := context.Background()
	settings := `{"history_start":"2024-01-01","event_metric_ids":["MSHOP"],"segment_ids":["S1"],"conversion_metric_id":"MSHOP"}`
	src := klaviyoSource(settings)
	s, err := klaviyoSettingsOf(src.Settings)
	if err != nil {
		t.Fatal(err)
	}
	cursorAt := func(tables map[string]time.Time) json.RawMessage {
		c := klaviyoCursorOf("ACCT1", s)
		c.Tables = tables
		return encodeJSON(c)
	}
	// every table's cursor at at, but for the report tables' at their own.
	cursorOf := func(at time.Time, reports map[string]time.Time) map[string]time.Time {
		out := map[string]time.Time{}
		for _, table := range klaviyoFollowed {
			out[table.Name] = at
		}
		maps.Copy(out, reports)
		return out
	}

	t.Run("starts every table now, in the key's account", func(t *testing.T) {
		f := newKlaviyoFake(t)
		before := time.Now().Add(-ChangeOverlap - time.Second)
		start, err := f.kind().Start(ctx, src, klaviyoFollowed)
		if err != nil {
			t.Fatal(err)
		}
		var c klaviyoCursor
		if err := json.Unmarshal(start.Cursor, &c); err != nil {
			t.Fatal(err)
		}
		if c.Account != "ACCT1" || c.HistoryStart != "2024-01-01" || !slices.Equal(c.EventMetrics, []string{"MSHOP"}) ||
			c.Conversion != "MSHOP" || !slices.Equal(c.Segments, []string{"S1"}) || len(c.Tables) != len(klaviyoFollowed) {
			t.Fatalf("cursor = %s", start.Cursor)
		}
		for name, at := range c.Tables {
			if at.Before(before) || at.After(time.Now()) {
				t.Fatalf("%s starts at %s", name, at)
			}
		}
	})

	t.Run("upserts what changed, replacing children, and reads reports only when due", func(t *testing.T) {
		f := newKlaviyoFake(t)
		f.seed()
		day := time.Now().UTC().AddDate(0, 0, -5).Format(time.DateOnly)
		f.reports["/api/metric-aggregates"] = func(attributes map[string]any) any {
			return map[string]any{"data": map[string]any{"attributes": map[string]any{"dates": []string{day + "T05:00:00+00:00"},
				"data": []any{map[string]any{"measurements": map[string]any{"count": []any{1.0}, "sum_value": []any{10.0}, "unique": []any{1.0}}}}}}}
		}
		f.reports["/api/flow-series-reports"] = func(map[string]any) any {
			return map[string]any{"data": map[string]any{"attributes": map[string]any{"date_times": []string{day + "T00:00:00+00:00"},
				"results": []any{map[string]any{"groupings": map[string]any{"flow_id": "F1", "flow_message_id": "FM1", "send_channel": "email"},
					"statistics": map[string]any{"opens": []any{4.0}}}}}}}
		}
		// An archived flow, updated after the flows' cursor.
		f.listings["/api/flows"] = append(f.listings["/api/flows"], klaviyoRes("flow", "F2", map[string]any{"name": "Old welcome",
			"archived": true, "updated": "2024-03-01T00:00:00+00:00"}, nil))
		since := time.Date(2024, 2, 15, 0, 0, 0, 0, time.UTC)
		now := time.Now().UTC()
		tables := cursorOf(since, map[string]time.Time{
			"flows": since.AddDate(0, -1, 0), "campaign_message_stats": now.Add(-time.Hour),
			"flow_message_daily": now.Add(-7 * time.Hour), "segment_daily": now.Add(-time.Hour)})
		w := &klaviyoChanges{}
		next, err := f.kind().Changes(ctx, src, klaviyoFollowed, cursorAt(tables), w)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{
			"upsert profiles P2", "upsert profiles P3", // updated after the cursor
			"upsert profiles P1", // suppressed after it
			"upsert list_members L1/P2",
			"upsert segment_members P1/S1",
			"upsert campaigns C1", "where campaign_audiences campaign_id=C1", "upsert campaign_audiences A1",
			"upsert campaign_messages M1", "where campaign_variations message_id=M1", "upsert campaign_variations V1",
			"upsert flows F1", "where flow_actions flow_id=F1", "where flow_messages flow_id=F1",
			"upsert flow_actions FA1", "upsert flow_actions FA2",
			"upsert flows F2", "where flow_actions flow_id=F2", "where flow_messages flow_id=F2", // listed as archived
			"upsert flow_messages FM1",
			"upsert events E2",
			"upsert metric_daily MAPI@" + day, "upsert metric_daily MSHOP@" + day, "upsert metric_daily MOPEN@" + day,
			"upsert flow_message_daily F1/FM1@" + day,
		}
		if !slices.Equal(w.calls, want) {
			t.Fatalf("calls =\n%s\nwant\n%s", strings.Join(w.calls, "\n"), strings.Join(want, "\n"))
		}
		if !slices.ContainsFunc(f.gets, func(get string) bool {
			return strings.HasPrefix(get, "/api/flows?") && strings.Contains(get, "sort=updated") &&
				strings.Contains(get, "filter="+url.QueryEscape("equals(archived,true),greater-than(updated,2024-01-15T00:00:00Z)"))
		}) {
			t.Fatalf("archived flows never asked for since the cursor: %v", f.gets)
		}
		if len(f.posts["/api/campaign-values-reports"]) != 0 || len(f.posts["/api/segment-series-reports"]) != 0 {
			t.Fatalf("read reports not due: %v", f.posts)
		}
		frame := f.posts["/api/flow-series-reports"][0]["timeframe"].(map[string]any)
		if frame["start"] != now.AddDate(0, 0, -klaviyoRecent).Truncate(24*time.Hour).Format("2006-01-02T00:00:00") {
			t.Fatalf("flow report timeframe = %v", frame)
		}
		var c klaviyoCursor
		if err := json.Unmarshal(next, &c); err != nil {
			t.Fatal(err)
		}
		if !c.Tables["campaign_message_stats"].Equal(tables["campaign_message_stats"]) || !c.Tables["segment_daily"].Equal(tables["segment_daily"]) ||
			c.Tables["flow_message_daily"].Before(timeCursor(now)) || c.Tables["profiles"].Before(timeCursor(now)) {
			t.Fatalf("next cursor = %s", next)
		}
	})

	t.Run("a table without a cursor, and the segment tables after the segments changed, are reset", func(t *testing.T) {
		f := newKlaviyoFake(t)
		f.listings["/api/segments/S2/profiles"] = []klaviyoResource{}
		now := time.Now().UTC()
		tables := cursorOf(now.Add(-time.Hour), nil)
		delete(tables, "events")
		c := klaviyoCursorOf("ACCT1", s)
		c.Tables, c.Segments = tables, []string{"S2"}
		w := &klaviyoChanges{}
		if _, err := f.kind().Changes(ctx, src, []Table{{Name: "events"}, {Name: "segment_members"}, {Name: "segment_daily"}, {Name: "lists"}},
			encodeJSON(c), w); err != nil {
			t.Fatal(err)
		}
		if want := []string{"reset events", "reset segment_members", "reset segment_daily", "reset lists"}; !slices.Equal(w.calls, want) {
			t.Fatalf("calls = %v", w.calls)
		}
	})

	for name, edit := range map[string]func(c *klaviyoCursor){
		"another account":           func(c *klaviyoCursor) { c.Account = "OTHER" },
		"another history start":     func(c *klaviyoCursor) { c.HistoryStart = "2023-01-01" },
		"other event metrics":       func(c *klaviyoCursor) { c.EventMetrics = []string{"MSHOP", "MOPEN"} },
		"another conversion metric": func(c *klaviyoCursor) { c.Conversion = "MAPI" },
	} {
		t.Run("a cursor of "+name+" is expired", func(t *testing.T) {
			f := newKlaviyoFake(t)
			c := klaviyoCursorOf("ACCT1", s)
			c.Tables = cursorOf(time.Now().Add(-time.Hour), nil)
			edit(&c)
			w := &klaviyoChanges{}
			if _, err := f.kind().Changes(ctx, src, klaviyoFollowed, encodeJSON(c), w); !errors.Is(err, ErrCursorExpired) || len(w.calls) != 0 {
				t.Fatalf("err = %v, calls = %v", err, w.calls)
			}
		})
	}
	t.Run("reads the last days from the history start when it is later", func(t *testing.T) {
		f := newKlaviyoFake(t)
		f.seed()
		start := time.Now().UTC().AddDate(0, 0, -5).Format(time.DateOnly)
		late := klaviyoSource(`{"history_start":"` + start + `","event_metric_ids":["MSHOP"],"conversion_metric_id":"MSHOP"}`)
		ls, _ := klaviyoSettingsOf(late.Settings)
		c := klaviyoCursorOf("ACCT1", ls)
		c.Tables = map[string]time.Time{"events": time.Now().Add(-time.Hour)}
		w := &klaviyoChanges{}
		if _, err := f.kind().Changes(ctx, late, []Table{{Name: "events"}}, encodeJSON(c), w); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(w.calls, []string{"upsert events E2"}) {
			t.Fatalf("calls = %v", w.calls)
		}
		want := url.QueryEscape("greater-or-equal(datetime," + start + "T00:00:00Z)")
		if !slices.ContainsFunc(f.gets, func(g string) bool { return strings.Contains(g, want) }) {
			t.Fatalf("gets = %v", f.gets)
		}
	})
	t.Run("an unreadable cursor is expired", func(t *testing.T) {
		f := newKlaviyoFake(t)
		if _, err := f.kind().Changes(ctx, src, klaviyoFollowed, json.RawMessage(`"x"`), &klaviyoChanges{}); !errors.Is(err, ErrCursorExpired) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a rejected key fails the change read", func(t *testing.T) {
		f := newKlaviyoFake(t)
		bad := Source{Secret: "pk_" + strings.Repeat("Wrong", 4), Settings: src.Settings}
		var authErr *AuthError
		if _, err := f.kind().Changes(ctx, bad, klaviyoFollowed, cursorAt(cursorOf(time.Now(), nil)), &klaviyoChanges{}); !errors.As(err, &authErr) {
			t.Fatalf("err = %v", err)
		}
		if _, err := f.kind().Start(ctx, bad, klaviyoFollowed); !errors.As(err, &authErr) {
			t.Fatalf("start err = %v", err)
		}
	})
}
