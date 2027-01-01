package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/agent/agentquestion"
	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/gmail"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

const (
	allowOnce   = "ALLOW_ONCE"
	allowAlways = "ALLOW_TOOL_ALWAYS"
	otherMail   = `{"thread_id":"18c2f1"}`
)

// questionCanaries are what Google's question holds in these tests, and the
// choices a person may make: none may be kept, shown to the model or logged.
var questionCanaries = append(slices.Clone(canaries), "canary-question", "canary-title", "canary-label", "canary-state", allowOnce, allowAlways, gmail.DenyOnce)

// googleAsks is Google asking about every call that carries no answer.
func googleAsks(call string, answer *gmail.Answer) *gmail.Question {
	if answer != nil {
		return nil
	}
	return &gmail.Question{Request: "approval_choice", Field: "approval_choice", State: "canary-state " + call,
		Message: "canary-question of canary-sender@example.com about " + call, Title: "canary-title",
		Choices: []gmail.Choice{{Value: allowOnce, Label: "canary-label"}, {Value: allowAlways, Label: "canary-label"}, {Value: gmail.DenyOnce, Label: "canary-label"}}}
}

// calls is one reply making several calls: id, name and input of each.
func calls(each ...[3]string) []llm.Chunk {
	chunks := []llm.Chunk{llm.Reasoning{Writer: "w", Signature: "sig", Text: "canary-thought"}}
	for _, c := range each {
		chunks = append(chunks, llm.ToolUse{ID: c[0], Name: c[1], Input: json.RawMessage(c[2])})
	}
	return append(chunks, llm.Usage{In: 100, Out: 10}, llm.Stop{Reason: llm.StopToolUse})
}

// asksOf is what Google asked in the turn, as the site's route opens it.
func asksOf(t *testing.T, h *harness, turn *model.FoundryAgentTurn) []MailAsk {
	t.Helper()
	require.Contains(t, h.db.approvals, turn.ID)
	asks, err := OpenMailAsks(h.keys, h.db.approvals[turn.ID])
	require.NoError(t, err)
	return asks
}

// answerGoogle is the person's answers to what Google asked in asking, by the
// call each is about, and the turn their Send makes.
func answerGoogle(t *testing.T, h *harness, asking *model.FoundryAgentTurn, choices map[string]string) *model.FoundryAgentTurn {
	t.Helper()
	asking.Status = model.FoundryAgentTurnDone
	var given []agentquestion.Answer
	for _, id := range slices.Sorted(maps.Keys(choices)) {
		given = append(given, agentquestion.Answer{QuestionID: id, Options: []string{choices[id]}})
	}
	checked, err := CheckMailChoices(asksOf(t, h, asking), given)
	require.NoError(t, err)
	h.db.approvals[asking.ID].Choices = checked
	turn := message(asking.ID)
	turn.ID, turn.Kind, turn.Answers = asking.ID+"+", model.FoundryAgentTurnAnswers, []agentquestion.Answer{}
	h.db.turns = append(h.db.turns, turn)
	return turn
}

// askedByGoogle runs a person's message until Google asks them.
func askedByGoogle(t *testing.T, ctx context.Context, h *harness) *model.FoundryAgentTurn {
	t.Helper()
	turn := message("What did Grace say about the renewal?")
	h.db.turns = append(h.db.turns, turn)
	a, err := h.runner.Run(ctx, turn)
	require.NoError(t, err)
	require.Equal(t, StopAsked, a.Stop)
	return turn
}

// resultsIn are the results the harness's request n sends, by their call.
func resultsIn(h *harness, n int) map[string]llm.ToolResult {
	out := map[string]llm.ToolResult{}
	for _, m := range h.model.requests[n].Messages {
		for _, b := range m.Content {
			if r, ok := b.(llm.ToolResult); ok {
				out[r.ToolUseID] = r
			}
		}
	}
	return out
}

func holdsNone(t *testing.T, where, text string, words []string) {
	t.Helper()
	for _, word := range words {
		assert.NotContains(t, text, word, where)
	}
}

