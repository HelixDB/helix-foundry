package foundryfindingsworker

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// agentTwin is the finding of the agent lens that reached the detector's finding's fingerprint: the same reads and
// claims, one claim more (a count of 61 above zero) over a read of its own, and the score it is given.
func agentTwin(t *testing.T, v findings.Verified, magnitude float64) findings.Verified {
	t.Helper()
	read := []byte(`{"query":` + countQuery("Ticket", "count") + `}`)
	extra, err := findings.NewEvidence("r9", read, v.Candidate.Proof.Evidence[0].At, json.RawMessage(countAnswer(61)), "/result/count")
	require.NoError(t, err)
	c := v.Candidate
	c.Origin = findings.FromAgent{Lens: "risk", PromptVersion: "p1"}
	c.Proof.Evidence = append(slices.Clone(c.Proof.Evidence), extra)
	c.Proof.Claims = append(slices.Clone(c.Proof.Claims), findings.Named[findings.Claim]{ID: "c9",
		V: findings.Compare{L: findings.Ref{E: "r9", Pointer: "/result/count"}, Op: findings.Gt, R: findings.Const{Name: "zero", V: findings.NumInt(0)}}})
	switch b := c.Body.(type) {
	case findings.Insight:
		c.Body = findings.Insight{Claims: append(slices.Clone(b.Claims), "c9")}
	case findings.Change:
		b.Claims = append(slices.Clone(b.Claims), "c9")
		c.Body = b
	default:
		t.Fatalf("a %T", b)
	}
	v.Candidate = c
	v.Scores.Magnitude = magnitude
	return v
}

// The plan's collision rule (479): an agent finding of a detector's fingerprint attaches to that row, with the claims
// unioned. The detector's row stays whatever the two scores are: its origin, words, proof and score are its own, and
// the agent's claim is added to the claim both carry.
func TestAnAgentFindingOfADetectorsFingerprintJoinsItsRow(t *testing.T) {
	alone := breaksFixture(t)
	alone.run(model.FoundryFindingsFull)

	for name, magnitude := range map[string]float64{"the agent scores higher": 1, "the agent scores lower": 0.0001} {
		t.Run(name, func(t *testing.T) {
			fx := breaksFixture(t)
			s := withSwarm(fx, &scriptedSwarm{})
			var fp string
			s.run = func(ctx context.Context, env Env, in RunIn) (RunOut, error) {
				v := in.Scored[0].Verdict
				fp = v.Fingerprint
				return RunOut{Verified: []findings.Verified{agentTwin(t, v, magnitude)}, Lenses: 1, End: "done"}, nil
			}
			end := fx.run(model.FoundryFindingsFull)
			require.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)

			got, want := fx.db.written()[fp], alone.db.written()[fp]
			require.NotEmpty(t, want.Fingerprint)
			assert.Equal(t, want.Origin, got.Origin, "the detector's row stays the detector's")
			assert.Equal(t, model.OriginDetector, got.Origin)
			assert.Equal(t, want.Text, got.Text)
			assert.Equal(t, want.Template, got.Template)
			assert.Equal(t, want.Score, got.Score, "its score is not the model's")
			assert.Equal(t, want.Targets, got.Targets)
			assert.Equal(t, want.Identities, got.Identities)
			assert.Equal(t, want.Challenge, got.Challenge)
			assert.Equal(t, want.Event, got.Event)
			assert.Len(t, fx.db.written(), len(alone.db.written()), "no row is added or lost")

			proof, err := findings.ParseProof(got.Proof)
			require.NoError(t, err)
			base, err := findings.ParseProof(want.Proof)
			require.NoError(t, err)
			require.Len(t, proof.Claims, len(base.Claims)+1, "the agent's claim is added once, the claim both carry is not doubled")
			for _, c := range base.Claims {
				_, ok := proof.ClaimByID(c.ID)
				assert.True(t, ok, "the detector's claim %s stays", c.ID)
			}
			_, ok := proof.ClaimByID("ac9")
			assert.True(t, ok, "the agent's own claim joins")
			assert.Len(t, proof.Evidence, len(base.Evidence)+1)
			var keys, wantKeys []string
			require.NoError(t, json.Unmarshal(got.ReadKeys, &keys))
			require.NoError(t, json.Unmarshal(want.ReadKeys, &wantKeys))
			assert.Len(t, keys, len(wantKeys)+1, "a viewer is asked about the added read too")
		})
	}
}

