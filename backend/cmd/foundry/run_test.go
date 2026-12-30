package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/helixdb/helix-foundry/backend/host/local"
	localmail "github.com/helixdb/helix-foundry/backend/host/local/mail"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/integration"
	foundryworkers "github.com/helixdb/helix-foundry/backend/server/workers"
	foundryenrichmentworker "github.com/helixdb/helix-foundry/backend/server/workers/foundry-enrichment-worker"
	"github.com/helixdb/helix-foundry/backend/slack/slackbot"
	"github.com/helixdb/helix-foundry/backend/store"
)

// part records its start and stop; it runs until its context ends, or
// fails at once with fail.
type part struct {
	name    string
	fail    error
	started chan struct{}
	log     *events
}

type events struct {
	mu   sync.Mutex
	list []string
}

func (e *events) add(s string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.list = append(e.list, s)
}

func (e *events) get() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.list)
}

func (p *part) Name() string { return p.name }

func (p *part) Start(ctx context.Context) error {
	close(p.started)
	if p.fail != nil {
		return p.fail
	}
	<-ctx.Done()
	return ctx.Err()
}

func (p *part) Stop(context.Context) error {
	p.log.add("stop " + p.name)
	return nil
}

func newParts(log *events, fail error, names ...string) []component {
	var parts []component
	for i, n := range names {
		p := &part{name: n, started: make(chan struct{}), log: log}
		if i == len(names)-1 {
			p.fail = fail
		}
		parts = append(parts, p)
	}
	return parts
}

func get(t *testing.T, url string) int {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// serve runs every part and the health listener, reports ready, and on
// shutdown stops the workers before the front end.
func TestServe(t *testing.T) {
	var pingErr error
	var mu sync.Mutex
	probes := newProbes(func(context.Context) error { mu.Lock(); defer mu.Unlock(); return pingErr },
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	url := "http://" + ln.Addr().String()
	log := &events{}
	parts := newParts(log, nil, "foundry", "foundry-read", "foundry-sync-worker")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, slog.New(slog.NewTextHandler(io.Discard, nil)), probes, ln, parts) }()
	for _, p := range parts {
		<-p.(*part).started
	}
	if code := get(t, url+"/healthz"); code != http.StatusOK {
		t.Fatalf("healthz = %d", code)
	}
	if code := get(t, url+"/metrics"); code != http.StatusOK {
		t.Fatalf("metrics = %d", code)
	}
	for deadline := time.Now().Add(5 * time.Second); get(t, url+"/readyz") != http.StatusOK; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("never ready")
		}
	}
	// Not ready while the database does not answer.
	mu.Lock()
	pingErr = errors.New("db down")
	mu.Unlock()
	if code := get(t, url+"/readyz"); code != http.StatusServiceUnavailable {
		t.Fatalf("readyz with the db down = %d", code)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := log.get(); !slices.Equal(got, []string{"stop foundry-sync-worker", "stop foundry-read", "stop foundry"}) {
		t.Fatalf("stops = %v", got)
	}
}

