package score

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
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
	// Unconfirmed says, for each planted variant the recorder did not confirm, why not.
	Unconfirmed Unconfirmed `json:"unconfirmed,omitempty"`
}

// Reason is why a planted variant was not confirmed, as the recorder knew it from the hunter's stored attempts and the
// confirm call. Closed: no model text is ever kept in it.
type Reason string

const (
	// NotProposed: no pending variant and no hunter attempt carried the planted change.
	NotProposed Reason = "not_proposed"
	// RefusedForRoom: code refused the hunter's attempt (or the confirm call) because the criteria had no room for it.
	RefusedForRoom Reason = "refused_for_room"
	// Refused: code refused every attempt for another reason (adds nothing, idle value, a delta that does not read).
	Refused Reason = "refused"
	// Undecided: the variant is still pending, neither confirmed nor refused.
	Undecided Reason = "pending"
	// NotTold: a recording made before the recorder said why.
	NotTold Reason = "not_told"
)

// Unconfirmed is the reason of each planted variant ("V6", "V7") that was not confirmed.
type Unconfirmed map[string]Reason

// UnmarshalJSON reads {"V6": "<reason>"}; a value outside the closed set is an error. A bare list of ids, as the
// recorder wrote before it said why, reads as NotTold.
func (u *Unconfirmed) UnmarshalJSON(raw []byte) error {
	var ids []string
	if json.Unmarshal(raw, &ids) == nil {
		*u = Unconfirmed{}
		for _, id := range ids {
			(*u)[id] = NotTold
		}
		return nil
	}
	var m map[string]Reason
	if err := json.Unmarshal(raw, &m); err != nil {
		return err
	}
	for id, r := range m {
		switch r {
		case NotProposed, RefusedForRoom, Refused, Undecided, NotTold:
		default:
			return fmt.Errorf("planted variant %s is unconfirmed for %q, which is no reason of the closed set", id, r)
		}
	}
	*u = m
	return nil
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
	// Identities are the signals' identities a detector finding rests on (the column the worker keeps them in).
	Identities json.RawMessage `json:"identities"`
	// Proof is the stored proof of an open detector change (null for any other finding): the baseline it recorded. The
	// dump holds the stored text as a JSON string, which keeps every float as the worker wrote it (a proof's operands
	// are compared with its answers to the digit); a proof dumped as a JSON object is read as it stands.
	Proof json.RawMessage `json:"proof"`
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
	// Criteria and CriteriaRev are the hunt's stored criteria and their revision at the phase.
	Criteria    json.RawMessage `json:"criteria"`
	CriteriaRev uint32          `json:"criteria_rev"`
}

// dumpVersion is a version's definition: what the engine plans the catalogue from.
type dumpVersion struct {
	ID           string `json:"id"`
	OntologyTOML string `json:"ontology_toml"`
	MappingsTOML string `json:"mappings_toml"`
}

// dumpLoad is a load of the ontology and what its generation names: `input` is the generation's input, whose
// `tables` the load reads; Marked says the load has its access marker.
type dumpLoad struct {
	ID        string          `json:"id"`
	VersionID string          `json:"version_id"`
	Input     json.RawMessage `json:"input"`
	Marked    sqlBool         `json:"marked"`
	Enriched  sqlBool         `json:"enriched"`
}

// dumpSource is the snapshot of a table a load holds; SyncedAt is empty for one that never synced.
type dumpSource struct {
	LoadID      string  `json:"load_id"`
	ConnectorID string  `json:"connector_id"`
	Table       string  `json:"table"`
	SyncedAt    *string `json:"synced_at"`
}

// dumpSet is a document set a load holds documents of.
type dumpSet struct {
	LoadID string `json:"load_id"`
	SetID  string `json:"set_id"`
}

