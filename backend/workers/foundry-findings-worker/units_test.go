package foundryfindingsworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// A foundry-read status is the failure of a call the run reacts to.
func TestClassifyStatuses(t *testing.T) {
	for name, tc := range map[string]struct {
		err   error
		want  ReadFailure
		moved bool
	}{
		"a pod with no permit":                      {status.Error(codes.ResourceExhausted, "the pod already runs 2 background reads; try again when one ends"), ReadContended, false},
		"a workspace slot":                          {status.Error(codes.ResourceExhausted, "the workspace already runs 1 background graph reads"), ReadContended, false},
		"a result too large":                        {status.Error(codes.ResourceExhausted, "the reads' result is 5 MiB, past the 3 MiB"), ReadBudget, false},
		"the gateway refused":                       {status.Error(codes.ResourceExhausted, "rate_limited"), ReadThrottled, false},
		"too slow":                                  {status.Error(codes.DeadlineExceeded, "the reads took too long"), ReadBudget, false},
		"a paused database":                         {status.Error(codes.FailedPrecondition, "the database is paused"), ReadPaused, false},
		"a starting database":                       {status.Error(codes.Unavailable, "rate_limit_unavailable"), ReadPaused, false},
		"a query past the gateway's attempt budget": {status.Error(codes.Unavailable, "the graph failed: helix: Got Error from server: managed writer did not stabilize within the failover wait budget"), ReadSlow, false},
		"a load of another version":                 {status.Error(codes.FailedPrecondition, "load_mismatch: the load was created with ontology version foundry-v2"), "", true},
		"a load being deleted":                      {status.Error(codes.FailedPrecondition, "the load is being deleted"), "", true},
		"a database gone":                           {status.Error(codes.NotFound, "no database"), "", true},
		"a malformed read":                          {status.Error(codes.InvalidArgument, "request_json is not a ReadRequest: unknown field `x`"), ReadInvalid, false},
		"anything else":                             {status.Error(codes.Internal, "boom"), ReadUnavailable, false},
		"no status":                                 {errors.New("connection reset"), ReadUnavailable, false},
	} {
		t.Run(name, func(t *testing.T) {
			err := classify(tc.err)
			if tc.moved {
				assert.ErrorIs(t, err, ErrStale)
				return
			}
			var re *ReadError
			require.ErrorAs(t, err, &re)
			assert.Equal(t, tc.want, re.Why)
			assert.ErrorIs(t, err, tc.err, "the cause is kept")
		})
	}
	assert.ErrorIs(t, classify(status.Error(codes.Canceled, "gone")), status.Error(codes.Canceled, "gone"), "a cancel is not a failure of the read")
}

func TestReadCallLimits(t *testing.T) {
	fx := breaksFixture(t)
	rd := &background{client: fx.read, db: fx.db, load: loadRef{WorkspaceID: wsID, OntologyID: ontID, LoadID: loadID}, state: findings.LoadState{LoadID: loadID, Rev: 7}}
	_, err := rd.Read(context.Background(), nil)
	assert.Error(t, err, "a call carries at least one item")
	_, err = rd.Read(context.Background(), make([]json.RawMessage, MaxItemsPerCall+1))
	assert.Error(t, err, "and at most twenty")
	assert.Zero(t, fx.read.callCount())
}

// The day's bound is the store's count of the workspace's earlier runs plus this run's own requests.
func TestDayBoundIsTheStoresCountPlusTheRuns(t *testing.T) {
	var progress atomic.Uint32
	mk := func(base uint64) *background {
		return &background{load: loadRef{WorkspaceID: wsID}, base: base, progress: &progress}
	}
	assert.False(t, mk(0).Spent())
	assert.True(t, mk(DailyHelixRequests).Spent(), "the store says the day is spent")
	b := mk(DailyHelixRequests - 1)
	assert.False(t, b.Spent())
	b.count(context.Background(), 1)
	assert.True(t, b.Spent(), "the run's own requests count on the store's total")
	assert.Equal(t, uint32(1), b.Requests())
	assert.Equal(t, uint32(1), progress.Load(), "and its lease renewal records them")
	b.count(context.Background(), 1<<33)
	assert.Equal(t, uint32(1<<32-1), progress.Load(), "never past what the store holds")
}

