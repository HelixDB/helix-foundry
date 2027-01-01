package foundrysyncworker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/prometheus/client_golang/prometheus"
	"go.uber.org/dig"

	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/data/document"
	"github.com/helixdb/helix-foundry/backend/data/events"
	"github.com/helixdb/helix-foundry/backend/data/snapshot"
	"github.com/helixdb/helix-foundry/backend/data/syncer"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryplan "github.com/helixdb/helix-foundry/backend/host/ports/plan"
	"github.com/helixdb/helix-foundry/backend/internal/objectstore"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/server/endpoint"
	"github.com/helixdb/helix-foundry/backend/server/workers/kit"
	"github.com/helixdb/helix-foundry/backend/slack"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
	"github.com/helixdb/helix-foundry/backend/workspace/allowance"
)

const Name = "foundry-sync-worker"

type Deps struct {
	dig.In

	Cfg    *config.Config
	Logger *slog.Logger
	Health endpoint.Health `optional:"true"`
	DB     store.Store     `optional:"true"`
	// Plans says which plan each workspace holds, and so how its connectors
	// sync; nil where none is sold.
	Plans ports.PlanReader `optional:"true"`
	AWS   aws.Config       `optional:"true"`
	// Objects is the data bucket when the host keeps it elsewhere than S3
	// (an install on Azure); nil, it is the S3 store AWS reaches.
	Objects *objectstore.Store `optional:"true"`
	// Accounts gives signed-in connectors their tokens; nil where none sign in.
	Accounts ports.ProviderAccounts `optional:"true"`
	// SlackRelay calls Slack for a standalone install's installs of Helix's
	// Slack app, through Helix's relay; nil hosted, where each install's
	// own token does.
	SlackRelay syncer.SlackCallers `optional:"true"`
}

type syncQueue interface {
	ClaimConnectorSync(ctx context.Context, workerID string, lease time.Duration, maxRunning int) (*model.ConnectorSync, error)
	RenewConnectorSyncLease(ctx context.Context, id, workerID string, lease time.Duration) error
	FinishConnectorSync(ctx context.Context, id, workerID string, outcome model.ConnectorSyncOutcome) error
	RequeueConnectorSync(ctx context.Context, id, workerID string) error
	QueueDueConnectorSyncs(ctx context.Context, limit int, eventsAfter time.Duration) (int, error)
	GetConnector(ctx context.Context, workspaceID, id string) (*model.Connector, error)
	GetConnectorSync(ctx context.Context, workspaceID, id string) (*model.ConnectorSync, error)
	GetActiveConnectorSync(ctx context.Context, workspaceID, connectorID string) (*model.ConnectorSync, error)
	ListReplacedSnapshots(ctx context.Context, before time.Time, after model.ReplacedSnapshotCursor, limit int) (
		[]*model.ReplacedSnapshot, model.ReplacedSnapshotCursor, error)
	DeleteReplacedSnapshot(ctx context.Context, id string) error
	ListPinnedSnapshotKeys(ctx context.Context) ([]string, error)
	ListExpiredChangeBatches(ctx context.Context, before time.Time, limit int) ([]*model.ConnectorChangeBatch, error)
	DeleteConnectorChangeBatch(ctx context.Context, id string) error
	ListDueFoundryRefreshes(ctx context.Context, afterDue time.Time, afterID string, limit int) ([]*model.FoundryOntology, error)
	QueueFoundryRefresh(ctx context.Context, workspaceID, ontologyID string, job *model.FoundryGraphJob) (bool, error)
	ListFoundryRereads(ctx context.Context, classes []string, afterID string, limit int) ([]*model.FoundryOntology, error)
	QueueFoundryReread(ctx context.Context, workspaceID, ontologyID string, classes []string, job *model.FoundryGraphJob,
		budget model.FoundryGraphBudget, now time.Time) (bool, error)
	ListFoundryAllowanceWaits(ctx context.Context, afterID string, limit int) ([]*model.FoundryOntology, error)
	QueueFoundryAllowanceWake(ctx context.Context, workspaceID, ontologyID, jobID string, budget model.FoundryGraphBudget) (bool, error)
	ListStrandedConnectorCursors(ctx context.Context, kinds []string, limit int) ([]*model.Connector, error)
	ListCancelledFirstReads(ctx context.Context, kinds []string, within time.Duration, limit int) ([]*model.Connector, error)
	ListFoundryDocumentPurges(ctx context.Context, before time.Time, limit int) ([]*model.FoundryDocumentPurge, error)
	DeleteFoundryDocumentPurge(ctx context.Context, documentID string) error
	ListFoundryEventBatchPurges(ctx context.Context, deletedBefore time.Time, limit int) ([]*model.FoundryEventBatch, error)
	DeleteFoundryEventBatch(ctx context.Context, id string, deletedBefore time.Time) error
	ListFoundryEventSourcePurges(ctx context.Context, deletedBefore time.Time, after model.FoundryEventSourcePurge, limit int) (
		[]model.FoundryEventSourcePurge, error)
	FinishFoundryEventSourcePurge(ctx context.Context, p model.FoundryEventSourcePurge, deletedBefore time.Time) error
	DeleteExpiredEventSyncs(ctx context.Context, finishedBefore time.Time, limit int) (int, error)
	SweepGateway(ctx context.Context, now time.Time, limit int) (int, error)
}