// Google asks, the person allows, and the turn their Send makes reads the
// mail and goes on: the question, the choice and the mail are kept nowhere
// but the sealed row, which is gone once taken.
func TestGoogleAsksAndThePersonAllows(t *testing.T) {
	ctx, lines := logged()
	h := newHarness(t, call("toolu_1", toolMailSearch, searchMail), say("It moves to March."))
	f := withMail(h)
	f.asks = googleAsks
	asking := askedByGoogle(t, ctx, h)
	assert.Equal(t, []string{"started", "tool_call", "tool_result", "finished"}, h.db.eventTypes())
	var returned ToolReturned
	require.NoError(t, json.Unmarshal(h.db.events[2], &returned))
	assert.Equal(t, ToolReturned{ToolUseID: "toolu_1", Name: toolMailSearch, IsError: true, NotRun: NotRunApproval}, returned)
	assert.True(t, h.db.asked[asking.ID].Gmail)
	assert.Empty(t, h.db.asked[asking.ID].Questions)
	assert.NotNil(t, h.db.thread("thread1").MailRead, "a thread Google asked in is closed as one that read")
	assert.Equal(t, []MailAsk{{ID: "toolu_1", Tool: "search_threads", Question: *googleAsks("search", nil)}}, asksOf(t, h, asking))
	assert.NotContains(t, string(h.db.approvals[asking.ID].Sealed), "canary")

	h.db.events = nil
	turn := answerGoogle(t, h, asking, map[string]string{"toolu_1": allowOnce})
	a, err := h.runner.Run(ctx, turn)
	require.NoError(t, err)
	assert.Equal(t, StopAnswered, a.Stop)
	assert.Equal(t, []string{"search", "search " + allowOnce}, f.answers)
	assert.Equal(t, f.queries[0], f.queries[1], "the same search")
	assert.Empty(t, h.db.approvals, "taken")
	assert.Equal(t, []string{"started", "tool_call", "tool_result", "text", "finished"}, h.db.eventTypes(), "the read shows as the new turn's step")

	require.Len(t, h.model.requests, 2)
	assert.Contains(t, resultsIn(h, 1)["toolu_1"].Content, "canary-subject", "the model reads the mail in the call's own place")
	sent := h.model.requests[1].Messages
	assert.Equal(t, []llm.Block{llm.Text{Text: mailAnswered}}, sent[len(sent)-1].Content)
	assert.Contains(t, fmt.Sprint(sent[0]), "What did Grace say", "it goes on from the person's words")
	assert.NotContains(t, fmt.Sprint(sent), "canary-thought", "without what it thought before")
	holdsNone(t, "the prompt", fmt.Sprint(sent)+h.model.requests[1].System, []string{"canary-question", "canary-title", "canary-label", "canary-state", allowOnce, allowAlways})

	rows, err := json.Marshal(h.db.turns)
	require.NoError(t, err)
	// The turns' rows hold the checked answers of no one.
	holdsNone(t, "the store", kept(h)+string(rows), slices.DeleteFunc(slices.Clone(questionCanaries), func(s string) bool { return s == "canary-thought" }))
	holdsNone(t, "the log", lines.String(), questionCanaries)
	blocks, err := llm.UnmarshalBlocks(h.db.messages[2].Content)
	require.NoError(t, err)
	assert.Equal(t, []llm.Block{llm.ToolResult{ToolUseID: "toolu_1", Content: mailAsked}}, blocks, "for good")
}

// A restricted member's mail is their own as anyone's: Google asks them too.
func TestGoogleAsksARestrictedMember(t *testing.T) {
	h := newHarness(t, call("toolu_1", toolMailRead, readMail), say("It moves to March."))
	h.backend.grantee = true
	f := withMail(h)
	f.asks = googleAsks
	asking := askedByGoogle(t, context.Background(), h)
	a, err := h.runner.Run(context.Background(), answerGoogle(t, h, asking, map[string]string{"toolu_1": allowOnce}))
	require.NoError(t, err)
	assert.Equal(t, StopAnswered, a.Stop)
	assert.Contains(t, resultsIn(h, 1)["toolu_1"].Content, "canary-body")
}

