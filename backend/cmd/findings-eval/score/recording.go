package score

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
	worker "github.com/helixdb/helix-foundry/backend/workers/foundry-findings-worker"
)

// Recording is one load of a fixture as the worker measured it, written by scripts/findings-record.sh from the
// stack's `foundry_finding_measures`, `foundry_findings` and `foundry_finding_runs` tables. Replaying it through
// findings.Detect and findings.Gate is how the deterministic gates score a run without a database or a model.
type Recording struct {
	Name    string `json:"name"`
	AskedOn string `json:"asked_on"`
	LoadID  string `json:"load_id"`
	LoadRev uint64 `json:"load_rev"`
	// Version is the ontology version the load was read under.
	Version string `json:"version_id"`
	// Ends are the days each type's data ends, when the recording has no Plan to say so; a type missing one ends on
	// AskedOn.
	Ends map[string]string `json:"ends,omitempty"`
	// Plan is the answer of the catalogue read (`measures`) the worker makes at the start of a run, as the recorder
	// asked the engine for it over the version and syncs of Load: the ends, fills and predicates source gaps,
	// coverage and freshness are read against. Source ids are named src_<table>.
	Plan json.RawMessage `json:"plan,omitempty"`
	// Loads are what each load the measures were taken or held against read, by load: the inputs the worker's
	// source-change guard compares.
	Loads    map[string]RecLoad `json:"loads,omitempty"`
	Measures []RecMeasure       `json:"measures"`
	// Earlier are the runs of the recording's phases before the last, in order: the measures each read on its own load
	// and the baselines it held. The last run is the recording itself. A recording with none replays its own run once
	// for each entry of Runs.
	Earlier []RecRun `json:"earlier,omitempty"`
	// Published are the findings the run stored, as the API lists them (optional).
	Published []Published `json:"published,omitempty"`
	// Leads, Runs, Coverage, HuntPhases and Variants are a hunt's record (optional). Coverage is the last phase's;
	// HuntPhases hold every phase's, each with the criteria it ran under.
	Leads      []Lead         `json:"leads,omitempty"`
	Runs       []RunLeads     `json:"runs,omitempty"`
	Coverage   *HuntCoverage  `json:"coverage,omitempty"`
	HuntPhases []HuntPhase    `json:"hunt_phases,omitempty"`
	Variants   []VariantEntry `json:"variants,omitempty"`
	// Unconfirmed is why each planted variant the recorder did not confirm was not.
	Unconfirmed Unconfirmed `json:"unconfirmed,omitempty"`
}

// RecRun is a run before the last of a recording: the load it was made on, the catalogue it was planned from and the
// measures that load read.
type RecRun struct {
	LoadID  string `json:"load_id"`
	LoadRev uint64 `json:"load_rev"`
	AskedOn string `json:"asked_on"`
	Version string `json:"version_id"`
	// Plan is the answer of the catalogue read the run was planned from (its ends, fills and predicates), when it
	// differs from the recording's: another day asked, another version or other syncs. The run's loads are the
	// recording's Loads.
	Plan     json.RawMessage `json:"plan,omitempty"`
	Measures []RecMeasure    `json:"measures"`
}

// RecLoad is what a load read, as the worker's guard (access.Inputs) knows it.
type RecLoad struct {
	Version string `json:"version_id"`
	// Tables are the sources of the tables its version's generation names, by src_<table>.
	Tables []string `json:"tables,omitempty"`
	// Synced are those of them that had a snapshot taken when the load was made.
	Synced []string `json:"synced,omitempty"`
	// Sets are the document sets whose documents it holds, by set-<n> in the order of their ids.
	Sets []string `json:"sets,omitempty"`
	// Enriched says People enrichment's profiles were applied.
	Enriched bool `json:"enriched,omitempty"`
	// Unknown says what it read cannot be told: it has no marker or no generation naming its tables.
	Unknown bool `json:"unknown,omitempty"`
}

