package score

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// The recorder turns what a stack run left in MySQL into recordings. scripts/findings-record.sh dumps, at each phase
// the spec (tests/stack/findings-record.spec.ts) signals, the ontology's measures, findings, runs and goals as JSON
// lines; this file assembles them by the spec's index.json into backend/findings/testdata/{acme,vc}.

// Index is what the spec writes beside its phases: the recordings to make and the phases each is made from.
type Index struct {
	Fixture    string       `json:"fixture"`
	Recordings []IndexEntry `json:"recordings"`
}

// IndexEntry is one recording. The last of Phases is the state it records (its measures, findings, coverage); each
// phase's open leads make Runs. VariantsPhase, when set, is the phase whose goal row holds the hunter's variants,
// and Confirmed the planted variants the spec confirmed.
type IndexEntry struct {
	Name          string   `json:"name"`
	Phases        []string `json:"phases"`
	VariantsPhase string   `json:"variants_phase,omitempty"`
	Confirmed     []string `json:"confirmed,omitempty"`
}

type dumpMeasure struct {
	Key           string          `json:"key"`
	Identity      string          `json:"identity"`
	Family        string          `json:"family"`
	Basis         string          `json:"basis"`
	Read          json.RawMessage `json:"read"`
	Answer        json.RawMessage `json:"answer"`
	Failure       *string         `json:"failure"`
	Unfilled      sqlBool         `json:"unfilled"`
	TimeDep       sqlBool         `json:"time_dependent"`
	LoadID        string          `json:"load_id"`
	LoadRev       uint64          `json:"load_rev"`
	VersionID     string          `json:"version_id"`
	AskedOn       string          `json:"asked_on"`
	PrevBasis     *string         `json:"prev_basis"`
	PrevAnswer    json.RawMessage `json:"prev_answer"`
	PrevUnfilled  *sqlBool        `json:"prev_unfilled"`
	PrevTimeDep   *sqlBool        `json:"prev_time_dependent"`
	PrevLoadID    *string         `json:"prev_load_id"`
	PrevLoadRev   *uint64         `json:"prev_load_rev"`
	PrevVersionID *string         `json:"prev_version_id"`
	PrevAskedOn   *string         `json:"prev_asked_on"`
}

// sqlBool is a boolean as MySQL writes one into JSON_OBJECT: true, false, or the integer 1 or 0.
type sqlBool bool

func (b *sqlBool) UnmarshalJSON(raw []byte) error {
	switch string(raw) {
	case "true", "1":
		*b = true
	case "false", "0", "null":
		*b = false
	default:
		return fmt.Errorf("%s is not a boolean", raw)
	}
	return nil
}

type dumpFinding struct {
	Fingerprint string          `json:"fingerprint"`
	Kind        string          `json:"kind"`
	Family      string          `json:"family"`
	Origin      string          `json:"origin"`
	Challenge   string          `json:"challenge"`
	Status      string          `json:"status"`
	GoalID      *string         `json:"goal_id"`
	SubjectID   *string         `json:"subject_id"`
	Text        json.RawMessage `json:"text_json"`
	Body        json.RawMessage `json:"body_json"`
	Targets     json.RawMessage `json:"targets_json"`
	QuotedDocs  json.RawMessage `json:"quoted_docs"`
}

type dumpRun struct {
	ID       string          `json:"id"`
	LoadID   string          `json:"load_id"`
	LoadRev  uint64          `json:"load_rev"`
	Version  string          `json:"version_id"`
	AskedOn  string          `json:"asked_on"`
	Status   string          `json:"status"`
	Coverage json.RawMessage `json:"coverage"`
}

type dumpGoal struct {
	ID       string          `json:"id"`
	LastHunt json.RawMessage `json:"last_hunt"`
	Variants json.RawMessage `json:"variants_json"`
}

// Phase is one phase's dump.
type Phase struct {
	Measures []dumpMeasure
	Findings []dumpFinding
	Runs     []dumpRun
	Goals    []dumpGoal
}

func readLines[T any](path string) ([]T, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []T
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for n := 1; sc.Scan(); n++ {
		if len(bytes.TrimSpace(sc.Bytes())) == 0 {
			continue
		}
		var v T
		if err := json.Unmarshal(sc.Bytes(), &v); err != nil {
			return nil, fmt.Errorf("%s line %d: %w", path, n, err)
		}
		out = append(out, v)
	}
	return out, sc.Err()
}

