package foundrysyncworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/data/syncer"
	foundryplan "github.com/helixdb/helix-foundry/backend/host/ports/plan"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
	"github.com/helixdb/helix-foundry/backend/workspace/allowance/allowancetest"
)

// queue hands out its syncs in order and records what each attempt ended with.
type queue struct {
	mu        sync.Mutex
	pending   []*model.ConnectorSync
	outcomes  map[string]model.ConnectorSyncOutcome
	renewals  int
	loseLease bool
	// due is how many connectors the scheduler finds due; each call queues up to its limit.
	due        int
	dueCalls   int
	replaced   []*model.ReplacedSnapshot
	replacedBy time.Time
	pinned     []string
	// replacedErr and pinnedErr fail the sweep's lists; loadHolds are the
	// snapshots current loads hold, and jobEnds ends the live load job
	// between the sweep's two lists (endJob).
	replacedErr, pinnedErr error
	loadHolds              []string
	jobEnds                bool
	forgotten              []string
	expired                []*model.ConnectorChangeBatch
	refreshes              []*model.FoundryOntology
	// rereads are the ontologies owed a re-read, in id order; rereadable
	// those QueueFoundryReread queues, and reread what it was offered.
	rereads    []*model.FoundryOntology
	rereadable map[string]bool
	// waits are the ontologies with a load that waits for its workspace's AI,
	// in id order; wakeable those QueueFoundryAllowanceWake goes on with, and
	// woken what it was offered.
	waits     []*model.FoundryOntology
	wakeable  map[string]bool
	woken     []string
	reread    []rereadOffer
	queueable map[string]bool
	// offered are the ontologies a refresh was offered to the queue for, and
	// kinds the job each was offered as.
	offered  []string
	kinds    []model.FoundryGraphJobKind
	stranded []*model.Connector
	// strandedKinds are the kinds the release tick asked about; strandedErr
	// fails that list.
	strandedKinds []string
	strandedErr   error
	// cancelledReads are the cancelled first reads the release tick lists,
	// cancelledErr fails that list, and cancelledWithin is the window asked.
	cancelledReads  []*model.Connector
	cancelledErr    error
	cancelledWithin time.Duration
	// purges are the purge rows, in age order; held the documents a live
	// load holds, and purgedBy the before the sweep last listed them with.
	purges   []*model.FoundryDocumentPurge
	held     []string
	purgedBy time.Time
	// eventsAfter is what the scheduler said an event source with a live sync waits.
	eventsAfter time.Duration
	// connectors are the stored connectors by id; connectorErr fails every read of one.
	connectors   map[string]*model.Connector
	connectorErr error
	// eventPurges is what the event sources' purge sees (purge_events_test.go).
	*eventPurges
	// finishErrs fail the next finishes, one each; a finish or a requeue
	// with its context done fails as the database's would. requeued are
	// the syncs given back uncounted.
	finishErrs  []error
	requeued    []string
	requeueErrs []error
	// statuses are what GetConnectorSync reads of a sync, by id; live are the
	// connectors with a live sync.
	statuses map[string]model.ConnectorSyncStatus
	live     map[string]bool
}

func (q *queue) GetConnectorSync(_ context.Context, _, id string) (*model.ConnectorSync, error) {
	status, ok := q.statuses[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	return &model.ConnectorSync{ID: id, Status: status}, nil
}

func (q *queue) GetActiveConnectorSync(_ context.Context, _, connectorID string) (*model.ConnectorSync, error) {
	if !q.live[connectorID] {
		return nil, store.ErrNotFound
	}
	return &model.ConnectorSync{ConnectorID: connectorID, Status: model.ConnectorSyncQueued}, nil
}

func (q *queue) GetConnector(_ context.Context, _, id string) (*model.Connector, error) {
	if q.connectorErr != nil {
		return nil, q.connectorErr
	}
	c, ok := q.connectors[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	return c, nil
}

// ListFoundryDocumentPurges returns the purge rows before before that no live load holds, as the provider does.
func (q *queue) ListFoundryDocumentPurges(_ context.Context, before time.Time, limit int) ([]*model.FoundryDocumentPurge, error) {
	q.purgedBy = before
	var out []*model.FoundryDocumentPurge
	for _, p := range q.purges {
		if p.CreatedAt.Before(before) && !slices.Contains(q.held, p.DocumentID) && len(out) < limit {
			out = append(out, p)
		}
	}
	return out, nil
}

func (q *queue) DeleteFoundryDocumentPurge(_ context.Context, documentID string) error {
	q.forgotten = append(q.forgotten, documentID)
	q.purges = slices.DeleteFunc(q.purges, func(p *model.FoundryDocumentPurge) bool { return p.DocumentID == documentID })
	return nil
}

// prefixes is a document bucket recording deleted prefixes; refuse fails
// the next delete of each prefix it counts down.
type prefixes struct {
	deleted []string
	refuse  map[string]int
}

func (p *prefixes) DeletePrefix(_ context.Context, prefix string) error {
	if p.refuse[prefix] > 0 {
		p.refuse[prefix]--
		return errors.New("slow down")
	}
	p.deleted = append(p.deleted, prefix)
	return nil
}

func (q *queue) ListCancelledFirstReads(_ context.Context, kinds []string, within time.Duration, _ int) ([]*model.Connector, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.cancelledWithin = within
	if q.cancelledErr != nil {
		return nil, q.cancelledErr
	}
	return q.cancelledReads, nil
}

func (q *queue) ListStrandedConnectorCursors(_ context.Context, kinds []string, _ int) ([]*model.Connector, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.strandedKinds = kinds
	if q.strandedErr != nil {
		return nil, q.strandedErr
	}
	return q.stranded, nil
}

// releases records the connectors released; refuse fails those named.
type releases struct {
	released []string
	refuse   map[string]bool
}

func (r *releases) Release(_ context.Context, c *model.Connector) error {
	if r.refuse[c.ID] {
		return errors.New("connection refused")
	}
	r.released = append(r.released, c.ID)
	return nil
}

func (q *queue) QueueDueConnectorSyncs(_ context.Context, limit int, eventsAfter time.Duration) (int, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.dueCalls++
	q.eventsAfter = eventsAfter
	n := min(q.due, limit)
	q.due -= n
	return n, nil
}

// ListReplacedSnapshots pages q.replaced, which are in age order, leaving out
// those a current load holds (q.loadHolds), as the store does.
func (q *queue) ListReplacedSnapshots(_ context.Context, before time.Time, after model.ReplacedSnapshotCursor, limit int) (
	[]*model.ReplacedSnapshot, model.ReplacedSnapshotCursor, error) {
	if q.replacedErr != nil {
		return nil, model.ReplacedSnapshotCursor{}, q.replacedErr
	}
	defer q.endJob()
	q.replacedBy = before
	var out []*model.ReplacedSnapshot
	looked := 0
	for _, r := range q.replaced {
		if !r.ReplacedAt.Before(before) || r.ReplacedAt.Before(after.ReplacedAt) || r.ReplacedAt.Equal(after.ReplacedAt) && r.ID <= after.ID ||
			slices.Contains(q.forgotten, r.ID) {
			continue
		}
		if !slices.Contains(q.loadHolds, r.S3Key) {
			out = append(out, r)
		}
		if looked++; looked == limit {
			return out, model.ReplacedSnapshotCursor{ReplacedAt: r.ReplacedAt, ID: r.ID}, nil
		}
	}
	return out, model.ReplacedSnapshotCursor{}, nil
}

func (q *queue) DeleteReplacedSnapshot(_ context.Context, id string) error {
	q.forgotten = append(q.forgotten, id)
	return nil
}

func (q *queue) ListPinnedSnapshotKeys(context.Context) ([]string, error) {
	defer q.endJob()
	return q.pinned, q.pinnedErr
}

// endJob ends the live load job after either of the sweep's lists, with
// jobEnds: its load becomes current and holds what the job read.
func (q *queue) endJob() {
	if q.jobEnds {
		q.loadHolds, q.pinned, q.jobEnds = q.pinned, nil, false
	}
}

func (q *queue) ListExpiredChangeBatches(context.Context, time.Time, int) ([]*model.ConnectorChangeBatch, error) {
	return q.expired, nil
}

func (q *queue) DeleteConnectorChangeBatch(_ context.Context, id string) error {
	q.forgotten = append(q.forgotten, id)
	return nil
}

// ListDueFoundryRefreshes pages q.refreshes, which are in due order.
func (q *queue) ListDueFoundryRefreshes(_ context.Context, afterDue time.Time, afterID string, limit int) ([]*model.FoundryOntology, error) {
	var out []*model.FoundryOntology
	for _, o := range q.refreshes {
		due := *o.RefreshDueAt
		if !afterDue.IsZero() && (due.Before(afterDue) || due.Equal(afterDue) && o.ID <= afterID) {
			continue
		}
		if len(out) == limit {
			break
		}
		out = append(out, o)
	}
	return out, nil
}

func (q *queue) QueueFoundryRefresh(_ context.Context, _, ontologyID string, job *model.FoundryGraphJob) (bool, error) {
	q.offered = append(q.offered, ontologyID)
	q.kinds = append(q.kinds, job.Kind)
	return q.queueable[ontologyID], nil
}

// rereadOffer is one QueueFoundryReread call.
type rereadOffer struct {
	ontology string
	classes  []string
	budget   model.FoundryGraphBudget
	at       time.Time
}

// ListFoundryRereads pages q.rereads by id.
func (q *queue) ListFoundryRereads(_ context.Context, classes []string, afterID string, limit int) ([]*model.FoundryOntology, error) {
	var out []*model.FoundryOntology
	for _, o := range q.rereads {
		if o.ID > afterID && len(out) < limit {
			out = append(out, o)
		}
	}
	return out, nil
}

func (q *queue) QueueFoundryReread(_ context.Context, _, ontologyID string, classes []string, job *model.FoundryGraphJob,
	budget model.FoundryGraphBudget, now time.Time) (bool, error) {
	if job.ID == "" {
		return false, errors.New("a re-read needs a job id")
	}
	q.reread = append(q.reread, rereadOffer{ontologyID, classes, budget, now})
	return q.rereadable[ontologyID], nil
}

// ListFoundryAllowanceWaits pages q.waits by id.
func (q *queue) ListFoundryAllowanceWaits(_ context.Context, afterID string, limit int) ([]*model.FoundryOntology, error) {
	var out []*model.FoundryOntology
	for _, o := range q.waits {
		if o.ID > afterID && len(out) < limit {
			out = append(out, o)
		}
	}
	return out, nil
}

func (q *queue) QueueFoundryAllowanceWake(_ context.Context, _, ontologyID, jobID string, _ model.FoundryGraphBudget) (bool, error) {
	if jobID == "" {
		return false, errors.New("a wake needs a job id")
	}
	q.woken = append(q.woken, ontologyID)
	return q.wakeable[ontologyID], nil
}

// objects is a bucket recording deletes.
type objects struct{ deleted []string }

func (o *objects) Delete(_ context.Context, key string) error {
	o.deleted = append(o.deleted, key)
	return nil
}

func (o *objects) DeletePrefix(_ context.Context, prefix string) error {
	o.deleted = append(o.deleted, prefix)
	return nil
}

func (q *queue) ClaimConnectorSync(_ context.Context, owner string, _ time.Duration, _ int) (*model.ConnectorSync, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.pending) == 0 {
		return nil, nil
	}
	next := q.pending[0]
	q.pending = q.pending[1:]
	next.LeaseOwner = &owner
	return next, nil
}

func (q *queue) RenewConnectorSyncLease(context.Context, string, string, time.Duration) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.renewals++
	if q.loseLease {
		return store.ErrNotFound
	}
	return nil
}

