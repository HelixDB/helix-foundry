package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Measures and history. An ontology keeps, per measure key, the current
// answer and the one before it, read on another load state: the change
// detectors' baseline and the answer a change finding holds against ("as
// recorded"). A measure that read the same load state as the stored one
// replaces it and leaves the baseline alone; a failed one never displaces an
// answer (a failure is not measured, never zero). History is a packed series
// of at most 278 points per key (findings.History), appended in the same
// transaction as the measure.

// FoundryFindingMeasureKey is the table's key of a plan's key text.
func FoundryFindingMeasureKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// FoundryFindingSeriesSample is one value for a series: its place (identity
// and point), what it is, and the findings.Sample to record. Splits are the
// days compaction must not merge across (a watching hypothesis's registered
// point). KeepRank is the series' place when the ontology is at its cap.
type FoundryFindingSeriesSample struct {
	Identity, Point string
	Family          model.FindingFamily
	Unit            string
	KeepRank        uint8
	Sample          findings.Sample
	// More are further samples of the same series, recorded after Sample in order (a long series' newly completed
	// buckets, each a point on its own day).
	More   []findings.Sample
	Splits []findings.Day
}

// FoundryFindingSeriesResult says what recording a sample did to its series.
// Reset: the basis changed, and the series' hypotheses were dropped as
// series_reset and its emerging findings made stale (not_measurable).
type FoundryFindingSeriesResult struct {
	SeriesID string
	Recorded findings.Recorded
}

// FoundryFindingMeasuresSave is a run's measures and the points they add.
type FoundryFindingMeasuresSave struct {
	WorkerID, RunID string
	Measures        []model.FoundryFindingsMeasure
	// Planned, if not empty, is every key the catalogue plans (key texts):
	// the ontology's measures of any other key are deleted. PlannedIdentities
	// are the series identities still planned: any other series is marked
	// unplanned from AsOf, and one unplanned for 90 days deleted.
	Planned           []string
	PlannedIdentities []string
	Series            []FoundryFindingSeriesSample
	AsOf              findings.Day
}

const foundryFindingMeasureColumns = `key_text, identity, family, read_json, answer_json, answer_hash, failure, unfilled, time_dependent, requests, basis,
  load_id, load_rev, version_id, asked_on, measured_at`

const foundryFindingPrevColumns = `prev_read_json, prev_answer_json, prev_answer_hash, prev_unfilled, prev_time_dependent, prev_basis, prev_load_id,
  prev_load_rev, prev_version_id, prev_asked_on, prev_measured_at`

// SaveFoundryFindingMeasures stores the run's measures, with the history
// points they add and the pruning of keys the catalogue stopped planning, in
// one transaction, while workerID holds the run and its load is still the
// ontology's current one (ErrStale otherwise).
func (s *mysqlDB) SaveFoundryFindingMeasures(ctx context.Context, in FoundryFindingMeasuresSave) ([]FoundryFindingSeriesResult, error) {
	var results []FoundryFindingSeriesResult
	err := s.withFoundryFindingRun(ctx, in.WorkerID, in.RunID, true, func(tx *mysqlDB, run *model.FoundryFindingsRun) error {
		for chunk := range slices.Chunk(in.Measures, 100) {
			keys := make([]string, len(chunk))
			for i, m := range chunk {
				keys[i] = FoundryFindingMeasureKey(m.Key)
			}
			rows, err := tx.db.QueryContext(ctx, `SELECT measure_key, answer_json IS NOT NULL, load_id, load_rev FROM foundry_finding_measures
WHERE ontology_id=? AND measure_key IN (`+idPlaceholders(len(keys))+`) FOR UPDATE`, append([]any{run.OntologyID}, toAnySlice(keys)...)...)
			if err != nil {
				return fmt.Errorf("lock measures: %w", err)
			}
			type stored struct {
				answered bool
				loadID   string
				loadRev  uint64
			}
			have := map[string]stored{}
			for rows.Next() {
				var k string
				var st stored
				if err := rows.Scan(&k, &st.answered, &st.loadID, &st.loadRev); err != nil {
					_ = rows.Close()
					return err
				}
				have[k] = st
			}
			_ = rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			for i, m := range chunk {
				if err := tx.writeFoundryFindingMeasure(ctx, run, keys[i], m, have[keys[i]], func() bool { _, ok := have[keys[i]]; return ok }()); err != nil {
					return err
				}
			}
		}
		if len(in.Planned) > 0 {
			keys := make([]string, len(in.Planned))
			for i, k := range in.Planned {
				keys[i] = FoundryFindingMeasureKey(k)
			}
			if _, err := tx.db.ExecContext(ctx, `DELETE FROM foundry_finding_measures WHERE ontology_id=? AND measure_key NOT IN (`+idPlaceholders(len(keys))+`)`,
				append([]any{run.OntologyID}, toAnySlice(keys)...)...); err != nil {
				return fmt.Errorf("prune unplanned measures: %w", err)
			}
		}
		var err error
		results, err = tx.appendFoundryFindingSeries(ctx, run, in.Series, in.AsOf)
		if err != nil {
			return err
		}
		return tx.sweepFoundryFindingSeries(ctx, run.OntologyID, in.PlannedIdentities, in.AsOf)
	})
	return results, err
}

