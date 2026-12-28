package api

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/url"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/slack"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// A member's own Slack sign-in (foundry.slack.user_search, hosted only):
// each member signs in to the workspace's install of Helix's app with user
// scopes only (the setting's slack.SearchAPI's), and Founder searches Slack live as
// them with the token kept, sealed, in foundry_slack_user_tokens. Every
// member manages their own; package slackuser opens it for a search.

// slackConversationTypes are the kinds of conversation a sign-in's scopes
// let a search read, as the API names them.
var slackConversationTypes = map[slack.ChannelType]foundryv1.FoundrySlackConversationType{
	slack.PublicChannels:  foundryv1.FoundrySlackConversationType_FOUNDRY_SLACK_CONVERSATION_TYPE_PUBLIC_CHANNEL,
	slack.PrivateChannels: foundryv1.FoundrySlackConversationType_FOUNDRY_SLACK_CONVERSATION_TYPE_PRIVATE_CHANNEL,
	slack.GroupDMs:        foundryv1.FoundrySlackConversationType_FOUNDRY_SLACK_CONVERSATION_TYPE_GROUP_DM,
	slack.DirectMessages:  foundryv1.FoundrySlackConversationType_FOUNDRY_SLACK_CONVERSATION_TYPE_DIRECT_MESSAGE,
}

// slackConnectRedirectURI is where Slack returns a member's sign-in: the
// site's /slack/connected.
func slackConnectRedirectURI(siteURL string) string {
	return strings.TrimRight(siteURL, "/") + "/slack/connected"
}

// slackSearchAPI is the Slack method members' searches call
// (foundry.slack.user_search, which config checks names one or none), and
// false while the setting is off.
func (s *Service) slackSearchAPI() (slack.SearchAPI, bool) {
	api, err := slack.ParseSearchAPI(string(s.deps.Cfg.Foundry.Slack.UserSearch))
	return api, err == nil
}

// slackUserSearchOn reports whether this deployment offers members a Slack
// sign-in at all: foundry.slack.user_search on a hosted deployment, with
// Founder on.
func (s *Service) slackUserSearchOn() bool {
	cfg := s.deps.Cfg
	_, on := s.slackSearchAPI()
	return on && !cfg.Host.Local && cfg.Foundry.Agent.Enabled
}

// requireSlackUserSearch refuses a sign-in userID may not start or finish
// now: anywhere foundry.slack.user_search is off (or a standalone install),
// by anyone but a member of workspaceID, asked now, with Founder off, or
// without the workspace's own install, which it answers.
func (s *Service) requireSlackUserSearch(ctx context.Context, workspaceID, userID string) (*model.SlackInstall, error) {
	cfg := s.deps.Cfg
	if _, on := s.slackSearchAPI(); !on || cfg.Host.Local {
		return nil, foundryPrecondition(workspaceID, "FOUNDRY_SLACK_USER_SEARCH_DISABLED", "Founder doesn't search Slack as you here yet")
	}
	switch role, err := s.slackRole(ctx, workspaceID, userID); {
	case err != nil:
		return nil, err
	case role == ports.RoleNone:
		return nil, status.Error(codes.PermissionDenied, "only the workspace's members sign in to Slack for Founder")
	}
	if !cfg.Foundry.Agent.Enabled {
		return nil, foundryPrecondition(workspaceID, "FOUNDRY_AGENT_DISABLED", "Founder isn't available here, so it can't search Slack")
	}
	if s.deps.ConnectorKeys == nil {
		return nil, status.Error(codes.Unavailable, "Foundry can't keep a Slack token here: it has no connector keyring")
	}
	install, err := s.deps.DB.GetFoundrySlackInstall(ctx, workspaceID)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, foundryPrecondition(workspaceID, "FOUNDRY_SLACK_APP_NOT_INSTALLED",
			"Founder isn't in this workspace's Slack: an owner or admin adds it first")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "read the Slack install: %v", err)
	}
	return install, nil
}

