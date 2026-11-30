package foundryfindingsworker

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/ai"
	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/findings"
	foundryreadv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundryread/v1"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// The tests drive a run against a fake store and a fake foundry-read: what the worker asks of the
// store, and the answers it gets, are scripted, so each flow (a paused database, a load that moves mid-run, a
// lease taken) is a few lines. The store's own contracts (leases, caps, the publish's stale checks) are tested in
// package store.

var testNow = time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)

const (
	wsID   = "01WORKSPACE0000000000000AA"
	ontID  = "01ONTOLOGY00000000000000AA"
	loadID = "01LOAD0000000000000000000A"
	verID  = "01VERSION00000000000000AAA"
)

// fakeStore is findingsStore in memory.
type fakeStore struct {
	mu sync.Mutex

	state    model.FoundryFindingsLoadState
	stateErr error
	// stateAfter, if set, is the state after the nth LoadState call (1-based), for a load that moves mid-run.
	stateAt  map[int]model.FoundryFindingsLoadState
	stateN   int
	boosted  bool
	settings model.FoundryFindingsSettings

	goals      []*model.FoundryGoal
	measures   map[string]model.FoundryFindingsMeasurePair
	series     []model.FoundryFindingsSeries
	toCheck    []*model.FoundryFinding
	states     []model.FoundryFindingsState
	hypotheses []model.FoundryFindingsHypothesis
	hunts      []model.FoundryHuntDue
	exclusions []model.FoundryLeadExclusion
	sources    []model.FoundryLoadSource
	unchecked  []string
	toml       string

	saveErr, publishErr, renewErr, finishErr, claimErr error
	reserveStop                                        model.FoundryFindingsSpendStop
	finishErrOnce                                      bool

	// What the worker did.
	saved       []store.FoundryFindingMeasuresSave
	published   []store.FoundryFindingPublish
	finished    []model.FoundryFindingsRunEnd
	huntsDone   []model.FoundryHuntFinish
	hypSaved    [][]model.FoundryFindingsHypothesis
	candidates  []model.FoundryFindingsCandidate
	failures    []string
	reserved    []model.FoundryFindingsSpendRequest
	settled     []int64
	seriesAdded []store.FoundryFindingSeriesSample
	calls       map[string]int
	requestsDay uint64
	requestsErr error
	// recheckDay is the requests the day's recheck runs made; agentRan says the swarm ran today; inputs are the loads' inputs.
	recheckDay uint64
	agentRan   bool
	inputs     map[string]model.FoundryLoadInputs
	renewed    []uint32
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		state:    model.FoundryFindingsLoadState{LoadID: loadID, VersionID: verID, Rev: 7},
		settings: model.FoundryFindingsSettings{WorkspaceID: wsID, Enabled: true, AgentEnabled: true},
		measures: map[string]model.FoundryFindingsMeasurePair{},
		calls:    map[string]int{},
	}
}

func (f *fakeStore) called(name string) { f.calls[name]++ }

func (f *fakeStore) ClaimFoundryFindingRun(context.Context, string, string, time.Duration) (*model.FoundryFindingsClaim, error) {
	return nil, f.claimErr
}

func (f *fakeStore) RenewFoundryFindingRun(_ context.Context, _, _ string, _ time.Duration, requests uint32) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.called("renew")
	f.renewed = append(f.renewed, requests)
	return f.renewErr
}

func (f *fakeStore) FinishFoundryFindingRun(_ context.Context, _, _ string, end model.FoundryFindingsRunEnd) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.finished = append(f.finished, end)
	if end.Agent != nil && *end.Agent == model.FoundryFindingsAgentRan {
		f.agentRan = true // the store finds it in the run's record
	}
	if f.finishErr != nil {
		err := f.finishErr
		if f.finishErrOnce {
			f.finishErr = nil
		}
		return false, err
	}
	return true, nil
}

func (f *fakeStore) FoundryLoadState(context.Context, string) (model.FoundryFindingsLoadState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stateN++
	if s, ok := f.stateAt[f.stateN]; ok {
		f.state = s
	}
	return f.state, f.stateErr
}

func (f *fakeStore) FoundryDatabaseBoosted(context.Context, string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.boosted, nil
}

func (f *fakeStore) FoundryLoadUnchecked(context.Context, string) ([]string, error) {
	return f.unchecked, nil
}

