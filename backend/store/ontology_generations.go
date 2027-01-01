package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/helixdb/helix-foundry/backend/agent/agentquestion"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

// ontologyGenerationColumns leave out the agent's session state, which only
// ClaimOntologyGeneration reads (generationStateColumn), and say only
// whether a succeeded generation holds one (Continuable). They have a
// planning generation's proposal and the plan a draft proposal made.
const ontologyGenerationColumns = `id, workspace_id, ontology_id, status, goal, title, input, lease_owner, lease_until, attempts, next_attempt_at,
       error, result_version_id, model, input_tokens, output_tokens, requested_by_user_id, created_at, started_at, finished_at, revise_result,
       rounds, draft_rev, questions, asked_at, answers, progress, ` + generationContinuable + `, plan_id, spent_usd_micros, proposal, ` +
	generationProposedPlan + `, NULL`

// generationProposedPlan is the plan a draft proposal made, by the plans'
// proposal index.
const generationProposedPlan = `(SELECT p.id FROM foundry_ontology_plans p WHERE p.proposed_by_generation_id = foundry_ontology_generations.id
        ORDER BY p.created_at DESC, p.id DESC LIMIT 1)`

// generationCounted is a generation the hourly cap counts: a draft or a
// proposal, and of a plan's steps only the run's first (Input.Plan.Counted).
// A revision runs the engine, not the model, so it is never counted.
const generationCounted = `JSON_EXTRACT(input, '$.revise') IS NULL
  AND (JSON_EXTRACT(input, '$.plan') IS NULL OR JSON_EXTRACT(input, '$.plan.counted') = true)`

// generationContinuable is a succeeded generation that kept its stopped-early
// draft's state for a continue.
const generationContinuable = `(status='succeeded' AND turn_state IS NOT NULL)`

// ErrNotContinuable is a generation that holds no stopped-early draft to
// continue: it didn't stop early, or its state was taken or dropped.
var ErrNotContinuable = errors.New("store: the generation holds no draft to continue")

// dropResume is the progress a generation keeps once it holds no turn state:
// $.resume describes only a state held.
const dropResume = `JSON_REMOVE(COALESCE(CAST(? AS JSON), progress), '$.resume')`

// keepResume is the progress ? (twice) with the $.resume the row holds, if
// any: only an outcome that holds a state says where to resume it.
const keepResume = `IF(JSON_CONTAINS_PATH(progress, 'one', '$.resume'), JSON_SET(CAST(? AS JSON), '$.resume', JSON_EXTRACT(progress, '$.resume')), CAST(? AS JSON))`

// generationStateColumn replaces ontologyGenerationColumns' last NULL for the
// claim: the session state the answering attempt carries on from.
const generationStateColumn = `, turn_state`

// EnqueueOntologyGeneration queues a generation in one transaction that
// holds its workspace's lock, then its ontology's (in that order, as every
// writer takes them).
//
// The workspace lock enforces the hourly cap, so concurrent requests can't
// pass it together. Every generation started in the last hour counts,
// whatever became of it, but for a plan's steps after its first
// (generationCounted). A revision (Input.Revise) runs the engine, not the
// model, so it neither counts nor is capped, and skips that lock.
//
// A plan step (Input.Plan) is queued by AdvanceOntologyPlan, never here.
// ErrPlanLive means a plan of the ontology is running or holding, which
// nothing but its own steps may write a version beside.
//
// The ontology lock orders it against a delete: DeleteFoundryOntology either
// ends it (it fails the live generation) or went first and refuses it. A
// generation of a deleted ontology could never store its draft, and workers
// would claim it forever.
//
// ErrLimitExceeded means the workspace has started perHour generations;
// ErrConflict that the ontology already has a live one
// (GetActiveOntologyGeneration returns it); ErrNotFound that the workspace or
// the ontology is gone (or the ontology is another workspace's).
//
// A draft that continues another generation's (Input.ContinueFrom) takes
// that one's turn state under the ontology's lock (ErrNotContinuable when it
// holds none). Every draft queued drops the states the ontology's other
// stopped-early drafts kept.
func (s *mysqlDB) EnqueueOntologyGeneration(ctx context.Context, gen *model.OntologyGeneration, perHour model.Cap) error {
	if perHour == 0 {
		return fmt.Errorf("ontology generations per hour must be set")
	}
	if gen.Input.Plan != nil {
		return fmt.Errorf("a plan step is queued by AdvanceOntologyPlan")
	}
	return s.withTx(ctx, func(tx *mysqlDB) error {
		if gen.Input.Revise == nil {
			if err := tx.workspaces.Lock(ctx, tx.db, gen.WorkspaceID); err != nil {
				return err
			}
			if err := tx.checkGenerationHour(ctx, gen.WorkspaceID, perHour); err != nil {
				return err
			}
		}
		if _, err := tx.lockLiveFoundryOntology(ctx, gen.WorkspaceID, gen.OntologyID); err != nil {
			return err
		}
		if running, err := tx.ontologyPlanRunning(ctx, gen.OntologyID); err != nil || running {
			if err == nil {
				err = ErrPlanLive
			}
			return err
		}
		return tx.insertOntologyGeneration(ctx, gen)
	})
}