// GetFoundrySlackUserSearch answers the caller's sign-in, and whether the
// workspace offers one. It answers a sign-in kept while
// foundry.slack.user_search is off too, so it can be removed.
func (s *Service) GetFoundrySlackUserSearch(ctx context.Context, req *foundryv1.GetFoundrySlackUserSearchRequest) (
	*foundryv1.FoundrySlackUserSearchResponse, error) {
	ws := req.GetWorkspaceId()
	if ws == "" {
		return nil, status.Error(codes.InvalidArgument, "workspace_id is required")
	}
	userID, err := s.slackPerson(ctx, ws)
	if err != nil {
		return nil, err
	}
	switch role, err := s.slackRole(ctx, ws, userID); {
	case err != nil:
		return nil, err
	case role == ports.RoleNone:
		return nil, status.Error(codes.PermissionDenied, "only the workspace's members sign in to Slack for Founder")
	}
	return s.slackUserSearchResponse(ctx, ws, userID)
}

// slackUserSearchResponse is userID's sign-in in workspaceID, from the store
// alone: their Slack name is the one kept at the sign-in.
func (s *Service) slackUserSearchResponse(ctx context.Context, workspaceID, userID string) (
	*foundryv1.FoundrySlackUserSearchResponse, error) {
	out := &foundryv1.FoundrySlackUserSearch{}
	install, err := s.deps.DB.GetFoundrySlackInstall(ctx, workspaceID)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return &foundryv1.FoundrySlackUserSearchResponse{Search: out}, nil
	case err != nil:
		return nil, status.Errorf(codes.Internal, "read the Slack install: %v", err)
	}
	out.Available = s.slackUserSearchOn()
	t, err := s.deps.DB.GetFoundrySlackUserToken(ctx, install.ID, userID)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return &foundryv1.FoundrySlackUserSearchResponse{Search: out}, nil
	case err != nil:
		return nil, status.Errorf(codes.Internal, "read your Slack sign-in: %v", err)
	}
	out.Connected, out.SlackUserId, out.SlackName, out.Scopes, out.ConnectedAt = true, t.SlackUserID, t.SlackName, t.Scopes, timestamppb.New(t.UpdatedAt)
	// None while search is off, or when the token was granted another
	// method's scopes: the member connects again.
	api, on := s.slackSearchAPI()
	if !on {
		return &foundryv1.FoundrySlackUserSearchResponse{Search: out}, nil
	}
	for _, c := range api.ChannelTypesFor(t.Scopes) {
		out.ConversationTypes = append(out.ConversationTypes, slackConversationTypes[c])
	}
	return &foundryv1.FoundrySlackUserSearchResponse{Search: out}, nil
}

// StartFoundrySlackUserSearch starts the caller's sign-in: a state bound to
// them and the workspace for slackStateTTL, once (purpose connect, which only
// FinishFoundrySlackUserSearch spends), and Slack's page asking for the user
// scopes search needs and no bot scope, in the installed Slack workspace
// (team), which returns to the site's /slack/connected.
func (s *Service) StartFoundrySlackUserSearch(ctx context.Context, req *foundryv1.StartFoundrySlackUserSearchRequest) (
	*foundryv1.StartFoundrySlackUserSearchResponse, error) {
	ws := req.GetWorkspaceId()
	if ws == "" {
		return nil, status.Error(codes.InvalidArgument, "workspace_id is required")
	}
	userID, err := s.slackPerson(ctx, ws)
	if err != nil {
		return nil, err
	}
	install, err := s.requireSlackUserSearch(ctx, ws, userID)
	if err != nil {
		return nil, err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, status.Errorf(codes.Internal, "make the sign-in's state: %v", err)
	}
	state := base64.RawURLEncoding.EncodeToString(raw)
	if err := s.deps.DB.CreateFoundrySlackConnectState(ctx, ws, userID, hashToken(state), slackStateTTL); err != nil {
		return nil, status.Errorf(codes.Internal, "record the sign-in's state: %v", err)
	}
	cfg := s.deps.Cfg.Foundry.Slack
	api, _ := s.slackSearchAPI()
	query := url.Values{"client_id": {cfg.ClientID}, "user_scope": {strings.Join(api.UserScopes(), ",")},
		"redirect_uri": {slackConnectRedirectURI(cfg.SiteURL)}, "state": {state}, "team": {install.TeamID}}
	return &foundryv1.StartFoundrySlackUserSearchResponse{AuthorizeUrl: s.slackURL() + "/oauth/v2/authorize?" + query.Encode()}, nil
}

