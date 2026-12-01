package findings

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// The Foundry site's mock serves findings made by this package's own detectors, gate and
// lifecycle, over the engine's plan of the mock's version (testdata/mock/measures.json, from
// `go run ./cmd/findings-fixtures measures`) and the mock graph's answers to it
// (testdata/mock/answers.json, from `pnpm tsx scripts/findings-answers.ts`, which also answers
// the hunt and decision reads of testdata/mock/reads.json). TestMockGolden writes
// testdata/mock/findings.json with -update and holds it to what is made now otherwise.
//
// Each state of the file is the set one run publishes, named <timeline>[+<facet>][+emerging]:
// timelines base, shift (the next load, which holds 25 invoices more), shift_lost (the shift's
// change and decision not found again), lead_shift (a lead's success appears) and lead_acted
// (a lead's gap stops holding); facets on (a model that concedes), agent_off, agent_excluded,
// spent, refuter_refute and refuter_bluff. The site's lifecycle (mock/findings/lifecycle.ts)
// applies a state to what people decided.

const (
	// The ids the mock replaces with the load's and the version's, and the run's.
	mockLoad     = "load-golden"
	mockLoadPrev = "load-golden-prev"
	mockVersion  = "version-golden"
	mockRunBase  = "run-golden"
	mockRunNext  = "run-golden-2"
	mockTime     = "1970-01-01T00:00:00.000Z"
)

// ---- the inputs ----

type mockRead struct {
	Read    json.RawMessage `json:"read"`
	Outcome struct {
		OK    json.RawMessage `json:"ok"`
		Error struct {
			Code  string `json:"code"`
			Count uint64 `json:"count"`
		} `json:"error"`
	} `json:"outcome"`
}

type mockAnswers struct {
	States map[string]struct {
		AskedOn string     `json:"asked_on"`
		Reads   []mockRead `json:"reads"`
	} `json:"states"`
}

type mockPlans struct {
	Days map[string]json.RawMessage `json:"days"`
}

type mockHunt struct {
	Metric struct {
		ID     string          `json:"id"`
		Text   string          `json:"text"`
		Query  json.RawMessage `json:"query"`
		Target struct {
			Value     string `json:"value"`
			Direction string `json:"direction"`
		} `json:"target"`
		Pointer string `json:"pointer"`
	} `json:"metric"`
	Hunt struct {
		ID       string          `json:"id"`
		Text     string          `json:"text"`
		Criteria json.RawMessage `json:"criteria"`
	} `json:"hunt"`
	Subjects []EntityRef `json:"subjects"`
	Decision struct {
		Removal struct {
			Link    string
			Subject EntityRef
			Object  EntityRef
		} `json:"removal"`
		Pred string `json:"pred"`
	} `json:"decision"`
}

func readMockJSON(t *testing.T, name string, into any) {
	t.Helper()
	raw, err := os.ReadFile("testdata/mock/" + name)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, into))
}

func mustKey(t *testing.T, read json.RawMessage) string {
	t.Helper()
	k, err := ReadKey(read)
	require.NoError(t, err)
	return k
}

// mockWorld is one run's inputs: its plan, measures, answers and the run the gate reads.
type mockWorld struct {
	name    string
	asked   Day
	stamp   Stamp
	plan    Plan
	planRaw json.RawMessage
	cur     map[string]Measure
	byKey   map[string]mockRead
	reads   int
	run     Run
}

func buildMockWorld(t *testing.T, name, load string, rev uint64, plans mockPlans, answers mockAnswers) mockWorld {
	t.Helper()
	st := answers.States[name]
	asked := MustDay(st.AskedOn)
	var withKind map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(plans.Days[st.AskedOn], &withKind))
	withKind["kind"] = json.RawMessage(`"measures"`)
	planRaw, err := json.Marshal(withKind)
	require.NoError(t, err)
	plan, err := ParsePlan(planRaw)
	require.NoError(t, err)
	state := LoadState{LoadID: load, Rev: rev}
	w := mockWorld{name: name, asked: asked, stamp: Stamp{LoadID: load, VersionID: mockVersion, State: state, AskedOn: asked},
		plan: plan, planRaw: planRaw, cur: map[string]Measure{}, byKey: map[string]mockRead{}}
	for _, r := range st.Reads {
		w.byKey[mustKey(t, r.Read)] = r
	}
	w.run = Run{LoadID: load, VersionID: mockVersion, State: state, AskedOn: asked, Tests: 1,
		Answers: map[string]json.RawMessage{}, Stored: map[string]Measure{}, History: map[string]json.RawMessage{},
		Goals: map[GoalID]Goal{}, Fills: plan.Fills, Syncs: map[string]Day{}, Bulk: map[string][]Day{},
		Dismissed: map[string]model.FindingDismissed{}, Priors: map[string]Prior{}, Forbidden: Forbidden{}}
	for _, srcs := range plan.Fills {
		for _, s := range srcs {
			w.run.Syncs[s] = asked
		}
	}
	for _, p := range plan.Measures {
		var outcomes []Outcome
		var requests []uint32
		for _, read := range p.Reads() {
			k := mustKey(t, read)
			r, ok := w.byKey[k]
			require.True(t, ok, "no answer for %s: %s", p.Key, read)
			if len(r.Outcome.OK) > 0 {
				outcomes = append(outcomes, Answered{Answer: r.Outcome.OK})
				w.run.Answers[k] = r.Outcome.OK
			} else {
				outcomes = append(outcomes, Failed{Code: r.Outcome.Error.Code, Count: r.Outcome.Error.Count})
			}
			requests = append(requests, 1)
			w.reads++
		}
		m, err := NewMeasureOf(p, outcomes, w.stamp, requests)
		require.NoError(t, err)
		w.cur[p.Key] = m
	}
	return w
}

