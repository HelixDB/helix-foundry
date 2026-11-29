package swarm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/findings"
)

// The loop is agent/loop.go's checks (calls, reads, wall time, context, money) over a much smaller turn: the
// model calls tools, code runs them in process, and the conversation ends on an ending tool, a limit or a
// failure. It is not agent.Runner: nothing is stored, nothing streams to a person, and one model call is in
// flight at a time per workspace.

// limits bound one conversation (§6).
type limits struct {
	Calls, Reads int
	Wall         time.Duration
	// MaxOut is the most tokens one call writes: the tool calls are short, so the reservation is too.
	MaxOut int64
}

// The limits of each part. Variables so a test can shrink a clock.
var (
	agentLimits       = limits{Calls: 8, Reads: 12, Wall: 120 * time.Second, MaxOut: 2048}
	refuterLimits     = limits{Calls: 6, Reads: 8, Wall: 90 * time.Second, MaxOut: 1024}
	hunterLimits      = limits{Calls: 14, Reads: 24, Wall: 15 * time.Minute, MaxOut: 2048}
	leadRefuterLimits = limits{Calls: 8, Reads: 8, Wall: 3 * time.Minute, MaxOut: 1024}
)

const (
	// MaxRunReads is the Read calls of a whole swarm run, one in flight at a time.
	MaxRunReads = 150
	// MaxProposals is how many times an agent may propose before it is done.
	MaxProposals = 2
	// MaxHypotheses is the registrations a run allows across lenses and hunters.
	MaxHypotheses = 3
	// attempts is the model calls one step may make: the first and one retry of a refusal a retry may pass.
	attempts = 2
	// maxInputString is the most bytes of any string in a tool's input.
	maxInputString = 256
	// lastCallsNotice is how many calls may be left before the model is told how many.
	lastCallsNotice = 3
	// maxRefusal is the most bytes of an engine refusal a model is shown.
	maxRefusal = 300
)

// retryWait is the wait before a call is retried; a variable so tests need not wait.
var retryWait = 2 * time.Second

// Stop is why a conversation ended, a closed set.
type Stop string

const (
	// StopAnswered: the model ended it with an ending tool.
	StopAnswered Stop = "answered"
	// StopRefused: it proposed MaxProposals times and code refused every one.
	StopRefused Stop = "refused"
	// StopSilent: the model wrote text and called no tool.
	StopSilent Stop = "silent"
	// StopCalls, StopReads and StopTime are the conversation's own limits.
	StopCalls Stop = "calls"
	StopTime  Stop = "time"
	// StopStarved: a cap had no room for the next call; the actor's starve says which.
	StopStarved Stop = "starved"
	// StopReadFailed: a Read call failed (a paused database, a boost, a throttle).
	StopReadFailed Stop = "read_failed"
	// StopStale: the load changed under the run.
	StopStale Stop = "stale"
	// StopCanceled: the context ended.
	StopCanceled Stop = "canceled"
	// StopModel: the provider refused or could not answer.
	StopModel Stop = "model"
)

// runState is what a whole run shares across its agents.
type runState struct {
	reads int
	hyps  int
}

// toolResult is what a tool gave back: a result, or an error the model may correct; end says the conversation
// is over.
type toolResult struct {
	content string
	isErr   bool
	end     bool
}

func ok(v any) toolResult {
	b, err := json.Marshal(v)
	if err != nil {
		return toolResult{content: `{"error":"result not encodable"}`, isErr: true}
	}
	return toolResult{content: string(b)}
}

func fail(format string, a ...any) toolResult {
	b, _ := json.Marshal(map[string]string{"error": fmt.Sprintf(format, a...)})
	return toolResult{content: string(b), isErr: true}
}

