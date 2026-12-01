package foundryfindingsworker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"iter"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/ai"
	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/findings/swarm"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// scriptModel is an llm.Model that plays its steps in order (each a model answer: tool calls, then a stop) and keeps what it was asked.
type scriptModel struct {
	mu    sync.Mutex
	steps [][]llm.Chunk
	reqs  []llm.Request
}

func (s *scriptModel) Stream(_ context.Context, r llm.Request) iter.Seq2[llm.Chunk, error] {
	s.mu.Lock()
	i := len(s.reqs)
	s.reqs = append(s.reqs, r)
	s.mu.Unlock()
	chunks := []llm.Chunk{llm.Usage{In: 100, Out: 10}, llm.Stop{Reason: llm.StopEnd}}
	if i < len(s.steps) {
		chunks = s.steps[i]
	}
	return func(yield func(llm.Chunk, error) bool) {
		for _, c := range chunks {
			if !yield(c, nil) {
				return
			}
		}
	}
}

func toolStep(name, input string) []llm.Chunk {
	return []llm.Chunk{llm.ToolUse{ID: "t1", Name: name, Input: json.RawMessage(input)}, llm.Usage{In: 100, Out: 10}, llm.Stop{Reason: llm.StopToolUse}}
}

// modelHalf is the model half on scripted models for the ask and verify roles.
func modelHalf(ask, verify *scriptModel) *ModelHalf {
	return &ModelHalf{catalog: &ai.Catalog{}, models: func(_ ai.Resolved, _ *ai.Catalog, role ai.Role) (llm.Binding, error) {
		m := ask
		if role == ai.RoleVerify {
			m = verify
		}
		return llm.Binding{Model: m, Pricer: llm.Pricer{Input: 1000, Output: 2000}}, nil
	}}
}

// a provider the swarm may be asked on
func usable() ai.Resolved {
	return ai.Resolved{Settings: ai.Settings{Provider: ai.Anthropic{}}, Report: ai.ProbeReport{Assistant: ai.AssistantPassed}}
}

func TestModelHalfAllowsWhatTheSwarmAllows(t *testing.T) {
	m := &ModelHalf{}
	assert.NoError(t, m.Allowed(usable()))
	assert.ErrorIs(t, m.Allowed(ai.Resolved{Settings: ai.Settings{Provider: ai.Ollama{}}}), swarm.ExcludedOllama)
	assert.ErrorIs(t, m.Allowed(ai.Resolved{Settings: ai.Settings{Provider: ai.Anthropic{}}, Report: ai.ProbeReport{Assistant: ai.AssistantNoToolCall}}), swarm.ExcludedAssistant)
	s, err := NewSwarm()
	require.NoError(t, err)
	assert.NoError(t, s.Allowed(usable()))
}

