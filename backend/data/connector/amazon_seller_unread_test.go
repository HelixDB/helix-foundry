package connector

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// unreadSink is the writer of a full read that takes the periods Amazon gave
// no report for, and keeps what a failed read leaves for the next attempt.
type unreadSink struct {
	*rowSink
	unread     func(map[string]json.RawMessage) bool
	gaps       []ReadGap
	left, note json.RawMessage
}

func newUnreadSink() *unreadSink { return &unreadSink{rowSink: &rowSink{}} }

func (s *unreadSink) KeepUnread(unread func(map[string]json.RawMessage) bool) error {
	s.unread = unread
	return nil
}
func (s *unreadSink) Unread(gap ReadGap)                       { s.gaps = append(s.gaps, gap) }
func (s *unreadSink) Part() json.RawMessage                    { return s.left }
func (s *unreadSink) EachPartRow(func(row []byte) error) error { return nil }
func (s *unreadSink) NotePart(note json.RawMessage)            { s.note = slices.Clone(note) }

// keeps says the stored rows holding each value of column that s keeps.
func (s *unreadSink) keeps(column string, values ...string) []string {
	return slices.DeleteFunc(values, func(v string) bool { return !s.unread(map[string]json.RawMessage{column: encodeJSON(v)}) })
}

// unreadChanges is a change read's writer that takes such periods too.
type unreadChanges struct {
	*changeDays
	gaps map[string][]ReadGap
	full bool
}

func newUnreadChanges() *unreadChanges {
	return &unreadChanges{changeDays: &changeDays{amazonChanges: newAmazonChanges(), covered: map[string]string{}}, gaps: map[string][]ReadGap{}}
}

func (c *unreadChanges) ChangeGap(table string, gap ReadGap) {
	c.gaps[table] = append(c.gaps[table], gap)
}
func (c *unreadChanges) ReadsInFull(string) bool { return c.full }

// amazonFees is a seller with a storage fee in every month.
func amazonFees(t *testing.T) (*amazonFake, *amazonSellerKind, Source) {
	t.Helper()
	f := newAmazonFake(t)
	f.streams = map[string]string{amazonStorageFees: "asin\tfnsku\tfulfillment_center\nB0001\tX001\tLEJ1\n"}
	k := f.kind()
	return f, k, amazonTestSource(k, t, `,"extra_tables":["storage_fees","fba_inventory_ledger"]`)
}

