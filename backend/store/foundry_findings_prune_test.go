package store_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

func (f findingsFixture) ageStale(t *testing.T, tag string, days int) {
	t.Helper()
	_, err := testDB.Exec(`UPDATE foundry_findings SET stale_at=NOW(6) - INTERVAL ? DAY WHERE ontology_id=? AND fingerprint=?`, days, f.ontology.ID, fingerprint(tag))
	require.NoError(t, err)
}

func (f findingsFixture) goalNow(t *testing.T, tag string) *model.FoundryGoal {
	t.Helper()
	g, err := f.db.GetFoundryGoal(context.Background(), f.ontology.ID, id26("G-"+tag))
	require.NoError(t, err)
	return g
}

// A stale finding's answers are stripped after 30 days and the row deleted after 90.
func TestPruneFoundryFindingsStale(t *testing.T) {
	ctx := context.Background()
	f := newFindingsFixture(t, "PR1")
	f.claim(t, "w1", "R-PR1")
	f.publish(t, "w1", "R-PR1", insight(t, "young"), insight(t, "mid"), insight(t, "old"))
	for _, tag := range []string{"young", "mid", "old"} {
		f.publish(t, "w1", "R-PR1", lost(tag, model.StaleNotRefound{}))
	}
	f.ageStale(t, "young", 10)
	f.ageStale(t, "mid", 31)
	f.ageStale(t, "old", 91)

	stripped, deleted, err := f.db.PruneFoundryFindings(ctx, 100)
	require.NoError(t, err)
	assert.Equal(t, 1, deleted)
	assert.GreaterOrEqual(t, stripped, 1)
	_, err = f.db.GetFoundryFinding(ctx, f.ontology.ID, fingerprint("old"))
	assert.ErrorIs(t, err, store.ErrNotFound)
	assert.Equal(t, 0, count(t, `SELECT COUNT(*) FROM foundry_finding_proofs WHERE ontology_id=? AND fingerprint=?`, f.ontology.ID, fingerprint("old")), "its proof goes with it")

	young, mid := f.finding(t, "young"), f.finding(t, "mid")
	assert.Nil(t, young.Proof.ExpiredAt)
	require.NotNil(t, mid.Proof.ExpiredAt, "30 days on, its answers are stripped")
	var proof struct {
		Evidence []struct {
			Answer   json.RawMessage `json:"answer"`
			Resolved map[string]any  `json:"resolved"`
		} `json:"evidence"`
	}
	require.NoError(t, json.Unmarshal(mid.Proof.JSON, &proof))
	require.NotEmpty(t, proof.Evidence)
	assert.Equal(t, "null", string(proof.Evidence[0].Answer))
	assert.Empty(t, proof.Evidence[0].Resolved)
	assert.Contains(t, string(mid.Text), "—", "the numbers of its text are neutral")
	assert.NotContains(t, string(mid.Text), `"5"`)
	assert.Contains(t, string(young.Text), `"5"`)
	again, _, err := f.db.PruneFoundryFindings(ctx, 100)
	require.NoError(t, err)
	assert.Zero(t, again, "stripped once")
	assert.Equal(t, "stale", mid.Status.Name())
}

