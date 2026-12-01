package foundryfindingsworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/ai"
	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/findings/swarm"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// ModelHalf is the Swarm over backend/findings/swarm: the lens agents and their refuter, the hunter and the lead refuter,
// on the models the workspace's provider gives each role. The worker owns when they run and what they may spend; this
// only translates what the worker holds into what the swarm asks for, and what the swarm made back.
type ModelHalf struct {
	catalog *ai.Catalog
	// models binds a role's model to the provider; llm.NewFor, which tests replace with a scripted one.
	models func(ai.Resolved, *ai.Catalog, ai.Role) (llm.Binding, error)
}

// NewSwarm is the model half on the agent contract's price catalog.
func NewSwarm() (Swarm, error) {
	catalog, err := ai.VendoredCatalog()
	if err != nil {
		return nil, fmt.Errorf("the model catalog: %w", err)
	}
	return &ModelHalf{catalog: catalog, models: llm.NewFor}, nil
}

// Allowed says whether the provider may be asked at all (swarm.Allowed).
func (m *ModelHalf) Allowed(r ai.Resolved) error { return swarm.Allowed(r) }

// bind is the swarm's environment for a run: its models, and the worker's reads, spend, notebook, gate and dry run.
func (m *ModelHalf) bind(e Env, hunter bool) (swarm.Env, error) {
	ask, err := m.models(e.Resolved, m.catalog, ai.RoleAsk)
	if err != nil {
		return swarm.Env{}, fmt.Errorf("the ask model: %w", err)
	}
	verify, err := m.models(e.Resolved, m.catalog, ai.RoleVerify)
	if err != nil {
		return swarm.Env{}, fmt.Errorf("the verify model: %w", err)
	}
	modelName := ""
	for _, rm := range e.Resolved.Settings.Models.Each() {
		if rm.Role == ai.RoleAsk {
			modelName = rm.Model.Name
		}
	}
	env := swarm.Env{
		Ask: ask, Verify: verify, Reader: swarmReader{r: e.Reader, stamp: e.Scene.Stamp}, Ledger: swarmLedger{e.Ledger}, Notebook: swarmNotebook{e.Notebook},
		Gate: swarm.GateFunc(e.Gate.Verify),
		Scene: swarm.Scene{
			Stamp: e.Scene.Stamp, Tests: e.Scene.Tests, Schema: e.Scene.Schema, Plan: e.Scene.Plan, Names: e.Scene.Names, Syncs: e.Scene.Syncs,
			Goals: e.Scene.Goals, Now: e.Scene.Now, PromptVersion: swarm.PromptVersion, Model: modelName,
		},
	}
	if hunter {
		env.Dry = swarmDry{e.Dry}
	}
	return env, nil
}

// Run is phase D.
func (m *ModelHalf) Run(ctx context.Context, e Env, in RunIn) (RunOut, error) {
	env, err := m.bind(e, false)
	if err != nil {
		return RunOut{}, err
	}
	scored := make([]swarm.Scored, len(in.Scored))
	for i, s := range in.Scored {
		scored[i] = swarm.Scored{Signal: s.Signal, Novelty: s.Verdict.Scores.Novelty}
	}
	res, err := swarm.RunSwarm(ctx, env, swarm.Input{Signals: scored})
	if err != nil {
		return RunOut{}, err
	}
	if err := readStop(res.ReadErr); err != nil {
		return RunOut{}, err
	}
	out := RunOut{USDMicros: res.Spent, Lenses: len(res.Agents), End: string(res.End)}
	for _, a := range res.Agents {
		out.Invalid += a.Invalid
		out.Ended = append(out.Ended, LensEnd{Lens: a.Lens, Stop: string(a.Stop), Calls: a.Calls, Reads: a.Reads, Invalid: a.Invalid, FlipReads: a.FlipReads, Refused: a.Refused, Refusal: a.Refusal})
	}
	if res.Starve != nil {
		out.Starved = res.Starve.String()
	}
	for i, p := range res.Proposals {
		cand := candidateRow(p, i, env.Scene.Model)
		if v, ok := p.Verdict.(findings.Verified); ok {
			out.Verified = append(out.Verified, v)
		}
		out.Candidates = append(out.Candidates, cand)
		out.Invalid += p.Refuter.Invalid
	}
	return out, nil
}

