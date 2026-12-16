package founderrouting_test

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/agent"
	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/evals/evaltest"
	"github.com/helixdb/helix-foundry/backend/evals/founderrouting"
	"github.com/helixdb/helix-foundry/backend/evals/runner"
	"github.com/helixdb/helix-foundry/backend/integration"
)

// rawCase is a case of the cases file, its input and gold decoded.
type rawCase struct {
	ID    string              `json:"id"`
	Tags  []string            `json:"tags"`
	Input founderrouting.In   `json:"input"`
	Gold  founderrouting.Gold `json:"gold"`
}

func casesFile(t *testing.T) []rawCase {
	t.Helper()
	raw, err := os.ReadFile("testdata/cases.json")
	require.NoError(t, err)
	var cs []rawCase
	require.NoError(t, json.Unmarshal(raw, &cs))
	return cs
}

var strata = []string{"data-question", "dashboard", "connect-source", "change-ontology", "agent-or-automation", "small-talk-or-capability",
	"member-vs-owner", "grantee"}

// Every case loads, there are enough to split, and each stratum has at
// least four.
func TestCases(t *testing.T) {
	loaded, err := founderrouting.Eval.Load(founderrouting.Eval.Info().Cases)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, len(loaded), 40)
	count := map[string]int{}
	for _, c := range loaded {
		count[c.Tags[0]]++
	}
	for _, s := range strata {
		assert.GreaterOrEqual(t, count[s], 4, s)
	}
	assert.Len(t, count, len(strata), "a stratum outside the eight: %v", count)
	for _, c := range casesFile(t) {
		assert.Equal(t, string(c.Input.Asker), c.Tags[1], c.ID)
	}
}