func (q *queue) FinishConnectorSync(ctx context.Context, id, _ string, outcome model.ConnectorSyncOutcome) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(q.finishErrs) > 0 {
		err := q.finishErrs[0]
		q.finishErrs = q.finishErrs[1:]
		return err
	}
	q.outcomes[id] = outcome
	return nil
}

func (q *queue) RequeueConnectorSync(ctx context.Context, id, _ string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(q.requeueErrs) > 0 {
		err := q.requeueErrs[0]
		q.requeueErrs = q.requeueErrs[1:]
		return err
	}
	q.requeued = append(q.requeued, id)
	return nil
}

type runner func(ctx context.Context, sync *model.ConnectorSync) (syncer.Result, error)

func (r runner) Run(ctx context.Context, sync *model.ConnectorSync) (syncer.Result, error) {
	return r(ctx, sync)
}

var now = time.Date(2026, time.October, 17, 12, 0, 0, 0, time.UTC)

// hosted is the configuration a hosted worker needs: whose key new work runs
// on without one of the workspace's own.
func hosted() config.Config {
	cfg := config.Defaults()
	cfg.Foundry.AI.Default = config.AIDefault{Provider: "anthropic", Models: config.AIModels{
		Draft: "claude-opus-5-5", Ask: "claude-sonnet-5-5", Extract: "claude-haiku-5-5", Verify: "claude-sonnet-5-5"}}
	return cfg
}

func newTask(q *queue, r runner) *Task {
	return &Task{
		cfg: config.SyncConfig{Lease: 30 * time.Millisecond, Timeout: time.Minute, MaxAttempts: 3, ScheduleBatch: 2,
			ReplacedSnapshotGrace: time.Hour, ChangeRetention: 24 * time.Hour},
		deps:  Deps{Cfg: &config.Config{Foundry: config.Foundry{Graph: config.GraphConfig{MonthlyUSD: 100}}}},
		queue: q, runner: r, workerID: "worker-1", now: func() time.Time { return now }, jitter: func() float64 { return 0 },
		snapshots: &objects{}, documents: &prefixes{}, lag: &observed{},
		spacing: model.EventSyncSpacing{After: time.Minute, PerMillionRows: 10 * time.Minute},
		slots:   make(chan struct{}, 1),
		meter:   (&allowancetest.Ledger{}).Meter(), models: allowancetest.Key(ai.SourceHelix),
	}
}

// drainWait drains, then waits for the syncs it claimed to record their ends.
func (t *Task) drainWait(ctx context.Context) {
	t.drain(ctx)
	t.running.Wait()
}

// observed records a histogram's observations.
type observed struct{ values []float64 }

func (o *observed) Observe(v float64) { o.values = append(o.values, v) }

// planNamed is one of the default catalog's plans.
func planNamed(t *testing.T, code string) *foundryplan.Plan {
	t.Helper()
	c, err := foundryplan.NewCatalog(config.DefaultPlans())
	if err != nil {
		t.Fatal(err)
	}
	return c.Get(code)
}

func done(rows int64) runner {
	return func(context.Context, *model.ConnectorSync) (syncer.Result, error) {
		return syncer.Result{Rows: rows}, nil
	}
}

func failing(err error) runner {
	return func(context.Context, *model.ConnectorSync) (syncer.Result, error) { return syncer.Result{}, err }
}

func newQueue(syncs ...*model.ConnectorSync) *queue {
	return &queue{pending: syncs, outcomes: map[string]model.ConnectorSyncOutcome{}, eventPurges: &eventPurges{}}
}

