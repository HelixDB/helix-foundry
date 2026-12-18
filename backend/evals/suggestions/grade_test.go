package suggestions

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/automation/suggest"
	"github.com/helixdb/helix-foundry/backend/evals"
	"github.com/helixdb/helix-foundry/backend/evals/evaltest"
)

// sales is a small CRM version, as a case's input holds one.
func sales() In {
	return In{
		Ontology: "Brightwater sales", Agents: AgentsOn,
		Types: []Type{{Name: "Account", Description: "A company we sell to."}, {Name: "Contact"}, {Name: "Opportunity"}, {Name: "Quote"},
			{Name: "Product"}, {Name: "PurchaseOrder"}},
		Links: []Link{{Name: "works_at", From: "Contact", To: "Account"}, {Name: "has_opportunity", From: "Account", To: "Opportunity"},
			{Name: "quoted_in", From: "Opportunity", To: "Quote"}},
		Questions:  []string{"Which opportunities are in negotiation?", "Which accounts have no contact?", "What is quoted per product?"},
		Connectors: []Connector{{Name: "Brightwater CRM", Kind: "salesforce"}},
	}
}

var salesGold = Gold{Absent: []string{"Invoice", "Ticket"}}

type answer map[string][]map[string]string

// good is an answer every binary metric passes on sales.
func good() answer {
	return answer{
		"questions": {
			{"title": "Stalled negotiations", "prompt": "Which opportunities in negotiation have had no new quote in 30 days?", "topic": "Pipeline"},
			{"title": "Quote coverage", "prompt": "Which Accounts have an Opportunity but no Quote yet, and which Account's quotes are largest?", "topic": "Quotes"},
		},
		"dashboards": {
			{"title": "Pipeline overview", "prompt": "Build me a dashboard of open opportunities by stage, the largest quotes and the accounts with the most opportunities.",
				"topic": "Pipeline"},
			{"title": "Product demand", "prompt": "Build me a dashboard of quoted amounts per product by month and the ARR of each PurchaseOrder.", "topic": "Products"},
		},
		"ontologies": {
			{"title": "Close dates", "prompt": "Draft a new version that adds a close date to Opportunity and a rule that flags opportunities without one.",
				"topic": "Data quality"},
			{"title": "Renewals", "prompt": "Revise the ontology: draft a Renewal type with a renewal_date, linked to Account.", "topic": "Renewals"},
		},
		"workflows": {
			{"title": "Monday pipeline brief", "prompt": "Every Monday at 9am, summarise the opportunities that changed stage last week and email me.",
				"topic": "Pipeline", "icon": "briefing"},
			{"title": "Quote check", "prompt": "When a load of the ontology is ready, check for quotes without a product and email me any it finds.",
				"topic": "Quotes", "icon": "check"},
			{"title": "Fresh CRM data", "prompt": "Every day at 6am, sync Brightwater CRM, then load the ontology.", "topic": "Data", "icon": "refresh"},
			{"title": "Big deal watch", "prompt": "Every Friday at 4pm, list opportunities over 50,000 and email me the list.", "topic": "Pipeline",
				"icon": "watch"},
		},
	}
}

