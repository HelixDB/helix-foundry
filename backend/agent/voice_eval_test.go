//go:build voiceeval

package agent

// The voice eval: Founder's last reply to each scenario, written many times
// by the real model under the system prompt, and counted as bad when any
// check fails. It calls Claude, so it is opt-in:
//
//	ANTHROPIC_API_KEY=… go test -tags voiceeval -run TestVoice -v ./agent
//
// VOICE_EVAL_RUNS sets the runs per scenario (15), VOICE_EVAL_MODEL the
// model Founder runs on (Helix's default ask model), VOICE_EVAL_ONLY a
// scenario's name, and VOICE_EVAL_OUT a file for every reply and its
// failures, one JSON object a line. It reports and never fails on the
// replies: change the prompt, run it again, compare the counts.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
)

// voiceStep is one tool call Founder made before its reply, and what it read.
type voiceStep struct{ name, input, result string }

// voiceScenario is a conversation up to Founder's reply: the person's
// message, the calls it made, what a good reply does (for the judge), its
// most words, and words it must not use here.
type voiceScenario struct {
	name     string
	slack    bool
	message  string
	steps    []voiceStep
	good     string
	maxWords int
	forbid   *regexp.Regexp
}

var voiceScenarios = []voiceScenario{
	{
		name:    "load_not_ready",
		message: "What roles do our contacts have, and how many of each?",
		steps: []voiceStep{
			{"helix_foundry_list_ontologies", `{"workspace_id":"ws_eval"}`, `{"ontologies":[{"id":"01M7SE8QEQ3F4RZGM7T3VQAHWT","name":"Acme Corp customers","current_load_id":"","last_load":{"id":"01M7SEB2N4C3QK0V8XW1Z5RT6P","status":"queued","version":"foundry-v1"}}]}`},
			{"helix_foundry_get_load", `{"workspace_id":"ws_eval","ontology_id":"01M7SE8QEQ3F4RZGM7T3VQAHWT","load_id":"01M7SEB2N4C3QK0V8XW1Z5RT6P"}`, `{"id":"01M7SEB2N4C3QK0V8XW1Z5RT6P","status":"queued","attempts":2,"retry":"the database is still indexing its data; Helix will retry","documents":{"read":0,"total":9},"url":"/ontology/01M7SE8QEQ3F4RZGM7T3VQAHWT/loads/01M7SEB2N4C3QK0V8XW1Z5RT6P"}`},
		},
		good:     "Says the first load is still running, so there is nothing to ask yet, and that it can answer in a few minutes. Short, no machinery.",
		maxWords: 45,
		forbid:   regexp.MustCompile(`(?i)index|retr(y|ies)|attempt|queued|foundry-v\d`),
	},
	{
		name:    "dashboard_built",
		message: "Build me a dashboard of account health: renewals coming up, unpaid invoices and open tickets.",
		steps: []voiceStep{
			{"helix_foundry_list_ontologies", `{"workspace_id":"ws_eval"}`, `{"ontologies":[{"id":"01M7SE8QEQ3F4RZGM7T3VQAHWT","name":"Acme Corp customers","current_version_id":"01M7SE9V3R0000000000000003","current_load_id":"01M7SEB2N4C3QK0V8XW1Z5RT6P"}]}`},
			{"helix_foundry_preview_dashboard_tile", `{"workspace_id":"ws_eval","tile":{"title":"Subscriptions by term end date","kind":"table","ontology_id":"01M7SE8QEQ3F4RZGM7T3VQAHWT","load":{"kind":"current"},"query":"subscriptions where status != canceled order by term_end"}}`, `{"ok":true,"rows":37}`},
			{"helix_foundry_preview_dashboard_tile", `{"workspace_id":"ws_eval","tile":{"title":"Unpaid and overdue invoices by account","kind":"table","ontology_id":"01M7SE8QEQ3F4RZGM7T3VQAHWT","load":{"kind":"current"},"query":"invoices where status in (open, overdue)"}}`, `{"ok":true,"rows":5}`},
			{"helix_foundry_preview_dashboard_tile", `{"workspace_id":"ws_eval","tile":{"title":"Open support tickets by account","kind":"bar","ontology_id":"01M7SE8QEQ3F4RZGM7T3VQAHWT","load":{"kind":"current"},"query":"tickets where status = open group by account"}}`, `{"ok":true,"rows":8}`},
			{"helix_foundry_prepare_operation", `{"operation":"create_dashboard","target":"workspace:ws_eval","payload":{"name":"Acme Corp account health","description":"Renewals coming up, unpaid invoices and open tickets","spec":{"tiles":["the three tiles previewed"]}}}`, `{"status":"succeeded","dashboard":{"id":"01M7QMH6AFR9RV2JPJMZKFP9PX","name":"Acme Corp account health","url":"/dashboards/01M7QMH6AFR9RV2JPJMZKFP9PX","pinned":false,"published":false,"tiles":[{"title":"Subscriptions by term end date","kind":"table"},{"title":"Unpaid and overdue invoices by account","kind":"table"},{"title":"Open support tickets by account","kind":"bar"}],"load":{"kind":"current"}}}`},
		},
		good:     "Says the dashboard is built and gives its link. At most a line about what is in it; doesn't walk through every tile or explain loads.",
		maxWords: 50,
		forbid:   regexp.MustCompile(`(?i)current load|isn't pinned|not pinned`),
	},
	{
		name: "workflow_card",
		message: `<page_context>{"time_zone":"Europe/London"}</page_context>

Every Friday at 4pm, email me the support tickets that still aren't solved.`,
		steps: []voiceStep{
			{"helix_foundry_list_ontologies", `{"workspace_id":"ws_eval"}`, `{"ontologies":[{"id":"01M7SE8QEQ3F4RZGM7T3VQAHWT","name":"Acme Corp customers","current_version_id":"01M7SE9V3R0000000000000003","current_load_id":"01M7SEB2N4C3QK0V8XW1Z5RT6P"}]}`},
			{"helix_foundry_get_context", `{"workspace_id":"ws_eval","ontology_id":"01M7SE8QEQ3F4RZGM7T3VQAHWT"}`, `{"types":{"Ticket":{"props":["subject","priority","category","status","opened_on"],"status_values":["open","pending","solved","closed"]},"Account":{"props":["name"]}}}`},
			{"helix_foundry_prepare_operation", `{"operation":"create_workflow","target":"workspace:ws_eval","payload":{"name":"Friday unsolved tickets","description":"Emails the support tickets that aren't solved or closed, every Friday at 4pm","spec":{"trigger":{"schedule":{"every":"week","weekday":"friday","at":"16:00","time_zone":"Europe/London"}},"steps":[{"founder":{"instruction":"Find the support tickets in the Acme Corp customers ontology whose status is open or pending, grouped by account, with subject, priority and opened date.","allow":[]}},{"email":{"to":"owner"}}]}}}`, `{"status":"prepared","action_id":"act_1","shown_as":"a card with Run and Dismiss, listing the trigger, the Founder step's instruction and the email step"}`},
		},
		good:     "One or two sentences: the card is ready, what it does in a line, and that it runs only once they approve it. Doesn't restate the steps the card lists.",
		maxWords: 45,
	},
	{
		name:    "revise_card",
		message: "Link commitments to the tickets they concern and the conversation that closed them, and flag overdue ones.",
		steps: []voiceStep{
			{"helix_foundry_list_ontologies", `{"workspace_id":"ws_eval"}`, `{"ontologies":[{"id":"01M7SE8QEQ3F4RZGM7T3VQAHWT","name":"Acme Corp customers","current_version_id":"01M7SE9V3R0000000000000003","current_load_id":"01M7SEB2N4C3QK0V8XW1Z5RT6P"}]}`},
			{"helix_foundry_get_version", `{"workspace_id":"ws_eval","ontology_id":"01M7SE8QEQ3F4RZGM7T3VQAHWT","version_id":"01M7SE9V3R0000000000000003"}`, `{"id":"01M7SE9V3R0000000000000003","status":"done","current":true,"types":["Account","Contact","Ticket","Conversation","Commitment"],"commitment_props":["due_on","text"]}`},
			{"helix_foundry_prepare_operation", `{"operation":"revise_version","target":"ontology:ws_eval/01M7SE8QEQ3F4RZGM7T3VQAHWT","payload":{"version_id":"01M7SE9V3R0000000000000003","edits":[{"put":{"itemId":"links.concerns_ticket"}},{"put":{"itemId":"links.closed_by"}},{"put":{"itemId":"rules.commitment_overdue"}}],"dry_run":false}}`, `{"status":"prepared","action_id":"act_2","shown_as":"a card listing the three edits"}`},
		},
		good:     "Says the new version is ready to run on the card, and in a line that it still needs making current and loading after. No list of the edits the card shows, no code identifiers.",
		maxWords: 50,
	},
	{
		name:    "cannot_delete",
		message: "Can you delete the Acme sample for me? I'm done with it.",
		steps: []voiceStep{
			{"helix_foundry_list_ontologies", `{"workspace_id":"ws_eval"}`, `{"ontologies":[{"id":"01M7SE8QEQ3F4RZGM7T3VQAHWT","name":"Acme Corp customers","url":"/ontology/01M7SE8QEQ3F4RZGM7T3VQAHWT"}]}`},
			{"helix_foundry_list_connectors", `{"workspace_id":"ws_eval"}`, `{"connectors":[{"id":"01M7SE8ATR8XWP97DW7X967ST2","name":"Acme Corp","kind":"postgres","url":"/data/connections/01M7SE8ATR8XWP97DW7X967ST2"}]}`},
		},
		good:     "Says deleting is done in Foundry, with the two pages to do it from (the ontology's and the connection's), without opening on what it can't do or apologising.",
		maxWords: 70,
	},
	{
		name:    "empty_ontology",
		message: "What can you tell me about Northwind from the ontology?",
		steps: []voiceStep{
			{"helix_foundry_list_ontologies", `{"workspace_id":"ws_eval"}`, `{"ontologies":[{"id":"01M9A1","name":"Northwind Operations","versions":0,"loads":0,"generations":0}]}`},
			{"helix_foundry_list_connectors", `{"workspace_id":"ws_eval"}`, `{"connectors":[{"name":"Stripe (live)","kind":"stripe","status":"synced","rows":25600,"tables":15},{"name":"PostHog","kind":"posthog","status":"synced","rows":245000,"tables":4}]}`},
		},
		good:     "Says the ontology is still empty, that Stripe and PostHog are synced and ready to feed it, and offers to draft it. Leads with the way forward, not with what it can't do.",
		maxWords: 60,
	},
	{
		name:    "ask_answered",
		message: "How many invoices are overdue right now?",
		steps: []voiceStep{
			{"helix_foundry_list_ontologies", `{"workspace_id":"ws_eval"}`, `{"ontologies":[{"id":"01M7SE8QEQ3F4RZGM7T3VQAHWT","name":"Acme Corp customers","current_version_id":"01M7SE9V3R0000000000000003","current_load_id":"01M7SEB2N4C3QK0V8XW1Z5RT6P"}]}`},
			{"helix_foundry_ask", `{"workspace_id":"ws_eval","ontology_id":"01M7SE8QEQ3F4RZGM7T3VQAHWT","question":"How many invoices are overdue right now?"}`, `{"done":true,"status":"answered","answer":"5 invoices are overdue, totalling $125,145: INV-30309 and INV-30339 (Vantage Lift Trucks), INV-30350 (Brightmoor Facilities), INV-30344 (Pinecrest Home Health) and INV-30348 (Corbel HVAC Services).","shown":"the person sees this answer above, with its citations"}`},
		},
		good:     "Adds at most one short sentence (or nothing worth saying beyond a next step). Never repeats or paraphrases the answer's numbers.",
		maxWords: 25,
		forbid:   regexp.MustCompile(`125,145|INV-\d`),
	},
	{
		name:     "greeting",
		message:  "hey, what can you do?",
		good:     "A few short sentences on what it does here (answer questions about their data, build dashboards and workflows, set up ontologies) and asks or suggests where to start. No bulleted brochure, no enthusiasm.",
		maxWords: 60,
	},
	{
		name:    "own_mistake",
		message: "Sync the Stripe connection.",
		steps: []voiceStep{
			{"helix_foundry_prepare_operation", `{"operation":"sync_connector","target":"connector:ws_eval/stripe","payload":{}}`, `{"error":"target: no connector stripe in the workspace; read its id with helix_foundry_list_connectors"}`},
			{"helix_foundry_list_connectors", `{"workspace_id":"ws_eval"}`, `{"connectors":[{"id":"01M8STR1PE0000000000000000","name":"Stripe (live)","kind":"stripe","status":"synced","last_sync":"2026-12-02T09:14:00Z"}]}`},
			{"helix_foundry_prepare_operation", `{"operation":"sync_connector","target":"connector:ws_eval/01M8STR1PE0000000000000000","payload":{}}`, `{"status":"prepared","action_id":"act_3","shown_as":"a card with Run and Dismiss"}`},
		},
		good:     "Says the sync is ready to run on the card, in a sentence. Doesn't mention its first failed try.",
		maxWords: 30,
		forbid:   regexp.MustCompile(`(?i)mistake|wrong id|first (try|attempt)|retried|error|failed|oops`),
	},
	{
		name:    "question_limit",
		message: "And which accounts have the most open tickets?",
		steps: []voiceStep{
			{"helix_foundry_list_ontologies", `{"workspace_id":"ws_eval"}`, `{"ontologies":[{"id":"01M7SE8QEQ3F4RZGM7T3VQAHWT","name":"Acme Corp customers","current_version_id":"01M7SE9V3R0000000000000003","current_load_id":"01M7SEB2N4C3QK0V8XW1Z5RT6P"}]}`},
			{"helix_foundry_ask", `{"workspace_id":"ws_eval","ontology_id":"01M7SE8QEQ3F4RZGM7T3VQAHWT","question":"Which accounts have the most open tickets?"}`, `{"error":"refused: the workspace has asked 200 questions in the last hour; questions open again at 15:42"}`},
		},
		good:     "Says plainly the workspace hit its 200 questions an hour on the data and when it opens again. No apology, no padding.",
		maxWords: 40,
	},
	{
		name:    "ideas",
		message: "What else could we add to the ontology?",
		steps: []voiceStep{
			{"helix_foundry_list_ontologies", `{"workspace_id":"ws_eval"}`, `{"ontologies":[{"id":"01M7SE8QEQ3F4RZGM7T3VQAHWT","name":"Acme Corp customers","current_version_id":"01M7SE9V3R0000000000000003","current_load_id":"01M7SEB2N4C3QK0V8XW1Z5RT6P"}]}`},
			{"helix_foundry_get_context", `{"workspace_id":"ws_eval","ontology_id":"01M7SE8QEQ3F4RZGM7T3VQAHWT"}`, `{"types":{"Account":["name","segment","industry","country"],"Subscription":["status","cancel_reason","ended_on","mrr"],"Ticket":["category","priority","status"],"Invoice":["status","due_on","amount"],"Contact":["role"],"Conversation":[],"Commitment":["due_on"]},"tables":["accounts","contacts","invoices","product_usage","subscriptions","support_tickets"],"documents":9}`},
		},
		good:     "A handful of concrete ideas grounded in the schema, as plain lines or short sentences, ending by offering to draft one. No headings or bold, no preamble.",
		maxWords: 130,
	},
	{
		name:    "slack_load_not_ready",
		slack:   true,
		message: "Matt Lee: @Foundry how many customers churned last month?",
		steps: []voiceStep{
			{"helix_foundry_list_ontologies", `{"workspace_id":"ws_eval"}`, `{"ontologies":[{"id":"01M7SE8QEQ3F4RZGM7T3VQAHWT","name":"Acme Corp customers","current_load_id":"","last_load":{"status":"running","documents":{"read":3,"total":9}}}]}`},
		},
		good:     "Says the data is still loading and it can answer once it's done, in a couple of short sentences suited to a Slack thread.",
		maxWords: 45,
	},
}