func (f *fakeStore) GetFoundryFindingsSettings(context.Context, string) (*model.FoundryFindingsSettings, error) {
	s := f.settings
	return &s, nil
}

func (f *fakeStore) PruneFoundryFindings(context.Context, int) (int, int, error) { return 0, 0, nil }

func (f *fakeStore) GetFoundryLoad(context.Context, string, string) (*model.FoundryLoad, error) {
	return &model.FoundryLoad{ID: loadID, OntologyID: ontID, VersionID: verID, Version: 1, Status: model.FoundryLoadReady}, nil
}

func (f *fakeStore) GetOntologyVersion(context.Context, string, string) (*model.OntologyVersion, error) {
	toml := testTOML
	if f.toml != "" {
		toml = f.toml
	}
	def, _ := json.Marshal(map[string]any{"format": "agent_bundle", "ontology_toml": toml})
	return &model.OntologyVersion{ID: verID, OntologyID: ontID, Format: model.OntologyFormatAgentBundle, Definition: def}, nil
}

func (f *fakeStore) ListFoundryLoadSources(_ context.Context, ids []string) (map[string][]model.FoundryLoadSource, error) {
	return map[string][]model.FoundryLoadSource{loadID: f.sources}, nil
}

func (f *fakeStore) ListOntologyGenerations(context.Context, string, int) ([]*model.OntologyGeneration, error) {
	return nil, nil
}

func (f *fakeStore) ListFoundryGoals(context.Context, string, bool) ([]*model.FoundryGoal, error) {
	return f.goals, nil
}

func (f *fakeStore) DueFoundryHunts(_ context.Context, _ string, limit int) ([]model.FoundryHuntDue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hunts, nil
}

func (f *fakeStore) FinishFoundryHunt(_ context.Context, _, _ string, h model.FoundryHuntFinish) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.huntsDone = append(f.huntsDone, h)
	return true, nil
}

func (f *fakeStore) ListFoundryLeadExclusions(context.Context, string, string) ([]model.FoundryLeadExclusion, error) {
	return f.exclusions, nil
}

func (f *fakeStore) SaveFoundryFindingMeasures(_ context.Context, in store.FoundryFindingMeasuresSave) ([]store.FoundryFindingSeriesResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.saveErr != nil {
		return nil, f.saveErr
	}
	f.saved = append(f.saved, in)
	return nil, nil
}

func (f *fakeStore) ListFoundryFindingMeasures(_ context.Context, _ string, keys ...string) (map[string]model.FoundryFindingsMeasurePair, error) {
	if len(keys) == 0 {
		return f.measures, nil
	}
	out := map[string]model.FoundryFindingsMeasurePair{}
	for _, k := range keys {
		if p, ok := f.measures[k]; ok {
			out[k] = p
		}
	}
	return out, nil
}

func (f *fakeStore) AppendFoundryFindingSeries(_ context.Context, _, _ string, s []store.FoundryFindingSeriesSample, asOf findings.Day) ([]store.FoundryFindingSeriesResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seriesAdded = append(f.seriesAdded, s...)
	// as the store records them: each sample through its series' track, so a later read sees the points
	var results []store.FoundryFindingSeriesResult
	for _, sm := range s {
		id := findings.SeriesID(sm.Identity, sm.Point)
		i := slices.IndexFunc(f.series, func(r model.FoundryFindingsSeries) bool { return r.ID == id })
		track := findings.Track{Identity: sm.Identity, Point: sm.Point, Family: sm.Family}
		if i >= 0 {
			h, _ := findings.Decode(f.series[i].Points)
			track.History, track.Basis = h, f.series[i].Basis
			track.LastLoad = findings.LoadState{LoadID: f.series[i].LastLoadID, Rev: f.series[i].LastLoadRev}
		}
		out, rec, err := track.Record(sm.Sample, asOf, sm.Splits)
		for _, more := range sm.More {
			if err == nil {
				out, _, err = out.Record(more, asOf, sm.Splits)
			}
		}
		if err != nil {
			continue
		}
		results = append(results, store.FoundryFindingSeriesResult{SeriesID: id, Recorded: rec})
		row := model.FoundryFindingsSeries{ID: id, Identity: sm.Identity, Point: sm.Point, Family: sm.Family, Unit: sm.Unit, Basis: out.Basis, Points: out.History.Encode(),
			LastLoadID: out.LastLoad.LoadID, LastLoadRev: out.LastLoad.Rev, KeepRank: sm.KeepRank}
		if i >= 0 {
			f.series[i] = row
		} else {
			f.series = append(f.series, row)
		}
	}
	return results, nil
}

