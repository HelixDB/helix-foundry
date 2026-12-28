package api

import (
	"context"
	"crypto/sha256"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/oklog/ulid/v2"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/timestamppb"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

// How a person keeps their Founder threads: pins, groups, settle marks and
// when an idle thread settles by itself (foundry.agent). Each is the
// signed-in person's own in the workspace, wherever they may list their
// threads: a Slack install's bot keeps none (agentUser).

// threadSettles are the marks a change may set, as the API names them and
// the store keeps them; UNSPECIFIED takes the mark off.
var threadSettles = map[foundryv1.FoundryThreadSettle]*foundrymodel.FoundryThreadSettle{
	foundryv1.FoundryThreadSettle_FOUNDRY_THREAD_SETTLE_UNSPECIFIED: nil,
	foundryv1.FoundryThreadSettle_FOUNDRY_THREAD_SETTLE_SETTLED:     &threadSettled,
	foundryv1.FoundryThreadSettle_FOUNDRY_THREAD_SETTLE_KEPT:        &threadKept,
}

// threadSettled and threadKept are the marks threadSettles points at.
var threadSettled, threadKept = foundrymodel.FoundryThreadSettled, foundrymodel.FoundryThreadKept

// threadAutoSettles are the settings a person may store, as the API names
// them and the store keeps them. UNSPECIFIED is a person who never chose,
// never stored.
var threadAutoSettles = map[foundryv1.FoundryThreadAutoSettle]foundrymodel.FoundryThreadAutoSettle{
	foundryv1.FoundryThreadAutoSettle_FOUNDRY_THREAD_AUTO_SETTLE_OFF:        foundrymodel.FoundryThreadAutoSettleOff,
	foundryv1.FoundryThreadAutoSettle_FOUNDRY_THREAD_AUTO_SETTLE_HOUR:       foundrymodel.FoundryThreadAutoSettleHour,
	foundryv1.FoundryThreadAutoSettle_FOUNDRY_THREAD_AUTO_SETTLE_DAY:        foundrymodel.FoundryThreadAutoSettleDay,
	foundryv1.FoundryThreadAutoSettle_FOUNDRY_THREAD_AUTO_SETTLE_THREE_DAYS: foundrymodel.FoundryThreadAutoSettleThreeDays,
	foundryv1.FoundryThreadAutoSettle_FOUNDRY_THREAD_AUTO_SETTLE_WEEK:       foundrymodel.FoundryThreadAutoSettleWeek,
}

// UpdateFoundryAgentThread changes how the caller keeps their chat. A
// restricted member changes only a thread agentThread finds for them.
func (s *Service) UpdateFoundryAgentThread(ctx context.Context, req *foundryv1.UpdateFoundryAgentThreadRequest) (*foundryv1.FoundryAgentThreadResponse, error) {
	ws := req.GetWorkspaceId()
	userID, err := s.agentUser(ctx, ws)
	if err != nil {
		return nil, err
	}
	var change foundrymodel.FoundryAgentThreadChange
	if req.Pinned != nil {
		change.Pinned = req.Pinned
	}
	if req.GroupId != nil {
		if g := req.GetGroupId(); g != "" && !agentIDPattern.MatchString(g) {
			return nil, status.Error(codes.InvalidArgument, "group_id is not one of your groups")
		}
		change.GroupID = req.GroupId
	}
	if req.Settle != nil {
		to, ok := threadSettles[req.GetSettle()]
		if !ok {
			return nil, status.Error(codes.InvalidArgument, "settle is not a settle mark")
		}
		change.Settle = &foundrymodel.FoundryThreadSettleChange{To: to}
	}
	if _, grantee := access.GranteeFrom(ctx); grantee {
		if _, err := s.agentThread(ctx, ws, foundrymodel.AgentPerson{UserID: userID}, req.GetId()); err != nil {
			return nil, err
		}
	}
	thread, err := s.deps.DB.UpdateFoundryAgentThread(ctx, ws, userID, req.GetId(), change)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Error(codes.NotFound, "thread not found")
	case errors.Is(err, foundrystore.ErrNoSuchThreadGroup):
		return nil, status.Error(codes.InvalidArgument, "group_id is not one of your groups")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "update the thread: %v", err)
	}
	return &foundryv1.FoundryAgentThreadResponse{Thread: agentThreadToProto(thread)}, nil
}

// CreateFoundryAgentThreadGroup makes one of the caller's groups. Its id is
// derived from the workspace, the caller and the client token, so a retry
// finds the group the first call made.
func (s *Service) CreateFoundryAgentThreadGroup(ctx context.Context, req *foundryv1.CreateFoundryAgentThreadGroupRequest) (
	*foundryv1.FoundryAgentThreadGroupResponse, error) {
	ws := req.GetWorkspaceId()
	userID, err := s.agentUser(ctx, ws)
	if err != nil {
		return nil, err
	}
	token := req.GetClientToken()
	if token == "" || len(token) > maxClientTokenLength {
		return nil, status.Errorf(codes.InvalidArgument, "client_token is required, at most %d characters", maxClientTokenLength)
	}
	name, err := threadGroupName(req.GetName())
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte("foundry-agent-thread-group\x00" + ws + "\x00" + userID + "\x00" + token))
	g, err := s.deps.DB.CreateFoundryAgentThreadGroup(ctx, &foundrymodel.FoundryAgentThreadGroup{ID: ulid.ULID(sum[:16]).String(), WorkspaceID: ws,
		UserID: userID, Name: name}, foundrymodel.FoundryThreadGroupsMax)
	if err := threadGroupRefusal(err, name); err != nil {
		return nil, err
	}
	return &foundryv1.FoundryAgentThreadGroupResponse{Group: threadGroupToProto(g)}, nil
}

