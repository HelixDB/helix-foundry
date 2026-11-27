// Package foundryfindingsworker measures each ontology's current load in the
// background and publishes insights, changes, decisions, leads and emerging
// patterns, every number of them from a recorded, replayable engine Read
// answer (decision discovery: backend/findings holds the pure core, the store
// the state, backend/findings/swarm the model half).
//
// Each tick it claims the ontologies owed a run (store.ClaimFoundryFindingRun:
// at most one run a workspace and four a replica, each a lease the run renews)
// and works each as phases:
//
//	A  re-check the open findings (agent and decision findings by replay,
//	   emerging ones on their series, detector ones against this run's detection)
//	B  `measures`: the catalogue; select at most 200 keys by priority, read them in
//	   batches on foundry-read's background lane, save them with their history points
//	C  detect against the baselines, gate the signals, register drifts in the
//	   notebook and step its hypotheses
//	D  the swarm (the model half), when an AI provider is usable
//	H  the hunt goals due: the criteria pass (code, $0) proves and re-checks
//	   leads; the weekly hunter proposes variants through the swarm
//	E  publish in batches, nothing if the load is no longer the current one
//
// It reads through foundry-read (backend.foundry_read.address) on the
// background lane at the sample-aware asked_at, never takes a boost, and defers
// while people use the database. With foundry.findings.enabled off it is a task
// that does nothing, so a host may list it everywhere.
//
// Known limits:
//   - Scale: a run reads at most 200 measures (≈ 300 to 600 Helix requests) and the
//     bound for a workspace's scheduled work is 20,000 requests a day, counted from the
//     store's runs where it can and in this process otherwise.
//   - A detector finding's identity is not stored with it, so the worker finds it by
//     fingerprint over the catalogue's identities (identity.go): a finding on an identity
//     it cannot derive gets no hysteresis.
package foundryfindingsworker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"go.uber.org/dig"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/helixdb/helix-foundry/backend/ai"
	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/findings"
	foundryreadv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundryread/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/ports"
	"github.com/helixdb/helix-foundry/backend/server/endpoint"
	"github.com/helixdb/helix-foundry/backend/server/tasks"
	"github.com/helixdb/helix-foundry/backend/store"
)

const Name = "foundry-findings-worker"

const (
	// pollInterval is how often the worker looks for ontologies owed a run.
	pollInterval = 30 * time.Second
	// runSlots is how many runs one replica works at once; huntPermits how many of them may
	// be in phase H, so full runs always keep two.
	runSlots    = 4
	huntPermits = 2
	// pruneEvery is how often the worker prunes stale and expired findings.
	pruneEvery = time.Hour
	// pruneLimit is how many rows one prune handles.
	pruneLimit = 500
)

// Deps are what the worker is built from.
type Deps struct {
	dig.In

	Cfg    *config.Config
	Logger *slog.Logger
	Health endpoint.Health `optional:"true"`
	DB     store.Store     `optional:"true"`
	// Plans says which workspaces' plans let them use their own AI provider.
	Plans ports.PlanReader `optional:"true"`
	// Swarm is the model half; nil leaves phase D and the hunter off, with every
	// other phase running.
	Swarm Swarm `optional:"true"`
}

// Task runs findings.
type Task struct {
	deps   Deps
	runner *runner
	conn   *grpc.ClientConn
	worker tasks.Worker
	// running holds the runs in flight.
	running sync.WaitGroup
}

// New is the worker on d's store, reading through foundry-read at backend.foundry_read.address.
// With foundry.findings.enabled off it is a task that waits for Stop and does nothing else: no run
// is claimed, and it needs no store.
func New(d Deps) (*Task, error) {
	cfg := d.Cfg.Foundry.Findings
	if !cfg.Enabled {
		return &Task{deps: d}, nil
	}
	if d.DB == nil {
		return nil, errors.New("foundry-findings-worker: db not configured")
	}
	if err := cfg.Validate(true); err != nil {
		return nil, fmt.Errorf("foundry-findings-worker: %w", err)
	}
	addr := d.Cfg.Read.Address
	if addr == "" {
		return nil, errors.New("foundry-findings-worker: backend.foundry_read.address is required: findings read through foundry-read")
	}
	// Connects lazily: foundry-read may start after the worker.
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, fmt.Errorf("foundry-findings-worker: foundry-read client for %s: %w", addr, err)
	}
	resolver, err := ai.NewResolver(d.Cfg, d.DB, d.Plans)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("foundry-findings-worker: %w", err)
	}
	r := &runner{
		db: d.DB, read: foundryreadv1.NewFoundryReadClient(conn), cfg: cfg, ai: resolver, swarm: d.Swarm, workerID: id.NewWorkerID(),
		lease: leaseFor, now: time.Now, newID: id.New, budget: newHelixBudget(), slots: make(chan struct{}, runSlots), hunts: make(chan struct{}, huntPermits),
		hostMonthlyMicros: cfg.Agent.MonthlyMicros(),
	}
	if rc, ok := d.DB.(requestCounter); ok {
		r.requests = rc
	}
	return &Task{deps: d, runner: r, conn: conn}, nil
}