// Two threads of one reply are asked about together, once, and an answer
// that Google meets with another question is said so, without a second card.
func TestGoogleAsksAboutEachReadOfAReply(t *testing.T) {
	h := newHarness(t, calls([3]string{"toolu_1", toolMailRead, readMail}, [3]string{"toolu_2", toolMailRead, otherMail}), say("Both agree."))
	f := withMail(h)
	f.asks = googleAsks
	asking := askedByGoogle(t, context.Background(), h)
	asks := asksOf(t, h, asking)
	require.Len(t, asks, 2)
	assert.Equal(t, []string{"toolu_1", "get_thread", "toolu_2", "get_thread"}, []string{asks[0].ID, asks[0].Tool, asks[1].ID, asks[1].Tool})

	f.asks = func(call string, _ *gmail.Answer) *gmail.Question {
		if call == "18c2f1" {
			return googleAsks(call, nil)
		}
		return nil
	}
	a, err := h.runner.Run(context.Background(), answerGoogle(t, h, asking, map[string]string{"toolu_1": allowOnce, "toolu_2": allowAlways}))
	require.NoError(t, err)
	assert.Equal(t, StopAnswered, a.Stop)
	results := resultsIn(h, 1)
	assert.Contains(t, results["toolu_1"].Content, "canary-body")
	assert.Equal(t, llm.ToolResult{ToolUseID: "toolu_2", Content: mailStillAsked, IsError: true}, results["toolu_2"])
	assert.Empty(t, h.db.approvals)
}

// The usual request: Google asks about the search, then about the thread. The
// second turn reads what the first found again only by reading it: its own
// result is the attempt's alone.
func TestGoogleAsksTwiceInOneMessage(t *testing.T) {
	h := newHarness(t, call("toolu_1", toolMailSearch, searchMail), thinking("toolu_2", toolMailRead, readMail), say("It moves to March."))
	f := withMail(h)
	f.asks = googleAsks
	first := askedByGoogle(t, context.Background(), h)
	second := answerGoogle(t, h, first, map[string]string{"toolu_1": allowOnce})
	a, err := h.runner.Run(context.Background(), second)
	require.NoError(t, err)
	require.Equal(t, StopAsked, a.Stop)
	third := answerGoogle(t, h, second, map[string]string{"toolu_2": allowOnce})
	a, err = h.runner.Run(context.Background(), third)
	require.NoError(t, err)
	assert.Equal(t, StopAnswered, a.Stop)
	assert.Equal(t, []string{"search", "search " + allowOnce, "18c2f0", "18c2f0 " + allowOnce}, f.answers)
	results := resultsIn(h, 2)
	assert.Equal(t, mailAsked, results["toolu_1"].Content, "what the search found isn't kept")
	assert.Contains(t, results["toolu_2"].Content, "canary-body")
	holdsNone(t, "the store", kept(h), questionCanaries)
}

// Every other call of the reply runs, once, and the turn that goes on reads
// what it returned.
func TestTheRestOfTheReplyRunsOnce(t *testing.T) {
	h := newHarness(t, calls(
		[3]string{"toolu_1", toolAsk, `{"workspace_id":"ws1","ontology_id":"ont1","question":"Which invoices are due?"}`}, [3]string{"toolu_2", toolPrepare, makeDashboard}, [3]string{"toolu_3", toolMailSearch, searchMail},
		[3]string{"toolu_4", toolAskPerson, `{"questions":[{"text":"Which Grace?"}]}`}), say("Here it is."))
	f := withMail(h)
	f.asks = googleAsks
	turn := message("Make me a dashboard of invoices, and find Grace's mail")
	h.db.turns = append(h.db.turns, turn)
	a, err := h.runner.Run(context.Background(), turn)
	require.NoError(t, err)
	require.Equal(t, StopAsked, a.Stop)
	assert.True(t, h.db.asked[turn.ID].Gmail, "the turn's own question waits: Google asks first")
	require.Len(t, h.backend.asked, 1)
	require.Len(t, h.db.actions, 1)
	assert.Equal(t, model.FoundryAgentActionSucceeded, h.db.actions[0].Status, "made at once, as they asked")
	var last ToolReturned
	require.NoError(t, json.Unmarshal(h.db.events[len(h.db.events)-2], &last))
	assert.Equal(t, NotRunApproval, last.NotRun)

	_, err = h.runner.Run(context.Background(), answerGoogle(t, h, turn, map[string]string{"toolu_3": allowOnce}))
	require.NoError(t, err)
	assert.Len(t, h.backend.asked, 1, "asked once")
	assert.Len(t, h.backend.created, 1, "made once")
	results := resultsIn(h, 1)
	assert.NotEqual(t, earlierResult, results["toolu_1"].Content)
	assert.Contains(t, results["toolu_1"].Content, "answered")
	assert.NotEqual(t, earlierResult, results["toolu_2"].Content)
	assert.Contains(t, results["toolu_3"].Content, "canary-subject")
	assert.True(t, results["toolu_4"].IsError)
}

