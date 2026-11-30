package swarm

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/shopspring/decimal"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/findings"
)

// Input is what a swarm run is given beyond its Env: the signals the detectors found, with their novelty, and the
// subjects people dismissed ("do not propose", at most MaxDismissed, as the page words them).
type Input struct {
	Signals   []Scored
	Dismissed []string
}

// Proposal is one agent candidate and what became of it. Verdict is the gate's last word, after the refuter's
// outcome: Verified candidates publish, in the worker's batch; Rejected ones are kept as candidate rows.
type Proposal struct {
	Lens      string
	Candidate findings.Candidate
	Verdict   findings.Verdict
	Refuter   RefuteReport
	// Derived is what code took from the explains behind a decision's claims in place of what the model wrote, for
	// the candidate's record; nil when the candidate is as the model wrote it.
	Derived *Derivation
}

// AgentReport is what one agent did, for coverage.
type AgentReport struct {
	Lens         string
	Stop         Stop
	Calls, Reads int
	// Invalid is how many of its reads the engine refused as malformed.
	Invalid int
	Spent   int64
	// Starve says which cap ran out for it, when one did.
	Starve *Starve
	// Refused are the reasons its proposals were refused (bad_proposal, or a gate reason), and Refusal each one in
	// the words the model was told, for a log: they can echo what it wrote, so never a page.
	Refused  []string
	Refusal  string
	Sections SectionSpend
	// FlipReads are the impact reads code made for a decision's removal flips, outside the model's allowance.
	FlipReads int
}

// Result is a swarm run's outcome. Only model work ever stops early: the detectors' findings are untouched.
type Result struct {
	Proposals []Proposal
	Agents    []AgentReport
	// Registered are the fingerprints of hypotheses registered in the notebook.
	Registered []string
	End        End
	// Starve names the component and the cap that stopped the run (End == EndStarved).
	Starve *Starve
	// ReadErr is the Read call that failed (End == EndReads).
	ReadErr *ReadError
	Spent   int64
	Reads   int
}

// RunSwarm is phase D's entry point: the lens agents over a run's signals (§6), the router's lenses one after
// another, each in its own conversation under its own allowance, then the model refuter on what each proposed
// that the gate accepted. It publishes nothing. A Read that fails, a load that moved or a cap that runs out ends
// the run's model work, and the result says which; every reservation made is settled. A read that stopped the
// run leaves no proposals: the load they rest on may be gone. An error is only a setup mistake (ErrNoModel) or
// the notebook failing.
//
//	res, err := swarm.RunSwarm(ctx, env, swarm.Input{Signals: scored})
//	for _, p := range res.Proposals {
//		if v, ok := p.Verdict.(findings.Verified); ok { /* publish v */ }
//	}
func RunSwarm(ctx context.Context, env Env, in Input) (res Result, err error) {
	if env.Ask.Model == nil || env.Verify.Model == nil || env.Reader == nil || env.Ledger == nil || env.Gate == nil || env.Notebook == nil {
		return Result{}, ErrNoModel
	}
	res = Result{End: EndDone}
	var goals []findings.Goal
	for _, g := range env.Scene.Goals {
		goals = append(goals, g)
	}
	purse := NewPurse(env.Ledger, Swarm, CapRun, env.caps().Run)
	run := &runState{}
	defer func() { res.Spent, res.Reads = purse.Spent(), run.reads }()
	for _, l := range Route(in.Signals, goals) {
		a, rep, aerr := runAgent(ctx, env, purse, run, l, in.Dismissed)
		if aerr != nil {
			return res, aerr
		}
		res.Agents = append(res.Agents, rep.AgentReport)
		res.Registered = append(res.Registered, a.registered...)
		if res.stops(a, rep.Stop, PartAgent) {
			break
		}
		if rep.cand == nil {
			continue
		}
		prop := Proposal{Lens: l.Name, Candidate: *rep.cand, Verdict: rep.verdict, Refuter: RefuteReport{Outcome: OutcomeSkipped}, Derived: rep.derived}
		ref := refuteCandidate(ctx, env, purse, run, *rep.cand)
		prop.Refuter = ref.Report
		if _, none := ref.Outcome.(findings.NotRefuted); !none {
			c := *rep.cand
			c.Refute = ref.Outcome
			c.Context = append(slices.Clone(c.Context), ref.Items...)
			prop.Candidate = c
			prop.Verdict = env.Gate.Verify(c, a.forbidden)
		}
		res.Proposals = append(res.Proposals, prop)
		if res.stops(ref.actor, ref.stop, PartRefuter) {
			break
		}
	}
	if res.End == EndReads || res.End == EndStale || res.End == EndCanceled {
		// nothing is published from a run whose reads stopped: the load it read may be gone
		res.Proposals = nil
	}
	return res, nil
}