// writeFoundryFindingMeasure writes m under key given what the table holds.
func (s *mysqlDB) writeFoundryFindingMeasure(ctx context.Context, run *model.FoundryFindingsRun, key string, m model.FoundryFindingsMeasure, st struct {
	answered bool
	loadID   string
	loadRev  uint64
}, exists bool) error {
	failed := len(m.Answer) == 0
	if failed && m.Failure == "" {
		return fmt.Errorf("measure %q has neither an answer nor a failure", m.Key)
	}
	if !failed && m.Failure != "" {
		return fmt.Errorf("measure %q has an answer and a failure", m.Key)
	}
	values := []any{m.Key, m.Identity, string(m.Family), string(m.Read), nullJSON(m.Answer), nullString(m.AnswerHash), nullString(m.Failure), m.Unfilled,
		m.TimeDep, m.Requests, m.Basis, m.LoadID, m.LoadRev, m.VersionID, m.AskedOn.UTC()}
	switch {
	case !exists:
		_, err := s.db.ExecContext(ctx, `INSERT INTO foundry_finding_measures (ontology_id, measure_key, key_text, identity, family, read_json, answer_json,
  answer_hash, failure, unfilled, time_dependent, requests, basis, load_id, load_rev, version_id, asked_on) VALUES (?, ?, `+idPlaceholders(len(values))+`)`,
			append([]any{run.OntologyID, key}, values...)...)
		return err
	case failed && st.answered:
		return nil
	}
	set := `key_text=?, identity=?, family=?, read_json=?, answer_json=?, answer_hash=?, failure=?, unfilled=?, time_dependent=?, requests=?, basis=?,
  load_id=?, load_rev=?, version_id=?, asked_on=?, measured_at=NOW(6)`
	if !failed && st.answered && (st.loadID != m.LoadID || st.loadRev != m.LoadRev) {
		// The current answer becomes the baseline: assigned first, as MySQL
		// assigns left to right.
		set = `prev_read_json=read_json, prev_answer_json=answer_json, prev_answer_hash=answer_hash, prev_unfilled=unfilled,
  prev_time_dependent=time_dependent, prev_basis=basis, prev_load_id=load_id, prev_load_rev=load_rev, prev_version_id=version_id,
  prev_asked_on=asked_on, prev_measured_at=measured_at, ` + set
	}
	_, err := s.db.ExecContext(ctx, `UPDATE foundry_finding_measures SET `+set+` WHERE ontology_id=? AND measure_key=?`, append(values, run.OntologyID, key)...)
	return err
}

