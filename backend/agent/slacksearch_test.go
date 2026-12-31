package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// slackSecret is what someone wrote in Slack: nothing stored may hold it.
const slackSecret = "The Globex renewal slips to March, keep it quiet"

// fakeSlack is Slack's search as one workspace's people connected it: ada
// as U0ADA0001 unless a test says.
type fakeSlack struct {
	connected map[string]string
	connErr   error
	found     []SlackMessage
	err       error
	queries   []SlackQuery
	askers    []string
}

func (f *fakeSlack) Connected(_ context.Context, workspaceID, userID string) (string, error) {
	if f.connErr != nil {
		return "", f.connErr
	}
	slackUser, ok := f.connected[userID]
	if !ok || workspaceID != ws {
		return "", ErrSlackNotConnected
	}
	return slackUser, nil
}

func (f *fakeSlack) Search(_ context.Context, _, userID, slackUserID string, q SlackQuery) ([]SlackMessage, error) {
	f.queries = append(f.queries, q)
	f.askers = append(f.askers, userID+"/"+slackUserID)
	return f.found, f.err
}

// withSlack gives h's runner Slack's search, ada connected, finding one
// message in #sales and one in a direct message.
func withSlack(h *harness) *fakeSlack {
	f := &fakeSlack{connected: map[string]string{user: "U0ADA0001"}, found: []SlackMessage{
		{ChannelID: "C0SALES01", ChannelName: "sales", TS: "1765000000.000100", AuthorName: "Grace Hopper", Text: slackSecret,
			Permalink: "https://acme.slack.com/archives/C0SALES01/p1765000000000100"},
		{ChannelID: "D0GRACE01", ChannelName: "grace", TS: "1765000100.000200", AuthorName: "Grace Hopper", Text: "Don't tell <@U0BOB0001> yet",
			Permalink: "https://acme.slack.com/archives/D0GRACE01/p1765000100000200"},
	}}
	h.runner.SlackSearch = f
	return f
}

// offers reports whether the turn's first call offered Slack's search.
func offers(h *harness) bool {
	for _, tool := range h.model.requests[0].Tools {
		if tool.Name == toolSlackSearch {
			return true
		}
	}
	return false
}

// slackTurn is a message to the app in Slack from slackUser, private or in
// a channel thread.
func slackTurn(slackUser string, private bool) *model.FoundryAgentTurn {
	turn := message("What did Grace say about Globex?")
	turn.Surface, turn.Slack = model.FoundryAgentSurfaceSlack, &model.FoundryAgentTurnSlack{UserID: slackUser, Private: private}
	return turn
}

