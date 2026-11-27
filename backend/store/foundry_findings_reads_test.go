package store_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

func fingerprints(fs []*model.FoundryFinding) []string {
	out := make([]string, len(fs))
	for i, f := range fs {
		out[i] = f.Fingerprint
	}
	return out
}

func TestListFoundryFindings(t *testing.T) {
	ctx := context.Background()
	f := newFindingsFixture(t, "RD1")
	goal := id26("G-RD1")
	// 3 new, 2 acknowledged, 1 accepted, 2 stale, 2 dismissed; scores that tie.
	f.rawFinding(t, "n1", "insight", "new", map[string]any{"score": 0.9})
	f.rawFinding(t, "n2", "change", "new", map[string]any{"score": 0.9, "tab": "health"})
	f.rawFinding(t, "n3", "insight", "new", map[string]any{"score": 0.1})
	f.rawFinding(t, "a1", "insight", "acknowledged", map[string]any{"score": 0.5, "decided_by": "U1", "decided_at": time.Now().UTC()})
	f.rawFinding(t, "a2", "insight", "acknowledged", map[string]any{"score": 0.7, "decided_by": "U1", "decided_at": time.Now().UTC()})
	f.rawFinding(t, "c1", "decision", "accepted", map[string]any{"score": 0.4, "decided_by": "U1", "decided_at": time.Now().UTC(), "accepted_option": "o", "accepted_proof_hash": fingerprint("h")})
	f.rawFinding(t, "s1", "insight", "stale", map[string]any{"score": 0.8})
	f.rawFinding(t, "s2", "insight", "stale", map[string]any{"score": 0.2})
	f.rawFinding(t, "d1", "insight", "dismissed", map[string]any{"score": 0.6})
	f.rawFinding(t, "l1", "lead", "new", map[string]any{"score": 0.95, "goal_id": goal})
	f.rawFinding(t, "l2", "lead", "dismissed", map[string]any{"score": 0.3, "goal_id": goal})

	var all []string
	token := ""
	pages := 0
	for {
		page, next, err := f.db.ListFoundryFindings(ctx, model.FoundryFindingsFilter{OntologyID: f.ontology.ID, PageSize: 3, PageToken: token})
		require.NoError(t, err)
		all = append(all, fingerprints(page)...)
		pages++
		if next == "" {
			break
		}
		token = next
	}
	assert.Equal(t, 4, pages)
	// New by score then fingerprint, acknowledged, accepted, stale, dismissed.
	assert.Equal(t, []string{fingerprint("l1"), fingerprint("n1"), fingerprint("n2"), fingerprint("n3"), fingerprint("a2"), fingerprint("a1"), fingerprint("c1"),
		fingerprint("s1"), fingerprint("s2"), fingerprint("d1"), fingerprint("l2")}, all)

	page, next, err := f.db.ListFoundryFindings(ctx, model.FoundryFindingsFilter{OntologyID: f.ontology.ID, Statuses: []string{"new", "acknowledged"}, Kind: model.FindingInsight})
	require.NoError(t, err)
	assert.Empty(t, next)
	assert.Equal(t, []string{fingerprint("n1"), fingerprint("n3"), fingerprint("a2"), fingerprint("a1")}, fingerprints(page))
	assert.Nil(t, page[0].Proof, "a list never carries a proof")
	assert.Empty(t, page[0].Context)

	page, _, _ = f.db.ListFoundryFindings(ctx, model.FoundryFindingsFilter{OntologyID: f.ontology.ID, Tab: model.TabHealth})
	assert.Equal(t, []string{fingerprint("n2")}, fingerprints(page))
	page, _, _ = f.db.ListFoundryFindings(ctx, model.FoundryFindingsFilter{OntologyID: f.ontology.ID, GoalID: goal, Statuses: []string{"new"}})
	assert.Equal(t, []string{fingerprint("l1")}, fingerprints(page))
	page, _, _ = f.db.ListFoundryFindings(ctx, model.FoundryFindingsFilter{OntologyID: f.ontology.ID, SubjectType: "Company", SubjectID: "l1"})
	assert.Equal(t, []string{fingerprint("l1")}, fingerprints(page), "a lead is found by its subject's hash")
	page, _, _ = f.db.ListFoundryFindings(ctx, model.FoundryFindingsFilter{OntologyID: f.ontology.ID, SubjectType: "Company", SubjectID: "nobody"})
	assert.Empty(t, page)
	page, _, _ = f.db.ListFoundryFindings(ctx, model.FoundryFindingsFilter{OntologyID: f.ontology.ID, PageSize: 1, Statuses: []string{"new"}, WithContext: true})
	require.Len(t, page, 1)
	assert.JSONEq(t, `[]`, string(page[0].Context))
	page, _, _ = f.db.ListFoundryFindings(ctx, model.FoundryFindingsFilter{OntologyID: id26("FO-nobody")})
	assert.Empty(t, page)

	_, _, err = f.db.ListFoundryFindings(ctx, model.FoundryFindingsFilter{OntologyID: f.ontology.ID, PageToken: "garbage!"})
	assert.ErrorIs(t, err, store.ErrInvalidPageToken)
	_, _, err = f.db.ListFoundryFindings(ctx, model.FoundryFindingsFilter{OntologyID: f.ontology.ID, Statuses: []string{"closed"}})
	assert.Error(t, err)

	// A page never holds more than 50.
	page, _, _ = f.db.ListFoundryFindings(ctx, model.FoundryFindingsFilter{OntologyID: f.ontology.ID, PageSize: 5000})
	assert.LessOrEqual(t, len(page), store.FoundryFindingMaxPage)

	// Counts: open findings by kind and tab, how many new; others' are not counted.
	g := f.another(t, "RD1b")
	g.rawFinding(t, "g1", "insight", "new", nil)
	counts, err := f.db.SummarizeFoundryFindings(ctx, []string{f.ontology.ID, g.ontology.ID})
	require.NoError(t, err)
	type key struct {
		o    string
		k    model.FindingKind
		tab  model.FindingTab
		open int64
		nw   int64
	}
	var got []key
	for _, c := range counts {
		got = append(got, key{c.OntologyID, c.Kind, c.Tab, c.Open, c.New})
	}
	assert.ElementsMatch(t, []key{
		{f.ontology.ID, model.FindingChange, model.TabHealth, 1, 1},
		{f.ontology.ID, model.FindingDecision, model.TabDecisions, 1, 0},
		{f.ontology.ID, model.FindingInsight, model.TabDecisions, 4, 2},
		{f.ontology.ID, model.FindingLead, model.TabLeads, 1, 1},
		{g.ontology.ID, model.FindingInsight, model.TabDecisions, 1, 1},
	}, got)
	none, err := f.db.SummarizeFoundryFindings(ctx, nil)
	require.NoError(t, err)
	assert.Empty(t, none)
}

