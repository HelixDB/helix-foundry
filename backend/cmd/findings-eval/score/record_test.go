package score

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const dumpMeasureLine = `{"key":"count|Invoice","identity":"count|Invoice","family":"volume","basis":"b","read":{"query":{"start":{"type":"Invoice","where":[],"ids":null,"text":null},"return":{"count":{"distinct_at":null}},"tag":"count|Invoice"}},` +
	`"answer":{"kind":"query","query_echo":{},"result":{"kind":"count","count":560},"stats":{"matched":1,"patterns":1,"terminal":"store"}},"failure":null,"unfilled":false,"time_dependent":false,` +
	`"load_id":"load1","load_rev":7,"version_id":"v1","asked_on":"2026-11-03","prev_basis":"b","prev_answer":{"kind":"query","query_echo":{},"result":{"kind":"count","count":412},"stats":{"matched":1,"patterns":1,"terminal":"store"}},` +
	`"prev_unfilled":false,"prev_time_dependent":false,"prev_load_id":"load0","prev_load_rev":3,"prev_version_id":"v1","prev_asked_on":"2026-10-27"}`

func TestAssembleAndRecordAgain(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("run1.measures.jsonl", dumpMeasureLine)
	write("run1.findings.jsonl", `{"fingerprint":"f1","kind":"lead","family":"hunt","origin":"seeded","challenge":"none","status":"new","goal_id":"g","subject_id":"a.example","text_json":[{"text":"x"}],"body_json":{},"targets_json":[],"quoted_docs":[]}`+"\n"+
		`{"fingerprint":"f2","kind":"lead","family":"hunt","origin":"seeded","challenge":"none","status":"dismissed","goal_id":"g","subject_id":"b.example","text_json":[],"body_json":{},"targets_json":[],"quoted_docs":[]}`)
	write("run1.runs.jsonl", `{"id":"r1","load_id":"load1","load_rev":7,"version_id":"v1","asked_on":"2026-11-03","status":"published","coverage":{}}`)
	write("run1.goals.jsonl", `{"id":"g","last_hunt":{"outcome":"ran","reached":40,"of":50,"success_coverage":0.5},"variants_json":null}`)
	write("run2.findings.jsonl", `{"fingerprint":"f1","kind":"lead","status":"new","subject_id":"a.example","text_json":[],"body_json":{},"targets_json":[],"quoted_docs":["quote"]}`)
	write("index.json", `{"fixture":"vc","recordings":[{"name":"vc.noai","phases":["run1","run2"]}]}`)
	idx, err := LoadIndex(dir)
	if err != nil {
		t.Fatal(err)
	}
	recs, err := Assemble(dir, idx)
	if err != nil {
		t.Fatal(err)
	}
	r := recs["vc.noai"]
	// the last phase has no measures: its recording is of its findings, and each phase's open leads are a run
	if len(r.Runs) != 2 || r.Runs[0].Leads[0] != "a.example" || len(r.Runs[0].Leads) != 1 || !r.Leads[0].CitesQuote {
		t.Fatalf("%+v", r)
	}
	idx.Recordings[0].Phases = []string{"run1"}
	recs, _ = Assemble(dir, idx)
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
