package foundryfindingsworker

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// storedMeasure puts a measure of the fixture's plan in the store as an earlier run left it.
func (fx *fixture) storedMeasure(key, answer string, state findings.LoadState, asked time.Time) {
	fx.t.Helper()
	for _, e := range fx.plan {
		if e.key != key {
			continue
		}
		row := model.FoundryFindingsMeasure{
			Key: key, Identity: findings.IdentityOf(key), Family: model.FindingFamily(e.family), Read: json.RawMessage(compact(`{"query":` + e.query + `}`)),
			Answer: json.RawMessage(answer), Basis: "basis-" + key, TimeDep: e.timeDep, LoadID: state.LoadID, LoadRev: state.Rev, VersionID: verID, AskedOn: asked,
			MeasuredAt: asked,
		}
		hash, err := findings.HashAnswer(row.Answer)
		require.NoError(fx.t, err)
		row.AnswerHash = hash
		fx.db.measures[key] = model.FoundryFindingsMeasurePair{Current: row}
		return
	}
	fx.t.Fatalf("no measure %s", key)
}

// asStored is a finding a run published, as the store would hold it open.
func asStored(w store.FoundryFindingWrite, status model.FindingStatus, measured time.Time) *model.FoundryFinding {
	return &model.FoundryFinding{
		OntologyID: ontID, WorkspaceID: wsID, Fingerprint: w.Fingerprint, Kind: w.Kind, Family: w.Family, Tab: w.Tab, Origin: w.Origin, Challenge: w.Challenge,
		Status: status, Score: w.Score, Relevance: w.Relevance, Magnitude: w.Magnitude, Confidence: w.Confidence, Novelty: w.Novelty, Template: w.Template,
		Text: w.Text, Body: w.Body, Targets: w.Targets, ReadKeys: w.ReadKeys, QuotedDocs: w.QuotedDocs, Context: w.Context,
		LastMeasuredAt: measured, LastCheckedAt: measured, FirstSeenAt: measured, LastSeenAt: measured,
		Identities: identitiesOf(w),
		Proof:      &model.FoundryFindingsProof{JSON: w.Proof, Hash: w.ProofHash, AskedOn: w.AskedOn},
	}
}

func stateOfFinding(f *model.FoundryFinding) model.FoundryFindingsState {
	return model.FoundryFindingsState{Fingerprint: f.Fingerprint, Kind: f.Kind, Family: f.Family, Status: f.Status, Magnitude: f.Magnitude, Score: f.Score,
		LastMeasuredAt: f.LastMeasuredAt, LastCheckedAt: f.LastCheckedAt, CheckFailures: f.CheckFailures, Identities: f.Identities}
}

var oldState = findings.LoadState{LoadID: "01OLDLOAD00000000000000AAA", Rev: 3}

func only(t *testing.T, m map[string]store.FoundryFindingWrite) store.FoundryFindingWrite {
	t.Helper()
	require.Len(t, m, 1)
	for _, w := range m {
		return w
	}
	return store.FoundryFindingWrite{}
}

func TestChangeAgainstTheStoredBaseline(t *testing.T) {
	newFx := func() *fixture {
		fx := newFixture(t)
		fx.measure(planEntry{key: "count|Invoice", family: "volume", types: []string{"Invoice"}, query: countQuery("Invoice", "count"), answer: countAnswer(600)})
		return fx
	}
	week := testNow.AddDate(0, 0, -7)
	t.Run("an earlier load's answer is the baseline", func(t *testing.T) {
		fx := newFx()
		fx.storedMeasure("count|Invoice", countAnswer(400), oldState, week)
		end := fx.run(model.FoundryFindingsFull)
		assert.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)
		w := only(t, fx.db.written())
		assert.Equal(t, model.FindingChange, w.Kind)
		assert.Equal(t, model.FamilyVolume, w.Family)
		assert.Equal(t, model.TabDecisions, w.Tab)
		body, err := findings.ParseBody(w.Body)
		require.NoError(t, err)
		assert.Equal(t, model.DirUp, body.(findings.Change).Dir)
		proof, err := findings.ParseProof(w.Proof)
		require.NoError(t, err)
		var recorded, live int
		for _, ev := range proof.Evidence {
			switch ev.At.(type) {
			case findings.AtRecorded:
				recorded++
			case findings.AtLive:
				live++
			}
		}
		assert.Equal(t, 1, recorded, "the baseline is shown as recorded")
		assert.GreaterOrEqual(t, live, 1)
	})
	t.Run("a baseline older than 35 days is not compared", func(t *testing.T) {
		fx := newFx()
		fx.storedMeasure("count|Invoice", countAnswer(400), oldState, testNow.AddDate(0, 0, -40))
		end := fx.run(model.FoundryFindingsFull)
		assert.Empty(t, fx.db.written())
		assert.Contains(t, string(end.Coverage), "baseline older than 35 days")
	})
	t.Run("a measure of the same state is no baseline", func(t *testing.T) {
		fx := newFx()
		fx.storedMeasure("count|Invoice", countAnswer(400), findings.LoadState{LoadID: loadID, Rev: 7}, week)
		fx.run(model.FoundryFindingsFull)
		assert.Empty(t, fx.db.written())
	})
	t.Run("a changed mapping is not a change", func(t *testing.T) {
		fx := newFx()
		fx.storedMeasure("count|Invoice", countAnswer(400), oldState, week)
		p := fx.db.measures["count|Invoice"]
		p.Current.Basis = "another-basis"
		fx.db.measures["count|Invoice"] = p
		end := fx.run(model.FoundryFindingsFull)
		assert.Empty(t, fx.db.written())
		assert.Contains(t, string(end.Coverage), "the mapping behind it changed")
	})
	t.Run("a baseline under another version marks the type's source as changed", func(t *testing.T) {
		fx := newFx()
		fx.storedMeasure("count|Invoice", countAnswer(400), oldState, week)
		p := fx.db.measures["count|Invoice"]
		p.Current.VersionID = "01OTHERVERSION000000000AAA"
		fx.db.measures["count|Invoice"] = p
		end := fx.run(model.FoundryFindingsFull)
		assert.Empty(t, fx.db.written())
		assert.Contains(t, string(end.Coverage), "the source of a type it reads changed")
	})
}

