package foundryfindingsworker

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"sort"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Sizes the findings table holds (its CHECKs): a finding past them is rejected, never written.
const (
	maxTextBytes    = 4 << 10
	maxBodyBytes    = 16 << 10
	maxContextBytes = 64 << 10
	maxProofBytes   = 256 << 10
)

// segmentJSON is a text segment as text_json keeps it: words, or a value that cites its evidence.
type segmentJSON struct {
	Text     string `json:"text,omitempty"`
	Value    string `json:"value,omitempty"`
	Slot     string `json:"slot,omitempty"`
	Evidence string `json:"evidence,omitempty"`
	Pointer  string `json:"pointer,omitempty"`
}

func segmentsJSON(segs []findings.Segment) json.RawMessage {
	out := make([]segmentJSON, len(segs))
	for i, s := range segs {
		switch s := s.(type) {
		case findings.Text:
			out[i] = segmentJSON{Text: s.S}
		case findings.SegmentValue:
			out[i] = segmentJSON{Value: s.Display, Slot: s.Slot, Evidence: string(s.E), Pointer: s.Pointer}
		}
	}
	return jsonOf(out)
}

type targetJSON struct {
	Type  string `json:"type"`
	ID    string `json:"id"`
	Key   string `json:"key"`
	Label string `json:"label,omitempty"`
}

// writeOf is a verified candidate as the store publishes it: what happened to it (event) and what it says.
func (rc *runCtx) writeOf(v findings.Verified, event findings.Event) (store.FoundryFindingWrite, error) {
	c := v.Candidate
	proof, err := findings.MarshalProof(c.Proof)
	if err != nil {
		return store.FoundryFindingWrite{}, fmt.Errorf("proof: %w", err)
	}
	body, err := findings.MarshalBody(c.Body)
	if err != nil {
		return store.FoundryFindingWrite{}, fmt.Errorf("body: %w", err)
	}
	sum := sha256.Sum256(proof)
	targets := make([]targetJSON, len(c.Targets))
	for i, t := range c.Targets {
		targets[i] = targetJSON{Type: t.Type, ID: t.ID, Key: string(t.Key), Label: t.Label}
	}
	challenge := c.Challenge
	if challenge == "" {
		challenge = model.ChallengeNone
	}
	w := store.FoundryFindingWrite{
		Fingerprint: v.Fingerprint, Event: event, Kind: c.Body.Kind(), Family: c.Family, Tab: c.Tab, Origin: c.Origin.Name(), Challenge: challenge,
		Score: v.Scores.Value(), Relevance: v.Scores.Relevance, Magnitude: v.Scores.Magnitude, Confidence: v.Scores.Confidence, Novelty: v.Scores.Novelty,
		Template: string(c.Proof.Text.Template),
		Text:     segmentsJSON(c.Proof.Text.Segments(rc.names)), Body: body, Targets: jsonOf(targets), Context: jsonOf(v.Context), ReadKeys: jsonOf(v.ReadKeys),
		QuotedDocs: jsonOf(quotedDocs(c.Proof)), Proof: proof, ProofHash: hex.EncodeToString(sum[:]), AskedOn: rc.asked.Time(),
	}
	switch {
	case len(w.Text) > maxTextBytes:
		return w, fmt.Errorf("text is %d bytes", len(w.Text))
	case len(w.Body) > maxBodyBytes:
		return w, fmt.Errorf("body is %d bytes", len(w.Body))
	case len(w.Context) > maxContextBytes:
		return w, fmt.Errorf("context is %d bytes", len(w.Context))
	case len(w.Proof) > maxProofBytes:
		return w, fmt.Errorf("proof is %d bytes", len(w.Proof))
	}
	if _, detector := c.Origin.(findings.FromDetector); detector && len(c.Signals) > 0 {
		w.Identities = jsonOf(c.Signals)
	}
	if lead, ok := c.Body.(findings.Lead); ok {
		identity := lead.Identity
		if identity == "" {
			identity = lead.Subject.ID
		}
		rank := v.Scores.Magnitude
		w.GoalID, w.CriteriaRev, w.RankValue = string(lead.Goal), lead.CriteriaRev, &rank
		w.Subject = &model.FoundryFindingsSubject{Type: lead.Subject.Type, ID: lead.Subject.ID, Hash: store.FoundrySubjectHash(lead.Subject.Type, identity)}
	} else if c.Goal != "" {
		w.GoalID = string(c.Goal)
	}
	return w, nil
}

// quotedDocs are the documents a proof's evidence quotes (an `evidence` read's `quote` items), so a
// document's deletion strips the proofs that cite it.
func quotedDocs(p findings.Proof) []string {
	seen := map[string]bool{}
	for _, ev := range p.Evidence {
		var a struct {
			Items []struct {
				Kind  string `json:"kind"`
				DocID string `json:"doc_id"`
			} `json:"items"`
			Evidence []struct {
				Kind  string `json:"kind"`
				DocID string `json:"doc_id"`
			} `json:"evidence"`
		}
		if json.Unmarshal(ev.Answer, &a) != nil {
			continue
		}
		for _, it := range slices.Concat(a.Items, a.Evidence) {
			if it.Kind == "quote" && it.DocID != "" {
				seen[it.DocID] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for d := range seen {
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}

func hashOf(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// put records a write for a fingerprint: a Seen beats a Lost, and of two Seens (twins: one lead under two
// subjects) the higher scoring proof stays.
func (rc *runCtx) put(w store.FoundryFindingWrite) {
	if old, ok := rc.writes[w.Fingerprint]; ok {
		_, oldSeen := old.Event.(findings.Seen)
		_, newSeen := w.Event.(findings.Seen)
		if (oldSeen && !newSeen) || (oldSeen && newSeen && old.Score >= w.Score) || (!oldSeen && !newSeen) {
			return
		}
	}
	rc.writes[w.Fingerprint] = w
}

// lose records that an open finding no longer holds, for a reason.
func (rc *runCtx) lose(fingerprint string, reason model.FindingStaleReason) {
	rc.put(store.FoundryFindingWrite{Fingerprint: fingerprint, Event: findings.Lost{Reason: reason}})
}
