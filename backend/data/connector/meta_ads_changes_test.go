package connector

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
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
func (c *metaChanges) Delete(table string, key map[string]any) error {
	c.ops = append(c.ops, "delete "+table+" "+key["ad_id"].(string)+" "+key["date"].(string))
	return nil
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
		// A table the sync then reads in full is asked nothing, and its next read
		// starts where this one's does.
		if got := nextReadInFull(t, k, src, daily, cursor("2026-12-13", "ad_insights_daily")); got != string(next) || len(f.reports("")) != 2 {
			t.Fatalf("read in full: next = %s, reports %v", got, f.reports(""))
		}
	})
	// A stored row of a day Meta now returns with nothing in it goes, whether
	// it held nothing itself or conversions Meta took back.
	t.Run("deletes an ad's day with no delivery and no actions", func(t *testing.T) {
		f, k := setup(t)
		f.insights = []map[string]any{metaInsight("2026-12-10", "", metaNothing(nil)), metaInsight("2026-12-11", "", nil),
			metaInsight("2026-12-12", "", metaNothing(map[string]any{"actions": metaPurchase("1")})),
			metaInsight("2026-12-13", "country", metaNothing(map[string]any{"country": "DE"}))}
		var w metaChanges
		if _, err := k.Changes(ctx, src, []Table{{Name: "ad_insights_daily"}, {Name: "ad_insights_country_daily"}},
			cursor("2026-12-13", "ad_insights_daily", "ad_insights_country_daily"), &w); err != nil {
			t.Fatal(err)
		}
		if want := []string{"delete ad_insights_daily a1 2026-12-10", "upsert ad_insights_daily a1 2026-12-11", "upsert ad_insights_daily a1 2026-12-12",
			"upsert ad_insights_country_daily a1 2026-12-13"}; !slices.Equal(w.ops, want) {
			t.Fatalf("ops %v", w.ops)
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
	// The daily reconcile reads catalog product insights' whole window again:
	// a change read reading them too would read Meta's heaviest report twice.
	t.Run("never reads catalog product insights, but resets them while the cursor lacks them", func(t *testing.T) {
		f, k := setup(t)
		f.accounts = f.accounts[:1]
		f.insights = append(f.insights, metaProduct("2026-11-20", "a1", "p1", nil), metaProduct("2026-12-14", "a1", "p2", nil))
		on := metaSource(`{"history_start":"2025-01-01","product_insights":true}`)
		both := []Table{{Name: "ad_insights_daily"}, {Name: "ad_insights_product_daily"}}
		c := func(since string, tables ...string) json.RawMessage {
			b, _ := json.Marshal(metaAdsCursor{Accounts: []string{"1"}, HistoryStart: "2025-01-01", Since: since, Tables: tables})
			return b
		}
		for _, since := range []string{"2026-12-13", "2026-12-14", "2026-08-01"} {
			f.mu.Lock()
			f.runs = nil
			f.mu.Unlock()
			var w metaChanges
			next, err := k.Changes(ctx, on, both, c(since, "ad_insights_daily", "ad_insights_product_daily"), &w)
			if err != nil || len(f.reports("product_id")) != 0 || len(f.reports("")) == 0 || w.resets != nil ||
				slices.ContainsFunc(w.ops, func(op string) bool { return strings.Contains(op, "ad_insights_product_daily") }) {
				t.Fatalf("since %s: err %v, reports %v, resets %v, ops %v", since, err, f.runs, w.resets, w.ops)
			}
			if string(next) != string(c("2026-12-14", "ad_insights_daily", "ad_insights_product_daily")) {
				t.Fatalf("since %s: next = %s", since, next)
			}
		}
		// Chosen since the last sync: the cursor doesn't follow it, so it is read in full.
		var w metaChanges
		if _, err := k.Changes(ctx, on, both, c("2026-12-13", "ad_insights_daily"), &w); err != nil ||
			!slices.Equal(w.resets, []string{"ad_insights_product_daily"}) {
			t.Fatalf("err %v, resets %v", err, w.resets)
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