func TestSpendLedgerReservesAndSettles(t *testing.T) {
	db := newFakeStore()
	l := &spendLedger{db: db, ws: wsID, ont: ontID, month: monthOf(testNow.AddDate(0, 0, 3)), cap: 7_000_000}
	assert.Equal(t, time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), l.month)
	res, err := l.Reserve(context.Background(), model.FoundryFindingsHunts, 1_250_000)
	require.NoError(t, err)
	assert.Equal(t, model.FoundryFindingsSpendRequest{WorkspaceID: wsID, OntologyID: ontID, Component: model.FoundryFindingsHunts, Month: l.month, Micros: 1_250_000, Cap: 7_000_000}, db.reserved[0])
	require.NoError(t, res.Settle(context.Background(), 9_000_000), "a call that cost more than reserved settles at the reservation")
	assert.Equal(t, []int64{1_250_000}, db.settled)
	assert.Equal(t, int64(1_250_000), l.Spent())
	require.NoError(t, res.Settle(context.Background(), 1))
	assert.Len(t, db.settled, 1, "once")

	r2, err := l.Reserve(context.Background(), model.FoundryFindingsSwarm, 10)
	require.NoError(t, err)
	require.NoError(t, r2.Settle(context.Background(), -5))
	assert.Equal(t, int64(0), db.settled[1], "never a negative cost")

	for _, stop := range []model.FoundryFindingsSpendStop{model.FoundryFindingsSpendMonth, model.FoundryFindingsSpendHuntShare, model.FoundryFindingsSpendHuntsDue} {
		db.reserveStop = stop
		_, err := l.Reserve(context.Background(), model.FoundryFindingsSwarm, 1)
		var ce *CapError
		require.ErrorAs(t, err, &ce)
		assert.Equal(t, stop, ce.Stop)
		assert.Contains(t, err.Error(), string(stop))
	}
}

func TestShapeOfIgnoresDates(t *testing.T) {
	a := shapeOf(json.RawMessage(`{"query":{"start":{"type":"Invoice","where":[{"prop":"issued_on","op":">=","value":"2026-09-27"},{"prop":"issued_on","op":"<","value":"2026-10-27"}]}}}`))
	b := shapeOf(json.RawMessage(`{"query":{"start":{"type":"Invoice","where":[{"prop":"issued_on","op":">=","value":"2026-08-28"},{"prop":"issued_on","op":"<","value":"2026-09-27"}]}}}`))
	c := shapeOf(json.RawMessage(`{"query":{"start":{"type":"Ticket","where":[{"prop":"issued_on","op":">=","value":"2026-08-28"},{"prop":"issued_on","op":"<","value":"2026-09-27"}]}}}`))
	assert.Equal(t, a, b, "the window moved: the same measure")
	assert.NotEqual(t, a, c)
	assert.Equal(t, "not json", shapeOf(json.RawMessage(`not json`)))
}

func TestRecheckRoomIsTheStoresCountForTheOntologyAndDay(t *testing.T) {
	db := newFakeStore()
	r := &runner{db: db}
	room := func() int {
		n, err := r.recheckRoom(context.Background(), ontID, testNow)
		require.NoError(t, err)
		return n
	}
	assert.Equal(t, recheckItemsPerDay, room(), "at most 1,000 items an ontology a day")
	db.recheckDay = 400
	assert.Equal(t, recheckItemsPerDay-400, room(), "what the day's recheck runs spent, on any replica, is gone")
	db.recheckDay = 5000
	assert.Zero(t, room(), "never negative")
}

