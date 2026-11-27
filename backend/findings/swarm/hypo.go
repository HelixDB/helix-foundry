package swarm

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// hypothesize registers a dated `Watch` hypothesis (§6): a pattern a model expects to hold on records that did not
// exist when it was registered. The model writes the same typed claims and template as a proposal over reads it made;
// code checks them on today's data (gate steps 1 to 7, so a claim that does not hold now is not worth watching),
// binds the reads to the records dated after registration, and hands the notebook a hypothesis whose state only code
// ever changes. The model sees `registered` or `refused{reason}`.

type hypothesisIn struct {
	Family   string             `json:"family,omitempty"`
	Claims   []claimIn          `json:"claims"`
	Dir      string             `json:"dir"`
	Dated    findings.DatedProp `json:"dated"`
	Template string             `json:"template"`
	Slots    map[string]slotIn  `json:"slots"`
	Goal     string             `json:"goal,omitempty"`
}

// hypothesizer is what the tool needs of its conversation.
type hypothesizer struct {
	a      *actor
	parser *Parser
	// origin and goal are fixed by who is asking: a lens may name a goal, a hunter's is its own.
	origin findings.HypOrigin
	goal   *findings.GoalID
	// fixedGoal says the goal is not the model's to choose.
	fixedGoal bool
}

func (h hypothesizer) run(ctx context.Context, input json.RawMessage) toolResult {
	if h.a.run.hyps >= MaxHypotheses {
		return fail("refused: %d hypotheses are registered this run", MaxHypotheses)
	}
	hyp, why := h.build(input)
	if why != "" {
		return ok(map[string]string{"refused": why})
	}
	if err := h.a.env.Notebook.Register(ctx, hyp); err != nil {
		switch {
		case errors.Is(err, findings.ErrDismissed):
			why = "dismissed: a person dismissed this"
		case errors.Is(err, findings.ErrExists):
			why = "it is already registered"
		case errors.Is(err, findings.ErrFull):
			why = "the notebook is full"
		case errors.Is(err, findings.ErrUnpowered):
			why = "it could never be confirmed"
		default:
			why = "it could not be saved"
		}
		return ok(map[string]string{"refused": why})
	}
	h.a.run.hyps++
	h.a.registered = append(h.a.registered, hyp.Fingerprint)
	return ok(map[string]string{"registered": "yes"})
}