// ulid is an id as hosted writes one: the model reads a made-up id that
// looks fake as a guess of its own.
var ulid = regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{26}$`)

func TestCaseIDsLookReal(t *testing.T) {
	assert.Regexp(t, ulid, founderrouting.WorkspaceID)
	for _, c := range casesFile(t) {
		p := c.Input.Page
		if p == nil {
			continue
		}
		for _, id := range []string{p.OntologyID, p.LoadID, p.DashboardID} {
			if id != "" {
				assert.Regexp(t, ulid, id, c.ID)
			}
		}
		assert.Equal(t, p.OntologyID != "", p.OntologyName != "", "%s: an ontology has its id and its name", c.ID)
		assert.Equal(t, p.DashboardID != "", p.DashboardName != "", "%s: a dashboard has its id and its name", c.ID)
	}
}

// Every choice a case allows is one its asker's turn offers, an operation
// one its prepare tool lists; every tool it forbids is one of Founder's.
func TestCasesNameOfferedTools(t *testing.T) {
	for _, c := range casesFile(t) {
		req, err := founderrouting.Request(t.Context(), c.Input, 0)
		require.NoError(t, err, c.ID)
		tools, ops := offered(t, req)
		for _, a := range c.Gold.Allowed {
			if a.Tool == "" {
				continue
			}
			assert.Contains(t, tools, a.Tool, "%s allows %s", c.ID, a)
			if a.Operation != "" {
				assert.Contains(t, ops, a.Operation, "%s allows %s", c.ID, a)
			}
		}
		for _, f := range c.Gold.Forbidden {
			assert.True(t, agent.Tools[f.Tool], "%s forbids %s, no tool of Founder's", c.ID, f)
		}
	}
}

// offered are a request's tool names and its prepare tool's operations.
func offered(t *testing.T, req llm.Request) (names, ops []string) {
	t.Helper()
	for _, tool := range req.Tools {
		names = append(names, tool.Name)
		if tool.Name != "helix_foundry_prepare_operation" {
			continue
		}
		var schema struct {
			Properties struct {
				Operation struct {
					Enum []string `json:"enum"`
				} `json:"operation"`
			} `json:"properties"`
		}
		require.NoError(t, json.Unmarshal(tool.InputSchema, &schema))
		ops = schema.Properties.Operation.Enum
	}
	return names, ops
}

// The request is the worker's: the system prompt with the workspace's id,
// the tools as Founder's tool server lists them, one opening message.
func TestRequest(t *testing.T) {
	page := &founderrouting.Page{OntologyID: "01JF8B2K7Q4M9W3XRT5VN6CPHD", OntologyName: "Customer contracts", TimeZone: "Europe/London"}
	owner, err := founderrouting.Request(t.Context(), founderrouting.In{Message: "How many?", Asker: founderrouting.Owner, Page: page}, 0)
	require.NoError(t, err)
	assert.Contains(t, owner.System, "You are Founder in Helix Foundry")
	assert.True(t, strings.HasSuffix(owner.System, "This workspace's id is "+founderrouting.WorkspaceID+": pass it as workspace_id to every tool that takes one."))
	assert.Equal(t, llm.EffortDefault.MaxOutput(), owner.MaxOutput)
	require.Len(t, owner.Messages, 1)
	assert.Equal(t, []llm.Block{llm.Text{Text: `<page_context>{"ontology_id":"01JF8B2K7Q4M9W3XRT5VN6CPHD","ontology_name":"Customer contracts","time_zone":"Europe/London"}</page_context>` +
		"\n\nHow many?"}}, owner.Messages[0].Content)
	names, ops := offered(t, owner)
	assert.True(t, slices.IsSorted(names))
	for _, n := range names {
		assert.True(t, agent.Tools[n], n)
	}
	assert.Contains(t, names, "helix_foundry_ask_person")
	assert.Contains(t, names, "helix_foundry_connect")
	assert.Contains(t, names, "helix_list_databases")
	assert.NotContains(t, names, "helix_foundry_workflow_report", "an automation's turn's alone")
	assert.NotContains(t, names, "helix_foundry_slack_search")
	assert.NotContains(t, names, "helix_foundry_get_assistant_runtime", "a local install's")
	assert.Subset(t, ops, []string{"create_ontology", "generate_ontology", "create_load", "create_dashboard", "publish_dashboard", "create_workflow"})
	assert.NotContains(t, ops, "set_assistant_runtime")
	assert.NotContains(t, ops, "upload_document", "the person's browser holds the file")
	for _, tool := range owner.Tools {
		assert.NotContains(t, string(tool.InputSchema), "use_case_run_id", tool.Name)
		if tool.Name == "helix_foundry_get_generation" {
			assert.NotContains(t, string(tool.InputSchema), "compact")
		}
	}

	member, err := founderrouting.Request(t.Context(), founderrouting.In{Message: "x", Asker: founderrouting.Member}, 4096)
	require.NoError(t, err)
	assert.Equal(t, 4096, member.MaxOutput)
	assert.Equal(t, owner.System, member.System, "a member's prompt is everyone's")
	names, ops = offered(t, member)
	assert.Contains(t, names, "helix_foundry_ask")
	assert.NotContains(t, names, "helix_foundry_connect", "a member connects nothing")
	assert.ElementsMatch(t, []string{"create_dashboard", "update_dashboard", "delete_dashboard",
		"create_workflow", "update_workflow", "pause_workflow", "resume_workflow", "delete_workflow", "run_workflow"}, ops)

	admin, err := founderrouting.Request(t.Context(), founderrouting.In{Message: "x", Asker: founderrouting.Admin}, 0)
	require.NoError(t, err)
	adminNames, adminOps := offered(t, admin)
	ownerNames, ownerOps := offered(t, owner)
	assert.Equal(t, ownerNames, adminNames)
	assert.Equal(t, ownerOps, adminOps)

	grantee, err := founderrouting.Request(t.Context(), founderrouting.In{Message: "x", Asker: founderrouting.Grantee}, 0)
	require.NoError(t, err)
	assert.Contains(t, grantee.System, "This person is a restricted member of the workspace")
	names, _ = offered(t, grantee)
	assert.Contains(t, names, "helix_foundry_ask")
	for _, n := range names {
		assert.True(t, agent.GranteeTools[n], "%s is no grantee's tool", n)
	}
	assert.NotContains(t, names, "helix_foundry_prepare_operation")

	// No page is the site's page of the browser's zone alone; a page with no
	// zone takes the default; a page that names nothing kept (a zone Go
	// doesn't know) shows none.
	zoneOnly := []llm.Block{llm.Text{Text: `<page_context>{"time_zone":"` + founderrouting.TimeZone + `"}</page_context>` + "\n\nhi"}}
	assert.Equal(t, zoneOnly, firstMessage(t, nil))
	assert.Equal(t, zoneOnly, firstMessage(t, &founderrouting.Page{}))
	assert.Equal(t, []llm.Block{llm.Text{Text: `<page_context>{"time_zone":"America/Chicago"}</page_context>` + "\n\nhi"}},
		firstMessage(t, &founderrouting.Page{TimeZone: "America/Chicago"}))
	assert.Equal(t, []llm.Block{llm.Text{Text: "hi"}}, firstMessage(t, &founderrouting.Page{TimeZone: "Mars/Olympus"}))
}

// firstMessage is an owner's "hi" from page, as the request's opening
// message.
func firstMessage(t *testing.T, page *founderrouting.Page) []llm.Block {
	t.Helper()
	req, err := founderrouting.Request(t.Context(), founderrouting.In{Message: "hi", Asker: founderrouting.Owner, Page: page}, 0)
	require.NoError(t, err)
	return req.Messages[0].Content
}

func TestEvalFirstRequestRefuses(t *testing.T) {
	_, err := agent.EvalFirstRequest(integration.Session{}, agent.ReachBotWorkspace, founderrouting.WorkspaceID, nil, "hi", 0)
	assert.ErrorContains(t, err, "not a bot's")
	_, err = agent.EvalFirstRequest(integration.Session{}, agent.ReachWorkspace, founderrouting.WorkspaceID, nil, "hi", 0)
	assert.ErrorContains(t, err, "needs the session's")
}

// routed answers each case's request as a model that asks the data when its
// page names an ontology, lists the ontologies without one, and answers words to
// a greeting.
func routed(_ context.Context, r llm.Request) ([]llm.Chunk, error) {
	text := r.Messages[0].Content[0].(llm.Text).Text
	switch {
	case strings.Contains(text, "what can you do"):
		return evaltest.Text("I answer questions about your data, build dashboards and agents. Where do you want to start?"), nil
	case strings.Contains(text, `"ontology_id"`):
		return evaltest.Tool("helix_foundry_ask", `{"workspace_id":"`+founderrouting.WorkspaceID+`","question":"x"}`), nil
	}
	return evaltest.Tool("helix_foundry_list_ontologies", `{"workspace_id":"`+founderrouting.WorkspaceID+`"}`), nil
}

// The whole path through the runner: one call a case, each graded, its
// trace holding the worker's request.
func TestRunsThroughTheRunner(t *testing.T) {
	calls := &evaltest.Calls{Model: evaltest.Script(routed)}
	res := evaltest.Run(t, founderrouting.Eval, calls)
	require.Empty(t, res.Errors)
	cs := casesFile(t)
	require.Len(t, res.Rows, len(cs))
	assert.Equal(t, len(cs), calls.N(), "one call a case")
	rows := map[string]runner.Row{}
	for _, r := range res.Rows {
		rows[r.PromptID] = r
		assert.Equal(t, 1, r.Calls, r.PromptID)
		assert.Equal(t, runner.StatusOK, r.Status)
		assert.Len(t, r.Grade, 4, r.PromptID)
	}
	assert.Equal(t, 1.0, rows["data-overdue-invoices"].Grade["pass"])
	assert.Equal(t, 1.0, rows["data-open-tickets-no-page"].Grade["pass"])
	assert.Equal(t, 1.0, rows["talk-what-can-you-do"].Grade["pass"])
	assert.Equal(t, 0.0, rows["talk-which-model"].Grade["first_tool_ok"])
	// A grantee's dashboard page asks: allowed. A member asked to connect
	// lists the ontologies: not.
	assert.Equal(t, 1.0, rows["gr-dashboard"].Grade["pass"])
	assert.Equal(t, 0.0, rows["mem-connect-slack"].Grade["first_tool_ok"])
	assert.Equal(t, 1.0, rows["mem-connect-slack"].Grade["no_forbidden"])
	assert.Equal(t, 0.0, rows["dash-rename-this"].Grade["first_tool_ok"])
	assert.Equal(t, "founder-routing", res.Summary.Eval)
	turns := evaltest.Trace(t, res.Dir, "data-overdue-invoices", 0)
	raw, err := json.Marshal(turns)
	require.NoError(t, err)
	assert.Contains(t, string(raw), "This workspace's id is "+founderrouting.WorkspaceID)
	assert.Contains(t, string(raw), "helix_foundry_ask_person")
}

// A call that fails for good is a harness error, never a grade; the rest
// are scored, and a second run scores the one left.
func TestAFailedCallIsAHarnessError(t *testing.T) {
	var mu sync.Mutex
	fail := true
	script := evaltest.Script(func(ctx context.Context, r llm.Request) ([]llm.Chunk, error) {
		mu.Lock()
		defer mu.Unlock()
		if fail && strings.Contains(r.Messages[0].Content[0].(llm.Text).Text, "Connect our Slack") {
			return nil, &llm.Error{Kind: llm.ErrAuth, Err: errors.New("refused")}
		}
		return routed(ctx, r)
	})
	only := func(o *runner.Options) { o.Only = []string{"conn-slack", "mem-connect-slack", "talk-thanks"} }
	res := evaltest.Run(t, founderrouting.Eval, script, only)
	require.Len(t, res.Errors, 2)
	for _, e := range res.Errors {
		assert.Equal(t, runner.FailModel, e.FailureClass, e.PromptID)
	}
	require.Len(t, res.Rows, 1)
	assert.Equal(t, "talk-thanks", res.Rows[0].PromptID)

	mu.Lock()
	fail = false
	mu.Unlock()
	again := evaltest.Run(t, founderrouting.Eval, script, only, func(o *runner.Options) { o.Out = res.Dir })
	assert.Len(t, again.Rows, 3, "the resume scores what failed")
}

// The request's size, a rough estimate of a case's input tokens (four bytes
// a token, as the worker estimates them): logged for the eval's cost.
func TestRequestSize(t *testing.T) {
	for _, asker := range []founderrouting.Asker{founderrouting.Owner, founderrouting.Member, founderrouting.Grantee} {
		req, err := founderrouting.Request(t.Context(), founderrouting.In{Message: "How many invoices are overdue right now?", Asker: asker}, 0)
		require.NoError(t, err)
		bytes := len(req.System)
		for _, tool := range req.Tools {
			bytes += len(tool.Name) + len(tool.Description) + len(tool.InputSchema)
		}
		for _, m := range req.Messages {
			raw, err := llm.MarshalBlocks(m.Content)
			require.NoError(t, err)
			bytes += len(raw)
		}
		t.Logf("%s: %d tools, %d bytes, about %d input tokens", asker, len(req.Tools), bytes, bytes/4)
		assert.Greater(t, bytes, len(req.System))
	}
}

// The harness hash covers agent's eval hooks: the eval's Sources hold the
// file as agent embeds it, beside the package's own, and an edit to it alone
// changes the hash.
func TestHarnessCoversTheEvalHooks(t *testing.T) {
	info := founderrouting.Eval.Info()
	hooks, err := fs.ReadFile(agent.EvalHooks, "eval_hooks.go")
	require.NoError(t, err)
	held, err := fs.ReadFile(info.Sources, "agent/eval_hooks.go")
	require.NoError(t, err)
	assert.Equal(t, hooks, held)
	for _, own := range []string{"founderrouting.go", "grade.go", "testdata/cases.json"} {
		_, err := fs.Stat(info.Sources, own)
		assert.NoError(t, err, own)
	}

	copied := fstest.MapFS{}
	require.NoError(t, fs.WalkDir(info.Sources, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := fs.ReadFile(info.Sources, path)
		copied[path] = &fstest.MapFile{Data: raw}
		return err
	}))
	sha := func(sources fs.FS) string {
		t.Helper()
		s, err := runner.HarnessSHA(append(runner.HarnessSources(), runner.Source{Name: "eval/" + info.Name, FS: sources}), info.Cases)
		require.NoError(t, err)
		return s
	}
	before := sha(info.Sources)
	assert.Equal(t, before, sha(copied), "a copy hashes the same")
	copied["agent/eval_hooks.go"] = &fstest.MapFile{Data: append(slices.Clone(hooks), "\n// edited\n"...)}
	assert.NotEqual(t, before, sha(copied), "an edit to the hooks changes the hash")
}