// RecMeasure is a measure row: the read, its answer on this load, and the answer it replaced on the load before.
type RecMeasure struct {
	Key       string              `json:"key"`
	Family    model.FindingFamily `json:"family"`
	Types     []string            `json:"types"`
	Basis     string              `json:"basis"`
	Read      json.RawMessage     `json:"read"`
	Answer    json.RawMessage     `json:"answer,omitempty"`
	Failure   string              `json:"failure,omitempty"`
	Unfilled  bool                `json:"unfilled,omitempty"`
	TimeDep   bool                `json:"time_dependent,omitempty"`
	LoadID    string              `json:"load_id,omitempty"`
	LoadRev   uint64              `json:"load_rev,omitempty"`
	VersionID string              `json:"version_id,omitempty"`
	AskedOn   string              `json:"asked_on,omitempty"`
	Base      *RecBase            `json:"base,omitempty"`
}

// RecBase is the previous answer of a measure (the `prev_*` columns).
type RecBase struct {
	Basis     string          `json:"basis"`
	Answer    json.RawMessage `json:"answer"`
	Unfilled  bool            `json:"unfilled,omitempty"`
	TimeDep   bool            `json:"time_dependent,omitempty"`
	LoadID    string          `json:"load_id"`
	LoadRev   uint64          `json:"load_rev"`
	VersionID string          `json:"version_id"`
	AskedOn   string          `json:"asked_on"`
}

// Published is a stored finding as the eval reads it back.
type Published struct {
	Fingerprint string   `json:"fingerprint,omitempty"`
	Kind        string   `json:"kind"`
	Family      string   `json:"family"`
	Origin      string   `json:"origin"`
	Challenge   string   `json:"challenge,omitempty"`
	Status      string   `json:"status,omitempty"`
	Template    string   `json:"template,omitempty"`
	Text        string   `json:"text"`
	Goal        string   `json:"goal_id,omitempty"`
	Targets     []string `json:"targets,omitempty"`
	// Identities are the identities of the signals a detector finding rests on.
	Identities []string `json:"identities,omitempty"`
	// FlipsVerified counts a decision's verified removal flips.
	FlipsVerified int `json:"flips_verified,omitempty"`
	// FlipPreds are the predicates those flips end, each once (derived:<rule>, link:<name>, violation:<name>).
	FlipPreds []string `json:"flip_preds,omitempty"`
	// ExplainPreds are the predicates the explain reads behind the Holds claims a decision rests on prove, each once
	// (the step at an explain's root): what its stored proof says it rests on.
	ExplainPreds []string `json:"explain_preds,omitempty"`
	// Series names an emerging finding's history series.
	Series string `json:"series,omitempty"`
	// Proof is a hunt insight's stored proof: the two reads and answers its miss pattern rests on.
	Proof json.RawMessage `json:"proof,omitempty"`
}

// LoadRecording reads one recording file.
func LoadRecording(path string) (Recording, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Recording{}, err
	}
	var r Recording
	if err := json.Unmarshal(raw, &r); err != nil {
		return Recording{}, fmt.Errorf("%s: %w", path, err)
	}
	if r.Name == "" {
		r.Name = strings.TrimSuffix(filepath.Base(path), ".json")
	}
	return r, nil
}

// LoadDir reads every recording of a directory, by file name; none when it does not exist.
func LoadDir(dir string) (map[string]Recording, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil || len(files) == 0 {
		return nil, err
	}
	sort.Strings(files)
	out := map[string]Recording{}
	for _, f := range files {
		r, err := LoadRecording(f)
		if err != nil {
			return nil, err
		}
		out[strings.TrimSuffix(filepath.Base(f), ".json")] = r
	}
	return out, nil
}

// Observed is a signal the detectors made of a recording and the gate's verdict on it.
type Observed struct {
	Signal   findings.Signal
	Verdict  findings.Verdict
	Verified bool
	Key      string
	Text     string
}