// Phase is one phase's dump.
type Phase struct {
	Measures []dumpMeasure
	Findings []dumpFinding
	Runs     []dumpRun
	Goals    []dumpGoal
	Versions []dumpVersion
	Loads    []dumpLoad
	Sources  []dumpSource
	Sets     []dumpSet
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
	if p.Goals, err = readLines[dumpGoal](filepath.Join(dir, phase+".goals.jsonl")); err != nil {
		return p, err
	}
	if p.Versions, err = readLines[dumpVersion](filepath.Join(dir, phase+".versions.jsonl")); err != nil {
		return p, err
	}
	if p.Loads, err = readLines[dumpLoad](filepath.Join(dir, phase+".loads.jsonl")); err != nil {
		return p, err
	}
	if p.Sources, err = readLines[dumpSource](filepath.Join(dir, phase+".sources.jsonl")); err != nil {
		return p, err
	}
	p.Sets, err = readLines[dumpSet](filepath.Join(dir, phase+".sets.jsonl"))
	return p, err
}

// PlanVersion is what a version's catalogue is planned from.
type PlanVersion struct{ OntologyTOML, MappingsTOML string }

// PlanReader asks the engine for the catalogue of a version as of a day (YYYY-MM-DD), given the day each table's
// source last synced, by source id: the answer of the `measures` read, as the worker's phase B asks it.
type PlanReader func(v PlanVersion, asked string, syncs map[string]string) (json.RawMessage, error)

