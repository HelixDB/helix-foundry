package foundryfindingsworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/helixdb/helix-foundry/backend/ai"
	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Reasons the model half is paused or skipped, as the page and `agent_reason` say them.
const (
	reasonSwitchedOff   = "switched_off"
	reasonNoSignals     = "no_new_signals"
	reasonRanToday      = "ran_today"
	reasonNotConfigured = "not_configured"
	reasonProRequired   = "pro_required"
	reasonNoSwarm       = "not_in_this_build"
	reasonUnavailable   = "unavailable"
	reasonBudget        = "budget"
	reasonExcluded      = "excluded: "
	reasonReads         = "reads_stopped"
)

// agentState records what the model half did.
func (rc *runCtx) agentState(a model.FoundryFindingsAgent, reason string) {
	rc.agent, rc.agentReason = &a, reason
	rc.cov.Agent = &agentOut{State: string(a), Reason: reason}
}

// triggerNovelty is the novelty a signal needs to wake the swarm.
const triggerNovelty = 0.6

// swarm is phase D: the lens agents over the run's new signals and the model refuter over their
// candidates, once an ontology a day, while an AI provider that takes several calls at once is usable
// and the month's cap has room. With none, the phase is a clean skip: the insights, changes and leads
// of the run publish all the same.
func (rc *runCtx) swarm(ctx context.Context) error {
	r := rc.r
	switch {
	case !r.cfg.Agent.Enabled || !rc.settings.AgentEnabled:
		rc.agentState(model.FoundryFindingsAgentSkipped, reasonSwitchedOff)
		return nil
	}
	// At most one swarm run an ontology a day, whichever replica made it.
	ran, err := r.db.FoundryFindingAgentRanSince(ctx, rc.ont, rc.now.UTC().Truncate(24*time.Hour))
	if err != nil {
		return fmt.Errorf("find the swarm's last run: %w", err)
	}
	if ran {
		rc.agentState(model.FoundryFindingsAgentSkipped, reasonRanToday)
		return nil
	}
	var scored []Scored
	for _, it := range rc.verified {
		if it.signal != nil && it.v.Scores.Novelty >= triggerNovelty {
			scored = append(scored, Scored{Signal: *it.signal, Verdict: it.v})
		}
	}
	if len(scored) == 0 {
		rc.agentState(model.FoundryFindingsAgentSkipped, reasonNoSignals)
		return nil
	}
	resolved, ok := rc.resolveAI(ctx)
	if !ok {
		return nil
	}
	env, err := rc.env(resolved)
	if err != nil {
		return err
	}
	// From here the day's swarm is spent, whatever the run's end: its record says so.
	spent := model.FoundryFindingsAgentRan
	rc.agent = &spent
	out, err := r.swarm.Run(ctx, env, RunIn{Scored: scored, Goals: rc.goals})
	switch {
	case errors.Is(err, ErrStale):
		return ErrStale
	case err != nil:
		var re *ReadError
		if errors.As(err, &re) && (re.Why == ReadPaused || re.Why == ReadBusy) {
			return rc.stopFor(err)
		}
		rc.agentState(model.FoundryFindingsAgentPaused, reasonUnavailable)
		rc.cov.Notes = append(rc.cov.Notes, noteOut{Family: "agent", Why: "the model half failed: " + truncate(err.Error(), 120)})
		return nil
	}
	rc.usd = env.Ledger.(*spendLedger).Spent()
	rc.cov.Agent = &agentOut{State: string(model.FoundryFindingsAgentRan), Lenses: out.Lenses, Ended: out.Ended}
	logger := log.From(ctx)
	for _, l := range out.Ended {
		logger.Info("swarm lens ended", "lens", l.Lens, "stop", l.Stop, "calls", l.Calls, "reads", l.Reads, "invalid", l.Invalid, "flip_reads", l.FlipReads, "refused", l.Refused, "refusals", l.Refusal)
	}
	if out.Invalid > 0 {
		rc.cov.Notes = append(rc.cov.Notes, noteOut{Family: "agent", Why: fmt.Sprintf("%d reads the model wrote were refused as invalid", out.Invalid)})
	}
	a := model.FoundryFindingsAgentRan
	rc.agent = &a
	switch out.End {
	case "starved":
		rc.cov.Agent.Starved = out.Starved
		rc.agentReason = reasonBudget
	case "reads":
		rc.agentReason = reasonReads
	case "stale":
		return ErrStale
	}
	rc.cov.Agent.Reason = rc.agentReason
	for _, c := range out.Candidates {
		rc.addAudit(c)
	}
	// An agent finding of a detector's fingerprint attaches to that row (its claims are added) and never replaces
	// it; a stored detector row this run did not detect again is left as it is.
	detected := map[string]findings.Verified{}
	for _, it := range rc.verified {
		if _, ok := it.v.Candidate.Origin.(findings.FromDetector); !ok {
			continue
		}
		// Of twins the row put kept is the higher scoring (the first of equals): that is the one the agent joins.
		if twin, ok := detected[it.v.Fingerprint]; ok && twin.Scores.Value() >= it.v.Scores.Value() {
			continue
		}
		detected[it.v.Fingerprint] = it.v
	}
	storedDetector := map[string]bool{}
	for _, s := range rc.states {
		storedDetector[s.Fingerprint] = len(s.Identities) > 0
	}
	for _, v := range out.Verified {
		if base, ok := detected[v.Fingerprint]; ok {
			rc.attachTo(ctx, base, v, detected)
			continue
		}
		if storedDetector[v.Fingerprint] {
			rc.cov.Notes = append(rc.cov.Notes, noteOut{Family: "agent", Identity: v.Fingerprint, Why: "a detector's finding this run did not detect again: the agent's finding was not written"})
			continue
		}
		w, err := rc.writeOf(v, findings.Seen{Strength: findings.Opens{}, Magnitude: v.Candidate.Magnitude, Targets: v.Candidate.Targets})
		if err != nil {
			rc.cov.reject("too_large")
			continue
		}
		rc.put(w)
		rc.emitted[v.Fingerprint] = true
		rc.cnt.Verified++
	}
	return nil
}

