package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"slices"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

const (
	// FoundryGoalsActive is how many active goals an ontology holds.
	FoundryGoalsActive = 10
	// FoundryHuntsActive is how many active hunt goals a workspace holds.
	FoundryHuntsActive = 3
	// FoundryHuntFirstDelay is how long after a hunt is made or edited its pass is due.
	FoundryHuntFirstDelay = 2 * time.Minute
	// FoundryLeadsDismissedKept is how many dismissed leads a goal keeps (hash only).
	FoundryLeadsDismissedKept = 2000
)

var time0 time.Time

// FoundryHuntSlot is the goal's weekly slot after a time: the first instant
// after it that is the goal's offset into the UTC week, a hash of its id, so
// goals are spread over the week.
func FoundryHuntSlot(goalID string, after time.Time) time.Time {
	const week = 7 * 24 * time.Hour
	h := fnv.New32a()
	_, _ = h.Write([]byte(goalID))
	offset := time.Duration(h.Sum32()%uint32(week/time.Second)) * time.Second
	slot := after.UTC().Truncate(week).Add(offset)
	if !slot.After(after) {
		slot = slot.Add(week)
	}
	return slot
}

const foundryGoalColumns = `id, workspace_id, ontology_id, text, kind, metric_json, metric_pointer, target_value, target_direction, target_by, criteria_json,
  criteria_rev, hunt_due_at, h1_due_at, hunt_mark, hunt_cursor, last_hunt_run_id, last_hunt, variants_json, dismiss_seq, status, created_by, created_at, updated_at`

func scanFoundryGoal(row rowScanner) (*model.FoundryGoal, error) {
	var g model.FoundryGoal
	var kind, pointer, direction, lastRun, createdBy sql.NullString
	var target sql.NullString
	var by, due, h1 sql.NullTime
	var metric, criteria, mark, cursor, last, variants []byte
	var rev uint32
	var status string
	if err := row.Scan(&g.ID, &g.WorkspaceID, &g.OntologyID, &g.Text, &kind, &metric, &pointer, &target, &direction, &by, &criteria, &rev, &due, &h1,
		&mark, &cursor, &lastRun, &last, &variants, &g.DismissSeq, &status, &createdBy, &g.CreatedAt, &g.UpdatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	switch kind.String {
	case "metric":
		m := model.GoalMetric{Query: metric, Pointer: pointer.String}
		if target.Valid {
			m.Target = &model.GoalTarget{Value: target.String, Direction: model.GoalDirection(direction.String), By: timePtr(by)}
		}
		g.Kind = m
	case "hunt":
		g.Kind = model.GoalHunt{CriteriaJSON: criteria, Rev: rev}
	default:
		g.Kind = model.GoalUnmeasured{}
	}
	g.Archived, g.HuntDueAt, g.H1DueAt = status == "archived", timePtr(due), timePtr(h1)
	g.HuntMark, g.HuntCursor, g.LastHunt, g.Variants = mark, cursor, last, variants
	g.LastHuntRunID, g.CreatedBy = lastRun.String, createdBy.String
	return &g, nil
}

// goalKindColumns are the columns a goal's kind sets: kind, metric_json,
// metric_pointer, target_value, target_direction, target_by, criteria_json.
func goalKindColumns(k model.FindingGoalKind) (args []any, hunt bool, err error) {
	switch k := k.(type) {
	case model.GoalUnmeasured, nil:
		return []any{nil, nil, nil, nil, nil, nil, nil}, false, nil
	case model.GoalMetric:
		if len(k.Query) == 0 || k.Pointer == "" {
			return nil, false, fmt.Errorf("a metric goal needs its query and the pointer to its number")
		}
		var value, direction, by any
		if k.Target != nil {
			value, direction = k.Target.Value, string(k.Target.Direction)
			if k.Target.By != nil {
				by = k.Target.By.UTC()
			}
		}
		return []any{"metric", string(k.Query), k.Pointer, value, direction, by, nil}, false, nil
	case model.GoalHunt:
		if len(k.CriteriaJSON) == 0 {
			return nil, false, fmt.Errorf("a hunt goal needs its criteria")
		}
		return []any{"hunt", nil, nil, nil, nil, nil, string(k.CriteriaJSON)}, true, nil
	}
	return nil, false, fmt.Errorf("unknown goal kind %T", k)
}

// CreateFoundryGoal stores a goal (its ID, WorkspaceID, OntologyID, Text,
// Kind and CreatedBy set) of a live ontology, under the workspace's
// ontologies' locks: ErrLimitExceeded past FoundryGoalsActive active goals of
// the ontology or FoundryHuntsActive hunts of the workspace, ErrNotFound for
// an ontology that is not live. A hunt starts at revision 1 (a lower one is
// raised to it) and is due FoundryHuntFirstDelay from now: its ontology is
// owed the pass.
func (s *mysqlDB) CreateFoundryGoal(ctx context.Context, g *model.FoundryGoal) error {
	cols, hunt, err := goalKindColumns(g.Kind)
	if err != nil {
		return err
	}
	return s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		onts, err := tx.lockLiveFoundryOntologies(ctx, g.WorkspaceID)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(onts, func(o *model.FoundryOntology) bool { return o.ID == g.OntologyID }) {
			return ErrNotFound
		}
		if err := tx.checkFoundryGoalRoom(ctx, g.WorkspaceID, g.OntologyID, hunt); err != nil {
			return err
		}
		rev, dueExpr := 0, "NULL"
		if hunt {
			rev, dueExpr = int(max(g.Kind.(model.GoalHunt).Rev, 1)), fmt.Sprintf("NOW(6) + INTERVAL %d MICROSECOND", FoundryHuntFirstDelay.Microseconds())
		}
		_, err = tx.db.ExecContext(ctx, `INSERT INTO foundry_goals (id, workspace_id, ontology_id, text, kind, metric_json, metric_pointer, target_value,
  target_direction, target_by, criteria_json, criteria_rev, hunt_due_at, created_by) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, `+dueExpr+`, ?)`,
			append(append([]any{g.ID, g.WorkspaceID, g.OntologyID, g.Text}, cols...), rev, nullString(g.CreatedBy))...)
		if err != nil {
			return fmt.Errorf("create goal: %w", err)
		}
		if hunt {
			return tx.oweFoundryFindings(ctx, g.WorkspaceID, g.OntologyID, model.FoundryFindingsHunt, FoundryHuntFirstDelay, time0)
		}
		return nil
	})
}

