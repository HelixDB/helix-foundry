package slack_test

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/agent"
	"github.com/helixdb/helix-foundry/backend/integration"
	"github.com/helixdb/helix-foundry/backend/slack"
)

const cardAction = "01JBACTXN0000000000000000A"

// chat is the Founder thread the cards are in.
var chat = slack.Chat{WorkspaceID: "01WS", ThreadID: "01THREAD"}

var (
	sales     = agent.Ref{ID: "ont_1", Name: "Sales"}
	unnamed   = agent.Ref{ID: "ont_2"}
	v2        = agent.VersionRef{ID: "ver_2", Number: 2}
	v3        = agent.VersionRef{ID: "ver_3", Number: 3}
	stripe    = agent.ConnectorRef{Ref: agent.Ref{ID: "con_1", Name: "Stripe"}, Kind: "stripe"}
	sampleDB  = agent.ConnectorRef{Ref: agent.Ref{ID: "con_2", Name: "Acme sample"}, Kind: "postgres", Sample: true}
	general   = agent.Ref{ID: "set_1", Name: "General"}
	revenue   = agent.DashboardRef{Ref: agent.Ref{ID: "dash_1", Name: "Revenue"}, Pinned: true, Published: true}
	quiet     = agent.DashboardRef{Ref: agent.Ref{ID: "dash_2"}}
	renewals  = agent.AutomationRef{Ref: agent.Ref{ID: "wf_1", Name: "Renewals"}, Status: "active"}
	createdAt = time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	text      = func(s string) *string { return &s }
	days      = func(n int) *int { return &n }
)

