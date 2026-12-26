package syncer

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/store/model"
	"time"

	"github.com/stretchr/testify/require"
)

// A history larger than one sync's requests loads over several.
func TestRESTBackfillResumes(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Berlin")
	require.NoError(t, err)
	y, m, d := time.Now().In(loc).Date()
	today := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	// Returns 40 days apart leave empty windows between them.
	dates := []string{}
	for _, age := range []int{1, 40, 80, 120} {
		dates = append(dates, today.AddDate(0, 0, -age).Format(time.DateOnly))
	}
	fail, emptyRecentChild := false, false
	var slices []string
	f := restFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/returns" {
			if fail {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if emptyRecentChild && r.URL.Path == "/returns/1/items" {
				_, _ = w.Write([]byte(`{"data":[]}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"id":1}]}`))
			return
		}
		from, to := r.URL.Query().Get("from"), r.URL.Query().Get("to")
		slices = append(slices, from+" "+to)
		rows := ""
		for i, date := range dates {
			if date >= from && date < to {
				if rows != "" {
					rows += ","
				}
				rows += fmt.Sprintf(`{"id":%d,"date":%q}`, i+1, date)
			}
		}
		_, _ = fmt.Fprintf(w, `{"data":[%s]}`, rows)
	}, fmt.Sprintf(`{"url":"https://helpdesk.example","auth":"bearer","request_limit":4,
	  "root":{"name":"returns","path":"/returns","rows":"data","key":["id"],"query":{"from":"{from}","to":"{to}"}},
	  "child":{"name":"items","path":"/returns/{id}/items","rows":"data","key":["id"]},
	  "window":{"days":30,"column":"date","timezone":"Europe/Berlin","backfill_from":%q}}`, today.AddDate(0, 0, -130).Format(time.DateOnly)))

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
	fail = true
	before := f.published()
	_, err = f.syncer.Run(context.Background(), newSync("s2"))
	require.Error(t, err)
	require.Equal(t, before, f.published())
	require.Equal(t, checkpoint, cursor())
	failedSlice := slices[len(slices)-1]
	fail = false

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
	require.Equal(t, checkpoint, cursor())
	db.failChild = false
	sync("s3")
	require.Equal(t, failedSlice, slices[len(slices)-1])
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
	n := len(slices)
	emptyRecentChild = true
	sync("s6")
	require.Len(t, slices, n+1)
	require.Equal(t, 4, rows("returns"))
	require.ElementsMatch(t, []string{
		`{"id":1,"parent_id":2}`, `{"id":1,"parent_id":3}`,
		`{"id":1,"parent_id":4}`,
	}, f.snapshotRows(t, "items"))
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
