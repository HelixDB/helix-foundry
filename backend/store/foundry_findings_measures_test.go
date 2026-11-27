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

func answeredMeasure(key string, f findingsFixture, rev uint64, n int) model.FoundryFindingsMeasure {
	return model.FoundryFindingsMeasure{Key: key, Identity: key, Family: model.FamilyVolume, Read: []byte(`{"query":{}}`),
		Answer: []byte(fmt.Sprintf(`{"result":{"count":%d}}`, n)), AnswerHash: fmt.Sprintf("%064d", n), Basis: fmt.Sprintf("%064d", 1),
		LoadID: f.loadID, LoadRev: rev, VersionID: f.versionID, AskedOn: time.Date(2026, 10, 27, 0, 0, 0, 0, time.UTC)}
}

func (f findingsFixture) saveMeasures(t *testing.T, run string, ms ...model.FoundryFindingsMeasure) {
	t.Helper()
	_, err := f.db.SaveFoundryFindingMeasures(context.Background(), store.FoundryFindingMeasuresSave{WorkerID: "w1", RunID: id26(run), Measures: ms, AsOf: findings.MustDay("2026-10-27")})
	require.NoError(t, err)
}

// A key keeps its current answer and the one before it, read on another load state.
func TestFoundryFindingMeasures(t *testing.T) {
	ctx := context.Background()
	f := newFindingsFixture(t, "FM1")
	f.claim(t, "w1", "R-FM1")

	f.saveMeasures(t, "R-FM1", answeredMeasure("count|Invoice", f, 1, 10), answeredMeasure("count|Ticket", f, 1, 5))
	got, err := f.db.ListFoundryFindingMeasures(ctx, f.ontology.ID)
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Nil(t, got["count|Invoice"].Prev)
	assert.JSONEq(t, `{"result":{"count":10}}`, string(got["count|Invoice"].Current.Answer))

	// The same load state again replaces the answer and keeps no baseline.
	f.saveMeasures(t, "R-FM1", answeredMeasure("count|Invoice", f, 1, 11))
	got, _ = f.db.ListFoundryFindingMeasures(ctx, f.ontology.ID, "count|Invoice")
	assert.Nil(t, got["count|Invoice"].Prev)
	assert.JSONEq(t, `{"result":{"count":11}}`, string(got["count|Invoice"].Current.Answer))

	// Another load state shifts it: the baseline is the answer before.
	f.saveMeasures(t, "R-FM1", answeredMeasure("count|Invoice", f, 2, 14))
	got, _ = f.db.ListFoundryFindingMeasures(ctx, f.ontology.ID, "count|Invoice")
	m := got["count|Invoice"]
	require.NotNil(t, m.Prev)
	assert.JSONEq(t, `{"result":{"count":11}}`, string(m.Prev.Answer))
	assert.JSONEq(t, `{"result":{"count":14}}`, string(m.Current.Answer))
	assert.Equal(t, uint64(1), m.Prev.LoadRev)
	assert.Equal(t, uint64(2), m.Current.LoadRev)
	assert.Len(t, got, 1, "only the keys asked for")

	// And again: the baseline moves on, not back.
	f.saveMeasures(t, "R-FM1", answeredMeasure("count|Invoice", f, 3, 20))
	got, _ = f.db.ListFoundryFindingMeasures(ctx, f.ontology.ID, "count|Invoice")
	assert.JSONEq(t, `{"result":{"count":14}}`, string(got["count|Invoice"].Prev.Answer))

	// A failure is not measured, never zero: it displaces no answer, and is kept only for a key with none.
	failed := answeredMeasure("count|Invoice", f, 4, 0)
	failed.Answer, failed.AnswerHash, failed.Failure = nil, "", "too_broad"
	newKey := answeredMeasure("count|Order", f, 4, 0)
	newKey.Answer, newKey.AnswerHash, newKey.Failure = nil, "", "budget"
	f.saveMeasures(t, "R-FM1", failed, newKey)
	got, _ = f.db.ListFoundryFindingMeasures(ctx, f.ontology.ID)
	assert.JSONEq(t, `{"result":{"count":20}}`, string(got["count|Invoice"].Current.Answer))
	assert.Equal(t, "budget", got["count|Order"].Current.Failure)
	assert.Empty(t, got["count|Order"].Current.Answer)
	// A later answer for a failed key takes the place, with no baseline.
	f.saveMeasures(t, "R-FM1", answeredMeasure("count|Order", f, 5, 3))
	got, _ = f.db.ListFoundryFindingMeasures(ctx, f.ontology.ID, "count|Order")
	assert.Equal(t, "", got["count|Order"].Current.Failure)
	assert.Nil(t, got["count|Order"].Prev)

	// Neither or both is a bug in the caller.
	both := answeredMeasure("count|Both", f, 1, 1)
	both.Failure = "x"
	_, err = f.db.SaveFoundryFindingMeasures(ctx, store.FoundryFindingMeasuresSave{WorkerID: "w1", RunID: id26("R-FM1"), Measures: []model.FoundryFindingsMeasure{both}})
	assert.Error(t, err)
	neither := answeredMeasure("count|Neither", f, 1, 1)
	neither.Answer = nil
	_, err = f.db.SaveFoundryFindingMeasures(ctx, store.FoundryFindingMeasuresSave{WorkerID: "w1", RunID: id26("R-FM1"), Measures: []model.FoundryFindingsMeasure{neither}})
	assert.Error(t, err)

	// What the catalogue stopped planning is deleted.
	_, err = f.db.SaveFoundryFindingMeasures(ctx, store.FoundryFindingMeasuresSave{WorkerID: "w1", RunID: id26("R-FM1"), Planned: []string{"count|Invoice", "count|Order"}})
	require.NoError(t, err)
	got, _ = f.db.ListFoundryFindingMeasures(ctx, f.ontology.ID)
	assert.Len(t, got, 2)
	assert.Contains(t, got, "count|Invoice")
	assert.NotContains(t, got, "count|Ticket")

	// A run that is no longer ours saves nothing.
	takeOver(t, "R-FM1")
	_, err = f.db.SaveFoundryFindingMeasures(ctx, store.FoundryFindingMeasuresSave{WorkerID: "w1", RunID: id26("R-FM1"), Measures: []model.FoundryFindingsMeasure{answeredMeasure("count|X", f, 1, 1)}})
	assert.ErrorIs(t, err, store.ErrStale)
}

