package foundryfindingsworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// enrich adds what detectors leave to the worker: the stored evidence of up to three of a candidate's
// targets (its provenance), the rule violations behind a breaks finding, and for a flag why it holds on
// up to three entities (an explain). Each is a code-made read at the run's asked_at, recorded with the
// others; one that fails is left out, never an error of the run (but a stale load or a paused database is).
func (rc *runCtx) enrich(ctx context.Context, c *findings.Candidate) error {
	if len(c.Proof.Evidence)+2*findings.MaxProvenance > findings.MaxEvidence || rc.rd.Spent() {
		return nil
	}
	type wanted struct {
		id    findings.EvidenceID
		read  json.RawMessage
		why   bool
		prov  bool
		claim findings.ClaimID
	}
	var want []wanted
	if len(c.Proof.Claims) == 0 {
		return nil
	}
	first := c.Proof.Claims[0].ID
	for _, ident := range c.Signals {
		parts := findings.KeyParts(string(ident))
		switch {
		case c.Family == model.FamilyBreaks && len(parts) >= 3 && parts[0] == "breaks":
			read := jsonOf(map[string]any{"violations": map[string]any{"constraint": parts[2], "limit": 5}})
			want = append(want, wanted{id: "p1", read: read, prov: true})
		case c.Family == model.FamilyFlags && len(parts) >= 3 && parts[0] == "holds":
			pred := "derived:" + parts[1]
			sample, err := rc.sampleFlag(ctx, pred)
			if err != nil {
				return err
			}
			for i, e := range sample {
				read := jsonOf(map[string]any{"explain": map[string]any{"pred": pred, "args": []any{map[string]string{"type": e.Type, "id": e.ID}}}})
				want = append(want, wanted{id: findings.EvidenceID(fmt.Sprintf("x%d", i+1)), read: read, why: true, claim: first})
			}
		}
	}
	if len(want) == 0 {
		for _, t := range c.Targets {
			if t.Key != findings.ByEntityKey || len(want) >= findings.MaxProvenance {
				continue
			}
			read := jsonOf(map[string]any{"evidence": map[string]any{"entity": map[string]string{"type": t.Type, "id": t.ID}, "limit": 5}})
			want = append(want, wanted{id: findings.EvidenceID(fmt.Sprintf("p%d", len(want)+1)), read: read, prov: true})
		}
	}
	if len(want) == 0 {
		return nil
	}
	reads := make([]json.RawMessage, len(want))
	for i, w := range want {
		reads[i] = w.read
	}
	reply, err := rc.rd.Read(ctx, reads)
	var re *ReadError
	switch {
	case errors.Is(err, ErrStale):
		return ErrStale
	case errors.As(err, &re) && (re.Why == ReadPaused || re.Why == ReadBusy):
		return rc.stopFor(err)
	case err != nil || reply.Overlapped:
		return nil
	}
	for i, w := range want {
		a, ok := reply.Outcomes[i].(findings.Answered)
		if !ok || a.Unfilled {
			continue
		}
		ev, err := findings.NewEvidence(w.id, w.read, findings.AtLive{Stamp: reply.Stamp}, a.Answer)
		if err != nil {
			continue
		}
		if w.why {
			if holds, err := findings.ExplainHolds(a.Answer); err != nil || !holds {
				continue
			}
			c.Proof.Why = append(c.Proof.Why, findings.WhyChain{Claim: w.claim, Evidence: w.id})
		}
		if w.prov && len(c.Proof.Provenance) < findings.MaxProvenance {
			c.Proof.Provenance = append(c.Proof.Provenance, w.id)
		}
		c.Proof.Evidence = append(c.Proof.Evidence, ev)
		rc.remember(w.read, a.Answer)
		rc.names.learn(a.Answer)
	}
	return nil
}

// sampleFlag is up to three entities a flag holds on, from one pattern read per flag a run.
func (rc *runCtx) sampleFlag(ctx context.Context, pred string) ([]findings.EntityRef, error) {
	if s, ok := rc.flagSamples[pred]; ok {
		return s, nil
	}
	if rc.flagSamples == nil {
		rc.flagSamples = map[string][]findings.EntityRef{}
	}
	rc.flagSamples[pred] = nil
	read := jsonOf(map[string]any{"pattern": map[string]any{"pred": pred, "args": []any{nil}}})
	reply, err := rc.rd.Read(ctx, []json.RawMessage{read})
	var re *ReadError
	switch {
	case errors.Is(err, ErrStale):
		return nil, ErrStale
	case errors.As(err, &re) && (re.Why == ReadPaused || re.Why == ReadBusy):
		return nil, rc.stopFor(err)
	case err != nil || reply.Overlapped:
		return nil, nil
	}
	a, ok := reply.Outcomes[0].(findings.Answered)
	if !ok {
		return nil, nil
	}
	var res struct {
		Rows []struct {
			Args []findings.EntityRef `json:"args"`
		} `json:"rows"`
	}
	if json.Unmarshal(a.Answer, &res) != nil {
		return nil, nil
	}
	rc.remember(read, a.Answer)
	for _, row := range res.Rows {
		if len(row.Args) == 1 && len(rc.flagSamples[pred]) < findings.MaxProvenance {
			rc.flagSamples[pred] = append(rc.flagSamples[pred], row.Args[0])
		}
	}
	return rc.flagSamples[pred], nil
}