// A measure already read on the run's own load state is not read again, yet detection uses it: its finding is seen again.
func TestUnchangedMeasuresAreNotReadButStillDetected(t *testing.T) {
	fx := breaksFixture(t)
	same := findings.LoadState{LoadID: loadID, Rev: 7}
	fx.storedMeasure("count|Invoice", countAnswer(400), same, testNow.Add(-time.Hour))
	fx.storedMeasure("breaks|Invoice|paid_after_issued", countAnswer(40), same, testNow.Add(-time.Hour))
	end := fx.run(model.FoundryFindingsFull)
	assert.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)
	for _, item := range fx.read.itemsRead() {
		assert.NotContains(t, item, `{"query"`, "no measure is read again")
	}
	assert.Len(t, fx.db.written(), 1)
	var cov coverage
	require.NoError(t, json.Unmarshal(end.Coverage, &cov))
	assert.Equal(t, 2, cov.SkipCounts["unchanged"])
}

// A measure that is time dependent is read again whatever the state.
func TestTimeDependentMeasuresAreReadAgain(t *testing.T) {
	fx := newFixture(t)
	fx.measure(planEntry{key: "count|Invoice", family: "volume", types: []string{"Invoice"}, query: countQuery("Invoice", "count"), answer: countAnswer(400), timeDep: true})
	fx.storedMeasure("count|Invoice", countAnswer(400), findings.LoadState{LoadID: loadID, Rev: 7}, testNow.AddDate(0, 0, -1))
	fx.run(model.FoundryFindingsFull)
	assert.Equal(t, 2, fx.read.callCount())
}

// The history points of a run are what its measures say, by fixed pointers, and a failed measure adds none.
func TestSeriesPointsOfTheRun(t *testing.T) {
	fx := breaksFixture(t)
	fx.run(model.FoundryFindingsFull)
	require.Len(t, fx.db.saved, 1)
	var found bool
	for _, s := range fx.db.saved[0].Series {
		if s.Identity == "breaks|Invoice|paid_after_issued" {
			found = true
			assert.Equal(t, unitPercent, s.Unit)
			assert.InDelta(t, 0.1, s.Sample.Value, 1e-9)
			assert.Equal(t, findings.MustDay("2026-10-27"), s.Sample.Day)
		}
	}
	assert.True(t, found, "breaks share is a series")

	fx2 := breaksFixture(t)
	fx2.read.errs[compact(`{"query":`+countQuery("Invoice", "breaks")+`}`)] = `{"code":"budget","message":"too slow","limit":1}`
	fx2.run(model.FoundryFindingsFull)
	for _, s := range fx2.db.saved[0].Series {
		assert.NotEqual(t, "breaks|Invoice|paid_after_issued", s.Identity, "a failed read is not a zero point")
	}
}

// Catalogue keys the engine stopped planning are pruned from the store with the save.
func TestSaveListsEveryPlannedKey(t *testing.T) {
	fx := breaksFixture(t)
	fx.run(model.FoundryFindingsFull)
	assert.ElementsMatch(t, []string{"count|Invoice", "breaks|Invoice|paid_after_issued"}, fx.db.saved[0].Planned)
	assert.Equal(t, findings.MustDay("2026-10-27"), fx.db.saved[0].AsOf)
}

// identitiesOf are the identities a write stores.
func identitiesOf(w store.FoundryFindingWrite) []string {
	var out []string
	if len(w.Identities) > 0 {
		_ = json.Unmarshal(w.Identities, &out)
	}
	return out
}
