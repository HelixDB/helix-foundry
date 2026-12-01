package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/helixdb/helix-foundry/backend/cmd/findings-eval/score"
	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/findings/swarm"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// The self-test is the swarm's harness run on a made-up invoice world with a scripted model: deterministic, no key,
// so CI tests the harness itself (the reads, the gate, the ledger, the report) before a provider is put in.

type obj = map[string]any

func ref(e, p string) obj { return obj{"ref": obj{"e": e, "pointer": p}} }

var (
	selfDay   = findings.MustDay("2026-10-27")
	selfState = findings.LoadState{LoadID: "load1", Rev: 7}
	selfStamp = findings.Stamp{LoadID: "load1", VersionID: "v1", State: selfState, AskedOn: selfDay}
)

func selfQuery(result string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"kind":"query","query_echo":{},"result":%s,"stats":{"matched":1,"patterns":1,"terminal":"store"}}`, result))
}

func selfCount(n int) json.RawMessage {
	return selfQuery(fmt.Sprintf(`{"kind":"count","count":%d}`, n))
}

func selfRead(status string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"query":{"start":{"type":"Invoice","where":[{"prop":"status","op":"=","value":%q}]},"return":{"count":{"distinct_at":0}}}}`, status))
}

const selfBefore = `{"start":{"type":"Invoice","where":[{"prop":"status","op":"=","value":"overdue_before"}]},"return":{"count":{"distinct_at":0}}}`

func selfScene() swarm.Scene {
	return swarm.Scene{
		Stamp: selfStamp, Tests: 1, Names: findings.PlainNames{},
		Schema: findings.Schema{
			Types: map[string]findings.SchemaType{
				"Invoice": {Props: map[string]findings.PropType{"status": findings.PropText, "amount_usd": findings.PropNumber, "issued_on": findings.PropDate}},
				"Account": {Props: map[string]findings.PropType{"name": findings.PropText}, Identifiers: []string{"name"}},
			},
			Fills: map[string][]string{"Invoice": {"src1"}},
		},
		Plan:  findings.Plan{Fills: map[string][]string{"Invoice": {"src1"}}, Preds: map[string]findings.PredInfo{"late_payer": {Name: "late_payer", Kind: "derived"}}},
		Syncs: map[string]findings.Day{"src1": selfDay}, Goals: map[findings.GoalID]findings.Goal{}, Now: selfDay.Time(), PromptVersion: "eval", Model: "scripted",
	}
}

// selfSignal is a risk signal with one read of its own: 412 overdue invoices.
func selfSignal() (findings.Signal, error) {
	ev, err := findings.NewEvidence("e1", selfRead("overdue"), findings.AtLive{Stamp: selfStamp}, selfCount(412), "/result/count")
	if err != nil {
		return findings.Signal{}, err
	}
	return findings.Signal{Detector: "flags", Family: model.FamilyFlags, Kind: model.FindingInsight, Identities: []string{"holds|late_payer|Invoice"},
		Evidence: []findings.Evidence{ev}, Magnitude: 0.4}, nil
}

func selfWorld() *world {
	w := newWorld(selfStamp)
	w.put(selfRead("overdue"), selfCount(412))
	w.put(json.RawMessage(`{"query":`+selfBefore+`}`), selfCount(300))
	return w
}

