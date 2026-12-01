package foundryfindingsworker

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

func plantedWorld() *world {
	return &world{companies: []company{
		{id: "c1", domain: "one.example", devtools: true, passed: "2023-04-11", round: "2025-02-03"},             // V1: a lead (passed)
		{id: "c2", domain: "two.example", devtools: true, passed: "2024-02-10", round: "2023-12-01"},             // X1: the round came first
		{id: "c3", domain: "three.example", devtools: false, passed: "2023-01-01", round: "2025-01-01"},          // X4: off thesis
		{id: "c4", domain: "four.example", devtools: true, known: "2022-06-01", round: "2024-11-20"},             // V2: known, never met
		{id: "c5", domain: "five.example", devtools: true, known: "2022-06-01", deal: true, round: "2024-11-20"}, // X10-like: it had a deal
		{id: "c6", domain: "six.example", devtools: true, passed: "2023-03-01"},                                  // X3: nothing later
	}}
}

func TestHuntPassPublishesLeadsFromTheCriteria(t *testing.T) {
	fx := huntFixture(t, plantedWorld())
	end := fx.run(model.FoundryFindingsHunt)
	assert.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)

	leads := leadsOf(t, fx)
	require.Len(t, leads, 2, "c1 (passed on, then raised) and c4 (known, never met, then raised)")
	assert.Equal(t, uint8(0), leads["c1"].Alt)
	assert.Equal(t, uint8(1), leads["c4"].Alt)
	assert.Equal(t, findings.GoalID(huntGoalID), leads["c1"].Goal)
	assert.Equal(t, uint32(3), leads["c1"].CriteriaRev)
	assert.Equal(t, "one.example", leads["c1"].Identity, "a lead is its domain")
	for _, w := range fx.db.written() {
		if w.Kind != model.FindingLead {
			continue
		}
		assert.Equal(t, model.OriginSeeded, w.Origin)
		assert.Equal(t, model.TabLeads, w.Tab)
		assert.Equal(t, model.FamilyHunt, w.Family)
		assert.Equal(t, huntGoalID, w.GoalID)
		require.NotNil(t, w.Subject)
		assert.Equal(t, "Company", w.Subject.Type)
		assert.Equal(t, store.FoundrySubjectHash("Company", w.Subject.ID), store.FoundrySubjectHash("Company", w.Subject.ID))
	}
	// A hunt run measures nothing and the model half is not asked.
	assert.Empty(t, fx.db.saved)
	assert.Nil(t, end.Agent)
	// The pass is recorded, with its cursor.
	require.Len(t, fx.db.huntsDone, 1)
	done := fx.db.huntsDone[0]
	assert.Equal(t, huntGoalID, done.GoalID)
	var last huntLast
	require.NoError(t, json.Unmarshal(done.Last, &last))
	assert.Equal(t, "ran", last.Outcome)
	assert.Equal(t, uint32(2), last.Published)
	assert.Equal(t, last.Of, last.Reached, "a cycle that ends has reached every anchor row: the ones left have no date and are no anchor")
	require.NotNil(t, done.Cursor)
}

// A lead's reads are the criteria's, one per query, and every read went on the background lane at the run's day.
func TestHuntReadsAreTheCriteriasOwn(t *testing.T) {
	fx := huntFixture(t, plantedWorld())
	fx.run(model.FoundryFindingsHunt)
	for _, c := range fx.read.calls {
		assert.LessOrEqual(t, len(c.Items), 10, "Store items go ten to a call")
		assert.Equal(t, "2026-10-27", c.Asked)
	}
	crit, err := findings.ParseCriteria([]byte(vcCriteria()))
	require.NoError(t, err)
	sent := map[string]bool{}
	for _, it := range fx.read.itemsRead() {
		sent[it] = true
	}
	// the alternatives are read in order, each only while none before it holds: c1 holds the first, c4 the second
	for subject, alts := range map[string]int{"c1": 1, "c4": 2} {
		reads, err := crit.SubjectReads(subject)
		require.NoError(t, err)
		for _, r := range reads {
			want := r.Alt < alts
			assert.Equal(t, want, sent[compact(string(r.Read))], "the read of %s of %s, sent as confirmed or not at all", r.ID, subject)
		}
	}
}

