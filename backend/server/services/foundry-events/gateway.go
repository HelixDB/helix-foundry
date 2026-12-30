package foundryevents

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundryapi "github.com/helixdb/helix-foundry/backend/server/api"
)

// gatewayRoutes are a Helix Gateway's routes to a SharePoint Server connection
// (plans/SHAREPOINT_SERVER_PUSH.md), with a send token of the connection, behind the sends' gate:
//
//	GET  /v1/sources/{source}/gateway           what Foundry holds
//	POST /v1/sources/{source}/documents         an upsert
//	POST /v1/sources/{source}/documents:delete  tombstones
//	PUT  /v1/sources/{source}/audiences         one part of an audience snapshot
var gatewayRoutes = map[string]foundryv1.GatewayRoute{
	"GET /v1/sources/{source}/gateway":           foundryv1.GatewayRoute_GATEWAY_ROUTE_HANDSHAKE,
	"POST /v1/sources/{source}/documents":        foundryv1.GatewayRoute_GATEWAY_ROUTE_DOCUMENTS,
	"POST /v1/sources/{source}/documents:delete": foundryv1.GatewayRoute_GATEWAY_ROUTE_DELETE,
	"PUT /v1/sources/{source}/audiences":         foundryv1.GatewayRoute_GATEWAY_ROUTE_AUDIENCES,
}

// gateway serves one of gatewayRoutes: the send's checks before a body (handler.admit), then
// the body whole, within max_body_bytes and readFor, which the backend checks (package gateway),
// forwarded to CallFoundryGateway within sendFor as the token. Its answer is the backend's JSON as
// it is, and its refusals the sends' (backendFailure); PERMISSION_DENIED tells the admission the
// token is revoked. Each request logs one line as a send's does, never its body.
func (h *handler) gateway(route foundryv1.GatewayRoute) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		requestID := r.Header.Get("X-Request-ID")
		if !requestIDPattern.MatchString(requestID) {
			requestID = uuid.NewString()
		}
		w.Header().Set("X-Request-ID", requestID)
		var request seen
		answer, fail := h.forwardGateway(w, r, route, &request)
		code, httpStatus := codeOK, http.StatusOK
		if fail != nil {
			code, httpStatus = fail.code, fail.status
			fail.write(w)
		} else {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(answer) // best-effort: the client may have gone
		}
		requestsTotal.WithLabelValues(code).Inc()
		if fail != nil && fail.quiet {
			return
		}
		attrs := []any{"status", httpStatus, "code", code, "route", route.String(), "request_id", requestID, "ms", time.Since(start).Milliseconds()}
		if request.sender.TokenID != "" {
			attrs = append(attrs, "source", request.sender.ConnectorID, "token_id", request.sender.TokenID)
		}
		level := slog.LevelInfo
		if httpStatus >= http.StatusInternalServerError {
			level = slog.LevelWarn
		}
		if fail != nil && fail.cause != nil {
			attrs = append(attrs, "err", fail.cause.Error())
		}
		h.logger.Log(r.Context(), level, "foundry gateway request", attrs...)
	})
}

func (h *handler) forwardGateway(w http.ResponseWriter, r *http.Request, route foundryv1.GatewayRoute, request *seen) ([]byte, *failure) {
	deadline := http.NewResponseController(w)
	sender, done, fail := h.admit(r, request, "this send token sends to another connection")
	defer done()
	if fail != nil {
		return nil, fail
	}
	var body []byte
	if route != foundryv1.GatewayRoute_GATEWAY_ROUTE_HANDSHAKE {
		var err error
		body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, h.maxBody))
		if err != nil {
			w.Header().Set("Connection", "close")
			return nil, bodyFailure(err)
		}
		if !json.Valid(body) {
			return nil, invalid("the body is not one JSON object")
		}
	}
	_ = deadline.SetReadDeadline(time.Time{})
	caller := ports.Actor{Source: ports.SourceEventSource, EventSourceTokenID: sender.TokenID, WorkspaceID: sender.WorkspaceID}
	ctx, cancel := context.WithTimeout(foundryapi.AttachActor(r.Context(), caller), h.sendFor)
	defer cancel()
	resp, err := h.backend.CallFoundryGateway(ctx, &foundryv1.CallFoundryGatewayRequest{
		WorkspaceId: sender.WorkspaceID, ConnectorId: sender.ConnectorID, Route: route, Body: body,
	})
	if status.Code(err) == codes.PermissionDenied {
		token, _ := bearer(r.Header)
		h.admission.Revoked(sendClient(r), token, h.now())
	}
	if err != nil {
		return nil, backendFailure(err)
	}
	return resp.GetAnswerJson(), nil
}
