package connector

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

// metaNothing is what Meta returns of an ad's day without delivery: zeros,
// with extra over them.
func metaNothing(extra map[string]any) map[string]any {
	row := map[string]any{"impressions": "0", "clicks": "0", "spend": "0", "reach": "0", "frequency": "0", "ad_name": "Hero"}
	for k, v := range extra {
		row[k] = v
	}
	return row
}

func metaPurchase(value string) []any {
	return []any{map[string]any{"action_type": "omni_purchase", "value": value}}
}

// partSink is the writer of a full read by a sync that may have tried
// before: the table's stored rows, and the rows and note an earlier attempt
// left. It keeps its own rows as written and its last note.
type partSink struct {
	stored, before, rows []string
	left, note           json.RawMessage
	most                 int // the rows it takes, any number when 0
	// fresh are the rows written outside a Replay of noted: Meta's own.
	noted *notedRows
	fresh int
}

func (s *partSink) Write(row map[string]any) error {
	b, err := json.Marshal(row)
	if err != nil {
		return err
	}
	return s.WriteJSON(b)
}

func (s *partSink) WriteJSON(row []byte) error {
	if s.most > 0 && len(s.rows) == s.most {
		return errors.New("full")
	}
	s.rows = append(s.rows, string(row))
	if s.noted == nil || !s.noted.replaying {
		s.fresh++
	}
	return nil
}

func eachText(rows []string, fn func([]byte) error) error {
	for _, row := range rows {
		if err := fn([]byte(row)); err != nil {
			return err
		}
	}
	return nil
}

func (s *partSink) EachStored(fn func([]byte) error) error { return eachText(s.stored, fn) }
func (s *partSink) Part() json.RawMessage                  { return s.left }
func (s *partSink) EachPartRow(fn func([]byte) error) error {
	return eachText(s.before, fn)
}
func (s *partSink) NotePart(note json.RawMessage) { s.note = slices.Clone(note) }

// again is the writer of the next attempt after s.
func (s *partSink) again() *partSink {
	return &partSink{stored: s.stored, before: s.rows, left: s.note}
}

func (s *partSink) sorted() []string { return slices.Sorted(slices.Values(s.rows)) }

// days are the rows as "<account> <ad> <day> <impressions>/<purchases>", sorted.
func (s *partSink) days(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, line := range s.rows {
		var r struct {
			Account     string  `json:"account_id"`
			Ad          string  `json:"ad_id"`
			Date        string  `json:"date"`
			Impressions float64 `json:"impressions"`
			Purchases   float64 `json:"purchases"`
		}
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%s %s %s %g/%g", r.Account, r.Ad, r.Date, r.Impressions, r.Purchases))
	}
	slices.Sort(out)
	return out
}

