package api

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/gmail/gmailtest"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/pkg/secretbox"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

const gmailSite = "https://foundry.example.com"

// gmailStore is the store on MySQL, whose reads and writes fail as a test
// says, and with it the workspace's own AI setting.
type gmailStore struct {
	foundrystore.Store
	ownAI                                               *model.FoundryAIConfig
	aiErr, createErr, spendErr, readErr, countErr, keep error
	removeErr                                           error
	// keepDraftErr, endErr and wordsErr fail a Send's writes and what a card
	// reads of its chat.
	keepDraftErr, endErr, wordsErr error
	// onCount runs before an account's other sign-ins are counted.
	onCount func()
}

func (s *gmailStore) GetActiveFoundryAIConfig(context.Context, string) (*model.FoundryAIConfig, error) {
	switch {
	case s.aiErr != nil:
		return nil, s.aiErr
	case s.ownAI != nil:
		return s.ownAI, nil
	}
	return nil, foundrystore.ErrNotFound
}

func (s *gmailStore) CreateFoundryGmailState(ctx context.Context, st *model.GmailState, ttl time.Duration) error {
	if s.createErr != nil {
		return s.createErr
	}
	return s.Store.CreateFoundryGmailState(ctx, st, ttl)
}

func (s *gmailStore) SpendFoundryGmailState(ctx context.Context, ws, user, hash string) (*model.GmailState, error) {
	if s.spendErr != nil {
		return nil, s.spendErr
	}
	return s.Store.SpendFoundryGmailState(ctx, ws, user, hash)
}

func (s *gmailStore) GetFoundryGmailAccount(ctx context.Context, ws, user string) (*model.GmailAccount, error) {
	if s.readErr != nil {
		return nil, s.readErr
	}
	return s.Store.GetFoundryGmailAccount(ctx, ws, user)
}

func (s *gmailStore) CountFoundryGmailSub(ctx context.Context, sub string) (int, error) {
	if s.onCount != nil {
		s.onCount()
	}
	if s.countErr != nil {
		return 0, s.countErr
	}
	return s.Store.CountFoundryGmailSub(ctx, sub)
}

func (s *gmailStore) ConnectFoundryGmail(ctx context.Context, c model.GmailConnection, seal func(string) (model.GmailLive, error)) (
	stored, replaced *model.GmailAccount, err error) {
	if s.keep != nil {
		return nil, nil, s.keep
	}
	return s.Store.ConnectFoundryGmail(ctx, c, seal)
}

func (s *gmailStore) RemoveFoundryGmailAccount(ctx context.Context, ws, user string) (*model.GmailAccount, error) {
	if s.removeErr != nil {
		return nil, s.removeErr
	}
	return s.Store.RemoveFoundryGmailAccount(ctx, ws, user)
}

func (s *gmailStore) KeepFoundryGmailDraftID(ctx context.Context, id string, started time.Time, googleID string) error {
	if s.keepDraftErr != nil {
		return s.keepDraftErr
	}
	return s.Store.KeepFoundryGmailDraftID(ctx, id, started, googleID)
}

func (s *gmailStore) EndFoundryGmailSend(ctx context.Context, id string, started time.Time, end model.GmailSendEnd) error {
	if s.endErr != nil {
		return s.endErr
	}
	return s.Store.EndFoundryGmailSend(ctx, id, started, end)
}

func (s *gmailStore) ListFoundryAgentPersonWords(ctx context.Context, threadID string) ([]string, error) {
	if s.wordsErr != nil {
		return nil, s.wordsErr
	}
	return s.Store.ListFoundryAgentPersonWords(ctx, threadID)
}

// gmailMembers are the members of the fixture's workspaces, by workspace and
// user; onAsk runs as each is asked for.
type gmailMembers struct {
	slackPeople
	roles map[string]ports.Role
	onAsk func()
	err   error
}

func (m *gmailMembers) Member(_ context.Context, ws, user string) (ports.Member, error) {
	if m.onAsk != nil {
		m.onAsk()
	}
	return ports.Member{Role: m.roles[ws+"/"+user]}, m.err
}

type gmailFixture struct {
	t         *testing.T
	s         *Service
	cfg       *config.Config
	sql       *sql.DB
	db        *gmailStore
	google    *gmailtest.Google
	people    *gmailMembers
	keys      *secretbox.Keyring
	ws, other string
	// ada is the Google account the person signs in to; its subject is this
	// fixture's own, as the store counts an account's sign-ins everywhere.
	ada gmailtest.Account
}

