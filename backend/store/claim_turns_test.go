package store_test

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// turnRow is a row a claim took.
type turnRow struct{ id, workspaceID string }

// turnQueue is a queue whose workspaces take turns.
type turnQueue struct {
	name, table string
	// enqueue queues a row of an ontology of its own in workspaceID.
	enqueue func(t *testing.T, db store.Store, workspaceID, tag string) string
	// claim leases a row to worker, nil when none is due.
	claim func(db store.Store, worker string, lease time.Duration, maxRunning int) (*turnRow, error)
	// end ends the row worker holds.
	end func(t *testing.T, db store.Store, id, worker string)
}

func turnQueues() []turnQueue {
	ctx := context.Background()
	return []turnQueue{{
		name: "generations", table: "foundry_ontology_generations",
		enqueue: func(t *testing.T, db store.Store, workspaceID, tag string) string {
			t.Helper()
			o := sampleOntology(t, db, workspaceID, tag)
			gen := &model.OntologyGeneration{ID: id26("OG-" + tag), WorkspaceID: workspaceID, OntologyID: o.ID}
			require.NoError(t, db.EnqueueOntologyGeneration(ctx, gen, 100))
			return gen.ID
		},
		claim: func(db store.Store, worker string, lease time.Duration, maxRunning int) (*turnRow, error) {
			gen, err := db.ClaimOntologyGeneration(ctx, worker, lease, model.OntologyAnyLane, maxRunning)
			if gen == nil {
				return nil, err
			}
			return &turnRow{gen.ID, gen.WorkspaceID}, err
		},
		end: func(t *testing.T, db store.Store, id, worker string) {
			t.Helper()
			require.NoError(t, db.FinishOntologyGeneration(ctx, id, worker, model.OntologyGenerationOutcome{
				Status: model.OntologyGenerationFailed, Error: "the draft failed"}))
		},
	}, {
		name: "graph jobs", table: "foundry_load_jobs",
		enqueue: func(t *testing.T, db store.Store, workspaceID, tag string) string {
			t.Helper()
			return foundryFixture{db: db, ontology: sampleOntology(t, db, workspaceID, tag)}.load(t, tag)
		},
		claim: func(db store.Store, worker string, lease time.Duration, maxRunning int) (*turnRow, error) {
			job, err := db.ClaimFoundryGraphJob(ctx, worker, lease, maxRunning)
			if job == nil {
				return nil, err
			}
			return &turnRow{job.ID, job.WorkspaceID}, err
		},
		end: func(t *testing.T, db store.Store, id, worker string) {
			t.Helper()
			finish, err := db.FinishFoundryGraphJob(ctx, id, worker, model.FoundryGraphJobOutcome{
				Status: model.FoundryGraphJobFailed, Error: "the load failed", Next: next("end-" + id)})
			require.NoError(t, err)
			require.Equal(t, model.FoundryGraphJobEnded, finish)
		},
	}}
}

// due makes a row due ago before now.
func (q turnQueue) due(t *testing.T, id string, ago time.Duration) {
	t.Helper()
	_, err := testDB.Exec(`UPDATE `+q.table+` SET next_attempt_at=NOW(6) - INTERVAL ? MICROSECOND WHERE id=?`, ago.Microseconds(), id)
	require.NoError(t, err)
}

// lapse ends the lease of a running row, as a worker that was killed leaves it.
func (q turnQueue) lapse(t *testing.T, id string) {
	t.Helper()
	_, err := testDB.Exec(`UPDATE `+q.table+` SET lease_until=NOW(6) - INTERVAL 1 SECOND WHERE id=? AND status='running'`, id)
	require.NoError(t, err)
}

// next claims a row and is its id, "" when none is due.
func (q turnQueue) next(t *testing.T, db store.Store, worker string, maxRunning int) string {
	t.Helper()
	row, err := q.claim(db, worker, time.Minute, maxRunning)
	require.NoError(t, err)
	if row == nil {
		return ""
	}
	return row.id
}

