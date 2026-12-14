package api

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/access"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/ports"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
)

// answerSettingsStore keeps answer settings in memory as the MySQL store
// does: no row reads as the defaults, a write replaces the whole row.
type answerSettingsStore struct {
	*foundryStore
	rows map[string]foundrymodel.FoundryAnswerSettings
	fail error
}

func (s *answerSettingsStore) GetFoundryAnswerSettings(_ context.Context, ws string) (foundrymodel.FoundryAnswerSettings, error) {
	if s.fail != nil {
		return foundrymodel.FoundryAnswerSettings{}, s.fail
	}
	if row, ok := s.rows[ws]; ok {
		return row, nil
	}
	return foundrymodel.FoundryAnswerSettings{WorkspaceID: ws}, nil
}

func (s *answerSettingsStore) SetFoundryAnswerSettings(_ context.Context, settings foundrymodel.FoundryAnswerSettings) error {
	if s.fail != nil {
		return s.fail
	}
	now := time.Now()
	settings.UpdatedAt = &now
	s.rows[settings.WorkspaceID] = settings
	return nil
}

// failingPeople can't read anyone's role.
type failingPeople struct{ dashboardPeople }

func (failingPeople) Member(context.Context, string, string) (ports.Member, error) {
	return ports.Member{}, errors.New("directory down")
}

func newAnswerSettingsFixture(t *testing.T) (*Service, *answerSettingsStore) {
	t.Helper()
	s, fs, _ := foundryService(t)
	store := &answerSettingsStore{foundryStore: fs, rows: map[string]foundrymodel.FoundryAnswerSettings{}}
	s.deps.DB = store
	s.deps.People = dashboardPeople{"user-owner": ports.RoleOwner, "user-member": ports.RoleMember, "user-other": ports.RoleMember,
		"user-admin": ports.RoleAdmin}
	return s, store
}

