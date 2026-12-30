package syncer

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/stretchr/testify/require"
)

// A history larger than one sync's requests loads over several.
func TestRESTBackfillResumes(t *testing.T) {
	today := berlinToday(t)
	// Returns 40 days apart leave empty windows between them.
	dates := []string{}
	for _, age := range []int{1, 40, 80, 120} {
		dates = append(dates, today.AddDate(0, 0, -age).Format(time.DateOnly))
	}
	src := &restReturns{dates: dates}
	f := src.fixture(t, today, 30, 4)

	sync := func(id string) {
		t.Helper()
		_, err := f.syncer.Run(context.Background(), newSync(id))
		require.NoError(t, err)
	}
	rows := func(table string) int { return int(f.store.tables[table].RowCount) }
	sync("s1")
	require.Equal(t, 2, rows("returns"))
	cursor := func() string { return string(f.store.connectors["conn-1"].ChangeCursor) }
	checkpoint := cursor()
	src.fail = true
	before := f.published()
	_, err := f.syncer.Run(context.Background(), newSync("s2"))
	require.Error(t, err)
	require.Equal(t, before, f.published())
	require.Equal(t, checkpoint, cursor())
	failedSlice := src.slices[len(src.slices)-1]
	src.fail = false

	config := f.store.connectors["conn-1"].Config
	f.store.connectors["conn-1"].Config = []byte(strings.Replace(string(config), `"request_limit":4`, `"request_limit":3`, 1))
	_, err = f.syncer.Run(context.Background(), newSync("budget"))
	require.ErrorContains(t, err, "page budget exhausted")
	require.Equal(t, before, f.published())
	require.Equal(t, checkpoint, cursor())
	f.store.connectors["conn-1"].Config = config

	db := &restBackfillStore{memoryStore: f.store, failChild: true}
	f.syncer.DB = db
	_, err = f.syncer.Run(context.Background(), newSync("s3"))
	require.ErrorContains(t, err, "child publish interrupted")
	require.Equal(t, 3, rows("returns"))
	require.Equal(t, 2, rows("items"))
	db.failChild = false
	sync("s3")
	require.Equal(t, failedSlice, src.slices[len(src.slices)-1])
	require.Equal(t, 3, rows("items"))

	// The empty slice advances the cursor, then the last slice reaches the floor.
	sync("s4")
	require.Equal(t, 3, rows("returns"))
	sync("s5")
	require.Equal(t, 4, rows("returns"))
	require.ElementsMatch(t, []string{
		`{"id":1,"parent_id":1}`, `{"id":1,"parent_id":2}`,
		`{"id":1,"parent_id":3}`, `{"id":1,"parent_id":4}`,
	}, f.snapshotRows(t, "items"))
	n := len(src.slices)
	src.emptyRecentChild = true
	sync("s6")
	require.Len(t, src.slices, n+1)
	require.Equal(t, 4, rows("returns"))
	require.ElementsMatch(t, []string{
		`{"id":1,"parent_id":2}`, `{"id":1,"parent_id":3}`,
		`{"id":1,"parent_id":4}`,
	}, f.snapshotRows(t, "items"))
}

// Days that pass between syncs move the recent window, not the older slices:
// they go on from the last date read, and a day the source was still adding
// rows to at the last sync is read again or the sync refuses.
func TestRESTBackfillRollsOver(t *testing.T) {
	today := berlinToday(t)
	day := func(age int) string { return today.AddDate(0, 0, -age).Format(time.DateOnly) }
	src := &restReturns{dates: []string{day(1), day(40), day(80)}}
	f := src.fixture(t, today, 30, 6)
	conn := f.store.connectors["conn-1"]
	sync := func(id string) {
		t.Helper()
		_, err := f.syncer.Run(context.Background(), newSync(id))
		require.NoError(t, err)
	}
	sync("s1")
	require.Equal(t, []string{day(29) + " " + day(-1), day(59) + " " + day(29)}, src.slices)

	// 29 days later the window still holds the day of the last sync.
	src.slices = nil
	moveBackfillBack(t, conn, 29)
	sync("s2")
	require.Equal(t, []string{day(29) + " " + day(-1), day(118) + " " + day(88)}, src.slices)

	// 30 days later it starts the day after, and that day got a row since.
	src.dates = append(src.dates, day(30))
	moveBackfillBack(t, conn, 30)
	checkpoint := string(conn.ChangeCursor)
	f.refuses(t, "s3", "no longer overlaps its last sync", true)
	require.Equal(t, checkpoint, string(conn.ChangeCursor))
	conn.Config = []byte(strings.Replace(string(conn.Config), `"days":30`, `"days":31`, 1))
	sync("s4")
	require.Contains(t, f.snapshotRows(t, "returns"), fmt.Sprintf(`{"date":%q,"id":4}`, day(30)))
	require.Contains(t, f.snapshotRows(t, "items"), `{"id":1,"parent_id":4}`)
}

