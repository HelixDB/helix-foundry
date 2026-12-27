package foundrysyncworker

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/helixdb/helix-foundry/backend/pkg/log"
)

// auditSweeper is the store's side of the audit log's retention
// (store.Store's methods of the same names).
type auditSweeper interface {
	SweepFoundryAuditEvents(ctx context.Context, before time.Time, perWorkspace int) (int, error)
	PurgeDeletedWorkspacesAudit(ctx context.Context, batch int) (int, error)
}

// auditSweepEvery is how often the audit log is swept.
const auditSweepEvery = time.Hour

// auditSweepPerWorkspace is how many of one workspace's events a sweep or a
// purge deletes at most a tick: twenty of the store's short batches, so a
// workspace with years to let go of catches up over a few ticks without
// holding the others back.
const auditSweepPerWorkspace = 20 * 500

// auditSweepReason is why the sweep deleted an event: the label of
// helix_foundry_audit_swept_total.
type auditSweepReason string

// The reasons.
const (
	// auditSweptRetention is an event older than foundry.audit.retention.
	auditSweptRetention auditSweepReason = "retention"
	// auditSweptWorkspaceDeleted is an event of a workspace that is
	// deleted, being deleted, or gone.
	auditSweptWorkspaceDeleted auditSweepReason = "workspace_deleted"
)

var auditSwept = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "helix_foundry_audit_swept_total",
	Help: "Audit log events the sync worker deleted, by reason: retention (older than foundry.audit.retention) or workspace_deleted.",
}, []string{"reason"})

// sweepAudit lets the audit log's old events go, each tick: those older
// than foundry.audit.retention (none at 0, which keeps every one), then
// every event of a workspace that is deleted, being deleted or gone,
// whatever the retention. Each deletes at most auditSweepPerWorkspace of a
// workspace's events a tick, in short batches the store paces, and counts
// what it deleted even when it fails part way; a failure only waits for the
// next tick, and one doesn't keep the other from running. Every worker
// sweeps: two at once delete the same rows, which is harmless.
//
// Not in the transaction that deletes a workspace (a host's): a large
// delete inside it is unsafe on PlanetScale.
func (t *Task) sweepAudit(ctx context.Context) {
	if t.auditRetention > 0 {
		n, err := t.audit.SweepFoundryAuditEvents(ctx, t.now().Add(-t.auditRetention), auditSweepPerWorkspace)
		auditSwept.WithLabelValues(string(auditSweptRetention)).Add(float64(n))
		if err != nil {
			log.From(ctx).Error("sweep the audit log failed", "deleted", n, "err", err)
		}
	}
	n, err := t.audit.PurgeDeletedWorkspacesAudit(ctx, auditSweepPerWorkspace)
	auditSwept.WithLabelValues(string(auditSweptWorkspaceDeleted)).Add(float64(n))
	if err != nil {
		log.From(ctx).Error("purge deleted workspaces' audit log failed", "deleted", n, "err", err)
	}
}