// documentPurger deletes what the bucket holds of a document (document.Store).
type documentPurger interface {
	DeletePrefix(ctx context.Context, prefix string) error
}

// bucket is what the sweep and the purge delete from the Foundry data bucket.
type bucket interface {
	Delete(ctx context.Context, key string) error
	// DeletePrefix deletes every object under a folder, a key ending in "/".
	DeletePrefix(ctx context.Context, prefix string) error
}

type syncRunner interface {
	Run(ctx context.Context, sync *model.ConnectorSync) (syncer.Result, error)
}

// cursorReleaser gives back what a stranded connector holds on its source.
type cursorReleaser interface {
	Release(ctx context.Context, c *model.Connector) error
}

// sweepBatch is how many replaced snapshots, change batches, documents, event
// batches, event sources or event source syncs one sweep or purge tick deletes
// at most.
const sweepBatch = 500

// sweepEvery is how often the sweep runs.
const sweepEvery = time.Minute

// unscheduledRetry is when a sync that failed before reading the plan tries again.
const unscheduledRetry = time.Hour

// maxRateLimitWait bounds how long a retry waits for a provider's rate limit
// to lift (connector.RateLimitError), whatever time its answer names.
const maxRateLimitWait = 6 * time.Hour

// releaseEvery is how often stranded cursors are released; a source that
// can't be reached is tried again at the next tick.
const releaseEvery = 10 * time.Minute

// cancelledReleaseWindow is how long after a first read is cancelled the
// release tick gives back what it took: a few ticks, so a source that can't
// be reached at one is tried at the next, without dialling a database that
// holds nothing for long. A worker down for longer leaves the slot to the
// connector's next first read.
const cancelledReleaseWindow = time.Hour

// releaseTimeout bounds one connector's release, which dials its source.
const releaseTimeout = 30 * time.Second

// persistTries is how many times persist tries a write, and persistTimeout
// bounds each; three short tries fit a pod's termination grace.
const (
	persistTries   = 3
	persistTimeout = 5 * time.Second
)