// stops records why a conversation ended in the run's result and says whether the run's model work is over: a
// failed Read, a moved load, a cancel and any cap but the conversation's own end it. The agent's or refuter's own
// cap ends only that conversation, and the run goes on.
func (r *Result) stops(a *actor, stop Stop, part Part) bool {
	switch stop {
	case StopStarved:
		if a.starve == CapAgent || a.starve == CapRefuter {
			return false
		}
		r.End, r.Starve = EndStarved, &Starve{part, a.starve}
		return true
	case StopReadFailed:
		r.End, r.ReadErr = EndReads, a.readErr
		return true
	case StopStale:
		r.End = EndStale
		return true
	case StopCanceled:
		r.End = EndCanceled
		return true
	}
	return false
}

type agentRun struct {
	AgentReport
	cand    *findings.Candidate
	verdict findings.Verdict
	derived *Derivation
}

// runAgent is one lens agent's conversation.
func runAgent(ctx context.Context, env Env, parent *Purse, run *runState, l Lens, dismissed []string) (*actor, agentRun, error) {
	purse := parent.Child(CapAgent, env.caps().Agent)
	a := newActor(env, env.Ask, purse, run, agentLimits)
	rep := agentRun{AgentReport: AgentReport{Lens: l.Name}}
	var goal *findings.GoalID
	if l.Goal != nil {
		goal = &l.Goal.ID
	}
	entries, err := env.Notebook.Entries(ctx, goal)
	if err != nil {
		return a, rep, err
	}
	// the routed signals' reads are the first reads of the log
	sigs := map[string]findings.Signal{}
	sigReads := map[string][]string{}
	for i, s := range l.Signals {
		h := "s" + strconv.Itoa(i+1)
		sigs[h] = s
		for _, ev := range s.Evidence {
			rw, err := a.handles.Rewrite(ev.Answer)
			if err != nil {
				continue
			}
			_ = a.forbidden.AddAnswer(ev.Answer)
			sigReads[h] = append(sigReads[h], a.log.Add(Read{Item: ev.Read, At: ev.At, Answer: ev.Answer, Unfilled: ev.Unfilled, Entities: rw.Entities}))
		}
	}
	parser := &Parser{Scene: env.Scene, Log: a.log, Handles: a.handles, Lens: l, Signals: sigs, Forbidden: a.forbidden}
	hyp := hypothesizer{a: a, parser: parser, origin: findings.HypLens{Lens: l.Name}, goal: goal, fixedGoal: l.Goal != nil}
	a.system = agentSystem(l, agentLimits)
	a.tools = append(readTools(),
		def("signal", "Read the recorded reads of a routed signal (s1 …), no new read.", `{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`),
		def("hypothesize", "Register a hypothesis to watch on records dated after today: typed claims over queries you ran, a dated property, a template. You see registered or refused.", string(hypothesizeSchema(l))),
		def("propose", "End with one finding: an insight, a change between two reads (before, after, dir), or a decision. It takes the fields of its schema: claims over reads you cite, a template, and a binding for each of its slots. Every handle you write must be one you were given or made, \"targets\" must be shown by a read you cite, and option and tradeoff words must not appear anywhere in what you were shown. Code checks it and says what it refused; you may propose twice, and a second refusal ends your turn.", string(proposeSchema(l))),
		def("nothing", "End: nothing is worth a person's time.", `{"type":"object","properties":{"reason":{"enum":["nothing_new","already_covered","insufficient_data","not_actionable"]}},"required":["reason"]}`))
	proposals := 0
	a.handler = func(ctx context.Context, u llm.ToolUse) toolResult {
		if _, isRead := readKinds[u.Name]; isRead && u.Name != "sections" {
			return a.runRead(ctx, u)
		}
		switch u.Name {
		case "signal":
			var in struct {
				ID string `json:"id"`
			}
			if err := decode(u.Input, &in); err != nil {
				return fail("signal: %v", err)
			}
			if _, found := sigs[in.ID]; !found {
				return fail("signal: there is no signal %q", in.ID)
			}
			var out []map[string]any
			for _, h := range sigReads[in.ID] {
				r, _ := a.log.Get(h)
				rw, err := a.handles.RewriteTo(r.Answer, MaxResult/max(len(sigReads[in.ID]), 1))
				if err == nil {
					out = append(out, map[string]any{"read": h, "answer": rw.JSON})
				}
			}
			return ok(out)
		case "hypothesize":
			return hyp.run(ctx, u.Input)
		case "nothing":
			return toolResult{content: `{"ok":true}`, end: true}
		case "propose":
			proposals++
			c, err := parser.Propose(u.Input)
			if err != nil {
				return a.refused(&rep, proposals, "bad_proposal", err)
			}
			if h, restates := restatesSignal(c, sigs); restates {
				return a.refused(&rep, proposals, "restates_signal", &Refusal{"it shows only the numbers routed signal " + h + " already shows, which its detector publishes with its own words: say what they do not (an action, a cause, a comparison from a read of yours) or end with nothing"})
			}
			a.impacts = 0
			a.addRemovalFlips(ctx, &c)
			if a.fatal != "" {
				return toolResult{end: true}
			}
			// a decision whose every Holds claim explains one rule names it and, where the gate lets it, takes the
			// family of what a rule flags; the model's own candidate is the last try, so what a refusal says is about
			// what the model wrote
			tries := []findings.Candidate{c}
			var derived *Derivation
			if rule, reads, ok := restsOnRule(c); ok {
				flagged, named := namesRule(c, rule, true)
				if named {
					unflagged, _ := namesRule(c, rule, false)
					tries = []findings.Candidate{flagged, unflagged, c}
					derived = &Derivation{Rule: rule, Reads: reads, From: c.Family}
				}
			}
			var verdict findings.Verdict
			for i, t := range tries {
				verdict = env.Gate.Verify(t, a.forbidden)
				if _, ok := verdict.(findings.Verified); ok {
					if derived != nil && i < len(tries)-1 {
						derived.To = t.Family
						rep.derived = derived
					}
					break
				}
			}
			switch v := verdict.(type) {
			case findings.Verified:
				rep.cand, rep.verdict = &v.Candidate, v
				return toolResult{content: `{"accepted":true}`, end: true}
			case findings.Rejected:
				// only the reason is shown: the gate's detail may quote graph strings
				return a.refused(&rep, proposals, string(v.Reason), &Refusal{"the gate rejected it: " + string(v.Reason) + gateAdvice[v.Reason]})
			}
			return fail("the gate gave no verdict")
		}
		return fail("there is no tool %q", u.Name)
	}
	stop := a.converse(ctx, agentFirst(a, l, sigs, sigReads, entries, dismissed))
	if stop == StopAnswered && rep.cand == nil && proposals >= MaxProposals {
		stop = StopRefused
	}
	rep.Stop, rep.Calls, rep.Reads, rep.Invalid, rep.Spent, rep.Sections = stop, a.calls, a.reads, a.invalid, purse.Spent(), a.sections
	rep.FlipReads = a.flipReads
	if stop == StopStarved {
		rep.Starve = &Starve{PartAgent, a.starve}
	}
	return a, rep, nil
}

