package foundryfindingsworker

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/findings/swarm"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// A finding's provenance is the stored evidence of its targets, read as code-made reads and recorded with it; a breaks finding
// rests on the violations behind it.
func TestEnrichmentAddsProvenanceAndWhy(t *testing.T) {
	violations := compact(`{"violations":{"constraint":"paid_after_issued","limit":5}}`)
	t.Run("a breaks finding shows its violations", func(t *testing.T) {
		fx := breaksFixture(t)
		fx.read.answers[violations] = `{"kind":"violations","records":[],"next":null}`
		fx.run(model.FoundryFindingsFull)
		w := only(t, fx.db.written())
		proof, err := findings.ParseProof(w.Proof)
		require.NoError(t, err)
		assert.Equal(t, []findings.EvidenceID{"p1"}, proof.Provenance)
		assert.Contains(t, fx.read.itemsRead(), violations)
	})
	t.Run("a read that fails leaves the proof as it was", func(t *testing.T) {
		fx := breaksFixture(t)
		end := fx.run(model.FoundryFindingsFull) // the violations read is not scripted: it fails
		assert.Equal(t, model.FoundryFindingsPublished, end.Status)
		proof, err := findings.ParseProof(only(t, fx.db.written()).Proof)
		require.NoError(t, err)
		assert.Empty(t, proof.Provenance)
	})
	t.Run("a flag says why it holds on up to three entities", func(t *testing.T) {
		fx := newFixture(t)
		fx.measure(planEntry{key: "count|Invoice", family: "volume", types: []string{"Invoice"}, query: countQuery("Invoice", "count"), answer: countAnswer(400)})
		fx.measure(planEntry{key: "holds|late_payer|Invoice", family: "flags", types: []string{"Invoice"}, query: countQuery("Invoice", "flag"), answer: countAnswer(80)})
		pattern := compact(`{"pattern":{"pred":"derived:late_payer","args":[null]}}`)
		var rows []string
		for i := 0; i < 5; i++ {
			rows = append(rows, fmt.Sprintf(`{"args":[{"type":"Invoice","id":"i%d"}],"holder":null,"basis":"derived","rules":["late_payer"]}`, i))
		}
		fx.read.answers[pattern] = fmt.Sprintf(`{"kind":"pattern","rows":[%s]}`, strings.Join(rows, ","))
		for i := 0; i < 5; i++ {
			read := compact(fmt.Sprintf(`{"explain":{"pred":"derived:late_payer","args":[{"type":"Invoice","id":"i%d"}]}}`, i))
			fx.read.answers[read] = `{"kind":"explain","root":1,"steps":[{"pred":"derived:late_payer","args":[{"type":"Invoice","id":"i0"}],"via":"rule"}]}`
		}
		fx.run(model.FoundryFindingsFull)
		w := only(t, fx.db.written())
		proof, err := findings.ParseProof(w.Proof)
		require.NoError(t, err)
		assert.Len(t, proof.Why, 3)
		for _, why := range proof.Why {
			assert.Equal(t, proof.Claims[0].ID, why.Claim)
		}
	})
	t.Run("a target's quotes name the documents the proof cites", func(t *testing.T) {
		fx := concentrationFixture(t, "Acme")
		fx.read.answers[compact(`{"evidence":{"entity":{"type":"Account","id":"a0"},"limit":5}}`)] = `{"kind":"evidence","items":[{"kind":"quote","doc_id":"doc-1","section":0,"start":0,"end":3,"quote":"Acme","confidence":1}]}`
		fx.run(model.FoundryFindingsFull)
		w := only(t, fx.db.written())
		var docs []string
		require.NoError(t, json.Unmarshal(w.QuotedDocs, &docs))
		assert.Equal(t, []string{"doc-1"}, docs)
		proof, err := findings.ParseProof(w.Proof)
		require.NoError(t, err)
		assert.Len(t, proof.Provenance, 1)
	})
	t.Run("a spent day buys no provenance", func(t *testing.T) {
		fx := breaksFixture(t)
		fx.read.answers[violations] = `{"kind":"violations","records":[],"next":null}`
		fx.db.requestsDay = DailyHelixRequests - 4
		fx.read.helix = 2
		fx.run(model.FoundryFindingsFull)
		assert.NotContains(t, fx.read.itemsRead(), violations)
	})
}

