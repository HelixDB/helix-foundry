// Package runner runs an eval's cases × reps and writes the hillclimb
// files: results.jsonl (a row per scored (case, rep), appended as each
// ends), errors.jsonl (a row per harness error, never a grade),
// traces/<id>_rep<k>.json, summary.json and progress.txt.
//
// It owns everything but the eval's own work: bounded concurrency, resume
// at (case, rep) from results.jsonl, retries with jittered backoff counted
// per row, a wall-clock ceiling per case, a tape, the spend guard and the
// harness hash. A row's model is the binding's (ModelSource): llm.Model
// reports no served model.
package runner

import (
	"cmp"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/evals"
	"github.com/helixdb/helix-foundry/backend/evals/models"
	"github.com/helixdb/helix-foundry/backend/evals/tape"
)

// Sources are this package's files, hashed into every run's harness_sha.
//
//go:embed *.go
var Sources embed.FS

// Source is a set of files the harness hash covers.
type Source struct {
	Name string
	FS   fs.FS
}

// Options are one run's.
type Options struct {
	// Out is the variant's directory (…/hillclimb/<flow>/baseline, say).
	Out         string
	Reps        int
	Concurrency int
	// Timeout is each (case, rep)'s wall-clock ceiling.
	Timeout time.Duration
	// MaxUSD stops starting cases once the directory's billed spend
	// (earlier runs' rows included) reaches it; 0 is no ceiling. Cases in
	// flight finish, so a run may pass it by up to Concurrency cases.
	MaxUSD float64
	// Only runs just these case ids; an id no case has is refused.
	Only []string
	// Cases replaces the eval's cases file; CasesName names it in errors.
	Cases     []byte
	CasesName string
	// ExpectHarness refuses the run (ErrHarnessMismatch) unless the harness
	// hash is this.
	ExpectHarness string
	// Harness are the framework's files to hash beside the eval's Sources
	// and cases (HarnessSources).
	Harness []Source
	Model   models.Bound
	// Tape is nil for none; a Replay tape needs no Model.Binding.Model.
	Tape     *tape.Tape
	TapePath string
	Backoff  Backoff
	// Progress gets a progress line every ProgressEvery (30 s if 0) and at
	// the end; nil is io.Discard. progress.txt holds the last.
	Progress      io.Writer
	ProgressEvery time.Duration
}

// HarnessSources are the framework's own packages, for Options.Harness.
func HarnessSources() []Source {
	return []Source{{"evals", evals.Sources}, {"runner", Sources}, {"tape", tape.Sources}, {"models", models.Sources}}
}

// ErrRefused is a run refused before it called anything: bad options, a
// cases file that doesn't read, an --only id no case has.
var ErrRefused = errors.New("refused")

// ErrHarnessMismatch is a harness hash other than ExpectHarness.
var ErrHarnessMismatch = errors.New("harness hash mismatch")

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrRefused, fmt.Sprintf(format, args...))
}

// HarnessSHA is the sha256 over the sorted (source/path, sha256) lines of
// every file of sources, and the cases file's.
func HarnessSHA(sources []Source, cases []byte) (string, error) {
	var lines []string
	for _, s := range sources {
		err := fs.WalkDir(s.FS, ".", func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			raw, err := fs.ReadFile(s.FS, path)
			if err != nil {
				return err
			}
			lines = append(lines, s.Name+"/"+path+"\x00"+sha(raw))
			return nil
		})
		if err != nil {
			return "", fmt.Errorf("hash %s: %w", s.Name, err)
		}
	}
	lines = append(lines, "cases\x00"+sha(cases))
	slices.Sort(lines)
	return sha([]byte(strings.Join(lines, "\n"))), nil
}