// Replay is a recording run through the detectors and the gate.
type Replay struct {
	Rec      Recording
	Out      findings.DetectOut
	Observed []Observed
	// Fingerprints are the verified signals' fingerprints.
	Fingerprints []string
}

func recState(id string, rev uint64) findings.LoadState {
	return findings.LoadState{LoadID: id, Rev: rev}
}

// Replay runs the detectors over r's runs in order, as the worker's phase C does, and gates each signal. A run's
// detectors see the measures its own load read and the baselines it held, the catalogue, ends, fills and loads it was
// planned from, and the findings the replay's earlier runs left open: a finding is held only by what the detector under
// test opened and what the product's re-check (plan §7) keeps open, never by what the recording says the stack
// published. A type is marked changed as the worker's source-change guard marks it
// (workers/foundry-findings-worker/guard.go): its baseline was measured under another version, or a source that fills
// it differs between the load the baseline is of and this one, or one that fills it had not synced. The sources come
// from the recorded Plan and Loads; a recording without them is guarded by the versions alone, and its ends are the
// day asked.
func (r Recording) Replay() (Replay, error) {
	var held []heldFinding
	var rep Replay
	var gateRun findings.Run
	for i := range max(len(r.Runs), len(r.Earlier)+1) {
		v := r
		if i < len(r.Earlier) {
			e := r.Earlier[i]
			v.LoadID, v.LoadRev, v.AskedOn, v.Version, v.Measures = e.LoadID, e.LoadRev, e.AskedOn, e.Version, e.Measures
			if len(e.Plan) > 0 {
				v.Plan = e.Plan
			}
		}
		in, err := v.detectIn()
		if err != nil {
			return Replay{}, err
		}
		in.Open = openIdentities(held, in.Plan)
		out := findings.Detect(in)
		gateRun = in.Run
		gateRun.Tests = out.Tests
		rep = Replay{Rec: r, Out: out}
		emitted := map[string]bool{}
		var opened []heldFinding
		for _, s := range out.Signals {
			v := findings.Gate(s.Candidate(), gateRun)
			o := Observed{Signal: s, Verdict: v, Key: s.Identities[0], Text: PlainText(s.Text)}
			if ver, ok := v.(findings.Verified); ok {
				o.Verified = true
				rep.Fingerprints = append(rep.Fingerprints, ver.Fingerprint)
				emitted[ver.Fingerprint] = true
				opened = append(opened, heldFinding{fingerprint: ver.Fingerprint, identities: s.Identities})
			}
			rep.Observed = append(rep.Observed, o)
		}
		held = recheck(held, emitted, in.Cur)
		for _, h := range opened {
			if !slices.ContainsFunc(held, func(o heldFinding) bool { return o.fingerprint == h.fingerprint }) {
				held = append(held, h)
			}
		}
	}
	return r.observeMiss(rep, gateRun)
}

// heldFinding is a finding the replay has open: its fingerprint, the identities its signal rests on, and whether a
// time-dependent one has already been found gone once.
type heldFinding struct {
	fingerprint string
	identities  []string
	goneOnce    bool
}

// related says a finding's identity and a planned one are the same measure's: equal, or one a suffixed variant of
// the other ("|seasonal", "|top5"), or a trend finding's `window|T|P` the group of every window `window|T|P|back`.
func related(id, planned string) bool {
	return id == planned || strings.HasPrefix(id, planned+"|") || strings.HasPrefix(planned, id+"|")
}

// openIdentities are the identities the open findings rest on, and each planned identity they are related to
// (the worker's openIdentities): what selection puts first and hysteresis keeps.
func openIdentities(held []heldFinding, plan findings.Plan) map[string]bool {
	open := map[string]bool{}
	for _, h := range held {
		for _, id := range h.identities {
			open[id] = true
			for _, p := range plan.Measures {
				if related(id, p.Identity) {
					open[p.Identity] = true
				}
			}
		}
	}
	return open
}

