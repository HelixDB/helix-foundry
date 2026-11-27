package store_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

func status(f *model.FoundryFinding) string { return f.Status.Name() }

// A finding is written as what findings.Next makes of its row.
func TestFoundryFindingPublishLifecycle(t *testing.T) {
	ctx := context.Background()

	t.Run("new, seen again, lost, found again", func(t *testing.T) {
		f := newFindingsFixture(t, "PL1")
		f.claim(t, "w1", "R-PL1")
		out := f.publish(t, "w1", "R-PL1", insight(t, "a"))
		assert.Equal(t, 1, out.Written)
		require.Len(t, out.Opened, 1)
		assert.Equal(t, fingerprint("a"), out.Opened[0].Fingerprint)
		assert.False(t, out.Opened[0].Reopened)
		got := f.finding(t, "a")
		assert.Equal(t, "new", status(got))
		require.NotNil(t, got.Proof)
		assert.Equal(t, id26("R-PL1"), got.FirstRunID)

		// Seen again: still new, the proof replaced, nothing opens.
		proof, hash := proofOf(t, `{"result":{"kind":"count","count":9}}`)
		out = f.publish(t, "w1", "R-PL1", insight(t, "a", func(w *store.FoundryFindingWrite) { w.Proof, w.ProofHash = proof, hash }))
		assert.Empty(t, out.Opened)
		got = f.finding(t, "a")
		assert.Equal(t, hash, got.Proof.Hash)

		// Not found: stale, the proof kept.
		out = f.publish(t, "w1", "R-PL1", lost("a", model.StaleNotRefound{}))
		got = f.finding(t, "a")
		stale, ok := got.Status.(model.FindingStale)
		require.True(t, ok, "%T", got.Status)
		assert.Equal(t, "not_refound", stale.Reason.Code())
		assert.Equal(t, "new", stale.Was.Name())
		assert.NotNil(t, got.StaleAt)
		require.NotNil(t, got.Proof, "a stale finding keeps its proof until it expires")

		// Lost again: no change. Seen with Keeps: still stale. Seen opening: back to what it was, silently.
		stamp := *got.StaleAt
		f.publish(t, "w1", "R-PL1", lost("a", model.StaleDataChanged{Claim: "c", Before: "1", After: "2"}))
		assert.Equal(t, "not_refound", f.finding(t, "a").Status.(model.FindingStale).Reason.Code())
		assert.True(t, stamp.Equal(*f.finding(t, "a").StaleAt))
		f.publish(t, "w1", "R-PL1", insight(t, "a", func(w *store.FoundryFindingWrite) { w.Event = findings.Seen{Strength: findings.Keeps{}} }))
		assert.Equal(t, "stale", status(f.finding(t, "a")))
		out = f.publish(t, "w1", "R-PL1", insight(t, "a"))
		assert.Empty(t, out.Opened, "stale to what it was is silent")
		got = f.finding(t, "a")
		assert.Equal(t, "new", status(got))
		assert.Nil(t, got.StaleAt)

		// Keeps of a finding that does not exist writes nothing.
		out = f.publish(t, "w1", "R-PL1", insight(t, "none", func(w *store.FoundryFindingWrite) { w.Event = findings.Seen{Strength: findings.Keeps{}} }))
		assert.Zero(t, out.Written)
		_, err := f.db.GetFoundryFinding(ctx, f.ontology.ID, fingerprint("none"))
		assert.ErrorIs(t, err, store.ErrNotFound)

		// A bad transition (Lost of a finding that is not there) is an error, nothing written.
		_, err = f.db.PublishFoundryFindingRun(ctx, store.FoundryFindingPublish{WorkerID: "w1", RunID: id26("R-PL1"), Findings: []store.FoundryFindingWrite{lost("ghost", model.StaleNotRefound{})}})
		assert.ErrorIs(t, err, findings.ErrBadTransition)
	})

	t.Run("a person's decisions survive a run, and a dismissed finding keeps no proof", func(t *testing.T) {
		f := newFindingsFixture(t, "PL2")
		f.claim(t, "w1", "R-PL2")
		f.publish(t, "w1", "R-PL2", insight(t, "a"), insight(t, "b", func(w *store.FoundryFindingWrite) {
			w.Kind, w.Magnitude = model.FindingChange, 0.4
		}))
		_, err := f.db.DecideFoundryFinding(ctx, f.ontology.ID, fingerprint("a"), id26("U1"), findings.Acknowledge{})
		require.NoError(t, err)
		out := f.publish(t, "w1", "R-PL2", insight(t, "a"))
		assert.Empty(t, out.Opened)
		got := f.finding(t, "a")
		assert.Equal(t, "acknowledged", status(got))
		assert.Equal(t, id26("U1"), got.DecidedBy)

		// Dismissed: no proof; seen again at the same size, it stays dismissed and keeps none.
		got, err = f.db.DecideFoundryFinding(ctx, f.ontology.ID, fingerprint("b"), id26("U1"), findings.Dismiss{Magnitude: 0.4})
		require.NoError(t, err)
		assert.Equal(t, "dismissed", status(got))
		assert.Equal(t, 0, count(t, `SELECT COUNT(*) FROM foundry_finding_proofs WHERE ontology_id=? AND fingerprint=?`, f.ontology.ID, fingerprint("b")))
		out = f.publish(t, "w1", "R-PL2", insight(t, "b", func(w *store.FoundryFindingWrite) { w.Kind, w.Magnitude = model.FindingChange, 0.5 }))
		assert.Empty(t, out.Opened)
		assert.Equal(t, 0, count(t, `SELECT COUNT(*) FROM foundry_finding_proofs WHERE ontology_id=? AND fingerprint=?`, f.ontology.ID, fingerprint("b")))
		assert.Equal(t, "dismissed", status(f.finding(t, "b")))

		// Twice the magnitude reopens it: new again, opened, with a proof.
		out = f.publish(t, "w1", "R-PL2", insight(t, "b", func(w *store.FoundryFindingWrite) {
			w.Kind, w.Event = model.FindingChange, findings.Seen{Strength: findings.Opens{}, Magnitude: 0.9}
		}))
		require.Len(t, out.Opened, 1)
		assert.True(t, out.Opened[0].Reopened)
		got = f.finding(t, "b")
		assert.Equal(t, "new", status(got))
		require.NotNil(t, got.Proof)
		assert.Empty(t, got.DecidedBy)
		assert.Equal(t, 0, count(t, `SELECT COUNT(*) FROM foundry_findings WHERE ontology_id=? AND fingerprint=? AND (magnitude_at_dismissal IS NOT NULL OR decided_by IS NOT NULL)`, f.ontology.ID, fingerprint("b")))
	})

	t.Run("an accepted decision stays accepted when stale and when found again", func(t *testing.T) {
		f := newFindingsFixture(t, "PL3")
		f.claim(t, "w1", "R-PL3")
		w := insight(t, "d", func(w *store.FoundryFindingWrite) { w.Kind = model.FindingDecision })
		f.publish(t, "w1", "R-PL3", w)
		_, err := f.db.DecideFoundryFinding(ctx, f.ontology.ID, fingerprint("d"), id26("U1"), findings.Accept{Option: "o1", ProofHash: "not the hash"})
		assert.ErrorIs(t, err, store.ErrConflict, "the person saw another proof")
		_, err = f.db.DecideFoundryFinding(ctx, f.ontology.ID, fingerprint("d"), id26("U1"), findings.Accept{Option: "o1", ProofHash: w.ProofHash})
		require.NoError(t, err)
		f.publish(t, "w1", "R-PL3", lost("d", model.StaleFlipped{Flip: "f1"}))
		got := f.finding(t, "d")
		stale := got.Status.(model.FindingStale)
		assert.Equal(t, model.FindingAccepted{Option: "o1", ProofHash: w.ProofHash}, stale.Was)
		assert.Equal(t, id26("U1"), got.DecidedBy)
		f.publish(t, "w1", "R-PL3", w)
		got = f.finding(t, "d")
		assert.Equal(t, model.FindingAccepted{Option: "o1", ProofHash: w.ProofHash}, got.Status)
		_, err = f.db.DecideFoundryFinding(ctx, f.ontology.ID, fingerprint("d"), id26("U1"), findings.Accept{Option: "o2", ProofHash: w.ProofHash})
		assert.ErrorIs(t, err, findings.ErrBadTransition, "an accepted decision is accepted once")
		_, err = f.db.DecideFoundryFinding(ctx, f.ontology.ID, fingerprint("a-insight"), id26("U1"), findings.Acknowledge{})
		assert.ErrorIs(t, err, store.ErrNotFound)
		_, err = f.db.DecideFoundryFinding(ctx, f.ontology.ID, fingerprint("d"), id26("U1"), findings.Seen{})
		assert.Error(t, err, "a person only acknowledges, accepts, dismisses and restores")
	})
}

