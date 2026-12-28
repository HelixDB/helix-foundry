package foundrysyncworker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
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
			Extracted: ev.MaxExtracted}).WithGatewayPushes(d.DB)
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
	planCatalog, err := foundryplan.NewCatalog(d.Cfg.Billing.Plans, connector.KindNames())
	if err != nil {
		return nil, err
	}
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
		MonthBudget:      d.Cfg.Foundry.Graph.MonthBudget,
		Allowances:       d.Cfg.Foundry.SetAllowances(),
		Plans:            d.Plans,
		Accounts:         d.Accounts,
		SlackApps:        slackApps,
	}
	return &Task{
		deps: d, cfg: d.Cfg.Foundry.Sync, queue: d.DB, runner: s,
		workerID: id.NewWorkerID(), now: time.Now, tempDir: os.TempDir(),
		snapshots: snapshots, documents: documents, jitter: rand.Float64, lag: syncLag, releaser: s, releaseKinds: s.ReleaserKinds(),
		spacing:     model.EventSyncSpacing{After: ev.SyncAfter, PerMillionRows: ev.SyncAfterPerMillionRows},
		persistWait: time.Second, accounts: d.DB, broker: d.Accounts,
		slots: make(chan struct{}, d.Cfg.Foundry.Sync.Concurrency),
		audit: d.DB, auditRetention: d.Cfg.Foundry.Audit.Retention,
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
		}{{t.cfg.SchedulePoll, t.schedule}, {t.cfg.SchedulePoll, t.keepAccounts}, {t.cfg.RefreshPoll, t.refresh}, {t.cfg.RefreshPoll, t.reread}, {sweepEvery, t.sweep},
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

// release drops what deleted and paused connectors still hold on their
// sources, and what first reads cancelled in the last cancelledReleaseWindow
// took (ListCancelledFirstReads): a PostgreSQL replication slot no sync reads
// keeps WAL until the customer's disk fills. One whose source refuses is
// tried again next tick.
func (t *Task) release(ctx context.Context) {
	if len(t.releaseKinds) == 0 {
		return
	}
	stranded, err := t.queue.ListStrandedConnectorCursors(ctx, t.releaseKinds, sweepBatch)
	if err != nil {
		log.From(ctx).Warn("list stranded connector cursors failed", "err", err)
	}
	cancelled, err := t.queue.ListCancelledFirstReads(ctx, t.releaseKinds, cancelledReleaseWindow, sweepBatch)
	if err != nil {
		log.From(ctx).Warn("list cancelled first reads failed", "err", err)
	}
	for _, c := range append(stranded, cancelled...) {
		releaseCtx, cancel := context.WithTimeout(ctx, releaseTimeout)
		err := t.releaser.Release(releaseCtx, c)
		cancel()
		if err != nil {
			cursorReleases.WithLabelValues("failed").Inc()
			log.From(ctx).Warn("release connector cursor failed", "connector", c.ID, "kind", c.Kind, "err", err)
			continue
		}
		cursorReleases.WithLabelValues("released").Inc()
	}
}

// sweepTemp removes the downloads (S3's and PostHog's exports), snapshot
// files, rendered pieces (the events kind's), Convex reads and Triple Whale
// stages a killed container left behind: the scratch volume outlives the
// container. It runs before the worker claims its first sync, and by name:
// the document worker shares the volume and sweeps its own.
func (t *Task) sweepTemp(ctx context.Context) {
	for _, pattern := range []string{"foundry-s3-*", "foundry-posthog-*", "foundry-snapshot-*", "foundry-pieces-*", "foundry-convex-*",
		"foundry-triple-whale-*"} {
		matches, _ := filepath.Glob(filepath.Join(t.tempDir, pattern)) // the patterns are well formed
		for _, m := range matches {
			if err := os.RemoveAll(m); err != nil {
				log.From(ctx).Warn("remove a leftover sync file failed", "path", m, "err", err)
			}
		}
	}
}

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

// releaseCancelled gives back what a cancelled first read took on its
// source, as a first read that fails for good does (syncer.Run): it stored
// no cursor, so no stranded-cursor release finds its replication slot,
// which keeps WAL until the customer's disk fills. It runs on every way a
// cancel reaches the attempt: a renewal that finds the lease gone, a write
// the attempt made past the cancel (its finish, or a give-back as the
// worker stops). Only a sync someone cancelled: a lease another worker
// took is that worker's read, which uses the slot. And only while the
// connector has no live sync, a follow-up or one asked for since, whose
// own first read takes the slot up again. A source that refuses, or a read
// here that fails, is left to the release tick (releaseCancelledReads),
// which also finds a first read cancelled while it waited for a retry.
func (t *Task) releaseCancelled(ctx context.Context, sync *model.ConnectorSync) {
	if len(t.releaseKinds) == 0 {
		return
	}
	// Past the worker's stop too: a stop is no reason to strand the slot.
	ctx = context.WithoutCancel(ctx)
	ended, err := t.queue.GetConnectorSync(ctx, sync.WorkspaceID, sync.ID)
	if err != nil || ended.Status != model.ConnectorSyncCancelled {
		return
	}
	c, err := t.queue.GetConnector(ctx, sync.WorkspaceID, sync.ConnectorID)
	if err != nil || c.ChangeCursor != nil || !slices.Contains(t.releaseKinds, c.Kind) {
		return
	}
	if _, err := t.queue.GetActiveConnectorSync(ctx, sync.WorkspaceID, sync.ConnectorID); !errors.Is(err, store.ErrNotFound) {
		return
	}
	releaseCtx, cancel := context.WithTimeout(ctx, releaseTimeout)
	defer cancel()
	if err := t.releaser.Release(releaseCtx, c); err != nil {
		log.From(ctx).Warn("release after a cancelled sync failed", "connector", c.ID, "err", err)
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
	done := make(chan struct{})
	var lost atomic.Bool
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(t.cfg.Lease / 3)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				err := t.queue.RenewConnectorSyncLease(ctx, claimed.ID, *claimed.LeaseOwner, t.cfg.Lease)
				if errors.Is(err, store.ErrNotFound) {
					log.From(ctx).Warn("connector sync lease lost", "sync", claimed.ID)
					lost.Store(true)
					cancel()
					return
				}
				if err != nil {
					log.From(ctx).Warn("renew connector sync lease failed", "sync", claimed.ID, "err", err)
				}
			}
		}
	}()
	return func() bool {
		close(done)
		wg.Wait()
		return lost.Load()
	}
}