// checkGenerationHour is ErrLimitExceeded when the workspace started
// perHour counted generations (generationCounted) in the past hour. The
// caller holds the workspace's lock.
func (s *mysqlDB) checkGenerationHour(ctx context.Context, workspaceID string, perHour model.Cap) error {
	var lastHour int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM foundry_ontology_generations
WHERE workspace_id=? AND created_at >= NOW(6) - INTERVAL 1 HOUR AND `+generationCounted, workspaceID).Scan(&lastHour); err != nil {
		return err
	}
	if !perHour.Allows(lastHour + 1) {
		return ErrLimitExceeded
	}
	return nil
}

// insertOntologyGeneration queues gen as its ontology's live generation, a
// plan step with its plan_id, under the ontology's lock, which the caller
// holds: ErrConflict when one is live. A draft that continues another's
// takes that one's turn state, and any draft drops the states the
// ontology's other stopped-early drafts kept.
func (s *mysqlDB) insertOntologyGeneration(ctx context.Context, gen *model.OntologyGeneration) error {
	input, err := json.Marshal(gen.Input)
	if err != nil {
		return fmt.Errorf("encode ontology generation input: %w", err)
	}
	var state, progress []byte
	if from := gen.Input.ContinueFrom; from != "" {
		if gen.Input.Revise != nil {
			return fmt.Errorf("a revision continues no draft")
		}
		if state, progress, err = s.takeStoppedDraft(ctx, gen.OntologyID, from); err != nil {
			return err
		}
	}
	var planID any
	if step := gen.Input.Plan; step != nil {
		planID = step.PlanID
	}
	_, err = s.db.ExecContext(ctx, `
INSERT INTO foundry_ontology_generations (id, workspace_id, ontology_id, status, active_key, goal, title, input, requested_by_user_id, turn_state, progress,
  plan_id)
VALUES (?, ?, ?, 'queued', 1, ?, ?, CAST(? AS JSON), ?, ?, CAST(? AS JSON), ?)`, gen.ID, gen.WorkspaceID, gen.OntologyID, gen.Goal, gen.Title, string(input),
		gen.RequestedByUserID, state, nullJSON(progress), planID)
	if isDuplicateKey(err) {
		return ErrConflict
	}
	if err != nil || gen.Input.Revise != nil {
		return err
	}
	// A new draft drops the states the ontology's stopped-early drafts kept,
	// so an ontology holds at most the one it continues.
	_, err = s.db.ExecContext(ctx, `UPDATE foundry_ontology_generations SET turn_state=NULL, progress=JSON_REMOVE(progress, '$.resume')
WHERE ontology_id=? AND active_key IS NULL AND turn_state IS NOT NULL`, gen.OntologyID)
	return err
}

// takeStoppedDraft is the turn state of from, a succeeded generation of the
// ontology that kept its stopped-early draft's, and the progress a
// generation continuing it starts with: the draft revision and tables read
// carried over, its caps its own (no steps or spend carried). The caller
// holds the ontology's lock and drops from's state after.
// ErrNotContinuable means from holds none.
func (s *mysqlDB) takeStoppedDraft(ctx context.Context, ontologyID, from string) ([]byte, []byte, error) {
	var state []byte
	var raw sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT turn_state, progress FROM foundry_ontology_generations
WHERE id=? AND ontology_id=? AND `+generationContinuable+` FOR UPDATE`, from, ontologyID).Scan(&state, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, ErrNotContinuable
	}
	if err != nil {
		return nil, nil, err
	}
	var kept model.OntologyGenerationProgress
	if !raw.Valid || json.Unmarshal([]byte(raw.String), &kept) != nil || kept.Resume == nil {
		// The check keeps a state only beside its resume.
		return nil, nil, fmt.Errorf("generation %s holds a state without where to resume it", from)
	}
	progress, err := json.Marshal(model.OntologyGenerationProgress{
		Phase: model.GenerationPreparing, Tables: kept.Tables, TablesRead: len(kept.Resume.Read), UpdatedAt: time.Now().UTC(),
		Resume: &model.OntologyGenerationResume{DraftRev: kept.Resume.DraftRev, Read: kept.Resume.Read},
	})
	return state, progress, err
}

// SetOntologyGenerationTitle titles a queued generation. GenerateOntology
// titles one only after EnqueueOntologyGeneration admits it, so a refused
// request never pays for a title. ErrNotFound means no such generation.
func (s *mysqlDB) SetOntologyGenerationTitle(ctx context.Context, id, title string) error {
	return execOrNotFound(ctx, s.db, `UPDATE foundry_ontology_generations SET title=? WHERE id=?`, title, id)
}

func (s *mysqlDB) GetActiveOntologyGeneration(ctx context.Context, ontologyID string) (*model.OntologyGeneration, error) {
	return scanOntologyGeneration(s.db.QueryRowContext(ctx, "SELECT "+ontologyGenerationColumns+`
FROM foundry_ontology_generations WHERE ontology_id=? AND active_key=1`, ontologyID))
}

func (s *mysqlDB) GetOntologyGeneration(ctx context.Context, ontologyID, id string) (*model.OntologyGeneration, error) {
	return scanOntologyGeneration(s.db.QueryRowContext(ctx, "SELECT "+ontologyGenerationColumns+`
FROM foundry_ontology_generations WHERE id=? AND ontology_id=?`, id, ontologyID))
}

// ontologyGenerationInLane is whether the generation row names (the table, or
// an alias of it) is one lane's claims take.
func ontologyGenerationInLane(row string, lane model.OntologyGenerationLane) string {
	switch lane {
	case model.OntologyDraftLane:
		return `JSON_EXTRACT(` + row + `.input, '$.revise') IS NULL`
	case model.OntologyRevisionLane:
		return `JSON_EXTRACT(` + row + `.input, '$.revise') IS NOT NULL`
	default:
		return `TRUE`
	}
}

