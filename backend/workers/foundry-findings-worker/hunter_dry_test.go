package foundryfindingsworker

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/findings/swarm"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// dryOf runs the hunter's dry run of a delta over the world, as the hunter's tool would.
func dryOf(t *testing.T, w *world, d findings.Delta) findings.DryRun {
	t.Helper()
	fx := huntFixture(t, w)
	fx.db.hunts[0].Weekly = true
	s := withSwarm(fx, &scriptedSwarm{})
	var dry findings.DryRun
	s.hunt = func(ctx context.Context, env Env, in HuntIn) (HuntOut, error) {
		confirmed, err := findings.ParseCriteria([]byte(vcCriteria()))
		require.NoError(t, err)
		variant, err := d.Apply(confirmed)
		require.NoError(t, err)
		dry, err = env.Dry.DryRun(ctx, in.Goal.ID, variant)
		require.NoError(t, err)
		return HuntOut{End: "done"}, nil
	}
	fx.run(model.FoundryFindingsHunt)
	return dry
}

func str(s string) json.RawMessage { return json.RawMessage(fmt.Sprintf("%q", s)) }

// A variant's new subjects are found wherever they sit: the dry run reads the rows of the query the variant adds, not the
// first page of the anchors (200 rows, the newest), which a company passed on long ago is never in.
func TestADryRunFindsANewSubjectBeyondTheFirstPageOfAnchors(t *testing.T) {
	w := &world{}
	for i := range 230 {
		w.companies = append(w.companies, company{id: fmt.Sprintf("n%03d", i), domain: fmt.Sprintf("n%03d.example", i), devtools: true, passed: fmt.Sprintf("2024-%02d-%02d", 1+i/28%12, 1+i%28), round: "2025-06-01"})
	}
	w.companies = append(w.companies, company{id: "old", domain: "old.example", synonym: true, passed: "2019-01-01", round: "2025-02-03"})
	dry := dryOf(t, w, findings.AddValues{At: findings.CondAt{Criterion: "thesis", Step: -1}, Values: []json.RawMessage{str("devtools2")}})
	assert.Equal(t, uint32(1), dry.New)
	assert.Equal(t, []findings.EntityRef{{Type: "Company", ID: "old"}}, dry.Samples)
}

// A narrowing is dry-run over the rows it leaves out: the variant finds fewer of the subjects the criteria find.
func TestADryRunOfANarrowingCountsWhatItLeavesOut(t *testing.T) {
	w := plantedWorld()
	w.get("c1").sub = "crypto"
	w.get("c6").sub = "crypto"
	left := dryOf(t, w, findings.ExcludeValues{At: findings.CondAt{Criterion: "thesis", Step: -1}, Values: []json.RawMessage{str("crypto")}})
	assert.Equal(t, uint32(0), left.New)
	assert.Equal(t, uint32(1), left.Counts["confirmed"], "c1 of that sub-sector is a lead (c6 has no round after its pass)")
	assert.Equal(t, uint32(0), left.Counts["variant"], "and the variant leaves it out")
	none := dryOf(t, w, findings.ExcludeValues{At: findings.CondAt{Criterion: "thesis", Step: -1}, Values: []json.RawMessage{str("no such sub-sector")}})
	assert.Equal(t, none.Counts["variant"], none.Counts["confirmed"], "a value nobody holds leaves nothing out")
}