// FinishFoundrySlackUserSearch finishes the caller's sign-in with what Slack
// returned to the site. It spends the state, which must be the caller's
// sign-in to this workspace, asks again that they may sign in
// (requireSlackUserSearch), and exchanges the code for their user token
// (oauth.v2.access's authed_user). The token must be of this app and of the
// installed Slack workspace (inside an Enterprise Grid org, of the org, by
// someone of the installed workspace, as users.info with the bot says,
// which a link needs too: slack.User.MemberOf), granting at least one kind
// of conversation. The store keeps it sealed under the install and Slack
// user (model.SlackUserTokenContext) with the scopes granted, and links that
// Slack user to the caller unless one of them is linked to someone else
// (FOUNDRY_SLACK_USER_TAKEN, FOUNDRY_SLACK_LINKED_ELSEWHERE), with their
// Slack name as users.info says it. A token not kept is revoked at Slack,
// unless Foundry keeps that very token already: Slack gives a person who
// signs in again the token it gave them before, so a sign-in again that
// fails leaves the one kept working. Slack's error in place of a code (a
// cancel) spends the state and refuses FOUNDRY_SLACK_CANCELLED.
func (s *Service) FinishFoundrySlackUserSearch(ctx context.Context, req *foundryv1.FinishFoundrySlackUserSearchRequest) (
	*foundryv1.FoundrySlackUserSearchResponse, error) {
	ws := req.GetWorkspaceId()
	if ws == "" {
		return nil, status.Error(codes.InvalidArgument, "workspace_id is required")
	}
	userID, err := s.slackPerson(ctx, ws)
	if err != nil {
		return nil, err
	}
	state := req.GetState()
	var code, cancelled string
	switch answer := req.GetAnswer().(type) {
	case *foundryv1.FinishFoundrySlackUserSearchRequest_Code:
		code = answer.Code
	case *foundryv1.FinishFoundrySlackUserSearchRequest_Error:
		cancelled = answer.Error
	}
	if code == "" && !slackErrorPattern.MatchString(cancelled) || len(code) > maxSlackArg || state == "" || len(state) > maxSlackArg {
		return nil, status.Errorf(codes.InvalidArgument,
			"state and a code, or Slack's error code, are what Slack returned, at most %d characters", maxSlackArg)
	}
	expired := foundryPrecondition(ws, "FOUNDRY_SLACK_CONNECT_EXPIRED",
		"this sign-in expired or was finished already: connect your Slack again from Connectors › Slack")
	st, err := s.deps.DB.SpendFoundrySlackInstallState(ctx, hashToken(state), userID, model.SlackStateConnect)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, expired
	case err != nil:
		return nil, status.Errorf(codes.Internal, "read the sign-in's state: %v", err)
	case st.WorkspaceID != ws:
		return nil, expired
	case cancelled != "":
		log.From(ctx).Info("foundry slack sign-in cancelled", "workspace_id", ws, "error", cancelled)
		return nil, foundryPrecondition(ws, "FOUNDRY_SLACK_CANCELLED", "your Slack wasn't connected: signing in to Slack was cancelled")
	}
	install, err := s.requireSlackUserSearch(ctx, ws, userID)
	if err != nil {
		return nil, err
	}
	cfg := s.deps.Cfg.Foundry.Slack
	callCtx, cancel := context.WithTimeout(ctx, slackCallTimeout)
	defer cancel()
	grant, err := s.deps.Slack.OAuthUserAccess(callCtx, cfg.ClientID, cfg.ClientSecret, code, slackConnectRedirectURI(cfg.SiteURL))
	var refused *slack.APIError
	switch {
	case errors.As(err, &refused) && refused.Code != "":
		return nil, foundryPrecondition(ws, "FOUNDRY_SLACK_REFUSED", "Slack refused the sign-in ("+refused.Code+"): connect your Slack again")
	case err != nil:
		log.From(ctx).Warn("slack oauth.v2.access of a sign-in failed", "err", err)
		return nil, status.Error(codes.Unavailable, "Slack couldn't be reached to finish the sign-in; connect your Slack again")
	}
	// From here a token Slack gave that isn't kept is revoked, unless it is
	// the token kept for that Slack user already (whoever's it is). Any
	// doubt keeps it: a token left live at Slack is the lesser harm.
	person := slack.Person{InstallID: install.ID, SlackUserID: grant.UserID, Token: grant.Token}
	kept := false
	defer func() {
		if kept {
			return
		}
		held, err := s.deps.DB.GetFoundrySlackUserTokenBySlackUser(context.WithoutCancel(ctx), install.ID, grant.UserID)
		switch {
		case errors.Is(err, foundrystore.ErrNotFound):
		case err != nil:
			log.From(ctx).Warn("whether a Slack user token is kept couldn't be read; it isn't revoked", "install_id", install.ID, "err", err)
			return
		default:
			raw, err := s.deps.ConnectorKeys.Open(held.Token.Sealed, held.Token.KeyID, model.SlackUserTokenContext(held.InstallID, held.SlackUserID))
			if err == nil && subtle.ConstantTimeCompare(raw, []byte(grant.Token)) == 1 {
				return
			}
		}
		s.revokeSlackUser(ctx, person)
	}()
	switch {
	case grant.AppID != cfg.AppID:
		return nil, status.Errorf(codes.Internal, "Slack signed in to app %s, not foundry.slack.app_id", grant.AppID)
	case grant.TeamID != install.TeamID && (install.EnterpriseID == "" || grant.EnterpriseID != install.EnterpriseID):
		return nil, foundryPrecondition(ws, "FOUNDRY_SLACK_CONNECT_TEAM",
			"you signed in to another Slack workspace: connect your Slack again and choose "+install.TeamName)
	}
	client, bot, err := s.slackAs(ctx, install)
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "open the Slack install's token: %v", err)
	}
	user, err := client.UserInfo(callCtx, bot, grant.UserID)
	switch {
	case slack.IsCode(err, "user_not_found"):
		user = slack.User{ID: grant.UserID}
	case err != nil:
		log.From(ctx).Warn("slack users.info of a signing-in member failed", "install_id", install.ID, "err", err)
		return nil, status.Error(codes.Unavailable, "Slack couldn't be asked who you are just now; connect your Slack again in a minute")
	}
	if !user.MemberOf(install.TeamID, install.EnterpriseID) {
		return nil, foundryPrecondition(ws, "FOUNDRY_SLACK_CONNECT_NOT_A_MEMBER",
			"this Slack account isn't a full member of the connected Slack workspace: guests and people of other organisations can't connect")
	}
	if api, _ := s.slackSearchAPI(); len(api.ChannelTypesFor(grant.Scopes)) == 0 {
		return nil, foundryPrecondition(ws, "FOUNDRY_SLACK_SCOPES",
			"Slack didn't let Founder search any of your conversations: connect your Slack again and allow it")
	}
	sealed, keyID, err := s.deps.ConnectorKeys.Seal([]byte(grant.Token), model.SlackUserTokenContext(install.ID, grant.UserID))
	if err != nil {
		return nil, status.Errorf(codes.Internal, "seal your Slack token: %v", err)
	}
	stored, err := s.deps.DB.ConnectFoundrySlackUser(ctx, ws, &model.SlackUserToken{
		InstallID: install.ID, SlackUserID: grant.UserID, UserID: userID, SlackName: truncateUTF8(user.Shown(), 255),
		Token: model.SlackSealedToken{Sealed: sealed, KeyID: keyID}, Scopes: grant.Scopes,
	})
	var refusal model.SlackRefusal
	switch {
	case errors.As(err, &refusal):
		said, ok := map[model.SlackRefusalReason][2]string{
			model.SlackUserTaken: {"FOUNDRY_SLACK_USER_TAKEN",
				"this Slack account is linked to another Foundry account: unlink it there, or sign in to Slack as yourself"},
			model.SlackLinkedElsewhere: {"FOUNDRY_SLACK_LINKED_ELSEWHERE",
				"your Foundry account is linked to another Slack account: sign in to Slack as that account, or unlink it first"},
		}[refusal.Reason]
		if !ok {
			return nil, status.Errorf(codes.Internal, "keep your Slack sign-in: %v", err)
		}
		return nil, foundryPrecondition(ws, said[0], said[1])
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, foundryPrecondition(ws, "FOUNDRY_SLACK_APP_NOT_INSTALLED", "Founder was removed from this workspace's Slack meanwhile")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "keep your Slack sign-in: %v", err)
	}
	kept = true
	log.From(ctx).Info("foundry slack member signed in for search", "workspace_id", ws, "install_id", install.ID, "scopes", strings.Join(stored.Scopes, ","))
	return s.slackUserSearchResponse(ctx, ws, userID)
}

