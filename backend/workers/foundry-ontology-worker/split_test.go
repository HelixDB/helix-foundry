package foundryontologyworker

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

const (
	// splitParent is a finished draft's ontology.toml, and splitDone the same
	// split into core and billing, as the engine writes a partition.
	splitParent = "[types.Account]\nkey = [\"id\"]\n\n[types.Invoice]\nkey = [\"number\"]\n\n[links.billed]\nfrom = \"Invoice\"\nto = \"Account\"\n"
	splitDone   = "[subgraphs.billing]\ndescription = \"Invoices.\"\nuses = [\"core\"]\n\n[subgraphs.core]\ndescription = \"Accounts.\"\nexports = [\"Account\"]\n\n" +
		"[types.Account]\nsubgraph = \"core\"\nkey = [\"id\"]\n\n[types.Invoice]\nsubgraph = \"billing\"\nkey = [\"number\"]\n\n[links.billed]\nfrom = \"Invoice\"\nto = \"Account\"\n"
	splitMappings = "version = \"draft\"\nontology = \"draft\"\n"
)

// newSplitFixture is newRevisionFixture's revision as a partition of a
// parent whose rules aren't all evaluated, with a current load, which a
// split never reads; the engine answers a clean split carrying the parent's
// counts and its open lint.
func newSplitFixture(t *testing.T) (*revisionFixture, *Task, *queue) {
	t.Helper()
	f, task, q := newRevisionFixture(t)
	parent, _ := json.Marshal(ontologyagent.Definition{Format: "agent_bundle", Status: ontologyagent.StatusDone, Rules: &ontologyagent.RuleCounts{Count: 6, Evaluated: 5},
		OntologyTOML: splitParent, MappingsTOML: splitMappings, Draft: json.RawMessage(`{"items":{}}`), Questions: json.RawMessage(`[]`)})
	f.parent.Definition = parent
	f.reply = splitReply(t, splitDone, splitMappings)
	q.pending[0].Input.Revise.Change = model.OntologyPartition{
		Subgraphs: map[string]model.OntologySubgraphPlan{"core": {Description: "Accounts.", Exports: []string{"Account"}}, "billing": {Description: "Invoices.", Uses: []string{"core"}}},
		Homes:     model.OntologyHomes{Types: map[string]string{"Account": "core", "Invoice": "billing"}},
	}
	q.pending[0].Input.DocumentSetIDs = []string{"set-parent"}
	return f, task, q
}

func splitReply(t *testing.T, ontology, mappings string) json.RawMessage {
	t.Helper()
	lint := "rule.x"
	reply, err := json.Marshal(ontologyagent.ReviseResult{Status: ontologyagent.ReviseRevised,
		Definition: &ontologyagent.ReviseDefinition{OntologyTOML: ontology, MappingsTOML: mappings, DraftJSON: `{"items":{}}`, QuestionsJSON: `[]`},
		Rules:      &ontologyagent.RuleCounts{Count: 6, Evaluated: 5},
		Findings:   []ontologyagent.ReviseFinding{{Code: ontologyagent.ReviseLint, ItemID: &lint, Message: "Say what it holds in a sentence."}},
		Cards:      []ontologyagent.ReviseCard{}})
	if err != nil {
		t.Fatal(err)
	}
	return reply
}