// outcome decides what an attempt leaves behind: done, retried after a
// backoff that doubles from a minute (or once the rate limit that refused
// it lifts), or failed for good, and with a terminal one the connector's
// next scheduled sync.
//
// A pushed connector (an event source, every sync of which is origin
// events, or a Slack connection through Helix's Slack app, whose syncs are
// the scheduler's or a settings change's) has no interval: it syncs when
// its data arrives, an arrival scheduling a sync when none is. After a
// sync, one whose tables failed alone too, it syncs again by what waits
// beyond its cursor: with nothing, it keeps what a send scheduled; with
// less than one read takes, it syncs after the spacing; with more, at once. The spacing grows
// with its table's rows, since each merge rewrites the table. Giving up on
// an outage tries again after the spacing too, by the rows its table held
// as the sync began or published since, whichever is more (a table only
// grows), so a merge that keeps failing part way runs no more often than
// one that succeeds.
func (t *Task) outcome(ctx context.Context, sync *model.ConnectorSync, result syncer.Result, err error) model.ConnectorSyncOutcome {
	outcome := t.syncOutcome(ctx, sync, result, err)
	// A windowed sync is beside the schedule: it neither moves nor pauses
	// it. A connector with no schedule of its own gets none.
	if sync.WindowStart != "" && outcome.RetryAt == nil {
		outcome.Schedule = nil
		if t.next(result) != nil {
			outcome.Schedule = &model.ConnectorScheduleOutcome{Pushed: model.ScheduleRestore{}}
		}
	}
	return outcome
}

