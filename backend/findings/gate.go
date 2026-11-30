package findings

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Limits on a proof's size.
const (
	MaxEvidence     = 12
	MaxClaims       = 12
	MaxLeadEvidence = MaxCriteriaQueries
	MaxLeadClaims   = MaxCriteriaQueries
	MinOptions      = 2
	MaxOptions      = 4
	// DoNothingLabel is what code calls the one option every decision has.
	DoNothingLabel = "Do nothing"
)

// readKinds are the Read items a proof's evidence may be.
var readKinds = []string{"query", "entity", "explain", "pattern", "violations", "evidence", "view", "measures", "impact", "sections", "history"}

// readKind is the one key of a read item.
func readKind(read json.RawMessage) (string, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(read, &m); err != nil || len(m) != 1 {
		return "", errors.New("a read is an object with exactly one key")
	}
	for k := range m {
		return k, nil
	}
	return "", nil
}

// Gate is the verify gate: every candidate, whoever raised it, passes the same steps
// or is rejected, and no model output can drop, hide or order a detector's finding or a lead
// (a verified contradiction only marks it challenged).
//
//	 1 Shape     closed shape, bounds, the lead's criteria revision and reads
//	 2 Admit     reads of allowed kinds on this load; Recorded and History only as stored
//	 3 Replay    every Live read reproduces (a code-made read against this run's record,
//	             an agent's against a fresh replay)
//	 4 Quality   nothing unfilled, no import date, no overlap, minimum support
//	 5 Claims    every claim holds from resolved values; constants are the table's;
//	             a lead is re-derived from its criteria
//	 6 Text      the template fits, slots are tied to claims in their unit, free text is clean
//	 7 Aimed     every target appears in an answer
//	 8 Refute    dismissed findings stay out unless Next reopens them; refutations are verified
//	 9 Assemble  why chains, a decision's flips computed and verified
//	10 Score
func Gate(c Candidate, run Run) Verdict {
	steps := []func(*Candidate, Run) *Rejected{shape, admit, replay, quality, claims, text, aimed}
	for _, step := range steps {
		if r := step(&c, run); r != nil {
			return *r
		}
	}
	fp, err := Fingerprint(c)
	if err != nil {
		return Rejected{BadShape, err.Error()}
	}
	if r := refute(&c, run, fp); r != nil {
		return *r
	}
	if r := assemble(&c, run); r != nil {
		return *r
	}
	context, keys, err := contextOf(c)
	if err != nil {
		return Rejected{BadShape, err.Error()}
	}
	var priorPtr *Prior
	if p, ok := run.Priors[fp]; ok {
		priorPtr = &p
	}
	scores := Score(c, ScoreCtx{Goals: goalsOf(run), AskedOn: run.AskedOn, Prior: priorPtr})
	return Verified{Fingerprint: fp, Candidate: c, Scores: scores, Context: context, ReadKeys: keys}
}

func goalsOf(run Run) []Goal {
	out := make([]Goal, 0, len(run.Goals))
	for _, g := range run.Goals {
		out = append(out, g)
	}
	slices.SortFunc(out, func(a, b Goal) int {
		switch {
		case a.ID < b.ID:
			return -1
		case a.ID > b.ID:
			return 1
		}
		return 0
	})
	return out
}

func originAllows(c Candidate) error {
	switch c.Body.(type) {
	case Lead:
		if _, ok := c.Origin.(FromCriteria); !ok {
			return errors.New("a lead comes only from the criteria pass")
		}
	case Decision:
		if _, ok := c.Origin.(FromAgent); !ok {
			return errors.New("a decision comes only from an agent")
		}
	case Insight, Change:
		if _, ok := c.Origin.(FromCriteria); ok {
			return errors.New("the criteria pass publishes leads only")
		}
	case Emerging:
		if _, ok := c.Origin.(FromCriteria); ok {
			return errors.New("the criteria pass publishes leads only")
		}
	default:
		return fmt.Errorf("body %T", c.Body)
	}
	if c.Origin == nil {
		return errors.New("a candidate with no origin")
	}
	return nil
}

// 1 ---- shape ----

