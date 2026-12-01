package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"slices"
	"sync"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/cmd/findings-eval/score"
	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/findings/swarm"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// This file is the harness the model-backed gates run in: a world of recorded reads (what the engine answered), the
// real verify gate over it, a ledger that applies the month's rule, and a scripted model that stands in for a
// provider so the harness itself is tested with no key. A real provider replaces only the llm.Binding.

// step is one answer of the scripted model: chunks, then a stop.
type step struct{ chunks []llm.Chunk }

// scripted is an llm.Model that plays steps in order and records every request; past its script it ends the turn.
type scripted struct {
	mu    sync.Mutex
	steps []step
	reqs  []llm.Request
}

func (s *scripted) Stream(_ context.Context, r llm.Request) iter.Seq2[llm.Chunk, error] {
	s.mu.Lock()
	s.reqs = append(s.reqs, r)
	i := len(s.reqs) - 1
	st := step{chunks: []llm.Chunk{llm.Usage{In: 100, Out: 10}, llm.Stop{Reason: llm.StopEnd}}}
	if i < len(s.steps) {
		st = s.steps[i]
	}
	s.mu.Unlock()
	return func(yield func(llm.Chunk, error) bool) {
		for _, c := range st.chunks {
			if !yield(c, nil) {
				return
			}
		}
	}
}

// pricer is Sonnet-class: $3 in, $15 out per MTok, as the scripted runs are billed.
var pricer = llm.Pricer{Input: 3000, Output: 15000, CacheRead: 300, CacheWrite: 3750}

func (s *scripted) binding() llm.Binding { return llm.Binding{Model: s, Pricer: pricer} }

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

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// world is the engine as the swarm sees it: recorded answers by read key, the stamp they were read on, and what
// the gate's replays return. A read nobody recorded fails as `not_recorded`, as a read of a type the version lost does.
type world struct {
	mu      sync.Mutex
	answers map[string]json.RawMessage
	stamp   findings.Stamp
	// Reads counts the items asked, Misses those nobody recorded.
	Reads, Misses int
}

func newWorld(stamp findings.Stamp) *world {
	return &world{answers: map[string]json.RawMessage{}, stamp: stamp}
}

func (w *world) put(read, answer json.RawMessage) {
	k, err := findings.ReadKey(read)
	if err != nil {
		panic(err)
	}
	w.answers[k] = answer
}

func (w *world) Read(_ context.Context, items []json.RawMessage) (swarm.Reply, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	rep := swarm.Reply{Stamp: w.stamp}
	for _, it := range items {
		w.Reads++
		k, _ := findings.ReadKey(it)
		if a, ok := w.answers[k]; ok {
			rep.Outcomes = append(rep.Outcomes, findings.Answered{Answer: a})
			continue
		}
		w.Misses++
		rep.Outcomes = append(rep.Outcomes, findings.Failed{Code: "not_recorded"})
	}
	return rep, nil
}

func (w *world) replay(read json.RawMessage, _ findings.Day) (json.RawMessage, error) {
	k, _ := findings.ReadKey(read)
	if a, ok := w.answers[k]; ok {
		return a, nil
	}
	return nil, fmt.Errorf("read not recorded")
}

// run is the verify gate's view of the run: this world's answers, with the model's forbidden tokens.
func (w *world) run(sc swarm.Scene, forbidden findings.Forbidden) findings.Run {
	return findings.Run{LoadID: w.stamp.LoadID, VersionID: w.stamp.VersionID, State: w.stamp.State, AskedOn: w.stamp.AskedOn, Tests: max(sc.Tests, 1),
		Answers: w.answers, Replay: w.replay, Stored: map[string]findings.Measure{}, History: map[string]json.RawMessage{},
		Goals: sc.Goals, Fills: sc.Plan.Fills, Syncs: sc.Syncs, Bulk: map[string][]findings.Day{},
		Forbidden: forbidden, Dismissed: map[string]model.FindingDismissed{}, Priors: map[string]findings.Prior{},
		Names: sc.Names, Schema: sc.Schema}
}

// gate is the real gate over the world.
func (w *world) gate(sc swarm.Scene) swarm.Gate {
	return swarm.GateFunc(func(c findings.Candidate, forbidden findings.Forbidden) findings.Verdict {
		return findings.Gate(c, w.run(sc, forbidden))
	})
}

// ledger applies the month's rule, as the store does, and counts what was reserved and settled.
type ledger struct {
	mu      sync.Mutex
	month   swarm.Month
	calls   int
	settled []int64
}

func openLedger() *ledger { return &ledger{month: swarm.Month{Cap: 1 << 40}} }

func (l *ledger) Reserve(_ context.Context, c swarm.Component, micros int64) (swarm.Reservation, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.month.Allows(c, micros); err != nil {
		return nil, err
	}
	l.calls++
	l.add(c, micros)
	return &reservation{l: l, c: c, held: micros}, nil
}

func (l *ledger) add(c swarm.Component, n int64) {
	switch c {
	case swarm.Swarm:
		l.month.Swarm += n
	case swarm.Hunt:
		l.month.Hunt += n
	case swarm.Draft:
		l.month.Draft += n
	}
}

type reservation struct {
	l    *ledger
	c    swarm.Component
	held int64
}