// CountOntologyGenerationsAhead is how many of its workspace's other
// generations the claim takes before gen while gen is queued: those running
// under a live lease, and those queued whose turn comes earlier in the
// workspace's own order (next_attempt_at, then id), in lane (both kinds for
// model.OntologyAnyLane), the lane whose claim takes gen. Other workspaces'
// are not counted: they take turns with this one. One waiting for answers is
// never due, so never ahead.
//
// gen was read by an earlier statement, so it may have been claimed since:
// it is never counted ahead of itself.
func (s *mysqlDB) CountOntologyGenerationsAhead(ctx context.Context, gen *model.OntologyGeneration, lane model.OntologyGenerationLane) (int, error) {
	due := gen.NextAttemptAt.UTC()
	var ahead int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM foundry_ontology_generations
WHERE workspace_id=? AND id <> ? AND (status='running' AND lease_until >= NOW(6)
   OR status='queued' AND (next_attempt_at < ? OR next_attempt_at = ? AND id < ?))
  AND `+ontologyGenerationInLane("foundry_ontology_generations", lane), gen.WorkspaceID, gen.ID, due, due, gen.ID).Scan(&ahead)
	if err != nil {
		return 0, fmt.Errorf("count ontology generations ahead: %w", err)
	}
	return ahead, nil
}

// ontologyGenerationListColumns are ontologyGenerationColumns without what
// can run to megabytes: a revision's edits (up to 1 MiB of TOML) or its
// partition's plan (up to 256 KiB), and its result (up to 3 MiB of cards),
// a proposal's result and the plan it made, and without the tables a held
// turn read (progress' $.resume). A partition
// keeps its key, so a listed revision still says it is a split. Lists poll,
// a hundred generations at a time, so they stay small; GetOntologyGeneration
// has both.
const ontologyGenerationListColumns = `id, workspace_id, ontology_id, status, goal, title,
       JSON_REMOVE(input, '$.revise.edits', '$.revise.partition.subgraphs', '$.revise.partition.homes'), lease_owner,
       lease_until, attempts, next_attempt_at, error, result_version_id, model, input_tokens, output_tokens, requested_by_user_id,
       created_at, started_at, finished_at, NULL, rounds, draft_rev, questions, asked_at, answers, JSON_REMOVE(progress, '$.resume'), ` +
	generationContinuable + `, plan_id, spent_usd_micros, NULL, NULL, NULL`

// ListOntologyGenerations returns an ontology's generations, newest first,
// without a revision's edits or result (ontologyGenerationListColumns).
func (s *mysqlDB) ListOntologyGenerations(ctx context.Context, ontologyID string, limit int) ([]*model.OntologyGeneration, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+ontologyGenerationListColumns+`
FROM foundry_ontology_generations WHERE ontology_id=? ORDER BY created_at DESC, id DESC LIMIT ?`, ontologyID, limit)
	if err != nil {
		return nil, err
	}
	return scanAll(rows, scanOntologyGeneration)
}

// ontologyGenerationTurns claims lane's generations: the workspace running
// fewest of the lane goes first, then the one whose generation has been due
// longest. None of a workspace that may start no work (Workspaces.Stopped) is
// due.
func ontologyGenerationTurns(workspaces Workspaces, lane model.OntologyGenerationLane) claimTurns[model.OntologyGeneration] {
	running := `(SELECT COUNT(*) FROM foundry_ontology_generations r
    WHERE r.workspace_id=foundry_ontology_generations.workspace_id AND r.status='running' AND r.lease_until >= NOW(6)
      AND ` + ontologyGenerationInLane("r", lane) + `)`
	return claimTurns[model.OntologyGeneration]{
		what: "ontology generation", table: "foundry_ontology_generations", scan: scanOntologyGeneration,
		columns: strings.TrimSuffix(ontologyGenerationColumns, ", NULL") + generationStateColumn,
		due: `(status='queued' AND next_attempt_at <= NOW(6) OR status='running' AND lease_until < NOW(6))
  AND ` + ontologyGenerationInLane("foundry_ontology_generations", lane) + ` AND ` + running + ` < ?
  AND NOT ` + workspaces.Stopped("foundry_ontology_generations.workspace_id"),
		first: running + `, next_attempt_at, id`, order: `next_attempt_at, id`,
	}
}

// ClaimOntologyGeneration leases a due generation of lane (of either kind for
// model.OntologyAnyLane) to workerID: a queued one whose retry time has come,
// or a running one whose lease ran out. Workspaces take turns (claimTurns,
// ontologyGenerationTurns), none running more than maxRunning of the lane at
// once. Nil means none is due. One that was answered, or continues a turn,
// comes with its TurnState. One waiting for answers is never due.
//
// A running one it takes back recorded no outcome of the attempt before (its
// worker was killed, or the store refused what it ended with), so the claim
// says so as the row's error (model.OntologyGenerationLapsed): an attempt
// always leaves a word. One taken from the queue has no error while it runs
// (claimLease). The lost attempt is charged what it had spent
// (chargeOntologyGeneration).
func (s *mysqlDB) ClaimOntologyGeneration(ctx context.Context, workerID string, lease time.Duration, lane model.OntologyGenerationLane, maxRunning int) (
	*model.OntologyGeneration, error) {
	return ontologyGenerationTurns(s.workspaces, lane).claim(ctx, s, workerID, lease, maxRunning, func(tx *sql.Tx, gen *model.OntologyGeneration, now, leaseUntil time.Time) error {
		gen.Error = retryErrorCleared(gen.Status == model.OntologyGenerationQueued, gen.Error)
		if gen.Status == model.OntologyGenerationRunning {
			if _, err := tx.ExecContext(ctx, `UPDATE foundry_ontology_generations SET error=? WHERE id=?`,
				model.OntologyGenerationLapsed, gen.ID); err != nil {
				return fmt.Errorf("record the lapsed ontology generation attempt: %w", err)
			}
			if err := (&mysqlDB{db: tx, workspaces: s.workspaces}).chargeOntologyGeneration(ctx, gen.ID); err != nil {
				return err
			}
			lapsed := model.OntologyGenerationLapsed
			gen.Error = &lapsed
		}
		gen.Status, gen.LeaseOwner, gen.LeaseUntil = model.OntologyGenerationRunning, &workerID, &leaseUntil
		gen.Attempts++
		if gen.StartedAt == nil {
			gen.StartedAt = &now
		}
		return nil
	})
}

// chargeOntologyGeneration ends the attempt at generation id that its worker
// will not, and charges the generation what the attempt had spent by its last
// report: no less than every attempt's together. The caller holds its row.
func (s *mysqlDB) chargeOntologyGeneration(ctx context.Context, id string) error {
	spent, err := s.closeFoundryAISpendOf(ctx, id)
	if err != nil {
		return fmt.Errorf("charge ontology generation %s: %w", id, err)
	}
	_, err = s.db.ExecContext(ctx, `UPDATE foundry_ontology_generations SET spent_usd_micros=GREATEST(spent_usd_micros, ?) WHERE id=?`, spent, id)
	return err
}

// RenewOntologyGenerationLease extends the lease; ErrNotFound means workerID lost it.
func (s *mysqlDB) RenewOntologyGenerationLease(ctx context.Context, id, workerID string, lease time.Duration) error {
	return execOrNotFound(ctx, s.db, `UPDATE foundry_ontology_generations SET lease_until=?
WHERE id=? AND status='running' AND lease_owner=?`, time.Now().UTC().Add(lease), id, workerID)
}

// SetOntologyGenerationProgress replaces the progress of workerID's running
// attempt, keeping where the turn it runs resumes from (progress.Resume must
// be nil: only FinishOntologyGeneration says it). ErrNotFound means
// workerID lost it.
func (s *mysqlDB) SetOntologyGenerationProgress(ctx context.Context, id, workerID string, progress model.OntologyGenerationProgress) error {
	if progress.Resume != nil {
		return fmt.Errorf("a running attempt's progress keeps where its turn resumes from")
	}
	raw, err := json.Marshal(progress)
	if err != nil {
		return fmt.Errorf("encode ontology generation progress: %w", err)
	}
	return execOrNotFound(ctx, s.db, `UPDATE foundry_ontology_generations SET progress=`+keepResume+`
WHERE id=? AND status='running' AND lease_owner=?`, string(raw), string(raw), id, workerID)
}

// FinishOntologyGeneration ends workerID's attempt: requeued for RetryAt,
// waiting for answers to what it asked (needs_input, still live), or
// terminal and no longer live, its session state dropped. A retry keeps the
// state of the turn it retries and gives its attempt back when Uncounted;
// one with State continues that turn, its attempts starting again. A
// success with State keeps it beside its stopped-early draft for a later
// continue (EnqueueOntologyGeneration). Progress, when set, replaces the
// generation's; its Resume is set exactly with State, a retry keeping the
// one held, and $.resume is dropped with the state. A success stores
// its draft version in the same transaction. Revision previews succeed without a version; their findings
// and cards, and those of refused edits, are kept in ReviseResult. A
// failure is recorded in the audit log in its transaction (generation_ended).
// ErrNotFound means the lease was lost and nothing was stored, as when the
// ontology was deleted meanwhile (DeleteFoundryOntology ends its generation).
// ErrInvalidOutcome means the outcome itself can't be stored, whenever it is
// sent: nothing was stored, and sending it again is refused the same.
//
// An Uncounted retry gives its attempt back, and an Unrun failure the claim
// that ran nothing, so attempts counts the attempts that ran and failed.
//
// Every outcome adds what its attempt spent (SpentUSDMicros) to the
// generation's.
//
// A plan step's success stores its version only over its plan's head (the
// newest finished version a step of the plan stored, else the plan's base,
// planHead): when the head is no longer the version the step drafted over,
// the step fails for good in that transaction ("the plan moved on"), its
// attempts as they were, storing nothing.
//
// A planning generation (Input.Propose) succeeds without a version and
// stores its Proposal, which a failure may store too. A draft proposal's
// success comes with its ProposedPlan, which it inserts proposed in its
// transaction under the ontology's lock (cancelling an older proposed
// plan); a plan of the ontology running or holding fails the proposal for
// good instead. A split's proposal makes no plan.
//
// A first draft's success (Load) also makes the draft current and queues
// its load in that transaction, as SetCurrentOntologyVersion then
// CreateFoundryLoad would (loadFirstDraft). The generation succeeds all the
// same when neither can be done: the ontology got a current version
// meanwhile (the user's choice stands), or a load or extract is live, which
// leaves the draft current for the user to load.
func (s *mysqlDB) FinishOntologyGeneration(ctx context.Context, id, workerID string, outcome model.OntologyGenerationOutcome) (err error) {
	if load := outcome.Load; load != nil {
		v := outcome.Result
		switch {
		case outcome.RetryAt != nil || outcome.Status != model.OntologyGenerationSucceeded || v == nil:
			return invalidOutcome("a first draft's load comes only with the draft a success stores")
		case load.Kind != model.FoundryGraphJobLoad || load.Phase != model.FoundryGraphJobProvisioning || load.LoadID != load.ID ||
			load.ClientToken == nil || load.VersionID != v.ID || load.OntologyID != v.OntologyID || load.WorkspaceID != v.WorkspaceID:
			return invalidOutcome("a first draft's load is a load job of the draft at provisioning that creates its load with its own id and a token")
		}
	}
	const owned = ` WHERE id=? AND status='running' AND lease_owner=?`
	usage := `model=COALESCE(NULLIF(?, ''), model), model_provider=COALESCE(NULLIF(?, ''), model_provider),
    input_tokens=COALESCE(input_tokens, 0)+?, output_tokens=COALESCE(output_tokens, 0)+?, spent_usd_micros=spent_usd_micros+?`
	if (outcome.Status == model.OntologyGenerationNeedsInput) != (outcome.Asked != nil) || outcome.Asked != nil && outcome.RetryAt != nil {
		return invalidOutcome("an ontology generation needs input exactly when its outcome says what it asked")
	}
	if outcome.Uncounted && outcome.RetryAt == nil || outcome.Unrun && (outcome.RetryAt != nil || outcome.Status != model.OntologyGenerationFailed) {
		return invalidOutcome("an ontology generation gives an attempt back only with a retry (uncounted) or a failure (unrun)")
	}
	terminal := outcome.RetryAt == nil && (outcome.Status == model.OntologyGenerationSucceeded || outcome.Status == model.OntologyGenerationFailed)
	switch {
	case outcome.SpentUSDMicros < 0:
		return invalidOutcome("an ontology generation's attempt spends nothing or more")
	case len(outcome.Proposal) > 0 && !terminal:
		return invalidOutcome("a proposal is stored with its generation's end")
	case outcome.ProposedPlan != nil && (outcome.RetryAt != nil || outcome.Status != model.OntologyGenerationSucceeded || outcome.Result != nil):
		return invalidOutcome("a proposed plan comes only with a draft proposal's success, which stores no version")
	case len(outcome.Proposal) > 0 || outcome.ProposedPlan != nil:
		if err := s.checkProposalOutcome(ctx, id, outcome); err != nil {
			return err
		}
	}
	// What the outcome gives back of attempts: the attempt a worker stopped
	// itself, or the agent was too busy to start, before its turn began; or
	// the claim that gave up without running one.
	givenBack := 0
	if outcome.Uncounted || outcome.Unrun {
		givenBack = 1
	}
	held := outcome.State != nil
	switch {
	case held != (outcome.Progress != nil && outcome.Progress.Resume != nil):
		return invalidOutcome("an ontology generation holds a turn's state exactly when its progress says where to resume it")
	case held && !(outcome.RetryAt != nil && !outcome.Uncounted || outcome.Status == model.OntologyGenerationSucceeded && outcome.Result != nil):
		return invalidOutcome("an ontology generation holds a turn's state only to continue it or beside its stopped-early draft")
	}
	var progress any
	if outcome.Progress != nil {
		raw, err := json.Marshal(outcome.Progress)
		if err != nil {
			return fmt.Errorf("encode ontology generation progress: %w", err)
		}
		progress = string(raw)
	}
	// What the generation keeps of the turn: the state and where to resume
	// it, or neither.
	keep, keepArgs := `turn_state=NULL, progress=`+dropResume+`, `, []any{progress}
	if held {
		keep, keepArgs = `turn_state=?, progress=CAST(? AS JSON), `, []any{[]byte(outcome.State), progress}
	}
	if outcome.RetryAt != nil {
		if held {
			// A continue is a new turn: its attempts start again.
			return execOrNotFound(ctx, s.db, `UPDATE foundry_ontology_generations
SET status='queued', next_attempt_at=?, error=NULL, attempts=0, lease_owner=NULL, lease_until=NULL, `+keep+usage+owned,
				append(append([]any{outcome.RetryAt.UTC()}, keepArgs...), outcome.Model, outcome.ModelProvider, outcome.InputTokens, outcome.OutputTokens, outcome.SpentUSDMicros, id, workerID)...)
		}
		// A retry keeps the state of the turn it retries, and where to resume it.
		return execOrNotFound(ctx, s.db, `UPDATE foundry_ontology_generations
SET status='queued', next_attempt_at=?, error=NULLIF(?, ''), attempts=GREATEST(attempts-?, 0), progress=COALESCE(`+keepResume+`, progress),
    lease_owner=NULL, lease_until=NULL, `+usage+owned,
			outcome.RetryAt.UTC(), outcome.Error, givenBack, progress, progress, outcome.Model, outcome.ModelProvider, outcome.InputTokens, outcome.OutputTokens, outcome.SpentUSDMicros,
			id, workerID)
	}
	if asked := outcome.Asked; asked != nil {
		if len(asked.State) == 0 || !slices.ContainsFunc(asked.Questions, func(q model.OntologyQuestion) bool { return q.Blocking }) {
			return invalidOutcome("an ontology generation waits on state and at least one blocking question")
		}
		questions, err := json.Marshal(asked.Questions)
		if err != nil {
			return fmt.Errorf("encode ontology generation questions: %w", err)
		}
		// A new round of questions replaces the last, and its answers; the
		// asking turn's state is the answers', no continue's.
		return execOrNotFound(ctx, s.db, `UPDATE foundry_ontology_generations
SET status='needs_input', error=NULL, turn_state=?, progress=`+dropResume+`, rounds=rounds+1, draft_rev=?, questions=CAST(? AS JSON), asked_at=NOW(6),
    answers=NULL, lease_owner=NULL, lease_until=NULL, `+usage+owned,
			[]byte(asked.State), progress, asked.DraftRev, string(questions), outcome.Model, outcome.ModelProvider, outcome.InputTokens, outcome.OutputTokens, outcome.SpentUSDMicros,
			id, workerID)
	}
	var report any
	if len(outcome.ReviseResult) > 0 {
		report = string(outcome.ReviseResult)
	}
	usageArgs := []any{outcome.Model, outcome.ModelProvider, outcome.InputTokens, outcome.OutputTokens, outcome.SpentUSDMicros}
	failure := func(errText string, givenBack int, keep string, keepArgs []any) generationFailure {
		return generationFailure{id: id, workerID: workerID, givenBack: givenBack, errText: errText, report: report,
			proposal: nullJSON(outcome.Proposal), keep: keep, keepArgs: keepArgs, usage: usage, usageArgs: usageArgs}
	}
	switch {
	case outcome.Status == model.OntologyGenerationSucceeded && outcome.Result == nil && outcome.ProposedPlan != nil:
		return s.finishDraftProposal(ctx, id, workerID, outcome, failure(outcome.Error, 0, keep, keepArgs))
	case outcome.Status == model.OntologyGenerationSucceeded && outcome.Result == nil:
		// Only an actual preview, or a split's proposal, may succeed without a
		// version.
		return execOrNotFound(ctx, s.db, `UPDATE foundry_ontology_generations
SET status='succeeded', error=NULL, revise_result=CAST(? AS JSON), proposal=COALESCE(CAST(? AS JSON), proposal), active_key=NULL, `+keep+
			`lease_owner=NULL, lease_until=NULL, finished_at=NOW(6), `+usage+owned+`
  AND (JSON_EXTRACT(input, '$.revise.dry_run') = true OR JSON_UNQUOTE(JSON_EXTRACT(input, '$.propose.kind')) = 'split')`,
			append(append(append([]any{report, nullJSON(outcome.Proposal)}, keepArgs...), usageArgs...), id, workerID)...)
	case outcome.Status == model.OntologyGenerationFailed:
		return s.inTx(ctx, func(tx *mysqlDB) error {
			return failOntologyGeneration(ctx, tx.db, failure(outcome.Error, givenBack, keep, keepArgs))
		})
	case outcome.Status != model.OntologyGenerationSucceeded || outcome.Result == nil:
		return invalidOutcome("ontology generation outcome %q is not terminal or has no result", outcome.Status)
	}
	if s.root == nil {
		return fmt.Errorf("ontology generation result requires a root database connection")
	}
	tx, err := s.root.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin ontology generation result: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	// The ontology first, as DeleteFoundryOntology locks it before ending its
	// generation: the other order could deadlock with a delete.
	var locked string
	if err = tx.QueryRowContext(ctx, `SELECT id FROM foundry_ontologies WHERE id=? FOR UPDATE`, outcome.Result.OntologyID).Scan(&locked); err != nil {
		if err == sql.ErrNoRows {
			err = ErrNotFound
		}
		return err
	}
	// A plan's step stores its version only over the plan's head: one that
	// finishes after the plan moved on fails for good, storing nothing.
	moved, err := planStepMovedOn(ctx, tx, id, workerID)
	if err != nil {
		return err
	}
	if moved {
		// What it kept of its turn goes with it.
		if err = failOntologyGeneration(ctx, tx, failure(planMovedOn, 0, `turn_state=NULL, progress=`+dropResume+`, `, []any{progress})); err != nil {
			return err
		}
		if err = tx.Commit(); err != nil {
			return fmt.Errorf("commit ontology generation failure: %w", err)
		}
		return nil
	}
	res, err := tx.ExecContext(ctx, `UPDATE foundry_ontology_generations
SET status='succeeded', error=NULL, result_version_id=?, revise_result=CAST(? AS JSON), active_key=NULL, `+keep+`lease_owner=NULL,
    lease_until=NULL, finished_at=NOW(6), `+usage+owned,
		append(append(append([]any{outcome.Result.ID, report}, keepArgs...), usageArgs...), id, workerID)...)
	if err != nil {
		return fmt.Errorf("finish ontology generation: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		_ = tx.Rollback()
		return ErrNotFound
	}
	if err = insertOntologyVersion(ctx, tx, outcome.Result); err != nil {
		return err
	}
	if outcome.Load != nil {
		txDB := &mysqlDB{db: tx, workspaces: s.workspaces}
		if err = txDB.loadFirstDraft(ctx, outcome.Result, outcome.Load); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("commit ontology generation result: %w", err)
	}
	return nil
}

// planMovedOn is the error of a plan step that finished after its plan's
// head moved on: its version would drop what the newer head holds.
const planMovedOn = "the plan moved on before this step finished"

// planLiveForProposal is the error of a draft proposal that finished while a
// plan of its ontology was running or holding.
const planLiveForProposal = "a subgraph plan is already running on this ontology"

// generationFailure is how failOntologyGeneration ends an attempt: the
// outcome's words, report and proposal, the attempt it gives back, what it
// keeps of its turn and what it spent (FinishOntologyGeneration's fragments).
type generationFailure struct {
	id, workerID     string
	givenBack        int
	errText          string
	report, proposal any
	keep             string
	keepArgs         []any
	usage            string
	usageArgs        []any
}

// failOntologyGeneration ends workerID's attempt of a generation failed for
// good and records it in the audit log, for whoever asked for it, in q's
// transaction. ErrNotFound means the lease was lost.
func failOntologyGeneration(ctx context.Context, q Executor, f generationFailure) error {
	if err := execOrNotFound(ctx, q, `UPDATE foundry_ontology_generations
SET status='failed', attempts=GREATEST(attempts-?, 0), error=NULLIF(?, ''), revise_result=CAST(? AS JSON), proposal=COALESCE(CAST(? AS JSON), proposal),
    active_key=NULL, `+f.keep+`lease_owner=NULL, lease_until=NULL, finished_at=NOW(6), `+f.usage+` WHERE id=? AND status='running' AND lease_owner=?`,
		append(append(append([]any{f.givenBack, f.errText, f.report, f.proposal}, f.keepArgs...), f.usageArgs...), f.id, f.workerID)...); err != nil {
		return err
	}
	var workspaceID, ontologyID string
	var title, requester sql.NullString
	if err := q.QueryRowContext(ctx, `SELECT workspace_id, ontology_id, title, requested_by_user_id FROM foundry_ontology_generations WHERE id=?`,
		f.id).Scan(&workspaceID, &ontologyID, &title, &requester); err != nil {
		return fmt.Errorf("read failed ontology generation %s: %w", f.id, err)
	}
	return appendSystemAudit(ctx, q, audit.Event{
		WorkspaceID: workspaceID, Action: audit.ActionGenerationEnded,
		Actor:    audit.System{Worker: audit.WorkerOntology, OnBehalfOf: requester.String},
		Resource: audit.Resource{Type: audit.ResourceTypeOntologyGeneration, ID: f.id, Name: title.String}, OntologyID: ontologyID,
		Details: audit.Details{Fields: map[string]string{"status": string(model.OntologyGenerationFailed)}},
	})
}

// planStepMovedOn reports whether workerID's running generation id is a
// plan step whose plan's head (planHead, this step left out) is no longer
// the version it drafted over: its Input.BaseVersionID, or an exports
// revision's parent; NULL-safe, so a no-base step expects no head. It locks
// the plan's row; the caller holds the ontology's lock, in the store's
// order. ErrNotFound means the lease was lost.
func planStepMovedOn(ctx context.Context, q Executor, id, workerID string) (bool, error) {
	var planID sql.NullString
	var raw string
	if err := q.QueryRowContext(ctx, `SELECT plan_id, input FROM foundry_ontology_generations WHERE id=? AND status='running' AND lease_owner=?`,
		id, workerID).Scan(&planID, &raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, ErrNotFound
		}
		return false, err
	}
	if !planID.Valid {
		return false, nil
	}
	var input model.OntologyGenerationInput
	if err := json.Unmarshal([]byte(raw), &input); err != nil {
		return false, fmt.Errorf("decode ontology generation %s input: %w", id, err)
	}
	var plan string
	if err := q.QueryRowContext(ctx, `SELECT id FROM foundry_ontology_plans WHERE id=? FOR UPDATE`, planID.String).Scan(&plan); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// A plan goes only with its ontology: nothing is its head.
			return true, nil
		}
		return false, err
	}
	head, err := planHead(ctx, q, planID.String, id)
	if err != nil {
		return false, err
	}
	expected := input.BaseVersionID
	if rev := input.Revise; rev != nil {
		expected = rev.ParentVersionID
	}
	if head == nil {
		return expected != "", nil
	}
	return *head != expected, nil
}

// checkProposalOutcome refuses a proposal or a proposed plan for a
// generation that proposes nothing, a proposed plan for a split's proposal,
// and a draft proposal's success without its plan (ErrInvalidOutcome).
// ErrNotFound means no such generation.
func (s *mysqlDB) checkProposalOutcome(ctx context.Context, id string, outcome model.OntologyGenerationOutcome) error {
	var kind sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT JSON_UNQUOTE(JSON_EXTRACT(input, '$.propose.kind')) FROM foundry_ontology_generations WHERE id=?`,
		id).Scan(&kind); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	draftSuccess := model.ProposeKind(kind.String) == model.ProposeDraft && outcome.Status == model.OntologyGenerationSucceeded
	switch {
	case !kind.Valid:
		return invalidOutcome("only a planning generation stores a proposal")
	case draftSuccess != (outcome.ProposedPlan != nil):
		return invalidOutcome("a draft proposal's success, and only it, makes a plan")
	}
	return nil
}

