package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
)

// How people keep their threads, in memory as the MySQL store keeps them
// (store/foundry_agent_organize_test.go holds its rules).

func (s *agentStore) GetFoundryAgentThreadKeeping(_ context.Context, ws, userID string) (foundrymodel.FoundryAgentThreadKeeping, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := foundrymodel.FoundryAgentThreadKeeping{Groups: s.groupsOf(ws, userID)}
	if setting, ok := s.autoSettle[ws+" "+userID]; ok {
		out.AutoSettle = &setting
	}
	return out, nil
}

// ListFoundryAgentThreads lists the principal's chats, one page.
func (s *agentStore) ListFoundryAgentThreads(_ context.Context, ws string, principal foundrymodel.FoundryAgentPrincipal,
	keep func(*foundrymodel.FoundryAgentThread) bool, _ string, _ int) ([]*foundrymodel.FoundryAgentThread, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*foundrymodel.FoundryAgentThread
	for _, t := range s.threads {
		if t.WorkspaceID == ws && t.Principal == principal && t.Kind == foundrymodel.FoundryAgentThreadChat && (keep == nil || keep(t)) {
			out = append(out, t)
		}
	}
	return out, "", nil
}

func (s *agentStore) groupsOf(ws, userID string) []*foundrymodel.FoundryAgentThreadGroup {
	var out []*foundrymodel.FoundryAgentThreadGroup
	for _, g := range s.groups {
		if g.WorkspaceID == ws && g.UserID == userID {
			out = append(out, g)
		}
	}
	return out
}

func (s *agentStore) UpdateFoundryAgentThread(_ context.Context, ws, userID, id string, change foundrymodel.FoundryAgentThreadChange) (
	*foundrymodel.FoundryAgentThread, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.threads[id]
	if !ok || t.WorkspaceID != ws || t.Principal != (foundrymodel.AgentPerson{UserID: userID}) || t.Kind == foundrymodel.FoundryAgentThreadAutomation {
		return nil, foundrystore.ErrNotFound
	}
	if change.GroupID != nil && *change.GroupID != "" {
		found := false
		for _, g := range s.groupsOf(ws, userID) {
			found = found || g.ID == *change.GroupID
		}
		if !found {
			return nil, foundrystore.ErrNoSuchThreadGroup
		}
	}
	change.Apply(t, time.Now())
	return t, nil
}

func (s *agentStore) CreateFoundryAgentThreadGroup(_ context.Context, g *foundrymodel.FoundryAgentThreadGroup, limit foundrymodel.Cap) (
	*foundrymodel.FoundryAgentThreadGroup, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	mine := s.groupsOf(g.WorkspaceID, g.UserID)
	for _, have := range mine {
		if have.ID == g.ID {
			return have, nil
		}
	}
	if !limit.Allows(int64(len(mine)) + 1) {
		return nil, foundrystore.ErrLimitExceeded
	}
	for _, have := range mine {
		if strings.EqualFold(have.Name, g.Name) {
			return nil, foundrystore.ErrConflict
		}
	}
	made := *g
	made.CreatedAt = time.Now()
	s.groups = append(s.groups, &made)
	return &made, nil
}

func (s *agentStore) RenameFoundryAgentThreadGroup(_ context.Context, ws, userID, id, name string) (*foundrymodel.FoundryAgentThreadGroup, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out *foundrymodel.FoundryAgentThreadGroup
	for _, g := range s.groupsOf(ws, userID) {
		switch {
		case g.ID == id:
			out = g
		case strings.EqualFold(g.Name, name):
			return nil, foundrystore.ErrConflict
		}
	}
	if out == nil {
		return nil, foundrystore.ErrNotFound
	}
	out.Name = name
	return out, nil
}

