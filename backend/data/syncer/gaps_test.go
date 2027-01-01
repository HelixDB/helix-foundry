package syncer

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/data/connector"
)

func TestGapLines(t *testing.T) {
	gap := func(reason, start, end string) connector.ReadGap {
		return connector.ReadGap{Reason: reason, Start: date(start), End: date(end)}
	}
	var many []connector.ReadGap
	for at := date("2020-01-01"); at.Before(date("2026-01-01")); at = at.AddDate(0, 0, 14) {
		many = append(many, connector.ReadGap{Reason: "no report", Start: at, End: at.AddDate(0, 0, 7)})
	}
	for name, tc := range map[string]struct {
		gaps map[string][]connector.ReadGap
		want []string
	}{
		"none":            {map[string][]connector.ReadGap{"a": nil}, nil},
		"asked for as is": {map[string][]connector.ReadGap{"a": {{Reason: "no report"}, {Reason: "no report"}}}, []string{"a: no report"}},
		"one reason of several tables": {map[string][]connector.ReadGap{"a": {{Reason: "lost"}}, "b": {{Reason: "lost"}, {Reason: "closed"}}, "c": {gap("lost", "2026-11-01", "2026-11-02")}},
			[]string{"a, b: lost", "b: closed", "c: lost (2026-11-01)"}},
		"one reason of more tables than it names": {map[string][]connector.ReadGap{"a": {{Reason: "lost"}}, "b": {{Reason: "lost"}}, "c": {{Reason: "lost"}}, "d": {{Reason: "lost"}}, "e": {{Reason: "lost"}}},
			[]string{"a, b, c and 2 more: lost"}},
		"periods that meet": {map[string][]connector.ReadGap{"b": {gap("cancelled", "2026-11-01", "2026-12-01"), gap("cancelled", "2026-10-01", "2026-11-01"), gap("cancelled", "2026-08-01", "2026-08-02")}},
			[]string{"b: cancelled (2026-08-01, 2026-10-01 to 2026-11-30)"}},
		"a line for each reason": {map[string][]connector.ReadGap{"b": {gap("failed", "2026-11-01", "2026-12-01"), gap("cancelled", "2026-10-01", "2026-11-01")}, "a": {gap("failed", "2026-10-01", "2026-11-01")}},
			[]string{"a: failed (2026-10-01 to 2026-10-31)", "b: cancelled (2026-10-01 to 2026-10-31)", "b: failed (2026-11-01 to 2026-11-30)"}},
		"more than it names": {map[string][]connector.ReadGap{"a": many},
			[]string{"a: no report (152 earlier, 2025-10-29 to 2025-11-04, 2025-11-12 to 2025-11-18, 2025-11-26 to 2025-12-02, 2025-12-10 to 2025-12-16, 2025-12-24 to 2025-12-30)"}},
	} {
		if got := gapLines(tc.gaps); !slices.Equal(got, tc.want) {
			t.Errorf("%s:\n%s\nwant\n%s", name, strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
		}
	}
}

// A change read with a period it got nothing about merges the rest, and the
// sync says which. A full read of the table after it speaks for the table.
func TestSyncerChangeGaps(t *testing.T) {
	december := connector.ReadGap{Reason: "no report", Start: date("2026-12-01"), End: date("2026-12-02")}
	kind := twoTablesKind()
	f := newChangeFixture(t, kind, "pro")
	if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
		t.Fatal(err)
	}
	for i, step := range []struct {
		reset bool
		fails error
		gaps  []string
		rows  []string
	}{
		{gaps: []string{"orders: no report (2026-12-01)"}, rows: []string{`{"id":1}`, `{"id":9}`}},
		{reset: true, rows: []string{`{"id":1}`}},
		{fails: errors.New("later changes failed"), rows: []string{`{"id":1}`}},
	} {
		kind.changes = []func(connector.ChangeWriter) error{func(w connector.ChangeWriter) error {
			w.(connector.ChangeGapWriter).ChangeGap("orders", december)
			if step.reset {
				w.Reset("orders", "test")
				return nil
			}
			if err := w.Upsert("orders", map[string]any{"id": 9}); err != nil {
				return err
			}
			return step.fails
		}}
		got, err := f.syncer.Run(context.Background(), newSync("next-"+string(rune('a'+i))))
		if (err != nil) != (step.fails != nil) || !slices.Equal(got.Gaps, step.gaps) {
			t.Fatalf("step %d: gaps = %v, err = %v", i, got.Gaps, err)
		}
		if rows := f.snapshotRows(t, "orders"); !slices.Equal(rows, step.rows) {
			t.Fatalf("step %d: rows = %v", i, rows)
		}
	}
}
