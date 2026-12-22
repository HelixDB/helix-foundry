package syncer

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/connector"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

type reportingPass struct{ *fakeKind }

var _ connector.PassKind = reportingPass{}

func (k reportingPass) Streams(connector.Source) []connector.Stream { return nil }

func (k reportingPass) SyncDocuments(ctx context.Context, src connector.Source, table connector.Table, rows connector.RowWriter, _ connector.DocumentWriter) (connector.Table, error) {
	return k.Sync(ctx, src, table, rows)
}

func (k reportingPass) SyncPass(ctx context.Context, src connector.Source, tables []connector.Table, rows map[string]connector.RowWriter, _ connector.DocumentWriter) ([]connector.Table, error) {
	for _, table := range tables {
		if _, err := k.Sync(ctx, src, table, rows[table.Name]); err != nil {
			return nil, err
		}
	}
	return tables, nil
}

func TestTripleWhalePublicationGate(t *testing.T) {
	for _, scenario := range []string{"missing-control", "mismatched-control", "http", "invalid-reply", "truncation", "attribution-row-limit"} {
		t.Run(scenario, func(t *testing.T) {
			k := &fakeKind{
				discovery: connector.Discovery{Tables: []connector.Table{
					{Name: "spend", PrimaryKey: []string{"id"}},
					{Name: "attribution", PrimaryKey: []string{"order_id", "model"}},
				}},
				rows:     map[string][]string{"spend": {`{"id":1}`}, "attribution": {`{"order_id":"order","model":"First Click","day":"2026-01-01","credit":1}`}},
				failOnce: map[string]error{},
			}
			f := newChangeFixture(t, reportingPass{k}, "pro")
			ctx := context.Background()
			now := time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)
			f.syncer.Now = func() time.Time { return now }
			run := func(id string) (Result, error) {
				return f.syncer.Run(ctx, newSync(id))
			}
			if _, err := run("sync-1"); err != nil {
				t.Fatal(err)
			}
			c := f.store.connectors["conn-1"]
			priorSpend, priorAttrib := f.store.tables["spend"].S3Key, f.store.tables["attribution"].S3Key
			now = now.Add(time.Hour)
			first := `{"order_id":"order","model":"First Click","day":"2026-01-01","credit":1}`
			last := `{"order_id":"order","model":"Last Click","day":"2026-01-01","credit":2}`
			missed := `{"order_id":"other","model":"First Click","day":"2026-01-02","credit":3}`
			k.rows["spend"], k.rows["attribution"] = []string{`{"id":2}`}, []string{first, last, missed}
			isTableLimit := scenario == "attribution-row-limit"
			if isTableLimit {
				f.syncer.MaxRows = 1
			} else {
				c.ChangeCursor = json.RawMessage(`"prior"`)
				k.failOnce["attribution"] = errors.New(scenario)
			}
			k.synced = nil
			res, err := run("sync-2")
			if err == nil || res.Mode != model.ConnectorSyncFull || len(k.synced) < 2 || !slices.Equal(k.synced[:2], []string{"spend", "attribution"}) {
				t.Fatalf("expected a late attribution failure in a pass: mode=%s reads=%v err=%v", res.Mode, k.synced, err)
			}
			fl := failure(t, err)
			if f.store.tables["attribution"].S3Key != priorAttrib || fl.TablesFailed != isTableLimit {
				t.Fatalf("attribution snapshot or failure classification changed: %+v", fl)
			}
			if !isTableLimit {
				if f.store.tables["spend"].S3Key != priorSpend || string(c.ChangeCursor) != `"prior"` {
					t.Fatal("source failure changed spend or checkpoint")
				}
				return
			}
			if !strings.Contains(fl.Message, "table attribution") || !slices.Equal(f.store.stopped, []string{"attribution"}) ||
				!overLimit(f.store.tables["attribution"]) || !slices.Equal(f.snapshotRows(t, "spend"), []string{`{"id":2}`}) {
				t.Fatalf("expected spend progress and tableOverInFull attribution failure: %+v", fl)
			}

			// A new scheduled sync before the plan's reconcile interval must
			// recover all days in the window, not just changes since sync-2.
			now = now.Add(time.Minute)
			f.syncer.MaxRows = 4
			res, err = run("sync-3")
			if err != nil || res.Mode != model.ConnectorSyncFull || overLimit(f.store.tables["attribution"]) ||
				!slices.Equal(f.snapshotRows(t, "attribution"), []string{first, last, missed}) || c.ChangeCursor != nil {
				t.Fatalf("new sync did not recover all attribution days: mode=%s rows=%v err=%v", res.Mode, f.snapshotRows(t, "attribution"), err)
			}
			corrected := `{"order_id":"order","model":"Last Click","day":"2026-01-01","credit":4}`
			k.rows["attribution"][1] = corrected
			if res, err := run("sync-4"); err != nil || !slices.Equal(res.Changed, []string{"attribution"}) ||
				!slices.Equal(f.snapshotRows(t, "attribution"), []string{first, corrected, missed}) {
				t.Fatalf("correction was not limited to its model: rows=%v err=%v", f.snapshotRows(t, "attribution"), err)
			}
			if res, err := run("sync-5"); err != nil || len(res.Changed) != 0 {
				t.Fatalf("the same source rows changed a repeated read: changed=%v err=%v", res.Changed, err)
			}
		})
	}
}