func (s *agentStore) DeleteFoundryAgentThreadGroup(_ context.Context, ws, userID, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, g := range s.groups {
		if g.ID == id && g.WorkspaceID == ws && g.UserID == userID {
			s.groups = append(s.groups[:i], s.groups[i+1:]...)
			for _, t := range s.threads {
				if t.GroupID == id {
					t.GroupID = ""
				}
			}
			return nil
		}
	}
	return foundrystore.ErrNotFound
}

func (s *agentStore) SetFoundryAgentThreadAutoSettle(_ context.Context, ws, userID string, setting foundrymodel.FoundryThreadAutoSettle) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.autoSettle == nil {
		s.autoSettle = map[string]foundrymodel.FoundryThreadAutoSettle{}
	}
	s.autoSettle[ws+" "+userID] = setting
	return nil
}

// thread puts a chat of user's into ws-1.
func (f agentFixture) thread(id, userID string, kind foundrymodel.FoundryAgentThreadKind) {
	f.store.threads[id] = &foundrymodel.FoundryAgentThread{ID: id, WorkspaceID: "ws-1", Principal: foundrymodel.AgentPerson{UserID: userID}, Kind: kind,
		Title: "Who pays?", Runtime: foundrymodel.FoundryAgentRuntimeAPI}
}

// A person pins, groups and marks their own chat, what a change leaves out
// staying: a mark first, then the pin, which takes off a SETTLED mark.
func TestUpdateFoundryAgentThread(t *testing.T) {
	f := newAgentFixture(t)
	f.thread("th-1", person.UserID, foundrymodel.FoundryAgentThreadChat)
	update := func(mutate func(*foundryv1.UpdateFoundryAgentThreadRequest)) (*foundryv1.FoundryAgentThread, error) {
		req := &foundryv1.UpdateFoundryAgentThreadRequest{WorkspaceId: "ws-1", Id: "th-1"}
		mutate(req)
		out, err := f.s.UpdateFoundryAgentThread(personCtx, req)
		return out.GetThread(), err
	}
	settled := foundryv1.FoundryThreadSettle_FOUNDRY_THREAD_SETTLE_SETTLED

	th, err := update(func(r *foundryv1.UpdateFoundryAgentThreadRequest) { r.Settle = &settled })
	require.NoError(t, err)
	assert.Equal(t, settled, th.GetSettleMark())
	assert.NotNil(t, th.GetSettleMarkedAt())
	assert.Nil(t, th.GetPinnedAt())

	th, err = update(func(r *foundryv1.UpdateFoundryAgentThreadRequest) { r.Pinned = proto.Bool(true) })
	require.NoError(t, err)
	require.NotNil(t, th.GetPinnedAt())
	assert.Equal(t, foundryv1.FoundryThreadSettle_FOUNDRY_THREAD_SETTLE_UNSPECIFIED, th.GetSettleMark(), "pinning takes off a settled mark")
	assert.Nil(t, th.GetSettleMarkedAt())

	kept := foundryv1.FoundryThreadSettle_FOUNDRY_THREAD_SETTLE_KEPT
	th, err = update(func(r *foundryv1.UpdateFoundryAgentThreadRequest) { r.Settle = &kept })
	require.NoError(t, err)
	assert.Equal(t, kept, th.GetSettleMark())
	assert.NotNil(t, th.GetPinnedAt(), "a change leaves the pin")

	group, err := f.s.CreateFoundryAgentThreadGroup(personCtx, &foundryv1.CreateFoundryAgentThreadGroupRequest{WorkspaceId: "ws-1", Name: "Billing", ClientToken: "g-1"})
	require.NoError(t, err)
	th, err = update(func(r *foundryv1.UpdateFoundryAgentThreadRequest) { r.GroupId = proto.String(group.GetGroup().GetId()) })
	require.NoError(t, err)
	assert.Equal(t, group.GetGroup().GetId(), th.GetGroupId())
	assert.Equal(t, kept, th.GetSettleMark(), "nor the mark")

	unspecified := foundryv1.FoundryThreadSettle_FOUNDRY_THREAD_SETTLE_UNSPECIFIED
	th, err = update(func(r *foundryv1.UpdateFoundryAgentThreadRequest) {
		r.Pinned, r.GroupId, r.Settle = proto.Bool(false), proto.String(""), &unspecified
	})
	require.NoError(t, err)
	assert.Nil(t, th.GetPinnedAt())
	assert.Empty(t, th.GetGroupId())
	assert.Equal(t, unspecified, th.GetSettleMark())
	assert.Nil(t, th.GetSettleMarkedAt())

	t.Run("refuses", func(t *testing.T) {
		bogus := foundryv1.FoundryThreadSettle(9)
		for name, c := range map[string]struct {
			mutate func(*foundryv1.UpdateFoundryAgentThreadRequest)
			code   codes.Code
		}{
			"a mark not of the set":  {func(r *foundryv1.UpdateFoundryAgentThreadRequest) { r.Settle = &bogus }, codes.InvalidArgument},
			"a group not theirs":     {func(r *foundryv1.UpdateFoundryAgentThreadRequest) { r.GroupId = proto.String("grp-other") }, codes.InvalidArgument},
			"a group id malformed":   {func(r *foundryv1.UpdateFoundryAgentThreadRequest) { r.GroupId = proto.String("no/such") }, codes.InvalidArgument},
			"another person's":       {func(r *foundryv1.UpdateFoundryAgentThreadRequest) { r.Id, r.Pinned = "th-eve", proto.Bool(true) }, codes.NotFound},
			"an automation's thread": {func(r *foundryv1.UpdateFoundryAgentThreadRequest) { r.Id, r.Pinned = "th-auto", proto.Bool(true) }, codes.NotFound},
			"a thread none has":      {func(r *foundryv1.UpdateFoundryAgentThreadRequest) { r.Id, r.Pinned = "th-none", proto.Bool(true) }, codes.NotFound},
		} {
			f.thread("th-eve", "user-eve", foundrymodel.FoundryAgentThreadChat)
			f.thread("th-auto", person.UserID, foundrymodel.FoundryAgentThreadAutomation)
			_, err := update(c.mutate)
			assert.Equal(t, c.code, status.Code(err), name)
		}
		assert.Nil(t, f.store.threads["th-eve"].PinnedAt)
		assert.Nil(t, f.store.threads["th-auto"].PinnedAt)
	})
}