// A goal's metric is a measure like any other, first in the selection; its value is a series.
func TestGoalMetricIsMeasuredAndMoves(t *testing.T) {
	fx := newFixture(t)
	fx.measure(planEntry{key: "count|Invoice", family: "volume", types: []string{"Invoice"}, query: countQuery("Invoice", "count"), answer: countAnswer(400)})
	query := countQuery("Invoice", "goal")
	fx.db.goals = []*model.FoundryGoal{{ID: huntGoalID, WorkspaceID: wsID, OntologyID: ontID, Text: "More invoices", Kind: model.GoalMetric{Query: json.RawMessage(query), Pointer: "/count"}}}
	fx.read.answers[compact(`{"query":`+query+`}`)] = countAnswer(600)
	// the goal's value was 400 a week ago, on another load
	key := "goal|" + huntGoalID
	row := model.FoundryFindingsMeasure{Key: key, Identity: key, Family: model.FamilyGoalProgress, Read: json.RawMessage(compact(`{"query":` + query + `}`)), Answer: json.RawMessage(countAnswer(400)),
		LoadID: oldState.LoadID, LoadRev: oldState.Rev, VersionID: verID, AskedOn: testNow.AddDate(0, 0, -7), TimeDep: true}
	fx.db.measures[key] = model.FoundryFindingsMeasurePair{Current: row}
	end := fx.run(model.FoundryFindingsFull)
	assert.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)
	assert.Contains(t, fx.read.itemsRead(), compact(`{"query":`+query+`}`))
	var value *float64
	for _, s := range fx.db.saved[0].Series {
		if s.Identity == key {
			value = &s.Sample.Value
			assert.Equal(t, "value", s.Point)
			assert.Equal(t, uint8(rankGoal), s.KeepRank)
		}
	}
	require.NotNil(t, value)
	assert.Equal(t, 600.0, *value)
	var change bool
	for _, w := range fx.db.written() {
		change = change || w.Family == model.FamilyGoalProgress && w.Kind == model.FindingChange
	}
	assert.True(t, change, "a goal that moved by a fifth is a change")
}

// A recheck run reads the measures behind the open findings, including the totals they rest on, and nothing else.
func TestRecheckRunReadsOnlyWhatOpenFindingsRestOn(t *testing.T) {
	w := firstBreaks(t)
	fx := breaksFixture(t)
	fx.measure(planEntry{key: "count|Ticket", family: "volume", types: []string{"Ticket"}, query: countQuery("Ticket", "tickets"), answer: countAnswer(50)})
	fx.open(w, model.OriginDetector, testNow.AddDate(0, 0, -1), 0)
	end := fx.run(model.FoundryFindingsRecheck)
	assert.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)
	read := strings.Join(fx.read.itemsRead(), "\n")
	assert.Contains(t, read, `"tag":"breaks"`)
	assert.Contains(t, read, `"tag":"count"`, "the total behind the share")
	assert.NotContains(t, read, `"tag":"tickets"`)
	_, ok := fx.db.written()[w.Fingerprint].Event.(findings.Seen)
	assert.True(t, ok, "and the finding is seen again")
	assert.Nil(t, end.Agent, "no model for a recheck")
}

// A candidate the model half proposes is replayed by the gate on the current load: reads of this run are served from memory,
// others are asked again, and a replay that gives another answer is not reproducible.
func TestGateReplaysAnAgentCandidate(t *testing.T) {
	extra := countQuery("Invoice", "extra")
	extraRead := compact(`{"query":` + extra + `}`)
	for name, tc := range map[string]struct {
		answerNow string
		verified  bool
	}{"the replay agrees": {countAnswer(77), true}, "the replay differs": {countAnswer(5), false}} {
		t.Run(name, func(t *testing.T) {
			fx := breaksFixture(t)
			fx.read.answers[extraRead] = tc.answerNow
			s := withSwarm(fx, &scriptedSwarm{})
			var verdict findings.Verdict
			s.run = func(ctx context.Context, env Env, in RunIn) (RunOut, error) {
				c := in.Scored[0].Verdict.Candidate
				c.Origin = findings.FromAgent{Lens: "risk", PromptVersion: "p1"}
				ev, err := findings.NewEvidence("e9", json.RawMessage(extraRead), findings.AtLive{Stamp: env.Scene.Stamp}, json.RawMessage(countAnswer(77)))
				require.NoError(t, err)
				c.Proof.Evidence = append(append([]findings.Evidence{}, c.Proof.Evidence...), ev)
				verdict = env.Gate.Verify(c, findings.Forbidden{})
				return RunOut{End: "done"}, nil
			}
			fx.run(model.FoundryFindingsFull)
			_, ok := verdict.(findings.Verified)
			assert.Equal(t, tc.verified, ok, "%+v", verdict)
			if !tc.verified {
				assert.Equal(t, findings.NotReproducible, verdict.(findings.Rejected).Reason)
			}
			assert.Contains(t, fx.read.itemsRead(), extraRead, "it was read again")
		})
	}
}

