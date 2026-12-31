package api

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"

	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

// auditAppendTimeout bounds the write of an event after its call
// succeeded, which outlives the call's own context.
const auditAppendTimeout = 2 * time.Second

// The labels of helix_foundry_audit_writes_total.
const (
	// auditPathAfter is an event written after its call succeeded.
	auditPathAfter = "after"
	// auditPathTx is an event the store staged in its change's transaction.
	auditPathTx = "tx"

	auditOutcomeOK     = "ok"
	auditOutcomeFailed = "failed"
)

var (
	auditWrites = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "helix_foundry_audit_writes_total",
		Help: "Audit events written by the API, by path (after: once the call succeeded; tx: staged in the change's transaction) " +
			"and outcome (ok or failed: the call still succeeded, and the event is in the error log).",
	}, []string{"path", "outcome"})
	auditTxUnstaged = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "helix_foundry_audit_tx_unstaged_total",
		Help: "Successful calls of a method whose event the store stages in its transaction that staged none, by method: " +
			"expected for a call that changed nothing (a declined sign-in, a repeat), so alert on the rate.",
	}, []string{"method"})
	auditUnattributed = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "helix_foundry_audit_unattributed_total",
		Help: "Calls of a recorded method by a caller the audit log can't name (an event source's sender, or no user and no credential), " +
			"by method: they go on unrecorded.",
	}, []string{"method"})
	auditNameMisses = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "helix_foundry_audit_name_misses_total",
		Help: "Resource names the audit log couldn't read before a call changed them, by resource type: the event is recorded without one.",
	}, []string{"resource_type"})
	auditInvalid = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "helix_foundry_audit_invalid_total",
		Help: "Successful calls whose audit event broke its limits (audit.Event.Validate), by method: nothing is written, and the event is in the error log.",
	}, []string{"method"})
	auditViaRefused = promauto.NewCounter(prometheus.CounterOpts{
		Name: "helix_foundry_audit_via_refused_total",
		Help: "Calls naming an automation run that isn't the workspace's or its caller's: recorded as the caller's own.",
	})
)

// Audited is desc with every call to it recorded in the workspace's audit
// log as the catalog says (auditCatalog), as Register's services are: for
// a service the host registers itself, such as a local install's
// directory. A call's Actor must be on its context by then.
func (s *Service) Audited(desc *grpc.ServiceDesc) *grpc.ServiceDesc {
	return guarded(desc, s.audit)
}

// audit runs a call and records it in the workspace's audit log as its
// method's catalog entry says: nothing for a skipped method, a failed call
// or a caller it can't name; else one event, built from the request (and a
// name read before the call, where the entry says), finished from the
// response, and written after success under the id the store staged it by
// in the change's transaction, if it did. Its write never fails the call.
// A call never inherits another's pending event.
func (s *Service) audit(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	e, recorded := auditCatalog[info.FullMethod].(auditEntry)
	msg, ok := req.(proto.Message)
	if !recorded || !ok || (e.only != nil && !e.only(msg)) {
		return handler(audit.WithPending(ctx, nil), req)
	}
	workspaceID := actor(ctx).WorkspaceID
	if r, ok := req.(interface{ GetWorkspaceId() string }); ok && r.GetWorkspaceId() != "" {
		workspaceID = r.GetWorkspaceId()
	}
	// An automation's step whose workspace only the response names (a
	// local directory's CreateTenant, whose request names a project) is
	// checked against that workspace once the call has answered, and is its
	// user's own until then. Only after success: a staged event's actor is
	// the change's own.
	runLater := actor(ctx).Via == ports.ViaAutomation && workspaceID == "" && e.durability == afterSuccess
	var a audit.Actor
	if runLater {
		a, ok = auditActorOf(actor(ctx), access.CallerFrom(ctx))
	} else {
		a, ok = s.auditActor(ctx, workspaceID)
	}
	if !ok {
		auditUnattributed.WithLabelValues(info.FullMethod).Inc()
		return handler(audit.WithPending(ctx, nil), req)
	}
	ev := e.event(a, msg.ProtoReflect())
	if e.name.kind == pathBefore {
		ev.Resource.Name = s.auditNameOf(ctx, ev)
	}
	p := audit.NewPending(ev, e.fill)
	hctx := audit.WithPending(ctx, nil)
	if e.durability == inTx {
		hctx = audit.WithPending(ctx, p)
	}
	resp, err := handler(hctx, req)
	if err != nil {
		return resp, err
	}
	if out, ok := resp.(proto.Message); ok {
		if err := p.Update(func(ev *audit.Event) { e.apply(ev, response, out.ProtoReflect()) }); err != nil {
			s.auditRefused(ctx, info.FullMethod, p.Event(), err)
			return resp, nil
		}
	}
	if runLater {
		run, ok := s.auditRun(ctx, actor(ctx), p.Event().WorkspaceID)
		if !ok {
			auditViaRefused.Inc()
		} else if err := p.Update(func(ev *audit.Event) { ev.Actor = run }); err != nil {
			s.auditRefused(ctx, info.FullMethod, p.Event(), err)
			return resp, nil
		}
	}
	if e.durability == inTx {
		if p.Staged() {
			auditWrites.WithLabelValues(auditPathTx, auditOutcomeOK).Inc()
		} else if e.onlyStaged {
			return resp, nil
		} else {
			auditTxUnstaged.WithLabelValues(info.FullMethod).Inc()
		}
	}
	ev = p.Event()
	if err := ev.Validate(); err != nil {
		s.auditRefused(ctx, info.FullMethod, ev, err)
		return resp, nil
	}
	appendAfter(ctx, s.deps.DB, ev)
	return resp, nil
}