// recheck is what stays open after a run, by the product's phase A for detector findings (plan §7: "measured,
// detector emits f.fingerprint -> Seen; measured, nothing -> Gone -> Stale{NotRefound} (time-dependent: 2nd time);
// skipped -> no event"): a finding the run made again stays; one whose measures the run read and that it did not make
// again is lost (a time-dependent one the second time); one whose measures it did not read stays.
func recheck(held []heldFinding, emitted map[string]bool, cur map[string]findings.Measure) []heldFinding {
	var kept []heldFinding
	for _, h := range held {
		if emitted[h.fingerprint] {
			h.goneOnce = false
			kept = append(kept, h)
			continue
		}
		measured, timeDep := true, false
		for _, id := range h.identities {
			read := false
			for _, m := range cur {
				if _, ok := m.Usable(); ok && related(id, m.Identity) {
					read, timeDep = true, timeDep || m.TimeDep
				}
			}
			measured = measured && read
		}
		switch {
		case !measured:
			kept = append(kept, h)
		case timeDep && !h.goneOnce:
			h.goneOnce = true
			kept = append(kept, h)
		}
	}
	return kept
}

// detectIn is r's load as the detectors take it: its measures and the baselines they held, the worker's source-change
// guard over its loads, and the catalogue it was planned from. Nothing is open.
func (r Recording) detectIn() (findings.DetectIn, error) {
	asked, err := findings.ParseDay(r.AskedOn)
	if err != nil {
		return findings.DetectIn{}, fmt.Errorf("recording %s: asked_on: %w", r.Name, err)
	}
	cur := findings.LoadState{LoadID: r.LoadID, Rev: r.LoadRev}
	ends := map[string]findings.Day{}
	for t, d := range r.Ends {
		if ends[t], err = findings.ParseDay(d); err != nil {
			return findings.DetectIn{}, fmt.Errorf("recording %s: ends %s: %w", r.Name, t, err)
		}
	}
	var plan findings.Plan
	if len(r.Plan) > 0 {
		if plan, err = findings.ParsePlan(r.Plan); err != nil {
			return findings.DetectIn{}, fmt.Errorf("recording %s: plan: %w", r.Name, err)
		}
	} else {
		plan = findings.Plan{Ends: ends}
	}
	if plan.Fills == nil {
		plan.Fills = map[string][]string{}
	}
	in := findings.DetectIn{
		Plan: plan,
		Cur:  map[string]findings.Measure{}, Base: map[string]findings.Measure{}, Open: map[string]bool{},
		Changed: map[string]bool{}, Unchecked: map[string]bool{},
	}
	run := findings.Run{LoadID: r.LoadID, VersionID: r.Version, State: cur, AskedOn: asked, Tests: 1,
		Answers: map[string]json.RawMessage{}, Stored: map[string]findings.Measure{}, History: map[string]json.RawMessage{},
		Goals: map[findings.GoalID]findings.Goal{}, Fills: plan.Fills, Syncs: map[string]findings.Day{}, Bulk: map[string][]findings.Day{},
		Dismissed: map[string]model.FindingDismissed{}, Priors: map[string]findings.Prior{}, Forbidden: findings.Forbidden{}}
	if l, ok := r.Loads[r.LoadID]; ok {
		// a source with a snapshot is as fresh as the day asked: the recording keeps no wall-clock day of a sync
		for _, src := range l.Synced {
			run.Syncs[src] = asked
		}
	}
	baseLoads := map[string]bool{}
	for _, m := range r.Measures {
		// a measure of an earlier load that this load did not read again is not what the run detects on: the worker
		// detects on the measures it read (or found unchanged) on the load's own state, and the gate refuses the rest
		if m.LoadID != "" && r.LoadID != "" && m.LoadID != r.LoadID {
			continue
		}
		mAsked := asked
		if m.AskedOn != "" {
			if mAsked, err = findings.ParseDay(m.AskedOn); err != nil {
				return findings.DetectIn{}, fmt.Errorf("measure %s: %w", m.Key, err)
			}
		}
		version := cmpOr(m.VersionID, r.Version)
		var outcome findings.Outcome = findings.Answered{Answer: m.Answer, Unfilled: m.Unfilled}
		if m.Failure != "" {
			outcome = findings.Failed{Code: m.Failure}
		}
		cm := findings.Measure{Key: m.Key, Identity: findings.IdentityOf(m.Key), Family: m.Family, Types: m.Types, Basis: m.Basis, Read: m.Read,
			Outcome: outcome, State: recState(cmpOr(m.LoadID, r.LoadID), orRev(m.LoadRev, r.LoadRev)), VersionID: version, AskedOn: mAsked, TimeDep: m.TimeDep}
		in.Cur[m.Key] = cm
		k, err := findings.ReadKey(m.Read)
		if err != nil {
			return findings.DetectIn{}, fmt.Errorf("measure %s: %w", m.Key, err)
		}
		if m.Answer != nil {
			run.Answers[k] = m.Answer
		}
		// a measure of several reads (a cohort's, one per year) holds each read's own answer: evidence rests on them
		if parts, err := cm.Parts(); err == nil && m.Failure == "" && m.Answer != nil {
			for _, part := range parts {
				if pk, err := findings.ReadKey(part.Read); err == nil {
					run.Answers[pk] = part.Answer
				}
			}
		}
		if m.Base != nil {
			bAsked, err := findings.ParseDay(m.Base.AskedOn)
			if err != nil {
				return findings.DetectIn{}, fmt.Errorf("measure %s base: %w", m.Key, err)
			}
			bm := findings.Measure{Key: m.Key, Identity: cm.Identity, Family: m.Family, Types: m.Types, Basis: m.Base.Basis, Read: m.Read,
				Outcome: findings.Answered{Answer: m.Base.Answer, Unfilled: m.Base.Unfilled}, State: recState(m.Base.LoadID, m.Base.LoadRev),
				VersionID: m.Base.VersionID, AskedOn: bAsked, TimeDep: m.Base.TimeDep}
			in.Base[m.Key] = bm
			run.Stored[k] = bm
			if worker.MappingChanged(bm, cm) {
				for _, t := range m.Types {
					in.Changed[t] = true
				}
			}
			if m.Base.LoadID != "" && m.Base.LoadID != r.LoadID {
				baseLoads[m.Base.LoadID] = true
			}
		}
		if len(r.Plan) == 0 && m.Family == model.FamilyFreshness {
			for _, t := range m.Types {
				if _, ok := ends[t]; !ok {
					ends[t] = asked
				}
			}
		}
	}
	if curLoad, ok := r.Loads[r.LoadID]; ok {
		synced := map[string]bool{}
		for _, src := range curLoad.Synced {
			synced[src] = true
		}
		for t := range worker.UnfinishedTypes(plan.Fills, curLoad.guardSources(), synced) {
			in.Changed[t] = true
		}
		for id := range baseLoads {
			base, ok := r.Loads[id]
			if !ok {
				continue
			}
			for t := range worker.ChangedTypes(plan.Fills, curLoad.guardSources(), base.guardSources()) {
				for key, b := range in.Base {
					if b.State.LoadID == id && slices.Contains(in.Cur[key].Types, t) {
						in.Changed[t] = true
					}
				}
			}
		}
	}
	switch {
	case len(r.Plan) > 0:
		in.PlanRead = json.RawMessage(`{"measures":{}}`)
		in.PlanAnswer = r.Plan
		k, _ := findings.ReadKey(in.PlanRead)
		run.Answers[k] = in.PlanAnswer
	case len(ends) > 0:
		es := map[string]string{}
		for t, d := range ends {
			es[t] = d.String()
		}
		in.PlanRead = json.RawMessage(`{"measures":{}}`)
		in.PlanAnswer, _ = json.Marshal(map[string]any{"kind": "measures", "measures": []any{}, "ends": es, "fills": map[string]any{}, "preds": []any{}, "left_out": 0, "refused": []any{}})
		k, _ := findings.ReadKey(in.PlanRead)
		run.Answers[k] = in.PlanAnswer
	}
	in.Run = run
	return in, nil
}