// The reads of the model half are recorded with the run's own, so a verified refutation's replay is found there.
func TestModelHalfsReadsAreRecorded(t *testing.T) {
	fx := breaksFixture(t)
	read := compact(`{"query":` + countQuery("Invoice", "agent") + `}`)
	fx.read.answers[read] = countAnswer(9)
	s := withSwarm(fx, &scriptedSwarm{})
	var rc *runCtx
	s.run = func(ctx context.Context, env Env, in RunIn) (RunOut, error) {
		rr := env.Reader.(recordingReader)
		rc = rr.rc
		_, err := env.Reader.Read(ctx, []json.RawMessage{json.RawMessage(read)})
		return RunOut{End: "done"}, err
	}
	fx.run(model.FoundryFindingsFull)
	key, err := findings.ReadKey(json.RawMessage(read))
	require.NoError(t, err)
	assert.Contains(t, string(rc.answers[key]), `"count":9`)
}

// A refutation the gate cannot verify is a bluff: the lead is published as it was, unchallenged.
func TestLeadRefuterBluffIsIgnored(t *testing.T) {
	fx := huntFixture(t, plantedWorld())
	s := withSwarm(fx, &scriptedSwarm{})
	s.refute = func(_ context.Context, _ Env, in RefuteIn) (RefuteOut, error) {
		out := RefuteOut{Challenged: map[string]findings.Refuted{}, End: "done"}
		for _, l := range in.Leads {
			out.Challenged[l.Fingerprint] = findings.Refuted{By: findings.Contradicts{Claim: "match.thesis", Replay: "nope"}}
		}
		return out, nil
	}
	end := fx.run(model.FoundryFindingsHunt)
	assert.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)
	assert.Equal(t, 1, s.refutes, "one batch for the hunt's new leads")
	require.Len(t, leadsOf(t, fx), 2)
	for _, w := range fx.db.written() {
		assert.NotEqual(t, model.ChallengeChallenged, w.Challenge, "no model output marks or drops a lead without code verifying it")
	}
}

// The hunter's dry run is H1's screen of the subjects the variant's changed queries name, against the confirmed criteria's.
func TestVariantDryRunCountsNewSubjects(t *testing.T) {
	w := plantedWorld()
	w.companies = append(w.companies, company{id: "c7", domain: "seven.example", synonym: true, passed: "2023-05-05", round: "2025-03-03"})
	fx := huntFixture(t, w)
	fx.db.hunts[0].Weekly = true
	s := withSwarm(fx, &scriptedSwarm{})
	var dry findings.DryRun
	var first, second int
	var budgetErr error
	s.hunt = func(ctx context.Context, env Env, in HuntIn) (HuntOut, error) {
		confirmed, err := findings.ParseCriteria([]byte(vcCriteria()))
		require.NoError(t, err)
		variant, err := findings.AddValues{At: findings.CondAt{Criterion: "thesis", Step: -1}, Values: []json.RawMessage{json.RawMessage(`"devtools2"`)}}.Apply(confirmed)
		require.NoError(t, err)
		dry, err = env.Dry.DryRun(ctx, in.Goal.ID, variant)
		require.NoError(t, err)
		_, err = env.Dry.DryRun(ctx, "no-such-goal", variant)
		assert.Error(t, err)
		d := env.Dry.(*dryRunner)
		first = d.Requests()
		_, err = d.DryRun(ctx, in.Goal.ID, variant)
		require.NoError(t, err)
		second = d.Requests() - first
		d.limit = d.used + 1
		_, err = d.DryRun(ctx, in.Goal.ID, variant)
		budgetErr = err
		return HuntOut{End: "done"}, nil
	}
	fx.run(model.FoundryFindingsHunt)
	assert.Equal(t, uint32(1), dry.New, "c7 fits only the widened thesis")
	assert.Equal(t, []findings.EntityRef{{Type: "Company", ID: "c7"}}, dry.Samples)
	assert.Equal(t, uint32(0), dry.Counts["confirmed"], "of the subjects the new query names, the confirmed criteria find none")
	assert.Equal(t, uint32(1), dry.Counts["variant"])
	assert.Positive(t, first)
	assert.Less(t, second, first, "the confirmed criteria's verdicts on the subjects already screened are not read again")
	assert.ErrorIs(t, budgetErr, swarm.ErrDryBudget, "a dry run that would pass the request budget reads nothing more")
}

