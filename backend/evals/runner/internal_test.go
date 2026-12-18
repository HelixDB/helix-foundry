package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/evals"
	"github.com/helixdb/helix-foundry/backend/evals/tape"
)

func TestBackoffDelay(t *testing.T) {
	b := Backoff{Base: time.Second, Max: 10 * time.Second, Tries: 5, Jitter: func() float64 { return 0 }}
	for n, want := range []time.Duration{500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second, 5 * time.Second, 5 * time.Second} {
		if got := b.delay(n); got != want {
			t.Errorf("delay(%d) = %s, want %s", n, got, want)
		}
	}
	b.Jitter = func() float64 { return 0.999 }
	if got := b.delay(0); got < 1490*time.Millisecond || got >= 1500*time.Millisecond {
		t.Errorf("the most jitter: %s", got)
	}
	if got := b.delay(100); got > 15*time.Second {
		t.Errorf("a shift past 63 bits: %s", got)
	}
	b.Jitter = nil
	for range 100 {
		if d := b.delay(0); d < 500*time.Millisecond || d >= 1500*time.Millisecond {
			t.Fatalf("default jitter out of [0.5, 1.5): %s", d)
		}
	}
}

func TestClassify(t *testing.T) {
	for want, err := range map[FailureClass]error{
		FailNotRecorded: fmt.Errorf("wrapped: %w", &tape.NotRecorded{Key: "k"}),
		FailModel:       &llm.Error{Kind: llm.ErrAuth, Err: errors.New("401")},
		FailGrade:       &evals.GradeError{Reason: "x"},
		FailTimeout:     context.DeadlineExceeded,
		FailRun:         errors.New("other"),
	} {
		if got := classify(err); got != want {
			t.Errorf("%v: %s, want %s", err, got, want)
		}
	}
}

func use(id, name, input string) llm.ToolUse {
	return llm.ToolUse{ID: id, Name: name, Input: json.RawMessage(input)}
}

func TestTrace(t *testing.T) {
	user := func(b ...llm.Block) llm.Message { return llm.Message{Role: llm.User, Content: b} }
	first := llm.Request{System: "s", Messages: []llm.Message{user(llm.Text{Text: "q"})}}
	answer := []llm.Block{llm.Reasoning{Text: "think"}, use("1", "look", `{"a":1}`)}
	second := llm.Request{System: "s", Messages: append(append([]llm.Message(nil), first.Messages...),
		llm.Message{Role: llm.Assistant, Content: answer}, user(llm.ToolResult{ToolUseID: "1", Content: "found"}))}
	// A third call with another system prompt starts afresh; a fourth with
	// messages that don't go on from it too; a fifth failed.
	third := llm.Request{System: "other", Messages: []llm.Message{user(llm.Text{Text: "q2"})}}
	fourth := llm.Request{System: "other", Messages: []llm.Message{user(llm.Text{Text: "different"})}}
	calls := []Call{
		{request: first, blocks: answer},
		{request: second, blocks: []llm.Block{llm.Reasoning{Redacted: "x"}, llm.Text{Text: "done"}}},
		{request: third, blocks: []llm.Block{use("2", "bad", `not json`)}},
		{request: fourth, blocks: []llm.Block{llm.Reasoning{Text: "only thinking"}}},
		{request: llm.Request{System: "other", Messages: fourth.Messages}, Error: "model call auth: 401"},
	}
	turns := traceOf(calls, json.RawMessage(`{"x":1}`), "run_error: boom")
	var got []string
	for _, tr := range turns {
		got = append(got, fmt.Sprintf("%s|%s|%s|%s|%v", tr.Role, tr.Name, tr.Content, tr.Thinking, tr.Call != nil))
	}
	want := []string{
		"system|call 1|s||true",
		"user||q||false",
		"tool_call|look|{\n  \"a\": 1\n}|think|false",
		"tool_result|look|found||true",
		"assistant||done|[redacted reasoning]|false",
		"system|call 3|other||true",
		"user||q2||false",
		"tool_call|bad|not json||false",
		"system|call 4|other||true",
		"user||different||false",
		"assistant|||only thinking|false",
		"system|call 5|other||true",
		"user||different||false",
		"system|call_error|model call auth: 401||false",
		"system|eval_output|{\n  \"x\": 1\n}||false",
		"system|harness_error|run_error: boom||false",
	}
	if len(got) != len(want) {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("turn %d: %q, want %q", i, got[i], want[i])
		}
	}
	// A call with nothing to show still carries its call.
	if turns := traceOf([]Call{{request: first, blocks: answer}, {request: llm.Request{System: "s", Messages: append(second.Messages[:2:2], llm.Message{Role: llm.Assistant, Content: answer})}}}, nil, ""); turns[len(turns)-1].Call == nil {
		t.Errorf("an empty call: %+v", turns)
	}
	if prefix([]llm.Message{{Role: llm.User}}, []llm.Message{{Role: llm.Assistant}}) {
		t.Error("another role is a prefix")
	}
	if prefix([]llm.Message{{Role: llm.User, Content: []llm.Block{nil}}}, []llm.Message{{Role: llm.User, Content: []llm.Block{nil}}}) {
		t.Error("blocks that don't marshal are a prefix")
	}
}