// ---- what a run makes ----

// mockFinding is a verified candidate and what the run saw of it.
type mockFinding struct {
	v        Verified
	strength Strength
}

func (f mockFinding) kind() model.FindingKind { return f.v.Candidate.Body.Kind() }

type mockSet struct {
	findings []mockFinding
	rejected []string
}

func (s *mockSet) add(t *testing.T, c Candidate, strength Strength, run Run, tests int) {
	t.Helper()
	run.Tests = tests
	switch v := Gate(c, run).(type) {
	case Verified:
		s.findings = append(s.findings, mockFinding{v: v, strength: strength})
	case Rejected:
		s.rejected = append(s.rejected, fmt.Sprintf("%s: %s %s", c.Body.Kind(), v.Reason, v.Detail))
	}
}

// mockSchema reads the version's types as the worker does.
func mockSchema(t *testing.T, fills map[string][]string) Schema {
	t.Helper()
	raw, err := os.ReadFile("../../mock/fixtures/agent-bundle-contracts.json")
	require.NoError(t, err)
	var bundle struct {
		OntologyTOML string `json:"ontology_toml"`
	}
	require.NoError(t, json.Unmarshal(raw, &bundle))
	var doc struct {
		Types map[string]struct {
			Props       map[string]string `toml:"props"`
			Identifiers map[string]string `toml:"identifiers"`
		} `toml:"types"`
	}
	_, err = toml.Decode(bundle.OntologyTOML, &doc)
	require.NoError(t, err)
	out := Schema{Types: map[string]SchemaType{}, Fills: fills}
	for name, ty := range doc.Types {
		st := SchemaType{Props: map[string]PropType{}}
		for prop, kind := range ty.Props {
			switch strings.ToLower(kind) {
			case "date":
				st.Props[prop] = PropDate
			case "datetime":
				st.Props[prop] = PropDateTime
			case "integer", "float", "number":
				st.Props[prop] = PropNumber
			case "bool", "boolean":
				st.Props[prop] = PropBool
			default:
				st.Props[prop] = PropText
			}
		}
		for prop := range ty.Identifiers {
			st.Identifiers = append(st.Identifiers, prop)
		}
		sort.Strings(st.Identifiers)
		out.Types[name] = st
	}
	return out
}

// withRows is a rows answer with the rows (each a list of cells, JSON) put in its result.
func withRows(t *testing.T, answer json.RawMessage, rows ...[]string) json.RawMessage {
	t.Helper()
	var a map[string]any
	require.NoError(t, json.Unmarshal(answer, &a))
	res := a["result"].(map[string]any)
	var out []any
	for _, cells := range rows {
		var cs []any
		for _, c := range cells {
			var v any
			require.NoError(t, json.Unmarshal([]byte(c), &v))
			cs = append(cs, v)
		}
		out = append(out, map[string]any{"cells": cs, "edges": []any{}})
	}
	res["rows"], res["total"] = out, len(out)
	raw, err := json.Marshal(a)
	require.NoError(t, err)
	return raw
}

// leadOverride changes one answer of one subject's reads: the data a later run would show.
type leadOverride struct {
	subject, evidence string
	rows              [][]string
}

type mockLeads struct {
	crit    Criteria
	goal    Goal
	hunt    mockHunt
	extra   map[string]mockRead
	subject []EntityRef
}

// derive makes the leads of the world's subjects, with overrides applied to their reads' answers.
func (m mockLeads) derive(t *testing.T, w mockWorld, fills map[string][]string, overrides ...leadOverride) (*mockSet, []string) {
	t.Helper()
	set := &mockSet{}
	run := w.run
	run.Answers = map[string]json.RawMessage{}
	for k, v := range w.run.Answers {
		run.Answers[k] = v
	}
	run.Goals = map[GoalID]Goal{m.goal.ID: m.goal}
	run.Schema = mockSchema(t, fills)
	var noLead []string
	for _, s := range m.subject {
		reads, err := m.crit.SubjectReads(s.ID)
		require.NoError(t, err)
		outcomes := map[EvidenceID]Outcome{}
		for _, sr := range reads {
			k := mustKey(t, sr.Read)
			r, ok := m.extra[k]
			require.True(t, ok, "no answer for %s's %s", s.ID, sr.ID)
			require.NotEmpty(t, r.Outcome.OK, "%s: %s", s.ID, sr.ID)
			answer := r.Outcome.OK
			for _, o := range overrides {
				if o.subject == s.ID && o.evidence == string(sr.ID) {
					answer = withRows(t, answer, o.rows...)
				}
			}
			outcomes[sr.ID] = Answered{Answer: answer}
			run.Answers[k] = answer
		}
		d, err := m.crit.Derive(LeadInput{Goal: m.goal.ID, Rev: 1, Subject: s, Stamp: w.stamp, Outcomes: outcomes, Names: PlainNames{}, Fills: fills})
		require.NoError(t, err)
		if d.Candidate == nil {
			noLead = append(noLead, s.ID)
			continue
		}
		set.add(t, *d.Candidate, Opens{}, run, 1)
	}
	return set, noLead
}

// mockRuns are what the two runs make, with the pieces the states are put together from.
type mockRuns struct {
	base, shift             mockWorld
	baseSet, shiftSet       []mockFinding
	baseLeads, shiftLeads   []mockFinding
	emerging                *mockFinding
	leadShift, leadActed    []mockFinding
	shiftSubject, actedLead string
	rejected                []string
	hunt                    mockHunt
	crit                    Criteria
	goals                   []Goal
	names                   mockNames
	// decisions by how the refuter ended: it conceded, or its bluff was ignored.
	conceded, bluffed *mockFinding
}

