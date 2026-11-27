package foundryfindingsworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// MaxWatchEvals and MaxWatchItems bound the `Watch` evaluations of a run.
const (
	MaxWatchEvals = 20
	MaxWatchItems = 100
)

// evalJSON is one look of a hypothesis as foundry_finding_hypotheses.evals keeps it.
type evalJSON struct {
	Day        string  `json:"day"`
	LoadID     string  `json:"load"`
	LoadRev    uint64  `json:"rev"`
	Kind       string  `json:"outcome"`
	P          float64 `json:"p,omitempty"`
	Futile     bool    `json:"futile,omitempty"`
	Skip       string  `json:"skip,omitempty"`
	Checkpoint bool    `json:"checkpoint,omitempty"`
}

func encEvals(evals []findings.Look) json.RawMessage {
	out := make([]evalJSON, len(evals))
	for i, l := range evals {
		e := evalJSON{Day: l.Day.String(), LoadID: l.Load.LoadID, LoadRev: l.Load.Rev, Checkpoint: l.Checkpoint}
		switch o := l.Outcome.(type) {
		case findings.Held:
			e.Kind, e.P = "held", o.P
		case findings.FailedEval:
			e.Kind, e.P, e.Futile = "failed", o.P, o.Futile
		case findings.NotMeasured:
			e.Kind = "unmeasured"
			if o.Skip != nil {
				e.Skip = o.Skip.Code()
			}
		}
		out[i] = e
	}
	return jsonOf(out)
}

func decEvals(raw json.RawMessage) ([]findings.Look, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var in []evalJSON
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, fmt.Errorf("evals: %w", err)
	}
	out := make([]findings.Look, len(in))
	for i, e := range in {
		day, err := findings.ParseDay(e.Day)
		if err != nil {
			return nil, fmt.Errorf("eval %d: %w", i, err)
		}
		l := findings.Look{Day: day, Load: findings.LoadState{LoadID: e.LoadID, Rev: e.LoadRev}, Checkpoint: e.Checkpoint}
		switch e.Kind {
		case "held":
			l.Outcome = findings.Held{P: e.P}
		case "failed":
			l.Outcome = findings.FailedEval{P: e.P, Futile: e.Futile}
		case "unmeasured":
			l.Outcome = findings.NotMeasured{Skip: skipFromCode(e.Skip)}
		default:
			return nil, fmt.Errorf("eval %d: outcome %q", i, e.Kind)
		}
		out[i] = l
	}
	return out, nil
}

// skipFromCode is a skip as its code names it, which is all a stored look keeps.
func skipFromCode(code string) model.FindingSkip {
	switch code {
	case "too_broad":
		return model.SkipTooBroad{}
	case "throttled":
		return model.SkipThrottled{}
	case "contended":
		return model.SkipContended{}
	case "busy":
		return model.SkipBusy{}
	case "overlapped":
		return model.SkipOverlapped{}
	case "budget":
		return model.SkipBudget{}
	case "not_planned":
		return model.SkipNotPlanned{}
	}
	return model.SkipFailed{ReadCode: code}
}

// testSeries is the series a series hypothesis tests, "" for a Watch.
func testSeries(t model.HypTest) string {
	switch t := t.(type) {
	case model.SeriesTrend:
		return t.Series
	case model.SeriesShift:
		return t.Series
	}
	return ""
}

// hypFromRow reads a stored hypothesis.
func hypFromRow(row model.FoundryFindingsHypothesis) (findings.Hypothesis, error) {
	h := findings.Hypothesis{
		Fingerprint: row.Fingerprint, Test: row.Test, State: row.State, Score: row.Score,
		Registered: findings.Registered{At: row.RegisteredAt, Load: findings.LoadState{LoadID: row.RegisteredLoadID, Rev: row.RegisteredLoadRev}, Point: findings.DayOf(row.RegisteredPoint)},
	}
	if row.GoalID != nil {
		g := findings.GoalID(*row.GoalID)
		h.GoalID = &g
	}
	switch row.Origin {
	case "detector":
		h.Origin = findings.HypDetector{}
	case "lens":
		h.Origin = findings.HypLens{Lens: row.Lens}
	case "hunter":
		if row.GoalID == nil {
			return h, errors.New("a hunter's hypothesis has a goal")
		}
		h.Origin = findings.HypHunter{GoalID: findings.GoalID(*row.GoalID)}
	default:
		return h, fmt.Errorf("hypothesis origin %q", row.Origin)
	}
	var err error
	if h.Evals, err = decEvals(row.Evals); err != nil {
		return h, err
	}
	for _, l := range h.Evals {
		if l.Checkpoint {
			h.Taken++
		}
	}
	return h, nil
}

