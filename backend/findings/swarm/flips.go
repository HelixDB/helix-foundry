package swarm

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Removal flips are made by code, never a model (§6 gate step 9): for each Holds claim a decision rests on, the
// explain read behind it lists the premises (a stated fact, a tested property) whose removal could end it; code
// asks the engine's `impact` read about up to MaxImpactReads of them and keeps those whose answer shows the
// predicate lost. A decision with no threshold margin and no verified removal is Unflippable at the gate.

// explainPred is the predicate an explain answer proves: the step at its root.
func explainPred(answer json.RawMessage) (string, bool) {
	var a struct {
		Root  *int `json:"root"`
		Steps []struct {
			Pred string `json:"pred"`
		} `json:"steps"`
	}
	if json.Unmarshal(answer, &a) != nil || a.Root == nil || *a.Root < 0 || *a.Root >= len(a.Steps) || a.Steps[*a.Root].Pred == "" {
		return "", false
	}
	return a.Steps[*a.Root].Pred, true
}

// addRemovalFlips adds to a decision's flips the removals the engine confirms end what it rests on, reading
// with the actor's allowance. It changes nothing when there is nothing to verify; a failed Read ends the actor
// as any read does. A decision has MaxImpactReads impact reads in all, whoever asks for them.
func (a *actor) addRemovalFlips(ctx context.Context, c *findings.Candidate) {
	d, isDecision := c.Body.(findings.Decision)
	if !isDecision {
		return
	}
	a.flipping = true
	defer func() { a.flipping = false }()
	for _, id := range d.RestsOn {
		cl, _ := c.Proof.ClaimByID(id)
		if _, holds := cl.(findings.Holds); !holds {
			continue
		}
		i := slices.IndexFunc(c.Proof.Why, func(w findings.WhyChain) bool { return w.Claim == id })
		if i < 0 {
			continue
		}
		why, _ := c.Proof.EvidenceByID(c.Proof.Why[i].Evidence)
		pred, ok := explainPred(why.Answer)
		leaves, err := findings.Leaves(why.Answer)
		if !ok || err != nil {
			continue
		}
		for _, leaf := range leaves {
			if a.impacts >= findings.MaxImpactReads || len(c.Proof.Evidence) >= findings.MaxEvidence {
				break
			}
			// a premise an explain tree tests twice is one removal
			if slices.ContainsFunc(d.Flips, func(f findings.Flip) bool { r, ok := f.(findings.RemovalFlip); return ok && r.Change == leaf }) {
				continue
			}
			item, err := findings.ImpactRead(leaf, pred)
			if err != nil {
				continue
			}
			reply, sent, _ := a.send(ctx, []json.RawMessage{item}, byCode)
			if !sent {
				return
			}
			a.impacts++
			o, answered := reply.Outcomes[0].(findings.Answered)
			if !answered {
				continue
			}
			ev, err := findings.NewEvidence(findings.EvidenceID("i"+strconv.Itoa(a.impacts)), item, findings.AtLive{Stamp: reply.Stamp}, o.Answer)
			if err != nil {
				continue
			}
			flip := findings.RemovalFlip{Change: leaf, Impact: ev.ID, Pred: pred}
			if findings.VerifyFlip(flip, findings.Proof{Evidence: []findings.Evidence{ev}}) != nil {
				continue
			}
			c.Proof.Evidence = append(c.Proof.Evidence, ev)
			c.Context = append(c.Context, item)
			d.Flips = append(d.Flips, flip)
		}
	}
	c.Body = d
}

// A decision says what it rests on in words code derives from the explains its Holds claims cite, not from what the
// model chose to call it: a decision whose claims all explain one derived rule is a decision about what that rule flags,
// its text names the rule in a name slot, and its family is flags, as far as the gate lets that family hold the
// thresholds it names.

// restsOnRule is the one derived rule the explains behind a decision's Holds claims prove, as the version names it.
func restsOnRule(c findings.Candidate) (string, bool) {
	d, isDecision := c.Body.(findings.Decision)
	if !isDecision {
		return "", false
	}
	rule := ""
	for _, id := range d.RestsOn {
		cl, _ := c.Proof.ClaimByID(id)
		if _, holds := cl.(findings.Holds); !holds {
			continue
		}
		i := slices.IndexFunc(c.Proof.Why, func(w findings.WhyChain) bool { return w.Claim == id })
		if i < 0 {
			return "", false
		}
		why, _ := c.Proof.EvidenceByID(c.Proof.Why[i].Evidence)
		pred, ok := explainPred(why.Answer)
		name, derived := strings.CutPrefix(pred, "derived:")
		if !ok || !derived || (rule != "" && rule != name) {
			return "", false
		}
		rule = name
	}
	return rule, rule != ""
}

// namesRule is c with every name slot of its text naming the rule, and, when asFlags, the family of what a rule flags.
func namesRule(c findings.Candidate, rule string, asFlags bool) findings.Candidate {
	slots := maps.Clone(c.Proof.Text.Slots)
	for name, s := range slots {
		if _, isName := s.Unit.(findings.UnitName); isName {
			slots[name] = findings.Slot{Unit: findings.UnitName{Kind: findings.NameRule, Name: rule}}
		}
	}
	c.Proof.Text.Slots = slots
	if asFlags {
		c.Family, c.Tab = model.FamilyFlags, findings.FamilyTab(model.FamilyFlags)
	}
	return c
}
