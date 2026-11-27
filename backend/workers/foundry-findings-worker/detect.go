package foundryfindingsworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// gateRun is what the gate and the re-check know of the run: its load, this run's code-made reads
// and the stored baselines they are compared with, the goals, the syncs and what is dismissed.
func (rc *runCtx) gateRun() findings.Run {
	goals := make(map[findings.GoalID]findings.Goal, len(rc.goals))
	for _, g := range rc.goals {
		goals[g.ID] = g
	}
	dismissed := map[string]model.FindingDismissed{}
	priors := map[string]findings.Prior{}
	for _, s := range rc.states {
		switch st := s.Status.(type) {
		case model.FindingDismissed:
			dismissed[s.Fingerprint] = st
		default:
			priors[s.Fingerprint] = findings.Prior{Magnitude: s.Magnitude}
		}
	}
	return findings.Run{
		LoadID: rc.state.LoadID, VersionID: rc.load.VersionID, State: rc.state, AskedOn: rc.asked, Tests: rc.tests,
		Answers: rc.answers, Replay: rc.replay, Stored: rc.stored, History: map[string]json.RawMessage{}, Goals: goals,
		Fills: rc.plan.Fills, Syncs: rc.syncs, Dismissed: dismissed, Priors: priors, Names: rc.names, Schema: rc.schema,
	}
}

// sourcesFor are the sources that fill the types a candidate reads, with their last sync: what its
// confidence discounts a stale source by. A source with no sync of its own (documents) is left out.
func (rc *runCtx) sourcesFor(c findings.Candidate) []findings.SourceSync {
	seen := map[string]bool{}
	var out []findings.SourceSync
	for _, ev := range c.Proof.Evidence {
		for _, ty := range readTypes(ev.Read) {
			for _, src := range rc.plan.Fills[ty] {
				if d, ok := rc.syncs[src]; ok && !seen[src] {
					seen[src] = true
					out = append(out, findings.SourceSync{ID: src, Synced: d})
				}
			}
		}
	}
	slices.SortFunc(out, func(a, b findings.SourceSync) int { return compareStrings(a.ID, b.ID) })
	return out
}