// LoadPhase reads <dir>/<phase>.{measures,findings,runs,goals}.jsonl; a missing file is empty.
func LoadPhase(dir, phase string) (Phase, error) {
	var p Phase
	var err error
	if p.Measures, err = readLines[dumpMeasure](filepath.Join(dir, phase+".measures.jsonl")); err != nil {
		return p, err
	}
	if p.Findings, err = readLines[dumpFinding](filepath.Join(dir, phase+".findings.jsonl")); err != nil {
		return p, err
	}
	if p.Runs, err = readLines[dumpRun](filepath.Join(dir, phase+".runs.jsonl")); err != nil {
		return p, err
	}
	p.Goals, err = readLines[dumpGoal](filepath.Join(dir, phase+".goals.jsonl"))
	return p, err
}

// readTypes are the types a query read starts at and steps to: a measure row has no types column.
func readTypes(read json.RawMessage) []string {
	var r struct {
		Query struct {
			Start struct {
				Type string `json:"type"`
			} `json:"start"`
			Steps []struct {
				To string `json:"to"`
			} `json:"steps"`
		} `json:"query"`
	}
	if json.Unmarshal(read, &r) != nil {
		return nil
	}
	var out []string
	if r.Query.Start.Type != "" {
		out = append(out, r.Query.Start.Type)
	}
	for _, s := range r.Query.Steps {
		if s.To != "" && !slices.Contains(out, s.To) {
			out = append(out, s.To)
		}
	}
	return out
}

func plainSegments(raw json.RawMessage) string {
	var segs []struct {
		Text    string `json:"text"`
		Value   string `json:"value"`
		Display string `json:"display"`
	}
	if json.Unmarshal(raw, &segs) != nil {
		return ""
	}
	var b strings.Builder
	for _, s := range segs {
		b.WriteString(s.Text)
		b.WriteString(s.Value)
		b.WriteString(s.Display)
	}
	return b.String()
}

func (f dumpFinding) published() Published {
	p := Published{Fingerprint: f.Fingerprint, Kind: f.Kind, Family: f.Family, Origin: f.Origin, Challenge: f.Challenge, Status: f.Status, Text: plainSegments(f.Text)}
	if f.GoalID != nil {
		p.Goal = *f.GoalID
	}
	var targets []struct{ Label string }
	if json.Unmarshal(f.Targets, &targets) == nil {
		for _, t := range targets {
			p.Targets = append(p.Targets, t.Label)
		}
	}
	if f.Kind == "decision" {
		if body, err := findings.ParseBody(f.Body); err == nil {
			if d, ok := body.(findings.Decision); ok {
				for _, fl := range d.Flips {
					if _, removal := fl.(findings.RemovalFlip); removal {
						p.FlipsVerified++
					}
				}
			}
		}
	}
	if f.Kind == "emerging" {
		p.Series = p.Text
	}
	return p
}

// openLeads are a phase's leads that are not dismissed, by the identity they are about.
func (p Phase) openLeads() []string {
	var out []string
	for _, f := range p.Findings {
		if f.Kind == "lead" && f.Status != "dismissed" && f.SubjectID != nil {
			out = append(out, *f.SubjectID)
		}
	}
	sort.Strings(out)
	return out
}