// A month Amazon gives no report for leaves the others to be published. Its
// stored rows stay, the sync is told, and no day of it reads as covered.
func TestAmazonUnreadMonth(t *testing.T) {
	amazonNoPace(t)
	now := time.Now().UTC()
	month := amazonMonthOf(now)
	day := func(t time.Time) string { return t.Format(time.DateOnly) }
	months := []string{day(month.AddDate(0, -2, 0)), day(month.AddDate(0, -1, 0)), day(month)}
	fees := Table{Name: "storage_fees"}
	for _, tc := range []struct {
		name            string
		lost            map[string][]string
		requests        int
		read, unread    []string
		reason, covered string
	}{
		{"all given", nil, 3, months, nil, "", months[0] + ".." + day(now) + " after every day"},
		{"one cancelled", map[string][]string{months[1]: {"CANCELLED"}}, 3, []string{months[0], months[2]}, months[1:2], amazonCancelled, months[2] + ".." + day(now)},
		{"one failed twice", map[string][]string{months[1]: {"FATAL"}}, 4, []string{months[0], months[2]}, months[1:2], amazonNoReport, months[2] + ".." + day(now)},
		{"one failed once", map[string][]string{months[1]: {"FATAL", "DONE"}}, 4, months, nil, "", months[0] + ".." + day(now) + " after every day"},
		{"one failed, then cancelled", map[string][]string{months[1]: {"FATAL", "CANCELLED"}}, 4, []string{months[0], months[2]}, months[1:2], amazonCancelled,
			months[2] + ".." + day(now)},
		{"the newest cancelled", map[string][]string{months[2]: {"CANCELLED"}}, 3, months[:2], months[2:], amazonCancelled,
			months[0] + ".." + day(month.AddDate(0, 0, -1)) + " after every day"},
		// Amazon cancels a report that would hold nothing, so a table of
		// nothing else is read, and empty.
		{"every one cancelled", map[string][]string{months[0]: {"CANCELLED"}, months[1]: {"CANCELLED"}, months[2]: {"CANCELLED"}}, 3, nil, months, amazonCancelled,
			months[0] + ".." + day(month.AddDate(0, -2, -1)) + " after every day"}, // no day
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, k, src := amazonFees(t)
			f.lost = tc.lost
			sink := newUnreadSink()
			if _, err := k.Sync(t.Context(), src, fees, sink); err != nil {
				t.Fatal(err)
			}
			if read := amazonColumnOf(sink.rows, "month"); !slices.Equal(read, tc.read) || len(f.reports) != tc.requests || sink.covered != tc.covered {
				t.Fatalf("read %v by %d reports, covers %q; want %v by %d, %q", read, len(f.reports), sink.covered, tc.read, tc.requests, tc.covered)
			}
			if kept := sink.keeps("month", slices.Clone(months)...); !slices.Equal(kept, tc.unread) {
				t.Fatalf("keeps the stored rows of %v, want %v", kept, tc.unread)
			}
			var gaps []string
			for _, gap := range sink.gaps {
				gaps = append(gaps, day(gap.Start))
				if gap.Reason != tc.reason || !gap.End.After(gap.Start) {
					t.Fatalf("gap %+v, want %q", gap, tc.reason)
				}
			}
			if !slices.Equal(gaps, tc.unread) {
				t.Fatalf("gaps %v, want %v", gaps, tc.unread)
			}
		})
	}
	t.Run("one Amazon takes too long over isn't asked for again", func(t *testing.T) {
		wait := amazonReportWait
		amazonReportWait = 20 * time.Millisecond
		t.Cleanup(func() { amazonReportWait = wait })
		f, k, src := amazonFees(t)
		f.lost = map[string][]string{months[1]: {"IN_PROGRESS"}}
		sink := newUnreadSink()
		if _, err := k.Sync(t.Context(), src, fees, sink); err != nil || len(f.reports) != 3 || len(sink.gaps) != 1 || sink.gaps[0].Reason != amazonNoReport {
			t.Fatalf("%d reports, gaps %+v, %v", len(f.reports), sink.gaps, err)
		}
	})
	t.Run("a table Amazon gives nothing for fails while one of its reports failed", func(t *testing.T) {
		f, k, src := amazonFees(t)
		f.lost = map[string][]string{months[0]: {"CANCELLED"}, months[1]: {"FATAL"}, months[2]: {"CANCELLED"}}
		_, err := k.Sync(t.Context(), src, fees, newUnreadSink())
		if refusal := (*RefusedError)(nil); !errors.As(err, &refusal) || !strings.Contains(refusal.Message, "could not build the report") {
			t.Fatalf("err = %v", err)
		}
	})
	// A month Amazon always cancels, as a seller with nothing to report has,
	// costs each change read the same two reports for ever.
	t.Run("change reads ask for the last two months each time", func(t *testing.T) {
		f, k, src := amazonFees(t)
		f.lost = map[string][]string{months[1]: {"CANCELLED"}}
		cursor := amazonCursorOf(t, src, map[string]amazonTableCursor{"storage_fees": {At: now.Add(-25 * time.Hour), Read: now.Add(-25 * time.Hour)}})
		for range 3 {
			f.reports = map[string]*amazonFakeReport{}
			w := newUnreadChanges()
			raw, err := k.Changes(t.Context(), src, amazonTablesNamed("storage_fees"), encodeJSON(cursor), w)
			if err != nil {
				t.Fatal(err)
			}
			asked := len(amazonMonths(now.AddDate(0, 0, -31), now)) // three of them on March 1
			if gaps := w.gaps["storage_fees"]; len(f.reports) != asked || len(gaps) != 1 || day(gaps[0].Start) != months[1] ||
				w.covered["storage_fees"] != months[2]+".."+day(now) || len(w.deletes)+len(w.resets) != 0 ||
				!slices.Contains(amazonColumnOf(w.rows["storage_fees"], "month"), months[2]) {
				t.Fatalf("%d reports, gaps %+v, covers %v, changes %+v", len(f.reports), gaps, w.covered, w.amazonChanges)
			}
			if err := json.Unmarshal(raw, &cursor); err != nil {
				t.Fatal(err)
			}
			at := cursor.Tables["storage_fees"]
			if !at.Read.After(now.Add(-time.Minute)) {
				t.Fatalf("cursor %+v; the next read is a day away", at)
			}
			at.Read = at.Read.Add(-25 * time.Hour)
			cursor.Tables["storage_fees"] = at
		}
	})
}