// A lead is dismissed with a reason, keeps no subject key, and comes back by
// the rule of its reason.
func TestFoundryLeadLifecycle(t *testing.T) {
	ctx := context.Background()
	f := newFindingsFixture(t, "LL1")
	goal := id26("G-LL1")
	f.claim(t, "w1", "R-LL1")
	out := f.publish(t, "w1", "R-LL1", lead(t, "l1", goal, "acme.com", 0.8), lead(t, "l2", goal, "beta.com", 0.7), lead(t, "l3", goal, "gamma.com", 0.6))
	require.Len(t, out.Opened, 3)
	got := f.finding(t, "l1")
	require.NotNil(t, got.Subject)
	assert.Equal(t, "acme.com", got.Subject.ID)
	assert.Equal(t, goal, *got.GoalID)

	_, err := f.db.DecideFoundryFinding(ctx, f.ontology.ID, fingerprint("l1"), id26("U1"), findings.Dismiss{})
	assert.ErrorIs(t, err, findings.ErrBadTransition, "a lead is dismissed with a reason")
	handled, notFit := model.DismissAlreadyHandled, model.DismissNotAFit
	march := findings.MustDay("2026-03-01")
	got, err = f.db.DecideFoundryFinding(ctx, f.ontology.ID, fingerprint("l1"), id26("U1"), findings.Dismiss{Reason: &handled, SuccessOn: &march})
	require.NoError(t, err)
	assert.Equal(t, "dismissed", status(got))
	assert.Empty(t, got.Subject.ID, "no subject key once dismissed")
	assert.NotEmpty(t, got.Subject.Hash, "only its hash")
	_, err = f.db.DecideFoundryFinding(ctx, f.ontology.ID, fingerprint("l2"), id26("U1"), findings.Dismiss{Reason: &notFit})
	require.NoError(t, err)
	assert.Equal(t, 0, count(t, `SELECT COUNT(*) FROM foundry_finding_proofs WHERE ontology_id=? AND fingerprint IN (?, ?)`, f.ontology.ID, fingerprint("l1"), fingerprint("l2")))

	ex, err := f.db.ListFoundryLeadExclusions(ctx, f.ontology.ID, goal)
	require.NoError(t, err)
	require.Len(t, ex, 2)
	byFp := map[string]model.FoundryLeadExclusion{}
	for _, e := range ex {
		byFp[e.Fingerprint] = e
	}
	assert.Equal(t, model.DismissAlreadyHandled, byFp[fingerprint("l1")].Reason)
	require.NotNil(t, byFp[fingerprint("l1")].SuccessOn)
	assert.Equal(t, store.FoundrySubjectHash("Company", "acme.com"), byFp[fingerprint("l1")].SubjectHash)

	// The same success date, or none: still dismissed. A later one reopens an already_handled lead.
	out = f.publish(t, "w1", "R-LL1", lead(t, "l1", goal, "acme.com", 0.8, func(w *store.FoundryFindingWrite) {
		w.Event = findings.Seen{Strength: findings.Opens{}, SuccessOn: &march}
	}))
	assert.Empty(t, out.Opened)
	assert.Equal(t, "dismissed", status(f.finding(t, "l1")))
	later := findings.MustDay("2026-09-01")
	out = f.publish(t, "w1", "R-LL1", lead(t, "l1", goal, "acme.com", 0.8, func(w *store.FoundryFindingWrite) {
		w.Event = findings.Seen{Strength: findings.Opens{}, SuccessOn: &later}
	}))
	require.Len(t, out.Opened, 1)
	got = f.finding(t, "l1")
	assert.Equal(t, "new", status(got))
	assert.Equal(t, "acme.com", got.Subject.ID, "the subject is known again with its proof")
	require.NotNil(t, got.Proof)

	// A not_a_fit lead never comes back by a run, whatever it finds.
	out = f.publish(t, "w1", "R-LL1", lead(t, "l2", goal, "beta.com", 0.99, func(w *store.FoundryFindingWrite) {
		w.Event = findings.Seen{Strength: findings.Opens{}, SuccessOn: &later}
	}))
	assert.Empty(t, out.Opened)
	assert.Equal(t, "dismissed", status(f.finding(t, "l2")))
	// Restore deletes the row (it has no subject to be new with) and makes the pass due, which finds it again.
	got, err = f.db.DecideFoundryFinding(ctx, f.ontology.ID, fingerprint("l2"), id26("U1"), findings.Restore{})
	require.NoError(t, err)
	assert.Nil(t, got)
	_, err = f.db.GetFoundryFinding(ctx, f.ontology.ID, fingerprint("l2"))
	assert.ErrorIs(t, err, store.ErrNotFound)
	out = f.publish(t, "w1", "R-LL1", lead(t, "l2", goal, "beta.com", 0.7))
	require.Len(t, out.Opened, 1, "found again as a new lead")

	// A lead whose criteria stopped holding is stale, and a person may dismiss a stale lead too.
	f.publish(t, "w1", "R-LL1", lost("l3", model.StaleActed{}))
	got, err = f.db.DecideFoundryFinding(ctx, f.ontology.ID, fingerprint("l3"), id26("U1"), findings.Dismiss{Reason: &notFit})
	require.NoError(t, err)
	assert.Equal(t, "dismissed", status(got))
	assert.Equal(t, 0, count(t, `SELECT COUNT(*) FROM foundry_findings WHERE ontology_id=? AND fingerprint=? AND (subject_id IS NOT NULL OR stale_reason IS NOT NULL)`, f.ontology.ID, fingerprint("l3")))
}