func detectorSet(t *testing.T, w mockWorld, base *mockWorld) (*mockSet, DetectOut, Run) {
	t.Helper()
	in := DetectIn{Run: w.run, Plan: w.plan, PlanRead: json.RawMessage(`{"measures":{}}`), PlanAnswer: w.planRaw,
		Cur: w.cur, Base: map[string]Measure{}, Open: map[string]bool{}, Changed: map[string]bool{}, Unchecked: map[string]bool{}}
	if base != nil {
		in.Base = base.cur
		in.Run.Stored = map[string]Measure{}
		for _, m := range base.cur {
			in.Run.Stored[mustKey(t, m.Read)] = m
		}
	}
	out := Detect(in)
	set := &mockSet{}
	for _, s := range out.Signals {
		set.add(t, s.Candidate(), s.Strength, in.Run, out.Tests)
	}
	return set, out, in.Run
}

func TestMockGolden(t *testing.T) {
	var plans mockPlans
	var answers mockAnswers
	var hunt mockHunt
	var reads struct {
		Reads []struct {
			ID   string          `json:"id"`
			Read json.RawMessage `json:"read"`
		} `json:"reads"`
	}
	readMockJSON(t, "measures.json", &plans)
	readMockJSON(t, "answers.json", &answers)
	readMockJSON(t, "hunt.json", &hunt)
	readMockJSON(t, "reads.json", &reads)

	// The world the next run reads is the base one's load made earlier: its measures are the baseline.
	prev := buildMockWorld(t, "base", mockLoadPrev, 3, plans, answers)
	base := buildMockWorld(t, "base", mockLoad, 3, plans, answers)
	shift := buildMockWorld(t, "shift", mockLoad, 7, plans, answers)

	crit, err := ParseCriteria(hunt.Hunt.Criteria)
	require.NoError(t, err)
	schema := mockSchema(t, base.plan.Fills)
	warnings, err := crit.Check(schema)
	require.NoError(t, err, "the hunt's criteria fit the mock's version")
	require.Empty(t, warnings)

	runs := mockRuns{base: base, shift: shift, hunt: hunt, crit: crit}
	metric := Goal{ID: GoalID(hunt.Metric.ID), OntologyID: "o", Text: hunt.Metric.Text, Status: GoalActive}
	target, _ := decimal.NewFromString(hunt.Metric.Target.Value)
	metric.Kind = Metric{Query: hunt.Metric.Query, Pointer: hunt.Metric.Pointer, Target: &GoalTarget{Value: target, Direction: model.GoalDirection(hunt.Metric.Target.Direction)}}
	huntGoal := Goal{ID: GoalID(hunt.Hunt.ID), OntologyID: "o", Text: hunt.Hunt.Text, Status: GoalActive, Kind: Hunt{Criteria: crit, Rev: 1}}
	runs.goals = []Goal{metric, huntGoal}

	// Detectors.
	baseSet, _, _ := detectorSet(t, base, nil)
	shiftSet, shiftOut, shiftRun := detectorSet(t, shift, &prev)
	runs.baseSet, runs.shiftSet = baseSet.findings, shiftSet.findings
	runs.rejected = append(baseSet.rejected, shiftSet.rejected...)

	// Leads, from the criteria's reads over the mock graph.
	extra := map[string]mockRead{}
	for _, r := range reads.Reads {
		k := mustKey(t, r.Read)
		extra[k] = base.byKey[k]
	}
	shiftExtra := map[string]mockRead{}
	for _, r := range reads.Reads {
		k := mustKey(t, r.Read)
		shiftExtra[k] = shift.byKey[k]
	}
	leads := mockLeads{crit: crit, goal: huntGoal, hunt: hunt, subject: hunt.Subjects, extra: extra}
	set, _ := leads.derive(t, base, base.plan.Fills)
	runs.baseLeads, runs.rejected = set.findings, append(runs.rejected, set.rejected...)
	leads.extra = shiftExtra
	set, _ = leads.derive(t, shift, shift.plan.Fills)
	runs.shiftLeads, runs.rejected = set.findings, append(runs.rejected, set.rejected...)
	runs.names = learnNames(t, base, shift)
	runs.names.goals = map[string]string{hunt.Metric.ID: hunt.Metric.Text, hunt.Hunt.ID: hunt.Hunt.Text}
	runs.makeEmerging(t, shift, shiftRun)
	_ = shiftOut
	runs.makeDecision(t, shift, shiftSet.findings, shiftRun, metric)
	runs.variants(t, leads, base, shift)
	got := runs.golden(t)
	for _, r := range runs.rejected {
		t.Log("rejected:", r)
	}
	if updateGolden() {
		require.NoError(t, os.WriteFile("testdata/mock/findings.json", got, 0o644))
		return
	}
	want, err := os.ReadFile("testdata/mock/findings.json")
	require.NoError(t, err)
	require.True(t, bytes.Equal(want, got), "testdata/mock/findings.json is stale: run `go test ./findings -run TestMockGolden -update`")
}

// ---- names ----

// mockNames name entities as the site does, by what the answers called them.
type mockNames struct {
	PlainNames
	entities map[string]string
	goals    map[string]string
}

func (n mockNames) Entity(ty, id string) string {
	if name, ok := n.entities[ty+"\x00"+id]; ok {
		return name
	}
	return id
}

// Name words the series the mock's emerging finding is of, and a goal by its text.
func (n mockNames) Name(kind NameKind, ty, name string) string {
	switch kind {
	case NameSeries:
		return "the share of Customers that are invoiced"
	case NameGoal:
		if text, ok := n.goals[name]; ok {
			return text
		}
	}
	return name
}