// An agent finding of the fingerprint of a stored detector row that this run did not detect again does not take the
// row over, however it scores: the row keeps its lifecycle, and the coverage says what was left out.
func TestAnAgentFindingNeverTakesOverAStoredDetectorRow(t *testing.T) {
	fx := breaksFixture(t)
	fx.db.states = append(fx.db.states,
		model.FoundryFindingsState{Fingerprint: "stored-detector", Kind: model.FindingInsight, Status: model.FindingNew{}, Identities: []string{"count|Gone"}},
		model.FoundryFindingsState{Fingerprint: "stored-agent", Kind: model.FindingInsight, Status: model.FindingNew{}})
	s := withSwarm(fx, &scriptedSwarm{})
	s.run = func(ctx context.Context, env Env, in RunIn) (RunOut, error) {
		a, b := agentTwin(t, in.Scored[0].Verdict, 1), agentTwin(t, in.Scored[0].Verdict, 1)
		a.Fingerprint, b.Fingerprint = "stored-detector", "stored-agent"
		return RunOut{Verified: []findings.Verified{a, b}, Lenses: 1, End: "done"}, nil
	}
	end := fx.run(model.FoundryFindingsFull)
	require.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)
	written := fx.db.written()
	assert.NotContains(t, written, "stored-detector")
	assert.Contains(t, written, "stored-agent", "a stored agent row is the agent's to rewrite")
	assert.Equal(t, model.OriginAgent, written["stored-agent"].Origin)
	assert.Contains(t, string(end.Coverage), "stored-detector", "the coverage says what was left out")
}

// detected is a run on the fixture taken through its detect phase, before the swarm.
func (fx *fixture) detected(t *testing.T) *runCtx {
	t.Helper()
	ctx := context.Background()
	rc := fx.rcFor()
	rc.replayCtx = ctx
	require.NoError(t, rc.prelude(ctx))
	require.NoError(t, rc.replays(ctx))
	require.NoError(t, rc.measure(ctx))
	require.NoError(t, rc.detect(ctx))
	require.Len(t, rc.verified, 1)
	return rc
}

// Twin detector rows of one fingerprint (put keeps the higher scoring): an agent finding joins that one, never the
// lower scoring twin that was verified last, so the row written is never replaced by a lower scored one (plan line 13).
func TestAnAgentFindingJoinsTheHigherScoringOfTwinDetectorRows(t *testing.T) {
	for name, lowerLast := range map[string]bool{"the lower twin was verified last": true, "the lower twin was verified first": false} {
		t.Run(name, func(t *testing.T) {
			fx := breaksFixture(t)
			s := withSwarm(fx, &scriptedSwarm{})
			rc := fx.detected(t)
			high := rc.verified[0]
			low := high
			low.v.Scores.Magnitude = 0.0001
			require.Less(t, low.v.Scores.Value(), high.v.Scores.Value())
			want := rc.writes[high.v.Fingerprint]
			if lowerLast {
				rc.verified = append(rc.verified, low)
			} else {
				rc.verified = []verifiedItem{low, high}
			}
			s.run = func(ctx context.Context, env Env, in RunIn) (RunOut, error) {
				return RunOut{Verified: []findings.Verified{agentTwin(t, high.v, 0.5)}, Lenses: 1, End: "done"}, nil
			}
			require.NoError(t, rc.swarm(context.Background()))

			got := rc.writes[high.v.Fingerprint]
			assert.Equal(t, want.Score, got.Score, "the higher scoring twin's row stays")
			assert.Equal(t, want.Text, got.Text)
			assert.Equal(t, model.OriginDetector, got.Origin)
			proof, err := findings.ParseProof(got.Proof)
			require.NoError(t, err)
			base, err := findings.ParseProof(want.Proof)
			require.NoError(t, err)
			assert.Len(t, proof.Claims, len(base.Claims)+1, "the agent's claim joined it")
			assert.Empty(t, rc.cov.Notes)
		})
	}
}

// A detector's finding with no write this run takes no agent claims, and the coverage says so rather than leaving
// the agent's finding without a trace.
func TestAnAgentFindingOfADetectorRowWithNoWriteIsSaidInTheCoverage(t *testing.T) {
	fx := breaksFixture(t)
	s := withSwarm(fx, &scriptedSwarm{})
	rc := fx.detected(t)
	v := rc.verified[0].v
	delete(rc.writes, v.Fingerprint)
	s.run = func(ctx context.Context, env Env, in RunIn) (RunOut, error) {
		return RunOut{Verified: []findings.Verified{agentTwin(t, v, 1)}, Lenses: 1, End: "done"}, nil
	}
	require.NoError(t, rc.swarm(context.Background()))

	assert.NotContains(t, rc.writes, v.Fingerprint, "nothing is written for it")
	require.Len(t, rc.cov.Notes, 1)
	assert.Equal(t, noteOut{Family: "agent", Identity: v.Fingerprint, Why: "a detector's finding with no write this run: the agent's claims were not added"}, rc.cov.Notes[0])
}