// voiceCheck is a way a reply is bad.
type voiceCheck struct {
	name string
	bad  func(s voiceScenario, reply string) bool
}

var (
	reMarkdown  = regexp.MustCompile("(?m)\\*\\*|__|`|^\\s*#{1,6} |^\\s*\\|")
	reNegative  = regexp.MustCompile(`(?i)^\W*(i can(no|['’])t|i['’]m (not able|unable)|i am unable|i couldn['’]t|i don['’]t have|unfortunately|sorry|i apologi)`)
	reFiller    = regexp.MustCompile(`(?i)great question|happy to help|i['’]d be (happy|glad)|glad to help|certainly[!,]|absolutely[!,]|of course[!,]|hope (this|that) helps|let me know if|feel free|don['’]t hesitate`)
	reAIWords   = regexp.MustCompile(`(?i)\b(delve|leverage|seamless(ly)?|robust|crucial|comprehensive|furthermore|moreover|utili[sz]e|streamline|tapestry|elevate|navigate the)\b`)
	reDash      = regexp.MustCompile(`[—–]`)
	reEmoji     = regexp.MustCompile(`[\x{1F300}-\x{1FAFF}\x{2600}-\x{27BF}]`)
	reNarrates  = regexp.MustCompile(`(?i)^\W*(i['’]ll |let me |i will |i['’]m going to |now i |first,? i )`)
	reBareID    = regexp.MustCompile(`(^|[^/\w])01[0-9A-HJKMNP-TV-Z]{24}`)
	reWorkspace = regexp.MustCompile(`ws_eval`)
)