// auditInProcess records a change made in-process by the code behind
// method, which the hook never sees, exactly as the hook records that
// method's calls: req and resp are what its RPC would have taken and
// answered. It is for a change one call makes on behalf of another method
// (a Founder card's click approving the automation it saved, which is
// ApproveFoundryAutomation's approval), so its entry must be written after
// success from its request and response alone: such a change stages
// nothing, and reads no name before it.
func (s *Service) auditInProcess(ctx context.Context, method string, req, resp proto.Message) {
	e, ok := auditCatalog[method].(auditEntry)
	if !ok || e.durability != afterSuccess || e.name.kind == pathBefore || e.only != nil {
		panic(fmt.Sprintf("api: %s isn't recorded after success from its request and response alone", method))
	}
	workspaceID := actor(ctx).WorkspaceID
	if r, ok := req.(interface{ GetWorkspaceId() string }); ok && r.GetWorkspaceId() != "" {
		workspaceID = r.GetWorkspaceId()
	}
	a, ok := s.auditActor(ctx, workspaceID)
	if !ok {
		auditUnattributed.WithLabelValues(method).Inc()
		return
	}
	p := audit.NewPending(e.event(a, req.ProtoReflect()), e.fill)
	if err := p.Update(func(ev *audit.Event) { e.apply(ev, response, resp.ProtoReflect()) }); err != nil {
		s.auditRefused(ctx, method, p.Event(), err)
		return
	}
	ev := p.Event()
	if err := ev.Validate(); err != nil {
		s.auditRefused(ctx, method, ev, err)
		return
	}
	appendAfter(ctx, s.deps.DB, ev)
}

// auditRefused counts and logs a successful call's event that can't be
// written as it stands: a catalog entry its call doesn't fit.
func (s *Service) auditRefused(ctx context.Context, method string, ev audit.Event, err error) {
	auditInvalid.WithLabelValues(method).Inc()
	log.From(ctx).Error("audit: a call's event is invalid; it is not recorded", "method", method, "err", err, "event", auditEventJSON(ev))
}

// AuditLog is the audit log a change is written to: the store's.
type AuditLog interface {
	AppendFoundryAuditEvent(ctx context.Context, ev audit.Event) error
}

// appendAfter writes ev to db once its call has succeeded: under the id a
// stage gave it, which sets that row's resource, ontology and details
// again, else as a new row. A failure is counted and logged with the
// event, never the call's.
func appendAfter(ctx context.Context, db AuditLog, ev audit.Event) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), auditAppendTimeout)
	defer cancel()
	if err := db.AppendFoundryAuditEvent(ctx, ev); err != nil {
		auditWrites.WithLabelValues(auditPathAfter, auditOutcomeFailed).Inc()
		log.From(ctx).Error("audit: writing an event failed; the call succeeded, and the event follows", "err", err,
			"event", auditEventJSON(ev))
		return
	}
	auditWrites.WithLabelValues(auditPathAfter, auditOutcomeOK).Inc()
}

// auditEventJSON is ev as the row it would be, in JSON: the recoverable
// copy an error log keeps of an event that wasn't written.
func auditEventJSON(ev audit.Event) string {
	row := struct {
		WorkspaceID  string        `json:"workspace_id"`
		ID           string        `json:"id"`
		Action       string        `json:"action"`
		ActorKind    string        `json:"actor_kind,omitempty"`
		ActorID      string        `json:"actor_id,omitempty"`
		Source       string        `json:"source,omitempty"`
		OnBehalfOf   *string       `json:"on_behalf_of_user_id,omitempty"`
		RunID        *string       `json:"automation_run_id,omitempty"`
		ResourceType string        `json:"resource_type"`
		ResourceID   string        `json:"resource_id"`
		ResourceName string        `json:"resource_name,omitempty"`
		OntologyID   string        `json:"ontology_id,omitempty"`
		Details      audit.Details `json:"details"`
	}{WorkspaceID: ev.WorkspaceID, ID: ev.ID, Action: ev.Action.Key(), ResourceType: ev.Resource.Type.Key(), ResourceID: ev.Resource.ID,
		ResourceName: ev.Resource.Name, OntologyID: ev.OntologyID, Details: ev.Details}
	if ev.Actor != nil {
		kind, id, source, behalf, run := audit.Columns(ev.Actor)
		row.ActorKind, row.ActorID, row.Source, row.OnBehalfOf, row.RunID = kind.Key(), id, source.Key(), behalf, run
	}
	raw, err := json.Marshal(row)
	if err != nil {
		return err.Error()
	}
	return string(raw)
}