// The hunter is told what each dismissed lead matched on: the pass's screened subjects are read again, their identity is
// hashed as a lead's is, and those a dismissed lead's hash names give the values of the props the criteria's Match
// conditions test.
func TestTheHunterIsToldWhatDismissedLeadsMatchedOn(t *testing.T) {
	w := plantedWorld()
	w.get("c1").sub = "crypto"
	w.get("c2").sub = "crypto"
	fx := huntFixture(t, w)
	fx.db.hunts[0].Weekly = true
	hash := func(domain string) []byte { return store.FoundrySubjectHash("Company", domain) }
	fx.db.exclusions = []model.FoundryLeadExclusion{
		{GoalID: huntGoalID, SubjectHash: hash("one.example"), Reason: model.DismissNotAFit},
		{GoalID: huntGoalID, SubjectHash: hash("two.example"), Reason: model.DismissNotAFit},
		{GoalID: huntGoalID, SubjectHash: hash("unseen.example"), Reason: model.DismissAlreadyHandled},
	}
	s := withSwarm(fx, &scriptedSwarm{})
	fx.run(model.FoundryFindingsHunt)
	require.Equal(t, 1, s.hunts)
	got := s.lastHunt.Dismissed
	require.Len(t, got, 3)
	assert.Equal(t, DismissedLead{Reason: "not_a_fit", Match: []string{"sector: crypto"}}, got[0])
	assert.Equal(t, DismissedLead{Reason: "not_a_fit", Match: []string{"sector: crypto"}}, got[1])
	assert.Equal(t, DismissedLead{Reason: "already_handled"}, got[2], "a lead the pass did not reach keeps its reason only")
}

func TestWithNoDismissedLeadsTheHunterReadsNothingMore(t *testing.T) {
	fx := huntFixture(t, plantedWorld())
	fx.db.hunts[0].Weekly = true
	s := withSwarm(fx, &scriptedSwarm{})
	fx.run(model.FoundryFindingsHunt)
	assert.Empty(t, s.lastHunt.Dismissed)
}

// A dry run says how many new subjects each query a variant adds names, so a value that names none can be told.
func TestADryRunCountsTheNewSubjectsOfEachAddedQuery(t *testing.T) {
	w := plantedWorld()
	w.companies = append(w.companies, company{id: "c7", domain: "seven.example", synonym: true, passed: "2023-05-05", round: "2025-03-03"})
	dry := dryOf(t, w, findings.AddValues{At: findings.CondAt{Criterion: "thesis", Step: -1}, Values: []json.RawMessage{str("devtools2"), str("nobody")}})
	assert.Equal(t, []uint32{1, 0}, dry.NewBy)
	assert.Equal(t, []bool{false, false}, dry.Cut, "both queries were read in full: the second names nothing new")
}

// The dry run screens at most 200 subjects. A value whose query names more than were screened, or names subjects past the
// cap, is cut: its count of new subjects is a floor and a 0 there is unknown, not idle.
func TestADryRunMarksTheQueriesItDidNotReadInFull(t *testing.T) {
	w := plantedWorld()
	for i := range 230 { // the first value names more subjects than the dry run screens
		w.companies = append(w.companies, company{id: fmt.Sprintf("s%03d", i), domain: fmt.Sprintf("s%03d.example", i), synonym: true})
	}
	w.companies = append(w.companies, company{id: "c7", domain: "seven.example", synonym3: true, passed: "2023-05-05", round: "2025-03-03"})
	dry := dryOf(t, w, findings.AddValues{At: findings.CondAt{Criterion: "thesis", Step: -1}, Values: []json.RawMessage{str("devtools2"), str("devtools3")}})
	require.Len(t, dry.NewBy, 2)
	assert.Equal(t, uint32(0), dry.NewBy[1], "the second value's subject was never screened")
	assert.Equal(t, []bool{true, true}, dry.Cut)
}

// A widening costs the requests of the variant's screen of the subjects its new query names and the confirmed criteria's screen of those that pass.
// screen of those that pass; and a new alternative is seen through its own anchor, not by seeding every anchor again.
func TestAWideningsDryRunReadsLittle(t *testing.T) {
	w := plantedWorld()
	w.companies = append(w.companies, company{id: "c7", domain: "seven.example", synonym: true, passed: "2023-05-05", round: "2025-03-03"})
	for i := range 130 { // named by the new query and passing nothing: the confirmed criteria need not screen them
		w.companies = append(w.companies, company{id: fmt.Sprintf("s%03d", i), domain: fmt.Sprintf("s%03d.example", i), synonym: true})
	}
	fx := huntFixture(t, w)
	fx.db.hunts[0].Weekly = true
	s := withSwarm(fx, &scriptedSwarm{})
	var used int
	s.hunt = func(ctx context.Context, env Env, in HuntIn) (HuntOut, error) {
		confirmed, err := findings.ParseCriteria([]byte(vcCriteria()))
		require.NoError(t, err)
		variant, err := findings.AddValues{At: findings.CondAt{Criterion: "thesis", Step: -1}, Values: []json.RawMessage{str("devtools2")}}.Apply(confirmed)
		require.NoError(t, err)
		_, err = env.Dry.DryRun(ctx, in.Goal.ID, variant)
		require.NoError(t, err)
		used = env.Dry.(*dryRunner).Requests()
		return HuntOut{End: "done"}, nil
	}
	fx.run(model.FoundryFindingsHunt)
	assert.LessOrEqual(t, used, 40, "two pages of the variant's screen, one of the confirmed criteria's")
}

