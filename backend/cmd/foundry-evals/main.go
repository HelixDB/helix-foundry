// Command foundry-evals runs an eval of a Foundry model flow and writes the
// hillclimb files (see package runner). Each eval registers itself from a
// file of its own here:
//
//	// titles.go
//	func init() { register(titles.Eval) }
//
// The model's key is read from this process's environment only
// (ANTHROPIC_API_KEY, OPENAI_API_KEY); --replay reads none.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/helixdb/helix-foundry/backend/ai"
	"github.com/helixdb/helix-foundry/backend/evals"
	"github.com/helixdb/helix-foundry/backend/evals/models"
	"github.com/helixdb/helix-foundry/backend/evals/runner"
	"github.com/helixdb/helix-foundry/backend/evals/tape"
)

// Exit codes.
const (
	exitOK = 0
	// exitUnscored: some (case, rep) weren't scored (errors.jsonl) or the
	// run was interrupted; run the same command again to resume.
	exitUnscored = 1
	// exitRefused: bad flags, an unknown eval, no key, a cases file that
	// doesn't read, --expect-harness not matching, or an --out holding
	// another run's rows. Nothing was called.
	exitRefused = 2
	// exitMaxUSD: the billed spend reached --max-usd.
	exitMaxUSD = 3
)

const usage = `usage: foundry-evals list
       foundry-evals <eval> --out DIR [flags]
       foundry-evals sample <flow> ... (foundry-evals sample, for its flags)
       foundry-evals merge-labels <eval> ...

Runs <eval>'s cases × reps and writes, in DIR: results.jsonl (one row per
scored case and rep), errors.jsonl (harness errors, never graded),
traces/<id>_rep<k>.json, summary.json, progress.txt and run.json. Running
it again with the same DIR resumes at the first unscored (case, rep), only
for the eval, harness, cases and model run.json names: anything else takes
a new DIR.

flags:
  --out DIR            the variant's directory (required)
  --provider P         anthropic or openai (default: --model's, else anthropic)
  --model M            a catalog model (default: the provider's hosted default for the eval's role)
  --reps N             reps per case (default 1)
  --concurrency N      cases at once (default 4)
  --timeout D          wall-clock ceiling per (case, rep) (default 5m)
  --max-usd X          stop starting cases once DIR's billed spend reaches X (required unless --replay)
  --tape FILE          record calls to FILE, answering from it where it can
  --replay             answer only from --tape; no key, no live calls
  --only IDS           comma-separated case ids to run
  --cases FILE         a cases file in place of the eval's
  --expect-harness SHA refuse to run unless the harness hash is SHA
  --progress D         how often to print progress (default 30s)

keys: ANTHROPIC_API_KEY or OPENAI_API_KEY, from this process's environment.

exit codes: 0 every (case, rep) scored; 1 some not (errors.jsonl, or
interrupted); 2 refused (another run's DIR too), nothing called; 3 stopped
at --max-usd.
`

// registry holds every eval by name.
var registry = map[string]evals.Eval{}

// register adds e to the CLI; a name twice panics.
func register(e evals.Eval) {
	name := e.Info().Name
	if _, ok := registry[name]; ok {
		panic("foundry-evals: " + name + " registered twice")
	}
	registry[name] = e
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr, os.Getenv)
	stop()
	os.Exit(code)
}

// config is a parsed command line.
type config struct {
	eval          evals.Eval
	out           string
	provider      models.Provider
	model         string
	reps          int
	concurrency   int
	timeout       time.Duration
	maxUSD        float64
	tapePath      string
	replay        bool
	only          []string
	casesPath     string
	expectHarness string
	progress      time.Duration
	key           string
}

// errUsage is a command line that doesn't parse.
var errUsage = errors.New("usage")