func (mockNames) Source(id string) string {
	switch id {
	case "src_d15a4b332975dac0":
		return SourceName("Stripe", "customers")
	case "src_07e1ecea14a36bd9":
		return SourceName("Stripe", "invoices")
	case "set_acme_general":
		return "General documents"
	}
	return id
}

// learnNames reads the names of the entities in every answer of the worlds.
func learnNames(t *testing.T, worlds ...mockWorld) mockNames {
	t.Helper()
	n := mockNames{entities: map[string]string{}, goals: map[string]string{}}
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			ty, _ := v["type"].(string)
			id, _ := v["id"].(string)
			name, _ := v["name"].(string)
			if ty != "" && id != "" && name != "" {
				n.entities[ty+"\x00"+id] = name
			}
			for _, x := range v {
				walk(x)
			}
		case []any:
			for _, x := range v {
				walk(x)
			}
		}
	}
	for _, w := range worlds {
		for _, r := range w.byKey {
			var a any
			if len(r.Outcome.OK) > 0 && json.Unmarshal(r.Outcome.OK, &a) == nil {
				walk(a)
			}
		}
	}
	return n
}

// ---- the decision ----

// decision makes the agent's decision the next run publishes: the volume change, taken up by a model on the
// hunt-less goal "bring invoices under contract", with a threshold flip and a verified removal flip.
func (r *mockRuns) makeDecision(t *testing.T, w mockWorld, found []mockFinding, run Run, metric Goal) {
	t.Helper()
	var change *mockFinding
	for i, f := range found {
		if f.kind() == model.FindingChange && f.v.Candidate.Family == model.FamilyVolume {
			change = &found[i]
		}
	}
	require.NotNil(t, change, "the volume change")
	rm := r.hunt.Decision.Removal
	removal := RemoveFact{Link: rm.Link, Subject: rm.Subject, Object: rm.Object}
	impact, err := ImpactRead(removal, r.hunt.Decision.Pred)
	require.NoError(t, err)
	key := mustKey(t, impact)
	answer, ok := w.byKey[key]
	require.True(t, ok, "the impact read's answer")
	build := func(refute RefuteOutcome) *mockFinding {
		c := change.v.Candidate
		c.Proof.Evidence = append([]Evidence(nil), c.Proof.Evidence...)
		c.Proof.Claims = append([]Named[Claim](nil), c.Proof.Claims...)
		s := c.Proof.Text.Slots
		c.Origin = FromAgent{Lens: "risk", PromptVersion: "v1"}
		c.Proof.Text = Rendered{Template: "agent.change", Slots: map[string]Slot{"before": s["before"], "after": s["after"], "rel": s["rel"], "what": {Unit: UnitName{Kind: NameType, Name: "Invoice"}}}}
		serves := metric.ID
		rests := []ClaimID{"c3"}
		d := Decision{
			Action: Action{Kind: ActionInvestigate}, Goal: metric.ID, RestsOn: rests,
			Tradeoff: "Looking costs time but may find why more invoices bill customers with no contract",
			Options: []Option{
				{ID: "o1", Label: "Ask sales which of the new customers have signed", Serves: &serves, Cost: "A few hours of effort"},
				{ID: "o2", Label: "Hold new invoices until a contract is on file", Serves: &serves, Cost: "Slows billing for a week"},
				{ID: "o3", Label: DoNothingLabel, DoNothing: true},
			},
		}
		d.Flips = ThresholdFlips(c.Proof, rests)
		ev, err := NewEvidence("i1", impact, AtLive{w.stamp}, answer.Outcome.OK)
		require.NoError(t, err)
		c.Proof.Evidence = append(c.Proof.Evidence, ev)
		d.Flips = append(d.Flips, RemovalFlip{Change: removal, Impact: "i1", Pred: r.hunt.Decision.Pred})
		c.Body, c.Dir, c.Refute = d, "", refute
		run.Goals = map[GoalID]Goal{metric.ID: metric}
		run.Answers = map[string]json.RawMessage{}
		for k, v := range w.run.Answers {
			run.Answers[k] = v
		}
		run.Answers[key] = answer.Outcome.OK
		run.Replay = func(read json.RawMessage, _ Day) (json.RawMessage, error) {
			a, ok := run.Answers[mustKey(t, read)]
			if !ok {
				return nil, fmt.Errorf("no answer for %s", read)
			}
			return a, nil
		}
		run.Forbidden = NewForbidden("Acme")
		run.Stored = change.stored(t)
		set := &mockSet{}
		set.add(t, c, Opens{}, run, 1)
		require.Len(t, set.findings, 1, "the decision: %v", set.rejected)
		return &set.findings[0]
	}
	r.conceded = build(Conceded{Reads: 2})
	r.bluffed = build(Refuted{By: Contradicts{Claim: "c3", Replay: "x9"}})
	require.Equal(t, model.ChallengeSurvived, r.conceded.v.Candidate.Challenge)
	require.Equal(t, model.ChallengeUnchallenged, r.bluffed.v.Candidate.Challenge)
}

// stored holds the recorded evidence of a change, by read key, for the gate.
func (f mockFinding) stored(t *testing.T) map[string]Measure {
	t.Helper()
	out := map[string]Measure{}
	for _, ev := range f.v.Candidate.Proof.Evidence {
		if at, ok := ev.At.(AtRecorded); ok {
			out[mustKey(t, ev.Read)] = Measure{Read: ev.Read, Outcome: Answered{Answer: ev.Answer}, State: at.State, VersionID: at.VersionID, AskedOn: at.AskedOn}
		}
	}
	return out
}

// ---- the lead variants ----