func shape(c *Candidate, run Run) *Rejected {
	if err := originAllows(*c); err != nil {
		return reject(BadShape, "%v", err)
	}
	if !c.Family.Valid() {
		return reject(BadShape, "family %q", c.Family)
	}
	switch c.Tab {
	case model.TabDecisions, model.TabHealth, model.TabLeads:
	default:
		return reject(BadShape, "tab %q", c.Tab)
	}
	maxEv, maxCl := MaxEvidence, MaxClaims
	if _, lead := c.Body.(Lead); lead {
		maxEv, maxCl = MaxLeadEvidence+MaxLeadCites, MaxLeadClaims
		if c.Tab != model.TabLeads || c.Family != model.FamilyHunt {
			return reject(BadShape, "a lead is a hunt finding in the leads tab")
		}
	}
	if len(c.Proof.Evidence) > maxEv || len(c.Proof.Claims) > maxCl {
		return reject(BadShape, "%d evidence and %d claims; at most %d and %d", len(c.Proof.Evidence), len(c.Proof.Claims), maxEv, maxCl)
	}
	if err := c.Proof.Check(); err != nil {
		return reject(BadShape, "%v", err)
	}
	if len(c.Proof.Claims) == 0 {
		return reject(BadShape, "a finding rests on at least one claim")
	}
	known := func(ids ...ClaimID) *Rejected {
		for _, id := range ids {
			if _, ok := c.Proof.ClaimByID(id); !ok {
				return reject(BadShape, "the body names claim %s, which is not in the proof", id)
			}
		}
		return nil
	}
	switch b := c.Body.(type) {
	case Insight:
		if len(b.Claims) == 0 {
			return reject(BadShape, "an insight has claims")
		}
		if r := known(b.Claims...); r != nil {
			return r
		}
	case Change:
		if len(b.Claims) == 0 {
			return reject(BadShape, "a change has claims")
		}
		if r := known(b.Claims...); r != nil {
			return r
		}
		before, ok1 := c.Proof.EvidenceByID(b.Before)
		after, ok2 := c.Proof.EvidenceByID(b.After)
		if !ok1 || !ok2 {
			return reject(BadShape, "a change names a before and an after read the proof lacks")
		}
		switch before.At.(type) {
		case AtRecorded, AtLive:
		default:
			return reject(BadShape, "a change's before is a recorded baseline or an earlier live window")
		}
		if _, ok := after.At.(AtLive); !ok {
			return reject(BadShape, "a change's after is a live read")
		}
		if b.Dir != model.DirUp && b.Dir != model.DirDown {
			return reject(BadShape, "direction %q", b.Dir)
		}
	case Emerging:
		if len(b.Claims) == 0 {
			return reject(BadShape, "an emerging finding has claims")
		}
		if r := known(b.Claims...); r != nil {
			return r
		}
		if _, agent := c.Origin.(FromAgent); agent && c.Restrict == nil {
			return reject(BadShape, "an agent's emerging finding rests on reads limited to records after registration")
		}
		if _, series := c.Origin.(FromDetector); series != (b.Dir == model.DirUp || b.Dir == model.DirDown) || (series && b.Dir != c.Dir) {
			return reject(BadShape, "direction %q: a series pattern moves up or down, a watch has none", b.Dir)
		}
		for _, cl := range c.Proof.Claims {
			if t, ok := cl.V.(Trend); ok {
				if _, hist := t.Series.(FromHistory); hist && (t.Since == nil || *t.Since != b.Since) {
					return reject(BadShape, "claim %s tests points from before registration: an emerging finding is out of sample", cl.ID)
				}
			}
		}
		if c.Dir != model.DirUp && c.Dir != model.DirDown {
			return reject(BadShape, "direction %q", c.Dir)
		}
	case Decision:
		if r := shapeDecision(*c, b, run); r != nil {
			return r
		}
	case Lead:
		if r := shapeLead(*c, b, run); r != nil {
			return r
		}
	}
	if c.Restrict != nil {
		for _, ev := range c.Proof.Evidence {
			if _, live := ev.At.(AtLive); live {
				if err := VerifyRestricted(ev.Read, c.Restrict.Dated, c.Restrict.Since); err != nil {
					return reject(BadShape, "evidence %s: %v", ev.ID, err)
				}
			}
		}
	}
	if _, lead := c.Body.(Lead); !lead && len(c.Signals) == 0 && c.Subject == "" {
		return reject(BadShape, "a finding rests on a signal or a subject")
	}
	return nil
}

func shapeDecision(c Candidate, b Decision, run Run) *Rejected {
	if len(b.Options) < MinOptions || len(b.Options) > MaxOptions {
		return reject(BadShape, "%d options; %d to %d", len(b.Options), MinOptions, MaxOptions)
	}
	nothing, ids := 0, map[string]bool{}
	for _, o := range b.Options {
		if o.ID == "" || ids[o.ID] {
			return reject(BadShape, "option ids are present and distinct")
		}
		ids[o.ID] = true
		if o.DoNothing {
			nothing++
			if o.Label != DoNothingLabel || o.Cost != "" || o.Serves != nil {
				return reject(BadShape, "the do-nothing option is worded by code")
			}
		}
		if o.Serves != nil {
			if g, ok := run.Goals[*o.Serves]; !ok || g.Status != GoalActive {
				return reject(BadShape, "option %s serves goal %s, which is not active", o.ID, *o.Serves)
			}
		}
	}
	if nothing != 1 {
		return reject(BadShape, "exactly one option does nothing, not %d", nothing)
	}
	if !slices.Contains(ActionKinds, b.Action.Kind) {
		return reject(BadShape, "action %q", b.Action.Kind)
	}
	if g, ok := run.Goals[b.Goal]; !ok || g.Status != GoalActive {
		return reject(BadShape, "goal %s is not active", b.Goal)
	}
	if len(b.RestsOn) == 0 {
		return reject(BadShape, "a decision rests on claims")
	}
	for _, id := range b.RestsOn {
		if _, ok := c.Proof.ClaimByID(id); !ok {
			return reject(BadShape, "it rests on claim %s, which is not in the proof", id)
		}
	}
	return nil
}

// leadCriteria is the criteria revision a lead claims to come from.
func leadCriteria(c Candidate, b Lead, run Run) (Criteria, *Rejected) {
	o, ok := c.Origin.(FromCriteria)
	if !ok || o.GoalID != b.Goal || o.Rev != b.CriteriaRev {
		return Criteria{}, reject(BadShape, "a lead names the goal and revision its origin does")
	}
	g, ok := run.Goals[b.Goal]
	if !ok || g.Status != GoalActive {
		return Criteria{}, reject(OffCriteria, "goal %s is not active", b.Goal)
	}
	h, ok := g.Kind.(Hunt)
	if !ok || h.Rev != b.CriteriaRev {
		return Criteria{}, reject(OffCriteria, "criteria revision %d is not the goal's current one", b.CriteriaRev)
	}
	return h.Criteria, nil
}