// A hunt read the gateway refuses leaves the pass for a later run: it is not recorded and the run is incomplete.
func TestHuntReadsRefusedLeaveThePassDue(t *testing.T) {
	fx := huntFixture(t, plantedWorld())
	fx.read.failWhen = func(items []string) error {
		for _, it := range items {
			if strings.Contains(it, `"limit":100`) { // a screen
				return status.Error(codes.ResourceExhausted, "rate_limited")
			}
		}
		return nil
	}
	end := fx.run(model.FoundryFindingsHunt)
	assert.Equal(t, model.FoundryFindingsIncomplete, end.Status)
	assert.Equal(t, retryThrottled, end.Retry)
	assert.Empty(t, leadsOf(t, fx))
}

// An anchor read the engine will not answer (too broad) ends the pass with the reason in the hunt's last outcome: the owner is told.
func TestHuntSeedTooBroadIsTheHuntsOutcome(t *testing.T) {
	fx := huntFixture(t, plantedWorld())
	fx.read.errFn = func(item string) (string, bool) {
		return `{"code":"too_broad","message":"x","limit":1,"count":99999}`, strings.Contains(item, `"limit":200`)
	}
	end := fx.run(model.FoundryFindingsHunt)
	assert.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)
	var last huntLast
	require.Len(t, fx.db.huntsDone, 1)
	require.NoError(t, json.Unmarshal(fx.db.huntsDone[0].Last, &last))
	assert.Equal(t, "paused", last.Outcome)
	assert.Equal(t, "too_broad", last.Reason)
	assert.Empty(t, leadsOf(t, fx))
}

// A hunt pass on a paused database ends the run and records nothing of the hunt.
func TestHuntOnAPausedDatabase(t *testing.T) {
	fx := huntFixture(t, plantedWorld())
	fx.read.failWhen = func(items []string) error {
		if len(fx.read.calls) > 1 {
			return status.Error(codes.FailedPrecondition, "the database is paused")
		}
		return nil
	}
	end := fx.run(model.FoundryFindingsHunt)
	assert.Equal(t, model.FoundryFindingsPaused, end.Status)
	assert.Empty(t, fx.db.huntsDone)
	assert.Empty(t, fx.db.written())
}

