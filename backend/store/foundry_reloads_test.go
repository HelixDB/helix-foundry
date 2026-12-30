package store_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// reloadTOML declares three subgraphs. In the fixture's reading of it,
// billing maps Stripe's invoices and customers, core its customers too, and
// usage Segment's events and the General set; Stripe's refunds is a table of
// the generation no mapping reads.
const reloadTOML = `[subgraphs.billing]
description = "Invoices."

[subgraphs.core]
description = "Customers."

[subgraphs.usage]
description = "Events."

[types.Customer]
subgraph = "core"

[types.Invoice]
subgraph = "billing"

[types.Event]
subgraph = "usage"
`

// reloadFixture is an ontology whose current load, FJ-<tag>, of version
// FV-<tag> (reloadTOML), holds document doc and records the first snapshot
// of Stripe's invoices, customers and refunds and Segment's events.
type reloadFixture struct {
	foundryFixture
	tag             string
	stripe, segment string
	versionID       string
	loadID          string
	doc             string
	worker          string
}

func newReloadFixture(t *testing.T, tag string) reloadFixture {
	t.Helper()
	ctx := context.Background()
	f := reloadFixture{foundryFixture: newFoundryFixture(t, tag), tag: tag, worker: "w-" + tag}
	ws := f.ontology.WorkspaceID
	f.stripe, f.segment = id26("RLS-"+tag), id26("RLG-"+tag)
	for id, name := range map[string]string{f.stripe: "Stripe", f.segment: "Segment"} {
		require.NoError(t, f.db.CreateConnector(ctx, &model.Connector{
			ID: id, WorkspaceID: ws, Kind: strings.ToLower(name), Name: name, Config: json.RawMessage(`{}`),
			SecretCiphertext: []byte("sealed"), SecretKeyID: "k1", SecretHint: "…1234",
		}))
	}
	for _, table := range []string{"invoices", "customers", "refunds"} {
		connectorTable(t, ws, f.stripe, table, tag+"-"+table[:3]+"1")
	}
	connectorTable(t, ws, f.segment, "events", tag+"-eve1")
	f.doc = f.uploaded(t, tag+"-d")
	f.versionID = f.draftVersion(t, tag, reloadTOML).ID
	job := loadJob(f.ontology, tag)
	job.VersionID = f.versionID
	require.NoError(t, f.db.CreateFoundryLoad(ctx, job))
	f.loadID = job.LoadID
	f.claimed(t, f.worker, job.ID)
	require.NoError(t, f.db.SetFoundryGraphJobSources(ctx, job.ID, f.worker, f.newest(t)))
	require.NoError(t, f.db.RecordFoundryDocumentExtraction(ctx, job.ID, f.worker, extracted(f.doc), false))
	finish, err := f.db.FinishFoundryGraphJob(ctx, job.ID, f.worker, model.FoundryGraphJobOutcome{
		Status: model.FoundryGraphJobSucceeded, IngestDone: true, Next: next(tag),
	})
	require.NoError(t, err)
	require.Equal(t, model.FoundryGraphJobEnded, finish)
	require.Equal(t, f.loadID, *f.ontologyNow(t).CurrentLoadID)
	return f
}

// newest is the newest snapshot of every table of the workspace, by
// connector and table.
func (f reloadFixture) newest(t *testing.T) []model.FoundryLoadSource {
	t.Helper()
	rows, err := testDB.Query(`SELECT connector_id, table_name, s3_key, sync_id, synced_at, change_seq FROM connector_tables
WHERE workspace_id=? ORDER BY connector_id, table_name`, f.ontology.WorkspaceID)
	require.NoError(t, err)
	defer rows.Close()
	var out []model.FoundryLoadSource
	for rows.Next() {
		var p model.FoundryLoadSource
		require.NoError(t, rows.Scan(&p.ConnectorID, &p.Table, &p.S3Key, &p.SyncID, &p.SyncedAt, &p.ChangeSeq))
		out = append(out, p)
	}
	require.NoError(t, rows.Err())
	return out
}

// synced gives table of connector a new snapshot at key, as a sync's
// publish does: the one it replaces waits for the sweep, replaced two hours
// ago.
func (f reloadFixture) synced(t *testing.T, connector, table, key string) {
	t.Helper()
	var old string
	require.NoError(t, testDB.QueryRow(`SELECT s3_key FROM connector_tables WHERE connector_id=? AND table_name=?`, connector, table).
		Scan(&old))
	_, err := testDB.Exec(`UPDATE connector_tables SET s3_key=?, sync_id=?, change_seq=change_seq+1, synced_at=NOW(6)
WHERE connector_id=? AND table_name=?`, key, id26("CS-"+key), connector, table)
	require.NoError(t, err)
	_, err = testDB.Exec(`INSERT INTO connector_replaced_snapshots (id, workspace_id, connector_id, s3_key, replaced_at)
VALUES (?, ?, ?, ?, NOW(6) - INTERVAL 2 HOUR)`, id26("RP-"+old), f.ontology.WorkspaceID, connector, old)
	require.NoError(t, err)
}

// plan is a reload of the load's version FV-<tag> selecting subs, as
// engine.PlanReload makes one of reloadTOML's reading: a table a
// selected subgraph reads is read fresh, one only others read is held, and
// refunds, which no mapping reads, carried.
func (f reloadFixture) plan(t *testing.T, subs ...string) *model.FoundryReloadPlan {
	t.Helper()
	return f.planOf(t, f.versionID, nil, subs...)
}

// planOf is plan for version versionID, remapped from version from when
// that is set.
func (f reloadFixture) planOf(t *testing.T, versionID string, from *string, subs ...string) *model.FoundryReloadPlan {
	t.Helper()
	reload, err := model.NewFoundryReload(subs, from)
	require.NoError(t, err)
	v, err := f.db.GetOntologyVersion(context.Background(), f.ontology.ID, versionID)
	require.NoError(t, err)
	plan := &model.FoundryReloadPlan{Reload: reload, VersionID: versionID, Version: v.Version}
	for _, table := range []struct {
		connector, table string
		readers          []string
	}{
		{f.stripe, "customers", []string{"billing", "core"}},
		{f.stripe, "invoices", []string{"billing"}},
		{f.stripe, "refunds", nil},
		{f.segment, "events", []string{"usage"}},
	} {
		read := model.FoundryReloadTable{FoundryTableRef: model.FoundryTableRef{ConnectorID: table.connector, Table: table.table},
			Read: model.FoundryReloadCarried}
		for _, r := range table.readers {
			if slices.Contains(subs, r) {
				read.Read, read.By = model.FoundryReloadFresh, r
				break
			}
		}
		if read.Read == model.FoundryReloadCarried && len(table.readers) > 0 {
			read.Read, read.By = model.FoundryReloadHeld, table.readers[0]
		}
		plan.Tables = append(plan.Tables, read)
	}
	return plan
}

// reloadJob is the reload a person asks for, RL-<tag>.
func reloadJob(tag string) *model.FoundryGraphJob {
	return &model.FoundryGraphJob{ID: id26("RL-" + tag), ClientToken: new("reload-" + tag), RequestedByUserID: new(id26("user-ada"))}
}

// queue queues plan as reload RL-<tag> of the fixture's load.
func (f reloadFixture) queue(t *testing.T, tag string, plan *model.FoundryReloadPlan) (*model.FoundryGraphJob, error) {
	t.Helper()
	return f.db.QueueFoundryReload(context.Background(), f.ontology.WorkspaceID, f.ontology.ID, f.loadID, plan, reloadJob(tag))
}

// reloads counts the ontology's reload jobs.
func (f reloadFixture) reloads(t *testing.T) int {
	t.Helper()
	var n int
	require.NoError(t, testDB.QueryRow(`SELECT COUNT(*) FROM foundry_load_jobs WHERE ontology_id=? AND kind='reload'`, f.ontology.ID).Scan(&n))
	return n
}

// queued queues a reload of subs and claims it as the fixture's worker.
func (f reloadFixture) queued(t *testing.T, tag string, subs ...string) *model.FoundryGraphJob {
	t.Helper()
	job, err := f.queue(t, tag, f.plan(t, subs...))
	require.NoError(t, err)
	return f.claimed(t, f.worker, job.ID)
}