// checkFoundryGoalRoom refuses (ErrLimitExceeded) a goal past the caps, in the
// caller's transaction under the workspace's ontology locks.
func (s *mysqlDB) checkFoundryGoalRoom(ctx context.Context, workspaceID, ontologyID string, hunt bool) error {
	var goals, hunts int
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(ontology_id=?), 0), COALESCE(SUM(kind='hunt'), 0) FROM foundry_goals
WHERE workspace_id=? AND status='active'`, ontologyID, workspaceID).Scan(&goals, &hunts); err != nil {
		return err
	}
	if goals >= FoundryGoalsActive || (hunt && hunts >= FoundryHuntsActive) {
		return ErrLimitExceeded
	}
	return nil
}

// GetFoundryGoal is a goal of an ontology: ErrNotFound for none.
func (s *mysqlDB) GetFoundryGoal(ctx context.Context, ontologyID, id string) (*model.FoundryGoal, error) {
	return scanFoundryGoal(s.db.QueryRowContext(ctx, `SELECT `+foundryGoalColumns+` FROM foundry_goals WHERE ontology_id=? AND id=?`, ontologyID, id))
}

// ListFoundryGoals are an ontology's goals, oldest first; the archived ones
// too with archived.
func (s *mysqlDB) ListFoundryGoals(ctx context.Context, ontologyID string, archived bool) ([]*model.FoundryGoal, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+foundryGoalColumns+` FROM foundry_goals WHERE ontology_id=? AND (status='active' OR ?) ORDER BY created_at, id`, ontologyID, archived)
	if err != nil {
		return nil, fmt.Errorf("list goals: %w", err)
	}
	return scanAll(rows, scanFoundryGoal)
}

// UpdateFoundryGoal changes an active goal as u says and returns it:
// ErrNotFound for none or an archived one, ErrConflict when ExpectRev is not
// its revision, ErrLimitExceeded when it becomes a hunt past the cap, and an
// error for a kind it cannot become (a hunt and a metric are never each
// other). A hunt whose criteria changed takes the next revision, drops the
// pass's cursor and is due FoundryHuntFirstDelay from now.
func (s *mysqlDB) UpdateFoundryGoal(ctx context.Context, workspaceID, ontologyID, id string, u model.FoundryGoalUpdate) (*model.FoundryGoal, error) {
	var out *model.FoundryGoal
	err := s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		if _, err := tx.lockLiveFoundryOntologies(ctx, workspaceID); err != nil {
			return err
		}
		g, err := scanFoundryGoal(tx.db.QueryRowContext(ctx, `SELECT `+foundryGoalColumns+` FROM foundry_goals WHERE ontology_id=? AND id=? FOR UPDATE`, ontologyID, id))
		if err != nil {
			return err
		}
		if g.Archived || g.WorkspaceID != workspaceID {
			return ErrNotFound
		}
		old, wasHunt := g.Kind.(model.GoalHunt)
		if u.ExpectRev != nil && (!wasHunt || old.Rev != *u.ExpectRev) {
			return ErrConflict
		}
		set, args := []string{}, []any{}
		if u.Text != nil {
			set, args = append(set, "text=?"), append(args, *u.Text)
		}
		criteriaChanged := false
		if u.Kind != nil {
			cols, hunt, err := goalKindColumns(u.Kind)
			if err != nil {
				return err
			}
			_, wasMetric := g.Kind.(model.GoalMetric)
			_, isMetric := u.Kind.(model.GoalMetric)
			switch {
			case wasHunt && !hunt, wasMetric && !isMetric, hunt && !wasHunt && !isUnmeasured(g.Kind), isMetric && !wasMetric && !isUnmeasured(g.Kind):
				return fmt.Errorf("a goal's kind never changes, except from none")
			}
			set = append(set, "kind=?", "metric_json=?", "metric_pointer=?", "target_value=?", "target_direction=?", "target_by=?", "criteria_json=?")
			args = append(args, cols...)
			if hunt {
				if !wasHunt {
					if err := tx.checkFoundryGoalRoom(ctx, workspaceID, ontologyID, true); err != nil {
						return err
					}
					set = append(set, "criteria_rev=1")
					criteriaChanged = true
				} else {
					criteriaChanged = !sameJSON(old.CriteriaJSON, u.Kind.(model.GoalHunt).CriteriaJSON)
					if criteriaChanged {
						set = append(set, "criteria_rev=criteria_rev+1")
					}
				}
			}
		}
		if criteriaChanged {
			set = append(set, "hunt_cursor=NULL", "hunt_due_at=NOW(6) + INTERVAL ? MICROSECOND", "h1_due_at=NOW(6)")
			args = append(args, FoundryHuntFirstDelay.Microseconds())
		}
		if u.Variants != nil && (wasHunt || criteriaChanged) {
			set, args = append(set, "variants_json=?"), append(args, nullJSON(*u.Variants))
		}
		if len(set) > 0 {
			if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_goals SET `+joinComma(set)+` WHERE id=?`, append(args, id)...); err != nil {
				return fmt.Errorf("update goal: %w", err)
			}
		}
		if criteriaChanged {
			if err := tx.oweFoundryFindings(ctx, workspaceID, ontologyID, model.FoundryFindingsHunt, FoundryHuntFirstDelay, time0); err != nil {
				return err
			}
		}
		out, err = scanFoundryGoal(tx.db.QueryRowContext(ctx, `SELECT `+foundryGoalColumns+` FROM foundry_goals WHERE id=?`, id))
		return err
	})
	return out, err
}

