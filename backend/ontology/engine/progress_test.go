package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"

	"github.com/helixdb/helix-foundry/backend/agent/agentquestion"
	"github.com/helixdb/helix-foundry/backend/ontology/engine/contracttest"
	agentv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/ontology_agent/v1"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// A turn's events move its progress: a tool call its phase and the tables
// read, a usage event a step and the spend so far.
func ExampleProgress() {
	p := NewProgress(Limits{MaxUSD: 10, MaxSteps: 200, MaxWallSecs: 2400}, []string{"src_a", "src_b"}, nil, 0)
	start := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	p.Start(start)
	for _, e := range []string{
		`{"event":"tool_call","name":"describe","args_summary":"src_a public.orders"}`,
		`{"event":"usage","usage":{"input":10,"cache_read":0,"cache_write":0,"output":5,"usd":0.75}}`,
		`{"event":"tool_call","name":"put_items","args_summary":"type.Order"}`,
	} {
		p.Event(json.RawMessage(e))
	}
	v := p.View(start.Add(90 * time.Second))
	fmt.Println(v.Phase, v.Steps, v.USD, v.TablesRead, v.Tables, v.ElapsedSecs, v.WrappingUp)
	// Output: writing 1 0.75 1 2 90 false
}

// A turn that ran out of time continues, its caps the generation's less
// what it spent; one at the spending cap doesn't.
func ExampleProgress_Continues() {
	p := NewProgress(Limits{MaxUSD: 10, MaxSteps: 200, MaxWallSecs: 2400}, nil, nil, 0)
	p.Event(json.RawMessage(`{"event":"usage","usage":{"input":1,"cache_read":0,"cache_write":0,"output":1,"usd":4}}`))
	stop := p.Stop(Usage{USD: 4})
	stopped := p.Stopped(time.Time{}, stop, 12, true)
	next := NewProgress(Limits{MaxUSD: 10, MaxSteps: 200, MaxWallSecs: 2400}, nil, stopped.Resume, stopped.Continues)
	fmt.Println(stop, p.Continues(time.Time{}, stop), p.Continues(time.Time{}, model.GenerationStopUSD), next.TurnLimits())
	// Output: wall true false {6 199 2400}
}