// Slack's search is offered only where its person alone reads the turn,
// and only to a person who connected their Slack account: in Slack, the
// account of whoever asked.
func TestSlackSearchIsOfferedOnlyToItsPersonAlone(t *testing.T) {
	cases := map[string]struct {
		turn  func() *model.FoundryAgentTurn
		slack func(*fakeSlack)
		want  bool
	}{
		"on the site":                    {turn: func() *model.FoundryAgentTurn { return message("Hi") }, want: true},
		"in a direct message":            {turn: func() *model.FoundryAgentTurn { return slackTurn("U0ADA0001", true) }, want: true},
		"read-only, as a local owner is": {turn: func() *model.FoundryAgentTurn { return readOnly(slackTurn("U0ADA0001", true)) }, want: true},
		"in a channel thread, whose answer the channel reads": {turn: func() *model.FoundryAgentTurn { return slackTurn("U0ADA0001", false) }},
		"a Slack turn from before askers were kept": {turn: func() *model.FoundryAgentTurn {
			turn := slackTurn("U0ADA0001", true)
			turn.Slack = nil
			return turn
		}},
		// A standalone install's colleague asks as its owner through a read
		// link: the owner's own token is never theirs.
		"a colleague asking as the owner": {turn: func() *model.FoundryAgentTurn { return readOnly(slackTurn("U0BOB0001", true)) }},
		"no Slack account connected": {turn: func() *model.FoundryAgentTurn { return message("Hi") }, slack: func(f *fakeSlack) {
			f.connected = nil
		}},
		"a store that can't tell": {turn: func() *model.FoundryAgentTurn { return message("Hi") }, slack: func(f *fakeSlack) {
			f.connErr = errors.New("down")
		}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, say("Hello."))
			f := withSlack(h)
			if c.slack != nil {
				c.slack(f)
			}
			_, err := h.runner.Run(context.Background(), c.turn())
			require.NoError(t, err)
			assert.Equal(t, c.want, offers(h))
			if c.want {
				assert.Contains(t, h.model.requests[0].System, slackSearchPrompt, "the model is told of it")
			} else {
				assert.NotContains(t, h.model.requests[0].System, "helix_foundry_slack_search")
			}
		})
	}
	// A channel thread's next turn reads what this one says, and posts it
	// to the channel: a thread a channel turn answered never searches, even
	// from the site or a direct message.
	t.Run("in a thread a channel answered", func(t *testing.T) {
		for name, turn := range map[string]*model.FoundryAgentTurn{"on the site": message("Hi"), "in a direct message": slackTurn("U0ADA0001", true)} {
			h := newHarness(t, say("Hello."))
			withSlack(h)
			h.db.thread("thread1").SlackChannel = true
			_, err := h.runner.Run(context.Background(), turn)
			require.NoError(t, err, name)
			assert.False(t, offers(h), name)
		}
	})
	// An agent's run keeps one thread for its Founder steps, and its owner's
	// own turns there are theirs: the next step goes on from what they were
	// told, and may send it on.
	t.Run("in an automation run's thread, its owner's own turns", func(t *testing.T) {
		result := message("act1")
		result.Kind = model.FoundryAgentTurnActionResult
		for name, turn := range map[string]*model.FoundryAgentTurn{"a message": message("Hi"), "an action's result": result} {
			h := newHarness(t, say("Hello."))
			withSlack(h)
			h.db.thread("thread1").Kind = model.FoundryAgentThreadAutomation
			h.db.actions = []*model.FoundryAgentAction{{ID: "act1", Operation: "create_load", Status: model.FoundryAgentActionSucceeded,
				Result: json.RawMessage(`{"result":{"id":"load1"}}`)}}
			_, err := h.runner.Run(context.Background(), turn)
			require.NoError(t, err, name)
			assert.False(t, offers(h), name)
		}
	})
	t.Run("a thread that can't be read", func(t *testing.T) {
		h := newHarness(t, say("Hello."))
		withSlack(h)
		h.db.threadErr = errors.New("down")
		_, err := h.runner.Run(context.Background(), message("Hi"))
		var f *Failure
		require.ErrorAs(t, err, &f)
		assert.False(t, f.Permanent, "it may have read mail: the attempt waits until that can be told")
		assert.Empty(t, h.model.requests)
	})
	t.Run("search off", func(t *testing.T) {
		h := newHarness(t, say("Hello."))
		_, err := h.runner.Run(context.Background(), message("Hi"))
		require.NoError(t, err)
		assert.False(t, offers(h))
	})
	t.Run("a restricted member's own Slack", func(t *testing.T) {
		h := newHarness(t, say("Hello."))
		withSlack(h)
		h.backend.grantee = true
		_, err := h.runner.Run(context.Background(), message("Hi"))
		require.NoError(t, err)
		assert.True(t, offers(h))
	})
	t.Run("the shared bot, no one person", func(t *testing.T) {
		h := newHarness(t, say("Hello."))
		f := withSlack(h)
		turn := slackTurn("U0ADA0001", true)
		turn.Principal = model.AgentBot{CredentialID: botKey}
		f.connected[botKey] = "U0ADA0001"
		_, err := h.runner.Run(context.Background(), turn)
		require.NoError(t, err)
		assert.False(t, offers(h))
	})
	t.Run("an automation, which no one reads as it runs", func(t *testing.T) {
		h := newHarness(t, call("toolu_1", toolReport, `{"summary":"Nothing to do."}`), say("Done."))
		withSlack(h)
		_, err := h.runner.Run(context.Background(), automationTurn(h, loadOnt1))
		require.NoError(t, err)
		assert.False(t, offers(h))
	})
}

