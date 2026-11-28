package foundryfindingsworker

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Plan §14, lead lifecycle: 100 open leads across 6 weekly runs on the real store, a new load each week. Every run
// screens every open lead (none goes NotRechecked and each is measured that run), no finding_opened fires twice for
// a lead (the trigger's own query over the store), and a lead whose gap stops holding while its match and success
// still hold goes Stale{Acted}.
func TestLeadLifecycleOnTheRealStore(t *testing.T) {
	const weeks, leads = 6, 100
	w := newDBWorldOn(t, "LIFE", huntTOML)
	w.point()
	world := &world{}
	for i := 0; i < leads; i++ {
		world.companies = append(world.companies, company{id: fmt.Sprintf("c%03d", i), domain: fmt.Sprintf("d%03d.example", i), devtools: true,
			passed: fmt.Sprintf("2023-03-%02d", i%28+1), round: fmt.Sprintf("2025-02-%02d", i%28+1)})
	}
	ctx := context.Background()
	goal := &model.FoundryGoal{ID: id26("GL-LIFE"), WorkspaceID: w.ws, OntologyID: w.ont, Text: "Find missed deals",
		Kind: model.GoalHunt{CriteriaJSON: json.RawMessage(vcCriteria()), Rev: 1}}
	require.NoError(t, w.db.CreateFoundryGoal(ctx, goal))
	prev := w.fx.read.answerFn
	w.fx.read.answerFn = func(item string) (string, bool) {
		if a, ok := world.answer(item); ok {
			return a, true
		}
		return prev(item)
	}
	// sources fills a load's types: the sync of each table the hunt reads.
	sources := func(load string) {
		for _, table := range []string{"companies", "deals", "rounds"} {
			_, err := testDB.Exec(`INSERT INTO foundry_load_sources (load_id, connector_id, table_name, s3_key, sync_id, change_seq, synced_at) VALUES (?, 'c1', ?, 'k', 's', 1, ?)`,
				load, table, time.Now().UTC().Add(-time.Hour))
			require.NoError(t, err)
		}
	}
	w.fx.planOverride = fmt.Sprintf(`{"kind":"measures","measures":[],"preds":[],"fills":{"Company":[%q],"Deal":[%q],"FundingRound":[%q]},"ends":{},"left_out":0,"refused":[]}`,
		ontologyagent.TableSourceID("c1", "companies"), ontologyagent.TableSourceID("c1", "deals"), ontologyagent.TableSourceID("c1", "rounds"))
	sources(w.load)

	// the finding_opened trigger of the ontology, read through the store's own query
	watch := &model.FoundryAutomation{WorkspaceID: w.ws, TriggerKind: "finding_opened", TriggerTarget: &w.ont, Status: model.FoundryAutomationActive,
		Cursor: &model.FoundryAutomationCursor{At: time.Unix(0, 0).UTC()}}
	opened := map[string]int{}

	for week := 1; week <= weeks; week++ {
		if week > 1 {
			w.loaded("LIFE", fmt.Sprintf("w%d", week))
			sources(w.load)
		}
		if week == weeks {
			world.get("c000").passed = "" // the team moved the deal: the gap is closed, the round stands
		}
		_, err := testDB.Exec(`UPDATE foundry_goals SET hunt_due_at=NOW(6) - INTERVAL 1 MINUTE, h1_due_at=NOW(6) - INTERVAL 1 MINUTE WHERE id=?`, goal.ID)
		require.NoError(t, err)
		// the sixth load retires the first, which queues a delete that holds the database until it ends
		_, err = testDB.Exec(`UPDATE foundry_load_jobs SET status='succeeded', active_key=NULL WHERE ontology_id=? AND kind='delete'`, w.ont)
		require.NoError(t, err)
		w.fx.r.run(ctx, w.claim(model.FoundryFindingsHunt))

		open := w.rows(`SELECT COUNT(*) FROM foundry_findings WHERE ontology_id=? AND kind='lead' AND status<>'stale'`, w.ont)
		assert.Equal(t, min(week*findings.NewLeadsPerRun, leads)-map[bool]int{true: 1, false: 0}[week == weeks], open, "week %d: open leads", week)
		assert.Zero(t, w.rows(`SELECT COUNT(*) FROM foundry_findings WHERE ontology_id=? AND stale_reason='not_rechecked'`, w.ont), "week %d", week)
		// every open lead was measured by this run
		assert.Zero(t, w.rows(`SELECT COUNT(*) FROM foundry_findings WHERE ontology_id=? AND kind='lead' AND status<>'stale' AND last_measured_at < NOW(6) - INTERVAL 5 MINUTE`, w.ont), "week %d: unmeasured open leads", week)

		for {
			ended, err := w.db.FindFoundryAutomationEnded(ctx, watch, 0, 500)
			require.NoError(t, err)
			if len(ended) == 0 {
				break
			}
			for _, e := range ended {
				opened[e.Cursor.ID]++
				watch.Cursor = &e.Cursor
			}
		}
		// a week passes
		_, err = testDB.Exec(`UPDATE foundry_findings SET last_seen_at=last_seen_at - INTERVAL 7 DAY, last_measured_at=last_measured_at - INTERVAL 7 DAY,
last_checked_at=last_checked_at - INTERVAL 7 DAY WHERE ontology_id=?`, w.ont)
		require.NoError(t, err)
	}

	assert.Len(t, opened, leads)
	for fp, n := range opened {
		assert.Equal(t, 1, n, "finding_opened fired %d times for %s", n, fp)
	}
	var reason string
	require.NoError(t, testDB.QueryRow(`SELECT stale_reason FROM foundry_findings WHERE ontology_id=? AND status='stale'`, w.ont).Scan(&reason))
	assert.Equal(t, model.StaleActed{}.Code(), reason)
	assert.Equal(t, 1, w.rows(`SELECT COUNT(*) FROM foundry_findings WHERE ontology_id=? AND status='stale'`, w.ont), "only the lead whose gap closed")
}