// TestMetaAdsReadGoesOn: a full read of an insights table that stopped goes
// on in the next attempt from the reports it finished, and ends with the rows
// of a read in one go, whatever changed between the two.
func TestMetaAdsReadGoesOn(t *testing.T) {
	ctx := context.Background()
	// From 2026-05-01 the reports of an account are of these spans. The
	// last two hold days Meta may still change (from 2026-11-14 on).
	const start = `{"history_start":"2026-05-01"}`
	spans := []string{"2026-05-01..2026-06-09", "2026-06-10..2026-07-19", "2026-07-20..2026-08-28", "2026-08-29..2026-10-07", "2026-10-08..2026-11-16", "2026-11-17..2026-12-14"}
	of := func(account string, spans ...string) []string {
		out := make([]string, len(spans))
		for i, s := range spans {
			out[i] = account + " " + s
		}
		return out
	}
	day := func(account, date, impressions string) map[string]any {
		return metaInsight(date, "", map[string]any{"account_id": account, "ad_id": "a" + account, "impressions": impressions})
	}
	setup := func(t *testing.T) *metaFake {
		metaClock(t)
		metaAdsChunkDays = 40
		f := newMetaFake(t)
		for _, account := range []string{"1", "2"} {
			for i, date := range []string{"2026-05-03", "2026-06-09", "2026-06-10", "2026-08-01", "2026-09-15", "2026-11-13", "2026-11-14", "2026-12-14"} {
				f.insights = append(f.insights, day(account, date, fmt.Sprint(i+1)))
			}
		}
		return f
	}
	read := func(t *testing.T, k Kind, settings, table string, w *partSink) error {
		t.Helper()
		w.noted = &notedRows{}
		_, err := k.Sync(WithStaging(ctx, w.noted), metaSource(settings), Table{Name: table}, w)
		return err
	}
	forget := func(f *metaFake) { f.mu.Lock(); f.runs = nil; f.mu.Unlock() }
	const daily = "ad_insights_daily"

	t.Run("from the last finished report", func(t *testing.T) {
		f := setup(t)
		k := f.serve()
		var whole partSink
		if err := read(t, k, start, daily, &whole); err != nil {
			t.Fatal(err)
		}
		if len(whole.rows) != 16 {
			t.Fatalf("rows = %v", whole.rows)
		}
		forget(f)
		metaStopAt(f, "2", "2026-07-20")
		var first partSink
		if err := read(t, k, start, daily, &first); err == nil {
			t.Fatal("the read did not fail")
		}
		forget(f)
		second := first.again()
		if err := read(t, k, start, daily, second); err != nil {
			t.Fatal(err)
		}
		if got, want := f.reports(""), append(of("1", spans[4:]...), of("2", spans[2:]...)...); !slices.Equal(got, want) {
			t.Fatalf("reports = %v, want %v", got, want)
		}
		if !slices.Equal(second.sorted(), whole.sorted()) {
			t.Fatalf("rows = %v, want %v", second.days(t), whole.days(t))
		}
		// The first attempt's five rows of one account and three of the other aren't read again.
		if whole.fresh != 16 || second.fresh != 8 {
			t.Fatalf("Meta gave %d rows in one go and %d in the second attempt, want 16 and 8", whole.fresh, second.fresh)
		}
	})
	t.Run("over three attempts", func(t *testing.T) {
		f := setup(t)
		k := f.serve()
		var whole partSink
		if err := read(t, k, start, daily, &whole); err != nil {
			t.Fatal(err)
		}
		w := &partSink{}
		for _, since := range []string{"2026-06-10", "2026-08-29", ""} {
			metaStopAt(f, "1", cmp.Or(since, "none"))
			forget(f)
			if err := read(t, k, start, daily, w); (err == nil) != (since == "") {
				t.Fatalf("until %q: %v", since, err)
			}
			if since != "" {
				w = w.again()
			}
		}
		if got := f.reports(""); got[0] != "1 "+spans[3] || !slices.Equal(w.sorted(), whole.sorted()) {
			t.Fatalf("reports %v, rows %v", got, w.days(t))
		}
	})
	t.Run("reads the days Meta may still change again", func(t *testing.T) {
		f := setup(t)
		k := f.serve()
		metaStopAt(f, "2", "2026-05-01")
		var first partSink
		if err := read(t, k, start, daily, &first); err == nil {
			t.Fatal("the read did not fail")
		}
		// A late conversion, a day that is gone, and new ones.
		f.insights = append(slices.DeleteFunc(f.insights, func(row map[string]any) bool {
			return row["date_start"] == "2026-11-14" || row["date_start"] == "2026-12-14"
		}), metaInsight("2026-12-14", "", map[string]any{"impressions": "9", "actions": metaPurchase("4")}))
		second := first.again()
		if err := read(t, k, start, daily, second); err != nil {
			t.Fatal(err)
		}
		var whole partSink
		if err := read(t, k, start, daily, &whole); err != nil {
			t.Fatal(err)
		}
		if got := second.days(t); !slices.Equal(second.sorted(), whole.sorted()) || !slices.Contains(got, "1 a1 2026-12-14 9/4") {
			t.Fatalf("rows = %v, want %v", got, whole.days(t))
		}
	})
	t.Run("with other ad accounts", func(t *testing.T) {
		f := setup(t)
		f.accounts = append(f.accounts, map[string]any{"account_id": "3", "id": "act_3", "name": "Shop UK"})
		f.insights = append(f.insights, day("3", "2026-05-03", "5"))
		k := f.serve()
		metaStopAt(f, "2", "2026-07-20")
		var first partSink
		if err := read(t, k, `{"history_start":"2026-05-01","ad_account_ids":["1","2"]}`, daily, &first); err == nil {
			t.Fatal("the read did not fail")
		}
		forget(f)
		second := first.again()
		if err := read(t, k, `{"history_start":"2026-05-01","ad_account_ids":["2","3"]}`, daily, second); err != nil {
			t.Fatal(err)
		}
		if got, want := f.reports(""), append(of("2", spans[2:]...), of("3", spans...)...); !slices.Equal(got, want) {
			t.Fatalf("reports = %v, want %v", got, want)
		}
		got := second.days(t)
		if len(got) != 9 || !strings.HasPrefix(got[0], "2 a2 2026-05-03") || got[8] != "3 a3 2026-05-03 5/0" {
			t.Fatalf("rows = %v", got)
		}
	})
	t.Run("in the halves of a report Meta found too large", func(t *testing.T) {
		f := setup(t)
		k := f.serve()
		f.start = func(form url.Values) (int, string) {
			if strings.Contains(form.Get("time_range"), `"since":"2026-06-10","until":"2026-07-19"`) {
				return http.StatusBadRequest, metaError(-3, 1504045, "Please reduce the amount of data you're asking for")
			}
			return 0, ""
		}
		var whole partSink
		if err := read(t, k, start, daily, &whole); err != nil {
			t.Fatal(err)
		}
		// The third report's rows come before the halves': 2026-07-20 is whole, 06-30 on isn't.
		metaStopAt(f, "1", "2026-06-30")
		var first partSink
		if err := read(t, k, start, daily, &first); err == nil {
			t.Fatal("the read did not fail")
		}
		forget(f)
		second := first.again()
		if err := read(t, k, start, daily, second); err != nil {
			t.Fatal(err)
		}
		if got := f.reports(""); got[0] != "1 2026-06-30..2026-07-19" || got[1] != "1 "+spans[3] || !slices.Equal(second.sorted(), whole.sorted()) {
			t.Fatalf("reports %v, rows %v", got, second.days(t))
		}
	})
	t.Run("without doubling a report half listed", func(t *testing.T) {
		f := setup(t)
		f.accounts, f.pageSize = f.accounts[:1], 1
		k := f.serve()
		f.refuse = func(path string, q url.Values) (int, string) {
			if path == "/9001/insights" && q.Get("after") == "1" {
				return http.StatusBadRequest, metaError(100, 0, "no")
			}
			return 0, ""
		}
		first := partSink{}
		if err := read(t, k, start, daily, &first); err == nil || len(first.rows) != 1 || first.note != nil {
			t.Fatalf("err %v, rows %v, note %s", err, first.rows, first.note)
		}
		forget(f)
		metaStopAt(f, "1", "2026-06-10")
		second := first.again()
		if err := read(t, k, start, daily, second); err == nil {
			t.Fatal("the read did not fail")
		}
		third := second.again()
		third.before = append(third.before, `{"account_id":"1","ad_id":"a1","date":"2026-06-10","impressions":3}`)
		if err := read(t, k, start, daily, third); err != nil {
			t.Fatal(err)
		}
		if got := third.days(t); len(got) != 8 || len(slices.Compact(got)) != 8 {
			t.Fatalf("rows = %v", got)
		}
	})
	t.Run("in catalog product insights", func(t *testing.T) {
		f := setup(t)
		f.accounts = f.accounts[:1]
		f.insights = []map[string]any{metaProduct("2026-10-05", "a1", "p1", nil), metaProduct("2026-10-07", "a1", "p1", nil), metaProduct("2026-12-01", "a1", "p2", nil)}
		k := f.serve()
		const settings, table = `{"history_start":"2026-10-01","product_insights":true,"product_months":3}`, "ad_insights_product_daily"
		var whole partSink
		if err := read(t, k, settings, table, &whole); err != nil {
			t.Fatal(err)
		}
		metaStopAt(f, "1", "2026-10-07")
		var first partSink
		if err := read(t, k, settings, table, &first); err == nil {
			t.Fatal("the read did not fail")
		}
		forget(f)
		second := first.again()
		if err := read(t, k, settings, table, second); err != nil {
			t.Fatal(err)
		}
		if got := f.reports("product_id"); got[0] != "1 2026-10-07..2026-10-07" || len(whole.rows) != 3 || !slices.Equal(second.sorted(), whole.sorted()) {
			t.Fatalf("reports %v, rows %v", got[:2], second.rows)
		}
	})
	// Anything an earlier attempt left that doesn't fit this one is dropped.
	for name, c := range map[string]struct {
		settings, table string
		spoil           func(*partSink)
	}{
		"another history start":     {settings: `{"history_start":"2026-06-01"}`},
		"another report":            {table: "ad_actions_daily"},
		"rows that are missing":     {spoil: func(s *partSink) { s.before = s.before[1:] }},
		"rows that can't be read":   {spoil: func(s *partSink) { s.before[1] = `{"account_id":` }},
		"a note that can't be read": {spoil: func(s *partSink) { s.left = json.RawMessage(`[1]`) }},
		"another version's question": {spoil: func(s *partSink) {
			s.left = json.RawMessage(strings.Replace(string(s.left), `"read":"`, `"read":"x`, 1))
		}},
	} {
		t.Run("from the start after "+name, func(t *testing.T) {
			f := setup(t)
			k := f.serve()
			settings, table := cmp.Or(c.settings, start), cmp.Or(c.table, daily)
			var whole partSink
			if err := read(t, k, settings, table, &whole); err != nil {
				t.Fatal(err)
			}
			all := f.reports("")
			metaStopAt(f, "2", "2026-07-20")
			var first partSink
			if err := read(t, k, start, daily, &first); err == nil || first.note == nil {
				t.Fatalf("err %v, note %s", err, first.note)
			}
			second := first.again()
			if c.spoil != nil {
				c.spoil(second)
			}
			forget(f)
			if err := read(t, k, settings, table, second); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(f.reports(""), all) || !slices.Equal(second.sorted(), whole.sorted()) {
				t.Fatalf("reports %v, rows %v", f.reports(""), second.days(t))
			}
		})
	}
	t.Run("fails on a writer that is full", func(t *testing.T) {
		f := setup(t)
		k := f.serve()
		metaStopAt(f, "2", "2026-07-20")
		var first partSink
		if err := read(t, k, start, daily, &first); err == nil {
			t.Fatal("the read did not fail")
		}
		second := first.again()
		second.most = 2
		if err := read(t, k, start, daily, second); err == nil || err.Error() != "full" {
			t.Fatalf("err = %v", err)
		}
	})
}