func (f *fakeStore) ListFoundryFindingSeries(_ context.Context, _ string, ids ...string) ([]model.FoundryFindingsSeries, error) {
	if len(ids) == 0 {
		return f.series, nil
	}
	var out []model.FoundryFindingsSeries
	for _, r := range f.series {
		if slices.Contains(ids, r.ID) {
			out = append(out, r)
		}
	}
	return out, nil
}

func (f *fakeStore) PublishFoundryFindingRun(_ context.Context, p store.FoundryFindingPublish) (store.FoundryFindingPublished, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.publishErr != nil {
		return store.FoundryFindingPublished{}, f.publishErr
	}
	f.published = append(f.published, p)
	out := store.FoundryFindingPublished{Written: len(p.Findings)}
	for _, w := range p.Findings {
		if s, ok := w.Event.(findings.Seen); ok {
			if _, opens := s.Strength.(findings.Opens); opens {
				out.Opened = append(out.Opened, store.FoundryFindingOpened{Fingerprint: w.Fingerprint, Kind: w.Kind, GoalID: w.GoalID})
			}
		}
	}
	return out, nil
}

func (f *fakeStore) RecordFoundryFindingCheckFailures(_ context.Context, _, _ string, fps []string) (map[string]uint8, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failures = append(f.failures, fps...)
	return nil, nil
}

func (f *fakeStore) ListFoundryFindingsToCheck(_ context.Context, _ string, kinds []model.FindingKind, limit int) ([]*model.FoundryFinding, error) {
	var out []*model.FoundryFinding
	for _, x := range f.toCheck {
		for _, k := range kinds {
			if x.Kind == k {
				out = append(out, x)
				break
			}
		}
	}
	return out, nil
}

func (f *fakeStore) ListFoundryFindingStates(context.Context, string) ([]model.FoundryFindingsState, error) {
	return f.states, nil
}

func (f *fakeStore) ListFoundryFindingHypotheses(_ context.Context, _ string, states ...string) ([]model.FoundryFindingsHypothesis, error) {
	if len(states) == 0 {
		return f.hypotheses, nil
	}
	var out []model.FoundryFindingsHypothesis
	for _, h := range f.hypotheses {
		name := map[bool]string{true: "watching"}[true]
		switch h.State.(type) {
		case model.HypEmerging:
			name = "emerging"
		case model.HypDropped:
			name = "dropped"
		case model.HypDismissed:
			name = "dismissed"
		}
		for _, s := range states {
			if s == name {
				out = append(out, h)
			}
		}
	}
	return out, nil
}

func (f *fakeStore) SaveFoundryFindingHypotheses(_ context.Context, _, _ string, h []model.FoundryFindingsHypothesis) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hypSaved = append(f.hypSaved, h)
	return nil
}

func (f *fakeStore) SaveFoundryFindingCandidates(_ context.Context, _, _ string, c []model.FoundryFindingsCandidate) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.candidates = append(f.candidates, c...)
	return nil
}

func (f *fakeStore) ReserveFoundryFindingSpend(_ context.Context, r model.FoundryFindingsSpendRequest) (model.FoundryFindingsSpendStop, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reserved = append(f.reserved, r)
	return f.reserveStop, nil
}

func (f *fakeStore) SettleFoundryFindingSpend(_ context.Context, _, _ string, _ time.Time, _ model.FoundryFindingsComponent, _, used int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.settled = append(f.settled, used)
	return nil
}

func (f *fakeStore) FoundryFindingHelixRequestsSince(context.Context, string, time.Time) (uint64, error) {
	return f.requestsDay, f.requestsErr
}

func (f *fakeStore) FoundryFindingRecheckRequestsSince(context.Context, string, time.Time) (uint64, error) {
	return f.recheckDay, nil
}

func (f *fakeStore) FoundryFindingAgentRanSince(context.Context, string, time.Time) (bool, error) {
	return f.agentRan, nil
}