// finishDraftProposal ends workerID's attempt of a draft proposal that
// succeeded, in one transaction under the ontology's lock: it stores the
// proposal and inserts its plan proposed (insertProposedPlan, cancelling an
// older proposed plan), over the proposal's base, for its requester. A plan
// running or holding, or a proposal with no requester to own the plan,
// fails it for good in its place (f).
func (s *mysqlDB) finishDraftProposal(ctx context.Context, id, workerID string, outcome model.OntologyGenerationOutcome, f generationFailure) error {
	return s.withTx(ctx, func(tx *mysqlDB) error {
		var workspaceID, ontologyID, raw string
		var requester sql.NullString
		if err := tx.db.QueryRowContext(ctx, `SELECT workspace_id, ontology_id, input, requested_by_user_id FROM foundry_ontology_generations
WHERE id=? AND status='running' AND lease_owner=?`, id, workerID).Scan(&workspaceID, &ontologyID, &raw, &requester); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if _, err := tx.lockLiveFoundryOntology(ctx, workspaceID, ontologyID); err != nil {
			return err
		}
		var input model.OntologyGenerationInput
		if err := json.Unmarshal([]byte(raw), &input); err != nil {
			return fmt.Errorf("decode ontology generation %s input: %w", id, err)
		}
		if !requester.Valid {
			f.errText = "the proposal has no requester to own its plan"
			return failOntologyGeneration(ctx, tx.db, f)
		}
		plan := &model.OntologyPlan{
			ID: outcome.ProposedPlan.ID, WorkspaceID: workspaceID, OntologyID: ontologyID, Plan: outcome.ProposedPlan.Plan,
			Estimate: outcome.ProposedPlan.Estimate, ProposedByGenerationID: &id, ReviewAfterFirst: true,
			LoadWhenDone: input.Propose.LoadWhenDone, CreatedByUserID: requester.String,
		}
		if base := input.Propose.BaseVersionID; base != "" {
			plan.BaseVersionID = &base
		}
		switch err := insertProposedPlan(ctx, tx.db, plan); {
		case errors.Is(err, ErrConflict):
			f.errText = planLiveForProposal
			return failOntologyGeneration(ctx, tx.db, f)
		case err != nil:
			return err
		}
		return execOrNotFound(ctx, tx.db, `UPDATE foundry_ontology_generations
SET status='succeeded', error=NULL, proposal=COALESCE(CAST(? AS JSON), proposal), active_key=NULL, `+f.keep+`lease_owner=NULL, lease_until=NULL,
    finished_at=NOW(6), `+f.usage+` WHERE id=? AND status='running' AND lease_owner=?`,
			append(append(append([]any{f.proposal}, f.keepArgs...), f.usageArgs...), id, workerID)...)
	})
}