// actor is one conversation: a model, a purse, the reads it made and what it was shown.
type actor struct {
	env    Env
	bind   llm.Binding
	purse  *Purse
	run    *runState
	lim    limits
	system string
	tools  []llm.Tool

	log       *Log
	handles   *Handles
	forbidden findings.Forbidden
	sections  SectionSpend

	handler func(ctx context.Context, u llm.ToolUse) toolResult

	calls, reads int
	// flipping is set while code reads for a decision's removal flips. decisionReads and impacts count the Read calls
	// of the proposal being checked (the bound of one decision), flipReads those of the whole conversation.
	flipping                bool
	decisionReads, impacts  int
	flipReads, counterFlips int
	// invalid is the reads of the model's the engine refused as malformed.
	invalid int
	msgs    []llm.Message
	// starve is the cap that ran out; readErr the Read call that failed.
	starve  Cap
	readErr *ReadError
	// modelErr is the provider's refusal, when the conversation ended on one.
	modelErr error
	fatal    Stop
	// registered are the fingerprints of the hypotheses it registered.
	registered []string
}

func newActor(env Env, bind llm.Binding, purse *Purse, run *runState, lim limits) *actor {
	return &actor{env: env, bind: bind, purse: purse, run: run, lim: lim, log: NewLog(), handles: NewHandles(), forbidden: findings.Forbidden{}}
}

// size is a high count of the bytes of the next request.
func (a *actor) size() int {
	n := len(a.system)
	for _, t := range a.tools {
		n += len(t.Name) + len(t.Description) + len(t.InputSchema)
	}
	for _, m := range a.msgs {
		for _, b := range m.Content {
			switch b := b.(type) {
			case llm.Text:
				n += len(b.Text)
			case llm.ToolUse:
				n += len(b.Name) + len(b.Input)
			case llm.ToolResult:
				n += len(b.Content)
			case llm.Reasoning:
				n += len(b.Text) + len(b.Redacted) + len(b.Signature)
			}
		}
	}
	return n
}

// converse runs the conversation from its first message until it ends.
func (a *actor) converse(ctx context.Context, first string) Stop {
	a.msgs = []llm.Message{{Role: llm.User, Content: []llm.Block{llm.Text{Text: first}}}}
	cctx, cancel := context.WithTimeout(ctx, a.lim.Wall)
	defer cancel()
	for {
		switch {
		case ctx.Err() != nil:
			return StopCanceled
		case cctx.Err() != nil:
			return StopTime
		case a.calls >= a.lim.Calls:
			return StopCalls
		}
		hold, err := a.purse.Reserve(ctx, CallMax(a.bind.Pricer, EstimateTokens(a.size()), a.lim.MaxOut, attempts))
		if err != nil {
			if c, starved := Starved(err); starved {
				a.starve = c
				return StopStarved
			}
			a.modelErr = err
			return StopModel
		}
		blocks, cost, stop, err := a.call(cctx)
		a.calls++
		_ = hold.Settle(context.WithoutCancel(ctx), cost)
		switch {
		case ctx.Err() != nil:
			return StopCanceled
		case cctx.Err() != nil:
			return StopTime
		case err != nil:
			a.modelErr = err
			return StopModel
		case stop == llm.StopRefusal:
			a.modelErr = errors.New("the model refused")
			return StopModel
		}
		a.msgs = append(a.msgs, llm.Message{Role: llm.Assistant, Content: blocks})
		var uses []llm.ToolUse
		for _, b := range blocks {
			if u, ok := b.(llm.ToolUse); ok {
				uses = append(uses, u)
			}
		}
		if len(uses) == 0 {
			return StopSilent
		}
		var results []llm.Block
		ended := false
		for _, u := range uses {
			r := a.handler(cctx, u)
			results = append(results, llm.ToolResult{ToolUseID: u.ID, Content: r.content, IsError: r.isErr})
			ended = ended || r.end
			if a.fatal != "" {
				switch {
				case ctx.Err() != nil:
					return StopCanceled
				case cctx.Err() != nil && a.fatal == StopReadFailed:
					// the read was cut by the conversation's own clock, not by the database
					return StopTime
				}
				return a.fatal
			}
		}
		if ended {
			return StopAnswered
		}
		if left := a.lim.Calls - a.calls; left <= lastCallsNotice {
			results = append(results, llm.Text{Text: fmt.Sprintf("Model calls left: %d. A conversation that runs out without ending is lost: read no more than you must, then end it.", left)})
		}
		a.msgs = append(a.msgs, llm.Message{Role: llm.User, Content: results})
	}
}