// A lead whose cite read ends with no answer is not published as if tables stated its facts: the subject is left
// unproven for the next run, which the coverage counts.
func TestHuntLeavesALeadWhoseCiteWentUnansweredUnproven(t *testing.T) {
	fx := huntFixture(t, plantedWorld())
	fx.read.errFn = func(item string) (string, bool) {
		return `{"code":"unavailable","message":"no"}`, strings.HasPrefix(item, `{"evidence":`)
	}
	end := fx.run(model.FoundryFindingsHunt)
	assert.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)
	assert.Empty(t, leadsOf(t, fx))
	var cov coverage
	require.NoError(t, json.Unmarshal(end.Coverage, &cov))
	require.Len(t, cov.Hunts, 1)
	assert.Equal(t, uint32(2), cov.Hunts[0].Unproven, "c1 and c4")
	assert.Equal(t, "unproven_survivors", cov.Hunts[0].MissSkipped)
}

// At most 20 new leads a goal a run are proven, however many fit.
func TestNewLeadsAreCappedPerRun(t *testing.T) {
	w := &world{}
	for i := 0; i < 40; i++ {
		w.companies = append(w.companies, company{id: fmt.Sprintf("c%02d", i), domain: fmt.Sprintf("d%02d.example", i), devtools: true,
			passed: fmt.Sprintf("2023-03-%02d", i%28+1), round: fmt.Sprintf("2025-02-%02d", i%28+1)})
	}
	fx := huntFixture(t, w)
	end := fx.run(model.FoundryFindingsHunt)
	assert.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)
	assert.Len(t, leadsOf(t, fx), findings.NewLeadsPerRun)
	var cov coverage
	require.NoError(t, json.Unmarshal(end.Coverage, &cov))
	require.Len(t, cov.Hunts, 1)
	assert.Equal(t, uint32(20), cov.Hunts[0].Published)
}

// A lead whose gap closed while its match and success hold is "acted on"; one whose subject is gone is gone.
func TestOpenLeadsAreRecheckedEveryPass(t *testing.T) {
	first := huntFixture(t, plantedWorld())
	first.run(model.FoundryFindingsHunt)
	var c1 store.FoundryFindingWrite
	for _, w := range first.db.written() {
		if b, _ := findings.ParseBody(w.Body); w.Kind == model.FindingLead && b.(findings.Lead).Subject.ID == "c1" {
			c1 = w
		}
	}
	require.NotEmpty(t, c1.Fingerprint)
	openC1 := func(fx *fixture, rev uint32) {
		f := asStored(c1, model.FindingNew{}, testNow.AddDate(0, 0, -1))
		g := huntGoalID
		f.GoalID, f.Subject = &g, c1.Subject
		fx.db.toCheck = append(fx.db.toCheck, f)
		fx.db.states = append(fx.db.states, stateOfFinding(f))
	}

	t.Run("still holding: seen again, not asked twice", func(t *testing.T) {
		fx := huntFixture(t, plantedWorld())
		openC1(fx, 3)
		fx.run(model.FoundryFindingsHunt)
		got, ok := fx.db.written()[c1.Fingerprint]
		require.True(t, ok)
		_, seen := got.Event.(findings.Seen)
		assert.True(t, seen)
	})
	t.Run("the pass is no longer made: acted on", func(t *testing.T) {
		w := plantedWorld()
		w.get("c1").passed = "" // the deal was reopened or dropped from the pipeline: the gap closed, the round stays
		fx := huntFixture(t, w)
		openC1(fx, 3)
		fx.run(model.FoundryFindingsHunt)
		assert.IsType(t, model.StaleActed{}, lostOf(t, fx, c1))
	})
	t.Run("the success is gone too: the data changed", func(t *testing.T) {
		w := plantedWorld()
		w.get("c1").passed, w.get("c1").round = "", ""
		fx := huntFixture(t, w)
		openC1(fx, 3)
		fx.run(model.FoundryFindingsHunt)
		assert.IsType(t, model.StaleDataChanged{}, lostOf(t, fx, c1))
	})
	t.Run("the company left the load: subject gone", func(t *testing.T) {
		w := plantedWorld()
		w.companies = w.companies[1:]
		fx := huntFixture(t, w)
		openC1(fx, 3)
		fx.run(model.FoundryFindingsHunt)
		assert.IsType(t, model.StaleSubjectGone{}, lostOf(t, fx, c1))
	})
	t.Run("the criteria moved on and it no longer fits: goal changed", func(t *testing.T) {
		w := plantedWorld()
		w.get("c1").devtools = false // the goal's thesis no longer names it
		w.get("c1").passed, w.get("c1").round = "", ""
		fx := huntFixture(t, w)
		openC1(fx, 3)
		fx.db.goals[0].Kind = model.GoalHunt{CriteriaJSON: json.RawMessage(vcCriteria()), Rev: 4}
		fx.db.hunts[0].Goal.Kind = fx.db.goals[0].Kind
		fx.run(model.FoundryFindingsHunt)
		assert.IsType(t, model.StaleGoalChanged{}, lostOf(t, fx, c1))
	})
}

