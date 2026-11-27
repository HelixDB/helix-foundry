package score

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/findings"
)

func TestParseDateOperand(t *testing.T) {
	for in, want := range map[string]dateOperand{
		"today": todayPlus(0), "today-180d": todayPlus(-180), "today+7d": todayPlus(7), "today-0d": todayPlus(0),
		"2026-03-14": absoluteDay("2026-03-14"),
	} {
		if got, err := parseDateOperand(in); err != nil || got != want {
			t.Errorf("%q: %v, %v", in, got, err)
		}
	}
	for _, in := range []any{
		"today-", "today-3", "today+xd", "today*3d", "today+-5d", "today++5d", "today-5w", "today-1.5d", "todays", "today-d", "today−30d",
		"today-99999999999d", "2026-13-01", "2026-03", "2026", "last week", "2026-03-14T00:00:00Z", "", 12.0, true, nil,
	} {
		if got, err := parseDateOperand(in); err == nil {
			t.Errorf("%v is read as %v", in, got)
		}
	}
}

// vcDays is an engine of five deals around the day six months back from the anchor (2026-10-27): one a day before
// it, one on it, one a day after, one with no date, and one dated later than today.
func vcDays() *VCEngine {
	e := &VCEngine{today: findings.MustDay("2026-10-27"), dates: map[string]map[string]bool{"Deal": {"seen_on": false, "at": true}},
		entities: map[string]map[string]*vcEntity{"Deal": {}}}
	for id, v := range map[string][2]any{
		"before": {"2026-04-29", "2026-04-29T23:59:59Z"}, "on": {"2026-04-30", "2026-04-30T00:00:00Z"}, "after": {"2026-05-01", "2026-04-30T00:00:01Z"},
		"none": {nil, nil}, "future": {"2026-11-03", "2026-11-03T00:00:00Z"},
	} {
		e.entities["Deal"][id] = &vcEntity{typ: "Deal", id: id, props: map[string]any{"seen_on": v[0], "at": v[1]}}
	}
	return e
}

func (e *VCEngine) ids(t *testing.T, prop, op string, value any) ([]string, error) {
	t.Helper()
	cond := map[string]any{"prop": prop, "op": op}
	if value != nil {
		cond["value"] = value
	}
	read, _ := json.Marshal(map[string]any{"query": map[string]any{"start": map[string]any{"type": "Deal", "where": []any{cond}}, "steps": []any{},
		"return": map[string]any{"rows": map[string]any{"columns": []any{map[string]any{"at": 0}}, "limit": 10}}}})
	answer, err := e.Read(read, false)
	if err != nil {
		return nil, err
	}
	var got struct {
		Result struct {
			Rows []struct {
				Cells []struct{ ID string }
			}
		}
	}
	if err := json.Unmarshal(answer, &got); err != nil {
		return nil, err
	}
	var ids []string
	for _, r := range got.Result.Rows {
		ids = append(ids, r.Cells[0].ID)
	}
	sort.Strings(ids)
	return ids, nil
}

// today-180d is 2026-04-30: a date prop compares with that day, a datetime prop with its midnight UTC, as the engine does.
func TestRelativeDatesAreReadFromTheAnchorDay(t *testing.T) {
	e := vcDays()
	for _, tc := range []struct {
		op, value      string
		date, datetime []string
	}{
		{">=", "today-180d", []string{"after", "future", "on"}, []string{"after", "future", "on"}},
		{">", "today-180d", []string{"after", "future"}, []string{"after", "future"}},
		{"<=", "today-180d", []string{"before", "on"}, []string{"before", "on"}},
		{"<", "today-180d", []string{"before"}, []string{"before"}},
		{"=", "today-180d", []string{"on"}, []string{"on"}},
		{"!=", "today-180d", []string{"after", "before", "future", "none"}, []string{"after", "before", "future", "none"}},
		{">=", "today+7d", []string{"future"}, []string{"future"}},
		{"<", "today+7d", []string{"after", "before", "on"}, []string{"after", "before", "on"}},
		{"<", "today", []string{"after", "before", "on"}, []string{"after", "before", "on"}},
		{"=", "today", nil, nil},
		{">=", "today+8d", nil, nil},
	} {
		for prop, want := range map[string][]string{"seen_on": tc.date, "at": tc.datetime} {
			got, err := e.ids(t, prop, tc.op, tc.value)
			if err != nil || !slices.Equal(got, want) {
				t.Errorf("%s %s %s: %v, %v; want %v", prop, tc.op, tc.value, got, err, want)
			}
		}
	}
}

// A datetime prop holds the instant, so `<= today-180d` leaves out the rest of that day, and `=` is the midnight.
func TestRelativeDateOnADatetimeIsItsMidnight(t *testing.T) {
	e := vcDays()
	for op, want := range map[string][]string{"<=": {"before", "on"}, "=": {"on"}, ">": {"after", "future"}} {
		if got, err := e.ids(t, "at", op, "today-180d"); err != nil || !slices.Equal(got, want) {
			t.Errorf("at %s: %v, %v; want %v", op, got, err, want)
		}
	}
}

func TestAnAbsoluteDayIsKept(t *testing.T) {
	if got, err := vcDays().ids(t, "seen_on", ">=", "2026-04-30"); err != nil || !slices.Equal(got, []string{"after", "future", "on"}) {
		t.Errorf("%v, %v", got, err)
	}
}

func TestADateConditionThatIsNoDayIsRefused(t *testing.T) {
	e := vcDays()
	for _, tc := range []struct {
		prop, op string
		value    any
		msg      string
	}{
		{"seen_on", ">=", "today-6m", "after today only"}, {"at", "<", "last week", "not a day"}, {"seen_on", "=", 5.0, "not a day"},
		{"seen_on", ">=", nil, "not a day"}, {"seen_on", "contains", "2026", "tests text"}, {"at", "starts_with", "2026", "tests text"},
	} {
		got, err := e.ids(t, tc.prop, tc.op, tc.value)
		if err == nil || !strings.Contains(err.Error(), tc.msg) || !strings.Contains(err.Error(), "Deal."+tc.prop) {
			t.Errorf("%s %s %v: %v, %v", tc.prop, tc.op, tc.value, got, err)
		}
	}
	for _, op := range []string{"is_null", "not_null"} {
		if _, err := e.ids(t, "seen_on", op, nil); err != nil {
			t.Errorf("%s: %v", op, err)
		}
	}
}

func ExampleparseDateOperand() {
	for _, in := range []string{"today-180d", "today+7d", "2026-03-14", "today-6m"} {
		op, err := parseDateOperand(in)
		fmt.Printf("%v %v\n", op, err != nil)
	}
	// Output:
	// -180 false
	// 7 false
	// 2026-03-14 false
	// <nil> true
}
