package swarm

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"

	"github.com/helixdb/helix-foundry/backend/findings"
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
