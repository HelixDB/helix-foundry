package store

import (
	"context"
	"errors"
	"time"

	"github.com/helixdb/helix-foundry/backend/audit"
)

// errAuditNotBuilt answers the audit log's methods until its store lands.
var errAuditNotBuilt = errors.New("store: the audit log is not built yet")

// AppendFoundryAuditEvent writes ev once, by its id.
func (s *mysqlDB) AppendFoundryAuditEvent(context.Context, audit.Event) error {
	return errAuditNotBuilt
}

// ListFoundryAuditEvents reads a page of a workspace's log, newest first.
func (s *mysqlDB) ListFoundryAuditEvents(context.Context, audit.Query) (audit.Page, error) {
	return audit.Page{}, errAuditNotBuilt
}

// SweepFoundryAuditEvents deletes the events older than before, at most
// perWorkspace a workspace.
func (s *mysqlDB) SweepFoundryAuditEvents(context.Context, time.Time, int) (int, error) {
	return 0, errAuditNotBuilt
}

// PurgeDeletedWorkspacesAudit deletes deleted workspaces' events, at most
// batch of them.
func (s *mysqlDB) PurgeDeletedWorkspacesAudit(context.Context, int) (int, error) {
	return 0, errAuditNotBuilt
}