// call makes one model call, with one retry of a refusal a retry may pass, and returns what the model wrote and
// what every attempt cost.
func (a *actor) call(ctx context.Context) (blocks []llm.Block, cost int64, stop llm.StopReason, err error) {
	if a.env.Serial != nil {
		leave, err := a.env.Serial.Enter(ctx)
		if err != nil {
			return nil, 0, "", err
		}
		defer leave()
	}
	req := llm.Request{System: a.system, Messages: a.msgs, Tools: a.tools, MaxOutput: int(a.lim.MaxOut)}
	for attempt := range attempts {
		blocks, stop = nil, ""
		var failed error
		for chunk, err := range a.bind.Model.Stream(ctx, req) {
			if err != nil {
				failed = err
				break
			}
			switch c := chunk.(type) {
			case llm.Text:
				blocks = append(blocks, c)
			case llm.ToolUse:
				blocks = append(blocks, c)
			case llm.Reasoning:
				blocks = append(blocks, c)
			case llm.Usage:
				cost += a.bind.Pricer.Micros(c)
			case llm.Stop:
				stop = c.Reason
			}
		}
		if failed == nil {
			return blocks, cost, stop, nil
		}
		var refused *llm.Error
		if !errors.As(failed, &refused) || !refused.Retryable() || attempt == attempts-1 || ctx.Err() != nil {
			return nil, cost, "", failed
		}
		select {
		case <-time.After(retryWait):
		case <-ctx.Done():
			return nil, cost, "", ctx.Err()
		}
	}
	return nil, cost, "", errors.New("unreachable")
}

// end says why the conversation stopped, as the run reports it.
func (a *actor) end(stop Stop) End {
	switch stop {
	case StopStarved:
		return EndStarved
	case StopReadFailed:
		return EndReads
	case StopStale:
		return EndStale
	case StopCanceled:
		return EndCanceled
	}
	return EndDone
}

// ---- reads ----

// SectionSpend is what an actor's `sections` reads have taken: Ask's spend, 12 MiB and 200 documents an
// agent, counted in coverage.
type SectionSpend struct {
	Bytes int64
	Docs  int
}

// Sections limits (Ask's Spend): 12 MiB an agent, and documents at 200 a search over the 6 searches an agent
// can afford.
const (
	MaxSectionBytes = 12 << 20
	MaxSectionDocs  = 200 * 6
)

// author is who wrote the items of a Read call, which says what a read the engine refused as malformed means.
type author int

const (
	// byModel: the refusal is the model's mistake, told to it like any refused item.
	byModel author = iota
	// byCode: the refusal is a bug, which ends the conversation as a failed Read does.
	byCode
)

// send is one Read call of items written by by: counted against the conversation and the run, refused when the load
// moved or the call failed (the actor's fatal says which, and ok is false). A read the engine refuses as malformed
// counts like any other.
func (a *actor) send(ctx context.Context, items []json.RawMessage, by author) (Reply, bool, string) {
	if len(items) == 0 || len(items) > MaxItems {
		return Reply{}, false, fmt.Sprintf("a read takes 1 to %d items", MaxItems)
	}
	// the reads code makes for a decision's flips are its own: they keep to the decision's bound, not the model's allowance
	if (a.reads >= a.lim.Reads && !a.flipping) || a.run.reads >= MaxRunReads || (a.flipping && a.decisionReads >= maxFlipReads) {
		return Reply{}, false, "no more reads: decide with what you have"
	}
	if a.flipping {
		a.decisionReads++
		a.flipReads++
	} else {
		a.reads++
	}
	a.run.reads++
	reply, err := a.env.Reader.Read(ctx, items)
	if err != nil {
		var re *ReadError
		if !errors.As(err, &re) {
			re = &ReadError{Why: ReadUnavailable, Err: err}
		}
		a.readErr, a.fatal = re, StopReadFailed
		return Reply{}, false, ""
	}
	sc := a.env.Scene
	if reply.Overlapped || reply.Stamp.State != sc.Stamp.State || reply.Stamp.LoadID != sc.Stamp.LoadID {
		a.fatal = StopStale
		return Reply{}, false, ""
	}
	if len(reply.Outcomes) != len(items) {
		a.readErr, a.fatal = &ReadError{Why: ReadUnavailable, Err: fmt.Errorf("%d answers to %d items", len(reply.Outcomes), len(items))}, StopReadFailed
		return Reply{}, false, ""
	}
	if by == byCode {
		for _, o := range reply.Outcomes {
			if r, refused := o.(findings.Refused); refused {
				a.readErr, a.fatal = &ReadError{Why: ReadInvalid, Err: fmt.Errorf("a read the code wrote was refused as invalid: %s", r.Why)}, StopReadFailed
				return Reply{}, false, ""
			}
		}
	}
	return reply, true, ""
}

