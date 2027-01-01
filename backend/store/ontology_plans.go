package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Subgraph plans (migrations/20270120000000_foundry_subgraph_drafting.sql).
// Every write of a plan takes, in order, its workspace's lock (when it
// queues a step), its ontology's lock, then the plan's row: the order every
// writer of generations takes them, so a plan's write and a generation's
// never wait on each other in a cycle.

// ErrPlanLive means a subgraph plan of the ontology is running or holding,
// so nothing but its own steps writes a version of it: a generation, a
// revision, a proposal or a version a person writes waits until the plan
// is paused, cancelled or done.
var ErrPlanLive = errors.New("store: a subgraph plan is running on the ontology")

// ErrPlanBaseMoved means a confirm found that the plan's base isn't the
// ontology's newest finished version (NewestFinishedOntologyVersion): the
// plan would draft over a stale head, or one no step can build on.
var ErrPlanBaseMoved = errors.New("store: the plan's base is not the newest finished version")

const ontologyPlanColumns = `id, workspace_id, ontology_id, state, revision, plan, base_version_id, proposed_by_generation_id, review_after_first,
       acknowledged, pause_requested, max_usd_micros, load_when_done, hold_reason, hold_entry, hold_detail, estimate, driver_user_id,
       created_by_user_id, confirmed_at, expires_at, created_at, updated_at`

// CreateOntologyPlan stores p as its ontology's proposed plan, written by a
// person (Add, Redraft) over the newest finished version, under the
// ontology's lock. A proposed plan the ontology already has is cancelled in
// the same transaction; a running or holding one is ErrConflict. p.State must
// be proposed (or unset); the store sets it, the revision (0) and the expiry
// (ProposedPlanTTL from now). ErrNotFound means the ontology is gone.
// Validating the plan itself is package draftplan's.
func (s *mysqlDB) CreateOntologyPlan(ctx context.Context, p *model.OntologyPlan) error {
	return s.withTx(ctx, func(tx *mysqlDB) error {
		if _, err := tx.lockLiveFoundryOntology(ctx, p.WorkspaceID, p.OntologyID); err != nil {
			return err
		}
		return insertProposedPlan(ctx, tx.db, p)
	})
}

// insertProposedPlan inserts p proposed under its ontology's lock, which the
// caller holds, cancelling the ontology's proposed plan if it has one:
// ErrConflict when it has one running or holding.
func insertProposedPlan(ctx context.Context, q Executor, p *model.OntologyPlan) error {
	switch {
	case p.ID == "" || p.WorkspaceID == "" || p.OntologyID == "" || p.CreatedByUserID == "":
		return fmt.Errorf("a plan is a person's, of a workspace's ontology")
	case p.State != "" && p.State != model.PlanProposed:
		return fmt.Errorf("a plan is created proposed, not %s", p.State)
	case p.Hold != nil:
		return fmt.Errorf("a proposed plan holds nothing")
	}
	plan, err := json.Marshal(p.Plan)
	if err != nil {
		return fmt.Errorf("encode plan: %w", err)
	}
	estimate, err := marshalOrNil(p.Estimate)
	if err != nil {
		return fmt.Errorf("encode plan estimate: %w", err)
	}
	var liveID, liveState string
	err = q.QueryRowContext(ctx, `SELECT id, state FROM foundry_ontology_plans WHERE live_key=? FOR UPDATE`, p.OntologyID).Scan(&liveID, &liveState)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return err
	case model.PlanState(liveState) != model.PlanProposed:
		return ErrConflict
	default:
		if _, err := q.ExecContext(ctx, `UPDATE foundry_ontology_plans
SET state='cancelled', live_key=NULL, expires_at=NULL, revision=revision+1 WHERE id=?`, liveID); err != nil {
			return fmt.Errorf("cancel the proposed plan: %w", err)
		}
	}
	expires := time.Now().UTC().Add(model.ProposedPlanTTL)
	_, err = q.ExecContext(ctx, `INSERT INTO foundry_ontology_plans (id, workspace_id, ontology_id, state, live_key, revision, plan, base_version_id,
  proposed_by_generation_id, review_after_first, load_when_done, estimate, created_by_user_id, expires_at)
VALUES (?, ?, ?, 'proposed', ?, 0, CAST(? AS JSON), ?, ?, ?, ?, CAST(? AS JSON), ?, ?)`,
		p.ID, p.WorkspaceID, p.OntologyID, p.OntologyID, string(plan), p.BaseVersionID, p.ProposedByGenerationID, p.ReviewAfterFirst,
		p.LoadWhenDone, estimate, p.CreatedByUserID, expires)
	if isDuplicateKey(err) {
		return ErrConflict
	}
	if err != nil {
		return fmt.Errorf("insert plan: %w", err)
	}
	p.State, p.Revision, p.ExpiresAt = model.PlanProposed, 0, &expires
	return nil
}

