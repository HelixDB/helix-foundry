package foundrysyncworker

import (
	"context"
	"os"
	"path/filepath"

	"github.com/helixdb/helix-foundry/backend/data/document"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
)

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