// A sync that published only one table reads the same dates again, also when
// the window has left the oldest of them by then.
func TestRESTBackfillRetriesAPublishOnALaterDay(t *testing.T) {
	today := berlinToday(t)
	day := func(age int) string { return today.AddDate(0, 0, -age).Format(time.DateOnly) }
	src := &restReturns{dates: []string{day(1)}}
	f := src.fixture(t, today, 30, 6)
	conn := f.store.connectors["conn-1"]
	_, err := f.syncer.Run(context.Background(), newSync("s1"))
	require.NoError(t, err)
	src.dates = append(src.dates, day(29), day(31))
	db := &restBackfillStore{memoryStore: f.store, failChild: true}
	f.syncer.DB = db
	_, err = f.syncer.Run(context.Background(), newSync("s2"))
	require.ErrorContains(t, err, "child publish interrupted")
	db.failChild = false

	// Two days later the source still takes no more than 30 days at once.
	moveBackfillBack(t, conn, 2)
	src.maxDays, src.slices = 30, nil
	for _, id := range []string{"s3", "s4"} {
		_, err = f.syncer.Run(context.Background(), newSync(id))
		require.NoError(t, err)
		require.Len(t, f.snapshotRows(t, "returns"), 3)
		require.ElementsMatch(t, []string{`{"id":1,"parent_id":1}`, `{"id":1,"parent_id":2}`, `{"id":1,"parent_id":3}`},
			f.snapshotRows(t, "items"))
	}
	require.Equal(t, []string{
		day(31) + " " + day(1), day(1) + " " + day(-1),
		// The older slice waits for the sync after.
		day(29) + " " + day(-1), day(91) + " " + day(61),
	}, src.slices)
}

// Saving the connection drops the cursor, and with it what a half published
// sync owes. No sync reads before the floor, so the backfill comes past those
// rows again and gives the parent its child.
func TestRESTBackfillStartsAgainAfterAHalfPublishedSync(t *testing.T) {
	today := berlinToday(t)
	day := func(age int) string { return today.AddDate(0, 0, -age).Format(time.DateOnly) }
	for name, floor := range map[string]int{"floor in the window": 1, "floor before it": 130} {
		t.Run(name, func(t *testing.T) {
			src := &restReturns{dates: []string{day(2), day(1)}}
			f := src.fixture(t, today, 3, 6)
			conn := f.store.connectors["conn-1"]
			conn.Config = []byte(strings.Replace(string(conn.Config), day(130), day(floor), 1))
			db := &restBackfillStore{memoryStore: f.store, failChild: true}
			f.syncer.DB = db
			_, err := f.syncer.Run(context.Background(), newSync("s1"))
			require.ErrorContains(t, err, "child publish interrupted")
			require.NotEmpty(t, f.snapshotRows(t, "returns"))
			db.failChild = false

			// The next window starts after the older return.
			conn.ChangeCursor = nil
			conn.Config = []byte(strings.Replace(string(conn.Config), `"days":3`, `"days":2`, 1))
			for _, id := range []string{"s2", "s3"} {
				_, err = f.syncer.Run(context.Background(), newSync(id))
				require.NoError(t, err)
			}
			var items []string
			for _, row := range f.snapshotRows(t, "returns") {
				var parent struct{ ID int }
				require.NoError(t, json.Unmarshal([]byte(row), &parent))
				items = append(items, fmt.Sprintf(`{"id":1,"parent_id":%d}`, parent.ID))
			}
			require.ElementsMatch(t, items, f.snapshotRows(t, "items"))
		})
	}
}