// attachInputs gives rec the plan answer and the inputs of the loads it was measured over, from the dumped versions,
// loads and sources of the ontology (last: the last phase's, and what earlier phases held of loads since removed), and
// names every table's source src_<table> (the ids hash the connector's id, which differs on every stack run) so that
// a recording made again is the same file.
func attachInputs(rec *Recording, last Phase, plan PlanReader) error {
	versions := map[string]dumpVersion{}
	for _, v := range last.Versions {
		versions[v.ID] = v
	}
	loads := map[string]dumpLoad{}
	for _, l := range last.Loads {
		loads[l.ID] = l
	}
	names := map[string]string{} // the engine's source id of a table to src_<table>
	real := func(connector, table string) string {
		id := ontologyagent.TableSourceID(connector, table)
		names[id] = "src_" + table
		return id
	}
	tablesOf := map[string][]string{}
	for _, l := range last.Loads {
		var input struct {
			Tables []struct {
				ConnectorID string `json:"connector_id"`
				Table       string `json:"table"`
			} `json:"tables"`
		}
		if len(l.Input) > 0 && string(l.Input) != "null" {
			if err := json.Unmarshal(l.Input, &input); err != nil {
				return fmt.Errorf("load %s: generation input: %w", l.ID, err)
			}
		}
		for _, t := range input.Tables {
			tablesOf[l.ID] = append(tablesOf[l.ID], real(t.ConnectorID, t.Table))
		}
	}
	syncedOf := map[string][]string{}
	syncDay := map[string]map[string]string{}
	for _, src := range last.Sources {
		id := real(src.ConnectorID, src.Table)
		if src.SyncedAt == nil || *src.SyncedAt == "" || *src.SyncedAt == "NULL" {
			continue
		}
		syncedOf[src.LoadID] = append(syncedOf[src.LoadID], id)
		if syncDay[src.LoadID] == nil {
			syncDay[src.LoadID] = map[string]string{}
		}
		syncDay[src.LoadID][id] = (*src.SyncedAt)[:min(10, len(*src.SyncedAt))]
	}
	setIDs := map[string]bool{}
	for _, s := range last.Sets {
		setIDs[s.SetID] = true
	}
	setNames := map[string]string{}
	for i, id := range slices.Sorted(maps.Keys(setIDs)) {
		setNames[id] = fmt.Sprintf("set-%d", i+1)
	}
	setsOf := map[string][]string{}
	for _, s := range last.Sets {
		setsOf[s.LoadID] = append(setsOf[s.LoadID], setNames[s.SetID])
	}
	named := func(ids []string) []string {
		var out []string
		for _, id := range ids {
			out = append(out, cmpOr(names[id], id))
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	rec.Loads = map[string]RecLoad{}
	add := func(id string) {
		if l, ok := loads[id]; ok && id != "" {
			sets := slices.Clone(setsOf[id])
			slices.Sort(sets)
			rec.Loads[id] = RecLoad{Version: l.VersionID, Tables: named(tablesOf[id]), Synced: named(syncedOf[id]), Sets: slices.Compact(sets),
				Enriched: bool(l.Enriched), Unknown: !bool(l.Marked) || len(l.Input) == 0 || string(l.Input) == "null"}
		}
	}
	add(rec.LoadID)
	for _, m := range rec.Measures {
		add(m.LoadID)
		if m.Base != nil {
			add(m.Base.LoadID)
		}
	}
	for _, e := range rec.Earlier {
		add(e.LoadID)
		for _, m := range e.Measures {
			add(m.LoadID)
			if m.Base != nil {
				add(m.Base.LoadID)
			}
		}
	}
	// the catalogue of each run: the version its load was read under, the day it asked and the snapshots its load held
	planOf := func(loadID, asked string) (json.RawMessage, error) {
		l, ok := loads[loadID]
		v, haveV := versions[l.VersionID]
		if !ok || !haveV {
			return nil, fmt.Errorf("recording %s: the dump has no load %s or its version", rec.Name, loadID)
		}
		answer, err := plan(PlanVersion{OntologyTOML: v.OntologyTOML, MappingsTOML: v.MappingsTOML}, asked, syncDay[loadID])
		if err != nil {
			return nil, fmt.Errorf("recording %s: %w", rec.Name, err)
		}
		return answer, nil
	}
	if plan != nil && rec.LoadID != "" {
		answer, err := planOf(rec.LoadID, rec.AskedOn)
		if err != nil {
			return err
		}
		rec.Plan = answer
		for i := range rec.Earlier {
			if rec.Earlier[i].Plan, err = planOf(rec.Earlier[i].LoadID, rec.Earlier[i].AskedOn); err != nil {
				return err
			}
		}
	}
	// every source id the recording holds, in the plan, the keys and the reads, by its table's name
	doc, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	var pairs []string
	for _, id := range slices.Sorted(maps.Keys(names)) {
		pairs = append(pairs, id, names[id])
	}
	doc = []byte(strings.NewReplacer(pairs...).Replace(string(doc)))
	var renamed Recording
	if err := json.Unmarshal(doc, &renamed); err != nil {
		return err
	}
	sort.Slice(renamed.Measures, func(i, j int) bool { return renamed.Measures[i].Key < renamed.Measures[j].Key })
	if renamed.Plan, err = sortedSources(renamed.Plan); err != nil {
		return fmt.Errorf("recording %s: plan: %w", rec.Name, err)
	}
	for i := range renamed.Earlier {
		e := &renamed.Earlier[i]
		if e.Plan, err = sortedSources(e.Plan); err != nil {
			return fmt.Errorf("recording %s: run %d: plan: %w", rec.Name, i+1, err)
		}
		// a run planned as the recording is holds no copy of it
		if bytes.Equal(e.Plan, renamed.Plan) {
			e.Plan = nil
		}
	}
	*rec = renamed
	return nil
}

// sortedSources sorts the plan's source lists (each measure's `sources` and each type's `fills`) by name, and puts the
// source-gap measures in key order within their own slots: the engine lists a type's sources, and so the pairs of
// its source gaps, in the order of their ids, which hash the connector's id and so differ on every stack run, and
// the order means nothing (a lead's "no Deal recorded in a or b" is the one place it shows).
func sortedSources(plan json.RawMessage) (json.RawMessage, error) {
	if len(plan) == 0 || string(plan) == "null" {
		return plan, nil
	}
	dec := json.NewDecoder(bytes.NewReader(plan))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	sortAll := func(v any) {
		if list, ok := v.([]any); ok {
			sort.Slice(list, func(i, j int) bool { a, _ := list[i].(string); b, _ := list[j].(string); return a < b })
		}
	}
	if ms, ok := doc["measures"].([]any); ok {
		var gaps []int // the slots of the source-gap measures: the engine lists a table's pairs in source-id order too
		for i, m := range ms {
			if m, ok := m.(map[string]any); ok {
				sortAll(m["sources"])
				if m["family"] == "source_gap" {
					gaps = append(gaps, i)
				}
			}
		}
		// the other measures keep the engine's order, which is its cost order and which the run's selection reads
		keyOf := func(m any) string { k, _ := m.(map[string]any)["measure_key"].(string); return k }
		gapMeasures := make([]any, len(gaps))
		for i, at := range gaps {
			gapMeasures[i] = ms[at]
		}
		sort.Slice(gapMeasures, func(i, j int) bool { return keyOf(gapMeasures[i]) < keyOf(gapMeasures[j]) })
		for i, at := range gaps {
			ms[at] = gapMeasures[i]
		}
	}
	if fills, ok := doc["fills"].(map[string]any); ok {
		for _, list := range fills {
			sortAll(list)
		}
	}
	return json.Marshal(doc)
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
					if r, removal := fl.(findings.RemovalFlip); removal {
						p.FlipsVerified++
						if !slices.Contains(p.FlipPreds, r.Pred) {
							p.FlipPreds = append(p.FlipPreds, r.Pred)
						}
					}
				}
				p.ExplainPreds = explainedBy(d, f.Proof)
			}
		}
	}
	if f.Kind == "emerging" {
		p.Series = p.Text
	}
	if f.Origin == "detector" {
		_ = json.Unmarshal(f.Identities, &p.Identities) // none for a finding the dump has no identities of
	}
	if f.Family == "hunt" && f.Kind == "insight" && len(f.Proof) > 0 && string(f.Proof) != "null" {
		p.Proof = f.Proof
		var stored string
		if f.Proof[0] == '"' && json.Unmarshal(f.Proof, &stored) == nil {
			p.Proof = json.RawMessage(stored)
		}
	}
	return p
}