// attachTo adds an agent finding's claims to the detector finding of its fingerprint (findings.Attach), which
// keeps its words, scores, origin and event; a finding that cannot join it is left out and said in the coverage.
func (rc *runCtx) attachTo(ctx context.Context, base, agent findings.Verified, detected map[string]findings.Verified) {
	old, ok := rc.writes[base.Fingerprint]
	if !ok {
		rc.cov.Notes = append(rc.cov.Notes, noteOut{Family: "agent", Identity: base.Fingerprint, Why: "a detector's finding with no write this run: the agent's claims were not added"})
		return
	}
	merged, err := findings.Attach(base, agent)
	if err == nil {
		var w store.FoundryFindingWrite
		if w, err = rc.writeOf(merged, old.Event); err == nil {
			rc.writes[base.Fingerprint] = w
			detected[base.Fingerprint] = merged
			log.From(ctx).Info("swarm finding attached", "fingerprint", base.Fingerprint, "claims", len(merged.Candidate.Proof.Claims)-len(base.Candidate.Proof.Claims))
			return
		}
	}
	rc.cov.Notes = append(rc.cov.Notes, noteOut{Family: "agent", Identity: base.Fingerprint, Why: "the agent's claims did not join the detector's finding: " + truncate(err.Error(), 120)})
}

// resolveAI is the workspace's usable provider; ok is false, with the model half paused for the reason, when
// there is none: not set up, a hosted workspace's own key off a plan that allows it, a server the swarm
// is not asked on, or a build without the model half.
func (rc *runCtx) resolveAI(ctx context.Context) (ai.Resolved, bool) {
	resolved, reason := rc.resolve(ctx)
	if reason != "" {
		rc.agentState(model.FoundryFindingsAgentPaused, reason)
		return resolved, false
	}
	return resolved, true
}

// resolve is the workspace's provider, or the reason there is none to ask.
func (rc *runCtx) resolve(ctx context.Context) (ai.Resolved, string) {
	resolved, err := rc.r.ai.Resolve(ctx, rc.ws)
	switch {
	case errors.Is(err, ai.ErrNotConfigured):
		return resolved, reasonNotConfigured
	case errors.Is(err, ai.ErrProRequired):
		return resolved, reasonProRequired
	case err != nil:
		return resolved, reasonUnavailable
	case rc.r.swarm == nil:
		return resolved, reasonNoSwarm
	}
	if err := rc.r.swarm.Allowed(resolved); err != nil {
		return resolved, reasonExcluded + err.Error()
	}
	return resolved, ""
}

// env is what the model half reaches the run through.
func (rc *runCtx) env(resolved ai.Resolved) (Env, error) {
	cap := rc.r.hostMonthlyMicros
	if rc.settings.MonthlyUSDMicros != nil {
		cap = *rc.settings.MonthlyUSDMicros
	}
	if rc.ledger == nil {
		rc.ledger = &spendLedger{db: rc.r.db, ws: rc.ws, ont: rc.ont, month: monthOf(rc.now), cap: cap}
	}
	if rc.notebook == nil {
		return Env{}, fmt.Errorf("the notebook is not loaded")
	}
	return Env{
		Resolved: resolved, Reader: recordingReader{rc}, Ledger: rc.ledger, Notebook: &notebookAdapter{rc: rc}, Gate: gateFunc(rc.gateWith),
		Scene: Scene{Stamp: rc.rd.stampAt(rc.asked), Schema: rc.schema, Tests: rc.tests, Plan: rc.plan, Names: rc.names, Syncs: rc.syncs, Goals: rc.goalMap(), Now: rc.now},
		Dry:   &dryRunner{rc: rc},
	}, nil
}