// UpdateFoundryAgentThreadGroup renames one of the caller's groups.
func (s *Service) UpdateFoundryAgentThreadGroup(ctx context.Context, req *foundryv1.UpdateFoundryAgentThreadGroupRequest) (
	*foundryv1.FoundryAgentThreadGroupResponse, error) {
	ws := req.GetWorkspaceId()
	userID, err := s.agentUser(ctx, ws)
	if err != nil {
		return nil, err
	}
	name, err := threadGroupName(req.GetName())
	if err != nil {
		return nil, err
	}
	g, err := s.deps.DB.RenameFoundryAgentThreadGroup(ctx, ws, userID, req.GetId(), name)
	if err := threadGroupRefusal(err, name); err != nil {
		return nil, err
	}
	return &foundryv1.FoundryAgentThreadGroupResponse{Group: threadGroupToProto(g)}, nil
}

// DeleteFoundryAgentThreadGroup deletes one of the caller's groups; its
// threads stay, in no group.
func (s *Service) DeleteFoundryAgentThreadGroup(ctx context.Context, req *foundryv1.DeleteFoundryAgentThreadGroupRequest) (*emptypb.Empty, error) {
	userID, err := s.agentUser(ctx, req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	switch err := s.deps.DB.DeleteFoundryAgentThreadGroup(ctx, req.GetWorkspaceId(), userID, req.GetId()); {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Error(codes.NotFound, "group not found")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "delete the group: %v", err)
	}
	return &emptypb.Empty{}, nil
}

// SetFoundryAgentThreadSettings stores the caller's auto-settle setting.
func (s *Service) SetFoundryAgentThreadSettings(ctx context.Context, req *foundryv1.SetFoundryAgentThreadSettingsRequest) (
	*foundryv1.FoundryAgentThreadSettingsResponse, error) {
	userID, err := s.agentUser(ctx, req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	setting, ok := threadAutoSettles[req.GetAutoSettle()]
	if !ok {
		return nil, status.Error(codes.InvalidArgument, "auto_settle must be OFF, HOUR, DAY, THREE_DAYS or WEEK")
	}
	if err := s.deps.DB.SetFoundryAgentThreadAutoSettle(ctx, req.GetWorkspaceId(), userID, setting); err != nil {
		return nil, status.Errorf(codes.Internal, "save the setting: %v", err)
	}
	return &foundryv1.FoundryAgentThreadSettingsResponse{AutoSettle: req.GetAutoSettle()}, nil
}

// threadGroupName checks a group's name, trimmed.
func threadGroupName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > foundrymodel.FoundryThreadGroupNameMax ||
		strings.ContainsFunc(name, unicode.IsControl) {
		return "", status.Errorf(codes.InvalidArgument, "name must be 1 to %d characters, with no control characters", foundrymodel.FoundryThreadGroupNameMax)
	}
	return name, nil
}

// threadGroupRefusal is a group create's or rename's store error as the API
// answers it; nil for none.
func threadGroupRefusal(err error, name string) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, foundrystore.ErrNotFound):
		return status.Error(codes.NotFound, "group not found")
	case errors.Is(err, foundrystore.ErrConflict):
		return status.Errorf(codes.AlreadyExists, "you already have a group called %q", name)
	case errors.Is(err, foundrystore.ErrLimitExceeded):
		return status.Errorf(codes.FailedPrecondition, "you have %d groups, the most there can be; delete one first", foundrymodel.FoundryThreadGroupsMax)
	}
	return status.Errorf(codes.Internal, "save the group: %v", err)
}

// threadKeepingToProto puts how the person keeps their threads on a list.
func threadKeepingToProto(out *foundryv1.ListFoundryAgentThreadsResponse, k foundrymodel.FoundryAgentThreadKeeping) {
	for _, g := range k.Groups {
		out.Groups = append(out.Groups, threadGroupToProto(g))
	}
	if k.AutoSettle == nil {
		return
	}
	for api, setting := range threadAutoSettles {
		if setting == *k.AutoSettle {
			out.AutoSettle = api
		}
	}
}

func threadGroupToProto(g *foundrymodel.FoundryAgentThreadGroup) *foundryv1.FoundryAgentThreadGroup {
	return &foundryv1.FoundryAgentThreadGroup{Id: g.ID, Name: g.Name, CreatedAt: timestamppb.New(g.CreatedAt)}
}

// threadMarkToProto puts a thread's pin, group and settle mark on it.
func threadMarkToProto(out *foundryv1.FoundryAgentThread, t *foundrymodel.FoundryAgentThread) {
	out.GroupId = t.GroupID
	if t.PinnedAt != nil {
		out.PinnedAt = timestamppb.New(*t.PinnedAt)
	}
	if t.Mark == nil {
		return
	}
	out.SettleMarkedAt = timestamppb.New(t.Mark.At)
	for api, settle := range threadSettles {
		if settle != nil && *settle == t.Mark.Settle {
			out.SettleMark = api
		}
	}
}