// The publish checks its run and its load before every batch.
func TestFoundryFindingPublishStale(t *testing.T) {
	ctx := context.Background()

	t.Run("the load moved", func(t *testing.T) {
		f := newFindingsFixture(t, "PS1")
		f.claim(t, "w1", "R-PS1")
		f.publish(t, "w1", "R-PS1", insight(t, "a"))
		// Another load becomes current.
		_, err := testDB.Exec(`UPDATE foundry_ontologies SET current_load_id=? WHERE id=?`, id26("another-load"), f.ontology.ID)
		require.NoError(t, err)
		_, err = f.db.PublishFoundryFindingRun(ctx, store.FoundryFindingPublish{WorkerID: "w1", RunID: id26("R-PS1"), Findings: []store.FoundryFindingWrite{insight(t, "b")}})
		assert.ErrorIs(t, err, store.ErrStale)
		assert.Equal(t, 0, count(t, `SELECT COUNT(*) FROM foundry_findings WHERE ontology_id=? AND fingerprint=?`, f.ontology.ID, fingerprint("b")))
		_, err = f.db.SaveFoundryFindingMeasures(ctx, store.FoundryFindingMeasuresSave{WorkerID: "w1", RunID: id26("R-PS1")})
		assert.ErrorIs(t, err, store.ErrStale, "measures of a load that moved are not saved either")
	})

	t.Run("the lease was taken", func(t *testing.T) {
		f := newFindingsFixture(t, "PS2")
		f.claim(t, "w1", "R-PS2")
		_, err := f.db.PublishFoundryFindingRun(ctx, store.FoundryFindingPublish{WorkerID: "w2", RunID: id26("R-PS2"), Findings: []store.FoundryFindingWrite{insight(t, "a")}})
		assert.ErrorIs(t, err, store.ErrStale, "another worker's publish")
		takeOver(t, "R-PS2")
		_, err = f.db.PublishFoundryFindingRun(ctx, store.FoundryFindingPublish{WorkerID: "w1", RunID: id26("R-PS2"), Findings: []store.FoundryFindingWrite{insight(t, "a")}})
		assert.ErrorIs(t, err, store.ErrStale)
		_, err = f.db.PublishFoundryFindingRun(ctx, store.FoundryFindingPublish{WorkerID: "w1", RunID: id26("R-nope"), Findings: nil})
		assert.ErrorIs(t, err, store.ErrStale)
		assert.Equal(t, 0, count(t, `SELECT COUNT(*) FROM foundry_findings WHERE ontology_id=?`, f.ontology.ID))
	})

	t.Run("the lease is taken between two batches", func(t *testing.T) {
		f := newFindingsFixture(t, "PS3")
		f.claim(t, "w1", "R-PS3")
		batches := 0
		store.SetAfterFoundryFindingsPublishBatch(t, func() {
			batches++
			takeOver(t, "R-PS3")
		})
		var writes []store.FoundryFindingWrite
		for i := range 250 {
			writes = append(writes, insight(t, fmt.Sprintf("n%03d", i)))
		}
		_, err := f.db.PublishFoundryFindingRun(ctx, store.FoundryFindingPublish{WorkerID: "w1", RunID: id26("R-PS3"), Findings: writes})
		assert.ErrorIs(t, err, store.ErrStale)
		assert.Equal(t, 1, batches)
		assert.Equal(t, store.FoundryFindingPublishBatch, count(t, `SELECT COUNT(*) FROM foundry_findings WHERE ontology_id=?`, f.ontology.ID), "the first batch stays, whole")
	})

	t.Run("a finding published twice is refused", func(t *testing.T) {
		f := newFindingsFixture(t, "PS4")
		f.claim(t, "w1", "R-PS4")
		_, err := f.db.PublishFoundryFindingRun(ctx, store.FoundryFindingPublish{WorkerID: "w1", RunID: id26("R-PS4"), Findings: []store.FoundryFindingWrite{insight(t, "a"), insight(t, "a")}})
		assert.Error(t, err)
		_, err = f.db.PublishFoundryFindingRun(ctx, store.FoundryFindingPublish{WorkerID: "w1", RunID: id26("R-PS4"),
			Findings: []store.FoundryFindingWrite{insight(t, "a", func(w *store.FoundryFindingWrite) { w.Proof = nil })}})
		assert.Error(t, err, "a finding with no proof")
		_, err = f.db.PublishFoundryFindingRun(ctx, store.FoundryFindingPublish{WorkerID: "w1", RunID: id26("R-PS4"),
			Findings: []store.FoundryFindingWrite{lead(t, "x", id26("G"), "a", 0.5, func(w *store.FoundryFindingWrite) { w.Subject = nil })}})
		assert.Error(t, err, "a lead with no subject")
	})
}