func seriesPoint(day string, v float64, rev uint64, basis string) findings.Sample {
	return findings.Sample{Day: findings.MustDay(day), Value: v, Load: findings.LoadState{LoadID: "L", Rev: rev}, Basis: basis}
}

func seriesSample(identity string, rank uint8, s findings.Sample) store.FoundryFindingSeriesSample {
	return store.FoundryFindingSeriesSample{Identity: identity, Point: "share", Family: model.FamilyBreaks, Unit: "percent", KeepRank: rank, Sample: s}
}

func TestFoundryFindingSeries(t *testing.T) {
	ctx := context.Background()

	t.Run("points are appended once a load state and packed", func(t *testing.T) {
		f := newFindingsFixture(t, "FS1")
		f.claim(t, "w1", "R-FS1")
		asOf := findings.MustDay("2026-10-27")
		id := findings.SeriesID("breaks|T|C", "share")
		for i, day := range []string{"2026-10-20", "2026-10-21", "2026-10-22"} {
			res, err := f.db.AppendFoundryFindingSeries(ctx, "w1", id26("R-FS1"), []store.FoundryFindingSeriesSample{seriesSample("breaks|T|C", 3, seriesPoint(day, 0.1*float64(i+1), uint64(i+1), "b1"))}, asOf)
			require.NoError(t, err)
			assert.Equal(t, findings.Appended, res[0].Recorded)
			assert.Equal(t, id, res[0].SeriesID)
		}
		// The same load state again adds nothing.
		res, err := f.db.AppendFoundryFindingSeries(ctx, "w1", id26("R-FS1"), []store.FoundryFindingSeriesSample{seriesSample("breaks|T|C", 3, seriesPoint("2026-10-23", 0.9, 3, "b1"))}, asOf)
		require.NoError(t, err)
		assert.Equal(t, findings.Skipped, res[0].Recorded)
		rows, err := f.db.ListFoundryFindingSeries(ctx, f.ontology.ID, id)
		require.NoError(t, err)
		require.Len(t, rows, 1)
		h, err := findings.Decode(rows[0].Points)
		require.NoError(t, err)
		assert.Equal(t, 3, h.Len())
		last, _ := h.Last()
		assert.InDelta(t, 0.3, last.Mean, 1e-9)
		assert.Equal(t, uint8(3), rows[0].KeepRank)
		assert.Equal(t, 1+16*3, count(t, `SELECT LENGTH(points) FROM foundry_finding_series WHERE ontology_id=?`, f.ontology.ID))
	})

	t.Run("a sample's further samples are recorded in order, each a point of its own day", func(t *testing.T) {
		f := newFindingsFixture(t, "FS9")
		f.claim(t, "w1", "R-FS9")
		asOf := findings.MustDay("2026-10-27")
		bucket := func(day string, v float64) findings.Sample {
			return findings.Sample{Day: findings.MustDay(day), Value: v, Load: findings.LoadState{LoadID: "L", Rev: 1}, Basis: "b", TimeDep: true}
		}
		first := store.FoundryFindingSeriesSample{Identity: "series|T|d|count", Point: "bucket", Family: model.FamilyLongTrend, Unit: "number", KeepRank: 4,
			Sample: bucket("2026-07-01", 10), More: []findings.Sample{bucket("2026-08-01", 11), bucket("2026-09-01", 12)}}
		res, err := f.db.AppendFoundryFindingSeries(ctx, "w1", id26("R-FS9"), []store.FoundryFindingSeriesSample{first}, asOf)
		require.NoError(t, err)
		assert.Equal(t, findings.Appended, res[0].Recorded)
		id := findings.SeriesID("series|T|d|count", "bucket")
		rows, err := f.db.ListFoundryFindingSeries(ctx, f.ontology.ID, id)
		require.NoError(t, err)
		h, err := findings.Decode(rows[0].Points)
		require.NoError(t, err)
		assert.Equal(t, 3, h.Len())
		last, _ := h.Last()
		assert.Equal(t, findings.MustDay("2026-09-01"), last.Day)

		// a later run adds only a newer bucket; the same days again are skipped
		next := first
		next.Sample, next.More = bucket("2026-09-01", 99), nil
		res, err = f.db.AppendFoundryFindingSeries(ctx, "w1", id26("R-FS9"), []store.FoundryFindingSeriesSample{next}, asOf)
		require.NoError(t, err)
		assert.Equal(t, findings.Skipped, res[0].Recorded)
		next.Sample = bucket("2026-10-01", 13)
		res, err = f.db.AppendFoundryFindingSeries(ctx, "w1", id26("R-FS9"), []store.FoundryFindingSeriesSample{next}, asOf)
		require.NoError(t, err)
		assert.Equal(t, findings.Appended, res[0].Recorded)
	})

	t.Run("a new basis restarts the series: its hypotheses drop, its emerging finding goes stale", func(t *testing.T) {
		f := newFindingsFixture(t, "FS2")
		f.claim(t, "w1", "R-FS2")
		asOf := findings.MustDay("2026-10-27")
		id := findings.SeriesID("breaks|T|C", "share")
		_, err := f.db.AppendFoundryFindingSeries(ctx, "w1", id26("R-FS2"), []store.FoundryFindingSeriesSample{seriesSample("breaks|T|C", 3, seriesPoint("2026-10-20", 0.1, 1, "b1"))}, asOf)
		require.NoError(t, err)
		watching := hypothesis(f, "w", id, model.HypWatching{})
		emerging := hypothesis(f, "e", id, model.HypEmerging{Finding: fingerprint("e"), At: time.Now().UTC()})
		require.NoError(t, f.db.SaveFoundryFindingHypotheses(ctx, "w1", id26("R-FS2"), []model.FoundryFindingsHypothesis{watching, emerging}))
		f.publish(t, "w1", "R-FS2", insight(t, "e", func(w *store.FoundryFindingWrite) { w.Kind, w.Family = model.FindingEmerging, model.FamilyBreaks }))

		res, err := f.db.AppendFoundryFindingSeries(ctx, "w1", id26("R-FS2"), []store.FoundryFindingSeriesSample{seriesSample("breaks|T|C", 3, seriesPoint("2026-10-21", 0.5, 2, "b2"))}, asOf)
		require.NoError(t, err)
		assert.Equal(t, findings.Reset, res[0].Recorded)
		rows, _ := f.db.ListFoundryFindingSeries(ctx, f.ontology.ID, id)
		h, _ := findings.Decode(rows[0].Points)
		assert.Equal(t, 1, h.Len(), "the points restarted")
		require.NotNil(t, rows[0].ResetAt)
		hyps, err := f.db.ListFoundryFindingHypotheses(ctx, f.ontology.ID, "dropped")
		require.NoError(t, err)
		require.Len(t, hyps, 2)
		for _, hyp := range hyps {
			assert.Equal(t, model.HypDropped{Reason: model.DropSeriesReset, At: hyp.State.(model.HypDropped).At}, hyp.State)
		}
		st := f.finding(t, "e").Status.(model.FindingStale)
		assert.Equal(t, "not_measurable", st.Reason.Code())
	})

	t.Run("an ontology keeps at most 500 series: the lowest ranked go first", func(t *testing.T) {
		f := newFindingsFixture(t, "FS3")
		f.claim(t, "w1", "R-FS3")
		asOf := findings.MustDay("2026-10-27")
		var samples []store.FoundryFindingSeriesSample
		for i := range 500 {
			rank := uint8(4)
			if i < 5 {
				rank = 0
			}
			samples = append(samples, seriesSample(fmt.Sprintf("breaks|T|C%03d", i), rank, seriesPoint("2026-10-20", 0.1, 1, "b1")))
		}
		_, err := f.db.AppendFoundryFindingSeries(ctx, "w1", id26("R-FS3"), samples, asOf)
		require.NoError(t, err)
		assert.Equal(t, 500, count(t, `SELECT COUNT(*) FROM foundry_finding_series WHERE ontology_id=?`, f.ontology.ID))
		var more []store.FoundryFindingSeriesSample
		for i := range 3 {
			more = append(more, seriesSample(fmt.Sprintf("breaks|U|C%03d", i), 1, seriesPoint("2026-10-20", 0.1, 1, "b1")))
		}
		_, err = f.db.AppendFoundryFindingSeries(ctx, "w1", id26("R-FS3"), more, asOf)
		require.NoError(t, err)
		assert.Equal(t, 500, count(t, `SELECT COUNT(*) FROM foundry_finding_series WHERE ontology_id=?`, f.ontology.ID), "three made room")
		assert.Equal(t, 5, count(t, `SELECT COUNT(*) FROM foundry_finding_series WHERE ontology_id=? AND keep_rank=0`, f.ontology.ID), "a goal's metric stays")
		assert.Equal(t, 3, count(t, `SELECT COUNT(*) FROM foundry_finding_series WHERE ontology_id=? AND keep_rank=1`, f.ontology.ID))
	})

	t.Run("a series the catalogue stopped planning is marked, then deleted after 90 days", func(t *testing.T) {
		f := newFindingsFixture(t, "FS4")
		f.claim(t, "w1", "R-FS4")
		asOf := findings.MustDay("2026-10-27")
		_, err := f.db.SaveFoundryFindingMeasures(ctx, store.FoundryFindingMeasuresSave{WorkerID: "w1", RunID: id26("R-FS4"), AsOf: asOf,
			Series: []store.FoundryFindingSeriesSample{seriesSample("breaks|T|A", 3, seriesPoint("2026-10-20", 0.1, 1, "b")), seriesSample("breaks|T|B", 3, seriesPoint("2026-10-20", 0.2, 1, "b"))}})
		require.NoError(t, err)
		_, err = f.db.SaveFoundryFindingMeasures(ctx, store.FoundryFindingMeasuresSave{WorkerID: "w1", RunID: id26("R-FS4"), AsOf: asOf, PlannedIdentities: []string{"breaks|T|A"}})
		require.NoError(t, err)
		assert.Equal(t, 1, count(t, `SELECT COUNT(*) FROM foundry_finding_series WHERE ontology_id=? AND unplanned_since IS NOT NULL`, f.ontology.ID))
		// Planned again, it is kept; unplanned for 90 days, it goes.
		_, err = f.db.SaveFoundryFindingMeasures(ctx, store.FoundryFindingMeasuresSave{WorkerID: "w1", RunID: id26("R-FS4"), AsOf: asOf, PlannedIdentities: []string{"breaks|T|A", "breaks|T|B"}})
		require.NoError(t, err)
		_, err = f.db.SaveFoundryFindingMeasures(ctx, store.FoundryFindingMeasuresSave{WorkerID: "w1", RunID: id26("R-FS4"), AsOf: asOf, PlannedIdentities: []string{"breaks|T|A"}})
		require.NoError(t, err)
		_, err = f.db.SaveFoundryFindingMeasures(ctx, store.FoundryFindingMeasuresSave{WorkerID: "w1", RunID: id26("R-FS4"), AsOf: asOf.Add(91), PlannedIdentities: []string{"breaks|T|A"}})
		require.NoError(t, err)
		assert.Equal(t, 1, count(t, `SELECT COUNT(*) FROM foundry_finding_series WHERE ontology_id=?`, f.ontology.ID))
		assert.Equal(t, 1, count(t, `SELECT COUNT(*) FROM foundry_finding_series WHERE ontology_id=? AND identity='breaks|T|A'`, f.ontology.ID))
	})
}