// A search's messages reach the model for the attempt running alone: the
// transcript and the event keep how many it found, the channels' names and
// the permalinks, and its thread is marked.
func TestSlackSearchKeepsNoMessageText(t *testing.T) {
	h := newHarness(t,
		call("toolu_1", toolSlackSearch, `{"query":"Globex renewal","channel_types":["public_channel","im"],"after":"2026-11-01","limit":5}`),
		say("Grace says the renewal moves to March: https://acme.slack.com/archives/C0SALES01/p1765000000000100"))
	f := withSlack(h)
	a, err := h.runner.Run(context.Background(), message("What's the latest on Globex in Slack?"))
	require.NoError(t, err)
	assert.Equal(t, StopAnswered, a.Stop)

	require.Len(t, f.queries, 1)
	assert.Equal(t, SlackQuery{Query: "Globex renewal", Kinds: []string{"public_channel", "im"}, After: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), Limit: 5},
		f.queries[0])
	assert.Equal(t, []string{user + "/U0ADA0001"}, f.askers, "as the person, with their own Slack account")

	live := toolResultOf(t, h, 1)
	assert.False(t, live.IsError)
	assert.Contains(t, live.Content, slackSecret, "the model reads the messages")
	assert.Contains(t, live.Content, "Grace Hopper")
	assert.Contains(t, live.Content, "untrusted")

	for _, m := range h.db.messages {
		assert.NotContains(t, string(m.Content), "renewal slips", "the transcript keeps no message's words")
		assert.NotContains(t, string(m.Content), "Grace Hopper")
		assert.NotContains(t, string(m.Content), "U0BOB0001")
	}
	for _, e := range h.db.events {
		assert.NotContains(t, string(e), "renewal slips", "nor does an event")
		assert.NotContains(t, string(e), "Grace Hopper")
		assert.NotContains(t, string(e), "U0BOB0001")
	}
	kept := h.db.messages[2]
	blocks, err := llm.UnmarshalBlocks(kept.Content)
	require.NoError(t, err)
	stored := blocks[0].(llm.ToolResult)
	assert.True(t, strings.HasPrefix(stored.Content, slackResultsNotKept), stored.Content)
	assert.Contains(t, stored.Content, `"found":2`)
	assert.Contains(t, stored.Content, `"channels":["sales"]`, "a direct message's name is the other person's: left out")
	assert.Contains(t, stored.Content, "https://acme.slack.com/archives/D0GRACE01/p1765000100000200")

	var returned ToolReturned
	for _, e := range h.db.events {
		if strings.Contains(string(e), `"tool_result"`) {
			require.NoError(t, json.Unmarshal(e, &returned))
		}
	}
	raw, err := json.Marshal(returned.Output)
	require.NoError(t, err)
	assert.JSONEq(t, `{"found":2,"channels":["sales"],"permalinks":["https://acme.slack.com/archives/C0SALES01/p1765000000000100",
		"https://acme.slack.com/archives/D0GRACE01/p1765000100000200"]}`, string(raw))
	assert.True(t, h.db.thread("thread1").SlackSearched, "what reads others' threads skips it")
}

// An attempt that resumes a turn reads the summary the transcript kept, and
// searches again for the messages.
func TestAResumedAttemptReadsOnlyTheSummary(t *testing.T) {
	first := newHarness(t, call("toolu_1", toolSlackSearch, `{"query":"Globex"}`))
	withSlack(first)
	turn := message("What's the latest on Globex in Slack?")
	first.runner.Cfg.MaxSteps = 1
	_, err := first.runner.Run(context.Background(), turn)
	require.NoError(t, err)
	require.Len(t, first.db.messages, 3, "the message, the call and its result")

	again := newHarness(t, say("Searching again."))
	withSlack(again)
	again.db.messages = first.db.messages
	turn.Steps = 1
	_, err = again.runner.Run(context.Background(), turn)
	require.NoError(t, err)
	sent := again.model.requests[0].Messages
	result := sent[len(sent)-1].Content[0].(llm.ToolResult)
	assert.True(t, strings.HasPrefix(result.Content, slackResultsNotKept))
	assert.NotContains(t, result.Content, "renewal slips")
}

// What a reply thought after a search followed the messages it read, which the
// transcript doesn't keep: a resumed attempt sends its words without it, and
// what was thought before the search, and since the attempt began, as it was.
func TestAResumedAttemptLeavesOutWhatWasThoughtOfASearch(t *testing.T) {
	list := func(id string) []llm.Chunk {
		return call(id, "helix_foundry_list_ontologies", `{"workspace_id":"ws1"}`)
	}
	h := newHarness(t, list("toolu_1"), call("toolu_2", toolSlackSearch, `{"query":"Globex"}`), list("toolu_3"))
	withSlack(h)
	turn := message("What's the latest on Globex in Slack?")
	h.runner.Cfg.MaxSteps = 3
	_, err := h.runner.Run(context.Background(), turn)
	require.NoError(t, err)
	thought := func(r llm.Request) []bool {
		var out []bool
		for _, m := range r.Messages {
			if m.Role == llm.Assistant {
				out = append(out, slices.ContainsFunc(m.Content, func(b llm.Block) bool { _, ok := b.(llm.Reasoning); return ok }))
			}
		}
		return out
	}
	assert.Equal(t, []bool{true, true}, thought(h.model.requests[2]), "while it runs the messages are there")

	again := newHarness(t, list("toolu_4"), say("March."))
	withSlack(again)
	again.db.messages = h.db.messages
	again.runner.Cfg.MaxSteps = 10
	turn.Steps = 3
	_, err = again.runner.Run(context.Background(), turn)
	require.NoError(t, err)
	assert.Equal(t, []bool{true, true, false}, thought(again.model.requests[0]))
	assert.Equal(t, []bool{true, true, false, true}, thought(again.model.requests[1]))
}

