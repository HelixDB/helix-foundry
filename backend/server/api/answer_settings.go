package api

import (
	"context"
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

// Answer settings: how a workspace's answers read (FoundryAnswerSettings).
// The front end has admitted the caller to the workspace: any member, a
// grantee (whose rule is Workspace: its own workspace) or a key reads them,
// since its answers and its agents' answer cards follow them. Only a
// signed-in owner or admin, asked now, changes them: never a grantee or a
// key, whatever the front end admitted.

// answerLengths maps the API's lengths onto the store's; UNSPECIFIED is
// standard.
var answerLengths = map[foundryv1.FoundryAnswerLength]foundrymodel.AnswerLength{
	foundryv1.FoundryAnswerLength_FOUNDRY_ANSWER_LENGTH_UNSPECIFIED: foundrymodel.AnswerStandard,
	foundryv1.FoundryAnswerLength_FOUNDRY_ANSWER_LENGTH_STANDARD:    foundrymodel.AnswerStandard,
	foundryv1.FoundryAnswerLength_FOUNDRY_ANSWER_LENGTH_SHORT:       foundrymodel.AnswerShort,
	foundryv1.FoundryAnswerLength_FOUNDRY_ANSWER_LENGTH_DETAILED:    foundrymodel.AnswerDetailed,
}

// answerLengthToProto is the API's name of a stored length, never
// UNSPECIFIED.
var answerLengthToProto = map[foundrymodel.AnswerLength]foundryv1.FoundryAnswerLength{
	foundrymodel.AnswerStandard: foundryv1.FoundryAnswerLength_FOUNDRY_ANSWER_LENGTH_STANDARD,
	foundrymodel.AnswerShort:    foundryv1.FoundryAnswerLength_FOUNDRY_ANSWER_LENGTH_SHORT,
	foundrymodel.AnswerDetailed: foundryv1.FoundryAnswerLength_FOUNDRY_ANSWER_LENGTH_DETAILED,
}

// GetFoundryAnswerSettings answers the workspace's answer settings, and
// whether the caller may change them.
func (s *Service) GetFoundryAnswerSettings(ctx context.Context, req *foundryv1.GetFoundryAnswerSettingsRequest) (
	*foundryv1.FoundryAnswerSettingsResponse, error) {
	ws := req.GetWorkspaceId()
	if ws == "" {
		return nil, status.Error(codes.InvalidArgument, "workspace_id is required")
	}
	err := s.answerSettingsManager(ctx, ws)
	if err != nil && !errors.Is(err, errAnswerSettingsManagers) {
		return nil, err
	}
	return s.answerSettingsResponse(ctx, ws, err == nil && areaEditable(ctx, access.AreaSettings))
}

// UpdateFoundryAnswerSettings writes the whole of the workspace's answer
// settings: owners and admins only. Every question's next attempt reads
// them, and agents when they next connect.
func (s *Service) UpdateFoundryAnswerSettings(ctx context.Context, req *foundryv1.UpdateFoundryAnswerSettingsRequest) (
	*foundryv1.FoundryAnswerSettingsResponse, error) {
	ws := req.GetWorkspaceId()
	if ws == "" {
		return nil, status.Error(codes.InvalidArgument, "workspace_id is required")
	}
	if err := s.answerSettingsManager(ctx, ws); err != nil {
		return nil, err
	}
	length, ok := answerLengths[req.GetLength()]
	if !ok {
		return nil, status.Errorf(codes.InvalidArgument, "length %v is none Foundry knows", req.GetLength())
	}
	style, err := foundrymodel.NewAnswerStyle(req.GetLanguage(), length, req.GetInstruction())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if err := s.deps.DB.SetFoundryAnswerSettings(ctx, foundrymodel.FoundryAnswerSettings{
		WorkspaceID: ws, Style: style, CompactWidgets: req.GetCompactWidgets(), UpdatedByUserID: actor(ctx).UserID,
	}); err != nil {
		return nil, status.Errorf(codes.Internal, "save the answer settings: %v", err)
	}
	return s.answerSettingsResponse(ctx, ws, true)
}

// errAnswerSettingsManagers refuses a change by anyone but an owner or
// admin.
var errAnswerSettingsManagers = status.Error(codes.PermissionDenied, "only the workspace's owners and admins change how its answers read")

// answerSettingsManager refuses the caller unless they are a signed-in owner
// or admin of workspaceID, asked now: never a grantee, a key or an event
// source, and no one where the host has no People port to ask. A role that
// can't be read is Unavailable.
func (s *Service) answerSettingsManager(ctx context.Context, workspaceID string) error {
	a := actor(ctx)
	if _, grantee := access.GranteeFrom(ctx); grantee || (a.Source != ports.SourceUser && a.Source != ports.SourceMCP) ||
		a.UserID == "" || a.ServiceCredentialID != "" || s.deps.People == nil {
		return errAnswerSettingsManagers
	}
	m, err := s.deps.People.Member(ctx, workspaceID, a.UserID)
	switch {
	case err != nil:
		return status.Errorf(codes.Unavailable, "read your role: %v", err)
	case m.Role != ports.RoleOwner && m.Role != ports.RoleAdmin:
		return errAnswerSettingsManagers
	}
	return nil
}

// answerSettingsResponse reads the workspace's answer settings, canChange
// saying whether the caller may change them.
func (s *Service) answerSettingsResponse(ctx context.Context, workspaceID string, canChange bool) (*foundryv1.FoundryAnswerSettingsResponse, error) {
	settings, err := s.deps.DB.GetFoundryAnswerSettings(ctx, workspaceID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read the answer settings: %v", err)
	}
	return &foundryv1.FoundryAnswerSettingsResponse{Settings: answerSettingsToProto(settings, canChange)}, nil
}

func answerSettingsToProto(settings foundrymodel.FoundryAnswerSettings, canChange bool) *foundryv1.FoundryAnswerSettings {
	out := &foundryv1.FoundryAnswerSettings{
		Language: settings.Style.Language, Length: answerLengthToProto[settings.Style.Length], Instruction: settings.Style.Instruction,
		CompactWidgets: settings.CompactWidgets, CanChange: canChange, UpdatedByUserId: settings.UpdatedByUserID,
	}
	if settings.UpdatedAt != nil {
		out.UpdatedAt = timestamppb.New(*settings.UpdatedAt)
	}
	return out
}