// GetOntologyPlan returns one of an ontology's plans; ErrNotFound for none.
func (s *mysqlDB) GetOntologyPlan(ctx context.Context, ontologyID, id string) (*model.OntologyPlan, error) {
	return scanOntologyPlan(s.db.QueryRowContext(ctx, "SELECT "+ontologyPlanColumns+`
FROM foundry_ontology_plans WHERE id=? AND ontology_id=?`, id, ontologyID))
}

// LiveOntologyPlan returns the ontology's plan that is proposed, running or
// holding; ErrNotFound when it has none.
func (s *mysqlDB) LiveOntologyPlan(ctx context.Context, ontologyID string) (*model.OntologyPlan, error) {
	return scanOntologyPlan(s.db.QueryRowContext(ctx, "SELECT "+ontologyPlanColumns+`
FROM foundry_ontology_plans WHERE live_key=?`, ontologyID))
}

// ListLiveOntologyPlans returns, by ontology, the live plan
// (LiveOntologyPlan) of each of ontologyIDs that has one; naming none reads
// nothing.
func (s *mysqlDB) ListLiveOntologyPlans(ctx context.Context, ontologyIDs []string) (map[string]*model.OntologyPlan, error) {
	if len(ontologyIDs) == 0 {
		return map[string]*model.OntologyPlan{}, nil
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+ontologyPlanColumns+`
FROM foundry_ontology_plans WHERE live_key IN (`+idPlaceholders(len(ontologyIDs))+`)`, toAnySlice(ontologyIDs)...)
	if err != nil {
		return nil, err
	}
	return mapRows(rows, func(row rowScanner) (string, *model.OntologyPlan, error) {
		p, err := scanOntologyPlan(row)
		if err != nil {
			return "", nil, err
		}
		return p.OntologyID, p, nil
	})
}

