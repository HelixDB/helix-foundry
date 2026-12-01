package swarm

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

type fakeNotebook struct {
	entries    []Entry
	registered []findings.Hypothesis
	err        error
	goals      []*findings.GoalID
}

func (n *fakeNotebook) Entries(_ context.Context, goal *findings.GoalID) ([]Entry, error) {
	n.goals = append(n.goals, goal)
	return n.entries, nil
}

func (n *fakeNotebook) Register(_ context.Context, h findings.Hypothesis) error {
	if n.err != nil {
		return n.err
	}
	n.registered = append(n.registered, h)
	return nil
}

type fakeSerial struct {
	enters, leaves int
	err            error
}

func (s *fakeSerial) Enter(context.Context) (func(), error) {
	if s.err != nil {
		return nil, s.err
	}
	s.enters++
	return func() { s.leaves++ }, nil
}

// readerFunc is a Reader of one function.
type readerFunc func(ctx context.Context, items []json.RawMessage) (Reply, error)

func (f readerFunc) Read(ctx context.Context, items []json.RawMessage) (Reply, error) {
	return f(ctx, items)
}

// testEnv is an Env over a world: the real gate, a scripted ask and verify model, and an open ledger.
func testEnv(w *world, ask, verify *scripted) (Env, *memLedger, *fakeNotebook) {
	l, nb := openLedger(), &fakeNotebook{}
	sc := testScene()
	env := Env{Reader: w, Ledger: l, Notebook: nb, Gate: w.gateFor(sc), Scene: sc}
	if ask != nil {
		env.Ask = ask.binding()
	}
	if verify != nil {
		env.Verify = verify.binding()
	}
	return env, l, nb
}

// flagSignal is a risk signal with one read of its own (r1: 412 overdue invoices).
func flagSignal(t testing.TB) findings.Signal {
	t.Helper()
	ev, err := findings.NewEvidence("e1", countRead("overdue"), findings.AtLive{Stamp: stamp}, countAnswer(412), "/result/count")
	if err != nil {
		t.Fatal(err)
	}
	return findings.Signal{Detector: "flags", Family: model.FamilyFlags, Kind: model.FindingInsight, Identities: []string{"holds|late_payer|Invoice"},
		Evidence: []findings.Evidence{ev}, Magnitude: 0.4}
}

// beforeQuery is the model's query for the earlier count: the item inside {"query": …}.
const beforeQuery = `{"start":{"type":"Invoice","where":[{"prop":"status","op":"=","value":"overdue_before"}]},"return":{"count":{"distinct_at":0}}}`

func queryCall() string { return `{"items":[` + beforeQuery + `]}` }

// signalProposal is an insight on s1 over r1 (the signal's read) and r2 (the model's own).
func signalProposal() obj {
	after, before := ref("r1", "/result/count"), ref("r2", "/result/count")
	return obj{
		"kind": "insight", "signals": []any{"s1"},
		"claims": []any{
			obj{"kind": "min_support", "n": after, "at_least": obj{"const": "n_min"}},
			obj{"kind": "compare", "l": obj{"diff": []any{after, before}}, "op": ">", "r": obj{"const": "zero"}},
		},
		"template": "agent.change",
		"slots": obj{
			"before": obj{"operand": before, "type": "Invoice"},
			"after":  obj{"operand": after, "type": "Invoice"},
			"rel":    obj{"operand": obj{"rel_change": []any{before, after}}},
			"what":   obj{"name": obj{"kind": "prop", "type": "Invoice", "name": "status"}},
		},
	}
}

func goodAgent(t testing.TB) *scripted {
	return &scripted{steps: []step{
		turn(2000, 200, use("query", queryCall())),
		turn(3000, 400, use("propose", mustJSON(t, signalProposal()))),
	}}
}

// concede is a refuter that replays the given proposal reads (p1 …) and then concedes.
func concede(reads ...string) *scripted {
	var steps []step
	for _, r := range reads {
		steps = append(steps, turn(1000, 50, use("replay", `{"read":"`+r+`"}`)))
	}
	return &scripted{steps: append(steps, turn(1500, 100, use("concede", `{}`)))}
}

func isVerified(v findings.Verdict) (findings.Verified, bool) {
	ver, ok := v.(findings.Verified)
	return ver, ok
}
