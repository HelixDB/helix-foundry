package api

import (
	"context"

	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

// RecordHostChange records in the workspace's audit log a change the host
// made through a route of its own, once the change has succeeded, as the
// API records its own calls after success. Hosted's members, invitations
// and agent keys are its WFE's routes, which a local install's directory
// serves through the API (auditCatalog), so the log holds them either way.
//
// ev is the change without its actor or id: its actor is by as the log
// names any caller (a person or an agent key, and the source it came
// through; an automation's step is its user's own, since no run is checked
// here), and its id is minted here. Nothing is written for a caller the log
// can't name, or for an event that breaks its limits (a worker's action
// among them): each is counted, the second logged with the event. A failed
// write is counted and logged with the event. It never fails: the change
// has been made.
//
// It panics on an actor whose source or via isn't one of the set, as the
// API's hook does: a host's mistake.
func RecordHostChange(ctx context.Context, db AuditLog, by ports.Actor, ev audit.Event) {
	method := "host:" + ev.Action.Key()
	a, ok := auditActorOf(by, nil)
	if !ok {
		auditUnattributed.WithLabelValues(method).Inc()
		return
	}
	ev.Actor, ev.ID = a, id.New()
	ev = ev.Clip()
	if err := ev.Validate(); err != nil {
		auditInvalid.WithLabelValues(method).Inc()
		log.From(ctx).Error("audit: a host's change is invalid; it is not recorded", "method", method, "err", err,
			"event", auditEventJSON(ev))
		return
	}
	appendAfter(ctx, db, ev)
}