// restatesSignal says an insight or a change adds no number to the signals it cites: it would sit beside the detector's
// own finding with fewer words, since an agent's template names less of what is counted than a detector's. It adds none
// when every number it shows is one of a signal's, or when every percentage it shows is a signal's to the displayed tenth
// (the same share found again over other counts). A decision is an action, and says more than its numbers.
func restatesSignal(c findings.Candidate, sigs map[string]findings.Signal) (string, bool) {
	if c.Body.Kind() == "decision" {
		return "", false
	}
	// numbers are a text's values by decimal; shares by the tenth of a percent they are shown at
	numbers := func(r findings.Rendered) (all, shares map[string]bool) {
		all, shares = map[string]bool{}, map[string]bool{}
		for _, s := range r.Slots {
			n, isNum := s.V.(findings.Num)
			if !isNum {
				continue
			}
			all[n.D.String()] = true
			if _, pct := s.Unit.(findings.UnitPercent); pct {
				shares[n.D.Mul(decimal.NewFromInt(100)).Round(1).String()] = true
			}
		}
		return all, shares
	}
	shown, shownShares := numbers(c.Proof.Text)
	for h, sig := range sigs {
		if !slices.Contains(c.Signals, sig.ID()) || len(shown) == 0 {
			continue
		}
		own, ownShares := numbers(sig.Text)
		within := func(a, b map[string]bool) bool {
			for k := range a {
				if !b[k] {
					return false
				}
			}
			return len(a) > 0
		}
		if within(shown, own) || within(shownShares, ownShares) {
			return h, true
		}
	}
	return "", false
}

// refused is a proposal that did not pass, as the tool's error: the model may try again until it is out of proposals.
func (a *actor) refused(rep *agentRun, n int, reason string, err error) toolResult {
	rep.Refused = append(rep.Refused, reason)
	rep.Refusal = strings.TrimPrefix(rep.Refusal+" | "+clip(err.Error(), maxRefusal), " | ")
	r := fail("%v", err)
	r.end = n >= MaxProposals
	return r
}

// gateAdvice says what to change for each reason the gate rejects a proposal, in words that hold no data: the gate's own
// detail may quote graph strings and is never shown.
var gateAdvice = map[findings.Reason]string{
	findings.SmallSample:  " (a min_support claim's records fall below the floor: read a larger group, or end with nothing)",
	findings.ClaimFalse:   " (a claim does not hold on the answers you cite: state only what they show)",
	findings.BadConst:     " (a named threshold is not one this finding may use: compare to the thresholds of its family, min_support to n_min)",
	findings.UntiedNumber: " (a slot shows a number no claim of yours holds: bind it to an operand over reads your claims cite)",
	findings.Unaimed:      " (a target is in no answer you cite: aim only at entities a cited read shows)",
	findings.Unflippable:  " (a decision needs a flip: rest it on a holds claim over an explain read, or on a threshold claim)",
	findings.BadText:      " (an option or tradeoff holds a number, a name or a word the data uses: write it with plain other words)",
	findings.Unfilled:     " (a read depends on a property that is mostly empty: use another)",
	findings.Inadmissible: " (a cited read is not one the gate can replay: cite reads you made or were given)",
}