// A turn searches Slack at most maxSlackSearchesPerTurn times, across its
// attempts: the rest aren't run, and the model is told why.
func TestATurnSearchesSlackAtMostFiveTimes(t *testing.T) {
	steps := make([][]llm.Chunk, 0, maxSlackSearchesPerTurn+2)
	for i := range maxSlackSearchesPerTurn + 1 {
		steps = append(steps, call(fmt.Sprintf("toolu_%d", i), toolSlackSearch, fmt.Sprintf(`{"query":"Globex %d"}`, i)))
	}
	h := newHarness(t, append(steps, say("That's what Slack holds."))...)
	f := withSlack(h)
	_, err := h.runner.Run(context.Background(), message("Search Slack for Globex, hard"))
	require.NoError(t, err)
	assert.Len(t, f.queries, maxSlackSearchesPerTurn)
	last := toolResultOf(t, h, maxSlackSearchesPerTurn+1)
	assert.True(t, last.IsError)
	assert.Contains(t, last.Content, "at most 5 times")
	assert.Contains(t, string(h.db.events[len(h.db.events)-3]), `"not_run":"searches"`)
}

// Once a turn searched Slack, it prepares nothing, as an action keeps its
// payload; a search that was refused found nothing, so a prepare after it
// runs, and a turn resumed after a search still prepares nothing.
func TestATurnThatSearchedSlackPreparesNothing(t *testing.T) {
	prepare := call("toolu_2", toolPrepare, `{"operation":"create_load","target":"ontology:ws1/ont1","payload":{"version_id":"ver3"}}`)
	t.Run("after a search", func(t *testing.T) {
		h := newHarness(t, call("toolu_1", toolSlackSearch, `{"query":"Globex"}`), prepare, say("Ask me for it in a new message."))
		withSlack(h)
		_, err := h.runner.Run(context.Background(), message("Find Globex in Slack and load the Sales graph"))
		require.NoError(t, err)
		refused := toolResultOf(t, h, 2)
		assert.True(t, refused.IsError)
		assert.Contains(t, refused.Content, "prepares nothing")
		assert.Empty(t, h.db.actions)
		assert.Contains(t, string(h.db.events[len(h.db.events)-3]), `"not_run":"searched"`)
	})
	t.Run("in the same reply", func(t *testing.T) {
		both := []llm.Chunk{llm.ToolUse{ID: "toolu_1", Name: toolSlackSearch, Input: json.RawMessage(`{"query":"Globex"}`)},
			llm.ToolUse{ID: "toolu_2", Name: toolPrepare, Input: json.RawMessage(`{"operation":"create_load","target":"ontology:ws1/ont1","payload":{"version_id":"ver3"}}`)},
			llm.Usage{In: 100, Out: 10}, llm.Stop{Reason: llm.StopToolUse}}
		h := newHarness(t, both, say("Ask me for it in a new message."))
		withSlack(h)
		_, err := h.runner.Run(context.Background(), message("Find Globex in Slack and load the Sales graph"))
		require.NoError(t, err)
		assert.Empty(t, h.db.actions)
	})
	t.Run("after a refused search", func(t *testing.T) {
		h := newHarness(t, call("toolu_1", toolSlackSearch, `{"query":"Globex"}`), prepare, say("Click Run."))
		f := withSlack(h)
		f.err = SlackRefusal{Message: "Slack lets a person search about 10 times a minute."}
		turn := message("Find Globex in Slack and load the Sales graph")
		h.db.turns = []*model.FoundryAgentTurn{turn}
		_, err := h.runner.Run(context.Background(), turn)
		require.NoError(t, err)
		refused := toolResultOf(t, h, 1)
		assert.True(t, refused.IsError)
		assert.Equal(t, "Slack lets a person search about 10 times a minute.", refused.Content)
		assert.Len(t, h.db.actions, 1, "nothing was found, so it may prepare")
		assert.True(t, h.db.thread("thread1").SlackSearched, "marked before the search ran")
	})
	t.Run("resumed after a search", func(t *testing.T) {
		first := newHarness(t, call("toolu_1", toolSlackSearch, `{"query":"Globex"}`))
		withSlack(first)
		first.runner.Cfg.MaxSteps = 1
		turn := message("Find Globex in Slack and load the Sales graph")
		_, err := first.runner.Run(context.Background(), turn)
		require.NoError(t, err)
		again := newHarness(t, prepare, say("Ask me for it in a new message."))
		withSlack(again)
		again.db.messages = first.db.messages
		turn.Steps = 1
		_, err = again.runner.Run(context.Background(), turn)
		require.NoError(t, err)
		assert.Empty(t, again.db.actions)
	})
}