// newGmailFixture is a hosted deployment that offers Gmail to ws, whose owner
// is user-1, admin user-3 and plain member user-2, and to other, where only
// user-2 is a member.
func newGmailFixture(t *testing.T) *gmailFixture {
	t.Helper()
	raw, st := auditTxStore(t)
	f := &gmailFixture{t: t, sql: raw, db: &gmailStore{Store: st}, google: gmailtest.New(t), ws: newSecurityState(t, raw).ws, other: newSecurityState(t, raw).ws}
	cfg := config.Defaults()
	cfg.Foundry.Agent.Enabled = true
	cfg.Foundry.Gmail = config.GmailConfig{Workspaces: []string{f.ws, f.other}, ClientID: gmailtest.ClientID, ClientSecret: gmailtest.ClientSecret, SiteURL: gmailSite}
	keys, err := secretbox.NewKeyring("k1", map[string][]byte{"k1": bytes.Repeat([]byte{7}, 32)})
	require.NoError(t, err)
	f.cfg, f.keys = &cfg, keys
	f.people = &gmailMembers{roles: map[string]ports.Role{f.ws + "/user-1": ports.RoleOwner, f.ws + "/user-2": ports.RoleMember,
		f.ws + "/user-3": ports.RoleAdmin, f.other + "/user-2": ports.RoleMember}}
	f.ada = gmailtest.Account{Subject: "sub-" + id.New(), Address: "ada@mail.example"}
	f.s = &Service{deps: &runtimeDeps{Cfg: &cfg, DB: f.db, People: f.people, ConnectorKeys: keys, Gmail: f.google.Client(gmailSite)}}
	return f
}

func (f *gmailFixture) start(ws, user string) (string, error) {
	resp, err := f.s.StartFoundryGmail(as(user), &foundryv1.StartFoundryGmailRequest{WorkspaceId: ws})
	return resp.GetAuthorizeUrl(), err
}

// approved is a sign-in user started in ws and account approved at Google.
func (f *gmailFixture) approved(ws, user string, account gmailtest.Account) (state, code string) {
	f.t.Helper()
	authorizeURL, err := f.start(ws, user)
	require.NoError(f.t, err)
	return f.google.Approve(authorizeURL, account)
}

func (f *gmailFixture) finish(ws, user, state, code string) (*foundryv1.FoundryGmail, error) {
	resp, err := f.s.FinishFoundryGmail(as(user), &foundryv1.FinishFoundryGmailRequest{WorkspaceId: ws, State: state,
		Answer: &foundryv1.FinishFoundryGmailRequest_Code{Code: code}})
	return resp.GetGmail(), err
}

// connect signs user in to account in ws, and answers its row's id.
func (f *gmailFixture) connect(ws, user string, account gmailtest.Account) string {
	f.t.Helper()
	state, code := f.approved(ws, user, account)
	got, err := f.finish(ws, user, state, code)
	require.NoError(f.t, err)
	require.Equal(f.t, foundryv1.FoundryGmailState_FOUNDRY_GMAIL_STATE_CONNECTED, got.GetState())
	return f.account(ws, user).ID
}

func (f *gmailFixture) account(ws, user string) *model.GmailAccount {
	f.t.Helper()
	a, err := f.db.Store.GetFoundryGmailAccount(context.Background(), ws, user)
	require.NoError(f.t, err)
	return a
}

func (f *gmailFixture) none(ws, user string) {
	f.t.Helper()
	_, err := f.db.Store.GetFoundryGmailAccount(context.Background(), ws, user)
	require.ErrorIs(f.t, err, foundrystore.ErrNotFound)
}

func (f *gmailFixture) get(ws, user string) *foundryv1.FoundryGmail {
	f.t.Helper()
	resp, err := f.s.GetFoundryGmail(as(user), &foundryv1.GetFoundryGmailRequest{WorkspaceId: ws})
	require.NoError(f.t, err)
	return resp.GetGmail()
}

func (f *gmailFixture) disconnect(ws, user string) (*foundryv1.FoundryGmail, error) {
	resp, err := f.s.DeleteFoundryGmail(as(user), &foundryv1.DeleteFoundryGmailRequest{WorkspaceId: ws})
	return resp.GetGmail(), err
}

// refused holds a refusal to its code and reason ("" for none).
func (f *gmailFixture) refused(err error, code codes.Code, reason string) {
	f.t.Helper()
	require.Equal(f.t, code, status.Code(err), "%v", err)
	got, metadata := slackReason(f.t, err)
	require.Equal(f.t, reason, got)
	if reason != "" {
		require.Contains(f.t, []string{f.ws, f.other}, metadata["workspace_id"])
	}
}

