package swarm

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

const (
	testLoad    = "load1"
	testVersion = "v1"
)

var (
	today    = findings.MustDay("2026-10-27")
	newState = findings.LoadState{LoadID: testLoad, Rev: 7}
	stamp    = findings.Stamp{LoadID: testLoad, VersionID: testVersion, State: newState, AskedOn: today}
	// pricer is Sonnet-class: $3 in, $15 out per MTok.
	pricer = llm.Pricer{Input: 3000, Output: 15000, CacheRead: 300, CacheWrite: 3750}
)

func query(result string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"kind":"query","query_echo":{},"result":%s,"stats":{"matched":1,"patterns":1,"terminal":"store"}}`, result))
}

func countAnswer(n int) json.RawMessage { return query(fmt.Sprintf(`{"kind":"count","count":%d}`, n)) }

// countRead is a count of invoices with a status.
func countRead(status string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"query":{"start":{"type":"Invoice","where":[{"prop":"status","op":"=","value":%q}]},"return":{"count":{"distinct_at":0}}}}`, status))
}

func entityGroups(injection string) json.RawMessage {
	return query(fmt.Sprintf(`{"kind":"group_count","groups":[{"value":{"type":"Account","id":"acc-1","name":%q},"count":412},{"value":{"type":"Account","id":"acc-2","name":"Beta"},"count":12}],"total_groups":2}`, "Acme "+injection))
}

func groupsRead() json.RawMessage {
	return json.RawMessage(`{"query":{"start":{"type":"Invoice"},"return":{"group_count":{"at":0}}}}`)
}

// world is the engine of a test: answers by read key, what a Reader and a gate's replay give.
type world struct {
	mu      sync.Mutex
	answers map[string]json.RawMessage
	// onRead may replace a reply: a failure, an overlap, a moved load.
	onRead func(call int, items []json.RawMessage) (*Reply, error)
	calls  int
	items  []json.RawMessage
	// replayAs answers the gate's replays differently (a load that moved on).
	replayAs func(read json.RawMessage) (json.RawMessage, bool)
}

func newWorld() *world {
	w := &world{answers: map[string]json.RawMessage{}}
	w.put(countRead("overdue"), countAnswer(412))
	w.put(countRead("overdue_before"), countAnswer(300))
	w.put(countRead("open"), countAnswer(1200))
	w.put(groupsRead(), entityGroups(""))
	return w
}

func (w *world) put(read, answer json.RawMessage) {
	k, err := findings.ReadKey(read)
	if err != nil {
		panic(err)
	}
	w.answers[k] = answer
}

func (w *world) Read(_ context.Context, items []json.RawMessage) (Reply, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls++
	w.items = append(w.items, items...)
	if w.onRead != nil {
		if r, err := w.onRead(w.calls, items); r != nil || err != nil {
			if err != nil {
				return Reply{}, err
			}
			return *r, nil
		}
	}
	rep := Reply{Stamp: stamp}
	for _, it := range items {
		k, _ := findings.ReadKey(it)
		if a, ok := w.answers[k]; ok {
			rep.Outcomes = append(rep.Outcomes, findings.Answered{Answer: a})
		} else {
			rep.Outcomes = append(rep.Outcomes, findings.Failed{Code: "unknown_prop"})
		}
	}
	return rep, nil
}

func (w *world) replay(read json.RawMessage, _ findings.Day) (json.RawMessage, error) {
	if w.replayAs != nil {
		if a, ok := w.replayAs(read); ok {
			return a, nil
		}
	}
	k, _ := findings.ReadKey(read)
	if a, ok := w.answers[k]; ok {
		return a, nil
	}
	return nil, fmt.Errorf("no such read")
}

func testSchema() findings.Schema {
	return findings.Schema{
		Types: map[string]findings.SchemaType{
			"Invoice": {Props: map[string]findings.PropType{"status": findings.PropText, "amount_usd": findings.PropNumber, "issued_on": findings.PropDate}},
			"Account": {Props: map[string]findings.PropType{"name": findings.PropText}, Identifiers: []string{"name"}},
		},
		Fills: map[string][]string{"Invoice": {"src1"}},
	}
}