// A refusal beside an "always": Google has the refusal first, the model is
// told of it, and no later read of the message reaches Google.
func TestARefusalStopsTheMessagesReads(t *testing.T) {
	ctx, lines := logged()
	h := newHarness(t, calls([3]string{"toolu_1", toolMailRead, readMail}, [3]string{"toolu_2", toolMailRead, otherMail}),
		call("toolu_3", toolMailRead, otherMail), say("It moves to March."))
	f := withMail(h)
	f.asks = googleAsks
	asking := askedByGoogle(t, ctx, h)
	a, err := h.runner.Run(ctx, answerGoogle(t, h, asking, map[string]string{"toolu_1": allowAlways, "toolu_2": gmail.DenyOnce}))
	require.NoError(t, err)
	assert.Equal(t, StopAnswered, a.Stop)
	assert.Equal(t, []string{"18c2f0", "18c2f1", "18c2f1 " + gmail.DenyOnce, "18c2f0 " + allowAlways}, f.answers)
	results := resultsIn(h, 1)
	assert.Contains(t, results["toolu_1"].Content, "canary-body")
	assert.Equal(t, llm.ToolResult{ToolUseID: "toolu_2", Content: mailRefusedByPerson, IsError: true}, results["toolu_2"])
	assert.Equal(t, llm.ToolResult{ToolUseID: "toolu_3", Content: mailRefusedBefore, IsError: true}, resultsIn(h, 2)["toolu_3"])
	assert.NotContains(t, lines.String(), "canary")
	assert.NotContains(t, lines.String(), "DENY")
	// What they chose is kept nowhere: neither read says it was refused.
	assert.Equal(t, []string{"toolu_1:approval", "toolu_2:approval", "toolu_2:unapproved", "toolu_3:unapproved"}, h.db.notRun())
	rows, err := json.Marshal(h.db.turns)
	require.NoError(t, err)
	holdsNone(t, "the store", kept(h)+string(rows), []string{"allow", "ALLOW", "DENY", "refused"})
	blocks, err := llm.UnmarshalBlocks(h.db.messages[len(h.db.messages)-2].Content)
	require.NoError(t, err)
	assert.Equal(t, []llm.Block{llm.ToolResult{ToolUseID: "toolu_3", Content: mailUnapproved, IsError: true}}, blocks)
}

// A refusal of one read loses none of the message's others: what Google gave
// without asking is read again for the turn that goes on, whose model never
// saw what came beside the question, and no more is asked of the person.
func TestARefusalKeepsWhatWasReadUnasked(t *testing.T) {
	ctx, lines := logged()
	h := newHarness(t, call("toolu_1", toolMailSearch, searchMail),
		calls([3]string{"toolu_2", toolMailRead, readMail}, [3]string{"toolu_3", toolMailRead, otherMail}), say("It moves to March."))
	f := withMail(h)
	outside := func(call string, answer *gmail.Answer) *gmail.Question {
		if call != "18c2f1" {
			return nil
		}
		return googleAsks(call, answer)
	}
	f.asks = outside
	asking := askedByGoogle(t, ctx, h)
	a, err := h.runner.Run(ctx, answerGoogle(t, h, asking, map[string]string{"toolu_3": gmail.DenyOnce}))
	require.NoError(t, err)
	assert.Equal(t, StopAnswered, a.Stop)
	assert.Equal(t, []string{"search", "18c2f0", "18c2f1", "18c2f1 " + gmail.DenyOnce, "search", "18c2f0"}, f.answers, "the refusal first")
	results := resultsIn(h, 2)
	assert.Contains(t, results["toolu_1"].Content, "canary-subject")
	assert.Contains(t, results["toolu_2"].Content, "canary-body")
	assert.Equal(t, mailRefusedByPerson, results["toolu_3"].Content)
	holdsNone(t, "the store", kept(h), questionCanaries)
	assert.NotContains(t, lines.String(), "canary")
}

