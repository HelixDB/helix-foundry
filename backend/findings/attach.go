package findings

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// ErrNoAttach says an agent finding cannot join the detector finding of its fingerprint.
var ErrNoAttach = errors.New("the agent's claims cannot join the detector's finding")

// Attach is the plan's collision rule: an agent finding whose fingerprint is a detector's does not replace that
// row, it adds to it. The detector's finding stays whole (its words, targets, scores, challenge, provenance and
// every claim and read it rests on) and gains the agent's claims, its evidence and its why chains. A read both
// carry is one evidence, and a claim both carry (the same claim over the same reads) is one claim; the agent's
// other claims keep their text under an "a" prefix, so the claims of code and of the model stay told apart.
// Nothing the agent says reaches the row's text, scores or standing, so a model never demotes a detector finding,
// and each half was verified by the gate on its own: the union is checked to be well formed and to hold.
//
//	merged, err := Attach(detectorFinding, agentFinding)
//	merged.Candidate.Origin // still the detector's
func Attach(base, agent Verified) (Verified, error) {
	if base.Fingerprint != agent.Fingerprint {
		return Verified{}, fmt.Errorf("%w: another fingerprint", ErrNoAttach)
	}
	if _, ok := base.Candidate.Origin.(FromDetector); !ok {
		return Verified{}, fmt.Errorf("%w: the row is not a detector's", ErrNoAttach)
	}
	if _, ok := agent.Candidate.Origin.(FromAgent); !ok {
		return Verified{}, fmt.Errorf("%w: not an agent's finding", ErrNoAttach)
	}
	c := base.Candidate
	c.Proof.Evidence = slices.Clone(c.Proof.Evidence)
	c.Proof.Claims = slices.Clone(c.Proof.Claims)
	c.Proof.Why = slices.Clone(c.Proof.Why)

	// the agent's evidence: one of the proof's own when it is the same read with the same answer, else added
	evidence := map[EvidenceID]EvidenceID{}
	for _, ev := range agent.Candidate.Proof.Evidence {
		same := slices.IndexFunc(c.Proof.Evidence, func(have Evidence) bool {
			if have.ID == ev.ID {
				return have.Hash == ev.Hash
			}
			a, errA := ReadKey(have.Read)
			b, errB := ReadKey(ev.Read)
			return errA == nil && errB == nil && a == b && have.Hash == ev.Hash
		})
		switch {
		case same >= 0:
			evidence[ev.ID] = c.Proof.Evidence[same].ID
		case slices.ContainsFunc(c.Proof.Evidence, func(have Evidence) bool { return have.ID == ev.ID }):
			return Verified{}, fmt.Errorf("%w: evidence %s names another read", ErrNoAttach, ev.ID)
		default:
			evidence[ev.ID] = ev.ID
			c.Proof.Evidence = append(c.Proof.Evidence, ev)
		}
	}

	// the agent's claims, over the proof's evidence ids
	claims := map[ClaimID]ClaimID{}
	for _, cl := range agent.Candidate.Proof.Claims {
		v, err := renameEvidence(cl.V, evidence)
		if err != nil {
			return Verified{}, fmt.Errorf("%w: %v", ErrNoAttach, err)
		}
		raw, err := json.Marshal(encClaim(v))
		if err != nil {
			return Verified{}, fmt.Errorf("%w: %v", ErrNoAttach, err)
		}
		same := slices.IndexFunc(c.Proof.Claims, func(have Named[Claim]) bool {
			got, err := json.Marshal(encClaim(have.V))
			return err == nil && bytes.Equal(got, raw)
		})
		if same >= 0 {
			claims[cl.ID] = c.Proof.Claims[same].ID
			continue
		}
		id := "a" + cl.ID
		if _, taken := c.Proof.ClaimByID(id); taken {
			return Verified{}, fmt.Errorf("%w: claim %s is taken", ErrNoAttach, id)
		}
		claims[cl.ID] = id
		c.Proof.Claims = append(c.Proof.Claims, Named[Claim]{ID: id, V: v})
	}
	for _, w := range agent.Candidate.Proof.Why {
		w = WhyChain{Claim: claims[w.Claim], Evidence: evidence[w.Evidence]}
		if !slices.Contains(c.Proof.Why, w) {
			c.Proof.Why = append(c.Proof.Why, w)
		}
	}

	// the body names the claims it states
	var agentClaims []ClaimID
	switch b := agent.Candidate.Body.(type) {
	case Insight:
		agentClaims = b.Claims
	case Change:
		agentClaims = b.Claims
	default:
		return Verified{}, fmt.Errorf("%w: a %T", ErrNoAttach, b)
	}
	add := func(have []ClaimID) []ClaimID {
		have = slices.Clone(have)
		for _, id := range agentClaims {
			if m := claims[id]; !slices.Contains(have, m) {
				have = append(have, m)
			}
		}
		return have
	}
	switch b := c.Body.(type) {
	case Insight:
		b.Claims = add(b.Claims)
		c.Body = b
	case Change:
		b.Claims = add(b.Claims)
		c.Body = b
	default:
		return Verified{}, fmt.Errorf("%w: a %T", ErrNoAttach, b)
	}

	if len(c.Proof.Evidence) > MaxEvidence || len(c.Proof.Claims) > MaxClaims {
		return Verified{}, fmt.Errorf("%w: %d evidence and %d claims; at most %d and %d", ErrNoAttach, len(c.Proof.Evidence), len(c.Proof.Claims), MaxEvidence, MaxClaims)
	}
	if err := c.Proof.Check(); err != nil {
		return Verified{}, fmt.Errorf("%w: %v", ErrNoAttach, err)
	}
	for _, cl := range c.Proof.Claims {
		if res, err := Eval(cl.V, c.Proof.Evidence); err != nil || !res.Holds {
			return Verified{}, fmt.Errorf("%w: claim %s does not hold", ErrNoAttach, cl.ID)
		}
	}
	context, keys, err := contextOf(c)
	if err != nil {
		return Verified{}, fmt.Errorf("%w: %v", ErrNoAttach, err)
	}
	return Verified{Fingerprint: base.Fingerprint, Candidate: c, Scores: base.Scores, Context: context, ReadKeys: keys}, nil
}

// renameEvidence is a claim over other evidence ids: its encoding with each id of the map replaced.
func renameEvidence(c Claim, ids map[EvidenceID]EvidenceID) (Claim, error) {
	raw, err := json.Marshal(encClaim(c))
	if err != nil {
		return nil, err
	}
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			for k, x := range v {
				if id, ok := x.(string); ok && k == "e" {
					if to, ok := ids[EvidenceID(id)]; ok {
						v[k] = string(to)
					}
					continue
				}
				walk(x)
			}
		case []any:
			for _, x := range v {
				walk(x)
			}
		}
	}
	walk(v)
	if raw, err = json.Marshal(v); err != nil {
		return nil, err
	}
	return decClaim(raw)
}