func TestStartFoundryGmail(t *testing.T) {
	t.Run("sends any member, a plain one too, to Google to read their mail and nothing more", func(t *testing.T) {
		f := newGmailFixture(t)
		authorizeURL, err := f.start(f.ws, "user-2")
		require.NoError(t, err)
		u, err := url.Parse(authorizeURL)
		require.NoError(t, err)
		q := u.Query()
		assert.ElementsMatch(t, []string{"openid", "email", gmailtest.ScopeRead}, strings.Fields(q.Get("scope")))
		assert.Equal(t, gmailSite+"/gmail/connected", q.Get("redirect_uri"))
		assert.Equal(t, "S256", q.Get("code_challenge_method"))
		assert.Len(t, q.Get("state"), 43, "32 random bytes")
		var hash, ws, user, verifier string
		var minutes float64
		require.NoError(t, f.sql.QueryRow(`SELECT state_hash, workspace_id, user_id, pkce_verifier, TIMESTAMPDIFF(SECOND, NOW(6), expires_at) / 60
FROM foundry_gmail_states WHERE workspace_id=?`, f.ws).Scan(&hash, &ws, &user, &verifier, &minutes))
		assert.Equal(t, hashToken(q.Get("state")), hash, "only the state's hash is kept")
		assert.Equal(t, "user-2", user)
		assert.NotContains(t, authorizeURL, verifier)
		assert.InDelta(t, 10, minutes, 0.2)
	})
	for name, c := range map[string]struct {
		mutate func(f *gmailFixture)
		user   string
		code   codes.Code
		reason string
	}{
		"a workspace not listed": {func(f *gmailFixture) { f.cfg.Foundry.Gmail.Workspaces = []string{f.other} }, "user-2", codes.FailedPrecondition, "FOUNDRY_GMAIL_DISABLED"},
		"off everywhere":         {func(f *gmailFixture) { f.cfg.Foundry.Gmail = config.GmailConfig{} }, "user-2", codes.FailedPrecondition, "FOUNDRY_GMAIL_DISABLED"},
		"a standalone install":   {func(f *gmailFixture) { f.cfg.Host.Local = true }, "user-2", codes.FailedPrecondition, "FOUNDRY_GMAIL_DISABLED"},
		"Founder off":            {func(f *gmailFixture) { f.cfg.Foundry.Agent.Enabled = false }, "user-2", codes.FailedPrecondition, "FOUNDRY_AGENT_DISABLED"},
		"its own AI provider":    {func(f *gmailFixture) { f.db.ownAI = &model.FoundryAIConfig{} }, "user-2", codes.FailedPrecondition, "FOUNDRY_GMAIL_OWN_AI_PROVIDER"},
		"an unread AI setting":   {func(f *gmailFixture) { f.db.aiErr = errors.New("down") }, "user-2", codes.Internal, ""},
		"no keyring":             {func(f *gmailFixture) { f.s.deps.ConnectorKeys = nil }, "user-2", codes.Unavailable, ""},
		"no member":              {nil, "user-9", codes.PermissionDenied, ""},
		"members unreadable":     {func(f *gmailFixture) { f.people.err = errors.New("down") }, "user-2", codes.Unavailable, ""},
		"no one to ask":          {func(f *gmailFixture) { f.s.deps.People = nil }, "user-2", codes.PermissionDenied, ""},
		"the store down":         {func(f *gmailFixture) { f.db.createErr = errors.New("down") }, "user-2", codes.Internal, ""},
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			f := newGmailFixture(t)
			if c.mutate != nil {
				c.mutate(f)
			}
			authorizeURL, err := f.start(f.ws, c.user)
			f.refused(err, c.code, c.reason)
			assert.Empty(t, authorizeURL)
			assert.True(t, auditTxTrue(t, f.sql, `SELECT COUNT(*) = 0 FROM foundry_gmail_states WHERE workspace_id=?`, f.ws))
		})
	}
}

// No key, agent, automation or connected app may touch anyone's sign-in, even
// one acting for its person.
func TestGmailIsAPersonsOwn(t *testing.T) {
	f := newGmailFixture(t)
	f.connect(f.ws, "user-2", f.ada)
	for name, a := range map[string]ports.Actor{
		"an agent's session": {Source: ports.SourceMCP, UserID: "user-2"},
		"a key":              {Source: ports.SourceUser, UserID: "user-2", ServiceCredentialID: "key-1"},
		"no one":             {Source: ports.SourceUser},
	} {
		ctx := ports.WithActor(context.Background(), a)
		_, err := f.s.GetFoundryGmail(ctx, &foundryv1.GetFoundryGmailRequest{WorkspaceId: f.ws})
		assert.Equal(t, codes.PermissionDenied, status.Code(err), name)
		_, err = f.s.StartFoundryGmail(ctx, &foundryv1.StartFoundryGmailRequest{WorkspaceId: f.ws})
		assert.Equal(t, codes.PermissionDenied, status.Code(err), name)
		_, err = f.s.FinishFoundryGmail(ctx, &foundryv1.FinishFoundryGmailRequest{WorkspaceId: f.ws, State: "s"})
		assert.Equal(t, codes.PermissionDenied, status.Code(err), name)
		_, err = f.s.DeleteFoundryGmail(ctx, &foundryv1.DeleteFoundryGmailRequest{WorkspaceId: f.ws})
		assert.Equal(t, codes.PermissionDenied, status.Code(err), name)
	}
	for _, err := range []error{
		func() error {
			_, err := f.s.GetFoundryGmail(as("user-2"), &foundryv1.GetFoundryGmailRequest{})
			return err
		}(),
		func() error { _, err := f.start("", "user-2"); return err }(),
		func() error { _, err := f.finish("", "user-2", "s", "c"); return err }(),
		func() error { _, err := f.disconnect("", "user-2"); return err }(),
	} {
		assert.Equal(t, codes.InvalidArgument, status.Code(err))
	}
	assert.Empty(t, f.google.Revoked())
	f.account(f.ws, "user-2")
}

