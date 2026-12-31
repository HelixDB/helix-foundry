package gmail_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/gmail"
	"github.com/helixdb/helix-foundry/backend/gmail/gmailtest"
)

// asksFirst is a Google that asks its person before it answers with then.
func asksFirst(t *testing.T, then any) *gmailtest.Google {
	g := gmailtest.New(t)
	g.Tool = func(string, map[string]any) any {
		return gmailtest.Asks{Message: "Read **Renewal**, from grace@example.com", Title: "Allow Helix Foundry to use search_threads?", Then: then}
	}
	return g
}

var renewal = gmail.Query{Query: "from:grace", Limit: 5}

func TestAskedThenAllowed(t *testing.T) {
	ctx := context.Background()
	t.Run("a search", func(t *testing.T) {
		g := asksFirst(t, gmailtest.Structured(page("", "18a")))
		c := g.Client(site)
		found, asked, err := c.Search(ctx, "access-1", renewal, nil)
		require.NoError(t, err)
		assert.Zero(t, found)
		require.NotNil(t, asked)
		assert.Equal(t, "approval_choice", asked.Request)
		assert.Equal(t, "approval_choice", asked.Field)
		assert.NotEmpty(t, asked.State)
		assert.Equal(t, "Read **Renewal**, from grace@example.com", asked.Message)
		assert.Equal(t, "Allow Helix Foundry to use search_threads?", asked.Title)
		assert.Equal(t, []gmail.Choice{{Value: "ALLOW_ONCE", Label: "Allow once"}, {Value: "ALLOW_TOOL_ALWAYS", Label: "Always allow this tool"},
			{Value: "DENY_ONCE", Label: "Don't allow"}}, asked.Choices)

		// Made again with a newer token, as it is after the person answers.
		answer := asked.Answer("ALLOW_ONCE")
		found, asked, err = c.Search(ctx, "access-2", renewal, &answer)
		require.NoError(t, err)
		assert.Nil(t, asked)
		assert.Equal(t, []string{"18a"}, ids(found))
		require.Len(t, g.Calls, 2)
		assert.Equal(t, g.Calls[0].Name, g.Calls[1].Name)
		assert.Equal(t, g.Calls[0].Args, g.Calls[1].Args)
		assert.Empty(t, g.Calls[0].State)
		assert.Equal(t, answer.State, g.Calls[1].State)
		assert.Equal(t, map[string]gmailtest.Response{"approval_choice": {Action: "accept", Content: map[string]any{"approval_choice": "ALLOW_ONCE"}}}, g.Calls[1].Responses)
	})
	t.Run("a thread", func(t *testing.T) {
		g := gmailtest.New(t)
		g.Tool = func(string, map[string]any) any {
			return gmailtest.Asks{Choices: gmailtest.ThreadChoices, Then: gmailtest.Structured(map[string]any{"id": "18a", "messages": []any{map[string]any{"subject": "Renewal"}}})}
		}
		c := g.Client(site)
		thread, asked, err := c.Read(ctx, "a", "18a", nil)
		require.NoError(t, err)
		assert.Zero(t, thread)
		require.NotNil(t, asked)
		assert.Len(t, asked.Choices, 4)
		answer := asked.Answer("ALLOW_RESOURCE_ALWAYS")
		thread, asked, err = c.Read(ctx, "a", "18a", &answer)
		require.NoError(t, err)
		assert.Nil(t, asked)
		assert.Equal(t, "Renewal", thread.Messages[0].Subject)
	})
	t.Run("another call's state is asked again", func(t *testing.T) {
		g := asksFirst(t, gmailtest.Structured(page("", "18a")))
		c := g.Client(site)
		_, asked, err := c.Search(ctx, "a", renewal, nil)
		require.NoError(t, err)
		answer := asked.Answer("ALLOW_ONCE")
		found, again, err := c.Search(ctx, "a", gmail.Query{Query: "from:eve", Limit: 5}, &answer)
		require.NoError(t, err)
		assert.Zero(t, found)
		require.NotNil(t, again)
		assert.NotEqual(t, asked.State, again.State)
	})
}

