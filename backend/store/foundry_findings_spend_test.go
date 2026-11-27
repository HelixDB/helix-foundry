package store_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// thisMonth is the first of the current UTC month.
var thisMonth = time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, 1-time.Now().UTC().Day())

func (f findingsFixture) reserve(c model.FoundryFindingsComponent, micros, cap int64) (model.FoundryFindingsSpendStop, error) {
	return f.db.ReserveFoundryFindingSpend(context.Background(), model.FoundryFindingsSpendRequest{WorkspaceID: f.ontology.WorkspaceID, OntologyID: f.ontology.ID,
		Component: c, Month: thisMonth.AddDate(0, 0, 14), Micros: micros, Cap: cap})
}

func TestFoundryFindingSpend(t *testing.T) {
	ctx := context.Background()

	t.Run("reserve then settle", func(t *testing.T) {
		f := newFindingsFixture(t, "SP1")
		stop, err := f.reserve(model.FoundryFindingsSwarm, 300_000, 1_000_000)
		require.NoError(t, err)
		assert.Equal(t, model.FoundryFindingsSpendFits, stop)
		spend, err := f.db.FoundryFindingMonthSpend(ctx, f.ontology.WorkspaceID, thisMonth)
		require.NoError(t, err)
		assert.Equal(t, []model.FoundryFindingsSpend{{OntologyID: f.ontology.ID, Component: model.FoundryFindingsSwarm, Reserved: 300_000}}, spend)
		// What is reserved counts against the month before it is spent.
		stop, _ = f.reserve(model.FoundryFindingsSwarm, 800_000, 1_000_000)
		assert.Equal(t, model.FoundryFindingsSpendMonth, stop)
		require.NoError(t, f.db.SettleFoundryFindingSpend(ctx, f.ontology.WorkspaceID, f.ontology.ID, thisMonth, model.FoundryFindingsSwarm, 300_000, 120_000))
		spend, _ = f.db.FoundryFindingMonthSpend(ctx, f.ontology.WorkspaceID, thisMonth)
		assert.Equal(t, int64(120_000), spend[0].Settled)
		assert.Zero(t, spend[0].Reserved)
		stop, _ = f.reserve(model.FoundryFindingsSwarm, 800_000, 1_000_000)
		assert.Equal(t, model.FoundryFindingsSpendFits, stop, "the unspent part came back")

		// Bad calls.
		assert.Error(t, f.db.SettleFoundryFindingSpend(ctx, f.ontology.WorkspaceID, f.ontology.ID, thisMonth, model.FoundryFindingsSwarm, 10, 20), "a call cannot cost more than it reserved")
		assert.ErrorIs(t, f.db.SettleFoundryFindingSpend(ctx, f.ontology.WorkspaceID, f.ontology.ID, thisMonth, model.FoundryFindingsSwarm, 900_000, 1), store.ErrNotFound)
		assert.ErrorIs(t, f.db.SettleFoundryFindingSpend(ctx, f.ontology.WorkspaceID, f.ontology.ID, thisMonth.AddDate(0, 1, 0), model.FoundryFindingsSwarm, 1, 1), store.ErrNotFound)
		_, err = f.reserve(model.FoundryFindingsSwarm, 0, 1_000_000)
		assert.Error(t, err)
	})

	t.Run("the owner's cap replaces the default", func(t *testing.T) {
		f := newFindingsFixture(t, "SP2")
		capMicros := int64(100_000)
		require.NoError(t, f.db.SetFoundryFindingsSettings(ctx, &model.FoundryFindingsSettings{WorkspaceID: f.ontology.WorkspaceID, Enabled: true, MonthlyUSDMicros: &capMicros}))
		stop, _ := f.reserve(model.FoundryFindingsSwarm, 150_000, 10_000_000)
		assert.Equal(t, model.FoundryFindingsSpendMonth, stop)
		stop, _ = f.reserve(model.FoundryFindingsSwarm, 100_000, 10_000_000)
		assert.Equal(t, model.FoundryFindingsSpendFits, stop)
	})

	t.Run("hunts hold at most 60% of the month", func(t *testing.T) {
		f := newFindingsFixture(t, "SP3")
		stop, _ := f.reserve(model.FoundryFindingsHunts, 600_000, 1_000_000)
		assert.Equal(t, model.FoundryFindingsSpendFits, stop)
		stop, _ = f.reserve(model.FoundryFindingsHunts, 1, 1_000_000)
		assert.Equal(t, model.FoundryFindingsSpendHuntShare, stop)
		stop, _ = f.reserve(model.FoundryFindingsSwarm, 400_000, 1_000_000)
		assert.Equal(t, model.FoundryFindingsSpendFits, stop, "the swarm has the rest")
		stop, _ = f.reserve(model.FoundryFindingsDraft, 1, 1_000_000)
		assert.Equal(t, model.FoundryFindingsSpendMonth, stop)
	})

	t.Run("the swarm may not reserve into what active hunts' runs still need", func(t *testing.T) {
		f := newFindingsFixture(t, "SP4")
		require.NoError(t, f.db.CreateFoundryGoal(ctx, f.goal("h", hunt(`{"c":1}`))))
		// One run left this month, due in its last hour.
		_, err := testDB.Exec(`UPDATE foundry_goals SET hunt_due_at=? WHERE id=?`, thisMonth.AddDate(0, 1, 0).Add(-time.Hour), id26("G-h"))
		require.NoError(t, err)
		// A $10 month: hunts' share is $6, and one run needs $1.25.
		stop, _ := f.reserve(model.FoundryFindingsSwarm, 8_800_000, 10_000_000)
		assert.Equal(t, model.FoundryFindingsSpendHuntsDue, stop, "8.80 + 1.25 > 10")
		stop, _ = f.reserve(model.FoundryFindingsSwarm, 8_750_000, 10_000_000)
		assert.Equal(t, model.FoundryFindingsSpendFits, stop, "8.75 leaves the 1.25")
		stop, _ = f.reserve(model.FoundryFindingsHunts, 1_250_000, 10_000_000)
		assert.Equal(t, model.FoundryFindingsSpendFits, stop, "and the hunt can use it")
	})

	t.Run("two replicas never overshoot the month", func(t *testing.T) {
		f := newFindingsFixture(t, "SP5")
		const capMicros, call = int64(1_000_000), int64(90_000)
		var granted atomic.Int64
		var wg sync.WaitGroup
		for r := range 2 {
			replica := store.NewMySQL(testDB, hostWorkspaces{})
			for range 8 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					stop, err := replica.ReserveFoundryFindingSpend(ctx, model.FoundryFindingsSpendRequest{WorkspaceID: f.ontology.WorkspaceID, OntologyID: f.ontology.ID,
						Component: model.FoundryFindingsSwarm, Month: thisMonth, Micros: call, Cap: capMicros})
					assert.NoError(t, err, "replica %d", r)
					if stop == model.FoundryFindingsSpendFits {
						granted.Add(call)
						assert.NoError(t, replica.SettleFoundryFindingSpend(ctx, f.ontology.WorkspaceID, f.ontology.ID, thisMonth, model.FoundryFindingsSwarm, call, call/2))
					}
				}()
			}
		}
		wg.Wait()
		spend, err := f.db.FoundryFindingMonthSpend(ctx, f.ontology.WorkspaceID, thisMonth)
		require.NoError(t, err)
		var total int64
		for _, s := range spend {
			total += s.Settled + s.Reserved
		}
		assert.LessOrEqual(t, total, capMicros, "overshoot 0")
		assert.Equal(t, granted.Load()/2, total)
	})

	t.Run("reservations fill the cap exactly, never past it", func(t *testing.T) {
		f := newFindingsFixture(t, "SP6")
		var ok atomic.Int64
		var wg sync.WaitGroup
		for range 16 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				replica := store.NewMySQL(testDB, hostWorkspaces{})
				stop, err := replica.ReserveFoundryFindingSpend(ctx, model.FoundryFindingsSpendRequest{WorkspaceID: f.ontology.WorkspaceID, OntologyID: f.ontology.ID,
					Component: model.FoundryFindingsDraft, Month: thisMonth, Micros: 100_000, Cap: 1_000_000})
				assert.NoError(t, err)
				if stop == model.FoundryFindingsSpendFits {
					ok.Add(1)
				}
			}()
		}
		wg.Wait()
		assert.Equal(t, int64(10), ok.Load())
	})
}