// rowFromHyp is a hypothesis as the store writes it, keeping prior's documents.
func rowFromHyp(h findings.Hypothesis, prior *model.FoundryFindingsHypothesis, now time.Time) model.FoundryFindingsHypothesis {
	row := model.FoundryFindingsHypothesis{
		Fingerprint: h.Fingerprint, Test: h.Test, SeriesID: testSeries(h.Test), State: h.State, Score: h.Score,
		RegisteredAt: h.Registered.At, RegisteredPoint: h.Registered.Point.Time(), RegisteredLoadID: h.Registered.Load.LoadID, RegisteredLoadRev: h.Registered.Load.Rev,
		Evals: encEvals(h.Evals),
	}
	if prior != nil {
		row.QuotedDocs = prior.QuotedDocs
	}
	if h.GoalID != nil {
		g := string(*h.GoalID)
		row.GoalID = &g
	}
	switch o := h.Origin.(type) {
	case findings.HypDetector:
		row.Origin = "detector"
	case findings.HypLens:
		row.Origin, row.Lens = "lens", o.Lens
	case findings.HypHunter:
		row.Origin = "hunter"
		g := string(o.GoalID)
		row.GoalID = &g
	}
	if len(h.Evals) > 0 {
		last := h.Evals[len(h.Evals)-1].Day.Time()
		row.LastEvalAt = &last
	}
	return row
}

// emergingFingerprint is the fingerprint of the finding a hypothesis promotes to: a series test's is the
// notebook's own key, a Watch's rests on the hypothesis' fingerprint.
func emergingFingerprint(h findings.Hypothesis) (string, error) {
	dir := model.DirUp
	signals := []findings.SignalID{findings.SignalID(h.Fingerprint)}
	switch t := h.Test.(type) {
	case model.SeriesTrend:
		dir, signals = t.Dir, []findings.SignalID{findings.SignalID(t.Series)}
	case model.SeriesShift:
		dir, signals = t.Dir, []findings.SignalID{findings.SignalID(t.Series)}
	}
	c := findings.Candidate{Body: findings.Emerging{}, Signals: signals, Dir: dir}
	if h.GoalID != nil {
		c.Goal = *h.GoalID
	}
	return findings.Fingerprint(c)
}

// notebook is the run's view of the hypothesis notebook: its hypotheses, what the run changed, and the
// stored rows they came from.
type notebook struct {
	nb      findings.Notebook
	prior   map[string]model.FoundryFindingsHypothesis
	changed map[string]findings.Hypothesis
}

func (rc *runCtx) loadNotebook(ctx context.Context) (*notebook, error) {
	rows, err := rc.r.db.ListFoundryFindingHypotheses(ctx, rc.ont)
	if err != nil {
		return nil, fmt.Errorf("list the notebook: %w", err)
	}
	n := &notebook{prior: map[string]model.FoundryFindingsHypothesis{}, changed: map[string]findings.Hypothesis{}}
	for _, row := range rows {
		h, err := hypFromRow(row)
		if err != nil {
			rc.cov.Notes = append(rc.cov.Notes, noteOut{Family: string(model.FamilyTrend), Identity: row.Fingerprint, Why: "a hypothesis can't be read"})
			continue
		}
		n.nb.Hyps = append(n.nb.Hyps, h)
		n.prior[row.Fingerprint] = row
	}
	return n, nil
}

// register adds h and returns the notebook's refusal, if any (ErrFull, ErrDismissed, ErrExists, ErrUnpowered):
// none is an error of the run.
func (rc *runCtx) register(n *notebook, h findings.Hypothesis) error {
	next, err := n.nb.Register(h, rc.now)
	if err != nil {
		rc.cov.nb("refused")
		if errors.Is(err, findings.ErrFull) {
			rc.cov.Notes = append(rc.cov.Notes, noteOut{Family: string(model.FamilyTrend), Identity: h.Fingerprint, Why: "notebook full"})
		}
		return err
	}
	// Register may crowd one out or register a dropped one again: take every hypothesis that differs.
	for _, x := range next.Hyps {
		old, had := n.priorState(x.Fingerprint)
		if x.Fingerprint == h.Fingerprint || !had || old != x.State {
			n.changed[x.Fingerprint] = x
		}
	}
	n.nb = next
	if rc.newHyps == nil {
		rc.newHyps = map[string]bool{}
	}
	if _, had := n.prior[h.Fingerprint]; !had {
		rc.newHyps[h.Fingerprint] = true
	}
	rc.cov.nb("registered")
	return nil
}

// priorState is the state a hypothesis had when the run began.
func (n *notebook) priorState(fp string) (model.HypState, bool) {
	row, ok := n.prior[fp]
	return row.State, ok
}

