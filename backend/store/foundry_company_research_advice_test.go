package store_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

func adviceRow(n int, ws, user string) *model.FoundryCompanyResearch {
	return &model.FoundryCompanyResearch{ID: id26(fmt.Sprintf("CA-%03d-", n)), WorkspaceID: ws, UserID: user, Kind: model.FoundryCompanyResearchPlanAdvice}
}

// Advice and research keep apart: advice exhausting its hour and its month
// leaves research and goals as they were, and research exhausting theirs
// leaves advice, each class counting only its own rows.
func TestFoundryPlanAdviceLedger(t *testing.T) {
	ctx := context.Background()

	t.Run("advice spends its own hour", func(t *testing.T) {
		db := newTestStore(t)
		ws := id26("CA-HOUR")
		createWorkspace(t, ws)
		for i := range 3 {
			require.NoError(t, db.StartFoundryCompanyResearch(ctx, adviceRow(i, ws, "user-ada"), researchLimits()))
		}
		assert.ErrorIs(t, db.StartFoundryCompanyResearch(ctx, adviceRow(3, ws, "user-ada"), researchLimits()), store.ErrLimitExceeded)
		require.NoError(t, db.CheckFoundryCompanyResearchHour(ctx, "user-ada", 3), "advice leaves research's hour alone")
		for i := range 3 {
			require.NoError(t, db.StartFoundryCompanyResearch(ctx, researchRow(10+i, ws, "user-ada", model.FoundryCompanyResearchGoal), researchLimits()))
		}
		assert.ErrorIs(t, db.CheckFoundryCompanyResearchHour(ctx, "user-ada", 3), store.ErrLimitExceeded)
		assert.ErrorIs(t, db.StartFoundryCompanyResearch(ctx, researchRow(13, ws, "user-ada", model.FoundryCompanyResearchOfSite), researchLimits()),
			store.ErrLimitExceeded, "research and goals count together")
	})

	t.Run("research spends its own hour", func(t *testing.T) {
		db := newTestStore(t)
		ws := id26("CA-RHOUR")
		createWorkspace(t, ws)
		for i := range 3 {
			require.NoError(t, db.StartFoundryCompanyResearch(ctx, researchRow(i, ws, "user-ada", model.FoundryCompanyResearchOfSite), researchLimits()))
		}
		require.NoError(t, db.StartFoundryCompanyResearch(ctx, adviceRow(3, ws, "user-ada"), researchLimits()), "research leaves advice's hour alone")
	})

	t.Run("advice spends its own month", func(t *testing.T) {
		db := newTestStore(t)
		ws := id26("CA-MONTH")
		createWorkspace(t, ws)
		limits := researchLimits()
		limits.PerUserPerHour = 100
		for i := range 10 {
			require.NoError(t, db.StartFoundryCompanyResearch(ctx, adviceRow(i, ws, "user-ada"), limits))
		}
		assert.ErrorIs(t, db.StartFoundryCompanyResearch(ctx, adviceRow(10, ws, "user-ada"), limits), store.ErrBudgetSpent)
		require.NoError(t, db.StartFoundryCompanyResearch(ctx, researchRow(20, ws, "user-ada", model.FoundryCompanyResearchOfSite), limits),
			"advice leaves research's month alone")
		for i := range 10 {
			require.NoError(t, db.FinishFoundryCompanyResearch(ctx, ws, adviceRow(i, ws, "user-ada").ID, nil, spend(0)))
		}
		require.NoError(t, db.StartFoundryCompanyResearch(ctx, adviceRow(11, ws, "user-ada"), limits), "spent nothing, the month has room again")
	})

	// Advice reads no site, so it names no domain, and only advice may.
	t.Run("advice names no domain", func(t *testing.T) {
		db := newTestStore(t)
		ws := id26("CA-DOMAIN")
		createWorkspace(t, ws)
		withDomain := adviceRow(1, ws, "user-ada")
		withDomain.Domain = "acme.com"
		assert.Error(t, db.StartFoundryCompanyResearch(ctx, withDomain, researchLimits()))
		noDomain := researchRow(2, ws, "user-ada", model.FoundryCompanyResearchGoal)
		noDomain.Domain = ""
		assert.Error(t, db.StartFoundryCompanyResearch(ctx, noDomain, researchLimits()))
		unknown := researchRow(3, ws, "user-ada", "audit")
		assert.Error(t, db.StartFoundryCompanyResearch(ctx, unknown, researchLimits()))
		advice := adviceRow(4, ws, "user-ada")
		require.NoError(t, db.StartFoundryCompanyResearch(ctx, advice, researchLimits()))
		require.NoError(t, db.FinishFoundryCompanyResearch(ctx, ws, advice.ID, nil, spend(12)))
		_, err := db.GetFoundryCompanyResearch(ctx, ws, advice.ID)
		assert.ErrorIs(t, err, store.ErrNotFound, "advice holds no research")
	})
}