// AnswerOntologyGeneration queues a generation that waits for answers
// (needs_input) with answers to the questions it asked of draft revision
// draftRev, for its next attempt to carry on from its session state. The
// answering turn is a new one, so its attempts start again. Checking the
// answers is the caller's (agentquestion.Check). ErrNotFound means it is not
// waiting on that revision: answered, cancelled, ended or deleted
// meanwhile, or never asked.
func (s *mysqlDB) AnswerOntologyGeneration(ctx context.Context, ontologyID, id string, draftRev uint64, answers []agentquestion.Answer) error {
	if answers == nil {
		answers = []agentquestion.Answer{}
	}
	encoded, err := json.Marshal(answers)
	if err != nil {
		return fmt.Errorf("encode ontology generation answers: %w", err)
	}
	return execOrNotFound(ctx, s.db, `UPDATE foundry_ontology_generations
SET status='queued', answers=CAST(? AS JSON), attempts=0, next_attempt_at=NOW(6), error=NULL
WHERE id=? AND ontology_id=? AND status='needs_input' AND draft_rev=?`, string(encoded), id, ontologyID, draftRev)
}

// CancelOntologyGeneration ends a live generation (queued, running or
// waiting for answers) as cancelled, storing no draft and dropping its
// session state, so its ontology may generate again. A worker running it
// loses its lease at its next renewal and stores nothing, and the generation
// is charged what that attempt had spent. Its error goes:
// while it was live that said why its last attempt ended and that Helix
// would run it again, which a cancelled one never is. ErrNotFound means
// it is not live: it ended, or there is no such generation of the ontology.
func (s *mysqlDB) CancelOntologyGeneration(ctx context.Context, ontologyID, id string) error {
	return s.withTx(ctx, func(tx *mysqlDB) error {
		if err := execOrNotFound(ctx, tx.db, `UPDATE foundry_ontology_generations
SET status='cancelled', error=NULL, active_key=NULL, turn_state=NULL, progress=JSON_REMOVE(progress, '$.resume'), lease_owner=NULL, lease_until=NULL,
    finished_at=NOW(6)
WHERE id=? AND ontology_id=? AND active_key=1`, id, ontologyID); err != nil {
			return err
		}
		return tx.chargeOntologyGeneration(ctx, id)
	})
}