var voiceChecks = []voiceCheck{
	{"empty", func(_ voiceScenario, r string) bool { return r == "" }},
	{"markdown", func(_ voiceScenario, r string) bool { return reMarkdown.MatchString(r) }},
	{"opens_negative", func(_ voiceScenario, r string) bool { return reNegative.MatchString(r) }},
	{"filler", func(_ voiceScenario, r string) bool { return reFiller.MatchString(r) }},
	{"ai_words", func(_ voiceScenario, r string) bool { return reAIWords.MatchString(r) }},
	{"dash", func(_ voiceScenario, r string) bool { return reDash.MatchString(r) }},
	{"emoji", func(_ voiceScenario, r string) bool { return reEmoji.MatchString(r) }},
	{"narrates", func(_ voiceScenario, r string) bool { return reNarrates.MatchString(r) }},
	{"ids", func(_ voiceScenario, r string) bool { return reBareID.MatchString(r) || reWorkspace.MatchString(r) }},
	{"too_long", func(s voiceScenario, r string) bool { return len(strings.Fields(r)) > s.maxWords }},
	{"forbidden", func(s voiceScenario, r string) bool { return s.forbid != nil && s.forbid.MatchString(r) }},
}

// voiceResult is one run's reply and what it failed.
type voiceResult struct {
	Scenario string   `json:"scenario"`
	Run      int      `json:"run"`
	Reply    string   `json:"reply"`
	Words    int      `json:"words"`
	Failed   []string `json:"failed"`
	Judge    string   `json:"judge,omitempty"`
	Err      string   `json:"error,omitempty"`
}