func TestFoundrySyncWorker(t *testing.T) {
	t.Run("records rows of a successful sync", func(t *testing.T) {
		q := newQueue(&model.ConnectorSync{ID: "s1", Attempts: 1})
		newTask(q, done(42)).drainWait(context.Background())
		got := q.outcomes["s1"]
		if got.Status != model.ConnectorSyncSucceeded || *got.RowsSynced != 42 {
			t.Fatalf("outcome = %+v", got)
		}
	})
	// What a source gave nothing about never fails a sync, and a retry says only why it waits.
	t.Run("says which periods its source gave nothing about", func(t *testing.T) {
		gaps := []string{"returns: no report (2026-10-01 to 2026-10-31)", "fees: no report (2026-12-01)"}
		for _, tc := range []struct {
			attempts int
			err      error
			status   model.ConnectorSyncStatus
			want     string
		}{
			{1, nil, model.ConnectorSyncSucceeded, gaps[0] + "\n" + gaps[1]},
			{1, &syncer.Failure{Message: "orders is over a limit", TablesFailed: true}, model.ConnectorSyncFailed, "orders is over a limit\n" + gaps[0] + "\n" + gaps[1]},
			{1, &syncer.Failure{Message: "the source is busy"}, "", "the source is busy"},
		} {
			q := newQueue(&model.ConnectorSync{ID: "s1", Attempts: tc.attempts})
			newTask(q, func(context.Context, *model.ConnectorSync) (syncer.Result, error) {
				return syncer.Result{Rows: 42, Gaps: gaps}, tc.err
			}).drainWait(context.Background())
			if got := q.outcomes["s1"]; got.Status != tc.status || got.Error != tc.want || (got.RetryAt != nil) != (tc.status == "") {
				t.Fatalf("outcome = %+v, want %q", got, tc.want)
			}
		}
	})
	// A sync is queued as a change read; on Free, or with no cursor yet, it reads in full, and the history must say so.
	t.Run("records the mode the sync read with", func(t *testing.T) {
		q := newQueue(&model.ConnectorSync{ID: "s1", Attempts: 1, Mode: model.ConnectorSyncChanges})
		newTask(q, func(context.Context, *model.ConnectorSync) (syncer.Result, error) {
			return syncer.Result{Mode: model.ConnectorSyncFull}, nil
		}).drainWait(context.Background())
		if got := q.outcomes["s1"]; got.Mode != model.ConnectorSyncFull {
			t.Fatalf("outcome mode = %q, want full", got.Mode)
		}
	})
	// A blip is retried after a backoff that doubles with each attempt.
	t.Run("retries a transient failure with backoff", func(t *testing.T) {
		q := newQueue(&model.ConnectorSync{ID: "s1", Attempts: 2})
		newTask(q, failing(&syncer.Failure{Message: "could not reach Stripe; the sync will retry"})).drainWait(context.Background())
		got := q.outcomes["s1"]
		if got.RetryAt == nil || !got.RetryAt.Equal(now.Add(2*time.Minute)) || got.Error != "could not reach Stripe; the sync will retry" {
			t.Fatalf("outcome = %+v", got)
		}
	})
	// A rate limit refuses every attempt until it lifts; retrying sooner spends an attempt and asks while limited.
	t.Run("retries a rate limit once it lifts", func(t *testing.T) {
		for name, c := range map[string]struct{ lifts, want time.Duration }{
			"later than the backoff":    {40 * time.Minute, 40 * time.Minute},
			"sooner than the backoff":   {10 * time.Second, 2 * time.Minute},
			"past the longest it waits": {48 * time.Hour, maxRateLimitWait},
		} {
			t.Run(name, func(t *testing.T) {
				q := newQueue(&model.ConnectorSync{ID: "s1", Attempts: 2})
				limit := &connector.RefusedError{Message: "this token has used up its GitHub rate limit",
					Err: &connector.RateLimitError{Until: now.Add(c.lifts)}}
				newTask(q, failing(&syncer.Failure{Message: limit.Message, Err: limit})).drain(context.Background())
				if got := q.outcomes["s1"]; got.RetryAt == nil || !got.RetryAt.Equal(now.Add(c.want)) {
					t.Fatalf("outcome = %+v, want a retry in %v", got, c.want)
				}
			})
		}
	})
	t.Run("fails a permanent failure at once", func(t *testing.T) {
		q := newQueue(&model.ConnectorSync{ID: "s1", Attempts: 1})
		newTask(q, failing(&syncer.Failure{Message: "this connector needs Foundry Pro", Permanent: true})).drainWait(context.Background())
		got := q.outcomes["s1"]
		if got.Status != model.ConnectorSyncFailed || got.RetryAt != nil || got.Error != "this connector needs Foundry Pro" {
			t.Fatalf("outcome = %+v", got)
		}
	})
	t.Run("gives up after the last attempt", func(t *testing.T) {
		q := newQueue(&model.ConnectorSync{ID: "s1", Attempts: 3})
		newTask(q, failing(errors.New("boom"))).drainWait(context.Background())
		got := q.outcomes["s1"]
		if got.Status != model.ConnectorSyncFailed || !strings.Contains(got.Error, "gave up after 3 attempts") {
			t.Fatalf("outcome = %+v", got)
		}
	})
	t.Run("drains every due sync", func(t *testing.T) {
		q := newQueue(&model.ConnectorSync{ID: "s1", Attempts: 1}, &model.ConnectorSync{ID: "s2", Attempts: 1})
		newTask(q, done(1)).drainWait(context.Background())
		if len(q.outcomes) != 2 {
			t.Fatalf("outcomes = %v", q.outcomes)
		}
	})
	// A sync cancelled (CancelConnectorSync), or whose lease another worker
	// took, is no longer this attempt's: it stops writing, and records no end
	// over the cancel's or the other worker's.
	t.Run("cancels the attempt when the lease is lost", func(t *testing.T) {
		q := newQueue(&model.ConnectorSync{ID: "s1", Attempts: 1})
		q.loseLease = true
		newTask(q, func(ctx context.Context, _ *model.ConnectorSync) (syncer.Result, error) {
			<-ctx.Done()
			return syncer.Result{}, ctx.Err()
		}).drainWait(context.Background())
		if q.renewals == 0 {
			t.Fatal("lease was never renewed")
		}
		if len(q.outcomes) != 0 || len(q.requeued) != 0 {
			t.Fatalf("outcomes %v, requeued %v: want none recorded", q.outcomes, q.requeued)
		}
	})
	// A first CDC read that someone cancels stored no cursor: its slot is
	// given back here, as a first read that fails for good gives it back,
	// unless the lease went to another worker or a sync behind it will read.
	t.Run("gives back what a cancelled first read took", func(t *testing.T) {
		slow := func(ctx context.Context, _ *model.ConnectorSync) (syncer.Result, error) {
			<-ctx.Done()
			return syncer.Result{}, ctx.Err()
		}
		cursor := json.RawMessage(`{"slot":"helix_foundry_c1"}`)
		for _, c := range []struct {
			name      string
			status    model.ConnectorSyncStatus
			connector *model.Connector
			live      bool
			want      []string
		}{
			{"cancelled before its first cursor", model.ConnectorSyncCancelled, &model.Connector{ID: "c1", Kind: "postgres"}, false, []string{"c1"}},
			{"another worker took the lease", model.ConnectorSyncRunning, &model.Connector{ID: "c1", Kind: "postgres"}, false, nil},
			{"a follow-up will read next", model.ConnectorSyncCancelled, &model.Connector{ID: "c1", Kind: "postgres"}, true, nil},
			{"a cursor a later sync reads", model.ConnectorSyncCancelled, &model.Connector{ID: "c1", Kind: "postgres", ChangeCursor: cursor}, false, nil},
			{"a kind that holds nothing", model.ConnectorSyncCancelled, &model.Connector{ID: "c1", Kind: "stripe"}, false, nil},
			{"a deleted connector", model.ConnectorSyncCancelled, nil, false, nil},
		} {
			t.Run(c.name, func(t *testing.T) {
				q := newQueue(&model.ConnectorSync{ID: "s1", ConnectorID: "c1", Attempts: 1})
				q.loseLease, q.statuses, q.live = true, map[string]model.ConnectorSyncStatus{"s1": c.status}, map[string]bool{"c1": c.live}
				if c.connector != nil {
					q.connectors = map[string]*model.Connector{"c1": c.connector}
				}
				task := newTask(q, slow)
				r := &releases{}
				task.releaser, task.releaseKinds = r, []string{"postgres"}
				task.drainWait(context.Background())
				if !slices.Equal(r.released, c.want) || len(q.outcomes) != 0 {
					t.Fatalf("released %v, outcomes %v; want released %v and no outcome", r.released, q.outcomes, c.want)
				}
			})
		}
	})
	// A renewal is one of three ways a cancel reaches the attempt: a write
	// it makes past the cancel (a table, its finish) can be refused first,
	// and so can the give-back as the worker stops. Each gives the slot
	// back; a refusal from a lease another worker took gives nothing.
	t.Run("gives back what a first read took whichever write meets the cancel", func(t *testing.T) {
		refusedWrite := func(context.Context, *model.ConnectorSync) (syncer.Result, error) {
			return syncer.Result{}, &syncer.Failure{Message: "write table customers: not found", Err: store.ErrNotFound}
		}
		for _, c := range []struct {
			name    string
			status  model.ConnectorSyncStatus
			run     func(stop context.CancelFunc) runner
			finish  []error
			requeue []error
			want    []string
		}{
			{"a table write is refused", model.ConnectorSyncCancelled,
				func(context.CancelFunc) runner { return refusedWrite }, []error{store.ErrNotFound}, nil, []string{"c1"}},
			{"the finish of a read that ended is refused", model.ConnectorSyncCancelled,
				func(context.CancelFunc) runner { return done(3) }, []error{store.ErrNotFound}, nil, []string{"c1"}},
			{"the give-back as the worker stops is refused", model.ConnectorSyncCancelled,
				func(stop context.CancelFunc) runner {
					return func(runCtx context.Context, _ *model.ConnectorSync) (syncer.Result, error) {
						stop()
						<-runCtx.Done()
						return syncer.Result{}, &syncer.Failure{Message: "the sync was stopped", Err: runCtx.Err()}
					}
				}, nil, []error{store.ErrNotFound}, []string{"c1"}},
			{"another worker took the lease", model.ConnectorSyncRunning,
				func(context.CancelFunc) runner { return refusedWrite }, []error{store.ErrNotFound}, nil, nil},
		} {
			t.Run(c.name, func(t *testing.T) {
				q := newQueue(&model.ConnectorSync{ID: "s1", ConnectorID: "c1", Attempts: 1})
				q.statuses, q.finishErrs, q.requeueErrs = map[string]model.ConnectorSyncStatus{"s1": c.status}, c.finish, c.requeue
				q.connectors = map[string]*model.Connector{"c1": {ID: "c1", Kind: "postgres"}}
				ctx, stop := context.WithCancel(context.Background())
				defer stop()
				task := newTask(q, c.run(stop))
				r := &releases{}
				task.releaser, task.releaseKinds = r, []string{"postgres"}
				task.drainWait(ctx)
				if !slices.Equal(r.released, c.want) || len(q.outcomes) != 0 || len(q.requeued) != 0 {
					t.Fatalf("released %v, outcomes %v, requeued %v; want released %v and nothing recorded",
						r.released, q.outcomes, q.requeued, c.want)
				}
			})
		}
	})
}

// A worker runs as many syncs at once as it has slots, and claims the next
// only once one is free.
func TestDrainSlots(t *testing.T) {
	q := newQueue(&model.ConnectorSync{ID: "s1", Attempts: 1}, &model.ConnectorSync{ID: "s2", Attempts: 1},
		&model.ConnectorSync{ID: "s3", Attempts: 1})
	var mu sync.Mutex
	var live, most int
	started, release := make(chan string, 3), make(chan struct{})
	task := newTask(q, func(_ context.Context, s *model.ConnectorSync) (syncer.Result, error) {
		mu.Lock()
		live++
		most = max(most, live)
		mu.Unlock()
		started <- s.ID
		<-release
		mu.Lock()
		live--
		mu.Unlock()
		return syncer.Result{Rows: 1}, nil
	})
	task.slots = make(chan struct{}, 2)
	drained := make(chan struct{})
	go func() {
		task.drainWait(context.Background())
		close(drained)
	}()
	first := []string{<-started, <-started}
	slices.Sort(first)
	if !slices.Equal(first, []string{"s1", "s2"}) {
		t.Fatalf("started %v", first)
	}
	q.mu.Lock()
	waiting := len(q.pending)
	q.mu.Unlock()
	if waiting != 1 {
		t.Fatalf("%d syncs left unclaimed, want 1 while both slots are taken", waiting)
	}
	close(release)
	<-drained
	if most != 2 || len(q.outcomes) != 3 {
		t.Fatalf("ran %d at once, finished %v", most, q.outcomes)
	}
}

// leaseQueue leases one sync as the store does: a claim takes it once its
// lease ran out, twice at most, and every write is refused but its lease
// owner's.
type leaseQueue struct {
	*queue
	owner    string
	until    time.Time
	attempts int
	// down fails every renewal, as a database outage does.
	down bool
	// table is what the attempts published last.
	table string
	// finishes counts the ends stored.
	finishes int
}

func (q *leaseQueue) ClaimConnectorSync(_ context.Context, owner string, lease time.Duration, _ int) (*model.ConnectorSync, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.attempts == 2 || time.Now().Before(q.until) {
		return nil, nil
	}
	q.attempts++
	q.owner, q.until = owner, time.Now().Add(lease)
	return &model.ConnectorSync{ID: "s1", Attempts: q.attempts, LeaseOwner: &owner}, nil
}

func (q *leaseQueue) RenewConnectorSyncLease(_ context.Context, _, owner string, lease time.Duration) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	switch {
	case q.down:
		return errors.New("the database is unreachable")
	case owner != q.owner:
		return store.ErrNotFound
	}
	q.until = time.Now().Add(lease)
	return nil
}