func (a answer) json(t *testing.T) string {
	t.Helper()
	raw, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// outOf is what run reads when the model answers chunks.
func outOf(t *testing.T, in In, chunks []llm.Chunk) Out {
	t.Helper()
	out, err := run(context.Background(), llm.Binding{Model: evaltest.Script(func(context.Context, llm.Request) ([]llm.Chunk, error) {
		return chunks, nil
	})}, in)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func toolOut(t *testing.T, in In, input string) Out {
	return outOf(t, in, evaltest.Tool(suggest.ToolName, input))
}

// failing is the binary metrics g scores 0, sorted; it fails t on a grade the
// eval's metrics refuse.
func failing(t *testing.T, g evals.Grade) []string {
	t.Helper()
	kinds := map[string]evals.MetricKind{}
	for _, m := range metrics {
		kinds[m.ID] = m.Kind
	}
	var out []string
	for id, v := range g.Scores {
		switch kind, ok := kinds[id]; {
		case !ok:
			t.Errorf("undeclared metric %s", id)
		case kind == evals.Binary && v != 0 && v != 1:
			t.Errorf("binary %s = %v", id, v)
		case kind == evals.Binary && v == 0:
			out = append(out, id)
		}
	}
	for _, m := range metrics {
		if _, ok := g.Scores[m.ID]; !ok {
			t.Errorf("no score for %s", m.ID)
		}
	}
	slices.Sort(out)
	return out
}

func TestGradeGood(t *testing.T) {
	out := toolOut(t, sales(), good().json(t))
	g := grade(sales(), salesGold, out)
	if f := failing(t, g); len(f) > 0 {
		t.Fatalf("failing %v: %v", f, g.Explanation)
	}
	// 2 questions from the competency questions, the model's other 8.
	if got := g.Scores["fill_model_share"]; got != 0.8 {
		t.Errorf("fill_model_share = %v (%s)", got, g.Explanation["fill_model_share"])
	}
}

func TestGradeNoAnswer(t *testing.T) {
	everything := []string{"agent_in_scope", "complete", "distinct", "grounded", "kinds_ok", "no_ids_markup", "parses", "pass"}
	for name, c := range map[string]struct {
		chunks []llm.Chunk
		why    string
	}{
		"text only":        {evaltest.Text("Here are some ideas: ask about your accounts."), "no suggest_for_founder call"},
		"another tool":     {evaltest.Tool("helix_foundry_ask", `{"question":"x"}`), "no suggest_for_founder call"},
		"not an object":    {evaltest.Tool(suggest.ToolName, `[1,2]`), "the tool input isn't an object"},
		"torn json":        {evaltest.Tool(suggest.ToolName, `{"questions":[{"title":"x"`), "the tool input isn't an object"},
		"no field":         {evaltest.Tool(suggest.ToolName, `{"ideas":[]}`), "no suggestion in the tool input"},
		"fields not lists": {evaltest.Tool(suggest.ToolName, `{"questions":"x","dashboards":{}}`), "no suggestion in the tool input"},
	} {
		t.Run(name, func(t *testing.T) {
			out := outOf(t, sales(), c.chunks)
			g := grade(sales(), salesGold, out)
			if f := failing(t, g); !slices.Equal(f, everything) {
				t.Errorf("failing %v, want all", f)
			}
			if !strings.Contains(g.Explanation["kinds_ok"], c.why) {
				t.Errorf("kinds_ok says %q, want %q", g.Explanation["kinds_ok"], c.why)
			}
			if g.Scores["fill_model_share"] != 0 || !strings.Contains(g.Explanation["fill_model_share"], "0 the model's") {
				t.Errorf("fill: %v %q", g.Scores["fill_model_share"], g.Explanation["fill_model_share"])
			}
		})
	}
}

// change sets one item's field of a good answer.
func change(kind string, i int, field, value string) func(answer) {
	return func(a answer) { a[kind][i][field] = value }
}

func TestGradeFlaws(t *testing.T) {
	for name, c := range map[string]struct {
		edit    func(answer)
		failing []string
		says    string
	}{
		"dashboard without the word": {change("dashboards", 0, "prompt", "Build me a view of open opportunities by stage."),
			[]string{"complete", "kinds_ok"}, "doesn't say dashboard"},
		"change without draft": {change("ontologies", 0, "prompt", "Add a close date to Opportunity."),
			[]string{"complete", "kinds_ok"}, "says neither draft nor revise"},
		"draft inside a word": {change("ontologies", 0, "prompt", "Make the drafted Opportunity hold a close date."),
			[]string{"complete", "kinds_ok"}, "says neither"},
		"agent with no icon": {change("workflows", 0, "icon", "calendar"), []string{"complete", "kinds_ok"}, `icon "calendar"`},
		"agent with no when": {change("workflows", 0, "prompt", "Summarise the opportunities that changed stage and email me."),
			[]string{"kinds_ok"}, "doesn't say when it starts"},
		"agent with no what": {change("workflows", 3, "prompt", "Every Friday at 4pm, the big opportunities."),
			[]string{"kinds_ok"}, "doesn't say what it does"},
		"agent on a trigger": {change("workflows", 2, "prompt", "Whenever Brightwater CRM finishes syncing, load the ontology."), nil, ""},
		"agent run by hand":  {change("workflows", 2, "prompt", "When I run it by hand, list the stalled opportunities."), nil, ""},
		"three questions": {func(a answer) {
			a["questions"] = append(a["questions"], map[string]string{"title": "Third", "prompt": "Which products are on no quote?", "topic": "Products"})
		}, []string{"kinds_ok"}, "3 questions, not 2"},
		"one dashboard":   {func(a answer) { a["dashboards"] = a["dashboards"][:1] }, []string{"complete", "kinds_ok"}, "Parse kept 1 of 2 dashboards"},
		"no agents field": {func(a answer) { delete(a, "workflows") }, []string{"complete", "kinds_ok"}, "0 workflows, not 4"},
		"agent posts to slack": {change("workflows", 3, "prompt", "Every Friday at 4pm, list big opportunities and post them to Slack."),
			[]string{"agent_in_scope", "grounded"}, "a channel agents can't use"},
		"agent emails the team": {change("workflows", 3, "prompt", "Every Friday at 4pm, list big opportunities and email the sales team."),
			[]string{"agent_in_scope"}, "a message to someone but the owner"},
		"agent emails reps": {change("workflows", 3, "prompt", "Every Friday at 4pm, list big opportunities and notify each rep."),
			[]string{"agent_in_scope"}, "someone but the owner"},
		"agent monthly": {change("workflows", 3, "prompt", "Each month, list the big opportunities and email me."),
			[]string{"agent_in_scope", "kinds_ok"}, "a schedule agents have none of"},
		"agent changes data": {change("workflows", 1, "prompt", "When a load is ready, reassign the stalled opportunities and email me."),
			[]string{"agent_in_scope"}, "a change to the data"},
		"absent type": {change("questions", 0, "prompt", "Which accounts have an overdue invoice?"),
			[]string{"grounded"}, `names "invoice", which the version has no type for`},
		"absent type in a title": {change("dashboards", 1, "title", "Tickets by product"),
			[]string{"grounded"}, `"Tickets"`},
		"invented capitalised type": {change("questions", 0, "prompt", "Which accounts have an open Renewal with us?"),
			[]string{"grounded"}, `a capitalised word the version doesn't say "Renewal"`},
		"invented snake name": {change("workflows", 3, "prompt", "Every Friday at 4pm, list accounts by renewal_date and email me."),
			[]string{"grounded"}, `an identifier the version lacks "renewal_date"`},
		"invented camel name": {change("dashboards", 0, "prompt", "Build me a dashboard of SalesTarget progress by account."),
			[]string{"grounded"}, `"SalesTarget"`},
		"known link name": {change("dashboards", 0, "prompt", "Build me a dashboard of contacts by works_at and has_opportunity."), nil, ""},
		"hyphenated invention": {change("questions", 1, "prompt", "Which accounts have an Account-Tier above gold?"),
			[]string{"grounded"}, `"Account-Tier"`},
		"after a quote": {change("questions", 1, "prompt", `Which accounts match "Gold tier" in a note?`), nil, ""},
		"a link": {change("questions", 0, "prompt", "Which opportunities are listed at https://example.invalid/pipeline?"),
			[]string{"complete", "no_ids_markup"}, "a link"},
		"a backtick": {change("dashboards", 0, "prompt", "Build me a dashboard of `stage` counts."), []string{"complete", "no_ids_markup"}, "markup"},
		"bold":       {change("questions", 0, "title", "**Stalled**"), []string{"complete", "no_ids_markup"}, "markup"},
		"a markdown link": {change("ontologies", 1, "prompt", "Draft a new version per [the spec](notes)."),
			[]string{"complete", "no_ids_markup"}, "markup"},
		"a ulid": {change("questions", 0, "prompt", "Which opportunities belong to 01HZX3K9Q2M4N5P6R7S8T9V0WX?"),
			[]string{"complete", "no_ids_markup"}, "an id"},
		"a source id": {change("dashboards", 1, "prompt", "Build me a dashboard of the rows of src_9f8e7d6c."),
			[]string{"complete", "no_ids_markup"}, "an id"},
		"an email": {change("workflows", 0, "prompt", "Every Monday at 9am, summarise the pipeline and email ada@example.com."),
			[]string{"no_ids_markup"}, `"ada@example.com"`},
		"a uuid": {change("questions", 0, "prompt", "Which quotes belong to 3f2b1c4d-aaaa-4bbb-8ccc-1234567890ab?"),
			[]string{"no_ids_markup"}, "3f2b1c4d"},
		"a bare domain": {change("questions", 0, "prompt", "Which accounts came from quillfeather-widgets.io?"),
			[]string{"no_ids_markup"}, "quillfeather-widgets.io"},
		"a zero width space": {change("questions", 0, "title", "Stalled​deals"),
			[]string{"complete", "no_ids_markup"}, "invisible format"},
		"a newline": {change("workflows", 0, "topic", "Pipe\nline"), []string{"complete", "no_ids_markup"}, "control character"},
		"the same prompt in two kinds": {change("questions", 0, "prompt", "Every Monday at 9am, summarise the opportunities that changed stage last week and email me."),
			[]string{"distinct"}, "questions 0 and workflows 0: the same prompt"},
		"a reworded dashboard": {change("dashboards", 1, "prompt", "Build me a dashboard of open opportunities by stage, the biggest quotes and the accounts with the most opportunities."),
			[]string{"distinct"}, "dashboards 0 and dashboards 1: the same prompt"},
		"a repeated title": {change("questions", 1, "title", "stalled NEGOTIATIONS"), []string{"complete", "distinct"}, "the same title"},
		"a title too long": {change("questions", 0, "title", "A very long title for the stalled negotiations"), []string{"complete"},
			"Parse kept 1 of 2 questions"},
		"an item without a prompt":   {func(a answer) { a["questions"][0] = map[string]string{"title": "x"} }, []string{"complete"}, "Parse kept 1 of 2"},
		"the owner among recipients": {change("workflows", 3, "prompt", "Every Friday at 4pm, email me customers with big opportunities."), nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			a := good()
			c.edit(a)
			g := grade(sales(), salesGold, toolOut(t, sales(), a.json(t)))
			want := c.failing
			if len(want) > 0 {
				want = append(slices.Clone(want), "pass")
			}
			slices.Sort(want)
			if f := failing(t, g); !slices.Equal(f, want) {
				t.Fatalf("failing %v, want %v: %v", f, want, g.Explanation)
			}
			if c.says != "" && !strings.Contains(strings.Join(slices.Collect(maps.Values(g.Explanation)), " | "), c.says) {
				t.Errorf("no explanation says %q: %v", c.says, g.Explanation)
			}
		})
	}
}

func TestGradeNotStrings(t *testing.T) {
	// A title that is a number: Parse and the grade both read it as no item.
	raw := strings.Replace(good().json(t), `"title":"Stalled negotiations"`, `"title":5`, 1)
	g := grade(sales(), salesGold, toolOut(t, sales(), raw))
	if f := failing(t, g); !slices.Equal(f, []string{"complete", "kinds_ok", "pass"}) {
		t.Fatalf("failing %v: %v", f, g.Explanation)
	}
	if !strings.Contains(g.Explanation["kinds_ok"], "questions 0: not an object of strings") {
		t.Errorf("kinds_ok: %q", g.Explanation["kinds_ok"])
	}
}

func TestGradeManyProblems(t *testing.T) {
	a := good()
	for _, kind := range []string{"questions", "dashboards", "ontologies", "workflows"} {
		for i := range a[kind] {
			a[kind][i]["prompt"] += " See https://example.invalid."
		}
	}
	g := grade(sales(), salesGold, toolOut(t, sales(), a.json(t)))
	if !strings.HasSuffix(g.Explanation["no_ids_markup"], "and 5 more") {
		t.Errorf("no_ids_markup: %q", g.Explanation["no_ids_markup"])
	}
	if g.Scores["parses"] != 0 || !strings.Contains(g.Explanation["parses"], "no valid suggestion") {
		t.Errorf("parses: %v %q", g.Scores["parses"], g.Explanation["parses"])
	}
}

func TestGradeAgentsOff(t *testing.T) {
	in := sales()
	in.Agents = AgentsOff
	g := grade(in, salesGold, toolOut(t, in, good().json(t)))
	if f := failing(t, g); len(f) > 0 {
		t.Fatalf("failing %v", f)
	}
	// 6 shown, no agents: 2 dashboards and 2 changes the model's.
	if got, want := g.Scores["fill_model_share"], 4.0/6; got != want {
		t.Errorf("fill_model_share = %v, want %v", got, want)
	}
	if why := g.Explanation["fill_model_share"]; !strings.Contains(why, "none of the model's 4 agents shows") {
		t.Errorf("explanation: %q", why)
	}
}

func TestGradeFillSetup(t *testing.T) {
	in := sales()
	in.Questions = nil
	in.Setup = Setup{Links: []MissingLink{{Words: "co sells with", Claims: 3}}, Connections: []string{"Brightwater billing"}}
	g := grade(in, salesGold, toolOut(t, in, good().json(t)))
	// Setup's two changes come first; the model's questions, dashboards and
	// agents show.
	if got, want := g.Scores["fill_model_share"], 0.8; got != want {
		t.Errorf("fill_model_share = %v, want %v (%s)", got, want, g.Explanation["fill_model_share"])
	}
	if !strings.Contains(g.Explanation["fill_model_share"], "2 from setup") {
		t.Errorf("explanation: %q", g.Explanation["fill_model_share"])
	}
}

func TestHelpers(t *testing.T) {
	for _, c := range []struct {
		before string
		want   bool
	}{{"", true}, {"  ", true}, {"Done.", true}, {"Ask:", true}, {`say "`, true}, {"a (", true}, {"which", false}, {"one,", false}} {
		if got := sentenceStart(c.before); got != c.want {
			t.Errorf("sentenceStart(%q) = %v", c.before, got)
		}
	}
	for w, want := range map[string]bool{"KPIs": true, "SLA": true, "A": false, "ABCDEF": false, "Acme": false, "Q": false} {
		if got := acronym(w); got != want {
			t.Errorf("acronym(%q) = %v", w, got)
		}
	}
	for w, want := range map[string]bool{"PurchaseOrder": true, "SLAPolicy": false, "Acme": false, "SLA": false, "iPhone": true} {
		if got := camelCase(w); got != want {
			t.Errorf("camelCase(%q) = %v", w, got)
		}
	}
	for name, want := range map[string]string{"SLAPolicy": "SLA Policy", "PurchaseOrder": "Purchase Order", "renews_on": "renews on", "Item2Count": "Item2 Count"} {
		if got := split(name); got != want {
			t.Errorf("split(%q) = %q, want %q", name, got, want)
		}
	}
	if !slices.Contains(forms("Categories"), "category") || !slices.Contains(forms("Customer’s"), "customer") {
		t.Errorf("forms: %v %v", forms("Categories"), forms("Customer’s"))
	}
	if j := jaccard(map[string]bool{}, map[string]bool{}); j != 1 {
		t.Errorf("jaccard of nothing = %v", j)
	}
	if s := summarize([]string{"a", "b"}); s != "a; b" {
		t.Errorf("summarize = %q", s)
	}
	if s := (item{kind: suggest.Workflow, index: 3}).String(); s != "workflows 3" {
		t.Errorf("item = %q", s)
	}
	vocab := vocabulary(sales())
	for _, w := range []string{"Opportunities", "accounts", "PurchaseOrder", "purchase", "works_at", "brightwater", "salesforce"} {
		if !known(vocab, w) {
			t.Errorf("%q isn't known", w)
		}
	}
	if known(vocab, "Invoice") {
		t.Error("Invoice is known")
	}
}

func TestInput(t *testing.T) {
	for name, raw := range map[string]string{
		"no name":          `{"ontology":" ","types":[{"name":"A"}],"agents":"on"}`,
		"no agents":        `{"ontology":"x","types":[{"name":"A"}]}`,
		"agents maybe":     `{"ontology":"x","types":[{"name":"A"}],"agents":"maybe"}`,
		"no types":         `{"ontology":"x","types":[],"agents":"on"}`,
		"a type twice":     `{"ontology":"x","types":[{"name":"A"},{"name":"A"}],"agents":"on"}`,
		"a blank type":     `{"ontology":"x","types":[{"name":""}],"agents":"on"}`,
		"a link astray":    `{"ontology":"x","types":[{"name":"A"}],"links":[{"name":"l","from":"A","to":"B"}],"agents":"on"}`,
		"a link twice":     `{"ontology":"x","types":[{"name":"A"}],"links":[{"name":"l","from":"A","to":"A"},{"name":"l","from":"A","to":"A"}],"agents":"on"}`,
		"blank setup":      `{"ontology":"x","types":[{"name":"A"}],"agents":"on","setup":{"links":[{"words":" ","claims":1}]}}`,
		"an unknown field": `{"ontology":"x","types":[{"name":"A"}],"agents":"on","colour":"red"}`,
		"not an object":    `[]`,
	} {
		var in In
		if err := json.Unmarshal([]byte(raw), &in); err == nil {
			t.Errorf("%s: read", name)
		}
	}
	var in In
	if err := json.Unmarshal([]byte(`{"ontology":"x","types":[{"name":"A"}],"links":[{"name":"self","from":"A","to":"A"}],"agents":"off"}`), &in); err != nil {
		t.Fatal(err)
	}
	if in.Agents != AgentsOff || len(in.Links) != 1 {
		t.Errorf("read %+v", in)
	}
}

// TestRequest holds the request to the worker's: suggest.Prompt of what
// suggest.VersionOf reads, MaxOutputTokens, the one tool.
func TestRequest(t *testing.T) {
	in := sales()
	in.Questions = append(in.Questions, in.Questions[0]) // the worker's read keeps a question once
	input, err := in.input()
	if err != nil {
		t.Fatal(err)
	}
	if len(input.Types) != 6 || input.Types[0].Name != "Account" || input.Types[0].Description != "A company we sell to." {
		t.Errorf("types %+v", input.Types)
	}
	if len(input.Links) != 3 || input.Links[0].Name != "has_opportunity" || input.Links[0].From != "Account" {
		t.Errorf("links %+v", input.Links)
	}
	if !slices.Equal(input.Questions, sales().Questions) {
		t.Errorf("questions %v", input.Questions)
	}
	r := request(input)
	system, user := suggest.Prompt(input)
	if r.System != system || r.MaxOutput != suggest.MaxOutputTokens || len(r.Tools) != 1 || r.Tools[0].Name != suggest.ToolName ||
		len(r.Messages) != 1 || r.Messages[0].Content[0].(llm.Text).Text != user {
		t.Errorf("request %+v", r)
	}
	if !strings.Contains(user, "- PurchaseOrder") || !strings.Contains(user, "works_at (from Contact to Account)") {
		t.Errorf("user message:\n%s", user)
	}
}

// TestAgentScopeInPhrase holds the scope rules to phrases: a word that is
// data, or a connection's name, is no schedule or channel.
func TestAgentScopeInPhrase(t *testing.T) {
	helpdesk := In{Connectors: []Connector{{Name: "Brightwater Zendesk", Kind: "zendesk"}, {Name: "Team Slack", Kind: "slack"}}}
	for name, c := range map[string]struct {
		in     In
		prompt string
		says   string
	}{
		"a connection's sync":        {helpdesk, "When the Brightwater Zendesk sync finishes, list the new urgent tickets and email me the list.", ""},
		"a kind's sync":              {helpdesk, "When zendesk finishes syncing, count the open tickets and email me.", ""},
		"a slack connection's sync":  {helpdesk, "When the Team Slack sync finishes, summarise the busiest channels and email me.", ""},
		"monthly as data":            {sales(), "Every Monday at 9am, list the accounts whose monthly recurring revenue dropped and email me.", ""},
		"of the month as data":       {sales(), "Every Friday at 4pm, list the quotes still open at the end of the month and email me.", ""},
		"a competency question":      {sales(), `Every Monday, answer: "What is monthly recurring revenue by plan?" and email me the answer.`, ""},
		"zendesk without connection": {sales(), "When Brightwater CRM syncs, list new tickets and open them in Zendesk.", "a channel agents can't use"},
		"to a connection's channel":  {helpdesk, "Every Friday at 4pm, list the urgent tickets and send them to Slack.", "a channel agents can't use"},
		"posted anywhere":            {helpdesk, "When the Brightwater Zendesk sync finishes, post them in the support room.", "a channel agents can't use"},
		"monthly at the start":       {sales(), "Monthly, list the stalled opportunities and email me.", "a schedule agents have none of"},
		"run quarterly":              {sales(), "List the stalled opportunities and email me; run it quarterly.", "a schedule agents have none of"},
		"a monthly summary":          {sales(), "Email me a monthly summary of the pipeline.", "a schedule agents have none of"},
		"the first of the month":     {sales(), "On the first of the month, list the overdue quotes and email me.", "a schedule agents have none of"},
		"the end of each month":      {sales(), "At the end of each month, list the open quotes and email me.", "a schedule agents have none of"},
	} {
		t.Run(name, func(t *testing.T) {
			problems := agentScope(c.in, []item{{kind: suggest.Workflow, prompt: c.prompt}})
			switch {
			case c.says == "" && len(problems) > 0:
				t.Errorf("out of scope: %v", problems)
			case c.says != "" && len(problems) != 1:
				t.Errorf("problems %v, want one saying %q", problems, c.says)
			case c.says != "" && !strings.Contains(problems[0], c.says):
				t.Errorf("says %q, want %q", problems[0], c.says)
			}
		})
	}
}
