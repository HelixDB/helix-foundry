package syncer

import (
	"cmp"
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// restTicket is a row of a restList: items is how many child rows it has, and
// version counts its updates, which its row and its children carry.
type restTicket struct {
	id, items, version int
	at                 time.Time
}

// restList serves its tickets oldest change first from the time it is asked
// for on, and takes no end, as an updated_after list does. Its cursor goes on
// after the last ticket given.
type restList struct {
	mu      sync.Mutex
	tickets []restTicket
	// size and itemSize are how many rows a page of each table holds.
	size, itemSize int
	// layout is how a ticket's time is written, in zone.
	layout string
	zone   *time.Location
	// after leaves out the tickets of the very time asked for, and byDay takes
	// that time's date alone.
	after, byDay bool
	// order replaces the list's own.
	order func(a, b restTicket) int
	// onPage runs before each page of tickets is served.
	onPage func(page int)
	// failItems refuses that ticket's children.
	failItems int
	// total gives how many rows the list has, and links the next page as a link.
	total, links bool
	// asked is what each read of the list was asked from, and requests how
	// many a sync made.
	asked []string
	// opened are the tickets whose children were read.
	opened   []int
	pages    int
	requests int
}

func (l *restList) text(at time.Time) string { return at.In(l.zone).Format(l.layout) }

func (l *restList) serve(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.requests++
	next := "null"
	rows := []string{}
	if path, child := strings.CutSuffix(r.URL.Path, "/items"); child {
		id, _ := strconv.Atoi(strings.TrimPrefix(path, "/tickets/"))
		i := slices.IndexFunc(l.tickets, func(t restTicket) bool { return t.id == id })
		if i < 0 || id == l.failItems {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		l.opened = append(l.opened, id)
		from, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
		for n := from; n < l.tickets[i].items && n < from+l.itemSize; n++ {
			rows = append(rows, fmt.Sprintf(`{"id":%d,"version":%d}`, n+1, l.tickets[i].version))
		}
		if from+l.itemSize < l.tickets[i].items {
			next = strconv.Quote(strconv.Itoa(from + l.itemSize))
		}
		_, _ = fmt.Fprintf(w, `{"data":[%s],"next":%s}`, strings.Join(rows, ","), next)
		return
	}
	l.pages++
	if l.onPage != nil {
		l.onPage(l.pages)
	}
	since := r.URL.Query().Get("since")
	from, err := time.Parse(time.RFC3339, since)
	if err != nil {
		if from, err = time.ParseInLocation(time.DateOnly, since, l.zone); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
	}
	if l.byDay {
		y, m, d := from.In(l.zone).Date()
		from = time.Date(y, m, d, 0, 0, 0, 0, l.zone)
	}
	order := l.order
	if order == nil {
		order = func(a, b restTicket) int { return cmp.Or(a.at.Compare(b.at), cmp.Compare(a.id, b.id)) }
	}
	listed := slices.SortedFunc(slices.Values(l.tickets), order)
	listed = slices.DeleteFunc(listed, func(t restTicket) bool { return t.at.Before(from) || l.after && t.at.Equal(from) })
	total := len(listed)
	if cursor := r.URL.Query().Get("cursor"); cursor != "" {
		var last restTicket
		var nanos int64
		_, _ = fmt.Sscanf(cursor, "%d:%d", &nanos, &last.id)
		last.at = time.Unix(0, nanos)
		listed = slices.DeleteFunc(listed, func(t restTicket) bool { return order(t, last) <= 0 })
	} else {
		l.asked = append(l.asked, since)
	}
	if len(listed) > l.size {
		listed = listed[:l.size]
		last := listed[l.size-1]
		next = fmt.Sprintf(`"%d:%d"`, last.at.UnixNano(), last.id)
	}
	if l.links && next != "null" {
		next = strconv.Quote("/tickets?" + url.Values{"since": {since}, "cursor": {strings.Trim(next, `"`)}}.Encode())
	}
	for _, t := range listed {
		rows = append(rows, l.row(t))
	}
	_, _ = fmt.Fprintf(w, `{"data":[%s],"next":%s,"total":%d}`, strings.Join(rows, ","), next, total)
}

func (l *restList) row(t restTicket) string {
	return fmt.Sprintf(`{"id":%d,"updated_at":%q,"version":%d}`, t.id, l.text(t.at), t.version)
}

// change updates a ticket now, which moves it to the end of the list.
func (l *restList) change(id int, at time.Time) {
	i := slices.IndexFunc(l.tickets, func(t restTicket) bool { return t.id == id })
	l.tickets[i].version++
	l.tickets[i].at = at
}

// restListSync is a connection to a restList, which counts its syncs.
type restListSync struct {
	fixture
	list    *restList
	floor   time.Time
	limit   int
	childed bool
	failed  bool
	syncs   int
}

func (l *restList) connect(t *testing.T, floor time.Time, limit int, child bool, window string) *restListSync {
	t.Helper()
	l.size, l.itemSize = cmp.Or(l.size, 3), cmp.Or(l.itemSize, 2)
	l.layout = cmp.Or(l.layout, time.RFC3339Nano)
	if l.zone == nil {
		l.zone = time.UTC
	}
	total, items, pages := "", "", `"cursor_path":"next","cursor_param":"cursor"`
	if l.links {
		pages = `"pagination":{"next_link":"next"}`
	}
	if l.total {
		total = `"total_rows":"total",`
	}
	if child {
		items = `"child":{"name":"items","path":"/tickets/{id}/items","rows":"data","key":["id"],"cursor_path":"next","cursor_param":"cursor"},`
	}
	f := restFixture(t, l.serve, fmt.Sprintf(`{"url":"https://helpdesk.example","auth":"bearer","allow_empty":true,"request_limit":%d,
	  "root":{"name":"tickets","path":"/tickets","rows":"data","key":["id"],"query":{"since":"{from}"},%s%s},%s
	  "window":{"days":5,"column":"updated_at","backfill_from":%q,%s}}`, limit, total, pages, items, floor.Format(time.DateOnly), window))
	f.syncer.MaxRows = 1000
	return &restListSync{fixture: f, list: l, floor: floor, limit: limit, childed: child}
}

func (s *restListSync) run(t *testing.T) error {
	t.Helper()
	s.syncs++
	s.list.mu.Lock()
	s.list.requests = 0
	s.list.mu.Unlock()
	_, err := s.syncer.Run(context.Background(), newSync("s"+strconv.Itoa(s.syncs)))
	s.list.mu.Lock()
	defer s.list.mu.Unlock()
	// A request the last sync left as it failed may only come in this one.
	if !s.failed {
		require.LessOrEqual(t, s.list.requests, s.limit)
	}
	s.failed = err != nil
	if err == nil {
		s.covers(t)
	}
	return err
}

// covers checks that every ticket of the days the table says it covers is
// stored, from the backfill's first day on.
func (s *restListSync) covers(t *testing.T) {
	t.Helper()
	days := s.store.tables["tickets"].Coverage.Days
	if days == nil {
		return
	}
	require.Equal(t, s.floor.Format(time.DateOnly), days.From)
	stored := map[int]bool{}
	for _, row := range s.snapshotRows(t, "tickets") {
		var id int
		if _, err := fmt.Sscanf(row, `{"id":%d,`, &id); err == nil {
			stored[id] = true
		}
	}
	for _, ticket := range s.list.tickets {
		if day := ticket.at.In(s.list.zone).Format(time.DateOnly); day >= days.From && day <= days.Through {
			require.True(t, stored[ticket.id], "ticket %d of %s is missing from %+v", ticket.id, day, days)
		}
	}
}

// limitTo sets the connection's request_limit.
func (s *restListSync) limitTo(limit int) {
	conn := s.store.connectors["conn-1"]
	conn.Config = regexp.MustCompile(`"request_limit":\d+`).ReplaceAll(conn.Config, fmt.Appendf(nil, `"request_limit":%d`, limit))
	s.limit = limit
}

func (s *restListSync) cursor() string { return string(s.store.connectors["conn-1"].ChangeCursor) }

// settle syncs until the backfill reaches the recent window, reading on from
// a later time each sync.
func (s *restListSync) settle(t *testing.T) {
	t.Helper()
	for range 200 {
		before := s.cursor()
		require.NoError(t, s.run(t))
		s.whole(t)
		if s.cursor() == before {
			return
		}
	}
	t.Fatal("the backfill never ended")
}

// whole checks that each stored ticket is one the list had, once, with every
// one of its children of that version and no other ticket's.
func (s *restListSync) whole(t *testing.T) {
	t.Helper()
	if !s.childed {
		return
	}
	children := map[int]int{}
	for _, row := range s.snapshotRows(t, "items") {
		var id, parent, version int
		if row == "" {
			continue
		}
		_, err := fmt.Sscanf(row, `{"id":%d,"parent_id":%d,"version":%d}`, &id, &parent, &version)
		require.NoError(t, err, row)
		children[parent]++
	}
	for _, row := range s.snapshotRows(t, "tickets") {
		var id int
		if row == "" {
			continue
		}
		_, err := fmt.Sscanf(row, `{"id":%d,`, &id)
		require.NoError(t, err, row)
		i := slices.IndexFunc(s.list.tickets, func(t restTicket) bool { return t.id == id })
		require.Equal(t, s.list.tickets[i].items, children[id], "children of ticket %d", id)
		delete(children, id)
	}
	require.Empty(t, children, "children without their ticket")
}

// holds checks that the tables are the list as it is now.
func (s *restListSync) holds(t *testing.T) {
	t.Helper()
	var tickets, items []string
	for _, row := range s.list.tickets {
		tickets = append(tickets, s.list.row(row))
		for n := range row.items {
			items = append(items, fmt.Sprintf(`{"id":%d,"parent_id":%d,"version":%d}`, n+1, row.id, row.version))
		}
	}
	require.ElementsMatch(t, tickets, s.snapshotRows(t, "tickets"))
	if s.childed {
		require.ElementsMatch(t, items, s.snapshotRows(t, "items"))
	}
}

// ticketsEvery are n tickets a step apart from start on, numbered from 1, each
// with one child.
func ticketsEvery(start time.Time, step time.Duration, n int) []restTicket {
	var out []restTicket
	for i := range n {
		out = append(out, restTicket{id: i + 1, items: 1, at: start.Add(time.Duration(i) * step)})
	}
	return out
}

// A list that takes no end loads oldest first over several syncs, each going
// on from the time of the first row the last one left, and then rereads only
// its recent window.
func TestRESTBackfillOfAListWithoutAnEnd(t *testing.T) {
	today := time.Now().UTC().Truncate(24 * time.Hour)
	floor := today.AddDate(0, 0, -40)
	for name, c := range map[string]struct{ child, links bool }{
		"with children": {child: true}, "root alone": {}, "linked pages": {child: true, links: true},
	} {
		t.Run(name, func(t *testing.T) {
			list := &restList{tickets: ticketsEvery(floor.Add(90*time.Minute), 26*time.Hour, 36), links: c.links}
			// The page budget ends every sync short of the list's 12 pages.
			s := list.connect(t, floor, 7, c.child, `"format":"rfc3339"`)
			require.NoError(t, s.run(t))
			first := s.snapshotRows(t, "tickets")
			require.NotEmpty(t, first)
			require.Less(t, len(first), 36)
			require.Contains(t, first, list.row(list.tickets[0]), "oldest first")
			// It covers the days before the one it stopped in, then all to today.
			stopped := regexp.MustCompile(`"upper":"([0-9-]{10})T`).FindStringSubmatch(s.cursor())
			require.NotNil(t, stopped, s.cursor())
			upper, err := time.Parse(time.DateOnly, stopped[1])
			require.NoError(t, err)
			require.NotNil(t, s.store.tables["tickets"].Coverage.Days)
			require.Equal(t, upper.AddDate(0, 0, -1).Format(time.DateOnly), s.store.tables["tickets"].Coverage.Days.Through)
			s.settle(t)
			s.holds(t)
			require.Equal(t, today.Format(time.DateOnly), s.store.tables["tickets"].Coverage.Days.Through)
			require.Greater(t, s.syncs, 2)
			require.Equal(t, floor.Format(time.RFC3339), list.asked[0])

			// Settled: a row that went from the window goes, one from before it
			// stays, and a new one comes.
			gone, old := list.tickets[35], list.tickets[0]
			list.tickets = append(slices.Clone(list.tickets[1:35]), restTicket{id: 90, items: 2, at: today.Add(time.Minute)})
			list.asked = nil
			require.NoError(t, s.run(t))
			require.Equal(t, []string{today.AddDate(0, 0, -4).Add(-time.Second).Format(time.RFC3339)}, list.asked)
			rows := s.snapshotRows(t, "tickets")
			require.Len(t, rows, 36)
			require.Contains(t, rows, list.row(old))
			require.NotContains(t, rows, list.row(gone))
		})
	}
}

// Slices end anywhere in a run of tickets of one time, also in the middle of
// a page of them, and none is left out.
func TestRESTBackfillOfAListReadsEveryRowOfOneTime(t *testing.T) {
	today := time.Now().UTC().Truncate(24 * time.Hour)
	floor := today.AddDate(0, 0, -40)
	for _, after := range []bool{false, true} {
		for limit := 9; limit < 14; limit++ {
			list := &restList{after: after}
			// Runs of five tickets of one time, over pages of three.
			for i := range 30 {
				list.tickets = append(list.tickets, restTicket{id: i + 1, items: i % 3, at: floor.Add(time.Duration(i/5) * time.Hour).Add(time.Second)})
			}
			s := list.connect(t, floor, limit, true, `"format":"rfc3339"`)
			s.settle(t)
			s.holds(t)
		}
	}
}

// More tickets of one time than a sync can read stop the backfill for good,
// in words that say why, and leave what is stored and the position.
func TestRESTBackfillOfAListStopsAtATimeItCannotPass(t *testing.T) {
	today := time.Now().UTC().Truncate(24 * time.Hour)
	floor := today.AddDate(0, 0, -40)
	crowd := floor.AddDate(0, 0, 3)
	var crowded []restTicket
	for i := range 20 {
		crowded = append(crowded, restTicket{id: 10 + i, items: 1, at: crowd})
	}
	// Asking from a second before that time brings this one again.
	before := restTicket{id: 9, items: 1, at: crowd.Add(-time.Second / 2)}
	for name, tickets := range map[string][]restTicket{
		"tickets of one time":        slices.Concat(ticketsEvery(floor, time.Hour, 3), crowded),
		"tickets just after another": slices.Concat(ticketsEvery(floor, time.Hour, 3), []restTicket{before}, crowded),
		"one ticket's children":      append(ticketsEvery(floor, time.Hour, 3), restTicket{id: 10, items: 40, at: crowd}),
	} {
		t.Run(name, func(t *testing.T) {
			list := &restList{tickets: tickets}
			s := list.connect(t, floor, 8, true, `"format":"rfc3339"`)
			var err error
			for range 5 {
				cursor := s.cursor()
				if err = s.run(t); err != nil {
					require.Equal(t, cursor, s.cursor())
					break
				}
				s.whole(t)
			}
			require.ErrorContains(t, err, "can't get past one time in its window column updated_at")
			require.ErrorContains(t, err, "raise request_limit")
			s.refuses(t, "again", "can't get past one time", true)
			require.Contains(t, s.snapshotRows(t, "tickets"), list.row(tickets[2]))

			s.limitTo(60)
			s.settle(t)
			s.holds(t)
		})
	}
}

// A ticket whose children take most of a sync's requests gets them before the
// tickets after it do.
func TestRESTBackfillOfAListGetsPastATicketOfManyPages(t *testing.T) {
	today := time.Now().UTC().Truncate(24 * time.Hour)
	floor := today.AddDate(0, 0, -40)
	list := &restList{tickets: ticketsEvery(floor.Add(time.Hour), time.Hour, 60), size: 50}
	list.tickets[4].items = 80
	s := list.connect(t, floor, 45, true, `"format":"rfc3339"`)
	s.settle(t)
	s.holds(t)
}

// A list in another order would hide the rows it gives late, so it is refused.
func TestRESTBackfillRefusesAListOutOfOrder(t *testing.T) {
	today := time.Now().UTC().Truncate(24 * time.Hour)
	floor := today.AddDate(0, 0, -40)
	for name, c := range map[string]struct {
		size  int
		order func(a, b restTicket) int
	}{
		"newest first":             {3, func(a, b restTicket) int { return b.at.Compare(a.at) }},
		"newest first, one a page": {1, func(a, b restTicket) int { return b.at.Compare(a.at) }},
		"by id":                    {3, func(a, b restTicket) int { return cmp.Compare(a.id, b.id) }},
	} {
		t.Run(name, func(t *testing.T) {
			list := &restList{tickets: ticketsEvery(floor, 24*time.Hour, 12), size: c.size}
			s := list.connect(t, floor, 6, true, `"format":"rfc3339"`)
			require.NoError(t, s.run(t))
			list.order = c.order
			// The ids ran with the time until a ticket was changed.
			list.tickets[7].at = floor.AddDate(0, 0, 5).Add(time.Hour)
			for range 3 {
				before := s.cursor()
				if err := s.run(t); err != nil {
					require.ErrorContains(t, err, "isn't ordered by its window column updated_at, oldest first")
					require.Equal(t, before, s.cursor())
					s.refuses(t, "again", "oldest first", true)
					return
				}
			}
			t.Fatal("the list was taken")
		})
	}
}

// Newest first, a first sync may come past no more than the rows of one day,
// which look in order. Its position would leave out all older rows.
func TestRESTBackfillRefusesAListOfOneTimeSoFar(t *testing.T) {
	today := time.Now().UTC().Truncate(24 * time.Hour)
	floor := today.AddDate(0, 0, -40)
	for _, child := range []bool{true, false} {
		list := &restList{layout: time.DateOnly, order: func(a, b restTicket) int {
			return cmp.Or(b.at.Compare(a.at), cmp.Compare(a.id, b.id))
		}}
		for i := range 60 {
			list.tickets = append(list.tickets, restTicket{id: i + 1, items: 1, at: today.AddDate(0, 0, -i/30)})
		}
		s := list.connect(t, floor, 6, child, `"timezone":"UTC"`)
		s.refuses(t, "s1", "can't get past one time in its window column updated_at", true)
		require.Empty(t, s.cursor())
		s.limitTo(300)
		s.refuses(t, "s2", "oldest first", true)
		require.Empty(t, s.cursor())
	}
}

func TestRESTBackfillOfAListNeedsEveryTime(t *testing.T) {
	today := time.Now().UTC().Truncate(24 * time.Hour)
	floor := today.AddDate(0, 0, -40)
	definition := `{"url":"https://helpdesk.example","auth":"bearer",
	  "root":{"name":"tickets","path":"/tickets","rows":"data","key":["id"],"query":{"since":"{from}"}},
	  "window":{"days":5,"column":"updated_at","format":"rfc3339","backfill_from":%q}}`
	for _, value := range []string{`null`, `""`, `"soon"`, `1735689600`, `"2026-01-01 10:00:00"`} {
		f := restFixture(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprintf(w, `{"data":[{"id":1,"updated_at":%s}]}`, value)
		}, fmt.Sprintf(definition, floor.Format(time.DateOnly)))
		f.refuses(t, "s1", "has a row without a date in its window column updated_at", true)
		require.Empty(t, f.store.connectors["conn-1"].ChangeCursor)
	}
	// An API that ignores the bound gives rows from before it.
	f := restFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"data":[{"id":1,"updated_at":%q}]}`, floor.Add(-time.Second).Format(time.RFC3339))
	}, fmt.Sprintf(definition, floor.Format(time.DateOnly)))
	f.refuses(t, "s1", "dated outside the window it was asked for", false)
}

// Pages without a row say nothing of how far the list was read.
func TestRESTBackfillOfAListOfEmptyPages(t *testing.T) {
	floor := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -40)
	pages := 0
	f := restFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		pages++
		_, _ = fmt.Fprintf(w, `{"data":[],"next":"%d"}`, pages)
	}, fmt.Sprintf(`{"url":"https://helpdesk.example","auth":"bearer","allow_empty":true,"request_limit":3,
	  "root":{"name":"tickets","path":"/tickets","rows":"data","key":["id"],"query":{"since":"{from}"},"cursor_path":"next","cursor_param":"cursor"},
	  "window":{"days":5,"column":"updated_at","format":"rfc3339","backfill_from":%q}}`, floor.Format(time.DateOnly)))
	f.refuses(t, "s1", "page budget exhausted", true)
	require.Empty(t, f.store.connectors["conn-1"].ChangeCursor)
}

// Tickets that change while the backfill runs, between its syncs and while one
// reads the list, end as they are at the source.
func TestRESTBackfillOfAListThatChanges(t *testing.T) {
	today := time.Now().UTC().Truncate(24 * time.Hour)
	floor := today.AddDate(0, 0, -40)
	for _, child := range []bool{true, false} {
		list := &restList{tickets: ticketsEvery(floor.Add(time.Hour), 36*time.Hour, 24)}
		s := list.connect(t, floor, 14, child, `"format":"rfc3339"`)
		require.NoError(t, s.run(t))
		// One stored already, and one the backfill hasn't come to.
		list.change(1, today.Add(time.Minute))
		list.change(20, today.Add(2*time.Minute))
		require.NoError(t, s.run(t))
		// One the sync has just read, on its first page, moves on past its end.
		clock := today.Add(time.Hour)
		list.onPage = func(page int) {
			if page%2 == 0 {
				list.change(5+page%7, clock.Add(time.Duration(page)*time.Second))
			}
		}
		for range 6 {
			require.NoError(t, s.run(t))
		}
		list.onPage = nil
		s.settle(t)
		s.holds(t)
	}
}

// A ticket read already that changes while the settled window is read comes
// again at the end of the list. The sync takes the rest, and the next one it.
func TestRESTBackfillOfAListRereadsARowThatChangedMeanwhile(t *testing.T) {
	today := time.Now().UTC().Truncate(24 * time.Hour)
	floor := today.AddDate(0, 0, -20)
	list := &restList{tickets: ticketsEvery(today.AddDate(0, 0, -2), time.Hour, 9), total: true}
	s := list.connect(t, floor, 40, true, `"format":"rfc3339"`)
	s.settle(t)
	s.holds(t)
	list.pages = 0
	list.onPage = func(page int) {
		if page == 2 {
			list.change(1, today.Add(time.Hour))
			list.tickets = append(list.tickets, restTicket{id: 50, items: 1, at: today.Add(2 * time.Hour)})
		}
	}
	require.NoError(t, s.run(t))
	require.Len(t, s.snapshotRows(t, "tickets"), 10)
	list.onPage = nil
	require.NoError(t, s.run(t))
	s.holds(t)
}

// A sync that fails, or publishes one table of the two, is read again from
// where it began.
func TestRESTBackfillOfAListKeepsItsPlace(t *testing.T) {
	today := time.Now().UTC().Truncate(24 * time.Hour)
	floor := today.AddDate(0, 0, -40)
	list := &restList{tickets: ticketsEvery(floor.Add(time.Hour), 48*time.Hour, 20)}
	s := list.connect(t, floor, 8, true, `"format":"rfc3339"`)
	require.NoError(t, s.run(t))
	cursor, stored := s.cursor(), s.published()

	list.failItems = len(s.snapshotRows(t, "tickets")) + 2
	require.Error(t, s.run(t))
	require.Equal(t, cursor, s.cursor())
	require.Equal(t, stored, s.published())
	list.failItems = 0

	db := &restBackfillStore{memoryStore: s.store, failChild: true}
	s.syncer.DB = db
	list.asked = nil
	require.ErrorContains(t, s.run(t), "child publish interrupted")
	db.failChild = false
	// The one after takes less, and still comes to every ticket's children.
	s.limitTo(5)
	require.NoError(t, s.run(t))
	require.Equal(t, list.asked[0], list.asked[1])
	s.limitTo(8)
	s.settle(t)
	s.holds(t)

	// The same once settled, retried once the window has left that ticket.
	list.tickets = append(list.tickets, restTicket{id: 70, items: 1, at: today.AddDate(0, 0, -4)})
	db.failChild = true
	require.ErrorContains(t, s.run(t), "child publish interrupted")
	db.failChild = false
	moveBackfillBack(t, s.store.connectors["conn-1"], 6)
	list.tickets[20].at = today.AddDate(0, 0, -10)
	require.NoError(t, s.run(t))
	s.holds(t)
}

// Syncs that stop for longer than the window leave no gap: the next goes on
// from the last day read.
func TestRESTBackfillOfAListGoesOnAfterAnOutage(t *testing.T) {
	today := time.Now().UTC().Truncate(24 * time.Hour)
	floor := today.AddDate(0, 0, -40)
	list := &restList{tickets: ticketsEvery(floor.Add(time.Hour), 24*time.Hour, 10)}
	s := list.connect(t, floor, 12, true, `"format":"rfc3339"`)
	s.settle(t)
	moveBackfillBack(t, s.store.connectors["conn-1"], 29)
	for i := range 20 {
		list.tickets = append(list.tickets, restTicket{id: 100 + i, items: 1, at: today.AddDate(0, 0, -29).Add(time.Duration(i) * 30 * time.Hour)})
	}
	list.asked = nil
	require.NoError(t, s.run(t))
	require.Equal(t, today.AddDate(0, 0, -29).Add(-time.Second).Format(time.RFC3339), list.asked[0])
	s.settle(t)
	s.holds(t)
}

// A position never goes past today, even where the next row is dated ahead: the
// days between aren't read yet.
func TestRESTBackfillOfAListWithRowsDatedAhead(t *testing.T) {
	today := time.Now().UTC().Truncate(24 * time.Hour)
	floor := today.AddDate(0, 0, -40)
	list := &restList{tickets: ticketsEvery(floor.Add(time.Hour), 24*time.Hour, 10)}
	for i := range 5 {
		list.tickets = append(list.tickets, restTicket{id: 50 + i, items: 1, at: today.AddDate(1, 0, i)})
	}
	s := list.connect(t, floor, 8, true, `"format":"rfc3339"`)
	require.NoError(t, s.run(t))
	require.NoError(t, s.run(t))
	require.Contains(t, s.snapshotRows(t, "tickets"), list.row(list.tickets[10]))
	require.NotContains(t, s.snapshotRows(t, "tickets"), list.row(list.tickets[11]))
	moveBackfillBack(t, s.store.connectors["conn-1"], 29)
	for i := range 20 {
		list.tickets = append(list.tickets, restTicket{id: 100 + i, items: 1, at: today.AddDate(0, 0, -29).Add(time.Duration(i) * 30 * time.Hour)})
	}
	s.limitTo(20)
	s.settle(t)
	s.holds(t)
}

// Saving the connection starts the backfill again, which leaves the stored
// rows it hasn't come to, also those of the recent window.
func TestRESTBackfillOfAListStartsAgain(t *testing.T) {
	today := time.Now().UTC().Truncate(24 * time.Hour)
	floor := today.AddDate(0, 0, -20)
	list := &restList{tickets: ticketsEvery(floor.Add(time.Hour), 24*time.Hour, 20)}
	s := list.connect(t, floor, 12, true, `"format":"rfc3339"`)
	s.settle(t)
	s.store.connectors["conn-1"].ChangeCursor = nil
	require.NoError(t, s.run(t))
	require.NotContains(t, s.cursor(), today.Format(time.DateOnly))
	s.holds(t)
	s.settle(t)
	s.holds(t)
}

// A key the list gives twice from before today is no change made meanwhile:
// neither row is dropped in silence.
func TestRESTBackfillOfAListRefusesAKeyOfTwoTimes(t *testing.T) {
	today := time.Now().UTC().Truncate(24 * time.Hour)
	for name, age := range map[string]int{"in a slice": 20, "in the recent window": 2} {
		t.Run(name, func(t *testing.T) {
			start := today.AddDate(0, 0, -age)
			list := &restList{tickets: ticketsEvery(start, time.Hour, 5)}
			list.tickets[4].id = 1
			s := list.connect(t, start, 30, false, `"format":"rfc3339"`)
			s.refuses(t, "s1", "it repeats a row key", false)
			require.Empty(t, s.cursor())
		})
	}
}

// Dates and timezones the window takes name the same position to the source.
func TestRESTBackfillOfAListByDates(t *testing.T) {
	newYork, err := time.LoadLocation("America/New_York")
	require.NoError(t, err)
	for name, c := range map[string]struct {
		layout, window string
		zone           *time.Location
		after, byDay   bool
	}{
		"dates":               {time.DateOnly, `"timezone":"UTC"`, time.UTC, false, false},
		"dates elsewhere":     {time.DateOnly, `"timezone":"America/New_York"`, newYork, false, false},
		"dates as date-times": {time.DateOnly, `"timezone":"America/New_York","format":"rfc3339"`, newYork, false, false},
		"dates by day":        {time.DateOnly, `"timezone":"America/New_York","format":"rfc3339"`, newYork, false, true},
		"times by date":       {time.RFC3339Nano, `"completed_days":false`, time.UTC, false, false},
		"times elsewhere":     {"2006-01-02T15:04:05-0700", `"timezone":"America/New_York","format":"rfc3339"`, newYork, false, false},
		"times after a date":  {time.RFC3339Nano, `"completed_days":false`, time.UTC, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			y, m, d := time.Now().In(c.zone).Date()
			today := time.Date(y, m, d, 0, 0, 0, 0, c.zone)
			floor := today.AddDate(0, 0, -30)
			list := &restList{layout: c.layout, zone: c.zone, after: c.after, byDay: c.byDay}
			for i := range 24 {
				at := floor.Add(time.Duration(i) * 27 * time.Hour).Add(time.Hour)
				if c.layout == time.DateOnly {
					y, m, d := at.Date()
					at = time.Date(y, m, d, 0, 0, 0, 0, c.zone)
				}
				list.tickets = append(list.tickets, restTicket{id: i + 1, items: i % 4, at: at})
			}
			s := list.connect(t, floor, 14, true, c.window)
			s.settle(t)
			s.holds(t)
			require.Greater(t, s.syncs, 2)
			require.Equal(t, today.Format(time.DateOnly), s.store.tables["tickets"].Coverage.Days.Through)
		})
	}
}

// By date the recent window is asked for from the day before, whose tickets
// were read and need no more requests.
func TestRESTBackfillOfAListOpensNoTicketBeforeItsWindow(t *testing.T) {
	today := time.Now().UTC().Truncate(24 * time.Hour)
	list := &restList{layout: time.DateOnly, tickets: ticketsEvery(today.AddDate(0, 0, -9), 24*time.Hour, 10)}
	s := list.connect(t, today.AddDate(0, 0, -20), 30, true, `"timezone":"UTC"`)
	s.settle(t)
	list.asked, list.opened = nil, nil
	require.NoError(t, s.run(t))
	require.Equal(t, []string{today.AddDate(0, 0, -5).Format(time.DateOnly)}, list.asked)
	require.ElementsMatch(t, []int{6, 7, 8, 9, 10}, list.opened)
	s.holds(t)
}

// Whatever the pages, times, children and changes, the tables end as the
// source is, and every sync on the way holds whole tickets only.
func TestRESTBackfillOfAListEndsWhole(t *testing.T) {
	today := time.Now().UTC().Truncate(24 * time.Hour)
	floor := today.AddDate(0, 0, -30)
	for seed := range uint64(60) {
		t.Run(strconv.FormatUint(seed, 10), func(t *testing.T) {
			dice := rand.New(rand.NewPCG(seed, 810))
			list := &restList{size: 1 + dice.IntN(5), itemSize: 1 + dice.IntN(3), after: dice.IntN(2) == 0, total: dice.IntN(2) == 0}
			for i := range 20 + dice.IntN(40) {
				// Coarse steps give many tickets one time.
				list.tickets = append(list.tickets, restTicket{id: i + 1, items: dice.IntN(5), at: floor.Add(time.Duration(1+dice.IntN(80)) * 9 * time.Hour)})
			}
			now := today.Add(time.Second)
			changes := 15
			list.onPage = func(int) {
				if changes > 0 && dice.IntN(3) == 0 {
					changes--
					now = now.Add(time.Second)
					list.change(1+dice.IntN(len(list.tickets)), now)
				}
			}
			s := list.connect(t, floor, 35+dice.IntN(20), true, `"format":"rfc3339"`)
			for range 60 {
				if err := s.run(t); err != nil {
					// The settled window alone may be more than a sync reads.
					require.ErrorContains(t, err, "page budget exhausted")
					s.limitTo(1000)
				}
				s.whole(t)
			}
			list.onPage = nil
			require.NoError(t, s.run(t))
			s.holds(t)
		})
	}
}