func (rc *runCtx) goalMap() map[findings.GoalID]findings.Goal {
	m := make(map[findings.GoalID]findings.Goal, len(rc.goals))
	for _, g := range rc.goals {
		m[g.ID] = g
	}
	return m
}

// gateFunc is a Gate of one function.
type gateFunc func(c findings.Candidate, forbidden findings.Forbidden) findings.Verdict

func (f gateFunc) Verify(c findings.Candidate, forbidden findings.Forbidden) findings.Verdict {
	return f(c, forbidden)
}

// gateWith gates c on the run with the tokens of every string the model was shown.
func (rc *runCtx) gateWith(c findings.Candidate, forbidden findings.Forbidden) findings.Verdict {
	run := rc.gateRun()
	run.Forbidden = forbidden
	c.Sources = rc.sourcesFor(c)
	return findings.Gate(c, run)
}

// notebookAdapter is the Notebook the model half sees: the run's notebook, so a registration counts against
// the same caps as the history tests'.
type notebookAdapter struct{ rc *runCtx }

func (a *notebookAdapter) Entries(ctx context.Context, goal *findings.GoalID) ([]NotebookEntry, error) {
	var out []NotebookEntry
	for _, h := range a.rc.notebook.nb.Hyps {
		if (h.GoalID == nil) != (goal == nil) || (goal != nil && *h.GoalID != *goal) {
			continue
		}
		e := NotebookEntry{Words: a.rc.hypWords(h)}
		switch h.State.(type) {
		case model.HypWatching:
			e.State = "watching"
		case model.HypEmerging:
			e.State = "emerging"
		case model.HypDropped:
			e.State = "dropped"
		default:
			continue
		}
		for _, l := range h.Evals {
			switch l.Outcome.(type) {
			case findings.Held:
				e.Held++
			case findings.FailedEval:
				e.Failed++
			}
		}
		out = append(out, e)
		if len(out) == 20 {
			break
		}
	}
	return out, nil
}

func (a *notebookAdapter) Register(ctx context.Context, h findings.Hypothesis) error {
	if h.Registered.At.IsZero() {
		h.Registered = findings.Registered{At: a.rc.now, Load: a.rc.state, Point: a.rc.asked}
	}
	return a.rc.register(a.rc.notebook, h)
}

// hypWords says a hypothesis in one sentence from what the store holds: names of the version, never a model's.
func (rc *runCtx) hypWords(h findings.Hypothesis) string {
	dir := func(d model.FindingDir) string {
		if d == model.DirUp {
			return "up"
		}
		return "down"
	}
	switch t := h.Test.(type) {
	case model.SeriesTrend:
		return fmt.Sprintf("%s keeps moving %s", rc.seriesLabel(t.Series), dir(t.Dir))
	case model.SeriesShift:
		return fmt.Sprintf("%s stays %s of its earlier level", rc.seriesLabel(t.Series), dir(t.Dir))
	case model.WatchTest:
		if spec, err := findings.ParseWatch(t); err == nil {
			return fmt.Sprintf("a pattern in %s.%s on records dated after %s", spec.Dated.Type, spec.Dated.Prop, h.Registered.Point)
		}
	}
	return "a pattern"
}

func (rc *runCtx) seriesLabel(id string) string {
	if row, ok := rc.seriesRow(id); ok {
		if row.Point != "" {
			return strings.TrimSpace(row.Identity + " (" + row.Point + ")")
		}
		return row.Identity
	}
	return "a series"
}

// recordingReader is the Reader the model half reads through: what it reads is recorded with the run's code-made
// reads (so the gate finds a refuter's replay among them) and its entity names are learned.
type recordingReader struct{ rc *runCtx }

func (r recordingReader) Read(ctx context.Context, items []json.RawMessage) (Reply, error) {
	reply, err := r.rc.rd.Read(ctx, items)
	if err != nil {
		return reply, err
	}
	if !reply.Overlapped {
		for i, o := range reply.Outcomes {
			if a, ok := o.(findings.Answered); ok {
				r.rc.remember(items[i], a.Answer)
				r.rc.names.learn(a.Answer)
			}
		}
	}
	return reply, nil
}