func sha(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

type task struct {
	c   evals.Case
	rep int
}

// Run runs e. Its error is ErrRefused or ErrHarnessMismatch (nothing ran),
// or a write that failed mid-run; the summary says the rest: errors, and
// whether it stopped at the spend ceiling or was interrupted.
func Run(ctx context.Context, e evals.Eval, o Options) (Summary, error) {
	info := e.Info()
	started := time.Now()
	switch {
	case o.Out == "":
		return Summary{}, refuse("no output directory")
	case o.Reps < 1 || o.Concurrency < 1:
		return Summary{}, refuse("reps and concurrency must be at least 1")
	case o.Timeout <= 0:
		return Summary{}, refuse("no per-case timeout")
	case o.MaxUSD < 0:
		return Summary{}, refuse("a negative --max-usd")
	case o.Model.Role != info.Role:
		return Summary{}, refuse("%s calls the %s model, not %s", info.Name, info.Role, o.Model.Role)
	case o.Model.Binding.Model == nil && (o.Tape == nil || o.Tape.Mode() != tape.Replay):
		return Summary{}, refuse("no model to call: bind one, or replay a tape")
	}
	if o.Backoff.Tries < 1 {
		o.Backoff = DefaultBackoff
	}
	if o.Progress == nil {
		o.Progress = io.Discard
	}
	if o.ProgressEvery <= 0 {
		o.ProgressEvery = 30 * time.Second
	}
	raw, name := info.Cases, "the eval's cases"
	if o.Cases != nil {
		raw, name = o.Cases, cmp.Or(o.CasesName, "--cases")
	}
	cases, err := e.Load(raw)
	if err != nil {
		return Summary{}, refuse("%s: %v", name, err)
	}
	if len(o.Only) > 0 {
		ids := map[string]bool{}
		for _, c := range cases {
			ids[c.ID] = true
		}
		for _, id := range o.Only {
			if !ids[id] {
				return Summary{}, refuse("--only %s: no such case", id)
			}
		}
		cases = slices.DeleteFunc(cases, func(c evals.Case) bool { return !slices.Contains(o.Only, c.ID) })
	}
	harness, err := HarnessSHA(append(slices.Clone(o.Harness), Source{"eval/" + info.Name, info.Sources}), raw)
	if err != nil {
		return Summary{}, refuse("%v", err)
	}
	if o.ExpectHarness != "" && o.ExpectHarness != harness {
		return Summary{}, fmt.Errorf("%w: expected %s, the harness is %s", ErrHarnessMismatch, o.ExpectHarness, harness)
	}
	if err := os.MkdirAll(filepath.Join(o.Out, "traces"), 0o755); err != nil {
		return Summary{}, err
	}
	resultsPath, errorsPath := filepath.Join(o.Out, "results.jsonl"), filepath.Join(o.Out, "errors.jsonl")
	before, err := readPrior(resultsPath, errorsPath)
	if err != nil {
		return Summary{}, err
	}
	id := Identity{Eval: info.Name, HarnessSHA: harness, CasesSHA: sha(raw), Role: string(info.Role), Provider: string(o.Model.Provider), Model: o.Model.Name}
	if err := claim(filepath.Join(o.Out, "run.json"), id, before.lines > 0); err != nil {
		return Summary{}, err
	}
	results, err := openJSONL(resultsPath)
	if err != nil {
		return Summary{}, err
	}
	defer func() { _ = results.close() }()
	errs, err := openJSONL(errorsPath)
	if err != nil {
		return Summary{}, err
	}
	defer func() { _ = errs.close() }()

	var tasks []task
	for _, c := range cases {
		for rep := range o.Reps {
			if !before.done[slot{c.ID, rep}] {
				tasks = append(tasks, task{c, rep})
			}
		}
	}
	metrics, _ := json.Marshal(info.Metrics)
	r := &run{o: o, info: info, results: results, errs: errs, before: before}
	sum := Summary{
		Identity: id, Description: info.Description, Target: string(info.Target), ModelSource: ModelSource,
		Reps: o.Reps, Metrics: metrics,
		Tape: o.TapePath, Replay: o.Tape != nil && o.Tape.Mode() == tape.Replay, StartedAt: started.UTC().Format(time.RFC3339),
		Counts: Counts{Cases: len(cases), Planned: len(cases) * o.Reps, Before: len(cases)*o.Reps - len(tasks)},
	}

	r.tasks = tasks
	var wg sync.WaitGroup
	for range o.Concurrency {
		wg.Go(func() {
			for {
				t, ok := r.next(ctx)
				if !ok {
					return
				}
				r.one(ctx, t)
			}
		})
	}
	stopTicker := r.tick(len(tasks))
	wg.Wait()
	stopTicker()
	stopped := r.stopped
	if stopped == NotStopped && r.interrupted.Load() > 0 {
		stopped = StoppedInterrupted
	}

	sum.Counts.OK, sum.Counts.Truncated, sum.Counts.Errors = int(r.ok.Load()), int(r.truncated.Load()), int(r.failed.Load())
	sum.Counts.NotRun = len(tasks) - r.started + int(r.interrupted.Load())
	sum.Stopped = stopped
	sum.Spend = Spend{BilledUSD: r.billedUSD(), CostUSD: before.cost + usd(r.costMicros.Load()), MaxUSD: o.MaxUSD}
	sum.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	if err := r.firstWriteErr(); err != nil {
		return sum, err
	}
	return sum, writeJSON(filepath.Join(o.Out, "summary.json"), sum)
}

// run is one Run's shared state.
type run struct {
	o       Options
	info    evals.Info
	results *jsonl
	errs    *jsonl
	before  prior

	billedMicros, costMicros atomic.Int64
	ok, truncated, failed    atomic.Int64
	interrupted              atomic.Int64
	writeMu                  sync.Mutex
	writeErr                 error

	// tasks are started in order by whichever worker is free (next), under
	// mu, so the spend guard reads the spend of every case that ended.
	mu      sync.Mutex
	tasks   []task
	started int
	stopped Stopped
}

// next is the next task to start, or false once none is left or the run
// stops: interrupted, or the billed spend at the ceiling.
func (r *run) next(ctx context.Context) (task, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.stopped != NotStopped || r.started == len(r.tasks):
		return task{}, false
	case ctx.Err() != nil:
		r.stopped = StoppedInterrupted
		return task{}, false
	case r.o.MaxUSD > 0 && r.billedUSD() >= r.o.MaxUSD:
		r.stopped = StoppedMaxUSD
		return task{}, false
	}
	r.started++
	return r.tasks[r.started-1], true
}

