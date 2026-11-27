package swarm

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/findings"
)

func TestReadErrorWraps(t *testing.T) {
	inner := errors.New("503")
	e := &ReadError{Why: ReadPaused, Err: inner}
	if !errors.Is(e, inner) || !strings.Contains(e.Error(), "paused") {
		t.Fatal(e)
	}
}

func TestOkRefusesWhatDoesNotEncode(t *testing.T) {
	if r := ok(make(chan int)); !r.isErr {
		t.Fatal(r.content)
	}
}

func TestEndMapsEveryStop(t *testing.T) {
	a := &actor{}
	for stop, want := range map[Stop]End{StopStarved: EndStarved, StopReadFailed: EndReads, StopStale: EndStale, StopCanceled: EndCanceled, StopAnswered: EndDone, StopCalls: EndDone, StopModel: EndDone} {
		if got := a.end(stop); got != want {
			t.Errorf("%s: %s", stop, got)
		}
	}
}

// Proposals that use every claim and operand the parser knows parse; the gate then decides if they hold.
func TestProposeParsesEveryClaimAndOperand(t *testing.T) {
	a, b := ref("r1", "/result/count"), ref("r2", "/result/count")
	one := obj{"const": "one"}
	tests := []struct {
		name  string
		claim obj
	}{
		{"ratio", obj{"kind": "compare", "l": obj{"ratio": []any{a, b}}, "op": ">=", "r": one}},
		{"mul and abs", obj{"kind": "compare", "l": obj{"abs": obj{"mul": []any{a, b}}}, "op": "!=", "r": one}},
		{"sum", obj{"kind": "compare", "l": obj{"sum": []any{a, b, one}}, "op": "<=", "r": one}},
		{"holds", obj{"kind": "holds", "e": "r1", "why": "r2"}},
		{"holds without a why reads its own", obj{"kind": "holds", "e": "r1"}},
		{"ranked", obj{"kind": "ranked", "e": "r3", "entity": "n1", "within": 1}},
		{"two_prop", obj{"kind": "two_prop", "x1": a, "n1": b, "x2": b, "n2": a, "at_least": obj{"const": "z_keep"}, "min_diff": obj{"const": "mix.shift"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, _ := parserFixture(t)
			in := edit(t, validInsight(), func(m obj) {
				m["claims"] = append(m["claims"].([]any), tt.claim)
			})
			if _, err := p.Propose(in); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("a change down, with its reads and an indirect relevance", func(t *testing.T) {
		p, _ := parserFixture(t)
		in := edit(t, validInsight(), func(m obj) {
			m["kind"], m["dir"], m["before"], m["after"], m["relevance"] = "change", "down", "r2", "r1", "indirect"
		})
		c, err := p.Propose(in)
		if err != nil {
			t.Fatal(err)
		}
		ch := c.Body.(findings.Change)
		if ch.Before != "r2" || ch.After != "r1" || c.Dir != "down" || c.Relevance != 0.8 {
			t.Fatalf("%+v", c)
		}
	})
	t.Run("provenance is a cited read", func(t *testing.T) {
		p, _ := parserFixture(t)
		c, err := p.Propose(edit(t, validInsight(), func(m obj) { m["provenance"] = []any{"r3"} }))
		if err != nil || len(c.Proof.Provenance) != 1 {
			t.Fatalf("%v %+v", err, c.Proof.Provenance)
		}
	})
	t.Run("more reads than a proof may hold", func(t *testing.T) {
		p, _ := parserFixture(t)
		for range findings.MaxEvidence {
			p.Log.Add(Read{Item: countRead("open"), At: findings.AtLive{Stamp: stamp}, Answer: countAnswer(1200)})
		}
		in := edit(t, validInsight(), func(m obj) {
			m["claims"] = []any{
				obj{"kind": "non_empty", "e": "r1"}, obj{"kind": "non_empty", "e": "r2"}, obj{"kind": "non_empty", "e": "r3"},
				obj{"kind": "non_empty", "e": "r4"}, obj{"kind": "non_empty", "e": "r5"}, obj{"kind": "non_empty", "e": "r6"},
				obj{"kind": "non_empty", "e": "r7"}, obj{"kind": "non_empty", "e": "r8"}, obj{"kind": "non_empty", "e": "r9"},
				obj{"kind": "non_empty", "e": "r10"}, obj{"kind": "non_empty", "e": "r11"}, obj{"kind": "non_empty", "e": "r12"},
			}
			m["provenance"] = []any{"r13"}
		})
		if _, err := p.Propose(in); err == nil || !strings.Contains(err.Error(), "at most") {
			t.Fatalf("%v", err)
		}
	})
}

func TestFindSearchesTheVersionsTypes(t *testing.T) {
	w := newWorld()
	env, _, _ := testEnv(w, nil, nil)
	a := newActor(env, env.Ask, nil, &runState{}, hunterLimits)
	// every type of the version, five to a read
	r := a.find(context.Background(), json.RawMessage(`{"text":"devtools"}`))
	if r.isErr || w.calls != 1 {
		t.Fatalf("%v %d", r.content, w.calls)
	}
	// more types than a search takes are cut to FindTypes, five to a read
	w.calls = 0
	many := `["Invoice","Invoice","Invoice","Invoice","Invoice","Invoice","Invoice","Invoice","Invoice","Invoice","Invoice","Invoice","Invoice"]`
	if r := a.find(context.Background(), json.RawMessage(`{"text":"x","types":`+many+`}`)); r.isErr || w.calls != 3 {
		t.Fatalf("%v %d", r.content, w.calls)
	}
	for _, bad := range []string{`{"text":""}`, `{"text":"x","types":["Ghost"]}`, `{"text":"` + strings.Repeat("y", 300) + `"}`, `{"text":"x","extra":1}`} {
		if r := a.find(context.Background(), json.RawMessage(bad)); !r.isErr {
			t.Errorf("%.40s was accepted", bad)
		}
	}
	// a failing read ends the conversation
	w.onRead = func(int, []json.RawMessage) (*Reply, error) {
		return nil, &ReadError{Why: ReadBusy, Err: errors.New("boost")}
	}
	if r := a.find(context.Background(), json.RawMessage(`{"text":"x"}`)); !r.end || a.fatal != StopReadFailed {
		t.Fatalf("%+v %s", r, a.fatal)
	}
}

func TestSectionsInputs(t *testing.T) {
	env, _, _ := testEnv(newWorld(), nil, nil)
	a := newActor(env, env.Ask, nil, &runState{}, hunterLimits)
	for _, bad := range []string{`{"text":"","scope":{},"limit":3}`, `{"text":"x","limit":3}`, `{"text":"x","scope":{},"limit":0}`, `{"text":"x","scope":{},"limit":11}`,
		`{"text":"x","scope":{},"limit":3,"or":["1","2","3","4","5","6","7","8","9"]}`, `{"text":"x","scope":{},"limit":3,"extra":1}`, `not json`,
		`{"text":"` + strings.Repeat("y", 300) + `","scope":{},"limit":3}`} {
		if r := a.sectionsTool(context.Background(), json.RawMessage(bad)); !r.isErr {
			t.Errorf("%.50s was accepted", bad)
		}
	}
}

func TestReadWithAnUnreadableAnswerAndTheSchemaTool(t *testing.T) {
	w := newWorld()
	w.onRead = func(call int, items []json.RawMessage) (*Reply, error) {
		return &Reply{Stamp: stamp, Outcomes: []findings.Outcome{findings.Answered{Answer: json.RawMessage(`{`)}}}, nil
	}
	env, _, _ := testEnv(w, nil, nil)
	a := newActor(env, env.Ask, nil, &runState{}, agentLimits)
	r := a.runRead(context.Background(), use("schema", `{}`))
	if r.isErr || !strings.Contains(r.content, "unreadable_answer") || a.log.Len() != 0 {
		t.Fatalf("%+v", r)
	}
	if got := string(w.items[0]); got != `{"view":{}}` {
		t.Fatal(got)
	}
}

func TestARetryWaitThatTheContextEnds(t *testing.T) {
	old := retryWait
	retryWait = time.Hour
	defer func() { retryWait = old }()
	ctx, cancel := context.WithCancel(context.Background())
	ask := &scripted{steps: []step{{chunks: []llm.Chunk{llm.Usage{In: 1, Out: 1}}, err: &llm.Error{Kind: llm.ErrUnavailable, Err: errors.New("503")}, onStart: func() { go func() { time.Sleep(20 * time.Millisecond); cancel() }() }}}}
	env, ledger, _ := testEnv(newWorld(), ask, concede())
	res, _ := RunSwarm(ctx, env, Input{Signals: scored(flagSignal(t))})
	if res.End != EndCanceled || len(ledger.settled) != ledger.calls {
		t.Fatalf("end %s", res.End)
	}
}

func TestRemovalFlipsStopOnAFailedImpactRead(t *testing.T) {
	for name, hook := range map[string]func(call int, items []json.RawMessage) (*Reply, error){
		"the database pauses": func(call int, items []json.RawMessage) (*Reply, error) {
			if call >= 3 {
				return nil, &ReadError{Why: ReadPaused, Err: errors.New("503")}
			}
			return nil, nil
		},
		"the engine refuses it": func(call int, items []json.RawMessage) (*Reply, error) {
			if call >= 3 {
				return &Reply{Stamp: stamp, Outcomes: []findings.Outcome{findings.Failed{Code: "budget"}}}, nil
			}
			return nil, nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := flipWorld(t, true, true)
			w.onRead = hook
			ask := &scripted{steps: []step{
				turn(1, 1, use("explain", `{"items":[`+explainItem+`]}`)),
				turn(1, 1, use("query", queryCall())),
				turn(1, 1, use("propose", mustJSON(t, holdsDecision()))),
				turn(1, 1, use("nothing", `{"reason":"not_actionable"}`)),
			}}
			env, _, _ := testEnv(w, ask, concede())
			res, _ := RunSwarm(context.Background(), env, Input{Signals: scored(flagSignal(t))})
			if name == "the database pauses" {
				if res.End != EndReads || len(res.Proposals) != 0 {
					t.Fatalf("end %s", res.End)
				}
				return
			}
			// refused impact reads give no flips: the gate calls the decision unflippable
			if len(res.Proposals) != 0 || len(res.Agents[0].Refused) == 0 || res.Agents[0].Refused[0] != "unflippable" {
				t.Fatalf("refused %v", res.Agents[0].Refused)
			}
		})
	}
}