func compareStrings(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// readTypes are the types a query read starts at and steps to.
func readTypes(read json.RawMessage) []string {
	var r struct {
		Query struct {
			Start struct {
				Type string `json:"type"`
			} `json:"start"`
			Steps []struct {
				To string `json:"to"`
			} `json:"steps"`
		} `json:"query"`
	}
	if json.Unmarshal(read, &r) != nil {
		return nil
	}
	var out []string
	if r.Query.Start.Type != "" {
		out = append(out, r.Query.Start.Type)
	}
	for _, s := range r.Query.Steps {
		if s.To != "" {
			out = append(out, s.To)
		}
	}
	return out
}

// detect is phase C: the detectors over this run's measures and their baselines, each signal's
// candidate enriched with the provenance and why reads the detectors leave to the worker, then
// gated; the notebook's step; and the re-check of the detector findings, which needs the signals.
func (rc *runCtx) detect(ctx context.Context) error {
	var err error
	if rc.schema, err = schemaOf(rc.load.OntologyTOML, rc.plan.Fills); err != nil {
		return err
	}
	histories := rc.histories
	in := findings.DetectIn{
		Run: rc.gateRun(), Plan: rc.plan, PlanRead: rc.planRead, PlanAnswer: rc.planAnswer, Goals: rc.goals, Cur: rc.cur, Base: rc.base,
		Open: rc.open, Changed: rc.changed, Histories: histories, Unchecked: rc.unchecked,
	}
	out := findings.Detect(in)
	rc.tests = out.Tests
	rc.cnt.Signals = len(out.Signals)
	rc.departures = out.Departures
	if err := rc.recordBuckets(ctx, out.Buckets); err != nil {
		return err
	}
	for _, n := range out.Notes {
		rc.cov.Notes = append(rc.cov.Notes, noteOut{Family: string(n.Family), Identity: n.Identity, Why: n.Why})
	}
	run := rc.gateRun()
	enriched := 0
	for i := range out.Signals {
		s := out.Signals[i]
		c := s.Candidate()
		c.Sources = rc.sourcesFor(c)
		if enriched < maxEnriched {
			if err := rc.enrich(ctx, &c); err != nil {
				return err
			}
			enriched++
		}
		rc.gated(c, s.Strength, run, "detector:"+string(s.Family), &out.Signals[i])
	}
	n, err := rc.loadNotebook(ctx)
	if err != nil {
		return err
	}
	rc.notebook = n
	if err := rc.notebookStep(ctx, n, run); err != nil {
		return err
	}
	if err := rc.detectorChecks(ctx); err != nil {
		return err
	}
	return nil
}

// maxEnriched bounds how many candidates of a run get their provenance and why reads: each costs up
// to six reads, and the ones left without publish with their evidence alone.
const maxEnriched = 30

// gated runs a candidate through the gate and, if it passes, records it to publish; a rejection is
// counted in coverage and kept for audit. It reports the verdict.
func (rc *runCtx) gated(c findings.Candidate, strength findings.Strength, run findings.Run, lens string, from ...*findings.Signal) (findings.Verified, bool) {
	switch v := findings.Gate(c, run).(type) {
	case findings.Verified:
		rc.cnt.Verified++
		w, err := rc.writeOf(v, findings.Seen{Strength: strength, Magnitude: c.Magnitude, Targets: c.Targets, SuccessOn: leadSuccessOn(c)})
		if err != nil {
			rc.cov.reject("too_large")
			rc.audit(lens, "rejected", "too_large", err.Error(), nil)
			return v, false
		}
		rc.put(w)
		rc.emitted[v.Fingerprint] = true
		item := verifiedItem{v: v, strength: strength}
		if len(from) > 0 {
			item.signal = from[0]
		}
		rc.verified = append(rc.verified, item)
		rc.audit(lens, "verified", "", "", &v.Fingerprint)
		return v, true
	case findings.Rejected:
		rc.lastReason = string(v.Reason)
		rc.cnt.Rejected++
		rc.cov.reject(v.Reason)
		rc.audit(lens, rejectionVerdict(v.Reason), string(v.Reason), v.Detail, nil)
		return findings.Verified{}, false
	}
	return findings.Verified{}, false
}

// verifiedItem is a verified candidate and the strength it was detected at.
type verifiedItem struct {
	v        findings.Verified
	strength findings.Strength
	// signal is the detector signal it came from, which the swarm routes by.
	signal *findings.Signal
}

func rejectionVerdict(r findings.Reason) string {
	switch r {
	case findings.Excluded:
		return "excluded"
	case findings.RefutedBy:
		return "refuted"
	}
	return "rejected"
}

// leadSuccessOn is a lead's latest success date, which a dismissed lead reopens on; nil for a lead
// with no success and for anything that is no lead.
func leadSuccessOn(c findings.Candidate) *findings.Day {
	lead, ok := c.Body.(findings.Lead)
	if !ok || lead.Success == nil {
		return nil
	}
	cl, ok := c.Proof.ClaimByID(*lead.Success)
	if !ok {
		return nil
	}
	cmp, ok := cl.(findings.Compare)
	if !ok {
		return nil
	}
	v, err := findings.Resolve(cmp.L, c.Proof.Evidence)
	if err != nil {
		return nil
	}
	if p, ok := v.(findings.Period); ok {
		return &p.End
	}
	return nil
}

// audit keeps what the gate made of a candidate (foundry_finding_candidates, pruned with its run):
// who raised it, the verdict and why, never its proof or answers.
func (rc *runCtx) audit(lens, verdict, reason, detail string, fingerprint *string) {
	if len(rc.candidates) >= maxCandidates {
		return
	}
	j := map[string]any{"reason": reason, "detail": truncate(detail, 300)}
	if fingerprint != nil {
		j["fingerprint"] = *fingerprint
	}
	rc.candidates = append(rc.candidates, model.FoundryFindingsCandidate{
		RunID: rc.run.ID, OntologyID: rc.ont, Seq: uint32(len(rc.candidates)), Lens: lens, Verdict: verdict, Reason: reason, JSON: jsonOf(j),
	})
}

// addAudit keeps a candidate row another phase made (the swarm's), numbered after this run's.
func (rc *runCtx) addAudit(c model.FoundryFindingsCandidate) {
	if len(rc.candidates) >= maxCandidates {
		return
	}
	c.RunID, c.OntologyID, c.Seq = rc.run.ID, rc.ont, uint32(len(rc.candidates))
	rc.candidates = append(rc.candidates, c)
}

// maxCandidates bounds the audit rows of a run.
const maxCandidates = 500

// notebookStep is the notebook's part of a run (history tests only read MySQL): register the drifts
// found, give each series hypothesis its look when a checkpoint is due, evaluate Watch hypotheses,
// promote those that held to emerging candidates through the gate, and re-check the emerging findings.
func (rc *runCtx) notebookStep(ctx context.Context, n *notebook, run findings.Run) error {
	if err := rc.registerDrifts(n); err != nil {
		return err
	}
	for _, h := range rc.stepSeries(n) {
		rc.promoteSeries(n, h, run)
	}
	watches, err := rc.watchEvals(ctx, n)
	if err != nil {
		return err
	}
	for _, w := range watches {
		rc.promoteWatch(ctx, n, w, run)
	}
	rc.emergingChecks(n, run)
	return nil
}

// promoteSeries makes a held series hypothesis' emerging candidate: the history evidence and a live
// replay of the measure behind the series.
func (rc *runCtx) promoteSeries(n *notebook, h findings.Hypothesis, run findings.Run) {
	id := testSeries(h.Test)
	hist := rc.histories[id]
	row, ok := rc.seriesRow(id)
	if !ok {
		return
	}
	m, ok := rc.measureOf(row.Identity)
	if !ok {
		rc.cov.Notes = append(rc.cov.Notes, noteOut{Family: string(row.Family), Identity: row.Identity, Why: "its measure was not read this run, so it is not promoted yet"})
		n.keepWatching(h)
		return
	}
	c, err := findings.Promote(findings.PromoteIn{Hyp: h, SeriesID: id, Point: row.Point, History: hist, Measure: m, Names: rc.names, Run: run})
	if err != nil {
		rc.cov.Notes = append(rc.cov.Notes, noteOut{Family: string(row.Family), Identity: row.Identity, Why: "the pattern holds, but it can't be shown: " + err.Error()})
		n.keepWatching(h)
		return
	}
	c.Sources = rc.sourcesFor(c)
	runWith := run
	runWith.History = map[string]json.RawMessage{id: findings.HistoryAnswer(id, hist)}
	v, ok := rc.gated(c, findings.Opens{}, runWith, "emerging")
	if !ok {
		n.keepWatching(h)
		return
	}
	rc.cnt.Emerging++
	rc.cov.nb("promoted")
	n.changed[h.Fingerprint] = h.Promoted(v.Fingerprint, rc.now)
	n.nb = n.nb.Replace(n.changed[h.Fingerprint])
}

// refuteWatch hands an agent's emerging candidate to the model refuter: its Refute and the reads it made. A failure of
// any kind leaves the candidate as it was, since a model may only reject.
func (rc *runCtx) refuteWatch(ctx context.Context, c findings.Candidate) findings.Candidate {
	if !rc.r.cfg.Agent.Enabled || !rc.settings.AgentEnabled || rc.notebook == nil {
		return c
	}
	resolved, reason := rc.resolve(ctx)
	if reason != "" {
		return c
	}
	env, err := rc.env(resolved)
	if err != nil {
		return c
	}
	out, err := rc.r.swarm.RefuteCandidate(ctx, env, RefuteCandidateIn{Candidate: c})
	rc.usd = env.Ledger.(*spendLedger).Spent()
	if err != nil || out.Outcome == nil {
		return c
	}
	c.Refute, c.Context = out.Outcome, append(slices.Clone(c.Context), out.Items...)
	return c
}

// keepWatching puts a hypothesis back to watching after a promotion that could not be made: the next
// run looks again (its look stays in its ring).
func (n *notebook) keepWatching(h findings.Hypothesis) {
	h.State = model.HypWatching{}
	n.changed[h.Fingerprint] = h
	n.nb = n.nb.Replace(h)
}

func (rc *runCtx) seriesRow(id string) (model.FoundryFindingsSeries, bool) {
	i := slices.IndexFunc(rc.series, func(r model.FoundryFindingsSeries) bool { return r.ID == id })
	if i < 0 {
		return model.FoundryFindingsSeries{}, false
	}
	return rc.series[i], true
}

// measureOf is this run's usable measure of an identity.
func (rc *runCtx) measureOf(identity string) (findings.Measure, bool) {
	keys := make([]string, 0, len(rc.cur))
	for k := range rc.cur {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if m := rc.cur[k]; m.Identity == identity {
			if _, ok := m.Usable(); ok {
				return m, true
			}
		}
	}
	return findings.Measure{}, false
}

// promoteWatch makes a held Watch's emerging candidate over its latest held evidence.
func (rc *runCtx) promoteWatch(ctx context.Context, n *notebook, w promotedWatch, run findings.Run) {
	loads := uint16(0)
	for _, l := range w.h.Evals {
		if _, held := l.Outcome.(findings.Held); held {
			loads++
		}
	}
	c, err := findings.WatchCandidate(w.h, w.spec, w.evidence, model.FamilyTrend, loads)
	if err != nil {
		n.keepWatching(w.h)
		return
	}
	c.Sources = rc.sourcesFor(c)
	// "then the full gate, refuter included": the model refuter looks at it once the gate's other steps pass, and a
	// refutation code verifies drops it; with no usable model, or no room for it, it publishes as it is.
	if _, passes := findings.Gate(c, run).(findings.Verified); passes {
		c = rc.refuteWatch(ctx, c)
	}
	v, ok := rc.gated(c, findings.Opens{}, run, "emerging:watch")
	if !ok {
		n.keepWatching(w.h)
		return
	}
	rc.cnt.Emerging++
	rc.cov.nb("promoted")
	n.changed[w.h.Fingerprint] = w.h.Promoted(v.Fingerprint, rc.now)
	n.nb = n.nb.Replace(n.changed[w.h.Fingerprint])
}

// emergingChecks re-tests the promoted series hypotheses on all their new points: one that still holds
// is seen again (its finding re-published with the history now), one that faded goes stale and its
// hypothesis is dropped; a series whose basis was reset is not measurable any more.
func (rc *runCtx) emergingChecks(n *notebook, run findings.Run) {
	for _, h := range slices.Clone(n.nb.Hyps) {
		em, ok := h.State.(model.HypEmerging)
		if !ok || testSeries(h.Test) == "" {
			continue
		}
		id := testSeries(h.Test)
		hist, have := rc.histories[id]
		fp, err := emergingFingerprint(h)
		if err != nil {
			continue
		}
		_ = em
		reset := rc.seriesReset[id] || !have
		res, drop := findings.EmergingCheck(h, hist, reset)
		if drop != nil {
			rc.lose(fp, lostReason(res.Event))
			next := h.Dropped(*drop, rc.now)
			n.changed[h.Fingerprint] = next
			n.nb = n.nb.Replace(next)
			rc.cov.nb("dropped")
			continue
		}
		row, ok := rc.seriesRow(id)
		if !ok {
			continue
		}
		m, ok := rc.measureOf(row.Identity)
		if !ok {
			continue // not measured this run: no event, the finding is not re-published
		}
		c, err := findings.Promote(findings.PromoteIn{Hyp: h, SeriesID: id, Point: row.Point, History: hist, Measure: m, Names: rc.names, Run: run})
		if err != nil {
			continue
		}
		c.Sources = rc.sourcesFor(c)
		runWith := run
		runWith.History = map[string]json.RawMessage{id: findings.HistoryAnswer(id, hist)}
		rc.gated(c, findings.Opens{}, runWith, "emerging")
	}
}

// lostReason is the reason of a Lost event.
func lostReason(ev findings.Event) model.FindingStaleReason {
	if l, ok := ev.(findings.Lost); ok {
		return l.Reason
	}
	return model.StaleNotRefound{}
}

var errNotReplayed = errors.New("the read was not made")

// replay re-issues a read on the run's load as of asked, for the gate and for re-checks of agent findings: an answer made
// this run is served from memory, so the gate and the re-check never read twice.
func (rc *runCtx) replay(read json.RawMessage, asked findings.Day) (json.RawMessage, error) {
	key, err := findings.ReadKey(read)
	if err != nil {
		return nil, err
	}
	if asked == rc.asked {
		if a, ok := rc.answers[key]; ok {
			return a, nil
		}
	}
	if rc.replayCtx == nil {
		return nil, errNotReplayed
	}
	out, err := rc.replayAt(rc.replayCtx, read, asked)
	if err != nil {
		return nil, fmt.Errorf("replay: %w", err)
	}
	if asked == rc.asked {
		rc.answers[key] = out
	}
	return out, nil
}

// replayAt reads one read at a day: now or the day a proof was made on.
func (rc *runCtx) replayAt(ctx context.Context, read json.RawMessage, asked findings.Day) (json.RawMessage, error) {
	reply, err := rc.rd.ReadAt(ctx, []json.RawMessage{read}, asked)
	switch {
	case err != nil:
		return nil, err
	case reply.Overlapped:
		return nil, ErrStale
	}
	a, ok := reply.Outcomes[0].(findings.Answered)
	if !ok {
		return nil, fmt.Errorf("the read failed: %v", reply.Outcomes[0])
	}
	rc.names.learn(a.Answer)
	return a.Answer, nil
}