// Caps on leads and on open findings, oldest and lowest first.
func TestFoundryFindingCaps(t *testing.T) {
	t.Run("at most 20 new leads of a goal a run, the highest ranked", func(t *testing.T) {
		f := newFindingsFixture(t, "FC1")
		f.claim(t, "w1", "R-FC1")
		goal := id26("G-FC1")
		var writes []store.FoundryFindingWrite
		for i := range 25 {
			writes = append(writes, lead(t, fmt.Sprintf("l%02d", i), goal, fmt.Sprintf("c%02d", i), 0.5+float64(i)/100))
		}
		out := f.publish(t, "w1", "R-FC1", writes...)
		assert.Equal(t, 20, out.Written)
		assert.Len(t, out.Opened, 20)
		assert.Len(t, out.Refused, 5)
		for _, i := range []int{0, 1, 2, 3, 4} {
			assert.Contains(t, out.Refused, fingerprint(fmt.Sprintf("l%02d", i)), "the lowest ranked are refused")
		}
		// A lead already published is not new: it can come again past the cap.
		out = f.publish(t, "w1", "R-FC1", append(writes[20:], lead(t, "l99", goal, "c99", 0.1))...)
		assert.Equal(t, 6, out.Written)
	})

	t.Run("past 100 open leads of a goal the lowest ranked go stale", func(t *testing.T) {
		f := newFindingsFixture(t, "FC2")
		goal := id26("G-FC2")
		for i := range 120 {
			f.rawFinding(t, fmt.Sprintf("%03d", i), "lead", "new", map[string]any{"goal_id": goal, "relevance": 1.0, "magnitude": 0.1 + float64(i)/200, "confidence": 1.0,
				"subject_hash": store.FoundrySubjectHash("Company", fmt.Sprint(i))})
		}
		f.claim(t, "w1", "R-FC2")
		out := f.publish(t, "w1", "R-FC2", lead(t, "new", goal, "newcomer", 0.99))
		assert.Equal(t, 21, len(out.CrowdedOut), "121 open leads, 100 kept")
		assert.Equal(t, 100, count(t, `SELECT COUNT(*) FROM foundry_findings WHERE ontology_id=? AND goal_id=? AND status='new'`, f.ontology.ID, goal))
		for i := range 21 {
			got := f.finding(t, fmt.Sprintf("%03d", i))
			stale, ok := got.Status.(model.FindingStale)
			require.True(t, ok, "%d: %T", i, got.Status)
			assert.Equal(t, "crowded_out", stale.Reason.Code())
		}
		assert.Equal(t, "new", status(f.finding(t, "new")), "the newcomer ranks high")
	})

	t.Run("past 500 open findings (accepted ones count) the lowest ranked go stale, accepted decisions stay", func(t *testing.T) {
		f := newFindingsFixture(t, "FC3")
		for i := range 505 {
			f.rawFinding(t, fmt.Sprintf("%03d", i), "insight", "new", map[string]any{"relevance": 1.0, "magnitude": 0.1 + float64(i)/1000, "confidence": 1.0})
		}
		f.rawFinding(t, "acc", "decision", "accepted", map[string]any{"decided_by": "U1", "decided_at": time.Now().UTC(), "accepted_option": "o", "accepted_proof_hash": fingerprint("h"),
			"relevance": 0.0})
		f.claim(t, "w1", "R-FC3")
		out := f.publish(t, "w1", "R-FC3")
		assert.Len(t, out.CrowdedOut, 6)
		assert.Equal(t, 499, count(t, `SELECT COUNT(*) FROM foundry_findings WHERE ontology_id=? AND status IN ('new', 'acknowledged')`, f.ontology.ID))
		assert.Equal(t, "accepted", status(f.finding(t, "acc")))
	})

	t.Run("past 32 MiB of proofs the lowest ranked go stale", func(t *testing.T) {
		f := newFindingsFixture(t, "FC4")
		big := make([]byte, 250_000)
		for i := range big {
			big[i] = 'x'
		}
		for i := range 140 {
			f.rawFinding(t, fmt.Sprintf("%03d", i), "insight", "new", map[string]any{"relevance": 1.0, "magnitude": 0.1 + float64(i)/1000, "confidence": 1.0})
			_, err := testDB.Exec(`INSERT INTO foundry_finding_proofs (ontology_id, fingerprint, proof_json, proof_hash, asked_on) VALUES (?, ?, ?, 'h', CURDATE())`,
				f.ontology.ID, fingerprint(fmt.Sprintf("%03d", i)), string(big))
			require.NoError(t, err)
		}
		f.claim(t, "w1", "R-FC4")
		out := f.publish(t, "w1", "R-FC4")
		held := count(t, `SELECT COALESCE(SUM(LENGTH(p.proof_json)), 0) FROM foundry_finding_proofs p JOIN foundry_findings f ON f.ontology_id=p.ontology_id AND f.fingerprint=p.fingerprint
WHERE p.ontology_id=? AND f.status='new'`, f.ontology.ID)
		assert.LessOrEqual(t, held, store.FoundryFindingProofBytes)
		assert.NotEmpty(t, out.CrowdedOut)
		assert.Equal(t, "stale", status(f.finding(t, "000")), "the lowest ranked goes first")
	})
}

// Check failures count in a row; a seen finding resets them.
func TestRecordFoundryFindingCheckFailures(t *testing.T) {
	ctx := context.Background()
	f := newFindingsFixture(t, "CF1")
	f.claim(t, "w1", "R-CF1")
	f.publish(t, "w1", "R-CF1", insight(t, "a"), insight(t, "b"))
	counts, err := f.db.RecordFoundryFindingCheckFailures(ctx, "w1", id26("R-CF1"), []string{fingerprint("a"), fingerprint("b")})
	require.NoError(t, err)
	assert.Equal(t, map[string]uint8{fingerprint("a"): 1, fingerprint("b"): 1}, counts)
	counts, err = f.db.RecordFoundryFindingCheckFailures(ctx, "w1", id26("R-CF1"), []string{fingerprint("a")})
	require.NoError(t, err)
	assert.Equal(t, uint8(2), counts[fingerprint("a")])
	f.publish(t, "w1", "R-CF1", insight(t, "a"))
	assert.Equal(t, uint8(0), f.finding(t, "a").CheckFailures)
	_, err = f.db.RecordFoundryFindingCheckFailures(ctx, "w2", id26("R-CF1"), []string{fingerprint("a")})
	assert.ErrorIs(t, err, store.ErrStale)
}