// DeleteFoundrySlackUserSearch removes the caller's sign-in: it asks Slack to
// revoke the token (auth.revoke), then deletes it whatever Slack says,
// keeping their link. Anyone signed in may remove their own, wherever
// foundry.slack.user_search is. A sign-in that replaced it meanwhile stays.
func (s *Service) DeleteFoundrySlackUserSearch(ctx context.Context, req *foundryv1.DeleteFoundrySlackUserSearchRequest) (
	*foundryv1.FoundrySlackUserSearchResponse, error) {
	ws := req.GetWorkspaceId()
	if ws == "" {
		return nil, status.Error(codes.InvalidArgument, "workspace_id is required")
	}
	userID, err := s.slackPerson(ctx, ws)
	if err != nil {
		return nil, err
	}
	notFound := status.Error(codes.NotFound, "you haven't connected your Slack")
	install, err := s.deps.DB.GetFoundrySlackInstall(ctx, ws)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, notFound
	case err != nil:
		return nil, status.Errorf(codes.Internal, "read the Slack install: %v", err)
	}
	t, err := s.deps.DB.GetFoundrySlackUserToken(ctx, install.ID, userID)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, notFound
	case err != nil:
		return nil, status.Errorf(codes.Internal, "read your Slack sign-in: %v", err)
	}
	s.revokeSlackUserToken(ctx, t)
	switch err := s.deps.DB.DeleteFoundrySlackUserToken(ctx, t); {
	case errors.Is(err, foundrystore.ErrNotFound):
		// Another removal, Slack's revocation or a new sign-in came first.
	case err != nil:
		return nil, status.Errorf(codes.Internal, "remove your Slack sign-in: %v", err)
	}
	log.From(ctx).Info("foundry slack member signed out of search", "workspace_id", ws, "install_id", install.ID)
	return s.slackUserSearchResponse(ctx, ws, userID)
}

