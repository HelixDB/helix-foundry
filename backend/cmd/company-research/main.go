// Command company-research runs the onboarding wizard's company research on
// its own: for each company domain it reads the public website, has a model
// say who the company is and what the website doesn't, takes the model's own
// best guess as each question's answer, and drafts the goal of the company's
// ontology. The website read, prompts, models and parsers are the wizard's
// (packages companyresearch and calls), so a record holds what a person at
// that company would see if they changed nothing. It needs no database,
// workspace or sign-in.
//
//	printf 'acme.com\n' | ANTHROPIC_API_KEY=… company-research --out research.jsonl --max-usd 1
//
// It reads one domain, address or email a line from stdin (blank lines and
// lines starting with # skipped) and appends one JSON record a company to
// --out. Run again with the same --out it skips the companies that have a
// goal and tries the others again, whose newest record is then their last.
// It stops starting calls once the next one's worst case could pass
// --max-usd, which is this run's alone.
//
// It exits 0 when every company has a goal, 1 when some don't, and 2 when it
// couldn't start.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/onboarding/companyresearch"
	"github.com/helixdb/helix-foundry/backend/onboarding/companyresearch/calls"
	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
)

const (
	exitDone       = 0
	exitUnfinished = 1
	exitRefused    = 2
	// callDeadline bounds one model call and its retry, as the API's request
	// does.
	callDeadline = 55 * time.Second
	keyEnv       = "ANTHROPIC_API_KEY"
)

// Record is what is known of one company: Error is why it has no Goal, ""
// when it has one.
type Record struct {
	Domain   string                    `json:"domain"`
	Research *companyresearch.Research `json:"research,omitempty"`
	// Goal is drafted with each question answered by its best guess.
	Goal      *companyresearch.Goal `json:"goal,omitempty"`
	USDMicros int64                 `json:"usd_micros"`
	Error     string                `json:"error,omitempty"`
}

// siteReader reads a company's public website (companyresearch.Fetcher).
type siteReader interface {
	Fetch(ctx context.Context, domain string) companyresearch.Site
}

// researcher researches companies on one model, within one budget.
type researcher struct {
	sites   siteReader
	binding llm.Binding
	budget  *budget
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdin, os.Stderr, os.Getenv)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdin io.Reader, stderr io.Writer, getenv func(string) string) int {
	flags := flag.NewFlagSet("company-research", flag.ContinueOnError)
	flags.SetOutput(stderr)
	out := flags.String("out", "", "the JSON Lines file to append records to (required)")
	maxUSD := flags.Float64("max-usd", 0, "the most this run may spend on the model (required)")
	concurrency := flags.Int("concurrency", 4, "companies researched at once")
	model := flags.String("model", "", "the Claude model (default: the wizard's)")
	if err := flags.Parse(args); err != nil {
		return exitRefused
	}
	refuse := func(err error) int {
		_, _ = fmt.Fprintln(stderr, "company-research:", err)
		return exitRefused
	}
	switch {
	case *out == "" || *maxUSD <= 0 || *concurrency < 1 || flags.NArg() > 0:
		return refuse(errors.New("--out, a positive --max-usd and a --concurrency of at least 1 are required, and domains come on stdin"))
	case getenv(keyEnv) == "":
		return refuse(errors.New("set " + keyEnv))
	}
	binding, err := bind(*model, getenv(keyEnv))
	if err != nil {
		return refuse(err)
	}
	domains, refused, err := readDomains(stdin)
	if err != nil {
		return refuse(fmt.Errorf("read the domains: %w", err))
	}
	for _, why := range refused {
		_, _ = fmt.Fprintln(stderr, "skipped", why)
	}
	file, err := os.OpenFile(*out, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return refuse(err)
	}
	defer func() { _ = file.Close() }()
	done, err := finished(file)
	if err != nil {
		return refuse(fmt.Errorf("read %s: %w", *out, err))
	}
	r := researcher{sites: companyresearch.NewFetcher(), binding: binding, budget: &budget{left: int64(*maxUSD * 1e6)}}
	failed, err := r.all(ctx, domains, done, *concurrency, file, stderr)
	_, _ = fmt.Fprintf(stderr, "%d of %d companies have a goal; $%.4f spent\n", len(domains)-failed, len(domains), float64(r.budget.spent)/1e6)
	switch {
	case err != nil:
		_, _ = fmt.Fprintln(stderr, "company-research:", err)
		return exitUnfinished
	case failed > 0 || len(refused) > 0:
		return exitUnfinished
	}
	return exitDone
}