// Task runs queued connector syncs, foundry.sync.concurrency at a time.
type Task struct {
	deps     Deps
	cfg      config.SyncConfig
	queue    syncQueue
	runner   syncRunner
	workerID string
	now      func() time.Time
	worker   kit.Worker
	// tempDir holds syncs' downloads and snapshot files.
	tempDir string
	// snapshots is where the sweep deletes replaced snapshots and expired
	// batches, and the purge deleted event sources' batch objects; documents
	// where it deletes purged documents.
	snapshots bucket
	documents documentPurger
	// jitter returns a fraction in [0, 1) that stretches an interval by up to 5%.
	jitter func() float64
	// persistWait is how long persist waits between tries.
	persistWait time.Duration
	// lag records how long a scheduled sync waited for its first claim.
	lag prometheus.Observer
	// releaser drops what deleted and paused connectors of releaseKinds hold on their sources.
	releaser     cursorReleaser
	releaseKinds []string
	// spacing is how long an event source waits between syncs (foundry.events).
	spacing model.EventSyncSpacing
	// snapshotsSwept is where the sweep's pass over the replaced snapshots
	// stands (sweepSnapshots).
	snapshotsSwept model.ReplacedSnapshotCursor
	// sourcesPurged is the last deleted event source the purge is done
	// with, every one deleted before it done too (purgeEvents).
	sourcesPurged model.FoundryEventSourcePurge
	// accounts is the store's side of signed-in connectors' accounts, and
	// broker the host's (Deps.Accounts): nil where none sign in, and
	// keepAccounts does nothing.
	accounts accountQueue
	broker   ports.ProviderAccounts
	// slots holds one token per sync running (foundry.sync.concurrency), and
	// running counts them, so Start waits for the last to record its end.
	slots   chan struct{}
	running sync.WaitGroup
	// audit is the store's side of the audit log's retention, and
	// auditRetention how long its events are kept (foundry.audit.retention;
	// 0 for ever).
	audit          auditSweeper
	auditRetention time.Duration
	// meter says where a workspace's AI allowance stands, which loads that
	// wait for it and API sources' documents go by, and models whose key its
	// new work runs on.
	meter  *allowance.Meter
	models allowance.Choices
}