func TestPickGrainsKeepsOneGrainPerSeries(t *testing.T) {
	plan := func(grain string) findings.Planned {
		key := "series|Invoice|issued_on|" + grain + "|count"
		return findings.Planned{Key: key, Identity: findings.IdentityOf(key), Family: model.FamilyLongTrend}
	}
	all := []findings.Planned{plan("month"), plan("quarter"), plan("year"), {Key: "count|Invoice", Identity: "count|Invoice", Family: model.FamilyVolume}}
	keys := func(ps []findings.Planned) []string {
		var out []string
		for _, p := range ps {
			out = append(out, p.Key)
		}
		return out
	}
	month := func(before uint64, buckets ...int) map[string]findings.Measure {
		var groups []string
		if before > 0 {
			groups = append(groups, fmt.Sprintf(`{"value":"before","count":%d}`, before))
		}
		for i, n := range buckets {
			groups = append(groups, fmt.Sprintf(`{"value":"2026-%02d","count":%d}`, i+1, n))
		}
		ans := fmt.Sprintf(`{"kind":"query","result":{"kind":"group_count","groups":[%s],"total_groups":%d}}`, strings.Join(groups, ","), len(groups))
		return map[string]findings.Measure{plan("month").Key: {Key: plan("month").Key, Outcome: findings.Answered{Answer: json.RawMessage(ans)}}}
	}
	assert.Equal(t, []string{"series|Invoice|issued_on|month|count", "count|Invoice"}, keys(pickGrains(all, nil)), "month first")
	assert.Equal(t, []string{"series|Invoice|issued_on|year|count", "count|Invoice"}, keys(pickGrains(all, month(findings.NMin, 20, 20))), "years once the before bucket is big")
	assert.Equal(t, []string{"series|Invoice|issued_on|quarter|count", "count|Invoice"}, keys(pickGrains(all, month(0, 1, 2, 3, 4))), "quarters when months are sparse")
	assert.Equal(t, []string{"series|Invoice|issued_on|month|count", "count|Invoice"}, keys(pickGrains(all, month(0, 30, 40, 50))))
	one := []findings.Planned{plan("quarter")}
	assert.Equal(t, keys(one), keys(pickGrains(one, nil)), "a series planned at one grain stays")
}

func TestWritesMerge(t *testing.T) {
	rc := &runCtx{writes: map[string]store.FoundryFindingWrite{}}
	seen := func(score float64) store.FoundryFindingWrite {
		return store.FoundryFindingWrite{Fingerprint: "f", Event: findings.Seen{Strength: findings.Opens{}}, Score: score}
	}
	rc.lose("f", model.StaleNotRefound{})
	assert.IsType(t, findings.Lost{}, rc.writes["f"].Event)
	rc.put(seen(0.2))
	assert.IsType(t, findings.Seen{}, rc.writes["f"].Event, "a Seen beats a Lost")
	rc.lose("f", model.StaleNotRefound{})
	assert.IsType(t, findings.Seen{}, rc.writes["f"].Event, "and a Lost never beats a Seen")
	rc.put(seen(0.9))
	assert.Equal(t, 0.9, rc.writes["f"].Score, "twins keep the higher scoring proof")
	rc.put(seen(0.5))
	assert.Equal(t, 0.9, rc.writes["f"].Score)
}

func TestQuotedDocsAreTheDocumentsAProofQuotes(t *testing.T) {
	ev := func(id string, answer string) findings.Evidence {
		e, err := findings.NewEvidence(findings.EvidenceID(id), json.RawMessage(`{"evidence":{}}`), findings.AtLive{}, json.RawMessage(answer))
		require.NoError(t, err)
		return e
	}
	p := findings.Proof{Evidence: []findings.Evidence{
		ev("p1", `{"kind":"evidence","items":[{"kind":"quote","doc_id":"d2","quote":"x"},{"kind":"row","source":"s"},{"kind":"quote","doc_id":"d1"}]}`),
		ev("p2", `{"kind":"evidence","items":[{"kind":"quote","doc_id":"d2"}]}`),
		ev("p3", `{"kind":"query"}`),
	}}
	assert.Equal(t, []string{"d1", "d2"}, quotedDocs(p))
	assert.Empty(t, quotedDocs(findings.Proof{}))
}