func (t *Task) syncOutcome(ctx context.Context, sync *model.ConnectorSync, result syncer.Result, err error) model.ConnectorSyncOutcome {
	rows := result.Rows
	if err == nil {
		outcome := model.ConnectorSyncOutcome{Status: model.ConnectorSyncSucceeded, RowsSynced: &rows, Mode: result.Mode}
		if result.Pushed == nil {
			outcome.Schedule = &model.ConnectorScheduleOutcome{NextSyncAt: t.next(result), Every: result.SyncEverySeconds,
				Generation: result.AccountGeneration}
		} else {
			outcome.Schedule = t.pushedNext(result.Pushed)
		}
		return outcome
	}
	var failure *syncer.Failure
	if !errors.As(err, &failure) {
		failure = &syncer.Failure{Message: "the sync failed; Helix will retry", Err: err}
	}
	log.From(ctx).Warn("connector sync attempt failed", "sync", sync.ID, "connector", sync.ConnectorID,
		"attempt", sync.Attempts, "permanent", failure.Permanent, "err", err)
	// A sync whose tables failed alone published the rest; a retry would
	// fail those tables again.
	if !failure.Permanent && !failure.TablesFailed && sync.Attempts < t.cfg.MaxAttempts {
		retryAt := t.now().Add(time.Minute << (sync.Attempts - 1))
		// A rate limit refuses every attempt until it lifts, so the retry waits for it.
		var limit *connector.RateLimitError
		if errors.As(err, &limit) && limit.Until.After(retryAt) {
			retryAt = limit.Until
			if latest := t.now().Add(maxRateLimitWait); retryAt.After(latest) {
				retryAt = latest
			}
		}
		return model.ConnectorSyncOutcome{RetryAt: &retryAt, Error: failure.Message}
	}
	message := failure.Message
	gaveUp := fmt.Sprintf("%s (gave up after %d attempts)", failure.Message, sync.Attempts)
	if failure.TablesFailed {
		gaveUp = failure.Message
	}
	var schedule *model.ConnectorScheduleOutcome
	switch {
	case failure.PlanRequired:
		// Buying the plan again is the fix, and nothing tells the schedule; it checks back daily.
		day := t.now().Add(24 * time.Hour)
		schedule = &model.ConnectorScheduleOutcome{NextSyncAt: &day, Paused: message, Every: result.SyncEverySeconds,
			Generation: result.AccountGeneration}
	case failure.Permanent:
		// The same refusal comes back every time until the owner changes something.
		schedule = &model.ConnectorScheduleOutcome{Paused: message, Every: result.SyncEverySeconds, Generation: result.AccountGeneration}
	case failure.TablesFailed && result.Pushed != nil:
		// The rest published and the cursor moved on, so what waits beyond
		// it decides, as after a success: a table that fails alone again
		// waits for arrivals rather than syncing every spacing.
		schedule = t.pushedNext(result.Pushed)
	case sync.Origin == model.ConnectorSyncEvents || result.PushedConnector:
		// Arrivals schedule a sync only when none is due: the plan's
		// interval would hold back what they buffer until then.
		message = gaveUp
		schedule = &model.ConnectorScheduleOutcome{Pushed: model.PushedNotBefore{At: t.now().Add(t.spacing.For(max(result.StoredRows, rows)))}}
	default:
		message = gaveUp
		schedule = &model.ConnectorScheduleOutcome{NextSyncAt: t.next(result), Every: result.SyncEverySeconds,
			Generation: result.AccountGeneration}
	}
	return model.ConnectorSyncOutcome{Status: model.ConnectorSyncFailed, Error: message, RowsSynced: &rows, Mode: result.Mode, Schedule: schedule}
}

// pushedNext schedules a pushed connector by what waits beyond the cursor
// its sync stored: with nothing, it keeps what a send scheduled; with more
// than one read takes, it syncs at once; else after the spacing.
func (t *Task) pushedNext(pushed *syncer.PushedResult) *model.ConnectorScheduleOutcome {
	switch pushed.Backlog {
	case connector.BacklogNone:
		return &model.ConnectorScheduleOutcome{Pushed: model.PushedKeep{}}
	case connector.BacklogMore:
		return &model.ConnectorScheduleOutcome{Pushed: model.PushedAt{At: t.now()}}
	default: // BacklogSome, and any value it may gain: a sync after the spacing strands no piece
		return &model.ConnectorScheduleOutcome{Pushed: model.PushedNotBefore{At: t.now().Add(t.spacing.For(pushed.Rows))}}
	}
}

