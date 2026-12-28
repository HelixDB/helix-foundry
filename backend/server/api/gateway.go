package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"golang.org/x/time/rate"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	foundryconfig "github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/data/gateway"
	"github.com/helixdb/helix-foundry/backend/internal/iplimit"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
)

// gateway.go serves what a customer's Helix Gateway pushes to a SharePoint
// Server connection (connector kind sharepoint_server;
// plans/SHAREPOINT_SERVER_PUSH.md), as the foundry-events door forwards it.
// Package gateway checks each body, and the store applies it under the
// connection's row lock.

// The reasons front ends tell a gateway's FAILED_PRECONDITION refusals apart by.
const (
	reasonNotGatewaySource     = "FOUNDRY_NOT_GATEWAY_SOURCE"
	reasonGatewayPaused        = "FOUNDRY_GATEWAY_PAUSED"
	reasonGatewayFull          = "FOUNDRY_GATEWAY_FULL"
	reasonGatewayStaleSnapshot = "FOUNDRY_GATEWAY_STALE_SNAPSHOT"
)

// gatewayCommitTimeout bounds a write's transaction, as a send's.
const gatewayCommitTimeout = eventCommitTimeout

// gatewayLimits are the in-memory rates of gateways' requests, an API
// source's sends' (foundry.events source_sends_* per connection and
// workspace_sends_* per workspace): one bucket per connection and one per
// workspace, as exact as the backend's one replica makes them.
type gatewayLimits struct {
	cfg                    foundryconfig.EventsConfig
	connections, workspace *iplimit.Limiters
}

func newGatewayLimits(cfg foundryconfig.EventsConfig) *gatewayLimits {
	return &gatewayLimits{cfg: cfg,
		connections: iplimit.New(rate.Limit(cfg.SourceSendsPerSecond), cfg.SourceSendsBurst, 10_000),
		workspace:   iplimit.New(rate.Limit(cfg.WorkspaceSendsPerSecond), cfg.WorkspaceSendsBurst, 10_000),
	}
}

// take charges one request to its connection's bucket, then its
// workspace's: RESOURCE_EXHAUSTED saying when to send again for either,
// having taken nothing.
func (l *gatewayLimits) take(workspaceID, connectorID string, now time.Time) error {
	c := l.connections.Reserve(connectorID, now)
	if wait := c.DelayFrom(now); wait > 0 {
		c.CancelAt(now)
		return eventLimited(wait, "a SharePoint Server connection takes at most %d requests a second, %d at once: send again in %s",
			l.cfg.SourceSendsPerSecond, l.cfg.SourceSendsBurst, wait.Round(time.Millisecond))
	}
	w := l.workspace.Reserve(workspaceID, now)
	if wait := w.DelayFrom(now); wait > 0 {
		w.CancelAt(now)
		c.CancelAt(now)
		return eventLimited(wait, "a workspace's connections take at most %d requests a second, %d at once: send again in %s",
			l.cfg.WorkspaceSendsPerSecond, l.cfg.WorkspaceSendsBurst, wait.Round(time.Millisecond))
	}
	return nil
}

// CallFoundryGateway answers one request of a Helix Gateway, in this order:
//  1. The actor: a send token of this connection, read again (the door
//     validated it before); anyone else is PERMISSION_DENIED, since only a
//     gateway pushes.
//  2. The connection's and workspace's rates (gatewayLimits).
//  3. The route's body, checked by package gateway: INVALID_ARGUMENT.
//  4. The store's write under the connection's row lock, which replays a
//     client token it holds and refuses a paused, full or stale write with
//     its reason, within gatewayCommitTimeout whatever the caller does.
//
// The handshake reads; every other route writes. Each call is logged with
// its route and outcome, never its documents' text.
func (s *Service) CallFoundryGateway(ctx context.Context, req *foundryv1.CallFoundryGatewayRequest) (*foundryv1.CallFoundryGatewayResponse, error) {
	ws, cid := req.GetWorkspaceId(), req.GetConnectorId()
	if ws == "" || cid == "" {
		return nil, status.Error(codes.InvalidArgument, "workspace_id and connector_id are required")
	}
	caller := actor(ctx)
	if caller.EventSourceTokenID == "" {
		return nil, status.Error(codes.PermissionDenied, "only a send token of this connection pushes to it")
	}
	switch _, err := s.deps.DB.GetLiveFoundryEventSourceToken(ctx, ws, cid, caller.EventSourceTokenID); {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Error(codes.PermissionDenied, "this send token is revoked, or sends to another connection")
	case err != nil:
		return nil, status.Errorf(codes.Unavailable, "read the send token: %v", err)
	}
	if err := s.deps.GatewayLimits.take(ws, cid, time.Now()); err != nil {
		return nil, err
	}
	answer, err := s.callGateway(ctx, req)
	log.From(ctx).Info("foundry gateway call", "workspace", ws, "connector", cid, "route", req.GetRoute().String(), "token", caller.EventSourceTokenID,
		"code", status.Code(err).String())
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(answer)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "encode the answer: %v", err)
	}
	return &foundryv1.CallFoundryGatewayResponse{AnswerJson: raw}, nil
}