// ListPlanStepEntries returns, by plan, the entry (of the plan's Entries)
// the newest step of each of planIDs drafts (ListPlanSteps' last); a plan
// with no step is left out, and naming none reads nothing.
func (s *mysqlDB) ListPlanStepEntries(ctx context.Context, planIDs []string) (map[string]int, error) {
	if len(planIDs) == 0 {
		return map[string]int{}, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT newest.plan_id, JSON_EXTRACT(g.input, '$.plan.entry')
FROM (SELECT p.id AS plan_id,
        (SELECT n.id FROM foundry_ontology_generations n WHERE n.plan_id = p.id ORDER BY n.created_at DESC, n.id DESC LIMIT 1) AS step_id
      FROM foundry_ontology_plans p WHERE p.id IN (`+idPlaceholders(len(planIDs))+`)) newest
JOIN foundry_ontology_generations g ON g.id = newest.step_id`, toAnySlice(planIDs)...)
	if err != nil {
		return nil, err
	}
	return mapRows(rows, func(row rowScanner) (planID string, entry int, err error) {
		return planID, entry, row.Scan(&planID, &entry)
	})
}

// UpdateOntologyPlan replaces a proposed plan's subgraphs and estimate if
// its revision is still edit.Revision, and returns it as stored.
// ErrConflict means it moved on (another edit, a confirm, a cancel);
// ErrNotFound that the ontology has no such plan.
func (s *mysqlDB) UpdateOntologyPlan(ctx context.Context, edit model.OntologyPlanEdit) (*model.OntologyPlan, error) {
	plan, err := json.Marshal(edit.Plan)
	if err != nil {
		return nil, fmt.Errorf("encode plan: %w", err)
	}
	estimate, err := marshalOrNil(edit.Estimate)
	if err != nil {
		return nil, fmt.Errorf("encode plan estimate: %w", err)
	}
	res, err := s.db.ExecContext(ctx, `UPDATE foundry_ontology_plans SET plan=CAST(? AS JSON), estimate=CAST(? AS JSON), revision=revision+1
WHERE id=? AND ontology_id=? AND state='proposed' AND revision=?`, string(plan), estimate, edit.PlanID, edit.OntologyID, edit.Revision)
	if err != nil {
		return nil, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return nil, err
	} else if n == 0 {
		if _, err := s.GetOntologyPlan(ctx, edit.OntologyID, edit.PlanID); err != nil {
			return nil, err
		}
		return nil, ErrConflict
	}
	return s.GetOntologyPlan(ctx, edit.OntologyID, edit.PlanID)
}

// ListPlanSteps returns a plan's steps (the generations with its plan_id),
// oldest first, without what lists leave out (ontologyGenerationListColumns).
// A plan's proposal is none of them.
func (s *mysqlDB) ListPlanSteps(ctx context.Context, planID string) ([]*model.OntologyGeneration, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+ontologyGenerationListColumns+`
FROM foundry_ontology_generations WHERE plan_id=? ORDER BY created_at, id`, planID)
	if err != nil {
		return nil, err
	}
	return scanAll(rows, scanOntologyGeneration)
}

// ListPlanStepResults returns what each of a plan's steps that stored a
// version made (model.PlanStepResult), oldest first. A version's
// definition never changes once stored, so the two fields read of it are
// read once a process (stepResults) and the plan's polls touch no
// definition after the first: a definition is a LOB of up to 3 MiB that
// MySQL fetches whole for any JSON_EXTRACT of it.
func (s *mysqlDB) ListPlanStepResults(ctx context.Context, planID string) ([]model.PlanStepResult, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT g.id, v.id
FROM foundry_ontology_generations g JOIN foundry_ontology_versions v ON v.id = g.result_version_id
WHERE g.plan_id=? ORDER BY g.created_at, g.id`, planID)
	if err != nil {
		return nil, err
	}
	results, err := scanAll(rows, func(row rowScanner) (r model.PlanStepResult, err error) {
		return r, row.Scan(&r.GenerationID, &r.VersionID)
	})
	if err != nil {
		return nil, err
	}
	made, unread := map[string]stepResult{}, []string{}
	for _, r := range results {
		if m, ok := stepResults.get(r.VersionID); ok {
			made[r.VersionID] = m
		} else {
			unread = append(unread, r.VersionID)
		}
	}
	if len(unread) > 0 {
		args := make([]any, len(unread))
		for i, v := range unread {
			args[i] = v
		}
		rows, err := s.db.QueryContext(ctx, `SELECT id,
  COALESCE(JSON_UNQUOTE(JSON_EXTRACT(definition, '$.status')) = 'done', FALSE), JSON_EXTRACT(definition, '$.scoped.wanted')
FROM foundry_ontology_versions WHERE id IN (`+strings.TrimSuffix(strings.Repeat("?, ", len(unread)), ", ")+`)`, args...)
		if err != nil {
			return nil, err
		}
		if _, err := scanAll(rows, func(row rowScanner) (struct{}, error) {
			var id string
			var m stepResult
			var wanted sql.NullString
			if err := row.Scan(&id, &m.finished, &wanted); err != nil {
				return struct{}{}, err
			}
			if wanted.Valid && wanted.String != "null" {
				m.wanted = json.RawMessage(wanted.String)
			}
			made[id] = m
			stepResults.put(id, m)
			return struct{}{}, nil
		}); err != nil {
			return nil, err
		}
	}
	for i := range results {
		m := made[results[i].VersionID]
		results[i].Finished, results[i].Wanted = m.finished, m.wanted
	}
	return results, nil
}

// stepResult is what a plan step's version made, as ListPlanStepResults
// reads it of the version's definition.
type stepResult struct {
	finished bool
	wanted   json.RawMessage
}

// stepResults keeps what each plan step's version made, by version id: a
// version's definition is never written again, so nothing it holds goes
// stale. Bounded by maxStepResults, past which it starts again empty (a
// plan holds a few dozen steps; tens of thousands of entries are a few MB).
var stepResults = &stepResultCache{made: map[string]stepResult{}}

