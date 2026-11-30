package foundryfindingsworker

import (
	"encoding/json"
	"github.com/helixdb/helix-foundry/backend/access"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// firstBreaks is the breaks insight a first run publishes, as the store would hold it open.
func firstBreaks(t *testing.T) store.FoundryFindingWrite {
	t.Helper()
	fx := breaksFixture(t)
	fx.run(model.FoundryFindingsFull)
	return only(t, fx.db.written())
}

func lostOf(t *testing.T, fx *fixture, w store.FoundryFindingWrite) model.FindingStaleReason {
	t.Helper()
	got, ok := fx.db.written()[w.Fingerprint]
	require.True(t, ok, "the finding got an event")
	lost, ok := got.Event.(findings.Lost)
	require.True(t, ok, "%T", got.Event)
	return lost.Reason
}

func (fx *fixture) open(w store.FoundryFindingWrite, origin model.FindingOrigin, measured time.Time, failures uint8) *model.FoundryFinding {
	f := asStored(w, model.FindingNew{}, measured)
	f.Origin, f.CheckFailures = origin, failures
	fx.db.toCheck = append(fx.db.toCheck, f)
	fx.db.states = append(fx.db.states, stateOfFinding(f))
	return f
}

// A detector finding is seen again when detection makes it again, and otherwise by what became of its measures.
func TestDetectorFindingRecheck(t *testing.T) {
	w := firstBreaks(t)
	yesterday := testNow.AddDate(0, 0, -1)
	breaksRead := compact(`{"query":` + countQuery("Invoice", "breaks") + `}`)

	t.Run("detected again: seen, its proof replaced", func(t *testing.T) {
		fx := breaksFixture(t)
		fx.open(w, model.OriginDetector, yesterday, 0)
		fx.run(model.FoundryFindingsFull)
		got := fx.db.written()[w.Fingerprint]
		seen, ok := got.Event.(findings.Seen)
		require.True(t, ok)
		assert.IsType(t, findings.Opens{}, seen.Strength)
	})
	t.Run("measured and no longer there: not refound", func(t *testing.T) {
		fx := breaksFixture(t)
		fx.setAnswer("breaks|Invoice|paid_after_issued", countAnswer(2))
		fx.open(w, model.OriginDetector, yesterday, 0)
		fx.run(model.FoundryFindingsFull)
		assert.IsType(t, model.StaleNotRefound{}, lostOf(t, fx, w))
	})
	t.Run("skipped this run: waits, with no event", func(t *testing.T) {
		fx := breaksFixture(t)
		fx.read.errs[breaksRead] = `{"code":"too_broad","message":"x","limit":1,"count":9}`
		fx.open(w, model.OriginDetector, yesterday, 0)
		fx.run(model.FoundryFindingsFull)
		assert.NotContains(t, fx.db.written(), w.Fingerprint)
	})
	t.Run("unmeasured for over seven days: not rechecked", func(t *testing.T) {
		fx := breaksFixture(t)
		fx.read.errs[breaksRead] = `{"code":"too_broad","message":"x","limit":1,"count":9}`
		fx.open(w, model.OriginDetector, testNow.AddDate(0, 0, -9), 0)
		fx.run(model.FoundryFindingsFull)
		assert.IsType(t, model.StaleNotRechecked{}, lostOf(t, fx, w))
	})
	t.Run("the catalogue no longer plans it: not measurable", func(t *testing.T) {
		fx := newFixture(t)
		fx.measure(planEntry{key: "count|Invoice", family: "volume", types: []string{"Invoice"}, query: countQuery("Invoice", "count"), answer: countAnswer(400)})
		fx.open(w, model.OriginDetector, yesterday, 0)
		fx.run(model.FoundryFindingsFull)
		assert.IsType(t, model.StaleNotMeasurable{}, lostOf(t, fx, w))
	})
	t.Run("a time-dependent finding must be gone twice", func(t *testing.T) {
		build := func() *fixture {
			fx := newFixture(t)
			fx.measure(planEntry{key: "count|Invoice", family: "volume", types: []string{"Invoice"}, query: countQuery("Invoice", "count"), answer: countAnswer(400)})
			fx.measure(planEntry{key: "breaks|Invoice|paid_after_issued", family: "breaks", types: []string{"Invoice"}, query: countQuery("Invoice", "breaks"), answer: countAnswer(2), timeDep: true})
			return fx
		}
		fx := build()
		fx.open(w, model.OriginDetector, yesterday, 0)
		fx.run(model.FoundryFindingsFull)
		assert.NotContains(t, fx.db.written(), w.Fingerprint, "the first miss is no event")
		assert.Equal(t, []string{w.Fingerprint}, fx.db.failures, "it is remembered")

		fx = build()
		fx.open(w, model.OriginDetector, yesterday, 1)
		fx.run(model.FoundryFindingsFull)
		assert.IsType(t, model.StaleNotRefound{}, lostOf(t, fx, w))
	})
	t.Run("a share between the keep and open bars keeps an open finding", func(t *testing.T) {
		fx := breaksFixture(t)
		fx.setAnswer("breaks|Invoice|paid_after_issued", countAnswer(14)) // 3.5%: below the 5% bar, above half of it
		fx.open(w, model.OriginDetector, yesterday, 0)
		fx.run(model.FoundryFindingsFull)
		seen, ok := fx.db.written()[w.Fingerprint].Event.(findings.Seen)
		require.True(t, ok)
		assert.IsType(t, findings.Keeps{}, seen.Strength)

		fx = breaksFixture(t)
		fx.setAnswer("breaks|Invoice|paid_after_issued", countAnswer(14))
		fx.run(model.FoundryFindingsFull)
		assert.Empty(t, fx.db.written(), "with none open it does not open")
	})
}

// An agent's finding is replayed read by read on the current load.
func TestAgentFindingRecheck(t *testing.T) {
	w := firstBreaks(t)
	today := testNow
	yesterday := testNow.AddDate(0, 0, -1)
	breaksRead := compact(`{"query":` + countQuery("Invoice", "breaks") + `}`)
	countRead := compact(`{"query":` + countQuery("Invoice", "count") + `}`)

	t.Run("claims still hold: seen with the fresh proof", func(t *testing.T) {
		fx := breaksFixture(t)
		fx.setAnswer("breaks|Invoice|paid_after_issued", countAnswer(44))
		fx.open(w, model.OriginAgent, today, 0)
		fx.run(model.FoundryFindingsFull)
		got := fx.db.written()[w.Fingerprint]
		_, ok := got.Event.(findings.Seen)
		require.True(t, ok)
		proof, err := findings.ParseProof(got.Proof)
		require.NoError(t, err)
		var fresh bool
		for _, ev := range proof.Evidence {
			if string(ev.Read) != "" && compact(string(ev.Read)) == breaksRead {
				fresh = assertAnswerCount(t, ev.Answer, 44)
			}
		}
		assert.True(t, fresh, "the proof holds today's answer")
		assert.Equal(t, w.Body, got.Body, "what it says is kept")
	})
	t.Run("a claim false today: the data changed", func(t *testing.T) {
		fx := breaksFixture(t)
		fx.setAnswer("breaks|Invoice|paid_after_issued", countAnswer(2))
		fx.open(w, model.OriginAgent, today, 0)
		fx.run(model.FoundryFindingsFull)
		assert.IsType(t, model.StaleDataChanged{}, lostOf(t, fx, w))
	})
	t.Run("false today but true on the day it was made: time passed", func(t *testing.T) {
		fx := breaksFixture(t)
		fx.setAnswer("breaks|Invoice|paid_after_issued", countAnswer(2))
		fx.read.byDay["2026-10-26"] = map[string]string{breaksRead: countAnswer(40), countRead: countAnswer(400)}
		f := fx.open(w, model.OriginAgent, today, 0)
		f.Proof = stampedAt(t, w, "2026-10-26")
		fx.run(model.FoundryFindingsFull)
		assert.IsType(t, model.StaleTimePassed{}, lostOf(t, fx, w))
	})
	t.Run("false on both days: the data changed", func(t *testing.T) {
		fx := breaksFixture(t)
		fx.setAnswer("breaks|Invoice|paid_after_issued", countAnswer(2))
		fx.read.byDay["2026-10-26"] = map[string]string{breaksRead: countAnswer(1), countRead: countAnswer(400)}
		f := fx.open(w, model.OriginAgent, today, 0)
		f.Proof = stampedAt(t, w, "2026-10-26")
		fx.run(model.FoundryFindingsFull)
		assert.IsType(t, model.StaleDataChanged{}, lostOf(t, fx, w))
	})
	t.Run("a type gone from the version: schema gone", func(t *testing.T) {
		fx := breaksFixture(t)
		fx.read.errs[breaksRead] = `{"code":"invalid","message":"no type Invoice"}`
		fx.open(w, model.OriginAgent, today, 0)
		fx.run(model.FoundryFindingsFull)
		assert.IsType(t, model.StaleSchemaGone{}, lostOf(t, fx, w))
	})
	t.Run("a read too broad is kept, and the third failure in a row is unreadable", func(t *testing.T) {
		fx := breaksFixture(t)
		fx.read.errs[breaksRead] = `{"code":"too_broad","message":"x","limit":1,"count":9}`
		fx.open(w, model.OriginAgent, yesterday, 0)
		fx.run(model.FoundryFindingsFull)
		assert.NotContains(t, fx.db.written(), w.Fingerprint)
		assert.Equal(t, []string{w.Fingerprint}, fx.db.failures)

		fx = breaksFixture(t)
		fx.read.errs[breaksRead] = `{"code":"too_broad","message":"x","limit":1,"count":9}`
		fx.open(w, model.OriginAgent, yesterday, 2)
		fx.run(model.FoundryFindingsFull)
		assert.IsType(t, model.StaleUnreadable{}, lostOf(t, fx, w))
	})
	t.Run("a proof stripped for age is not replayed", func(t *testing.T) {
		fx := breaksFixture(t)
		fx.setAnswer("breaks|Invoice|paid_after_issued", countAnswer(2)) // detection does not make it again
		f := fx.open(w, model.OriginAgent, yesterday, 0)
		expired := yesterday
		f.Proof.ExpiredAt = &expired
		fx.run(model.FoundryFindingsFull)
		assert.NotContains(t, fx.db.written(), w.Fingerprint)
	})
}

func assertAnswerCount(t *testing.T, answer json.RawMessage, n int) bool {
	t.Helper()
	var a struct {
		Result struct {
			Count int `json:"count"`
		} `json:"result"`
	}
	require.NoError(t, json.Unmarshal(answer, &a))
	return a.Result.Count == n
}

// stampedAt is the stored proof of w with its Live evidence made on another day, as an older run's.
func stampedAt(t *testing.T, w store.FoundryFindingWrite, day string) *model.FoundryFindingsProof {
	t.Helper()
	p, err := findings.ParseProof(w.Proof)
	require.NoError(t, err)
	d := findings.MustDay(day)
	for i, ev := range p.Evidence {
		if at, ok := ev.At.(findings.AtLive); ok {
			at.AskedOn = d
			p.Evidence[i].At = at
		}
	}
	raw, err := findings.MarshalProof(p)
	require.NoError(t, err)
	return &model.FoundryFindingsProof{JSON: raw, Hash: "h", AskedOn: d.Time()}
}

// A decision whose removal flip's premise is gone (its impact read, replayed, no longer ends the predicate) is stale
// as flipped; one whose premise still carries it is seen.
func TestDecisionFlipRecheck(t *testing.T) {
	w := firstBreaks(t)
	proof, err := findings.ParseProof(w.Proof)
	require.NoError(t, err)
	change := findings.RemoveFact{Link: "invoice_for", Subject: findings.EntityRef{Type: "Invoice", ID: "i1"}, Object: findings.EntityRef{Type: "Account", ID: "a1"}}
	impactRead, err := findings.ImpactRead(change, "derived:late")
	require.NoError(t, err)
	lostLate := `{"kind":"impact","opened":[],"resolved":[],"gained":[],"lost":[{"pred":"derived:late","args":[{"type":"Invoice","id":"i1"}]}]}`
	ev, err := findings.NewEvidence("i9", impactRead, findings.AtLive{Stamp: findings.Stamp{LoadID: loadID, VersionID: verID, State: findings.LoadState{LoadID: loadID, Rev: 7}, AskedOn: findings.DayOf(testNow)}}, json.RawMessage(lostLate))
	require.NoError(t, err)
	proof.Evidence = append(proof.Evidence, ev)
	rawProof, err := findings.MarshalProof(proof)
	require.NoError(t, err)
	decision := findings.Decision{
		Action: findings.Action{Kind: findings.ActionFix}, Goal: "g1", RestsOn: []findings.ClaimID{proof.Claims[0].ID},
		Options: []findings.Option{{ID: "o1", Label: "Fix it"}, {ID: "o2", DoNothing: true, Label: findings.DoNothingLabel}},
		Flips:   []findings.Flip{findings.RemovalFlip{Change: change, Impact: "i9", Pred: "derived:late"}},
	}
	body, err := findings.MarshalBody(decision)
	require.NoError(t, err)

	wd := w
	wd.Fingerprint = "decision-of-breaks" // a decision is another finding than the insight detection makes again
	build := func(impactNow string) *fixture {
		fx := breaksFixture(t)
		fx.read.answers[compact(string(impactRead))] = impactNow
		f := fx.open(wd, model.OriginAgent, testNow, 0)
		f.Kind, f.Body, f.Proof = model.FindingDecision, body, &model.FoundryFindingsProof{JSON: rawProof, Hash: "h", AskedOn: testNow}
		fx.db.states[0].Kind = model.FindingDecision
		return fx
	}
	fx := build(lostLate)
	fx.run(model.FoundryFindingsFull)
	_, ok := fx.db.written()[wd.Fingerprint].Event.(findings.Seen)
	assert.True(t, ok, "removing the premise still ends the predicate")

	fx = build(`{"kind":"impact","opened":[],"resolved":[],"gained":[],"lost":[]}`)
	fx.run(model.FoundryFindingsFull)
	assert.IsType(t, model.StaleFlipped{}, lostOf(t, fx, wd), "the premise no longer carries it")
}

// A finding on a segmented window rests on a key the catalogue does not name: while the run plans it, a read it
// could not make leaves the finding waiting, as for any key of the catalogue, and is not "no longer measurable".
func TestSegmentFindingIsInTheCatalogueWhileItsKeyIsPlanned(t *testing.T) {
	segmentFixture := func() *fixture {
		fx := newFixture(t)
		for _, back := range []string{"0", "1", "2", "3", "364"} {
			key := "window|Invoice|issued_on|" + back
			fx.measure(planEntry{key: key, family: "trend", types: []string{"Invoice"}, query: countQuery("Invoice", key), answer: countAnswer(400)})
		}
		values := `{"kind":"query","query_echo":{},"result":{"kind":"fold","total":{"values":1200,"results":{"count":1200}},"groups":[{"key":"paid","values":900,"results":{"count":900}},{"key":"overdue","values":300,"results":{"count":300}}],"total_groups":2},"stats":{"matched":0,"patterns":0,"terminal":"store"}}`
		fx.measure(planEntry{key: "values|Invoice|status", family: "mix", types: []string{"Invoice"}, query: countQuery("Invoice", "values"), answer: values})
		for back, n := range map[string]int{"0": 90, "1": 41, "2": 42, "3": 40, "364": 20} {
			key := "segmented|window%7CInvoice%7Cissued_on%7C" + back + "|status|overdue"
			fx.measure(planEntry{key: key, family: "segment_trend", types: []string{"Invoice"}, query: countQuery("Invoice", key), answer: countAnswer(n), segment: true})
		}
		return fx
	}
	fx := segmentFixture()
	fx.run(model.FoundryFindingsFull)
	var w store.FoundryFindingWrite
	for _, got := range fx.db.written() {
		if strings.Contains(string(got.Identities), "segmented|") {
			w = got
		}
	}
	require.NotEmpty(t, w.Fingerprint, "the segment's finding opens")

	fx = segmentFixture()
	fx.read.errs[compact(`{"query":`+countQuery("Invoice", "segmented|window%7CInvoice%7Cissued_on%7C0|status|overdue")+`}`)] = `{"code":"budget","message":"too slow","limit":1}`
	fx.open(w, model.OriginDetector, testNow.AddDate(0, 0, -1), 0)
	fx.run(model.FoundryFindingsFull)
	assert.NotContains(t, fx.db.written(), w.Fingerprint, "it waits")
}

// A change that opened holds against the answer it recorded, however many loads read the same data since: the
// newest measure on another load state is that data again, which would end the finding as not refound.
func TestChangeHoldsAgainstItsRecordedBaseline(t *testing.T) {
	newFx := func() *fixture {
		fx := newFixture(t)
		fx.measure(planEntry{key: "count|Invoice", family: "volume", types: []string{"Invoice"}, query: countQuery("Invoice", "count"), answer: countAnswer(600)})
		return fx
	}
	// the first load's run: 400 recorded a week ago, 600 now
	first := newFx()
	first.storedMeasure("count|Invoice", countAnswer(400), oldState, testNow.AddDate(0, 0, -7))
	first.run(model.FoundryFindingsFull)
	w := only(t, first.db.written())
	require.Equal(t, model.FindingChange, w.Kind)
	yesterday := testNow.AddDate(0, 0, -1)
	// the next load of the same data: the store's newest measure is the first load's 600
	reloaded := func(answer string) *fixture {
		fx := newFx()
		fx.storedMeasure("count|Invoice", countAnswer(600), findings.LoadState{LoadID: "01PREVLOAD0000000000000AAA", Rev: 5}, yesterday)
		fx.setAnswer("count|Invoice", answer)
		return fx
	}
	recordedCount := func(t *testing.T, w store.FoundryFindingWrite) int {
		t.Helper()
		p, err := findings.ParseProof(w.Proof)
		require.NoError(t, err)
		for _, ev := range p.Evidence {
			if _, ok := ev.At.(findings.AtRecorded); ok {
				var a struct{ Result struct{ Count int } }
				require.NoError(t, json.Unmarshal(ev.Answer, &a))
				return a.Result.Count
			}
		}
		t.Fatal("no recorded evidence")
		return 0
	}
	restamp := func(f func(*findings.Stamp)) *model.FoundryFindingsProof {
		p, err := findings.ParseProof(w.Proof)
		require.NoError(t, err)
		for i, ev := range p.Evidence {
			if at, ok := ev.At.(findings.AtRecorded); ok {
				f(&at.Stamp)
				p.Evidence[i].At = at
			}
		}
		raw, err := findings.MarshalProof(p)
		require.NoError(t, err)
		return &model.FoundryFindingsProof{JSON: raw, Hash: "h", AskedOn: w.AskedOn}
	}

	t.Run("an identical re-load: seen against the recorded answer, not lost", func(t *testing.T) {
		fx := reloaded(countAnswer(600))
		fx.open(w, model.OriginDetector, yesterday, 0)
		fx.run(model.FoundryFindingsFull)
		got := fx.db.written()[w.Fingerprint]
		_, ok := got.Event.(findings.Seen)
		require.True(t, ok, "%T", got.Event)
		assert.Equal(t, 400, recordedCount(t, got), "it still says it moved from what was recorded")
	})
	t.Run("the data returns to the baseline: not refound", func(t *testing.T) {
		fx := reloaded(countAnswer(400))
		fx.open(w, model.OriginDetector, yesterday, 0)
		fx.run(model.FoundryFindingsFull)
		assert.IsType(t, model.StaleNotRefound{}, lostOf(t, fx, w))
	})
	t.Run("a recorded baseline older than 35 days is not compared", func(t *testing.T) {
		fx := reloaded(countAnswer(600))
		f := fx.open(w, model.OriginDetector, yesterday, 0)
		f.Proof = restamp(func(s *findings.Stamp) { s.AskedOn = findings.DayOf(testNow.AddDate(0, 0, -40)) })
		end := fx.run(model.FoundryFindingsFull)
		assert.IsType(t, model.StaleNotRefound{}, lostOf(t, fx, w))
		assert.Contains(t, string(end.Coverage), "baseline older than 35 days")
	})
	t.Run("a version that moved since it was recorded does not hold the change back", func(t *testing.T) {
		fx := reloaded(countAnswer(600))
		f := fx.open(w, model.OriginDetector, yesterday, 0)
		f.Proof = restamp(func(s *findings.Stamp) { s.VersionID = "01OTHERVERSION000000000AAA" })
		fx.run(model.FoundryFindingsFull)
		got := fx.db.written()[w.Fingerprint]
		_, ok := got.Event.(findings.Seen)
		require.True(t, ok, "%T", got.Event)
	})
	t.Run("a table that fills the type was added since it was recorded: held back", func(t *testing.T) {
		fx := reloaded(countAnswer(600))
		f := fx.open(w, model.OriginDetector, yesterday, 0)
		f.Proof = restamp(func(s *findings.Stamp) { s.State.LoadID = "01OLDLOAD00000000000000AAA" })
		fx.source = ordersID
		fx.db.inputs = map[string]model.FoundryLoadInputs{
			loadID:                       {LoadID: loadID, Inputs: access.Inputs{Tables: []access.TableRef{ordersRef}}},
			"01OLDLOAD00000000000000AAA": {LoadID: "01OLDLOAD00000000000000AAA"},
		}
		fx.db.sources = []model.FoundryLoadSource{{ConnectorID: "c1", Table: "orders", SyncedAt: testNow}}
		end := fx.run(model.FoundryFindingsFull)
		assert.IsType(t, model.StaleNotRefound{}, lostOf(t, fx, w))
		assert.Contains(t, string(end.Coverage), "the source of a type it reads changed")
	})
	t.Run("a measure the run could not read is no event", func(t *testing.T) {
		fx := reloaded(countAnswer(600))
		fx.read.errs[compact(`{"query":`+countQuery("Invoice", "count")+`}`)] = `{"code":"too_broad","message":"x","limit":1,"count":9}`
		fx.open(w, model.OriginDetector, yesterday, 0)
		fx.run(model.FoundryFindingsFull)
		assert.NotContains(t, fx.db.written(), w.Fingerprint)
	})
	t.Run("a dismissed change is not read again and not reopened by the same data", func(t *testing.T) {
		fx := reloaded(countAnswer(600))
		f := asStored(w, model.FindingDismissed{}, yesterday)
		fx.db.states = append(fx.db.states, stateOfFinding(f)) // a dismissed finding is not under re-check
		fx.run(model.FoundryFindingsFull)
		assert.Empty(t, fx.db.written())
	})
	t.Run("a proof stripped for age holds nothing", func(t *testing.T) {
		fx := reloaded(countAnswer(600))
		f := fx.open(w, model.OriginDetector, yesterday, 0)
		expired := yesterday
		f.Proof.ExpiredAt = &expired
		fx.run(model.FoundryFindingsFull)
		assert.NotContains(t, fx.db.written(), w.Fingerprint)
	})
}

// A stop opens against a baseline that was still arriving, and holds while the data is still that old, however many
// loads of it follow: the baseline of a re-load of the stopped data has stopped too.
func TestFreshnessHoldsAcrossReloadsOfTheStoppedData(t *testing.T) {
	const key = "newest|Ticket|opened_on"
	newest := func(day string) string {
		return `{"kind":"query","result":{"kind":"rows","rows":[{"cells":["` + day + `"]}],"total":1}}`
	}
	newFx := func(now string) *fixture {
		fx := newFixture(t)
		fx.measure(planEntry{key: key, family: "freshness", types: []string{"Ticket"}, query: `{"start":{"type":"Ticket"},"return":{"rows":{"limit":1}},"tag":"newest"}`, answer: newest(now)})
		return fx
	}
	week := testNow.AddDate(0, 0, -7)
	yesterday := testNow.AddDate(0, 0, -1)
	first := newFx("2026-09-12")
	first.storedMeasure(key, newest("2026-10-20"), oldState, week)
	first.run(model.FoundryFindingsFull)
	w := only(t, first.db.written())
	require.Equal(t, model.FindingInsight, w.Kind)

	prevLoad := findings.LoadState{LoadID: "01PREVLOAD0000000000000AAA", Rev: 5}
	t.Run("a re-load of the stopped data: seen, not lost", func(t *testing.T) {
		fx := newFx("2026-09-12")
		fx.storedMeasure(key, newest("2026-09-12"), prevLoad, yesterday)
		fx.open(w, model.OriginDetector, yesterday, 0)
		fx.run(model.FoundryFindingsFull)
		_, ok := fx.db.written()[w.Fingerprint].Event.(findings.Seen)
		require.True(t, ok, "%T", fx.db.written()[w.Fingerprint].Event)
	})
	t.Run("the same re-load opens nothing when no finding is open", func(t *testing.T) {
		fx := newFx("2026-09-12")
		fx.storedMeasure(key, newest("2026-09-12"), prevLoad, yesterday)
		fx.run(model.FoundryFindingsFull)
		assert.Empty(t, fx.db.written())
	})
	t.Run("the data arrives again: not refound", func(t *testing.T) {
		fx := newFx("2026-10-25")
		fx.storedMeasure(key, newest("2026-09-12"), prevLoad, yesterday)
		fx.open(w, model.OriginDetector, yesterday, 0)
		fx.run(model.FoundryFindingsFull)
		assert.IsType(t, model.StaleNotRefound{}, lostOf(t, fx, w))
	})
}
