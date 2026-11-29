package swarm

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// A decision that rests on a population (the entities a rule flags, or a segment of them) can be ended by removing
// a premise of the rule for one of its members. A model need not propose that: code finds the rule in the query of a
// read the decision cites, picks a member of the population (a target the decision names, else the first row of the
// same query, narrowed to the segment the claims name), asks the engine to explain the rule for it and makes the removal
// flips from that explain as it does for a Holds claim the model wrote (§6 gate step 9). Every number, name and
// answer is an engine Read; the model only chose what to cite.

// maxFlipReads bounds the Read calls a decision's counter-read makes beyond the model's own allowance: the rows,
// the explain and MaxImpactReads impacts.
const maxFlipReads = 3 + findings.MaxImpactReads

// population is the rule a cited query keeps its entities by.
type population struct {
	evidence findings.EvidenceID
	// pred is the rule as the version names it (derived:renewal_due) and typ the type of the entities it flags.
	pred, typ string
	query     map[string]json.RawMessage
	// segment is the group of the read the claims name, when they name exactly one at position 0.
	segment *segmentOf
}

type segmentOf struct {
	prop string
	key  json.RawMessage
}

// ruleFilter is a query's test of a position's entities against a rule; grouping a return that groups by a property.
type ruleFilter struct {
	At    int
	Holds string
}

type grouping struct {
	GroupBy *struct {
		At   int
		Prop string
	} `json:"group_by"`
	At   int
	Prop string
}

var groupPointer = regexp.MustCompile(`^/result/groups/(\d+)/`)

// populations lists the rules the decision's cited queries filter by: `holds` at the start entity.
func (a *actor) populations(c findings.Candidate) []population {
	var out []population
	for _, ev := range c.Proof.Evidence {
		var item struct {
			Query map[string]json.RawMessage `json:"query"`
		}
		if json.Unmarshal(ev.Read, &item) != nil || item.Query == nil {
			continue
		}
		var q struct {
			Start   struct{ Type string }
			Filters []ruleFilter
			Return  map[string]grouping
		}
		raw, _ := json.Marshal(item.Query)
		if json.Unmarshal(raw, &q) != nil || q.Start.Type == "" {
			continue
		}
		for _, f := range q.Filters {
			if f.At != 0 || f.Holds == "" {
				continue
			}
			pred := ""
			for _, p := range []string{"derived:", ""} {
				if _, ok := a.env.Scene.Plan.Preds[p+f.Holds]; ok {
					pred = p + f.Holds
					break
				}
			}
			if pred == "" {
				continue
			}
			pop := population{evidence: ev.ID, pred: pred, typ: q.Start.Type, query: item.Query}
			pop.segment = segmentOfGroups(ev, q.Return)
			out = append(out, pop)
			break
		}
	}
	return out
}

// segmentOfGroups is the one group of a grouped read the claims point into, with the property it is grouped by.
func segmentOfGroups(ev findings.Evidence, ret map[string]grouping) *segmentOf {
	prop, at := "", 0
	for kind, r := range ret {
		switch {
		case kind == "aggregate" && r.GroupBy != nil:
			prop, at = r.GroupBy.Prop, r.GroupBy.At
		case kind == "group_count":
			prop, at = r.Prop, r.At
		}
	}
	if prop == "" || prop == "name" || at != 0 {
		return nil
	}
	groups := map[int]bool{}
	for p := range ev.Resolved {
		if m := groupPointer.FindStringSubmatch(p); m != nil {
			i, _ := strconv.Atoi(m[1])
			groups[i] = true
		}
	}
	if len(groups) != 1 {
		return nil
	}
	var doc struct {
		Result struct {
			Groups []struct {
				Key   json.RawMessage `json:"key"`
				Value json.RawMessage `json:"value"`
			} `json:"groups"`
		} `json:"result"`
	}
	if json.Unmarshal(ev.Answer, &doc) != nil {
		return nil
	}
	for i := range groups {
		if i >= len(doc.Result.Groups) {
			return nil
		}
		g := doc.Result.Groups[i]
		key := g.Key
		if len(key) == 0 {
			key = g.Value
		}
		if len(key) == 0 || string(key) == "null" {
			return nil
		}
		return &segmentOf{prop: prop, key: key}
	}
	return nil
}