func (f *fakeStore) ListFoundryLoadInputs(_ context.Context, _ string, ids []string) (map[string]model.FoundryLoadInputs, error) {
	out := map[string]model.FoundryLoadInputs{}
	for _, id := range ids {
		if in, ok := f.inputs[id]; ok {
			out[id] = in
		}
	}
	return out, nil
}

// lastFinish is how the run ended.
func (f *fakeStore) lastFinish(t *testing.T) model.FoundryFindingsRunEnd {
	t.Helper()
	require.NotEmpty(t, f.finished, "the run was ended")
	return f.finished[len(f.finished)-1]
}

// written are the findings the run published, by fingerprint.
func (f *fakeStore) written() map[string]store.FoundryFindingWrite {
	out := map[string]store.FoundryFindingWrite{}
	for _, p := range f.published {
		for _, w := range p.Findings {
			out[w.Fingerprint] = w
		}
	}
	return out
}

const testTOML = `version = "draft"

[types.Invoice]
props = { invoice_id = "string", issued_on = "date", status = "string", amount_usd = "float" }
key = ["invoice_id"]
identifiers = { invoice_id = "code" }

[types.Ticket]
props = { ticket_id = "string", opened_on = "date" }
key = ["ticket_id"]
`

// fakeRead is foundry-read: it answers each item of a call from a table of reads, and records the calls.
type fakeRead struct {
	mu sync.Mutex
	// answers maps a read, compact, to its answer JSON; errs to an engine failure code.
	answers map[string]string
	errs    map[string]string
	// answerFn, if set, answers an item before the table.
	answerFn func(item string) (answer string, ok bool)
	// errFn, if set, fails an item with an engine error (its JSON) before any answer.
	errFn func(item string) (string, bool)
	// failCall, if set, fails the nth call (1-based) with a status.
	failCall map[int]error
	// failWhen fails a call whose items satisfy it.
	failWhen func(items []string) error
	// byDay overrides the answers of a read asked on a day (YYYY-MM-DD).
	byDay map[string]map[string]string
	helix uint64
	calls []readCall
}

type readCall struct {
	Items []string
	Lane  foundryreadv1.ReadLane
	Asked string
}

func newFakeRead() *fakeRead {
	return &fakeRead{answers: map[string]string{}, errs: map[string]string{}, failCall: map[int]error{}, byDay: map[string]map[string]string{}}
}

func compact(raw string) string {
	var b strings.Builder
	var out any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return raw
	}
	enc, _ := json.Marshal(out)
	b.Write(enc)
	return b.String()
}

func (r *fakeRead) Read(_ context.Context, req *foundryreadv1.ReadRequest, _ ...grpc.CallOption) (*foundryreadv1.ReadResponse, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var raws []json.RawMessage
	if err := json.Unmarshal([]byte(req.GetReadsJson()), &raws); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	items := make([]string, len(raws))
	for i, x := range raws {
		items[i] = compact(string(x))
	}
	r.calls = append(r.calls, readCall{Items: items, Lane: req.GetLane(), Asked: req.GetAskedAt()})
	if err, ok := r.failCall[len(r.calls)]; ok {
		return nil, err
	}
	if r.failWhen != nil {
		if err := r.failWhen(items); err != nil {
			return nil, err
		}
	}
	results := make([]string, len(items))
	for i, it := range items {
		engineErr, hasErr := "", false
		if r.errFn != nil {
			engineErr, hasErr = r.errFn(it)
		}
		switch {
		case hasErr:
			results[i] = fmt.Sprintf(`{"error":%s}`, engineErr)
		case r.errs[it] != "":
			results[i] = fmt.Sprintf(`{"error":%s}`, r.errs[it])
		default:
			a, ok := "", false
			if day, has := r.byDay[req.GetAskedAt()]; has {
				a, ok = day[it]
			}
			if !ok && r.answerFn != nil {
				a, ok = r.answerFn(it)
			}
			if !ok {
				a, ok = r.answers[it]
			}
			if !ok && strings.HasPrefix(it, `{"evidence":`) { // a cite of a table's value: a row, no document's words
				a, ok = `{"kind":"evidence","items":[{"kind":"row","source":"s1","mapping":"m","row_key":"r1","confidence":1}]}`, true
			}
			if !ok {
				results[i] = `{"error":{"code":"invalid","message":"not scripted: ` + strings.ReplaceAll(it, `"`, `'`) + `"}}`
				continue
			}
			results[i] = fmt.Sprintf(`{"ok":%s}`, a)
		}
	}
	helix := 0
	for _, it := range items {
		if !strings.HasPrefix(it, `{"measures":`) {
			helix++
		}
	}
	if r.helix > 0 {
		helix = int(r.helix)
	}
	// a read is a request of Helix's, but the catalogue's, which reads nothing
	requests := make([]string, len(items))
	for i, it := range items {
		requests[i] = "1"
		if strings.HasPrefix(it, `{"measures":`) {
			requests[i] = "0"
		}
	}
	res := fmt.Sprintf(`{"asked_at":%q,"results":[%s],"stats":{"instances":0,"wall_ms":1,"helix_requests":%d,"requests":[%s]}}`, req.GetAskedAt(), strings.Join(results, ","), helix, strings.Join(requests, ","))
	return &foundryreadv1.ReadResponse{ResultJson: res}, nil
}

