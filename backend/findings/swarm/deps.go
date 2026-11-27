// Package swarm is the model half of decision discovery: a lens agent loop that proposes candidate
// findings, a model refuter that may only challenge them, and the weekly hunter that proposes typed
// criteria variants and registers hypotheses. Everything the models touch is reached through the small
// interfaces below, so the worker wires the real foundry-read client, the store and the gate, and tests wire
// fakes and a scripted model.
//
// Nothing a model writes becomes a number, a noun or an entity name of a published finding. A model picks
// handles to recorded reads (r1, r2 …), pointers into their answers, named thresholds and enums; code
// resolves, evaluates and renders them (parse.go), and the gate checks the result like any other candidate.
// A model never publishes alone and never drops, demotes or orders a detector finding or a lead: a
// refutation counts only when code verifies it, and hunters publish no leads.
//
// The worker's entry points are RunSwarm (phase D), RunHunter and RefuteLeads (phase H); Allowed decides
// whether a resolved AI setting may be asked at all.
package swarm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/ai"
	"github.com/helixdb/helix-foundry/backend/findings"
)

// Reader runs recorded Reads on the background lane of the run's load at the run's asked_at: the worker's
// foundry-read client. Every call is one `FoundryRead.Read` of 1 to MaxItems items.
type Reader interface {
	// Read answers items in order. A read the engine failed (too_broad, budget, a missing prop) is a
	// findings.Failed outcome, never an error; one the engine refused as malformed is a findings.Refused outcome
	// (the reader finds which item of the call it was); an error is the call itself failing, a *ReadError.
	Read(ctx context.Context, items []json.RawMessage) (Reply, error)
}

// MaxItems is the most items one Read call carries (§6).
const MaxItems = 5

// Reply is what a Read call answered.
type Reply struct {
	// Stamp is the load the items were read on and the day they were asked.
	Stamp findings.Stamp
	// Outcomes is one per item.
	Outcomes []findings.Outcome
	// Overlapped says a write to the load (an Extract, Apply or Resend) overlapped the call: its answers
	// are refused.
	Overlapped bool
}

// ReadFailure is why a Read call failed, a closed set.
type ReadFailure string

const (
	// ReadPaused: the database is starting, its queries are paused or it is disabled.
	ReadPaused ReadFailure = "paused"
	// ReadBusy: the database holds a boost, which background work defers to.
	ReadBusy ReadFailure = "busy"
	// ReadThrottled: the gateway refused. ReadContended: no background read permit was free in time.
	ReadThrottled ReadFailure = "throttled"
	ReadContended ReadFailure = "contended"
	// ReadInvalid: a read the code wrote was refused as malformed, a bug (one a model wrote is a findings.Refused).
	ReadInvalid ReadFailure = "invalid"
	// ReadUnavailable is anything else: the load is gone, the transport failed.
	ReadUnavailable ReadFailure = "unavailable"
)

// ReadError is a Read call that failed. It ends the run's model work cleanly: nothing is published from it,
// and the spend of calls made is settled.
type ReadError struct {
	Why ReadFailure
	Err error
}

func (e *ReadError) Error() string { return fmt.Sprintf("read %s: %v", e.Why, e.Err) }
func (e *ReadError) Unwrap() error { return e.Err }

// Gate is the verify gate bound to the run: findings.Gate with the run's reads and baselines.
type Gate interface {
	// Verify gates c with the tokens of every string the model was shown as the run's Forbidden. A
	// candidate whose reads moved, whose numbers or text are untied, or that a refutation code verified,
	// comes back Rejected.
	Verify(c findings.Candidate, forbidden findings.Forbidden) findings.Verdict
}

// GateFunc is a Gate of one function.
type GateFunc func(c findings.Candidate, forbidden findings.Forbidden) findings.Verdict

// Verify calls f.
func (f GateFunc) Verify(c findings.Candidate, forbidden findings.Forbidden) findings.Verdict {
	return f(c, forbidden)
}

// Notebook is the ontology's hypothesis notebook, in the store.
type Notebook interface {
	// Entries are the goal's hypotheses, as the prompt shows them (≤ 20, newest first); nil goal means the
	// ontology-wide ones.
	Entries(ctx context.Context, goal *findings.GoalID) ([]Entry, error)
	// Register stores h (findings.Notebook.Register rules: ErrDismissed, ErrExists, ErrFull and
	// ErrUnpowered come back as they are).
	Register(ctx context.Context, h findings.Hypothesis) error
}

// Entry is one notebook line a prompt shows. Every field came from MySQL and reaches a model wrapped as
// untrusted.
type Entry struct {
	// State is watching, emerging or dropped (a dead end).
	State string
	// Words is the hypothesis rendered as one sentence.
	Words string
	// Held, Failed and New are its looks and its out-of-sample points.
	Held, Failed, New int
}

// DryRunner dry-runs a criteria variant with H1's screen on the variant's seed: how many subjects the
// changed criteria find that the confirmed ones do not, and up to five named samples. It reads on the
// background lane like the criteria pass and counts nothing against the model's allowance.
type DryRunner interface {
	DryRun(ctx context.Context, goal findings.GoalID, variant findings.Criteria) (findings.DryRun, error)
}