// ListFoundryFindingMeasures is the ontology's stored measures of keys (key
// texts; all of them when none), each with its baseline.
func (s *mysqlDB) ListFoundryFindingMeasures(ctx context.Context, ontologyID string, keys ...string) (map[string]model.FoundryFindingsMeasurePair, error) {
	query := `SELECT ` + foundryFindingMeasureColumns + `, ` + foundryFindingPrevColumns + ` FROM foundry_finding_measures WHERE ontology_id=?`
	args := []any{ontologyID}
	if len(keys) > 0 {
		hashes := make([]string, len(keys))
		for i, k := range keys {
			hashes[i] = FoundryFindingMeasureKey(k)
		}
		query += ` AND measure_key IN (` + idPlaceholders(len(hashes)) + `)`
		args = append(args, toAnySlice(hashes)...)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list findings measures: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]model.FoundryFindingsMeasurePair{}
	for rows.Next() {
		var cur model.FoundryFindingsMeasure
		var answer, answerHash, failure sql.NullString
		var prev struct {
			read, answer, hash, basis, load, version sql.NullString
			unfilled, timeDep                        sql.NullBool
			rev                                      sql.NullInt64
			asked, measured                          sql.NullTime
		}
		var read string
		var family string
		if err := rows.Scan(&cur.Key, &cur.Identity, &family, &read, &answer, &answerHash, &failure, &cur.Unfilled, &cur.TimeDep, &cur.Requests, &cur.Basis,
			&cur.LoadID, &cur.LoadRev, &cur.VersionID, &cur.AskedOn, &cur.MeasuredAt,
			&prev.read, &prev.answer, &prev.hash, &prev.unfilled, &prev.timeDep, &prev.basis, &prev.load, &prev.rev, &prev.version, &prev.asked, &prev.measured); err != nil {
			return nil, err
		}
		cur.Family, cur.Read, cur.Answer, cur.AnswerHash, cur.Failure = model.FindingFamily(family), []byte(read), []byte(answer.String), answerHash.String, failure.String
		if !answer.Valid {
			cur.Answer = nil
		}
		pair := model.FoundryFindingsMeasurePair{Current: cur}
		if prev.load.Valid {
			pair.Prev = &model.FoundryFindingsMeasure{Key: cur.Key, Identity: cur.Identity, Family: cur.Family, Read: []byte(prev.read.String), Answer: []byte(prev.answer.String),
				AnswerHash: prev.hash.String, Unfilled: prev.unfilled.Bool, TimeDep: prev.timeDep.Bool, Requests: 0, Basis: prev.basis.String, LoadID: prev.load.String,
				LoadRev: uint64(prev.rev.Int64), VersionID: prev.version.String, AskedOn: prev.asked.Time, MeasuredAt: prev.measured.Time}
		}
		out[cur.Key] = pair
	}
	return out, rows.Err()
}

// AppendFoundryFindingSeries records the samples' points in their series, in
// the transaction of the call (SaveFoundryFindingMeasures does the same with
// its measures), while workerID holds the run.
func (s *mysqlDB) AppendFoundryFindingSeries(ctx context.Context, workerID, runID string, samples []FoundryFindingSeriesSample, asOf findings.Day) ([]FoundryFindingSeriesResult, error) {
	var results []FoundryFindingSeriesResult
	err := s.withFoundryFindingRun(ctx, workerID, runID, true, func(tx *mysqlDB, run *model.FoundryFindingsRun) error {
		var err error
		results, err = tx.appendFoundryFindingSeries(ctx, run, samples, asOf)
		return err
	})
	return results, err
}

const foundryFindingSeriesColumns = `series_id, ontology_id, workspace_id, identity, point, family, unit, basis, points, last_load_id, last_load_rev,
  last_point_on, reset_at, unplanned_since, keep_rank`

func scanFoundryFindingSeries(row rowScanner) (model.FoundryFindingsSeries, error) {
	var r model.FoundryFindingsSeries
	var reset, unplanned sql.NullTime
	var family string
	if err := row.Scan(&r.ID, &r.OntologyID, &r.WorkspaceID, &r.Identity, &r.Point, &family, &r.Unit, &r.Basis, &r.Points, &r.LastLoadID, &r.LastLoadRev,
		&r.LastPointOn, &reset, &unplanned, &r.KeepRank); err != nil {
		return r, err
	}
	r.Family, r.ResetAt, r.UnplannedSince = model.FindingFamily(family), timePtr(reset), timePtr(unplanned)
	return r, nil
}

// ListFoundryFindingSeries is the ontology's stored series: those of ids, or
// all (at most 500) when none.
func (s *mysqlDB) ListFoundryFindingSeries(ctx context.Context, ontologyID string, ids ...string) ([]model.FoundryFindingsSeries, error) {
	query := `SELECT ` + foundryFindingSeriesColumns + ` FROM foundry_finding_series WHERE ontology_id=?`
	args := []any{ontologyID}
	if len(ids) > 0 {
		query += ` AND series_id IN (` + idPlaceholders(len(ids)) + `)`
		args = append(args, toAnySlice(ids)...)
	}
	rows, err := s.db.QueryContext(ctx, query+` ORDER BY series_id`, args...)
	if err != nil {
		return nil, fmt.Errorf("list findings series: %w", err)
	}
	return scanAll(rows, scanFoundryFindingSeries)
}