func TestClaimTurns(t *testing.T) {
	busy, other := id26("TURN-BUSY"), id26("TURN-OTHER")
	for _, q := range turnQueues() {
		t.Run(q.name, func(t *testing.T) {
			// However long a workspace's rows have waited, another workspace's
			// first is not behind them.
			t.Run("the workspace running fewest goes first, then the row due longest", func(t *testing.T) {
				db := newTestStore(t)
				var rows []string
				for i := range 3 {
					rows = append(rows, q.enqueue(t, db, busy, fmt.Sprint("TB", i)))
					q.due(t, rows[i], time.Hour-time.Duration(i)*time.Minute)
				}
				late := q.enqueue(t, db, other, "TO")
				q.due(t, late, time.Minute)
				assert.Equal(t, rows[0], q.next(t, db, "w1", 3), "none runs, so the one due longest")
				assert.Equal(t, late, q.next(t, db, "w2", 3), "its workspace runs none")
				assert.Equal(t, rows[1], q.next(t, db, "w3", 3), "one each, so the one due longest")
				assert.Equal(t, rows[2], q.next(t, db, "w4", 3))
				assert.Empty(t, q.next(t, db, "w5", 3))
			})

			t.Run("a workspace at its limit waits for one of its own to end", func(t *testing.T) {
				db := newTestStore(t)
				var rows []string
				for i := range 3 {
					rows = append(rows, q.enqueue(t, db, busy, fmt.Sprint("LB", i)))
					q.due(t, rows[i], time.Hour-time.Duration(i)*time.Minute)
				}
				require.Equal(t, rows[0], q.next(t, db, "w1", 2))
				require.Equal(t, rows[1], q.next(t, db, "w2", 2))
				assert.Empty(t, q.next(t, db, "w3", 2), "the third waits though a worker is free")
				late := q.enqueue(t, db, other, "LO")
				assert.Equal(t, late, q.next(t, db, "w3", 2), "another workspace's runs meanwhile")
				assert.Empty(t, q.next(t, db, "w4", 2))
				q.end(t, db, rows[0], "w1")
				assert.Equal(t, rows[2], q.next(t, db, "w1", 2), "its place is free")
			})

			t.Run("a lapsed lease frees its place, and its row runs again", func(t *testing.T) {
				db := newTestStore(t)
				dead, queued := q.enqueue(t, db, busy, "DB0"), q.enqueue(t, db, busy, "DB1")
				q.due(t, dead, time.Hour)
				require.Equal(t, dead, q.next(t, db, "w1", 1))
				require.Empty(t, q.next(t, db, "w2", 1))
				q.lapse(t, dead)
				// Another claim holding the lapsed row makes this one look past it.
				tx, err := testDB.Begin()
				require.NoError(t, err)
				_, err = tx.Exec(`SELECT id FROM `+q.table+` WHERE id=? FOR UPDATE`, dead)
				require.NoError(t, err)
				taken := q.next(t, db, "w2", 1)
				require.NoError(t, tx.Rollback())
				assert.Equal(t, queued, taken, "a dead worker's row holds no place")
				assert.Empty(t, q.next(t, db, "w3", 1), "the queued one runs now, so the lapsed one waits")
				q.end(t, db, queued, "w2")
				assert.Equal(t, dead, q.next(t, db, "w3", 1))
			})

			// Its rows have no workspace row to take turns on: they are still
			// claimed, to end.
			t.Run("claims a deleted workspace's row", func(t *testing.T) {
				db := newTestStore(t)
				row := q.enqueue(t, db, busy, "GB")
				deleteWorkspace(t, busy)
				assert.Equal(t, row, q.next(t, db, "w1", 1))
			})

			t.Run("a row waiting to retry isn't due", func(t *testing.T) {
				db := newTestStore(t)
				row := q.enqueue(t, db, busy, "CB")
				_, err := testDB.Exec(`UPDATE `+q.table+` SET next_attempt_at=NOW(6) + INTERVAL 1 HOUR WHERE id=?`, row)
				require.NoError(t, err)
				assert.Empty(t, q.next(t, db, "w1", 1), "a retry's wait is not over")
			})

			// Eight workers claiming together, over a workspace with much due and
			// one with little: the limit holds, no row goes twice, and none comes
			// back with nothing while a workspace with room has a row due.
			t.Run("holds the limit under claims at once", func(t *testing.T) {
				for _, limit := range []int{1, 2, 3} {
					t.Run(fmt.Sprint(limit), func(t *testing.T) {
						db := newTestStore(t)
						for i := range 8 {
							q.due(t, q.enqueue(t, db, busy, fmt.Sprintf("RB%d", i)), time.Hour)
						}
						for i := range 2 {
							q.enqueue(t, db, other, fmt.Sprintf("RO%d", i))
						}
						var wg sync.WaitGroup
						got := make(chan turnRow, 8)
						for i := range 8 {
							wg.Go(func() {
								row, err := q.claim(db, fmt.Sprintf("w%d", i), time.Minute, limit)
								assert.NoError(t, err)
								if row != nil {
									got <- *row
								}
							})
						}
						wg.Wait()
						close(got)
						claimed, per := map[string]bool{}, map[string]int{}
						for row := range got {
							assert.False(t, claimed[row.id], "%s claimed twice", row.id)
							claimed[row.id] = true
							per[row.workspaceID]++
						}
						assert.Equal(t, map[string]int{busy: limit, other: min(limit, 2)}, per, "every place taken, and no more")
						assert.Empty(t, q.next(t, db, "late", limit))
					})
				}
			})
		})
	}
}