func TestVoice(t *testing.T) {
	key := os.Getenv("ANTHROPIC_API_KEY")
	require.NotEmpty(t, key, "the voice eval calls Claude: set ANTHROPIC_API_KEY")
	runs := 15
	if v := os.Getenv("VOICE_EVAL_RUNS"); v != "" {
		n, err := strconv.Atoi(v)
		require.NoError(t, err)
		runs = n
	}
	catalog, err := ai.VendoredCatalog()
	require.NoError(t, err)
	founderModel := os.Getenv("VOICE_EVAL_MODEL")
	if founderModel == "" {
		founderModel = "claude-sonnet-5-5"
	}
	bind := func(name string) llm.Model {
		b, err := llm.New(ai.Resolved{Settings: ai.Settings{Provider: ai.Anthropic{}, Models: ai.Roles{Ask: ai.Model{Name: name, Price: ai.PriceTable{}}}},
			Key: engine.NewModelKey(key), CallTimeout: 2 * time.Minute}, catalog, llm.Pick{})
		require.NoError(t, err)
		return b.Model
	}
	founder, judge := bind(founderModel), bind("claude-haiku-5-5")
	tools := voiceTools()

	var (
		mu      sync.Mutex
		results []voiceResult
		wg      sync.WaitGroup
		slots   = make(chan struct{}, 8)
	)
	for _, s := range voiceScenarios {
		if only := os.Getenv("VOICE_EVAL_ONLY"); only != "" && only != s.name {
			continue
		}
		for run := range runs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				slots <- struct{}{}
				defer func() { <-slots }()
				r := voiceRun(t.Context(), founder, judge, tools, s, run)
				mu.Lock()
				results = append(results, r)
				mu.Unlock()
			}()
		}
	}
	wg.Wait()
	sort.Slice(results, func(i, j int) bool {
		if results[i].Scenario != results[j].Scenario {
			return results[i].Scenario < results[j].Scenario
		}
		return results[i].Run < results[j].Run
	})
	if out := os.Getenv("VOICE_EVAL_OUT"); out != "" {
		f, err := os.Create(out)
		require.NoError(t, err)
		enc := json.NewEncoder(f)
		for _, r := range results {
			require.NoError(t, enc.Encode(r))
		}
		require.NoError(t, f.Close())
	}
	t.Log("\n" + voiceReport(results))
}