// A read made again that Google now asks about stops there: no second card,
// and no answer of theirs goes with it.
func TestAReadMadeAgainAsksNoOne(t *testing.T) {
	h := newHarness(t, calls([3]string{"toolu_1", toolMailRead, readMail}, [3]string{"toolu_2", toolMailRead, otherMail}), say("It moves to March."))
	f := withMail(h)
	f.asks = func(call string, answer *gmail.Answer) *gmail.Question {
		if call == "18c2f0" {
			return nil
		}
		return googleAsks(call, answer)
	}
	asking := askedByGoogle(t, context.Background(), h)
	f.asks = googleAsks
	a, err := h.runner.Run(context.Background(), answerGoogle(t, h, asking, map[string]string{"toolu_2": allowOnce}))
	require.NoError(t, err)
	assert.Equal(t, StopAnswered, a.Stop)
	assert.Equal(t, []string{"18c2f0", "18c2f1", "18c2f1 " + allowOnce, "18c2f0"}, f.answers)
	assert.Equal(t, llm.ToolResult{ToolUseID: "toolu_1", Content: mailAskedAgain, IsError: true}, resultsIn(h, 1)["toolu_1"])
	assert.Empty(t, h.db.approvals)
}

// A read whose refusal Google couldn't be told is refused all the same.
func TestARefusalStandsWhateverGoogleSays(t *testing.T) {
	h := newHarness(t, call("toolu_1", toolMailRead, readMail), say("You didn't allow it."))
	f := withMail(h)
	f.asks = googleAsks
	asking := askedByGoogle(t, context.Background(), h)
	h.runner.Mail = deafMail{f}
	_, err := h.runner.Run(context.Background(), answerGoogle(t, h, asking, map[string]string{"toolu_1": gmail.DenyOnce}))
	require.NoError(t, err)
	assert.Equal(t, mailRefusedByPerson, resultsIn(h, 1)["toolu_1"].Content)
}

// deafMail is a Google that is down for every read.
type deafMail struct{ *fakeMail }

func (deafMail) Thread(context.Context, string, string, string, string, *gmail.Answer) (gmail.Thread, *gmail.Question, error) {
	return gmail.Thread{}, nil, MailRefusal{Message: "Try later.", Cause: gmail.Error{Kind: gmail.KindUnavailable}}
}

// One message has the person answer Google three times at most: a fourth
// question is said in words, and shown to no one.
func TestAMessageAsksThreeTimes(t *testing.T) {
	steps := [][]llm.Chunk{}
	for i := range maxMailRounds + 1 {
		steps = append(steps, call(fmt.Sprint("toolu_", i), toolMailRead, readMail))
	}
	h := newHarness(t, append(steps, say("That's all I could read."))...)
	f := withMail(h)
	f.asks = googleAsks
	turn := askedByGoogle(t, context.Background(), h)
	for i := range maxMailRounds {
		turn = answerGoogle(t, h, turn, map[string]string{fmt.Sprint("toolu_", i): allowOnce})
		a, err := h.runner.Run(context.Background(), turn)
		require.NoError(t, err)
		assert.Equal(t, i == maxMailRounds-1, a.Stop == StopAnswered, "round %d: %s", i+2, a.Stop)
	}
	assert.Equal(t, mailAskedEnough, resultsIn(h, len(h.model.requests)-1)[fmt.Sprint("toolu_", maxMailRounds)].Content)
	assert.Empty(t, h.db.approvals)
}

// Answering Google makes no new message: its reads count on.
func TestAnsweringDoesntResetTheReads(t *testing.T) {
	eight := make([][3]string, maxCallsPerReply)
	for i := range eight {
		eight[i] = [3]string{fmt.Sprint("toolu_a", i), toolMailRead, readMail}
	}
	three := [][3]string{{"toolu_b0", toolMailRead, readMail}, {"toolu_b1", toolMailRead, readMail}, {"toolu_b2", toolMailRead, readMail}}
	h := newHarness(t, calls(eight...), calls(three...), say("Done."))
	f := withMail(h)
	f.asks = googleAsks
	asking := askedByGoogle(t, context.Background(), h)
	f.asks = nil
	choices := map[string]string{}
	for _, c := range eight {
		choices[c[0]] = allowOnce
	}
	_, err := h.runner.Run(context.Background(), answerGoogle(t, h, asking, choices))
	require.NoError(t, err)
	results := resultsIn(h, 2)
	assert.False(t, results["toolu_b1"].IsError, "the tenth")
	assert.True(t, results["toolu_b2"].IsError, "the eleventh")
	assert.Contains(t, results["toolu_b2"].Content, "at most 10")
	assert.Len(t, f.read, 8+8+2)
}