// Groups are the person's own: names trimmed and checked, unique whatever
// their case, at most 50, a client token's retry the same group, and a
// delete leaving its threads in none.
func TestFoundryAgentThreadGroups(t *testing.T) {
	f := newAgentFixture(t)
	create := func(name, token string) (*foundryv1.FoundryAgentThreadGroup, error) {
		out, err := f.s.CreateFoundryAgentThreadGroup(personCtx, &foundryv1.CreateFoundryAgentThreadGroupRequest{WorkspaceId: "ws-1", Name: name, ClientToken: token})
		return out.GetGroup(), err
	}
	billing, err := create("  Billing ", "t-1")
	require.NoError(t, err)
	assert.Equal(t, "Billing", billing.GetName())
	assert.Len(t, billing.GetId(), 26)
	again, err := create("Something else", "t-1")
	require.NoError(t, err)
	assert.Equal(t, billing.GetId(), again.GetId(), "the same token, the same group")
	assert.Equal(t, "Billing", again.GetName())

	for name, c := range map[string]struct {
		name, token string
		code        codes.Code
	}{
		"no token":            {"Ops", "", codes.InvalidArgument},
		"a token too long":    {"Ops", strings.Repeat("t", 65), codes.InvalidArgument},
		"a blank name":        {"   ", "t-2", codes.InvalidArgument},
		"a name too long":     {strings.Repeat("é", 81), "t-2", codes.InvalidArgument},
		"a control character": {"Ops\tteam", "t-2", codes.InvalidArgument},
		"a name taken":        {"BILLING", "t-2", codes.AlreadyExists},
	} {
		_, err := create(c.name, c.token)
		assert.Equal(t, c.code, status.Code(err), name)
	}
	longest, err := create(strings.Repeat("é", 80), "t-3")
	require.NoError(t, err, "80 characters, whatever their bytes")

	// Another person's names and tokens are their own.
	eve := ports.WithActor(context.Background(), ports.Actor{Source: ports.SourceUser, UserID: "user-eve"})
	eves, err := f.s.CreateFoundryAgentThreadGroup(eve, &foundryv1.CreateFoundryAgentThreadGroupRequest{WorkspaceId: "ws-1", Name: "Billing", ClientToken: "t-1"})
	require.NoError(t, err)
	assert.NotEqual(t, billing.GetId(), eves.GetGroup().GetId())

	t.Run("renames", func(t *testing.T) {
		rename := func(id, name string) (*foundryv1.FoundryAgentThreadGroup, error) {
			out, err := f.s.UpdateFoundryAgentThreadGroup(personCtx, &foundryv1.UpdateFoundryAgentThreadGroupRequest{WorkspaceId: "ws-1", Id: id, Name: name})
			return out.GetGroup(), err
		}
		got, err := rename(billing.GetId(), "billing")
		require.NoError(t, err, "its own name in another case")
		assert.Equal(t, "billing", got.GetName())
		_, err = rename(longest.GetId(), "Billing")
		assert.Equal(t, codes.AlreadyExists, status.Code(err))
		_, err = rename(eves.GetGroup().GetId(), "Mine now")
		assert.Equal(t, codes.NotFound, status.Code(err), "another person's")
		_, err = rename(billing.GetId(), "")
		assert.Equal(t, codes.InvalidArgument, status.Code(err))
	})

	t.Run("lists in the order made", func(t *testing.T) {
		listed, err := f.s.ListFoundryAgentThreads(personCtx, &foundryv1.ListFoundryAgentThreadsRequest{WorkspaceId: "ws-1"})
		require.NoError(t, err)
		require.Len(t, listed.GetGroups(), 2)
		assert.Equal(t, billing.GetId(), listed.GetGroups()[0].GetId())
		assert.Equal(t, longest.GetId(), listed.GetGroups()[1].GetId())
		assert.Equal(t, foundryv1.FoundryThreadAutoSettle_FOUNDRY_THREAD_AUTO_SETTLE_UNSPECIFIED, listed.GetAutoSettle(), "never chosen")
	})

	t.Run("deletes, its threads in none", func(t *testing.T) {
		f.thread("th-1", person.UserID, foundrymodel.FoundryAgentThreadChat)
		f.store.threads["th-1"].GroupID = billing.GetId()
		_, err := f.s.DeleteFoundryAgentThreadGroup(personCtx, &foundryv1.DeleteFoundryAgentThreadGroupRequest{WorkspaceId: "ws-1", Id: billing.GetId()})
		require.NoError(t, err)
		assert.Empty(t, f.store.threads["th-1"].GroupID)
		_, err = f.s.DeleteFoundryAgentThreadGroup(personCtx, &foundryv1.DeleteFoundryAgentThreadGroupRequest{WorkspaceId: "ws-1", Id: billing.GetId()})
		assert.Equal(t, codes.NotFound, status.Code(err))
		_, err = f.s.DeleteFoundryAgentThreadGroup(personCtx, &foundryv1.DeleteFoundryAgentThreadGroupRequest{WorkspaceId: "ws-1", Id: eves.GetGroup().GetId()})
		assert.Equal(t, codes.NotFound, status.Code(err), "another person's")
	})

	t.Run("at most 50", func(t *testing.T) {
		for i := len(f.store.groupsOf("ws-1", person.UserID)); i < foundrymodel.FoundryThreadGroupsMax; i++ {
			_, err := create("Group "+strings.Repeat("x", i), "fill-"+strings.Repeat("x", i))
			require.NoError(t, err)
		}
		_, err := create("One more", "t-more")
		assert.Equal(t, codes.FailedPrecondition, status.Code(err))
		_, err = create("Anything", "t-3")
		require.NoError(t, err, "a retry of one made is no new group")
		f.s.deps.Cfg.Host.Local = true
		_, err = create("One more", "t-more")
		require.NoError(t, err, "a self-hosted install has no such limit")
	})
}