func New(d Deps) (*Task, error) {
	if d.DB == nil {
		return nil, errors.New("foundry-sync-worker: db not configured")
	}
	keys, err := connector.NewKeyring(d.Cfg.Foundry.Connectors)
	if err != nil {
		return nil, err
	}
	// Event sources' batch objects share the bucket with the snapshots.
	objects := objectstore.Or(d.Objects, d.AWS)
	snapshots := snapshot.NewS3(objects.API, d.Cfg.Foundry.Sync.DataBucket)
	documents := document.On(objects, d.Cfg.Foundry.Sync.DataBucket)
	ev := d.Cfg.Foundry.Events
	endpoints := connector.DefaultEndpoints()
	endpoints.GitHubAppInstall = d.Cfg.Foundry.Connectors.GitHubAppInstallURL
	catalog := connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: d.Cfg.Foundry.Connectors.AllowPrivateHosts},
		connector.NewS3Options(d.Cfg, d.AWS), connector.EventsOptions{Batches: d.DB, Objects: snapshots,
			Budget:    events.ReadBudget{Batches: ev.MaxBatchesPerSync, Pieces: ev.MaxPiecesPerSync, Bytes: ev.MaxBytesPerSync},
			Extracted: ev.MaxExtracted}).WithGatewayPushes(d.DB).Offering(d.Cfg.Foundry.Connectors.Kinds)
	// Slack connectors read through Helix's Slack app fold its feed into
	// their day mirror, beside the snapshots; hosted holds the installs'
	// bot tokens they read with, and a standalone install reaches Slack
	// through Helix's relay (Deps.SlackRelay).
	sl := d.Cfg.Foundry.Slack
	var slackApps syncer.SlackApps
	if sl.Enabled && sl.Feed.Enabled {
		catalog = catalog.WithSlackFeed(connector.SlackFeedOptions{Feed: d.DB, Objects: snapshots,
			Budget:     model.SlackFeedBudget{Rows: sl.Feed.ReadBudget.Rows, Bytes: sl.Feed.ReadBudget.Bytes},
			HelixAppID: sl.AppID, DirectoryEvery: sl.Feed.DirectoryEvery, RedocumentEvery: sl.Feed.RedocumentEvery, RepliesDays: sl.Backfill.RepliesDays})
		if !d.Cfg.Host.Local || d.SlackRelay != nil {
			slackApps = syncer.HostedSlackApps{DB: d.DB, Keys: keys, AppID: sl.AppID, Required: slack.FeedScopes(sl.Feed.Enabled, sl.Follow.Enabled),
				OrphanRetention: sl.Feed.OrphanRetention, Caller: d.SlackRelay}
		}
	}
	planCatalog, err := foundryplan.NewCatalog(d.Cfg.Billing.Plans)
	if err != nil {
		return nil, err
	}
	resolver, err := ai.NewResolver(d.Cfg, d.DB, d.Plans)
	if err != nil {
		return nil, err
	}
	meter := allowance.NewMeter(d.Cfg.Billing, d.DB, resolver.Plans)
	s := &syncer.Syncer{
		DB:               d.DB,
		Catalog:          catalog,
		Keys:             keys,
		PlanCatalog:      planCatalog,
		Refresh:          d.DB,
		Snapshots:        snapshots,
		MaxRows:          d.Cfg.Foundry.Sync.MaxRowsPerTable,
		MaxBytes:         d.Cfg.Foundry.Sync.MaxTableBytes,
		Documents:        documents,
		MaxDocumentBytes: d.Cfg.Foundry.Documents.MaxBytes,
		MaxPDFBytes:      d.Cfg.Foundry.Documents.MaxPDFBytes,
		MaxPerStream:     d.Cfg.Foundry.Documents.MaxPerStream,
		PurgeGrace:       d.Cfg.Foundry.Sync.ReplacedSnapshotGrace,
		MonthBudget:      func(now time.Time) model.FoundryGraphBudget { return d.Cfg.FoundryAt(now).Graph.MonthBudget(now) },
		Allowances:       func(now time.Time) map[string]model.FoundrySetAllowance { return d.Cfg.FoundryAt(now).SetAllowances() },
		AIUsedUp: func(ctx context.Context, workspaceID string) (bool, error) {
			s, err := meter.NewWork(ctx, resolver, workspaceID)
			return s != nil && s.UsedUp != nil, err
		},
		Plans:     d.Plans,
		Accounts:  d.Accounts,
		SlackApps: slackApps,
	}
	return &Task{
		deps: d, cfg: d.Cfg.Foundry.Sync, queue: d.DB, runner: s,
		workerID: id.NewWorkerID(), now: time.Now, tempDir: os.TempDir(),
		snapshots: snapshots, documents: documents, jitter: rand.Float64, lag: syncLag, releaser: s, releaseKinds: s.ReleaserKinds(),
		spacing:     model.EventSyncSpacing{After: ev.SyncAfter, PerMillionRows: ev.SyncAfterPerMillionRows},
		persistWait: time.Second, accounts: d.DB, broker: d.Accounts,
		slots: make(chan struct{}, d.Cfg.Foundry.Sync.Concurrency),
		audit: d.DB, auditRetention: d.Cfg.Foundry.Audit.Retention,
		meter: meter, models: resolver,
	}, nil
}

func (t *Task) Name() string { return Name }

func (t *Task) Start(ctx context.Context) error {
	t.sweepTemp(ctx)
	return t.worker.Run(ctx, Name, t.cfg.HTTP.Listen, t.deps.Health, t.deps.Logger, func(ctx context.Context) error {
		// A sync can run for hours; the schedule and the accounts it keeps,
		// the refreshes, the sweeps and the purge tick beside it.
		var side sync.WaitGroup
		for _, tick := range []struct {
			every time.Duration
			fn    func(context.Context)
		}{{t.cfg.SchedulePoll, t.schedule}, {t.cfg.SchedulePoll, t.keepAccounts}, {t.cfg.RefreshPoll, t.refresh}, {t.cfg.RefreshPoll, t.reread}, {t.cfg.RefreshPoll, t.goOn}, {sweepEvery, t.sweep},
			{sweepEvery, t.purgeEvents}, {sweepEvery, t.sweepGateway}, {releaseEvery, t.release}, {auditSweepEvery, t.sweepAudit}} {
			side.Add(1)
			go func() {
				defer side.Done()
				kit.Tick(ctx, tick.every, tick.fn)
			}()
		}
		kit.Tick(ctx, t.cfg.PollInterval, t.drain)
		side.Wait()
		t.running.Wait()
		return nil
	})
}