// variantsOf reads a goal's variants_json: `[{"fingerprint", "why", "new", "samples":[{"id"}], "delta"?, "criteria", "state":{"k"}}]`.
// A variant with no `delta` is named from its criteria: the planted variants are told by what they add.
func variantsOf(g dumpGoal) []VariantEntry {
	var items []struct {
		Why      string          `json:"why"`
		New      int             `json:"new"`
		Delta    json.RawMessage `json:"delta"`
		Criteria json.RawMessage `json:"criteria"`
		Samples  []struct {
			ID string `json:"id"`
		} `json:"samples"`
		State struct {
			K string `json:"k"`
		} `json:"state"`
	}
	if json.Unmarshal(g.Variants, &items) != nil {
		var wrapped struct {
			Pending []json.RawMessage `json:"pending"`
		}
		if json.Unmarshal(g.Variants, &wrapped) != nil || json.Unmarshal(mustMarshal(wrapped.Pending), &items) != nil {
			return nil
		}
	}
	var out []VariantEntry
	for _, it := range items {
		e := VariantEntry{Why: it.Why, New: it.New, State: it.State.K, Delta: it.Delta}
		for _, s := range it.Samples {
			e.NewDomains = append(e.NewDomains, s.ID)
		}
		if len(e.Delta) == 0 {
			c := string(it.Criteria)
			switch {
			case strings.Contains(c, "Developer Tools"):
				e.Delta = json.RawMessage(`{"kind":"add_values","values":["Developer Tools"]}`)
			case strings.Contains(c, `"founded"`):
				e.Delta = json.RawMessage(`{"kind":"add_alternative","alternative":{"via":"founded"}}`)
			case strings.Contains(c, "crypto devtools"):
				e.Delta = json.RawMessage(`{"kind":"exclude_values","values":["crypto devtools"]}`)
			}
		}
		out = append(out, e)
	}
	return out
}