func isUnmeasured(k model.FindingGoalKind) bool {
	_, ok := k.(model.GoalUnmeasured)
	return ok
}

// sameJSON compares two JSON documents as MySQL would store them: by value.
func sameJSON(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return bytes.Equal(a, b)
	}
	xa, _ := json.Marshal(x)
	yb, _ := json.Marshal(y)
	return bytes.Equal(xa, yb)
}

// ArchiveFoundryGoal archives an active goal, in one transaction under its
// ontology's lock: its open findings go stale (goal_archived), its dismissed
// leads are deleted, its hypotheses are dropped (goal_archived) or, once
// dismissed, deleted, and its hunt's schedule, cursor and variants are
// cleared. ErrNotFound for none or one already archived.
func (s *mysqlDB) ArchiveFoundryGoal(ctx context.Context, workspaceID, ontologyID, id string) error {
	return s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		if _, err := tx.lockLiveFoundryOntology(ctx, workspaceID, ontologyID); err != nil {
			return err
		}
		var status string
		if err := tx.db.QueryRowContext(ctx, `SELECT status FROM foundry_goals WHERE ontology_id=? AND id=? AND workspace_id=? FOR UPDATE`, ontologyID, id, workspaceID).Scan(&status); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if status != "active" {
			return ErrNotFound
		}
		rows, err := tx.db.QueryContext(ctx, `SELECT fingerprint FROM foundry_findings WHERE ontology_id=? AND goal_id=? AND status IN ('new', 'acknowledged', 'accepted')`, ontologyID, id)
		if err != nil {
			return err
		}
		open, err := scanStrings(rows)
		if err != nil {
			return err
		}
		for _, fp := range open {
			if err := tx.staleFoundryFinding(ctx, ontologyID, fp, model.StaleGoalArchived{}); err != nil {
				return err
			}
		}
		for _, q := range []string{
			`DELETE FROM foundry_findings WHERE ontology_id=? AND goal_id=? AND kind='lead' AND status='dismissed'`,
			`UPDATE foundry_finding_hypotheses SET state='dropped', drop_reason='goal_archived', dismissed_magnitude=NULL, ended_at=NOW(6)
WHERE ontology_id=? AND goal_id=? AND state IN ('watching', 'emerging')`,
			`DELETE FROM foundry_finding_hypotheses WHERE ontology_id=? AND goal_id=? AND state='dismissed'`,
			`UPDATE foundry_goals SET status='archived', hunt_due_at=NULL, h1_due_at=NULL, hunt_cursor=NULL, variants_json=NULL WHERE ontology_id=? AND id=?`,
		} {
			if _, err := tx.db.ExecContext(ctx, q, ontologyID, id); err != nil {
				return fmt.Errorf("archive goal: %w", err)
			}
		}
		return nil
	})
}