func TestReviseSplit(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*revisionFixture, *queue)
		// version: a version is stored; failed: the generation failed for
		// good, saying error; report: the engine's result is stored.
		version, failed, report, called bool
		error                           string
		counted                         string
	}{
		{name: "a clean dry run", change: func(_ *revisionFixture, q *queue) { q.pending[0].Input.Revise.DryRun = true },
			report: true, called: true, counted: "checked"},
		{name: "a created version", version: true, report: true, called: true, counted: "created"},
		{name: "refused", change: func(f *revisionFixture, _ *queue) {
			raw, err := os.ReadFile("../../ontologyagent/testdata/revise-refused-split.json")
			if err != nil {
				t.Fatal(err)
			}
			f.reply = raw
		}, failed: true, report: true, called: true, error: "the ontology agent refused this split; see findings", counted: "refused"},
		{name: "the engine refuses the call", change: func(f *revisionFixture, _ *queue) {
			f.err = status.Error(codes.InvalidArgument, "unknown field `eval`")
		},
			failed: true, called: true, error: "the ontology agent refused the revision call"},
		{name: "a changed prop", change: func(f *revisionFixture, _ *queue) {
			f.reply = splitReply(t, strings.Replace(splitDone, `key = ["number"]`, `key = ["id"]`, 1), splitMappings)
		}, failed: true, called: true, error: "the split changed more than subgraphs; nothing was stored", counted: "changed_more"},
		{name: "a changed mapping", change: func(f *revisionFixture, _ *queue) { f.reply = splitReply(t, splitDone, splitMappings+"\n") },
			failed: true, called: true, error: "the split changed more than subgraphs; nothing was stored", counted: "changed_more"},
		{name: "other subgraphs than the plan's", change: func(f *revisionFixture, q *queue) {
			q.pending[0].Input.Revise.DryRun = true
			f.reply = splitReply(t, strings.Replace(splitDone, "[subgraphs.billing]", "[subgraphs.bills]", 1), splitMappings)
		}, failed: true, called: true, error: "the split changed more than subgraphs; nothing was stored", counted: "changed_more"},
		{name: "an empty change", change: func(_ *revisionFixture, q *queue) { q.pending[0].Input.Revise.Change = model.OntologyPartition{} },
			failed: true, error: "revision input is missing"},
		{name: "no edits", change: func(_ *revisionFixture, q *queue) { q.pending[0].Input.Revise.Change = model.OntologyEdits(nil) },
			failed: true, error: "revision input is missing"},
		{name: "the parent gone", change: func(f *revisionFixture, _ *queue) { f.parent = nil }, failed: true, error: "the parent version is unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, task, q := newSplitFixture(t)
			if tc.change != nil {
				tc.change(f, q)
			}
			before := map[string]float64{}
			for _, outcome := range []string{"checked", "created", "refused", "changed_more"} {
				before[outcome] = testutil.ToFloat64(splits.WithLabelValues(outcome))
			}
			var logs bytes.Buffer
			task.process(log.Into(context.Background(), slog.New(slog.NewJSONHandler(&logs, nil))), q.pending[0])
			got := q.outcomes["revise"]
			if (got.Result != nil) != tc.version || (got.Status == model.OntologyGenerationFailed) != tc.failed || got.RetryAt != nil ||
				(len(got.ReviseResult) > 0) != tc.report || (f.request != nil) != tc.called {
				t.Fatalf("outcome %+v, called %v", got, f.request != nil)
			}
			if tc.error != "" && got.Error != tc.error {
				t.Fatalf("error %q, want %q", got.Error, tc.error)
			}
			// Nothing is measured: no evaluation opened with a load current,
			// no columns, and the plan as the revision stored it.
			if f.evals != 0 {
				t.Fatalf("opened %d evaluations", f.evals)
			}
			if f.request != nil {
				if f.request.Eval != nil || f.request.Columns != nil || !reflectEqual(f.request.Change, q.pending[0].Input.Revise.Change) ||
					f.request.Definition.OntologyTOML != splitParent {
					t.Fatalf("request %+v", f.request)
				}
			}
			for outcome, was := range before {
				if want := was + map[bool]float64{true: 1}[outcome == tc.counted]; testutil.ToFloat64(splits.WithLabelValues(outcome)) != want {
					t.Fatalf("%s counted %v, want %v", outcome, testutil.ToFloat64(splits.WithLabelValues(outcome)), want)
				}
			}
			logged := logs.String()
			if (tc.counted == "changed_more") != strings.Contains(logged, `"level":"ERROR","msg":"ontology revision: the split changed more than subgraphs"`) {
				t.Fatalf("logged %s", logged)
			}
			if tc.counted == "changed_more" && (strings.Contains(logged, "Invoices.") || strings.Contains(logged, "[types")) {
				t.Fatalf("a log holds the ontology: %s", logged)
			}
			if tc.report {
				var report ontologyagent.ReviseResult
				if err := json.Unmarshal(got.ReviseResult, &report); err != nil || report.Definition != nil {
					t.Fatalf("report %s, %v", got.ReviseResult, err)
				}
				if tc.name == "refused" && (len(report.Findings) != 6 || report.Findings[0].Boundary == nil || *report.Findings[0].Boundary != ontologyagent.BoundaryEndNotExported) {
					t.Fatalf("refused report %s", got.ReviseResult)
				}
				// The parent's counts and its lint, as the engine sent them.
				if tc.name != "refused" && (*report.Rules != ontologyagent.RuleCounts{Count: 6, Evaluated: 5} || len(report.Findings) != 1 || report.Findings[0].Code != ontologyagent.ReviseLint) {
					t.Fatalf("clean report %s", got.ReviseResult)
				}
			}
			if tc.version {
				v := got.Result
				var def ontologyagent.Definition
				if err := json.Unmarshal(v.Definition, &def); err != nil {
					t.Fatal(err)
				}
				if def.ParentVersionID != "parent" || def.OntologyTOML != splitDone || def.MappingsTOML != splitMappings ||
					*def.Rules != (ontologyagent.RuleCounts{Count: 6, Evaluated: 5}) || v.Source != model.OntologySourceManual ||
					v.DocumentSetIDs == nil || strings.Join(*v.DocumentSetIDs, ",") != "set-parent" {
					t.Fatalf("version %+v, definition %+v", v, def)
				}
				if declared, err := model.OntologySubgraphs(def.OntologyTOML); err != nil || len(declared) != 2 {
					t.Fatalf("the version declares %+v, %v", declared, err)
				}
			}
		})
	}
}

// The same clean result for edits is still invalid: edits are measured on
// every rule.
func TestReviseEditsRefuseTheParentsCounts(t *testing.T) {
	f, task, q := newRevisionFixture(t)
	f.reply = splitReply(t, splitDone, splitMappings)
	task.process(context.Background(), q.pending[0])
	if got := q.outcomes["revise"]; got.Status != model.OntologyGenerationFailed || got.Error != "the ontology agent returned an invalid revision" {
		t.Fatalf("outcome %+v", got)
	}
}

func reflectEqual(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}