// callGateway checks and applies one route's body.
func (s *Service) callGateway(ctx context.Context, req *foundryv1.CallFoundryGatewayRequest) (any, error) {
	cfg := s.deps.Cfg.Foundry
	limits := gateway.Limits{MaxDocuments: cfg.Documents.MaxPerStream, MaxTextBytes: int(cfg.Documents.MaxBytes)}
	body := req.GetBody()
	w := foundrymodel.FoundryGatewayWrite{WorkspaceID: req.GetWorkspaceId(), ConnectorID: req.GetConnectorId(), Request: gateway.Request(body),
		SyncAfter: cfg.Events.SyncAfter}
	// A write runs to its end once begun: a caller that leaves never cuts a
	// commit off part way.
	commit := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.WithoutCancel(ctx), gatewayCommitTimeout)
	}
	var answer any
	var err error
	switch req.GetRoute() {
	case foundryv1.GatewayRoute_GATEWAY_ROUTE_HANDSHAKE:
		var held gateway.HandshakeAnswer
		held, err = s.deps.DB.GatewayHandshake(ctx, w.WorkspaceID, w.ConnectorID)
		held.Limits = gateway.NewLimits(limits, int(cfg.Events.Endpoint.MaxBodyBytes))
		answer = held
	case foundryv1.GatewayRoute_GATEWAY_ROUTE_DOCUMENTS:
		var upsert gateway.Upsert
		if upsert, err = gateway.ParseUpsert(body, limits); err != nil {
			break
		}
		w.ClientToken = upsert.ClientToken
		ctx, cancel := commit()
		defer cancel()
		answer, err = s.deps.DB.UpsertGatewayDocuments(ctx, w, upsert.Documents, limits.MaxDocuments)
	case foundryv1.GatewayRoute_GATEWAY_ROUTE_DELETE:
		var del gateway.Delete
		if del, err = gateway.ParseDelete(body); err != nil {
			break
		}
		w.ClientToken = del.ClientToken
		ctx, cancel := commit()
		defer cancel()
		answer, err = s.deps.DB.DeleteGatewayDocuments(ctx, w, del.ExternalIDs)
	case foundryv1.GatewayRoute_GATEWAY_ROUTE_AUDIENCES:
		var part gateway.AudiencePart
		if part, err = gateway.ParseAudiencePart(body); err != nil {
			break
		}
		w.ClientToken = part.ClientToken
		ctx, cancel := commit()
		defer cancel()
		answer, err = s.deps.DB.PutGatewayAudiencePart(ctx, w, part, body)
	default:
		return nil, status.Error(codes.InvalidArgument, "route is required")
	}
	if err != nil {
		return nil, gatewayError(req.GetConnectorId(), err)
	}
	return answer, nil
}

// gatewayError answers err from checking or applying a gateway's request:
// NOT_FOUND for no live connector of the workspace with this id,
// FAILED_PRECONDITION with its reason for one of another kind, a paused
// connection, a full one and a stale snapshot, INVALID_ARGUMENT for a body
// the protocol refuses or a client token reused for another body, and
// UNAVAILABLE for anything else, to send again with the same client token.
func gatewayError(connectorID string, err error) error {
	var refusal *gateway.Refusal
	var paused *foundrystore.GatewayPausedError
	var full *foundrystore.GatewayFullError
	var stale *foundrystore.GatewayStaleError
	switch {
	case errors.As(err, &refusal):
		return status.Error(codes.InvalidArgument, refusal.Message)
	case errors.Is(err, foundrystore.ErrGatewayTokenReused):
		return status.Error(codes.InvalidArgument, "client_token was already used for a different request; use a new client_token for each request")
	case errors.Is(err, foundrystore.ErrNotFound):
		return status.Error(codes.NotFound, "connector not found")
	case errors.Is(err, foundrystore.ErrNotGatewaySource):
		return eventPrecondition(reasonNotGatewaySource, fmt.Sprintf("connector %s is not a SharePoint Server connection", connectorID))
	case errors.As(err, &paused):
		return eventPrecondition(reasonGatewayPaused, fmt.Sprintf("this SharePoint Server connection is paused: %s. Resume it from its page in Foundry, then send again",
			paused.Reason))
	case errors.As(err, &full):
		return eventPrecondition(reasonGatewayFull, fmt.Sprintf(
			"this upsert would leave the connection holding %d documents, and a SharePoint Server connection keeps at most %d: delete documents, or narrow the libraries the gateway sends",
			full.Holds, full.Max))
	case errors.As(err, &stale):
		return eventPrecondition(reasonGatewayStaleSnapshot, fmt.Sprintf(
			"snapshot %d is not newer than snapshot %d, the last complete one: send each snapshot with a higher generation", stale.Generation, stale.Held))
	}
	return status.Errorf(codes.Unavailable, "store the request: %v; send it again with the same client_token", err)
}