// A dismissed lead stays out unless it was dismissed as already handled and a later success appeared.
func TestDismissedLeadsAndTheirReopening(t *testing.T) {
	first := huntFixture(t, plantedWorld())
	first.run(model.FoundryFindingsHunt)
	var fp string
	for _, w := range first.db.written() {
		if b, _ := findings.ParseBody(w.Body); w.Kind == model.FindingLead && b.(findings.Lead).Subject.ID == "c1" {
			fp = w.Fingerprint
		}
	}
	require.NotEmpty(t, fp)
	day := func(s string) *time.Time { d := findings.MustDay(s).Time(); return &d }
	dismissed := func(reason model.FindingDismissReason, successOn *time.Time) *fixture {
		fx := huntFixture(t, plantedWorld())
		g := huntGoalID
		fx.db.states = append(fx.db.states, model.FoundryFindingsState{Fingerprint: fp, Kind: model.FindingLead, GoalID: &g,
			Status: model.FindingDismissed{Why: model.DismissalLead{Reason: reason, SuccessOn: successOn}}})
		return fx
	}
	for name, tc := range map[string]struct {
		reason  model.FindingDismissReason
		success *time.Time
		reopens bool
	}{
		"not a fit stays dismissed whatever the data does":      {model.DismissNotAFit, day("2020-01-01"), false},
		"a wrong match stays dismissed":                         {model.DismissWrongMatch, day("2020-01-01"), false},
		"handled, with the same success: stays dismissed":       {model.DismissAlreadyHandled, day("2025-02-03"), false},
		"handled, a round after the success it saw: it reopens": {model.DismissAlreadyHandled, day("2024-01-01"), true},
	} {
		t.Run(name, func(t *testing.T) {
			fx := dismissed(tc.reason, tc.success)
			end := fx.run(model.FoundryFindingsHunt)
			leads := leadsOf(t, fx)
			if tc.reopens {
				require.Contains(t, leads, "c1")
				w := fx.db.written()[fp]
				seen, ok := w.Event.(findings.Seen)
				require.True(t, ok)
				require.NotNil(t, seen.SuccessOn, "the success date it reopens on")
				assert.Equal(t, findings.MustDay("2025-02-03"), *seen.SuccessOn)
			} else {
				assert.NotContains(t, leads, "c1")
				var cov coverage
				require.NoError(t, json.Unmarshal(end.Coverage, &cov))
				assert.Equal(t, 1, cov.Rejected["excluded"])
			}
			assert.Contains(t, leads, "c4", "the others are not held back")
		})
	}
}