// A later page never asks, and never sends the answer again: what the first
// found stands.
func TestLaterPages(t *testing.T) {
	ctx := context.Background()
	for name, later := range map[string]any{
		"asks too": gmailtest.Asks{Then: gmailtest.Structured(page("", "18b"))},
		"is lost":  gmailtest.Answer{Status: 503},
	} {
		t.Run(name, func(t *testing.T) {
			g := gmailtest.New(t)
			g.Tool = func(_ string, args map[string]any) any {
				if args["pageToken"] != nil {
					return later
				}
				return gmailtest.Asks{Then: gmailtest.Structured(page("p2", "18a"))}
			}
			c := g.Client(site)
			_, asked, err := c.Search(ctx, "a", renewal, nil)
			require.NoError(t, err)
			answer := asked.Answer("ALLOW_ONCE")
			found, asked, err := c.Search(ctx, "a", renewal, &answer)
			require.NoError(t, err)
			assert.Nil(t, asked)
			assert.Equal(t, []string{"18a"}, ids(found))
			assert.True(t, found.More)
			require.Len(t, g.Calls, 3)
			assert.NotEmpty(t, g.Calls[1].State)
			assert.Empty(t, g.Calls[2].State)
			assert.Empty(t, g.Calls[2].Responses)
		})
	}
	t.Run("one lost before any answer fails the search", func(t *testing.T) {
		g := gmailtest.New(t)
		g.Tool = func(_ string, args map[string]any) any {
			if args["pageToken"] != nil {
				return gmailtest.Answer{Status: 429}
			}
			return gmailtest.Structured(page("p2", "18a"))
		}
		_, _, err := g.Client(site).Search(ctx, "a", renewal, nil)
		assert.True(t, gmail.IsKind(err, gmail.KindRateLimited), "%v", err)
	})
}

// A question Foundry can't show whole and explain is refused, never shown.
func TestQuestionsNotShown(t *testing.T) {
	good := func() map[string]any {
		return gmailtest.Question(secretText, "Allow?", "state", gmailtest.SearchChoices...)
	}
	request := func(q map[string]any) map[string]any {
		return q["inputRequests"].(map[string]any)["approval_choice"].(map[string]any)["params"].(map[string]any)
	}
	field := func(q map[string]any) map[string]any {
		return request(q)["requestedSchema"].(map[string]any)["properties"].(map[string]any)["approval_choice"].(map[string]any)
	}
	for name, change := range map[string]func(q map[string]any) map[string]any{
		"two requests": func(q map[string]any) map[string]any {
			all := q["inputRequests"].(map[string]any)
			all["another"] = all["approval_choice"]
			return q
		},
		"no request": func(q map[string]any) map[string]any { delete(q, "inputRequests"); return q },
		"another kind of request": func(q map[string]any) map[string]any {
			q["inputRequests"].(map[string]any)["approval_choice"] = map[string]any{"method": "roots/list", "params": map[string]any{}}
			return q
		},
		"a page to open":   func(q map[string]any) map[string]any { request(q)["mode"] = "url"; return q },
		"no mode":          func(q map[string]any) map[string]any { delete(request(q), "mode"); return q },
		"no schema":        func(q map[string]any) map[string]any { delete(request(q), "requestedSchema"); return q },
		"a schema of text": func(q map[string]any) map[string]any { request(q)["requestedSchema"] = secretText; return q },
		"two fields": func(q map[string]any) map[string]any {
			request(q)["requestedSchema"].(map[string]any)["properties"].(map[string]any)["why"] = map[string]any{"type": "string"}
			return q
		},
		"not a string": func(q map[string]any) map[string]any { field(q)["type"] = "number"; return q },
		"fewer labels": func(q map[string]any) map[string]any { field(q)["enumNames"] = []string{"Allow once"}; return q },
		"no refusal": func(map[string]any) map[string]any {
			return gmailtest.Question("m", "t", "s", "ALLOW_ONCE", "Allow", "ALLOW_TOOL_ALWAYS", "Always")
		},
		"only a refusal": func(map[string]any) map[string]any {
			return gmailtest.Question("m", "t", "s", "DENY_ONCE", "Don't allow")
		},
		"an unknown value": func(map[string]any) map[string]any {
			return gmailtest.Question("m", "t", "s", "ALLOW_ONCE", "Allow", "ALLOW_EVERYTHING", "Always", "DENY_ONCE", "Don't allow")
		},
		"a value twice": func(map[string]any) map[string]any {
			return gmailtest.Question("m", "t", "s", "ALLOW_ONCE", "Allow", "ALLOW_ONCE", "Always", "DENY_ONCE", "Don't allow")
		},
		"17 KiB": func(map[string]any) map[string]any {
			return gmailtest.Question(strings.Repeat("a", 17<<10), "t", "s", gmailtest.SearchChoices...)
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := gmailtest.New(t)
			g.Tool = func(string, map[string]any) any { return change(good()) }
			found, asked, err := g.Client(site).Search(context.Background(), "a", renewal, nil)
			assert.Zero(t, found)
			assert.Nil(t, asked)
			assert.True(t, gmail.IsKind(err, gmail.KindNeedsApproval), "%v", err)
			assert.NotContains(t, err.Error(), secretText)
			assert.Len(t, g.Calls, 1)
		})
	}
	t.Run("as Google sends it", func(t *testing.T) {
		g := gmailtest.New(t)
		g.Tool = func(string, map[string]any) any { return good() }
		_, asked, err := g.Client(site).Search(context.Background(), "a", renewal, nil)
		require.NoError(t, err)
		assert.NotNil(t, asked)
	})
}

