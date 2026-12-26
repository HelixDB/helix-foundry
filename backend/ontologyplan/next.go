package ontologyplan

import (
	"errors"
	"fmt"
	"slices"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Wanted is what a scoped step wanted of other subgraphs and could not
// write itself (contract 4.49.0 turn_result.json `scoped.wanted`): types
// another subgraph should export, and subgraphs its own should use. Its
// JSON is the engine's.
type Wanted struct {
	Exports []WantedExport `json:"exports,omitempty"`
	Uses    []string       `json:"uses,omitempty"`
}

// WantedExport is a type a step wanted another subgraph to export.
type WantedExport struct {
	Subgraph string `json:"subgraph"`
	Type     string `json:"type"`
}

// empty reports whether w wants nothing.
func (w *Wanted) empty() bool { return w == nil || len(w.Exports)+len(w.Uses) == 0 }

// StepView is a plan step as Next reads it: its generation, its place in
// the plan, how it ended, and what the caller read of the version it made.
type StepView struct {
	GenerationID string
	Entry        int
	Mode         model.PlanStepMode
	Status       model.OntologyGenerationStatus
	// Finished is a succeeded step whose version's draft is done; a
	// succeeded one that stopped early at its caps is not.
	Finished bool
	// Wanted is what the step wanted of other subgraphs; nil for nothing.
	Wanted *Wanted
	// Acknowledged is a step whose hold a Continue cleared (the plan's
	// Acknowledged holds its generation id).
	Acknowledged bool
	// Error is a failed step's.
	Error          string
	SpentUSDMicros int64
}

// NewStepView is the view of a plan step's generation (one whose
// Input.Plan is set), given what the caller read of its version (finished,
// wanted) and the plan's Acknowledged. A wanted that wants nothing is nil.
func NewStepView(gen *model.OntologyGeneration, finished bool, wanted *Wanted, acknowledged []string) (StepView, error) {
	if gen.Input.Plan == nil {
		return StepView{}, fmt.Errorf("generation %s is no plan step", gen.ID)
	}
	if wanted.empty() {
		wanted = nil
	}
	view := StepView{
		GenerationID: gen.ID, Entry: gen.Input.Plan.Entry, Mode: gen.Input.Plan.Mode, Status: gen.Status,
		Finished: finished, Wanted: wanted, Acknowledged: slices.Contains(acknowledged, gen.ID), SpentUSDMicros: gen.SpentUSDMicros,
	}
	if gen.Error != nil {
		view.Error = *gen.Error
	}
	return view, nil
}

// RunState is what Next reads of a running plan besides its steps: a pause
// asked for, the review after the first entry, and the ceiling on its
// spend (OntologyPlan.MaxUSDMicros, set at confirm).
type RunState struct {
	PauseRequested   bool
	ReviewAfterFirst bool
	CeilingUSDMicros int64
}

// Action is what a running plan does next: Wait, Hold, Enqueue or Done,
// nothing else, as the unexported method seals it.
type Action interface{ isAction() }

// Wait is a step still live (queued, running or waiting for answers): the
// sweep does nothing until it ends.
type Wait struct{}

// Hold is the plan waiting for a person, as model.PlanHold stores it.
type Hold model.PlanHold

// Enqueue is the next step to queue: its entry, its mode, and whether the
// hourly cap counts it (the run's first step only). The caller checks the
// driver and the step's input before it queues it.
type Enqueue struct {
	Entry   int
	Mode    model.PlanStepMode
	Counted bool
}

// Done is every entry drafted: the plan is done.
type Done struct{}

func (Wait) isAction()    {}
func (Hold) isAction()    {}
func (Enqueue) isAction() {}
func (Done) isAction()    {}

// ErrStepEntry is a step naming an entry the plan doesn't have, which only
// a store that broke its invariant writes; Next holds the plan with it.
var ErrStepEntry = errors.New("internal: a step of this plan names an entry the plan doesn't have")

// Next is what a running plan does next, from its plan, its steps (oldest
// first) and run; the first rule that matches wins:
//
//  1. a step queued, running or waiting for answers: Wait;
//  2. the last step failed or was cancelled: Hold failed, with its error;
//  3. the last step (not an exports revision) succeeded but stopped early:
//     Hold capped;
//  4. the last step wanted exports or uses, isn't acknowledged, and no
//     exports revision has run for its entry (one apply an entry): Hold
//     exports_wanted;
//  5. the last step is a succeeded exports revision: Enqueue a redraft of
//     its entry, uncounted;
//  6. the last step finished entry 0, the run reviews after the first
//     entry, it isn't acknowledged, and another entry follows: Hold review;
//  7. every entry has a finished step: Done;
//  8. a pause was asked for: Hold paused;
//  9. the steps have spent something and reached the ceiling: Hold
//     ceiling (a model that costs nothing never holds, whatever the
//     ceiling; a step may pass it by up to its own spend);
//  10. Enqueue the first entry without a finished step, in its mode,
//     counted when the plan has no step yet.
//
// A step naming an entry the plan doesn't have holds the plan failed on
// entry 0 with ErrStepEntry. A hold names the entry it is about: the last step's, or
// the next entry's for paused and ceiling.
//
//	Next(plan /* core, sales */, nil, RunState{ReviewAfterFirst: true, CeilingUSDMicros: 1_000_000})
//	// Enqueue{Entry: 0, Mode: draft, Counted: true}
func Next(plan model.DraftPlan, steps []StepView, run RunState) Action {
	if slices.ContainsFunc(steps, func(s StepView) bool {
		return s.Status == model.OntologyGenerationQueued || s.Status == model.OntologyGenerationRunning ||
			s.Status == model.OntologyGenerationNeedsInput
	}) {
		return Wait{}
	}
	if i := slices.IndexFunc(steps, func(s StepView) bool { return s.Entry < 0 || s.Entry >= len(plan.Entries) }); i >= 0 {
		return Hold{Reason: model.HoldFailed, Entry: 0, Detail: ErrStepEntry.Error()}
	}
	finished := make([]bool, len(plan.Entries))
	var spent int64
	for _, s := range steps {
		finished[s.Entry] = finished[s.Entry] || (s.Status == model.OntologyGenerationSucceeded && s.Mode != model.PlanStepExports && s.Finished)
		spent += s.SpentUSDMicros
	}
	if len(steps) > 0 {
		last := steps[len(steps)-1]
		switch {
		case last.Status == model.OntologyGenerationFailed:
			return Hold{Reason: model.HoldFailed, Entry: last.Entry, Detail: model.HoldDetail(last.Error)}
		case last.Status == model.OntologyGenerationCancelled:
			return Hold{Reason: model.HoldFailed, Entry: last.Entry, Detail: "this step was cancelled"}
		case last.Mode == model.PlanStepExports:
			// A succeeded exports revision: redraft its entry over it.
			return Enqueue{Entry: last.Entry, Mode: model.PlanStepRedraft}
		case !last.Finished:
			return Hold{Reason: model.HoldCapped, Entry: last.Entry}
		case !last.Wanted.empty() && !last.Acknowledged && !slices.ContainsFunc(steps, func(s StepView) bool {
			return s.Entry == last.Entry && s.Mode == model.PlanStepExports
		}):
			return Hold{Reason: model.HoldExportsWanted, Entry: last.Entry}
		case last.Entry == 0 && run.ReviewAfterFirst && !last.Acknowledged && len(plan.Entries) > 1:
			return Hold{Reason: model.HoldReview, Entry: 0}
		}
	}
	next := slices.Index(finished, false)
	switch {
	case next < 0:
		return Done{}
	case run.PauseRequested:
		return Hold{Reason: model.HoldPaused, Entry: next}
	case spent > 0 && spent >= run.CeilingUSDMicros:
		return Hold{Reason: model.HoldCeiling, Entry: next}
	}
	mode := model.PlanStepDraft
	if plan.Entries[next].Mode == model.PlanEntryRedraft {
		mode = model.PlanStepRedraft
	}
	return Enqueue{Entry: next, Mode: mode, Counted: len(steps) == 0}
}