func TestGetFoundryFinding(t *testing.T) {
	ctx := context.Background()
	f := newFindingsFixture(t, "RD2")
	f.claim(t, "w1", "R-RD2")
	f.publish(t, "w1", "R-RD2", insight(t, "a", func(w *store.FoundryFindingWrite) {
		w.Context, w.ReadKeys = []byte(`[{"read":1}]`), []byte(`["abc"]`)
	}))
	got, err := f.db.GetFoundryFinding(ctx, f.ontology.ID, fingerprint("a"))
	require.NoError(t, err)
	assert.JSONEq(t, `[{"read":1}]`, string(got.Context))
	assert.JSONEq(t, `["abc"]`, string(got.ReadKeys))
	require.NotNil(t, got.Proof)
	assert.Nil(t, got.Proof.ExpiredAt)
	assert.Equal(t, model.FamilyVolume, got.Family)
	assert.Equal(t, 1.0, got.Confidence)
	_, err = f.db.GetFoundryFinding(ctx, id26("FO-other"), fingerprint("a"))
	assert.ErrorIs(t, err, store.ErrNotFound, "an ontology reads its own findings")

	// The ones a re-check replays, the longest unchecked first.
	f.publish(t, "w1", "R-RD2", insight(t, "b"), insight(t, "c", func(w *store.FoundryFindingWrite) { w.Kind = model.FindingChange }))
	_, err = testDB.Exec(`UPDATE foundry_findings SET last_checked_at=NOW(6) - INTERVAL 3 DAY WHERE ontology_id=? AND fingerprint=?`, f.ontology.ID, fingerprint("b"))
	require.NoError(t, err)
	check, err := f.db.ListFoundryFindingsToCheck(ctx, f.ontology.ID, nil, 10)
	require.NoError(t, err)
	assert.Equal(t, fingerprint("b"), check[0].Fingerprint)
	assert.Len(t, check, 3)
	require.NotNil(t, check[0].Proof)
	assert.NotEmpty(t, check[0].Context)
	check, err = f.db.ListFoundryFindingsToCheck(ctx, f.ontology.ID, []model.FindingKind{model.FindingChange}, 10)
	require.NoError(t, err)
	assert.Len(t, check, 1)
	check, err = f.db.ListFoundryFindingsToCheck(ctx, f.ontology.ID, nil, 2)
	require.NoError(t, err)
	assert.Len(t, check, 2)

	states, err := f.db.ListFoundryFindingStates(ctx, f.ontology.ID)
	require.NoError(t, err)
	assert.Len(t, states, 3)
}