// An owner and an admin are answered their own sign-in, never a member's, and
// removing "theirs" leaves the member's.
func TestOwnersSeeNoOneElsesGmail(t *testing.T) {
	f := newGmailFixture(t)
	f.connect(f.ws, "user-2", f.ada)
	for _, user := range []string{"user-1", "user-3"} {
		got := f.get(f.ws, user)
		assert.Equal(t, foundryv1.FoundryGmailState_FOUNDRY_GMAIL_STATE_NOT_CONNECTED, got.GetState(), user)
		assert.Empty(t, got.GetAddress(), user)
		assert.Nil(t, got.GetConnectedAt(), user)
		_, err := f.disconnect(f.ws, user)
		assert.Equal(t, codes.NotFound, status.Code(err), user)
	}
	assert.Empty(t, f.google.Revoked())
	assert.Equal(t, f.ada.Address, f.get(f.ws, "user-2").GetAddress())
	assert.Equal(t, foundryv1.FoundryGmailState_FOUNDRY_GMAIL_STATE_NOT_CONNECTED, f.get(f.other, "user-2").GetState(), "a sign-in is one workspace's")
}

func TestGetFoundryGmail(t *testing.T) {
	f := newGmailFixture(t)
	got := f.get(f.ws, "user-2")
	assert.Equal(t, foundryv1.FoundryGmailAvailability_FOUNDRY_GMAIL_AVAILABILITY_OFFERED, got.GetAvailability())
	assert.Equal(t, foundryv1.FoundryGmailState_FOUNDRY_GMAIL_STATE_NOT_CONNECTED, got.GetState())
	f.connect(f.ws, "user-2", f.ada)

	for name, c := range map[string]struct {
		mutate func()
		want   foundryv1.FoundryGmailAvailability
	}{
		"off":         {func() { f.cfg.Foundry.Gmail.Workspaces = nil }, foundryv1.FoundryGmailAvailability_FOUNDRY_GMAIL_AVAILABILITY_OFF},
		"local":       {func() { f.cfg.Host.Local = true }, foundryv1.FoundryGmailAvailability_FOUNDRY_GMAIL_AVAILABILITY_OFF},
		"Founder off": {func() { f.cfg.Foundry.Agent.Enabled = false }, foundryv1.FoundryGmailAvailability_FOUNDRY_GMAIL_AVAILABILITY_OFF},
		"own provider": {func() { f.db.ownAI = &model.FoundryAIConfig{} },
			foundryv1.FoundryGmailAvailability_FOUNDRY_GMAIL_AVAILABILITY_OWN_AI_PROVIDER},
	} {
		cfg := *f.cfg
		c.mutate()
		got := f.get(f.ws, "user-2")
		assert.Equal(t, c.want, got.GetAvailability(), name)
		assert.Equal(t, foundryv1.FoundryGmailState_FOUNDRY_GMAIL_STATE_CONNECTED, got.GetState(), "a kept sign-in still shows: %s", name)
		assert.Equal(t, f.ada.Address, got.GetAddress(), name)
		*f.cfg, f.db.ownAI = cfg, nil
	}

	require.NoError(t, f.db.EndFoundryGmailAccount(context.Background(), f.account(f.ws, "user-2")))
	got = f.get(f.ws, "user-2")
	assert.Equal(t, foundryv1.FoundryGmailState_FOUNDRY_GMAIL_STATE_NEEDS_SIGN_IN, got.GetState())
	assert.Equal(t, f.ada.Address, got.GetAddress(), "which account to sign in to again")

	ask := func() error {
		_, err := f.s.GetFoundryGmail(as("user-2"), &foundryv1.GetFoundryGmailRequest{WorkspaceId: f.ws})
		return err
	}
	f.db.readErr = errors.New("down")
	assert.Equal(t, codes.Internal, status.Code(ask()))
	f.db.readErr, f.db.aiErr = nil, errors.New("down")
	assert.Equal(t, codes.Internal, status.Code(ask()))
	f.db.aiErr = nil
	delete(f.people.roles, f.ws+"/user-2")
	assert.Equal(t, codes.PermissionDenied, status.Code(ask()), "no longer a member")
}