// bind is the wizard's model on Helix's own provider, or name's.
func bind(name, key string) (llm.Binding, error) {
	catalog, err := ai.VendoredCatalog()
	if err != nil {
		return llm.Binding{}, err
	}
	models, _ := ai.Suggested(ai.KindAnthropic)
	if name != "" {
		models.Extract.Name = name
	}
	if _, ok := catalog.Lookup(ai.KindAnthropic, models.Extract.Name); !ok {
		return llm.Binding{}, fmt.Errorf("no price for the model %q", models.Extract.Name)
	}
	return llm.NewFor(ai.Resolved{Settings: ai.Settings{Provider: ai.Anthropic{}, Models: models}, Key: engine.NewModelKey(key),
		CallTimeout: config.Defaults().Foundry.AI.CallTimeout}, catalog, ai.RoleExtract)
}

// readDomains are the companies r names, one a line, each once and in order,
// and a sentence for each line that names none.
func readDomains(r io.Reader) (domains, refused []string, err error) {
	seen := map[string]bool{}
	lines := bufio.NewScanner(r)
	for lines.Scan() {
		line := strings.TrimSpace(lines.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		domain, err := companyresearch.NormalizeDomain(line)
		switch {
		case err != nil:
			refused = append(refused, fmt.Sprintf("%q: %v", line, err))
		case !seen[domain]:
			seen[domain] = true
			domains = append(domains, domain)
		}
	}
	return domains, refused, lines.Err()
}

// finished are the companies r's records hold a goal of.
func finished(r io.Reader) (map[string]bool, error) {
	done := map[string]bool{}
	for records := json.NewDecoder(r); ; {
		var record Record
		switch err := records.Decode(&record); {
		case errors.Is(err, io.EOF):
			return done, nil
		case err != nil:
			return nil, err
		case record.Goal != nil:
			done[record.Domain] = true
		}
	}
}

// all researches the domains not done, at most concurrency at once, writing
// each record as it ends, and counts the ones left without a goal. An
// interrupted run starts no other company; err is a record not written.
func (r researcher) all(ctx context.Context, domains []string, done map[string]bool, concurrency int, out, progress io.Writer) (failed int, err error) {
	var (
		workers sync.WaitGroup
		mu      sync.Mutex
		slots   = make(chan struct{}, concurrency)
	)
	for _, domain := range domains {
		if done[domain] {
			continue
		}
		slots <- struct{}{}
		workers.Add(1)
		go func() {
			defer func() { <-slots; workers.Done() }()
			record := r.company(ctx, domain)
			line, encodeErr := json.Marshal(record)
			mu.Lock()
			defer mu.Unlock()
			if encodeErr == nil {
				_, encodeErr = out.Write(append(line, '\n'))
			}
			err = errors.Join(err, encodeErr)
			if record.Goal == nil {
				failed++
				_, _ = fmt.Fprintf(progress, "%s: %s\n", domain, record.Error)
				return
			}
			_, _ = fmt.Fprintf(progress, "%s: %s\n", domain, record.Goal.Name)
		}()
	}
	workers.Wait()
	return failed, err
}

// company researches domain and drafts its goal from the best guesses. A
// company whose goal failed keeps its research.
func (r researcher) company(ctx context.Context, domain string) Record {
	record := Record{Domain: domain}
	if ctx.Err() != nil {
		record.Error = "stopped before it started"
		return record
	}
	site := r.sites.Fetch(ctx, domain)
	research, failure := spend(ctx, r.budget, calls.Research(r.binding, domain, site), &record.USDMicros)
	if failure != "" {
		record.Error = "research: " + failure
		return record
	}
	record.Research = &research
	answers := make(map[string]string, len(research.Questions))
	for _, q := range research.Questions {
		answers[q.ID] = q.BestGuess
	}
	goal, failure := spend(ctx, r.budget, calls.Goal(r.binding, domain, research, answers, ""), &record.USDMicros)
	if failure != "" {
		record.Error = "goal: " + failure
		return record
	}
	record.Goal = &goal
	return record
}

// spend runs call within b, adding what it cost to micros. One out of time
// is charged its worst case, as what it had used may not have been said.
func spend[T any](ctx context.Context, b *budget, call calls.Call[T], micros *int64) (out T, failure string) {
	worst := call.Worst()
	if !b.reserve(worst) {
		return out, "--max-usd reached"
	}
	ctx, cancel := context.WithTimeout(ctx, callDeadline)
	defer cancel()
	out, cost, failure := call.Run(ctx)
	if failure == llm.FailureTimeout {
		cost = max(cost, worst)
	}
	b.settle(worst, cost)
	*micros += cost
	return out, failure
}

// budget is what a run may still spend, in millionths of a US dollar: a
// call's worst case is taken before it is made, and what it didn't use given
// back.
type budget struct {
	mu          sync.Mutex
	left, spent int64
}

func (b *budget) reserve(worst int64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if worst > b.left {
		return false
	}
	b.left -= worst
	return true
}

func (b *budget) settle(worst, cost int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.left += worst - cost
	b.spent += cost
}
