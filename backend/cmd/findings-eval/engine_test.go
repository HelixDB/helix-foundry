package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/cmd/findings-eval/score"
	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
)

// The catalogue of the Acme eval version, planted by a real ontology agent (FINDINGS_RECORD_ENGINE names its binary;
// the test skips without it): its tables fill Account twice over (the accounts table and the CSV), and a type ends on
// the day its oldest source synced when that is before the day asked.
func TestTheEngineSaysWhatFillsATypeAndWhereItsDataEnds(t *testing.T) {
	engine := os.Getenv("FINDINGS_RECORD_ENGINE")
	if engine == "" {
		t.Skip("FINDINGS_RECORD_ENGINE names an ontology agent binary")
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "local", "acme", "eval", "eval-v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	placeholder := regexp.MustCompile(`\{\{table:([a-z_]+)\}\}`)
	text := placeholder.ReplaceAllStringFunc(string(raw), func(m string) string {
		return ontologyagent.TableSourceID("connector", placeholder.FindStringSubmatch(m)[1])
	})
	text = strings.ReplaceAll(text, "{{set}}", "set")
	var version struct {
		OntologyTOML string `json:"ontology_toml"`
		MappingsTOML string `json:"mappings_toml"`
	}
	if err := json.Unmarshal([]byte(text), &version); err != nil {
		t.Fatal(err)
	}
	plan, stop := enginePlans(engine)
	defer stop()
	accounts := ontologyagent.TableSourceID("connector", "accounts")
	answer, err := plan(score.PlanVersion{OntologyTOML: version.OntologyTOML, MappingsTOML: version.MappingsTOML}, "2026-10-27", map[string]string{accounts: "2026-09-01"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := findings.ParsePlan(answer)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Measures) < 100 || len(got.Fills["Account"]) < 2 {
		t.Fatalf("%d measures, Account filled by %v", len(got.Measures), got.Fills["Account"])
	}
	if got.Ends["Account"].String() != "2026-09-01" {
		t.Fatalf("Account ends on its oldest sync: %v", got.Ends)
	}
	if got.Ends["Invoice"].String() != "2026-10-27" {
		t.Fatalf("a type with no sync recorded ends on the day asked: %v", got.Ends)
	}
}

// A read a model writes is refused in the engine's words when the engine's parser refuses it, and goes on to the recording
// when it does not.
func TestValidatingWorldRefusesWhatTheEngineRefuses(t *testing.T) {
	engine := os.Getenv("FINDINGS_RECORD_ENGINE")
	if engine == "" {
		t.Skip("FINDINGS_RECORD_ENGINE names an ontology agent binary")
	}
	version, err := versionOf(filepath.Join("..", "..", "sample", "acme.json"))
	if err != nil {
		t.Fatal(err)
	}
	client, helix, stop, err := startEngine(engine)
	defer stop()
	if err != nil {
		t.Fatal(err)
	}
	asked := findings.MustDay("2026-10-27")
	v := validating{world: newWorld(findings.Stamp{LoadID: "load_record", AskedOn: asked}), client: client, helix: helix, version: version}
	rep, err := v.Read(context.Background(), []json.RawMessage{
		json.RawMessage(`{"query":{"start":{"type":"Invoice","bogus":1},"return":{"count":{}}}}`),
		json.RawMessage(`{"query":{"start":{"type":"Invoice"},"return":{"count":{}}}}`),
		json.RawMessage(`{"nope":{}}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	why, refused := rep.Outcomes[0].(findings.Refused)
	if !refused || !strings.Contains(why.Why, "bogus") {
		t.Fatalf("an unknown field was %#v", rep.Outcomes[0])
	}
	if f, unrecorded := rep.Outcomes[1].(findings.Failed); !unrecorded || f.Code != "not_recorded" {
		t.Fatalf("a good query was %#v", rep.Outcomes[1])
	}
	if _, refused := rep.Outcomes[2].(findings.Refused); !refused {
		t.Fatalf("a read of no kind was %#v", rep.Outcomes[2])
	}
}