// A workspace drafting as much as it may still runs its revisions, which
// take a lane of their own.
func TestOntologyLanesHaveTheirOwnLimit(t *testing.T) {
	ctx := context.Background()
	db := newTestStore(t)
	workspaceID := id26("LANE-WS")
	queue := func(tag string, revise bool) string {
		t.Helper()
		gen := &model.OntologyGeneration{ID: id26("LANE-" + tag), WorkspaceID: workspaceID, OntologyID: sampleOntology(t, db, workspaceID, "LANE-"+tag).ID}
		if revise {
			gen.Input.Revise = &model.OntologyRevision{ParentVersionID: id26("LANE-PARENT"), Change: model.OntologyEdits{model.OntologyRemove{ItemID: "rule.old"}}}
		}
		require.NoError(t, db.EnqueueOntologyGeneration(ctx, gen, 100))
		return gen.ID
	}
	claim := func(lane model.OntologyGenerationLane) string {
		t.Helper()
		gen, err := db.ClaimOntologyGeneration(ctx, "w", time.Minute, lane, 1)
		require.NoError(t, err)
		if gen == nil {
			return ""
		}
		return gen.ID
	}
	first, revision := queue("D1", false), queue("R1", true)
	queue("D2", false)
	queue("R2", true)
	assert.Equal(t, first, claim(model.OntologyDraftLane))
	assert.Empty(t, claim(model.OntologyDraftLane), "one draft at a time")
	assert.Equal(t, revision, claim(model.OntologyRevisionLane), "the draft holds no revision back")
	assert.Empty(t, claim(model.OntologyRevisionLane), "one revision at a time")
	assert.Empty(t, claim(model.OntologyAnyLane), "one lane of both counts both")
}