// end ends a claimed job's attempt with outcome, naming what it may queue
// after by tag.
func (f reloadFixture) end(t *testing.T, job *model.FoundryGraphJob, tag string, outcome model.FoundryGraphJobOutcome) model.FoundryGraphJobFinish {
	t.Helper()
	outcome.Next = next(tag)
	finish, err := f.db.FinishFoundryGraphJob(context.Background(), job.ID, f.worker, outcome)
	require.NoError(t, err)
	return finish
}

// pinned is the snapshot key the load records of each table, by table.
func (f reloadFixture) pinned(t *testing.T) map[string]string {
	t.Helper()
	held, err := f.db.ListFoundryLoadSources(context.Background(), []string{f.loadID})
	require.NoError(t, err)
	out := map[string]string{}
	for _, p := range held[f.loadID] {
		out[p.Table] = p.S3Key
	}
	return out
}

// sourceKeys are the snapshot keys of sources, by table.
func sourceKeys(sources []model.FoundryLoadSource) map[string]string {
	out := map[string]string{}
	for _, p := range sources {
		out[p.Table] = p.S3Key
	}
	return out
}

// reads is what each subgraph of reloadTOML reads in the fixture's reading
// of it, for version versionID.
func (f reloadFixture) reads(versionID string) model.FoundryReloadReads {
	customers := model.FoundryTableRef{ConnectorID: f.stripe, Table: "customers"}
	invoices := model.FoundryTableRef{ConnectorID: f.stripe, Table: "invoices"}
	events := model.FoundryTableRef{ConnectorID: f.segment, Table: "events"}
	return model.FoundryReloadReads{VersionID: versionID, Subgraphs: []model.FoundrySubgraphReads{
		{Name: "billing", Tables: []model.FoundryTableRef{customers, invoices}, SharedWith: []string{"core"}},
		{Name: "core", Tables: []model.FoundryTableRef{customers}, SharedWith: []string{"billing"}},
		{Name: "usage", Tables: []model.FoundryTableRef{events}, Sets: []string{generalSetID(f.ontology.ID)}},
	}}
}

// subgraphs lists where each subgraph of load loadID stands, read as
// reads, by name.
func (f reloadFixture) subgraphs(t *testing.T, loadID string, reads model.FoundryReloadReads) map[string]model.FoundryLoadSubgraph {
	t.Helper()
	ctx := context.Background()
	load, err := f.db.GetFoundryLoad(ctx, f.ontology.ID, loadID)
	require.NoError(t, err)
	rows, err := f.db.ListFoundryLoadSubgraphs(ctx, f.ontologyNow(t), load, reads)
	require.NoError(t, err)
	out := map[string]model.FoundryLoadSubgraph{}
	for _, r := range rows {
		out[r.Name] = r
	}
	return out
}

// reloadRefused checks err is the refusal want, in its words.
func reloadRefused(t *testing.T, err error, want *model.FoundryReloadRefusal) {
	t.Helper()
	var r *model.FoundryReloadRefusal
	require.ErrorAs(t, err, &r)
	assert.Equal(t, want, r)
}

// A reload pins what it reads as it is queued: the newest snapshot of each
// table its selection reads (one another subgraph shares included), the
// load's own of every table only others read, and of a table no mapping
// reads the load's when it has one; a table the load never read and no
// mapping reads is left out, synced or not.
func TestQueueFoundryReloadPins(t *testing.T) {
	ctx := context.Background()
	f := newReloadFixture(t, "PIN")
	before := f.pinned(t)
	f.synced(t, f.stripe, "invoices", "PIN-inv2")
	f.synced(t, f.stripe, "customers", "PIN-cus2")
	f.synced(t, f.stripe, "refunds", "PIN-ref2")
	f.synced(t, f.segment, "events", "PIN-eve2")
	_, err := testDB.Exec(`UPDATE connector_tables SET coverage=JSON_OBJECT('s3_key', s3_key, 'days', JSON_OBJECT('from', '2026-07-01', 'through', '2026-11-30'))
WHERE workspace_id=?`, f.ontology.WorkspaceID)
	require.NoError(t, err)
	connectorTable(t, f.ontology.WorkspaceID, f.stripe, "disputes", "PIN-dis1")
	plan := f.plan(t, "billing")
	plan.Tables = append(plan.Tables,
		model.FoundryReloadTable{FoundryTableRef: model.FoundryTableRef{ConnectorID: f.stripe, Table: "disputes"}, Read: model.FoundryReloadCarried},
		model.FoundryReloadTable{FoundryTableRef: model.FoundryTableRef{ConnectorID: f.stripe, Table: "payouts"}, Read: model.FoundryReloadCarried})
	job, err := f.queue(t, "PIN", plan)
	require.NoError(t, err)

	assert.Equal(t, model.FoundryGraphJobReload, job.Kind)
	assert.Equal(t, model.FoundryGraphJobProvisioning, job.Phase)
	assert.Equal(t, model.FoundryGraphJobQueued, job.Status)
	assert.Equal(t, f.loadID, job.LoadID)
	assert.Equal(t, f.versionID, job.VersionID)
	assert.Equal(t, []string{"billing"}, job.Reload.Subgraphs())
	_, remap := job.Reload.RemapFrom()
	assert.False(t, remap)
	assert.Equal(t, id26("user-ada"), *job.RequestedByUserID)
	assert.Nil(t, job.GraphTouchedAt)
	assert.Equal(t, map[string]string{
		"customers": "PIN-cus2", "invoices": "PIN-inv2", // the selection's, customers shared with core
		"refunds": before["refunds"], "events": before["events"], // no mapping's, and usage's
	}, sourceKeys(job.Sources))
	covered := map[string]bool{}
	for _, src := range job.Sources {
		covered[src.Table] = reflect.DeepEqual(src.Coverage.Days, &model.CoveredDays{From: "2026-07-01", Through: "2026-11-30"})
	}
	assert.Equal(t, map[string]bool{"customers": true, "invoices": true, "refunds": false, "events": false}, covered,
		"a snapshot is pinned with its own coverage: the newest's where it is read, the load's where that is kept")
	assert.Len(t, job.Sources, 4, "disputes and payouts, which the load never read, are left out")
	live := f.liveJob(t)
	require.NotNil(t, live)
	assert.Equal(t, job.ID, live.ID)
	assert.Equal(t, before, f.pinned(t), "the load's own snapshots move only once the reload ends")

	// The same request again is the same job; the token can't name another.
	again, err := f.queue(t, "PIN", f.plan(t, "billing"))
	require.NoError(t, err)
	assert.Equal(t, job.ID, again.ID)
	_, err = f.queue(t, "PIN", f.plan(t, "billing", "core"))
	reloadRefused(t, err, model.FoundryReloadTokenReused)
	other := reloadJob("PIN")
	other.ClientToken = new("load-PIN")
	_, err = f.db.QueueFoundryReload(ctx, f.ontology.WorkspaceID, f.ontology.ID, f.loadID, f.plan(t, "billing"), other)
	reloadRefused(t, err, model.FoundryReloadTokenReused)
	_, err = f.db.QueueFoundryReload(ctx, f.ontology.WorkspaceID, f.ontology.ID, f.loadID, f.plan(t, "core"),
		&model.FoundryGraphJob{ID: id26("RL-PIN-2"), RequestedByUserID: new(id26("user-ada"))})
	assert.ErrorIs(t, err, store.ErrConflict, "one live job an ontology")
	assert.Equal(t, 1, f.reloads(t))
}

