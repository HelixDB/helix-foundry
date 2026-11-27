package store_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// findingsFixture is an ontology with a current load, as findings need.
type findingsFixture struct {
	foundryFixture
	loadID, versionID string
}

// newFindingsFixture is an ontology of its own, tagged, with a current load.
// It does not empty the tables, as the other fixtures do (that takes most of
// a minute): every id carries the test's tag, and every read is of its own
// ontology.
func newFindingsFixture(t *testing.T, tag string) findingsFixture {
	t.Helper()
	db := store.NewMySQL(testDB, hostWorkspaces{})
	f := foundryFixture{db: db, ontology: sampleOntology(t, db, id26("FWS-"+tag), tag)}
	v := f.currentLoad(t, tag, customerTOML)
	t.Cleanup(func() { clearFindingsWorkspace(f.ontology.WorkspaceID) })
	return findingsFixture{foundryFixture: f, loadID: id26("FJ-" + tag), versionID: v.ID}
}

// clearFindingsWorkspace deletes what a findings test left in its workspace
// (the tables are not emptied between these tests): queued graph jobs too, as
// a claim takes any.
func clearFindingsWorkspace(workspaceID string) {
	for _, table := range []string{"foundry_load_jobs", "foundry_goals", "foundry_finding_spend", "foundry_findings_settings", "foundry_finding_owed",
		"foundry_finding_runs", "foundry_findings", "foundry_finding_series", "foundry_finding_hypotheses", "foundry_finding_visibility"} {
		_, _ = testDB.Exec("DELETE FROM "+table+" WHERE workspace_id=?", workspaceID)
	}
}

// another is a second ontology of the workspace, with its own current load.
func (f findingsFixture) another(t *testing.T, tag string) findingsFixture {
	t.Helper()
	o := foundryFixture{db: f.db, ontology: sampleOntology(t, f.db, f.ontology.WorkspaceID, tag)}
	v := o.currentLoad(t, tag, customerTOML)
	return findingsFixture{foundryFixture: o, loadID: id26("FJ-" + tag), versionID: v.ID}
}

func (f findingsFixture) due(t *testing.T) {
	t.Helper()
	_, err := testDB.Exec(`UPDATE foundry_finding_owed SET due_at=NOW(6) - INTERVAL 1 SECOND WHERE ontology_id=?`, f.ontology.ID)
	require.NoError(t, err)
}

// claim makes the ontology due and claims it as worker, a run named run.
func (f findingsFixture) claim(t *testing.T, worker, run string) *model.FoundryFindingsClaim {
	t.Helper()
	// No other ontology's run is claimed instead.
	_, err := testDB.Exec(`UPDATE foundry_finding_owed SET due_at=NOW(6) + INTERVAL 1 DAY WHERE ontology_id <> ? AND lease_owner IS NULL`, f.ontology.ID)
	require.NoError(t, err)
	f.due(t)
	claim, err := f.db.ClaimFoundryFindingRun(context.Background(), worker, id26(run), time.Minute)
	require.NoError(t, err)
	require.NotNil(t, claim, "a run is claimed")
	require.Equal(t, f.ontology.ID, claim.Run.OntologyID)
	return claim
}

// takeOver ends the run's lease as an enrichment purge does.
func takeOver(t *testing.T, runID string) {
	t.Helper()
	_, err := testDB.Exec(`UPDATE foundry_finding_runs SET status='stale', active_key=NULL, lease_owner=NULL, lease_until=NULL, finished_at=NOW(6) WHERE id=?`, id26(runID))
	require.NoError(t, err)
}

func count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	require.NoError(t, testDB.QueryRow(query, args...).Scan(&n))
	return n
}

// proofOf is a proof with one live evidence, opaque to the store.
func proofOf(t *testing.T, answer string) (json.RawMessage, string) {
	t.Helper()
	ev, err := findings.NewEvidence("e1", json.RawMessage(`{"query":{}}`), findings.AtLive{Stamp: findings.Stamp{LoadID: "L", VersionID: "V", AskedOn: findings.MustDay("2026-10-27")}},
		json.RawMessage(answer), "/result/count")
	require.NoError(t, err)
	raw, err := findings.MarshalProof(findings.Proof{Evidence: []findings.Evidence{ev}})
	require.NoError(t, err)
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:])
}

// insight is an insight a detector found, opening, whose fingerprint is tag's.
func insight(t *testing.T, tag string, over ...func(*store.FoundryFindingWrite)) store.FoundryFindingWrite {
	t.Helper()
	proof, hash := proofOf(t, `{"result":{"kind":"count","count":5}}`)
	w := store.FoundryFindingWrite{
		Fingerprint: fingerprint(tag), Event: findings.Seen{Strength: findings.Opens{}, Magnitude: 0.5},
		Kind: model.FindingInsight, Family: model.FamilyVolume, Tab: model.TabDecisions, Origin: model.OriginDetector, Challenge: model.ChallengeNone,
		Score: 0.5, Relevance: 1, Magnitude: 0.5, Confidence: 1, Novelty: 1, Template: "volume.insight",
		Text: json.RawMessage(`[{"text":"Invoices "},{"value":"5","slot":"n","evidence":"e1","pointer":"/result/count"}]`), Body: json.RawMessage(`{"k":"insight"}`),
		Targets: json.RawMessage(`[]`), Context: json.RawMessage(`[]`), ReadKeys: json.RawMessage(`[]`), QuotedDocs: json.RawMessage(`[]`),
		Proof: proof, ProofHash: hash, AskedOn: time.Date(2026, 10, 27, 0, 0, 0, 0, time.UTC),
	}
	for _, o := range over {
		o(&w)
	}
	return w
}