// A source that declares no rows for every part of a retry has none; one that
// declares nothing for a part may hide them.
func TestRESTBackfillRetriesAnEmptiedSource(t *testing.T) {
	today := berlinToday(t)
	src := &restReturns{dates: []string{today.AddDate(0, 0, -1).Format(time.DateOnly)}, totals: true}
	f := src.fixture(t, today, 30, 6)
	conn := f.store.connectors["conn-1"]
	conn.Config = []byte(strings.Replace(string(conn.Config), `"rows":"data"`, `"rows":"data","total_rows":"total"`, 1))
	_, err := f.syncer.Run(context.Background(), newSync("s1"))
	require.NoError(t, err)
	require.Len(t, f.snapshotRows(t, "items"), 1)
	src.dates = nil
	db := &restBackfillStore{memoryStore: f.store, failChild: true}
	f.syncer.DB = db
	_, err = f.syncer.Run(context.Background(), newSync("s2"))
	require.ErrorContains(t, err, "child publish interrupted")
	db.failChild = false
	moveBackfillBack(t, conn, 2)
	checkpoint, config := string(conn.ChangeCursor), conn.Config

	conn.Config = []byte(strings.Replace(string(config), `,"total_rows":"total"`, "", 1))
	f.refuses(t, "s3", "came back with no rows", false)
	require.Equal(t, checkpoint, string(conn.ChangeCursor))
	conn.Config = config
	_, err = f.syncer.Run(context.Background(), newSync("s4"))
	require.NoError(t, err)
	require.Zero(t, f.store.tables["returns"].RowCount)
	require.Zero(t, f.store.tables["items"].RowCount)
	require.NotContains(t, string(conn.ChangeCursor), "retry")
}

// A table that outgrows its limit, by the rows a slice reads or by the stored
// ones it keeps, stops the backfill for good and is named.
func TestRESTBackfillNamesATableOverItsLimit(t *testing.T) {
	today := berlinToday(t)
	day := func(age int) string { return today.AddDate(0, 0, -age).Format(time.DateOnly) }
	src := &restReturns{dates: []string{day(1), day(40), day(80)}}
	f := src.fixture(t, today, 30, 6)
	f.syncer.MaxRows = 1
	f.refuses(t, "s1", "table returns has more than 1 rows", true)
	require.Empty(t, f.store.connectors["conn-1"].ChangeCursor)
	f.syncer.MaxRows = 2
	_, err := f.syncer.Run(context.Background(), newSync("s2"))
	require.NoError(t, err)
	checkpoint := string(f.store.connectors["conn-1"].ChangeCursor)
	src.dates[1] = day(200)
	f.refuses(t, "s3", "table returns has more than 2 rows", true)
	require.Equal(t, checkpoint, string(f.store.connectors["conn-1"].ChangeCursor))
}

// A window that ends yesterday has read all its days, so one day after
// another leaves no gap.
func TestRESTBackfillOfCompletedDays(t *testing.T) {
	today := berlinToday(t)
	src := &restReturns{dates: []string{today.AddDate(0, 0, -1).Format(time.DateOnly)}}
	f := src.fixture(t, today, 30, 6)
	conn := f.store.connectors["conn-1"]
	conn.Config = []byte(strings.Replace(string(conn.Config), `"days":30`, `"days":1,"completed_days":true`, 1))
	_, err := f.syncer.Run(context.Background(), newSync("s1"))
	require.NoError(t, err)
	moveBackfillBack(t, conn, 1)
	_, err = f.syncer.Run(context.Background(), newSync("s2"))
	require.NoError(t, err)
	moveBackfillBack(t, conn, 2)
	f.refuses(t, "s3", "no longer overlaps its last sync", true)
}