// ListOntologyGenerationsAskedBefore returns at most limit generations that
// have waited for answers since before asked, oldest first, with their
// questions: the worker answers each with the agent's defaults.
func (s *mysqlDB) ListOntologyGenerationsAskedBefore(ctx context.Context, asked time.Time, limit int) ([]*model.OntologyGeneration, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+ontologyGenerationListColumns+`
FROM foundry_ontology_generations WHERE status='needs_input' AND asked_at < ? ORDER BY asked_at, id LIMIT ?`, asked.UTC(), limit)
	if err != nil {
		return nil, err
	}
	return scanAll(rows, scanOntologyGeneration)
}

// loadFirstDraft makes v, a first draft just stored, its ontology's current
// version, dropping the review decisions it doesn't take
// (pruneFoundryReviewDecisions), and queues load, its load
// (createFoundryLoad), in the caller's transaction, which holds the
// ontology's lock. It does neither while a version is current: one made
// current since the generation was requested is the user's choice. A live
// load or extract leaves v current with no load queued, for the user to
// load. createFoundryLoad refuses those before it writes anything; the one
// refusal it would make after writing the load, a token the ontology has
// used, is looked for first, since a user may send any token.
func (s *mysqlDB) loadFirstDraft(ctx context.Context, v *model.OntologyVersion, load *model.FoundryGraphJob) error {
	res, err := s.db.ExecContext(ctx, `UPDATE foundry_ontologies SET current_version_id=?
WHERE id=? AND deleted_at IS NULL AND current_version_id IS NULL`, v.ID, v.OntologyID)
	if err != nil {
		return fmt.Errorf("make the first draft current: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return err
	}
	if err := s.pruneFoundryReviewDecisions(ctx, v.OntologyID, v.ID); err != nil {
		return fmt.Errorf("prune review decisions: %w", err)
	}
	var taken bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM foundry_load_jobs WHERE ontology_id=? AND client_token=?)`,
		load.OntologyID, *load.ClientToken).Scan(&taken); err != nil || taken {
		return err
	}
	if err := s.createFoundryLoad(ctx, load); err != nil && !errors.Is(err, ErrConflict) {
		return fmt.Errorf("queue the first draft's load: %w", err)
	}
	return nil
}

func scanOntologyGeneration(scanner rowScanner) (*model.OntologyGeneration, error) {
	var gen model.OntologyGeneration
	var status, input string
	var reviseResult sql.NullString
	var goal, title, leaseOwner, errText, resultVersion, modelName, requestedBy sql.NullString
	var leaseUntil, startedAt, finishedAt, askedAt sql.NullTime
	var inputTokens, outputTokens sql.NullInt64
	var rounds int
	var draftRev sql.Null[uint64]
	var questions, answers sql.NullString
	var state []byte
	var progress, planID, proposal, proposedPlan sql.NullString
	if err := scanner.Scan(&gen.ID, &gen.WorkspaceID, &gen.OntologyID, &status, &goal, &title, &input, &leaseOwner, &leaseUntil, &gen.Attempts,
		&gen.NextAttemptAt, &errText, &resultVersion, &modelName, &inputTokens, &outputTokens, &requestedBy,
		&gen.CreatedAt, &startedAt, &finishedAt, &reviseResult, &rounds, &draftRev, &questions, &askedAt, &answers, &progress, &gen.Continuable,
		&planID, &gen.SpentUSDMicros, &proposal, &proposedPlan, &state,
	); err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, err
	}
	// The asked check sets the four together.
	if questions.Valid {
		gen.Questions = &model.OntologyQuestions{Round: rounds, DraftRev: draftRev.V, AskedAt: askedAt.Time}
		if err := json.Unmarshal([]byte(questions.String), &gen.Questions.Asked); err != nil {
			return nil, fmt.Errorf("decode ontology generation %s questions: %w", gen.ID, err)
		}
		if answers.Valid {
			if err := json.Unmarshal([]byte(answers.String), &gen.Questions.Answers); err != nil {
				return nil, fmt.Errorf("decode ontology generation %s answers: %w", gen.ID, err)
			}
		}
	}
	if state != nil {
		gen.TurnState = json.RawMessage(state)
	}
	if progress.Valid {
		gen.Progress = &model.OntologyGenerationProgress{}
		if err := json.Unmarshal([]byte(progress.String), gen.Progress); err != nil {
			return nil, fmt.Errorf("decode ontology generation %s progress: %w", gen.ID, err)
		}
	}
	if reviseResult.Valid {
		gen.ReviseResult = json.RawMessage(reviseResult.String)
	}
	if proposal.Valid {
		gen.Proposal = json.RawMessage(proposal.String)
	}
	gen.Status = model.OntologyGenerationStatus(status)
	if err := json.Unmarshal([]byte(input), &gen.Input); err != nil {
		return nil, fmt.Errorf("decode ontology generation %s input: %w", gen.ID, err)
	}
	for _, f := range []struct {
		src sql.NullString
		dst **string
	}{{goal, &gen.Goal}, {title, &gen.Title}, {leaseOwner, &gen.LeaseOwner}, {errText, &gen.Error}, {resultVersion, &gen.ResultVersionID},
		{modelName, &gen.Model}, {requestedBy, &gen.RequestedByUserID}, {planID, &gen.PlanID}, {proposedPlan, &gen.ProposedPlanID}} {
		if f.src.Valid {
			*f.dst = &f.src.String
		}
	}
	for _, f := range []struct {
		src sql.NullTime
		dst **time.Time
	}{{leaseUntil, &gen.LeaseUntil}, {startedAt, &gen.StartedAt}, {finishedAt, &gen.FinishedAt}} {
		if f.src.Valid {
			*f.dst = &f.src.Time
		}
	}
	if inputTokens.Valid {
		n := int(inputTokens.Int64)
		gen.InputTokens = &n
	}
	if outputTokens.Valid {
		n := int(outputTokens.Int64)
		gen.OutputTokens = &n
	}
	return &gen, nil
}