// DueFoundryHunts are up to limit of the ontology's active hunt goals whose
// criteria pass is due (a new load state, an edit or Hunt now: h1_due_at) or
// whose weekly slot has come (hunt_due_at, Weekly: the hunter's turn), the
// most overdue first.
func (s *mysqlDB) DueFoundryHunts(ctx context.Context, ontologyID string, limit int) ([]model.FoundryHuntDue, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+foundryGoalColumns+`, hunt_due_at <= NOW(6) FROM foundry_goals
WHERE ontology_id=? AND status='active' AND kind='hunt' AND (hunt_due_at <= NOW(6) OR h1_due_at <= NOW(6))
ORDER BY LEAST(COALESCE(hunt_due_at, h1_due_at), COALESCE(h1_due_at, hunt_due_at)), id LIMIT ?`, ontologyID, limit)
	if err != nil {
		return nil, fmt.Errorf("find due hunts: %w", err)
	}
	return scanAll(rows, func(r rowScanner) (model.FoundryHuntDue, error) {
		var d model.FoundryHuntDue
		var weekly sql.NullBool
		g, err := scanFoundryGoalWith(r, &weekly)
		if err != nil {
			return d, err
		}
		d.Goal, d.Weekly = *g, weekly.Bool
		return d, nil
	})
}

