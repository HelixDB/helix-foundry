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
	// Ends are the days each type's data ends, when the recording knows them; a type missing one ends on AskedOn.
	Ends     map[string]string `json:"ends,omitempty"`
	Measures []RecMeasure      `json:"measures"`
	// Published are the findings the run stored, as the API lists them (optional).
	Published []Published `json:"published,omitempty"`
	// Leads, Runs, Coverage and Variants are a hunt's record (optional).
	Leads    []Lead         `json:"leads,omitempty"`
	Runs     []RunLeads     `json:"runs,omitempty"`
	Coverage *HuntCoverage  `json:"coverage,omitempty"`
	Variants []VariantEntry `json:"variants,omitempty"`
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
	// FlipsVerified counts a decision's verified removal flips.
	FlipsVerified int `json:"flips_verified,omitempty"`
	// Series names an emerging finding's history series.
	Series string `json:"series,omitempty"`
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

// Replay runs the detectors over r's measures, as the worker's phase C does, and gates each signal. A type whose
// baseline was measured under another version or mapping is marked changed: the source-change guard.
func (r Recording) Replay() (Replay, error) {
	asked, err := findings.ParseDay(r.AskedOn)
	if err != nil {
		return Replay{}, fmt.Errorf("recording %s: asked_on: %w", r.Name, err)
	}
	cur := findings.LoadState{LoadID: r.LoadID, Rev: r.LoadRev}
	ends := map[string]findings.Day{}
	for t, d := range r.Ends {
		if ends[t], err = findings.ParseDay(d); err != nil {
			return Replay{}, fmt.Errorf("recording %s: ends %s: %w", r.Name, t, err)
		}
	}
	in := findings.DetectIn{
		Plan: findings.Plan{Ends: ends, Fills: map[string][]string{}},
		Cur:  map[string]findings.Measure{}, Base: map[string]findings.Measure{}, Open: map[string]bool{},
		Changed: map[string]bool{}, Unchecked: map[string]bool{},
	}
	run := findings.Run{LoadID: r.LoadID, VersionID: r.Version, State: cur, AskedOn: asked, Tests: 1,
		Answers: map[string]json.RawMessage{}, Stored: map[string]findings.Measure{}, History: map[string]json.RawMessage{},
		Goals: map[findings.GoalID]findings.Goal{}, Fills: map[string][]string{}, Syncs: map[string]findings.Day{}, Bulk: map[string][]findings.Day{},
		Dismissed: map[string]model.FindingDismissed{}, Priors: map[string]findings.Prior{}, Forbidden: findings.Forbidden{}}
	for _, m := range r.Measures {
		mAsked := asked
		if m.AskedOn != "" {
			if mAsked, err = findings.ParseDay(m.AskedOn); err != nil {
				return Replay{}, fmt.Errorf("measure %s: %w", m.Key, err)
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
			return Replay{}, fmt.Errorf("measure %s: %w", m.Key, err)
		}
		if m.Answer != nil {
			run.Answers[k] = m.Answer
		}
		if m.Base != nil {
			bAsked, err := findings.ParseDay(m.Base.AskedOn)
			if err != nil {
				return Replay{}, fmt.Errorf("measure %s base: %w", m.Key, err)
			}
			bm := findings.Measure{Key: m.Key, Identity: cm.Identity, Family: m.Family, Types: m.Types, Basis: m.Base.Basis, Read: m.Read,
				Outcome: findings.Answered{Answer: m.Base.Answer, Unfilled: m.Base.Unfilled}, State: recState(m.Base.LoadID, m.Base.LoadRev),
				VersionID: m.Base.VersionID, AskedOn: bAsked, TimeDep: m.Base.TimeDep}
			in.Base[m.Key] = bm
			run.Stored[k] = bm
			if m.Base.VersionID != version {
				for _, t := range m.Types {
					in.Changed[t] = true
				}
			}
		}
		if m.Family == model.FamilyFreshness {
			for _, t := range m.Types {
				if _, ok := ends[t]; !ok {
					ends[t] = asked
				}
			}
		}
	}
	if len(ends) > 0 {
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
	out := findings.Detect(in)
	run.Tests = out.Tests
	rep := Replay{Rec: r, Out: out}
	for _, s := range out.Signals {
		v := findings.Gate(s.Candidate(), run)
		o := Observed{Signal: s, Verdict: v, Key: s.Identities[0], Text: PlainText(s.Text)}
		if ver, ok := v.(findings.Verified); ok {
			o.Verified = true
			rep.Fingerprints = append(rep.Fingerprints, ver.Fingerprint)
		}
		rep.Observed = append(rep.Observed, o)
	}
	slices.Sort(rep.Fingerprints)
	return rep, nil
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