func (q *leaseQueue) publish(owner, table string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if owner != q.owner {
		return store.ErrNotFound
	}
	q.table = table
	return nil
}

func (q *leaseQueue) FinishConnectorSync(ctx context.Context, id, owner string, outcome model.ConnectorSyncOutcome) error {
	q.mu.Lock()
	lost := owner != q.owner
	if !lost {
		q.finishes++
	}
	q.mu.Unlock()
	if lost {
		return store.ErrNotFound
	}
	return q.queue.FinishConnectorSync(ctx, id, owner, outcome)
}

// A worker whose renewals failed until the lease ran out claims the sync
// again in another slot while its first attempt still runs. That attempt has
// lost the sync as to another worker: it neither publishes over the second
// nor ends the sync.
func TestReclaimedByItsOwnWorker(t *testing.T) {
	q := &leaseQueue{queue: newQueue(), down: true}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	published, resume, lost := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	task := newTask(q.queue, func(attempt context.Context, s *model.ConnectorSync) (syncer.Result, error) {
		if s.Attempts == 1 {
			select {
			case <-resume:
			case <-ctx.Done():
				return syncer.Result{}, ctx.Err()
			}
			err := q.publish(*s.LeaseOwner, "short")
			lost <- err
			return syncer.Result{Rows: 1}, err
		}
		if err := q.publish(*s.LeaseOwner, "whole"); err != nil {
			return syncer.Result{}, err
		}
		close(published)
		<-attempt.Done() // still running as the first attempt goes on
		return syncer.Result{Rows: 2}, nil
	})
	defer func() {
		cancel()
		task.running.Wait()
	}()
	task.queue, task.slots = q, make(chan struct{}, 3) // drain blocks with none free
	task.cfg.Timeout = time.Second
	for reclaimed := false; !reclaimed; {
		task.drain(ctx)
		select {
		case <-published:
			reclaimed = true
		case <-ctx.Done():
			t.Fatal("the second attempt did not publish")
		case <-time.After(5 * time.Millisecond):
		}
	}
	q.mu.Lock()
	q.down = false
	q.mu.Unlock()
	close(resume)
	select {
	case err := <-lost:
		if !errors.Is(err, store.ErrNotFound) {
			t.Errorf("the first attempt's publish = %v, want ErrNotFound", err)
		}
	case <-ctx.Done():
		t.Fatal("the first attempt did not report its publish result")
	}
	task.running.Wait()
	if q.attempts != 2 || q.finishes != 1 || q.table != "whole" || q.outcomes["s1"].RowsSynced == nil || *q.outcomes["s1"].RowsSynced != 2 {
		t.Fatalf("%d attempts stored %d ends, the %s table and %+v", q.attempts, q.finishes, q.table, q.outcomes["s1"])
	}
}

// A container killed mid-sync leaves its downloads on the pod's volume.
// New hands the syncer the allowances of work no person started by kind,
// and the events kind the window of each API source's newest pieces: the
// syncer pauses an API source's set by the one, and the kind keeps the other.
func TestNewWiresAPISourceExtraction(t *testing.T) {
	cfg := hosted()
	cfg.Foundry.Events.MaxExtracted = 7
	task, err := New(Deps{Cfg: &cfg, DB: store.Unimplemented{}})
	if err != nil {
		t.Fatal(err)
	}
	s, ok := task.runner.(*syncer.Syncer)
	if !ok {
		t.Fatalf("runner = %T", task.runner)
	}
	if want := cfg.Foundry.SetAllowances(); len(want) == 0 || !maps.Equal(s.Allowances(now), want) {
		t.Fatalf("allowances = %v, want %v", s.Allowances(now), want)
	}
	kind, err := s.Catalog.Kind(model.ConnectorKindEvents)
	if err != nil {
		t.Fatal(err)
	}
	streams := kind.(connector.DocumentKind).Streams(connector.Source{Settings: json.RawMessage(`{"description":"Replies","text_field":"reply"}`)})
	if len(streams) != 1 || streams[0].Name != connector.EventsStream || streams[0].Keep.Newest() != 7 {
		t.Fatalf("streams = %+v", streams)
	}
}

func TestSweepTemp(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"foundry-s3-123/a.parquet", "foundry-snapshot-1.jsonl.gz", "foundry-pieces-1", "foundry-convex-1/table-0", "foundry-convex-page-2",
		"foundry-posthog-1/events.parquet", "foundry-triple-whale-1", "foundry-read-1", "foundry-rows-1", "other/keep.txt"} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	task := newTask(newQueue(), nil)
	task.tempDir = dir
	task.sweepTemp(context.Background())
	entries, _ := os.ReadDir(dir)
	// The document worker's files are its own: it may be reading them.
	if len(entries) != 3 || entries[0].Name() != "foundry-read-1" || entries[1].Name() != "foundry-rows-1" || entries[2].Name() != "other" {
		t.Fatalf("left %v", entries)
	}
}

// A sync's temp files are named across the packages it runs, so the sweep is
// checked against every name they give one: a new connector's can't be
// missed. document/read is left out, as the document worker runs it.
func TestSweepTempCoversEverySyncFile(t *testing.T) {
	dir := t.TempDir()
	madeAt := map[string]string{} // the file's name, and the call that names files so
	for _, pkg := range []string{"data/connector", "data/document", "data/events", "data/filesource", "data/snapshot", "data/syncer"} {
		paths, err := filepath.Glob(filepath.Join("..", "..", "..", pkg, "*.go"))
		if err != nil || len(paths) == 0 {
			t.Fatalf("no source of %s: %v", pkg, err)
		}
		for _, path := range paths {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(file, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if fn := types.ExprString(call.Fun); fn != "os.CreateTemp" && fn != "os.MkdirTemp" {
					return true
				}
				at := fset.Position(call.Pos()).String()
				name, ok := call.Args[1].(*ast.BasicLit)
				if !ok {
					t.Errorf("%s: name the temp file with a string literal, so this test can read it", at)
					return true
				}
				pattern, err := strconv.Unquote(name.Value)
				if err != nil {
					t.Fatal(err)
				}
				f, err := os.CreateTemp(dir, pattern)
				if err != nil {
					t.Fatal(err)
				}
				_ = f.Close()
				madeAt[filepath.Base(f.Name())] = at
				return true
			})
		}
	}
	if len(madeAt) == 0 {
		t.Fatal("found no temp file in the packages a sync runs")
	}
	task := newTask(newQueue(), nil)
	task.tempDir = dir
	task.sweepTemp(context.Background())
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		t.Errorf("%s: sweepTemp leaves %s", madeAt[e.Name()], e.Name())
	}
}