// build parses and pre-checks a hypothesis; why is "" when it is one.
func (h hypothesizer) build(input json.RawMessage) (findings.Hypothesis, string) {
	a, sc := h.a, h.a.env.Scene
	var in hypothesisIn
	if err := decode(input, &in); err != nil {
		return findings.Hypothesis{}, err.Error()
	}
	refused := func(err error) (findings.Hypothesis, string) { return findings.Hypothesis{}, err.Error() }
	dated := in.Dated
	if t, found := sc.Schema.Types[dated.Type]; !found || t.Props[dated.Prop] != findings.PropDate {
		return findings.Hypothesis{}, "dated is a day-precise date property of a type of the version"
	}
	dir, err := direction(in.Dir)
	if err != nil {
		return refused(err)
	}
	ids := map[string]findings.EvidenceID{}
	var order []string
	b := &build{Parser: h.parser, ptrs: map[string]map[string]bool{}, ids: func(handle string) findings.EvidenceID {
		if id, found := ids[handle]; found {
			return id
		}
		id := findings.EvidenceID("w" + strconv.Itoa(len(ids)+1))
		ids[handle] = id
		order = append(order, handle)
		return id
	}}
	if len(in.Claims) == 0 || len(in.Claims) > findings.MaxClaims {
		return findings.Hypothesis{}, "1 to 12 claims"
	}
	var named []findings.Named[findings.Claim]
	var whys []findings.WhyChain
	for i, c := range in.Claims {
		if c.Kind == "holds" || c.Kind == "ranked" {
			return findings.Hypothesis{}, "a watch rests on counts of queries: use compare, min_support, non_empty or two_prop"
		}
		nc, err := b.claim(i, c, &whys)
		if err != nil {
			return refused(err)
		}
		named = append(named, nc)
	}
	tid, slots, err := b.text(proposalIn{Template: in.Template, Slots: in.Slots}, model.FindingEmerging)
	if err != nil {
		return refused(err)
	}
	evidence, err := b.evidence()
	if err != nil {
		return refused(err)
	}
	for name, s := range slots {
		if s.Operand == nil {
			continue
		}
		v, err := findings.Resolve(s.Operand, evidence)
		if err != nil {
			return findings.Hypothesis{}, "slot " + name + ": " + err.Error()
		}
		s.V = v
		slots[name] = s
	}
	// the reads, bound to records dated after registration
	reads := make([]json.RawMessage, 0, len(order))
	starts := false
	var queries []json.RawMessage
	for _, handle := range order {
		r, _ := a.log.Get(handle)
		if k, _ := readKind(r.Item); k != "query" {
			return findings.Hypothesis{}, "a watch rests on query reads; " + handle + " is not one"
		}
		if _, err := findings.Restrict(r.Item, dated, sc.Stamp.AskedOn); err != nil {
			return findings.Hypothesis{}, handle + ": " + err.Error()
		}
		if ts := typesOf(r.Item); len(ts) > 0 && ts[0] == dated.Type {
			starts = true
		}
		reads = append(reads, r.Item)
		queries = append(queries, queryOf(r.Item))
	}
	if !starts {
		return findings.Hypothesis{}, "dated names a type none of your reads starts from"
	}
	family := model.FindingFamily(in.Family)
	if !slices.Contains(h.parser.Lens.Families, family) {
		return findings.Hypothesis{}, "family is one of the lens's families"
	}
	goal := h.goal
	if !h.fixedGoal && in.Goal != "" {
		g := findings.GoalID(in.Goal)
		if gg, found := sc.Goals[g]; !found || gg.Status != findings.GoalActive {
			return findings.Hypothesis{}, "goal is not an active goal"
		}
		goal = &g
	}
	subject, err := findings.AgentSubject(queries)
	if err != nil {
		return refused(err)
	}
	spec := findings.WatchSpec{Reads: reads, Dated: dated, Claims: named, Template: tid, Slots: slots}
	claimIDs := make([]findings.ClaimID, len(named))
	for i, c := range named {
		claimIDs[i] = c.ID
	}
	lens := h.parser.Lens.Name
	if hh, hunter := h.origin.(findings.HypHunter); hunter {
		lens = "hunter:" + string(hh.GoalID)
	}
	c := findings.Candidate{
		Origin: findings.FromAgent{Lens: lens, PromptVersion: sc.PromptVersion}, Family: family, Tab: findings.FamilyTab(family),
		Body: findings.Emerging{Claims: claimIDs, Since: sc.Stamp.AskedOn}, Subject: subject, Dir: dir,
		Proof:   findings.Proof{Evidence: evidence, Claims: named, Text: findings.Rendered{Template: tid, Slots: slots}},
		Context: a.log.Items(), Refute: findings.NotRefuted{}, Magnitude: MagnitudeFloor, TimeDep: timeDep(nil, evidence),
	}
	if goal != nil {
		c.Goal = *goal
	}
	fingerprint, err := findings.Fingerprint(c)
	if err != nil {
		return refused(err)
	}
	// The gate holds an emerging candidate to reads limited to records after registration, which cannot hold
	// today. What is checked now is that the same claims, over the same reads, hold on today's data: the proof
	// as an insight.
	asInsight := c
	asInsight.Body = findings.Insight{Claims: claimIDs}
	asInsight.Dir = ""
	v := a.env.Gate.Verify(asInsight, a.forbidden)
	if _, verified := v.(findings.Verified); !verified {
		rej, _ := v.(findings.Rejected)
		return findings.Hypothesis{}, "it does not hold today: " + string(rej.Reason)
	}
	test, err := spec.Marshal()
	if err != nil {
		return refused(err)
	}
	return findings.Hypothesis{
		Fingerprint: fingerprint, GoalID: goal, Origin: h.origin, Test: test,
		Registered: findings.Registered{At: sc.Now, Load: sc.Stamp.State, Point: sc.Stamp.AskedOn},
		State:      model.HypWatching{}, Score: c.Magnitude,
	}, ""
}
