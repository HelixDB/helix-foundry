package foundryfindingsworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/sample"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

const (
	// leaseFor is how long a run's lease lasts between renewals (every third of it).
	leaseFor = 90 * time.Second
	// finishWait is how long recording a run's end may take, and how much longer a
	// publish goes on once the worker stops.
	finishWait = 30 * time.Second
	// publishBatchWait is how long a publish may take for each batch of findings.
	publishBatchWait = 10 * time.Second
	// maxRunTime caps a run: past it the run ends incomplete, so one ontology holds a slot no longer.
	maxRunTime = 2 * time.Hour

	// How long an ontology waits before it is owed a run again after a run that could not finish.
	retryLoadChanged = time.Minute
	retryThrottled   = 10 * time.Minute
	retryDeferred    = 15 * time.Minute
	retryPaused      = time.Hour
	retryOff         = 24 * time.Hour
	retryFailed      = time.Hour
)

// stopErr ends a run without publishing the rest: the database is starting, paused
// or busy, or the workspace switched findings off.
type stopErr struct {
	status model.FoundryFindingsRunStatus
	retry  time.Duration
	reason string
}

func (e *stopErr) Error() string { return e.reason }

// outcome is how a run ended, for FinishFoundryFindingRun.
type outcome struct {
	end   model.FoundryFindingsRunEnd
	label string
}

// run works claim's run and ends it. A lease lost (an enrichment purge took it, or it lapsed)
// records nothing more: the run is already stale.
func (r *runner) run(ctx context.Context, claim *model.FoundryFindingsClaim) {
	run := claim.Run
	logger := log.From(ctx).With("run", run.ID, "ontology", run.OntologyID, "load", run.LoadID, "reason", claim.Reason)
	started := r.now()
	// The work ends with the worker; recording the run's end a little after (finishWait), so a
	// stop leaves no run unrecorded. Both end at once when the lease is lost.
	endCtx, cancelEnd := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelEnd()
	stopAfter := context.AfterFunc(ctx, func() { time.AfterFunc(finishWait, cancelEnd) })
	defer stopAfter()
	workCtx, cancelWork := context.WithTimeout(ctx, maxRunTime)
	defer cancelWork()
	rc := r.newRunCtx(claim)
	lost, stopRenewing := r.renew(endCtx, func() { cancelWork(); cancelEnd() }, run.ID, &rc.progress)
	out := rc.execute(workCtx)
	cancelWork()

	finishCtx, cancel := context.WithTimeout(endCtx, finishWait)
	_, err := r.db.FinishFoundryFindingRun(finishCtx, r.workerID, run.ID, out.end)
	cancel()
	stopRenewing()
	label := out.label
	switch {
	case lost.Load() || errors.Is(err, store.ErrStale):
		label = "lost"
	case err != nil:
		logger.Error("record findings run failed", "outcome", label, "err", err)
		label = "unrecorded"
		retry := out.end
		retry.Status, retry.Error = model.FoundryFindingsFailed, "recording the run's end failed"
		retry.Retry = retryFailed
		if _, err := r.db.FinishFoundryFindingRun(endCtx, r.workerID, run.ID, retry); err != nil && !errors.Is(err, store.ErrStale) {
			logger.Error("fail findings run failed", "err", err)
		}
	}
	runsTotal.WithLabelValues(label).Inc()
	helixRequests.Observe(float64(out.end.HelixRequests))
	usdMicros.Observe(float64(out.end.USDMicros))
	var byPhase map[string]uint64
	if rc.rd != nil {
		byPhase = rc.rd.RequestsByPhase()
	}
	logger.Info("findings run ended", "outcome", label, "seconds", int(r.now().Sub(started).Seconds()), "requests", out.end.HelixRequests, "requests_by_phase", byPhase, "usd_micros", out.end.USDMicros)
}

// renew renews run id's lease every third of it until stop, recording the Helix requests the run
// has made (progress), which the workspace's day counts even if the run never ends. A renewal
// refused (the run is no longer running) marks it lost and cancels the run.
func (r *runner) renew(ctx context.Context, cancel context.CancelFunc, id string, progress *atomic.Uint32) (lost *atomic.Bool, stop func()) {
	lost = &atomic.Bool{}
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(r.lease / 3)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				switch err := r.db.RenewFoundryFindingRun(ctx, r.workerID, id, r.lease, progress.Load()); {
				case errors.Is(err, store.ErrStale):
					lost.Store(true)
					cancel()
					return
				case err != nil && ctx.Err() == nil:
					log.From(ctx).Warn("renew findings run failed", "run", id, "err", err)
				}
			}
		}
	}()
	return lost, func() { close(done); <-stopped }
}

