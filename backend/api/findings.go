package api

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
)

func (s *Service) ListFoundryFindings(context.Context, *foundryv1.ListFoundryFindingsRequest) (*foundryv1.ListFoundryFindingsResponse, error) {
	return nil, status.Error(codes.Unimplemented, "ListFoundryFindings is not built yet")
}

func (s *Service) GetFoundryFinding(context.Context, *foundryv1.GetFoundryFindingRequest) (*foundryv1.FoundryFindingResponse, error) {
	return nil, status.Error(codes.Unimplemented, "GetFoundryFinding is not built yet")
}

func (s *Service) CheckFoundryFinding(context.Context, *foundryv1.CheckFoundryFindingRequest) (*foundryv1.CheckFoundryFindingResponse, error) {
	return nil, status.Error(codes.Unimplemented, "CheckFoundryFinding is not built yet")
}

func (s *Service) AcknowledgeFoundryFinding(context.Context, *foundryv1.AcknowledgeFoundryFindingRequest) (*foundryv1.FoundryFindingResponse, error) {
	return nil, status.Error(codes.Unimplemented, "AcknowledgeFoundryFinding is not built yet")
}

func (s *Service) AcceptFoundryFinding(context.Context, *foundryv1.AcceptFoundryFindingRequest) (*foundryv1.FoundryFindingResponse, error) {
	return nil, status.Error(codes.Unimplemented, "AcceptFoundryFinding is not built yet")
}

func (s *Service) DismissFoundryFinding(context.Context, *foundryv1.DismissFoundryFindingRequest) (*foundryv1.FoundryFindingResponse, error) {
	return nil, status.Error(codes.Unimplemented, "DismissFoundryFinding is not built yet")
}

func (s *Service) RestoreFoundryFinding(context.Context, *foundryv1.RestoreFoundryFindingRequest) (*foundryv1.FoundryFindingResponse, error) {
	return nil, status.Error(codes.Unimplemented, "RestoreFoundryFinding is not built yet")
}

func (s *Service) DiscoverFoundryFindings(context.Context, *foundryv1.DiscoverFoundryFindingsRequest) (*foundryv1.DiscoverFoundryFindingsResponse, error) {
	return nil, status.Error(codes.Unimplemented, "DiscoverFoundryFindings is not built yet")
}

func (s *Service) GetFoundryFindingsSummary(context.Context, *foundryv1.GetFoundryFindingsSummaryRequest) (*foundryv1.GetFoundryFindingsSummaryResponse, error) {
	return nil, status.Error(codes.Unimplemented, "GetFoundryFindingsSummary is not built yet")
}

func (s *Service) GetFoundryFindingsSettings(context.Context, *foundryv1.GetFoundryFindingsSettingsRequest) (*foundryv1.FoundryFindingsSettingsResponse, error) {
	return nil, status.Error(codes.Unimplemented, "GetFoundryFindingsSettings is not built yet")
}

func (s *Service) UpdateFoundryFindingsSettings(context.Context, *foundryv1.UpdateFoundryFindingsSettingsRequest) (*foundryv1.FoundryFindingsSettingsResponse, error) {
	return nil, status.Error(codes.Unimplemented, "UpdateFoundryFindingsSettings is not built yet")
}