// metaStopAt fails the listing of the report of account that starts at
// since, once.
func metaStopAt(f *metaFake, account, since string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	done := false
	f.refuse = func(path string, _ url.Values) (int, string) {
		var n int
		if _, err := fmt.Sscanf(path, "/%d/insights", &n); err != nil || done || n <= 9000 || n > 9000+len(f.runs) {
			return 0, ""
		}
		if run := f.runs[n-9001]; run.account == account && strings.Contains(run.form.Get("time_range"), `"since":"`+since) {
			done = true
			return http.StatusBadRequest, metaError(100, 0, "no")
		}
		return 0, ""
	}
}

// TestMetaAdsOutOfTime: a read whose sync runs out of time says which table
// and days it was reading; one that is stopped says nothing of its own.
func TestMetaAdsOutOfTime(t *testing.T) {
	const want = "the sync ran out of time reading ad_insights_daily of ad account act_1, 2026-12-01 to 2026-12-14; Helix will retry"
	run := func(t *testing.T, ctx context.Context) error {
		t.Helper()
		f := newMetaFake(t)
		f.status = func(*metaRun) (string, int, int) { return "Job Running", 0, 0 }
		_, err := f.serve().Sync(ctx, metaSource(`{"history_start":"2026-12-01"}`), Table{Name: "ad_insights_daily"}, &rowSink{})
		return err
	}
	t.Run("between polls", func(t *testing.T) {
		metaClock(t)
		metaAdsPoll = 20 * time.Millisecond
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := run(t, ctx); metaRefusal(err) != want || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v", err)
		}
	})
	// The pace refuses a wait that would pass the deadline before it passes.
	t.Run("while it paces itself", func(t *testing.T) {
		metaClock(t)
		metaAdsPace = 4
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := run(t, ctx); metaRefusal(err) != want || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("not when it is stopped", func(t *testing.T) {
		metaClock(t)
		metaAdsPoll = 20 * time.Millisecond
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(300*time.Millisecond, cancel)
		if err := run(t, ctx); !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "ran out of time") {
			t.Fatalf("err = %v", err)
		}
	})
}