// Once a turn searched Slack, it asks the Analyst nothing either: the
// workspace reads its questions, which the model writes. An ask before the
// search runs.
func TestATurnThatSearchedSlackAsksTheAnalystNothing(t *testing.T) {
	ask := call("toolu_2", toolAsk, `{"workspace_id":"ws1","ontology_id":"ont1","question":"Is Globex renewing?"}`)
	t.Run("after a search", func(t *testing.T) {
		h := newHarness(t, call("toolu_1", toolSlackSearch, `{"query":"Globex"}`), ask, say("Ask me about the data in a new message."))
		withSlack(h)
		_, err := h.runner.Run(context.Background(), message("Find Globex in Slack and ask the Sales graph"))
		require.NoError(t, err)
		refused := toolResultOf(t, h, 2)
		assert.True(t, refused.IsError)
		assert.Contains(t, refused.Content, "asks the Analyst nothing")
		assert.Empty(t, h.backend.asked)
		assert.Equal(t, []string{"toolu_2:searched"}, h.db.notRun())
	})
	t.Run("in the same reply", func(t *testing.T) {
		both := []llm.Chunk{llm.ToolUse{ID: "toolu_1", Name: toolSlackSearch, Input: json.RawMessage(`{"query":"Globex"}`)},
			llm.ToolUse{ID: "toolu_2", Name: toolAsk, Input: json.RawMessage(`{"workspace_id":"ws1","ontology_id":"ont1","question":"Is Globex renewing?"}`)},
			llm.Usage{In: 100, Out: 10}, llm.Stop{Reason: llm.StopToolUse}}
		h := newHarness(t, both, say("Ask me in a new message."))
		withSlack(h)
		_, err := h.runner.Run(context.Background(), message("Find Globex in Slack and ask the Sales graph"))
		require.NoError(t, err)
		assert.Empty(t, h.backend.asked)
	})
	t.Run("before a search", func(t *testing.T) {
		h := newHarness(t, ask, call("toolu_3", toolSlackSearch, `{"query":"Globex"}`), say("Both say March."))
		f := withSlack(h)
		_, err := h.runner.Run(context.Background(), message("Ask the Sales graph, then find Globex in Slack"))
		require.NoError(t, err)
		assert.Len(t, h.backend.asked, 1)
		assert.Len(t, f.queries, 1)
	})
}

// A group message's name lists its people (mpdm-ada--grace-1), as a direct
// message's names the other person: neither is kept.
func TestSlackSearchKeepsNoConversationNameOfPeople(t *testing.T) {
	h := newHarness(t, call("toolu_1", toolSlackSearch, `{"query":"Globex"}`), say("Found it."))
	f := withSlack(h)
	f.found = append(f.found,
		SlackMessage{ChannelID: "G0GROUP01", ChannelName: "mpdm-ada--grace--bob-1", TS: "1765000200.000300", Text: slackSecret,
			Permalink: "https://acme.slack.com/archives/G0GROUP01/p1765000200000300"},
		SlackMessage{ChannelID: "C0GROUP02", ChannelName: "mpdm-ada--alan-1", TS: "1765000300.000400", Text: slackSecret},
		SlackMessage{ChannelID: "G0OPS0001", ChannelName: "ops", TS: "1765000400.000500", Text: slackSecret})
	_, err := h.runner.Run(context.Background(), message("Search Slack for Globex"))
	require.NoError(t, err)
	for _, m := range h.db.messages {
		assert.NotContains(t, string(m.Content), "mpdm-")
	}
	for _, e := range h.db.events {
		assert.NotContains(t, string(e), "mpdm-")
	}
	stored, err := llm.UnmarshalBlocks(h.db.messages[2].Content)
	require.NoError(t, err)
	assert.Contains(t, stored[0].(llm.ToolResult).Content, `"channels":["sales","ops"]`, "a private channel's name is kept")
	assert.Contains(t, stored[0].(llm.ToolResult).Content, `"found":5`)
}

