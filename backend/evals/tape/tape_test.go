package tape_test

import (
	"context"
	"encoding/json"
	"errors"
	"iter"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/evals/tape"
)

// every is one of each chunk llm streams, with the values that test the
// codec: empty and unicode text, a tool input with spaces kept, an empty
// input, no input, both reasoning forms, all four usage counts.
var every = []llm.Chunk{
	llm.TextDelta{Text: "Hel"},
	llm.TextDelta{Text: ""},
	llm.Text{Text: "Hello, wörld ✓ <b>&</b>"},
	llm.Text{Text: ""},
	llm.ToolUse{ID: "toolu_1", Name: "set_title", Input: json.RawMessage(`{ "title" : "A  b",  "n": 1.50 }`)},
	llm.ToolUse{ID: "toolu_2", Name: "empty", Input: json.RawMessage(``)},
	llm.ToolUse{ID: "toolu_3", Name: "none"},
	llm.Reasoning{Writer: "anthropic:ab12", Signature: "sig", Text: "thinking"},
	llm.Reasoning{Writer: "openai:cd34", Signature: "rs_1", Redacted: "opaque=="},
	llm.Usage{In: 1200, Out: 34, CacheRead: 5, CacheWrite: 7},
	llm.Stop{Reason: llm.StopToolUse},
	llm.Stop{Reason: llm.StopMaxTokens},
	llm.Stop{Reason: llm.StopReason("a_reason_from_later")},
}

func TestChunkRoundTrip(t *testing.T) {
	for _, c := range every {
		enc, err := tape.Encode(c)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(enc)
		if err != nil {
			t.Fatal(err)
		}
		var back tape.Chunk
		if err := json.Unmarshal(raw, &back); err != nil {
			t.Fatal(err)
		}
		got, err := back.Decode()
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, c) {
			t.Errorf("%T: %#v came back %#v (via %s)", c, c, got, raw)
		}
	}
}

func TestUnknownChunks(t *testing.T) {
	if _, err := tape.Encode(nil); err == nil {
		t.Error("nil chunk encoded")
	}
	if _, err := (tape.Chunk{Type: "video"}).Decode(); err == nil {
		t.Error("unknown type decoded")
	}
}

func TestCanonical(t *testing.T) {
	a := llm.Request{
		System: "s",
		Messages: []llm.Message{
			{Role: llm.User, Content: []llm.Block{llm.Text{Text: "hi"}}},
			{Role: llm.Assistant, Content: []llm.Block{llm.Reasoning{Writer: "w", Text: "t"}, llm.ToolUse{ID: "1", Name: "x", Input: json.RawMessage(`{"b":1,"a":[1, 2]}`)}}},
			{Role: llm.User, Content: []llm.Block{llm.ToolResult{ToolUseID: "1", Content: "ok", IsError: true}}},
		},
		Tools:     []llm.Tool{{Name: "x", Description: "d", InputSchema: json.RawMessage(`{"type": "object", "properties": {}}`)}},
		MaxOutput: 8192,
	}
	b := a
	b.Messages = append([]llm.Message(nil), a.Messages...)
	b.Messages[1] = llm.Message{Role: llm.Assistant, Content: []llm.Block{llm.Reasoning{Writer: "w", Text: "t"}, llm.ToolUse{ID: "1", Name: "x", Input: json.RawMessage(`{ "a": [1,2], "b": 1 }`)}}}
	b.Tools = []llm.Tool{{Name: "x", Description: "d", InputSchema: json.RawMessage(`{"properties":{},"type":"object"}`)}}
	ca, err := tape.Canonical(a)
	if err != nil {
		t.Fatal(err)
	}
	cb, err := tape.Canonical(b)
	if err != nil {
		t.Fatal(err)
	}
	if string(ca) != string(cb) {
		t.Errorf("same request, two encodings:\n%s\n%s", ca, cb)
	}
	ka, _ := tape.Key("m", 0, 0, a)
	kb, _ := tape.Key("m", 0, 0, b)
	if ka != kb {
		t.Error("same request, two keys")
	}
	for name, k := range map[string]func() (string, error){
		"model":  func() (string, error) { return tape.Key("other", 0, 0, a) },
		"rep":    func() (string, error) { return tape.Key("m", 1, 0, a) },
		"n":      func() (string, error) { return tape.Key("m", 0, 1, a) },
		"output": func() (string, error) { c := a; c.MaxOutput = 1; return tape.Key("m", 0, 0, c) },
	} {
		if got, _ := k(); got == ka {
			t.Errorf("another %s, the same key", name)
		}
	}
	bad := a
	bad.Tools = []llm.Tool{{Name: "x", InputSchema: json.RawMessage(`{`)}}
	if _, err := tape.Canonical(bad); err == nil {
		t.Error("a schema that isn't JSON canonicalized")
	}
	bad = a
	bad.Messages = []llm.Message{{Role: llm.Assistant, Content: []llm.Block{llm.ToolUse{ID: "1", Input: json.RawMessage(`{} {}`)}}}}
	if _, err := tape.Canonical(bad); err == nil {
		t.Error("an input of two values canonicalized")
	}
	if _, err := tape.Key("m", 0, 0, bad); err == nil {
		t.Error("a key of a request that doesn't canonicalize")
	}
}