// membersRead lists up to three entities of the population: the cited query's own start, steps and filters, with the
// segment's condition added and the rows of position 0 as its return.
func (p population) membersRead() (json.RawMessage, error) {
	q := map[string]json.RawMessage{}
	for k, v := range p.query {
		q[k] = v
	}
	if p.segment != nil {
		var start map[string]json.RawMessage
		if err := json.Unmarshal(q["start"], &start); err != nil {
			return nil, err
		}
		var where []json.RawMessage
		if len(start["where"]) > 0 {
			if err := json.Unmarshal(start["where"], &where); err != nil {
				return nil, err
			}
		}
		cond, _ := json.Marshal(map[string]any{"prop": p.segment.prop, "op": "=", "value": p.segment.key})
		start["where"], _ = json.Marshal(append(where, cond))
		q["start"], _ = json.Marshal(start)
	}
	q["return"] = json.RawMessage(`{"rows":{"columns":[{"at":0}],"limit":3}}`)
	enc, err := json.Marshal(q)
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]json.RawMessage{"query": enc})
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

// addPopulationFlips gives a decision with no removal flip the ones its population has. It leaves the candidate as it
// was when the engine confirms none, and says the family it had when it relabels it a flags decision: a decision that
// rests on the rule its goal counts is about what that rule flags.
func (a *actor) addPopulationFlips(ctx context.Context, c *findings.Candidate) (was model.FindingFamily) {
	d, isDecision := c.Body.(findings.Decision)
	if !isDecision || removals(d) > 0 ||
		len(c.Proof.Claims) >= findings.MaxClaims || len(c.Proof.Evidence)+1+findings.MaxImpactReads > findings.MaxEvidence {
		return ""
	}
	for _, pop := range a.populations(*c) {
		orig := *c
		orig.Proof.Claims = slices.Clone(c.Proof.Claims)
		orig.Proof.Why = slices.Clone(c.Proof.Why)
		orig.Proof.Evidence = slices.Clone(c.Proof.Evidence)
		orig.Context = slices.Clone(c.Context)
		od := d
		od.RestsOn, od.Flips = slices.Clone(d.RestsOn), slices.Clone(d.Flips)
		orig.Body = od

		var members []findings.EntityRef
		for _, t := range c.Targets {
			if t.Type == pop.typ && len(members) < 3 {
				members = append(members, findings.EntityRef{Type: t.Type, ID: t.ID})
			}
		}
		explained := a.explainMember(ctx, pop, members, c)
		if explained == "" && a.fatal == "" {
			if rows, err := pop.membersRead(); err == nil {
				if outs, _ := a.sendFlip(ctx, []json.RawMessage{rows}); len(outs) == 1 {
					if ans, ok := outs[0].(findings.Answered); ok {
						cells, _, _ := ans.Rows()
						c.Context = append(c.Context, rows)
						members = members[:0]
						for _, row := range cells {
							var e findings.EntityRef
							if len(row) > 0 && json.Unmarshal(row[0], &e) == nil && e.Type == pop.typ && e.ID != "" {
								members = append(members, e)
							}
						}
						explained = a.explainMember(ctx, pop, members, c)
					}
				}
			}
		}
		if a.fatal != "" || explained == "" {
			*c = orig
			if a.fatal != "" {
				return ""
			}
			continue
		}
		id := findings.ClaimID("c" + strconv.Itoa(len(c.Proof.Claims)+1))
		c.Proof.Claims = append(c.Proof.Claims, findings.Named[findings.Claim]{ID: id, V: findings.Holds{E: explained}})
		c.Proof.Why = append(c.Proof.Why, findings.WhyChain{Claim: id, Evidence: explained})
		d.RestsOn = append(d.RestsOn, id)
		c.Body = d
		a.addRemovalFlips(ctx, c)
		got, _ := c.Body.(findings.Decision)
		if removals(got) == 0 {
			*c = orig
			continue
		}
		a.counterFlips = removals(got)
		if a.countsRule(c.Goal, pop.pred) && c.Family != model.FamilyFlags {
			was = c.Family
			c.Family, c.Tab = model.FamilyFlags, findings.FamilyTab(model.FamilyFlags)
		}
		return was
	}
	return ""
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