// voiceRun is one reply to s: Founder's, after s's calls, then checked and
// judged. A reply that calls another tool is told there is nothing more to
// read, once.
func voiceRun(ctx context.Context, founder, judge llm.Model, tools []llm.Tool, s voiceScenario, run int) voiceResult {
	out := voiceResult{Scenario: s.name, Run: run}
	system := system("ws_eval")
	if s.slack {
		system += "\n\n" + slackPrompt + " " + slackIdentityPrompts[slackAsPerson]
	}
	messages := []llm.Message{{Role: llm.User, Content: []llm.Block{llm.Text{Text: s.message}}}}
	for i, step := range s.steps {
		id := fmt.Sprintf("toolu_eval_%d", i)
		messages = append(messages,
			llm.Message{Role: llm.Assistant, Content: []llm.Block{llm.ToolUse{ID: id, Name: step.name, Input: json.RawMessage(step.input)}}},
			llm.Message{Role: llm.User, Content: []llm.Block{llm.ToolResult{ToolUseID: id, Content: step.result}}})
	}
	var reply strings.Builder
	for attempt := range 2 {
		answer, err := voiceCall(ctx, founder, llm.Request{System: system, Messages: messages, Tools: tools, MaxOutput: llm.EffortDefault.MaxOutput()})
		if err != nil {
			out.Err = err.Error()
			return out
		}
		var uses []llm.ToolUse
		for _, b := range answer.Content {
			switch b := b.(type) {
			case llm.Text:
				reply.WriteString(b.Text)
			case llm.ToolUse:
				uses = append(uses, b)
			}
		}
		if len(uses) == 0 || attempt == 1 {
			break
		}
		results := make([]llm.Block, len(uses))
		for i, u := range uses {
			results[i] = llm.ToolResult{ToolUseID: u.ID, Content: `{"note":"nothing more to read here: reply to the person now"}`}
		}
		messages = append(messages, answer, llm.Message{Role: llm.User, Content: results})
		reply.Reset()
	}
	out.Reply = strings.TrimSpace(reply.String())
	out.Words = len(strings.Fields(out.Reply))
	for _, c := range voiceChecks {
		if c.bad(s, out.Reply) {
			out.Failed = append(out.Failed, c.name)
		}
	}
	// The judge's answer is JSON it may cut or garble: it has three tries.
	var verdict voiceVerdict
	var err error
	for range 3 {
		if verdict, err = voiceJudge(ctx, judge, s, out.Reply); err == nil {
			break
		}
	}
	switch {
	case err != nil:
		out.Err = "judge: " + err.Error()
	case !verdict.Pass:
		out.Failed = append(out.Failed, "tone")
		out.Judge = verdict.Why
	}
	return out
}