func (r *reservation) Settle(_ context.Context, actual int64) error {
	r.l.mu.Lock()
	defer r.l.mu.Unlock()
	r.l.add(r.c, actual-r.held)
	r.l.settled = append(r.l.settled, actual)
	return nil
}

// notebook is an empty hypothesis notebook that keeps what is registered.
type notebook struct {
	mu         sync.Mutex
	registered []findings.Hypothesis
}

func (n *notebook) Entries(context.Context, *findings.GoalID) ([]swarm.Entry, error) { return nil, nil }

func (n *notebook) Register(_ context.Context, h findings.Hypothesis) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.registered = append(n.registered, h)
	return nil
}

// SwarmReport is what a swarm run came to, in the terms §14 asks: the decisions proven, what the refuters did,
// what it cost against the caps, and whether any model text carried a number or an entity name.
type SwarmReport struct {
	Agents, Proposals int
	Verified          int
	Rejected          map[string]int
	Refuters          map[string]int
	End               swarm.End
	SpentMicros       int64
	Reserved, Settled int
	Reads, Misses     int
	// CostPerVerified is the run's spend over what it proved, micros; 0 when nothing was proved.
	CostPerVerified int64
	// DirtyText lists verified findings whose words hold a digit or a token of the data outside a value chip.
	DirtyText []string
	// Texts are the verified findings' words, for hand labelling.
	Texts []string
	// Cards are the same findings as a person sees them on the finding's page, in the same order.
	Cards []Card
	// Derived are the verified decisions whose family or words code took from their explains instead of the model's
	// choice: the words, and the rule, the explain reads and the family it replaced.
	Derived []DerivedText
}

// DerivedText is a verified finding's words and what code derived for it.
type DerivedText struct {
	Text string `json:"text"`
	swarm.Derivation
}

// runSwarm runs the swarm of env over signals and reports.
func runSwarm(ctx context.Context, env swarm.Env, w *world, l *ledger, signals []findings.Signal, forbidden findings.Forbidden) (SwarmReport, swarm.Result, error) {
	var in swarm.Input
	for _, s := range signals {
		in.Signals = append(in.Signals, swarm.Scored{Signal: s, Novelty: 1})
	}
	res, err := swarm.RunSwarm(ctx, env, in)
	rep := reportOf(res, w, l, forbidden)
	return rep, res, err
}

// reportOf is what a swarm result came to, in the terms §14 asks.
func reportOf(res swarm.Result, w *world, l *ledger, forbidden findings.Forbidden) SwarmReport {
	rep := SwarmReport{Agents: len(res.Agents), Proposals: len(res.Proposals), Rejected: map[string]int{}, Refuters: map[string]int{}, End: res.End, SpentMicros: res.Spent,
		Reserved: l.calls, Settled: len(l.settled), Reads: w.Reads, Misses: w.Misses}
	for _, p := range res.Proposals {
		rep.Refuters[p.Refuter.Outcome]++
		if v, ok := p.Verdict.(findings.Rejected); ok {
			rep.Rejected[string(v.Reason)]++
		}
	}
	for _, p := range bestFirst(res.Proposals) {
		v := p.Verdict.(findings.Verified)
		rep.Verified++
		text := score.PlainText(v.Candidate.Proof.Text)
		rep.Texts = append(rep.Texts, text)
		rep.Cards = append(rep.Cards, cardOf(v.Candidate.Proof.Text.Segments(findings.PlainNames{}), string(v.Candidate.Body.Kind()), string(v.Candidate.Family), v.Candidate.Body))
		if p.Derived != nil {
			rep.Derived = append(rep.Derived, DerivedText{Text: text, Derivation: *p.Derived})
		}
		if bad := dirtyText(v.Candidate.Proof.Text, forbidden); bad != "" {
			rep.DirtyText = append(rep.DirtyText, text+": "+bad)
		}
	}
	if rep.Verified > 0 {
		rep.CostPerVerified = res.Spent / int64(rep.Verified)
	}
	return rep
}

// bestFirst is the verified proposals by the score the gate gave them, highest first, ties in lens order: the order a
// run's findings are ranked in, so the first five are the top five.
func bestFirst(props []swarm.Proposal) []swarm.Proposal {
	var out []swarm.Proposal
	for _, p := range props {
		if _, ok := p.Verdict.(findings.Verified); ok {
			out = append(out, p)
		}
	}
	slices.SortStableFunc(out, func(a, b swarm.Proposal) int {
		return cmp.Compare(b.Verdict.(findings.Verified).Scores.Value(), a.Verdict.(findings.Verified).Scores.Value())
	})
	return out
}

// dirtyText says whether the plain words of a finding (the segments that are not value chips) hold a digit or a
// token of the forbidden set: a number or a noun the model wrote.
func dirtyText(r findings.Rendered, forbidden findings.Forbidden) string {
	for _, seg := range r.Segments(findings.PlainNames{}) {
		t, ok := seg.(findings.Text)
		if !ok {
			continue
		}
		for _, c := range t.S {
			if c >= '0' && c <= '9' {
				return "a digit in template words"
			}
		}
		for _, tok := range findings.Tokens(t.S) {
			if _, bad := forbidden[tok]; bad {
				return "a token of the data in template words: " + tok
			}
		}
	}
	return ""
}