func TestFinishFoundryGmail(t *testing.T) {
	t.Run("keeps the token sealed under its row, and answers the address to its person", func(t *testing.T) {
		f := newGmailFixture(t)
		var logged bytes.Buffer
		state, code := f.approved(f.ws, "user-2", f.ada)
		resp, err := f.s.FinishFoundryGmail(log.Into(as("user-2"), slog.New(slog.NewTextHandler(&logged, nil))), &foundryv1.FinishFoundryGmailRequest{
			WorkspaceId: f.ws, State: state, Answer: &foundryv1.FinishFoundryGmailRequest_Code{Code: code}})
		require.NoError(t, err)
		got := resp.GetGmail()
		assert.Equal(t, foundryv1.FoundryGmailState_FOUNDRY_GMAIL_STATE_CONNECTED, got.GetState())
		assert.Equal(t, f.ada.Address, got.GetAddress())
		assert.WithinDuration(t, time.Now(), got.GetConnectedAt().AsTime(), time.Minute)
		a := f.account(f.ws, "user-2")
		live, ok := a.Status.(model.GmailLive)
		require.True(t, ok)
		token := f.google.RefreshToken(f.ada.Subject)
		assert.NotContains(t, string(live.Sealed), token)
		opened, err := f.keys.Open(live.Sealed, live.KeyID, model.GmailTokenContext(a.ID))
		require.NoError(t, err)
		assert.Equal(t, token, string(opened))
		_, err = f.keys.Open(live.Sealed, live.KeyID, model.GmailTokenContext("another"))
		assert.Error(t, err, "it opens as no other sign-in's")
		assert.Contains(t, logged.String(), "gmail connected")
		for _, secret := range []string{f.ada.Address, f.ada.Subject, token, code, state} {
			assert.NotContains(t, logged.String(), secret)
		}
		_, err = f.finish(f.ws, "user-2", state, code)
		f.refused(err, codes.FailedPrecondition, "FOUNDRY_GMAIL_CONNECT_EXPIRED")
	})

	t.Run("takes a state only from who started it, where they did, in time", func(t *testing.T) {
		f := newGmailFixture(t)
		state, code := f.approved(f.ws, "user-2", f.ada)
		_, err := f.finish(f.ws, "user-1", state, code)
		f.refused(err, codes.FailedPrecondition, "FOUNDRY_GMAIL_CONNECT_EXPIRED")
		_, err = f.finish(f.other, "user-2", state, code)
		f.refused(err, codes.FailedPrecondition, "FOUNDRY_GMAIL_CONNECT_EXPIRED")
		_, err = f.finish(f.ws, "user-2", "another", code)
		f.refused(err, codes.FailedPrecondition, "FOUNDRY_GMAIL_CONNECT_EXPIRED")
		f.none(f.ws, "user-1")
		f.none(f.other, "user-2")
		_, err = f.finish(f.ws, "user-2", state, code)
		require.NoError(t, err, "no one else spent it")

		state, code = f.approved(f.other, "user-2", f.ada)
		_, err = f.sql.Exec(`UPDATE foundry_gmail_states SET expires_at=NOW(6) - INTERVAL 1 SECOND WHERE workspace_id=?`, f.other)
		require.NoError(t, err)
		_, err = f.finish(f.other, "user-2", state, code)
		f.refused(err, codes.FailedPrecondition, "FOUNDRY_GMAIL_CONNECT_EXPIRED")
		f.none(f.other, "user-2")
	})

	t.Run("Google's error spends the state", func(t *testing.T) {
		for declined, reason := range map[string]string{"access_denied": "FOUNDRY_GMAIL_CANCELLED", "server_error": "FOUNDRY_GMAIL_CANCELLED",
			"admin_policy_enforced": "FOUNDRY_GMAIL_BLOCKED_BY_ADMIN", "org_internal": "FOUNDRY_GMAIL_BLOCKED_BY_ADMIN"} {
			f := newGmailFixture(t)
			state, code := f.approved(f.ws, "user-2", f.ada)
			_, err := f.s.FinishFoundryGmail(as("user-2"), &foundryv1.FinishFoundryGmailRequest{WorkspaceId: f.ws, State: state,
				Answer: &foundryv1.FinishFoundryGmailRequest_Error{Error: declined}})
			f.refused(err, codes.FailedPrecondition, reason)
			_, err = f.finish(f.ws, "user-2", state, code)
			f.refused(err, codes.FailedPrecondition, "FOUNDRY_GMAIL_CONNECT_EXPIRED")
			f.none(f.ws, "user-2")
		}
	})

	t.Run("refuses what Google never returns, spending nothing", func(t *testing.T) {
		f := newGmailFixture(t)
		state, code := f.approved(f.ws, "user-2", f.ada)
		long := strings.Repeat("a", maxGmailArg+1)
		for name, req := range map[string]*foundryv1.FinishFoundryGmailRequest{
			"no answer":    {State: state},
			"no code":      {State: state, Answer: &foundryv1.FinishFoundryGmailRequest_Code{}},
			"no state":     {Answer: &foundryv1.FinishFoundryGmailRequest_Code{Code: code}},
			"a long code":  {State: state, Answer: &foundryv1.FinishFoundryGmailRequest_Code{Code: long}},
			"a long state": {State: long, Answer: &foundryv1.FinishFoundryGmailRequest_Code{Code: code}},
			"words":        {State: state, Answer: &foundryv1.FinishFoundryGmailRequest_Error{Error: "Access denied!"}},
		} {
			req.WorkspaceId = f.ws
			_, err := f.s.FinishFoundryGmail(as("user-2"), req)
			assert.Equal(t, codes.InvalidArgument, status.Code(err), name)
		}
		_, err := f.finish(f.ws, "user-2", state, code)
		require.NoError(t, err)
	})

	// Without an id token Google signed there is no account to trust, so
	// nothing is stored, looked up or revoked.
	t.Run("an account Google doesn't vouch for revokes nothing", func(t *testing.T) {
		for name, mutate := range map[string]func(a *gmailtest.Account){
			"no id token":         func(a *gmailtest.Account) { a.NoIDToken = true },
			"another audience":    func(a *gmailtest.Account) { a.Claims = map[string]any{"aud": "another-client"} },
			"another issuer":      func(a *gmailtest.Account) { a.Claims = map[string]any{"iss": "https://accounts.example"} },
			"expired":             func(a *gmailtest.Account) { a.Claims = map[string]any{"exp": time.Now().Add(-time.Hour).Unix()} },
			"no subject":          func(a *gmailtest.Account) { a.Claims = map[string]any{"sub": ""} },
			"an unverified email": func(a *gmailtest.Account) { a.Unverified = true },
		} {
			f := newGmailFixture(t)
			account := f.ada
			mutate(&account)
			state, code := f.approved(f.ws, "user-2", account)
			_, err := f.finish(f.ws, "user-2", state, code)
			f.refused(err, codes.FailedPrecondition, "FOUNDRY_GMAIL_REFUSED")
			assert.Empty(t, f.google.Revoked(), name)
			f.none(f.ws, "user-2")
		}
	})

	t.Run("a grant that can't be kept is revoked", func(t *testing.T) {
		for name, c := range map[string]struct {
			account func(a *gmailtest.Account)
			mutate  func(f *gmailFixture)
			code    codes.Code
			reason  string
			revoked string // its token's prefix
		}{
			"reading mail unticked": {account: func(a *gmailtest.Account) { a.Scope = "openid email" },
				code: codes.FailedPrecondition, reason: "FOUNDRY_GMAIL_SCOPES", revoked: "refresh-"},
			"no refresh token": {account: func(a *gmailtest.Account) { a.NoRefreshToken = true },
				code: codes.FailedPrecondition, reason: "FOUNDRY_GMAIL_REFUSED", revoked: "access-"},
			"not stored": {mutate: func(f *gmailFixture) { f.db.keep = errors.New("down") }, code: codes.Internal, revoked: "refresh-"},
			"removed from the workspace meanwhile": {mutate: func(f *gmailFixture) {
				asked := 0
				f.people.onAsk = func() {
					if asked++; asked == 2 { // once before Google is asked, once after
						delete(f.people.roles, f.ws+"/user-2")
					}
				}
			}, code: codes.PermissionDenied, revoked: "refresh-"},
			// Their removal found no sign-in to delete: it was being kept.
			"removed from the workspace as it was kept": {mutate: func(f *gmailFixture) {
				asked := 0
				f.people.onAsk = func() {
					if asked++; asked == 3 { // and once it is stored
						delete(f.people.roles, f.ws+"/user-2")
					}
				}
			}, code: codes.PermissionDenied, revoked: "refresh-"},
		} {
			t.Run(name, func(t *testing.T) {
				f := newGmailFixture(t)
				account := f.ada
				if c.account != nil {
					c.account(&account)
				}
				state, code := f.approved(f.ws, "user-2", account)
				if c.mutate != nil {
					c.mutate(f)
				}
				_, err := f.finish(f.ws, "user-2", state, code)
				f.refused(err, c.code, c.reason)
				f.none(f.ws, "user-2")
				require.Len(t, f.google.Revoked(), 1)
				assert.True(t, strings.HasPrefix(f.google.Revoked()[0], c.revoked), f.google.Revoked()[0])
			})
		}
	})

	t.Run("a removed member's sign-in that can't be deleted is said", func(t *testing.T) {
		f := newGmailFixture(t)
		state, code := f.approved(f.ws, "user-2", f.ada)
		asked := 0
		f.people.onAsk = func() {
			if asked++; asked == 3 {
				delete(f.people.roles, f.ws+"/user-2")
			}
		}
		f.db.removeErr = errors.New("down")
		_, err := f.finish(f.ws, "user-2", state, code)
		f.refused(err, codes.Internal, "")
		assert.Empty(t, f.google.Revoked(), "it is still kept: a read finds them gone")
	})

	t.Run("a kept sign-in stays while no one can say who is a member", func(t *testing.T) {
		f := newGmailFixture(t)
		state, code := f.approved(f.ws, "user-2", f.ada)
		asked := 0
		f.people.onAsk = func() {
			if asked++; asked == 3 {
				f.people.err = errors.New("down")
			}
		}
		got, err := f.finish(f.ws, "user-2", state, code)
		require.NoError(t, err)
		assert.Equal(t, foundryv1.FoundryGmailState_FOUNDRY_GMAIL_STATE_CONNECTED, got.GetState())
		assert.Empty(t, f.google.Revoked())
	})

	t.Run("a sign-in again that fails leaves the one kept working", func(t *testing.T) {
		f := newGmailFixture(t)
		kept := f.connect(f.ws, "user-2", f.ada)
		account := f.ada
		account.Scope = "openid email"
		state, code := f.approved(f.ws, "user-2", account)
		_, err := f.finish(f.ws, "user-2", state, code)
		f.refused(err, codes.FailedPrecondition, "FOUNDRY_GMAIL_SCOPES")
		assert.Empty(t, f.google.Revoked(), "revoking would end the sign-in kept")
		assert.Equal(t, kept, f.account(f.ws, "user-2").ID)
	})

	t.Run("whether another needs the grant unknown, it isn't revoked", func(t *testing.T) {
		f := newGmailFixture(t)
		account := f.ada
		account.Scope = "openid email"
		state, code := f.approved(f.ws, "user-2", account)
		f.db.countErr = errors.New("down")
		_, err := f.finish(f.ws, "user-2", state, code)
		f.refused(err, codes.FailedPrecondition, "FOUNDRY_GMAIL_SCOPES")
		assert.Empty(t, f.google.Revoked())
	})

	t.Run("refused as the workspace stands once the state is spent", func(t *testing.T) {
		for name, c := range map[string]struct {
			mutate func(f *gmailFixture)
			code   codes.Code
			reason string
		}{
			"turned off meanwhile":      {func(f *gmailFixture) { f.cfg.Foundry.Gmail.Workspaces = nil }, codes.FailedPrecondition, "FOUNDRY_GMAIL_DISABLED"},
			"its own provider meantime": {func(f *gmailFixture) { f.db.ownAI = &model.FoundryAIConfig{} }, codes.FailedPrecondition, "FOUNDRY_GMAIL_OWN_AI_PROVIDER"},
			"the state unread":          {func(f *gmailFixture) { f.db.spendErr = errors.New("down") }, codes.Internal, ""},
			"Google down":               {func(f *gmailFixture) { f.google.TokenStatus, f.google.TokenBody = http.StatusServiceUnavailable, `{}` }, codes.Unavailable, ""},
			"Google's keys down":        {func(f *gmailFixture) { f.google.CertsStatus = http.StatusServiceUnavailable }, codes.Unavailable, ""},
			"a code Google refuses": {func(f *gmailFixture) {
				f.google.TokenStatus, f.google.TokenBody = http.StatusBadRequest, `{"error":"invalid_grant"}`
			}, codes.FailedPrecondition, "FOUNDRY_GMAIL_REFUSED"},
		} {
			t.Run(name, func(t *testing.T) {
				f := newGmailFixture(t)
				state, code := f.approved(f.ws, "user-2", f.ada)
				c.mutate(f)
				_, err := f.finish(f.ws, "user-2", state, code)
				f.refused(err, c.code, c.reason)
				f.none(f.ws, "user-2")
				assert.Empty(t, f.google.Revoked())
			})
		}
	})

	t.Run("the same account again keeps its row; another is refused while it is live, its grant revoked", func(t *testing.T) {
		f := newGmailFixture(t)
		first := f.connect(f.ws, "user-2", f.ada)
		assert.Equal(t, first, f.connect(f.ws, "user-2", f.ada))
		assert.Empty(t, f.google.Revoked())
		grace := gmailtest.Account{Subject: "sub-" + id.New(), Address: "grace@mail.example"}
		state, code := f.approved(f.ws, "user-2", grace)
		_, err := f.finish(f.ws, "user-2", state, code)
		f.refused(err, codes.FailedPrecondition, "FOUNDRY_GMAIL_OTHER_ACCOUNT")
		assert.Len(t, f.google.Revoked(), 1, "the new grant")
		assert.Empty(t, f.google.RefreshToken(grace.Subject))
		assert.Equal(t, first, f.account(f.ws, "user-2").ID)
		assert.Equal(t, f.ada.Address, f.get(f.ws, "user-2").GetAddress())
	})

	t.Run("another account replaces one Google ended", func(t *testing.T) {
		f := newGmailFixture(t)
		first := f.connect(f.ws, "user-2", f.ada)
		f.connect(f.other, "user-2", f.ada)
		require.NoError(t, f.db.EndFoundryGmailAccount(context.Background(), f.account(f.ws, "user-2")))
		second := f.connect(f.ws, "user-2", gmailtest.Account{Subject: "sub-" + id.New(), Address: "grace@mail.example"})
		assert.NotEqual(t, first, second)
		assert.Equal(t, "grace@mail.example", f.get(f.ws, "user-2").GetAddress())
		assert.Empty(t, f.google.Revoked())
		assert.Equal(t, foundryv1.FoundryGmailState_FOUNDRY_GMAIL_STATE_CONNECTED, f.get(f.other, "user-2").GetState())
	})
}