// cardsOf are cards of each operation: the first of each is its main card,
// the rest its variants.
var cardsOf = map[string][]any{
	"create_ontology": {
		agent.CreateOntologyDisplay{Name: "Sales", Database: &agent.Ref{ID: "tenant_1", Name: "sales"}},
		agent.CreateOntologyDisplay{Name: "Sales", NewDatabase: &agent.NewDatabaseDisplay{Name: "sales", Slug: "sales-1", NewProject: "Production"}},
		agent.CreateOntologyDisplay{Name: "Sales", NewDatabase: &agent.NewDatabaseDisplay{Name: "sales", Slug: "sales-1", ProjectID: "proj_1"}},
	},
	"generate_ontology": {
		agent.GenerateDisplay{Ontology: sales, Goal: "Customers and their contracts", ConnectorsRead: agent.ConnectorsChosen,
			Connectors: []agent.ConnectorRef{stripe}, DocumentSets: []agent.Ref{general},
			EventSources: []agent.EventSourceDisplay{{Connector: agent.ConnectorRef{Ref: agent.Ref{ID: "con_3", Name: "Notes"}, Kind: "events"}, Mode: "extraction"},
				{Connector: agent.ConnectorRef{Ref: agent.Ref{ID: "con_4"}}, Mode: "other"}}},
		agent.GenerateDisplay{Ontology: sales, ConnectorsRead: agent.ConnectorsNone, Connectors: []agent.ConnectorRef{}, DocumentSets: []agent.Ref{}},
		agent.GenerateDisplay{Ontology: sales, ConnectorsRead: agent.ConnectorsEvery, Connectors: []agent.ConnectorRef{}, DocumentSets: []agent.Ref{}},
		agent.GenerateDisplay{Ontology: sales, ConnectorsRead: agent.ConnectorsEvery, Connectors: []agent.ConnectorRef{stripe}, DocumentSets: []agent.Ref{}},
		agent.GenerateDisplay{Ontology: sales, ConnectorsRead: agent.ConnectorsChosen, Connectors: []agent.ConnectorRef{stripe, sampleDB}, DocumentSets: []agent.Ref{}},
		agent.GenerateDisplay{Ontology: sales, ConnectorsRead: agent.ConnectorsChosen, Connectors: []agent.ConnectorRef{sampleDB}, DocumentSets: []agent.Ref{}, Sample: "acme"},
		agent.GenerateDisplay{Ontology: sales, Goal: "Add renewals", ConnectorsRead: agent.ConnectorsEvery, Connectors: []agent.ConnectorRef{stripe}, DocumentSets: []agent.Ref{},
			Base: &v2, Current: &v3},
		agent.GenerateDisplay{Ontology: sales, ConnectorsRead: agent.ConnectorsEvery, Connectors: []agent.ConnectorRef{stripe}, DocumentSets: []agent.Ref{},
			FromScratch: true, Current: &v3},
		agent.GenerateDisplay{Ontology: sales, ConnectorsRead: agent.ConnectorsEvery, Connectors: []agent.ConnectorRef{stripe}, DocumentSets: []agent.Ref{},
			FromScratch: true},
		// On an older version than the newest it could build on: the current one, or not.
		agent.GenerateDisplay{Ontology: sales, ConnectorsRead: agent.ConnectorsEvery, Connectors: []agent.ConnectorRef{stripe}, DocumentSets: []agent.Ref{},
			Base: &v2, Current: &v3, Newest: &v3},
		agent.GenerateDisplay{Ontology: sales, ConnectorsRead: agent.ConnectorsEvery, Connectors: []agent.ConnectorRef{stripe}, DocumentSets: []agent.Ref{},
			Base: &v2, Current: &v2, Newest: &v3},
	},
	"set_current_version": {
		agent.SetCurrentVersionDisplay{Ontology: sales, Version: v3, Current: &v2},
		agent.SetCurrentVersionDisplay{Ontology: unnamed, Version: agent.VersionRef{ID: "ver_x"}},
		agent.SetCurrentVersionDisplay{Ontology: sales, Version: v3, Current: &v2, Removes: []agent.ItemRef{
			{ID: "type.Shipment", Kind: "type", Name: "Shipment"}, {ID: "link.eta_of", Kind: "link", Name: "eta_of"},
			{ID: "rule.late", Kind: "rule", Name: "late"}}},
	},
	"create_load": {agent.CreateLoadDisplay{Ontology: sales, Version: v3}},
	"set_current_load": {
		agent.SetCurrentLoadDisplay{Ontology: sales, Load: agent.LoadRef{ID: "load_2", Version: v3, Status: "ready", CreatedAt: &createdAt},
			Current: &agent.LoadRef{ID: "load_1", Version: v2, Status: "partial"}},
		agent.SetCurrentLoadDisplay{Ontology: sales, Load: agent.LoadRef{ID: "load_2"}},
	},
	"revise_version": {
		agent.ReviseDisplay{Ontology: sales, Version: v3, Edits: []agent.EditDisplay{{Kind: "put", ItemID: "type.Person"}, {Kind: "remove", ItemID: "rule.old"}}},
		agent.ReviseDisplay{Ontology: sales, Version: v3, Edits: []agent.EditDisplay{{Kind: "put", ItemID: "type.Person"}}, DryRun: true},
	},
	"sync_connector": {
		agent.SyncDisplay{Connector: stripe},
		agent.SyncDisplay{Connector: agent.ConnectorRef{Ref: agent.Ref{ID: "con_9"}}},
	},
	"add_sample_data":     {agent.OntologyDisplay{Ontology: sales}},
	"create_document_set": {agent.CreateSetDisplay{Ontology: sales, Name: "Contracts", Description: "Signed MSAs"}, agent.CreateSetDisplay{Ontology: sales, Name: "Contracts"}},
	"update_document_set": {
		agent.UpdateSetDisplay{Ontology: sales, Set: general, Name: text("Contracts")},
		agent.UpdateSetDisplay{Ontology: sales, Set: general, Description: text("")},
		agent.UpdateSetDisplay{Ontology: sales, Set: general, Name: text("Contracts"), Description: text("Signed MSAs")},
	},
	"move_document": {
		agent.MoveDisplay{Ontology: sales, Document: agent.Ref{ID: "doc_1", Name: "msa.md"}, From: general, To: agent.Ref{ID: "set_2", Name: "Contracts"}},
		agent.MoveDisplay{Ontology: sales, Document: agent.Ref{ID: "doc_1"}, To: agent.Ref{ID: "set_2"}},
	},
	"settle_review": {
		settle(agent.DecisionDisplay{Kind: agent.DecisionLink, EntityKey: "scus_1", Candidate: true}),
		settle(agent.DecisionDisplay{Kind: agent.DecisionLink, EntityKey: "scus_9"}),
		settle(agent.DecisionDisplay{Kind: agent.DecisionNotInData}),
		agent.SettleDisplay{Ontology: sales, LoadID: "load_1", Decision: agent.DecisionDisplay{Kind: agent.DecisionSetValue, Value: map[string]any{"text": "GBP"}},
			Review: integration.FoundryReviewOutput{ReviewKey: "r2", Reason: "prop_conflict", Settle: "prop", Type: "Customer", EntityKey: "scus_1", Prop: "currency",
				Entities: []integration.FoundryReviewEntityOutput{{Type: "Customer", EntityKey: "scus_1", Name: "Globex"}}}},
		agent.SettleDisplay{Ontology: sales, LoadID: "load_1", Decision: agent.DecisionDisplay{Kind: agent.DecisionSetValue, Value: map[string]any{"integer": "12000000000000000001"}},
			Review: integration.FoundryReviewOutput{ReviewKey: "r2", Settle: "prop", Type: "Customer", Prop: "seats"}},
		agent.SettleDisplay{Ontology: sales, Decision: agent.DecisionDisplay{Kind: agent.DecisionSetValue, Value: map[string]any{"boolean": false}},
			Review: integration.FoundryReviewOutput{Settle: "prop"}},
		agent.SettleDisplay{Ontology: sales, Decision: agent.DecisionDisplay{Kind: agent.DecisionSetValue, Value: map[string]any{}},
			Review: integration.FoundryReviewOutput{Settle: "prop"}},
		agent.SettleDisplay{Ontology: sales, Decision: agent.DecisionDisplay{Kind: agent.DecisionRemoveValue},
			Review: integration.FoundryReviewOutput{Settle: "prop", Type: "Customer", Prop: "currency", EntityKey: "scus_7"}},
		agent.SettleDisplay{Ontology: sales, Decision: agent.DecisionDisplay{Kind: agent.DecisionApprove},
			Review: integration.FoundryReviewOutput{Settle: "release", Link: "signed_with",
				Statement: `{"subject":{"type":"Contract","name":"MSA"},"object":{"type":"Customer"}}`}},
		agent.SettleDisplay{Ontology: sales, Decision: agent.DecisionDisplay{Kind: agent.DecisionReject},
			Review: integration.FoundryReviewOutput{Settle: "release", Statement: `{"props":{}}`, Quote: "We promise support."}},
	},
	"create_dashboard": {
		agent.CreateDashboardDisplay{Name: "Invoices", Spec: agent.SpecDisplay{Tiles: []agent.TileDisplay{{Title: "Open invoices", Ontology: sales}, {Ontology: unnamed}}}},
		agent.CreateDashboardDisplay{Name: "Empty", Spec: agent.SpecDisplay{Tiles: []agent.TileDisplay{}}},
	},
	"update_dashboard": {
		agent.UpdateDashboardDisplay{Dashboard: revenue, Name: text("Revenue 2027"), Description: text("By month"),
			Spec: &agent.SpecDisplay{Tiles: []agent.TileDisplay{{Title: "MRR", Ontology: sales}}}},
		agent.UpdateDashboardDisplay{Dashboard: quiet, Description: text("")},
	},
	"delete_dashboard":    {agent.DashboardDisplay{Dashboard: revenue}},
	"pin_dashboard":       {agent.PinDashboardDisplay{Dashboard: quiet, Pinned: true}, agent.PinDashboardDisplay{Dashboard: revenue}},
	"publish_dashboard":   {agent.PublishDashboardDisplay{Dashboard: quiet, ExpiresInDays: days(7)}, agent.PublishDashboardDisplay{Dashboard: revenue}, agent.PublishDashboardDisplay{Dashboard: revenue, ExpiresInDays: days(0)}, agent.PublishDashboardDisplay{Dashboard: quiet, ExpiresInDays: days(1)}},
	"unpublish_dashboard": {agent.DashboardDisplay{Dashboard: revenue}},
	"create_workflow":     {agent.CreateAutomationDisplay{Name: "Weekly renewals"}},
	"update_workflow": {
		agent.UpdateAutomationDisplay{Automation: renewals, Name: text("Renewals weekly"), Steps: true},
		agent.UpdateAutomationDisplay{Automation: agent.AutomationRef{Ref: agent.Ref{ID: "wf_2"}, Status: "needs_approval"}},
	},
	"pause_workflow":  {agent.AutomationDisplay{Automation: renewals}},
	"resume_workflow": {agent.AutomationDisplay{Automation: agent.AutomationRef{Ref: agent.Ref{ID: "wf_1", Name: "Renewals"}, Status: "paused"}}},
	"delete_workflow": {agent.AutomationDisplay{Automation: renewals}},
	"run_workflow":    {agent.AutomationDisplay{Automation: renewals}},
	"set_assistant_runtime": {
		agent.AssistantRuntimeDisplay{Runtime: "claude_code", Current: "api"},
		agent.AssistantRuntimeDisplay{Runtime: "codex", Current: "claude_code", Online: true},
		agent.AssistantRuntimeDisplay{Runtime: "api", Current: "codex", Online: true},
		agent.AssistantRuntimeDisplay{Runtime: "future", Current: "api"},
	},
	"revoke_assistant_helper": {
		agent.AssistantHelperDisplay{Host: agent.Ref{ID: "host_1", Name: "Ada's laptop"}, Runtimes: []string{"claude_code", "codex"}, Online: true},
		agent.AssistantHelperDisplay{Host: agent.Ref{ID: "host_2"}, Runtimes: []string{}},
	},
}