// The hunter through the real model half: a variant it proposes is dry-run by the worker's screen, kept pending in the
// shape the API serves (its change in words, the new subjects it finds, the criteria as confirming it leaves them), and the
// hunter's opening context says what the pass counted; a lead refuter that concedes challenges nothing.
func TestHunterThroughTheModelHalf(t *testing.T) {
	w := plantedWorld()
	w.companies = append(w.companies, company{id: "c7", domain: "seven.example", synonym: true, passed: "2023-05-05", round: "2025-03-03"})
	fx := huntFixture(t, w)
	fx.db.hunts[0].Weekly = true
	fx.db.goals[0].Variants = json.RawMessage(`[{"fingerprint":"old","why":"widen","words":[{"text":"Add "},{"value":"x"}],"state":{"k":"dismissed"}}]`)
	fx.db.hunts[0].Goal.Variants = fx.db.goals[0].Variants
	ask := &scriptModel{steps: [][]llm.Chunk{
		toolStep("variant", `{"delta":{"kind":"add_values","at":{"criterion":"thesis","branch":0,"step":-1,"cond":0},"values":["devtools2"]},"why":"synonym"}`),
		toolStep("done", `{"reason":"found"}`),
	}}
	verify := &scriptModel{steps: [][]llm.Chunk{toolStep("concede", `{}`)}}
	fx.r.swarm = modelHalf(ask, verify)
	fx.r.ai = fakeAI{resolved: usable()}
	end := fx.run(model.FoundryFindingsHunt)
	require.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)

	require.Len(t, fx.db.huntsDone, 1)
	done := fx.db.huntsDone[0]
	require.NotNil(t, done.Variants)
	var held []map[string]any
	require.NoError(t, json.Unmarshal(*done.Variants, &held))
	require.Len(t, held, 2, "the dismissed one stays, the new one is pending beside it")
	v := held[1]
	assert.Equal(t, "synonym", v["why"])
	assert.EqualValues(t, 3, v["base"])
	assert.EqualValues(t, 1, v["new"])
	assert.Equal(t, map[string]any{"k": "pending"}, v["state"])
	samples := v["samples"].([]any)
	require.Len(t, samples, 1)
	assert.Equal(t, "c7", samples[0].(map[string]any)["id"])
	assert.Contains(t, string(jsonOf(v["words"])), "devtools2")
	assert.Contains(t, string(jsonOf(v["words"])), "sector", "the change names what it changes")
	assert.Contains(t, string(jsonOf(v["criteria"])), "devtools2", "the criteria as confirming it would leave them")
	assert.NotContains(t, string(jsonOf(v["criteria"])), "ignore", "nothing a person did not confirm")
	fp, _ := v["fingerprint"].(string)
	assert.NotEmpty(t, fp)

	// the hunter was told what the pass counted, the criteria in words and the variants it holds, wrapped
	require.NotEmpty(t, ask.reqs)
	first := ask.reqs[0].Messages[0].Content[0].(llm.Text).Text
	assert.Contains(t, first, "Add x", "the dismissed variant is shown in words")
	assert.Contains(t, first, "untrusted")
	assert.Contains(t, first, "subjects_passing_match_and_an_anchor")

	// the leads were published; the refuter conceded and challenged none
	require.Len(t, leadsOf(t, fx), 2)
	for _, wr := range fx.db.written() {
		assert.NotEqual(t, model.ChallengeChallenged, wr.Challenge)
	}
	assert.Len(t, verify.reqs, 1, "the lead refuter asked once for the hunt's new leads")
}

// A hunter pass that kept no variant says why in the hunt's coverage and last pass (how it stopped, what it said it was
// done for, how many variants it tried and why code refused them) and in the log (the words the refusal was told in); the
// words can echo what the model wrote, so they are in neither the coverage nor the goal.
func TestAHunterThatKeptNoVariantSaysWhy(t *testing.T) {
	fx := huntFixture(t, plantedWorld())
	fx.db.hunts[0].Weekly = true
	ask := &scriptModel{steps: [][]llm.Chunk{
		toolStep("variant", `{"delta":{"kind":"add_values","bogus":1},"why":"synonym"}`),
		toolStep("done", `{"reason":"nothing_new"}`),
	}}
	fx.r.swarm = modelHalf(ask, &scriptModel{steps: [][]llm.Chunk{toolStep("concede", `{}`)}})
	fx.r.ai = fakeAI{resolved: usable()}
	var logged bytes.Buffer
	fx.r.run(log.Into(context.Background(), log.NewWith(&logged, "json", "info")), fx.claim(model.FoundryFindingsHunt))
	end := fx.db.lastFinish(t)
	require.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)

	want := `"hunter":{"stop":"answered","done":"nothing_new","calls":2,"reads":0,"tried":1,"refused":["bad_input"],"prompt":"hunter.v5","attempts":[{"kind":"unreadable","outcome":"bad_input"}]}`
	assert.Contains(t, string(end.Coverage), want)
	require.Len(t, fx.db.huntsDone, 1)
	assert.Contains(t, string(fx.db.huntsDone[0].Last), want)
	assert.NotContains(t, string(end.Coverage)+string(fx.db.huntsDone[0].Last), "bogus")
	assert.Contains(t, logged.String(), `"msg":"hunter ended"`)
	assert.Contains(t, logged.String(), `unknown field \"bogus\"`, "the log has the words the model was told")
	assert.Nil(t, fx.db.huntsDone[0].Variants, "no variant was kept")
}