func (t *Task) Stop(ctx context.Context) error { return t.worker.Stop(ctx) }

// drain claims due syncs while a slot is free, each run in a slot of its
// own, until none is due; the next tick claims again. A workspace runs at
// most foundry.sync.max_running_per_workspace syncs of a class at once,
// whichever workers run them (ClaimConnectorSync). Each claim has a lease
// owner of its own, so an attempt whose lease ran out is refused every write
// once the sync is claimed again, by this worker too.
func (t *Task) drain(ctx context.Context) {
	for ctx.Err() == nil {
		select {
		case t.slots <- struct{}{}:
		case <-ctx.Done():
			return
		}
		claimed, err := t.queue.ClaimConnectorSync(ctx, id.NewLeaseOwner(t.workerID), t.cfg.Lease, t.cfg.MaxRunningPerWorkspace)
		if err != nil || claimed == nil {
			<-t.slots
			if err != nil {
				log.From(ctx).Error("claim connector sync failed", "err", err)
			}
			return
		}
		t.running.Add(1)
		go func() {
			defer func() { <-t.slots; t.running.Done() }()
			t.process(ctx, claimed)
		}()
	}
}

// process runs one attempt while renewing its lease, then records the outcome.
// Losing the lease cancels the attempt: another claim owns the sync now.
//
// A sync claimed past its last attempt is not run. Only an attempt whose end
// was never recorded comes back past the last: its lease ran out, most likely
// because the sync killed its pod, and running it again would kill the next
// pod too, with no end. It fails for good and pauses the connector, worked
// out from the interval the connector has so the finish's guard lets the
// pause through. A connector that never stored a cursor gives back what its
// first read took, as a first read that fails for good does.
//
// So that only such an attempt comes back past the last, every other end is
// recorded: the outcome is written past the worker's stop and a passing
// error (persist), and an attempt the worker's stop cut short gives the sync
// back uncounted (RequeueConnectorSync), so a deploy never brings a sync
// nearer its last attempt. A pod killed from outside still counts an attempt
// of the sync it was running, such as when the document worker beside it
// runs out of memory or its node goes: the cap holds a few such kills.
func (t *Task) process(ctx context.Context, sync *model.ConnectorSync) {
	if sync.Origin == model.ConnectorSyncSchedule && sync.Attempts == 1 {
		t.lag.Observe(t.now().Sub(sync.CreatedAt).Seconds())
	}
	var result syncer.Result
	var err error
	if sync.Attempts > t.cfg.MaxAttempts {
		c, getErr := t.queue.GetConnector(ctx, sync.WorkspaceID, sync.ConnectorID)
		if getErr != nil && !errors.Is(getErr, store.ErrNotFound) {
			// The lease runs out again, and the next claim tries again.
			log.From(ctx).Warn("load the connector of a stopped sync failed", "sync", sync.ID, "err", getErr)
			return
		}
		if c != nil {
			result.SyncEverySeconds = c.SyncEverySeconds
			result.AccountGeneration = syncer.AccountGeneration(c)
			if c.ChangeCursor == nil && slices.Contains(t.releaseKinds, c.Kind) {
				releaseCtx, cancel := context.WithTimeout(ctx, releaseTimeout)
				if releaseErr := t.releaser.Release(releaseCtx, c); releaseErr != nil {
					log.From(ctx).Warn("release after a stopped sync failed", "connector", c.ID, "err", releaseErr)
				}
				cancel()
			}
		}
		err = &syncer.Failure{Message: fmt.Sprintf("the sync stopped its worker after %d attempts; Helix paused it", sync.Attempts-1),
			Permanent: true}
	} else {
		runCtx, cancel := context.WithTimeout(ctx, t.cfg.Timeout)
		defer cancel()
		stopRenewing := t.renewLease(runCtx, cancel, sync)
		result, err = t.runner.Run(runCtx, sync)
		if lost := stopRenewing(); lost {
			// Cancelled (CancelConnectorSync), or another worker holds it
			// now: its end is recorded already, or is that worker's, and
			// every write of this attempt past the loss was refused.
			log.From(ctx).Info("connector sync attempt stopped: its lease is gone", "sync", sync.ID)
			t.releaseCancelled(ctx, sync)
			return
		}
		if err != nil && ctx.Err() != nil {
			// The worker is stopping and cut the attempt short; what it
			// wrote, a later attempt writes again.
			if err := t.persist(ctx, func(ctx context.Context) error {
				return t.queue.RequeueConnectorSync(ctx, sync.ID, *sync.LeaseOwner)
			}); err != nil {
				log.From(ctx).Warn("give back a connector sync failed", "sync", sync.ID, "err", err)
				if errors.Is(err, store.ErrNotFound) {
					t.releaseCancelled(ctx, sync)
				}
				return
			}
			syncRuns.WithLabelValues("requeued").Inc()
			return
		}
	}

	outcome := t.outcome(ctx, sync, result, err)
	rows := result.Rows
	if err := t.persist(ctx, func(ctx context.Context) error {
		return t.queue.FinishConnectorSync(ctx, sync.ID, *sync.LeaseOwner, outcome)
	}); err != nil {
		log.From(ctx).Warn("finish connector sync failed", "sync", sync.ID, "err", err)
		if errors.Is(err, store.ErrNotFound) {
			// Cancelled while the attempt ended: a write it made past the
			// cancel was refused before a renewal saw it, or the finish was.
			t.releaseCancelled(ctx, sync)
		}
		return
	}
	switch {
	case outcome.Status == model.ConnectorSyncSucceeded:
		syncRuns.WithLabelValues("succeeded").Inc()
		syncRows.Add(float64(rows))
		syncChanges.WithLabelValues(string(result.Mode)).Inc()
	case outcome.RetryAt != nil:
		syncRuns.WithLabelValues("retried").Inc()
	default:
		syncRuns.WithLabelValues("failed").Inc()
	}
}