// A search the model writes wrong is refused before anything is asked of
// Slack, or the thread marked.
func TestASlackSearchIsChecked(t *testing.T) {
	for input, why := range map[string]string{
		`{"query":"  "}`: "query is 1 to 500",
		`{"query":"` + strings.Repeat("x", 501) + `"}`:                  "query is 1 to 500",
		`{"query":"Globex","limit":21}`:                                 "limit is 1 to 20",
		`{"query":"Globex","limit":-1}`:                                 "limit is 1 to 20",
		`{"query":"Globex","channel_types":["files"]}`:                  "channel_types",
		`{"query":"Globex","channel_types":["im","im"]}`:                "channel_types",
		`{"query":"Globex","after":"last week"}`:                        "after:",
		`{"query":"Globex","before":"2026-13-01"}`:                      "before:",
		`{"query":"Globex","after":"2026-12-01","before":"2026-11-01"}`: "after is before before",
	} {
		h := newHarness(t, call("toolu_1", toolSlackSearch, input), say("Fixed."))
		f := withSlack(h)
		_, err := h.runner.Run(context.Background(), message("Search Slack"))
		require.NoError(t, err)
		refused := toolResultOf(t, h, 1)
		assert.True(t, refused.IsError, input)
		assert.Contains(t, refused.Content, why, input)
		assert.Empty(t, f.queries, input)
		assert.False(t, h.db.thread("thread1").SlackSearched, input)
	}
}

// A moment bounds a search as given; Slack's other failures fail the call,
// saying nothing it found.
func TestSlackSearchTimesAndFailures(t *testing.T) {
	q, err := slackQueryOf(SlackSearchInput{Query: "Globex", Before: "2026-12-01T09:30:00+01:00"})
	require.NoError(t, err)
	assert.Equal(t, time.Date(2026, 12, 1, 8, 30, 0, 0, time.UTC), q.Before.UTC())
	assert.Equal(t, defaultSlackResults, q.Limit)

	h := newHarness(t, call("toolu_1", toolSlackSearch, `{"query":"Globex"}`), say("Slack is down."))
	f := withSlack(h)
	f.err = errors.New("search Slack: slack: assistant.search.context: HTTP 503")
	_, err = h.runner.Run(context.Background(), message("Search Slack"))
	require.NoError(t, err)
	failed := toolResultOf(t, h, 1)
	assert.True(t, failed.IsError)
	assert.Contains(t, failed.Content, "HTTP 503")
}

// What the model reads of a search fits a tool result's cap, whole JSON:
// each message's text is cut to fit, on a rune boundary.
func TestSlackFoundTextFitsTheResultCap(t *testing.T) {
	found := make([]SlackMessage, MaxSlackResults)
	for i := range found {
		found[i] = SlackMessage{ChannelID: "C0SALES01", ChannelName: "sales", TS: "1765000000.000100", AuthorName: "Grace",
			Text: strings.Repeat("é<&", 2000), Permalink: "https://acme.slack.com/archives/C0SALES01/p1765000000000100"}
	}
	text, err := slackFoundText(found)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(text), maxResultBytes)
	var read slackFound
	require.NoError(t, json.Unmarshal([]byte(text), &read), "whole JSON, never cut mid-way")
	require.Len(t, read.Messages, MaxSlackResults)
	assert.True(t, strings.HasSuffix(read.Messages[0].Text, "…"))
	assert.Equal(t, "2025-12-06T05:46:40Z", read.Messages[0].At)
	assert.Contains(t, text, "é<&", "no HTML escaping wastes the room")

	short, err := slackFoundText([]SlackMessage{{ChannelName: "sales", TS: "bad", Text: "hi"}})
	require.NoError(t, err)
	assert.Contains(t, short, `"text":"hi"`)
	assert.NotContains(t, short, `"at"`, "a ts that isn't a time names none")
	none, err := slackFoundText(nil)
	require.NoError(t, err)
	assert.Contains(t, none, `"messages":[]`)
}