// live is a model that streams its chunks, then its error, counting calls.
type live struct {
	mu     sync.Mutex
	calls  int
	chunks []llm.Chunk
	err    error
}

func (l *live) Stream(_ context.Context, r llm.Request) iter.Seq2[llm.Chunk, error] {
	l.mu.Lock()
	l.calls++
	n := l.calls
	l.mu.Unlock()
	return func(yield func(llm.Chunk, error) bool) {
		for _, c := range l.chunks {
			if t, ok := c.(llm.Text); ok {
				c = llm.Text{Text: t.Text + strings.Repeat("!", n)}
			}
			if !yield(c, nil) {
				return
			}
		}
		if l.err != nil {
			yield(nil, l.err)
		}
	}
}

func (l *live) n() int { l.mu.Lock(); defer l.mu.Unlock(); return l.calls }

func collect(m llm.Model, r llm.Request) ([]llm.Chunk, error) {
	var out []llm.Chunk
	for c, err := range m.Stream(context.Background(), r) {
		if err != nil {
			return out, err
		}
		out = append(out, c)
	}
	return out, nil
}

var req = llm.Request{System: "s", Messages: []llm.Message{{Role: llm.User, Content: []llm.Block{llm.Text{Text: "hi"}}}}, MaxOutput: 100}

func TestRecordThenReplay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "tape.jsonl")
	inner := &live{chunks: append([]llm.Chunk{llm.Text{Text: "a"}}, every...)}
	rec, err := tape.Open(path, tape.Record)
	if err != nil {
		t.Fatal(err)
	}
	s := rec.Session(inner, "m", 0)
	first, err := collect(s, req)
	if err != nil {
		t.Fatal(err)
	}
	// The same request again in the session is its next sample, live.
	second, err := collect(s, req)
	if err != nil {
		t.Fatal(err)
	}
	if reflect.DeepEqual(first, second) || inner.n() != 2 {
		t.Fatalf("the second identical call wasn't a new sample: %d calls", inner.n())
	}
	// Another session of the same rep answers from the tape.
	again, err := collect(rec.Session(inner, "m", 0), req)
	if err != nil || !reflect.DeepEqual(again, first) || inner.n() != 2 {
		t.Fatalf("record mode called live for a recorded call (%d calls, %v)", inner.n(), err)
	}
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}

	rp, err := tape.Open(path, tape.Replay)
	if err != nil {
		t.Fatal(err)
	}
	if rp.Len() != 2 || rp.Mode() != tape.Replay {
		t.Fatalf("replay holds %d", rp.Len())
	}
	s = rp.Session(nil, "m", 0)
	if got, err := collect(s, req); err != nil || !reflect.DeepEqual(got, first) {
		t.Fatalf("replay: %v, %v", got, err)
	}
	if got, err := collect(s, req); err != nil || !reflect.DeepEqual(got, second) {
		t.Fatalf("replay of the second: %v, %v", got, err)
	}
	_, err = collect(s, req)
	var nr *tape.NotRecorded
	if !errors.As(err, &nr) || nr.N != 2 || nr.Rep != 0 || nr.Model != "m" || len(nr.Key) != 64 || !strings.Contains(err.Error(), nr.Key) {
		t.Fatalf("a third call: %v", err)
	}
	_, err = collect(rp.Session(nil, "m", 1), req)
	if !errors.As(err, &nr) || nr.Rep != 1 {
		t.Fatalf("another rep: %v", err)
	}
	if err := rp.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestRecordErrorRecordsNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tape.jsonl")
	boom := &llm.Error{Kind: llm.ErrUnavailable, Err: errors.New("overloaded")}
	inner := &live{chunks: []llm.Chunk{llm.Text{Text: "half"}}, err: boom}
	rec, err := tape.Open(path, tape.Record)
	if err != nil {
		t.Fatal(err)
	}
	got, err := collect(rec.Session(inner, "m", 0), req)
	if !errors.Is(err, boom) || len(got) != 1 {
		t.Fatalf("the error didn't surface: %v %v", got, err)
	}
	if rec.Len() != 0 {
		t.Fatal("a failed call was recorded")
	}
	// A consumer that stops early records nothing either.
	inner.err = nil
	for range rec.Session(inner, "m", 0).Stream(context.Background(), req) {
		break
	}
	if rec.Len() != 0 {
		t.Fatal("a call read in part was recorded")
	}
	// A chunk the codec can't encode surfaces and records nothing.
	inner.chunks = []llm.Chunk{nil}
	if _, err := collect(rec.Session(inner, "m", 0), req); err == nil || rec.Len() != 0 {
		t.Fatalf("an unencodable chunk: %v, %d recorded", err, rec.Len())
	}
	_ = rec.Close()
	raw, _ := os.ReadFile(path)
	if len(raw) != 0 {
		t.Fatalf("the tape holds %q", raw)
	}
}