func TestFoundryFindingsRetentionCaps(t *testing.T) {
	ctx := context.Background()
	f := newFindingsFixture(t, "PR2")
	goal := id26("G-PR2")
	require.NoError(t, f.db.ViewFoundryFindings(ctx, f.ontology.WorkspaceID, f.ontology.ID), "viewed: active, so each run's end leaves a row")
	// 505 dismissed insights, newest decided last; a dismissed lead past a year, and 2,003 of a goal.
	for i := range 505 {
		f.rawFinding(t, fmt.Sprintf("d%03d", i), "insight", "dismissed", map[string]any{"decided_at": time.Now().UTC().Add(-time.Duration(1000-i) * time.Minute)})
	}
	f.rawFinding(t, "oldlead", "lead", "dismissed", map[string]any{"goal_id": goal, "decided_at": time.Now().UTC().AddDate(-1, 0, -2)})
	f.rawFinding(t, "newlead", "lead", "dismissed", map[string]any{"goal_id": goal, "decided_at": time.Now().UTC()})
	_, err := testDB.Exec(`INSERT /*+ SET_VAR(cte_max_recursion_depth=3000) */ INTO foundry_findings (ontology_id, workspace_id, fingerprint, kind, family, tab, origin, challenge, status,
  score, relevance, magnitude, confidence, novelty, template, text_json, body_json, targets_json, context_json, read_keys, quoted_docs, goal_id, subject_hash, subject_type,
  criteria_rev, dismiss_reason, decided_by, decided_at, first_run_id, last_run_id, last_load_id, first_seen_at, last_seen_at, last_measured_at, last_checked_at)
SELECT ?, ?, SHA2(CONCAT('bulk', seq), 256), 'lead', 'hunt', 'leads', 'seeded', 'none', 'dismissed', 0, 0, 0, 0, 0, 't', '[]', '{}', '[]', '[]', '[]', '[]', ?,
  UNHEX(SHA2(seq, 256)), 'Company', 1, 'not_a_fit', 'U', NOW(6) - INTERVAL seq SECOND, 'R', 'R', 'L', NOW(6), NOW(6), NOW(6), NOW(6)
FROM (WITH RECURSIVE n(seq) AS (SELECT 1 UNION ALL SELECT seq + 1 FROM n WHERE seq < 2003) SELECT seq FROM n) s`, f.ontology.ID, f.ontology.WorkspaceID, goal)
	require.NoError(t, err)
	sid := fmt.Sprintf("%064d", 3)
	old := time.Now().UTC().AddDate(0, 0, -91)
	var notebook []model.FoundryFindingsHypothesis
	notebook = append(notebook, hypothesis(f, "hd0", sid, model.HypDropped{Reason: model.DropFaded, At: old}),
		hypothesis(f, "hd1", sid, model.HypDropped{Reason: model.DropFaded, At: old}),
		hypothesis(f, "hd2", sid, model.HypDropped{Reason: model.DropFaded, At: time.Now().UTC()}))
	for i := range 503 {
		notebook = append(notebook, hypothesis(f, fmt.Sprintf("hx%03d", i), sid, model.HypDismissed{At: time.Now().UTC().Add(-time.Duration(1000-i) * time.Minute), MagnitudeAt: 0.1}))
	}
	f.claim(t, "w1", "R-PR2")
	require.NoError(t, f.db.SaveFoundryFindingHypotheses(ctx, "w1", id26("R-PR2"), notebook))
	// The run's end applies the caps.
	f.finishRun(t, "w1", "R-PR2")

	assert.Equal(t, 500, count(t, `SELECT COUNT(*) FROM foundry_findings WHERE ontology_id=? AND status='dismissed' AND kind<>'lead'`, f.ontology.ID), "500 dismissed, the oldest decided deleted")
	_, err = f.db.GetFoundryFinding(ctx, f.ontology.ID, fingerprint("d000"))
	assert.ErrorIs(t, err, store.ErrNotFound)
	_, err = f.db.GetFoundryFinding(ctx, f.ontology.ID, fingerprint("d504"))
	assert.NoError(t, err, "the newest stays")
	_, err = f.db.GetFoundryFinding(ctx, f.ontology.ID, fingerprint("oldlead"))
	assert.ErrorIs(t, err, store.ErrNotFound, "a dismissed lead is kept a year")
	assert.Equal(t, 2000, count(t, `SELECT COUNT(*) FROM foundry_findings WHERE ontology_id=? AND kind='lead' AND status='dismissed'`, f.ontology.ID), "2,000 a goal, the oldest first")
	_, err = f.db.GetFoundryFinding(ctx, f.ontology.ID, fingerprint("newlead"))
	assert.NoError(t, err)
	assert.Equal(t, 1, count(t, `SELECT COUNT(*) FROM foundry_finding_hypotheses WHERE ontology_id=? AND state='dropped'`, f.ontology.ID), "a dropped hypothesis is deleted at 90 days")
	assert.Equal(t, 500, count(t, `SELECT COUNT(*) FROM foundry_finding_hypotheses WHERE ontology_id=? AND state='dismissed'`, f.ontology.ID), "500 dismissed ones, the oldest deleted")
}