// A hunt-only run skips the hunter at $0 while nothing it reads moved, and runs it when something did.
func TestHunterCadence(t *testing.T) {
	week := func(fx *fixture) { fx.db.hunts[0].Weekly = true }
	allowedAI := func(fx *fixture) *scriptedSwarm {
		s := &scriptedSwarm{}
		fx.r.swarm = s
		fx.r.ai = fakeAI{}
		return s
	}
	mark := func(rev uint32, seq uint64) json.RawMessage {
		return jsonOf(markOf(findings.HuntMark{Load: findings.LoadState{LoadID: loadID, Rev: 7}, CriteriaRev: rev, DismissSeq: seq}))
	}
	lastOf := func(t *testing.T, fx *fixture) huntLast {
		t.Helper()
		require.Len(t, fx.db.huntsDone, 1)
		var l huntLast
		require.NoError(t, json.Unmarshal(fx.db.huntsDone[0].Last, &l))
		return l
	}

	t.Run("the hunter runs weekly, and its mark is recorded", func(t *testing.T) {
		fx := huntFixture(t, plantedWorld())
		week(fx)
		s := allowedAI(fx)
		s.hunt = func(_ context.Context, _ Env, in HuntIn) (HuntOut, error) {
			assert.Equal(t, 5, in.Anchors, "c1, c2, c4, c5 and c6 fit and were anchored")
			assert.Equal(t, 2, in.Leads)
			return HuntOut{Variants: []StoredVariant{{Fingerprint: "v1", Doc: json.RawMessage(`{"fingerprint":"v1","why":"synonym"}`)}}, End: "done"}, nil
		}
		fx.run(model.FoundryFindingsHunt)
		assert.Equal(t, 1, s.hunts)
		l := lastOf(t, fx)
		assert.Equal(t, "ran", l.Outcome)
		assert.Equal(t, uint32(1), l.Variants)
		done := fx.db.huntsDone[0]
		require.NotNil(t, done.Mark)
		require.NotNil(t, done.Variants)
		var held storedVariants
		require.NoError(t, json.Unmarshal(*done.Variants, &held))
		require.Len(t, held, 1)
		assert.Equal(t, 1, held.pendingCount())
		assert.True(t, done.Weekly)
		assert.Len(t, leadsOf(t, fx), 2, "the hunter publishes no lead of its own")
	})
	t.Run("the hunter is skipped at $0 while its mark is unchanged", func(t *testing.T) {
		fx := huntFixture(t, plantedWorld())
		week(fx)
		fx.db.hunts[0].Goal.HuntMark = mark(3, 0)
		s := allowedAI(fx)
		fx.run(model.FoundryFindingsHunt)
		assert.Zero(t, s.hunts)
		assert.Empty(t, fx.db.reserved, "nothing is reserved")
		assert.Equal(t, "unchanged", lastOf(t, fx).Outcome)
		assert.Len(t, leadsOf(t, fx), 2, "the criteria pass ran")
	})
	t.Run("a dismissal or an edit moves the mark", func(t *testing.T) {
		for name, m := range map[string]json.RawMessage{"a dismissal": mark(3, 1), "a criteria edit": mark(2, 0)} {
			fx := huntFixture(t, plantedWorld())
			week(fx)
			fx.db.hunts[0].Goal.HuntMark = m
			s := allowedAI(fx)
			fx.run(model.FoundryFindingsHunt)
			assert.Equal(t, 1, s.hunts, name)
		}
	})
	t.Run("not while nobody looked at the ontology for 14 days", func(t *testing.T) {
		fx := huntFixture(t, plantedWorld())
		week(fx)
		s := allowedAI(fx)
		claim := fx.claim(model.FoundryFindingsHunt)
		old := testNow.AddDate(0, 0, -15)
		claim.ViewedAt = &old
		fx.r.run(context.Background(), claim)
		assert.Zero(t, s.hunts)
		assert.Equal(t, "unchanged", lastOf(t, fx).Outcome)
	})
	t.Run("not when only the criteria pass is due", func(t *testing.T) {
		fx := huntFixture(t, plantedWorld())
		s := allowedAI(fx)
		fx.run(model.FoundryFindingsHunt)
		assert.Zero(t, s.hunts)
	})
	t.Run("a narrowing takes the place of the widening that finds the fewest new subjects when three are pending", func(t *testing.T) {
		fx := huntFixture(t, plantedWorld())
		week(fx)
		pending := func(fp string, n int) string {
			return fmt.Sprintf(`{"fingerprint":%q,"why":"widen","new":%d,"state":{"k":"pending"}}`, fp, n)
		}
		fx.db.hunts[0].Goal.Variants = json.RawMessage("[" + pending("a", 5) + "," + pending("b", 1) + "," + pending("c", 3) + "]")
		s := allowedAI(fx)
		s.hunt = func(context.Context, Env, HuntIn) (HuntOut, error) {
			return HuntOut{Variants: []StoredVariant{{Fingerprint: "n", Doc: json.RawMessage(`{"fingerprint":"n","why":"narrow","new":0}`)}, {Fingerprint: "w", Doc: json.RawMessage(`{"fingerprint":"w","why":"widen","new":9}`)}}, End: "done"}, nil
		}
		fx.run(model.FoundryFindingsHunt)
		require.NotNil(t, fx.db.huntsDone[0].Variants)
		var held storedVariants
		require.NoError(t, json.Unmarshal(*fx.db.huntsDone[0].Variants, &held))
		var got []string
		for _, f := range held.fields() {
			got = append(got, f.Fingerprint)
		}
		assert.Equal(t, []string{"a", "c", "n"}, got, "b (1 new) made room for the narrowing; the widening w finds no place beside three")
	})
	t.Run("of two widenings that find as few, the newer makes room for the narrowing", func(t *testing.T) {
		fx := huntFixture(t, plantedWorld())
		week(fx)
		pending := func(fp string, n int) string {
			return fmt.Sprintf(`{"fingerprint":%q,"why":"widen","new":%d,"state":{"k":"pending"}}`, fp, n)
		}
		fx.db.hunts[0].Goal.Variants = json.RawMessage("[" + pending("a", 2) + "," + pending("b", 1) + "," + pending("c", 1) + "]")
		s := allowedAI(fx)
		s.hunt = func(context.Context, Env, HuntIn) (HuntOut, error) {
			return HuntOut{Variants: []StoredVariant{{Fingerprint: "n", Doc: json.RawMessage(`{"fingerprint":"n","why":"narrow","new":0}`)}}, End: "done"}, nil
		}
		fx.run(model.FoundryFindingsHunt)
		var held storedVariants
		require.NoError(t, json.Unmarshal(*fx.db.huntsDone[0].Variants, &held))
		var got []string
		for _, f := range held.fields() {
			got = append(got, f.Fingerprint)
		}
		assert.Equal(t, []string{"a", "b", "n"}, got)
	})
	t.Run("a variant already held is not kept again, and three are the most pending", func(t *testing.T) {
		fx := huntFixture(t, plantedWorld())
		week(fx)
		fx.db.hunts[0].Goal.Variants = json.RawMessage(`[{"fingerprint":"a","why":"synonym","words":[{"text":"Add "},{"value":"dev tools"}],"state":{"k":"pending"}},{"fingerprint":"z","state":{"k":"dismissed"}}]`)
		s := allowedAI(fx)
		s.hunt = func(_ context.Context, _ Env, in HuntIn) (HuntOut, error) {
			assert.Equal(t, []string{"a"}, in.Pending)
			assert.Equal(t, []string{"z"}, in.DismissedVariants)
			assert.Equal(t, []VariantNote{{State: "pending", Why: "synonym", Words: "Add dev tools"}, {State: "dismissed"}}, in.Variants)
			var vs []StoredVariant
			for _, fp := range []string{"a", "z", "b", "c", "d"} {
				vs = append(vs, StoredVariant{Fingerprint: fp, Doc: json.RawMessage(fmt.Sprintf(`{"fingerprint":%q}`, fp))})
			}
			return HuntOut{Variants: vs, End: "done"}, nil
		}
		fx.run(model.FoundryFindingsHunt)
		var held storedVariants
		require.NoError(t, json.Unmarshal(*fx.db.huntsDone[0].Variants, &held))
		assert.Equal(t, maxPendingVariants, held.pendingCount())
		assert.Len(t, held, maxPendingVariants+1, "the dismissed one stays beside the pending")
		assert.Contains(t, string(*fx.db.huntsDone[0].Variants), `"dismissed"`, "a person's dismissal is kept as it was")
		assert.JSONEq(t, `[{"fingerprint":"a","why":"synonym","words":[{"text":"Add "},{"value":"dev tools"}],"state":{"k":"pending"}},{"fingerprint":"z","state":{"k":"dismissed"}}]`, string(fx.db.huntsDone[0].VariantsWas), "what it replaces, so a person's confirm meanwhile keeps theirs")
	})
}

