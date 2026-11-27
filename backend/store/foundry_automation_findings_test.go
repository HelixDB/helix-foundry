package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/automation"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// The kinds and families a finding_opened trigger may filter on are the
// store's.
func TestFindingOpenedFiltersAreTheStoresSets(t *testing.T) {
	var kinds, families []string
	for _, k := range model.FindingKinds {
		kinds = append(kinds, string(k))
	}
	for _, f := range model.FindingFamilies {
		families = append(families, string(f))
	}
	require.Equal(t, kinds, automation.FindingKinds)
	require.Equal(t, families, automation.FindingFamilies)
}

// A finding_opened trigger reads its ontology's findings after its cursor by
// (first_seen_at, fingerprint), once they are settled, with their status, kind,
// family, goal and a decision's action kind: ids and enums, never a word. A
// finding of another ontology, one before the cursor, one the cursor names or
// precedes at the same instant, and one not yet settled are not found.
func TestFoundryAutomationFindEndedFindingOpened(t *testing.T) {
	f := newFindingsFixture(t, "AUTOFND")
	ctx := context.Background()
	autos := automationFixture{db: f.db, workspaceID: f.ontology.WorkspaceID, tag: "AUTOFND"}
	a := autos.active(t, 1, "finding_opened", &f.ontology.ID)
	// Its cursor is an hour back, so what follows it has settled.
	cursor := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	_, err := testDB.Exec(`UPDATE foundry_automations SET cursor_at=? WHERE id=?`, cursor, a.ID)
	require.NoError(t, err)
	a, err = f.db.GetFoundryAutomation(ctx, f.ontology.WorkspaceID, a.ID)
	require.NoError(t, err)
	other := f.another(t, "AUTOFND2")
	find := func(a *model.FoundryAutomation, settle time.Duration, limit int) []model.FoundryAutomationEnded {
		t.Helper()
		ended, err := f.db.FindFoundryAutomationEnded(ctx, a, settle, limit)
		require.NoError(t, err)
		return ended
	}
	seen := func(at time.Time) map[string]any { return map[string]any{"first_seen_at": at} }
	with := func(m map[string]any, kv ...any) map[string]any {
		for i := 0; i < len(kv); i += 2 {
			m[kv[i].(string)] = kv[i+1]
		}
		return m
	}

	f.rawFinding(t, "before", "insight", "new", seen(cursor.Add(-time.Minute)))
	f.rawFinding(t, "later", "insight", "new", seen(cursor.Add(2*time.Minute)))
	f.rawFinding(t, "decision", "decision", "acknowledged", with(seen(cursor.Add(time.Minute)), "body_json", `{"action":{"kind":"fix","targets":[]}}`, "decided_by", "U1", "decided_at", time.Now().UTC()))
	f.rawFinding(t, "lead", "lead", "new", seen(cursor.Add(90*time.Second)))
	f.rawFinding(t, "gone", "insight", "dismissed", with(seen(cursor.Add(30*time.Second)), "magnitude_at_dismissal", 0.4, "targets_at_dismissal", "[]"))
	other.rawFinding(t, "elsewhere", "insight", "new", seen(cursor.Add(time.Minute)))
	f.rawFinding(t, "fresh", "insight", "new", seen(time.Now().UTC().Add(time.Hour)))

	got := find(a, 0, 100)
	var ids []string
	for _, e := range got {
		ids = append(ids, e.Cursor.ID)
	}
	require.Equal(t, []string{fingerprint("gone"), fingerprint("decision"), fingerprint("lead"), fingerprint("later")}, ids,
		"in order of first seen, not those before the cursor, of another ontology or unsettled (an hour from now)")
	decision := got[1]
	require.Equal(t, "acknowledged", decision.Outcome)
	require.Equal(t, cursor.Add(time.Minute), decision.Cursor.At.UTC())
	require.Equal(t, &model.FoundryAutomationFinding{OntologyID: f.ontology.ID, Fingerprint: fingerprint("decision"), Kind: "decision", Family: "volume",
		ActionKind: "fix"}, decision.Finding)
	require.Equal(t, "dismissed", got[0].Outcome, "its status is the worker's to judge")
	require.Equal(t, &model.FoundryAutomationFinding{OntologyID: f.ontology.ID, Fingerprint: fingerprint("lead"), Kind: "lead", Family: "hunt",
		GoalID: id26("G-l")}, got[2].Finding)

	require.Len(t, find(a, 0, 2), 2, "a limit")
	require.Empty(t, find(a, time.Hour*24*365, 100), "a settle longer than their age")

	// The cursor names the finding it passed: only what follows is found, at
	// the same instant by fingerprint.
	_, err = testDB.Exec(`UPDATE foundry_automations SET cursor_at=?, cursor_id=? WHERE id=?`, cursor.Add(time.Minute), fingerprint("decision"), a.ID)
	require.NoError(t, err)
	moved, err := f.db.GetFoundryAutomation(ctx, f.ontology.WorkspaceID, a.ID)
	require.NoError(t, err)
	require.Equal(t, fingerprint("decision"), moved.Cursor.ID, "a fingerprint fits a cursor id")
	got = find(moved, 0, 100)
	require.Len(t, got, 2)
	require.Equal(t, fingerprint("lead"), got[0].Cursor.ID)

	f.rawFinding(t, "tie", "insight", "new", seen(cursor.Add(time.Minute)))
	got = find(moved, 0, 100)
	if fingerprint("tie") > fingerprint("decision") {
		require.Equal(t, fingerprint("tie"), got[0].Cursor.ID, "the same instant, a later fingerprint")
	} else {
		require.Len(t, got, 2, "the same instant, an earlier fingerprint: passed")
	}

	// Another workspace's automation of the same target is no one's.
	elsewhere := automationFixture{db: f.db, workspaceID: id26("UWS-AUTOFOTHER"), tag: "AUTOFOTHER"}
	createWorkspace(t, elsewhere.workspaceID)
	stranger := elsewhere.active(t, 1, "finding_opened", &f.ontology.ID)
	require.Empty(t, find(stranger, 0, 100))
}