// parse reads args (after the command's name) and the key from getenv.
func parse(args []string, catalog *ai.Catalog, getenv func(string) string) (config, error) {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return config{}, fmt.Errorf("%w: name an eval first", errUsage)
	}
	e, ok := registry[args[0]]
	if !ok {
		return config{}, fmt.Errorf("%w: no eval %q (foundry-evals list)", errUsage, args[0])
	}
	c := config{eval: e}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var provider, only string
	fs.StringVar(&c.out, "out", "", "")
	fs.StringVar(&provider, "provider", "", "")
	fs.StringVar(&c.model, "model", "", "")
	fs.IntVar(&c.reps, "reps", 1, "")
	fs.IntVar(&c.concurrency, "concurrency", 4, "")
	fs.DurationVar(&c.timeout, "timeout", 5*time.Minute, "")
	fs.Float64Var(&c.maxUSD, "max-usd", 0, "")
	fs.StringVar(&c.tapePath, "tape", "", "")
	fs.BoolVar(&c.replay, "replay", false, "")
	fs.StringVar(&only, "only", "", "")
	fs.StringVar(&c.casesPath, "cases", "", "")
	fs.StringVar(&c.expectHarness, "expect-harness", "", "")
	fs.DurationVar(&c.progress, "progress", 30*time.Second, "")
	if err := fs.Parse(args[1:]); err != nil {
		return config{}, fmt.Errorf("%w: %v", errUsage, err)
	}
	if fs.NArg() > 0 {
		return config{}, fmt.Errorf("%w: unexpected %q", errUsage, fs.Arg(0))
	}
	for id := range strings.SplitSeq(only, ",") {
		if id = strings.TrimSpace(id); id != "" && !slices.Contains(c.only, id) {
			c.only = append(c.only, id)
		}
	}
	switch {
	case c.out == "":
		return config{}, fmt.Errorf("%w: --out is required", errUsage)
	case c.reps < 1 || c.concurrency < 1:
		return config{}, fmt.Errorf("%w: --reps and --concurrency must be at least 1", errUsage)
	case c.timeout <= 0 || c.progress <= 0:
		return config{}, fmt.Errorf("%w: --timeout and --progress must be positive", errUsage)
	case c.replay && c.tapePath == "":
		return config{}, fmt.Errorf("%w: --replay needs --tape", errUsage)
	case c.maxUSD < 0 || (!c.replay && c.maxUSD == 0):
		return config{}, fmt.Errorf("%w: --max-usd must be positive (it caps what live calls may bill)", errUsage)
	}
	switch {
	case provider != "":
		p, err := models.ParseProvider(provider)
		if err != nil {
			return config{}, fmt.Errorf("%w: %v", errUsage, err)
		}
		c.provider = p
	case c.model != "":
		p, ok := models.ProviderOf(catalog, c.model)
		if !ok {
			return config{}, fmt.Errorf("%w: --model %s is in no provider's catalog rows", errUsage, c.model)
		}
		c.provider = p
	default:
		c.provider = models.Anthropic
	}
	if !c.replay {
		if c.key = getenv(c.provider.KeyEnv()); c.key == "" {
			return config{}, fmt.Errorf("%w: set %s (or --replay a tape)", errUsage, c.provider.KeyEnv())
		}
	}
	return c, nil
}

// run is the command, its exit code returned.
func run(ctx context.Context, args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
		_, _ = fmt.Fprint(stdout, usage)
		return exitOK
	}
	if len(args) > 0 && args[0] == "sample" {
		return runSample(ctx, args[1:], stdout, stderr, getenv)
	}
	if len(args) > 0 && args[0] == "merge-labels" {
		return runMergeLabels(args[1:], stdout, stderr)
	}
	if len(args) == 1 && args[0] == "list" {
		names := make([]string, 0, len(registry))
		for name := range registry {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			info := registry[name].Info()
			_, _ = fmt.Fprintf(stdout, "%-18s %-8s %s\n", name, info.Role, info.Description)
		}
		return exitOK
	}
	catalog, err := ai.VendoredCatalog()
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return exitRefused
	}
	c, err := parse(args, catalog, getenv)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "%v\n\n%s", err, usage)
		return exitRefused
	}
	return execute(ctx, c, catalog, stdout, stderr)
}

func execute(ctx context.Context, c config, catalog *ai.Catalog, stdout, stderr io.Writer) int {
	refused := func(err error) int {
		_, _ = fmt.Fprintln(stderr, "foundry-evals:", err)
		return exitRefused
	}
	bound, err := models.Bind(models.Config{Provider: c.provider, Model: c.model, Key: c.key, Replay: c.replay}, catalog, c.eval.Info().Role)
	if err != nil {
		return refused(err)
	}
	o := runner.Options{
		Out: c.out, Reps: c.reps, Concurrency: c.concurrency, Timeout: c.timeout, MaxUSD: c.maxUSD,
		Only: c.only, ExpectHarness: c.expectHarness, Harness: runner.HarnessSources(), Model: bound,
		TapePath: c.tapePath, Progress: stderr, ProgressEvery: c.progress,
	}
	if c.casesPath != "" {
		if o.Cases, err = os.ReadFile(c.casesPath); err != nil {
			return refused(err)
		}
		o.CasesName = c.casesPath
	}
	if c.tapePath != "" {
		mode := tape.Record
		if c.replay {
			mode = tape.Replay
		}
		t, err := tape.Open(c.tapePath, mode)
		if err != nil {
			return refused(err)
		}
		defer func() { _ = t.Close() }()
		o.Tape = t
	}
	sum, err := runner.Run(ctx, c.eval, o)
	switch {
	case errors.Is(err, runner.ErrRefused), errors.Is(err, runner.ErrHarnessMismatch):
		return refused(err)
	case err != nil:
		_, _ = fmt.Fprintln(stderr, "foundry-evals: stopped mid-run (rows written are kept; run again to resume):", err)
		return exitUnscored
	}
	_, _ = fmt.Fprintf(stdout, "%s: %d scored (%d truncated), %d errors, %d not run; $%.4f billed; harness %s; %s\n",
		sum.Eval, sum.Counts.Before+sum.Counts.OK+sum.Counts.Truncated, sum.Counts.Truncated, sum.Counts.Errors,
		sum.Counts.NotRun, sum.Spend.BilledUSD, sum.HarnessSHA, c.out)
	if sum.Stopped == runner.StoppedMaxUSD {
		_, _ = fmt.Fprintf(stderr, "foundry-evals: stopped at --max-usd %.2f\n", c.maxUSD)
	}
	return exitCode(sum)
}

// exitCode is a finished run's code.
func exitCode(sum runner.Summary) int {
	switch {
	case sum.Stopped == runner.StoppedMaxUSD:
		return exitMaxUSD
	case sum.Counts.Errors > 0 || sum.Counts.NotRun > 0 || sum.Stopped == runner.StoppedInterrupted:
		return exitUnscored
	}
	return exitOK
}