// runCtx is one run: what it knows of its load, the goals and the stored findings, what the phases
// measured and found, and the findings to publish.
type runCtx struct {
	r     *runner
	claim *model.FoundryFindingsClaim
	run   model.FoundryFindingsRun
	ws    string
	ont   string
	now   time.Time

	load  loadRef
	state findings.LoadState
	asked findings.Day
	rd    *background
	// statedProps is findings.Stated of the load's version, read once (statedKnown).
	statedProps findings.Stated
	statedKnown bool

	settings *model.FoundryFindingsSettings
	goals    []findings.Goal
	goalRows map[findings.GoalID]*model.FoundryGoal
	states   []model.FoundryFindingsState

	// Phase B.
	plan         findings.Plan
	planRead     json.RawMessage
	planAnswer   json.RawMessage
	cur, base    map[string]findings.Measure
	answers      map[string]json.RawMessage
	stored       map[string]findings.Measure
	syncs        map[string]findings.Day
	unchecked    map[string]bool
	changed      map[string]bool
	incomplete   bool
	histories    map[string]findings.History
	open         map[string]bool
	adhocKeys    map[string]bool // the segmented windows and source counts the run planned beside the catalogue
	adhocShapes  map[string]bool // their reads, as shapeOf has them
	seriesReset  map[string]bool
	series       []model.FoundryFindingsSeries
	schema       findings.Schema
	emitted      map[string]bool
	verified     []verifiedItem
	notebook     *notebook
	flagSamples  map[string][]findings.EntityRef
	toCheck      []*model.FoundryFinding
	newHyps      map[string]bool
	ledger       *spendLedger
	huntEnds     []huntEnd
	lastReason   string
	storedValues map[string]findings.Measure
	// bulk are the import days of the date columns read this run, by "type|prop".
	bulk      map[string][]findings.Day
	replayCtx context.Context

	// departures are the long series' newest buckets tested against their seasons, which the notebook may register.
	departures []findings.Tested

	// Phases C, D, H: what is to be published.
	writes     map[string]store.FoundryFindingWrite
	candidates []model.FoundryFindingsCandidate
	tests      int
	names      *answerNames

	// progress is the Helix requests the run has made, for its lease's renewal to record.
	progress atomic.Uint32

	agent       *model.FoundryFindingsAgent
	agentReason string
	usd         int64

	cov coverage
	cnt counts
}

func (r *runner) newRunCtx(claim *model.FoundryFindingsClaim) *runCtx {
	return &runCtx{
		r: r, claim: claim, run: claim.Run, ws: claim.Run.WorkspaceID, ont: claim.Run.OntologyID, now: r.now(),
		answers: map[string]json.RawMessage{}, emitted: map[string]bool{}, writes: map[string]store.FoundryFindingWrite{}, names: newAnswerNames(),
	}
}