// revokeSlackUserToken opens a kept user token and asks Slack to revoke it.
// Best effort: what it can't open or Slack refuses is logged, and the
// caller deletes the token anyway.
func (s *Service) revokeSlackUserToken(ctx context.Context, t *model.SlackUserToken) {
	if s.deps.ConnectorKeys == nil {
		log.From(ctx).Warn("no connector keyring to open a Slack user token for revoking", "install_id", t.InstallID)
		return
	}
	raw, err := s.deps.ConnectorKeys.Open(t.Token.Sealed, t.Token.KeyID, model.SlackUserTokenContext(t.InstallID, t.SlackUserID))
	if err != nil {
		log.From(ctx).Warn("open a Slack user token for revoking failed", "install_id", t.InstallID, "err", err)
		return
	}
	s.revokeSlackUser(ctx, slack.Person{InstallID: t.InstallID, SlackUserID: t.SlackUserID, Token: string(raw)})
}

// revokeSlackUser asks Slack to revoke a person's user token (auth.revoke),
// best effort: a token Slack no longer takes is revoked already, and any
// other failure is logged.
func (s *Service) revokeSlackUser(ctx context.Context, p slack.Person) {
	callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), slackCallTimeout)
	defer cancel()
	err := s.deps.Slack.RevokeToken(callCtx, p)
	if err == nil || slack.IsCode(err, "invalid_auth", "account_inactive", "token_revoked", "token_expired", "not_authed") {
		return
	}
	log.From(ctx).Warn("slack auth.revoke of a user token failed", "install_id", p.InstallID, "err", err)
}
