package foundrysyncworker

import (
	"context"
	"errors"
	"slices"

	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// release drops what deleted and paused connectors, and those of workspaces
// that may start no work, still hold on their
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