// A worker that stops at any point sends no answer twice, and none of a
// refused read without its refusal.
func TestAnInterruptedApproval(t *testing.T) {
	setup := func(t *testing.T) (*harness, *fakeMail) {
		h := newHarness(t, call("toolu_1", toolMailRead, readMail), say("Done."))
		f := withMail(h)
		f.asks = googleAsks
		return h, f
	}
	for _, at := range []crashAt{beforeAsk, afterAsk} {
		t.Run(string(at), func(t *testing.T) {
			h, f := setup(t)
			h.db.crash = at
			turn := message("What did Grace say?")
			h.db.turns = append(h.db.turns, turn)
			_, err := h.runner.Run(context.Background(), turn)
			require.ErrorIs(t, err, errCrashed)
			a, err := h.runner.Run(context.Background(), turn)
			require.NoError(t, err)
			assert.Equal(t, StopAsked, a.Stop)
			assert.Len(t, h.model.requests, 1, "the reply is kept")
			assert.Len(t, asksOf(t, h, turn), 1)
			want := map[crashAt]int{beforeAsk: 2, afterAsk: 1}[at]
			assert.Len(t, f.answers, want)
			assert.Len(t, h.db.messages, 3, "each call and its result, once")
		})
	}
	for _, choice := range []string{allowOnce, gmail.DenyOnce} {
		for _, at := range []crashAt{beforeTake, afterTake} {
			t.Run(string(at)+", "+choice, func(t *testing.T) {
				h, f := setup(t)
				turn := answerGoogle(t, h, askedByGoogle(t, context.Background(), h), map[string]string{"toolu_1": choice})
				h.db.crash = at
				_, err := h.runner.Run(context.Background(), turn)
				require.ErrorIs(t, err, errCrashed)
				a, err := h.runner.Run(context.Background(), turn)
				if at == beforeTake {
					require.NoError(t, err)
					assert.Equal(t, StopAnswered, a.Stop)
					assert.Equal(t, []string{"18c2f0", "18c2f0 " + choice}, f.answers)
					return
				}
				assertInterrupted(t, err)
				assert.Equal(t, []string{"18c2f0"}, f.answers, "nothing is sent")
			})
		}
		t.Run("once the calls were made, "+choice, func(t *testing.T) {
			h, f := setup(t)
			turn := answerGoogle(t, h, askedByGoogle(t, context.Background(), h), map[string]string{"toolu_1": choice})
			h.model.err = &llm.Error{Kind: llm.ErrUnavailable}
			_, err := h.runner.Run(context.Background(), turn)
			// For good at once: a retry would find no answers to go on with.
			assertInterrupted(t, err)
			h.model.err = nil
			_, err = h.runner.Run(context.Background(), turn)
			assertInterrupted(t, err)
			assert.Equal(t, []string{"18c2f0", "18c2f0 " + choice}, f.answers, "once")
		})
	}
	t.Run("once it said its last words", func(t *testing.T) {
		h, f := setup(t)
		turn := answerGoogle(t, h, askedByGoogle(t, context.Background(), h), map[string]string{"toolu_1": allowOnce})
		_, err := h.runner.Run(context.Background(), turn)
		require.NoError(t, err)
		a, err := h.runner.Run(context.Background(), turn)
		require.NoError(t, err)
		assert.Equal(t, StopAnswered, a.Stop)
		assert.Len(t, f.answers, 2)
	})
	t.Run("as it says its last words, which may have landed", func(t *testing.T) {
		h, f := setup(t)
		turn := answerGoogle(t, h, askedByGoogle(t, context.Background(), h), map[string]string{"toolu_1": allowOnce})
		h.db.crash = afterWords
		_, err := h.runner.Run(context.Background(), turn)
		require.ErrorIs(t, err, errCrashed)
		assert.NotErrorAs(t, err, new(*Failure), "a retry finishes it")
		a, err := h.runner.Run(context.Background(), turn)
		require.NoError(t, err)
		assert.Equal(t, StopAnswered, a.Stop)
		assert.Len(t, f.answers, 2)
	})
	t.Run("once Google asked again", func(t *testing.T) {
		h := newHarness(t, call("toolu_1", toolMailRead, readMail), call("toolu_2", toolMailRead, otherMail))
		f := withMail(h)
		f.asks = googleAsks
		turn := answerGoogle(t, h, askedByGoogle(t, context.Background(), h), map[string]string{"toolu_1": allowOnce})
		h.db.crash = afterAsk
		_, err := h.runner.Run(context.Background(), turn)
		require.ErrorIs(t, err, errCrashed)
		assert.NotErrorAs(t, err, new(*Failure), "a retry finishes it")
		a, err := h.runner.Run(context.Background(), turn)
		require.NoError(t, err)
		assert.Equal(t, StopAsked, a.Stop)
		assert.Len(t, f.answers, 3)
	})
	t.Run("a turn whose lease is gone", func(t *testing.T) {
		h, f := setup(t)
		turn := answerGoogle(t, h, askedByGoogle(t, context.Background(), h), map[string]string{"toolu_1": allowOnce})
		f.before = nil
		h.db.lost = true
		_, err := h.runner.Run(context.Background(), turn)
		require.ErrorIs(t, err, ErrLost)
		assert.Len(t, f.answers, 1)
	})
}

