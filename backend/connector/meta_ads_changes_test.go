package connector

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

// metaChanges is a ChangeWriter that records each change as text.
type metaChanges struct {
	noDocuments
	ops    []string
	resets []string
}

func (c *metaChanges) Upsert(table string, row map[string]any) error {
	c.ops = append(c.ops, "upsert "+table+" "+row["ad_id"].(string)+" "+row["date"].(string))
	return nil
}
func (c *metaChanges) UpsertJSON(table string, _ []byte) error {
	return errors.New("unexpected encoded upsert to " + table)
}
func (c *metaChanges) Delete(table string, _ map[string]any) error {
	return errors.New("unexpected delete from " + table)
}
func (c *metaChanges) DeleteWhere(table, _ string, _ any) error {
	return errors.New("unexpected delete from " + table)
}
func (c *metaChanges) Reset(table, _ string) { c.resets = append(c.resets, table) }

func TestMetaAdsChanges(t *testing.T) {
	ctx := context.Background()
	daily := []Table{{Name: "ad_insights_daily"}}
	setup := func(t *testing.T) (*metaFake, ChangeReader) {
		metaClock(t)
		f := newMetaFake(t)
		f.insights = []map[string]any{metaInsight("2026-10-01", "", nil), metaInsight("2026-11-14", "", nil), metaInsight("2026-12-14", "", nil)}
		return f, f.serve().(ChangeReader)
	}
	src := metaSource(`{"history_start":"2025-01-01"}`)
	cursor := func(since string, tables ...string) json.RawMessage {
		b, _ := json.Marshal(metaAdsCursor{Accounts: []string{"1", "2"}, HistoryStart: "2025-01-01", Since: since, Tables: tables})
		return b
	}

	t.Run("follows the insights tables and reads the objects in full", func(t *testing.T) {
		_, k := setup(t)
		if k.Capture(src, "ad_actions_daily") != CaptureCursor || k.Capture(src, "ad_insights_country_daily") != CaptureCursor ||
			k.Capture(src, "ads") != CaptureFull || k.Capture(src, "ad_accounts") != CaptureFull {
			t.Fatal("capture")
		}
	})
	t.Run("starts from today with the accounts read", func(t *testing.T) {
		_, k := setup(t)
		start, err := k.Start(ctx, src, []Table{{Name: "ads"}, {Name: "ad_insights_daily"}, {Name: "ad_actions_daily"}})
		want := `{"accounts":["1","2"],"history_start":"2025-01-01","since":"2026-12-14","tables":["ad_insights_daily","ad_actions_daily"]}`
		if err != nil || string(start.Cursor) != want {
			t.Fatalf("cursor %s, %v", start.Cursor, err)
		}
	})
	t.Run("reads the last 30 days again and upserts them", func(t *testing.T) {
		f, k := setup(t)
		var w metaChanges
		next, err := k.Changes(ctx, src, daily, cursor("2026-12-13", "ad_insights_daily"), &w)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(f.reports(""), []string{"1 2026-11-14..2026-12-14", "2 2026-11-14..2026-12-14"}) ||
			!slices.Equal(w.ops, []string{"upsert ad_insights_daily a1 2026-11-14", "upsert ad_insights_daily a1 2026-12-14"}) || w.resets != nil {
			t.Fatalf("reports %v, ops %v, resets %v", f.reports(""), w.ops, w.resets)
		}
		if string(next) != string(cursor("2026-12-14", "ad_insights_daily")) {
			t.Fatalf("next = %s", next)
		}
	})
	t.Run("reads from the day before an older cursor's", func(t *testing.T) {
		f, k := setup(t)
		var w metaChanges
		if _, err := k.Changes(ctx, src, daily, cursor("2026-10-02", "ad_insights_daily"), &w); err != nil {
			t.Fatal(err)
		}
		if got := f.reports(""); got[0] != "1 2026-10-01..2026-12-14" || len(w.ops) != 3 {
			t.Fatalf("reports %v, ops %v", got, w.ops)
		}
	})
	t.Run("never reads before the history start or what Meta serves", func(t *testing.T) {
		f, k := setup(t)
		var w metaChanges
		late := metaSource(`{"history_start":"2026-12-01"}`)
		c, _ := json.Marshal(metaAdsCursor{Accounts: []string{"1", "2"}, HistoryStart: "2026-12-01", Since: "2026-12-10", Tables: []string{"ad_insights_daily"}})
		if _, err := k.Changes(ctx, late, daily, c, &w); err != nil || f.reports("")[0] != "1 2026-12-01..2026-12-14" {
			t.Fatalf("reports %v, %v", f.reports(""), err)
		}
		f, k = setup(t)
		old := metaSource(`{"history_start":"2020-01-01"}`)
		c, _ = json.Marshal(metaAdsCursor{Accounts: []string{"1", "2"}, HistoryStart: "2020-01-01", Since: "2021-03-01", Tables: []string{"ad_insights_daily"}})
		if _, err := k.Changes(ctx, old, daily, c, &w); err != nil || f.reports("")[0] != "1 2023-12-01..2024-03-01" {
			t.Fatalf("reports %v, %v", f.reports(""), err)
		}
	})
	t.Run("resets a table the cursor doesn't follow", func(t *testing.T) {
		f, k := setup(t)
		var w metaChanges
		if _, err := k.Changes(ctx, src, []Table{{Name: "ad_insights_daily"}, {Name: "ad_actions_daily"}, {Name: "ads"}},
			cursor("2026-12-13", "ad_insights_daily"), &w); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(w.resets, []string{"ad_actions_daily", "ads"}) || len(f.reports("")) != 2 {
			t.Fatalf("resets %v, reports %v", w.resets, f.reports(""))
		}
	})
	t.Run("reads catalog product insights again once a UTC day, within their months", func(t *testing.T) {
		f, k := setup(t)
		f.accounts = f.accounts[:1]
		f.insights = append(f.insights, metaProduct("2026-11-20", "a1", "p1", nil), metaProduct("2026-12-14", "a1", "p2", nil))
		on := metaSource(`{"history_start":"2025-01-01","product_insights":true}`)
		both := []Table{{Name: "ad_insights_daily"}, {Name: "ad_insights_product_daily"}}
		c := func(since string) json.RawMessage {
			b, _ := json.Marshal(metaAdsCursor{Accounts: []string{"1"}, HistoryStart: "2025-01-01", Since: since,
				Tables: []string{"ad_insights_daily", "ad_insights_product_daily"}})
			return b
		}
		var w metaChanges
		if _, err := k.Changes(ctx, on, both, c("2026-12-13"), &w); err != nil {
			t.Fatal(err)
		}
		reports := f.reports("product_id")
		if len(reports) != 31 || reports[0] != "1 2026-11-14..2026-11-14" || reports[30] != "1 2026-12-14..2026-12-14" ||
			!slices.Contains(w.ops, "upsert ad_insights_product_daily a1 2026-11-20") || !slices.Contains(w.ops, "upsert ad_insights_product_daily a1 2026-12-14") {
			t.Fatalf("reports %v, ops %v", reports, w.ops)
		}
		// Long unsynced: from the day before the cursor's, but never
		// before the month before today's.
		f.mu.Lock()
		f.runs = nil
		f.mu.Unlock()
		if _, err := k.Changes(ctx, on, both, c("2026-08-01"), &metaChanges{}); err != nil {
			t.Fatal(err)
		}
		if reports := f.reports("product_id"); len(reports) != 44 || reports[0] != "1 2026-11-01..2026-11-01" || f.reports("")[0] != "1 2026-07-31..2026-10-30" {
			t.Fatalf("product reports %v, daily %v", reports, f.reports(""))
		}
		// A second change read of the day reads the daily table alone.
		f.mu.Lock()
		f.runs = nil
		f.mu.Unlock()
		w = metaChanges{}
		next, err := k.Changes(ctx, on, both, c("2026-12-14"), &w)
		if err != nil || len(f.reports("product_id")) != 0 || len(f.reports("")) != 1 || w.resets != nil {
			t.Fatalf("err %v, reports %v, resets %v", err, f.runs, w.resets)
		}
		if string(next) != string(c("2026-12-14")) {
			t.Fatalf("next = %s", next)
		}
	})
	for name, c := range map[string]json.RawMessage{
		"another account":         json.RawMessage(`{"accounts":["1"],"history_start":"2025-01-01","since":"2026-12-13","tables":["ad_insights_daily"]}`),
		"another history start":   json.RawMessage(`{"accounts":["1","2"],"history_start":"2024-01-01","since":"2026-12-13","tables":["ad_insights_daily"]}`),
		"no day":                  json.RawMessage(`{"accounts":["1","2"],"history_start":"2025-01-01","tables":["ad_insights_daily"]}`),
		"another kind's cursor":   json.RawMessage(`[1,2]`),
		"a cursor that isn't one": json.RawMessage(`not json`),
	} {
		t.Run("expires a cursor of "+name, func(t *testing.T) {
			_, k := setup(t)
			if _, err := k.Changes(ctx, src, daily, c, &metaChanges{}); !errors.Is(err, ErrCursorExpired) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}