// observeMiss adds to rep the miss patterns r's published hunt insights rest on.
func (r Recording) observeMiss(rep Replay, run findings.Run) (Replay, error) {
	asked, err := findings.ParseDay(r.AskedOn)
	if err != nil {
		return Replay{}, fmt.Errorf("recording %s: asked_on: %w", r.Name, err)
	}
	cur := findings.LoadState{LoadID: r.LoadID, Rev: r.LoadRev}
	// A hunt's miss pattern is made by the worker from the hunt's own reads. The one it published holds its two reads and
	// their answers in its proof: the replay tests those as the worker did, at the level its own claim states (the groups
	// the pass tested, not what a later run's coverage says), and gates the result, so a finding with no such reads, or
	// one that states a level below the groups its reads hold, is never observed.
	for _, p := range r.Published {
		if p.Family != string(model.FamilyHunt) || p.Kind != string(model.FindingInsight) || p.Status == "dismissed" || p.Status == "stale" || len(p.Proof) == 0 {
			continue
		}
		proof, err := findings.ParseProof(p.Proof)
		if err != nil {
			return Replay{}, fmt.Errorf("recording %s: finding %s: %w", r.Name, p.Fingerprint, err)
		}
		in, ok := findings.MissReads(findings.GoalID(p.Goal), proof)
		if !ok {
			continue
		}
		// the recording's last load is the one the pass read: its reads are held as this run's answers
		for _, m := range []*findings.Measure{&in.Matched, &in.Leads} {
			m.State, m.VersionID, m.AskedOn = cur, r.Version, asked
			if k, err := findings.ReadKey(m.Read); err == nil {
				if a, ok := m.Answer(); ok {
					run.Answers[k] = a.Answer
				}
			}
		}
		level, ok := findings.MissLevel(proof)
		if !ok {
			continue
		}
		missRun := run
		missRun.MissTests = level
		in.Run = missRun
		for _, s := range findings.MissPattern(in) {
			v := findings.Gate(s.Candidate(), missRun)
			o := Observed{Signal: s, Verdict: v, Key: s.Identities[0], Text: PlainText(s.Text)}
			if ver, ok := v.(findings.Verified); ok {
				o.Verified = true
				rep.Fingerprints = append(rep.Fingerprints, ver.Fingerprint)
			}
			rep.Observed = append(rep.Observed, o)
		}
	}
	slices.Sort(rep.Fingerprints)
	return rep, nil
}

// guardSources is a recorded load as the worker's source-change guard reads one.
func (l RecLoad) guardSources() worker.LoadSources {
	return worker.LoadSources{Tables: l.Tables, Sets: l.Sets, Enrichment: l.Enriched, Unknown: l.Unknown}
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func orRev(a, b uint64) uint64 {
	if a != 0 {
		return a
	}
	return b
}

// PlainText is a finding's words as the API's plain names show them.
func PlainText(r findings.Rendered) string { return PlainSegments(r.Segments(findings.PlainNames{})) }

// PlainSegments is segments as plain words, value chips as their display.
func PlainSegments(segs []findings.Segment) string {
	var b strings.Builder
	for _, seg := range segs {
		switch s := seg.(type) {
		case findings.Text:
			b.WriteString(s.S)
		case findings.SegmentValue:
			b.WriteString(s.Display)
		}
	}
	return b.String()
}