// next is when the connector syncs again: the plan's interval or the owner's
// longer one, never below the plan's shortest or the kind's own floor,
// stretched by up to 5% so connectors created together spread out. Nil means
// manual only.
func (t *Task) next(result syncer.Result) *time.Time {
	rules, choice := foundryplan.SyncRules{Every: unscheduledRetry}, result.SyncEverySeconds
	if result.Plan != nil {
		rules = result.Plan.Sync
	} else if choice != nil && *choice > 0 {
		// Stopped before reading the plan: an hour, whatever the owner chose.
		choice = nil
	}
	every, ok := rules.Interval(choice, result.MinEvery)
	if !ok {
		return nil
	}
	at := t.now().Add(every + time.Duration(t.jitter()*0.05*float64(every)))
	return &at
}

// schedule queues a sync for every connector whose time has come.
func (t *Task) schedule(ctx context.Context) {
	for ctx.Err() == nil {
		n, err := t.queue.QueueDueConnectorSyncs(ctx, t.cfg.ScheduleBatch, t.spacing.After)
		if err != nil {
			log.From(ctx).Error("queue scheduled connector syncs failed", "err", err)
			return
		}
		syncScheduled.Add(float64(n))
		if n < t.cfg.ScheduleBatch {
			return
		}
	}
}

// refresh queues a refresh load for every ontology whose refresh is due and
// can run now; one with a live job stays owed. A spent month holds none
// back: a refresh with nothing to spend replays its documents at $0.
func (t *Task) refresh(ctx context.Context) {
	// A refresh held back by a live job stays due; paging past it keeps a
	// page of those from starving every one after them.
	var afterDue time.Time
	var afterID string
	for ctx.Err() == nil {
		due, err := t.queue.ListDueFoundryRefreshes(ctx, afterDue, afterID, t.cfg.ScheduleBatch)
		if err != nil {
			log.From(ctx).Error("list due foundry refreshes failed", "err", err)
			return
		}
		for _, o := range due {
			job := &model.FoundryGraphJob{ID: id.New()}
			if t.deps.Cfg.Foundry.Graph.Apply {
				job.Kind = model.FoundryGraphJobApply
			}
			queued, err := t.queue.QueueFoundryRefresh(ctx, o.WorkspaceID, o.ID, job)
			if err != nil {
				log.From(ctx).Warn("queue foundry refresh failed", "ontology", o.ID, "err", err)
				continue
			}
			if queued {
				refreshesQueued.Inc()
			}
		}
		if len(due) < t.cfg.ScheduleBatch {
			return
		}
		last := due[len(due)-1]
		afterDue, afterID = *last.RefreshDueAt, last.ID
	}
}

// reread queues a re-read of each current load's documents the model left
// unread for a reason that passes on its own (ai.RereadFailures: the
// provider's quota or account, or a busy provider) once it is due:
// 15 minutes after the job that left them, then twice as long after each
// re-read that left some still unread, up to 6 hours, for about a week
// (model.FoundryLoadUnread.RereadAt). An ontology with a live job waits for
// its end; a month whose budget for work no one started is spent waits for
// the next. Choosing this over a "read again" action a person takes: the
// failure is the provider's, which no owner fixes on Helix's key, a
// re-read the model refuses again costs nothing, and a person may never
// notice (the loads of 2026-11-14 sat unread for days).
func (t *Task) reread(ctx context.Context) {
	classes := ai.RereadFailures()
	afterID := ""
	for ctx.Err() == nil {
		owed, err := t.queue.ListFoundryRereads(ctx, classes, afterID, t.cfg.ScheduleBatch)
		if err != nil {
			log.From(ctx).Error("list foundry re-reads failed", "err", err)
			return
		}
		for _, o := range owed {
			queued, err := t.queue.QueueFoundryReread(ctx, o.WorkspaceID, o.ID, classes, &model.FoundryGraphJob{ID: id.New()},
				t.deps.Cfg.Foundry.Graph.MonthBudget(t.now()), t.now())
			if err != nil {
				log.From(ctx).Warn("queue foundry re-read failed", "ontology", o.ID, "err", err)
				continue
			}
			if queued {
				rereadsQueued.Inc()
				log.From(ctx).Info("queued a re-read of documents the model left unread", "ontology", o.ID, "load", *o.CurrentLoadID)
			}
		}
		if len(owed) < t.cfg.ScheduleBatch {
			return
		}
		afterID = owed[len(owed)-1].ID
	}
}

