package foundryfindingsworker

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// importWorld has n companies whose only passed deal is dated the import day, and two whose dates are real.
func importWorld(n int) *world {
	w := &world{companies: []company{
		{id: "real1", domain: "real1.example", devtools: true, passed: "2023-04-11", round: "2025-02-03"},
		{id: "real2", domain: "real2.example", devtools: true, passed: "2023-03-05", round: "2025-02-03"},
	}}
	for i := range n {
		w.companies = append(w.companies, company{id: fmt.Sprintf("bulk%02d", i), domain: fmt.Sprintf("bulk%02d.example", i), devtools: true, passed: "2023-06-01", round: fmt.Sprintf("2025-02-%02d", i%28+1)})
	}
	return w
}

// A day that 5% (and 20) of a date column's rows hold is read from the engine, through the real path, and a subject
// whose anchor date is that day is no lead; the subjects beside it with real dates are.
func TestAnAnchorOnAnImportDayPublishesNoLead(t *testing.T) {
	fx := huntFixture(t, importWorld(22))
	end := fx.run(model.FoundryFindingsHunt)
	assert.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)

	leads := leadsOf(t, fx)
	require.Len(t, leads, 2)
	assert.Contains(t, leads, "real1")
	assert.Contains(t, leads, "real2")

	var cov coverage
	require.NoError(t, json.Unmarshal(end.Coverage, &cov))
	require.Len(t, cov.Hunts, 1)
	assert.Equal(t, 22, cov.Rejected[string(findings.BulkDate)], "every import-day company is refused with the bulk reason")

	// the screen's own dates settle them: not one has its per-subject reads made
	proven := 0
	for _, it := range fx.read.itemsRead() {
		require.NotRegexp(t, `"ids":\["bulk\d+"\]`, it)
		if strings.Contains(it, `"ids":["real1"]`) {
			proven++
		}
	}
	assert.NotZero(t, proven, "a subject with real dates is proven by reads of its own")
	var days []string
	for _, it := range fx.read.itemsRead() {
		if strings.Contains(it, `"group_by":{"at":0,"prop":"status_since"}`) {
			days = append(days, it)
		}
	}
	require.Len(t, days, 1, "the day counts of a date column are read once")
	assert.Contains(t, days[0], `"start":{"type":"Deal"`)
	assert.Contains(t, days[0], `"limit":20`)
}

// Days held by fewer than 20 rows, or by under 5% of the column, are real days.
func TestADayBelowTheBulkFloorsIsReal(t *testing.T) {
	fx := huntFixture(t, importWorld(17)) // 17 of 19 rows: a share, but under 20 rows
	fx.run(model.FoundryFindingsHunt)
	assert.Len(t, leadsOf(t, fx), 19)

	w := importWorld(22)
	for i := range 600 { // 22 of 624 rows: over 20 rows, under 5%
		w.companies = append(w.companies, company{id: fmt.Sprintf("other%03d", i), domain: fmt.Sprintf("other%03d.example", i), devtools: false})
	}
	fx = huntFixture(t, w)
	end := fx.run(model.FoundryFindingsHunt)
	assert.Len(t, leadsOf(t, fx), findings.NewLeadsPerRun, "the cap of a run's new leads, none refused as an import")
	var cov coverage
	require.NoError(t, json.Unmarshal(end.Coverage, &cov))
	assert.Zero(t, cov.Rejected[string(findings.BulkDate)])
}

// A date column whose days could not be read is not a column with no import day: the pass proves no lead and keeps its cursor.
func TestUnreadImportDaysLeaveThePassDue(t *testing.T) {
	fx := huntFixture(t, importWorld(22))
	fx.read.errFn = func(item string) (string, bool) {
		return `{"code":"too_broad","message":"x","limit":1,"count":99999}`, strings.Contains(item, `"group_by":{"at":0,"prop":"status_since"}`)
	}
	end := fx.run(model.FoundryFindingsHunt)
	assert.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)
	assert.Empty(t, leadsOf(t, fx))
	require.Len(t, fx.db.huntsDone, 1)
	var last huntLast
	require.NoError(t, json.Unmarshal(fx.db.huntsDone[0].Last, &last))
	assert.Equal(t, "paused", last.Outcome)
	assert.Equal(t, "too_broad", last.Reason)
	var cursor huntCursor
	require.NoError(t, json.Unmarshal(*fx.db.huntsDone[0].Cursor, &cursor))
	assert.Empty(t, cursor.Seeds, "nothing was seeded, so the pass starts again")
}

// A survivor whose identity is a dismissed lead's is set aside after the reads that name it: the rest of its reads are
// not made. An already-handled dismissal reopens on a later success, which the rest of the reads decide.
func TestADismissedIdentityIsSetAsideBeforeItsProof(t *testing.T) {
	for name, tc := range map[string]struct {
		reason model.FindingDismissReason
		proven bool
	}{
		"not a fit":       {model.DismissNotAFit, false},
		"a wrong match":   {model.DismissWrongMatch, false},
		"already handled": {model.DismissAlreadyHandled, true},
	} {
		t.Run(name, func(t *testing.T) {
			fx := huntFixture(t, plantedWorld())
			fx.db.exclusions = []model.FoundryLeadExclusion{{GoalID: huntGoalID, SubjectHash: store.FoundrySubjectHash("Company", "one.example"), Reason: tc.reason}}
			end := fx.run(model.FoundryFindingsHunt)
			assert.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)
			var own, later int
			for _, it := range fx.read.itemsRead() {
				if strings.Contains(it, `"ids":["c1"]`) {
					own++
					if strings.Contains(it, `"status_since"`) || strings.Contains(it, `"announced_on"`) {
						later++
					}
				}
			}
			assert.NotZero(t, own, "the reads that name its identity are made")
			leads := leadsOf(t, fx)
			assert.Contains(t, leads, "c4", "the others are not held back")
			if tc.proven {
				assert.NotZero(t, later, "its dates are read")
				return
			}
			assert.Zero(t, later, "no date of it is read")
			assert.NotContains(t, leads, "c1")
			var cov coverage
			require.NoError(t, json.Unmarshal(end.Coverage, &cov))
			assert.Equal(t, 1, cov.Rejected[string(findings.Excluded)])
		})
	}
}

// The pass says where its requests went, by stage, and what its proofs cost: an import day's survivors cost none.
func TestHuntCoverageCountsTheRequestsByStage(t *testing.T) {
	fx := huntFixture(t, importWorld(22))
	end := fx.run(model.FoundryFindingsHunt)
	var cov coverage
	require.NoError(t, json.Unmarshal(end.Coverage, &cov))
	require.Len(t, cov.Hunts, 1)
	h := cov.Hunts[0]
	for _, stage := range []string{"bulk", "seed", "screen"} {
		assert.NotZero(t, h.Requests[stage], stage)
		assert.NotZero(t, h.Items[stage], stage)
	}
	var total uint32
	for _, n := range h.Requests {
		total += n
	}
	staged := h.Items["bulk"] + h.Items["seed"] + h.Items["screen"] + h.Items["recheck"] + h.Items["proof"] + h.Items["miss"]
	assert.LessOrEqual(t, staged, uint32(len(fx.read.itemsRead())), "a stage holds items the pass read")
	assert.Greater(t, staged, uint32(len(fx.read.itemsRead()))/2, "and most of what it read")
	assert.LessOrEqual(t, total, uint32(len(fx.read.itemsRead()))*4, "a stage's requests are the reads' own")
	assert.Zero(t, h.Requests["recheck"], "no open lead yet")
}