// persist runs write, which records what became of a claimed sync, past the
// worker's stop and a passing error: up to persistTries times, t.persistWait
// apart, each within persistTimeout. ErrNotFound, a lease another worker
// holds now, is final. A write never made leaves the sync to its lease, and
// the next claim counts an attempt that may have succeeded.
func (t *Task) persist(ctx context.Context, write func(context.Context) error) error {
	ctx = context.WithoutCancel(ctx)
	var err error
	for try := range persistTries {
		if try > 0 {
			time.Sleep(t.persistWait)
		}
		writeCtx, cancel := context.WithTimeout(ctx, persistTimeout)
		err = write(writeCtx)
		cancel()
		if err == nil || errors.Is(err, store.ErrNotFound) {
			return err
		}
	}
	return err
}

// renewLease renews the claimed sync's lease every third of it until stop, and cancels
// the attempt once a renewal finds the lease gone: the sync was cancelled, or
// its lease ran out and another claim took it. stop says whether it did.
func (t *Task) renewLease(ctx context.Context, cancel context.CancelFunc, claimed *model.ConnectorSync) (stop func() (lost bool)) {
	return kit.Lease{
		Every: t.cfg.Lease / 3, Gone: store.ErrNotFound,
		Renew: func(ctx context.Context) error {
			return t.queue.RenewConnectorSyncLease(ctx, claimed.ID, *claimed.LeaseOwner, t.cfg.Lease)
		},
		Lost: "connector sync lease lost", Failed: "renew connector sync lease failed", Attrs: []any{"sync", claimed.ID},
	}.Hold(ctx, cancel)
}