// FinishFoundryHunt records a hunt goal's pass while workerID holds the run
// (ErrStale otherwise). ErrNotFound for a goal that is not an active hunt of
// the run's ontology. It reports whether the variants were replaced: false
// when they changed since the worker read them (a person confirmed or
// dismissed one), which keeps theirs.
func (s *mysqlDB) FinishFoundryHunt(ctx context.Context, workerID, runID string, f model.FoundryHuntFinish) (bool, error) {
	replaced := false
	err := s.withFoundryFindingRun(ctx, workerID, runID, false, func(tx *mysqlDB, run *model.FoundryFindingsRun) error {
		var variants []byte
		if err := tx.db.QueryRowContext(ctx, `SELECT variants_json FROM foundry_goals WHERE id=? AND ontology_id=? AND status='active' AND kind='hunt' FOR UPDATE`,
			f.GoalID, run.OntologyID).Scan(&variants); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		set, args := []string{"last_hunt_run_id=?", "last_hunt=?"}, []any{runID, nullJSON(f.Last)}
		if !f.StillDue {
			set = append(set, "h1_due_at=NULL")
		}
		if f.Weekly {
			set, args = append(set, "hunt_due_at=?"), append(args, FoundryHuntSlot(f.GoalID, time.Now().Add(24*time.Hour)))
		}
		if f.Mark != nil {
			set, args = append(set, "hunt_mark=?"), append(args, nullJSON(*f.Mark))
		}
		if f.Cursor != nil {
			set, args = append(set, "hunt_cursor=?"), append(args, nullJSON(*f.Cursor))
		}
		if f.Variants != nil && sameJSON(variants, f.VariantsWas) {
			set, args = append(set, "variants_json=?"), append(args, nullJSON(*f.Variants))
			replaced = true
		}
		_, err := tx.db.ExecContext(ctx, `UPDATE foundry_goals SET `+joinComma(set)+` WHERE id=?`, append(args, f.GoalID)...)
		return err
	})
	return replaced, err
}

func scanFoundryGoalWith(row rowScanner, extra ...any) (*model.FoundryGoal, error) {
	return scanFoundryGoal(extraScanner{row, extra})
}

// GetFoundryFindingsSettings is a workspace's settings, the defaults (on, the
// swarm off, no cap of its own) when none were saved.
func (s *mysqlDB) GetFoundryFindingsSettings(ctx context.Context, workspaceID string) (*model.FoundryFindingsSettings, error) {
	set := &model.FoundryFindingsSettings{WorkspaceID: workspaceID, Enabled: true}
	var cap sql.NullInt64
	var muted []byte
	var by sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT enabled, agent_enabled, monthly_usd_micros, muted_families, updated_by, updated_at FROM foundry_findings_settings WHERE workspace_id=?`,
		workspaceID).Scan(&set.Enabled, &set.AgentEnabled, &cap, &muted, &by, &set.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return set, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read findings settings: %w", err)
	}
	if cap.Valid {
		set.MonthlyUSDMicros = &cap.Int64
	}
	if len(muted) > 0 {
		if err := json.Unmarshal(muted, &set.MutedFamilies); err != nil {
			return nil, fmt.Errorf("findings settings' muted families: %w", err)
		}
	}
	set.UpdatedBy = by.String
	return set, nil
}

// SetFoundryFindingsSettings saves a workspace's settings (an upsert, so a
// workspace's first save and its spend's locks never race on a missing row).
func (s *mysqlDB) SetFoundryFindingsSettings(ctx context.Context, set *model.FoundryFindingsSettings) error {
	if set.MonthlyUSDMicros != nil && *set.MonthlyUSDMicros < 0 {
		return fmt.Errorf("a monthly cap below nothing")
	}
	var cap, muted any
	if set.MonthlyUSDMicros != nil {
		cap = *set.MonthlyUSDMicros
	}
	if len(set.MutedFamilies) > 0 {
		b, _ := json.Marshal(set.MutedFamilies)
		muted = string(b)
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO foundry_findings_settings (workspace_id, enabled, agent_enabled, monthly_usd_micros, muted_families, updated_by) VALUES (?, ?, ?, ?, ?, ?)
ON DUPLICATE KEY UPDATE enabled=VALUES(enabled), agent_enabled=VALUES(agent_enabled), monthly_usd_micros=VALUES(monthly_usd_micros),
  muted_families=VALUES(muted_families), updated_by=VALUES(updated_by)`, set.WorkspaceID, set.Enabled, set.AgentEnabled, cap, muted, nullString(set.UpdatedBy))
	if err != nil {
		return fmt.Errorf("save findings settings: %w", err)
	}
	return nil
}