func TestFoundrySyncSchedule(t *testing.T) {
	syncOnce := func(t *testing.T, r runner) model.ConnectorSyncOutcome {
		t.Helper()
		q := newQueue(&model.ConnectorSync{ID: "s1", Attempts: 3})
		newTask(q, r).drainWait(context.Background())
		return q.outcomes["s1"]
	}
	result := func(plan *foundryplan.Plan, every *int) runner {
		return func(context.Context, *model.ConnectorSync) (syncer.Result, error) {
			return syncer.Result{Plan: plan, SyncEverySeconds: every}, nil
		}
	}
	seconds := func(n int) *int { return &n }
	// A connector syncs again one plan interval after its last sync ended.
	t.Run("schedules the next sync at the plan's interval", func(t *testing.T) {
		got := syncOnce(t, result(planNamed(t, "pro"), nil))
		if got.Schedule == nil || !got.Schedule.NextSyncAt.Equal(now.Add(time.Hour)) || got.Schedule.Paused != "" {
			t.Fatalf("schedule = %+v", got.Schedule)
		}
	})
	// A windowed sync, succeeded or failed for good, only restores the schedule.
	t.Run("a windowed sync leaves the schedule", func(t *testing.T) {
		for _, failure := range []error{nil, &syncer.Failure{Message: "no daily report has synced yet", Permanent: true}} {
			q := newQueue(&model.ConnectorSync{ID: "s1", Attempts: 1, WindowStart: "2026-01-01", WindowEnd: "2026-01-02"})
			newTask(q, func(context.Context, *model.ConnectorSync) (syncer.Result, error) {
				return syncer.Result{Plan: planNamed(t, "pro")}, failure
			}).drainWait(context.Background())
			got := q.outcomes["s1"].Schedule
			if got == nil || got.NextSyncAt != nil || got.Paused != "" || got.Pushed != (model.ScheduleRestore{}) {
				t.Fatalf("schedule of %v = %+v", failure, got)
			}
		}
	})
	// The finish writes the schedule only while the connector still reads
	// with the account generation the sync read with.
	t.Run("carries the account generation the sync read with", func(t *testing.T) {
		for _, r := range []runner{
			func(context.Context, *model.ConnectorSync) (syncer.Result, error) {
				return syncer.Result{Plan: planNamed(t, "pro"), AccountGeneration: seconds(2)}, nil
			},
			func(context.Context, *model.ConnectorSync) (syncer.Result, error) {
				return syncer.Result{Plan: planNamed(t, "pro"), AccountGeneration: seconds(2)}, &syncer.Failure{Message: "gone", Permanent: true}
			},
		} {
			if got := syncOnce(t, r); got.Schedule == nil || got.Schedule.Generation == nil || *got.Schedule.Generation != 2 {
				t.Fatalf("schedule = %+v", got.Schedule)
			}
		}
	})
	// The finish writes this schedule only while the connector still has the interval it came from.
	t.Run("keeps an owner's longer interval", func(t *testing.T) {
		got := syncOnce(t, result(planNamed(t, "pro"), seconds(3*3600)))
		if !got.Schedule.NextSyncAt.Equal(now.Add(3*time.Hour)) || got.Schedule.Every == nil || *got.Schedule.Every != 3*3600 {
			t.Fatalf("schedule = %+v", got.Schedule)
		}
	})
	// A downgrade lowers what an owner's choice may be; the plan's shortest wins.
	t.Run("raises an interval below the plan's shortest", func(t *testing.T) {
		got := syncOnce(t, result(planNamed(t, "free"), seconds(3600)))
		if !got.Schedule.NextSyncAt.Equal(now.Add(24 * time.Hour)) {
			t.Fatalf("schedule = %+v", got.Schedule)
		}
	})
	// The wait between queueing and the first claim is how far scheduled syncs fall behind;
	// a retry's wait is backoff, not lag.
	t.Run("measures how long a scheduled sync waited for its first claim", func(t *testing.T) {
		q := newQueue(
			&model.ConnectorSync{ID: "s1", Origin: model.ConnectorSyncSchedule, Attempts: 1, CreatedAt: now.Add(-90 * time.Second)},
			&model.ConnectorSync{ID: "s2", Origin: model.ConnectorSyncSchedule, Attempts: 2, CreatedAt: now.Add(-time.Hour)},
			&model.ConnectorSync{ID: "s3", Origin: model.ConnectorSyncManual, Attempts: 1, CreatedAt: now.Add(-time.Hour)},
		)
		task := newTask(q, result(planNamed(t, "pro"), nil))
		task.drainWait(context.Background())
		if got := task.lag.(*observed).values; !slices.Equal(got, []float64{90}) {
			t.Fatalf("lag observations = %v, want [90]", got)
		}
	})
	// PostHog's query API forbids recurring exports, so its connectors sync at most daily on any plan.
	t.Run("keeps a kind's own floor over the plan's interval", func(t *testing.T) {
		got := syncOnce(t, func(context.Context, *model.ConnectorSync) (syncer.Result, error) {
			return syncer.Result{Plan: planNamed(t, "max"), MinEvery: 24 * time.Hour}, nil
		})
		if !got.Schedule.NextSyncAt.Equal(now.Add(24 * time.Hour)) {
			t.Fatalf("schedule = %+v", got.Schedule)
		}
	})
	t.Run("schedules nothing for a manual-only connector", func(t *testing.T) {
		got := syncOnce(t, result(planNamed(t, "pro"), seconds(0)))
		if got.Schedule == nil || got.Schedule.NextSyncAt != nil {
			t.Fatalf("schedule = %+v", got.Schedule)
		}
	})
	// Connectors created together must not all sync in the same second forever.
	t.Run("stretches the interval by up to five percent", func(t *testing.T) {
		q := newQueue(&model.ConnectorSync{ID: "s1", Attempts: 1})
		task := newTask(q, result(planNamed(t, "pro"), nil))
		task.jitter = func() float64 { return 0.5 }
		task.drainWait(context.Background())
		if got := q.outcomes["s1"].Schedule.NextSyncAt; !got.Equal(now.Add(time.Hour + 90*time.Second)) {
			t.Fatalf("next = %v", got)
		}
	})
	// The same refusal comes back every time; repeating it only spams the source.
	t.Run("pauses the schedule on a failure that is for good", func(t *testing.T) {
		got := syncOnce(t, failing(&syncer.Failure{Message: "Stripe rejected this key", Permanent: true}))
		if got.Schedule == nil || got.Schedule.NextSyncAt != nil || got.Schedule.Paused != "Stripe rejected this key" {
			t.Fatalf("schedule = %+v", got.Schedule)
		}
	})
	// Nothing tells the schedule a kind is offered again, so it checks back daily.
	t.Run("checks back daily on a kind switched off", func(t *testing.T) {
		got := syncOnce(t, failing(&syncer.Failure{Message: "Stripe connections are switched off here", Permanent: true, NotOffered: true}))
		if got.Schedule == nil || !got.Schedule.NextSyncAt.Equal(now.Add(24*time.Hour)) || got.Schedule.Paused != "Stripe connections are switched off here" {
			t.Fatalf("schedule = %+v", got.Schedule)
		}
	})
	// One table over a limit fails alone: the rest published, so the sync
	// ends at once, unretried, and the connector keeps its schedule.
	t.Run("ends a sync whose tables failed alone and keeps the schedule", func(t *testing.T) {
		q := newQueue(&model.ConnectorSync{ID: "s1", Attempts: 1})
		newTask(q, func(context.Context, *model.ConnectorSync) (syncer.Result, error) {
			return syncer.Result{Plan: planNamed(t, "pro"), Mode: model.ConnectorSyncChanges, Settled: []string{"orders"}},
				&syncer.Failure{Message: "table big has more than 2,000,000 rows, the most one table may hold; the other tables synced", TablesFailed: true}
		}).drain(context.Background())
		got := q.outcomes["s1"]
		if got.RetryAt != nil || got.Status != model.ConnectorSyncFailed || got.Mode != model.ConnectorSyncChanges ||
			got.Error != "table big has more than 2,000,000 rows, the most one table may hold; the other tables synced" ||
			!slices.Equal(got.Settled, []string{"orders"}) {
			t.Fatalf("outcome = %+v", got)
		}
		if got.Schedule == nil || !got.Schedule.NextSyncAt.Equal(now.Add(time.Hour)) || got.Schedule.Paused != "" {
			t.Fatalf("schedule = %+v", got.Schedule)
		}
	})
	t.Run("settles the tables of a sync that succeeded", func(t *testing.T) {
		q := newQueue(&model.ConnectorSync{ID: "s1", Attempts: 1})
		newTask(q, func(context.Context, *model.ConnectorSync) (syncer.Result, error) {
			return syncer.Result{Plan: planNamed(t, "pro"), Settled: []string{"orders"}}, nil
		}).drain(context.Background())
		if got := q.outcomes["s1"]; got.Status != model.ConnectorSyncSucceeded || !slices.Equal(got.Settled, []string{"orders"}) {
			t.Fatalf("outcome = %+v", got)
		}
	})
	// An outage that outlasted the retries is not the owner's to fix; the next interval may succeed.
	t.Run("keeps the schedule after giving up on an outage", func(t *testing.T) {
		got := syncOnce(t, func(context.Context, *model.ConnectorSync) (syncer.Result, error) {
			return syncer.Result{Plan: planNamed(t, "pro")}, errors.New("boom")
		})
		if got.Schedule == nil || !got.Schedule.NextSyncAt.Equal(now.Add(time.Hour)) || got.Schedule.Paused != "" {
			t.Fatalf("schedule = %+v", got.Schedule)
		}
	})
	// A full batch may mean more are due; the tick keeps going until a short one.
	// An event source due while its sync is live waits sync_after, a minute.
	t.Run("queues due connectors until none is left", func(t *testing.T) {
		q := newQueue()
		q.due = 5
		newTask(q, nil).schedule(context.Background())
		if q.due != 0 || q.dueCalls != 3 || q.eventsAfter != time.Minute {
			t.Fatalf("due = %d, calls = %d, events after %v", q.due, q.dueCalls, q.eventsAfter)
		}
	})
}