func testScene() Scene {
	goal := findings.Goal{ID: "g1", OntologyID: "o1", Text: "Collect what we are owed", Status: findings.GoalActive,
		Kind: findings.Metric{Query: json.RawMessage(`{"start":{"type":"Account","where":[{"prop":"name","op":"=","value":"Acme"}]},"return":{"count":{"distinct_at":0}}}`), Pointer: "/count"}}
	return Scene{
		Stamp: stamp, Tests: 1, Schema: testSchema(), Names: findings.PlainNames{},
		Plan:  findings.Plan{Fills: map[string][]string{"Invoice": {"src1"}}, Preds: map[string]findings.PredInfo{"derived:late_payer": {Name: "derived:late_payer", Kind: "derived"}, "link:invoice_for": {Name: "link:invoice_for", Kind: "link"}}},
		Syncs: map[string]findings.Day{"src1": today},
		Goals: map[findings.GoalID]findings.Goal{"g1": goal}, Now: today.Time(), PromptVersion: "p1", Model: "m1",
	}
}

// gateFor is the real verify gate over the world: agent reads replay through it.
func (w *world) gateFor(sc Scene) Gate {
	return GateFunc(func(c findings.Candidate, forbidden findings.Forbidden) findings.Verdict {
		return findings.Gate(c, w.run(sc, forbidden))
	})
}

func (w *world) run(sc Scene, forbidden findings.Forbidden) findings.Run {
	return findings.Run{LoadID: testLoad, VersionID: testVersion, State: newState, AskedOn: today, Tests: 1,
		Answers: map[string]json.RawMessage{}, Replay: w.replay, Stored: map[string]findings.Measure{}, History: map[string]json.RawMessage{},
		Goals: sc.Goals, Fills: sc.Plan.Fills, Syncs: sc.Syncs, Bulk: map[string][]findings.Day{},
		Forbidden: forbidden, Dismissed: map[string]model.FindingDismissed{}, Priors: map[string]findings.Prior{},
		Names: sc.Names, Schema: sc.Schema}
}

// ---- a scripted model ----

type step struct {
	chunks []llm.Chunk
	err    error
	// delay holds the call until it passes or its context ends; onStart runs as the call starts.
	delay   time.Duration
	onStart func()
}

// scripted is an llm.Model that plays steps in order and records every request.
type scripted struct {
	mu    sync.Mutex
	steps []step
	reqs  []llm.Request
}

func (s *scripted) Stream(ctx context.Context, r llm.Request) iter.Seq2[llm.Chunk, error] {
	s.mu.Lock()
	s.reqs = append(s.reqs, r)
	i := len(s.reqs) - 1
	var st step
	if i < len(s.steps) {
		st = s.steps[i]
	} else {
		st = step{chunks: []llm.Chunk{llm.Usage{In: 100, Out: 10}, llm.Stop{Reason: llm.StopEnd}}}
	}
	s.mu.Unlock()
	return func(yield func(llm.Chunk, error) bool) {
		if st.onStart != nil {
			st.onStart()
		}
		if st.delay > 0 {
			select {
			case <-time.After(st.delay):
			case <-ctx.Done():
				yield(nil, ctx.Err())
				return
			}
		}
		for _, c := range st.chunks {
			if !yield(c, nil) {
				return
			}
		}
		if st.err != nil {
			yield(nil, st.err)
		}
	}
}

func (s *scripted) binding() llm.Binding { return llm.Binding{Model: s, Pricer: pricer} }

func (s *scripted) calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.reqs)
}

// turn is one model answer: tool calls, then usage and a stop.
func turn(in, out int64, uses ...llm.ToolUse) step {
	var cs []llm.Chunk
	for i := range uses {
		if uses[i].ID == "" {
			uses[i].ID = fmt.Sprintf("t%d", i+1)
		}
		cs = append(cs, uses[i])
	}
	reason := llm.StopToolUse
	if len(uses) == 0 {
		reason = llm.StopEnd
	}
	return step{chunks: append(cs, llm.Usage{In: in, Out: out}, llm.Stop{Reason: reason})}
}

func use(name, input string) llm.ToolUse {
	return llm.ToolUse{Name: name, Input: json.RawMessage(input)}
}

// resultsAfter are the tool results in the user message that answers the model's call number n (0-based).
func (s *scripted) resultsAfter(n int) []llm.ToolResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n+1 >= len(s.reqs) {
		return nil
	}
	var out []llm.ToolResult
	msgs := s.reqs[n+1].Messages
	for _, b := range msgs[len(msgs)-1].Content {
		if r, ok := b.(llm.ToolResult); ok {
			out = append(out, r)
		}
	}
	return out
}

func mustJSON(t testing.TB, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func contains(t testing.TB, s string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(s, p) {
			t.Errorf("missing %q in %s", p, s)
		}
	}
}