// A version of MCP in which Google can't ask is an outage, never a read.
func TestOlderProtocol(t *testing.T) {
	g := gmailtest.New(t)
	g.Protocol = "2025-11-25"
	g.Tool = func(string, map[string]any) any { return gmailtest.Structured(page("", "18a")) }
	_, _, err := g.Client(site).Search(context.Background(), "a", renewal, nil)
	assert.Equal(t, gmail.Error{Kind: gmail.KindUnavailable, Status: 503}, err)
	assert.Empty(t, g.Calls)
}

// A refused call is refused whatever Google answers, and never read.
func TestDenied(t *testing.T) {
	for name, comes := range map[string]any{
		"as Google says it": gmailtest.UserDenied(),
		"no reason":         map[string]any{"isError": true, "content": []any{}},
		"the mail":          gmailtest.Structured(page("", "18a")),
		"nothing":           gmailtest.Answer{Status: 200},
		"a 503":             gmailtest.Answer{Status: 503, Body: secretText},
		"a dropped line":    gmailtest.Answer{Drop: true},
		"another question":  gmailtest.Question(secretText, "Allow?", "state", gmailtest.SearchChoices...),
	} {
		t.Run(name, func(t *testing.T) {
			g := gmailtest.New(t)
			g.Tool = func(string, map[string]any) any {
				return gmailtest.Asks{Denied: comes, Then: gmailtest.Structured(page("", "18a"))}
			}
			c := g.Client(site, gmail.WithTimeout(5*time.Second))
			_, asked, err := c.Search(context.Background(), "a", renewal, nil)
			require.NoError(t, err)
			answer := asked.Answer(gmail.DenyOnce)
			assert.True(t, answer.Denies())
			found, asked, err := c.Search(context.Background(), "a", renewal, &answer)
			assert.Equal(t, gmail.ErrDenied, err)
			assert.Zero(t, found)
			assert.Nil(t, asked)
			require.Len(t, g.Calls, 2)
			assert.Equal(t, gmailtest.Response{Action: "accept", Content: map[string]any{"approval_choice": "DENY_ONCE"}}, g.Calls[1].Responses["approval_choice"])
		})
	}
}

// An answer is sent once: Google may have taken it.
func TestAnswersAreSentOnce(t *testing.T) {
	g := asksFirst(t, gmailtest.Answer{Status: 503})
	c := g.Client(site)
	_, asked, err := c.Search(context.Background(), "a", renewal, nil)
	require.NoError(t, err)
	answer := asked.Answer("ALLOW_ONCE")
	_, _, err = c.Search(context.Background(), "a", renewal, &answer)
	assert.True(t, gmail.IsKind(err, gmail.KindUnavailable), "%v", err)
	assert.Len(t, g.Calls, 2)
}

// Neither a question nor an answer prints what it says, however it is
// printed or logged.
func TestQuestionsPrintNothing(t *testing.T) {
	q := gmail.Question{Request: "request-x", Field: "field-x", State: "state-x", Message: "message-x", Title: "title-x", Choices: []gmail.Choice{{Value: "value-x", Label: "label-x"}}}
	a := q.Answer("value-x")
	var logged bytes.Buffer
	for _, logger := range []*slog.Logger{slog.New(slog.NewTextHandler(&logged, nil)), slog.New(slog.NewJSONHandler(&logged, nil))} {
		logger.Info("asked", "question", q, "pointer", &q, "answer", a, "answered", &a)
	}
	printed := logged.String()
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
		printed += fmt.Sprintf(verb, q) + fmt.Sprintf(verb, &q) + fmt.Sprintf(verb, a) + fmt.Sprintf(verb, &a) + fmt.Sprintf(verb, []gmail.Question{q})
	}
	assert.NotContains(t, printed, "-x")
	assert.Contains(t, printed, "gmail question")
	// Its JSON, which is only ever sealed, is all of it.
	raw, err := json.Marshal(q)
	require.NoError(t, err)
	var back gmail.Question
	require.NoError(t, json.Unmarshal(raw, &back))
	assert.True(t, assert.ObjectsAreEqual(q, back))
}