// With no model the hunt still finds every lead; the hunter's absence is a coverage outcome, not an error.
func TestHuntWithoutTheModelStillFindsEveryLead(t *testing.T) {
	for name, tc := range map[string]struct {
		set    func(*fixture)
		reason string
		out    string
	}{
		"no provider":        {func(fx *fixture) { fx.r.ai = fakeAI{err: errNotConfigured()} }, reasonNotConfigured, "no_ai"},
		"off its plan":       {func(fx *fixture) { fx.r.ai = fakeAI{err: errProRequired()} }, reasonProRequired, "no_ai"},
		"an excluded server": {func(fx *fixture) { fx.r.swarm = &scriptedSwarm{allowed: fmt.Errorf("slots")}; fx.r.ai = fakeAI{} }, reasonExcluded + "slots", "no_ai"},
		"switched off for the workspace": {func(fx *fixture) {
			fx.db.settings.AgentEnabled = false
			fx.r.swarm = &scriptedSwarm{}
			fx.r.ai = fakeAI{}
		}, reasonSwitchedOff, "no_ai"},
		"the month's cap has no room": {func(fx *fixture) {
			fx.r.swarm = &scriptedSwarm{hunt: func(context.Context, Env, HuntIn) (HuntOut, error) {
				return HuntOut{End: "starved", Starved: "hunter: month cap"}, nil
			}}
			fx.r.ai = fakeAI{}
		}, "hunter: month cap", "budget"},
	} {
		t.Run(name, func(t *testing.T) {
			fx := huntFixture(t, plantedWorld())
			fx.db.hunts[0].Weekly = true
			tc.set(fx)
			end := fx.run(model.FoundryFindingsHunt)
			assert.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)
			assert.Len(t, leadsOf(t, fx), 2)
			var l huntLast
			require.NoError(t, json.Unmarshal(fx.db.huntsDone[0].Last, &l))
			assert.Equal(t, tc.out, l.Outcome)
			assert.Equal(t, tc.reason, l.Reason)
		})
	}
}