func TestDeleteFoundryGmail(t *testing.T) {
	t.Run("revokes at Google and forgets, wherever Gmail is offered", func(t *testing.T) {
		f := newGmailFixture(t)
		f.connect(f.ws, "user-2", f.ada)
		token := f.google.RefreshToken(f.ada.Subject)
		f.cfg.Foundry.Gmail.Workspaces = nil
		got, err := f.disconnect(f.ws, "user-2")
		require.NoError(t, err)
		assert.Equal(t, foundryv1.FoundryGmailAvailability_FOUNDRY_GMAIL_AVAILABILITY_OFF, got.GetAvailability())
		assert.Equal(t, foundryv1.FoundryGmailState_FOUNDRY_GMAIL_STATE_NOT_CONNECTED, got.GetState())
		assert.Empty(t, got.GetAddress())
		assert.Equal(t, []string{token}, f.google.Revoked())
		f.none(f.ws, "user-2")
		_, err = f.disconnect(f.ws, "user-2")
		assert.Equal(t, codes.NotFound, status.Code(err))
	})
	t.Run("the same account in two workspaces is revoked with the last", func(t *testing.T) {
		f := newGmailFixture(t)
		f.connect(f.ws, "user-2", f.ada)
		f.connect(f.other, "user-2", f.ada)
		_, err := f.disconnect(f.ws, "user-2")
		require.NoError(t, err)
		assert.Empty(t, f.google.Revoked())
		assert.Equal(t, foundryv1.FoundryGmailState_FOUNDRY_GMAIL_STATE_CONNECTED, f.get(f.other, "user-2").GetState())
		_, err = f.disconnect(f.other, "user-2")
		require.NoError(t, err)
		assert.Len(t, f.google.Revoked(), 1)
	})
	for name, mutate := range map[string]func(f *gmailFixture){
		"Google fails":       func(f *gmailFixture) { f.google.RevokeStatus = http.StatusInternalServerError },
		"it can't be opened": func(f *gmailFixture) { f.s.deps.ConnectorKeys = otherKeys(f.t) },
		"there is no key":    func(f *gmailFixture) { f.s.deps.ConnectorKeys = nil },
		"Google ended it": func(f *gmailFixture) {
			require.NoError(f.t, f.db.EndFoundryGmailAccount(context.Background(), f.account(f.ws, "user-2")))
		},
	} {
		t.Run("forgets though "+name, func(t *testing.T) {
			f := newGmailFixture(t)
			f.connect(f.ws, "user-2", f.ada)
			mutate(f)
			_, err := f.disconnect(f.ws, "user-2")
			require.NoError(t, err)
			f.none(f.ws, "user-2")
		})
	}
	// A turn reading as Google revokes is refused its token, and ends the
	// sign-in it read before.
	t.Run("forgets though a turn finds the grant ended meanwhile", func(t *testing.T) {
		f := newGmailFixture(t)
		f.connect(f.ws, "user-2", f.ada)
		read := f.account(f.ws, "user-2")
		var ended error
		f.google.OnRevoke = func() { ended = f.db.EndFoundryGmailAccount(context.Background(), read) }
		got, err := f.disconnect(f.ws, "user-2")
		require.NoError(t, err)
		assert.ErrorIs(t, ended, foundrystore.ErrNotFound)
		assert.Equal(t, foundryv1.FoundryGmailState_FOUNDRY_GMAIL_STATE_NOT_CONNECTED, got.GetState())
		f.none(f.ws, "user-2")
	})
	t.Run("a sign-in made since stays, and its grant with it", func(t *testing.T) {
		f := newGmailFixture(t)
		f.connect(f.ws, "user-2", f.ada)
		f.db.onCount = func() {
			f.db.onCount = nil
			f.connect(f.ws, "user-2", f.ada)
		}
		got, err := f.disconnect(f.ws, "user-2")
		require.NoError(t, err)
		assert.Equal(t, foundryv1.FoundryGmailState_FOUNDRY_GMAIL_STATE_CONNECTED, got.GetState())
		assert.Empty(t, f.google.Revoked(), "Google would end both")
	})
	t.Run("a store down is said, and nothing is revoked", func(t *testing.T) {
		f := newGmailFixture(t)
		f.connect(f.ws, "user-2", f.ada)
		f.db.removeErr = errors.New("down")
		_, err := f.disconnect(f.ws, "user-2")
		assert.Equal(t, codes.Internal, status.Code(err))
		assert.Empty(t, f.google.Revoked())
	})
}