// settle is a resolve review of "globex" in msa.md, decided as d.
func settle(d agent.DecisionDisplay) agent.SettleDisplay {
	return agent.SettleDisplay{Ontology: sales, LoadID: "load_1", Document: &agent.Ref{ID: "doc_1", Name: "msa.md"}, Decision: d,
		Review: integration.FoundryReviewOutput{ReviewKey: "r1", Reason: "ambiguous", Settle: "resolve", Type: "Customer", NormName: "globex",
			Quote: "Globex Ltd signs for <acme.com>.", Candidates: []string{"scus_1", "scus_2"},
			Entities: []integration.FoundryReviewEntityOutput{{Type: "Customer", EntityKey: "scus_1", Name: "Globex"}, {Type: "Customer", EntityKey: "scus_2"},
				{Type: "Other", EntityKey: "scus_9", Name: "Not this"}}}}
}

// actionCard is an action of operation with display.
func actionCard(t testing.TB, operation string, display any) agent.ActionCard {
	raw, err := json.Marshal(display)
	require.NoError(t, err)
	return agent.ActionCard{ActionID: cardAction, Operation: operation, PayloadHash: strings.Repeat("c", 64), Display: raw}
}

func TestCardsCoverEveryOperation(t *testing.T) {
	s := site(t)
	for operation := range agent.Operations {
		displays := cardsOf[operation]
		require.NotEmpty(t, displays, "%s has no card here", operation)
		_, err := s.Card(actionCard(t, operation, displays[0]), chat, ada, slack.CardOpen{})
		require.NoError(t, err, operation)
	}
	for operation := range cardsOf {
		require.True(t, agent.Operations[operation], "%s isn't an operation", operation)
	}
}