// variants makes the leads of the two later timelines: one lead's success shows, and one lead's gap stops
// holding.
func (r *mockRuns) variants(t *testing.T, leads mockLeads, base, shift mockWorld) {
	t.Helper()
	leads.extra = map[string]mockRead{}
	for k, v := range shift.byKey {
		leads.extra[k] = v
	}
	r.shiftSubject, r.actedLead = "cus_SILVER55", "cus_VANTOR63"
	ent := func(id string) string {
		return fmt.Sprintf(`{"type":"Customer","id":%q,"name":%q}`, id, r.names.Entity("Customer", id))
	}
	// A paid invoice dated after the written-off one: the success of Silverbirch's lead.
	set, _ := leads.derive(t, shift, shift.plan.Fills, leadOverride{subject: r.shiftSubject, evidence: "paid_later.0", rows: [][]string{{ent(r.shiftSubject), `"2026-04-06T09:00:00Z"`}}})
	r.leadShift = set.findings
	// A paid invoice since March: Vantor's gap is closed.
	set, gone := leads.derive(t, shift, shift.plan.Fills, leadOverride{subject: r.actedLead, evidence: "paid_since_march.0", rows: [][]string{{ent(r.actedLead), `"2026-04-04T09:00:00Z"`}}})
	r.leadActed = set.findings
	require.Equal(t, []string{r.actedLead}, gone, "the lead that stops holding")
}

// ---- the golden ----

const (
	enumKind      = "FOUNDRY_FINDING_KIND_"
	enumTab       = "FOUNDRY_FINDING_TAB_"
	enumFamily    = "FOUNDRY_FINDING_FAMILY_"
	enumOrigin    = "FOUNDRY_FINDING_ORIGIN_"
	enumChallenge = "FOUNDRY_FINDING_CHALLENGE_"
	enumDir       = "FOUNDRY_FINDING_DIRECTION_"
	enumAction    = "FOUNDRY_FINDING_ACTION_KIND_"
)

func enumOf(prefix, name string) string { return prefix + strings.ToUpper(name) }

// restFinding is a verified candidate as the API sends a finding (api/findings_proto.go), the proof
// included: the mock sends it with a Get and leaves it out of a list.
func restFinding(t *testing.T, f mockFinding, names Names, run string) map[string]any {
	t.Helper()
	c, v := f.v.Candidate, f.v
	proof, err := MarshalProof(c.Proof)
	require.NoError(t, err)
	sum := sha256.Sum256(proof)
	var segs []any
	for _, s := range c.Proof.Text.Segments(names) {
		switch s := s.(type) {
		case Text:
			segs = append(segs, map[string]any{"text": s.S})
		case SegmentValue:
			segs = append(segs, map[string]any{"value": map[string]any{"display": s.Display, "slot": s.Slot, "evidence": string(s.E), "pointer": s.Pointer}})
		}
	}
	targets := []any{}
	for _, tg := range c.Targets {
		targets = append(targets, map[string]any{"type": tg.Type, "id": tg.ID, "label": tg.Label})
	}
	challenge := c.Challenge
	if challenge == "" {
		challenge = model.ChallengeNone
	}
	out := map[string]any{
		"fingerprint": v.Fingerprint, "kind": enumOf(enumKind, string(c.Body.Kind())), "family": enumOf(enumFamily, string(c.Family)),
		"tab": enumOf(enumTab, string(c.Tab)), "status": "FOUNDRY_FINDING_STATUS_NEW", "origin": enumOf(enumOrigin, string(c.Origin.Name())),
		"challenge": enumOf(enumChallenge, string(challenge)), "segments": segs, "targets": targets,
		"score": map[string]any{"score": mockRound(v.Scores.Value()), "relevance": mockRound(v.Scores.Relevance), "magnitude": mockRound(v.Scores.Magnitude),
			"confidence": mockRound(v.Scores.Confidence), "novelty": mockRound(v.Scores.Novelty)},
		"loadId": mockLoad, "versionId": mockVersion, "runId": run, "askedOn": c.Proof.askedOn(),
		"firstSeenAt": mockTime, "lastSeenAt": mockTime, "lastCheckedAt": mockTime,
		"proof": map[string]any{"json": string(proof), "hash": hex.EncodeToString(sum[:]), "askedOn": c.Proof.askedOn()},
	}
	if c.Goal != "" {
		out["goalId"] = string(c.Goal)
	}
	body, err := MarshalBody(c.Body)
	require.NoError(t, err)
	var b map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(body, &b))
	str := func(k string) string {
		var s string
		_ = json.Unmarshal(b[k], &s)
		return s
	}
	strs := func(k string) []string {
		out := []string{}
		_ = json.Unmarshal(b[k], &out)
		return out
	}
	dir := func(d string) string {
		if d == "" {
			return enumOf(enumDir, "unspecified")
		}
		return enumOf(enumDir, d)
	}
	switch c.Body.(type) {
	case Insight:
		out["insight"] = map[string]any{"claims": strs("claims")}
	case Change:
		out["change"] = map[string]any{"before": str("before"), "after": str("after"), "dir": dir(str("dir")), "claims": strs("claims")}
	case Emerging:
		var since int32
		_ = json.Unmarshal(b["since"], &since)
		var loads uint32
		_ = json.Unmarshal(b["loads"], &loads)
		out["emerging"] = map[string]any{"claims": strs("claims"), "since": Day(since).String(), "loads": loads, "dir": dir(string(c.Dir))}
	case Lead:
		var l struct {
			Goal    string          `json:"goal"`
			Subject EntityRef       `json:"subject"`
			Rev     uint32          `json:"rev"`
			Alt     uint32          `json:"alt"`
			Success *string         `json:"success"`
			Match   []string        `json:"match"`
			Gap     []string        `json:"gap"`
			_       json.RawMessage `json:"-"`
		}
		require.NoError(t, json.Unmarshal(body, &l))
		label := names.Entity(l.Subject.Type, l.Subject.ID)
		lead := map[string]any{"goalId": l.Goal, "subject": map[string]any{"type": l.Subject.Type, "id": l.Subject.ID, "label": label},
			"criteriaRev": l.Rev, "alt": l.Alt, "match": nonNil(l.Match), "gap": nonNil(l.Gap)}
		if l.Success != nil {
			lead["success"] = *l.Success
		}
		out["lead"] = lead
		out["goalId"] = l.Goal
	case Decision:
		var d struct {
			Action struct {
				Kind    string      `json:"kind"`
				Targets []EntityRef `json:"targets"`
			} `json:"action"`
			Options []struct {
				ID        string  `json:"id"`
				Label     string  `json:"label"`
				Serves    *string `json:"serves"`
				Cost      string  `json:"cost"`
				DoNothing bool    `json:"do_nothing"`
			} `json:"options"`
			Goal     string            `json:"goal"`
			RestsOn  []string          `json:"rests_on"`
			Flips    []json.RawMessage `json:"flips"`
			Tradeoff string            `json:"tradeoff"`
		}
		require.NoError(t, json.Unmarshal(body, &d))
		opts := []any{}
		for _, o := range d.Options {
			m := map[string]any{"id": o.ID, "label": o.Label, "cost": o.Cost, "doNothing": o.DoNothing}
			if o.Serves != nil {
				m["servesGoalId"] = *o.Serves
			}
			opts = append(opts, m)
		}
		var flips []any
		for _, raw := range d.Flips {
			var f map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(raw, &f))
			var kind string
			_ = json.Unmarshal(f["k"], &kind)
			switch kind {
			case "threshold":
				var claim string
				_ = json.Unmarshal(f["claim"], &claim)
				flips = append(flips, map[string]any{"threshold": map[string]any{"claim": claim, "marginJson": string(f["margin"])}})
			case "removal":
				var impact, pred string
				_ = json.Unmarshal(f["impact"], &impact)
				_ = json.Unmarshal(f["pred"], &pred)
				flips = append(flips, map[string]any{"verified": map[string]any{"removalJson": string(f["change"]), "impact": impact, "pred": pred}})
			}
		}
		actionTargets := []any{}
		for _, tg := range d.Action.Targets {
			actionTargets = append(actionTargets, map[string]any{"type": tg.Type, "id": tg.ID, "label": names.Entity(tg.Type, tg.ID)})
		}
		out["decision"] = map[string]any{"action": enumOf(enumAction, d.Action.Kind), "actionTargets": actionTargets, "options": opts,
			"goalId": d.Goal, "restsOn": nonNil(d.RestsOn), "flips": nonNil2(flips), "tradeoff": d.Tradeoff}
		out["goalId"] = d.Goal
	}
	return out
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
func nonNil2(s []any) []any {
	if s == nil {
		return []any{}
	}
	return s
}
func mockRound(f float64) float64 {
	d, _ := decimal.NewFromFloat(f).Round(4).Float64()
	return d
}