// Deletes and refreshes give way to users' work, whatever each workspace runs.
func TestFoundryGraphJobTurns(t *testing.T) {
	ctx := context.Background()
	busy, other := id26("GJT-BUSY"), id26("GJT-OTHER")
	// load queues a load of an ontology of its own.
	load := func(t *testing.T, db store.Store, workspaceID, tag string) string {
		t.Helper()
		return foundryFixture{db: db, ontology: sampleOntology(t, db, workspaceID, tag)}.load(t, tag)
	}
	// asDelete makes a queued job a delete, due just now.
	asDelete := func(t *testing.T, id string) string {
		t.Helper()
		_, err := testDB.Exec(`UPDATE foundry_load_jobs SET kind='delete', phase='deleting' WHERE id=?`, id)
		require.NoError(t, err)
		return id
	}
	asRefresh := func(t *testing.T, id string) string {
		t.Helper()
		_, err := testDB.Exec(`UPDATE foundry_loads SET origin='refresh' WHERE id=?`, id)
		require.NoError(t, err)
		return id
	}
	claim := func(t *testing.T, db store.Store, maxRunning int) string {
		t.Helper()
		job, err := db.ClaimFoundryGraphJob(ctx, "w", time.Minute, maxRunning)
		require.NoError(t, err)
		if job == nil {
			return ""
		}
		return job.ID
	}

	t.Run("a fresh refresh yields to a busier workspace's load, an aged one doesn't", func(t *testing.T) {
		db := newTestStore(t)
		first, second, third := load(t, db, busy, "RF0"), load(t, db, busy, "RF1"), load(t, db, busy, "RF2")
		backdate(t, "next_attempt_at", first, time.Hour)
		backdate(t, "next_attempt_at", second, time.Minute)
		refresh := asRefresh(t, load(t, db, other, "RF3"))
		require.Equal(t, first, claim(t, db, 3))
		assert.Equal(t, second, claim(t, db, 3), "its workspace runs one, the refresh's none")
		backdate(t, "created_at", refresh, store.FoundryRefreshAging+time.Second)
		assert.Equal(t, refresh, claim(t, db, 3))
		assert.Equal(t, third, claim(t, db, 3))
	})

	t.Run("a refresh runs at once while nothing else is due", func(t *testing.T) {
		db := newTestStore(t)
		refresh := asRefresh(t, load(t, db, busy, "RA0"))
		assert.Equal(t, refresh, claim(t, db, 1))
	})

	t.Run("a refresh counts toward its workspace's limit", func(t *testing.T) {
		db := newTestStore(t)
		refresh := asRefresh(t, load(t, db, busy, "RC0"))
		require.Equal(t, refresh, claim(t, db, 1))
		load(t, db, busy, "RC1")
		assert.Empty(t, claim(t, db, 1))
	})

	t.Run("a delete runs at the limit, and takes no place", func(t *testing.T) {
		db := newTestStore(t)
		running := load(t, db, busy, "DL0")
		require.Equal(t, running, claim(t, db, 1))
		held := load(t, db, busy, "DL1")
		deletes := []string{asDelete(t, load(t, db, busy, "DL2")), asDelete(t, load(t, db, busy, "DL3"))}
		assert.ElementsMatch(t, deletes, []string{claim(t, db, 1), claim(t, db, 1)}, "deletes run while the load waits")
		assert.Empty(t, claim(t, db, 1))
		_, err := db.FinishFoundryGraphJob(ctx, running, "w", model.FoundryGraphJobOutcome{Status: model.FoundryGraphJobFailed, Error: "failed", Next: next("DL")})
		require.NoError(t, err)
		assert.Equal(t, held, claim(t, db, 1), "two deletes still run")
	})

	// A delete that gives its slot up is queued again, due at once, in a
	// workspace that then runs nothing: the job it gave way to goes first.
	t.Run("a delete goes behind the jobs waiting, until it has waited long itself", func(t *testing.T) {
		db := newTestStore(t)
		first := load(t, db, busy, "DY0")
		require.Equal(t, first, claim(t, db, 3))
		waited := load(t, db, busy, "DY1")
		yielded := asDelete(t, load(t, db, other, "DY2"))
		backdate(t, "next_attempt_at", yielded, time.Minute)
		assert.Equal(t, waited, claim(t, db, 3))
		assert.Equal(t, yielded, claim(t, db, 3))

		old := asDelete(t, load(t, db, other, "DY3"))
		backdate(t, "next_attempt_at", old, store.FoundryRefreshAging+time.Minute)
		newer := load(t, db, busy, "DY4")
		assert.Equal(t, old, claim(t, db, 3), "a chain of loads can't hold it back for good")
		assert.Equal(t, newer, claim(t, db, 3))
	})

	// A workspace always running a load runs more than those whose loads keep
	// coming: only age lets its delete and its refresh ahead of them.
	t.Run("an overdue delete or refresh of a busy workspace goes before the loads just queued elsewhere", func(t *testing.T) {
		db := newTestStore(t)
		running, own := load(t, db, busy, "OV0"), load(t, db, busy, "OV1")
		backdate(t, "next_attempt_at", running, time.Hour)
		require.Equal(t, running, claim(t, db, 3))
		backdate(t, "next_attempt_at", own, 5*time.Hour)
		deleted, refreshed := asDelete(t, load(t, db, busy, "OV2")), asRefresh(t, load(t, db, busy, "OV3"))
		const late = store.FoundryRefreshAging + store.FoundryRefreshOverdue
		backdate(t, "next_attempt_at", deleted, late-time.Minute)
		backdate(t, "created_at", refreshed, late-time.Minute)
		backdate(t, "next_attempt_at", refreshed, late-time.Minute)
		fresh := func(tag string) string { return load(t, db, id26("GJT-"+tag), tag) }
		first := fresh("OVA")
		assert.Equal(t, first, claim(t, db, 3), "nothing is overdue, a person's load however long due included, so the workspace running none goes first")
		backdate(t, "next_attempt_at", deleted, late+2*time.Minute)
		backdate(t, "created_at", refreshed, late+time.Minute)
		backdate(t, "next_attempt_at", refreshed, late+time.Minute)
		second := fresh("OVB")
		assert.Equal(t, own, claim(t, db, 3), "the delete brings its workspace's turn, which its load due longer takes")
		assert.Equal(t, deleted, claim(t, db, 3))
		assert.Equal(t, refreshed, claim(t, db, 3))
		assert.Equal(t, second, claim(t, db, 3))
	})
}