// Deleting a document strips what quotes it and drops what cites it.
func TestFoundryFindingsDocumentDelete(t *testing.T) {
	ctx := context.Background()
	f := newFindingsFixture(t, "DD1")
	doc := f.uploaded(t, "DD1-doc")
	f.finish(t, "w1", "dd1x", model.FoundryGraphJobSucceeded, doc)
	f.claim(t, "w1", "R-DD1")
	f.publish(t, "w1", "R-DD1",
		insight(t, "quoting", func(w *store.FoundryFindingWrite) { w.QuotedDocs = json.RawMessage(fmt.Sprintf(`[%q]`, doc)) }),
		insight(t, "other", func(w *store.FoundryFindingWrite) { w.QuotedDocs = json.RawMessage(`["another-doc"]`) }),
		insight(t, "emerging", func(w *store.FoundryFindingWrite) {
			w.Kind, w.QuotedDocs = model.FindingEmerging, json.RawMessage(`[]`)
		}))
	watch := hypothesis(f, "w", "", model.HypWatching{})
	watch.Origin, watch.Lens, watch.Test, watch.SeriesID = "lens", "risk", model.WatchTest{Spec: []byte(`{}`)}, ""
	watch.QuotedDocs = json.RawMessage(fmt.Sprintf(`[%q]`, doc))
	emerging := hypothesis(f, "emerging", "", model.HypEmerging{Finding: fingerprint("emerging"), At: time.Now().UTC()})
	emerging.Origin, emerging.Lens, emerging.Test, emerging.SeriesID = "lens", "risk", model.WatchTest{Spec: []byte(`{}`)}, ""
	emerging.QuotedDocs = watch.QuotedDocs
	keep := hypothesis(f, "keep", fmt.Sprintf("%064d", 9), model.HypWatching{})
	require.NoError(t, f.db.SaveFoundryFindingHypotheses(ctx, "w1", id26("R-DD1"), []model.FoundryFindingsHypothesis{watch, emerging, keep}))
	require.NoError(t, f.db.SaveFoundryFindingCandidates(ctx, "w1", id26("R-DD1"), []model.FoundryFindingsCandidate{
		{Seq: 1, Lens: "risk", Verdict: "rejected", JSON: []byte(fmt.Sprintf(`{"quote": {"doc": %q}}`, doc))}, {Seq: 2, Lens: "risk", Verdict: "rejected", JSON: []byte(`{"quote": {"doc": "x"}}`)}}))
	f.finishRun(t, "w1", "R-DD1")
	_, err := testDB.Exec(`DELETE FROM foundry_finding_owed WHERE ontology_id=?`, f.ontology.ID)
	require.NoError(t, err)

	require.NoError(t, f.db.DeleteFoundryDocument(ctx, f.ontology.WorkspaceID, doc))

	assert.NotNil(t, f.finding(t, "quoting").Proof.ExpiredAt, "the proof that quoted it is stripped")
	assert.Nil(t, f.finding(t, "other").Proof.ExpiredAt)
	assert.Contains(t, string(f.finding(t, "quoting").Text), "—")
	hyps, err := f.db.ListFoundryFindingHypotheses(ctx, f.ontology.ID)
	require.NoError(t, err)
	states := map[string]string{}
	for _, h := range hyps {
		states[h.Fingerprint] = h.State.Name()
		if h.Fingerprint == fingerprint("w") {
			assert.Equal(t, model.DropSourceGone, h.State.(model.HypDropped).Reason)
		}
	}
	assert.Equal(t, map[string]string{fingerprint("w"): "dropped", fingerprint("emerging"): "dropped", fingerprint("keep"): "watching"}, states)
	assert.Equal(t, "stale", f.finding(t, "emerging").Status.Name(), "the finding it was promoted to goes stale")
	cands, err := f.db.ListFoundryFindingCandidates(ctx, f.ontology.ID, id26("R-DD1"))
	require.NoError(t, err)
	require.Len(t, cands, 1, "the candidate naming it is deleted")
	assert.Equal(t, uint32(2), cands[0].Seq)
	o, err := f.db.FoundryFindingsOwed(ctx, f.ontology.ID)
	require.NoError(t, err)
	assert.Equal(t, model.FoundryFindingsRecheck, o.Reason, "findings that rest on it are re-checked")
}