func assertInterrupted(t *testing.T, err error) {
	t.Helper()
	var failure *Failure
	require.ErrorAs(t, err, &failure)
	assert.True(t, failure.Permanent)
	assert.Equal(t, mailInterrupted, failure.Message)
}

// What would refuse the reads anyway is found before the answers are taken:
// they wait for a retry where one may help, and the turn ends where none can.
func TestAnswersAreTakenOnlyWhenMailCanBeRead(t *testing.T) {
	for name, c := range map[string]struct {
		mutate    func(*harness, *fakeMail)
		permanent bool
		says      string
	}{
		"Gmail turned off":  {func(h *harness, _ *fakeMail) { h.runner.Mail = nil }, true, "can't read your Gmail now"},
		"signed out":        {func(_ *harness, f *fakeMail) { f.accounts = nil }, true, "can't read your Gmail now"},
		"no longer theirs":  {func(_ *harness, f *fakeMail) { f.readyErr = MailRefusal{Message: "Reconnect Gmail."} }, true, "Reconnect Gmail."},
		"Google's down":     {func(_ *harness, f *fakeMail) { f.readyErr = down(gmail.KindUnavailable) }, false, "Try later."},
		"Google's limit":    {func(_ *harness, f *fakeMail) { f.readyErr = down(gmail.KindRateLimited) }, false, "Try later."},
		"the grant's ended": {func(_ *harness, f *fakeMail) { f.readyErr = down(gmail.KindGrantEnded) }, true, "Try later."},
		"the store's down":  {func(_ *harness, f *fakeMail) { f.readyErr = errors.New("dial tcp") }, false, "Helix will retry"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, call("toolu_1", toolMailRead, readMail))
			f := withMail(h)
			f.asks = googleAsks
			turn := answerGoogle(t, h, askedByGoogle(t, context.Background(), h), map[string]string{"toolu_1": allowOnce})
			c.mutate(h, f)
			_, err := h.runner.Run(context.Background(), turn)
			var failure *Failure
			require.ErrorAs(t, err, &failure)
			assert.Equal(t, c.permanent, failure.Permanent)
			assert.Contains(t, failure.Message, c.says)
			assert.Len(t, h.db.approvals, 1, "nothing is taken")
			assert.Len(t, f.answers, 1, "nor sent")
		})
	}
}

func down(kind gmail.Kind) error {
	return MailRefusal{Message: "Try later.", Cause: gmail.Error{Kind: kind}}
}

