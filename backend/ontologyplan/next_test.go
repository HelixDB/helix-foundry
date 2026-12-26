package ontologyplan

import (
	"reflect"
	"testing"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

func TestNext(t *testing.T) {
	plan := model.DraftPlan{Entries: []model.PlanEntry{
		draft("core", nil, tbl("a")), draft("sales", []string{"core"}, tbl("b")), redraft("hr", nil, tbl("c")),
	}}
	one := model.DraftPlan{Entries: []model.PlanEntry{redraft("core", nil, tbl("a"))}}
	run := RunState{ReviewAfterFirst: true, CeilingUSDMicros: 1_000_000}
	noReview := RunState{CeilingUSDMicros: 1_000_000}
	step := func(entry int, mode model.PlanStepMode, status model.OntologyGenerationStatus) StepView {
		return StepView{GenerationID: "gen", Entry: entry, Mode: mode, Status: status, Finished: status == model.OntologyGenerationSucceeded,
			SpentUSDMicros: 100}
	}
	done := func(entry int) StepView { return step(entry, model.PlanStepDraft, model.OntologyGenerationSucceeded) }
	with := func(s StepView, change func(*StepView)) StepView { change(&s); return s }
	wanted := &Wanted{Exports: []WantedExport{{Subgraph: "core", Type: "Address"}}}
	ack := func(s *StepView) { s.Acknowledged = true }
	for _, tc := range []struct {
		name  string
		plan  model.DraftPlan
		steps []StepView
		run   RunState
		want  Action
	}{
		{"no step: the first, counted", plan, nil, run, Enqueue{Entry: 0, Mode: model.PlanStepDraft, Counted: true}},
		{"a redraft entry first", one, nil, run, Enqueue{Entry: 0, Mode: model.PlanStepRedraft, Counted: true}},
		{"queued", plan, []StepView{step(0, model.PlanStepDraft, model.OntologyGenerationQueued)}, run, Wait{}},
		{"running", plan, []StepView{step(0, model.PlanStepDraft, model.OntologyGenerationRunning)}, run, Wait{}},
		{"waiting for answers", plan, []StepView{step(0, model.PlanStepDraft, model.OntologyGenerationNeedsInput)}, run, Wait{}},
		{"a live step past a failed one", plan, []StepView{step(0, model.PlanStepDraft, model.OntologyGenerationFailed),
			step(0, model.PlanStepDraft, model.OntologyGenerationRunning)}, run, Wait{}},
		{"failed, with its error", plan, []StepView{done(0), with(step(1, model.PlanStepDraft, model.OntologyGenerationFailed),
			func(s *StepView) { s.Error = "the agent refused the scope" })}, run,
			Hold{Reason: model.HoldFailed, Entry: 1, Detail: "the agent refused the scope"}},
		{"cancelled", plan, []StepView{step(0, model.PlanStepDraft, model.OntologyGenerationCancelled)}, run,
			Hold{Reason: model.HoldFailed, Entry: 0, Detail: "this step was cancelled"}},
		{"a failed exports revision", plan, []StepView{with(done(0), ack), step(0, model.PlanStepExports, model.OntologyGenerationFailed)}, run,
			Hold{Reason: model.HoldFailed, Entry: 0}},
		{"capped", plan, []StepView{with(done(0), func(s *StepView) { s.Finished = false })}, run, Hold{Reason: model.HoldCapped, Entry: 0}},
		{"a capped continue", plan, []StepView{with(done(0), func(s *StepView) { s.Finished = false }),
			with(step(0, model.PlanStepContinue, model.OntologyGenerationSucceeded), func(s *StepView) { s.Finished = false })}, run,
			Hold{Reason: model.HoldCapped, Entry: 0}},
		{"capped before wanted", plan, []StepView{with(done(0), func(s *StepView) { s.Finished, s.Wanted = false, wanted })}, run,
			Hold{Reason: model.HoldCapped, Entry: 0}},
		{"a continue that finished: review", plan, []StepView{with(done(0), func(s *StepView) { s.Finished = false }),
			step(0, model.PlanStepContinue, model.OntologyGenerationSucceeded)}, run, Hold{Reason: model.HoldReview, Entry: 0}},
		{"wanted", plan, []StepView{with(done(0), func(s *StepView) { s.Wanted = wanted })}, run, Hold{Reason: model.HoldExportsWanted, Entry: 0}},
		{"wanted uses", plan, []StepView{done(0), with(done(1), func(s *StepView) { s.Wanted = &Wanted{Uses: []string{"hr"}} })}, run,
			Hold{Reason: model.HoldExportsWanted, Entry: 1}},
		{"wanted nothing", plan, []StepView{with(done(0), func(s *StepView) { s.Wanted = &Wanted{} })}, run, Hold{Reason: model.HoldReview, Entry: 0}},
		{"wanted, skipped", plan, []StepView{with(done(0), func(s *StepView) { s.Wanted, s.Acknowledged = wanted, true })}, run,
			Enqueue{Entry: 1, Mode: model.PlanStepDraft}},
		{"wanted, applied: redraft", plan, []StepView{with(done(0), func(s *StepView) { s.Wanted = wanted }),
			step(0, model.PlanStepExports, model.OntologyGenerationSucceeded)}, run, Enqueue{Entry: 0, Mode: model.PlanStepRedraft}},
		{"an exports revision unfinished is no cap", plan, []StepView{with(done(0), func(s *StepView) { s.Wanted = wanted }),
			with(step(0, model.PlanStepExports, model.OntologyGenerationSucceeded), func(s *StepView) { s.Finished = false })}, run,
			Enqueue{Entry: 0, Mode: model.PlanStepRedraft}},
		{"wanted again after an apply: one apply an entry", plan, []StepView{with(done(0), func(s *StepView) { s.Wanted = wanted }),
			step(0, model.PlanStepExports, model.OntologyGenerationSucceeded),
			with(step(0, model.PlanStepRedraft, model.OntologyGenerationSucceeded), func(s *StepView) { s.Wanted = wanted })}, run,
			Hold{Reason: model.HoldReview, Entry: 0}},
		{"review", plan, []StepView{done(0)}, run, Hold{Reason: model.HoldReview, Entry: 0}},
		{"review acknowledged", plan, []StepView{with(done(0), ack)}, run, Enqueue{Entry: 1, Mode: model.PlanStepDraft}},
		{"no review asked", plan, []StepView{done(0)}, noReview, Enqueue{Entry: 1, Mode: model.PlanStepDraft}},
		{"no review of a lone entry", one, []StepView{step(0, model.PlanStepRedraft, model.OntologyGenerationSucceeded)}, run, Done{}},
		{"no review after a later entry", plan, []StepView{with(done(0), ack), done(1)}, run, Enqueue{Entry: 2, Mode: model.PlanStepRedraft}},
		{"done", plan, []StepView{with(done(0), ack), done(1), step(2, model.PlanStepRedraft, model.OntologyGenerationSucceeded)}, run, Done{}},
		{"done wins over a pause", plan, []StepView{with(done(0), ack), done(1), done(2)},
			RunState{PauseRequested: true, CeilingUSDMicros: 1}, Done{}},
		{"done wins over the ceiling", one, []StepView{with(done(0), func(s *StepView) { s.SpentUSDMicros = 5_000_000 })}, run, Done{}},
		{"paused", plan, []StepView{with(done(0), ack)}, RunState{PauseRequested: true, ReviewAfterFirst: true, CeilingUSDMicros: 1_000_000},
			Hold{Reason: model.HoldPaused, Entry: 1}},
		{"review before a pause", plan, []StepView{done(0)}, RunState{PauseRequested: true, ReviewAfterFirst: true, CeilingUSDMicros: 1_000_000},
			Hold{Reason: model.HoldReview, Entry: 0}},
		{"paused before it starts", plan, nil, RunState{PauseRequested: true, CeilingUSDMicros: 1}, Hold{Reason: model.HoldPaused, Entry: 0}},
		{"the ceiling, summed over steps and attempts", plan, []StepView{
			with(step(0, model.PlanStepDraft, model.OntologyGenerationFailed), func(s *StepView) { s.SpentUSDMicros = 600_000 }),
			with(done(0), func(s *StepView) { s.SpentUSDMicros, s.Acknowledged = 400_000, true })}, run, Hold{Reason: model.HoldCeiling, Entry: 1}},
		{"under the ceiling", plan, []StepView{with(done(0), func(s *StepView) { s.SpentUSDMicros, s.Acknowledged = 999_999, true })}, run,
			Enqueue{Entry: 1, Mode: model.PlanStepDraft}},
		{"a free model passes a zero ceiling", plan, []StepView{with(done(0), func(s *StepView) { s.SpentUSDMicros, s.Acknowledged = 0, true })},
			RunState{ReviewAfterFirst: true}, Enqueue{Entry: 1, Mode: model.PlanStepDraft}},
		{"a zero ceiling holds once anything is spent", plan, []StepView{with(done(0), ack)}, RunState{}, Hold{Reason: model.HoldCeiling, Entry: 1}},
		// A failed step that a Continue re-queued and that then finished: the
		// entry is finished, and the earlier failure is no hold.
		{"a retried entry finished", plan, []StepView{step(0, model.PlanStepDraft, model.OntologyGenerationFailed), with(done(0), ack)}, run,
			Enqueue{Entry: 1, Mode: model.PlanStepDraft}},
		{"an entry with only an exports step is not finished", plan, []StepView{with(done(0), ack),
			with(step(1, model.PlanStepExports, model.OntologyGenerationSucceeded), func(s *StepView) { s.SpentUSDMicros = 0 })}, run,
			Enqueue{Entry: 1, Mode: model.PlanStepRedraft}},
		{"a step past the plan's entries", plan, []StepView{done(3)}, run, Hold{Reason: model.HoldFailed, Entry: 0, Detail: ErrStepEntry.Error()}},
		{"a step before entry 0", plan, []StepView{done(-1)}, run, Hold{Reason: model.HoldFailed, Entry: 0, Detail: ErrStepEntry.Error()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Next(tc.plan, tc.steps, tc.run); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Next = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestNextCutsAFailedStepsError(t *testing.T) {
	long := make([]byte, 3000)
	for i := range long {
		long[i] = 'x'
	}
	got := Next(model.DraftPlan{Entries: []model.PlanEntry{draft("core", nil, tbl("a"))}},
		[]StepView{{Entry: 0, Mode: model.PlanStepDraft, Status: model.OntologyGenerationFailed, Error: string(long)}}, RunState{})
	hold, ok := got.(Hold)
	if !ok || model.PlanHold(hold).Check() != nil {
		t.Fatalf("Next = %#v, want a hold that can be stored", got)
	}
}

func TestNewStepView(t *testing.T) {
	failure := "the plan moved on before this step finished"
	gen := &model.OntologyGeneration{ID: "gen_1", Status: model.OntologyGenerationFailed, Error: &failure, SpentUSDMicros: 42,
		Input: model.OntologyGenerationInput{Plan: &model.OntologyPlanStep{PlanID: "plan_1", Entry: 2, Mode: model.PlanStepRedraft}}}
	view, err := NewStepView(gen, false, &Wanted{}, []string{"gen_0", "gen_1"})
	if err != nil {
		t.Fatal(err)
	}
	want := StepView{GenerationID: "gen_1", Entry: 2, Mode: model.PlanStepRedraft, Status: model.OntologyGenerationFailed,
		Acknowledged: true, Error: failure, SpentUSDMicros: 42}
	if !reflect.DeepEqual(view, want) {
		t.Fatalf("NewStepView = %+v, want %+v", view, want)
	}
	wanted := &Wanted{Uses: []string{"core"}}
	gen.Status, gen.Error = model.OntologyGenerationSucceeded, nil
	view, _ = NewStepView(gen, true, wanted, nil)
	if !view.Finished || view.Wanted != wanted || view.Acknowledged || view.Error != "" {
		t.Fatalf("NewStepView = %+v", view)
	}
	if _, err := NewStepView(&model.OntologyGeneration{ID: "gen_2"}, true, nil, nil); err == nil {
		t.Fatal("a generation that is no plan step has a view")
	}
}