func TestCardRefusals(t *testing.T) {
	s := site(t)
	_, err := s.Card(actionCard(t, "drop_database", agent.OntologyDisplay{}), chat, ada, slack.CardOpen{})
	require.ErrorContains(t, err, `no card for "drop_database"`)
	_, err = s.Card(agent.ActionCard{Operation: "create_load", Display: json.RawMessage(`[1]`)}, chat, ada, slack.CardOpen{})
	require.ErrorContains(t, err, "read the create_load card")
	_, err = s.Card(agent.ActionCard{Operation: "create_load"}, chat, ada, slack.CardOpen{})
	require.Error(t, err)
	_, err = s.Card(actionCard(t, "create_load", cardsOf["create_load"][0]), chat, ada, nil)
	require.ErrorContains(t, err, "a card in state <nil>")
}

// A card Slack can't draw, or whose Run approves workflow steps the card
// can't show, runs only in Foundry; every other card runs in Slack.
func TestRunsInFoundry(t *testing.T) {
	for operation, displays := range cardsOf {
		for i, display := range displays {
			want := operation == "create_workflow" || (operation == "update_workflow" && display.(agent.UpdateAutomationDisplay).Steps)
			require.Equal(t, want, slack.RunsInFoundry(actionCard(t, operation, display)), "%s %d", operation, i)
		}
	}
	require.True(t, slack.RunsInFoundry(actionCard(t, "drop_database", agent.OntologyDisplay{})))
	require.True(t, slack.RunsInFoundry(agent.ActionCard{Operation: "create_load", Display: json.RawMessage(`[1]`)}))
}