func TestWriteOfRefusesAFindingTheTableCannotHold(t *testing.T) {
	fx := breaksFixture(t)
	fx.run(model.FoundryFindingsFull)
	rc := fx.rcFor()
	v := rc.verifiedOfFirst(t, fx)
	w, err := rc.writeOf(v, findings.Seen{Strength: findings.Opens{}})
	require.NoError(t, err)
	assert.Equal(t, "breaks.insight", w.Template)
	assert.NotEmpty(t, w.ReadKeys)

	huge := v
	huge.Context = []json.RawMessage{json.RawMessage(`"` + strings.Repeat("x", maxContextBytes) + `"`)}
	_, err = rc.writeOf(huge, findings.Seen{})
	assert.ErrorContains(t, err, "context")
}

func TestTruncate(t *testing.T) {
	assert.Equal(t, "abc", truncate("abcdef", 3))
	assert.Equal(t, "ab", truncate("ab", 3))
}

func TestStoredVariantsFingerprints(t *testing.T) {
	var v storedVariants
	require.NoError(t, json.Unmarshal([]byte(`[{"fingerprint":"a"},{"nope":1},{"fingerprint":"b","state":{"k":"confirmed"}},{"fingerprint":"z","state":{"k":"dismissed"}}]`), &v))
	assert.Equal(t, map[string]bool{"a": true, "b": true, "z": true}, v.fingerprints())
	assert.Empty(t, storedVariants{}.fingerprints())
	assert.Equal(t, 1, v.pendingCount(), "a variant with no state is pending; confirmed and dismissed ones are not")
}

func TestDateColumnOf(t *testing.T) {
	q := json.RawMessage(`{"start":{"type":"Company"},"steps":[{"to":"Deal"}],"return":{"rows":{"columns":[{"at":0,"prop":null},{"at":1,"prop":"status_since"},{"at":0,"prop":"domain"}]}}}`)
	ty, prop, ok := dateColumnOf(q, 1)
	assert.True(t, ok)
	assert.Equal(t, "Deal", ty)
	assert.Equal(t, "status_since", prop)
	ty, prop, ok = dateColumnOf(q, 2)
	assert.True(t, ok)
	assert.Equal(t, "Company", ty)
	assert.Equal(t, "domain", prop)
	_, _, ok = dateColumnOf(q, 0)
	assert.False(t, ok, "the entity column is no date")
	_, _, ok = dateColumnOf(q, 9)
	assert.False(t, ok)
}

func TestSchemaOfTheVersion(t *testing.T) {
	s, err := schemaOf(testTOML, map[string][]string{"Invoice": {"src"}})
	require.NoError(t, err)
	assert.Equal(t, findings.PropDate, s.Types["Invoice"].Props["issued_on"])
	assert.Equal(t, findings.PropNumber, s.Types["Invoice"].Props["amount_usd"])
	assert.Equal(t, findings.PropText, s.Types["Invoice"].Props["status"])
	assert.Equal(t, []string{"invoice_id"}, s.Types["Invoice"].Identifiers)
	assert.Equal(t, []string{"src"}, s.Fills["Invoice"])
	_, err = schemaOf("not = [toml", nil)
	assert.Error(t, err)
	for kind, want := range map[string]findings.PropType{"datetime": findings.PropDateTime, "integer": findings.PropNumber, "boolean": findings.PropBool, "string": findings.PropText, "Date": findings.PropDate} {
		assert.Equal(t, want, propType(kind), kind)
	}
}