// read sends the model's items as one Read call and gives each outcome back as a result a model reads: an answer
// under a handle, or the engine's refusal (too_broad, budget, a missing prop, a malformed read) as a result, never
// an error.
func (a *actor) read(ctx context.Context, items []json.RawMessage, labels []string) toolResult {
	return a.readBy(ctx, items, labels, byModel)
}

// readBy is read for items written by by.
func (a *actor) readBy(ctx context.Context, items []json.RawMessage, labels []string, by author) toolResult {
	reply, sent, why := a.send(ctx, items, by)
	switch {
	case a.fatal != "":
		return toolResult{end: true}
	case !sent:
		return fail("%s", why)
	}
	share := MaxResult / len(items)
	out := make([]map[string]any, len(items))
	for i, o := range reply.Outcomes {
		res := map[string]any{}
		if labels != nil {
			res["for"] = labels[i]
		}
		switch o := o.(type) {
		case findings.Answered:
			if k, _ := readKind(items[i]); k == "sections" {
				a.sections.Bytes += int64(len(o.Answer))
				a.sections.Docs += countDocuments(o.Answer)
				if a.sections.Bytes > MaxSectionBytes || a.sections.Docs > MaxSectionDocs {
					res["outcome"] = "budget"
					out[i] = res
					continue
				}
			}
			rw, err := a.handles.RewriteTo(o.Answer, share)
			if err != nil {
				res["outcome"] = "failed"
				res["code"] = "unreadable_answer"
				out[i] = res
				continue
			}
			_ = a.forbidden.AddAnswer(o.Answer)
			h := a.log.Add(Read{Item: items[i], At: findings.AtLive{Stamp: reply.Stamp}, Answer: o.Answer, Unfilled: o.Unfilled, Entities: rw.Entities})
			res["read"], res["answer"] = h, rw.JSON
			if len(rw.Cut) > 0 {
				res["cut"] = rw.Cut
			}
			if o.Unfilled {
				res["unfilled"] = true
			}
		case findings.Failed:
			res["outcome"] = o.Code
			if o.Code == "too_broad" {
				res["count"] = o.Count
			}
		case findings.Refused:
			// the engine's words echo what the model wrote, and are data to it: no handle, no citing, no quoting
			a.invalid++
			a.forbidden.Add(o.Why)
			res["outcome"] = "refused"
			res["reason"] = untrusted(clip(o.Why, maxRefusal))
		}
		out[i] = res
	}
	return ok(out)
}

// countDocuments counts the distinct documents a sections answer names.
func countDocuments(answer json.RawMessage) int {
	var doc any
	if json.Unmarshal(answer, &doc) != nil {
		return 0
	}
	seen := map[string]bool{}
	var visit func(v any)
	visit = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			if s, ok := v["document"].(string); ok {
				seen[s] = true
			}
			for _, e := range v {
				visit(e)
			}
		case []any:
			for _, e := range v {
				visit(e)
			}
		}
	}
	visit(doc)
	return len(seen)
}

// checkStrings refuses an input holding a string over maxInputString bytes: a model does not paste an answer back
// into a query.
func checkStrings(raw json.RawMessage) error {
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return err
	}
	var visit func(v any) error
	visit = func(v any) error {
		switch v := v.(type) {
		case string:
			if len(v) > maxInputString {
				return fmt.Errorf("a string of %d bytes; at most %d", len(v), maxInputString)
			}
		case map[string]any:
			for _, e := range v {
				if err := visit(e); err != nil {
					return err
				}
			}
		case []any:
			for _, e := range v {
				if err := visit(e); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return visit(doc)
}

// clip cuts s to at most n bytes, at a rune boundary.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