func shapeLead(c Candidate, b Lead, run Run) *Rejected {
	crit, rej := leadCriteria(c, b, run)
	if rej != nil {
		return rej
	}
	if len(run.Schema.Types) > 0 {
		if _, err := crit.Check(run.Schema); err != nil {
			return reject(OffCriteria, "the goal's criteria no longer check: %v", err)
		}
	}
	if b.Subject.Type != crit.Subject {
		return reject(OffCriteria, "subject type %s; the criteria hunt %s", b.Subject.Type, crit.Subject)
	}
	if len(b.Match) == 0 || len(b.Gap) == 0 {
		return reject(BadShape, "a lead has match and gap claims")
	}
	for _, id := range slices.Concat(b.Match, b.Gap) {
		if _, ok := c.Proof.ClaimByID(id); !ok {
			return reject(BadShape, "the lead names claim %s, which is not in the proof", id)
		}
	}
	if b.Success != nil {
		if _, ok := c.Proof.ClaimByID(*b.Success); !ok {
			return reject(BadShape, "the lead names its success claim %s, which is not in the proof", *b.Success)
		}
	}
	reads, err := crit.SubjectReads(b.Subject.ID)
	if err != nil {
		return reject(OffCriteria, "%v", err)
	}
	allowed := map[string]bool{}
	for _, r := range reads {
		k, err := ReadKey(r.Read)
		if err != nil {
			return reject(BadShape, "%v", err)
		}
		allowed[k] = true
	}
	// the reads besides the criteria's: the cites of the success date and of the match's properties, which the
	// criteria and the reads' own answers make (CiteRead, MatchCiteReads), so no other quote can be asked for
	cites := []json.RawMessage{}
	if cite, ok := crit.CiteRead(b, c.Proof.Evidence); ok {
		cites = append(cites, cite)
	}
	matchCites, _ := crit.MatchCiteReads(b.Subject, c.Proof.Evidence, nil)
	for _, mc := range matchCites {
		cites = append(cites, mc.Read)
	}
	for _, cite := range cites {
		k, err := ReadKey(cite)
		if err != nil {
			return reject(BadShape, "%v", err)
		}
		allowed[k] = true
	}
	for _, read := range slices.Concat(evidenceReads(c.Proof), c.Context) {
		k, err := ReadKey(read)
		if err != nil || !allowed[k] {
			return reject(OffCriteria, "a read that is not one of the criteria revision's reads of %s", b.Subject)
		}
	}
	return nil
}

func evidenceReads(p Proof) []json.RawMessage {
	out := make([]json.RawMessage, len(p.Evidence))
	for i, e := range p.Evidence {
		out[i] = e.Read
	}
	return out
}

// 2 ---- admit ----

func admit(c *Candidate, run Run) *Rejected {
	for _, ev := range c.Proof.Evidence {
		if r := admitEvidence(c, ev, run); r != nil {
			return r
		}
	}
	return nil
}

func admitEvidence(c *Candidate, ev Evidence, run Run) *Rejected {
	kind, err := readKind(ev.Read)
	if err != nil || !slices.Contains(readKinds, kind) {
		return reject(Inadmissible, "evidence %s is a %q read", ev.ID, kind)
	}
	key, err := ReadKey(ev.Read)
	if err != nil {
		return reject(Inadmissible, "evidence %s: %v", ev.ID, err)
	}
	switch at := ev.At.(type) {
	case AtLive:
		if at.LoadID != run.LoadID || (run.VersionID != "" && at.VersionID != run.VersionID) {
			return reject(Inadmissible, "evidence %s was read on another load or version", ev.ID)
		}
	case AtRecorded:
		m, ok := run.Stored[key]
		if !ok {
			return reject(Inadmissible, "evidence %s is recorded, but no stored measure reads it", ev.ID)
		}
		a, ok := m.Answer()
		if !ok || m.State != at.State || m.AskedOn != at.AskedOn || !Same(a.Answer, ev.Answer) {
			return reject(Inadmissible, "evidence %s is not the stored measure's answer", ev.ID)
		}
	case AtHistory:
		stored, ok := run.History[at.SeriesID]
		if !ok || !Same(stored, ev.Answer) {
			return reject(Inadmissible, "evidence %s is not the stored series' points", ev.ID)
		}
	default:
		return reject(Inadmissible, "evidence %s has no provenance", ev.ID)
	}
	return nil
}

// 3 ---- replay ----

func replay(c *Candidate, run Run) *Rejected {
	_, agent := c.Origin.(FromAgent)
	for _, ev := range c.Proof.Evidence {
		if r := replayEvidence(ev, run, agent); r != nil {
			return r
		}
	}
	return nil
}

// replayContradiction is replayEvidence for the read a contradiction cites: the engine must give the answer
// the refuter recorded (run.Replay, when the run has one), whatever the run's code-made read answered before.
// Its stamp is the run's (checked at admit), and its answer is the engine's (Evidence.Verify): a refuter that
// forges it fails the replay, and a model has no way to write an answer.
func replayContradiction(ev Evidence, run Run, _ bool) *Rejected {
	at, live := ev.At.(AtLive)
	if !live {
		return nil
	}
	if run.Replay == nil {
		return reject(NotReproducible, "evidence %s: no replay available", ev.ID)
	}
	got, err := run.Replay(ev.Read, at.AskedOn)
	if err != nil {
		return reject(NotReproducible, "evidence %s: %v", ev.ID, err)
	}
	if !Same(got, ev.Answer) {
		return reject(NotReproducible, "evidence %s: the read no longer gives the recorded answer", ev.ID)
	}
	return nil
}