func TestEventSourceSchedule(t *testing.T) {
	syncOnce := func(t *testing.T, sync *model.ConnectorSync, r runner) model.ConnectorSyncOutcome {
		t.Helper()
		q := newQueue(sync)
		newTask(q, r).drainWait(context.Background())
		return q.outcomes[sync.ID]
	}
	events := func(attempts int) *model.ConnectorSync {
		return &model.ConnectorSync{ID: "s1", Origin: model.ConnectorSyncEvents, Attempts: attempts}
	}
	// A source syncs by what waits beyond the cursor its sync stored: with
	// nothing, it keeps the sync a send scheduled meanwhile; with less than
	// one read takes, it waits out the spacing (a minute, and ten more per
	// million rows); with more, it syncs again at once. None of it is the
	// plan's interval.
	for _, c := range []struct {
		name    string
		backlog connector.Backlog
		want    model.PushedNext
	}{
		{"keeps what a send scheduled when nothing waits", connector.BacklogNone, model.PushedKeep{}},
		{"syncs again after the spacing when less than one read waits", connector.BacklogSome, model.PushedNotBefore{At: now.Add(21 * time.Minute)}},
		{"syncs again at once when more than one read waits", connector.BacklogMore, model.PushedAt{At: now}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := syncOnce(t, events(1), func(context.Context, *model.ConnectorSync) (syncer.Result, error) {
				return syncer.Result{Rows: 2_000_000, Plan: planNamed(t, "free"),
					Pushed: &syncer.PushedResult{Backlog: c.backlog, Rows: 2_000_000}}, nil
			})
			if got.Status != model.ConnectorSyncSucceeded || got.Schedule == nil {
				t.Fatalf("outcome = %+v", got)
			}
			if s := got.Schedule; s.Pushed != c.want || s.NextSyncAt != nil || s.Every != nil || s.Paused != "" {
				t.Fatalf("schedule = %+v, want pushed %+v alone", s, c.want)
			}
		})
	}
	// A pushed connector whose tables failed alone published the rest and
	// stored its cursor, so it is scheduled by what waits beyond it, as
	// after a success: with nothing waiting, a table that would fail again
	// syncs only once data arrives, never every spacing on its own.
	for _, c := range []struct {
		name    string
		backlog connector.Backlog
		want    model.PushedNext
	}{
		{"keeps what a send scheduled when nothing waits", connector.BacklogNone, model.PushedKeep{}},
		{"syncs again after the spacing when less than one read waits", connector.BacklogSome, model.PushedNotBefore{At: now.Add(21 * time.Minute)}},
		{"syncs again at once when more than one read waits", connector.BacklogMore, model.PushedAt{At: now}},
	} {
		t.Run("after tables failed alone, "+c.name, func(t *testing.T) {
			why := "table messages has more than 2,000,000 rows, the most one table may hold; the other tables synced"
			got := syncOnce(t, &model.ConnectorSync{ID: "s1", Origin: model.ConnectorSyncPushed, Attempts: 1},
				func(context.Context, *model.ConnectorSync) (syncer.Result, error) {
					return syncer.Result{Rows: 2_000_000, StoredRows: 4_000_000, Plan: planNamed(t, "free"), PushedConnector: true,
						Pushed: &syncer.PushedResult{Backlog: c.backlog, Rows: 2_000_000}}, &syncer.Failure{Message: why, TablesFailed: true}
				})
			if got.Status != model.ConnectorSyncFailed || got.RetryAt != nil || got.Error != why || got.Schedule == nil {
				t.Fatalf("outcome = %+v", got)
			}
			if s := got.Schedule; s.Pushed != c.want || s.NextSyncAt != nil || s.Every != nil || s.Paused != "" {
				t.Fatalf("schedule = %+v, want pushed %+v alone", s, c.want)
			}
		})
	}
	// An outage that outlasted the retries tries again after the spacing,
	// not after Free's day. The spacing is by the rows the table holds,
	// which the attempt's own count misses when it failed before
	// publishing: a 2M-row merge failing part way would otherwise run again
	// after the floor, a minute, and hold a worker the rest of the deployment
	// waits for.
	for _, c := range []struct {
		name              string
		stored, published int64
		want              time.Duration
	}{
		{"published", 1_000_000, 1_000_000, 11 * time.Minute},
		{"failing before its table published", 2_000_000, 0, 21 * time.Minute},
		{"failing after its table grew", 1_000_000, 2_000_000, 21 * time.Minute},
	} {
		t.Run("tries again after the spacing once it gives up, "+c.name, func(t *testing.T) {
			got := syncOnce(t, events(3), func(context.Context, *model.ConnectorSync) (syncer.Result, error) {
				return syncer.Result{Rows: c.published, StoredRows: c.stored, Plan: planNamed(t, "free")}, errors.New("S3 throttled")
			})
			if got.Status != model.ConnectorSyncFailed || !strings.Contains(got.Error, "gave up after 3 attempts") || got.Schedule == nil {
				t.Fatalf("outcome = %+v", got)
			}
			want := model.PushedNotBefore{At: now.Add(c.want)}
			if s := got.Schedule; s.Pushed != want || s.NextSyncAt != nil || s.Every != nil || s.Paused != "" {
				t.Fatalf("schedule = %+v, want pushed %+v alone", s, want)
			}
		})
	}
	// A Slack connection through Helix's Slack app is pushed but its syncs
	// are the scheduler's (pushed) or a settings change's: giving up on an
	// outage tries again after the spacing all the same, since its arrivals
	// schedule a sync only when none is due.
	for _, origin := range []model.ConnectorSyncOrigin{model.ConnectorSyncPushed, model.ConnectorSyncSettings} {
		t.Run("tries a pushed connector's "+string(origin)+" sync again after the spacing once it gives up", func(t *testing.T) {
			got := syncOnce(t, &model.ConnectorSync{ID: "s1", Origin: origin, Attempts: 3}, func(context.Context, *model.ConnectorSync) (syncer.Result, error) {
				return syncer.Result{StoredRows: 1_000_000, Plan: planNamed(t, "free"), PushedConnector: true}, errors.New("S3 throttled")
			})
			want := model.PushedNotBefore{At: now.Add(11 * time.Minute)}
			if s := got.Schedule; got.Status != model.ConnectorSyncFailed || s == nil || s.Pushed != want || s.NextSyncAt != nil || s.Paused != "" {
				t.Fatalf("outcome = %+v, schedule = %+v", got, s)
			}
		})
	}
	// Before its last attempt, a blip is retried as any sync's is.
	t.Run("retries a blip with backoff", func(t *testing.T) {
		got := syncOnce(t, events(1), failing(errors.New("S3 throttled")))
		if got.RetryAt == nil || !got.RetryAt.Equal(now.Add(time.Minute)) || got.Schedule != nil {
			t.Fatalf("outcome = %+v", got)
		}
	})
	// A batch missing from storage comes back missing every time: the
	// source pauses, as any connector does, until someone restores it.
	t.Run("pauses on a failure that is for good", func(t *testing.T) {
		got := syncOnce(t, events(1), failing(&syncer.Failure{Message: "batch 3 of this event source is missing from storage", Permanent: true}))
		if s := got.Schedule; got.Status != model.ConnectorSyncFailed || s == nil || s.Pushed != nil || s.NextSyncAt != nil ||
			s.Paused != "batch 3 of this event source is missing from storage" {
			t.Fatalf("outcome = %+v, schedule = %+v", got, s)
		}
	})
}

func TestStoppedSync(t *testing.T) {
	// ran records whether the attempt ran.
	ran := func(ran *bool) runner {
		return func(context.Context, *model.ConnectorSync) (syncer.Result, error) {
			*ran = true
			return syncer.Result{}, nil
		}
	}
	hourly := 3600
	// An attempt that kills its pod never finishes, and its lease's expiry
	// hands it out again with one more attempt. The last attempt still runs,
	// on any kind.
	for _, origin := range []model.ConnectorSyncOrigin{model.ConnectorSyncSchedule, model.ConnectorSyncEvents} {
		t.Run("runs the last attempt, origin "+string(origin), func(t *testing.T) {
			q := newQueue(&model.ConnectorSync{ID: "s1", ConnectorID: "c1", Origin: origin, Attempts: 3})
			var didRun bool
			newTask(q, ran(&didRun)).drainWait(context.Background())
			if !didRun || q.outcomes["s1"].Status != model.ConnectorSyncSucceeded {
				t.Fatalf("ran = %v, outcome = %+v", didRun, q.outcomes["s1"])
			}
		})
	}
	// Past the last attempt, the sync fails for good without running, on
	// any kind, pausing the connector under the interval it has, so the
	// guard that keeps an owner's newer schedule lets the pause through.
	for _, c := range []struct {
		origin   model.ConnectorSyncOrigin
		attempts int
	}{{model.ConnectorSyncSchedule, 4}, {model.ConnectorSyncManual, 7}, {model.ConnectorSyncEvents, 4}} {
		t.Run(fmt.Sprintf("stops at attempt %d, origin %s", c.attempts, c.origin), func(t *testing.T) {
			q := newQueue(&model.ConnectorSync{ID: "s1", ConnectorID: "c1", Origin: c.origin, Attempts: c.attempts})
			q.connectors = map[string]*model.Connector{"c1": {ID: "c1", Kind: "stripe", SyncEverySeconds: &hourly}}
			var didRun bool
			newTask(q, ran(&didRun)).drainWait(context.Background())
			got := q.outcomes["s1"]
			want := fmt.Sprintf("the sync stopped its worker after %d attempts; Helix paused it", c.attempts-1)
			if s := got.Schedule; didRun || got.Status != model.ConnectorSyncFailed || got.RetryAt != nil || got.Error != want ||
				s == nil || s.Paused != want || s.NextSyncAt != nil || s.Pushed != nil || s.Every == nil || *s.Every != hourly {
				t.Fatalf("ran = %v, outcome = %+v, schedule = %+v", didRun, got, s)
			}
		})
	}
	// A deleted connector has no schedule left to pause; its sync still ends.
	t.Run("ends a deleted connector's sync", func(t *testing.T) {
		q := newQueue(&model.ConnectorSync{ID: "s1", ConnectorID: "gone", Attempts: 4})
		var didRun bool
		newTask(q, ran(&didRun)).drainWait(context.Background())
		if got := q.outcomes["s1"]; didRun || got.Status != model.ConnectorSyncFailed || got.Schedule == nil || got.Schedule.Every != nil {
			t.Fatalf("ran = %v, outcome = %+v", didRun, got)
		}
	})
	// Without the connector's interval the pause could miss it; the lease
	// runs out, and the next claim tries again.
	t.Run("leaves the sync to its lease when the connector can't be read", func(t *testing.T) {
		q := newQueue(&model.ConnectorSync{ID: "s1", ConnectorID: "c1", Attempts: 4})
		q.connectorErr = errors.New("database unavailable")
		var didRun bool
		newTask(q, ran(&didRun)).drainWait(context.Background())
		if _, finished := q.outcomes["s1"]; didRun || finished {
			t.Fatalf("ran = %v, finished = %v", didRun, finished)
		}
	})
	// A deploy stops the worker mid-sync: the attempt it cut short is given
	// back uncounted, not left to its lease, whose expiry would count it,
	// so a few deploys during one sync never pause its connector.
	t.Run("gives back uncounted an attempt the worker's stop cuts short", func(t *testing.T) {
		q := newQueue(&model.ConnectorSync{ID: "s1", ConnectorID: "c1", Origin: model.ConnectorSyncEvents, Attempts: 3})
		ctx, stop := context.WithCancel(context.Background())
		newTask(q, func(runCtx context.Context, _ *model.ConnectorSync) (syncer.Result, error) {
			stop()
			<-runCtx.Done()
			return syncer.Result{}, &syncer.Failure{Message: "the sync was stopped", Err: runCtx.Err()}
		}).drainWait(ctx)
		if _, finished := q.outcomes["s1"]; finished || !slices.Equal(q.requeued, []string{"s1"}) {
			t.Fatalf("outcome %+v, requeued %v", q.outcomes["s1"], q.requeued)
		}
	})
	// An attempt that ended as the worker stopped, or whose finish meets a
	// passing error, still has its outcome recorded: one left to its lease
	// would come back counted, and past the last attempt pause a connector
	// whose sync did nothing wrong.
	t.Run("records an outcome past the worker's stop and a passing error", func(t *testing.T) {
		q := newQueue(&model.ConnectorSync{ID: "s1", ConnectorID: "c1", Attempts: 3})
		q.finishErrs = []error{errors.New("Deadlock found when trying to get lock")}
		ctx, stop := context.WithCancel(context.Background())
		newTask(q, func(context.Context, *model.ConnectorSync) (syncer.Result, error) {
			stop()
			return syncer.Result{Rows: 7}, nil
		}).drainWait(ctx)
		if got := q.outcomes["s1"]; got.Status != model.ConnectorSyncSucceeded || *got.RowsSynced != 7 || len(q.requeued) != 0 {
			t.Fatalf("outcome %+v, requeued %v", got, q.requeued)
		}
	})
	// A lease another worker holds now is final: retrying the finish would
	// only fail again.
	t.Run("stops trying to finish once the lease is lost", func(t *testing.T) {
		q := newQueue(&model.ConnectorSync{ID: "s1", ConnectorID: "c1", Attempts: 1})
		q.finishErrs = []error{store.ErrNotFound, nil}
		newTask(q, done(1)).drainWait(context.Background())
		if _, finished := q.outcomes["s1"]; finished || len(q.finishErrs) != 1 {
			t.Fatalf("finished %v, %d finish errors left", finished, len(q.finishErrs))
		}
	})
	// A database down for every try leaves the sync to its lease.
	t.Run("gives up a finish after its tries", func(t *testing.T) {
		q := newQueue(&model.ConnectorSync{ID: "s1", ConnectorID: "c1", Attempts: 1})
		down := errors.New("connection refused")
		q.finishErrs = []error{down, down, down, nil}
		newTask(q, done(1)).drainWait(context.Background())
		if _, finished := q.outcomes["s1"]; finished || len(q.finishErrs) != 1 {
			t.Fatalf("finished %v, %d finish errors left", finished, len(q.finishErrs))
		}
	})
	// A first read that killed its pod stored no cursor, so nothing else
	// would drop the replication slot its Start took, and the database
	// keeps WAL for it until its disk fills. With a cursor stored, the
	// release tick drops it once the connector is paused. A source that
	// refuses the release still has its sync stopped.
	t.Run("gives back what a first read took", func(t *testing.T) {
		q := newQueue(
			&model.ConnectorSync{ID: "s1", ConnectorID: "first", Attempts: 4},
			&model.ConnectorSync{ID: "s2", ConnectorID: "followed", Attempts: 4},
			&model.ConnectorSync{ID: "s3", ConnectorID: "stripe", Attempts: 4},
			&model.ConnectorSync{ID: "s4", ConnectorID: "refused", Attempts: 4},
		)
		q.connectors = map[string]*model.Connector{
			"first":    {ID: "first", Kind: "postgres"},
			"followed": {ID: "followed", Kind: "postgres", ChangeCursor: []byte(`{"slot":"helix_followed"}`)},
			"stripe":   {ID: "stripe", Kind: "stripe"},
			"refused":  {ID: "refused", Kind: "postgres"},
		}
		task := newTask(q, nil)
		r := &releases{refuse: map[string]bool{"refused": true}}
		task.releaser, task.releaseKinds = r, []string{"postgres"}
		task.drainWait(context.Background())
		if !slices.Equal(r.released, []string{"first"}) || len(q.outcomes) != 4 || q.outcomes["s4"].Status != model.ConnectorSyncFailed {
			t.Fatalf("released = %v, outcomes = %v", r.released, q.outcomes)
		}
	})
}

