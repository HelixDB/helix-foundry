package api

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
)

// ListFoundryAuditEvents reads a page of the workspace's audit log, newest
// first, as the request filters it. UNIMPLEMENTED until the log is read.
func (s *Service) ListFoundryAuditEvents(context.Context, *foundryv1.ListFoundryAuditEventsRequest) (*foundryv1.ListFoundryAuditEventsResponse, error) {
	return nil, status.Error(codes.Unimplemented, "the audit log can't be read yet")
}

// ExportFoundryAuditEvents reads a page of the workspace's audit log for a
// download. UNIMPLEMENTED until the log is read.
func (s *Service) ExportFoundryAuditEvents(context.Context, *foundryv1.ListFoundryAuditEventsRequest) (*foundryv1.ListFoundryAuditEventsResponse, error) {
	return nil, status.Error(codes.Unimplemented, "the audit log can't be exported yet")
}