// TestMetaAdsDaysWithoutDelivery: ad_insights_daily holds no ad's day
// without delivery and actions, and keeps a stored one with conversions
// alone that Meta leaves out of its report.
func TestMetaAdsDaysWithoutDelivery(t *testing.T) {
	ctx := context.Background()
	read := func(t *testing.T, f *metaFake, settings, table string, stored ...string) *partSink {
		t.Helper()
		w := &partSink{stored: stored, noted: &notedRows{}}
		if _, err := f.serve().Sync(WithStaging(ctx, w.noted), metaSource(settings), Table{Name: table}, w); err != nil {
			t.Fatal(err)
		}
		return w
	}
	setup := func(t *testing.T, insights ...map[string]any) *metaFake {
		metaClock(t)
		f := newMetaFake(t)
		f.accounts, f.insights = f.accounts[:1], insights
		return f
	}
	const settings = `{"history_start":"2026-11-01"}`
	t.Run("stores a day with any delivery, action or value", func(t *testing.T) {
		f := setup(t,
			metaInsight("2026-12-01", "", metaNothing(nil)),
			metaInsight("2026-12-02", "", map[string]any{"impressions": nil, "ad_name": "Hero", "quality_ranking": "UNKNOWN"}),
			metaInsight("2026-12-03", "", metaNothing(map[string]any{"actions": metaPurchase("0"), "spend": "0.00"})),
			metaInsight("2026-12-04", "", metaNothing(map[string]any{"impressions": "1"})),
			metaInsight("2026-12-05", "", metaNothing(map[string]any{"spend": "0.01"})),
			metaInsight("2026-12-06", "", metaNothing(map[string]any{"reach": "1"})),
			metaInsight("2026-12-07", "", metaNothing(map[string]any{"actions": metaPurchase("1")})),
			metaInsight("2026-12-08", "", metaNothing(map[string]any{"action_values": metaPurchase("12.5")})),
			// An action the table has no column for, and one of a window alone.
			metaInsight("2026-12-09", "", metaNothing(map[string]any{"actions": []any{map[string]any{"action_type": "lead", "value": "1"}}})),
			metaInsight("2026-12-10", "", metaNothing(map[string]any{"actions": []any{map[string]any{"action_type": "omni_purchase", "value": "0", "28d_click": "1"}}})))
		var dates []string
		for _, d := range read(t, f, settings, "ad_insights_daily").days(t) {
			dates = append(dates, strings.Fields(d)[2])
		}
		if want := []string{"2026-12-04", "2026-12-05", "2026-12-06", "2026-12-07", "2026-12-08", "2026-12-09", "2026-12-10"}; !slices.Equal(dates, want) {
			t.Fatalf("days = %v", dates)
		}
	})
	t.Run("leaves the breakdown tables as Meta returns them", func(t *testing.T) {
		f := setup(t, metaInsight("2026-12-01", "country", metaNothing(map[string]any{"country": "DE"})))
		if w := read(t, f, settings, "ad_insights_country_daily"); len(w.rows) != 1 {
			t.Fatalf("rows = %v", w.rows)
		}
	})
	row := func(account, ad, date, rest string) string {
		return fmt.Sprintf(`{"account_id":%q,"account_month":%q,"date":%q,"ad_id":%q,%s}`, account, account+":"+date[:7], date, ad, rest)
	}
	const bought = `"impressions":0,"spend":0,"clicks":null,"purchases":2`
	kept := row("1", "a9", "2026-12-05", bought)
	t.Run("keeps a stored day of conversions alone that Meta leaves out", func(t *testing.T) {
		f := setup(t, metaInsight("2026-12-04", "", nil), metaInsight("2026-12-06", "", metaNothing(nil)),
			metaInsight("2026-12-07", "", metaNothing(map[string]any{"actions": metaPurchase("5")})))
		w := read(t, f, settings, "ad_insights_daily", kept,
			row("1", "a1", "2026-12-06", bought),                                    // Meta says nothing is left of it
			row("1", "a1", "2026-12-07", bought),                                    // Meta says otherwise
			row("1", "a9", "2026-12-08", `"impressions":4,"purchases":1`),           // it had delivery
			row("1", "a9", "2026-12-09", `"impressions":0,"spend":0`),               // it held nothing
			row("2", "z9", "2026-12-05", bought),                                    // an account no longer read
			row("1", "a9", "2026-10-31", bought),                                    // a day before the history start
			row("1", "a9", "2026-12-10", `"spend":0.5,"purchases":1`),               // it had spend
			row("1", "a9", "2026-12-11", `"reach":3,"impressions":0,"purchases":1`)) // it had reach
		if got, want := w.days(t), []string{"1 a1 2026-12-04 1/0", "1 a1 2026-12-07 0/5", "1 a9 2026-12-05 0/2"}; !slices.Equal(got, want) {
			t.Fatalf("rows = %v, want %v", got, want)
		}
		if !slices.Contains(w.rows, kept) {
			t.Fatalf("the kept row changed: %v", w.rows)
		}
		if w.fresh != 2 {
			t.Fatalf("%d rows count as Meta's, want 2", w.fresh)
		}
	})
	t.Run("keeps it once over two attempts", func(t *testing.T) {
		f := setup(t, metaInsight("2026-05-03", "", nil), metaInsight("2026-12-04", "", nil))
		metaAdsChunkDays = 40
		k := f.serve()
		metaStopAt(f, "1", "2026-08-29")
		stored := []string{row("1", "a9", "2026-05-05", bought), row("1", "a9", "2026-08-05", bought), kept}
		first := &partSink{stored: stored}
		src := metaSource(`{"history_start":"2026-05-01"}`)
		if _, err := k.Sync(ctx, src, Table{Name: "ad_insights_daily"}, first); err == nil || len(first.rows) != 3 {
			t.Fatalf("err %v, rows %v", err, first.rows)
		}
		f.mu.Lock()
		f.runs = nil
		f.mu.Unlock()
		second := first.again()
		if _, err := k.Sync(ctx, src, Table{Name: "ad_insights_daily"}, second); err != nil {
			t.Fatal(err)
		}
		if got := f.reports(""); !strings.HasPrefix(got[0], "1 2026-08-29") {
			t.Fatalf("reports = %v", got)
		}
		if got, want := second.days(t), []string{"1 a1 2026-05-03 1/0", "1 a1 2026-12-04 1/0", "1 a9 2026-05-05 0/2", "1 a9 2026-08-05 0/2", "1 a9 2026-12-05 0/2"}; !slices.Equal(got, want) {
			t.Fatalf("rows = %v, want %v", got, want)
		}
	})
}