func TestCoverageKeepsNamedSkipsBounded(t *testing.T) {
	var c coverage
	for i := 0; i < 2*maxSkipNotes; i++ {
		c.skip(findings.Planned{Key: fmt.Sprintf("k%d", i), Family: model.FamilyVolume}, model.SkipBudget{})
	}
	c.skip(findings.Planned{Key: "u"}, model.SkipUnchanged{})
	c.skip(findings.Planned{Key: "i"}, model.SkipIdle{})
	assert.Len(t, c.Skips, maxSkipNotes)
	assert.Equal(t, 2*maxSkipNotes, c.SkipCounts["budget"], "the counts are exact")
	assert.Equal(t, 1, c.SkipCounts["unchanged"])
	assert.Equal(t, 1, c.SkipCounts["idle"])
	c.reject(findings.Excluded)
	c.reject(findings.Excluded)
	assert.Equal(t, 2, c.Rejected["excluded"])
}

func TestHuntRoles(t *testing.T) {
	crit, err := findings.ParseCriteria([]byte(vcCriteria()))
	require.NoError(t, err)
	var got []string
	for _, rq := range rolesOf(crit) {
		got = append(got, fmt.Sprintf("%s:%s:%d", rq.Name, rq.role, rq.alt))
	}
	assert.Equal(t, []string{"thesis:match:-1", "passed_deal:anchor:0", "later_round:success:0", "crm_known:anchor:1", "no_deal:absent:1", "later_round_known:success:1"}, got)
	assert.Nil(t, rolesOf(findings.Criteria{})[0:0])
}

// The tick claims while it has free slots and works each claimed run on its own.
func TestTickClaimsUpToTheSlots(t *testing.T) {
	fx := breaksFixture(t)
	release := make(chan struct{})
	var mu sync.Mutex
	var started int
	inner := fx.read.answerFn
	fx.read.answerFn = func(item string) (string, bool) {
		if strings.HasPrefix(item, `{"measures":`) {
			mu.Lock()
			started++
			mu.Unlock()
			<-release
		}
		return inner(item)
	}
	claims := make(chan *model.FoundryFindingsClaim, 10)
	for i := 0; i < 6; i++ {
		c := fx.claim(model.FoundryFindingsFull)
		c.Run.ID = fmt.Sprintf("run-%d", i)
		claims <- c
	}
	db := &claimingStore{fakeStore: fx.db, claims: claims}
	fx.r.db = db
	var running sync.WaitGroup
	fx.r.tick(context.Background(), &running)
	assert.Equal(t, runSlots, db.claimed, "four runs at once, no more")
	assert.Len(t, fx.r.slots, runSlots)
	assert.Equal(t, 1, db.pruned, "the tick prunes")
	close(release)
	running.Wait()
	assert.Len(t, fx.r.slots, 0, "every slot is given back")
	fx.r.tick(context.Background(), &running)
	running.Wait()
	assert.Equal(t, 6, db.claimed, "the next tick claims the rest")
	assert.Equal(t, 1, db.pruned, "pruning is hourly")
}

type claimingStore struct {
	*fakeStore
	claims  chan *model.FoundryFindingsClaim
	claimed int
	pruned  int
}

func (c *claimingStore) ClaimFoundryFindingRun(context.Context, string, string, time.Duration) (*model.FoundryFindingsClaim, error) {
	select {
	case claim := <-c.claims:
		c.claimed++
		return claim, nil
	default:
		return nil, nil
	}
}

func (c *claimingStore) PruneFoundryFindings(context.Context, int) (int, int, error) {
	c.pruned++
	return 0, 0, nil
}

func TestNewIsInertWhenOffAndRefusesWhatItNeeds(t *testing.T) {
	cfg := configWith(false)
	task, err := New(Deps{Cfg: cfg})
	require.NoError(t, err)
	assert.Equal(t, Name, task.Name())
	assert.Nil(t, task.runner, "off, it claims nothing and needs no store")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- task.Start(ctx) }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	require.NoError(t, <-done)
	require.NoError(t, task.Stop(context.Background()))

	cfg = configWith(true)
	_, err = New(Deps{Cfg: cfg})
	assert.ErrorContains(t, err, "db not configured")
	cfg.Read.Address = ""
	_, err = New(Deps{Cfg: cfg, DB: store.Unimplemented{}})
	assert.ErrorContains(t, err, "foundry_read.address")
	cfg = configWith(true)
	cfg.Foundry.Findings.HTTP.Listen = ""
	_, err = New(Deps{Cfg: cfg, DB: store.Unimplemented{}})
	assert.ErrorContains(t, err, "http.listen")
}