func (r *fakeRead) Title(context.Context, *foundryreadv1.TitleRequest, ...grpc.CallOption) (*foundryreadv1.TitleResponse, error) {
	return nil, status.Error(codes.Unimplemented, "no titles")
}

func (r *fakeRead) callCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

// itemsRead are every item sent, in order.
func (r *fakeRead) itemsRead() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, c := range r.calls {
		out = append(out, c.Items...)
	}
	return out
}

// fakeAI resolves a workspace's provider as the test says.
type fakeAI struct {
	resolved ai.Resolved
	err      error
}

func (f fakeAI) Resolve(context.Context, string) (ai.Resolved, error) { return f.resolved, f.err }

// fixture is one run's world.
type fixture struct {
	t     *testing.T
	db    *fakeStore
	read  *fakeRead
	r     *runner
	plan  []planEntry
	reads map[string]string
	// planOverride is the catalogue's answer when a test writes its own.
	planOverride string
	// source is the id of the source the plan says fills each type ("src" unless a test names a table's).
	source string
}

type planEntry struct {
	key, family string
	types       []string
	query       string
	timeDep     bool
	answer      string
	// segment is a measure the catalogue does not plan: only a read of its key plans it.
	segment bool
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	db, read := newFakeStore(), newFakeRead()
	fx := &fixture{t: t, db: db, read: read, reads: map[string]string{}}
	fx.r = &runner{
		db: db, read: read, cfg: config.FindingsConfig{Enabled: true, Agent: config.FindingsAgentConfig{Enabled: true, MonthlyUSD: 10}},
		ai: fakeAI{err: ai.ErrNotConfigured}, workerID: "w1", lease: time.Hour, now: func() time.Time { return testNow }, newID: func() string { return "01RUN" },
		slots: make(chan struct{}, runSlots), hunts: make(chan struct{}, huntPermits), hostMonthlyMicros: 10_000_000,
	}
	read.answerFn = fx.answer
	return fx
}

// countQuery is a typed count of a type, with a tag to tell it apart.
func countQuery(ty, tag string) string {
	return fmt.Sprintf(`{"start":{"type":%q},"return":{"count":{"distinct_at":0}},"tag":%q}`, ty, tag)
}

func countAnswer(n int) string {
	return fmt.Sprintf(`{"kind":"query","query_echo":{},"result":{"kind":"count","count":%d},"stats":{"matched":%d,"patterns":0,"terminal":"store"}}`, n, n)
}

// measure adds a planned measure and the answer its read gets.
func (fx *fixture) measure(e planEntry) {
	fx.plan = append(fx.plan, e)
	read := compact(`{"query":` + e.query + `}`)
	fx.reads[read] = e.answer
}

// setRead (re)scripts the answer a measure's read gets.
func (fx *fixture) setAnswer(key, answer string) {
	for i, e := range fx.plan {
		if e.key == key {
			fx.reads[compact(`{"query":`+e.query+`}`)] = answer
			fx.plan[i].answer = answer
			return
		}
	}
	fx.t.Fatalf("no measure %s", key)
}

func (fx *fixture) sourceID() string {
	if fx.source == "" {
		return "src"
	}
	return fx.source
}