// A run that reaches the hunts with no hunt permit free leaves them due and ends incomplete.
func TestNoHuntPermit(t *testing.T) {
	fx := huntFixture(t, plantedWorld())
	for i := 0; i < huntPermits; i++ {
		fx.r.hunts <- struct{}{}
	}
	end := fx.run(model.FoundryFindingsHunt)
	assert.Equal(t, model.FoundryFindingsIncomplete, end.Status)
	assert.Empty(t, fx.db.huntsDone, "the hunt is still due")
	assert.Empty(t, leadsOf(t, fx))
}

// The criteria pass takes at most 5,000 anchor rows, and resumes from its keyset cursor.
func TestAnchorPagesResumeFromTheCursor(t *testing.T) {
	w := &world{}
	start := findings.MustDay("2010-01-01")
	for i := 0; i < 5300; i++ {
		// no company fits the thesis: the pass screens and finds nothing, which is what is measured here; each is both
		// passed and known, so both anchor branches read rows
		day := start.Add(i).String()
		w.companies = append(w.companies, company{id: fmt.Sprintf("c%05d", i), domain: fmt.Sprintf("d%05d.example", i), passed: day, known: day})
	}
	fx := huntFixture(t, w)
	fx.run(model.FoundryFindingsHunt)
	var cur huntCursor
	require.NoError(t, json.Unmarshal(*fx.db.huntsDone[0].Cursor, &cur))
	assert.InDelta(t, findings.MaxAnchorRowsPerPass, cur.Reached, 50, "a pass stops at about 5,000 anchor rows (each page repeats the row its cursor stands on)")
	assert.False(t, cur.Seeds["0.0"].Done)
	require.NotNil(t, cur.Seeds["0.0"].Date, "the cursor is the date of the last row read")
	assert.NotContains(t, cur.Seeds, "1.0", "a branch the pass never reached has no cursor: its rows are counted into Of when its first page is read")

	fx2 := huntFixture(t, w)
	fx2.db.hunts[0].Goal.HuntCursor = *fx.db.huntsDone[0].Cursor
	fx2.run(model.FoundryFindingsHunt)
	var cur2 huntCursor
	require.NoError(t, json.Unmarshal(*fx2.db.huntsDone[0].Cursor, &cur2))
	assert.True(t, cur2.Seeds["0.0"].Done, "the next pass reads the rest")
	assert.True(t, cur2.Seeds["1.0"].Done, "the second anchor really reads its 5,300 rows")
	assert.Equal(t, uint32(10600), cur2.Reached, "5,300 rows of each of the two anchors (passed, known)")
	assert.Equal(t, cur2.Reached, cur2.Of, "both anchors' rows are counted into the cycle's total, the one the first pass never reached too")
}

// A criteria edit starts the cycle again.
func TestCriteriaEditResetsTheCursor(t *testing.T) {
	fx := huntFixture(t, plantedWorld())
	stale := huntCursor{Rev: 2, Seeds: map[string]findings.SeedCursor{"0.0": {Done: false, Offset: 1000}}, Reached: 1000, Of: 2000}
	fx.db.hunts[0].Goal.HuntCursor = jsonOf(stale)
	fx.run(model.FoundryFindingsHunt)
	var cur huntCursor
	require.NoError(t, json.Unmarshal(*fx.db.huntsDone[0].Cursor, &cur))
	assert.Equal(t, uint32(3), cur.Rev)
	assert.Less(t, cur.Reached, uint32(1000))
}

// A day's request bound spent before the pass is a deferral: nothing was read, so nothing of the hunt is recorded.
func TestHuntDefersWhenTheDayIsSpent(t *testing.T) {
	fx := huntFixture(t, plantedWorld())
	fx.db.requestsDay = DailyHelixRequests
	end := fx.run(model.FoundryFindingsHunt)
	assert.Equal(t, model.FoundryFindingsDeferred, end.Status)
	assert.Empty(t, fx.db.huntsDone)
}

// A hunt's pass is recorded only once its leads are published.
func TestHuntIsNotRecordedWhenThePublishFails(t *testing.T) {
	fx := huntFixture(t, plantedWorld())
	fx.db.publishErr = store.ErrStale
	fx.run(model.FoundryFindingsHunt)
	assert.Empty(t, fx.db.huntsDone)
}