// explainedBy are the predicates the explain reads behind the Holds claims a decision rests on prove, from the stored
// proof (a JSON string, or an object): none when the proof is absent or does not parse.
func explainedBy(d findings.Decision, stored json.RawMessage) []string {
	if len(stored) == 0 || string(stored) == "null" {
		return nil
	}
	text := []byte(stored)
	if stored[0] == '"' {
		var s string
		if json.Unmarshal(stored, &s) != nil {
			return nil
		}
		text = []byte(s)
	}
	proof, err := findings.ParseProof(text)
	if err != nil {
		return nil
	}
	var preds []string
	for _, id := range d.RestsOn {
		if c, ok := proof.ClaimByID(id); !ok {
			continue
		} else if _, holds := c.(findings.Holds); !holds {
			continue
		}
		i := slices.IndexFunc(proof.Why, func(w findings.WhyChain) bool { return w.Claim == id })
		if i < 0 {
			continue
		}
		ev, ok := proof.EvidenceByID(proof.Why[i].Evidence)
		if !ok {
			continue
		}
		// the step at an explain answer's root is the predicate it proves (swarm's explainPred)
		var a struct {
			Kind  string `json:"kind"`
			Root  *int   `json:"root"`
			Steps []struct {
				Pred string `json:"pred"`
			} `json:"steps"`
		}
		if json.Unmarshal(ev.Answer, &a) != nil || a.Kind != "explain" || a.Root == nil || *a.Root < 0 || *a.Root >= len(a.Steps) {
			continue
		}
		if pred := a.Steps[*a.Root].Pred; pred != "" && !slices.Contains(preds, pred) {
			preds = append(preds, pred)
		}
	}
	return preds
}

// leadIdentity is the identity a lead is about: the value of the goal's identifier prop (a domain) that the lead's own
// body carries, the product's lead identity. The subject_id column is the engine's entity id (sC-00191), not it.
func (f dumpFinding) leadIdentity() (string, error) {
	body, err := findings.ParseBody(f.Body)
	if err != nil {
		return "", fmt.Errorf("lead %s: body: %w", f.Fingerprint, err)
	}
	lead, ok := body.(findings.Lead)
	if !ok || lead.Identity == "" {
		return "", fmt.Errorf("lead %s: its body carries no identity", f.Fingerprint)
	}
	return lead.Identity, nil
}