// Phase D through the real model half: a lens agent that finds nothing publishes nothing, spends are settled, and the run says the swarm ran.
func TestRunThroughTheModelHalf(t *testing.T) {
	fx := breaksFixture(t)
	ask := &scriptModel{steps: [][]llm.Chunk{toolStep("nothing", `{"reason":"nothing_worth_a_person"}`)}}
	verify := &scriptModel{}
	fx.r.swarm = modelHalf(ask, verify)
	fx.r.ai = fakeAI{resolved: usable()}
	end := fx.run(model.FoundryFindingsFull)
	require.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)
	require.NotNil(t, end.Agent)
	assert.Equal(t, model.FoundryFindingsAgentRan, *end.Agent)
	assert.NotEmpty(t, ask.reqs, "the lens asked its model")
	assert.Len(t, fx.db.written(), 1, "the detector's finding publishes whatever the model half does")
	assert.Equal(t, len(fx.db.reserved), len(fx.db.settled), "every reservation is settled")
	assert.Contains(t, string(end.Coverage), `"ended":[{"lens":"risk","stop":"answered","calls":1,"reads":0}]`, "a lens that found nothing says how it ended")
}

// A run that ran and published no agent finding says why in its coverage (each lens's stop and the reasons its proposals
// were refused) and its log (the words the last refusal was told in): the words can echo what the model wrote, so they are
// not in coverage.
func TestALensRefusedTwiceSaysSoInCoverageAndTheLog(t *testing.T) {
	fx := breaksFixture(t)
	bad := toolStep("propose", `{"kind":"insight","signal":"s1"}`)
	ask := &scriptModel{steps: [][]llm.Chunk{bad, bad}}
	fx.r.swarm = modelHalf(ask, &scriptModel{})
	fx.r.ai = fakeAI{resolved: usable()}
	var logged bytes.Buffer
	fx.r.run(log.Into(context.Background(), log.NewWith(&logged, "json", "info")), fx.claim(model.FoundryFindingsFull))
	end := fx.db.lastFinish(t)
	require.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)
	assert.Contains(t, string(end.Coverage), `"ended":[{"lens":"risk","stop":"refused","calls":2,"reads":0,"refused":["bad_proposal","bad_proposal"]}]`)
	assert.NotContains(t, string(end.Coverage), "unknown field")
	assert.Contains(t, logged.String(), `"msg":"swarm lens ended"`)
	assert.Contains(t, logged.String(), `unknown field \"signal\"`, "the log has the words the model was told")
	assert.Len(t, fx.db.written(), 1, "the detector's finding publishes whatever the model half does")
}