// sweep deletes purged documents (purge), then replaced snapshots
// (sweepSnapshots), then change batches (sweepChangeBatches). Each logs its
// failure and leaves the next to run.
func (t *Task) sweep(ctx context.Context) {
	t.purge(ctx)
	t.sweepSnapshots(ctx)
	t.sweepChangeBatches(ctx)
}

// sweepSnapshots deletes the replaced snapshots of the next sweepBatch past
// the grace that nothing reads (a deleted connector's tables are among them):
// no live load job, and no current load whose subgraphs a reload may leave as
// they are (ListReplacedSnapshots). It goes through them all a page a tick,
// from where the last tick stopped, then starts over, so those it keeps, or
// fails to delete, never hold back the rest. The cursor lives in memory: a
// new worker starts from the oldest. Only this tick reads or moves it.
//
// The live jobs' snapshots are read first: a job that ends in between has
// left its snapshots to its load, which the list then keeps.
func (t *Task) sweepSnapshots(ctx context.Context) {
	keys, err := t.queue.ListPinnedSnapshotKeys(ctx)
	if err != nil {
		log.From(ctx).Error("list pinned snapshots failed", "err", err)
		return
	}
	pinned := map[string]bool{}
	for _, k := range keys {
		pinned[k] = true
	}
	replaced, next, err := t.queue.ListReplacedSnapshots(ctx, t.now().Add(-t.cfg.ReplacedSnapshotGrace), t.snapshotsSwept, sweepBatch)
	if err != nil {
		log.From(ctx).Error("list replaced snapshots failed", "err", err)
		return
	}
	t.snapshotsSwept = next
	for _, r := range replaced {
		if pinned[r.S3Key] {
			continue
		}
		if err := t.snapshots.Delete(ctx, r.S3Key); err != nil {
			log.From(ctx).Warn("delete replaced snapshot failed", "key", r.S3Key, "err", err)
			continue
		}
		if err := t.queue.DeleteReplacedSnapshot(ctx, r.ID); err != nil {
			log.From(ctx).Warn("forget replaced snapshot failed", "id", r.ID, "err", err)
			continue
		}
		snapshotsSwept.Inc()
	}
}

// sweepChangeBatches deletes change batches past their retention or of a
// deleted connector.
func (t *Task) sweepChangeBatches(ctx context.Context) {
	expired, err := t.queue.ListExpiredChangeBatches(ctx, t.now().Add(-t.cfg.ChangeRetention), sweepBatch)
	if err != nil {
		log.From(ctx).Error("list expired change batches failed", "err", err)
		return
	}
	for _, b := range expired {
		if b.S3Key != nil {
			if err := t.snapshots.Delete(ctx, *b.S3Key); err != nil {
				log.From(ctx).Warn("delete change batch failed", "key", *b.S3Key, "err", err)
				continue
			}
		}
		if err := t.queue.DeleteConnectorChangeBatch(ctx, b.ID); err != nil {
			log.From(ctx).Warn("forget change batch failed", "id", b.ID, "err", err)
			continue
		}
		batchesSwept.Inc()
	}
}

// purge deletes everything the bucket holds of each document whose purge
// row is past the grace and that no live load job holds
// (ListFoundryDocumentPurges): a sync's reservation no publish claimed, or a
// connector's document replaced or removed at its source. A publish claims
// only reservations younger than half the grace, so none of these is being
// published. A document whose prefix fails to delete keeps its row for the
// next tick.
func (t *Task) purge(ctx context.Context) {
	purges, err := t.queue.ListFoundryDocumentPurges(ctx, t.now().Add(-t.cfg.ReplacedSnapshotGrace), sweepBatch)
	if err != nil {
		log.From(ctx).Error("list purged documents failed", "err", err)
		return
	}
	for _, p := range purges {
		if err := t.documents.DeletePrefix(ctx, document.Prefix(p.WorkspaceID, p.DocumentID)); err != nil {
			log.From(ctx).Warn("delete purged document failed", "document", p.DocumentID, "err", err)
			continue
		}
		if err := t.queue.DeleteFoundryDocumentPurge(ctx, p.DocumentID); err != nil {
			log.From(ctx).Warn("forget purged document failed", "document", p.DocumentID, "err", err)
			continue
		}
		documentsPurged.Inc()
	}
}