// lead is a lead of goal (a 26-character id) about subject, with the given rank.
func lead(t *testing.T, tag, goal, subject string, rank float64, over ...func(*store.FoundryFindingWrite)) store.FoundryFindingWrite {
	t.Helper()
	return insight(t, tag, append([]func(*store.FoundryFindingWrite){func(w *store.FoundryFindingWrite) {
		w.Kind, w.Family, w.Tab, w.Origin = model.FindingLead, model.FamilyHunt, model.TabLeads, model.OriginSeeded
		w.Relevance, w.Magnitude, w.Confidence, w.Score = 1, rank, 1, rank
		w.GoalID, w.CriteriaRev = goal, 1
		w.Subject = &model.FoundryFindingsSubject{Type: "Company", ID: subject, Hash: store.FoundrySubjectHash("Company", subject)}
		w.Event = findings.Seen{Strength: findings.Opens{}, Magnitude: rank}
	}}, over...)...)
}

// lost is a finding a run no longer found.
func lost(tag string, reason model.FindingStaleReason) store.FoundryFindingWrite {
	return store.FoundryFindingWrite{Fingerprint: fingerprint(tag), Event: findings.Lost{Reason: reason}}
}

func (f findingsFixture) publish(t *testing.T, worker, run string, writes ...store.FoundryFindingWrite) store.FoundryFindingPublished {
	t.Helper()
	out, err := f.db.PublishFoundryFindingRun(context.Background(), store.FoundryFindingPublish{WorkerID: worker, RunID: id26(run), Findings: writes})
	require.NoError(t, err)
	return out
}

// finding reads a finding with its proof.
func (f findingsFixture) finding(t *testing.T, tag string) *model.FoundryFinding {
	t.Helper()
	got, err := f.db.GetFoundryFinding(context.Background(), f.ontology.ID, fingerprint(tag))
	require.NoError(t, err)
	return got
}

// finishRun ends a claimed run published.
func (f findingsFixture) finishRun(t *testing.T, worker, run string) bool {
	t.Helper()
	active, err := f.db.FinishFoundryFindingRun(context.Background(), worker, id26(run), model.FoundryFindingsRunEnd{Status: model.FoundryFindingsPublished})
	require.NoError(t, err)
	return active
}

// rawFinding inserts a finding row directly, for retention tests, whose
// columns follow a status: dismissed insights and leads, stale ones.
func (f findingsFixture) rawFinding(t *testing.T, tag, kind, status string, over map[string]any) {
	t.Helper()
	cols := map[string]any{
		"ontology_id": f.ontology.ID, "workspace_id": f.ontology.WorkspaceID, "fingerprint": fingerprint(tag), "kind": kind, "family": "volume", "tab": "decisions",
		"origin": "detector", "challenge": "none", "status": status, "score": 0.5, "relevance": 1, "magnitude": 0.5, "confidence": 1, "novelty": 1, "template": "t",
		"text_json": "[]", "body_json": "{}", "targets_json": "[]", "context_json": "[]", "read_keys": "[]", "quoted_docs": "[]", "first_run_id": "R", "last_run_id": "R",
		"last_load_id": "L", "first_seen_at": time.Now().UTC(), "last_seen_at": time.Now().UTC(), "last_measured_at": time.Now().UTC(), "last_checked_at": time.Now().UTC(),
	}
	switch status {
	case "dismissed":
		cols["decided_by"], cols["decided_at"] = "U1", time.Now().UTC()
		if kind == "lead" {
			cols["dismiss_reason"] = "not_a_fit"
		} else {
			cols["magnitude_at_dismissal"], cols["targets_at_dismissal"] = 0.4, "[]"
		}
	case "stale":
		cols["was_status"], cols["stale_reason"], cols["stale_at"] = "new", "not_refound", time.Now().UTC()
	}
	if kind == "lead" {
		cols["family"], cols["tab"], cols["origin"] = "hunt", "leads", "seeded"
		cols["goal_id"], cols["subject_hash"], cols["subject_type"], cols["criteria_rev"] = id26("G-"+tag[:1]), store.FoundrySubjectHash("Company", tag), "Company", 1
		if status != "dismissed" {
			cols["subject_id"] = tag
		}
	}
	for k, v := range over {
		cols[k] = v
	}
	names, marks, args := []string{}, []string{}, []any{}
	for k, v := range cols {
		names, marks, args = append(names, "`"+k+"`"), append(marks, "?"), append(args, v)
	}
	_, err := testDB.Exec("INSERT INTO foundry_findings ("+strings.Join(names, ", ")+") VALUES ("+strings.Join(marks, ", ")+")", args...)
	require.NoError(t, err, fmt.Sprintf("raw finding %s", tag))
}

// owedOf is what an ontology owes, as a tuple.
func owedOf(ctx context.Context, db store.Store, ontologyID string) (due time.Time, reason model.FoundryFindingsReason, held bool, leased bool, err error) {
	o, err := db.FoundryFindingsOwed(ctx, ontologyID)
	return o.Due, o.Reason, o.Held, o.Leased, err
}