func replayEvidence(ev Evidence, run Run, agent bool) *Rejected {
	at, live := ev.At.(AtLive)
	if !live {
		return nil // recorded and history evidence were compared with the store in step 2
	}
	var got json.RawMessage
	if agent {
		if run.Replay == nil {
			return reject(NotReproducible, "evidence %s: no replay available", ev.ID)
		}
		var err error
		if got, err = run.Replay(ev.Read, at.AskedOn); err != nil {
			return reject(NotReproducible, "evidence %s: %v", ev.ID, err)
		}
	} else {
		key, err := ReadKey(ev.Read)
		if err != nil {
			return reject(NotReproducible, "evidence %s: %v", ev.ID, err)
		}
		var ok bool
		if got, ok = run.Answers[key]; !ok {
			return reject(NotReproducible, "evidence %s: this run made no such read", ev.ID)
		}
	}
	if !Same(got, ev.Answer) && !(catalogueRead(ev.Read) && Within(got, ev.Answer)) {
		return reject(NotReproducible, "evidence %s: the read no longer gives the recorded answer", ev.ID)
	}
	return nil
}

// catalogueRead says a read is the plan of the measures (no keys named), whose answer is the whole catalogue: a proof
// that rests on one entry of it cites that entry alone (Within), as the whole is several hundred KiB.
func catalogueRead(read json.RawMessage) bool {
	var r struct {
		Measures *struct {
			Keys json.RawMessage `json:"keys"`
		} `json:"measures"`
	}
	return json.Unmarshal(read, &r) == nil && r.Measures != nil && r.Measures.Keys == nil
}

// 4 ---- quality ----

func quality(c *Candidate, run Run) *Rejected {
	for _, ev := range c.Proof.Evidence {
		if ev.Unfilled {
			return reject(Unfilled, "evidence %s depends on a property that is mostly empty", ev.ID)
		}
		if at, ok := ev.At.(AtLive); ok && at.State != run.State {
			return reject(Overlapped, "evidence %s was read on load state %v, not %v: a write overlapped", ev.ID, at.State, run.State)
		}
	}
	for _, cl := range c.Proof.Claims {
		if _, ok := cl.V.(MinSupport); !ok {
			continue
		}
		res, err := Eval(cl.V, c.Proof.Evidence)
		if err != nil || !res.Holds {
			return reject(SmallSample, "claim %s: %s", cl.ID, res.Actual)
		}
	}
	if _, detector := c.Origin.(FromDetector); detector && c.Family != model.FamilyFreshness {
		if !slices.ContainsFunc(c.Proof.Claims, func(cl Named[Claim]) bool { _, ok := cl.V.(MinSupport); return ok }) {
			return reject(SmallSample, "a detector's finding rests on a minimum support")
		}
	}
	if b, ok := c.Body.(Lead); ok {
		crit, rej := leadCriteria(*c, b, run)
		if rej != nil {
			return rej
		}
		return leadQuality(*c, crit, run)
	}
	return nil
}

// leadQuality refuses a lead whose date rests on an import day, or whose absence is claimed
// while a source that fills what it looks for never synced.
func leadQuality(c Candidate, crit Criteria, run Run) *Rejected {
	byName := map[string]roleCriterion{}
	for _, rc := range crit.all() {
		byName[rc.Name] = rc
	}
	for _, ev := range c.Proof.Evidence {
		rc := byName[criterionOf(ev.ID)]
		if rc.Date != nil {
			for p, v := range ev.Resolved {
				if per, ok := v.(Period); ok && per.Precise() && slices.Contains(run.Bulk[rc.Name], per.Start) {
					return reject(BulkDate, "%s at %s is %s, a day many rows share", ev.ID, p, per.Start)
				}
			}
		}
		if rc.Role != RoleAbsent {
			continue
		}
		for _, raw := range rc.Any {
			q, err := parseQuery(raw)
			if err != nil {
				continue
			}
			types := []string{q.Start.Type}
			for _, st := range q.Steps {
				types = append(types, st.To)
			}
			for _, t := range types {
				for _, src := range run.Fills[t] {
					if _, synced := run.Syncs[src]; !synced {
						return reject(Unfilled, "no meeting of %s: source %s has not synced", t, src)
					}
				}
			}
		}
	}
	return nil
}

// 5 ---- claims ----