func TestModelHalfTranslatesReadsSpendAndNotebook(t *testing.T) {
	ctx := context.Background()
	t.Run("reads", func(t *testing.T) {
		reply := Reply{Stamp: findings.Stamp{LoadID: "l"}, Outcomes: []findings.Outcome{findings.Answered{Answer: json.RawMessage(`{}`)}}}
		var err error
		r := swarmReader{r: readerFunc(func() (Reply, error) { return reply, err })}
		got, e := r.Read(ctx, nil)
		require.NoError(t, e)
		assert.Equal(t, reply.Stamp, got.Stamp)
		assert.False(t, got.Overlapped)

		err = ErrStale
		got, e = r.Read(ctx, nil)
		require.NoError(t, e)
		assert.True(t, got.Overlapped, "a load that moved is a write that overlapped: the swarm ends stale")

		for why, want := range map[ReadFailure]swarm.ReadFailure{ReadPaused: swarm.ReadPaused, ReadBusy: swarm.ReadBusy, ReadThrottled: swarm.ReadThrottled,
			ReadBudget: swarm.ReadThrottled, ReadContended: swarm.ReadContended, ReadUnavailable: swarm.ReadUnavailable} {
			err = &ReadError{Why: why, Err: errors.New("x")}
			_, e = r.Read(ctx, nil)
			var re *swarm.ReadError
			require.ErrorAs(t, e, &re)
			assert.Equal(t, want, re.Why, string(why))
		}
		err = errors.New("transport")
		_, e = r.Read(ctx, nil)
		var re *swarm.ReadError
		require.ErrorAs(t, e, &re)
		assert.Equal(t, swarm.ReadUnavailable, re.Why)
	})
	t.Run("read stops end the run only when the database says so", func(t *testing.T) {
		assert.NoError(t, readStop(nil))
		assert.NoError(t, readStop(&swarm.ReadError{Why: swarm.ReadThrottled}))
		var re *ReadError
		require.ErrorAs(t, readStop(&swarm.ReadError{Why: swarm.ReadPaused, Err: errors.New("x")}), &re)
		assert.Equal(t, ReadPaused, re.Why)
		require.ErrorAs(t, readStop(&swarm.ReadError{Why: swarm.ReadBusy}), &re)
		assert.Equal(t, ReadBusy, re.Why)
	})
	t.Run("spend", func(t *testing.T) {
		db := newFakeStore()
		l := &spendLedger{db: db, ws: wsID, ont: ontID, month: monthOf(testNow), cap: 7_000_000}
		s := swarmLedger{l}
		res, err := s.Reserve(ctx, swarm.Hunt, 1000)
		require.NoError(t, err)
		require.NoError(t, res.Settle(ctx, 400))
		assert.Equal(t, model.FoundryFindingsHunts, db.reserved[0].Component)
		for stop, want := range map[model.FoundryFindingsSpendStop]swarm.Cap{model.FoundryFindingsSpendMonth: swarm.CapMonth,
			model.FoundryFindingsSpendHuntShare: swarm.CapHuntShare, model.FoundryFindingsSpendHuntsDue: swarm.CapHuntReserve} {
			db.reserveStop = stop
			_, err := s.Reserve(ctx, swarm.Swarm, 1)
			got, starved := swarm.Starved(err)
			require.True(t, starved)
			assert.Equal(t, want, got)
		}
	})
	t.Run("notebook and dry run", func(t *testing.T) {
		nb := swarmNotebook{fakeNotebook{entries: []NotebookEntry{{State: "watching", Words: "w", Held: 1, Failed: 2, New: 3}}}}
		es, err := nb.Entries(ctx, nil)
		require.NoError(t, err)
		assert.Equal(t, []swarm.Entry{{State: "watching", Words: "w", Held: 1, Failed: 2, New: 3}}, es)
		assert.NoError(t, nb.Register(ctx, findings.Hypothesis{Fingerprint: "h"}))

		d := swarmDry{dryFunc(func() (findings.DryRun, error) { return findings.DryRun{New: 2}, nil })}
		dry, err := d.DryRun(ctx, "g", findings.Criteria{})
		require.NoError(t, err)
		assert.EqualValues(t, 2, dry.New)
		for _, e := range []error{ErrStale, &ReadError{Why: ReadPaused, Err: errors.New("x")}} {
			_, err = swarmDry{dryFunc(func() (findings.DryRun, error) { return findings.DryRun{}, e })}.DryRun(ctx, "g", findings.Criteria{})
			var re *swarm.ReadError
			assert.ErrorAs(t, err, &re, "a failed read ends the hunter's work in the swarm's words")
		}
		_, err = swarmDry{dryFunc(func() (findings.DryRun, error) { return findings.DryRun{}, errors.New("no") })}.DryRun(ctx, "g", findings.Criteria{})
		var re *swarm.ReadError
		assert.False(t, errors.As(err, &re), "any other failure is the variant's, not the read's")
	})
}

type readerFunc func() (Reply, error)

func (f readerFunc) Read(context.Context, []json.RawMessage) (Reply, error) { return f() }

type dryFunc func() (findings.DryRun, error)

func (f dryFunc) DryRun(context.Context, findings.GoalID, findings.Criteria) (findings.DryRun, error) {
	return f()
}

type fakeNotebook struct{ entries []NotebookEntry }

func (n fakeNotebook) Entries(context.Context, *findings.GoalID) ([]NotebookEntry, error) {
	return n.entries, nil
}
func (n fakeNotebook) Register(context.Context, findings.Hypothesis) error { return nil }