// The identities of the open detector findings are the ones they store, and a planned identity too when a stored
// one is a variant of it.
func TestOpenIdentitiesAreTheStoredOnes(t *testing.T) {
	open := func(kind model.FindingKind, ids ...string) model.FoundryFindingsState {
		return model.FoundryFindingsState{Kind: kind, Status: model.FindingNew{}, Identities: ids}
	}
	got := openIdentities([]model.FoundryFindingsState{
		open(model.FindingInsight, "count|Invoice"),
		open(model.FindingChange, "share|Deal|stage|top5", "values|Deal|stage"),
		open(model.FindingLead, "count|Lead"),
		open(model.FindingEmerging, "count|Emerging"),
		{Kind: model.FindingInsight, Status: model.FindingDismissed{}, Identities: []string{"count|Dismissed"}},
		{Kind: model.FindingInsight, Status: model.FindingStale{Reason: model.StaleNotRefound{}, Was: model.FindingNew{}}, Identities: []string{"count|Stale"}},
		open(model.FindingInsight),
		open(model.FindingChange, "window|Deal|created_on"),
	}, []string{"count|Invoice", "share|Deal|stage", "share|Deal", "count|Inv", "window|Deal|created_on|0", "window|Deal|created_on|364", "window|Deal|closed_on|0"})
	assert.Equal(t, map[string]bool{
		"count|Invoice": true, "share|Deal|stage|top5": true, "values|Deal|stage": true, "share|Deal|stage": true, "share|Deal": true,
		"window|Deal|created_on": true, "window|Deal|created_on|0": true, "window|Deal|created_on|364": true,
	}, got, "only open insights and changes; a prefix must end at a separator, so count|Inv is not count|Invoice")
}

func TestTouchKeepsALeadUnderItsSubjectAndCriteriaRevision(t *testing.T) {
	body, err := findings.MarshalBody(findings.Lead{Goal: "g1", Subject: findings.EntityRef{Type: "Company", ID: "c1"}, Identity: "acme.io", CriteriaRev: 3})
	require.NoError(t, err)
	rc := &runCtx{asked: findings.DayOf(testNow), names: newAnswerNames()}
	f := &model.FoundryFinding{Fingerprint: "fp", Kind: model.FindingLead, Body: body, Magnitude: 0.4}
	w, err := rc.touch(f, findings.Proof{}, findings.Seen{Strength: findings.Opens{}})
	require.NoError(t, err)
	assert.Equal(t, "g1", w.GoalID)
	assert.Equal(t, uint32(3), w.CriteriaRev)
	require.NotNil(t, w.Subject)
	assert.Equal(t, "c1", w.Subject.ID)
	assert.Equal(t, store.FoundrySubjectHash("Company", "acme.io"), w.Subject.Hash, "hashed by identity, as when it was found")
	require.NotNil(t, w.RankValue)
	assert.InDelta(t, 0.4, *w.RankValue, 1e-9)
}

// An extraction's scope says which props documents may state: a scope with no list covers its type's every prop, a
// type with no scope has none, and mappings that do not read say nothing is known.
func TestStatedOf(t *testing.T) {
	st := statedOf(`
[extractions.docs]
documents = "all"

[extractions.docs.types.Company]
props = ["press_round_on", "memo_summary"]

[extractions.docs.types.Deal]

[extractions.more.types.Company]
props = ["note"]
`)
	assert.Equal(t, findings.Stated{
		"Company": {"press_round_on": true, "memo_summary": true, "note": true},
		"Deal":    {"*": true},
	}, st)
	assert.Equal(t, findings.Stated{}, statedOf("version = \"draft\""), "mappings with no extraction: no prop is stated")
	assert.Nil(t, statedOf(""), "no mappings: nothing is known")
	assert.Nil(t, statedOf("not = [toml"))
}