// execute runs the phases and says how the run ended.
func (rc *runCtx) execute(ctx context.Context) outcome {
	err := rc.phases(ctx)
	end := model.FoundryFindingsRunEnd{
		Agent: rc.agent, AgentReason: rc.agentReason, Counts: rc.cnt.JSON(), Coverage: rc.cov.JSON(), USDMicros: rc.usd,
	}
	if rc.rd != nil {
		end.HelixRequests = rc.rd.Requests()
		end.AskedOn = rc.asked.Time()
	}
	var stop *stopErr
	switch {
	case err == nil && rc.incomplete:
		end.Status, end.Retry = model.FoundryFindingsIncomplete, retryThrottled
		return outcome{end, "incomplete"}
	case err == nil:
		end.Status = model.FoundryFindingsPublished
		return outcome{end, "published"}
	case errors.As(err, &stop):
		end.Status, end.Retry, end.Error = stop.status, stop.retry, stop.reason
		return outcome{end, string(stop.status)}
	case errors.Is(err, ErrStale):
		end.Status, end.Retry, end.Error = model.FoundryFindingsIncomplete, retryLoadChanged, "the load changed under the run"
		return outcome{end, "stale"}
	case errors.Is(err, context.DeadlineExceeded) && ctx.Err() != nil:
		end.Status, end.Retry, end.Error = model.FoundryFindingsIncomplete, retryThrottled, "the run took too long"
		return outcome{end, "incomplete"}
	case errors.Is(err, context.Canceled) && ctx.Err() != nil:
		end.Status, end.Retry, end.Error = model.FoundryFindingsIncomplete, retryLoadChanged, "the worker stopped"
		return outcome{end, "incomplete"}
	}
	log.From(ctx).Warn("findings run failed", "run", rc.run.ID, "err", err)
	end.Status, end.Retry, end.Error = model.FoundryFindingsFailed, retryFailed, truncate(err.Error(), 500)
	return outcome{end, "failed"}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// phases is the run: prelude, then by reason A to E (full and manual), A to E without the model
// (recheck), or H alone (hunt). Phase E publishes, and nothing before it writes a finding.
func (rc *runCtx) phases(ctx context.Context) error {
	rc.replayCtx = ctx
	if err := rc.prelude(ctx); err != nil {
		return err
	}
	switch rc.claim.Reason {
	case model.FoundryFindingsHunt:
		if err := rc.hunts(inPhase(ctx, "hunts")); err != nil {
			return err
		}
	default:
		if err := rc.replays(inPhase(ctx, "replays")); err != nil {
			return err
		}
		if err := rc.measure(inPhase(ctx, "measure")); err != nil {
			return err
		}
		if err := rc.detect(inPhase(ctx, "detect")); err != nil {
			return err
		}
		if rc.claim.Reason != model.FoundryFindingsRecheck {
			if err := rc.swarm(inPhase(ctx, "swarm")); err != nil {
				return err
			}
			if err := rc.hunts(inPhase(ctx, "hunts")); err != nil {
				return err
			}
		}
	}
	return rc.publish(inPhase(ctx, "publish"))
}

// prelude checks the run may go on and reads what every phase needs: the workspace's switch and
// goals, the load and its version's rules, the day to ask, and the findings already stored.
func (rc *runCtx) prelude(ctx context.Context) error {
	r := rc.r
	var err error
	if rc.settings, err = r.db.GetFoundryFindingsSettings(ctx, rc.ws); err != nil {
		return fmt.Errorf("read the workspace's findings settings: %w", err)
	}
	if !rc.settings.Enabled {
		return &stopErr{model.FoundryFindingsPaused, retryOff, "findings are switched off for the workspace"}
	}
	switch boosted, err := r.db.FoundryDatabaseBoosted(ctx, rc.ont); {
	case err != nil:
		return err
	case boosted:
		return &stopErr{model.FoundryFindingsDeferred, retryDeferred, "people are using the database"}
	}
	st, err := r.db.FoundryLoadState(ctx, rc.ont)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return &stopErr{model.FoundryFindingsPaused, retryPaused, "the ontology has no current load"}
	case err != nil:
		return err
	case st.LoadID != rc.run.LoadID || st.Rev != rc.run.LoadRev:
		return ErrStale
	case st.Writing:
		return &stopErr{model.FoundryFindingsDeferred, retryDeferred, "a graph job is writing the load"}
	}
	rc.state = stateOf(st)
	load, err := r.db.GetFoundryLoad(ctx, rc.ont, st.LoadID)
	if err != nil {
		return fmt.Errorf("read the load: %w", err)
	}
	version, err := r.db.GetOntologyVersion(ctx, rc.ont, st.VersionID)
	if err != nil {
		return fmt.Errorf("read the load's version: %w", err)
	}
	var def ontologyagent.Definition
	if err := json.Unmarshal(version.Definition, &def); err != nil || version.Format != model.OntologyFormatAgentBundle {
		return fmt.Errorf("the load's version is not an ontology agent draft: %v", err)
	}
	rc.load = loadRef{WorkspaceID: rc.ws, OntologyID: rc.ont, LoadID: st.LoadID, VersionID: st.VersionID, OntologyVersion: load.OntologyVersion(), OntologyTOML: def.OntologyTOML, MappingsTOML: def.MappingsTOML}
	at, err := sample.AskedAt(ctx, r.db, rc.ont, rc.now)
	if err != nil {
		return fmt.Errorf("tell the day to ask: %w", err)
	}
	rc.asked = findings.DayOf(at)
	// The run's own requests are in the store's count as of its last renewal, which is 0 at its claim.
	base, err := r.db.FoundryFindingHelixRequestsSince(ctx, rc.ws, rc.now.UTC().Truncate(24*time.Hour))
	if err != nil {
		return fmt.Errorf("count the day's Helix requests: %w", err)
	}
	rc.rd = &background{client: r.read, db: r.db, load: rc.load, state: rc.state, asked: rc.asked, base: base, progress: &rc.progress}
	if err := rc.loadGoals(ctx); err != nil {
		return err
	}
	if rc.states, err = r.db.ListFoundryFindingStates(ctx, rc.ont); err != nil {
		return fmt.Errorf("list the findings: %w", err)
	}
	if rev := time.UnixMicro(int64(st.Rev)); st.Rev > 0 && rc.now.Sub(rev) < 24*time.Hour && rc.now.After(rev) {
		lagSeconds.Observe(rc.now.Sub(rev).Seconds())
	}
	return nil
}

// loadGoals parses the ontology's active goals; one that does not parse is left out of the run
// (a note in coverage), never an error that stops findings.
func (rc *runCtx) loadGoals(ctx context.Context) error {
	rows, err := rc.r.db.ListFoundryGoals(ctx, rc.ont, false)
	if err != nil {
		return fmt.Errorf("list the goals: %w", err)
	}
	rc.goalRows = map[findings.GoalID]*model.FoundryGoal{}
	for _, row := range rows {
		g, err := findings.ParseGoal(findings.GoalID(row.ID), row.OntologyID, row.Text, row.Kind, findings.GoalActive)
		if err != nil {
			rc.cov.Notes = append(rc.cov.Notes, noteOut{Family: string(model.FamilyGoalProgress), Identity: "goal|" + row.ID, Why: "the goal can't be read"})
			continue
		}
		if h, ok := g.Kind.(findings.Hunt); ok {
			h.Variants = nil // the hunter's variants are the store's JSON (huntstate.go)
			g.Kind = h
		}
		rc.goals = append(rc.goals, g)
		rc.goalRows[g.ID] = row
	}
	return nil
}