func TestStripFoundryProof(t *testing.T) {
	text := []byte(`[{"text":"Invoices "},{"value":"412","slot":"n","evidence":"e1","pointer":"/count"},{"text":" in "},{"value":"Acme","slot":"who","evidence":"","pointer":""}]`)
	_, neutral := store.StripFoundryProof([]byte(`not json`), text)
	assert.Contains(t, string(neutral), `"—"`)
	assert.NotContains(t, string(neutral), "412")
	// Text that does not parse is left as it is.
	_, same := store.StripFoundryProof([]byte(`{}`), []byte(`not json`))
	assert.Equal(t, "not json", string(same))
}

// Deleting the ontology deletes what its findings hold; its month's spend stays.
func TestFoundryFindingsOntologyDelete(t *testing.T) {
	ctx := context.Background()
	f := newFindingsFixture(t, "OD1")
	f.claim(t, "w1", "R-OD1")
	f.publish(t, "w1", "R-OD1", insight(t, "a"))
	f.saveMeasures(t, "R-OD1", answeredMeasure("count|T", f, 1, 1))
	require.NoError(t, f.db.CreateFoundryGoal(ctx, f.goal("OD1", hunt(`{"c":1}`))))
	_, err := f.reserve(model.FoundryFindingsSwarm, 10, 100)
	require.NoError(t, err)

	require.NoError(t, f.db.DeleteFoundryOntology(ctx, f.ontology.WorkspaceID, f.ontology.ID, id26("FN-D-OD1")))
	for _, table := range []string{"foundry_findings", "foundry_finding_proofs", "foundry_finding_measures", "foundry_finding_runs", "foundry_finding_owed", "foundry_goals"} {
		assert.Equal(t, 0, count(t, `SELECT COUNT(*) FROM `+table+` WHERE ontology_id=?`, f.ontology.ID), table)
	}
	assert.Equal(t, 1, count(t, `SELECT COUNT(*) FROM foundry_finding_spend WHERE ontology_id=?`, f.ontology.ID), "the month's spend stays")
	// The run in flight finds nothing to write to.
	_, err = f.db.PublishFoundryFindingRun(ctx, store.FoundryFindingPublish{WorkerID: "w1", RunID: id26("R-OD1"), Findings: []store.FoundryFindingWrite{insight(t, "b")}})
	assert.ErrorIs(t, err, store.ErrStale)
}