func TestFoundrySyncRelease(t *testing.T) {
	// A refused release must not stop the others: one dead database can't
	// leave every other customer's slot holding WAL.
	t.Run("releases each stranded connector and goes on past a refusal", func(t *testing.T) {
		q := newQueue()
		q.stranded = []*model.Connector{{ID: "c1", Kind: "postgres"}, {ID: "c2", Kind: "postgres"}, {ID: "c3", Kind: "postgres"}}
		task := newTask(q, nil)
		r := &releases{refuse: map[string]bool{"c2": true}}
		task.releaser, task.releaseKinds = r, []string{"postgres"}
		task.release(context.Background())
		if !slices.Equal(r.released, []string{"c1", "c3"}) || !slices.Equal(q.strandedKinds, []string{"postgres"}) {
			t.Fatalf("released = %v, asked for kinds %v", r.released, q.strandedKinds)
		}
	})
	// A first read cancelled while it waited for a retry has no attempt
	// left to give its slot back: the tick does, for a while after the
	// cancel, and a list that fails leaves the other list's releases.
	t.Run("releases first reads cancelled since the last ticks", func(t *testing.T) {
		q := newQueue()
		q.stranded = []*model.Connector{{ID: "c1", Kind: "postgres"}}
		q.cancelledReads = []*model.Connector{{ID: "c2", Kind: "postgres"}}
		task := newTask(q, nil)
		r := &releases{}
		task.releaser, task.releaseKinds = r, []string{"postgres"}
		task.release(context.Background())
		if !slices.Equal(r.released, []string{"c1", "c2"}) || q.cancelledWithin != cancelledReleaseWindow {
			t.Fatalf("released = %v, asked within %v", r.released, q.cancelledWithin)
		}

		q.strandedErr = errors.New("connection refused")
		r.released = nil
		task.release(context.Background())
		if !slices.Equal(r.released, []string{"c2"}) {
			t.Fatalf("released = %v past a failed stranded list, want c2", r.released)
		}
		q.strandedErr, q.cancelledErr = nil, errors.New("connection refused")
		r.released = nil
		task.release(context.Background())
		if !slices.Equal(r.released, []string{"c1"}) {
			t.Fatalf("released = %v past a failed cancelled list, want c1", r.released)
		}
	})
	t.Run("asks nothing when no kind holds anything", func(t *testing.T) {
		q := newQueue()
		task := newTask(q, nil)
		task.releaser = &releases{}
		task.release(context.Background())
		if q.strandedKinds != nil {
			t.Fatalf("listed stranded cursors for kinds %v", q.strandedKinds)
		}
	})
}

func TestFoundrySyncSweep(t *testing.T) {
	// A replaced snapshot may still be read by a load; only an old, unpinned one goes.
	t.Run("deletes replaced snapshots past the grace that no load pins", func(t *testing.T) {
		q := newQueue()
		old := now.Add(-2 * time.Hour)
		q.replaced = []*model.ReplacedSnapshot{
			{ID: "r1", S3Key: "free", ReplacedAt: old},
			{ID: "r2", S3Key: "pinned", ReplacedAt: old},
			{ID: "r3", S3Key: "young", ReplacedAt: now.Add(-time.Minute)},
		}
		q.pinned = []string{"pinned"}
		task := newTask(q, nil)
		task.sweep(context.Background())
		store := task.snapshots.(*objects)
		if !q.replacedBy.Equal(now.Add(-time.Hour)) || len(store.deleted) != 1 || store.deleted[0] != "free" || len(q.forgotten) != 1 || q.forgotten[0] != "r1" {
			t.Fatalf("deleted = %v, forgotten = %v, before = %v", store.deleted, q.forgotten, q.replacedBy)
		}
	})
	// Those kept or not deleted never hold back the rest: a tick takes the
	// next page, and one past the end starts over.
	t.Run("goes through every replaced snapshot, a page a tick", func(t *testing.T) {
		q := newQueue()
		old := now.Add(-2 * time.Hour)
		for i := range sweepBatch {
			key := fmt.Sprintf("kept-%03d", i)
			q.replaced = append(q.replaced, &model.ReplacedSnapshot{ID: key, S3Key: key, ReplacedAt: old})
			q.pinned = append(q.pinned, key)
		}
		q.replaced = append(q.replaced, &model.ReplacedSnapshot{ID: "z", S3Key: "free", ReplacedAt: old})
		task := newTask(q, nil)
		store := task.snapshots.(*objects)
		task.sweep(context.Background())
		if len(store.deleted) != 0 {
			t.Fatalf("deleted = %v, want none of the first page", store.deleted)
		}
		// A list that fails is tried again from the same place.
		q.replacedErr = errors.New("connection refused")
		task.sweep(context.Background())
		q.replacedErr = nil
		task.sweep(context.Background())
		if !slices.Equal(store.deleted, []string{"free"}) {
			t.Fatalf("deleted = %v, want the one past the first page", store.deleted)
		}
		q.pinned = q.pinned[1:]
		task.sweep(context.Background())
		if !slices.Equal(store.deleted, []string{"free", "kept-000"}) {
			t.Fatalf("deleted = %v, want the oldest too, let go since the last pass", store.deleted)
		}
	})
	// The load of a job that ends as the sweep runs holds what the job read.
	t.Run("keeps the snapshots of a job that ends meanwhile", func(t *testing.T) {
		q := newQueue()
		q.replaced = []*model.ReplacedSnapshot{{ID: "r1", S3Key: "held", ReplacedAt: now.Add(-2 * time.Hour)}}
		q.pinned, q.jobEnds = []string{"held"}, true
		task := newTask(q, nil)
		task.sweep(context.Background())
		task.sweep(context.Background())
		if store := task.snapshots.(*objects); len(store.deleted) != 0 {
			t.Fatalf("deleted = %v", store.deleted)
		}
	})
	t.Run("deletes change batches though the snapshots can't be listed", func(t *testing.T) {
		for name, fail := range map[string]func(*queue){
			"replaced": func(q *queue) { q.replacedErr = errors.New("connection refused") },
			"pinned":   func(q *queue) { q.pinnedErr = errors.New("connection refused") },
		} {
			q := newQueue()
			q.replaced = []*model.ReplacedSnapshot{{ID: "r1", S3Key: "free", ReplacedAt: now.Add(-2 * time.Hour)}}
			q.expired = []*model.ConnectorChangeBatch{{ID: "b1"}}
			fail(q)
			newTask(q, nil).sweep(context.Background())
			if !slices.Equal(q.forgotten, []string{"b1"}) {
				t.Fatalf("%s: forgotten = %v", name, q.forgotten)
			}
		}
	})
	// A purged document goes once the grace has passed and no live load holds
	// it; one whose prefix fails to delete is tried again at the next tick.
	t.Run("deletes purged documents past the grace that no load holds, retrying a failure", func(t *testing.T) {
		q := newQueue()
		old := now.Add(-2 * time.Hour)
		q.purges = []*model.FoundryDocumentPurge{
			{DocumentID: "d1", WorkspaceID: "ws-1", CreatedAt: old},
			{DocumentID: "d2", WorkspaceID: "ws-1", CreatedAt: old},
			{DocumentID: "d3", WorkspaceID: "ws-2", CreatedAt: old},
			{DocumentID: "d4", WorkspaceID: "ws-1", CreatedAt: now.Add(-time.Minute)},
		}
		q.held = []string{"d2"}
		task := newTask(q, nil)
		store := &prefixes{refuse: map[string]int{"ws/ws-2/documents/d3/": 1}}
		task.documents = store
		purged := testutil.ToFloat64(documentsPurged)
		task.sweep(context.Background())
		if !q.purgedBy.Equal(now.Add(-time.Hour)) || !slices.Equal(store.deleted, []string{"ws/ws-1/documents/d1/"}) ||
			!slices.Equal(q.forgotten, []string{"d1"}) {
			t.Fatalf("deleted = %v, forgotten = %v, before = %v", store.deleted, q.forgotten, q.purgedBy)
		}
		task.sweep(context.Background())
		if !slices.Equal(store.deleted, []string{"ws/ws-1/documents/d1/", "ws/ws-2/documents/d3/"}) || !slices.Equal(q.forgotten, []string{"d1", "d3"}) ||
			testutil.ToFloat64(documentsPurged)-purged != 2 {
			t.Fatalf("deleted = %v, forgotten = %v", store.deleted, q.forgotten)
		}
	})
	t.Run("deletes change batches past their retention", func(t *testing.T) {
		q := newQueue()
		key := "ws/changes/b1"
		q.expired = []*model.ConnectorChangeBatch{{ID: "b1", S3Key: &key}, {ID: "b2"}}
		task := newTask(q, nil)
		task.sweep(context.Background())
		if store := task.snapshots.(*objects); len(store.deleted) != 1 || store.deleted[0] != key || len(q.forgotten) != 2 {
			t.Fatalf("deleted = %v, forgotten = %v", store.deleted, q.forgotten)
		}
	})
}