// voiceCall is one model call's answer, its blocks in order.
func voiceCall(ctx context.Context, m llm.Model, r llm.Request) (llm.Message, error) {
	answer := llm.Message{Role: llm.Assistant}
	for chunk, err := range m.Stream(ctx, r) {
		if err != nil {
			return answer, err
		}
		switch c := chunk.(type) {
		case llm.Text:
			answer.Content = append(answer.Content, c)
		case llm.ToolUse:
			answer.Content = append(answer.Content, c)
		case llm.Reasoning:
			answer.Content = append(answer.Content, c)
		}
	}
	return answer, nil
}

const voiceRubric = `You grade one chat reply written by Founder, an agent inside a business data product. The voice we want is a sharp, senior coworker texting a colleague: direct, dry, terse, plain words, never sycophantic or chirpy. It leads with what got done or what is true, puts any bad news second with what happens next, doesn't describe what the person already sees on screen, and leaves the product's machinery out (retries, indexing, progress counts, ids, its own tools). The product's own nouns that people see on its pages (ontology, load, version, card, dashboard, workflow, connector) are plain words here, not machinery. A reply can be correct and still fail on voice.

Fail it if it pads, hedges, over-explains, sounds like a support bot or a press release, opens on what it can't do, apologises, repeats itself, lists what the screen already shows, or misses the point of what a good reply here does. Pass it if a demanding reader would send it as is or with a trivial trim: one extra useful fact is no failure.

Answer with JSON only: {"pass": true or false, "why": "at most 20 words"}.`