// Every worker polls these: each table the pick reads, the running rows it
// counts included, goes by the claim's index.
func TestClaimTurnsReadByTheClaimIndex(t *testing.T) {
	newTestStore(t)
	for table, pick := range map[string]string{
		"foundry_load_jobs":            store.FoundryGraphJobTurn(hostWorkspaces{}),
		"foundry_ontology_generations": store.OntologyGenerationTurn(hostWorkspaces{}),
	} {
		t.Run(table, func(t *testing.T) {
			insert := `INSERT INTO foundry_load_jobs (id, workspace_id, ontology_id, version_id, load_id, kind, status, phase, active_key, finished_at)
VALUES (?, ?, ?, 'v', ?, 'load', ?, 'finishing', ?, ?)`
			if table == "foundry_ontology_generations" {
				insert = `INSERT INTO foundry_ontology_generations (id, workspace_id, ontology_id, goal, input, status, active_key, finished_at)
VALUES (?, ?, ?, ?, '{}', ?, ?, ?)`
			}
			tx, err := testDB.Begin()
			require.NoError(t, err)
			for i := range 2000 {
				status, active, finished := "failed", sql.NullInt64{}, sql.NullTime{Time: time.Now().UTC(), Valid: true}
				if i < 20 {
					status, active, finished = "queued", sql.NullInt64{Int64: 1, Valid: true}, sql.NullTime{}
				}
				id := id26(fmt.Sprintf("IX-%05d", i))
				_, err := tx.Exec(insert, id, id26("IX-WS"), id26(fmt.Sprintf("IX-O%05d", i)), id, status, active, finished)
				require.NoError(t, err)
			}
			require.NoError(t, tx.Commit())
			_, err = testDB.Exec(`ANALYZE TABLE ` + table)
			require.NoError(t, err)
			rows, err := testDB.Query(`EXPLAIN `+pick, 3)
			require.NoError(t, err)
			defer rows.Close()
			columns, err := rows.Columns()
			require.NoError(t, err)
			reads := 0
			for rows.Next() {
				values, dest := make([]sql.NullString, len(columns)), make([]any, len(columns))
				for i := range values {
					dest[i] = &values[i]
				}
				require.NoError(t, rows.Scan(dest...))
				read := map[string]string{}
				for i, column := range columns {
					read[column] = values[i].String
				}
				if read["table"] == table || read["table"] == "r" {
					reads++
					assert.Contains(t, read["key"], "_claim_idx", "%s reads by %+v", read["table"], read)
				}
			}
			require.NoError(t, rows.Err())
			assert.GreaterOrEqual(t, reads, 2, "the due rows and those running")
		})
	}
}