// A person's auto-settle setting: one of five, UNSPECIFIED being never
// chosen, which no one sets.
func TestSetFoundryAgentThreadSettings(t *testing.T) {
	f := newAgentFixture(t)
	set := func(a foundryv1.FoundryThreadAutoSettle) (*foundryv1.FoundryAgentThreadSettingsResponse, error) {
		return f.s.SetFoundryAgentThreadSettings(personCtx, &foundryv1.SetFoundryAgentThreadSettingsRequest{WorkspaceId: "ws-1", AutoSettle: a})
	}
	for _, a := range []foundryv1.FoundryThreadAutoSettle{foundryv1.FoundryThreadAutoSettle_FOUNDRY_THREAD_AUTO_SETTLE_UNSPECIFIED, 42} {
		_, err := set(a)
		assert.Equal(t, codes.InvalidArgument, status.Code(err), a)
	}
	for a, stored := range threadAutoSettles {
		got, err := set(a)
		require.NoError(t, err)
		assert.Equal(t, a, got.GetAutoSettle())
		assert.Equal(t, stored, f.store.autoSettle["ws-1 "+person.UserID])
		listed, err := f.s.ListFoundryAgentThreads(personCtx, &foundryv1.ListFoundryAgentThreadsRequest{WorkspaceId: "ws-1"})
		require.NoError(t, err)
		assert.Equal(t, a, listed.GetAutoSettle())
	}
}