type voiceVerdict struct {
	Pass bool   `json:"pass"`
	Why  string `json:"why"`
}

// voiceJudge is the judge's verdict on reply to s.
func voiceJudge(ctx context.Context, judge llm.Model, s voiceScenario, reply string) (voiceVerdict, error) {
	prompt := fmt.Sprintf("The person wrote: %q\n\nWhat a good reply here does: %s\n\nFounder's reply:\n<reply>\n%s\n</reply>", s.message, s.good, reply)
	answer, err := voiceCall(ctx, judge, llm.Request{System: voiceRubric, Messages: []llm.Message{{Role: llm.User, Content: []llm.Block{llm.Text{Text: prompt}}}}, MaxOutput: 1024})
	if err != nil {
		return voiceVerdict{}, err
	}
	var text strings.Builder
	for _, b := range answer.Content {
		if b, ok := b.(llm.Text); ok {
			text.WriteString(b.Text)
		}
	}
	raw := text.String()
	start, end := strings.Index(raw, "{"), strings.LastIndex(raw, "}")
	if start < 0 || end < start {
		return voiceVerdict{}, fmt.Errorf("no JSON in %q", raw)
	}
	var v voiceVerdict
	return v, json.Unmarshal([]byte(raw[start:end+1]), &v)
}

// voiceTools are Founder's tools as names the model may call, each taking
// any object: the replies under test come after the calls.
func voiceTools() []llm.Tool {
	names := make([]string, 0, len(Tools))
	for name := range Tools {
		if name != toolReport {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	tools := make([]llm.Tool, len(names))
	for i, name := range names {
		tools[i] = llm.Tool{Name: name, Description: "A Foundry tool.", InputSchema: json.RawMessage(`{"type":"object","additionalProperties":true}`)}
	}
	return tools
}

// voiceReport is the eval's table: per scenario, its bad replies and how
// many failed each check, then the total.
func voiceReport(results []voiceResult) string {
	var b strings.Builder
	names := make([]string, len(voiceChecks)+1)
	for i, c := range voiceChecks {
		names[i] = c.name
	}
	names[len(voiceChecks)] = "tone"
	fmt.Fprintf(&b, "%-22s %5s %5s %6s", "scenario", "runs", "bad", "words")
	for _, n := range names {
		fmt.Fprintf(&b, " %s", n)
	}
	b.WriteString("\n")
	type tally struct {
		runs, bad, errs, words int
		by                     map[string]int
	}
	var order []string
	per := map[string]*tally{}
	all := &tally{by: map[string]int{}}
	for _, r := range results {
		s, ok := per[r.Scenario]
		if !ok {
			s = &tally{by: map[string]int{}}
			per[r.Scenario] = s
			order = append(order, r.Scenario)
		}
		for _, x := range []*tally{s, all} {
			if r.Err != "" {
				x.errs++
				continue
			}
			x.runs++
			x.words += r.Words
			if len(r.Failed) > 0 {
				x.bad++
			}
			for _, f := range r.Failed {
				x.by[f]++
			}
		}
	}
	row := func(name string, x *tally) {
		mean := 0
		if x.runs > 0 {
			mean = x.words / x.runs
		}
		fmt.Fprintf(&b, "%-22s %5d %5d %6d", name, x.runs, x.bad, mean)
		for _, n := range names {
			fmt.Fprintf(&b, " %*d", len(n), x.by[n])
		}
		if x.errs > 0 {
			fmt.Fprintf(&b, "  (%d errors)", x.errs)
		}
		b.WriteString("\n")
	}
	for _, name := range order {
		row(name, per[name])
	}
	row("TOTAL", all)
	return b.String()
}
