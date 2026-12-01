package findings

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// attachPair is a detector's insight over two reads and an agent's finding of the same fingerprint: its read of the
// first count is the detector's, under the handle r1, and its claim of enough support is the one the detector makes.
func attachPair(t *testing.T) (base, agent Verified) {
	t.Helper()
	st := Stamp{LoadID: testLoad, VersionID: testVersion, State: newState, AskedOn: today}
	read := func(n string) json.RawMessage {
		return json.RawMessage(`{"query":{"start":{"type":"` + n + `"},"terminal":{"kind":"count"}}}`)
	}
	ev := func(id string, r json.RawMessage, n int) Evidence {
		e, err := NewEvidence(EvidenceID(id), r, AtLive{st}, countAnswer(n), "/result/count")
		require.NoError(t, err)
		return e
	}
	support := func(id string) Claim {
		return MinSupport{N: Ref{EvidenceID(id), "/result/count"}, AtLeast: Const{Name: "n_min", V: NumInt(30)}}
	}
	base = Verified{Fingerprint: "fp", Scores: Scores{Relevance: 1, Magnitude: 0.5, Confidence: 1, Novelty: 1}, Candidate: Candidate{
		Origin: FromDetector{ID: "breaks"}, Family: model.FamilyBreaks, Tab: model.TabHealth, Signals: []SignalID{"s"},
		Body:  Insight{Claims: []ClaimID{"c1"}},
		Proof: Proof{Evidence: []Evidence{ev("e1", read("Invoice"), 412)}, Claims: []Named[Claim]{{"c1", support("e1")}}},
	}}
	agent = Verified{Fingerprint: "fp", Scores: Scores{Relevance: 1, Magnitude: 0.9, Confidence: 1, Novelty: 1}, Candidate: Candidate{
		Origin: FromAgent{Lens: "risk"}, Family: model.FamilyBreaks, Tab: model.TabHealth, Signals: []SignalID{"s"},
		Body: Insight{Claims: []ClaimID{"c1", "c2"}},
		Proof: Proof{Evidence: []Evidence{ev("r1", read("Invoice"), 412), ev("r2", read("Ticket"), 61)}, Claims: []Named[Claim]{
			{"c1", support("r1")},
			{"c2", Compare{L: Ref{"r2", "/result/count"}, Op: Gt, R: Const{Name: "zero", V: NumInt(0)}}},
		}},
	}}
	return base, agent
}

func TestAnAgentFindingOfADetectorsFingerprintJoinsTheDetectorsFinding(t *testing.T) {
	base, agent := attachPair(t)
	got, err := Attach(base, agent)
	require.NoError(t, err)

	assert.Equal(t, FromDetector{ID: "breaks"}, got.Candidate.Origin, "the detector's finding stays the detector's")
	assert.Equal(t, base.Scores, got.Scores, "its scores are not the model's")
	assert.Equal(t, base.Candidate.Signals, got.Candidate.Signals)
	ids := func(p Proof) (ev []EvidenceID, cl []ClaimID) {
		for _, e := range p.Evidence {
			ev = append(ev, e.ID)
		}
		for _, c := range p.Claims {
			cl = append(cl, c.ID)
		}
		return
	}
	ev, cl := ids(got.Candidate.Proof)
	assert.Equal(t, []EvidenceID{"e1", "r2"}, ev, "the read both carry is one evidence")
	assert.Equal(t, []ClaimID{"c1", "ac2"}, cl, "the claim both carry is one claim, the agent's other claim is added")
	assert.Equal(t, Insight{Claims: []ClaimID{"c1", "ac2"}}, got.Candidate.Body)
	assert.Len(t, got.ReadKeys, 2, "what a viewer's admit is asked about: both reads")
	require.NoError(t, got.Candidate.Proof.Check())

	// the original is not changed in place
	assert.Len(t, base.Candidate.Proof.Claims, 1)
	assert.Equal(t, Insight{Claims: []ClaimID{"c1"}}, base.Candidate.Body)
}

func TestAnAttachedClaimCitesTheEvidenceItJoined(t *testing.T) {
	base, agent := attachPair(t)
	agent.Candidate.Proof.Claims = append(agent.Candidate.Proof.Claims, Named[Claim]{"c3", Compare{
		L: Ratio{N: Ref{"r2", "/result/count"}, D: Ref{"r1", "/result/count"}}, Op: Lt, R: Const{Name: "one", V: NumInt(1)}}})
	agent.Candidate.Body = Insight{Claims: []ClaimID{"c1", "c2", "c3"}}
	got, err := Attach(base, agent)
	require.NoError(t, err)
	last := got.Candidate.Proof.Claims[len(got.Candidate.Proof.Claims)-1]
	assert.Equal(t, ClaimID("ac3"), last.ID)
	assert.Equal(t, []EvidenceID{"r2", "e1"}, ClaimRefs(last.V), "r1 is the proof's e1")
}

func TestAChangeKeepsItsReadsAndGainsTheAgentsClaims(t *testing.T) {
	base, agent := attachPair(t)
	base.Candidate.Body = Change{Before: "e1", After: "e1", Dir: model.DirUp, Claims: []ClaimID{"c1"}}
	agent.Candidate.Body = Change{Before: "r1", After: "r2", Dir: model.DirUp, Claims: []ClaimID{"c1", "c2"}}
	got, err := Attach(base, agent)
	require.NoError(t, err)
	assert.Equal(t, Change{Before: "e1", After: "e1", Dir: model.DirUp, Claims: []ClaimID{"c1", "ac2"}}, got.Candidate.Body)
}

func TestAnAttachRefusesWhatCannotJoin(t *testing.T) {
	cases := map[string]func(base, agent *Verified){
		"another fingerprint":       func(_, a *Verified) { a.Fingerprint = "other" },
		"a row not the detector's":  func(b, _ *Verified) { b.Candidate.Origin = FromAgent{Lens: "goal"} },
		"a finding not the agent's": func(_, a *Verified) { a.Candidate.Origin = FromDetector{ID: "breaks"} },
		"a decision": func(_, a *Verified) {
			a.Candidate.Body = Decision{}
		},
		"an id of another read": func(_, a *Verified) {
			// the agent's r2 is the proof's e1 id, over another read
			a.Candidate.Proof.Evidence[1].ID = "e1"
		},
		"a claim that does not hold": func(_, a *Verified) {
			a.Candidate.Proof.Claims[1].V = Compare{L: Ref{"r2", "/result/count"}, Op: Lt, R: Const{Name: "zero", V: NumInt(0)}}
		},
		"more claims than a proof holds": func(_, a *Verified) {
			for i := range MaxClaims {
				a.Candidate.Proof.Claims = append(a.Candidate.Proof.Claims, Named[Claim]{ClaimID("x" + string(rune('a'+i))),
					Compare{L: Ref{"r2", "/result/count"}, Op: Gt, R: Const{Name: "zero", V: NumInt(int64(-i))}}})
			}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			base, agent := attachPair(t)
			mutate(&base, &agent)
			_, err := Attach(base, agent)
			assert.ErrorIs(t, err, ErrNoAttach)
		})
	}
}