func (r *run) billedUSD() float64 { return r.before.billed + usd(r.billedMicros.Load()) }

func usd(micros int64) float64 { return float64(micros) / 1e6 }

func (r *run) noteWrite(err error) {
	if err == nil {
		return
	}
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	if r.writeErr == nil {
		r.writeErr = err
	}
}

func (r *run) firstWriteErr() error {
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	return r.writeErr
}

// tick writes a progress line every ProgressEvery and once at the end.
func (r *run) tick(total int) (stop func()) {
	start := time.Now()
	line := func() {
		done := int(r.ok.Load() + r.truncated.Load() + r.failed.Load())
		el := time.Since(start).Seconds()
		s := fmt.Sprintf("[%s] %d/%d done (%d ok, %d truncated, %d failed), %ds elapsed", r.info.Name, done, total,
			r.ok.Load(), r.truncated.Load(), r.failed.Load(), int(el))
		if done > 0 && done < total {
			s += fmt.Sprintf(", ~%ds left", int(el/float64(done)*float64(total-done)))
		}
		s += fmt.Sprintf(", $%.4f billed", r.billedUSD())
		_, _ = fmt.Fprintln(r.o.Progress, s)
		_ = os.WriteFile(filepath.Join(r.o.Out, "progress.txt"), []byte(s+"\n"), 0o644)
	}
	quit, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		t := time.NewTicker(r.o.ProgressEvery)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				line()
			case <-quit:
				line()
				return
			}
		}
	}()
	return func() { close(quit); <-finished }
}

// settle is how long a case past its ceiling, or interrupted, has to end its
// calls before its row is written without what they still report.
const settle = 2 * time.Second

// result is what one (case, rep) came to.
type result struct {
	out   evals.Output
	grade evals.Grade
	err   error
	class FailureClass
}