// The miss share and the success coverage of a pass that read every anchor row are history points.
func TestHuntSeriesOfACompletePass(t *testing.T) {
	fx := huntFixture(t, plantedWorld())
	fx.run(model.FoundryFindingsHunt)
	var miss, cover float64
	for _, s := range fx.db.seriesAdded {
		switch s.Point {
		case "miss_share":
			miss = s.Sample.Value
		case "success_coverage":
			cover = s.Sample.Value
		}
		assert.Equal(t, "hunt|"+huntGoalID, s.Identity)
		assert.Equal(t, unitPercent, s.Unit)
	}
	assert.InDelta(t, 2.0/5.0, miss, 1e-9, "leads over the companies that fit and were anchored: c1, c2, c4, c5, c6")
	assert.InDelta(t, 4.0/5.0, cover, 1e-9, "four of those five have a round")
}

// The share of the pass's subjects that are leads, and that have a round, counts every page the screen reads: a fund
// with more than a page (100) of anchored subjects must not take the last page's for all of them.
func TestHuntSeriesCountEveryScreenPage(t *testing.T) {
	var cs []company
	for i := range 250 {
		c := company{id: fmt.Sprintf("p%03d", i), domain: fmt.Sprintf("p%03d.example", i), devtools: true, passed: "2023-04-11"}
		switch {
		case i < 20:
			c.round = "2025-02-03" // a lead
		case i < 120:
			c.round = "2022-01-01" // a round before its pass
		}
		cs = append(cs, c)
	}
	fx := huntFixture(t, &world{companies: cs})
	fx.run(model.FoundryFindingsHunt)
	var miss, cover float64
	for _, s := range fx.db.seriesAdded {
		switch s.Point {
		case "miss_share":
			miss = s.Sample.Value
		case "success_coverage":
			cover = s.Sample.Value
		}
	}
	assert.InDelta(t, 20.0/250.0, miss, 1e-9)
	assert.InDelta(t, 120.0/250.0, cover, 1e-9)
}

// ownerFixture is a hunt over 250 passes whose anchor returns the owner: one partner's 60, of which flint raise after the
// pass, and the other 190, of which rest do. Each pass and each round is on a day of its own: a day most of a column's rows
// hold is an import, which no lead rests on.
func ownerFixture(t *testing.T, flint, rest int) *fixture {
	t.Helper()
	var cs []company
	for i := range 250 {
		c := company{id: fmt.Sprintf("p%03d", i), domain: fmt.Sprintf("p%03d.example", i), devtools: true, passed: fmt.Sprintf("2023-%02d-%02d", 1+i/28, 1+i%28), owner: "Cedar"}
		if i < 60 {
			c.owner = "Flint"
		}
		if i < flint || i >= 60 && i < 60+rest {
			c.round = fmt.Sprintf("2025-%02d-%02d", 1+i/28, 1+i%28)
		}
		cs = append(cs, c)
	}
	fx := huntFixture(t, &world{companies: cs})
	fx.db.hunts[0].Goal.Kind = model.GoalHunt{CriteriaJSON: json.RawMessage(strings.Replace(vcCriteria(), `[{"at":0,"prop":null},{"at":1,"prop":"status_since"}]`, `[{"at":0,"prop":null},{"at":1,"prop":"status_since"},{"at":1,"prop":"owner"}]`, 1)), Rev: 3}
	fx.db.goals[0].Kind = fx.db.hunts[0].Goal.Kind
	return fx
}

func missPatterns(fx *fixture) []store.FoundryFindingWrite {
	var out []store.FoundryFindingWrite
	for _, w := range fx.db.written() {
		if w.Kind == model.FindingInsight && w.Family == model.FamilyHunt {
			out = append(out, w)
		}
	}
	return out
}