// A row stored before the backfill was set says nothing about the dates
// after it: they are read, and it stays with its children.
func TestRESTBackfillIgnoresAnOlderStoredRow(t *testing.T) {
	today := berlinToday(t)
	day := func(age int) string { return today.AddDate(0, 0, -age).Format(time.DateOnly) }
	src := &restReturns{dates: []string{day(1), day(100)}}
	f := src.fixture(t, today, 120, 6)
	conn := f.store.connectors["conn-1"]
	backfill := string(conn.Config)
	conn.Config = []byte(strings.Replace(backfill, fmt.Sprintf(`,"backfill_from":%q`, day(130)), "", 1))
	require.NotEqual(t, backfill, string(conn.Config))
	sync := func(id string, returns ...string) {
		t.Helper()
		_, err := f.syncer.Run(context.Background(), newSync(id))
		require.NoError(t, err)
		var items []string
		for _, id := range returns {
			items = append(items, fmt.Sprintf(`{"id":1,"parent_id":%s}`, id))
		}
		require.ElementsMatch(t, items, f.snapshotRows(t, "items"))
		require.Len(t, f.snapshotRows(t, "returns"), len(returns))
	}
	sync("s1", "1", "2")
	require.Empty(t, conn.ChangeCursor)

	conn.Config = []byte(strings.Replace(backfill, `"days":120`, `"days":30`, 1))
	src.dates = append(src.dates, day(40), day(80))
	src.slices = nil
	sync("s2", "1", "2", "3")
	require.Equal(t, day(59)+" "+day(29), src.slices[1])
	sync("s3", "1", "2", "3", "4")
	// The slice that reaches the row replaces it.
	sync("s4", "1", "2", "3", "4")
	require.Equal(t, day(119)+" "+day(89), src.slices[5])
}

// moveBackfillBack makes the last sync one of days before.
func moveBackfillBack(t *testing.T, conn *model.Connector, days int) {
	t.Helper()
	var cursor map[string]any
	require.NoError(t, json.Unmarshal(conn.ChangeCursor, &cursor))
	for _, bound := range []string{"lower", "upper", "retry"} {
		if cursor[bound] == nil {
			continue
		}
		at, err := time.Parse(time.RFC3339, cursor[bound].(string))
		require.NoError(t, err)
		cursor[bound] = at.AddDate(0, 0, -days)
	}
	moved, err := json.Marshal(cursor)
	require.NoError(t, err)
	conn.ChangeCursor = moved
}

func berlinToday(t *testing.T) time.Time {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Berlin")
	require.NoError(t, err)
	y, m, d := time.Now().In(loc).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// restReturns serves a return per date, numbered from 1, each with one item.
type restReturns struct {
	dates                  []string
	fail, emptyRecentChild bool
	slices                 []string
	// maxDays refuses a longer range, as some APIs do.
	maxDays int
	// totals declares how many rows a range has.
	totals bool
}

func (s *restReturns) fixture(t *testing.T, today time.Time, days, requests int) fixture {
	t.Helper()
	return restFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/returns" {
			if s.fail {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if s.emptyRecentChild && r.URL.Path == "/returns/1/items" {
				_, _ = w.Write([]byte(`{"data":[]}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"id":1}]}`))
			return
		}
		from, to := r.URL.Query().Get("from"), r.URL.Query().Get("to")
		s.slices = append(s.slices, from+" "+to)
		start, _ := time.Parse(time.DateOnly, from)
		if end, _ := time.Parse(time.DateOnly, to); s.maxDays > 0 && end.After(start.AddDate(0, 0, s.maxDays)) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var rows []string
		for i, date := range s.dates {
			if date >= from && date < to {
				rows = append(rows, fmt.Sprintf(`{"id":%d,"date":%q}`, i+1, date))
			}
		}
		if s.totals {
			_, _ = fmt.Fprintf(w, `{"data":[%s],"total":%d}`, strings.Join(rows, ","), len(rows))
			return
		}
		_, _ = fmt.Fprintf(w, `{"data":[%s]}`, strings.Join(rows, ","))
	}, fmt.Sprintf(`{"url":"https://helpdesk.example","auth":"bearer","request_limit":%d,
	  "root":{"name":"returns","path":"/returns","rows":"data","key":["id"],"query":{"from":"{from}","to":"{to}"}},
	  "child":{"name":"items","path":"/returns/{id}/items","rows":"data","key":["id"]},
	  "window":{"days":%d,"column":"date","timezone":"Europe/Berlin","backfill_from":%q}}`, requests, days, today.AddDate(0, 0, -130).Format(time.DateOnly)))
}

type restBackfillStore struct {
	*memoryStore
	failChild bool
}

func (s *restBackfillStore) UpsertConnectorTable(ctx context.Context, t *model.ConnectorTable, batch *model.ConnectorChangeBatch, workerID string) error {
	if s.failChild && t.TableName == "items" {
		return fmt.Errorf("child publish interrupted")
	}
	return s.memoryStore.UpsertConnectorTable(ctx, t, batch, workerID)
}