func (s *mysqlDB) appendFoundryFindingSeries(ctx context.Context, run *model.FoundryFindingsRun, samples []FoundryFindingSeriesSample, asOf findings.Day) ([]FoundryFindingSeriesResult, error) {
	if len(samples) == 0 {
		return nil, nil
	}
	ids := make([]string, len(samples))
	for i, sm := range samples {
		ids[i] = findings.SeriesID(sm.Identity, sm.Point)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+foundryFindingSeriesColumns+` FROM foundry_finding_series WHERE ontology_id=? FOR UPDATE`, run.OntologyID)
	if err != nil {
		return nil, fmt.Errorf("lock series: %w", err)
	}
	stored, err := scanAll(rows, scanFoundryFindingSeries)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]model.FoundryFindingsSeries, len(stored))
	for _, r := range stored {
		byID[r.ID] = r
	}
	// Room for the new series first: expired and then the lowest ranked go.
	incoming := 0
	seen := map[string]bool{}
	for _, id := range ids {
		if _, ok := byID[id]; !ok && !seen[id] {
			incoming++
		}
		seen[id] = true
	}
	standing := make([]findings.Standing, len(stored))
	for i, r := range stored {
		standing[i] = findings.Standing{ID: r.ID, Rank: r.KeepRank}
		if r.UnplannedSince != nil {
			d := findings.DayOf(*r.UnplannedSince)
			standing[i].UnplannedSince = &d
		}
	}
	if drop := findings.Evict(standing, incoming, asOf); len(drop) > 0 {
		for batch := range slices.Chunk(drop, 200) {
			if _, err := s.db.ExecContext(ctx, `DELETE FROM foundry_finding_series WHERE ontology_id=? AND series_id IN (`+idPlaceholders(len(batch))+`)`,
				append([]any{run.OntologyID}, toAnySlice(batch)...)...); err != nil {
				return nil, fmt.Errorf("evict series: %w", err)
			}
		}
		for _, id := range drop {
			delete(byID, id)
		}
	}
	results := make([]FoundryFindingSeriesResult, 0, len(samples))
	for i, sm := range samples {
		id := ids[i]
		track := findings.Track{Identity: sm.Identity, Point: sm.Point, Family: sm.Family}
		row, had := byID[id]
		if had {
			h, err := findings.Decode(row.Points)
			if err != nil {
				return nil, fmt.Errorf("series %s: %w", id, err)
			}
			track.History, track.Basis, track.LastLoad = h, row.Basis, findings.LoadState{LoadID: row.LastLoadID, Rev: row.LastLoadRev}
			if row.ResetAt != nil {
				d := findings.DayOf(*row.ResetAt)
				track.ResetAt = &d
			}
			if row.UnplannedSince != nil {
				d := findings.DayOf(*row.UnplannedSince)
				track.UnplannedSince = &d
			}
		}
		out, rec, err := track.Record(sm.Sample, asOf, sm.Splits)
		if err != nil {
			return nil, fmt.Errorf("series %s: %w", id, err)
		}
		for _, more := range sm.More {
			next, again, err := out.Record(more, asOf, sm.Splits)
			if err != nil {
				return nil, fmt.Errorf("series %s: %w", id, err)
			}
			out = next
			if rec == findings.Skipped && again == findings.Appended {
				rec = findings.Appended
			}
		}
		results = append(results, FoundryFindingSeriesResult{SeriesID: id, Recorded: rec})
		if rec == findings.Skipped {
			if had {
				if _, err := s.db.ExecContext(ctx, `UPDATE foundry_finding_series SET unplanned_since=NULL, keep_rank=? WHERE ontology_id=? AND series_id=?`, sm.KeepRank, run.OntologyID, id); err != nil {
					return nil, err
				}
			}
			continue
		}
		var reset any
		if out.ResetAt != nil {
			reset = out.ResetAt.Time()
		}
		last := sm.Sample.Day.Time()
		if _, err := s.db.ExecContext(ctx, `INSERT INTO foundry_finding_series (ontology_id, series_id, workspace_id, identity, point, family, unit, basis, points,
  last_load_id, last_load_rev, last_point_on, reset_at, unplanned_since, keep_rank) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, ?)
ON DUPLICATE KEY UPDATE family=VALUES(family), unit=VALUES(unit), basis=VALUES(basis), points=VALUES(points), last_load_id=VALUES(last_load_id),
  last_load_rev=VALUES(last_load_rev), last_point_on=VALUES(last_point_on), reset_at=VALUES(reset_at), unplanned_since=NULL, keep_rank=VALUES(keep_rank)`,
			run.OntologyID, id, run.WorkspaceID, sm.Identity, sm.Point, string(sm.Family), sm.Unit, out.Basis, out.History.Encode(),
			out.LastLoad.LoadID, out.LastLoad.Rev, last, reset, sm.KeepRank); err != nil {
			return nil, fmt.Errorf("write series %s: %w", id, err)
		}
		if rec == findings.Reset && had {
			if err := s.resetFoundryFindingSeries(ctx, run.OntologyID, id); err != nil {
				return nil, err
			}
		}
	}
	return results, nil
}