func claims(c *Candidate, run Run) *Rejected {
	_, lead := c.Body.(Lead)
	// the level spans every column the hunt tested, so it may be above the groups of the proof's own read, never below
	if c.Family == model.FamilyHunt && c.Proof.Text.Template == "hunt.miss_pattern" {
		if floor := MissFloor(c.Proof); run.MissTests < floor {
			return reject(BadConst, "the level of %d groups is below the %d groups the pattern's own reads hold", run.MissTests, floor)
		}
		// a miss pattern is only ever opened: the keeping level (z_keep) is no bar for it
		for _, cl := range c.Proof.Claims {
			if tp, ok := cl.V.(TwoProp); ok {
				if k, isConst := tp.AtLeast.(Const); !isConst || k.Name != "z_open" {
					return reject(BadConst, "claim %s: a miss pattern is held to z_open", cl.ID)
				}
			}
		}
	}
	check := func(o Operand) *Rejected {
		var rej *Rejected
		walk(o, func(o Operand) {
			k, ok := o.(Const)
			if !ok || rej != nil {
				return
			}
			if strings.HasPrefix(k.Name, "goal:") {
				id, kind, _ := strings.Cut(strings.TrimPrefix(k.Name, "goal:"), ":")
				goal, ok := run.Goals[GoalID(id)]
				m, isMetric := goal.Kind.(Metric)
				got, isNum := k.V.(Num)
				if !ok || !isMetric || m.Target == nil || kind != "target" || !isNum || !got.D.Equal(m.Target.Value) {
					rej = reject(BadConst, "constant %q is not the goal's target", k.Name)
				}
				return
			}
			if strings.HasPrefix(k.Name, "criteria:") {
				if !lead {
					rej = reject(BadConst, "constant %q is a criteria value in a finding that has none", k.Name)
				}
				return // a lead's are checked by re-derivation
			}
			m := run.Tests
			if c.Family == model.FamilyHunt {
				// a hunt's finding is tested over its own groups, whatever else the run tests; with none there is no level
				if m = run.MissTests; m < 1 && slices.Contains([]string{"z_open", "z_keep", "alpha_open", "alpha_keep"}, k.Name) {
					rej = reject(BadConst, "constant %q: the hunt tested no groups", k.Name)
					return
				}
			}
			want, ok := ConstValue(k.Name, m)
			got, isNum := k.V.(Num)
			if !ok || !isNum || !got.D.Equal(want.D) {
				rej = reject(BadConst, "constant %q is not the threshold's value", k.Name)
			} else if !constAllowed(*c, k.Name) {
				rej = reject(BadConst, "constant %q is not a threshold of a %s finding", k.Name, c.Family)
			}
		})
		return rej
	}
	for _, cl := range c.Proof.Claims {
		for _, o := range claimOperands(cl.V) {
			if r := check(o); r != nil {
				return r
			}
		}
		if ms, ok := cl.V.(MinSupport); ok {
			if k, isConst := ms.AtLeast.(Const); !isConst || !supportFloors[strings.TrimSuffix(k.Name, ".keep")] {
				return reject(BadConst, "claim %s: a minimum support is one of the floors", cl.ID)
			}
		}
		if cmp, ok := cl.V.(Compare); ok && !slices.Contains([]Op{Lt, Le, Gt, Ge, Eq, Ne}, cmp.Op) {
			return reject(BadShape, "claim %s: comparison %q", cl.ID, cmp.Op)
		}
		res, err := Eval(cl.V, c.Proof.Evidence)
		if err != nil {
			return reject(ClaimFalse, "claim %s: %v", cl.ID, err)
		}
		if !res.Holds {
			return reject(ClaimFalse, "claim %s: %s", cl.ID, res.Actual)
		}
	}
	for _, s := range c.Proof.Text.Slots {
		if r := check(s.Operand); r != nil {
			return r
		}
	}
	if b, ok := c.Body.(Lead); ok {
		return rederive(*c, b, run)
	}
	return nil
}

// rederive derives the lead again from the stored criteria and the answers of this run's
// reads, and requires the very same proof: a forged success, swapped dates, a subject swap or a
// read outside the revision all differ.
func rederive(c Candidate, b Lead, run Run) *Rejected {
	crit, rej := leadCriteria(c, b, run)
	if rej != nil {
		return rej
	}
	// the alternatives up to the one that held: the later ones are read only when the earlier ones do not hold
	reads, err := crit.SubjectReadsFor(b.Subject.ID, int(b.Alt)+1)
	if err != nil {
		return reject(OffCriteria, "%v", err)
	}
	outcomes := map[EvidenceID]Outcome{}
	for _, r := range reads {
		key, err := ReadKey(r.Read)
		if err != nil {
			return reject(BadShape, "%v", err)
		}
		if a, ok := run.Answers[key]; ok {
			outcomes[r.ID] = Answered{Answer: a}
		}
	}
	for _, ev := range c.Proof.Evidence {
		if o, ok := outcomes[ev.ID].(Answered); ok {
			o.Unfilled = ev.Unfilled
			outcomes[ev.ID] = o
		}
	}
	in := LeadInput{Goal: b.Goal, Rev: b.CriteriaRev, Subject: b.Subject,
		Stamp:    Stamp{LoadID: run.LoadID, VersionID: run.VersionID, State: run.State, AskedOn: run.AskedOn},
		Outcomes: outcomes, Names: run.names(), Fills: run.Fills, Alts: int(b.Alt) + 1}
	if c.Facts != nil {
		in.Facts = *c.Facts
		in.Facts.DocsOnly = false // what the cites say, not what the candidate claims
	}
	d, err := crit.Derive(in)
	if err != nil {
		return reject(OffCriteria, "%v", err)
	}
	cites := d.MatchCites
	if d.Cite != nil {
		cites = append(slices.Clone(cites), MatchCite{ID: CiteID, Read: d.Cite})
	}
	answered := false
	for _, cite := range cites {
		key, err := ReadKey(cite.Read)
		if err != nil {
			return reject(BadShape, "%v", err)
		}
		if a, ok := run.Answers[key]; ok {
			in.Outcomes[cite.ID], answered = Answered{Answer: a}, true
		}
	}
	if answered {
		if d, err = crit.Derive(in); err != nil {
			return reject(OffCriteria, "%v", err)
		}
	}
	if d.Candidate == nil {
		return reject(OffCriteria, "the criteria do not make %s a lead", b.Subject)
	}
	want := *d.Candidate
	if want.Facts != nil && want.Facts.DocsOnly != (c.Facts != nil && c.Facts.DocsOnly) {
		return reject(OffCriteria, "the lead's confidence says documents-only %t, its cites say %t", c.Facts != nil && c.Facts.DocsOnly, want.Facts.DocsOnly)
	}
	wp, err1 := MarshalProof(want.Proof)
	cp, err2 := MarshalProof(c.Proof)
	wb, err3 := MarshalBody(want.Body)
	cb, err4 := MarshalBody(c.Body)
	if err := errors.Join(err1, err2, err3, err4); err != nil {
		return reject(BadShape, "%v", err)
	}
	if !bytes.Equal(wp, cp) || !bytes.Equal(wb, cb) || want.Origin != c.Origin || want.Magnitude != c.Magnitude || !slices.Equal(want.Targets, c.Targets) {
		return reject(OffCriteria, "the lead is not what the criteria derive from its reads")
	}
	return nil
}

