package score

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	"github.com/helixdb/helix-foundry/backend/store/model"
	worker "github.com/helixdb/helix-foundry/backend/workers/foundry-findings-worker"
)

const dumpMeasureLine = `{"key":"count|Invoice","identity":"count|Invoice","family":"volume","basis":"b","read":{"query":{"start":{"type":"Invoice","where":[],"ids":null,"text":null},"return":{"count":{"distinct_at":null}},"tag":"count|Invoice"}},` +
	`"answer":{"kind":"query","query_echo":{},"result":{"kind":"count","count":560},"stats":{"matched":1,"patterns":1,"terminal":"store"}},"failure":null,"unfilled":false,"time_dependent":false,` +
	`"load_id":"load1","load_rev":7,"version_id":"v1","asked_on":"2026-11-03","prev_basis":"b","prev_answer":{"kind":"query","query_echo":{},"result":{"kind":"count","count":412},"stats":{"matched":1,"patterns":1,"terminal":"store"}},` +
	`"prev_unfilled":false,"prev_time_dependent":false,"prev_load_id":"load0","prev_load_rev":3,"prev_version_id":"v1","prev_asked_on":"2026-10-27"}`

// leadBody is the body_json of a lead of the entity `subject` whose identifier prop reads `identity`.
func leadBody(t *testing.T, subject, identity string) string {
	t.Helper()
	raw, err := findings.MarshalBody(findings.Lead{Goal: "g", Subject: findings.EntityRef{Type: "Company", ID: subject}, Identity: identity, Match: []findings.ClaimID{"match.company"}})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestAssembleAndRecordAgain(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("run1.measures.jsonl", dumpMeasureLine)
	write("run1.findings.jsonl", `{"fingerprint":"f1","kind":"lead","family":"hunt","origin":"seeded","challenge":"none","status":"new","goal_id":"g","subject_id":"sC-00191","text_json":[{"text":"x"}],"body_json":`+leadBody(t, "sC-00191", "a.example")+`,"targets_json":[],"quoted_docs":[]}`+"\n"+
		`{"fingerprint":"f2","kind":"lead","family":"hunt","origin":"seeded","challenge":"none","status":"dismissed","goal_id":"g","subject_id":"sC-00007","text_json":[],"body_json":`+leadBody(t, "sC-00007", "b.example")+`,"targets_json":[],"quoted_docs":[]}`)
	write("run1.runs.jsonl", `{"id":"r1","load_id":"load1","load_rev":7,"version_id":"v1","asked_on":"2026-11-03","status":"published","coverage":{}}`)
	write("run1.goals.jsonl", `{"id":"g","last_hunt":{"outcome":"ran","reached":40,"of":50,"success_coverage":0.5},"variants_json":null}`)
	write("run2.findings.jsonl", `{"fingerprint":"f1","kind":"lead","status":"new","subject_id":"sC-00191","text_json":[],"body_json":`+leadBody(t, "sC-00191", "a.example")+`,"targets_json":[],"quoted_docs":["quote"]}`)
	write("index.json", `{"fixture":"vc","recordings":[{"name":"vc.noai","phases":["run1","run2"]}]}`)
	idx, err := LoadIndex(dir)
	if err != nil {
		t.Fatal(err)
	}
	recs, err := Assemble(dir, idx, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := recs["vc.noai"]
	// the last phase has no measures: its recording is of its findings, and each phase's open leads are a run
	// a lead is told by the identity its body carries (a domain), never by the engine's entity id in subject_id
	if len(r.Runs) != 2 || r.Runs[0].Leads[0] != "a.example" || len(r.Runs[0].Leads) != 1 || !r.Leads[0].CitesQuote || r.Leads[0].Domain != "a.example" {
		t.Fatalf("%+v", r)
	}
	idx.Recordings[0].Phases = []string{"run1"}
	recs, _ = Assemble(dir, idx, nil)
	r = recs["vc.noai"]
	if len(r.Measures) != 1 || r.Measures[0].Types[0] != "Invoice" || r.Measures[0].Base == nil || r.Coverage == nil || r.Coverage.SuccessCoverage != 0.5 || r.AskedOn != "2026-11-03" {
		t.Fatalf("%+v", r)
	}
	rep, err := r.Replay()
	if err != nil || len(rep.Observed) == 0 {
		t.Fatalf("%v %+v", err, rep.Observed)
	}
	out := t.TempDir()
	changed, err := Write(out, recs, false)
	if err != nil || len(changed) != 1 {
		t.Fatalf("%v %v", changed, err)
	}
	if changed, _ = Write(out, recs, true); len(changed) != 0 {
		t.Fatalf("recorded again it is the same file: %v", changed)
	}
	recs["vc.noai"] = Recording{Name: "vc.noai"}
	if changed, _ = Write(out, recs, true); len(changed) != 1 || !strings.Contains(changed[0], "vc.noai") {
		t.Fatalf("%v", changed)
	}
	back, err := LoadDir(out)
	if err != nil || back["vc.noai"].AskedOn != "2026-11-03" {
		t.Fatalf("%v", err)
	}
}

// A lead whose body carries no identity cannot be scored by it: the recorder stops rather than guess one.
func TestAssembleRefusesALeadWithoutAnIdentity(t *testing.T) {
	for name, body := range map[string]string{"no body": `{}`, "empty identity": leadBody(t, "sC-00191", ""), "not a lead": `{"kind":"insight","claims":[]}`} {
		dir := t.TempDir()
		line := `{"fingerprint":"f1","kind":"lead","status":"new","subject_id":"sC-00191","text_json":[],"body_json":` + body + `,"targets_json":[],"quoted_docs":[]}`
		for file, content := range map[string]string{"p.findings.jsonl": line, "index.json": `{"fixture":"vc","recordings":[{"name":"x","phases":["p"]}]}`} {
			if err := os.WriteFile(filepath.Join(dir, file), []byte(content+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		idx, _ := LoadIndex(dir)
		if _, err := Assemble(dir, idx, nil); err == nil || !strings.Contains(err.Error(), "identity") && !strings.Contains(err.Error(), "body") {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

// Ids and revs of loads differ on every stack run: a recording made of the same data is the same file.
func TestRecordingsAreStableAcrossRuns(t *testing.T) {
	make := func(cur, prev, v1, v2 string, rev uint64) Recording {
		var m dumpMeasure
		line := strings.NewReplacer(`"load1"`, `"`+cur+`"`, `"load0"`, `"`+prev+`"`, `"version_id":"v1"`, `"version_id":"`+v2+`"`, `"prev_version_id":"v1"`, `"prev_version_id":"`+v1+`"`).Replace(dumpMeasureLine)
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatal(err)
		}
		m.LoadRev, *m.PrevLoadRev = rev, rev-4
		rec := Recording{Name: "x", AskedOn: "2026-11-03", LoadID: cur, LoadRev: rev, Version: v2}
		rec.Measures = []RecMeasure{{Key: m.Key, Read: m.Read, Answer: m.Answer, LoadID: m.LoadID, LoadRev: m.LoadRev, VersionID: m.VersionID, AskedOn: m.AskedOn,
			Base: &RecBase{Basis: "b", Answer: m.PrevAnswer, LoadID: *m.PrevLoadID, LoadRev: *m.PrevLoadRev, VersionID: *m.PrevVersionID, AskedOn: *m.PrevAskedOn}}}
		return canon(rec)
	}
	a, b := make("01ARZ-A", "01ARZ-B", "vA", "vB", 7), make("01XYZ-A", "01XYZ-B", "vC", "vD", 19)
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	if string(ja) != string(jb) {
		t.Fatalf("%s\n%s", ja, jb)
	}
	if a.LoadID != "load-2" || a.Measures[0].Base.LoadID != "load-1" || a.Version == a.Measures[0].Base.VersionID {
		t.Fatalf("%+v", a)
	}
}

// plannedDump writes a dump of two loads of one ontology: the first reads the contacts table, the second also the
// connector's contacts_extra, under a second version. connector names the connector of the run: its id is hashed into
// every source id, so two runs name the same tables by different ids.
func plannedDump(t *testing.T, connector string) (string, Index) {
	t.Helper()
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	line := strings.NewReplacer(`"load1"`, `"loadB"`, `"load0"`, `"loadA"`, `"prev_version_id":"v1"`, `"prev_version_id":"vA"`, `"version_id":"v1"`, `"version_id":"vB"`).Replace(dumpMeasureLine)
	stated := strings.Replace(line, `"key":"count|Invoice"`, `"key":"stated|Account|`+ontologyagentSource(connector, "accounts")+`|`+ontologyagentSource(connector, "crm")+`"`, 1)
	write("p.measures.jsonl", stated)
	write("p.runs.jsonl", `{"id":"r1","load_id":"loadB","load_rev":7,"version_id":"vB","asked_on":"2026-11-03","status":"published","coverage":{}}`)
	write("p.versions.jsonl", `{"id":"vA","ontology_toml":"a","mappings_toml":"ma"}`+"\n"+`{"id":"vB","ontology_toml":"b","mappings_toml":"mb"}`)
	input := func(tables ...string) string {
		var ts []string
		for _, tb := range tables {
			ts = append(ts, `{"connector_id":"`+connector+`","table":"`+tb+`"}`)
		}
		return `{"tables":[` + strings.Join(ts, ",") + `]}`
	}
	write("p.loads.jsonl", `{"id":"loadA","version_id":"vA","input":`+input("accounts", "crm", "contacts")+`,"marked":1,"enriched":0}`+"\n"+
		`{"id":"loadB","version_id":"vB","input":`+input("accounts", "crm", "contacts", "contacts_extra")+`,"marked":1,"enriched":0}`)
	write("p.sources.jsonl", `{"load_id":"loadA","connector_id":"`+connector+`","table":"accounts","synced_at":"2026-11-27 10:00:00.000000"}`+"\n"+
		`{"load_id":"loadB","connector_id":"`+connector+`","table":"accounts","synced_at":"2026-11-27 11:00:00.000000"}`+"\n"+
		`{"load_id":"loadB","connector_id":"`+connector+`","table":"crm","synced_at":"2026-11-27 11:00:00.000000"}`+"\n"+
		`{"load_id":"loadB","connector_id":"`+connector+`","table":"contacts","synced_at":null}`)
	write("index.json", `{"fixture":"acme","recordings":[{"name":"w","phases":["p"]}]}`)
	idx, err := LoadIndex(dir)
	if err != nil {
		t.Fatal(err)
	}
	return dir, idx
}

func ontologyagentSource(connector, table string) string {
	return ontologyagent.TableSourceID(connector, table)
}

// The recording holds the engine's catalogue of its last load, asked over that load's version and syncs, and what
// each load read; source ids are named by table, so the connector's id leaves no trace.
func TestAssembleHoldsThePlanAndTheLoadsInputs(t *testing.T) {
	var recs [2]Recording
	for i, connector := range []string{"01CONNECTOR-A", "01CONNECTOR-B"} {
		dir, idx := plannedDump(t, connector)
		var asked struct {
			v      PlanVersion
			day    string
			syncs  map[string]string
			called int
		}
		plan := func(v PlanVersion, day string, syncs map[string]string) (json.RawMessage, error) {
			asked.v, asked.day, asked.syncs, asked.called = v, day, syncs, asked.called+1
			// the engine lists sources by id, which hash the connector: the two runs list the same two in opposite orders
			a, c := ontologyagentSource(connector, "accounts"), ontologyagentSource(connector, "crm")
			if connector == "01CONNECTOR-B" {
				a, c = c, a
			}
			return json.RawMessage(`{"kind":"measures","measures":[{"measure_key":"k","sources":["` + c + `","` + a + `"]}],"fills":{"Account":["` + a + `","` + c + `"]},"ends":{"Account":"2026-11-03"},"preds":[],"left_out":0,"refused":[]}`), nil
		}
		got, err := Assemble(dir, idx, plan)
		if err != nil {
			t.Fatal(err)
		}
		recs[i] = got["w"]
		if asked.called != 1 || asked.v.OntologyTOML != "b" || asked.v.MappingsTOML != "mb" || asked.day != "2026-11-03" {
			t.Fatalf("the plan is of the last load's version and the day asked: %+v", asked)
		}
		wantSyncs := map[string]string{ontologyagentSource(connector, "accounts"): "2026-11-27", ontologyagentSource(connector, "crm"): "2026-11-27"}
		if len(asked.syncs) != 2 || asked.syncs[ontologyagentSource(connector, "crm")] != "2026-11-27" || len(wantSyncs) != 2 {
			t.Fatalf("a table with no snapshot has no sync: %v", asked.syncs)
		}
	}
	ja, _ := json.Marshal(recs[0])
	jb, _ := json.Marshal(recs[1])
	if string(ja) != string(jb) {
		t.Fatalf("a run on another connector is another file:\n%s\n%s", ja, jb)
	}
	r := recs[0]
	if !strings.Contains(string(r.Plan), `"fills":{"Account":["src_accounts","src_crm"]}`) || !strings.Contains(string(r.Plan), `"sources":["src_accounts","src_crm"]`) {
		t.Fatalf("the plan's source lists are sorted by name: %s", r.Plan)
	}
	if !strings.Contains(string(r.Plan), `"src_accounts"`) || strings.Contains(string(r.Plan), "src_0") || !strings.HasPrefix(r.Measures[0].Key, "stated|Account|src_accounts|src_crm") {
		t.Fatalf("sources are named by table: %s %s", r.Plan, r.Measures[0].Key)
	}
	now, before := r.Loads[r.LoadID], r.Loads[r.Measures[0].Base.LoadID]
	if r.LoadID != "load-2" || len(now.Tables) != 4 || len(before.Tables) != 3 || now.Version == before.Version || now.Unknown {
		t.Fatalf("%+v", r.Loads)
	}
	if !strings.Contains(strings.Join(now.Synced, ","), "src_crm") || strings.Contains(strings.Join(now.Synced, ","), "src_contacts,") || len(now.Synced) != 2 {
		t.Fatalf("only tables with a snapshot synced: %v", now.Synced)
	}
}

// The worker's source-change guard over a recording: a source one load has and the other lacks, or one that never
// synced, holds back the type it fills, under the same version as well as another.
func TestReplayGuardsTheTypesTheInputsChanged(t *testing.T) {
	plan := json.RawMessage(`{"kind":"measures","measures":[],"fills":{"Contact":["src_contacts","src_contacts_extra"]},"ends":{"Contact":"2026-11-03"},"preds":[],"left_out":0,"refused":[]}`)
	jumped := func(now, before RecLoad) Recording {
		rec := contactCount(471, 371, "version-2") // the same version both times
		rec.LoadID, rec.AskedOn, rec.Plan = "load-2", "2026-11-03", plan
		rec.Measures[0].LoadID, rec.Measures[0].Base.LoadID, rec.Measures[0].Base.AskedOn = "load-2", "load-1", "2026-10-27"
		rec.Measures[0].Basis, rec.Measures[0].Base.Basis = "b", "b"
		rec.Measures[0].Read = json.RawMessage(`{"query":{"start":{"type":"Contact","where":[],"ids":null,"text":null},"return":{"count":{"distinct_at":null}},"tag":"c"}}`)
		rec.Loads = map[string]RecLoad{"load-2": now, "load-1": before}
		return rec
	}
	hasChange := func(rec Recording) bool {
		rep, err := rec.Replay()
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range rep.Observed {
			if strings.Contains(o.Key, "count|Contact") {
				return true
			}
		}
		return false
	}
	same := RecLoad{Version: "version-2", Tables: []string{"src_contacts"}, Synced: []string{"src_contacts"}}
	if !hasChange(jumped(same, same)) {
		t.Fatal("the control: with equal inputs the jump is a finding")
	}
	extra := RecLoad{Version: "version-2", Tables: []string{"src_contacts", "src_contacts_extra"}, Synced: []string{"src_contacts", "src_contacts_extra"}}
	if hasChange(jumped(extra, same)) {
		t.Fatal("a table that fills the type was added under the same version: the guard holds it back")
	}
	unsynced := RecLoad{Version: "version-2", Tables: []string{"src_contacts"}}
	if hasChange(jumped(unsynced, same)) {
		t.Fatal("a table that has not synced fills the type: the guard holds it back")
	}
	if hasChange(jumped(RecLoad{Version: "version-2", Unknown: true}, same)) {
		t.Fatal("a load whose inputs cannot be told on one side only changes every type")
	}
}

func TestChangedTypesComparesSetsWhenADocumentSourceFillsTheType(t *testing.T) {
	fills := map[string][]string{"Company": {"src_companies", "docs"}}
	a := RecLoad{Tables: []string{"src_companies"}, Sets: []string{"set-1"}}
	b := RecLoad{Tables: []string{"src_companies"}, Sets: []string{"set-1", "set-2"}}
	if !worker.ChangedTypes(fills, a.guardSources(), b.guardSources())["Company"] {
		t.Fatal("a document set was added to a type that documents fill")
	}
	if worker.ChangedTypes(fills, a.guardSources(), a.guardSources())["Company"] {
		t.Fatal("the same sets and tables change nothing")
	}
	if !worker.ChangedTypes(fills, a.guardSources(), RecLoad{Tables: []string{"src_companies"}, Sets: a.Sets, Enriched: true}.guardSources())["Company"] {
		t.Fatal("enrichment applied on one side changes every type")
	}
	if len(worker.ChangedTypes(fills, RecLoad{Unknown: true}.guardSources(), RecLoad{Unknown: true}.guardSources())) != 0 {
		t.Fatal("inputs unknown on both sides leave nothing to compare")
	}
}

// A measure the last load did not read again is a measure of an earlier load: it is not what the run detects on.
func TestReplayLeavesOutMeasuresOfEarlierLoads(t *testing.T) {
	rec := contactCount(471, 371, "version-1")
	rec.LoadID, rec.AskedOn = "load-2", "2026-11-03"
	rec.Measures[0].LoadID, rec.Measures[0].Base.LoadID, rec.Measures[0].Base.AskedOn = "load-2", "load-1", "2026-10-27"
	rec.Measures[0].Read = json.RawMessage(`{"query":{"start":{"type":"Contact","where":[],"ids":null,"text":null},"return":{"count":{"distinct_at":null}},"tag":"c"}}`)
	rec.Measures[0].Basis, rec.Measures[0].Base.Basis = "b", "b"
	rec.Measures[0].Base.VersionID = "version-2"
	rec.Plan = json.RawMessage(`{"kind":"measures","measures":[],"fills":{},"ends":{"Contact":"2026-11-03"},"preds":[],"left_out":0,"refused":[]}`)
	read := func(rec Recording) int {
		rep, err := rec.Replay()
		if err != nil {
			t.Fatal(err)
		}
		return len(rep.Observed)
	}
	if read(rec) == 0 {
		t.Fatal("the control: a measure of the load itself is detected on")
	}
	rec.Measures[0].LoadID = "load-1"
	if n := read(rec); n != 0 {
		t.Fatalf("a measure of load-1 in a recording of load-2 made %d signals", n)
	}
}

// A load is published over several runs, and the findings an earlier run opened are open for the next: of seven
// changes that qualify, a run opens its five biggest and the next the two others.
func TestReplayRunsTheDetectorsOnceForEachRunRecorded(t *testing.T) {
	rec := Recording{Version: "version-2", LoadID: "load-2", AskedOn: "2026-11-03",
		Plan: json.RawMessage(`{"kind":"measures","measures":[],"fills":{},"ends":{},"preds":[],"left_out":0,"refused":[]}`)}
	for i := range 7 {
		ty := fmt.Sprintf("Type%d", i)
		rec.Measures = append(rec.Measures, RecMeasure{Key: "count|" + ty, Family: model.FamilyVolume, Types: []string{ty}, Basis: "b",
			Read:   json.RawMessage(fmt.Sprintf(`{"query":{"start":{"type":%q,"where":[],"ids":null,"text":null},"return":{"count":{"distinct_at":null}},"tag":"c"}}`, ty)),
			Answer: countAnswer(1000 + 400*(i+1)), VersionID: "version-2", LoadID: "load-2",
			Base: &RecBase{Basis: "b", Answer: countAnswer(1000), VersionID: "version-2", LoadID: "load-1", AskedOn: "2026-10-27"}})
	}
	verified := func(rec Recording) int {
		rep, err := rec.Replay()
		if err != nil {
			t.Fatal(err)
		}
		return len(rep.Fingerprints)
	}
	if n := verified(rec); n != findings.MaxChangesPerRun {
		t.Fatalf("one run opens its %d biggest changes, not %d", findings.MaxChangesPerRun, n)
	}
	rec.Runs = make([]RunLeads, 2)
	if n := verified(rec); n != 7 {
		t.Fatalf("after a second run %d of the 7 changes are open", n)
	}
}

// The dump keeps a key's newest base, which a re-load of the same data has moved on to; an open change finding holds
// against the answer it recorded, so the recording's base is that one, and a finding that is no longer open holds none.
func TestAssembleHoldsOpenChangesAgainstTheirRecordedBaseline(t *testing.T) {
	var m dumpMeasure
	if err := json.Unmarshal([]byte(dumpMeasureLine), &m); err != nil {
		t.Fatal(err)
	}
	recorded := json.RawMessage(`{"kind":"query","query_echo":{},"result":{"kind":"count","count":412},"stats":{"matched":1,"patterns":1,"terminal":"store"}}`)
	ev, err := findings.NewEvidence("e1", m.Read, findings.AtRecorded{Stamp: findings.Stamp{LoadID: "load0", VersionID: "v1",
		State: findings.LoadState{LoadID: "load0", Rev: 3}, AskedOn: findings.MustDay("2026-10-27")}}, recorded)
	if err != nil {
		t.Fatal(err)
	}
	proof, err := findings.MarshalProof(findings.Proof{Evidence: []findings.Evidence{ev}})
	if err != nil {
		t.Fatal(err)
	}
	// the re-load of the same data: 560 on load2, whose base is load1's 560
	again := strings.NewReplacer(`"load_id":"load1"`, `"load_id":"load2"`, `"prev_load_id":"load0"`, `"prev_load_id":"load1"`, `"prev_load_rev":3`, `"prev_load_rev":7`,
		`"count":412`, `"count":560`, `"prev_asked_on":"2026-10-27"`, `"prev_asked_on":"2026-11-03"`).Replace(dumpMeasureLine)
	for name, tc := range map[string]struct {
		kind, status string
		want         string
	}{
		"open":      {"change", "new", "load0"},
		"stale":     {"change", "stale", "load1"},
		"dismissed": {"change", "dismissed", "load1"},
		"insight":   {"insight", "new", "load1"},
	} {
		dir := t.TempDir()
		for file, content := range map[string]string{
			"p.measures.jsonl": again,
			"p.findings.jsonl": `{"fingerprint":"f1","kind":"` + tc.kind + `","family":"volume","origin":"detector","challenge":"none","status":"` + tc.status +
				`","goal_id":null,"subject_id":null,"text_json":[],"body_json":{},"targets_json":[],"quoted_docs":[],"proof":` + string(proof) + `}`,
			"p.runs.jsonl": `{"id":"r1","load_id":"load2","load_rev":7,"version_id":"v1","asked_on":"2026-11-03","status":"published","coverage":{}}`,
			"index.json":   `{"fixture":"acme","recordings":[{"name":"x","phases":["p"]}]}`,
		} {
			if err := os.WriteFile(filepath.Join(dir, file), []byte(content+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		idx, _ := LoadIndex(dir)
		recs, err := Assemble(dir, idx, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		base := recs["x"].Measures[0].Base
		if base == nil {
			t.Fatalf("%s: no base", name)
		}
		if strings.Contains(string(base.Answer), `"count":412`) != (tc.want == "load0") {
			t.Fatalf("%s: base answer %s", name, base.Answer)
		}
	}
}

// A proof's floats are the worker's own digits, which its resolved operands are compared with: the dump holds the stored
// text as a string and reads back whole, where MySQL's JSON type rewrites a double to fewer digits and the proof no
// longer verifies.
func TestAssembleReadsAProofDumpedAsTheStoredText(t *testing.T) {
	var m dumpMeasure
	if err := json.Unmarshal([]byte(dumpMeasureLine), &m); err != nil {
		t.Fatal(err)
	}
	recorded := json.RawMessage(`{"kind":"query","query_echo":{},"result":{"kind":"count","count":10.807339449541281},"stats":{"matched":1,"patterns":1,"terminal":"store"}}`)
	ev, err := findings.NewEvidence("e1", m.Read, findings.AtRecorded{Stamp: findings.Stamp{LoadID: "load0", VersionID: "v1",
		State: findings.LoadState{LoadID: "load0", Rev: 3}, AskedOn: findings.MustDay("2026-10-27")}}, recorded, "/result/count")
	if err != nil {
		t.Fatal(err)
	}
	proof, err := findings.MarshalProof(findings.Proof{Evidence: []findings.Evidence{ev}})
	if err != nil {
		t.Fatal(err)
	}
	asText, _ := json.Marshal(string(proof))
	rewritten := strings.Replace(string(proof), `"count":10.807339449541281`, `"count":10.80733944954128`, 1)
	if rewritten == string(proof) {
		t.Fatal("the proof does not hold the answer's digits")
	}
	for name, tc := range map[string]struct {
		proof string
		ok    bool
	}{"text": {string(asText), true}, "object": {string(proof), true}, "rewritten by a JSON column": {rewritten, false}} {
		dir := t.TempDir()
		for file, content := range map[string]string{
			"p.measures.jsonl": dumpMeasureLine,
			"p.findings.jsonl": `{"fingerprint":"f1","kind":"change","family":"volume","origin":"detector","challenge":"none","status":"new",` +
				`"goal_id":null,"subject_id":null,"text_json":[],"body_json":{},"targets_json":[],"quoted_docs":[],"proof":` + tc.proof + `}`,
			"p.runs.jsonl": `{"id":"r1","load_id":"load1","load_rev":7,"version_id":"v1","asked_on":"2026-11-03","status":"published","coverage":{}}`,
			"index.json":   `{"fixture":"acme","recordings":[{"name":"x","phases":["p"]}]}`,
		} {
			if err := os.WriteFile(filepath.Join(dir, file), []byte(content+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		idx, _ := LoadIndex(dir)
		_, err := Assemble(dir, idx, nil)
		if (err == nil) != tc.ok {
			t.Fatalf("%s: err %v, want ok=%v", name, err, tc.ok)
		}
	}
}

// The engine plans a type's source gaps in the order of its sources' ids, which differ on every stack run: the
// recording puts them in key order in the slots they hold and leaves every other measure where the engine put it.
func TestSortedSourcesOrdersTheSourceGapPairsInPlace(t *testing.T) {
	plan := func(first, second string) json.RawMessage {
		return json.RawMessage(`{"measures":[` +
			`{"measure_key":"z|first","family":"volume","sources":["src_b","src_a"]},` +
			`{"measure_key":"` + first + `","family":"source_gap","sources":["src_b","src_a"]},` +
			`{"measure_key":"a|second","family":"volume","sources":["src_a"]},` +
			`{"measure_key":"` + second + `","family":"source_gap","sources":["src_a","src_b"]}],` +
			`"fills":{"Account":["src_b","src_a"]}}`)
	}
	a, err := sortedSources(plan("stated|Account|src_a|src_b", "stated|Account|src_b|src_a"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := sortedSources(plan("stated|Account|src_b|src_a", "stated|Account|src_a|src_b"))
	if err != nil {
		t.Fatal(err)
	}
	if string(a) != string(b) {
		t.Fatalf("the pair's order is kept:\n%s\n%s", a, b)
	}
	var doc struct {
		Measures []struct {
			Key     string   `json:"measure_key"`
			Sources []string `json:"sources"`
		} `json:"measures"`
		Fills map[string][]string `json:"fills"`
	}
	if err := json.Unmarshal(a, &doc); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, m := range doc.Measures {
		keys = append(keys, m.Key)
	}
	want := []string{"z|first", "stated|Account|src_a|src_b", "a|second", "stated|Account|src_b|src_a"}
	if !slices.Equal(keys, want) || !slices.Equal(doc.Measures[0].Sources, []string{"src_a", "src_b"}) || !slices.Equal(doc.Fills["Account"], []string{"src_a", "src_b"}) {
		t.Fatalf("%v %+v", keys, doc)
	}
}

// A recording made again from the same data differs in the hashes of the real source ids: the check does not call it
// stale, and does when anything else differs.
func TestWriteCheckLeavesOutTheHashesOfSourceIDs(t *testing.T) {
	dir := t.TempDir()
	rec := func(basis, fingerprint, text string) map[string]Recording {
		return map[string]Recording{"r": {Name: "r", Published: []Published{{Fingerprint: fingerprint, Text: text}},
			Measures: []RecMeasure{{Key: "k", Base: &RecBase{Basis: basis}}}}}
	}
	if _, err := Write(dir, rec("b1", "f1", "same"), false); err != nil {
		t.Fatal(err)
	}
	if changed, _ := Write(dir, rec("b2", "f2", "same"), true); len(changed) != 0 {
		t.Fatalf("only the hashes differ: %v", changed)
	}
	if changed, _ := Write(dir, rec("b2", "f2", "other"), true); len(changed) != 1 {
		t.Fatalf("the text differs: %v", changed)
	}
	if changed, _ := Write(dir, rec("b2", "f2", "same"), false); len(changed) != 1 {
		t.Fatalf("writing keeps the new hashes: %v", changed)
	}
}

// A detector finding's identities come with the dump; another origin's, and a null column, give none.
func TestPublishedCarriesTheIdentitiesOfADetectorFinding(t *testing.T) {
	f := dumpFinding{Fingerprint: "f", Kind: "insight", Family: "freshness", Origin: "detector", Status: "new", Identities: json.RawMessage(`["newest|T|d"]`)}
	if got := f.published().Identities; !slices.Equal(got, []string{"newest|T|d"}) {
		t.Fatalf("%v", got)
	}
	f.Identities = json.RawMessage(`null`)
	if got := f.published().Identities; len(got) != 0 {
		t.Fatalf("%v", got)
	}
	f.Identities, f.Origin = json.RawMessage(`["x"]`), "agent"
	if got := f.published().Identities; len(got) != 0 {
		t.Fatalf("%v", got)
	}
}

// Each phase before the last is a run of its own: the recording keeps what that run's load read and the baselines it
// held, so the replay detects each run on its own inputs.
func TestAssembleKeepsTheMeasuresOfEarlierRuns(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	other := strings.NewReplacer(`"key":"count|Invoice"`, `"key":"count|Ticket"`, `"load_id":"load1"`, `"load_id":"load0"`, `"load_rev":7`, `"load_rev":3`).Replace(dumpMeasureLine)
	write("run1.measures.jsonl", dumpMeasureLine+"\n"+other)
	write("run1.runs.jsonl", `{"id":"r1","load_id":"load1","load_rev":7,"version_id":"v1","asked_on":"2026-10-27","status":"published","coverage":{}}`)
	write("run2.measures.jsonl", strings.NewReplacer(`"load_id":"load1"`, `"load_id":"load2"`, `"load_rev":7`, `"load_rev":9`).Replace(dumpMeasureLine))
	write("run2.runs.jsonl", `{"id":"r2","load_id":"load2","load_rev":9,"version_id":"v1","asked_on":"2026-11-03","status":"published","coverage":{}}`)
	write("index.json", `{"fixture":"acme","recordings":[{"name":"w","phases":["run1","run2"]}]}`)
	idx, err := LoadIndex(dir)
	if err != nil {
		t.Fatal(err)
	}
	recs, err := Assemble(dir, idx, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := recs["w"]
	if len(r.Earlier) != 1 || len(r.Runs) != 2 || r.AskedOn != "2026-11-03" || len(r.Measures) != 1 {
		t.Fatalf("%+v", r)
	}
	e := r.Earlier[0]
	if e.AskedOn != "2026-10-27" || len(e.Measures) != 1 || e.Measures[0].Key != "count|Invoice" || e.Measures[0].LoadID != e.LoadID || e.LoadID == r.LoadID {
		t.Fatalf("the run holds the measures its own load read, under the names the recording gives loads: %+v", e)
	}
	idx.Recordings[0].Phases = []string{"run2"}
	if recs, _ = Assemble(dir, idx, nil); len(recs["w"].Earlier) != 0 {
		t.Fatalf("one phase is one run: %+v", recs["w"].Earlier)
	}
}

// A decision's published form says what each verified removal flip ends and what the explains behind its claims prove,
// which the P8 scorer reads.
func TestPublishedCarriesWhatADecisionsFlipsEnd(t *testing.T) {
	explain := func(pred string) json.RawMessage {
		return json.RawMessage(`{"kind":"explain","root":1,"steps":[{"pred":"link:x","args":[{"type":"Subscription","id":"s1"}],"via":"stated"},{"pred":"` + pred + `","args":[{"type":"Subscription","id":"s1"}],"via":"derived"}]}`)
	}
	proof := func(claims ...findings.Claim) string {
		var p findings.Proof
		for i, c := range claims {
			id, ev := findings.ClaimID("c"+strconv.Itoa(i+1)), findings.EvidenceID("x"+strconv.Itoa(i+1))
			e, err := findings.NewEvidence(ev, json.RawMessage(`{"explain":{}}`), findings.AtLive{}, explain("derived:renewal_due"))
			if err != nil {
				t.Fatal(err)
			}
			p.Evidence = append(p.Evidence, e)
			p.Claims = append(p.Claims, findings.Named[findings.Claim]{ID: id, V: c})
			p.Why = append(p.Why, findings.WhyChain{Claim: id, Evidence: ev})
		}
		raw, err := findings.MarshalProof(p)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	flips := []findings.Flip{
		findings.ThresholdFlip{Claim: "c1", Margin: findings.Const{V: findings.NumInt(1)}},
		findings.RemovalFlip{Change: findings.UnsetProp{Entity: findings.EntityRef{Type: "Subscription", ID: "s1"}, Prop: "status"}, Impact: "i1", Pred: "derived:renewal_due"},
		findings.RemovalFlip{Change: findings.UnsetProp{Entity: findings.EntityRef{Type: "Subscription", ID: "s2"}, Prop: "status"}, Impact: "i2", Pred: "derived:renewal_due"},
	}
	decision := func(rests ...findings.ClaimID) json.RawMessage {
		body, err := findings.MarshalBody(findings.Decision{Goal: "g", RestsOn: rests, Flips: flips})
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	f := dumpFinding{Fingerprint: "f", Kind: "decision", Family: "flags", Origin: "agent", Status: "new", Body: decision("c1")}
	if got := f.published(); got.FlipsVerified != 2 || !slices.Equal(got.FlipPreds, []string{"derived:renewal_due"}) || got.ExplainPreds != nil {
		t.Fatalf("a dump with no proof of the decision shows no explain: %+v", got)
	}
	stored := proof(findings.Holds{E: "x1"})
	f.Proof = json.RawMessage(stored)
	if got := f.published(); !slices.Equal(got.ExplainPreds, []string{"derived:renewal_due"}) {
		t.Fatalf("the proof as an object: %+v", got)
	}
	f.Proof, _ = json.Marshal(stored)
	if got := f.published(); !slices.Equal(got.ExplainPreds, []string{"derived:renewal_due"}) {
		t.Fatalf("the proof as the stored text: %+v", got)
	}
	f.Body = decision("c2")
	if got := f.published(); got.ExplainPreds != nil {
		t.Fatalf("a claim the decision does not rest on proves nothing of it: %+v", got)
	}
	f.Body, f.Proof = decision("c1"), json.RawMessage(proof(findings.Compare{L: findings.Const{V: findings.NumInt(2)}, Op: findings.Ge, R: findings.Const{V: findings.NumInt(1)}}))
	if got := f.published(); got.ExplainPreds != nil {
		t.Fatalf("only a Holds claim rests on an explain: %+v", got)
	}
	f.Proof = json.RawMessage(`{"evidence":[`)
	if got := f.published(); got.ExplainPreds != nil || got.FlipsVerified != 2 {
		t.Fatalf("a proof that does not parse shows no explain: %+v", got)
	}
}

// Each earlier run holds the catalogue it was planned from, asked over its own load's version and syncs, and the inputs
// of its own load for the source-change guard; one planned as the recording is holds none.
func TestAssembleHoldsThePlanAndLoadsOfEachEarlierRun(t *testing.T) {
	const connector = "01CONNECTOR"
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	input := func(tables ...string) string {
		var ts []string
		for _, tb := range tables {
			ts = append(ts, `{"connector_id":"`+connector+`","table":"`+tb+`"}`)
		}
		return `{"tables":[` + strings.Join(ts, ",") + `]}`
	}
	// the last run is on loadB, whose baseline is loadA; the earlier runs are on loadC (another day, under another version)
	// and on loadA (the baseline's day: planned as the last run is)
	last := strings.NewReplacer(`"load1"`, `"loadB"`, `"load0"`, `"loadA"`, `"version_id":"v1"`, `"version_id":"vB"`, `"prev_version_id":"v1"`, `"prev_version_id":"vA"`).Replace(dumpMeasureLine)
	runOf := func(load, asked, version string, rev int) string {
		return fmt.Sprintf(`{"id":"r-%s","load_id":"%s","load_rev":%d,"version_id":"%s","asked_on":"%s","status":"published","coverage":{}}`, load, load, rev, version, asked)
	}
	write("c.measures.jsonl", strings.NewReplacer(`"load1"`, `"loadC"`, `"load0"`, `"loadZ"`, `"asked_on":"2026-11-03"`, `"asked_on":"2026-10-13"`).Replace(dumpMeasureLine))
	write("c.runs.jsonl", runOf("loadC", "2026-10-13", "vC", 5))
	write("a.measures.jsonl", strings.NewReplacer(`"load1"`, `"loadA"`, `"load0"`, `"loadZ"`, `"asked_on":"2026-11-03"`, `"asked_on":"2026-10-27"`).Replace(dumpMeasureLine))
	write("a.runs.jsonl", runOf("loadA", "2026-10-27", "vA", 6))
	write("p.measures.jsonl", last)
	write("p.runs.jsonl", runOf("loadB", "2026-11-03", "vB", 7))
	write("p.versions.jsonl", `{"id":"vA","ontology_toml":"a","mappings_toml":"ma"}`+"\n"+`{"id":"vB","ontology_toml":"b","mappings_toml":"mb"}`+"\n"+`{"id":"vC","ontology_toml":"c","mappings_toml":"mc"}`)
	write("p.loads.jsonl", `{"id":"loadA","version_id":"vA","input":`+input("accounts")+`,"marked":1,"enriched":0}`+"\n"+
		`{"id":"loadB","version_id":"vB","input":`+input("accounts", "contacts")+`,"marked":1,"enriched":0}`+"\n"+
		`{"id":"loadC","version_id":"vC","input":`+input("accounts", "crm")+`,"marked":1,"enriched":0}`)
	write("p.sources.jsonl", `{"load_id":"loadC","connector_id":"`+connector+`","table":"crm","synced_at":"2026-10-13 10:00:00.000000"}`)
	write("index.json", `{"fixture":"acme","recordings":[{"name":"w","phases":["c","a","p"]}]}`)
	idx, err := LoadIndex(dir)
	if err != nil {
		t.Fatal(err)
	}
	type call struct{ ontology, day string }
	var calls []call
	var syncs []map[string]string
	plan := func(v PlanVersion, day string, s map[string]string) (json.RawMessage, error) {
		calls, syncs = append(calls, call{v.OntologyTOML, day}), append(syncs, s)
		end := "2026-11-03"
		if v.OntologyTOML == "c" {
			end = day
		}
		return json.RawMessage(`{"kind":"measures","measures":[],"fills":{},"ends":{"Account":"` + end + `"},"preds":[],"left_out":0,"refused":[]}`), nil
	}
	recs, err := Assemble(dir, idx, plan)
	if err != nil {
		t.Fatal(err)
	}
	r := recs["w"]
	if want := []call{{"b", "2026-11-03"}, {"c", "2026-10-13"}, {"a", "2026-10-27"}}; !slices.Equal(calls, want) {
		t.Fatalf("each run is planned over its own load's version and the day it asked: %v", calls)
	}
	if got := syncs[1][ontologyagentSource(connector, "crm")]; got != "2026-10-13" || len(syncs[2]) != 0 {
		t.Fatalf("and over the snapshots its own load held: %v", syncs)
	}
	if len(r.Earlier) != 2 || !strings.Contains(string(r.Earlier[0].Plan), `"ends":{"Account":"2026-10-13"}`) {
		t.Fatalf("the first run holds its own catalogue: %+v", r.Earlier)
	}
	if r.Earlier[1].Plan != nil || !strings.Contains(string(r.Plan), `"ends":{"Account":"2026-11-03"}`) {
		t.Fatalf("a run planned as the recording is holds none: %s", r.Earlier[1].Plan)
	}
	if first := r.Loads[r.Earlier[0].LoadID]; first.Version == "" || !slices.Equal(first.Synced, []string{"src_crm"}) || !slices.Equal(first.Tables, []string{"src_accounts", "src_crm"}) {
		t.Fatalf("the inputs of the first run's own load are held, under the names the recording gives sources: %+v", r.Loads)
	}
}

// An ontology retains its newest loads only, so a recording of more loads than that has an earlier run whose load the
// last phase's dump no longer holds: its version, tables and syncs are read from the last phase that still held it.
func TestAssembleHoldsTheLoadsTheLastPhaseNoLongerHolds(t *testing.T) {
	const connector = "01CONNECTOR"
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	measuresOn := func(load, asked string) string {
		return strings.NewReplacer(`"load1"`, `"`+load+`"`, `"load0"`, `"loadZ"`, `"asked_on":"2026-11-03"`, `"asked_on":"`+asked+`"`).Replace(dumpMeasureLine)
	}
	runOf := func(load, asked, version string, rev int) string {
		return fmt.Sprintf(`{"id":"r-%s","load_id":"%s","load_rev":%d,"version_id":"%s","asked_on":"%s","status":"published","coverage":{}}`, load, load, rev, version, asked)
	}
	loadOf := func(load, version, table string) string {
		return `{"id":"` + load + `","version_id":"` + version + `","input":{"tables":[{"connector_id":"` + connector + `","table":"` + table + `"}]},"marked":1,"enriched":0}`
	}
	sourceOf := func(load, table, synced string) string {
		return `{"load_id":"` + load + `","connector_id":"` + connector + `","table":"` + table + `","synced_at":"` + synced + ` 10:00:00.000000"}`
	}
	// the first phase holds loadA under vA; by the second, a stale copy of loadA's rows is still held; the last holds
	// neither loadA nor its version
	write("a.measures.jsonl", measuresOn("loadA", "2026-10-13"))
	write("a.runs.jsonl", runOf("loadA", "2026-10-13", "vA", 5))
	write("a.versions.jsonl", `{"id":"vA","ontology_toml":"first","mappings_toml":"m"}`)
	write("a.loads.jsonl", loadOf("loadA", "vA", "old"))
	write("a.sources.jsonl", sourceOf("loadA", "old", "2026-10-01"))
	write("b.measures.jsonl", measuresOn("loadB", "2026-10-27"))
	write("b.runs.jsonl", runOf("loadB", "2026-10-27", "vB", 6))
	write("b.versions.jsonl", `{"id":"vA","ontology_toml":"a","mappings_toml":"m"}`+"\n"+`{"id":"vB","ontology_toml":"b","mappings_toml":"m"}`)
	write("b.loads.jsonl", loadOf("loadA", "vA", "crm")+"\n"+loadOf("loadB", "vB", "accounts"))
	write("b.sources.jsonl", sourceOf("loadA", "crm", "2026-10-13")+"\n"+sourceOf("loadB", "accounts", "2026-10-27"))
	write("b.sets.jsonl", `{"load_id":"loadA","set_id":"01SET"}`)
	write("p.measures.jsonl", measuresOn("loadC", "2026-11-03"))
	write("p.runs.jsonl", runOf("loadC", "2026-11-03", "vC", 7))
	write("p.versions.jsonl", `{"id":"vB","ontology_toml":"b","mappings_toml":"m"}`+"\n"+`{"id":"vC","ontology_toml":"c","mappings_toml":"m"}`)
	write("p.loads.jsonl", loadOf("loadB", "vB", "contacts")+"\n"+loadOf("loadC", "vC", "accounts"))
	write("p.sources.jsonl", sourceOf("loadB", "contacts", "2026-10-28")+"\n"+sourceOf("loadC", "accounts", "2026-11-03"))
	write("index.json", `{"fixture":"acme","recordings":[{"name":"w","phases":["a","b","p"]}]}`)
	idx, err := LoadIndex(dir)
	if err != nil {
		t.Fatal(err)
	}
	type call struct{ ontology, day string }
	var calls []call
	var syncs []map[string]string
	plan := func(v PlanVersion, day string, s map[string]string) (json.RawMessage, error) {
		calls, syncs = append(calls, call{v.OntologyTOML, day}), append(syncs, s)
		return json.RawMessage(`{"kind":"measures","measures":[],"fills":{},"ends":{"Account":"` + day + `"},"preds":[],"left_out":0,"refused":[]}`), nil
	}
	recs, err := Assemble(dir, idx, plan)
	if err != nil {
		t.Fatalf("a load the last phase no longer holds is read from the last phase that held it: %v", err)
	}
	r := recs["w"]
	if want := []call{{"c", "2026-11-03"}, {"a", "2026-10-13"}, {"b", "2026-10-27"}}; !slices.Equal(calls, want) {
		t.Fatalf("the removed load is planned over its version as the last phase that held it dumped it: %v", calls)
	}
	if got := syncs[1]; len(got) != 1 || got[ontologyagentSource(connector, "crm")] != "2026-10-13" {
		t.Fatalf("and over the snapshots that phase dumped of it, no earlier phase's: %v", got)
	}
	if got := syncs[2]; len(got) != 1 || got[ontologyagentSource(connector, "contacts")] != "2026-10-28" {
		t.Fatalf("a load the last phase holds is read from the last phase alone: %v", got)
	}
	first := r.Loads[r.Earlier[0].LoadID]
	if first.Version == "" || !slices.Equal(first.Tables, []string{"src_crm"}) || !slices.Equal(first.Synced, []string{"src_crm"}) || !slices.Equal(first.Sets, []string{"set-1"}) {
		t.Fatalf("the removed load's inputs are held: %+v", r.Loads)
	}
	if second := r.Loads[r.Earlier[1].LoadID]; !slices.Equal(second.Tables, []string{"src_contacts"}) {
		t.Fatalf("a load the last phase holds keeps the last phase's inputs: %+v", second)
	}
	if len(r.Loads) != 3 {
		t.Fatalf("each run's load is held once: %+v", r.Loads)
	}
}

// A variant's new subjects are the dry run's entities, named by the engine's id (sC-00008); the planted intent is a set
// of domains. The recording tells the domain of an entity by the lead the stack made of it (its subject_id and the
// identity its body carries), and the run a variant was first pending in by the phases' goal rows.
func TestAssembleMapsAVariantsSubjectsToDomainsAndRuns(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	variant := func(fp, sector, id, name string) string {
		return `{"fingerprint":"` + fp + `","why":"synonym","new":1,"state":{"k":"pending"},"samples":[{"id":"` + id + `","name":"` + name + `","type":"Company"}],"criteria":{"x":"` + sector + `"}}`
	}
	write("run1.goals.jsonl", `{"id":"g","last_hunt":null,"variants_json":[`+variant("fp1", "Developer Tools", "sC-00008", "Tarnjet Sample Systems")+`]}`)
	write("run2.goals.jsonl", `{"id":"g","last_hunt":null,"variants_json":[`+variant("fp1", "Developer Tools", "sC-00008", "Tarnjet Sample Systems")+`,`+variant("fp2", "crypto devtools", "sC-00099", "Zeta Co")+`]}`)
	write("vars.goals.jsonl", `{"id":"g","last_hunt":null,"variants_json":[`+variant("fp1", "Developer Tools", "sC-00008", "Tarnjet Sample Systems")+`,`+variant("fp2", "crypto devtools", "sC-00099", "Zeta Co")+`,`+variant("fp3", "founded", "sC-00042", "Nobody Inc")+`]}`)
	// the domain of sC-00008 is told by the lead the stack made of it, in a phase after the variants
	write("done.findings.jsonl", `{"fingerprint":"f1","kind":"lead","status":"new","goal_id":"g","subject_id":"sC-00008","text_json":[],"body_json":`+leadBody(t, "sC-00008", "tarnjetsamplesystems.example")+`,"targets_json":[],"quoted_docs":[]}`)
	write("index.json", `{"fixture":"vc","recordings":[{"name":"vc.model","phases":["run1","run2","done"],"variants_phase":"vars"}]}`)
	idx, err := LoadIndex(dir)
	if err != nil {
		t.Fatal(err)
	}
	recs, err := Assemble(dir, idx, nil)
	if err != nil {
		t.Fatal(err)
	}
	vs := recs["vc.model"].Variants
	if len(vs) != 3 {
		t.Fatalf("%+v", vs)
	}
	if !slices.Equal(vs[0].NewDomains, []string{"tarnjetsamplesystems.example"}) || !slices.Equal(vs[0].NewNames, []string{"Tarnjet Sample Systems"}) || vs[0].Run != 1 {
		t.Fatalf("a subject the stack made a lead of is its domain, and the variant is of the first run that listed it: %+v", vs[0])
	}
	if !slices.Equal(vs[1].NewDomains, []string{"sC-00099"}) || vs[1].Run != 2 || vs[2].Run != 4 {
		t.Fatalf("a subject with no lead keeps its id and name; a variant only the variants phase lists is of a run after the last: %+v %+v", vs[1], vs[2])
	}
}

// criteriaJSON is a hunt's stored criteria with the thesis sector's branches (each a condition `op value`) and, when
// founder is set, the founder alternative beside the two the hunt starts with.
func criteriaJSON(branches []string, founder bool) string {
	var qs []string
	for _, b := range branches {
		op, val, _ := strings.Cut(b, " ")
		qs = append(qs, fmt.Sprintf(`{"start":{"type":"Company","where":[{"op":%q,"prop":"sector","value":%q}]},"steps":[]}`, op, val))
	}
	alts := `{"anchor":{"decided":{"any":[{"start":{"type":"Company","where":[]},"steps":[{"via":"deal_for","to":"Deal","where":[{"op":"=","prop":"status","value":"passed"}]}]}]}}}`
	if founder {
		alts += `,{"anchor":{"decided":{"any":[{"start":{"type":"Company","where":[]},"steps":[{"via":"founded"},{"via":"founded"},{"via":"deal_for"}]}]}}}`
	}
	return fmt.Sprintf(`{"match":[{"any":[%s],"name":"thesis_sector"},{"any":[{"start":{"type":"Company","where":[{"op":"=","prop":"stage_at_first_seen","value":"seed"}]},"steps":[]}],"name":"seed_eu"}],"alternatives":[%s]}`, strings.Join(qs, ","), alts)
}

// Every phase of a recording keeps the criteria its hunt ran under (revision, thesis sector conditions, founder path)
// and its own coverage, the variants phase's too; a dump that holds no criteria reads as criteria no state matches.
func TestAssembleHoldsEachPhasesHuntCriteria(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	goal := func(rev int, criteria string, cov float64) string {
		return fmt.Sprintf(`{"id":"g","last_hunt":{"outcome":"ran","reached":40,"of":50,"success_coverage":%v},"variants_json":null,"criteria":%s,"criteria_rev":%d}`, cov, criteria, rev)
	}
	base := []string{"contains devtools", "contains dev tools"}
	write("run1.goals.jsonl", goal(1, criteriaJSON(base, false), 0.4096))
	write("run2.goals.jsonl", goal(3, criteriaJSON(append([]string{"contains Developer Tools", "!= crypto devtools"}, base...), true), 0.3918))
	write("old.goals.jsonl", `{"id":"g","last_hunt":{"outcome":"ran","success_coverage":0.4096},"variants_json":null}`)
	write("index.json", `{"fixture":"vc","recordings":[{"name":"vc.model","phases":["run1","run2"],"variants_phase":"run1"},{"name":"vc.old","phases":["old"]}]}`)
	idx, err := LoadIndex(dir)
	if err != nil {
		t.Fatal(err)
	}
	recs, err := Assemble(dir, idx, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := recs["vc.model"].HuntPhases
	want := []HuntPhase{
		{Phase: "run1", Rev: 1, Sector: []string{"contains dev tools", "contains devtools"}, Coverage: &HuntCoverage{SuccessCoverage: 0.4096, Reached: 40, Of: 50}},
		{Phase: "run2", Rev: 3, Sector: []string{"!= crypto devtools", "contains Developer Tools", "contains dev tools", "contains devtools"}, Path: true, Coverage: &HuntCoverage{SuccessCoverage: 0.3918, Reached: 40, Of: 50}},
		{Phase: "run1", Rev: 1, Sector: []string{"contains dev tools", "contains devtools"}, Coverage: &HuntCoverage{SuccessCoverage: 0.4096, Reached: 40, Of: 50}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v\nwant %+v", got, want)
	}
	if c := recs["vc.model"].Coverage; c == nil || c.SuccessCoverage != 0.3918 {
		t.Fatalf("the recording's coverage is the last phase's: %+v", c)
	}
	old := recs["vc.old"].HuntPhases
	if len(old) != 1 || old[0].Rev != 0 || len(old[0].Sector) != 0 {
		t.Fatalf("a dump with no criteria: %+v", old)
	}
	if p := plantedFile(t).CoverageByPhase(old); p[0].OK() || p[0].State != "" {
		t.Fatalf("a phase whose criteria were not recorded matches no state: %+v", p)
	}
}

// A phase whose dump holds no hunt goal row is an entry of its own, never left out: a phase before the last, the last,
// and the variants phase.
func TestAssembleKeepsEveryPhaseEvenWithoutAHuntGoalRow(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	goal := `{"id":"g","last_hunt":{"outcome":"ran","success_coverage":0.4096},"variants_json":null,"criteria":` + criteriaJSON([]string{"contains devtools", "contains dev tools"}, false) + `,"criteria_rev":1}`
	write("a.goals.jsonl", goal)
	write("b.goals.jsonl", goal)
	write("none.goals.jsonl", ``)
	write("index.json", `{"fixture":"vc","recordings":[`+
		`{"name":"last","phases":["a","b","none"]},{"name":"middle","phases":["a","none","b"]},{"name":"variants","phases":["a","b"],"variants_phase":"none"}]}`)
	idx, err := LoadIndex(dir)
	if err != nil {
		t.Fatal(err)
	}
	recs, err := Assemble(dir, idx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string][]string{"last": {"a", "b", "none"}, "middle": {"a", "none", "b"}, "variants": {"a", "b", "none"}} {
		var got []string
		for _, h := range recs[name].HuntPhases {
			got = append(got, h.Phase)
			if h.NoHunt != (h.Phase == "none") {
				t.Errorf("%s: phase %s NoHunt = %t", name, h.Phase, h.NoHunt)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: phases %v, want %v", name, got, want)
		}
	}
	if recs["last"].Coverage != nil {
		t.Fatalf("a last phase with no hunt row has no coverage: %+v", recs["last"].Coverage)
	}
	p := plantedFile(t).CoverageByPhase(recs["last"].HuntPhases)
	if len(p) != 3 || p[2].OK() || p[2].Why == "" || !p[0].OK() {
		t.Fatalf("%+v", p)
	}
}

// The index says why each planted variant the recorder did not confirm was not: a closed reason, read from the index
// the spec writes (a bare list, as the recorder wrote before, reads as not told), and kept in the recording.
func TestAnIndexKeepsWhyAPlantedVariantWasNotConfirmed(t *testing.T) {
	var idx Index
	raw := `{"fixture":"vc","recordings":[{"name":"a","phases":["p"],"confirmed":["V7"],"unconfirmed":{"V6":"refused_for_room"}},{"name":"b","phases":["p"],"unconfirmed":["V6","V7"]}]}`
	if err := json.Unmarshal([]byte(raw), &idx); err != nil {
		t.Fatal(err)
	}
	if got := idx.Recordings[0].Unconfirmed; !reflect.DeepEqual(got, Unconfirmed{"V6": RefusedForRoom}) {
		t.Fatalf("%v", got)
	}
	if got := idx.Recordings[1].Unconfirmed; !reflect.DeepEqual(got, Unconfirmed{"V6": NotTold, "V7": NotTold}) {
		t.Fatalf("%v", got)
	}
	for _, reason := range []Reason{NotProposed, RefusedForRoom, Refused, Undecided} {
		var u Unconfirmed
		if err := json.Unmarshal([]byte(`{"V6":"`+string(reason)+`"}`), &u); err != nil || u["V6"] != reason {
			t.Errorf("%s: %v %v", reason, u, err)
		}
	}
	var u Unconfirmed
	if err := json.Unmarshal([]byte(`{"V6":"the model said it would not fit"}`), &u); err == nil {
		t.Fatalf("a reason outside the closed set was read: %v", u)
	}

	dir := t.TempDir()
	for name, body := range map[string]string{"p.goals.jsonl": `{"id":"g","last_hunt":null,"variants_json":null}`, "index.json": raw} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	loaded, err := LoadIndex(dir)
	if err != nil {
		t.Fatal(err)
	}
	recs, err := Assemble(dir, loaded, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := recs["a"].Unconfirmed; !reflect.DeepEqual(got, Unconfirmed{"V6": RefusedForRoom}) {
		t.Fatalf("the recording does not keep the reason: %v", got)
	}
	out := t.TempDir()
	if _, err := Write(out, recs, false); err != nil {
		t.Fatal(err)
	}
	doc, _ := os.ReadFile(filepath.Join(out, "a.json"))
	if !strings.Contains(string(doc), `"unconfirmed": {`) || !strings.Contains(string(doc), `"V6": "refused_for_room"`) {
		t.Fatalf("%s", doc)
	}
	back, err := LoadDir(out)
	if err != nil || !reflect.DeepEqual(back["a"].Unconfirmed, Unconfirmed{"V6": RefusedForRoom}) {
		t.Fatalf("%v %v", back["a"].Unconfirmed, err)
	}

	both := idx
	both.Recordings = []IndexEntry{{Name: "c", Phases: []string{"p"}, Confirmed: []string{"V6"}, Unconfirmed: Unconfirmed{"V6": Refused}}}
	if _, err := Assemble(dir, both, nil); err == nil || !strings.Contains(err.Error(), "both confirmed and unconfirmed") {
		t.Fatalf("a variant both confirmed and unconfirmed: %v", err)
	}
}
