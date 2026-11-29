package swarm

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/helixdb/helix-foundry/backend/findings"
)

// A decision that rests on a population (the entities the rule its goal counts flags) can be ended by removing a premise
// of the rule for one of its members. A model need not write the Holds claim: code finds the rule in a query the decision
// cites, asks the engine to explain it for a target the decision names and makes the removal flips from that explain as
// it does for a Holds claim the model wrote (§6 gate step 9). Every number, name and answer is an engine Read; the model
// only chose what to cite and whom to aim at. A decision that names no target of the population gets none of this.

// maxFlipReads bounds the Read calls code makes for one decision: the MaxImpactReads impacts the plan allows (§6 gate
// step 9) and the explains of at most maxFlipExplains of its rules. They are outside the model's own allowance.
const (
	maxFlipExplains = 2
	maxFlipReads    = maxFlipExplains + findings.MaxImpactReads
)

// population is a rule the decision's goal counts and a cited query keeps its entities by.
type population struct {
	// pred is the rule as the version names it (derived:renewal_due) and typ the type of the entities it flags.
	pred, typ string
}

// ruleFilter is a query's test of a position's entities against a rule.
type ruleFilter struct {
	At    int
	Holds string
}

// populations lists the rules the decision's cited queries filter by (`holds` at the start entity) that its goal counts.
func (a *actor) populations(c findings.Candidate) []population {
	var out []population
	for _, ev := range c.Proof.Evidence {
		var item struct {
			Query struct {
				Start   struct{ Type string }
				Filters []ruleFilter
			}
		}
		if json.Unmarshal(ev.Read, &item) != nil || item.Query.Start.Type == "" {
			continue
		}
		for _, f := range item.Query.Filters {
			if f.At != 0 || f.Holds == "" {
				continue
			}
			for _, p := range []string{"derived:", ""} {
				if _, ok := a.env.Scene.Plan.Preds[p+f.Holds]; !ok {
					continue
				}
				pop := population{pred: p + f.Holds, typ: item.Query.Start.Type}
				if a.countsRule(c.Goal, pop.pred) && !slices.Contains(out, pop) {
					out = append(out, pop)
				}
				break
			}
		}
	}
	return out
}

// removals counts a decision's removal flips.
func removals(d findings.Decision) (n int) {
	for _, f := range d.Flips {
		if _, ok := f.(findings.RemovalFlip); ok {
			n++
		}
	}
	return n
}

// explainRead asks why the rule holds for the entity.
func explainRead(pred string, e findings.EntityRef) json.RawMessage {
	b, _ := json.Marshal(map[string]any{"explain": map[string]any{"pred": pred, "args": []findings.EntityRef{e}}})
	return b
}

// sendFlip is one Read call of the counter-read: code's, outside the model's allowance and counted by send. A refusal is
// an outcome to skip, not a bug: the entity is the engine's to decline.
func (a *actor) sendFlip(ctx context.Context, items []json.RawMessage) ([]findings.Outcome, *findings.Stamp) {
	a.flipping = true
	defer func() { a.flipping = false }()
	reply, sent, _ := a.send(ctx, items, byModel)
	if !sent {
		return nil, nil
	}
	return reply.Outcomes, &reply.Stamp
}

// addPopulationFlips gives a decision with no removal flip the ones its population has: the targets it names are
// explained, and what the engine confirms ends the decision becomes its flips. It leaves the candidate as it was when
// the engine confirms none.
func (a *actor) addPopulationFlips(ctx context.Context, c *findings.Candidate) {
	if d, isDecision := c.Body.(findings.Decision); !isDecision || removals(d) > 0 || len(c.Targets) == 0 ||
		len(c.Proof.Claims) >= findings.MaxClaims || len(c.Proof.Evidence)+1+findings.MaxImpactReads > findings.MaxEvidence {
		return
	}
	snapshot := func(c findings.Candidate) findings.Candidate {
		c.Proof.Claims = slices.Clone(c.Proof.Claims)
		c.Proof.Why = slices.Clone(c.Proof.Why)
		c.Proof.Evidence = slices.Clone(c.Proof.Evidence)
		c.Context = slices.Clone(c.Context)
		d, _ := c.Body.(findings.Decision)
		d.RestsOn, d.Flips = slices.Clone(d.RestsOn), slices.Clone(d.Flips)
		c.Body = d
		return c
	}
	for _, pop := range a.populations(*c) {
		orig := snapshot(*c)
		var members []findings.EntityRef
		for _, t := range c.Targets {
			if t.Type == pop.typ && len(members) < 3 {
				members = append(members, findings.EntityRef{Type: t.Type, ID: t.ID})
			}
		}
		explained := a.explainMember(ctx, pop, members, c)
		if a.fatal != "" || explained == "" {
			*c = orig
			if a.fatal != "" {
				return
			}
			continue
		}
		d, _ := c.Body.(findings.Decision)
		id := findings.ClaimID("c" + strconv.Itoa(len(c.Proof.Claims)+1))
		c.Proof.Claims = append(c.Proof.Claims, findings.Named[findings.Claim]{ID: id, V: findings.Holds{E: explained}})
		c.Proof.Why = append(c.Proof.Why, findings.WhyChain{Claim: id, Evidence: explained})
		d.RestsOn = append(d.RestsOn, id)
		c.Body = d
		a.addRemovalFlips(ctx, c)
		got, _ := c.Body.(findings.Decision)
		if removals(got) == 0 {
			*c = snapshot(orig)
			continue
		}
		a.counterFlips += removals(got)
		return
	}
}

// explainMember explains the population's rule for the first of the members it holds for and adds that explain to the
// candidate's proof, whose id it returns; empty when the rule holds for none.
func (a *actor) explainMember(ctx context.Context, pop population, members []findings.EntityRef, c *findings.Candidate) findings.EvidenceID {
	if len(members) == 0 {
		return ""
	}
	items := make([]json.RawMessage, len(members))
	for i, m := range members {
		items[i] = explainRead(pop.pred, m)
	}
	outs, stamp := a.sendFlip(ctx, items)
	for i, o := range outs {
		ans, ok := o.(findings.Answered)
		if !ok || ans.Unfilled {
			continue
		}
		if pred, ok := explainPred(ans.Answer); !ok || pred != pop.pred {
			continue
		}
		if leaves, err := findings.Leaves(ans.Answer); err != nil || len(leaves) == 0 {
			continue
		}
		ev, err := findings.NewEvidence("x1", items[i], findings.AtLive{Stamp: *stamp}, ans.Answer)
		if err != nil {
			continue
		}
		c.Proof.Evidence = append(c.Proof.Evidence, ev)
		c.Context = append(c.Context, items[i])
		return ev.ID
	}
	return ""
}

// countsRule says a goal's metric counts the entities the rule flags: its query filters by that rule.
func (a *actor) countsRule(goal findings.GoalID, pred string) bool {
	g, ok := a.env.Scene.Goals[goal]
	if !ok {
		return false
	}
	m, ok := g.Kind.(findings.Metric)
	if !ok {
		return false
	}
	var q struct{ Filters []ruleFilter }
	if json.Unmarshal(m.Query, &q) != nil {
		return false
	}
	return slices.ContainsFunc(q.Filters, func(f ruleFilter) bool {
		return f.At == 0 && f.Holds != "" && strings.TrimPrefix(pred, "derived:") == strings.TrimPrefix(f.Holds, "derived:")
	})
}