// candidateRow is a proposal's stored row. A verified decision whose family or words code took from the explains
// behind its claims says what it took, so a person reading the row can see why they differ from what the model wrote.
func candidateRow(p swarm.Proposal, seq int, modelName string) model.FoundryFindingsCandidate {
	cand := model.FoundryFindingsCandidate{Lens: p.Lens, Seq: uint32(seq), USDMicros: p.Refuter.Spent, PromptVersion: swarm.PromptVersion, Model: modelName}
	switch v := p.Verdict.(type) {
	case findings.Verified:
		cand.Verdict = "verified"
		body := map[string]any{"fingerprint": v.Fingerprint, "refuter": p.Refuter.Outcome}
		if p.Derived != nil {
			body["derived"] = p.Derived
		}
		cand.JSON = jsonOf(body)
	case findings.Rejected:
		cand.Verdict, cand.Reason = rejectionVerdict(v.Reason), string(v.Reason)
		cand.JSON = jsonOf(map[string]any{"reason": string(v.Reason), "detail": truncate(v.Detail, 300), "refuter": p.Refuter.Outcome})
	}
	return cand
}

// Hunt is the weekly hunter of one goal.
func (m *ModelHalf) Hunt(ctx context.Context, e Env, in HuntIn) (HuntOut, error) {
	env, err := m.bind(e, true)
	if err != nil {
		return HuntOut{}, err
	}
	hctx := swarm.HuntContext{
		Words: in.Words, Counts: in.Counts, Reached: in.Reached, Of: in.Of, SuccessCoverage: in.SuccessCoverage, MissPattern: in.MissPattern,
		Reach: in.Reach, Profile: in.Profile,
	}
	for _, c := range in.Categories {
		hctx.Categories = append(hctx.Categories, swarm.Category{Type: c.Type, Prop: c.Prop, Values: c.Values, More: c.More})
	}
	for _, v := range in.Variants {
		hctx.Variants = append(hctx.Variants, swarm.VariantNote{State: v.State, Why: v.Why, Words: v.Words})
	}
	for _, d := range in.Dismissed {
		hctx.Dismissed = append(hctx.Dismissed, swarm.DismissedLead{Reason: d.Reason, Match: d.Match})
	}
	entries, err := e.Notebook.Entries(ctx, &in.Goal.ID)
	if err != nil {
		return HuntOut{}, err
	}
	for _, en := range entries {
		x := swarm.Entry{State: en.State, Words: en.Words, Held: en.Held, Failed: en.Failed, New: en.New}
		if en.State == "dropped" {
			hctx.DeadEnds = append(hctx.DeadEnds, x)
		} else {
			hctx.Notebook = append(hctx.Notebook, x)
		}
	}
	res, err := swarm.RunHunter(ctx, env, swarm.HuntIn{Goal: in.Goal, Context: hctx, Pending: in.Pending, Dismissed: in.DismissedVariants})
	if err != nil {
		return HuntOut{}, err
	}
	if err := readStop(res.ReadErr); err != nil {
		return HuntOut{}, err
	}
	out := HuntOut{Registered: len(res.Registered), End: string(res.End), Ended: &HunterEnd{
		Stop: string(res.Stop), Done: string(res.Done), Calls: res.Calls, Reads: res.Reads, Tried: res.Tried, Refused: res.Refused, Refusal: res.Refusal,
		Requests: res.Requests, DryBudget: res.DryBudget, Prompt: res.Prompt}}
	for _, a := range res.Attempts {
		out.Ended.Attempts = append(out.Ended.Attempts, HunterAttempt{Kind: a.Kind, Outcome: a.Outcome, New: a.New, Detail: a.Detail})
	}
	if res.Starve != nil {
		out.Starved = res.Starve.String()
	}
	hunt := in.Goal.Kind.(findings.Hunt)
	for _, v := range res.Variants {
		doc, err := variantDoc(hunt, v, env.Scene.Names)
		if err != nil {
			continue // a delta that no longer applies to the criteria is not kept
		}
		out.Variants = append(out.Variants, StoredVariant{Fingerprint: v.Fingerprint, Doc: doc})
	}
	return out, nil
}