// tracks are the stored series as findings.Tracks.
func (rc *runCtx) tracks() []findings.Track {
	var out []findings.Track
	for _, row := range rc.series {
		h, ok := rc.histories[row.ID]
		if !ok {
			continue
		}
		t := findings.Track{
			Identity: row.Identity, Point: row.Point, Family: row.Family, Unit: seriesUnit(row.Unit), Basis: row.Basis, History: h,
			LastLoad: findings.LoadState{LoadID: row.LastLoadID, Rev: row.LastLoadRev},
		}
		if row.ResetAt != nil {
			d := findings.DayOf(*row.ResetAt)
			t.ResetAt = &d
		}
		if row.UnplannedSince != nil {
			d := findings.DayOf(*row.UnplannedSince)
			t.UnplannedSince = &d
		}
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID() < out[j].ID() })
	return out
}

// registerDrifts tests the stored series' history (no Helix reads) and registers the hypotheses it finds:
// Benjamini–Hochberg over the series tested this run, at most two, none for an identity with an open
// change or insight.
func (rc *runCtx) registerDrifts(n *notebook) error {
	var tested []findings.Tested
	last := map[string]findings.Day{}
	for _, t := range rc.tracks() {
		if t.UnplannedSince != nil || rc.seriesReset[t.ID()] || t.Point == findings.BucketSeriesPoint {
			continue // a long series' buckets are tested for a departure, not for drift
		}
		tt, err := t.Tested(rc.asked)
		if err != nil {
			continue // too short, or too few days: not tested yet
		}
		tested = append(tested, tt)
		if p, ok := t.History.Last(); ok {
			last[tt.Series] = p.Day
		}
	}
	// A long series' newest buckets that left their season join the same family: one Benjamini–Hochberg over
	// everything the run tested, at most two registered.
	for _, dep := range rc.departures {
		h, ok := rc.histories[dep.Series]
		if !ok {
			continue
		}
		if p, ok := h.Last(); ok {
			last[dep.Series] = p.Day
			tested = append(tested, dep)
		}
	}
	regs, err := findings.Register(tested, rc.open)
	if err != nil {
		return fmt.Errorf("register drifts: %w", err)
	}
	for _, reg := range regs {
		h := findings.Hypothesis{
			Origin: findings.HypDetector{}, Test: reg.Test, Score: reg.Effect,
			Registered: findings.Registered{At: rc.now, Load: rc.state, Point: last[reg.Series]},
		}
		fp, err := emergingFingerprint(h)
		if err != nil {
			return err
		}
		h.Fingerprint = fp
		_ = rc.register(n, h)
	}
	return nil
}

// stepSeries gives each watching series hypothesis its look when a checkpoint is due, and returns
// those that held and so promote.
func (rc *runCtx) stepSeries(n *notebook) (promote []findings.Hypothesis) {
	for _, h := range n.nb.Watching() {
		id := testSeries(h.Test)
		if id == "" {
			continue
		}
		hist, ok := rc.histories[id]
		if !ok {
			continue
		}
		if _, due := h.NextLook(hist, rc.asked); !due {
			continue
		}
		look, err := h.SeriesLook(hist, rc.asked, rc.state)
		if err != nil {
			rc.cov.Notes = append(rc.cov.Notes, noteOut{Family: string(model.FamilyTrend), Identity: h.Fingerprint, Why: "a look failed: " + err.Error()})
			continue
		}
		next, ev := findings.Step(h, look, rc.now)
		n.nb = n.nb.Replace(next)
		n.changed[next.Fingerprint] = next
		switch ev := ev.(type) {
		case findings.StepPromote:
			promote = append(promote, next)
		case findings.StepDrop:
			rc.cov.nb("dropped")
			_ = ev
		}
	}
	return promote
}