// 6 ---- text ----

func text(c *Candidate, run Run) *Rejected {
	t := c.Proof.Text
	if t.Template == "" {
		return reject(BadText, "a finding has text")
	}
	if !t.Fits(c.Body.Kind()) {
		return reject(BadText, "template %s does not fit a %s", t.Template, c.Body.Kind())
	}
	_, criteria := c.Origin.(FromCriteria)
	env := newEnv(c.Proof.Evidence)
	for name, s := range t.Slots {
		switch s.Unit.(type) {
		case UnitEntity, UnitSource, UnitName:
			continue
		}
		if s.Operand == nil {
			if _, ok := s.V.(Label); ok && criteria {
				continue // words the criteria render: no model text in a lead
			}
			return reject(UntiedNumber, "slot %s shows a value no claim holds", name)
		}
		v, err := env.resolve(s.Operand)
		if err != nil {
			return reject(UntiedNumber, "slot %s: %v", name, err)
		}
		if !sameValue(v, s.V) {
			return reject(UntiedNumber, "slot %s shows %s, not %s", name, show(s.V), show(v))
		}
		if !tied(c.Proof, s.Operand) {
			return reject(UntiedNumber, "slot %s is not a value of any claim", name)
		}
		if r := unitFits(name, s); r != nil {
			return r
		}
		if r := countNoun(name, s, c.Proof.Evidence); r != nil {
			return r
		}
	}
	if d, ok := c.Body.(Decision); ok {
		for _, o := range d.Options {
			if o.DoNothing {
				continue
			}
			for _, free := range []string{o.Label, o.Cost} {
				if err := CheckFreeText(free, run.Forbidden); err != nil {
					return reject(BadText, "option %s: %v", o.ID, err)
				}
			}
		}
		if err := CheckFreeText(d.Tradeoff, run.Forbidden); err != nil {
			return reject(BadText, "tradeoff: %v", err)
		}
	}
	return nil
}

// tied reports whether a slot's operand rests on what claims rest on: every read it takes a value
// from is one a claim reads, so text shows no number the proof does not hold. An operand with no read
// (a constant) is checked by name.
func tied(p Proof, o Operand) bool {
	claimed := map[EvidenceID]bool{}
	for _, cl := range p.Claims {
		for _, r := range ClaimRefs(cl.V) {
			claimed[r] = true
		}
	}
	refs := Refs(o)
	if len(refs) == 0 {
		return isConstOnly(o)
	}
	for _, r := range refs {
		if !claimed[r] {
			return false
		}
	}
	return true
}

func isConstOnly(o Operand) bool {
	only := true
	walk(o, func(n Operand) {
		switch n.(type) {
		case Const, Ratio, Diff, RelChange, Abs, Max, Sqrt, Mul, Sum, Extrapolate, Dispersion:
		default:
			only = false
		}
	})
	return only
}

// unitFits checks a value is of its unit's kind: a count a whole number, a date a period, a label a label.
func unitFits(name string, s Slot) *Rejected {
	switch s.Unit.(type) {
	case UnitCount:
		n, ok := s.V.(Num)
		if !ok || !n.D.Equal(n.D.Round(0)) || n.D.IsNegative() {
			return reject(BadText, "slot %s is a count and shows %s", name, show(s.V))
		}
	case UnitMoney, UnitPercent, UnitPoints, UnitDays, UnitTimes, UnitNumber:
		if _, ok := s.V.(Num); !ok {
			return reject(BadText, "slot %s is a number and shows %s", name, show(s.V))
		}
		switch s.Unit.(type) {
		case UnitPercent, UnitPoints, UnitTimes:
			switch s.Operand.(type) {
			case Ref, Const:
				return reject(BadText, "slot %s shows a read value as a share: shares are computed", name)
			}
		}
	case UnitDate:
		if _, ok := s.V.(Period); !ok {
			return reject(BadText, "slot %s is a date and shows %s", name, show(s.V))
		}
	case UnitLabel:
		if _, ok := s.V.(Label); !ok {
			return reject(BadText, "slot %s is a label and shows %s", name, show(s.V))
		}
	}
	return nil
}

// countNoun ties a count slot's noun to what its reads count: every read the operand takes a value from
// is a query whose count is of the slot's type. The type is derived from the read, never from the claim's text.
func countNoun(name string, s Slot, evidence []Evidence) *Rejected {
	u, ok := s.Unit.(UnitCount)
	if !ok || u.Type == "" {
		return nil
	}
	refs := Refs(s.Operand)
	if len(refs) == 0 {
		return reject(BadText, "slot %s names %s, which no read counts", name, u.Type)
	}
	for _, id := range refs {
		i := slices.IndexFunc(evidence, func(e Evidence) bool { return e.ID == id })
		if i < 0 {
			return reject(BadText, "slot %s reads %s, which is not in the proof", name, id)
		}
		if ty, ok := countedType(evidence[i].Read); !ok || ty != u.Type {
			return reject(BadText, "slot %s counts %s, a noun of another type than its read's", name, u.Type)
		}
	}
	return nil
}