// The days left covered are the newest run of whole days with a report.
func TestAmazonCovered(t *testing.T) {
	at := func(text string) time.Time { v, _ := time.Parse("2006-01-02 15", text); return v }
	spec := func(from, to string) amazonReportSpec { return amazonReportSpec{Start: at(from), End: at(to)} }
	first, last := at("2026-09-01 00"), at("2026-12-10 12")
	for name, tc := range map[string]struct {
		unread []amazonReportSpec
		want   string
	}{
		"none unread":            {nil, "2026-09-01..2026-12-10"},
		"the first":              {[]amazonReportSpec{spec("2026-09-01 00", "2026-10-01 00")}, "2026-10-01..2026-12-10"},
		"two apart":              {[]amazonReportSpec{spec("2026-09-01 00", "2026-10-01 00"), spec("2026-11-01 00", "2026-12-01 00")}, "2026-12-01..2026-12-10"},
		"the last":               {[]amazonReportSpec{spec("2026-12-01 00", "2026-12-10 12")}, "2026-09-01..2026-11-30"},
		"the last and one more":  {[]amazonReportSpec{spec("2026-10-01 00", "2026-11-01 00"), spec("2026-12-01 00", "2026-12-10 12")}, "2026-11-01..2026-11-30"},
		"the last, from an hour": {[]amazonReportSpec{spec("2026-12-01 09", "2026-12-10 12")}, "2026-09-01..2026-11-30"},
	} {
		from, through := (&amazonRead{unread: tc.unread}).covered(first, last)
		if got := from.Format(time.DateOnly) + ".." + through.Format(time.DateOnly); got != tc.want {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
	}
}

// An unread report of order changes leaves their cursor where it was, and
// the other tables go on.
func TestAmazonUnreadOrderChanges(t *testing.T) {
	amazonNoPace(t)
	was := time.Now().UTC().Add(-time.Hour)
	old := amazonTableCursor{At: was, Read: was}
	for _, full := range []bool{false, true} {
		f := newAmazonFake(t)
		k := f.kind()
		src := amazonTestSource(k, t, "")
		f.status[amazonOrdersByUpdate] = "CANCELLED"
		w := newUnreadChanges()
		w.full = full
		raw, err := k.Changes(t.Context(), src, amazonTablesNamed("order_items", "transactions"),
			encodeJSON(amazonCursorOf(t, src, map[string]amazonTableCursor{"order_items": old, "transactions": old})), w)
		var next amazonCursor
		if err != nil || json.Unmarshal(raw, &next) != nil {
			t.Fatal(err)
		}
		// Read in full anyway, the table needs no report of its changes.
		if asked := len(f.reports); asked != map[bool]int{false: 1, true: 0}[full] {
			t.Fatalf("full %t: %d reports", full, asked)
		}
		if !next.Tables["order_items"].At.Equal(was) || !next.Tables["transactions"].At.After(was) || w.covered["order_items"] != "" ||
			len(w.gaps) != 0 || len(w.rows["order_items"])+len(w.deletes) != 0 || len(w.rows["transactions"]) == 0 {
			t.Fatalf("full %t: cursor %+v, gaps %v, changes %+v", full, next.Tables, w.gaps, w.amazonChanges)
		}
	}
}

// What one marketplace or one window has no report for keeps its own rows.
func TestAmazonUnreadRows(t *testing.T) {
	amazonNoPace(t)
	for _, table := range []string{"listings", "catalog_items"} {
		f := newAmazonFake(t)
		k, sink := f.kind(), newUnreadSink()
		f.lost = map[string][]string{"0001-01-01": {"DONE", "CANCELLED"}} // the first marketplace's, then the second's
		_, err := k.Sync(t.Context(), amazonTestSource(k, t, ""), Table{Name: table}, sink)
		if err != nil || len(sink.rows) == 0 || len(sink.gaps) != 1 || !sink.gaps[0].Start.IsZero() {
			t.Fatalf("%s: %d rows, gaps %+v, %v", table, len(sink.rows), sink.gaps, err)
		}
		if kept := sink.keeps("marketplace_id", amazonUK, amazonDE); len(kept) != 1 || slices.Contains(amazonColumnOf(sink.rows, "marketplace_id"), kept[0]) {
			t.Fatalf("%s: read %v, keeps %v", table, amazonColumnOf(sink.rows, "marketplace_id"), kept)
		}
	}
	f := newAmazonFake(t)
	start := time.Now().UTC().AddDate(0, 0, -75).Truncate(24 * time.Hour)
	lost := start.AddDate(0, 0, 30)
	f.lost = map[string][]string{lost.Format(time.DateOnly): {"CANCELLED"}}
	k, sink := f.kind(), newUnreadSink()
	src := amazonTestSource(k, t, `,"history_start":"`+start.Format(time.DateOnly)+`"`)
	if _, err := k.Sync(t.Context(), src, Table{Name: "order_items"}, sink); err != nil {
		t.Fatal(err)
	}
	at := func(days int) string { return lost.AddDate(0, 0, days).Format(time.RFC3339) }
	if kept := sink.keeps("purchase_date", at(-1), at(0), at(29), at(30)); !slices.Equal(kept, []string{at(0), at(29)}) {
		t.Fatalf("keeps orders of %v", kept)
	}
	if want := lost.AddDate(0, 0, 30).Format(time.DateOnly) + ".." + time.Now().UTC().Format(time.DateOnly); sink.covered != want {
		t.Fatalf("covers %q, want %q", sink.covered, want)
	}
}

// A ledger month without a report excuses its own missing days, not one a
// month next to it leaves out.
func TestAmazonUnreadLedgerMonth(t *testing.T) {
	amazonNoPace(t)
	month := amazonMonthOf(time.Now())
	lost, after := month.AddDate(0, -2, 0), month.AddDate(0, -1, 0)
	for _, skips := range []bool{false, true} {
		f := newAmazonFake(t)
		f.lost = map[string][]string{lost.Format(time.DateOnly): {"CANCELLED"}}
		days := []time.Time{lost.AddDate(0, 0, -1), after, after.AddDate(0, 0, 1)}
		if skips {
			days = slices.Delete(days, 1, 2)
		}
		for _, day := range days {
			f.ledger = append(f.ledger, amazonLedgerRow{day.Format("01/02/2006"), "DE", "SKU-1", 1})
		}
		k, sink := f.kind(), newUnreadSink()
		_, err := k.Sync(t.Context(), amazonTestSource(k, t, `,"report_months":4,"extra_tables":["fba_inventory_ledger"]`), Table{Name: "fba_inventory_ledger"}, sink)
		if skips {
			if err == nil || !strings.Contains(err.Error(), "skips "+after.Format(time.DateOnly)) {
				t.Fatalf("err = %v", err)
			}
			continue
		}
		mid := lost.AddDate(0, 0, 10).Format(time.DateOnly)
		if err != nil || len(sink.gaps) != 1 || len(sink.rows) != len(days) || len(sink.keeps("date", mid)) != 1 {
			t.Fatalf("%d rows, gaps %+v, %v", len(sink.rows), sink.gaps, err)
		}
	}
}

// Amazon takes about one report request a minute, so a retry of a sync goes
// on with the reports the attempt before it was given.
func TestAmazonRetryReusesReports(t *testing.T) {
	amazonNoPace(t)
	month := amazonMonthOf(time.Now())
	first, blocked := month.AddDate(0, -2, 0), month.AddDate(0, -1, 0)
	fees := Table{Name: "storage_fees"}
	asked := func(f *amazonFake, start time.Time) (n int) {
		for _, rep := range f.reports {
			if rep.start.Equal(start) {
				n++
			}
		}
		return n
	}
	f, k, src := amazonFees(t)
	f.throttled = blocked.Format(time.DateOnly)
	sink := newUnreadSink()
	_, err := k.Sync(t.Context(), src, fees, sink)
	if limit := (*RateLimitError)(nil); !errors.As(err, &limit) || len(sink.note) == 0 || asked(f, first) != 1 {
		t.Fatalf("err = %v, note %s", err, sink.note)
	}
	f.throttled = ""
	again := newUnreadSink()
	again.left = sink.note
	if _, err := k.Sync(t.Context(), src, fees, again); err != nil || len(again.rows) != 3 || asked(f, first) != 1 || asked(f, blocked) != 1 {
		t.Fatalf("%d rows, %d and %d reports, %v", len(again.rows), asked(f, first), asked(f, blocked), err)
	}
	// Its note holds every report, for the attempt after it.
	var ids map[string]amazonAccepted
	if json.Unmarshal(again.note, &ids) != nil || len(ids) != 3 {
		t.Fatalf("note %s", again.note)
	}
	if _, err := k.Sync(t.Context(), src, fees, newUnreadSink()); err != nil || asked(f, first) != 2 {
		t.Fatalf("a new sync asks for its own: %d reports, %v", asked(f, first), err)
	}
	// One whose rows were refused may be what is wrong: a retry asks again.
	f.streams[amazonStorageFees] = "asin\tfnsku\tfulfillment_center\nB0001\t\tLEJ1\n"
	bad := newUnreadSink()
	if _, err := k.Sync(t.Context(), src, fees, bad); err == nil {
		t.Fatal("read a row without its key")
	}
	if ids = nil; json.Unmarshal(bad.note, &ids) != nil || len(ids) != 2 || strings.Contains(fmt.Sprint(ids), first.Format(time.DateOnly)+"T") {
		t.Fatalf("note %s", bad.note)
	}
}

// The cursor of a retry's full read may start at the retry, so an older
// report of orders isn't read: what changed since would be missed.
func TestAmazonRetryReusesNewOrderReports(t *testing.T) {
	amazonNoPace(t)
	start := time.Now().UTC().AddDate(0, 0, -75).Truncate(24 * time.Hour)
	for name, tc := range map[string]struct {
		age   time.Duration
		asked int // both attempts' reports, of three windows whose last ends now
	}{"just now": {0, 2 + 1}, "an hour ago": {time.Hour, 2 + 3}} {
		f := newAmazonFake(t)
		f.throttled = start.AddDate(0, 0, 60).Format(time.DateOnly)
		k, sink := f.kind(), newUnreadSink()
		src := amazonTestSource(k, t, `,"history_start":"`+start.Format(time.DateOnly)+`"`)
		if _, err := k.Sync(t.Context(), src, Table{Name: "order_items"}, sink); err == nil || len(f.reports) != 2 {
			t.Fatalf("%s: %d reports, %v", name, len(f.reports), err)
		}
		var accepted map[string]amazonAccepted
		if err := json.Unmarshal(sink.note, &accepted); err != nil {
			t.Fatal(err)
		}
		for key, a := range accepted {
			a.At = a.At.Add(-tc.age)
			accepted[key] = a
		}
		f.throttled = ""
		again := newUnreadSink()
		again.left = encodeJSON(accepted)
		if _, err := k.Sync(t.Context(), src, Table{Name: "order_items"}, again); err != nil || len(f.reports) != tc.asked {
			t.Fatalf("%s: %d reports, want %d, %v", name, len(f.reports), tc.asked, err)
		}
	}
}

// A retry minutes later asks for the same order reports but the two at the
// age Amazon archives orders and the newest, and leaves out no time.
func TestAmazonOrderSpecsStay(t *testing.T) {
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	start := time.Date(2024, 10, 1, 0, 0, 0, 0, time.UTC)
	first, later := amazonOrderSpecs([]string{amazonDE}, start, now), amazonOrderSpecs([]string{amazonDE}, start, now.Add(10*time.Minute))
	moved := slices.DeleteFunc(slices.Clone(later), func(s amazonReportSpec) bool {
		return slices.ContainsFunc(first, func(o amazonReportSpec) bool { return o.key() == s.key() })
	})
	if len(first) < 28 || len(later) != len(first) || len(moved) != 3 {
		t.Fatalf("%d specs, then %d, %d of them new", len(first), len(later), len(moved))
	}
	at, archive := start, now.Add(-amazonArchiveAge)
	for _, s := range first {
		if !s.Start.Equal(at) || !s.End.After(s.Start) || s.End.Sub(s.Start) > 30*24*time.Hour || (s.Type == amazonOrdersArchived) != s.Start.Before(archive) || s.Start.Before(archive) && s.End.After(archive) {
			t.Fatalf("%s starts at %s, want %s", s, s.Start, at)
		}
		at = s.End
	}
	if !at.Equal(now) {
		t.Fatalf("the reports end at %s", at)
	}
}

// A retry keeps a table an earlier attempt read only where that attempt's
// cursor follows it and the same rows.
func TestAmazonKeepsFullRead(t *testing.T) {
	k := newAmazonSellerKind("http://unused", "http://unused", nil)
	cursor := func(change func(*amazonCursor)) json.RawMessage {
		c := amazonCursor{V: amazonCursorVersion, Target: "eu|app", Marketplaces: []string{amazonDE}, HistoryStart: "2026-01-01",
			Tables: map[string]amazonTableCursor{"order_items": {}, "listings": {}}}
		change(&c)
		return encodeJSON(c)
	}
	same := func(*amazonCursor) {}
	for name, tc := range map[string]struct {
		fresh json.RawMessage
		table string
		want  bool
	}{
		"the same":           {cursor(same), "order_items", true},
		"a table fewer":      {cursor(func(c *amazonCursor) { delete(c.Tables, "listings") }), "order_items", true},
		"a table more":       {cursor(func(c *amazonCursor) { c.Tables["fba_returns"] = amazonTableCursor{} }), "order_items", false},
		"one not followed":   {cursor(same), "marketplaces", false},
		"another app":        {cursor(func(c *amazonCursor) { c.Target = "eu|other" }), "order_items", false},
		"other marketplaces": {cursor(func(c *amazonCursor) { c.Marketplaces = []string{amazonUK} }), "order_items", false},
		"another start":      {cursor(func(c *amazonCursor) { c.HistoryStart = "2025-01-01" }), "order_items", false},
		"no cursor":          {nil, "order_items", false},
	} {
		if got := k.KeepsFullRead(cursor(same), tc.fresh, tc.table); got != tc.want {
			t.Errorf("%s: %t", name, got)
		}
	}
}

// A marketplace whose sales and traffic Amazon won't give, such as a store the
// dataset doesn't serve, leaves the others' to be read, in full or by a change
// read: its stored rows stay, no one else's do, and the sync says which. When
// Amazon gives none, the table fails alone.
func TestAmazonUnreadSales(t *testing.T) {
	amazonNoPace(t)
	now := time.Now().UTC()
	due := amazonTableCursor{At: now.Add(-5 * time.Hour).Truncate(time.Second), Read: now.Add(-5 * time.Hour)}
	for _, table := range []string{"sales_traffic_daily", "sales_traffic_asin_daily"} {
		for end, why := range map[string]string{"CANCELLED": "Amazon cancelled a sales and traffic query",
			"FATAL":   "Amazon could not answer a sales and traffic query (The query exceeded its memory)",
			"REFUSED": "Amazon's createQuery answered HTTP 400: Requested marketplace(s) are not supported"} {
			t.Run(table+" "+end, func(t *testing.T) {
				f := newAmazonFake(t)
				f.kioskLost = map[string]string{amazonUK: end}
				k, sink := f.kind(), newUnreadSink()
				src := amazonTestSource(k, t, "")
				if _, err := k.Sync(t.Context(), src, Table{Name: table}, sink); err != nil {
					t.Fatal(err)
				}
				if got := amazonColumnOf(sink.rows, "marketplace_id"); !slices.Equal(got, []string{amazonDE}) {
					t.Fatalf("read %v", got)
				}
				stored := func(marketplace string, day time.Time) bool {
					return sink.unread(map[string]json.RawMessage{"marketplace_id": encodeJSON(marketplace), "date": encodeJSON(day.Format(time.DateOnly))})
				}
				if day := now.AddDate(0, 0, -9); !stored(amazonUK, day) || stored(amazonDE, day) {
					t.Fatalf("keeps the stored day of the UK %v, of Germany %v", stored(amazonUK, day), stored(amazonDE, day))
				}
				if len(sink.gaps) != 1 || sink.gaps[0].Reason != "Amazon.co.uk: "+why || !sink.gaps[0].End.Equal(now.Truncate(24*time.Hour)) {
					t.Fatalf("gaps = %+v", sink.gaps)
				}

				w := newUnreadChanges()
				cursor := encodeJSON(amazonCursorOf(t, src, map[string]amazonTableCursor{table: due}))
				raw, err := k.Changes(t.Context(), src, amazonTablesNamed(table), cursor, w)
				if err != nil || !slices.Equal(amazonColumnOf(w.rows[table], "marketplace_id"), []string{amazonDE}) || len(w.gaps[table]) != 1 {
					t.Fatalf("changes = %v, gaps %+v, %v", w.rows[table], w.gaps, err)
				}
				var next amazonCursor
				if err := json.Unmarshal(raw, &next); err != nil || next.Tables[table].Read.Before(now) {
					t.Fatalf("next = %+v, %v", next.Tables[table], err)
				}

				f.kioskLost[amazonDE] = end
				var limit *TableLimitError
				if _, err := k.Sync(t.Context(), src, Table{Name: table}, newUnreadSink()); !errors.As(err, &limit) || !limit.Passing ||
					!strings.HasPrefix(limit.Message, "table "+table+" can't be synced: "+why) {
					t.Fatalf("none given: %v", err)
				}
				w = newUnreadChanges()
				raw, err = k.Changes(t.Context(), src, amazonTablesNamed(table), cursor, w)
				if err != nil || len(w.rows) != 0 || len(w.gaps[table]) != 2 {
					t.Fatalf("none given to a change read: %v, gaps %+v, %v", w.rows, w.gaps, err)
				}
				next = amazonCursor{}
				if err := json.Unmarshal(raw, &next); err != nil || !next.Tables[table].Read.Equal(due.Read) {
					t.Fatalf("next = %+v, %v; the next sync must ask again", next.Tables[table], err)
				}
			})
		}
	}
	// What isn't one marketplace's query stops the read.
	f := newAmazonFake(t)
	f.failing["createQuery"] = 1
	var limit *TableLimitError
	if _, err := f.kind().Sync(t.Context(), amazonTestSource(f.kind(), t, ""), Table{Name: "sales_traffic_daily"}, newUnreadSink()); err == nil || errors.As(err, &limit) {
		t.Fatalf("an outage: %v", err)
	}
}