// askedOn is the day a proof's live evidence was read.
func (p Proof) askedOn() string {
	for _, ev := range p.Evidence {
		if at, ok := ev.At.(AtLive); ok {
			return at.AskedOn.String()
		}
	}
	return ""
}

type goldenSeen struct {
	Strength  string           `json:"strength"`
	Magnitude float64          `json:"magnitude"`
	Targets   []map[string]any `json:"targets"`
	SuccessOn *string          `json:"successOn"`
}

type goldenState struct {
	Run      map[string]any   `json:"run"`
	Lost     []map[string]any `json:"lost"`
	Findings []map[string]any `json:"findings"`
}

type mockSpec struct {
	timeline, facet string
	emerging        bool
}

func (s mockSpec) key() string {
	k := s.timeline
	if s.facet != "on" {
		k += "+" + s.facet
	}
	if s.emerging {
		k += "+emerging"
	}
	return k
}

var (
	mockTimelines = []string{"base", "shift", "shift_lost", "lead_shift", "lead_acted"}
	mockFacets    = []string{"on", "agent_off", "agent_excluded", "spent", "refuter_refute", "refuter_bluff"}
)

// set is the findings a state publishes, before its facet, and what the run lost.
func (r *mockRuns) set(spec mockSpec) (found []mockFinding, lost []map[string]any, shifted bool) {
	shiftAll := func(leads []mockFinding) []mockFinding {
		return append(append(slicesClone(r.shiftSet), leads...), *r.conceded)
	}
	switch spec.timeline {
	case "base":
		return append(slicesClone(r.baseSet), r.baseLeads...), nil, false
	case "shift":
		return shiftAll(r.shiftLeads), nil, true
	case "shift_lost":
		// The change and the decision are not found again.
		for _, f := range shiftAll(r.shiftLeads) {
			if f.kind() == model.FindingChange || f.kind() == model.FindingDecision {
				lost = append(lost, map[string]any{"fingerprint": f.v.Fingerprint, "reason": "not_refound"})
			} else {
				found = append(found, f)
			}
		}
		return found, lost, true
	case "lead_shift":
		return shiftAll(r.leadShift), nil, true
	default: // lead_acted
		lost = []map[string]any{{"fingerprint": r.leadFingerprint(r.actedLead), "reason": "acted"}}
		return shiftAll(r.leadActed), lost, true
	}
}

func slicesClone(fs []mockFinding) []mockFinding { return append([]mockFinding(nil), fs...) }

func (r *mockRuns) leadFingerprint(subject string) string {
	for _, f := range r.shiftLeads {
		if lead, ok := f.v.Candidate.Body.(Lead); ok && lead.Subject.ID == subject {
			return f.v.Fingerprint
		}
	}
	return ""
}