// countedType is the type a query read counts: the type at the position of its count's distinct_at or of its
// group_count's or aggregate's at (the start when none, which a path of one has). Other reads count nothing.
func countedType(read json.RawMessage) (string, bool) {
	var item struct {
		Query json.RawMessage `json:"query"`
	}
	if json.Unmarshal(read, &item) != nil || len(item.Query) == 0 {
		return "", false
	}
	q, err := parseQuery(item.Query)
	if err != nil {
		return "", false
	}
	var at struct {
		At         *uint `json:"at"`
		DistinctAt *uint `json:"distinct_at"`
	}
	var pos *uint
	switch {
	case q.Return.Count != nil:
		if json.Unmarshal(q.Return.Count, &at) != nil {
			return "", false
		}
		pos = at.DistinctAt
	case q.Return.GroupCount != nil:
		if json.Unmarshal(q.Return.GroupCount, &at) != nil {
			return "", false
		}
		pos = at.At
	case q.Return.Aggregate != nil:
		if json.Unmarshal(q.Return.Aggregate, &at) != nil {
			return "", false
		}
		pos = at.At
	default:
		return "", false
	}
	if pos == nil {
		if len(q.Steps) > 0 {
			return "", false
		}
		return q.Start.Type, true
	}
	return q.typeAt(*pos)
}

// 7 ---- aimed ----

func aimed(c *Candidate, run Run) *Rejected {
	names := map[string]bool{}
	refs := map[EntityRef]bool{}
	for _, ev := range c.Proof.Evidence {
		var doc any
		if json.Unmarshal(ev.Answer, &doc) != nil {
			continue
		}
		var visit func(any)
		visit = func(v any) {
			switch v := v.(type) {
			case string:
				names[v] = true
			case []any:
				for _, e := range v {
					visit(e)
				}
			case map[string]any:
				t, _ := v["type"].(string)
				id, _ := v["id"].(string)
				if t != "" && id != "" {
					refs[EntityRef{t, id}] = true
				}
				for _, e := range v {
					visit(e)
				}
			}
		}
		visit(doc)
	}
	// an entity key is the {type, id} an answer carries; only a document-only entity is named by a string
	check := func(ty, id string, key TargetKey) bool {
		if key == ByNormName {
			return names[id]
		}
		return refs[EntityRef{ty, id}]
	}
	for _, t := range c.Targets {
		if !check(t.Type, t.ID, t.Key) {
			return reject(Unaimed, "target %s:%s is in no answer", t.Type, t.ID)
		}
	}
	if d, ok := c.Body.(Decision); ok {
		for _, t := range d.Action.Targets {
			if !check(t.Type, t.ID, ByEntityKey) {
				return reject(Unaimed, "action target %s is in no answer", t)
			}
		}
	}
	if len(c.Targets) > MaxTargets {
		return reject(BadShape, "%d targets; at most %d", len(c.Targets), MaxTargets)
	}
	return nil
}

// 8 ---- refute ----

func refute(c *Candidate, run Run, fingerprint string) *Rejected {
	if d, ok := run.Dismissed[fingerprint]; ok {
		seen := Seen{Strength: Opens{}, Magnitude: c.Magnitude, Targets: c.Targets, SuccessOn: successOn(*c)}
		tr, err := Next(c.Body.Kind(), d, seen)
		if err != nil {
			return reject(Excluded, "%v", err)
		}
		if !tr.Opened {
			return reject(Excluded, "dismissed, and nothing reopens it")
		}
	}
	_, agent := c.Origin.(FromAgent)
	switch r := c.Refute.(type) {
	case nil, NotRefuted:
		if agent {
			c.Challenge = model.ChallengeUnchallenged
		}
	case Conceded:
		c.Challenge = model.ChallengeUnchallenged
		if r.Reads >= 1 {
			c.Challenge = model.ChallengeSurvived
		}
	case Refuted:
		if err := verifyRefuted(*c, r, run, agent); err != nil {
			// a bluff is ignored: the refuter is a model and may only reject, never alter
			if agent {
				c.Challenge = model.ChallengeUnchallenged
			}
			break
		}
		if agent {
			if _, lead := c.Body.(Lead); !lead {
				return reject(RefutedBy, "%T", r.By)
			}
		}
		c.Challenge = model.ChallengeChallenged
	}
	return nil
}

// verifyRefuted checks a refutation by code: its evidence is whole, admitted and the engine's, and it
// refutes. A contradiction's replay is the very read the claim rests on, answered differently, so it is
// not compared with the run's earlier answer to it (replayContradiction).
func verifyRefuted(c Candidate, r Refuted, run Run, agent bool) error {
	contradiction := EvidenceID("")
	if by, ok := r.By.(Contradicts); ok {
		contradiction = by.Replay
	}
	for _, ev := range r.Evidence {
		if err := ev.Verify(); err != nil {
			return fmt.Errorf("%w: %v", ErrBluff, err)
		}
		if rej := admitEvidence(&c, ev, run); rej != nil {
			return fmt.Errorf("%w: %s", ErrBluff, rej.Detail)
		}
		check := replayEvidence
		if ev.ID == contradiction {
			check = replayContradiction
		}
		if rej := check(ev, run, agent); rej != nil {
			return fmt.Errorf("%w: %s", ErrBluff, rej.Detail)
		}
	}
	return VerifyRefutation(c.Proof, r)
}