// Turning enrichment off takes over the runs in flight, deletes what they
// measured and holds the ontology until its clean load is current.
func TestFoundryFindingsEnrichmentPurge(t *testing.T) {
	ctx := context.Background()
	f := newFindingsFixture(t, "EP9")
	ws := f.ontology.WorkspaceID
	require.NoError(t, f.db.SetFoundryEnrichmentConsent(ctx, consent(ws, "on", true, 50_000)))
	// The current load applied profiles: claim a fresh load's job, apply, finish.
	job := f.claimedLoad(t, "EP9-1")
	_, err := f.db.StartFoundryLoadEnrichment(ctx, "graph", job)
	require.NoError(t, err)
	require.NoError(t, f.db.EndPreparedFoundryLoadEnrichment(ctx, job.LoadID, "graph", model.FoundryEnrichmentPrepared{
		End: model.EndFoundryEnrichment(model.FoundryEnrichmentDone), CarriedKey: "c", ResultsKey: "r", Applied: model.FoundryEnrichmentApplied{Key: "c", SHA256: "aa"}}))
	_, err = f.db.FinishFoundryGraphJob(ctx, job.ID, "graph", model.FoundryGraphJobOutcome{Status: model.FoundryGraphJobSucceeded, IngestDone: true, Next: next("EP9-1")})
	require.NoError(t, err)
	f.loadID, f.versionID = job.LoadID, job.VersionID
	f.claim(t, "w1", "R-EP9")
	f.publish(t, "w1", "R-EP9", insight(t, "a"))
	f.saveMeasures(t, "R-EP9", answeredMeasure("count|T", f, 1, 1))
	require.NoError(t, f.db.CreateFoundryGoal(ctx, f.goal("EP9", hunt(`{"c":1}`))))
	_, err = testDB.Exec(`UPDATE foundry_goals SET hunt_cursor='{"k":1}', hunt_mark='{}' WHERE id=?`, id26("G-EP9"))
	require.NoError(t, err)

	require.NoError(t, f.db.SetFoundryEnrichmentConsent(ctx, consent(ws, "off", false, 50_000)))

	// The run in flight can publish nothing more, and the lease is gone.
	_, err = f.db.PublishFoundryFindingRun(ctx, store.FoundryFindingPublish{WorkerID: "w1", RunID: id26("R-EP9"), Findings: []store.FoundryFindingWrite{insight(t, "b")}})
	assert.ErrorIs(t, err, store.ErrStale)
	assert.ErrorIs(t, f.db.RenewFoundryFindingRun(ctx, "w1", id26("R-EP9"), time.Minute, 0), store.ErrStale)
	_, err = f.db.FinishFoundryFindingRun(ctx, "w1", id26("R-EP9"), model.FoundryFindingsRunEnd{Status: model.FoundryFindingsPublished})
	assert.ErrorIs(t, err, store.ErrStale)
	run, err := f.db.GetFoundryFindingRun(ctx, f.ontology.ID, id26("R-EP9"))
	require.NoError(t, err)
	assert.Equal(t, model.FoundryFindingsStale, run.Status)
	for _, table := range []string{"foundry_findings", "foundry_finding_proofs", "foundry_finding_measures"} {
		assert.Equal(t, 0, count(t, `SELECT COUNT(*) FROM `+table+` WHERE ontology_id=?`, f.ontology.ID), table)
	}
	g := f.goalNow(t, "EP9")
	assert.Empty(t, g.HuntCursor, "the hunt starts over")
	assert.Empty(t, g.HuntMark)
	o, err := f.db.FoundryFindingsOwed(ctx, f.ontology.ID)
	require.NoError(t, err)
	assert.True(t, o.Held)
	assert.False(t, o.Leased)

	// Held: nothing claims it, whatever is due.
	_, err = testDB.Exec(`UPDATE foundry_finding_owed SET due_at=NOW(6) - INTERVAL 1 SECOND WHERE ontology_id=?`, f.ontology.ID)
	require.NoError(t, err)
	none, err := f.db.ClaimFoundryFindingRun(ctx, "w1", id26("R-EP9b"), time.Minute)
	require.NoError(t, err)
	assert.Nil(t, none)
	// An owe while held keeps the hold.
	require.NoError(t, f.db.CreateFoundryGoal(ctx, f.goal("EP9b", hunt(`{"c":2}`))))
	o, _ = f.db.FoundryFindingsOwed(ctx, f.ontology.ID)
	assert.True(t, o.Held)

	// The purge queues a clean load; when it is current the hold is released: a full run, due now.
	step, err := f.db.AdvanceFoundryEnrichmentPurge(ctx, f.ontology.ID, &model.FoundryGraphJob{ID: id26("FJ-EP9-clean")}, id26("FN-EP9"), time.Hour, 3)
	require.NoError(t, err)
	require.Equal(t, model.FoundryEnrichmentPurgeQueued, step)
	j, err := f.db.ClaimFoundryGraphJob(ctx, "graph", time.Minute)
	require.NoError(t, err)
	require.NotNil(t, j)
	_, err = f.db.FinishFoundryGraphJob(ctx, j.ID, "graph", model.FoundryGraphJobOutcome{Status: model.FoundryGraphJobSucceeded, IngestDone: true, Next: next("EP9-c")})
	require.NoError(t, err)
	o, _ = f.db.FoundryFindingsOwed(ctx, f.ontology.ID)
	assert.True(t, o.Held, "a clean load that ended is not yet the purge's end")
	step, err = f.db.AdvanceFoundryEnrichmentPurge(ctx, f.ontology.ID, &model.FoundryGraphJob{ID: id26("FJ-EP9-clean2")}, id26("FN-EP9b"), time.Hour, 3)
	require.NoError(t, err)
	assert.Equal(t, model.FoundryEnrichmentPurgeDone, step)
	o, err = f.db.FoundryFindingsOwed(ctx, f.ontology.ID)
	require.NoError(t, err)
	assert.False(t, o.Held, "the clean load is current")
	assert.Equal(t, model.FoundryFindingsFull, o.Reason)
	assert.True(t, o.Due.Before(time.Now().Add(time.Minute)))
	assert.NotNil(t, f.goalNow(t, "EP9").H1DueAt, "every hunt's pass starts over")
}
