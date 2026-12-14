package store

import (
	"context"

	"github.com/helixdb/helix-foundry/backend/audit"
)

// ErrAuditOutsideTx is errAuditOutsideTx, for the tests that stage outside
// a transaction.
var ErrAuditOutsideTx = errAuditOutsideTx

// StageAuditIn is st's stageAudit: st is a Store of this package, the pool's
// or a transaction's.
func StageAuditIn(ctx context.Context, st Store, ref audit.Ref) error {
	return st.(*mysqlDB).stageAudit(ctx, ref)
}

// AppendSystemAudit is appendSystemAudit.
func AppendSystemAudit(ctx context.Context, q Executor, ev audit.Event) error {
	return appendSystemAudit(ctx, q, ev)
}

// AuditReadSQL is q's plan as statements, for the tests that explain them:
// the index it is forced onto, the window's read, and the page's above
// floor.
func AuditReadSQL(q audit.Query, floor string) (index, window string, windowArgs []any, page string, pageArgs []any) {
	r := planAuditRead(q)
	window, windowArgs = r.windowSQL(q.Window)
	page, pageArgs = r.pageSQL(floor, q.Limit+1)
	return string(r.index), window, windowArgs, page, pageArgs
}

// AuditNextWorkspaceSQL is the sweep's read of the next workspace with
// events.
const AuditNextWorkspaceSQL = auditNextWorkspaceSQL