// openLeads are a phase's leads that are not dismissed, by the identity they are about.
func (p Phase) openLeads() ([]string, error) {
	var out []string
	for _, f := range p.Findings {
		if f.Kind != "lead" || f.Status == "dismissed" {
			continue
		}
		id, err := f.leadIdentity()
		if err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	sort.Strings(out)
	return out, nil
}

// variantItem is a variant of a goal's variants_json: `[{"fingerprint", "why", "new", "samples":[{"id", "name"}], "delta"?,
// "criteria", "state":{"k"}}]`, or the same list as `{"pending": [...]}`.
type variantItem struct {
	Fingerprint string          `json:"fingerprint"`
	Why         string          `json:"why"`
	New         int             `json:"new"`
	Delta       json.RawMessage `json:"delta"`
	Criteria    json.RawMessage `json:"criteria"`
	Samples     []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"samples"`
	State struct {
		K string `json:"k"`
	} `json:"state"`
}

// huntPhase reads a phase's hunt goal (the last of them, as the recording's own coverage always was): the criteria it
// ran under and the coverage its last pass published. False when the phase holds no hunt goal.
func huntPhase(name string, goals []dumpGoal) (HuntPhase, bool) {
	var out HuntPhase
	for _, g := range goals {
		out = HuntPhase{Phase: name, Rev: g.CriteriaRev}
		var lh struct {
			SuccessCoverage float64 `json:"success_coverage"`
			Reached         uint32  `json:"reached"`
			Of              uint32  `json:"of"`
			MissTests       uint32  `json:"miss_tests"`
		}
		if json.Unmarshal(g.LastHunt, &lh) == nil && len(g.LastHunt) > 2 {
			out.Coverage = &HuntCoverage{SuccessCoverage: lh.SuccessCoverage, Reached: lh.Reached, Of: lh.Of, MissTests: lh.MissTests}
		}
		out.Sector, out.Path = criteriaShape(g.Criteria)
	}
	return out, out.Phase != ""
}

// huntOrMissing is the hunt of a phase, or, for a phase whose dump holds no hunt goal row, an entry saying so: every phase
// of a recording is compared, none is left out.
func huntOrMissing(h HuntPhase, ok bool, phase string) HuntPhase {
	if ok {
		return h
	}
	return HuntPhase{Phase: phase, NoHunt: true}
}

// criteriaShape reads what the planted variants change out of a hunt's stored criteria: the conditions on the thesis
// sector ("<op> <value>", sorted, once each) in its Match criteria, and whether an alternative's anchor walks `founded`.
func criteriaShape(raw json.RawMessage) (sector []string, path bool) {
	type query struct {
		Start struct {
			Where []struct {
				Op, Prop string
				Value    json.RawMessage
			}
		}
		Steps []struct{ Via string }
	}
	var c struct {
		Match []struct{ Any []query }
		Alts  []struct {
			Anchor map[string]struct{ Any []query }
		} `json:"alternatives"`
	}
	if json.Unmarshal(raw, &c) != nil {
		return nil, false
	}
	for _, m := range c.Match {
		for _, q := range m.Any {
			for _, w := range q.Start.Where {
				if w.Prop == "sector" {
					v := string(w.Value)
					var str string
					if json.Unmarshal(w.Value, &str) == nil {
						v = str
					}
					sector = append(sector, w.Op+" "+v)
				}
			}
		}
	}
	for _, a := range c.Alts {
		for _, anchor := range a.Anchor {
			for _, q := range anchor.Any {
				for _, st := range q.Steps {
					path = path || st.Via == "founded"
				}
			}
		}
	}
	sort.Strings(sector)
	return slices.Compact(sector), path
}

func variantItems(g dumpGoal) []variantItem {
	var items []variantItem
	if json.Unmarshal(g.Variants, &items) != nil {
		var wrapped struct {
			Pending []json.RawMessage `json:"pending"`
		}
		if json.Unmarshal(g.Variants, &wrapped) != nil || json.Unmarshal(mustMarshal(wrapped.Pending), &items) != nil {
			return nil
		}
	}
	return items
}

// variantsOf reads a goal's variants_json. A variant with no `delta` is named from its criteria: the planted variants are
// told by what they add. A sample is an entity of the dry run, named by the engine's id (sC-00008), which is not the
// domain the planted intent is a set of: domainOf says which domain each entity id is, from the leads the recording's
// phases hold (a lead's subject_id column and the identity its body carries), and a sample with no lead keeps its id and
// its name, which the scorer reads against the generator's names. firstRun says the run a variant was first pending in.
func variantsOf(g dumpGoal, domainOf map[string]string, firstRun map[string]int) []VariantEntry {
	var out []VariantEntry
	for _, it := range variantItems(g) {
		e := VariantEntry{Why: it.Why, New: it.New, State: it.State.K, Delta: it.Delta, Run: firstRun[it.Fingerprint]}
		for _, s := range it.Samples {
			e.NewDomains = append(e.NewDomains, cmpOr(domainOf[s.ID], s.ID))
			e.NewNames = append(e.NewNames, s.Name)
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

// leadDomains are the domains of the entities the leads of phases are about, by the engine's entity id.
func leadDomains(phases ...Phase) map[string]string {
	out := map[string]string{}
	for _, p := range phases {
		for _, f := range p.Findings {
			if f.Kind != "lead" || f.SubjectID == nil {
				continue
			}
			if id, err := f.leadIdentity(); err == nil {
				out[*f.SubjectID] = id
			}
		}
	}
	return out
}

func mustMarshal(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

// holdRecorded gives each measure an open change finding recorded its evidence on that recorded answer as its base, as
// the worker holds the finding against it (findings.RecordedBaselines): the dump keeps only the newest base of a key,
// which a re-load of the same data has long moved on to, so the replay would lose the change as the data stands.
func holdRecorded(rec *Recording, fs []dumpFinding) error {
	var open []findings.Stored
	for _, f := range fs {
		if f.Kind != "change" || f.Origin != "detector" || len(f.Proof) == 0 || string(f.Proof) == "null" {
			continue
		}
		var status model.FindingStatus
		switch f.Status {
		case "new":
			status = model.FindingNew{}
		case "acknowledged":
			status = model.FindingAcknowledged{}
		case "accepted":
			status = model.FindingAccepted{}
		default:
			continue
		}
		text := f.Proof
		if text[0] == '"' {
			var stored string
			if err := json.Unmarshal(f.Proof, &stored); err != nil {
				return fmt.Errorf("finding %s: %w", f.Fingerprint, err)
			}
			text = json.RawMessage(stored)
		}
		proof, err := findings.ParseProof(text)
		if err != nil {
			return fmt.Errorf("finding %s: %w", f.Fingerprint, err)
		}
		open = append(open, findings.Stored{Fingerprint: f.Fingerprint, Kind: model.FindingChange, Origin: model.OriginDetector, Status: status, Proof: proof})
	}
	now := make(map[string]findings.Measure, len(rec.Measures))
	for _, m := range rec.Measures {
		now[m.Key] = findings.Measure{Key: m.Key, Read: m.Read}
	}
	held := findings.RecordedBaselines(open, now)
	for i, m := range rec.Measures {
		b, ok := held[m.Key]
		if !ok {
			continue
		}
		a, _ := b.Answer()
		rec.Measures[i].Base = &RecBase{Basis: m.Basis, Answer: a.Answer, Unfilled: a.Unfilled, TimeDep: m.TimeDep, LoadID: b.State.LoadID, LoadRev: b.State.Rev,
			VersionID: b.VersionID, AskedOn: b.AskedOn.String()}
	}
	return nil
}

// recMeasures are the recorded measures of a phase's dump; with a load id, only those read on that load.
func recMeasures(ms []dumpMeasure, loadID string) []RecMeasure {
	var out []RecMeasure
	for _, m := range ms {
		if loadID != "" && m.LoadID != loadID {
			continue
		}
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
		out = append(out, rm)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// Assemble makes the recordings of an index from the phase dumps of dir. With a plan reader each also holds the
// engine's catalogue of its last load; without one, or in a dump that has no loads, it holds none.
func Assemble(dir string, idx Index, plan PlanReader) (map[string]Recording, error) {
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
		for id := range e.Unconfirmed {
			if slices.Contains(e.Confirmed, id) {
				return nil, fmt.Errorf("recording %s: variant %s is both confirmed and unconfirmed", e.Name, id)
			}
		}
		rec.Unconfirmed = maps.Clone(e.Unconfirmed)
		if n := len(last.Runs); n > 0 {
			r := last.Runs[n-1]
			rec.AskedOn, rec.LoadID, rec.LoadRev, rec.Version = r.AskedOn, r.LoadID, r.LoadRev, r.Version
		}
		rec.Measures = recMeasures(last.Measures, "")
		if err := holdRecorded(&rec, last.Findings); err != nil {
			return nil, fmt.Errorf("recording %s: %w", e.Name, err)
		}
		for _, f := range last.Findings {
			rec.Published = append(rec.Published, f.published())
			if f.Kind == "lead" && f.Status != "dismissed" {
				id, err := f.leadIdentity()
				if err != nil {
					return nil, fmt.Errorf("recording %s: %w", e.Name, err)
				}
				rec.Leads = append(rec.Leads, Lead{Domain: id, Status: f.Status, CitesQuote: len(f.QuotedDocs) > 2})
			}
		}
		sort.Slice(rec.Published, func(i, j int) bool { return rec.Published[i].Fingerprint < rec.Published[j].Fingerprint })
		sort.Slice(rec.Leads, func(i, j int) bool { return rec.Leads[i].Domain < rec.Leads[j].Domain })
		if len(e.Phases) > 1 {
			for i, p := range phases {
				open, err := p.openLeads()
				if err != nil {
					return nil, fmt.Errorf("recording %s: %w", e.Name, err)
				}
				rec.Runs = append(rec.Runs, RunLeads{Leads: open})
				if n := len(p.Runs); i < len(phases)-1 && n > 0 {
					run := p.Runs[n-1]
					rec.Earlier = append(rec.Earlier, RecRun{LoadID: run.LoadID, LoadRev: run.LoadRev, AskedOn: run.AskedOn, Version: run.Version,
						Measures: recMeasures(p.Measures, run.LoadID)})
				}
			}
		}
		for i, p := range phases {
			h, ok := huntPhase(e.Phases[i], p.Goals)
			rec.HuntPhases = append(rec.HuntPhases, huntOrMissing(h, ok, e.Phases[i]))
		}
		if h, ok := huntPhase(e.Phases[len(phases)-1], last.Goals); ok {
			rec.Coverage = h.Coverage
		}
		if e.VariantsPhase != "" {
			vp, err := LoadPhase(dir, e.VariantsPhase)
			if err != nil {
				return nil, err
			}
			h, ok := huntPhase(e.VariantsPhase, vp.Goals)
			rec.HuntPhases = append(rec.HuntPhases, huntOrMissing(h, ok, e.VariantsPhase))
			// the run a variant was first pending in: the first phase whose goal row lists it (a variant only the variants
			// phase lists was proposed after the last)
			firstRun := map[string]int{}
			for i, p := range phases {
				for _, g := range p.Goals {
					for _, it := range variantItems(g) {
						if firstRun[it.Fingerprint] == 0 {
							firstRun[it.Fingerprint] = i + 1
						}
					}
				}
			}
			for _, g := range vp.Goals {
				for _, it := range variantItems(g) {
					if firstRun[it.Fingerprint] == 0 {
						firstRun[it.Fingerprint] = len(phases) + 1
					}
				}
			}
			domainOf := leadDomains(append(slices.Clone(phases), vp)...)
			for _, g := range vp.Goals {
				rec.Variants = append(rec.Variants, variantsOf(g, domainOf, firstRun)...)
			}
			for i := range rec.Variants {
				if id := VariantID(rec.Variants[i]); id != "" && slices.Contains(e.Confirmed, id) {
					rec.Variants[i].State = "confirmed"
				}
			}
		}
		if len(last.Loads) > 0 {
			// an ontology retains its newest loads only (foundry.graph.retain_loads), so a recording of more loads than
			// that has runs on loads the last phase's dump no longer holds: each is read from the last phase that held it
			inputs := Phase{Versions: slices.Clone(last.Versions), Loads: slices.Clone(last.Loads), Sources: slices.Clone(last.Sources), Sets: slices.Clone(last.Sets)}
			heldLoads, heldVersions := map[string]bool{}, map[string]bool{}
			for _, l := range inputs.Loads {
				heldLoads[l.ID] = true
			}
			for _, v := range inputs.Versions {
				heldVersions[v.ID] = true
			}
			for _, p := range slices.Backward(phases[:len(phases)-1]) {
				gone := map[string]bool{}
				for _, l := range p.Loads {
					if !heldLoads[l.ID] {
						heldLoads[l.ID], gone[l.ID] = true, true
						inputs.Loads = append(inputs.Loads, l)
					}
				}
				for _, src := range p.Sources {
					if gone[src.LoadID] {
						inputs.Sources = append(inputs.Sources, src)
					}
				}
				for _, set := range p.Sets {
					if gone[set.LoadID] {
						inputs.Sets = append(inputs.Sets, set)
					}
				}
				for _, v := range p.Versions {
					if !heldVersions[v.ID] {
						heldVersions[v.ID] = true
						inputs.Versions = append(inputs.Versions, v)
					}
				}
			}
			if err := attachInputs(&rec, inputs, plan); err != nil {
				return nil, err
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
	for _, e := range r.Earlier {
		add(e.LoadID, e.LoadRev)
		for _, m := range e.Measures {
			add(m.LoadID, m.LoadRev)
			if m.Base != nil {
				add(m.Base.LoadID, m.Base.LoadRev)
			}
		}
	}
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
	if r.Loads != nil {
		named := map[string]RecLoad{}
		for _, ld := range loads { // in the order of the loads, so a version first named here is named alike every time
			if l, ok := r.Loads[ld.id]; ok {
				l.Version = version(l.Version)
				named[loadName[ld.id]] = l
			}
		}
		r.Loads = named
	}
	name := func(ms []RecMeasure) {
		for i := range ms {
			m := &ms[i]
			m.LoadRev, m.LoadID, m.VersionID = rev(m.LoadID), loadName[m.LoadID], version(m.VersionID)
			if m.Base != nil {
				m.Base.LoadRev, m.Base.LoadID, m.Base.VersionID = rev(m.Base.LoadID), loadName[m.Base.LoadID], version(m.Base.VersionID)
			}
		}
	}
	name(r.Measures)
	for i := range r.Earlier {
		e := &r.Earlier[i]
		e.LoadRev, e.LoadID, e.Version = rev(e.LoadID), loadName[e.LoadID], version(e.Version)
		name(e.Measures)
	}
	return r
}

// Write writes the recordings of a fixture to dir as indented JSON, one file each, and reports the names whose
// content differs from what was there. With check it writes nothing: a recording recorded again is the same file
// when the run was the same, so a difference is a stale recording. The check leaves out the bases and fingerprints
// the engine hashes from the real source ids, which differ on every stack run whatever the data.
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
		old, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(old, doc) && !(check && sameButHashes(old, doc)) {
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

// sameButHashes reports whether two recordings hold the same content apart from their `basis`, `prev_basis` and
// `fingerprint` values.
func sameButHashes(a, b []byte) bool {
	var blank func(v any) any
	blank = func(v any) any {
		switch v := v.(type) {
		case map[string]any:
			for k, x := range v {
				if k == "basis" || k == "prev_basis" || k == "fingerprint" {
					v[k] = nil
				} else {
					v[k] = blank(x)
				}
			}
		case []any:
			for i, x := range v {
				v[i] = blank(x)
			}
		}
		return v
	}
	norm := func(raw []byte) (string, bool) {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		var doc any
		if dec.Decode(&doc) != nil {
			return "", false
		}
		out, err := json.Marshal(blank(doc))
		return string(out), err == nil
	}
	x, okA := norm(a)
	y, okB := norm(b)
	return okA && okB && x == y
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