func mustMarshal(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

// Assemble makes the recordings of an index from the phase dumps of dir.
func Assemble(dir string, idx Index) (map[string]Recording, error) {
	out := map[string]Recording{}
	for _, e := range idx.Recordings {
		if len(e.Phases) == 0 {
			return nil, fmt.Errorf("recording %s has no phase", e.Name)
		}
		phases := make([]Phase, len(e.Phases))
		for i, name := range e.Phases {
			p, err := LoadPhase(dir, name)
			if err != nil {
				return nil, err
			}
			phases[i] = p
		}
		last := phases[len(phases)-1]
		rec := Recording{Name: e.Name, Ends: nil}
		if n := len(last.Runs); n > 0 {
			r := last.Runs[n-1]
			rec.AskedOn, rec.LoadID, rec.LoadRev, rec.Version = r.AskedOn, r.LoadID, r.LoadRev, r.Version
		}
		for _, m := range last.Measures {
			rm := RecMeasure{Key: m.Key, Family: model.FindingFamily(m.Family), Types: readTypes(m.Read), Basis: m.Basis, Read: m.Read, Answer: m.Answer,
				Unfilled: bool(m.Unfilled), TimeDep: bool(m.TimeDep), LoadID: m.LoadID, LoadRev: m.LoadRev, VersionID: m.VersionID, AskedOn: m.AskedOn}
			if m.Failure != nil {
				rm.Failure, rm.Answer = *m.Failure, nil
			}
			if m.PrevLoadID != nil && m.PrevBasis != nil && m.PrevAskedOn != nil && m.PrevLoadRev != nil && m.PrevVersionID != nil {
				rm.Base = &RecBase{Basis: *m.PrevBasis, Answer: m.PrevAnswer, LoadID: *m.PrevLoadID, LoadRev: *m.PrevLoadRev, VersionID: *m.PrevVersionID, AskedOn: *m.PrevAskedOn}
				if m.PrevUnfilled != nil {
					rm.Base.Unfilled = bool(*m.PrevUnfilled)
				}
				if m.PrevTimeDep != nil {
					rm.Base.TimeDep = bool(*m.PrevTimeDep)
				}
			}
			rec.Measures = append(rec.Measures, rm)
		}
		sort.Slice(rec.Measures, func(i, j int) bool { return rec.Measures[i].Key < rec.Measures[j].Key })
		for _, f := range last.Findings {
			rec.Published = append(rec.Published, f.published())
			if f.Kind == "lead" && f.Status != "dismissed" && f.SubjectID != nil {
				rec.Leads = append(rec.Leads, Lead{Domain: *f.SubjectID, Status: f.Status, CitesQuote: len(f.QuotedDocs) > 2})
			}
		}
		sort.Slice(rec.Published, func(i, j int) bool { return rec.Published[i].Fingerprint < rec.Published[j].Fingerprint })
		sort.Slice(rec.Leads, func(i, j int) bool { return rec.Leads[i].Domain < rec.Leads[j].Domain })
		if len(e.Phases) > 1 {
			for _, p := range phases {
				rec.Runs = append(rec.Runs, RunLeads{Leads: p.openLeads()})
			}
		}
		for _, g := range last.Goals {
			var lh struct {
				SuccessCoverage float64 `json:"success_coverage"`
				Reached         uint32  `json:"reached"`
				Of              uint32  `json:"of"`
			}
			if json.Unmarshal(g.LastHunt, &lh) == nil && len(g.LastHunt) > 2 {
				rec.Coverage = &HuntCoverage{SuccessCoverage: lh.SuccessCoverage, Reached: lh.Reached, Of: lh.Of}
			}
		}
		if e.VariantsPhase != "" {
			vp, err := LoadPhase(dir, e.VariantsPhase)
			if err != nil {
				return nil, err
			}
			for _, g := range vp.Goals {
				rec.Variants = append(rec.Variants, variantsOf(g)...)
			}
			for i := range rec.Variants {
				if id := VariantID(rec.Variants[i]); id != "" && slices.Contains(e.Confirmed, id) {
					rec.Variants[i].State = "confirmed"
				}
			}
		}
		out[e.Name] = canon(rec)
	}
	return out, nil
}

// canon gives a recording's loads and versions stable names (ids and revs differ on every stack run), by the order
// the loads were made in, so a recording made again from the same data is the same file. Nothing else is touched.
func canon(r Recording) Recording {
	type load struct {
		id  string
		rev uint64
	}
	var loads []load
	seen := map[string]bool{}
	add := func(id string, rev uint64) {
		if id != "" && !seen[id] {
			seen[id] = true
			loads = append(loads, load{id, rev})
		}
	}
	add(r.LoadID, r.LoadRev)
	for _, m := range r.Measures {
		add(m.LoadID, m.LoadRev)
		if m.Base != nil {
			add(m.Base.LoadID, m.Base.LoadRev)
		}
	}
	sort.SliceStable(loads, func(i, j int) bool { return loads[i].rev < loads[j].rev })
	loadName := map[string]string{}
	for i, l := range loads {
		loadName[l.id] = fmt.Sprintf("load-%d", i+1)
	}
	versions := map[string]string{}
	version := func(id string) string {
		if id == "" {
			return ""
		}
		if _, ok := versions[id]; !ok {
			versions[id] = fmt.Sprintf("version-%d", len(versions)+1)
		}
		return versions[id]
	}
	// versions are named by the first load that used them
	for _, m := range r.Measures {
		if m.Base != nil && m.Base.LoadRev < m.LoadRev {
			version(m.Base.VersionID)
		}
	}
	version(r.Version)
	rev := func(id string) uint64 {
		n, _ := strconv.ParseUint(strings.TrimPrefix(loadName[id], "load-"), 10, 64)
		return n
	}
	r.LoadRev, r.LoadID, r.Version = rev(r.LoadID), loadName[r.LoadID], version(r.Version)
	for i := range r.Measures {
		m := &r.Measures[i]
		m.LoadRev, m.LoadID, m.VersionID = rev(m.LoadID), loadName[m.LoadID], version(m.VersionID)
		if m.Base != nil {
			m.Base.LoadRev, m.Base.LoadID, m.Base.VersionID = rev(m.Base.LoadID), loadName[m.Base.LoadID], version(m.Base.VersionID)
		}
	}
	return r
}

// Write writes the recordings of a fixture to dir as indented JSON, one file each, and reports the names whose
// content differs from what was there. With check it writes nothing: a recording recorded again is the same file
// when the run was the same, so a difference is a stale recording.
func Write(dir string, recs map[string]Recording, check bool) (changed []string, err error) {
	if !check {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
	}
	for name, r := range recs {
		doc, err := json.MarshalIndent(r, "", " ")
		if err != nil {
			return nil, err
		}
		doc = append(doc, '\n')
		path := filepath.Join(dir, name+".json")
		if old, err := os.ReadFile(path); err != nil || !bytes.Equal(old, doc) {
			changed = append(changed, name)
		}
		if !check {
			if err := os.WriteFile(path, doc, 0o644); err != nil {
				return nil, err
			}
		}
	}
	sort.Strings(changed)
	return changed, nil
}

// LoadIndex reads <dir>/index.json.
func LoadIndex(dir string) (Index, error) {
	var idx Index
	raw, err := os.ReadFile(filepath.Join(dir, "index.json"))
	if err != nil {
		return idx, err
	}
	return idx, json.Unmarshal(raw, &idx)
}