func TestAnswerSettings(t *testing.T) {
	get := func(s *Service, ctx context.Context, ws string) (*foundryv1.FoundryAnswerSettings, error) {
		resp, err := s.GetFoundryAnswerSettings(ctx, &foundryv1.GetFoundryAnswerSettingsRequest{WorkspaceId: ws})
		return resp.GetSettings(), err
	}
	update := func(s *Service, ctx context.Context, req *foundryv1.UpdateFoundryAnswerSettingsRequest) (*foundryv1.FoundryAnswerSettings, error) {
		resp, err := s.UpdateFoundryAnswerSettings(ctx, req)
		return resp.GetSettings(), err
	}
	french := &foundryv1.UpdateFoundryAnswerSettingsRequest{WorkspaceId: "ws-1", Language: "fr-ca", Length: foundryv1.FoundryAnswerLength_FOUNDRY_ANSWER_LENGTH_SHORT,
		Instruction: "  Lead with the figure.  ", CompactWidgets: true}

	t.Run("reads the defaults, standard length, until someone changes them", func(t *testing.T) {
		s, _ := newAnswerSettingsFixture(t)
		got, err := get(s, asActor(dashboardMember), "ws-1")
		require.NoError(t, err)
		assert.Equal(t, foundryv1.FoundryAnswerLength_FOUNDRY_ANSWER_LENGTH_STANDARD, got.GetLength())
		assert.Empty(t, got.GetLanguage()+got.GetInstruction()+got.GetUpdatedByUserId())
		assert.False(t, got.GetCompactWidgets() || got.GetCanChange())
		assert.Nil(t, got.GetUpdatedAt())
	})

	t.Run("owners and admins change it, canonical and trimmed; another workspace keeps its own", func(t *testing.T) {
		s, store := newAnswerSettingsFixture(t)
		got, err := update(s, asActor(dashboardOwner), french)
		require.NoError(t, err)
		assert.Equal(t, "fr-CA", got.GetLanguage())
		assert.Equal(t, "Lead with the figure.", got.GetInstruction())
		assert.Equal(t, foundryv1.FoundryAnswerLength_FOUNDRY_ANSWER_LENGTH_SHORT, got.GetLength())
		assert.True(t, got.GetCompactWidgets() && got.GetCanChange())
		assert.Equal(t, "user-owner", got.GetUpdatedByUserId())
		assert.NotNil(t, got.GetUpdatedAt())

		got, err = update(s, asActor(dashboardAdmin), &foundryv1.UpdateFoundryAnswerSettingsRequest{WorkspaceId: "ws-1",
			Length: foundryv1.FoundryAnswerLength_FOUNDRY_ANSWER_LENGTH_DETAILED})
		require.NoError(t, err, "an admin too")
		assert.Empty(t, got.GetLanguage()+got.GetInstruction(), "the whole setting is written")
		assert.False(t, got.GetCompactWidgets())
		assert.Equal(t, foundrymodel.AnswerDetailed, store.rows["ws-1"].Style.Length)

		_, err = update(s, asActor(dashboardAdmin), &foundryv1.UpdateFoundryAnswerSettingsRequest{WorkspaceId: "ws-1"})
		require.NoError(t, err)
		assert.True(t, store.rows["ws-1"].Style.IsDefault(), "an unspecified length is standard")

		other, err := get(s, asActor(ports.Actor{Source: ports.SourceUser, UserID: "user-owner", WorkspaceID: "ws-2"}), "ws-2")
		require.NoError(t, err)
		assert.Empty(t, other.GetUpdatedByUserId(), "ws-2 is untouched")
		assert.Len(t, store.rows, 1)
	})

	t.Run("members, grantees, keys and event sources read it and never change it", func(t *testing.T) {
		s, store := newAnswerSettingsFixture(t)
		_, err := update(s, asActor(dashboardOwner), french)
		require.NoError(t, err)
		granteeUser := access.WithCaller(asActor(ports.Actor{Source: ports.SourceGrantee, UserID: "user-owner", WorkspaceID: "ws-1"}),
			access.Grantee{WorkspaceID: "ws-1", Principal: access.Principal{Kind: access.PrincipalUser, ID: "user-owner"}})
		granteeKey := access.WithCaller(asActor(ports.Actor{Source: ports.SourceGrantee, ServiceCredentialID: "key-1", WorkspaceID: "ws-1"}),
			access.Grantee{WorkspaceID: "ws-1", Principal: access.Principal{Kind: access.PrincipalServiceCredential, ID: "key-1"}})
		key := asActor(ports.Actor{Source: ports.SourceMCP, ServiceCredentialID: "key-1", WorkspaceID: "ws-1", QueryRead: ports.AllProjects()})
		for name, ctx := range map[string]context.Context{
			"a member": asActor(dashboardMember), "a member through the MCP": asActor(dashboardOther), "a restricted owner": granteeUser,
			"a granted key": granteeKey, "a key": key, "a sender": asActor(dashboardDoor),
			"a user of no workspace role": asActor(ports.Actor{Source: ports.SourceUser, UserID: "user-stranger"}),
		} {
			got, err := get(s, ctx, "ws-1")
			require.NoError(t, err, name)
			assert.Equal(t, "fr-CA", got.GetLanguage(), name)
			assert.False(t, got.GetCanChange(), name)
			_, err = update(s, ctx, &foundryv1.UpdateFoundryAnswerSettingsRequest{WorkspaceId: "ws-1"})
			assert.Equal(t, codes.PermissionDenied, status.Code(err), name)
		}
		assert.Equal(t, "user-owner", store.rows["ws-1"].UpdatedByUserID)
		assert.Equal(t, access.Workspace, access.RuleOf(foundryv1.FoundryService_GetFoundryAnswerSettings_FullMethodName))
		assert.Equal(t, access.Deny, access.RuleOf(foundryv1.FoundryService_UpdateFoundryAnswerSettings_FullMethodName))

		s.deps.People = nil
		_, err = update(s, asActor(dashboardOwner), french)
		assert.Equal(t, codes.PermissionDenied, status.Code(err), "no one is an owner where no role can be read")
		got, err := get(s, asActor(dashboardOwner), "ws-1")
		require.NoError(t, err)
		assert.False(t, got.GetCanChange())
	})

	t.Run("a role it can't read is unavailable, never a refusal", func(t *testing.T) {
		s, _ := newAnswerSettingsFixture(t)
		s.deps.People = failingPeople{}
		_, err := get(s, asActor(dashboardOwner), "ws-1")
		assert.Equal(t, codes.Unavailable, status.Code(err))
		_, err = update(s, asActor(dashboardOwner), french)
		assert.Equal(t, codes.Unavailable, status.Code(err))
	})

	t.Run("refuses a style out of its bounds, and keeps what was there", func(t *testing.T) {
		s, store := newAnswerSettingsFixture(t)
		_, err := update(s, asActor(dashboardOwner), french)
		require.NoError(t, err)
		for name, req := range map[string]*foundryv1.UpdateFoundryAnswerSettingsRequest{
			"no workspace":          {Language: "fr"},
			"a word for a language": {WorkspaceId: "ws-1", Language: "french"},
			"an unknown language":   {WorkspaceId: "ws-1", Language: "xx"},
			"undetermined":          {WorkspaceId: "ws-1", Language: "und"},
			"301 characters":        {WorkspaceId: "ws-1", Instruction: strings.Repeat("ü", 301)},
			"two lines":             {WorkspaceId: "ws-1", Instruction: "Be brief.\nBe kind."},
			"a control character":   {WorkspaceId: "ws-1", Instruction: "Be brief.\x07"},
			"a line separator":      {WorkspaceId: "ws-1", Instruction: "Be brief. Be kind."},
			"an unknown length":     {WorkspaceId: "ws-1", Length: foundryv1.FoundryAnswerLength(9)},
		} {
			_, err := update(s, asActor(dashboardOwner), req)
			assert.Equal(t, codes.InvalidArgument, status.Code(err), name)
		}
		_, err = get(s, asActor(dashboardOwner), "")
		assert.Equal(t, codes.InvalidArgument, status.Code(err))
		assert.Equal(t, "fr-CA", store.rows["ws-1"].Style.Language)
		_, err = update(s, asActor(dashboardOwner), &foundryv1.UpdateFoundryAnswerSettingsRequest{WorkspaceId: "ws-1",
			Instruction: strings.Repeat("ü", 300)})
		require.NoError(t, err, "300 characters, whatever their bytes")
	})

	t.Run("a store that fails is internal", func(t *testing.T) {
		s, store := newAnswerSettingsFixture(t)
		store.fail = errors.New("disk full")
		_, err := get(s, asActor(dashboardMember), "ws-1")
		assert.Equal(t, codes.Internal, status.Code(err))
		_, err = update(s, asActor(dashboardOwner), french)
		assert.Equal(t, codes.Internal, status.Code(err))
	})
}