func TestFoundrySyncRefresh(t *testing.T) {
	// Each due refresh is offered to the queue, which checks under the ontology's lock that no job is live.
	t.Run("offers each due refresh", func(t *testing.T) {
		q := newQueue()
		due := now.Add(-time.Minute)
		q.refreshes = []*model.FoundryOntology{{ID: "o1", WorkspaceID: "w", RefreshDueAt: &due}, {ID: "o2", WorkspaceID: "w", RefreshDueAt: &due}}
		q.queueable = map[string]bool{"o1": true}
		newTask(q, nil).refresh(context.Background())
		if !slices.Equal(q.offered, []string{"o1", "o2"}) {
			t.Fatalf("offered = %v", q.offered)
		}
	})
	// With apply off in a deployment, every refresh builds a new load.
	t.Run("builds every refresh with apply off", func(t *testing.T) {
		q := newQueue()
		due := now.Add(-time.Minute)
		q.refreshes = []*model.FoundryOntology{{ID: "o1", WorkspaceID: "w", RefreshDueAt: &due}}
		newTask(q, nil).refresh(context.Background())
		if !slices.Equal(q.kinds, []model.FoundryGraphJobKind{""}) {
			t.Fatalf("kinds = %v", q.kinds)
		}
	})
	// With apply on, the tick asks for an apply; the queue decides if it can.
	t.Run("asks for an apply with apply on", func(t *testing.T) {
		q := newQueue()
		due := now.Add(-time.Minute)
		q.refreshes = []*model.FoundryOntology{{ID: "o1", WorkspaceID: "w", RefreshDueAt: &due}}
		task := newTask(q, nil)
		task.deps.Cfg.Foundry.Graph.Apply = true
		task.refresh(context.Background())
		if !slices.Equal(q.kinds, []model.FoundryGraphJobKind{model.FoundryGraphJobApply}) {
			t.Fatalf("kinds = %v", q.kinds)
		}
	})
	// Held-back refreshes stay due; a full page of them must not hide the rest.
	t.Run("pages past refreshes it can't queue yet", func(t *testing.T) {
		q := newQueue()
		earlier, later := now.Add(-time.Hour), now.Add(-time.Minute)
		q.refreshes = []*model.FoundryOntology{
			{ID: "busy1", WorkspaceID: "w", RefreshDueAt: &earlier}, {ID: "busy2", WorkspaceID: "w", RefreshDueAt: &earlier},
			{ID: "ready", WorkspaceID: "w", RefreshDueAt: &later},
		}
		q.queueable = map[string]bool{"ready": true}
		newTask(q, nil).refresh(context.Background())
		if len(q.offered) != 3 {
			t.Fatalf("offered %d refreshes, want all 3 across pages of 2", len(q.offered))
		}
	})
}

func TestFoundrySyncReread(t *testing.T) {
	// Each ontology owed a re-read is offered to the queue, past a batch,
	// with the classes that pass on their own, this month's budget and now:
	// the queue checks under the ontology's lock that one is due.
	t.Run("offers each ontology owed a re-read", func(t *testing.T) {
		q := newQueue()
		cur := "l1"
		q.rereads = []*model.FoundryOntology{
			{ID: "o1", WorkspaceID: "w", CurrentLoadID: &cur}, {ID: "o2", WorkspaceID: "w", CurrentLoadID: &cur},
			{ID: "o3", WorkspaceID: "w", CurrentLoadID: &cur},
		}
		q.rereadable = map[string]bool{"o2": true}
		before := testutil.ToFloat64(rereadsQueued)
		newTask(q, nil).reread(context.Background())
		if len(q.reread) != 3 || q.reread[0].ontology != "o1" || q.reread[2].ontology != "o3" {
			t.Fatalf("offered = %+v", q.reread)
		}
		o := q.reread[0]
		if !slices.Contains(o.classes, "quota") || !slices.Contains(o.classes, "rate_limited") || slices.Contains(o.classes, "unsupported") ||
			!o.at.Equal(now) || o.budget.CapMicros != 100_000_000 || !o.budget.Since.Equal(time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)) {
			t.Fatalf("offer = %+v", o)
		}
		if testutil.ToFloat64(rereadsQueued)-before != 1 {
			t.Fatal("the queued re-read wasn't counted")
		}
	})
	t.Run("offers nothing when no load is owed one", func(t *testing.T) {
		q := newQueue()
		newTask(q, nil).reread(context.Background())
		if len(q.reread) != 0 {
			t.Fatalf("offered = %+v", q.reread)
		}
	})
}

// A load the workspace's AI stopped goes on once there is enough of it again:
// the period started over or the plan includes more, which both leave some, or
// new work runs on a key of its own.
func TestFoundrySyncGoOn(t *testing.T) {
	const half = allowancetest.Allowance / 2
	for name, c := range map[string]struct {
		used int64
		key  ai.Source
		goes bool
	}{
		"there is AI again":                     {used: 0, key: ai.SourceHelix, goes: true},
		"just enough for a document":            {used: half, key: ai.SourceHelix, goes: true},
		"too little to get anywhere":            {used: half + 1, key: ai.SourceHelix},
		"used up":                               {used: allowancetest.Allowance, key: ai.SourceHelix},
		"used up, and it brought a key instead": {used: allowancetest.Allowance, key: ai.SourceWorkspace, goes: true},
	} {
		t.Run(name, func(t *testing.T) {
			q := newQueue()
			q.waits = []*model.FoundryOntology{{ID: "o1", WorkspaceID: "w"}, {ID: "o2", WorkspaceID: "w"}, {ID: "o3", WorkspaceID: "w"}}
			q.wakeable = map[string]bool{"o2": true}
			ledger := &allowancetest.Ledger{}
			ledger.Use(c.used)
			task := newTask(q, nil)
			task.meter, task.models = ledger.Meter(), allowancetest.Key(c.key)
			before := testutil.ToFloat64(allowanceWakes)
			task.goOn(context.Background())
			want, wakes := []string(nil), 0.0
			if c.goes {
				want, wakes = []string{"o1", "o2", "o3"}, 1
			}
			if !slices.Equal(q.woken, want) || testutil.ToFloat64(allowanceWakes)-before != wakes {
				t.Fatalf("offered %v", q.woken)
			}
		})
	}
}

// No document is read again for a workspace whose AI is used up; on its own
// key, they are.
func TestFoundrySyncRereadsNothingUsedUp(t *testing.T) {
	for key, offered := range map[ai.Source]int{ai.SourceHelix: 0, ai.SourceWorkspace: 1} {
		q := newQueue()
		q.rereads = []*model.FoundryOntology{{ID: "o1", WorkspaceID: "w", CurrentLoadID: new("l1")}}
		ledger := &allowancetest.Ledger{}
		ledger.Use(allowancetest.Allowance)
		task := newTask(q, nil)
		task.meter, task.models = ledger.Meter(), allowancetest.Key(key)
		task.reread(context.Background())
		if len(q.reread) != offered {
			t.Errorf("key %d: offered = %+v", key, q.reread)
		}
	}
}