// A part that fails stops the install, with its error.
func TestServeStopsWhenAPartFails(t *testing.T) {
	probes := newProbes(func(context.Context) error { return nil }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	log := &events{}
	boom := errors.New("boom")
	err = serve(context.Background(), slog.New(slog.NewTextHandler(io.Discard, nil)), probes, ln,
		newParts(log, boom, "foundry", "foundry-ask-worker"))
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if got := log.get(); !slices.Equal(got, []string{"stop foundry-ask-worker", "stop foundry"}) {
		t.Fatalf("stops = %v", got)
	}
}

// The image's configuration builds foundry-read and every worker an install
// runs, from only what an install provides them. foundry-read listens as it
// is built: on loopback addresses of the test's own, as another package's
// tests may hold the image's, and only until the test ends.
func TestBuildWorkers(t *testing.T) {
	secrets(t)
	cfg, err := load("foundry.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Foundry.Read.GRPC.Listen, cfg.Foundry.Read.HTTP.Listen = freeAddr(t), freeAddr(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg.Foundry.Agent.HTTP.Listen, cfg.Foundry.Slack.HTTP.Listen = freeAddr(t), freeAddr(t)
	relayed := &slackbot.Relayed{DB: store.Unimplemented{}, Access: func(context.Context) (slackbot.RelayAccess, error) {
		return slackbot.RelayAccess{}, store.ErrNotFound
	}}
	parts, err := buildWorkers(cfg.foundry(), logger, newProbes(nil, logger), store.Unimplemented{}, aws.Config{Region: "us-east-1"}, nil,
		local.Databases{HelixURL: cfg.Local.HelixURL}, local.People{}, noSessions{}, relayed, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, p := range parts {
		names = append(names, p.Name())
		if p.Name() == "foundry-read" {
			t.Cleanup(func() { _ = p.Stop(context.Background()) })
		}
	}
	slices.Sort(names)
	want := []string{"foundry-agent-worker", "foundry-ask-worker", "foundry-automation-worker", "foundry-document-worker", "foundry-graph-worker",
		"foundry-ontology-worker", "foundry-read", "foundry-slack-worker", "foundry-sync-worker"}
	if !slices.Equal(names, want) {
		t.Fatalf("parts = %v, want %v", names, want)
	}

	// With foundry.heal.enabled, the heal worker runs too; off (above), it
	// isn't built, and nor are the Assistant's, automations' and Slack's off.
	heal := cfg.foundry()
	heal.Foundry.Heal.Enabled = true
	heal.Foundry.Read.GRPC.Listen, heal.Foundry.Read.HTTP.Listen = freeAddr(t), freeAddr(t)
	heal.Foundry.Agent.Enabled, heal.Foundry.Automations.Enabled, heal.Foundry.Slack.Enabled = false, false, false
	parts, err = buildWorkers(heal, logger, newProbes(nil, logger), store.Unimplemented{}, aws.Config{Region: "us-east-1"}, nil,
		local.Databases{HelixURL: cfg.Local.HelixURL}, local.People{}, noSessions{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	names = nil
	for _, p := range parts {
		names = append(names, p.Name())
		switch p.Name() {
		case "foundry-read", "foundry-heal-worker":
			t.Cleanup(func() { _ = p.Stop(context.Background()) })
		}
	}
	slices.Sort(names)
	want = []string{"foundry-ask-worker", "foundry-document-worker", "foundry-graph-worker", "foundry-heal-worker", "foundry-ontology-worker", "foundry-read",
		"foundry-sync-worker"}
	if !slices.Equal(names, want) {
		t.Fatalf("parts with heal = %v, want %v", names, want)
	}
	// Every worker of the module's list is one an install runs, or leaves
	// out, on purpose.
	for _, w := range foundryworkers.All() {
		if _, known := installs(w.Name, heal, false); !known {
			t.Errorf("nothing says whether an install runs %s", w.Name)
		}
	}
	if run, _ := installs(foundryenrichmentworker.Name, heal, true); run {
		t.Error("an install runs People enrichment's worker, with no lookup provider")
	}

	// With local.mail, the emails' worker runs too, on the install's site;
	// the mail and Host.SendsMail never disagree.
	cfg.Local.Mail = localmail.Config{Host: "smtp.example.com", From: "foundry@example.com", To: "ada@example.com"}
	mailed := cfg.foundry()
	mailed.Foundry.Read.GRPC.Listen, mailed.Foundry.Read.HTTP.Listen = freeAddr(t), freeAddr(t)
	mailed.Foundry.Agent.Enabled, mailed.Foundry.Automations.Enabled, mailed.Foundry.Slack.Enabled = false, false, false
	if !mailed.Host.SendsMail() || mailed.Foundry.Notify.SiteURL != "http://localhost:3000" {
		t.Fatalf("host %+v, site_url %q", mailed.Host, mailed.Foundry.Notify.SiteURL)
	}
	if _, err := buildWorkers(mailed, logger, newProbes(nil, logger), store.Unimplemented{}, aws.Config{Region: "us-east-1"}, nil,
		local.Databases{HelixURL: cfg.Local.HelixURL}, local.People{}, noSessions{}, nil, nil); err == nil {
		t.Fatal("built the workers of an install that says it emails, without its mail")
	}
	parts, err = buildWorkers(mailed, logger, newProbes(nil, logger), store.Unimplemented{}, aws.Config{Region: "us-east-1"}, nil,
		local.Databases{HelixURL: cfg.Local.HelixURL}, local.People{}, noSessions{}, nil, local.Mail{})
	if err != nil {
		t.Fatal(err)
	}
	names = nil
	for _, p := range parts {
		names = append(names, p.Name())
		if p.Name() == "foundry-read" {
			t.Cleanup(func() { _ = p.Stop(context.Background()) })
		}
	}
	if !slices.Contains(names, "foundry-notify-worker") {
		t.Fatalf("parts with mail = %v", names)
	}
	if _, err := buildWorkers(heal, logger, newProbes(nil, logger), store.Unimplemented{}, aws.Config{Region: "us-east-1"}, nil,
		local.Databases{HelixURL: cfg.Local.HelixURL}, local.People{}, noSessions{}, nil, local.Mail{}); err == nil {
		t.Fatal("built the emails' worker for an install that says it sends none")
	}
}

// noSessions opens none: the workers are built, never run.
type noSessions struct{}

func (noSessions) Session(context.Context, ports.Actor, integration.ConfirmMode) (integration.Session, error) {
	return integration.Session{}, errors.New("no sessions in this test")
}