func otherKeys(t *testing.T) *secretbox.Keyring {
	t.Helper()
	keys, err := secretbox.NewKeyring("k1", map[string][]byte{"k1": bytes.Repeat([]byte{9}, 32)})
	require.NoError(t, err)
	return keys
}

// The log says that a person connected and disconnected Gmail, by its row's
// id, and nothing of which mailbox: owners and admins read it.
func TestGmailAuditHoldsNoAddress(t *testing.T) {
	f := newGmailFixture(t)
	f.people.roles[f.ws+"/"+auditTxUser] = ports.RoleMember
	state, code := f.approved(f.ws, auditTxUser, f.ada)
	fixture := func(name string) securityFixture {
		all := securityFixtures()
		return all[slices.IndexFunc(all, func(fx securityFixture) bool { return fx.name == name })]
	}
	of := &securityState{ws: f.ws}
	require.NoError(t, auditTxCall(t, f.s, fixture("a person's Gmail"), of, func(ctx context.Context) error {
		_, err := f.s.FinishFoundryGmail(ctx, &foundryv1.FinishFoundryGmailRequest{WorkspaceId: f.ws, State: state,
			Answer: &foundryv1.FinishFoundryGmailRequest_Code{Code: code}})
		return err
	}))
	row := f.account(f.ws, auditTxUser).ID
	require.NoError(t, auditTxCall(t, f.s, fixture("a person's Gmail's delete"), of, func(ctx context.Context) error {
		_, err := f.s.DeleteFoundryGmail(ctx, &foundryv1.DeleteFoundryGmailRequest{WorkspaceId: f.ws})
		return err
	}))
	events := auditTxEvents(t, f.db.Store, f.ws)
	require.Len(t, events, 2)
	assert.Equal(t, []audit.Action{audit.ActionGmailDisconnected, audit.ActionGmailConnected}, []audit.Action{events[0].Action, events[1].Action})
	for _, e := range events {
		assert.Equal(t, audit.Resource{Type: audit.ResourceTypeGmailAccount, ID: row}, e.Resource)
		all := fmt.Sprintf("%+v", e)
		assert.NotContains(t, all, f.ada.Address)
		assert.NotContains(t, all, f.ada.Subject)
	}
}