// Serializer admits one model call at a time per workspace: Ask's and Founder's calls queue in the same
// process for the same provider.
type Serializer interface {
	// Enter waits for the turn, or for ctx to end.
	Enter(ctx context.Context) (leave func(), err error)
}

// Scene is what every entry point knows of the run it is part of: the load's version, its goals and the
// day. It is read, never changed.
type Scene struct {
	Stamp findings.Stamp
	// Tests is the run's test count (findings.Run.Tests): the family-wise constants move with it.
	Tests int
	// Schema is the version's types, props and fills; Plan is the engine's catalogue (preds, fills).
	Schema findings.Schema
	Plan   findings.Plan
	Names  findings.Names
	// Syncs is the day each source last synced (a source with no entry never has).
	Syncs map[string]findings.Day
	// Goals are the active goals, by id.
	Goals map[findings.GoalID]findings.Goal
	Now   time.Time
	// PromptVersion and Model name the prompts and the ask model on every candidate (audit).
	PromptVersion string
	Model         string
}

// Env is everything an entry point needs besides its own input.
type Env struct {
	// Ask is the lens agents' and the hunter's model (ai.RoleAsk); Verify the refuters' (ai.RoleVerify).
	Ask, Verify llm.Binding
	Reader      Reader
	Ledger      Ledger
	Notebook    Notebook
	Gate        Gate
	// Serial is optional; nil admits every call at once.
	Serial Serializer
	// Dry is the hunter's only.
	Dry   DryRunner
	Scene Scene
	// Caps overrides the caps of §12 (zero fields keep them).
	Caps Caps
}

// Caps are the allowances of one run, in micros.
type Caps struct{ Run, Agent, Refuter, Hunter, LeadRefuter int64 }

func (e Env) caps() Caps {
	c := e.Caps
	for _, f := range []struct {
		got *int64
		def int64
	}{{&c.Run, RunCap}, {&c.Agent, AgentCap}, {&c.Refuter, RefuterCap}, {&c.Hunter, HunterCap}, {&c.LeadRefuter, LeadRefuterCap}} {
		if *f.got == 0 {
			*f.got = f.def
		}
	}
	return c
}

// Excluded is why a setting is not asked to find decisions: a closed set. The worker's phase D reads it from
// Allowed and shows it on the page.
type Excluded string

const (
	// ExcludedAssistant: the setting's Assistant tool check failed, so its model cannot call tools.
	ExcludedAssistant Excluded = "the model does not take tool calls"
	// ExcludedOllama: Ollama's calls are the engine sidecar's, outside this process's gate, so a person's
	// question could not stay ahead of a minutes-long call.
	ExcludedOllama Excluded = "Ollama serves one call at a time, which would hold a person's question"
	// ExcludedSlots: an OpenAI-compatible server taking two calls or fewer at once.
	ExcludedSlots Excluded = "the server takes two calls or fewer at a time"
)

func (e Excluded) Error() string { return string(e) }

// Allowed reports whether the swarm and the hunter may call the setting: nil, or an Excluded. Review advice
// excludes the same servers (review_advice.go), one slot narrower.
//
//	err := swarm.Allowed(resolved)
//	var ex swarm.Excluded
//	if errors.As(err, &ex) { /* skip phase D: "agent: paused", with ex as the reason */ }
func Allowed(r ai.Resolved) error {
	switch p := r.Settings.Provider.(type) {
	case ai.Ollama:
		return ExcludedOllama
	case ai.Compatible:
		if p.MaxCallsInFlight <= 2 {
			return ExcludedSlots
		}
	}
	if !r.Report.Assistant.Runs() {
		return ExcludedAssistant
	}
	return nil
}

// End is why a run's model work stopped, a closed set.
type End string

const (
	// EndDone: every agent finished (or none was due).
	EndDone End = "done"
	// EndStarved: a cap ran out; Result.Starve names the part and the cap, and only model work stopped.
	EndStarved End = "starved"
	// EndReads: a Read call failed (a paused database, a boost, a throttle): nothing more is read.
	EndReads End = "reads"
	// EndStale: the load changed under the run, so the answers read are refused.
	EndStale End = "stale"
	// EndCanceled: the context ended.
	EndCanceled End = "canceled"
)

// Part is the piece of work a cap stopped, for coverage.
type Part string

const (
	PartAgent       Part = "agent"
	PartRefuter     Part = "refuter"
	PartHunter      Part = "hunter"
	PartLeadRefuter Part = "lead_refuter"
)

// Starve names what ran out of allowance: the part of the swarm and the cap.
type Starve struct {
	Part Part
	Cap  Cap
}

func (s Starve) String() string { return string(s.Part) + ": " + string(s.Cap) + " cap" }

// ErrNoModel is an entry point called without the model, reader, ledger or gate it needs: phase D skips it when
// no AI provider is usable, and never calls it.
var ErrNoModel = errors.New("swarm: no model binding")