// T6: the passes of one partner become leads far more often than the rest's; the pattern is found over a pass of more
// than one screen page, and named by the owner the anchor returns. It is the hunt pass's: a full run that makes no hunt
// pass keeps it, and a complete pass that no longer finds it ends it.
func TestHuntFindsAMissPatternOnTheOwner(t *testing.T) {
	fx := ownerFixture(t, 17, 3)
	fx.run(model.FoundryFindingsHunt)
	patterns := missPatterns(fx)
	require.Len(t, patterns, 1, "the Flint pattern")
	w := patterns[0]
	g := huntGoalID
	open := func(fx *fixture) {
		f := asStored(w, model.FindingNew{}, testNow.AddDate(0, 0, -1))
		f.Origin, f.GoalID = model.OriginDetector, &g
		fx.db.toCheck = append(fx.db.toCheck, f)
		fx.db.states = append(fx.db.states, stateOfFinding(f))
	}

	t.Run("a full run without a hunt pass keeps it", func(t *testing.T) {
		full := ownerFixture(t, 17, 3)
		full.db.hunts = nil
		open(full)
		full.run(model.FoundryFindingsFull)
		got, lost := full.db.written()[w.Fingerprint]
		if lost {
			_, isLost := got.Event.(findings.Lost)
			require.False(t, isLost, "the pattern is the hunt pass's, not the catalogue's")
		}
	})
	t.Run("a pass that no longer finds it ends it", func(t *testing.T) {
		flat := ownerFixture(t, 4, 4)
		open(flat)
		flat.run(model.FoundryFindingsHunt)
		got, ok := flat.db.written()[w.Fingerprint]
		require.True(t, ok)
		lost, ok := got.Event.(findings.Lost)
		require.True(t, ok, "%T", got.Event)
		assert.IsType(t, model.StaleNotRefound{}, lost.Reason)
	})
}

// The pattern is tested only over a complete lead set: a pass that left survivors unproven (past the run's 20 new
// leads) holds the first by score, so it publishes no pattern and its coverage says why. A pattern an earlier complete
// pass found stays open, ended only by a complete pass.
func TestHuntMissPatternNeedsEverySurvivorProven(t *testing.T) {
	cover := func(fx *fixture) huntOut {
		end := fx.run(model.FoundryFindingsHunt)
		var cov coverage
		require.NoError(t, json.Unmarshal(end.Coverage, &cov))
		require.Len(t, cov.Hunts, 1)
		return cov.Hunts[0]
	}
	over := ownerFixture(t, 18, 4)
	got := cover(over)
	assert.Equal(t, uint32(findings.NewLeadsPerRun), got.Published)
	assert.Equal(t, "unproven_survivors", got.MissSkipped)
	assert.Equal(t, uint32(2), got.Unproven)
	assert.Zero(t, got.MissTests)
	assert.Empty(t, missPatterns(over), "20 of 22 leads are not the lead set")

	whole := ownerFixture(t, 17, 3)
	got = cover(whole)
	assert.Empty(t, got.MissSkipped)
	assert.Zero(t, got.Unproven)
	assert.NotZero(t, got.MissTests)
	require.Len(t, missPatterns(whole), 1)

	t.Run("an open pattern survives a pass that skipped the test", func(t *testing.T) {
		g := huntGoalID
		f := asStored(missPatterns(whole)[0], model.FindingNew{}, testNow.AddDate(0, 0, -1))
		f.Origin, f.GoalID = model.OriginDetector, &g
		skipped := ownerFixture(t, 18, 4)
		skipped.db.toCheck = append(skipped.db.toCheck, f)
		skipped.db.states = append(skipped.db.states, stateOfFinding(f))
		cover(skipped)
		if w, ok := skipped.db.written()[f.Fingerprint]; ok {
			_, isLost := w.Event.(findings.Lost)
			require.False(t, isLost, "only a complete pass ends the pattern")
		}
	})
}

// The pattern's leads are verified ones: a pass whose candidates all sit on an import day passes the screen as leads
// and the proof drops every one, so it has no lead to be a pattern of.
func TestHuntMissPatternCountsVerifiedLeadsOnly(t *testing.T) {
	var cs []company
	for i := range 250 {
		c := company{id: fmt.Sprintf("p%03d", i), domain: fmt.Sprintf("p%03d.example", i), devtools: true, passed: "2023-04-11", owner: "Cedar"}
		if i < 60 {
			c.owner = "Flint"
		}
		if i < 18 || i >= 60 && i < 64 {
			c.round = "2025-02-03"
		}
		cs = append(cs, c)
	}
	fx := huntFixture(t, &world{companies: cs})
	fx.db.hunts[0].Goal.Kind = model.GoalHunt{CriteriaJSON: json.RawMessage(strings.Replace(vcCriteria(), `[{"at":0,"prop":null},{"at":1,"prop":"status_since"}]`, `[{"at":0,"prop":null},{"at":1,"prop":"status_since"},{"at":1,"prop":"owner"}]`, 1)), Rev: 3}
	fx.db.goals[0].Kind = fx.db.hunts[0].Goal.Kind
	fx.run(model.FoundryFindingsHunt)
	for _, w := range fx.db.written() {
		require.False(t, w.Kind == model.FindingInsight && w.Family == model.FamilyHunt, "no verified lead, no pattern")
	}
}