func TestCards(t *testing.T) {
	s := site(t)
	cases := map[string][]slack.Message{}
	operations := make([]string, 0, len(cardsOf))
	for operation := range cardsOf {
		operations = append(operations, operation)
	}
	sort.Strings(operations)
	for _, operation := range operations {
		for i, display := range cardsOf[operation] {
			m, err := s.Card(actionCard(t, operation, display), chat, ada, slack.CardOpen{})
			require.NoError(t, err, operation)
			cases[fmt.Sprintf("%s %d", operation, i)] = []slack.Message{m}
		}
	}
	load := actionCard(t, "create_load", cardsOf["create_load"][0])
	for name, state := range map[string]slack.CardState{
		"ran":                 slack.CardRan{By: ada},
		"ran on the site":     slack.CardRan{},
		"failed":              slack.CardRan{By: ada, Failed: true, Error: "the version <isn't> done"},
		"failed without why":  slack.CardRan{Failed: true},
		"expired":             slack.CardExpired{},
		"dismissed":           slack.CardDismissed{By: grace},
		"dismissed elsewhere": slack.CardDismissed{},
	} {
		m, err := s.Card(load, chat, ada, state)
		require.NoError(t, err, name)
		cases["create_load "+name] = []slack.Message{m}
	}
	long := strings.Repeat("Very long name ", 20)
	m, err := s.Card(actionCard(t, "create_workflow", agent.CreateAutomationDisplay{Name: long}), chat, ada, slack.CardOpen{})
	require.NoError(t, err)
	cases["a long title"] = []slack.Message{m}
	// A delete's confirmation is cut to Block Kit's 300 characters, however
	// long the name (dashboards' are up to 120) and its escapes.
	m, err = s.Card(actionCard(t, "delete_dashboard", agent.DashboardDisplay{Dashboard: agent.DashboardRef{Ref: agent.Ref{ID: "dash_3",
		Name: strings.Repeat("R&D <Q4> ", 14)[:120]}}}), chat, ada, slack.CardOpen{})
	require.NoError(t, err)
	cases["a long delete"] = []slack.Message{m}
	// A version newer than the draft's base appeared after its card was
	// drawn: it says so, and runs only in Foundry, which asks first.
	v4 := agent.VersionRef{ID: "ver_4", Number: 4}
	olderBase := actionCard(t, "generate_ontology", cardsOf["generate_ontology"][len(cardsOf["generate_ontology"])-1])
	m, err = s.Card(olderBase, chat, ada, slack.CardOpen{NewerBase: &v4})
	require.NoError(t, err)
	cases["generate_ontology newer since"] = []slack.Message{m}
	golden(t, "cards", cases)

	// A delete's Run is red and asks first; any other's is green and doesn't.
	actions := func(m slack.Message) slack.Actions {
		for _, b := range m.Blocks {
			if a, ok := b.(slack.Actions); ok {
				return a
			}
		}
		t.Fatal("no buttons")
		return slack.Actions{}
	}
	confirm := actions(cases["a long delete"][0]).Elements[0].Confirm
	require.LessOrEqual(t, confirm.Text.Len(), slack.MaxConfirmText)
	require.Equal(t, slack.Plain("Delete"), confirm.Confirm)
	require.True(t, strings.HasSuffix(confirm.Text.String(), "…"))
	// A workflow card whose Run approves its steps runs in Foundry: it opens
	// its thread there, and has no Run.
	for _, name := range []string{"create_workflow 0", "update_workflow 0", "a long title"} {
		buttons := actions(cases[name][0]).Elements
		require.Len(t, buttons, 2, name)
		review := buttons[0]
		require.Equal(t, slack.ActionOpen, review.ActionID, name)
		require.Equal(t, slack.Plain("Review in Foundry"), review.Text, name)
		require.Equal(t, origin+"/ask?workspace=01WS&chat=01THREAD", review.URL.String(), name)
		require.Equal(t, slack.ButtonValue{}, review.Value, name)
		require.Equal(t, slack.ActionDismiss, buttons[1].ActionID, name)
	}
	for _, operation := range operations {
		run := actions(cases[operation+" 0"][0]).Elements[0]
		if slack.RunsInFoundry(actionCard(t, operation, cardsOf[operation][0])) {
			continue
		}
		require.Equal(t, slack.ActionApprove, run.ActionID)
		require.Equal(t, slack.ButtonValue{Action: cardAction, PayloadHash: strings.Repeat("c", 64)}, run.Value)
		if strings.HasPrefix(operation, "delete_") {
			require.Equal(t, slack.StyleDanger, run.Style, operation)
			require.NotNil(t, run.Confirm, operation)
		} else {
			require.Equal(t, slack.StylePrimary, run.Style, operation)
			require.Nil(t, run.Confirm, operation)
		}
	}
	// A draft on an older version than the newest asks first, saying what
	// that leaves out; green, as it deletes nothing.
	n := len(cardsOf["generate_ontology"])
	for i, current := range map[int]string{n - 2: "v3, the current version, is newer than v2", n - 1: "v3 is newer than v2"} {
		run := actions(cases[fmt.Sprintf("generate_ontology %d", i)][0]).Elements[0]
		require.Equal(t, slack.ActionApprove, run.ActionID)
		require.Equal(t, slack.StylePrimary, run.Style)
		require.NotNil(t, run.Confirm)
		require.Equal(t, slack.Plain("Build on an older version?"), run.Confirm.Title)
		require.Equal(t, slack.Plain("Generate anyway"), run.Confirm.Confirm)
		require.Equal(t, slack.ButtonStyle(""), run.Confirm.Style)
		require.LessOrEqual(t, run.Confirm.Text.Len(), slack.MaxConfirmText)
		require.Contains(t, run.Confirm.Text.String(), "Build on v2, not v3? "+current)
	}
	since := actions(cases["generate_ontology newer since"][0]).Elements[0]
	require.Equal(t, slack.ActionOpen, since.ActionID)
	require.Equal(t, slack.Plain("Review in Foundry"), since.Text)
	require.Nil(t, since.Confirm)
	refresh := actions(cases["create_load expired"][0]).Elements[0]
	require.Equal(t, slack.Button{ActionID: slack.ActionRefresh, Text: "Prepare again", Value: slack.ButtonValue{Action: cardAction}}, refresh)
}

