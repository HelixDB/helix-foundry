package swarm

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// watchInput is a hypothesis over r2 (the model's own count of overdue invoices), dated by Invoice.issued_on.
func watchInput(f func(obj)) string {
	n := ref("r2", "/result/count")
	m := obj{
		"family": "flags", "dir": "up", "dated": obj{"type": "Invoice", "prop": "issued_on"},
		"claims":   []any{obj{"kind": "min_support", "n": n, "at_least": obj{"const": "n_min"}}},
		"template": "agent.count",
		"slots":    obj{"n": obj{"operand": n, "type": "Invoice"}, "what": obj{"name": obj{"kind": "type", "name": "Invoice"}}},
	}
	if f != nil {
		f(m)
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func TestHypothesize(t *testing.T) {
	tests := []struct {
		name string
		in   string
		nb   error
		want string // in the tool's answer
		reg  int
	}{
		{"a hypothesis that holds today is registered", watchInput(nil), nil, `"registered":"yes"`, 1},
		{"not a date property", watchInput(func(m obj) { m["dated"] = obj{"type": "Invoice", "prop": "status"} }), nil, "day-precise date", 0},
		{"a type the version lacks", watchInput(func(m obj) { m["dated"] = obj{"type": "Ghost", "prop": "issued_on"} }), nil, "day-precise date", 0},
		{"a type none of its reads starts from", watchInput(func(m obj) { m["dated"] = obj{"type": "Account", "prop": "name"} }), nil, "day-precise date", 0},
		{"a direction of its own", watchInput(func(m obj) { m["dir"] = "sideways" }), nil, "up or down", 0},
		{"a family outside the lens", watchInput(func(m obj) { m["family"] = "mix" }), nil, "families", 0},
		{"a goal that is not active", watchInput(func(m obj) { m["goal"] = "g9" }), nil, "not an active goal", 0},
		{"a holds claim", watchInput(func(m obj) { m["claims"] = []any{obj{"kind": "holds", "e": "r2"}} }), nil, "counts of queries", 0},
		{"a claim that is false today is not worth watching", watchInput(func(m obj) {
			m["claims"] = []any{obj{"kind": "compare", "l": ref("r2", "/result/count"), "op": "<", "r": obj{"const": "zero"}}}
		}), nil, "does not hold today", 0},
		{"an invented read", watchInput(func(m obj) {
			m["claims"].([]any)[0].(obj)["n"] = ref("r77", "/result/count")
		}), nil, "no read", 0},
		{"unknown fields", watchInput(func(m obj) { m["secret"] = 1 }), nil, "not what the tool takes", 0},
		{"no claims", watchInput(func(m obj) { m["claims"] = []any{} }), nil, "claims", 0},
		{"a dismissed one", watchInput(nil), findings.ErrDismissed, "dismissed", 0},
		{"one already registered", watchInput(nil), findings.ErrExists, "already registered", 0},
		{"a full notebook", watchInput(nil), findings.ErrFull, "full", 0},
		{"a shift that could never promote", watchInput(nil), findings.ErrUnpowered, "never be confirmed", 0},
		{"a store failure", watchInput(nil), errors.New("db down"), "could not be saved", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ask := &scripted{steps: []step{
				turn(1, 1, use("query", queryCall())),
				turn(1, 1, use("hypothesize", tt.in)),
				turn(1, 1, use("nothing", `{"reason":"nothing_new"}`)),
			}}
			w := newWorld()
			env, _, nb := testEnv(w, ask, concede())
			nb.err = tt.nb
			res, err := RunSwarm(context.Background(), env, Input{Signals: scored(flagSignal(t))})
			if err != nil {
				t.Fatal(err)
			}
			got := ask.resultsAfter(1)[0].Content
			if !strings.Contains(got, tt.want) {
				t.Fatalf("answer %s, want %q", got, tt.want)
			}
			if len(nb.registered) != tt.reg || len(res.Registered) != tt.reg {
				t.Fatalf("registered %d / %v", len(nb.registered), res.Registered)
			}
			if tt.reg == 0 {
				return
			}
			h := nb.registered[0]
			spec, err := findings.ParseWatch(h.Test.(model.WatchTest))
			if err != nil {
				t.Fatal(err)
			}
			if _, lens := h.Origin.(findings.HypLens); !lens || h.Registered.Point != today || spec.Dated.Type != "Invoice" || len(spec.Reads) != 1 || h.Fingerprint == "" {
				t.Fatalf("%+v %+v", h, spec)
			}
			if _, watching := h.State.(model.HypWatching); !watching {
				t.Fatalf("state %T", h.State)
			}
		})
	}
}

func TestHypothesizeAllowsThreePerRun(t *testing.T) {
	var steps []step
	steps = append(steps, turn(1, 1, use("query", queryCall())))
	for range 4 {
		steps = append(steps, turn(1, 1, use("hypothesize", watchInput(nil))))
	}
	steps = append(steps, turn(1, 1, use("nothing", `{"reason":"nothing_new"}`)))
	ask := &scripted{steps: steps}
	old := agentLimits
	agentLimits.Calls = 10
	defer func() { agentLimits = old }()
	env, _, nb := testEnv(newWorld(), ask, concede())
	_, _ = RunSwarm(context.Background(), env, Input{Signals: scored(flagSignal(t))})
	if len(nb.registered) != MaxHypotheses {
		t.Fatalf("%d registered", len(nb.registered))
	}
	if r := ask.resultsAfter(4)[0]; !r.IsError || !strings.Contains(r.Content, "refused") {
		t.Fatalf("%+v", r)
	}
}

var _ = errors.New