// Each refusal of the store's, in its words, queues nothing.
func TestQueueFoundryReloadRefusals(t *testing.T) {
	ctx := context.Background()
	t.Run("a job without its id or requester", func(t *testing.T) {
		f := newReloadFixture(t, "RQ")
		_, err := f.db.QueueFoundryReload(ctx, f.ontology.WorkspaceID, f.ontology.ID, f.loadID, f.plan(t, "billing"),
			&model.FoundryGraphJob{ID: id26("RL-RQ")})
		assert.Error(t, err)
		assert.Zero(t, f.reloads(t))
	})
	t.Run("an unknown or deleted load, or another workspace", func(t *testing.T) {
		f := newReloadFixture(t, "NF")
		_, err := f.db.QueueFoundryReload(ctx, f.ontology.WorkspaceID, f.ontology.ID, id26("FJ-nope"), f.plan(t, "billing"), reloadJob("NF"))
		assert.ErrorIs(t, err, store.ErrNotFound)
		_, err = f.db.QueueFoundryReload(ctx, id26("FWS-other"), f.ontology.ID, f.loadID, f.plan(t, "billing"), reloadJob("NF"))
		assert.ErrorIs(t, err, store.ErrNotFound)
		_, err = testDB.Exec(`UPDATE foundry_loads SET status='deleted', deleted_at=NOW(6) WHERE id=?`, f.loadID)
		require.NoError(t, err)
		_, err = f.queue(t, "NF", f.plan(t, "billing"))
		assert.ErrorIs(t, err, store.ErrNotFound)
		assert.Zero(t, f.reloads(t))
	})
	t.Run("a load that isn't current", func(t *testing.T) {
		f := newReloadFixture(t, "NC")
		f.load(t, "NC-2")
		f.loaded(t, "w-NC-2", f.doc)
		_, err := f.queue(t, "NC", f.plan(t, "billing"))
		reloadRefused(t, err, model.FoundryReloadNotCurrent)
		assert.Zero(t, f.reloads(t))
	})
	t.Run("a load neither ready nor partial", func(t *testing.T) {
		f := newReloadFixture(t, "NS")
		_, err := testDB.Exec(`UPDATE foundry_loads SET status='delete_failed' WHERE id=?`, f.loadID)
		require.NoError(t, err)
		_, err = f.queue(t, "NS", f.plan(t, "billing"))
		reloadRefused(t, err, model.FoundryReloadNotServable(model.FoundryLoadDeleteFailed))
		assert.Zero(t, f.reloads(t))
	})
	t.Run("a live job, a staged load being written among them", func(t *testing.T) {
		f := newReloadFixture(t, "LV")
		f.load(t, "LV-2")
		_, err := f.queue(t, "LV", f.plan(t, "billing"))
		assert.ErrorIs(t, err, store.ErrConflict)
		f.finish(t, "w-LV-2", "LV-2", model.FoundryGraphJobFailed)

		staged := f.staged(t, "LV-3")
		_, err = f.queue(t, "LV", f.plan(t, "billing"))
		assert.ErrorIs(t, err, store.ErrConflict, "a staged load being written")
		assert.Zero(t, f.reloads(t))
		f.claimed(t, "w-LV-3", staged)
		assert.Equal(t, model.FoundryGraphJobEnded, f.ended(t, "w-LV-3", staged, model.FoundryGraphJobSucceeded, next("LV-3")))
		require.Equal(t, model.FoundryLoadReady, f.loadStatus(t, staged))
		_, err = f.queue(t, "LV", f.plan(t, "billing"))
		require.NoError(t, err, "a ready staged load waits beside the current one")
	})
	t.Run("a suggested link being added", func(t *testing.T) {
		f := newReloadFixture(t, "HL")
		fill := func(tag, state string, failures int) {
			why := any(nil)
			if state == string(model.FoundryFillNeedsLoad) {
				why = `[{"kind":"type_added","item":"types.Deal"}]`
			}
			_, err := testDB.Exec(`DELETE FROM foundry_heal_fills WHERE load_id=?`, f.loadID)
			require.NoError(t, err)
			_, err = testDB.Exec(`INSERT INTO foundry_heal_fills (id, ontology_id, load_id, fingerprint, from_version_id, to_version_id, state, why, failures)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, id26("HF-"+tag), f.ontology.ID, f.loadID, fingerprint(tag), f.versionID, f.versionID, state, why, failures)
			require.NoError(t, err)
		}
		fill("HL-1", "moving", 0)
		_, err := f.queue(t, "HL", f.plan(t, "billing"))
		reloadRefused(t, err, model.FoundryReloadHealing)
		fill("HL-2", "needs_load", 1)
		_, err = f.queue(t, "HL", f.plan(t, "billing"))
		reloadRefused(t, err, model.FoundryReloadHealing)
		assert.Zero(t, f.reloads(t))
		fill("HL-3", "needs_load", 0)
		_, err = f.queue(t, "HL", f.plan(t, "billing"))
		require.NoError(t, err, "a move that needs a load and never failed changes nothing")
	})
	t.Run("a plan of another version", func(t *testing.T) {
		f := newReloadFixture(t, "ST")
		other := f.draftVersion(t, "ST-2", reloadTOML).ID
		_, err := f.queue(t, "ST", f.planOf(t, other, nil, "billing"))
		assert.ErrorIs(t, err, store.ErrFoundryReloadStale)
		_, err = f.queue(t, "ST", f.planOf(t, other, &other, "billing"))
		assert.ErrorIs(t, err, store.ErrFoundryReloadStale, "a remap from another version than the load's")
		_, err = f.queue(t, "ST", f.planOf(t, other, &f.versionID, "billing"))
		assert.ErrorIs(t, err, store.ErrFoundryReloadStale, "a remap while no version is current")
		assert.Zero(t, f.reloads(t))
	})
	t.Run("a remap into a version that isn't current", func(t *testing.T) {
		f := newReloadFixture(t, "RM")
		current := f.draftVersion(t, "RM-2", reloadTOML)
		later := f.draftVersion(t, "RM-3", reloadTOML)
		_, err := testDB.Exec(`UPDATE foundry_ontologies SET current_version_id=? WHERE id=?`, current.ID, f.ontology.ID)
		require.NoError(t, err)
		_, err = f.queue(t, "RM", f.planOf(t, later.ID, &f.versionID, "billing"))
		reloadRefused(t, err, model.FoundryReloadNotCurrentVersion(current.Version))
		assert.Zero(t, f.reloads(t))
		job, err := f.queue(t, "RM", f.planOf(t, current.ID, &f.versionID, "billing"))
		require.NoError(t, err)
		assert.Equal(t, current.ID, job.VersionID)
		from, remap := job.Reload.RemapFrom()
		assert.True(t, remap)
		assert.Equal(t, f.versionID, from)
	})
	t.Run("the plan's refusal, then no positions, then its sources", func(t *testing.T) {
		f := newReloadFixture(t, "PR")
		plan := f.plan(t, "billing")
		plan.Refused = model.FoundryReloadEnriches(1)
		plan.SourcesRefused = model.FoundryReloadNotGenerated(1)
		_, err := f.queue(t, "PR", plan)
		assert.ErrorIs(t, err, plan.Refused)
		plan.Refused = nil
		_, err = f.queue(t, "PR", plan)
		assert.ErrorIs(t, err, plan.SourcesRefused)
		_, err = testDB.Exec(`DELETE FROM foundry_load_sources WHERE load_id=?`, f.loadID)
		require.NoError(t, err)
		_, err = f.queue(t, "PR", plan)
		reloadRefused(t, err, model.FoundryReloadNoPositions)
		assert.Zero(t, f.reloads(t))
	})
	t.Run("a table the selection reads that was never synced", func(t *testing.T) {
		f := newReloadFixture(t, "NV")
		plan := f.plan(t, "billing")
		plan.Tables = append(plan.Tables, model.FoundryReloadTable{
			FoundryTableRef: model.FoundryTableRef{ConnectorID: f.stripe, Table: "disputes"}, Read: model.FoundryReloadFresh, By: "billing"})
		_, err := f.queue(t, "NV", plan)
		reloadRefused(t, err, model.FoundryReloadNeverSynced("Stripe / disputes", "billing"))
		assert.Zero(t, f.reloads(t))
	})
	t.Run("a table held at a snapshot the load lacks", func(t *testing.T) {
		f := newReloadFixture(t, "PM")
		connectorTable(t, f.ontology.WorkspaceID, f.stripe, "payouts", "PM-pay1")
		plan := f.plan(t, "billing")
		plan.Tables = append(plan.Tables, model.FoundryReloadTable{
			FoundryTableRef: model.FoundryTableRef{ConnectorID: f.stripe, Table: "payouts"}, Read: model.FoundryReloadHeld, By: "core"})
		_, err := f.queue(t, "PM", plan)
		reloadRefused(t, err, model.FoundryReloadPinMissing("Stripe / payouts", "core"))
		assert.Zero(t, f.reloads(t))
	})
	t.Run("a deleted connector", func(t *testing.T) {
		f := newReloadFixture(t, "CD")
		_, err := testDB.Exec(`UPDATE connectors SET deleted_at=NOW(6) WHERE id=?`, f.segment)
		require.NoError(t, err)
		_, err = f.queue(t, "CD", f.plan(t, "billing"))
		reloadRefused(t, err, model.FoundryReloadPinMissing("Segment / events", "usage"))
		_, err = f.queue(t, "CD", f.plan(t, "usage"))
		reloadRefused(t, err, model.FoundryReloadPinMissing("Segment / events", "usage"))
		assert.Zero(t, f.reloads(t))
	})
}

// While a reload is live it is the ontology's one job: a person's load, a
// rebuild and an owed refresh wait for it, and set-current keeps the load
// where it is, as the reload writes at its version.
func TestFoundryReloadHoldsOtherWork(t *testing.T) {
	ctx := context.Background()
	f := newReloadFixture(t, "HW")
	ws, o := f.ontology.WorkspaceID, f.ontology.ID
	job, err := f.queue(t, "HW", f.plan(t, "billing"))
	require.NoError(t, err)

	f.version(t, "HW-2")
	assert.ErrorIs(t, f.db.CreateFoundryLoad(ctx, loadJob(f.ontology, "HW-2")), store.ErrConflict)
	rebuilt, err := f.db.QueueFoundryRebuild(ctx, ws, o, time.Now().Add(time.Hour), &model.FoundryGraphJob{ID: id26("RB-HW")})
	require.NoError(t, err)
	assert.Equal(t, store.FoundryRebuildBusy, rebuilt)
	_, err = testDB.Exec(`UPDATE foundry_ontologies SET refresh_due_at=NOW(6) - INTERVAL 1 MINUTE WHERE id=?`, o)
	require.NoError(t, err)
	queued, err := f.db.QueueFoundryRefresh(ctx, ws, o, &model.FoundryGraphJob{ID: id26("RF-HW"), Kind: model.FoundryGraphJobApply})
	require.NoError(t, err)
	assert.False(t, queued)
	assert.NotNil(t, f.ontologyNow(t).RefreshDueAt, "the refresh stays owed")

	split := f.draftVersion(t, "HW-3", reloadTOML)
	move, err := f.db.SetCurrentOntologyVersion(ctx, ws, o, split.ID, f.ontologyNow(t).CurrentVersionID, new(id26("user-ada")))
	require.NoError(t, err)
	require.NotNil(t, move)
	assert.Equal(t, model.FoundryLoadKept{Why: model.FoundryLoadKeptReloading, LoadStatus: model.FoundryLoadReady}, move.Outcome)
	load, err := f.db.GetFoundryLoad(ctx, o, f.loadID)
	require.NoError(t, err)
	assert.Equal(t, f.versionID, load.VersionID)
	assert.Empty(t, markerOf(t, f.loadID))
	live := f.liveJob(t)
	require.NotNil(t, live)
	assert.Equal(t, job.ID, live.ID)
	assert.Equal(t, f.versionID, live.VersionID, "the reload still writes at the version it was queued for")

	other := f.draftVersion(t, "HW-4", reloadTOML)
	current := f.ontologyNow(t).CurrentVersionID
	_, err = f.db.SetCurrentOntologyVersionFilling(ctx, ws, o, other.ID, current, fingerprint("HW"), &model.FoundryGraphJob{ID: id26("RS-HW")})
	var fillRefusal *store.FillRefusal
	require.ErrorAs(t, err, &fillRefusal)
	assert.Equal(t, current, f.ontologyNow(t).CurrentVersionID, "a refused press makes nothing current")
}

// MarkFoundryGraphJobTouched records the first attempt that sends an Ingest,
// while its worker holds the lease.
func TestMarkFoundryGraphJobTouched(t *testing.T) {
	ctx := context.Background()
	f := newReloadFixture(t, "TC")
	job := f.queued(t, "TC", "billing")
	assert.ErrorIs(t, f.db.MarkFoundryGraphJobTouched(ctx, job.ID, "w-other"), store.ErrNotFound)
	assert.Nil(t, f.liveJob(t).GraphTouchedAt)
	require.NoError(t, f.db.MarkFoundryGraphJobTouched(ctx, job.ID, f.worker))
	first := f.liveJob(t).GraphTouchedAt
	require.NotNil(t, first)
	time.Sleep(5 * time.Millisecond)
	require.NoError(t, f.db.MarkFoundryGraphJobTouched(ctx, job.ID, f.worker), "a second mark matches its row")
	assert.Equal(t, *first, *f.liveJob(t).GraphTouchedAt, "the first time stays")
	assert.ErrorIs(t, f.db.MarkFoundryGraphJobTouched(ctx, id26("RL-none"), f.worker), store.ErrNotFound)
}

// A reload's end: one that succeeded records what it pinned as the load's
// snapshots; one that failed after it sent an Ingest queues a full refresh
// whatever the refresh setting, one that failed before queues nothing.
func TestFinishFoundryReload(t *testing.T) {
	ctx := context.Background()
	t.Run("records its snapshots once it succeeded", func(t *testing.T) {
		f := newReloadFixture(t, "FS")
		f.synced(t, f.stripe, "invoices", "FS-inv2")
		f.synced(t, f.segment, "events", "FS-eve2")
		before := f.pinned(t)
		job := f.queued(t, "FS", "billing")
		require.NoError(t, f.db.MarkFoundryGraphJobTouched(ctx, job.ID, f.worker))
		assert.Equal(t, model.FoundryGraphJobEnded, f.end(t, job, "FS", model.FoundryGraphJobOutcome{
			Status: model.FoundryGraphJobSucceeded, IngestDone: true,
		}))
		after := f.pinned(t)
		assert.Equal(t, "FS-inv2", after["invoices"])
		assert.Equal(t, before["events"], after["events"], "usage stays at the snapshot the load held")
		load, err := f.db.GetFoundryLoad(ctx, f.ontology.ID, f.loadID)
		require.NoError(t, err)
		assert.Equal(t, model.FoundryLoadReady, load.Status)
		assert.NotNil(t, load.AppliedAt)
		assert.Equal(t, f.loadID, *f.ontologyNow(t).CurrentLoadID, "a reload writes no new load")
		assert.Nil(t, f.liveJob(t))
	})
	t.Run("a person's spend is no set's", func(t *testing.T) {
		f := newReloadFixture(t, "FB")
		spent := func() (usd int64) {
			require.NoError(t, testDB.QueryRow(`SELECT COALESCE(SUM(usd_micros), 0) FROM foundry_document_set_spend WHERE workspace_id=?`,
				f.ontology.WorkspaceID).Scan(&usd))
			return usd
		}
		before := spent()
		require.Positive(t, before, "the fixture's load, which no person started, spent from the set")
		job := f.queued(t, "FB", "usage")
		require.NoError(t, f.db.RecordFoundryDocumentExtraction(ctx, job.ID, f.worker, extracted(f.doc), false))
		assert.Equal(t, before, spent(), "a reload is a person's: its spend counts against no set's allowance")
	})
	t.Run("one that failed untouched queues nothing", func(t *testing.T) {
		f := newReloadFixture(t, "FU")
		before := f.pinned(t)
		job := f.queued(t, "FU", "billing")
		assert.Equal(t, model.FoundryGraphJobEnded, f.end(t, job, "FU", model.FoundryGraphJobOutcome{
			Status: model.FoundryGraphJobFailed, GraphUntouched: true, Error: "the database refused the read",
		}))
		assert.Nil(t, f.liveJob(t))
		assert.Equal(t, before, f.pinned(t))
		rows := f.subgraphs(t, f.loadID, f.reads(f.versionID))
		failed, ok := rows["billing"].Status.(model.SubgraphFailed)
		require.True(t, ok, "%#v", rows["billing"].Status)
		assert.Equal(t, job.ID, failed.JobID)
		assert.Equal(t, "the database refused the read", failed.Error)
		assert.Nil(t, failed.RefreshLoadID)
	})
	t.Run("one that failed touched queues a full refresh, refresh off or not", func(t *testing.T) {
		f := newReloadFixture(t, "FT")
		require.NoError(t, f.db.SetFoundryOntologyAutoRefresh(ctx, f.ontology.WorkspaceID, f.ontology.ID, false))
		job := f.queued(t, "FT", "billing")
		require.NoError(t, f.db.MarkFoundryGraphJobTouched(ctx, job.ID, f.worker))
		_, err := f.db.FinishFoundryGraphJob(ctx, job.ID, f.worker, model.FoundryGraphJobOutcome{Status: model.FoundryGraphJobFailed, Next: next("FT")})
		assert.Error(t, err, "it needs the refresh's id")
		assert.Equal(t, job.ID, f.liveJob(t).ID, "nothing was written")

		n := next("FT")
		n.RefreshID = id26("RF-FT")
		_, err = f.db.FinishFoundryGraphJob(ctx, job.ID, f.worker, model.FoundryGraphJobOutcome{Status: model.FoundryGraphJobFailed, Next: n})
		require.NoError(t, err)
		refresh := f.liveJob(t)
		require.NotNil(t, refresh)
		assert.Equal(t, model.FoundryGraphJobLoad, refresh.Kind)
		assert.Equal(t, id26("RF-FT"), refresh.LoadID)
		assert.Equal(t, model.FoundryReloadRefreshToken(job.ID), *refresh.ClientToken)
		load, err := f.db.GetFoundryLoad(ctx, f.ontology.ID, refresh.LoadID)
		require.NoError(t, err)
		assert.Equal(t, model.FoundryLoadByRefresh, load.Origin)
		assert.Equal(t, f.loadID, *f.ontologyNow(t).CurrentLoadID, "the reloaded load stays current until the refresh replaces it")

		rows := f.subgraphs(t, f.loadID, f.reads(f.versionID))
		failed, ok := rows["billing"].Status.(model.SubgraphFailed)
		require.True(t, ok, "%#v", rows["billing"].Status)
		require.NotNil(t, failed.RefreshLoadID)
		assert.Equal(t, id26("RF-FT"), *failed.RefreshLoadID)
		_, ok = rows["core"].Status.(model.SubgraphReady)
		assert.True(t, ok, "core, outside the selection, reads as the load wrote it: %#v", rows["core"].Status)
	})
	t.Run("untouched is only a reload's failure before Ingest", func(t *testing.T) {
		f := newReloadFixture(t, "FV")
		job := f.queued(t, "FV", "billing")
		for _, outcome := range []model.FoundryGraphJobOutcome{
			{Status: model.FoundryGraphJobSucceeded, GraphUntouched: true},
			{Status: model.FoundryGraphJobFailed, GraphUntouched: true, IngestDone: true},
			{Status: model.FoundryGraphJobFailed, GraphUntouched: true, RetryAt: new(time.Now())},
		} {
			outcome.Next = next("FV")
			_, err := f.db.FinishFoundryGraphJob(ctx, job.ID, f.worker, outcome)
			assert.Error(t, err, "%+v", outcome)
		}
		assert.Equal(t, job.ID, f.liveJob(t).ID)

		g := newReloadFixture(t, "FW")
		g.load(t, "FW-2")
		load := g.claimed(t, "w-FW-2", id26("FJ-FW-2"))
		_, err := g.db.FinishFoundryGraphJob(ctx, load.ID, "w-FW-2", model.FoundryGraphJobOutcome{
			Status: model.FoundryGraphJobFailed, GraphUntouched: true, Next: next("FW"),
		})
		assert.Error(t, err, "a load job is never untouched")
	})
	t.Run("a retry after Ingest resumes at the documents", func(t *testing.T) {
		f := newReloadFixture(t, "FR")
		job := f.queued(t, "FR", "billing")
		assert.Equal(t, model.FoundryGraphJobRetried, f.end(t, job, "FR", model.FoundryGraphJobOutcome{
			Status: model.FoundryGraphJobFailed, IngestDone: true, RetryAt: new(time.Now()),
		}))
		live := f.liveJob(t)
		assert.Equal(t, model.FoundryGraphJobQueued, live.Status)
		assert.Equal(t, model.FoundryGraphJobDocuments, live.Phase)
	})
	t.Run("documents that joined meanwhile are read before it ends", func(t *testing.T) {
		f := newReloadFixture(t, "FM")
		job := f.queued(t, "FM", "usage")
		arrived := f.uploaded(t, "FM-new")
		assert.Equal(t, model.FoundryGraphJobMerged, f.end(t, job, "FM", model.FoundryGraphJobOutcome{
			Status: model.FoundryGraphJobSucceeded, IngestDone: true,
		}))
		again := f.claimed(t, f.worker, job.ID)
		assert.Equal(t, model.FoundryGraphJobDocuments, again.Phase)
		require.NoError(t, f.db.RecordFoundryDocumentExtraction(ctx, again.ID, f.worker, extracted(arrived), false))
		assert.Equal(t, model.FoundryGraphJobEnded, f.end(t, again, "FM-2", model.FoundryGraphJobOutcome{Status: model.FoundryGraphJobSucceeded}))
		assert.Nil(t, f.liveJob(t), "nothing is left waiting")
	})
}

// A load set-current moved in place has a move row naming the version its
// marker records; a reload's fold moves the marker to the load's row, and
// its job drops the row (or ReconcileFoundryLoadMarker does, when the drop
// was lost).
func TestFoundryReloadFoldDropsTheMove(t *testing.T) {
	ctx := context.Background()
	t.Run("the reload's job drops the row", func(t *testing.T) {
		f := newReloadFixture(t, "FD")
		moved := f.draftVersion(t, "FD-2", reloadTOML).ID
		f.movedInPlace(t, f.loadID, moved)
		require.Equal(t, f.versionID, markerOf(t, f.loadID))
		job, err := f.queue(t, "FD", f.planOf(t, moved, nil, "billing"))
		require.NoError(t, err)
		f.claimed(t, f.worker, job.ID)
		assert.ErrorIs(t, f.db.DropFoundryLoadMove(ctx, job.ID, "w-other", f.loadID), store.ErrNotFound)
		assert.Error(t, f.db.DropFoundryLoadMove(ctx, job.ID, f.worker, id26("FJ-other")))
		assert.Equal(t, f.versionID, markerOf(t, f.loadID), "nothing was dropped")
		require.NoError(t, f.db.DropFoundryLoadMove(ctx, job.ID, f.worker, f.loadID))
		assert.Empty(t, markerOf(t, f.loadID))
		require.NoError(t, f.db.DropFoundryLoadMove(ctx, job.ID, f.worker, f.loadID), "no row, nothing to drop")
	})
	t.Run("reconciling a marker that agrees with the load's row", func(t *testing.T) {
		f := newReloadFixture(t, "FR")
		v1, err := f.db.GetOntologyVersion(ctx, f.ontology.ID, f.versionID)
		require.NoError(t, err)
		moved := f.draftVersion(t, "FR-2", reloadTOML)
		f.movedInPlace(t, f.loadID, moved.ID)
		reconciled, err := f.db.ReconcileFoundryLoadMarker(ctx, f.loadID, string(v1.LoadLabel()))
		require.NoError(t, err)
		assert.False(t, reconciled, "a marker at the row's version records is what the row says")
		assert.Equal(t, f.versionID, markerOf(t, f.loadID))
		reconciled, err = f.db.ReconcileFoundryLoadMarker(ctx, f.loadID, string(moved.LoadLabel()))
		require.NoError(t, err)
		assert.True(t, reconciled, "a fold whose drop was lost")
		assert.Empty(t, markerOf(t, f.loadID))
		reconciled, err = f.db.ReconcileFoundryLoadMarker(ctx, f.loadID, string(moved.LoadLabel()))
		require.NoError(t, err)
		assert.False(t, reconciled)
	})
}

// The sweep keeps the snapshots a split ontology's current load holds,
// which a reload reads for the subgraphs it leaves, until the load moves on
// from them, their connector goes or the load's version declares none.
func TestListReplacedSnapshotsKeepsPins(t *testing.T) {
	ctx := context.Background()
	t.Run("keeps a held snapshot until the pin moves", func(t *testing.T) {
		f := newReloadFixture(t, "SW")
		f.synced(t, f.stripe, "invoices", "SW-inv2")
		f.synced(t, f.stripe, "invoices", "SW-inv3")
		assert.Equal(t, []string{"SW-inv2"}, replacedKeys(t, f.db), "the load's own snapshot is kept two syncs on")
		job := f.queued(t, "SW", "billing")
		f.end(t, job, "SW", model.FoundryGraphJobOutcome{Status: model.FoundryGraphJobSucceeded, IngestDone: true})
		assert.Equal(t, []string{"SW-inv1", "SW-inv2"}, replacedKeys(t, f.db))
	})
	t.Run("drops it once the connector goes", func(t *testing.T) {
		f := newReloadFixture(t, "SC")
		f.synced(t, f.segment, "events", "SC-eve2")
		assert.Empty(t, replacedKeys(t, f.db))
		_, err := testDB.Exec(`UPDATE connectors SET deleted_at=NOW(6) WHERE id=?`, f.segment)
		require.NoError(t, err)
		assert.Equal(t, []string{"SC-eve1"}, replacedKeys(t, f.db))
	})
	t.Run("drops it when the version declares no subgraphs", func(t *testing.T) {
		f := newReloadFixture(t, "SV")
		f.synced(t, f.segment, "events", "SV-eve2")
		_, err := testDB.Exec(`UPDATE foundry_ontology_versions SET subgraphs=NULL WHERE id=?`, f.versionID)
		require.NoError(t, err)
		assert.Equal(t, []string{"SV-eve1"}, replacedKeys(t, f.db))
	})
	t.Run("drops it when the load isn't current", func(t *testing.T) {
		f := newReloadFixture(t, "SN")
		f.synced(t, f.segment, "events", "SN-eve2")
		f.load(t, "SN-2")
		f.loaded(t, "w-SN-2", f.doc)
		assert.Equal(t, []string{"SN-eve1"}, replacedKeys(t, f.db))
	})
	t.Run("a page of kept snapshots doesn't hold back one to sweep", func(t *testing.T) {
		f := newReloadFixture(t, "SP")
		const kept = 600
		var pins, replaced []string
		var pinArgs, replacedArgs []any
		for i := range kept {
			key := fmt.Sprintf("SP-k%03d", i)
			pins = append(pins, "(?, ?, ?, ?, ?, 1)")
			pinArgs = append(pinArgs, f.loadID, f.stripe, fmt.Sprintf("t%03d", i), key, id26("CS-SP"))
			replaced = append(replaced, "(?, ?, ?, ?, NOW(6) - INTERVAL 3 HOUR)")
			replacedArgs = append(replacedArgs, id26(fmt.Sprintf("RP-SP-%03d", i)), f.ontology.WorkspaceID, f.stripe, key)
		}
		_, err := testDB.ExecContext(ctx, `INSERT INTO foundry_load_sources (load_id, connector_id, table_name, s3_key, sync_id, change_seq) VALUES `+
			strings.Join(pins, ", "), pinArgs...)
		require.NoError(t, err)
		_, err = testDB.ExecContext(ctx, `INSERT INTO connector_replaced_snapshots (id, workspace_id, connector_id, s3_key, replaced_at) VALUES `+
			strings.Join(replaced, ", "), replacedArgs...)
		require.NoError(t, err)
		f.synced(t, f.segment, "events", "SP-eve2")
		_, err = testDB.Exec(`UPDATE connectors SET deleted_at=NOW(6) WHERE id=?`, f.segment)
		require.NoError(t, err)
		assert.Equal(t, []string{"SP-eve1"}, replacedKeys(t, f.db), "the 600 kept ahead of it don't fill the page")

		// Each call looks at one page and says where it stopped; the 600
		// were all replaced at one instant, so their ids carry the cursor.
		before := time.Now().Add(time.Minute)
		listed, next, err := f.db.ListReplacedSnapshots(ctx, before, model.ReplacedSnapshotCursor{}, 250)
		require.NoError(t, err)
		assert.Empty(t, listed)
		assert.Equal(t, id26("RP-SP-249"), next.ID)
		listed, next, err = f.db.ListReplacedSnapshots(ctx, before, next, 250)
		require.NoError(t, err)
		assert.Empty(t, listed)
		assert.Equal(t, id26("RP-SP-499"), next.ID)
		listed, next, err = f.db.ListReplacedSnapshots(ctx, before, next, 250)
		require.NoError(t, err)
		require.Len(t, listed, 1)
		assert.Equal(t, "SP-eve1", listed[0].S3Key)
		assert.Zero(t, next, "a short page is the pass's last, so the next starts over")
		// A pass that ends on a full page finds nothing more, then starts over.
		_, next, err = f.db.ListReplacedSnapshots(ctx, before, model.ReplacedSnapshotCursor{}, 601)
		require.NoError(t, err)
		assert.Equal(t, listed[0].ID, next.ID)
		listed, next, err = f.db.ListReplacedSnapshots(ctx, before, next, 601)
		require.NoError(t, err)
		assert.Empty(t, listed)
		assert.Zero(t, next)
	})
	t.Run("another connector's pin at the same key keeps nothing", func(t *testing.T) {
		f := newReloadFixture(t, "SO")
		_, err := testDB.Exec(`INSERT INTO connector_replaced_snapshots (id, workspace_id, connector_id, s3_key, replaced_at)
VALUES (?, ?, ?, 'SO-eve1', NOW(6) - INTERVAL 2 HOUR)`, id26("RP-SO"), f.ontology.WorkspaceID, f.stripe)
		require.NoError(t, err)
		assert.Equal(t, []string{"SO-eve1"}, replacedKeys(t, f.db))
	})
}

// insertRows inserts rows into table's columns, 500 a statement.
func insertRows(t *testing.T, table, columns string, rows [][]any) {
	t.Helper()
	for chunk := range slices.Chunk(rows, 500) {
		row := "(" + strings.TrimSuffix(strings.Repeat("?, ", len(chunk[0])), ", ") + ")"
		var args []any
		for _, r := range chunk {
			args = append(args, r...)
		}
		_, err := testDB.Exec("INSERT INTO "+table+" ("+columns+") VALUES "+strings.TrimSuffix(strings.Repeat(row+", ", len(chunk)), ", "), args...)
		require.NoError(t, err)
	}
}

// snapshotFleet is a deployment for the sweep: workspaces of ontologies
// each, every ontology with a current load of tables tables and every split
// one of them split (0 for none), and replaced snapshots, two hours old. Of
// pinned of those, the oldest, each is one a split ontology's load holds.
type snapshotFleet struct{ workspaces, ontologies, split, tables, replaced, pinned int }

func (f snapshotFleet) seed(t *testing.T) {
	t.Helper()
	truncateAll(t)
	t.Cleanup(func() { truncateAll(t) })
	var connectors, ontologies, versions, loads, sources, replaced [][]any
	var held [][3]string
	at := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Microsecond)
	for w := range f.workspaces {
		ws, c := id26(fmt.Sprintf("SF-WS-%05d", w)), id26(fmt.Sprintf("SF-CN-%05d", w))
		connectors = append(connectors, []any{c, ws, "stripe", "Stripe", "{}", "sealed", "k1", "…1234"})
		for i := range f.ontologies {
			n := w*f.ontologies + i
			tag := fmt.Sprintf("%06d", n)
			o, v, l := id26("SF-ON-"+tag), id26("SF-VE-"+tag), id26("SF-LO-"+tag)
			split := f.split > 0 && n%f.split == 0
			var subgraphs any
			if split {
				subgraphs = `[{"name": "core"}]`
			}
			ontologies = append(ontologies, []any{o, ws, "Sales", id26("SF-PR"), id26("SF-TE-" + tag), l, tag, 1})
			versions = append(versions, []any{v, ws, o, 1, "agent_bundle", "{}", "generated", subgraphs})
			loads = append(loads, []any{l, ws, o, v, "ready", at})
			for table := range f.tables {
				key := fmt.Sprintf("ws/%s/connectors/%s/table-%03d/%s.jsonl.gz", ws, c, table, tag)
				sources = append(sources, []any{l, c, fmt.Sprintf("table-%03d", table), key, id26("SF-SYNC"), 1})
				if split {
					held = append(held, [3]string{ws, c, key})
				}
			}
		}
	}
	require.GreaterOrEqual(t, len(held), f.pinned, "the split ontologies' loads hold too few snapshots")
	for i := range f.replaced {
		w := i % f.workspaces
		ws, c := id26(fmt.Sprintf("SF-WS-%05d", w)), id26(fmt.Sprintf("SF-CN-%05d", w))
		key := fmt.Sprintf("ws/%s/connectors/%s/gone/%06d.jsonl.gz", ws, c, i)
		if i < f.pinned {
			ws, c, key = held[i][0], held[i][1], held[i][2]
		}
		replaced = append(replaced, []any{id26(fmt.Sprintf("SF-RE-%06d", i)), ws, c, key, at.Add(time.Duration(i) * time.Millisecond)})
	}
	insertRows(t, "connectors", "id, workspace_id, kind, name, config, secret_ciphertext, secret_key_id, secret_hint", connectors)
	insertRows(t, "foundry_ontologies", "id, workspace_id, name, project_id, tenant_id, current_load_id, client_token, live_key", ontologies)
	insertRows(t, "foundry_ontology_versions", "id, workspace_id, ontology_id, version, format, definition, source, subgraphs", versions)
	insertRows(t, "foundry_loads", "id, workspace_id, ontology_id, version_id, status, finished_at", loads)
	insertRows(t, "foundry_load_sources", "load_id, connector_id, table_name, s3_key, sync_id, change_seq", sources)
	insertRows(t, "connector_replaced_snapshots", "id, workspace_id, connector_id, s3_key, replaced_at", replaced)
	_, err := testDB.Exec(`ANALYZE TABLE connectors, foundry_ontologies, foundry_ontology_versions, foundry_loads, foundry_load_sources, connector_replaced_snapshots`)
	require.NoError(t, err)
}

// oneConnStore is a store over a single connection to the test schema, and
// that connection, whose session status counts what the store's reads cost.
func oneConnStore(t *testing.T) (store.Store, *sql.DB) {
	t.Helper()
	conn, err := openWithRetry(testDSN, 1, 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	conn.SetMaxOpenConns(1)
	return store.NewMySQL(conn, hostWorkspaces{}), conn
}

// rowsRead is how many rows and index entries MySQL read for fn on conn.
func rowsRead(t *testing.T, conn *sql.DB, fn func()) int {
	t.Helper()
	count := func() (n int) {
		rows, err := conn.Query(`SHOW SESSION STATUS LIKE 'Handler_read%'`)
		require.NoError(t, err)
		defer rows.Close()
		for rows.Next() {
			var name string
			var v int
			require.NoError(t, rows.Scan(&name, &v))
			n += v
		}
		require.NoError(t, rows.Err())
		return n
	}
	was := count()
	fn()
	return count() - was
}

// A page of the sweep reads the ontologies of its workspaces once by key,
// split or not: never every ontology for each snapshot, which a sweep every
// minute on every replica can't afford.
func TestListReplacedSnapshotsGoesByKey(t *testing.T) {
	ctx := context.Background()
	const page = 200
	for name, test := range map[string]struct {
		fleet snapshotFleet
		// most is the most rows a page may read, and sweepable how many of
		// the first page's snapshots it lists.
		most, sweepable int
	}{
		// The page and an entry past it, then an ontology, its load and its
		// version each: no source. Then an ontology, its current load and the
		// loads since it, for those that failed.
		"no ontology is split": {snapshotFleet{workspaces: 20, ontologies: 40, tables: 5, replaced: 400}, 6_000, page},
		// Beside those, five sources of each of the 200 split ontologies.
		"a page of kept snapshots": {snapshotFleet{workspaces: 20, ontologies: 40, split: 4, tables: 5, replaced: 400, pinned: 300}, 6_000, 0},
		// However many wait behind the page, it reads none of them.
		"a long list": {snapshotFleet{workspaces: 1, ontologies: 1, tables: 5, replaced: 5_000}, 1_000, page},
		// Only the page's workspaces' ontologies are read.
		"ontologies of other workspaces": {snapshotFleet{workspaces: 800, ontologies: 1, split: 4, tables: 5, replaced: 200}, 3_500, page},
	} {
		t.Run(name, func(t *testing.T) {
			test.fleet.seed(t)
			db, conn := oneConnStore(t)
			read := rowsRead(t, conn, func() {
				replaced, _, err := db.ListReplacedSnapshots(ctx, time.Now(), model.ReplacedSnapshotCursor{}, page)
				require.NoError(t, err)
				assert.Len(t, replaced, test.sweepable)
			})
			t.Logf("read %d rows", read)
			assert.LessOrEqual(t, read, test.most)
			assert.Len(t, replacedKeys(t, db), test.fleet.replaced-test.fleet.pinned, "a whole pass lists every one no load holds")
		})
	}
}

// Where each subgraph of the current load stands.
func TestListFoundryLoadSubgraphs(t *testing.T) {
	ctx := context.Background()
	t.Run("reads the load's jobs and snapshots", func(t *testing.T) {
		f := newReloadFixture(t, "LS")
		rows := f.subgraphs(t, f.loadID, f.reads(f.versionID))
		require.Len(t, rows, 3)
		for _, name := range []string{"billing", "core", "usage"} {
			ready, ok := rows[name].Status.(model.SubgraphReady)
			require.True(t, ok, "%s: %#v", name, rows[name].Status)
			assert.Equal(t, f.loadID, ready.JobID, "the load's own job wrote %s", name)
			assert.Equal(t, model.FoundryGraphJobLoad, ready.Kind)
			assert.False(t, ready.LoadedAt.IsZero())
			assert.Zero(t, rows[name].TablesBehind)
			assert.Nil(t, rows[name].Blocked)
		}
		assert.Equal(t, 2, rows["billing"].Tables)
		assert.Equal(t, []string{"core"}, rows["billing"].SharedWith)

		f.synced(t, f.stripe, "customers", "LS-cus2")
		f.synced(t, f.stripe, "invoices", "LS-inv2")
		rows = f.subgraphs(t, f.loadID, f.reads(f.versionID))
		assert.Equal(t, 2, rows["billing"].TablesBehind)
		assert.Equal(t, 1, rows["core"].TablesBehind)
		assert.Zero(t, rows["usage"].TablesBehind)

		job, err := f.queue(t, "LS", f.plan(t, "billing"))
		require.NoError(t, err)
		rows = f.subgraphs(t, f.loadID, f.reads(f.versionID))
		assert.Equal(t, model.SubgraphReloading{JobID: job.ID, Kind: model.FoundryGraphJobReload}, rows["billing"].Status)
		_, ok := rows["core"].Status.(model.SubgraphReady)
		assert.True(t, ok, "a reload of billing leaves core's status as it was: %#v", rows["core"].Status)

		f.claimed(t, f.worker, job.ID)
		f.end(t, job, "LS", model.FoundryGraphJobOutcome{Status: model.FoundryGraphJobSucceeded, IngestDone: true,
			Report: json.RawMessage(`{"ingest":{"settled":{"unsettled":3}}}`)})
		rows = f.subgraphs(t, f.loadID, f.reads(f.versionID))
		ready, ok := rows["billing"].Status.(model.SubgraphReady)
		require.True(t, ok, "%#v", rows["billing"].Status)
		assert.Equal(t, job.ID, ready.JobID)
		assert.Equal(t, model.FoundryGraphJobReload, ready.Kind)
		assert.Equal(t, uint64(3), rows["billing"].Unsettled)
		assert.Zero(t, rows["billing"].TablesBehind)
		assert.Zero(t, rows["core"].TablesBehind, "core's customers came with billing's")
		ready, ok = rows["core"].Status.(model.SubgraphReady)
		require.True(t, ok, "%#v", rows["core"].Status)
		assert.Equal(t, f.loadID, ready.JobID, "core's newest writer is still the load")
		assert.Zero(t, rows["core"].Unsettled)
	})
	t.Run("reads each subgraph's newest reload, however many of others came since", func(t *testing.T) {
		f := newReloadFixture(t, "LM")
		core := f.queued(t, "LM-core", "core")
		f.end(t, core, "LM-core", model.FoundryGraphJobOutcome{Status: model.FoundryGraphJobSucceeded, IngestDone: true,
			Report: json.RawMessage(`{"ingest":{"settled":{"unsettled":2}},"extract":{"status":"done"}}`)})
		var last *model.FoundryGraphJob
		for i := range 12 {
			// Letters, as id26 pads with zeros: LM-1 and LM-10 would be one id.
			tag := fmt.Sprintf("LM-%c", 'a'+i)
			last = f.queued(t, tag, "billing")
			outcome := model.FoundryGraphJobOutcome{Status: model.FoundryGraphJobSucceeded, IngestDone: true}
			if i%3 == 0 {
				outcome = model.FoundryGraphJobOutcome{Status: model.FoundryGraphJobFailed, GraphUntouched: true}
			}
			f.end(t, last, tag, outcome)
			require.Nil(t, f.liveJob(t), "%s left a job", tag)
		}
		last = f.queued(t, "LM-last", "billing")
		f.end(t, last, "LM-last", model.FoundryGraphJobOutcome{Status: model.FoundryGraphJobSucceeded, IngestDone: true,
			Report: json.RawMessage(`{"ingest":{"settled":{"unsettled":"many"}}}`)})
		rows := f.subgraphs(t, f.loadID, f.reads(f.versionID))
		ready, ok := rows["core"].Status.(model.SubgraphReady)
		require.True(t, ok, "%#v", rows["core"].Status)
		assert.Equal(t, core.ID, ready.JobID, "core's own reload, past every one of billing's")
		assert.Equal(t, uint64(2), rows["core"].Unsettled)
		ready, ok = rows["billing"].Status.(model.SubgraphReady)
		require.True(t, ok, "%#v", rows["billing"].Status)
		assert.Equal(t, last.ID, ready.JobID)
		assert.Zero(t, rows["billing"].Unsettled, "a count that isn't one reads as none")
		ready, ok = rows["usage"].Status.(model.SubgraphReady)
		require.True(t, ok, "%#v", rows["usage"].Status)
		assert.Equal(t, f.loadID, ready.JobID, "never reloaded: the load's own job")
	})
	t.Run("counts the documents its routes wait for", func(t *testing.T) {
		f := newReloadFixture(t, "LW")
		_, err := testDB.Exec(`INSERT INTO foundry_load_resends (load_id, document_id, reason) VALUES (?, ?, ?)`,
			f.loadID, f.doc, model.FoundryResendRemap)
		require.NoError(t, err)
		rows := f.subgraphs(t, f.loadID, f.reads(f.versionID))
		partial, ok := rows["usage"].Status.(model.SubgraphPartial)
		require.True(t, ok, "a document a remap owes a read again waits: %#v", rows["usage"].Status)
		assert.Equal(t, f.loadID, partial.JobID)
		assert.Equal(t, 1, partial.Waiting)
		assert.Equal(t, 1, rows["usage"].DocumentsWaiting)
		assert.Zero(t, rows["billing"].DocumentsWaiting, "billing's routes read no set")

		f.uploaded(t, "LW-new")
		rows = f.subgraphs(t, f.loadID, f.reads(f.versionID))
		assert.Equal(t, 2, rows["usage"].DocumentsWaiting, "and so does one never read")
		reads := f.reads(f.versionID)
		reads.Subgraphs[1].AllSets = true
		assert.Equal(t, 2, f.subgraphs(t, f.loadID, reads)["core"].DocumentsWaiting, "a subgraph reading every set waits for them all")
	})
	t.Run("says why none can be reloaded", func(t *testing.T) {
		f := newReloadFixture(t, "LB")
		reads := f.reads(f.versionID)
		reads.Blocked = "This version maps a file that is gone."
		for _, row := range f.subgraphs(t, f.loadID, reads) {
			require.NotNil(t, row.Blocked)
			assert.Equal(t, reads.Blocked, *row.Blocked)
		}
		_, err := testDB.Exec(`DELETE FROM foundry_load_sources WHERE load_id=?`, f.loadID)
		require.NoError(t, err)
		for _, row := range f.subgraphs(t, f.loadID, f.reads(f.versionID)) {
			require.NotNil(t, row.Blocked)
			assert.Equal(t, model.FoundryReloadNoPositions.Message, *row.Blocked)
		}
	})
	t.Run("a version that declares none, or another version's reads", func(t *testing.T) {
		f := newReloadFixture(t, "LN")
		assert.Empty(t, f.subgraphs(t, f.loadID, model.FoundryReloadReads{VersionID: f.versionID}))
		load, err := f.db.GetFoundryLoad(ctx, f.ontology.ID, f.loadID)
		require.NoError(t, err)
		_, err = f.db.ListFoundryLoadSubgraphs(ctx, f.ontologyNow(t), load, f.reads(id26("FV-other")))
		assert.Error(t, err)
	})
	t.Run("a staged load made current reads from its own jobs", func(t *testing.T) {
		f := newReloadFixture(t, "LG")
		staged := f.draftVersion(t, "LG-2", reloadTOML)
		job := stagedJob(f.ontology, "LG-2")
		job.VersionID = staged.ID
		require.NoError(t, f.db.CreateFoundryLoad(ctx, job))
		f.claimed(t, "w-LG-2", job.ID)
		require.NoError(t, f.db.SetFoundryGraphJobSources(ctx, job.ID, "w-LG-2", f.newest(t)))
		require.NoError(t, f.db.RecordFoundryDocumentExtraction(ctx, job.ID, "w-LG-2", extracted(f.doc), false))
		_, err := f.db.FinishFoundryGraphJob(ctx, job.ID, "w-LG-2", model.FoundryGraphJobOutcome{
			Status: model.FoundryGraphJobSucceeded, IngestDone: true, Next: next("LG-2"),
		})
		require.NoError(t, err)
		_, err = f.db.SetCurrentFoundryLoad(ctx, f.ontology.WorkspaceID, f.ontology.ID, job.LoadID, extractJob("LG"), resendJob("LG"), noBudget)
		require.NoError(t, err)
		require.Equal(t, job.LoadID, *f.ontologyNow(t).CurrentLoadID)
		for name, row := range f.subgraphs(t, job.LoadID, f.reads(staged.ID)) {
			ready, ok := row.Status.(model.SubgraphReady)
			require.True(t, ok, "%s: %#v", name, row.Status)
			assert.Equal(t, job.ID, ready.JobID)
			assert.Nil(t, row.Blocked)
		}
	})
}

// What a remap owes a read again is an extract's to read, never a resend's:
// the owed rows queue no resend, and an extract the ontology owes counts them.
func TestFoundryRemapRowsAreRead(t *testing.T) {
	t.Run("a resend leaves them", func(t *testing.T) {
		f := newReloadFixture(t, "RX")
		_, err := testDB.Exec(`INSERT INTO foundry_load_resends (load_id, document_id, reason) VALUES (?, ?, ?)`,
			f.loadID, f.doc, model.FoundryResendRemap)
		require.NoError(t, err)
		job := f.queued(t, "RX", "billing")
		assert.Equal(t, model.FoundryGraphJobEnded, f.end(t, job, "RX", model.FoundryGraphJobOutcome{
			Status: model.FoundryGraphJobSucceeded, IngestDone: true,
		}))
		assert.Nil(t, f.liveJob(t), "no resend is queued for a remap's rows")
	})
	t.Run("an owed extract reads them", func(t *testing.T) {
		f := newReloadFixture(t, "RE")
		_, err := testDB.Exec(`INSERT INTO foundry_load_resends (load_id, document_id, reason) VALUES (?, ?, ?)`,
			f.loadID, f.doc, model.FoundryResendRemap)
		require.NoError(t, err)
		_, err = testDB.Exec(`UPDATE foundry_ontologies SET extract_owed=TRUE WHERE id=?`, f.ontology.ID)
		require.NoError(t, err)
		job := f.queued(t, "RE", "billing")
		f.end(t, job, "RE", model.FoundryGraphJobOutcome{Status: model.FoundryGraphJobSucceeded, IngestDone: true})
		extract := f.liveJob(t)
		require.NotNil(t, extract, "the remap's row waits as a document does")
		assert.Equal(t, model.FoundryGraphJobExtract, extract.Kind)
		assert.Equal(t, id26("FN-X-RE"), extract.ID)
	})
	t.Run("an owed extract with nothing waiting queues none", func(t *testing.T) {
		f := newReloadFixture(t, "RN")
		_, err := testDB.Exec(`UPDATE foundry_ontologies SET extract_owed=TRUE WHERE id=?`, f.ontology.ID)
		require.NoError(t, err)
		job := f.queued(t, "RN", "billing")
		f.end(t, job, "RN", model.FoundryGraphJobOutcome{Status: model.FoundryGraphJobSucceeded, IngestDone: true})
		assert.Nil(t, f.liveJob(t))
	})
}