// The history points a family's measures give, by their fixed pointers.
func TestSamplesByFamily(t *testing.T) {
	asked := findings.DayOf(testNow)
	state := findings.LoadState{LoadID: loadID, Rev: 7}
	cur := map[string]findings.Measure{}
	add := func(key string, fam model.FindingFamily, types []string, answer string) {
		cur[key] = findings.Measure{Key: key, Identity: findings.IdentityOf(key), Family: fam, Types: types, Basis: "b", State: state, AskedOn: asked,
			Outcome: findings.Answered{Answer: json.RawMessage(answer)}}
	}
	fold := func(values ...int) string {
		var groups []string
		var sum int
		for i, v := range values {
			groups = append(groups, fmt.Sprintf(`{"key":{"type":"Account","id":"a%d","name":"n"},"results":{"sum":%d},"values":%d}`, i, v, v/10))
			sum += v
		}
		return fmt.Sprintf(`{"kind":"query","result":{"kind":"fold","groups":[%s],"total_groups":%d,"total":{"results":{"sum":%d},"values":99}}}`, strings.Join(groups, ","), len(values), sum)
	}
	groupCount := func(pairs ...any) string {
		var gs []string
		for i := 0; i < len(pairs); i += 2 {
			gs = append(gs, fmt.Sprintf(`{"value":%q,"count":%d}`, pairs[i], pairs[i+1]))
		}
		return fmt.Sprintf(`{"kind":"query","result":{"kind":"group_count","groups":[%s],"total_groups":%d}}`, strings.Join(gs, ","), len(gs))
	}
	add("count|Invoice", model.FamilyVolume, []string{"Invoice"}, countAnswer(400))
	add("breaks|Invoice|r", model.FamilyBreaks, []string{"Invoice"}, countAnswer(40))
	add("breaks|Invoice|r.self_loop", model.FamilyBreaks, []string{"Invoice"}, countAnswer(40))
	add("lacks|Invoice|invoice_for|out|Account", model.FamilyCoverage, []string{"Invoice"}, countAnswer(100))
	add("newest|Ticket|opened_on", model.FamilyFreshness, []string{"Ticket"}, `{"kind":"query","result":{"kind":"rows","rows":[{"cells":["2026-09-12"]}],"total":1}}`)
	add("share|Invoice|amount_usd|Account", model.FamilyConcentration, []string{"Invoice"}, fold(100, 90, 80, 70, 60, 50))
	add("degree|Account|contact_at|in|Contact", model.FamilyHub, []string{"Account"}, `{"kind":"query","result":{"kind":"fold","groups":[{"key":{"type":"Account","id":"a","name":"n"},"results":{"count":30},"values":30}],"total_groups":1,"total":{"results":{"count":100},"values":100}}}`)
	add("values|Invoice|status", model.FamilyMix, []string{"Invoice"}, groupCount("paid", 300, "open", 80, "void", 10, "x", 5, "null", 5))
	add("stated|Invoice|s1|s2", model.FamilySourceGap, []string{"Invoice"}, countAnswer(30))
	add("stated|Invoice|s1|", model.FamilyVolume, []string{"Invoice"}, countAnswer(300))
	// a failed measure and an unfilled one give nothing
	cur["breaks|Invoice|bad"] = findings.Measure{Key: "breaks|Invoice|bad", Family: model.FamilyBreaks, Types: []string{"Invoice"}, Outcome: findings.Failed{Code: "budget"}}
	unfilled := cur["breaks|Invoice|r"]
	unfilled.Key, unfilled.Identity = "breaks|Invoice|unfilled", "breaks|Invoice|unfilled"
	unfilled.Outcome = findings.Answered{Answer: json.RawMessage(countAnswer(40)), Unfilled: true}
	cur[unfilled.Key] = unfilled

	plan := findings.Plan{Ends: map[string]findings.Day{"Ticket": findings.MustDay("2026-10-27")}}
	got := map[string]float64{}
	units := map[string]string{}
	for _, s := range samplesOf(cur, plan, nil, map[string]bool{"breaks|Invoice|r": true}, asked) {
		id := s.Identity + "#" + s.Point
		got[id], units[id] = s.Sample.Value, s.Unit
		assert.Equal(t, asked, s.Sample.Day)
		if s.Identity == "breaks|Invoice|r" {
			assert.Equal(t, uint8(rankOpen), s.KeepRank, "a key behind an open finding is kept first")
		}
	}
	assert.InDelta(t, 0.1, got["breaks|Invoice|r#"], 1e-9)
	assert.InDelta(t, 0.25, got["lacks|Invoice|invoice_for|out|Account#"], 1e-9)
	assert.InDelta(t, 45, got["newest|Ticket|opened_on#"], 1e-9)
	assert.Equal(t, unitDays, units["newest|Ticket|opened_on#"])
	assert.InDelta(t, 100.0/450, got["share|Invoice|amount_usd|Account#top1"], 1e-9)
	assert.InDelta(t, 400.0/450, got["share|Invoice|amount_usd|Account#top5"], 1e-9)
	assert.InDelta(t, 0.3, got["degree|Account|contact_at|in|Contact#top1"], 1e-9)
	assert.InDelta(t, 0.1, got["stated|Invoice|s1|s2#"], 1e-9)
	assert.NotContains(t, got, "breaks|Invoice|r.self_loop#", "self-loops are never claimed")
	assert.NotContains(t, got, "breaks|Invoice|bad#")
	assert.NotContains(t, got, "breaks|Invoice|unfilled#")
	var mix int
	for id, u := range units {
		if strings.HasPrefix(id, "values|Invoice|status#g:") {
			mix++
			assert.Equal(t, unitPercent, u)
		}
	}
	assert.Equal(t, 3, mix, "the top three groups")
	assert.Equal(t, unitPercent, units["breaks|Invoice|r#"])
}