const maxStepResults = 50_000

type stepResultCache struct {
	mu   sync.Mutex
	made map[string]stepResult
}

func (c *stepResultCache) get(versionID string) (stepResult, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	made, ok := c.made[versionID]
	return made, ok
}

func (c *stepResultCache) put(versionID string, made stepResult) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.made) >= maxStepResults {
		c.made = map[string]stepResult{}
	}
	c.made[versionID] = made
}

// ListOntologyRateSamples returns at most limit of the workspace's newest
// succeeded drafts that a plan's rates measure, newest first: drafts from
// the brief by the model, so neither a revision, a plan step, a proposal, a
// sample (which calls no model) nor a continue of another's turn. Units are
// the input's tables, files and sets.
func (s *mysqlDB) ListOntologyRateSamples(ctx context.Context, workspaceID string, limit int) ([]model.OntologyRateSample, error) {
	return s.listRateSamples(ctx, `COALESCE(JSON_LENGTH(input, '$.tables'), 0) + COALESCE(JSON_LENGTH(input, '$.documents'), 0) + COALESCE(JSON_LENGTH(input, '$.document_set_ids'), 0)`,
		`JSON_EXTRACT(input, '$.revise') IS NULL AND JSON_EXTRACT(input, '$.plan') IS NULL
  AND JSON_EXTRACT(input, '$.propose') IS NULL AND COALESCE(JSON_UNQUOTE(JSON_EXTRACT(input, '$.sample')), '') = ''`, workspaceID, limit)
}

// ListOntologyStepRateSamples returns at most limit of the workspace's
// newest succeeded plan steps that draft or redraft a subgraph, newest
// first, as ListOntologyRateSamples does drafts: neither an exports
// revision nor a continue of a step stopped at its caps. Units are the
// step's own sources (its scope's), which a plan's estimate counts too.
func (s *mysqlDB) ListOntologyStepRateSamples(ctx context.Context, workspaceID string, limit int) ([]model.OntologyRateSample, error) {
	return s.listRateSamples(ctx, `COALESCE(JSON_LENGTH(input, '$.scope.sources'), 0)`,
		`JSON_UNQUOTE(JSON_EXTRACT(input, '$.plan.mode')) IN ('draft', 'redraft')`, workspaceID, limit)
}

// listRateSamples lists at most limit of the workspace's newest succeeded
// generations that match where and continue no other's turn: what each
// spent, its progress's USD, its time (the progress's elapsed seconds,
// else the wall clock) and its units.
func (s *mysqlDB) listRateSamples(ctx context.Context, units, where, workspaceID string, limit int) ([]model.OntologyRateSample, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT spent_usd_micros, JSON_EXTRACT(progress, '$.usd'), JSON_EXTRACT(progress, '$.elapsed_secs'),
  COALESCE(TIMESTAMPDIFF(SECOND, started_at, finished_at), 0), `+units+`
FROM foundry_ontology_generations
WHERE workspace_id=? AND status='succeeded' AND `+where+`
  AND COALESCE(JSON_UNQUOTE(JSON_EXTRACT(input, '$.continue_from')), '') = ''
ORDER BY created_at DESC, id DESC LIMIT ?`, workspaceID, limit)
	if err != nil {
		return nil, err
	}
	return scanAll(rows, func(row rowScanner) (r model.OntologyRateSample, err error) {
		var usd, elapsed sql.NullString
		var wall int64
		if err = row.Scan(&r.SpentUSDMicros, &usd, &elapsed, &wall, &r.Units); err != nil {
			return r, err
		}
		// Progress is the worker's JSON: a number, or absent.
		if usd.Valid {
			_ = json.Unmarshal([]byte(usd.String), &r.ProgressUSD)
		}
		r.Secs = wall
		if elapsed.Valid {
			var secs int64
			if json.Unmarshal([]byte(elapsed.String), &secs) == nil && secs > 0 {
				r.Secs = secs
			}
		}
		return r, nil
	})
}

// ListRunningPlans returns at most limit running plans none of whose steps
// is live (queued, running or waiting for answers), the one written longest
// ago first: what the run sweep moves along. A plan waiting for its step is
// left out, so plans that wait never crowd out those that can move.
func (s *mysqlDB) ListRunningPlans(ctx context.Context, limit int) ([]*model.OntologyPlan, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+ontologyPlanColumns+`
FROM foundry_ontology_plans p WHERE state='running' AND NOT EXISTS (SELECT 1 FROM foundry_ontology_generations g
  WHERE g.plan_id = p.id AND g.status IN ('queued', 'running', 'needs_input'))
ORDER BY updated_at, id LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	return scanAll(rows, scanOntologyPlan)
}