// watchEvals evaluates the watching `Watch` hypotheses oldest first: at most MaxWatchEvals of them and
// MaxWatchItems read items a run, each over records dated after its registration. Those that promote
// are returned with their latest held evidence.
func (rc *runCtx) watchEvals(ctx context.Context, n *notebook) (promote []promotedWatch, err error) {
	items := 0
	evals := 0
	for _, h := range n.nb.Watching() {
		w, ok := h.Test.(model.WatchTest)
		if !ok {
			continue
		}
		if evals >= MaxWatchEvals || items >= MaxWatchItems {
			break
		}
		spec, perr := findings.ParseWatch(w)
		if perr != nil {
			n.nb = n.nb.Replace(h.Dropped(model.DropRejected, rc.now))
			n.changed[h.Fingerprint] = n.nb.Hyps[slices.IndexFunc(n.nb.Hyps, func(x findings.Hypothesis) bool { return x.Fingerprint == h.Fingerprint })]
			rc.cov.nb("dropped")
			continue
		}
		reads := make([]json.RawMessage, len(spec.Reads))
		for i, r := range spec.Reads {
			if findings.VerifyRestricted(r, spec.Dated, h.Registered.Point) != nil {
				if reads[i], perr = findings.Restrict(r, spec.Dated, h.Registered.Point); perr != nil {
					break
				}
				continue
			}
			reads[i] = r
		}
		if perr != nil || items+len(reads) > MaxWatchItems {
			continue
		}
		evals++
		items += len(reads)
		look, evidence := rc.watchLook(ctx, h, spec, reads)
		if look.Outcome == nil {
			return promote, ErrStale
		}
		next, ev := findings.Step(h, look, rc.now)
		n.nb = n.nb.Replace(next)
		n.changed[next.Fingerprint] = next
		switch ev.(type) {
		case findings.StepPromote:
			promote = append(promote, promotedWatch{next, spec, evidence})
		case findings.StepDrop:
			rc.cov.nb("dropped")
		}
	}
	return promote, nil
}

type promotedWatch struct {
	h        findings.Hypothesis
	spec     findings.WatchSpec
	evidence []findings.Evidence
}

// watchLook reads a Watch's restricted reads and judges its claims: held when every claim holds on them,
// failed when one does not, not measured when a read could not be made. A look with no outcome means the
// load changed under it.
func (rc *runCtx) watchLook(ctx context.Context, h findings.Hypothesis, spec findings.WatchSpec, reads []json.RawMessage) (findings.Look, []findings.Evidence) {
	look := findings.Look{Day: rc.asked, Load: rc.state}
	var outcomes []findings.Outcome
	var stamp findings.Stamp
	for batch := range slices.Chunk(reads, findings.MaxStoreBatch) {
		reply, err := rc.rd.Read(ctx, batch)
		var re *ReadError
		switch {
		case errors.Is(err, ErrStale):
			return findings.Look{}, nil
		case errors.As(err, &re):
			look.Outcome = findings.NotMeasured{Skip: skipOf(re.Why)}
			return look, nil
		case err != nil:
			look.Outcome = findings.NotMeasured{Skip: model.SkipFailed{ReadCode: "error"}}
			return look, nil
		case reply.Overlapped:
			look.Outcome = findings.NotMeasured{Skip: model.SkipOverlapped{}}
			return look, nil
		}
		stamp = reply.Stamp
		outcomes = append(outcomes, reply.Outcomes...)
	}
	pointers := refPointers(h.Test)
	evidence := make([]findings.Evidence, 0, len(reads))
	for i, o := range outcomes {
		a, ok := o.(findings.Answered)
		if !ok {
			f := o.(findings.Failed)
			look.Outcome = findings.NotMeasured{Skip: f.Skip()}
			return look, nil
		}
		id := findings.EvidenceID(fmt.Sprintf("w%d", i+1))
		ev, err := findings.NewEvidence(id, reads[i], findings.AtLive{Stamp: stamp}, a.Answer, pointers[id]...)
		if err != nil {
			look.Outcome = findings.NotMeasured{Skip: model.SkipFailed{ReadCode: "answer"}}
			return look, nil
		}
		ev.Unfilled = a.Unfilled
		evidence = append(evidence, ev)
		rc.remember(reads[i], a.Answer)
		rc.names.learn(a.Answer)
	}
	for _, c := range spec.Claims {
		res, err := findings.Eval(c.V, evidence)
		if err != nil || !res.Holds {
			look.Outcome = findings.FailedEval{}
			return look, evidence
		}
	}
	look.Outcome = findings.Held{}
	return look, evidence
}

// refPointers are the answer pointers a Watch's claims and text read, by the evidence they name: a Watch's reads are
// evidence w1, w2 … in order, and each is resolved at exactly the pointers the claims take values from.
func refPointers(t model.HypTest) map[findings.EvidenceID][]string {
	out := map[findings.EvidenceID][]string{}
	w, ok := t.(model.WatchTest)
	if !ok {
		return out
	}
	var doc any
	if json.Unmarshal(w.Spec, &doc) != nil {
		return out
	}
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			if v["k"] == "ref" {
				e, _ := v["e"].(string)
				p, _ := v["p"].(string)
				if e != "" && p != "" && !slices.Contains(out[findings.EvidenceID(e)], p) {
					out[findings.EvidenceID(e)] = append(out[findings.EvidenceID(e)], p)
				}
			}
			for _, x := range v {
				walk(x)
			}
		case []any:
			for _, x := range v {
				walk(x)
			}
		}
	}
	walk(doc)
	return out
}