// resetFoundryFindingSeries drops the hypotheses on a series whose points were
// cleared (a basis change) as series_reset, and makes the emerging findings
// they promoted stale (not_measurable).
func (s *mysqlDB) resetFoundryFindingSeries(ctx context.Context, ontologyID, seriesID string) error {
	rows, err := s.db.QueryContext(ctx, `SELECT fingerprint, state FROM foundry_finding_hypotheses
WHERE ontology_id=? AND series_id=? AND state IN ('watching', 'emerging') FOR UPDATE`, ontologyID, seriesID)
	if err != nil {
		return err
	}
	type hyp struct{ fingerprint, state string }
	hyps, err := scanAll(rows, func(r rowScanner) (hyp, error) {
		var h hyp
		return h, r.Scan(&h.fingerprint, &h.state)
	})
	if err != nil {
		return err
	}
	for _, h := range hyps {
		if _, err := s.db.ExecContext(ctx, `UPDATE foundry_finding_hypotheses SET state='dropped', drop_reason='series_reset', ended_at=NOW(6)
WHERE ontology_id=? AND fingerprint=?`, ontologyID, h.fingerprint); err != nil {
			return err
		}
		if h.state == "emerging" {
			if err := s.staleFoundryFinding(ctx, ontologyID, h.fingerprint, model.StaleNotMeasurable{}); err != nil {
				return err
			}
		}
	}
	return nil
}

// sweepFoundryFindingSeries marks the series whose identity the catalogue no
// longer plans unplanned from asOf, and deletes those unplanned for 90 days.
func (s *mysqlDB) sweepFoundryFindingSeries(ctx context.Context, ontologyID string, planned []string, asOf findings.Day) error {
	if len(planned) > 0 {
		if _, err := s.db.ExecContext(ctx, `UPDATE foundry_finding_series SET unplanned_since=?
WHERE ontology_id=? AND unplanned_since IS NULL AND identity NOT IN (`+idPlaceholders(len(planned))+`)`,
			append([]any{asOf.Time(), ontologyID}, toAnySlice(planned)...)...); err != nil {
			return fmt.Errorf("mark unplanned series: %w", err)
		}
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM foundry_finding_series WHERE ontology_id=? AND unplanned_since <= ?`,
		ontologyID, asOf.Add(-findings.UnplannedDays).Time())
	return err
}

// staleFoundryFinding makes an open finding stale for reason (findings.Next's
// Lost), under its row's lock: nothing when it is not open or absent.
func (s *mysqlDB) staleFoundryFinding(ctx context.Context, ontologyID, fingerprint string, reason model.FindingStaleReason) error {
	f, err := s.lockFoundryFinding(ctx, ontologyID, fingerprint)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	tr, err := findings.Next(f.Kind, f.Status, findings.Lost{Reason: reason})
	if err != nil || tr.To == nil || tr.To.Name() == f.Status.Name() {
		return nil
	}
	return s.writeFoundryFindingStatus(ctx, f, tr.To)
}