// Only a person keeps threads, and only while Founder is on.
func TestKeepingThreadsIsAPersonsOnly(t *testing.T) {
	f := newAgentFixture(t)
	calls := map[string]func(context.Context) error{
		"update": func(ctx context.Context) error {
			_, err := f.s.UpdateFoundryAgentThread(ctx, &foundryv1.UpdateFoundryAgentThreadRequest{WorkspaceId: "ws-1", Id: "th-1"})
			return err
		},
		"create": func(ctx context.Context) error {
			_, err := f.s.CreateFoundryAgentThreadGroup(ctx, &foundryv1.CreateFoundryAgentThreadGroupRequest{WorkspaceId: "ws-1", Name: "A", ClientToken: "t"})
			return err
		},
		"rename": func(ctx context.Context) error {
			_, err := f.s.UpdateFoundryAgentThreadGroup(ctx, &foundryv1.UpdateFoundryAgentThreadGroupRequest{WorkspaceId: "ws-1", Id: "g", Name: "A"})
			return err
		},
		"delete": func(ctx context.Context) error {
			_, err := f.s.DeleteFoundryAgentThreadGroup(ctx, &foundryv1.DeleteFoundryAgentThreadGroupRequest{WorkspaceId: "ws-1", Id: "g"})
			return err
		},
		"settings": func(ctx context.Context) error {
			_, err := f.s.SetFoundryAgentThreadSettings(ctx, &foundryv1.SetFoundryAgentThreadSettingsRequest{WorkspaceId: "ws-1",
				AutoSettle: foundryv1.FoundryThreadAutoSettle_FOUNDRY_THREAD_AUTO_SETTLE_OFF})
			return err
		},
	}
	for name, call := range calls {
		for _, a := range []ports.Actor{{Source: ports.SourceMCP, UserID: "u"}, {Source: ports.SourceUser}} {
			assert.Equal(t, codes.PermissionDenied, status.Code(call(ports.WithActor(context.Background(), a))), "%s %+v", name, a)
		}
	}
	f.s.deps.Cfg.Foundry.Agent.Enabled = false
	for name, call := range calls {
		assert.Equal(t, "FOUNDRY_AGENT_DISABLED", reasonOf(call(personCtx)), name)
	}
}
