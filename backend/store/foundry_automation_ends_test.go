package store_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// begun is run n of automation, claimed by w1.
func (f automationFixture) begun(t *testing.T, n, automation int) *model.FoundryAutomationRun {
	t.Helper()
	ctx := context.Background()
	_, err := f.db.RunFoundryAutomationNow(ctx, f.run(n, automation, fmt.Sprint("manual:", n)), "start", nil, model.FoundryAutomationLimits{RunsPerDay: 100})
	require.NoError(t, err)
	run, err := f.db.ClaimFoundryAutomationRun(ctx, "w1", time.Minute)
	require.NoError(t, err)
	require.NotNil(t, run)
	require.Equal(t, f.runID(n), run.ID)
	return run
}

// A run may wait for hours on one step, looking again and again. Each look
// that got as far as waiting says the ones that failed before it were
// passing: they count toward no end.
func TestFoundryAutomationRunOutlivesPassingFailures(t *testing.T) {
	ctx := context.Background()
	f := newAutomationFixture(t, "waits")
	f.active(t, 1, "manual", nil)
	run := f.begun(t, 1, 1)
	due := func() time.Time { return time.Now().Add(-time.Second) }
	claim := func() {
		t.Helper()
		var err error
		run, err = f.db.ClaimFoundryAutomationRun(ctx, "w1", time.Minute)
		require.NoError(t, err)
		require.NotNil(t, run)
	}
	for hour := range 5 {
		require.Equal(t, 1, run.Attempts, "hour %d", hour)
		require.NoError(t, f.db.RetryFoundryAutomationRun(ctx, run.ID, "w1", due(), "the store was busy"))
		claim()
		require.Equal(t, 2, run.Attempts, "a retry counts its attempt")
		require.NoError(t, f.db.YieldFoundryAutomationRun(ctx, run.ID, "w1", due()))
		claim()
	}
}
