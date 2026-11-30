package foundryfindingsworker

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// A run's requests are told by the part of it that made them, and sum to what the run made.
func TestRequestsAreCountedByPhase(t *testing.T) {
	b := &background{load: loadRef{WorkspaceID: wsID}}
	b.count(inPhase(context.Background(), "measure"), 5)
	b.count(inPhase(context.Background(), "hunts"), 7)
	b.count(inPhase(context.Background(), "measure"), 2)
	b.count(context.Background(), 1)
	assert.Equal(t, map[string]uint64{"measure": 7, "hunts": 7, "other": 1}, b.RequestsByPhase())
	assert.Equal(t, uint32(15), b.Requests())
	b.RequestsByPhase()["measure"] = 0
	assert.Equal(t, uint64(7), b.RequestsByPhase()["measure"], "a copy")
}

// A run that measured and then found the day spent publishes what it measured: the hunt's pass stays due and
// coverage says `budget`, and so does the goal's last outcome (a caller watching it sees the budget, not a timeout).
// Nothing of the pass is recorded as done: no cursor, mark or variants, and it is still due.
func TestFullRunPublishesWhenTheDayIsSpentBeforeItsHunt(t *testing.T) {
	fx := huntFixture(t, plantedWorld())
	fx.db.requestsDay = DailyHelixRequests - 1
	fx.read.helix = 1 // the catalogue read spends the last request of the day
	end := fx.run(model.FoundryFindingsFull)
	assert.Equal(t, model.FoundryFindingsIncomplete, end.Status, end.Error)
	var cov coverage
	require.NoError(t, json.Unmarshal(end.Coverage, &cov))
	require.Len(t, cov.Hunts, 1)
	assert.Equal(t, "paused", cov.Hunts[0].Outcome)
	assert.Equal(t, "budget", cov.Hunts[0].Reason)
	require.Len(t, fx.db.huntsDone, 1)
	done := fx.db.huntsDone[0]
	assert.True(t, done.StillDue)
	assert.False(t, done.Weekly)
	assert.Nil(t, done.Cursor)
	assert.Nil(t, done.Mark)
	assert.Nil(t, done.Variants)
	var last huntLast
	require.NoError(t, json.Unmarshal(done.Last, &last))
	assert.Equal(t, "paused", last.Outcome)
	assert.Equal(t, "budget", last.Reason)
	_, err := time.Parse(time.RFC3339, last.At)
	assert.NoError(t, err, "the goal's last.at moves, which is what a caller watching the goal keys on")
	assert.Empty(t, leadsOf(t, fx))
}

// The bound reached in the middle of a pass ends the pass with `budget`: the run is published, with no leads past it.
func TestPassEndsWhenTheDayRunsOutInsideIt(t *testing.T) {
	fx := huntFixture(t, plantedWorld())
	fx.db.requestsDay = DailyHelixRequests - 3
	fx.read.helix = 1
	end := fx.run(model.FoundryFindingsHunt)
	assert.Contains(t, []model.FoundryFindingsRunStatus{model.FoundryFindingsPublished, model.FoundryFindingsIncomplete}, end.Status, end.Error)
	var cov coverage
	require.NoError(t, json.Unmarshal(end.Coverage, &cov))
	require.Len(t, cov.Hunts, 1)
	assert.Equal(t, "paused", cov.Hunts[0].Outcome)
	assert.Equal(t, "budget", cov.Hunts[0].Reason)
	assert.LessOrEqual(t, end.HelixRequests, uint32(3), "no read past the bound")
}