// Every Helix request the hunter makes counts in its budget and in what it reports: the reads that tell it what dismissed
// leads matched on, and its own reads, beside its dry runs'.
func TestTheHuntersContextAndOwnReadsCountAsItsRequests(t *testing.T) {
	w := plantedWorld()
	w.get("c1").sub = "crypto"
	fx := huntFixture(t, w)
	fx.db.hunts[0].Weekly = true
	fx.db.exclusions = []model.FoundryLeadExclusion{{GoalID: huntGoalID, SubjectHash: store.FoundrySubjectHash("Company", "one.example"), Reason: model.DismissNotAFit}}
	s := withSwarm(fx, &scriptedSwarm{})
	var opening, afterReads int
	s.hunt = func(ctx context.Context, env Env, in HuntIn) (HuntOut, error) {
		opening = env.Dry.(*dryRunner).Requests()
		_, _ = env.Reader.Read(ctx, []json.RawMessage{json.RawMessage(`{"query":{}}`), json.RawMessage(`{"query":{}}`), json.RawMessage(`{"query":{}}`)})
		afterReads = env.Dry.(*dryRunner).Requests()
		return HuntOut{End: "done"}, nil
	}
	fx.run(model.FoundryFindingsHunt)
	assert.Equal(t, 1, opening, "the one page of subjects read for what the dismissed lead matched on")
	assert.Equal(t, opening+3, afterReads, "three items of the hunter's own read")
}

// The model's own reads keep to the same 200 as the dry runs: a read that does not fit in what is left is refused whole,
// as the engine refuses a read past its budget, and nothing is counted or raised.
func TestAHunterReadThatDoesNotFitIsRefusedWhole(t *testing.T) {
	fx := huntFixture(t, plantedWorld())
	fx.db.hunts[0].Weekly = true
	s := withSwarm(fx, &scriptedSwarm{})
	var left, afterFive, afterTwo, afterOne int
	var five, two, one Reply
	s.hunt = func(ctx context.Context, env Env, in HuntIn) (HuntOut, error) {
		d := env.Dry.(*dryRunner)
		read := func(n int) (Reply, error) {
			items := make([]json.RawMessage, n)
			for i := range items {
				items[i] = json.RawMessage(`{"query":{}}`)
			}
			return env.Reader.Read(ctx, items)
		}
		d.used = swarm.MaxHunterRequests - 2
		var err error
		five, err = read(5)
		require.NoError(t, err)
		afterFive = d.Requests()
		two, err = read(2)
		require.NoError(t, err)
		afterTwo = d.Requests()
		one, err = read(1)
		require.NoError(t, err)
		afterOne = d.Requests()
		left = swarm.MaxHunterRequests
		return HuntOut{End: "done"}, nil
	}
	fx.run(model.FoundryFindingsHunt)
	budget := findings.Failed{Code: string(ontologyagent.ReadBudgetExceeded)}
	assert.Equal(t, []findings.Outcome{budget, budget, budget, budget, budget}, five.Outcomes, "a read of five at 198 is refused whole")
	assert.Equal(t, left-2, afterFive, "a refused read counts nothing")
	assert.Len(t, two.Outcomes, 2)
	assert.NotContains(t, two.Outcomes, findings.Outcome(budget), "a read that fits the last two is read")
	assert.Equal(t, left, afterTwo)
	assert.Equal(t, []findings.Outcome{budget}, one.Outcomes)
	assert.Equal(t, left, afterOne, "the bound is never passed")
	assert.Equal(t, five.Stamp, one.Stamp)
}