func ExampleSite_Card() {
	s, _ := slack.NewSite("https://foundry.helix-db.com")
	display, _ := json.Marshal(agent.CreateLoadDisplay{Ontology: agent.Ref{ID: "o1", Name: "Sales"}, Version: agent.VersionRef{ID: "v", Number: 2}})
	m, _ := s.Card(agent.ActionCard{ActionID: "01JBACTXN0000000000000000A", Operation: "create_load", PayloadHash: strings.Repeat("c", 64), Display: display},
		slack.Chat{WorkspaceID: "01WS", ThreadID: "01THREAD"}, "U0ADA0001", slack.CardRan{By: "U0ADA0001"})
	fmt.Println(m.Text)
	fmt.Println(m.Blocks[0].(slack.Header).Text)
	// Output:
	// Load v2 of “Sales”
	// Load v2 of “Sales”
}

// Every operation a bot may propose has a proposal card, and nothing else
// does.
func TestProposalsCoverEveryBotOperation(t *testing.T) {
	s := site(t)
	for operation := range agent.Operations {
		_, err := s.Proposal(slack.Proposal{ActionID: cardAction, Operation: operation, PayloadHash: strings.Repeat("c", 64)}, ada, slack.CardOpen{})
		if agent.BotOperations[operation] {
			require.NoError(t, err, operation)
		} else {
			require.ErrorContains(t, err, "no proposal card", operation)
		}
	}
	proposal := slack.Proposal{ActionID: cardAction, Operation: "create_load", PayloadHash: strings.Repeat("c", 64)}
	for _, state := range []slack.CardState{nil, slack.CardReview{}} {
		_, err := s.Proposal(proposal, ada, state)
		require.ErrorContains(t, err, "a proposal in state", "%T", state)
	}
}