// facet puts a model's part in a set: decisions go when it was skipped or its refutation held, a bluff leaves
// a decision unchallenged, and a refutation that held challenges the rest (confidence halved).
func (r *mockRuns) facet(found []mockFinding, facet string) (out []mockFinding, agent, reason string, skipped []string) {
	agent = "FOUNDRY_FINDING_AGENT_STATE_RAN"
	isAgent := func(f mockFinding) bool { _, ok := f.v.Candidate.Origin.(FromAgent); return ok }
	for _, f := range found {
		switch facet {
		case "agent_off", "agent_excluded", "spent", "refuter_refute":
			if isAgent(f) {
				continue
			}
		case "refuter_bluff":
			if isAgent(f) {
				f = *r.bluffed
				f.v.Fingerprint = r.conceded.v.Fingerprint
			}
		}
		if facet == "refuter_refute" {
			f.v.Candidate.Challenge = model.ChallengeChallenged
			f.v.Scores.Confidence /= 2
		}
		out = append(out, f)
	}
	switch facet {
	case "agent_off":
		agent, reason = "FOUNDRY_FINDING_AGENT_STATE_SKIPPED", "No AI provider is set up for this workspace."
	case "agent_excluded":
		agent, reason = "FOUNDRY_FINDING_AGENT_STATE_SKIPPED", "The model server takes fewer than three calls at once, so decisions are skipped."
	case "spent":
		agent, reason, skipped = "FOUNDRY_FINDING_AGENT_STATE_SKIPPED", "This month's spend limit is reached; model work is skipped.", []string{"budget"}
	}
	return
}

func (r *mockRuns) golden(t *testing.T) []byte {
	t.Helper()
	pool := []json.RawMessage{}
	index := map[string]int{}
	intern := func(f map[string]any) int {
		raw, err := json.Marshal(f)
		require.NoError(t, err)
		if i, ok := index[string(raw)]; ok {
			return i
		}
		index[string(raw)] = len(pool)
		pool = append(pool, raw)
		return len(pool) - 1
	}
	states := map[string]goldenState{}
	for _, tl := range mockTimelines {
		for _, facet := range mockFacets {
			for _, emerging := range []bool{false, true} {
				spec := mockSpec{tl, facet, emerging}
				found, lost, shifted := r.set(spec)
				w, runID := r.base, mockRunBase
				if shifted {
					w, runID = r.shift, mockRunNext
				}
				if emerging && r.emerging != nil {
					found = append(found, *r.emerging)
				}
				found, agent, reason, skipped := r.facet(found, facet)
				st := goldenState{Lost: nonNilMaps(lost)}
				sort.SliceStable(found, func(i, j int) bool { return found[i].v.Fingerprint < found[j].v.Fingerprint })
				for _, f := range found {
					targets := []map[string]any{}
					for _, tg := range f.v.Candidate.Targets {
						targets = append(targets, map[string]any{"id": tg.ID, "key": string(tg.Key)})
					}
					seen := goldenSeen{Strength: "keeps", Magnitude: mockRound(f.v.Candidate.Magnitude), Targets: targets}
					if _, ok := f.strength.(Opens); ok {
						seen.Strength = "opens"
					}
					if d := successOn(f.v.Candidate); d != nil {
						s := d.String()
						seen.SuccessOn = &s
					}
					rf := restFinding(t, f, r.names, runID)
					rf["askedOn"] = w.asked.String()
					st.Findings = append(st.Findings, map[string]any{"finding": intern(rf), "seen": seen})
				}
				st.Run = map[string]any{
					"id": runID, "loadId": mockLoad, "versionId": mockVersion, "askedOn": w.asked.String(),
					"reason": "FOUNDRY_FINDING_RUN_REASON_FULL", "status": "FOUNDRY_FINDING_RUN_STATUS_PUBLISHED", "agent": agent, "agentReason": reason,
					"skipped": append([]string{}, skipped...), "startedAt": mockTime, "finishedAt": mockTime,
					"countsJson":    fmt.Sprintf(`{"measured":%d,"findings":%d}`, len(w.cur), len(found)),
					"coverageJson":  fmt.Sprintf(`{"skipped":{%s}}`, skippedJSON(skipped)),
					"helixRequests": w.reads, "usdMicros": usd(agent, facet),
				}
				states[spec.key()] = st
			}
		}
	}
	file := map[string]any{
		"about":    "The findings the Foundry site's mock serves (go test ./findings -run TestMockGolden -update): each state is the set one run publishes over the mock graph, named <timeline>[+<facet>][+emerging]. Findings are in the pool and states name them by index, with what the run saw of each (its lifecycle event).",
		"ids":      map[string]string{"load": mockLoad, "version": mockVersion},
		"goals":    r.goalsJSON(t),
		"variants": r.variantsJSON(t),
		"findings": pool,
		"states":   states,
	}
	raw, err := json.MarshalIndent(file, "", " ")
	require.NoError(t, err)
	return append(raw, '\n')
}

func nonNilMaps(m []map[string]any) []map[string]any {
	if m == nil {
		return []map[string]any{}
	}
	return m
}

func skippedJSON(codes []string) string {
	parts := []string{}
	for _, c := range codes {
		parts = append(parts, fmt.Sprintf("%q:1", c))
	}
	return strings.Join(parts, ",")
}

// usd is what a run's model work cost, in millionths of a dollar.
func usd(agent, facet string) string {
	if agent != "FOUNDRY_FINDING_AGENT_STATE_RAN" {
		return "0"
	}
	if facet == "on" || facet == "refuter_bluff" || facet == "refuter_refute" {
		return "187000"
	}
	return "0"
}