func TestTornAndCorruptTapes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tape.jsonl")
	rec, _ := tape.Open(path, tape.Record)
	if _, err := collect(rec.Session(&live{chunks: []llm.Chunk{llm.Text{Text: "x"}}}, "m", 0), req); err != nil {
		t.Fatal(err)
	}
	_ = rec.Close()
	// A crash mid-append leaves a torn last line.
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.WriteString(`{"v":1,"key":"abc","chunks":[{"ty`)
	_ = f.Close()
	rec, err := tape.Open(path, tape.Record)
	if err != nil || rec.Len() != 1 || rec.Skipped() != 1 {
		t.Fatalf("a torn tape: %v", err)
	}
	if _, err := collect(rec.Session(&live{chunks: []llm.Chunk{llm.Text{Text: "y"}}}, "m", 1), req); err != nil {
		t.Fatal(err)
	}
	_ = rec.Close()
	rp, err := tape.Open(path, tape.Replay)
	if err != nil || rp.Len() != 2 || rp.Skipped() != 1 {
		t.Fatalf("after the torn line, the next entry didn't land whole: %v", err)
	}

	bad := filepath.Join(dir, "bad.jsonl")
	_ = os.WriteFile(bad, []byte("not json\n{}\n"), 0o644)
	if rp, err := tape.Open(bad, tape.Replay); err != nil || rp.Len() != 0 || rp.Skipped() != 2 {
		t.Errorf("corrupt lines: %v", err)
	}
	if _, err := tape.Open(filepath.Join(dir, "missing.jsonl"), tape.Replay); err == nil {
		t.Error("replay of no tape opened")
	}
	if _, err := tape.Open(path, tape.Mode(0)); err == nil {
		t.Error("the zero mode opened")
	}
	if _, err := tape.Open(dir, tape.Record); err == nil {
		t.Error("a directory opened as a tape")
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("a Record session without a live model")
			}
		}()
		rec, _ := tape.Open(filepath.Join(dir, "r.jsonl"), tape.Record)
		rec.Session(nil, "m", 0)
	}()
	bad = filepath.Join(dir, "badreq.jsonl")
	rec, _ = tape.Open(bad, tape.Record)
	badReq := llm.Request{Tools: []llm.Tool{{Name: "x", InputSchema: json.RawMessage(`{`)}}}
	if _, err := collect(rec.Session(&live{}, "m", 0), badReq); err == nil {
		t.Error("a request that doesn't canonicalize was called")
	}
}

func TestConcurrentSessions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tape.jsonl")
	rec, _ := tape.Open(path, tape.Record)
	inner := &live{chunks: []llm.Chunk{llm.Text{Text: "x"}, llm.Usage{In: 1}}}
	var wg sync.WaitGroup
	for rep := range 32 {
		wg.Go(func() {
			if _, err := collect(rec.Session(inner, "m", rep), req); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	_ = rec.Close()
	rp, err := tape.Open(path, tape.Replay)
	if err != nil || rp.Len() != 32 {
		t.Fatalf("%v, %d recorded", err, rp.Len())
	}
}