func TestProgress(t *testing.T) {
	limits := Limits{MaxUSD: 10, MaxSteps: 20, MaxWallSecs: 1000}
	usage := func(usd float64) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"event":"usage","usage":{"input":1,"cache_read":0,"cache_write":0,"output":1,"usd":%g}}`, usd))
	}
	start := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)

	// Every tool the agent calls names its phase; one it doesn't know
	// leaves the phase as it was, and a line that doesn't read is skipped.
	t.Run("phases", func(t *testing.T) {
		p := NewProgress(limits, nil, nil, 0)
		if p.View(start).Phase != model.GenerationPreparing {
			t.Fatal("a turn not started is preparing")
		}
		for tool, phase := range toolPhases {
			p.Event(json.RawMessage(`{"event":"tool_call","name":"` + tool + `","args_summary":""}`))
			if got := p.View(start).Phase; got != phase {
				t.Errorf("%s: phase %s, want %s", tool, got, phase)
			}
		}
		p.Event(json.RawMessage(`{"event":"tool_call","name":"dry_run","args_summary":""}`))
		p.Event(json.RawMessage(`{"event":"tool_call","name":"a_new_tool","args_summary":""}`))
		p.Event(json.RawMessage(`not json`))
		if got := p.View(start).Phase; got != model.GenerationDryRun {
			t.Fatalf("phase %s after an unknown tool, want dry_run", got)
		}
	})

	// A turn waits for the model from its start until a tool says more:
	// a model's answer without a known tool says nothing more, and a later
	// start never moves a turn back.
	t.Run("waits for the model", func(t *testing.T) {
		started := json.RawMessage(`{"event":"turn_started","contract_version":"4.40.0","model":{"provider":"ollama","name":"qwen3.5:4b"}}`)
		p := NewProgress(limits, nil, nil, 0)
		p.Event(started)
		if got := p.View(start).Phase; got != model.GenerationWaiting {
			t.Fatalf("phase %s once the turn started, want waiting", got)
		}
		p.Event(usage(0.1))
		p.Event(json.RawMessage(`{"event":"tool_call","name":"a_new_tool","args_summary":""}`))
		if got := p.View(start).Phase; got != model.GenerationWaiting {
			t.Fatalf("phase %s after an answer that says nothing, want waiting", got)
		}
		p.Event(json.RawMessage(`{"event":"tool_call","name":"list_sources","args_summary":""}`))
		p.Event(started)
		if got := p.View(start).Phase; got != model.GenerationReading {
			t.Fatalf("phase %s, want reading", got)
		}
	})

	// The last model call that failed is worded until the model answers:
	// from the attempt before, then each the agent warns of, by its class
	// and HTTP status alone; a usage (a call that succeeded) clears it, and
	// a stopped turn keeps it. A warning of no failure the contract names
	// changes nothing.
	t.Run("notes the last model call that failed", func(t *testing.T) {
		warn := func(text string) json.RawMessage {
			return json.RawMessage(`{"event":"warning","text":"` + text + `"}`)
		}
		p := NewProgress(limits, nil, nil, 0)
		p.Words(func(c FailedCall) string {
			if c.Failure == ModelContextTooLong {
				return ""
			}
			return fmt.Sprintf("%s %d", c.Failure, c.HTTPStatus)
		}, "the attempt before's")
		p.Start(start)
		for _, step := range []struct {
			event json.RawMessage
			want  string
		}{
			{nil, "the attempt before's"},
			{warn("the model call failed: unavailable (HTTP 500, api_error, request req_1)"), "unavailable 500"},
			{warn("the model call failed: tired (HTTP 500)"), "unavailable 500"},
			{warn("the wall-time cap passed during a model call"), "unavailable 500"},
			{warn("the model call failed: rate_limited (HTTP 4290)"), "rate_limited 0"},
			{usage(1), ""},
			{warn("the model call failed: timeout"), "timeout 0"},
			{warn("the model call failed: context_too_long (HTTP 400, invalid_request_error)"), ""},
			{warn("the model call failed: unavailable (transport error: connect)"), "unavailable 0"},
		} {
			if step.event != nil {
				p.Event(step.event)
			}
			if got := p.View(start).FailedCall; got != step.want {
				t.Fatalf("after %s: failed call %q, want %q", step.event, got, step.want)
			}
		}
		if got := p.Stopped(start, model.GenerationStopModel, 3, true).FailedCall; got != "unavailable 0" {
			t.Fatalf("a stopped turn's failed call = %q", got)
		}
		// Without words, a failed call is only counted.
		q := NewProgress(limits, nil, nil, 0)
		q.Event(warn("the model call failed: unavailable (HTTP 500)"))
		if v := q.View(start); v.FailedCall != "" || v.Steps != 1 {
			t.Fatalf("unworded = %+v", v)
		}
	})

	// Only tools that read a table count it, once, and only the
	// generation's own tables; a join counts both its sides; what the turns
	// before read carries over.
	t.Run("tables read", func(t *testing.T) {
		p := NewProgress(limits, []string{"src_a", "src_b", "src_c", "doc_1"}, &model.OntologyGenerationResume{Read: []string{"doc_1", "src_gone"}}, 1)
		for _, e := range []string{
			`{"event":"tool_call","name":"describe","args_summary":"src_a orders"}`,
			`{"event":"tool_call","name":"sample_rows","args_summary":"src_a orders"}`,
			`{"event":"tool_call","name":"check_join","args_summary":"src_a customer to src_b id"}`,
			`{"event":"tool_call","name":"put_items","args_summary":"src_c"}`,
			`{"event":"tool_call","name":"read_text","args_summary":"src_c"}`,
		} {
			p.Event(json.RawMessage(e))
		}
		v := p.View(start)
		if v.TablesRead != 3 || v.Tables != 4 || v.Continues != 1 || v.MaxContinues != MaxContinues {
			t.Fatalf("view = %+v", v)
		}
		if got := p.Stopped(start, model.GenerationStopWall, 4, false).Resume.Read; strings.Join(got, ",") != "doc_1,src_a,src_b" {
			t.Fatalf("read = %v", got)
		}
	})

	// Steps and spend add to what the turns before spent, and so does
	// time, from the turn's start.
	t.Run("steps, spend and time", func(t *testing.T) {
		p := NewProgress(limits, nil, &model.OntologyGenerationResume{Steps: 5, USD: 2}, 1)
		if got := p.TurnLimits(); got != (Limits{MaxUSD: 8, MaxSteps: 15, MaxWallSecs: 1000}) {
			t.Fatalf("turn limits = %+v", got)
		}
		if v := p.View(start.Add(time.Hour)); v.ElapsedSecs != 0 || v.WrappingUp {
			t.Fatalf("a turn not started = %+v", v)
		}
		p.Start(start)
		p.Event(usage(0.5))
		p.Event(usage(1.5))
		p.Event(json.RawMessage(`{"event":"usage"}`))
		v := p.View(start.Add(-time.Second))
		if v.Steps != 7 || v.USD != 3.5 || v.MaxSteps != 20 || v.MaxUSD != 10 || v.ElapsedSecs != 0 || v.MaxWallSecs != 1000 || v.Resume != nil {
			t.Fatalf("view = %+v", v)
		}
		// What the turns before spent past the caps leaves the turn none.
		if got := NewProgress(limits, nil, &model.OntologyGenerationResume{Steps: 30, USD: 12}, 2).TurnLimits(); got.MaxSteps != 0 || got.MaxUSD != 0 {
			t.Fatalf("turn limits = %+v", got)
		}
	})

	// A generation's turns share its time: a continue runs for what the
	// turns before left, and only while a tenth of it is left.
	t.Run("the turns share the generation's time", func(t *testing.T) {
		p := NewProgress(limits, nil, &model.OntologyGenerationResume{Steps: 5, USD: 2, WallSecs: 600}, 1)
		if got := p.TurnLimits(); got != (Limits{MaxUSD: 8, MaxSteps: 15, MaxWallSecs: 400}) {
			t.Fatalf("turn limits = %+v", got)
		}
		p.Start(start)
		if v := p.View(start.Add(100 * time.Second)); v.ElapsedSecs != 700 || v.MaxWallSecs != 1000 {
			t.Fatalf("view = %+v", v)
		}
		if !p.Continues(start.Add(300*time.Second), model.GenerationStopContext) {
			t.Fatal("a tenth of the time left isn't continued")
		}
		if p.Continues(start.Add(301*time.Second), model.GenerationStopContext) {
			t.Fatal("less than a tenth of the time left is continued")
		}
		if r := p.Stopped(start.Add(400*time.Second), model.GenerationStopWall, 3, false).Resume; r.WallSecs != 1000 {
			t.Fatalf("resume = %+v", r)
		}
		if got := NewProgress(limits, nil, &model.OntologyGenerationResume{WallSecs: 1200}, 2).TurnLimits(); got.MaxWallSecs != 0 {
			t.Fatalf("turn limits = %+v", got)
		}
	})

	// The engine counts a step for a billed failed attempt and for the call
	// the wall-time cap cut, with no usage event: each such warning counts
	// one, so the steps bound the engine's from above, and a turn whose
	// failed calls took its last steps stopped at its steps.
	t.Run("steps the engine counts without a usage", func(t *testing.T) {
		p := NewProgress(limits, nil, nil, 0)
		p.Start(start)
		for _, e := range []json.RawMessage{
			usage(1),
			json.RawMessage(`{"event":"warning","text":"the model call failed: unavailable (transport error: connect)"}`),
			json.RawMessage(`{"event":"warning","text":"the model call failed: rate_limited (HTTP 429, rate_limit_error)"}`),
			usage(2),
			json.RawMessage(`{"event":"warning","text":"the wall-time cap passed during a model call"}`),
			json.RawMessage(`{"event":"warning","text":"the output limit cut the response off; re-issuing the step with max_tokens 32000"}`),
		} {
			p.Event(e)
		}
		if v := p.View(start); v.Steps != 5 {
			t.Fatalf("steps = %d, want 5", v.Steps)
		}
		for range 15 {
			p.Event(json.RawMessage(`{"event":"warning","text":"the model call failed: unavailable (transport error: connect)"}`))
		}
		if stop := p.Stop(Usage{USD: 2}); stop != model.GenerationStopSteps || p.Continues(start, stop) {
			t.Fatalf("stop %s, continues %v", stop, p.Continues(start, stop))
		}
	})

	// A turn wraps up near any of its own caps, as the agent judges it.
	t.Run("wrapping up", func(t *testing.T) {
		for name, c := range map[string]struct {
			usd     float64
			steps   int
			elapsed time.Duration
			want    bool
		}{
			"well within":     {usd: 1, steps: 2, elapsed: time.Minute, want: false},
			"spend":           {usd: 8, steps: 1, want: true},
			"time":            {usd: 1, steps: 1, elapsed: 800 * time.Second, want: true},
			"steps":           {usd: 1, steps: 16, want: true},
			"just under each": {usd: 7.9, steps: 15, elapsed: 799 * time.Second, want: false},
		} {
			p := NewProgress(limits, nil, nil, 0)
			p.Start(start)
			for range c.steps {
				p.Event(usage(c.usd))
			}
			if got := p.View(start.Add(c.elapsed)).WrappingUp; got != c.want {
				t.Errorf("%s: wrapping up %v, want %v", name, got, c.want)
			}
		}
	})

	// Why a turn that ended budget_exhausted stopped, and whether it is
	// continued.
	t.Run("stops and continues", func(t *testing.T) {
		fresh := func(steps int, usd float64, warnings ...string) *Progress {
			p := NewProgress(limits, nil, nil, 0)
			for range steps {
				p.Event(usage(usd))
			}
			for _, w := range warnings {
				p.Event(json.RawMessage(`{"event":"warning","text":"` + w + `"}`))
			}
			return p
		}
		for name, c := range map[string]struct {
			p    *Progress
			stop model.OntologyGenerationStop
			cont bool
		}{
			"time":                       {fresh(3, 1), model.GenerationStopWall, true},
			"steps":                      {fresh(20, 1), model.GenerationStopSteps, false},
			"spend":                      {fresh(3, 10), model.GenerationStopUSD, false},
			"context":                    {fresh(3, 1, "the conversation is too long for the model; `continue` resumes in a fresh one"), model.GenerationStopContext, true},
			"context window":             {fresh(3, 1, "the conversation filled the context window; `continue` resumes in a fresh one"), model.GenerationStopContext, true},
			"unfinished":                 {fresh(3, 1, "2 sources are not yet accounted for; the turn is not done, `continue` resumes it"), model.GenerationStopUnfinished, true},
			"pending":                    {fresh(3, 1, "Rule or constraint evidence is still pending; evaluate and finish before completion."), model.GenerationStopPending, true},
			"other warnings say nothing": {fresh(3, 1, "slow"), model.GenerationStopWall, true},
			"little spend left":          {fresh(3, 9.1, "the conversation filled the context window; `continue` resumes in a fresh one"), model.GenerationStopContext, false},
			"few steps left":             {fresh(19, 1, "the conversation filled the context window; `continue` resumes in a fresh one"), model.GenerationStopContext, false},
		} {
			stop := c.p.Stop(Usage{USD: c.p.usd})
			if stop != c.stop || c.p.Continues(start, stop) != c.cont {
				t.Errorf("%s: stop %s continues %v, want %s %v", name, stop, c.p.Continues(start, stop), c.stop, c.cont)
			}
		}
		// At most MaxContinues.
		if NewProgress(limits, nil, nil, MaxContinues).Continues(start, model.GenerationStopWall) {
			t.Error("continued past MaxContinues")
		}
		stopped := fresh(3, 1).Stopped(start, model.GenerationStopWall, 9, true)
		if stopped.Continues != 1 || stopped.Stopped != model.GenerationStopWall || stopped.WrappingUp ||
			stopped.Resume == nil || stopped.Resume.DraftRev != 9 || stopped.Resume.Steps != 3 || stopped.Resume.USD != 1 ||
			stopped.Resume.Read == nil {
			t.Fatalf("stopped = %+v (%+v)", stopped, stopped.Resume)
		}
	})
}

// budgetExhausted is a turn result that stopped at rev without finishing.
func budgetExhausted(rev uint64) string { return testResult(`"budget_exhausted"`, rev) }

// turnRequest reads the parts of a turn request the continue tests check.
type turnRequest struct {
	RequestID string          `json:"request_id"`
	State     json.RawMessage `json:"state"`
	Input     json.RawMessage `json:"input"`
	Limits    Limits          `json:"limits"`
}

func readRequest(t *testing.T, raw string) turnRequest {
	t.Helper()
	if err := contracttest.Validate(t, contracttest.Schema(t, "turn_request.json"), []byte(raw)); err != nil {
		t.Fatalf("request %s: %v", raw, err)
	}
	var r turnRequest
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestGeneratorProgress(t *testing.T) {
	ctx := context.Background()

	// The attempt reports as it prepares, then every ReportEvery while the
	// turn runs, events or not: a long model call, which sends none, still
	// moves the turn's time on. The result carries its last progress.
	t.Run("reports as the turn goes, through a long model call", func(t *testing.T) {
		pause := func(stream agentv1.Agent_TurnServer, events []string) error {
			if err := send(stream, events, ""); err != nil {
				return err
			}
			time.Sleep(150 * time.Millisecond)
			return nil
		}
		h := newHarness(t, func(stream agentv1.Agent_TurnServer) error {
			if err := pause(stream, []string{
				`{"event":"turn_started","contract_version":"4.38.0","model":{"provider":"anthropic","name":"claude-opus-5-5"}}`,
				`{"event":"tool_call","name":"describe","args_summary":"` + TableSourceID("conn-1", "customers") + ` public.customers"}`,
			}); err != nil {
				return err
			}
			// The model call that follows takes a while, as a high-effort step does.
			if err := pause(stream, []string{`{"event":"usage","usage":{"input":10,"cache_read":0,"cache_write":0,"output":5,"usd":0.5}}`}); err != nil {
				return err
			}
			return send(stream, []string{
				`{"event":"tool_call","name":"put_items","args_summary":"type.Customer"}`,
				`{"event":"usage","usage":{"input":10,"cache_read":0,"cache_write":0,"output":5,"usd":1}}`,
				`{"event":"tool_call","name":"check_draft","args_summary":"the findings"}`,
				`{"event":"usage","usage":{"input":10,"cache_read":0,"cache_write":0,"output":5,"usd":1.25}}`,
			}, testResult(`"done"`, 4))
		})
		// Each read of the clock is three seconds on; the ticker reads it
		// under the generator's lock.
		clock := testNow
		h.generator.Now = func() time.Time { clock = clock.Add(3 * time.Second); return clock }
		h.generator.ReportEvery = 10 * time.Millisecond
		result, err := h.generator.Run(ctx, generation(), h.report)
		if err != nil {
			t.Fatal(err)
		}
		reports := h.reported()
		if len(reports) < 5 || reports[0].Phase != model.GenerationPreparing || reports[0].Tables != 2 || reports[0].Steps != 0 || reports[0].ElapsedSecs != 0 {
			t.Fatalf("reports = %+v", reports)
		}
		// Reports keep coming while no event does: each later than the one
		// before, the turn's time growing.
		var waiting []model.OntologyGenerationProgress
		for i, r := range reports[1:] {
			if !r.UpdatedAt.After(reports[i].UpdatedAt) || (i > 0 && r.ElapsedSecs <= reports[i].ElapsedSecs) {
				t.Fatalf("report %d = %+v after %+v", i+1, r, reports[i])
			}
			if r.Phase == model.GenerationReading && r.Steps == 0 {
				waiting = append(waiting, r)
			}
		}
		if len(waiting) < 2 || waiting[0].TablesRead != 1 {
			t.Fatalf("reports before the first usage = %+v", waiting)
		}
		if last := reports[len(reports)-1]; last.MaxSteps != 200 || last.MaxUSD != 10 || last.Resume != nil {
			t.Fatalf("last report = %+v", last)
		}
		if p := result.Progress; p == nil || p.Phase != model.GenerationChecking || p.Steps != 3 || p.USD != 1.25 || p.Stopped != "" || p.Tables != 1 ||
			p.Resume != nil || result.State != nil {
			t.Fatalf("result progress = %+v", result.Progress)
		}
		// Nothing reports once the attempt has returned.
		n := len(h.reported())
		time.Sleep(50 * time.Millisecond)
		if len(h.reported()) != n {
			t.Fatal("reported after the turn ended")
		}
	})

	// Once its turn starts, the attempt waits for the model; a call that
	// fails says so in the progress, which the turn that stops on it keeps
	// and the next attempt carries until its model answers.
	t.Run("waits for the model, and notes a call that failed", func(t *testing.T) {
		started := `{"event":"turn_started","contract_version":"4.40.0","model":{"provider":"anthropic","name":"claude-opus-5-5"}}`
		const note = "the call failed: unavailable 500"
		pause := func(stream agentv1.Agent_TurnServer, events ...string) error {
			if err := send(stream, events, ""); err != nil {
				return err
			}
			time.Sleep(100 * time.Millisecond)
			return nil
		}
		h := newHarness(t, func(stream agentv1.Agent_TurnServer) error {
			if err := pause(stream, started); err != nil {
				return err
			}
			return send(stream, []string{`{"event":"warning","text":"the model call failed: unavailable (HTTP 500, api_error)"}`},
				testResult(`{"model_failed":{"reason":"unavailable"}}`, 1))
		}, func(stream agentv1.Agent_TurnServer) error {
			if err := pause(stream, started); err != nil {
				return err
			}
			return send(stream, testEvents[1:], testResult(`"done"`, 2))
		})
		h.generator.ReportEvery = 10 * time.Millisecond
		gen := generation()
		first, err := h.generator.Run(ctx, gen, h.report)
		if err != nil || first.ContinueAfter != modelContinueWait || first.State == nil {
			t.Fatalf("first = %+v, %v", first, err)
		}
		if p := first.Progress; p.Phase != model.GenerationWaiting || p.Stopped != model.GenerationStopModel || p.FailedCall != note {
			t.Fatalf("first progress = %+v", p)
		}
		seen := func(phase model.OntologyGenerationPhase, failed string) bool {
			return slices.ContainsFunc(h.reported(), func(r model.OntologyGenerationProgress) bool {
				return r.Phase == phase && r.FailedCall == failed
			})
		}
		if !seen(model.GenerationWaiting, "") {
			t.Fatalf("no report waited for the model: %+v", h.reported())
		}
		next := *gen
		next.TurnState, next.Progress = first.State, first.Progress
		second, err := h.generator.Run(ctx, &next, h.report)
		if err != nil || second.Definition == nil {
			t.Fatalf("second = %+v, %v", second, err)
		}
		if !seen(model.GenerationPreparing, note) || !seen(model.GenerationWaiting, note) {
			t.Fatalf("the next attempt didn't carry the note while it waited: %+v", h.reported())
		}
		if p := second.Progress; p.FailedCall != "" || p.Steps != 2 {
			t.Fatalf("second progress = %+v", p)
		}
	})

	// A turn that never reached the agent's stream still reports as it
	// prepares, and fails with that progress.
	t.Run("a refused turn keeps the progress so far", func(t *testing.T) {
		h := newHarness(t, refuse(codes.Unavailable))
		result, err := h.generator.Run(ctx, generation(), h.report)
		if err == nil || result.Progress == nil || result.Progress.Phase != model.GenerationPreparing || len(h.reported()) != 1 {
			t.Fatalf("result = %+v, %v", result, err)
		}
	})
}

func TestGeneratorContinues(t *testing.T) {
	ctx := context.Background()
	stoppedAt := func(result string) script {
		return func(stream agentv1.Agent_TurnServer) error { return send(stream, testEvents, result) }
	}
	// continued is gen after result: queued to continue the turn it held.
	continued := func(gen *model.OntologyGeneration, state json.RawMessage, p *model.OntologyGenerationProgress) *model.OntologyGeneration {
		next := *gen
		next.TurnState, next.Progress = state, p
		return &next
	}

	// A turn that ran out of time keeps its state and where to resume, and
	// stores nothing; the next attempt continues it under the caps left,
	// and one that finishes stores the draft.
	t.Run("continues a turn that ran out of time", func(t *testing.T) {
		h := newHarness(t, stoppedAt(budgetExhausted(4)), stoppedAt(testResult(`"done"`, 6)))
		gen := generation()
		first, err := h.generator.Run(ctx, gen, h.report)
		if err != nil {
			t.Fatal(err)
		}
		if first.Definition != nil || first.ContinueAfter != 0 || string(first.State) != `{"draft_rev":4,"opaque":[1,2,3]}` {
			t.Fatalf("first = %+v", first)
		}
		p := first.Progress
		if p.Stopped != model.GenerationStopWall || p.Continues != 1 || p.Resume == nil ||
			p.Resume.DraftRev != 4 || p.Resume.Steps != 1 || p.Resume.USD != 1.25 {
			t.Fatalf("progress = %+v (%+v)", p, p.Resume)
		}
		second, err := h.generator.Run(ctx, continued(gen, first.State, first.Progress), h.report)
		if err != nil {
			t.Fatal(err)
		}
		requests := h.agent.calls()
		cont := readRequest(t, requests[1])
		if cont.RequestID != "gen-1.continue.1" || string(cont.Input) != `{"continue":{"draft_rev":4}}` ||
			string(cont.State) != `{"draft_rev":4,"opaque":[1,2,3]}` || cont.Limits != (Limits{MaxUSD: 8.75, MaxSteps: 199, MaxWallSecs: 1200}) {
			t.Fatalf("continue = %+v", cont)
		}
		var def Definition
		if err := json.Unmarshal(second.Definition, &def); err != nil || def.Status != StatusDone {
			t.Fatalf("second = %s, %v", second.Definition, err)
		}
		if second.State != nil || second.Progress.Resume != nil || second.Progress.Steps != 2 || second.Progress.USD != 2.5 || second.Progress.Continues != 1 {
			t.Fatalf("second progress = %+v", second.Progress)
		}
	})

	// A continued turn that asks keeps what the generation spent: the turn
	// that answers is capped at the generation's caps less it, and its
	// progress counts on from it, never back from 0.
	t.Run("answers to a continued turn share its caps", func(t *testing.T) {
		h := newHarness(t, stoppedAt(budgetExhausted(4)), respondAsking(5), stoppedAt(testResult(`"done"`, 6)))
		gen := generation()
		first, err := h.generator.Run(ctx, gen, h.report)
		if err != nil {
			t.Fatal(err)
		}
		asked, err := h.generator.Run(ctx, continued(gen, first.State, first.Progress), h.report)
		if err != nil || asked.Asked == nil {
			t.Fatalf("asked = %+v, %v", asked, err)
		}
		// As the store keeps it at needs_input: the asking turn's state, the
		// progress without where to resume.
		p := asked.Progress
		if p.Steps != 2 || p.USD != 2.5 || p.Continues != 1 || p.Resume != nil {
			t.Fatalf("asked progress = %+v", p)
		}
		answering := continued(gen, asked.Asked.State, p)
		answering.Questions = &model.OntologyQuestions{DraftRev: 5, Asked: asked.Asked.Questions,
			Answers: []agentquestion.Answer{{QuestionID: asked.Asked.Questions[0].ID, Text: "one per customer"}}}
		answered, err := h.generator.Run(ctx, answering, h.report)
		if err != nil || answered.Definition == nil {
			t.Fatalf("answered = %+v, %v", answered, err)
		}
		feedback := readRequest(t, h.agent.calls()[2])
		if !strings.HasPrefix(string(feedback.Input), `{"feedback"`) || feedback.Limits != (Limits{MaxUSD: 7.5, MaxSteps: 198, MaxWallSecs: 1200}) {
			t.Fatalf("feedback = %+v", feedback)
		}
		if r := answered.Progress; r.Steps != 3 || r.USD != 3.75 || r.Continues != 1 {
			t.Fatalf("answered progress = %+v", r)
		}
		for _, r := range h.reported() {
			if r.Continues == 1 && r.Steps < 1 {
				t.Fatalf("a report went back: %+v", r)
			}
		}
		// A first turn's answers keep caps of their own, as before continues.
		h = newHarness(t, respondAsking(2), stoppedAt(testResult(`"done"`, 3)))
		asked, err = h.generator.Run(ctx, gen, h.report)
		if err != nil || asked.Asked == nil {
			t.Fatalf("asked = %+v, %v", asked, err)
		}
		answering = continued(gen, asked.Asked.State, asked.Progress)
		answering.Questions = &model.OntologyQuestions{DraftRev: 2, Asked: asked.Asked.Questions,
			Answers: []agentquestion.Answer{{QuestionID: asked.Asked.Questions[0].ID, Text: "one per customer"}}}
		if _, err := h.generator.Run(ctx, answering, h.report); err != nil {
			t.Fatal(err)
		}
		if r := readRequest(t, h.agent.calls()[1]); r.Limits != (Limits{MaxUSD: 10, MaxSteps: 200, MaxWallSecs: 1200}) {
			t.Fatalf("a first turn's answers = %+v", r)
		}
	})

	// Past MaxContinues a stopped draft is stored as it stopped, its state
	// kept for a later generation to continue.
	t.Run("stores a stopped draft past its continues", func(t *testing.T) {
		h := newHarness(t, stoppedAt(budgetExhausted(8)))
		gen := generation()
		gen.TurnState = json.RawMessage(`{"draft_rev":7}`)
		gen.Progress = &model.OntologyGenerationProgress{Continues: MaxContinues, Resume: &model.OntologyGenerationResume{DraftRev: 7, Steps: 2, USD: 1}}
		result, err := h.generator.Run(ctx, gen, h.report)
		if err != nil {
			t.Fatal(err)
		}
		var def Definition
		if err := json.Unmarshal(result.Definition, &def); err != nil || def.Status != StatusBudgetExhausted {
			t.Fatalf("definition = %s, %v", result.Definition, err)
		}
		if string(result.State) != `{"draft_rev":8,"opaque":[1,2,3]}` || result.Progress.Resume == nil || result.Progress.Resume.DraftRev != 8 ||
			result.Progress.Continues != MaxContinues || result.Progress.Stopped != model.GenerationStopWall {
			t.Fatalf("result = %+v (%+v)", result, result.Progress)
		}
		if r := readRequest(t, h.agent.calls()[0]); r.RequestID != fmt.Sprintf("gen-1.continue.%d", MaxContinues) {
			t.Fatalf("request id %s", r.RequestID)
		}
	})

	// A turn that runs out of time once the workspace's AI is used up isn't
	// continued: its draft is kept as at the spending cap, to be continued
	// by a person.
	t.Run("stores a stopped draft once the workspace's AI is used up", func(t *testing.T) {
		h := newHarness(t, stoppedAt(budgetExhausted(4)))
		h.ledger.usedUp = true
		result, err := h.generator.Run(ctx, generation(), h.report)
		if err != nil || result.Definition == nil || result.Progress.Stopped != model.GenerationStopUSD || result.Progress.Continues != 0 ||
			result.Progress.Resume == nil || result.State == nil {
			t.Fatalf("result = %+v (%+v), %v", result, result.Progress, err)
		}
		if row := h.ledger.only(t); !slices.Equal(row.reports[len(row.reports)-2:], []int64{1_250_000, 1_250_000}) {
			t.Fatalf("reports = %v: the turn's spend counts before it is asked whether another may start", row.reports)
		}
	})

	// A draft at the spending cap is stored at once; one whose state is too
	// large to keep is stored without it.
	t.Run("stores a draft at the spending cap", func(t *testing.T) {
		atCap := strings.Replace(budgetExhausted(3), `"usd":1.25}`, `"usd":10}`, 1)
		h := newHarness(t, stoppedAt(atCap))
		result, err := h.generator.Run(ctx, generation(), h.report)
		if err != nil || result.Definition == nil || result.Progress.Stopped != model.GenerationStopUSD || result.State == nil {
			t.Fatalf("result = %+v, %v", result, err)
		}
		huge := strings.Replace(budgetExhausted(3), `"opaque":[1,2,3]`, `"opaque":"`+strings.Repeat("x", maxStateBytes)+`"`, 1)
		h = newHarness(t, stoppedAt(huge))
		result, err = h.generator.Run(ctx, generation(), h.report)
		if err != nil || result.Definition == nil || result.State != nil || result.Progress.Resume != nil {
			t.Fatalf("result = %+v, %v", result.Progress, err)
		}
	})

	// A model failure that passes with time continues after
	// modelContinueWait; one that doesn't fails as before.
	t.Run("continues past a passing model failure", func(t *testing.T) {
		h := newHarness(t, stoppedAt(testResult(`{"model_failed":{"reason":"rate_limited"}}`, 5)))
		result, err := h.generator.Run(ctx, generation(), h.report)
		if err != nil || result.ContinueAfter != modelContinueWait || result.State == nil || result.Progress.Stopped != model.GenerationStopModel ||
			result.Progress.Resume.DraftRev != 5 {
			t.Fatalf("result = %+v, %v", result, err)
		}
		h = newHarness(t, stoppedAt(testResult(`{"model_failed":{"reason":"refused"}}`, 5)))
		result, err = h.generator.Run(ctx, generation(), h.report)
		if f := asFailure(t, err); !f.Permanent || result.State != nil || result.Progress.Resume != nil {
			t.Fatalf("result = %+v, %v", result, err)
		}
		gen := generation()
		gen.TurnState = json.RawMessage(`{"draft_rev":5}`)
		gen.Progress = &model.OntologyGenerationProgress{Continues: MaxContinues, Resume: &model.OntologyGenerationResume{DraftRev: 5}}
		h = newHarness(t, stoppedAt(testResult(`{"model_failed":{"reason":"unavailable"}}`, 5)))
		result, err = h.generator.Run(ctx, gen, h.report)
		if f := asFailure(t, err); f.Permanent || result.State != nil {
			t.Fatalf("past its continues: %+v, %v", result, err)
		}
	})

	// A continue the agent finds stale fails for good, saying so.
	t.Run("a stale continue fails", func(t *testing.T) {
		h := newHarness(t, stoppedAt(testResult(`"stale_draft"`, 5)))
		gen := generation()
		gen.TurnState = json.RawMessage(`{"draft_rev":4}`)
		gen.Progress = &model.OntologyGenerationProgress{Resume: &model.OntologyGenerationResume{DraftRev: 4}}
		_, err := h.generator.Run(ctx, gen, h.report)
		if f := asFailure(t, err); !f.Permanent || !strings.Contains(f.Message, "continue") {
			t.Fatalf("err = %v", err)
		}
	})

	// A resume without a state to continue is no continue: the turn starts
	// from the brief.
	t.Run("a resume without state starts afresh", func(t *testing.T) {
		h := newHarness(t, stoppedAt(testResult(`"done"`, 1)))
		gen := generation()
		gen.Progress = &model.OntologyGenerationProgress{Resume: &model.OntologyGenerationResume{DraftRev: 4}}
		if _, err := h.generator.Run(ctx, gen, h.report); err != nil {
			t.Fatal(err)
		}
		if r := readRequest(t, h.agent.calls()[0]); r.RequestID != "gen-1" || !strings.HasPrefix(string(r.Input), `{"start"`) {
			t.Fatalf("request = %+v", r)
		}
	})
}