// A proposal's card in its thread names the operation and who asked, never
// what it acts on; reviewed, the card is drawn in full for its reviewer,
// with Run as them, or, for workflow steps Slack can't show, no Run.
func TestProposals(t *testing.T) {
	s := site(t)
	cases := map[string][]slack.Message{}
	proposal := slack.Proposal{ActionID: cardAction, Operation: "create_load", PayloadHash: strings.Repeat("c", 64)}
	for name, c := range map[string]struct {
		asker string
		state slack.CardState
	}{
		"open":                {ada, slack.CardOpen{}},
		"open, asker unknown": {"", slack.CardOpen{}},
		"ran":                 {ada, slack.CardRan{By: grace}},
		"ran elsewhere":       {ada, slack.CardRan{}},
		"failed":              {ada, slack.CardRan{By: grace, Failed: true, Error: "the version <isn't> done"}},
		"expired":             {ada, slack.CardExpired{}},
		"dismissed":           {ada, slack.CardDismissed{By: grace}},
	} {
		m, err := s.Proposal(proposal, c.asker, c.state)
		require.NoError(t, err, name)
		require.Equal(t, "Load a version", m.Text.String(), name)
		require.NotContains(t, m.Text.String()+fmt.Sprint(m.Blocks), "Sales", "what it acts on never shows in the thread")
		require.NotContains(t, fmt.Sprint(m.Blocks), "isn't", "nor why a run failed")
		cases["proposal "+name] = []slack.Message{m}
	}
	review := func(operation string, display any, state slack.CardReview) slack.Message {
		m, err := s.Card(actionCard(t, operation, display), chat, ada, state)
		require.NoError(t, err)
		return m
	}
	spec := strings.Repeat("5", 64)
	cases["review"] = []slack.Message{review("create_load", cardsOf["create_load"][0], slack.CardReview{As: "Grace Hopper"})}
	cases["review without a name"] = []slack.Message{review("pause_workflow", cardsOf["pause_workflow"][0], slack.CardReview{})}
	cases["review of a delete"] = []slack.Message{review("delete_dashboard", cardsOf["delete_dashboard"][0], slack.CardReview{As: "Grace Hopper"})}
	cases["review of a workflow's steps"] = []slack.Message{review("create_workflow", cardsOf["create_workflow"][0],
		slack.CardReview{As: "Grace Hopper", SpecHash: spec})}
	cases["review of a workflow's name"] = []slack.Message{review("update_workflow", agent.UpdateAutomationDisplay{Automation: renewals,
		Name: text("Renewals, weekly")}, slack.CardReview{As: "Grace Hopper"})}
	golden(t, "proposals", cases)

	buttons := func(m slack.Message) []slack.Button {
		for _, b := range m.Blocks {
			if a, ok := b.(slack.Actions); ok {
				return a.Elements
			}
		}
		return nil
	}
	open := buttons(cases["proposal open"][0])
	require.Equal(t, []slack.Button{
		{ActionID: slack.ActionReview, Text: "Review", Value: slack.ButtonValue{Action: cardAction, PayloadHash: strings.Repeat("c", 64)},
			Style: slack.StylePrimary},
		{ActionID: slack.ActionDismiss, Text: "Dismiss", Value: slack.ButtonValue{Action: cardAction}},
	}, open)
	for _, name := range []string{"proposal ran", "proposal failed", "proposal expired", "proposal dismissed"} {
		require.Empty(t, buttons(cases[name][0]), name)
	}
	run := buttons(cases["review"][0])
	require.Len(t, run, 1, "Run alone: nothing runs until it is clicked")
	require.Equal(t, slack.Button{ActionID: slack.ActionRun, Text: "Load", Value: slack.ButtonValue{Action: cardAction,
		PayloadHash: strings.Repeat("c", 64)}, Style: slack.StylePrimary}, run[0])
	require.Contains(t, fmt.Sprint(cases["review"][0].Blocks), "Runs as you (Grace Hopper).")
	require.Contains(t, fmt.Sprint(cases["review without a name"][0].Blocks), "Runs as you. Nothing runs")
	del := buttons(cases["review of a delete"][0])[0]
	require.Equal(t, slack.StyleDanger, del.Style)
	require.NotNil(t, del.Confirm)
	require.Empty(t, buttons(cases["review of a workflow's steps"][0]), "Slack can't show the steps it approves")
	require.Contains(t, fmt.Sprint(cases["review of a workflow's steps"][0].Blocks), "can’t run from Slack")
	require.NotContains(t, fmt.Sprint(cases["review of a workflow's steps"][0].Blocks), "in this thread in Foundry", "no Foundry thread shows it")
	name := buttons(cases["review of a workflow's name"][0])
	require.Len(t, name, 1, "an edit without steps runs")
	require.Equal(t, slack.ActionRun, name[0].ActionID)

	// A review carries the steps it showed back to Run.
	m := review("update_workflow", agent.UpdateAutomationDisplay{Automation: renewals, Name: text("x")}, slack.CardReview{SpecHash: spec})
	require.Equal(t, spec, buttons(m)[0].Value.SpecHash)
}

// A bot's proposal event is posted once, under its action's key.
func TestProposalDue(t *testing.T) {
	r := slack.Reply{TurnID: turn}
	due := r.Apply(agent.Proposed{ActionID: cardAction, Operation: "create_load"})
	require.Equal(t, slack.ProposalDue{Proposed: agent.Proposed{ActionID: cardAction, Operation: "create_load"}}, due)
	require.Equal(t, "a:"+cardAction, due.Key())
	require.Equal(t, slack.Reply{TurnID: turn}, r, "the reply itself doesn't change")
}

func ExampleSite_Proposal() {
	s, _ := slack.NewSite("https://foundry.helix-db.com")
	m, _ := s.Proposal(slack.Proposal{ActionID: "01JBACTXN0000000000000000A", Operation: "create_load", PayloadHash: strings.Repeat("c", 64)},
		"U0ADA0001", slack.CardRan{By: "U0GRACE01"})
	fmt.Println(m.Text)
	fmt.Println(m.Blocks[1].(slack.Context).Elements[0])
	// Output:
	// Load a version
	// Proposed for <@U0ADA0001>. Run by <@U0GRACE01>: succeeded.
}