func (fx *fixture) planAnswer(item string) string {
	if fx.planOverride != "" {
		return fx.planOverride
	}
	var ms []string
	fills := map[string][]string{}
	for _, e := range fx.plan {
		if asked := strings.Contains(item, `"keys"`) && strings.Contains(item, `"`+e.key+`"`); e.segment != asked {
			continue
		}
		types, _ := json.Marshal(e.types)
		ms = append(ms, fmt.Sprintf(`{"measure_key":%q,"identity":%q,"family":%q,"types":%s,"query":%s,"more":[],"terminal":"store","time_dependent":%t,"sources":[%q],"requests":1,"basis":%q}`,
			e.key, findings.IdentityOf(e.key), e.family, types, e.query, e.timeDep, fx.sourceID(), "basis-"+e.key))
		for _, ty := range e.types {
			fills[ty] = []string{fx.sourceID()}
		}
	}
	f, _ := json.Marshal(fills)
	return fmt.Sprintf(`{"kind":"measures","measures":[%s],"preds":[],"fills":%s,"ends":{"Invoice":"2026-10-27","Ticket":"2026-10-27"},"left_out":0,"refused":[]}`, strings.Join(ms, ","), f)
}

func (fx *fixture) answer(item string) (string, bool) {
	if strings.HasPrefix(item, `{"measures":`) {
		return fx.planAnswer(item), true
	}
	a, ok := fx.reads[item]
	return a, ok
}

// breaksFixture is an Invoice type with 400 rows, 40 of which break a constraint: a breaks insight a run finds.
func breaksFixture(t *testing.T) *fixture {
	fx := newFixture(t)
	fx.measure(planEntry{key: "count|Invoice", family: "volume", types: []string{"Invoice"}, query: countQuery("Invoice", "count"), answer: countAnswer(400)})
	fx.measure(planEntry{key: "breaks|Invoice|paid_after_issued", family: "breaks", types: []string{"Invoice"}, query: countQuery("Invoice", "breaks"), answer: countAnswer(40)})
	return fx
}

// claim is a claimed run of reason on the fixture's load.
func (fx *fixture) claim(reason model.FoundryFindingsReason) *model.FoundryFindingsClaim {
	v := testNow.Add(-time.Hour)
	return &model.FoundryFindingsClaim{
		Run: model.FoundryFindingsRun{ID: "01RUN", WorkspaceID: wsID, OntologyID: ontID, LoadID: loadID, LoadRev: fx.db.state.Rev, VersionID: verID,
			AskedOn: testNow, Reason: reason, Status: model.FoundryFindingsRunning},
		Reason: reason, ViewedAt: &v,
	}
}

// run works a full run and returns how it ended.
func (fx *fixture) run(reason model.FoundryFindingsReason) model.FoundryFindingsRunEnd {
	fx.t.Helper()
	fx.r.run(context.Background(), fx.claim(reason))
	return fx.db.lastFinish(fx.t)
}

var _ = fmt.Sprint

// rcFor is a run's context on the fixture, as a run leaves it.
func (fx *fixture) rcFor() *runCtx {
	rc := fx.r.newRunCtx(fx.claim(model.FoundryFindingsFull))
	rc.asked, rc.names = findings.DayOf(testNow), newAnswerNames()
	return rc
}

// verifiedOfFirst is the verified candidate the fixture's run published.
func (rc *runCtx) verifiedOfFirst(t *testing.T, fx *fixture) findings.Verified {
	t.Helper()
	w := only(t, fx.db.written())
	proof, err := findings.ParseProof(w.Proof)
	require.NoError(t, err)
	body, err := findings.ParseBody(w.Body)
	require.NoError(t, err)
	c := findings.Candidate{Origin: findings.FromDetector{ID: "breaks"}, Family: w.Family, Tab: w.Tab, Body: body, Proof: proof}
	var context []json.RawMessage
	require.NoError(t, json.Unmarshal(w.Context, &context))
	var keys []string
	require.NoError(t, json.Unmarshal(w.ReadKeys, &keys))
	return findings.Verified{Fingerprint: w.Fingerprint, Candidate: c, Scores: findings.Scores{Relevance: 1, Magnitude: 1, Confidence: 1, Novelty: 1}, Context: context, ReadKeys: keys}
}

// configWith is the host's configuration for New.
func configWith(enabled bool) *config.Config {
	cfg := config.Defaults()
	cfg.Foundry.Findings.Enabled = enabled
	cfg.Read.Address = "localhost:50068"
	return &cfg
}