// A transcript trimmed to its newest messages never sends a result whose call
// went, nor a call without a result.
func TestATrimmedApprovalStaysWhole(t *testing.T) {
	h := newHarness(t, call("toolu_1", toolMailRead, readMail), say("Done."))
	f := withMail(h)
	f.asks = googleAsks
	turn := answerGoogle(t, h, askedByGoogle(t, context.Background(), h), map[string]string{"toolu_1": allowOnce})
	h.db.messages = h.db.messages[1:]
	_, err := h.runner.Run(context.Background(), turn)
	require.NoError(t, err)
	called := map[string]bool{}
	for _, m := range h.model.requests[1].Messages {
		for _, b := range m.Content {
			switch b := b.(type) {
			case llm.ToolUse:
				called[b.ID] = true
			case llm.ToolResult:
				assert.True(t, called[b.ToolUseID], "a result with no call")
			}
		}
	}

	h = newHarness(t, call("toolu_1", toolMailRead, readMail), say("Done."))
	f = withMail(h)
	f.asks = googleAsks
	turn = answerGoogle(t, h, askedByGoogle(t, context.Background(), h), map[string]string{"toolu_1": allowOnce})
	h.db.messages = nil
	_, err = h.runner.Run(context.Background(), turn)
	assertInterrupted(t, err)
	assert.Len(t, f.answers, 1, "a call that can't be read isn't guessed")
}

// Only a choice each question offers, one for each, is taken.
func TestCheckMailChoices(t *testing.T) {
	asks := []MailAsk{{ID: "a", Question: *googleAsks("a", nil)}, {ID: "b", Question: *googleAsks("b", nil)}}
	one := func(id string, values ...string) agentquestion.Answer {
		return agentquestion.Answer{QuestionID: id, Options: values}
	}
	got, err := CheckMailChoices(asks, []agentquestion.Answer{one("b", gmail.DenyOnce), one("a", allowOnce)})
	require.NoError(t, err)
	assert.Equal(t, []model.GmailChoice{{CallID: "a", Value: allowOnce}, {CallID: "b", Value: gmail.DenyOnce}}, got)
	for name, answers := range map[string][]agentquestion.Answer{
		"none":                  {},
		"one left out":          {one("a", allowOnce)},
		"one answered twice":    {one("a", allowOnce), one("a", gmail.DenyOnce)},
		"another question's":    {one("a", allowOnce), one("c", allowOnce)},
		"one too many":          {one("a", allowOnce), one("b", allowOnce), one("c", allowOnce)},
		"a value not offered":   {one("a", allowOnce), one("b", "ALLOW_OWNER_ALWAYS")},
		"a label":               {one("a", allowOnce), one("b", "canary-label")},
		"two values":            {one("a", allowOnce), one("b", allowOnce, gmail.DenyOnce)},
		"no value":              {one("a", allowOnce), one("b")},
		"left to the agent":     {one("a", allowOnce), {QuestionID: "b", Left: true}},
		"words of the person's": {one("a", allowOnce), {QuestionID: "b", Options: []string{allowOnce}, Text: "yes"}},
	} {
		_, err := CheckMailChoices(asks, answers)
		require.Error(t, err, name)
		assert.NotContains(t, err.Error(), "canary", name)
	}
}

// What Google asked opens only as its own turn's, and says nothing of itself
// when it can't, or when it's printed.
func TestSealedMailAsks(t *testing.T) {
	h := newHarness(t)
	asks := []MailAsk{{ID: "toolu_1", Tool: mailGoogleSearch, Question: *googleAsks("search", nil)}}
	sealed, err := sealMailAsks(h.keys, "turn1", asks)
	require.NoError(t, err)
	got, err := OpenMailAsks(h.keys, &sealed)
	require.NoError(t, err)
	assert.Equal(t, asks, got)
	assert.NotContains(t, fmt.Sprintf("%v %+v %#v", got, got[0], got[0].Question), "canary")

	other := sealed
	other.TurnID = "turn2"
	_, err = OpenMailAsks(h.keys, &other)
	require.Error(t, err)
	for _, raw := range []string{`{"asks":[]}`, `"canary"`} {
		bad, keyID, err := h.keys.Seal([]byte(raw), model.GmailApprovalContext("turn1"))
		require.NoError(t, err)
		_, err = OpenMailAsks(h.keys, &model.GmailApproval{TurnID: "turn1", Sealed: bad, KeyID: keyID})
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "canary")
	}
}