// A partial grantee's counts are valid while their run is the last published.
func TestFoundryFindingVisibility(t *testing.T) {
	ctx := context.Background()
	f := newFindingsFixture(t, "VI1")
	hash := func(i int) string { return fmt.Sprintf("%064d", i) }
	vis := func(run string, i int) model.FoundryFindingsVisibility {
		return model.FoundryFindingsVisibility{OntologyID: f.ontology.ID, VisibilityHash: hash(i), WorkspaceID: f.ontology.WorkspaceID, RunID: id26(run), Counts: []byte(fmt.Sprintf(`{"n": %d}`, i))}
	}
	f.claim(t, "w1", "R-VI1")
	// A run that has not published has no counts to keep.
	assert.ErrorIs(t, f.db.PutFoundryFindingVisibility(ctx, vis("R-VI1", 1)), store.ErrStale)
	require.NoError(t, f.db.ViewFoundryFindings(ctx, f.ontology.WorkspaceID, f.ontology.ID))
	f.finishRun(t, "w1", "R-VI1")
	require.NoError(t, f.db.PutFoundryFindingVisibility(ctx, vis("R-VI1", 1)))
	got, err := f.db.GetFoundryFindingVisibility(ctx, f.ontology.ID, hash(1))
	require.NoError(t, err)
	assert.JSONEq(t, `{"n": 1}`, string(got.Counts))
	_, err = f.db.GetFoundryFindingVisibility(ctx, f.ontology.ID, hash(2))
	assert.ErrorIs(t, err, store.ErrNotFound)

	// A newer run publishing makes them stale, and a put for the old run is refused.
	f.due(t)
	f.claim(t, "w1", "R-VI2")
	f.finishRun(t, "w1", "R-VI2")
	_, err = f.db.GetFoundryFindingVisibility(ctx, f.ontology.ID, hash(1))
	assert.ErrorIs(t, err, store.ErrNotFound, "valid while its run is the last published")
	assert.ErrorIs(t, f.db.PutFoundryFindingVisibility(ctx, vis("R-VI1", 1)), store.ErrStale)
	require.NoError(t, f.db.PutFoundryFindingVisibility(ctx, vis("R-VI2", 1)))
	_, err = f.db.GetFoundryFindingVisibility(ctx, f.ontology.ID, hash(1))
	require.NoError(t, err)

	// At most 200 an ontology: the oldest are replaced.
	for i := 2; i <= 205; i++ {
		require.NoError(t, f.db.PutFoundryFindingVisibility(ctx, vis("R-VI2", i)))
		_, err := testDB.Exec(`UPDATE foundry_finding_visibility SET created_at=NOW(6) - INTERVAL ? SECOND WHERE ontology_id=? AND visibility_hash=?`, 1000-i, f.ontology.ID, hash(i))
		require.NoError(t, err)
	}
	assert.Equal(t, store.FoundryFindingVisibilityKept, count(t, `SELECT COUNT(*) FROM foundry_finding_visibility WHERE ontology_id=?`, f.ontology.ID))
	_, err = f.db.GetFoundryFindingVisibility(ctx, f.ontology.ID, hash(205))
	assert.NoError(t, err, "the newest stays")
}