func hypothesis(f findingsFixture, tag, seriesID string, state model.HypState) model.FoundryFindingsHypothesis {
	return model.FoundryFindingsHypothesis{OntologyID: f.ontology.ID, WorkspaceID: f.ontology.WorkspaceID, Fingerprint: fingerprint(tag), Origin: "detector",
		Test: model.SeriesTrend{Series: seriesID, Dir: model.DirUp}, SeriesID: seriesID, State: state, RegisteredAt: time.Now().UTC(),
		RegisteredPoint: time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC), RegisteredLoadID: "L", RegisteredLoadRev: 1}
}

func TestFoundryFindingNotebook(t *testing.T) {
	ctx := context.Background()
	f := newFindingsFixture(t, "FN1")
	f.claim(t, "w1", "R-FN1")
	sid := findings.SeriesID("x", "share")

	require.NoError(t, f.db.SaveFoundryFindingHypotheses(ctx, "w1", id26("R-FN1"), []model.FoundryFindingsHypothesis{hypothesis(f, "a", sid, model.HypWatching{}), hypothesis(f, "b", sid, model.HypWatching{})}))
	got, err := f.db.ListFoundryFindingHypotheses(ctx, f.ontology.ID)
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, model.SeriesTrend{Series: sid, Dir: model.DirUp}, got[0].Test)

	// A watch holds its spec as JSON.
	watch := hypothesis(f, "w", "", model.HypWatching{})
	watch.Origin, watch.Lens, watch.Test = "lens", "risk", model.WatchTest{Spec: []byte(`{"reads":[]}`)}
	require.NoError(t, f.db.SaveFoundryFindingHypotheses(ctx, "w1", id26("R-FN1"), []model.FoundryFindingsHypothesis{watch}))
	got, _ = f.db.ListFoundryFindingHypotheses(ctx, f.ontology.ID, "watching")
	assert.Len(t, got, 3)

	// A person's dismissal of the emerging finding is final for a run's save.
	require.NoError(t, f.db.SaveFoundryFindingHypotheses(ctx, "w1", id26("R-FN1"), []model.FoundryFindingsHypothesis{hypothesis(f, "a", sid, model.HypEmerging{Finding: fingerprint("a"), At: time.Now().UTC()})}))
	f.publish(t, "w1", "R-FN1", insight(t, "a", func(w *store.FoundryFindingWrite) { w.Kind = model.FindingEmerging }))
	_, err = f.db.DecideFoundryFinding(ctx, f.ontology.ID, fingerprint("a"), id26("U1"), findings.Dismiss{Magnitude: 0.3})
	require.NoError(t, err)
	got, _ = f.db.ListFoundryFindingHypotheses(ctx, f.ontology.ID, "dismissed")
	require.Len(t, got, 1)
	assert.Equal(t, 0.3, got[0].State.(model.HypDismissed).MagnitudeAt)
	require.NoError(t, f.db.SaveFoundryFindingHypotheses(ctx, "w1", id26("R-FN1"), []model.FoundryFindingsHypothesis{hypothesis(f, "a", sid, model.HypWatching{})}))
	got, _ = f.db.ListFoundryFindingHypotheses(ctx, f.ontology.ID, "dismissed")
	assert.Len(t, got, 1, "a run does not undo it")
	// Restoring the finding brings the hypothesis back to emerging.
	_, err = f.db.DecideFoundryFinding(ctx, f.ontology.ID, fingerprint("a"), id26("U1"), findings.Restore{})
	require.NoError(t, err)
	got, _ = f.db.ListFoundryFindingHypotheses(ctx, f.ontology.ID, "emerging")
	assert.Len(t, got, 1)

	// More than 70 watching are refused, and nothing of the batch is kept.
	var many []model.FoundryFindingsHypothesis
	for i := range 71 {
		many = append(many, hypothesis(f, fmt.Sprintf("m%02d", i), sid, model.HypWatching{}))
	}
	assert.ErrorIs(t, f.db.SaveFoundryFindingHypotheses(ctx, "w1", id26("R-FN1"), many), store.ErrLimitExceeded)
	assert.Equal(t, 0, count(t, `SELECT COUNT(*) FROM foundry_finding_hypotheses WHERE ontology_id=? AND fingerprint LIKE 'm%'`, f.ontology.ID))

	// Candidates go with their run.
	require.NoError(t, f.db.SaveFoundryFindingCandidates(ctx, "w1", id26("R-FN1"), []model.FoundryFindingsCandidate{
		{Seq: 1, Lens: "risk", Verdict: "rejected", Reason: "bad_shape", JSON: []byte(`{"a":1}`)}, {Seq: 2, Lens: "hunt:G1", Verdict: "verified", JSON: []byte(`{"b":2}`), USDMicros: 40}}))
	cands, err := f.db.ListFoundryFindingCandidates(ctx, f.ontology.ID, id26("R-FN1"))
	require.NoError(t, err)
	require.Len(t, cands, 2)
	assert.Equal(t, "bad_shape", cands[0].Reason)
	takeOver(t, "R-FN1")
	assert.ErrorIs(t, f.db.SaveFoundryFindingCandidates(ctx, "w1", id26("R-FN1"), nil), store.ErrStale)
	assert.ErrorIs(t, f.db.SaveFoundryFindingHypotheses(ctx, "w1", id26("R-FN1"), nil), store.ErrStale)
}