// successOn is a lead's latest success date, nil when it has none.
func successOn(c Candidate) *Day {
	b, ok := c.Body.(Lead)
	if !ok || b.Success == nil {
		return nil
	}
	cl, ok := c.Proof.ClaimByID(*b.Success)
	if !ok {
		return nil
	}
	cmp, ok := cl.(Compare)
	if !ok {
		return nil
	}
	v, err := Resolve(cmp.L, c.Proof.Evidence)
	if err != nil {
		return nil
	}
	p, ok := v.(Period)
	if !ok {
		return nil
	}
	return &p.End
}

// 9 ---- assemble ----

func assemble(c *Candidate, run Run) *Rejected {
	for _, cl := range c.Proof.Claims {
		if _, ok := cl.V.(Holds); !ok {
			continue
		}
		i := slices.IndexFunc(c.Proof.Why, func(w WhyChain) bool { return w.Claim == cl.ID })
		if i < 0 {
			return reject(BadShape, "claim %s has no why chain", cl.ID)
		}
		ev, _ := c.Proof.EvidenceByID(c.Proof.Why[i].Evidence)
		if k, _ := readKind(ev.Read); k != "explain" {
			return reject(BadShape, "the why chain of %s is a %q read, not an explain", cl.ID, k)
		}
	}
	d, ok := c.Body.(Decision)
	if !ok {
		return nil
	}
	want := ThresholdFlips(c.Proof, d.RestsOn)
	var thresholds []Flip
	removals := 0
	for _, f := range d.Flips {
		switch f := f.(type) {
		case ThresholdFlip:
			thresholds = append(thresholds, f)
		case RemovalFlip:
			removals++
			if err := VerifyFlip(f, c.Proof); err != nil {
				return reject(Unflippable, "%v", err)
			}
		}
	}
	if removals > MaxImpactReads {
		return reject(BadShape, "%d removal flips; at most %d", removals, MaxImpactReads)
	}
	if !reflect.DeepEqual(thresholds, want) && !(len(thresholds) == 0 && len(want) == 0) {
		return reject(Unflippable, "the threshold flips are not the margins of what it rests on")
	}
	if len(d.Flips) == 0 {
		return reject(Unflippable, "nothing would change this decision")
	}
	return nil
}

// supportFloors are the thresholds a MinSupport may name: a sample size that is at least one.
var supportFloors = map[string]bool{
	"n_min": true, "group_min": true, "mix.n": true, "breaks.count": true, "conc.groups": true, "outlier.groups": true,
	"hub.groups": true, "miss.leads": true, "bulk.count": true, "emerging.min": true, "emerging.buckets": true, "project.min": true,
}

// familyConsts are the thresholds each family of detector may use (besides the shared ones); an agent's claims
// compare reads with zero or one, and with the sample floors.
var familyConsts = map[model.FindingFamily][]string{
	model.FamilyVolume:        {"volume.rel", "volume.abs", "volume.k"},
	model.FamilyBreaks:        {"breaks.share", "breaks.count", "breaks.rel", "breaks.delta"},
	model.FamilyMix:           {"mix.n", "mix.tv", "mix.shift", "half", "zero"},
	model.FamilyTrend:         {"trend.count", "z_open", "z_keep", "season.band"},
	model.FamilyFreshness:     {"fresh.days"},
	model.FamilyCoverage:      {"coverage.share", "coverage.count", "volume.rel", "volume.abs", "volume.k"},
	model.FamilyFlags:         {"flags.share", "flags.count", "volume.rel", "volume.abs", "volume.k"},
	model.FamilyConcentration: {"conc.top1", "conc.top5", "conc.groups", "conc.shift"},
	model.FamilyOutlier:       {"outlier.z", "outlier.groups"},
	model.FamilyCycleTime:     {"cycle.rel", "cycle.days", "half", "z_open", "z_keep"},
	model.FamilySegmentTrend:  {"trend.count", "z_open", "z_keep", "season.band"},
	model.FamilyHub:           {"hub.top1", "hub.groups", "hub.shift"},
	model.FamilySourceGap:     {"gap.share", "gap.count", "volume.rel", "volume.abs", "volume.k"},
	model.FamilyGoalProgress:  {"volume.rel", "project.min"},
	model.FamilyLongTrend:     {"alpha_open", "alpha_keep", "bulk.share", "bulk.count"},
	model.FamilyCohort:        {"z_open", "z_keep", "cohort.pp"},
	model.FamilyHunt:          {"miss.leads", "z_open", "z_keep", "zero"},
}

// constAllowed says a named constant may appear in a candidate: the shared sample floors, the family's own
// thresholds (an emerging finding's too: whatever its measure's family), and for an agent zero and one.
func constAllowed(c Candidate, name string) bool {
	base := strings.TrimSuffix(name, ".keep")
	switch base {
	case "n_min", "group_min":
		return true
	case "alpha_checkpoint", "alpha_recheck", "emerging.min", "emerging.buckets":
		_, emerging := c.Body.(Emerging)
		return emerging
	}
	if _, agent := c.Origin.(FromAgent); agent && (base == "zero" || base == "one") {
		return true
	}
	return slices.Contains(familyConsts[c.Family], base)
}

// OneLead keeps one verified finding per fingerprint, the higher scoring (without novelty, which only orders
// lists) and, at a tie, the first: lead twins (a company in `companies` and in `crm_companies`) share an
// identity and so a fingerprint, and the better proof stands for both. Order is that of each fingerprint's first.
func OneLead(vs []Verified) []Verified {
	var out []Verified
	at := map[string]int{}
	for _, v := range vs {
		i, seen := at[v.Fingerprint]
		switch {
		case !seen:
			at[v.Fingerprint] = len(out)
			out = append(out, v)
		case v.Scores.Ranked() > out[i].Scores.Ranked():
			out[i] = v
		}
	}
	return out
}