// one runs t and writes its trace and its row.
func (r *run) one(ctx context.Context, t task) {
	cctx, cancel := context.WithTimeout(ctx, r.o.Timeout)
	defer cancel()
	deadline, _ := cctx.Deadline()
	var caseMicros atomic.Int64
	var model llm.Model
	if r.o.Model.Binding.Model != nil {
		model = meter{inner: r.o.Model.Binding.Model, pricer: r.o.Model.Binding.Pricer, caseMicros: &caseMicros, totalMicros: &r.billedMicros}
	}
	if r.o.Tape != nil {
		model = r.o.Tape.Session(model, r.o.Model.ID, t.rep)
	}
	rec := &recorder{inner: model, backoff: r.o.Backoff, deadline: deadline, pricer: r.o.Model.Binding.Pricer}
	b := r.o.Model.Binding
	b.Model = rec

	done := make(chan result, 1)
	go func() { done <- runCase(cctx, t.c, b) }()
	var res result
	select {
	case res = <-done:
	case <-cctx.Done():
		// A cancelled call may still report what it used: give the case a
		// moment to end, so its spend is counted.
		grace := time.NewTimer(settle)
		select {
		case res = <-done:
		case <-grace.C:
			res = result{err: cctx.Err()}
		}
		grace.Stop()
	}
	snap := rec.snapshot()
	costMicros, billedMicros := snap.micros, caseMicros.Load()
	r.costMicros.Add(costMicros)
	if ctx.Err() != nil {
		// Interrupted, not failed: no results row, so a resume runs it
		// again; a row in errors.jsonl only keeps what it spent.
		r.interrupted.Add(1)
		if snap.usage != (Usage{}) || billedMicros > 0 {
			r.noteWrite(r.errs.write(ErrorRow{
				PromptID: t.c.ID, Rep: t.rep, FailureClass: FailInterrupted, Error: "the run was interrupted before the case ended",
				Model: r.o.Model.Name, Usage: snap.usage, LatencyS: snap.seconds, Retries: snap.retries, Calls: len(snap.calls),
				CostUSD: usd(costMicros), BilledUSD: usd(billedMicros),
			}))
		}
		return
	}
	switch {
	case cctx.Err() != nil:
		res.class, res.err = FailTimeout, fmt.Errorf("exceeded the %s wall-clock ceiling: %w", r.o.Timeout, cmp.Or(res.err, cctx.Err()))
	case res.class == "" && (res.err != nil || snap.failed != nil):
		// A call that failed for good fails the case, whatever Run made of it.
		err := cmp.Or(snap.failed, res.err)
		res.class, res.err = classify(err), err
	}
	var output json.RawMessage
	if res.err == nil {
		output, _ = res.out.JSON()
	}
	failure := ""
	if res.err != nil {
		failure = string(res.class) + ": " + res.err.Error()
	}
	trace, err := json.MarshalIndent(traceOf(snap.calls, output, failure), "", "  ")
	if err == nil {
		err = os.WriteFile(filepath.Join(r.o.Out, "traces", fmt.Sprintf("%s_rep%d.json", t.c.ID, t.rep)), trace, 0o644)
	}
	r.noteWrite(err)
	if res.err != nil {
		r.failed.Add(1)
		r.noteWrite(r.errs.write(ErrorRow{
			PromptID: t.c.ID, Rep: t.rep, FailureClass: res.class, Error: res.err.Error(), Model: r.o.Model.Name,
			Usage: snap.usage, LatencyS: snap.seconds, Retries: snap.retries, Calls: len(snap.calls),
			CostUSD: usd(costMicros), BilledUSD: usd(billedMicros),
		}))
		return
	}
	status := StatusOK
	if snap.truncated {
		status = StatusTruncated
		r.truncated.Add(1)
	} else {
		r.ok.Add(1)
	}
	r.noteWrite(r.results.write(Row{
		PromptID: t.c.ID, Rep: t.rep, Prompt: t.c.Prompt, Tags: t.c.Tags,
		Grade: res.grade.Scores, Explanation: res.grade.Explanation, Status: status,
		Model: r.o.Model.Name, Usage: snap.usage, LatencyS: snap.seconds, Retries: snap.retries, Calls: len(snap.calls),
		CostUSD: usd(costMicros), BilledUSD: usd(billedMicros),
		Meta: RowMeta{Eval: r.info.Name, ModelSource: ModelSource},
	}))
}

// runCase runs and grades c, a panic in either a FailPanic.
func runCase(ctx context.Context, c evals.Case, b llm.Binding) (res result) {
	defer func() {
		if p := recover(); p != nil {
			res = result{err: fmt.Errorf("%v", p), class: FailPanic}
		}
	}()
	out, err := c.Run(ctx, b)
	if err != nil {
		return result{err: err}
	}
	g, err := c.Grade(out)
	if err != nil {
		return result{err: err, class: FailGrade}
	}
	return result{out: out, grade: g}
}

// classify is an error's failure class.
func classify(err error) FailureClass {
	var notRecorded *tape.NotRecorded
	var refused *llm.Error
	var graded *evals.GradeError
	switch {
	case errors.As(err, &notRecorded):
		return FailNotRecorded
	case errors.As(err, &refused):
		return FailModel
	case errors.As(err, &graded):
		return FailGrade
	case errors.Is(err, context.DeadlineExceeded):
		return FailTimeout
	default:
		return FailRun
	}
}