func (t *Task) Name() string { return Name }

// Start claims runs every poll interval while it has a free slot; off, it only waits for Stop.
func (t *Task) Start(ctx context.Context) error {
	return t.worker.Run(ctx, Name, t.deps.Cfg.Foundry.Findings.HTTP.Listen, t.deps.Health, t.deps.Logger, func(ctx context.Context) error {
		if t.runner == nil {
			<-ctx.Done()
			return nil
		}
		tasks.Tick(ctx, pollInterval, func(ctx context.Context) { t.runner.tick(ctx, &t.running) })
		t.running.Wait()
		return nil
	})
}

// Stop stops claiming and ends the runs in flight, which record themselves incomplete.
func (t *Task) Stop(ctx context.Context) error {
	err := t.worker.Stop(ctx)
	if t.conn != nil {
		err = errors.Join(err, t.conn.Close())
	}
	return err
}

// runner works runs.
type runner struct {
	db       findingsStore
	read     foundryreadv1.FoundryReadClient
	cfg      config.FindingsConfig
	ai       aiResolver
	swarm    Swarm
	requests requestCounter
	budget   *helixBudget
	workerID string
	lease    time.Duration
	now      func() time.Time
	newID    func() string
	// slots hold the runs in flight; hunts the runs in phase H.
	slots chan struct{}
	hunts chan struct{}
	// hostMonthlyMicros is the month's cap when a workspace sets none.
	hostMonthlyMicros int64

	pruned    time.Time
	swarmMu   sync.Mutex
	swarmDay  map[string]findings.Day
	recheckMu sync.Mutex
	rechecks  map[string]recheckTally
}

type recheckTally struct {
	day string
	n   int
}

// aiResolver resolves a workspace's provider; *ai.Resolver is one.
type aiResolver interface {
	Resolve(ctx context.Context, workspaceID string) (ai.Resolved, error)
}

// tick prunes (hourly), then claims runs while it has free slots, each worked in its own goroutine.
func (r *runner) tick(ctx context.Context, running *sync.WaitGroup) {
	if r.now().Sub(r.pruned) >= pruneEvery {
		r.pruned = r.now()
		if stripped, deleted, err := r.db.PruneFoundryFindings(ctx, pruneLimit); err != nil {
			log.From(ctx).Error("prune findings failed", "err", err)
		} else if stripped+deleted > 0 {
			log.From(ctx).Info("pruned findings", "stripped", stripped, "deleted", deleted)
		}
	}
	for {
		select {
		case r.slots <- struct{}{}:
		default:
			return
		}
		claim, err := r.db.ClaimFoundryFindingRun(ctx, r.workerID, r.newID(), r.lease)
		if err != nil || claim == nil {
			<-r.slots
			if err != nil && ctx.Err() == nil {
				log.From(ctx).Error("claim findings run failed", "err", err)
			}
			return
		}
		slotsBusy.Inc()
		running.Add(1)
		go func() {
			defer running.Done()
			defer func() { <-r.slots; slotsBusy.Dec() }()
			defer func() {
				if p := recover(); p != nil {
					log.From(ctx).Error("findings run panicked", "run", claim.Run.ID, "panic", p)
					runsTotal.WithLabelValues("failed").Inc()
				}
			}()
			r.run(ctx, claim)
		}()
	}
}

// ranToday says the ontology's swarm ran on asked already (on this replica: the month's cap bounds the rest).
func (r *runner) ranToday(ontologyID string, asked findings.Day) bool {
	r.swarmMu.Lock()
	defer r.swarmMu.Unlock()
	return r.swarmDay[ontologyID] == asked
}

func (r *runner) markRan(ontologyID string, asked findings.Day) {
	r.swarmMu.Lock()
	defer r.swarmMu.Unlock()
	if r.swarmDay == nil {
		r.swarmDay = map[string]findings.Day{}
	}
	r.swarmDay[ontologyID] = asked
}