// ListAllowanceHeldPlans returns at most limit plans that hold for their
// workspace's AI (model.HoldAllowance), by id from after afterID.
func (s *mysqlDB) ListAllowanceHeldPlans(ctx context.Context, afterID string, limit int) ([]*model.OntologyPlan, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+ontologyPlanColumns+`
FROM foundry_ontology_plans WHERE state='holding' AND hold_reason=? AND id>? ORDER BY id LIMIT ?`, string(model.HoldAllowance), afterID, limit)
	if err != nil {
		return nil, err
	}
	return scanAll(rows, scanOntologyPlan)
}

// expirePlansBatch is how many plans one ExpireOntologyPlans ends at most.
const expirePlansBatch = 500

// ExpireOntologyPlans ends the plans left proposed or holding past their
// expiry as expired, freeing their ontologies for others, at most
// expirePlansBatch a call, and returns how many it ended. A holding plan has
// no live step, so nothing else ends with it.
//
// It finds them without a lock, then ends them by id: an UPDATE that looked
// for them itself would lock every plan left waiting, due or not, so the run
// sweep would wait behind each person's change to one, and they behind it.
func (s *mysqlDB) ExpireOntologyPlans(ctx context.Context, now time.Time) (int, error) {
	const due = ` state IN ('proposed', 'holding') AND expires_at < ?`
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM foundry_ontology_plans WHERE`+due+` LIMIT ?`, now.UTC(), expirePlansBatch)
	if err != nil {
		return 0, err
	}
	ids, err := scanAll(rows, func(row rowScanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE foundry_ontology_plans
SET state='expired', live_key=NULL, hold_reason=NULL, hold_entry=NULL, hold_detail=NULL, expires_at=NULL, revision=revision+1
WHERE id IN (`+idPlaceholders(len(ids))+`) AND`+due, append(toAnySlice(ids), now.UTC())...)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// AdvanceOntologyPlan moves a plan along in one transaction, taking the
// workspace's lock, the ontology's, then the plan's row: the plan must be in
// one of args.From at args.Revision (else ErrConflict, which a caller that
// read it reads again). With args.Gen it queues that step of the plan: a
// counted one (Input.Plan.Counted, a run's first) under the workspace's
// hourly cap (ErrLimitExceeded), any into the ontology's one live slot
// (ErrConflict when a generation is live). It then writes args.Update and
// moves the revision on, and returns the plan as stored. ErrNotFound means
// no such plan, or its ontology is gone. Nothing is written on an error.
//
// With args.Load (a run done with load_when_done) it then makes the load's
// version the ontology's current one and queues the load (loadPlanHead).
//
// The caller builds Gen and Load before, holding no lock: a confirm, a
// continue or the run sweep.
func (s *mysqlDB) AdvanceOntologyPlan(ctx context.Context, args model.AdvanceArgs) (*model.OntologyPlan, error) {
	if err := args.Update.Check(); err != nil {
		return nil, err
	}
	if len(args.From) == 0 {
		return nil, fmt.Errorf("a plan advances from a state")
	}
	if load := args.Load; load != nil {
		switch {
		case args.Update.State != model.PlanDone || args.Gen != nil:
			return nil, fmt.Errorf("a plan's load comes only with its end as done")
		case load.Kind != model.FoundryGraphJobLoad || load.Phase != model.FoundryGraphJobProvisioning || load.LoadID != load.ID ||
			load.ClientToken == nil || *load.ClientToken != model.PlanDoneLoadTokenPrefix+args.PlanID || load.VersionID == "":
			return nil, fmt.Errorf("a plan's load is a load job of a version at provisioning that creates its load with its own id, under the plan's token")
		}
	}
	if gen := args.Gen; gen != nil {
		step := gen.Input.Plan
		switch {
		case step == nil || step.PlanID != args.PlanID:
			return nil, fmt.Errorf("a plan's step names its plan")
		case !step.Mode.Valid():
			return nil, fmt.Errorf("unknown plan step mode %q", step.Mode)
		case step.Counted && args.PerHour == 0:
			return nil, fmt.Errorf("ontology generations per hour must be set")
		case (step.Mode == model.PlanStepExports) != (gen.Input.Revise != nil):
			return nil, fmt.Errorf("a plan's exports step, and only it, is a revision")
		}
	}
	// A plan's workspace and ontology never change, so they are read before
	// the locks they name, and outside the transaction: its first plain read
	// fixes the snapshot every later one sees, so it must come once the locks
	// are held, or what committed while they were waited for (a newer finished
	// version, a generation of the hour) would go unseen.
	var workspaceID, ontologyID string
	if err := s.db.QueryRowContext(ctx, `SELECT workspace_id, ontology_id FROM foundry_ontology_plans WHERE id=?`, args.PlanID).
		Scan(&workspaceID, &ontologyID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	var out *model.OntologyPlan
	err := s.withTx(ctx, func(tx *mysqlDB) error {
		if err := tx.workspaces.Lock(ctx, tx.db, workspaceID); err != nil {
			return err
		}
		if _, err := tx.lockLiveFoundryOntology(ctx, workspaceID, ontologyID); err != nil {
			return err
		}
		p, err := scanOntologyPlan(tx.db.QueryRowContext(ctx, "SELECT "+ontologyPlanColumns+`
FROM foundry_ontology_plans WHERE id=? FOR UPDATE`, args.PlanID))
		if err != nil {
			return err
		}
		if !slices.Contains(args.From, p.State) || p.Revision != args.Revision {
			return ErrConflict
		}
		if args.Update.Confirm {
			// Under the ontology's lock, which every writer of its versions
			// takes: a finished version written since the confirm read the
			// base is never drafted over and dropped.
			newest, err := tx.NewestFinishedOntologyVersion(ctx, ontologyID)
			if err != nil {
				return err
			}
			if !p.BasedOn(newest) {
				return ErrPlanBaseMoved
			}
		}
		if gen := args.Gen; gen != nil {
			if gen.WorkspaceID != workspaceID || gen.OntologyID != ontologyID {
				return fmt.Errorf("a plan's step is of its ontology")
			}
			if gen.Input.Plan.Counted {
				if err := tx.checkGenerationHour(ctx, workspaceID, args.PerHour); err != nil {
					return err
				}
			}
			if err := tx.insertOntologyGeneration(ctx, gen); err != nil {
				return err
			}
		}
		if err := tx.writePlanUpdate(ctx, p, args.Update); err != nil {
			return err
		}
		if load := args.Load; load != nil {
			if load.WorkspaceID != workspaceID || load.OntologyID != ontologyID {
				return fmt.Errorf("a plan's load is of its ontology")
			}
			if err := tx.loadPlanHead(ctx, load); err != nil {
				return err
			}
		}
		out, err = scanOntologyPlan(tx.db.QueryRowContext(ctx, "SELECT "+ontologyPlanColumns+`
FROM foundry_ontology_plans WHERE id=?`, args.PlanID))
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// writePlanUpdate writes u over p, which the caller holds locked, moving its
// revision on. live_key follows the state, and so does the expiry: entering
// holding (again) sets it HoldingPlanTTL from now, AllowanceHoldTTL for a
// plan that waits for the workspace's AI; staying proposed keeps it, and any
// other state clears it.
func (s *mysqlDB) writePlanUpdate(ctx context.Context, p *model.OntologyPlan, u model.PlanUpdate) error {
	var liveKey any
	if u.State.Live() {
		liveKey = p.OntologyID
	}
	expires := any(p.ExpiresAt)
	switch u.State {
	case model.PlanHolding:
		ttl := model.HoldingPlanTTL
		if u.Hold != nil && u.Hold.Reason == model.HoldAllowance {
			ttl = model.AllowanceHoldTTL
		}
		expires = time.Now().UTC().Add(ttl)
	case model.PlanProposed:
	default:
		expires = nil
	}
	var reason, entry, detail any
	if h := u.Hold; h != nil {
		reason, entry, detail = string(h.Reason), h.Entry, h.Detail
	}
	sets := []string{"state=?", "live_key=?", "expires_at=?", "hold_reason=?", "hold_entry=?", "hold_detail=?", "revision=revision+1"}
	args := []any{string(u.State), liveKey, expires, reason, entry, detail}
	if u.Plan != nil {
		plan, err := json.Marshal(*u.Plan)
		if err != nil {
			return fmt.Errorf("encode plan: %w", err)
		}
		sets, args = append(sets, "plan=CAST(? AS JSON)"), append(args, string(plan))
	}
	if len(u.Acknowledge) > 0 {
		acknowledged := slices.Clone(p.Acknowledged)
		for _, id := range u.Acknowledge {
			if !slices.Contains(acknowledged, id) {
				acknowledged = append(acknowledged, id)
			}
		}
		raw, err := json.Marshal(acknowledged)
		if err != nil {
			return err
		}
		sets, args = append(sets, "acknowledged=CAST(? AS JSON)"), append(args, string(raw))
	}
	for _, f := range []struct {
		column string
		value  any
		set    bool
	}{
		{"pause_requested", deref(u.PauseRequested), u.PauseRequested != nil},
		{"review_after_first", deref(u.ReviewAfterFirst), u.ReviewAfterFirst != nil},
		{"max_usd_micros", deref(u.MaxUSDMicros), u.MaxUSDMicros != nil},
		{"load_when_done", deref(u.LoadWhenDone), u.LoadWhenDone != nil},
		{"driver_user_id", deref(u.DriverUserID), u.DriverUserID != nil},
	} {
		if f.set {
			sets, args = append(sets, f.column+"=?"), append(args, f.value)
		}
	}
	if u.Confirm {
		sets = append(sets, "confirmed_at=NOW(6)")
	}
	_, err := s.db.ExecContext(ctx, `UPDATE foundry_ontology_plans SET `+strings.Join(sets, ", ")+` WHERE id=?`, append(args, p.ID)...)
	if isDuplicateKey(err) {
		return ErrConflict
	}
	return err
}

// loadPlanHead makes load's version, the head of a plan just done, its
// ontology's current version, dropping the review decisions it doesn't take
// (pruneFoundryReviewDecisions), and queues load (createFoundryLoad), in the
// caller's transaction, which holds the ontology's lock. The person who
// confirmed the plan chose this, so the head is made current over any
// version current now. A live load or extract leaves the head current with
// no load queued, for a person to load; so does the plan's token already
// taken, which createFoundryLoad would refuse after writing the load.
func (s *mysqlDB) loadPlanHead(ctx context.Context, load *model.FoundryGraphJob) error {
	res, err := s.db.ExecContext(ctx, `UPDATE foundry_ontologies o JOIN foundry_ontology_versions v ON v.id=? AND v.ontology_id=o.id
SET o.current_version_id=v.id WHERE o.id=? AND o.deleted_at IS NULL`, load.VersionID, load.OntologyID)
	if err != nil {
		return fmt.Errorf("make the plan's head current: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		if err == nil {
			err = fmt.Errorf("the plan's head %s is no version of its ontology", load.VersionID)
		}
		return err
	}
	if err := s.pruneFoundryReviewDecisions(ctx, load.OntologyID, load.VersionID); err != nil {
		return fmt.Errorf("prune review decisions: %w", err)
	}
	var taken bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM foundry_load_jobs WHERE ontology_id=? AND client_token=?)`,
		load.OntologyID, *load.ClientToken).Scan(&taken); err != nil || taken {
		return err
	}
	if err := s.createFoundryLoad(ctx, load); err != nil && !errors.Is(err, ErrConflict) {
		return fmt.Errorf("queue the plan's load: %w", err)
	}
	return nil
}

// ontologyPlanRunning reports whether the ontology, which the caller holds
// locked, has a plan running or holding.
func (s *mysqlDB) ontologyPlanRunning(ctx context.Context, ontologyID string) (bool, error) {
	var running bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM foundry_ontology_plans WHERE live_key=? AND state IN ('running', 'holding'))`,
		ontologyID).Scan(&running)
	return running, err
}

// planHead is a plan's head, the version its next step drafts over: the
// newest succeeded step of the plan other than exceptID whose version
// finished (definition status done: a stopped-early draft never is), else
// the plan's base, nil for none. The caller holds the plan's row.
func planHead(ctx context.Context, q Executor, planID, exceptID string) (*string, error) {
	var head string
	err := q.QueryRowContext(ctx, `SELECT g.result_version_id FROM foundry_ontology_generations g
JOIN foundry_ontology_versions v ON v.id = g.result_version_id
WHERE g.plan_id=? AND g.id<>? AND g.status='succeeded' AND JSON_UNQUOTE(JSON_EXTRACT(v.definition, '$.status'))='done'
ORDER BY g.created_at DESC, g.id DESC LIMIT 1`, planID, exceptID).Scan(&head)
	if err == nil {
		return &head, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	var base sql.NullString
	if err := q.QueryRowContext(ctx, `SELECT base_version_id FROM foundry_ontology_plans WHERE id=?`, planID).Scan(&base); err != nil {
		return nil, err
	}
	if !base.Valid {
		return nil, nil
	}
	return &base.String, nil
}

func scanOntologyPlan(scanner rowScanner) (*model.OntologyPlan, error) {
	var p model.OntologyPlan
	var state, plan string
	var base, proposedBy, holdReason, holdDetail, driver sql.NullString
	var acknowledged, estimate sql.NullString
	var maxUSD, holdEntry sql.NullInt64
	var confirmedAt, expiresAt sql.NullTime
	if err := scanner.Scan(&p.ID, &p.WorkspaceID, &p.OntologyID, &state, &p.Revision, &plan, &base, &proposedBy, &p.ReviewAfterFirst,
		&acknowledged, &p.PauseRequested, &maxUSD, &p.LoadWhenDone, &holdReason, &holdEntry, &holdDetail, &estimate, &driver,
		&p.CreatedByUserID, &confirmedAt, &expiresAt, &p.CreatedAt, &p.UpdatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	p.State = model.PlanState(state)
	if !p.State.Valid() {
		return nil, fmt.Errorf("plan %s has state %q", p.ID, state)
	}
	if holdReason.Valid != (p.State == model.PlanHolding) {
		return nil, fmt.Errorf("plan %s is %s with hold %q", p.ID, state, holdReason.String)
	}
	if holdReason.Valid {
		p.Hold = &model.PlanHold{Reason: model.HoldReason(holdReason.String), Entry: int(holdEntry.Int64), Detail: holdDetail.String}
		if err := p.Hold.Check(); err != nil {
			return nil, fmt.Errorf("plan %s: %w", p.ID, err)
		}
	}
	if err := json.Unmarshal([]byte(plan), &p.Plan); err != nil {
		return nil, fmt.Errorf("decode plan %s: %w", p.ID, err)
	}
	if acknowledged.Valid {
		if err := json.Unmarshal([]byte(acknowledged.String), &p.Acknowledged); err != nil {
			return nil, fmt.Errorf("decode plan %s acknowledged: %w", p.ID, err)
		}
	}
	if estimate.Valid {
		p.Estimate = &model.PlanEstimate{}
		if err := json.Unmarshal([]byte(estimate.String), p.Estimate); err != nil {
			return nil, fmt.Errorf("decode plan %s estimate: %w", p.ID, err)
		}
	}
	for _, f := range []struct {
		src sql.NullString
		dst **string
	}{{base, &p.BaseVersionID}, {proposedBy, &p.ProposedByGenerationID}, {driver, &p.DriverUserID}} {
		if f.src.Valid {
			*f.dst = &f.src.String
		}
	}
	if maxUSD.Valid {
		p.MaxUSDMicros = &maxUSD.Int64
	}
	if confirmedAt.Valid {
		p.ConfirmedAt = &confirmedAt.Time
	}
	if expiresAt.Valid {
		p.ExpiresAt = &expiresAt.Time
	}
	return &p, nil
}

// deref is *p as a query argument; nil for a nil p.
func deref[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}