// variantDoc is a variant as the goal keeps it for the API to serve and a person to confirm: its change in words, what
// its dry run found, and the criteria as confirming it leaves them.
func variantDoc(h findings.Hunt, v findings.Variant, names findings.Names) (json.RawMessage, error) {
	criteria, err := v.Delta.Apply(h.Criteria)
	if err != nil {
		return nil, err
	}
	raw, err := criteria.JSON()
	if err != nil {
		return nil, err
	}
	type sample struct {
		Type string `json:"type"`
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	samples := make([]sample, 0, len(v.DryRun.Samples))
	for _, s := range v.DryRun.Samples {
		samples = append(samples, sample{Type: s.Type, ID: s.ID, Name: names.Entity(s.Type, s.ID)})
	}
	return json.Marshal(map[string]any{
		"fingerprint": v.Fingerprint, "base": v.Base, "why": string(v.Why), "words": segmentsJSON(findings.DeltaWords(h.Criteria, v.Delta, names)),
		"new": v.DryRun.New, "samples": samples, "criteria": json.RawMessage(raw), "state": map[string]any{"k": "pending"},
	})
}

// RefuteLeads is H3's lead refuter.
func (m *ModelHalf) RefuteLeads(ctx context.Context, e Env, in RefuteIn) (RefuteOut, error) {
	env, err := m.bind(e, false)
	if err != nil {
		return RefuteOut{}, err
	}
	leads := make([]findings.Candidate, len(in.Leads))
	for i, v := range in.Leads {
		leads[i] = v.Candidate
	}
	res, err := swarm.RefuteLeads(ctx, env, swarm.LeadRefuteIn{Leads: leads})
	if err != nil {
		return RefuteOut{}, err
	}
	if err := readStop(res.ReadErr); err != nil {
		return RefuteOut{}, err
	}
	out := RefuteOut{Challenged: map[string]findings.Refuted{}, Reads: res.Reads, End: string(res.End)}
	if res.Starve != nil {
		out.Starved = res.Starve.String()
	}
	for i, o := range res.Outcomes {
		if r, ok := o.(findings.Refuted); ok {
			out.Challenged[in.Leads[i].Fingerprint] = r
		}
	}
	return out, nil
}

// RefuteCandidate is the model refuter on one agent candidate.
func (m *ModelHalf) RefuteCandidate(ctx context.Context, e Env, in RefuteCandidateIn) (RefuteCandidateOut, error) {
	env, err := m.bind(e, false)
	if err != nil {
		return RefuteCandidateOut{}, err
	}
	res, err := swarm.RefuteCandidate(ctx, env, in.Candidate)
	if err != nil {
		return RefuteCandidateOut{}, err
	}
	if err := readStop(res.ReadErr); err != nil {
		return RefuteCandidateOut{}, err
	}
	return RefuteCandidateOut{Outcome: res.Outcome, Items: res.Items, End: string(res.End)}, nil
}

// readStop is the error a failed read of the swarm's makes of the run: a paused or busy database ends the whole run
// (as it does anywhere in it), any other failure only ends model work, which its End already says.
func readStop(re *swarm.ReadError) error {
	if re == nil {
		return nil
	}
	if re.Why == swarm.ReadPaused || re.Why == swarm.ReadBusy {
		return &ReadError{Why: ReadFailure(re.Why), Err: re.Err}
	}
	return nil
}

// swarmReader is the worker's Reader as the swarm reads it: failures in its own words, a load that moved as a write
// that overlapped the call (which ends the swarm's work as stale), and a call refused as malformed split to find the
// items at fault, which come back as findings.Refused with the refusal's words. foundry-read and the engine refuse the
// whole call and name no item, and what a model writes can be malformed where the code's own reads cannot, so the swarm
// tells the model of it and goes on.
type swarmReader struct {
	r Reader
	// stamp is the run's load, which a reply of refusals alone is made on: nothing was read.
	stamp findings.Stamp
}

// Read answers the items the contract refuses with its words, as the engine would a malformed item, and reads the rest.
func (s swarmReader) Read(ctx context.Context, items []json.RawMessage) (swarm.Reply, error) {
	var good []json.RawMessage
	refusal := make([]string, len(items))
	for i, it := range items {
		if _, err := ontologyagent.ParseReads("[" + string(it) + "]"); err != nil {
			refusal[i] = err.Error()
			continue
		}
		good = append(good, it)
	}
	if len(good) == len(items) {
		return s.read(ctx, items)
	}
	reply := swarm.Reply{Stamp: s.stamp}
	if len(good) > 0 {
		var err error
		if reply, err = s.read(ctx, good); err != nil {
			return swarm.Reply{}, err
		}
	}
	outcomes := make([]findings.Outcome, len(items))
	for i, why := range refusal {
		if why != "" {
			outcomes[i] = findings.Refused{Why: why}
			continue
		}
		outcomes[i], reply.Outcomes = reply.Outcomes[0], reply.Outcomes[1:]
	}
	reply.Outcomes = outcomes
	return reply, nil
}

func (s swarmReader) read(ctx context.Context, items []json.RawMessage) (swarm.Reply, error) {
	reply, err := s.r.Read(ctx, items)
	var re *ReadError
	switch {
	case errors.Is(err, ErrStale):
		return swarm.Reply{Overlapped: true}, nil
	case errors.As(err, &re) && re.Why == ReadInvalid:
		return s.refuse(ctx, items, re)
	case errors.As(err, &re):
		return swarm.Reply{}, swarmReadError(re)
	case err != nil:
		return swarm.Reply{}, &swarm.ReadError{Why: swarm.ReadUnavailable, Err: err}
	}
	return swarm.Reply{Stamp: reply.Stamp, Outcomes: reply.Outcomes, Overlapped: reply.Overlapped}, nil
}

// refuse finds the items a refused call is refused for by reading its halves, down to one item. Each refused call
// reaches no Helix request, so the search costs none.
func (s swarmReader) refuse(ctx context.Context, items []json.RawMessage, re *ReadError) (swarm.Reply, error) {
	if len(items) == 1 {
		return swarm.Reply{Stamp: s.stamp, Outcomes: []findings.Outcome{findings.Refused{Why: status.Convert(re.Err).Message()}}}, nil
	}
	first, err := s.read(ctx, items[:len(items)/2])
	if err != nil {
		return swarm.Reply{}, err
	}
	second, err := s.read(ctx, items[len(items)/2:])
	if err != nil {
		return swarm.Reply{}, err
	}
	stamp := first.Stamp
	if stamp == s.stamp {
		stamp = second.Stamp
	}
	return swarm.Reply{Stamp: stamp, Outcomes: append(first.Outcomes, second.Outcomes...), Overlapped: first.Overlapped || second.Overlapped}, nil
}

func swarmReadError(re *ReadError) *swarm.ReadError {
	why := swarm.ReadUnavailable
	switch re.Why {
	case ReadPaused:
		why = swarm.ReadPaused
	case ReadBusy:
		why = swarm.ReadBusy
	case ReadThrottled, ReadBudget: // the day's bound is a refusal to read more, as a throttle is
		why = swarm.ReadThrottled
	case ReadContended:
		why = swarm.ReadContended
	case ReadInvalid:
		why = swarm.ReadInvalid
	}
	return &swarm.ReadError{Why: why, Err: re.Err}
}

// swarmLedger is the worker's Ledger as the swarm spends from it.
type swarmLedger struct{ l Ledger }

func (s swarmLedger) Reserve(ctx context.Context, c swarm.Component, micros int64) (swarm.Reservation, error) {
	r, err := s.l.Reserve(ctx, model.FoundryFindingsComponent(c), micros)
	var ce *CapError
	if errors.As(err, &ce) {
		cap := swarm.CapMonth
		switch ce.Stop {
		case model.FoundryFindingsSpendHuntShare:
			cap = swarm.CapHuntShare
		case model.FoundryFindingsSpendHuntsDue:
			cap = swarm.CapHuntReserve
		}
		return nil, &swarm.CapError{Cap: cap}
	}
	if err != nil {
		return nil, err
	}
	return r, nil
}

// swarmNotebook is the worker's Notebook as the swarm reads and registers in it.
type swarmNotebook struct{ n Notebook }

func (s swarmNotebook) Entries(ctx context.Context, goal *findings.GoalID) ([]swarm.Entry, error) {
	es, err := s.n.Entries(ctx, goal)
	out := make([]swarm.Entry, len(es))
	for i, e := range es {
		out[i] = swarm.Entry{State: e.State, Words: e.Words, Held: e.Held, Failed: e.Failed, New: e.New}
	}
	return out, err
}

func (s swarmNotebook) Register(ctx context.Context, h findings.Hypothesis) error {
	return s.n.Register(ctx, h)
}

// swarmDry is the worker's dry run as the hunter calls it: a failed read in the swarm's words.
type swarmDry struct{ d DryRunner }

// Requests is the Helix requests the dry runs made, when the worker's runner counts them (swarm.RequestCounter).
func (s swarmDry) Requests() int {
	c, ok := s.d.(interface{ Requests() int })
	if !ok {
		return 0
	}
	return c.Requests()
}

func (s swarmDry) DryRun(ctx context.Context, goal findings.GoalID, variant findings.Criteria) (findings.DryRun, error) {
	dry, err := s.d.DryRun(ctx, goal, variant)
	var re *ReadError
	switch {
	case errors.Is(err, ErrStale):
		return dry, &swarm.ReadError{Why: swarm.ReadUnavailable, Err: err}
	case errors.As(err, &re):
		return dry, swarmReadError(re)
	}
	return dry, err
}
