package api

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
)

func (s *Service) ListFoundryGoals(context.Context, *foundryv1.ListFoundryGoalsRequest) (*foundryv1.ListFoundryGoalsResponse, error) {
	return nil, status.Error(codes.Unimplemented, "ListFoundryGoals is not built yet")
}

func (s *Service) CreateFoundryGoal(context.Context, *foundryv1.CreateFoundryGoalRequest) (*foundryv1.FoundryGoalResponse, error) {
	return nil, status.Error(codes.Unimplemented, "CreateFoundryGoal is not built yet")
}

func (s *Service) UpdateFoundryGoal(context.Context, *foundryv1.UpdateFoundryGoalRequest) (*foundryv1.FoundryGoalResponse, error) {
	return nil, status.Error(codes.Unimplemented, "UpdateFoundryGoal is not built yet")
}

func (s *Service) ArchiveFoundryGoal(context.Context, *foundryv1.ArchiveFoundryGoalRequest) (*foundryv1.FoundryGoalResponse, error) {
	return nil, status.Error(codes.Unimplemented, "ArchiveFoundryGoal is not built yet")
}

func (s *Service) DraftFoundryHunt(context.Context, *foundryv1.DraftFoundryHuntRequest) (*foundryv1.DraftFoundryHuntResponse, error) {
	return nil, status.Error(codes.Unimplemented, "DraftFoundryHunt is not built yet")
}

func (s *Service) DryRunFoundryHunt(context.Context, *foundryv1.DryRunFoundryHuntRequest) (*foundryv1.DryRunFoundryHuntResponse, error) {
	return nil, status.Error(codes.Unimplemented, "DryRunFoundryHunt is not built yet")
}

func (s *Service) ConfirmFoundryHuntVariant(context.Context, *foundryv1.ConfirmFoundryHuntVariantRequest) (*foundryv1.FoundryGoalResponse, error) {
	return nil, status.Error(codes.Unimplemented, "ConfirmFoundryHuntVariant is not built yet")
}

func (s *Service) DismissFoundryHuntVariant(context.Context, *foundryv1.DismissFoundryHuntVariantRequest) (*foundryv1.FoundryGoalResponse, error) {
	return nil, status.Error(codes.Unimplemented, "DismissFoundryHuntVariant is not built yet")
}