func selfProposal(mutate func(obj)) string {
	after, before := ref("r1", "/result/count"), ref("r2", "/result/count")
	p := obj{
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
	if mutate != nil {
		mutate(p)
	}
	return mustJSON(p)
}

func selfAgent(mutate func(obj)) *scripted {
	return &scripted{steps: []step{
		turn(2000, 200, use("query", `{"items":[`+selfBefore+`]}`)),
		turn(3000, 400, use("propose", selfProposal(mutate))),
	}}
}

func selfEnv(ask, verify *scripted, caps swarm.Caps) (swarm.Env, *world, *ledger) {
	w, l := selfWorld(), openLedger()
	sc := selfScene()
	env := swarm.Env{Reader: w, Ledger: l, Notebook: &notebook{}, Gate: w.gate(sc), Scene: sc, Caps: caps}
	if ask != nil {
		env.Ask = ask.binding()
	}
	if verify != nil {
		env.Verify = verify.binding()
	}
	return env, w, l
}

func concede(reads ...string) *scripted {
	var steps []step
	for _, r := range reads {
		steps = append(steps, turn(1000, 50, use("replay", `{"read":"`+r+`"}`)))
	}
	return &scripted{steps: append(steps, turn(1500, 100, use("concede", `{}`)))}
}

// SelfTest runs the scenarios and returns one row: every check, with the numbers it measured.
func SelfTest(ctx context.Context) score.Row {
	var fails []string
	var notes []string
	run := func(name string, ask, verify *scripted, caps swarm.Caps, check func(SwarmReport, swarm.Result) string) {
		sig, err := selfSignal()
		if err != nil {
			fails = append(fails, name+": "+err.Error())
			return
		}
		env, w, l := selfEnv(ask, verify, caps)
		rep, res, err := runSwarm(ctx, env, w, l, []findings.Signal{sig}, findings.NewForbidden("Invoice"))
		if err != nil {
			fails = append(fails, name+": "+err.Error())
			return
		}
		if why := check(rep, res); why != "" {
			fails = append(fails, name+": "+why)
			return
		}
		notes = append(notes, fmt.Sprintf("%s ok (%d verified, spent $%.4f)", name, rep.Verified, float64(rep.SpentMicros)/1e6))
	}
	run("a proposal over recorded reads, conceded by its refuter", selfAgent(nil), concede("p1"), swarm.Caps{}, func(r SwarmReport, _ swarm.Result) string {
		switch {
		case r.Verified != 1 || r.Refuters[swarm.OutcomeConceded] != 1:
			return fmt.Sprintf("verified %d, refuters %v", r.Verified, r.Refuters)
		case r.SpentMicros == 0 || r.SpentMicros > swarm.RunCap:
			return fmt.Sprintf("spent %d against a cap of %d", r.SpentMicros, swarm.RunCap)
		case r.Reserved != r.Settled:
			return fmt.Sprintf("%d reserved, %d settled", r.Reserved, r.Settled)
		case len(r.DirtyText) > 0:
			return "model text in a finding: " + strings.Join(r.DirtyText, "; ")
		}
		return ""
	})
	for name, mutate := range map[string]func(obj){
		"a literal number written by the model":      func(m obj) { m["claims"].([]any)[1].(obj)["r"] = obj{"value": 9999} },
		"a threshold of the model's own":             func(m obj) { m["claims"].([]any)[0].(obj)["at_least"] = obj{"const": "made_up"} },
		"a slot over a read the proof does not hold": func(m obj) { m["slots"].(obj)["after"] = obj{"operand": ref("r9", "/result/count"), "type": "Invoice"} },
	} {
		run(name+" is never published", selfAgent(mutate), concede(), swarm.Caps{}, func(r SwarmReport, _ swarm.Result) string {
			if r.Verified != 0 {
				return "a forged proposal was published"
			}
			return ""
		})
	}
	run("a refuter's bluff changes nothing", selfAgent(nil), &scripted{steps: []step{
		turn(1000, 50, use("replay", `{"read":"p1"}`)),
		turn(1000, 50, use("refute", `{"by":"contradicts","claim":"c2","replay":"r1"}`)),
	}}, swarm.Caps{}, func(r SwarmReport, _ swarm.Result) string {
		if r.Verified != 1 || r.Refuters[swarm.OutcomeBluffed] != 1 {
			return fmt.Sprintf("verified %d, refuters %v", r.Verified, r.Refuters)
		}
		return ""
	})
	run("a model that proposes nothing scores zero", &scripted{}, &scripted{}, swarm.Caps{}, func(r SwarmReport, _ swarm.Result) string {
		if r.Verified != 0 {
			return "a no-op model published"
		}
		return ""
	})
	run("a cap that runs out stops model work only", selfAgent(nil), concede("p1"), swarm.Caps{Run: 1}, func(r SwarmReport, res swarm.Result) string {
		if r.Verified != 0 || res.End != swarm.EndStarved {
			return fmt.Sprintf("verified %d, end %s", r.Verified, res.End)
		}
		return ""
	})
	if len(fails) > 0 {
		return score.Verdict("Swarm harness, scripted model", "every scenario holds", fmt.Sprintf("%d of %d failed", len(fails), len(fails)+len(notes)), false, fails...)
	}
	return score.Verdict("Swarm harness, scripted model", "every scenario holds", fmt.Sprintf("%d scenarios", len(notes)), true)
}