func (r *mockRuns) goalsJSON(t *testing.T) []any {
	t.Helper()
	h := r.hunt
	qjson, err := json.Marshal(h.Metric.Query)
	require.NoError(t, err)
	var words []any
	for _, line := range r.crit.Words(PlainNames{}) {
		var segs []any
		for _, s := range line.Segments {
			switch s := s.(type) {
			case Text:
				segs = append(segs, map[string]any{"text": s.S})
			case SegmentValue:
				segs = append(segs, map[string]any{"value": map[string]any{"display": s.Display, "slot": "", "evidence": "", "pointer": ""}})
			}
		}
		words = append(words, map[string]any{"name": line.Name, "role": string(line.Role), "segments": segs})
	}
	criteria, err := r.crit.JSON()
	require.NoError(t, err)
	made := "2026-10-05T09:00:00.000Z"
	return []any{
		map[string]any{"id": h.Metric.ID, "ontologyId": "", "text": h.Metric.Text, "createdByUserId": "usr_ada", "createdAt": made, "updatedAt": made, "watching": "0",
			"metric": map[string]any{"queryJson": string(qjson), "pointer": h.Metric.Pointer,
				"target": map[string]any{"value": h.Metric.Target.Value, "direction": "FOUNDRY_GOAL_DIRECTION_" + strings.ToUpper(h.Metric.Target.Direction)}}},
		map[string]any{"id": h.Hunt.ID, "ontologyId": "", "text": h.Hunt.Text, "createdByUserId": "usr_ada", "createdAt": made, "updatedAt": made, "watching": "0",
			"hunt": map[string]any{"criteriaJson": string(criteria), "words": words, "rev": 1,
				"last": map[string]any{"outcome": "FOUNDRY_HUNT_OUTCOME_RAN", "reached": len(r.hunt.Subjects), "of": len(r.hunt.Subjects), "successCoverage": 0, "at": "2026-04-03T06:00:00.000Z"}}},
	}
}

// variantsJSON is the hunter's pending widening of the hunt: written-off invoices count as well as
// uncollectible ones.
func (r *mockRuns) variantsJSON(t *testing.T) map[string][]any {
	t.Helper()
	var crit map[string]any
	require.NoError(t, json.Unmarshal(r.hunt.Hunt.Criteria, &crit))
	for _, a := range crit["alternatives"].([]any) {
		anchor := a.(map[string]any)["anchor"].(map[string]any)["known"].(map[string]any)
		any0 := anchor["any"].([]any)[0]
		raw, _ := json.Marshal(any0)
		widened := strings.Replace(string(raw), `"value":"uncollectible"`, `"value":"void"`, 1)
		var q any
		require.NoError(t, json.Unmarshal([]byte(widened), &q))
		anchor["any"] = append(anchor["any"].([]any), q)
	}
	wide, err := json.Marshal(crit)
	require.NoError(t, err)
	parsed, err := ParseCriteria(wide)
	require.NoError(t, err)
	widened, err := parsed.JSON()
	require.NoError(t, err)
	sum := sha256.Sum256(widened)
	return map[string][]any{r.hunt.Hunt.ID: {map[string]any{
		"variant": hex.EncodeToString(sum[:]), "baseRev": 1, "why": "FOUNDRY_HUNT_VARIANT_WHY_WIDEN",
		"words":       []any{map[string]any{"text": "Count voided invoices as written off too: "}, map[string]any{"value": map[string]any{"display": "8", "slot": "", "evidence": "", "pointer": ""}}, map[string]any{"text": " more customers fit."}},
		"newSubjects": "8",
		"samples": []any{map[string]any{"type": "Customer", "id": "cus_HOOLI003", "name": r.names.Entity("Customer", "cus_HOOLI003")},
			map[string]any{"type": "Customer", "id": "cus_GALLOW25", "name": r.names.Entity("Customer", "cus_GALLOW25")},
			map[string]any{"type": "Customer", "id": "cus_NETHER41", "name": r.names.Entity("Customer", "cus_NETHER41")}},
		"criteriaJson": string(widened),
	}}}
}

// ---- the emerging finding ----

// makeEmerging promotes a hypothesis that the share of customers invoiced has risen since it was registered:
// its history is the notebook's, written here (the mock holds one load per state), over the live measure.
func (r *mockRuns) makeEmerging(t *testing.T, w mockWorld, run Run) {
	t.Helper()
	const key = "holds|invoiced|Customer"
	m, ok := w.cur[key]
	require.True(t, ok, key)
	var pts []Point
	for i := 0; i < 54; i++ {
		v := 0.10
		if i >= 14 {
			v = 0.10 + 0.002*float64(i-13)
		}
		pts = append(pts, Point{Day: w.asked.Add(i - 53), N: 1, Mean: v})
	}
	h, err := NewHistory(pts)
	require.NoError(t, err)
	id := SeriesID(key, "share")
	hyp := Hypothesis{Fingerprint: id, Origin: HypDetector{}, Test: model.SeriesTrend{Series: id, Dir: model.DirUp},
		Registered: Registered{At: w.asked.Add(-40).Time(), Load: LoadState{LoadID: mockLoadPrev, Rev: 3}, Point: pts[13].Day}, State: model.HypWatching{}}
	run.History = map[string]json.RawMessage{id: HistoryAnswer(id, h)}
	c, err := Promote(PromoteIn{Hyp: hyp, SeriesID: id, History: h, Measure: m, Names: r.names, Run: run})
	require.NoError(t, err)
	set := &mockSet{}
	set.add(t, c, Opens{}, run, 1)
	require.Len(t, set.findings, 1, "the emerging finding: %v", set.rejected)
	r.emerging = &set.findings[0]
}
