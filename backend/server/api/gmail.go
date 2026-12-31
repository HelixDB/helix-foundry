package api

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"time"

	"golang.org/x/oauth2"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/helixdb/helix-foundry/backend/gmail"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// A person's own Gmail sign-in (foundry.gmail, hosted only), which Founder
// reads their mail with, live and as them (package gmailuser opens it for a
// read). Every method here acts on its caller alone: no request names another
// person, so no owner or admin can ask about anyone else's. The address goes
// back to that person and nowhere else: not to a log, nor an audit event.

const (
	// gmailStateTTL is how long a sign-in started at Google may take.
	gmailStateTTL = 10 * time.Minute
	// maxGmailArg is the longest code or state taken: Google's codes are at
	// most 256 bytes, and a state is 43 characters.
	maxGmailArg = 512
)

// gmailPerson is the person a call is for: someone signed in to Foundry's
// site, never a key or an agent.
func gmailPerson(ctx context.Context, workspaceID string) (string, error) {
	if workspaceID == "" {
		return "", status.Error(codes.InvalidArgument, "workspace_id is required")
	}
	a := actor(ctx)
	if a.Source != ports.SourceUser || a.UserID == "" || a.ServiceCredentialID != "" {
		return "", status.Error(codes.PermissionDenied, "Gmail is connected by people signed in to Foundry, each their own")
	}
	return a.UserID, nil
}

// requireGmailMember refuses anyone who isn't a member of workspaceID, asked
// now; with no one to ask, everyone.
func (s *Service) requireGmailMember(ctx context.Context, workspaceID, userID string) error {
	if s.deps.People != nil {
		member, err := s.deps.People.Member(ctx, workspaceID, userID)
		if err != nil {
			return status.Errorf(codes.Unavailable, "read the workspace's members: %v", err)
		}
		if member.Role != ports.RoleNone {
			return nil
		}
	}
	return status.Error(codes.PermissionDenied, "only the workspace's members connect their Gmail")
}

// gmailOffer is whether workspaceID's members may sign in now, and the
// refusal of one who may not. The worker checks the same before any read: a
// workspace on its own AI provider is never sent mail, since whoever runs the
// provider could read it.
func (s *Service) gmailOffer(ctx context.Context, workspaceID string) (offer foundryv1.FoundryGmailAvailability, refusal, err error) {
	cfg := s.deps.Cfg
	switch {
	case cfg.Host.Local || !cfg.Foundry.Gmail.Offered(workspaceID):
		return foundryv1.FoundryGmailAvailability_FOUNDRY_GMAIL_AVAILABILITY_OFF,
			foundryPrecondition(workspaceID, "FOUNDRY_GMAIL_DISABLED", "Founder doesn't read Gmail in this workspace yet"), nil
	case !cfg.Foundry.Agent.Enabled:
		return foundryv1.FoundryGmailAvailability_FOUNDRY_GMAIL_AVAILABILITY_OFF,
			foundryPrecondition(workspaceID, "FOUNDRY_AGENT_DISABLED", "Founder isn't available here, so it can't read Gmail"), nil
	}
	// Any setting of the workspace's own, whether or not its plan runs it now.
	switch _, err := s.deps.DB.GetActiveFoundryAIConfig(ctx, workspaceID); {
	case errors.Is(err, foundrystore.ErrNotFound):
		return foundryv1.FoundryGmailAvailability_FOUNDRY_GMAIL_AVAILABILITY_OFFERED, nil, nil
	case err != nil:
		return 0, nil, status.Errorf(codes.Internal, "read the workspace's AI setting: %v", err)
	}
	return foundryv1.FoundryGmailAvailability_FOUNDRY_GMAIL_AVAILABILITY_OWN_AI_PROVIDER,
		foundryPrecondition(workspaceID, "FOUNDRY_GMAIL_OWN_AI_PROVIDER",
			"this workspace runs Founder on its own AI provider, which Foundry never sends anyone's mail to"), nil
}

// requireGmail refuses a sign-in userID may not start or finish now.
func (s *Service) requireGmail(ctx context.Context, workspaceID, userID string) error {
	if err := s.requireGmailMember(ctx, workspaceID, userID); err != nil {
		return err
	}
	switch _, refusal, err := s.gmailOffer(ctx, workspaceID); {
	case err != nil:
		return err
	case refusal != nil:
		return refusal
	case s.deps.ConnectorKeys == nil:
		return status.Error(codes.Unavailable, "Foundry can't keep a Gmail sign-in here: it has no connector keyring")
	}
	return nil
}

// gmailResponse is userID's sign-in in workspaceID, from the store alone:
// Google isn't asked.
func (s *Service) gmailResponse(ctx context.Context, workspaceID, userID string) (*foundryv1.FoundryGmailResponse, error) {
	offer, _, err := s.gmailOffer(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	out := &foundryv1.FoundryGmail{Availability: offer, State: foundryv1.FoundryGmailState_FOUNDRY_GMAIL_STATE_NOT_CONNECTED,
		SendOffered: offer == foundryv1.FoundryGmailAvailability_FOUNDRY_GMAIL_AVAILABILITY_OFFERED && s.deps.Cfg.Foundry.Gmail.Sends(workspaceID)}
	a, err := s.deps.DB.GetFoundryGmailAccount(ctx, workspaceID, userID)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return &foundryv1.FoundryGmailResponse{Gmail: out}, nil
	case err != nil:
		return nil, status.Errorf(codes.Internal, "read your Gmail sign-in: %v", err)
	}
	out.Address, out.ConnectedAt, out.Sends = a.Address, timestamppb.New(a.ConnectedAt), a.Sends
	switch a.Status.(type) {
	case model.GmailLive:
		out.State = foundryv1.FoundryGmailState_FOUNDRY_GMAIL_STATE_CONNECTED
	case model.GmailEnded:
		out.State = foundryv1.FoundryGmailState_FOUNDRY_GMAIL_STATE_NEEDS_SIGN_IN
	}
	return &foundryv1.FoundryGmailResponse{Gmail: out}, nil
}

// GetFoundryGmail answers the caller's sign-in, and whether the workspace
// offers one. A sign-in kept while foundry.gmail is off is answered too, so it
// can be removed.
func (s *Service) GetFoundryGmail(ctx context.Context, req *foundryv1.GetFoundryGmailRequest) (*foundryv1.FoundryGmailResponse, error) {
	ws := req.GetWorkspaceId()
	userID, err := gmailPerson(ctx, ws)
	if err != nil {
		return nil, err
	}
	if err := s.requireGmailMember(ctx, ws, userID); err != nil {
		return nil, err
	}
	return s.gmailResponse(ctx, ws, userID)
}

// StartFoundryGmail starts the caller's sign-in: a state bound to them and the
// workspace for gmailStateTTL, once, with the PKCE verifier its code needs,
// and Google's page asking to read their mail, which returns to the site's
// /gmail/connected. With send, or when they let Foundry send before, it asks
// for that too, of the Google account they have here.
func (s *Service) StartFoundryGmail(ctx context.Context, req *foundryv1.StartFoundryGmailRequest) (*foundryv1.StartFoundryGmailResponse, error) {
	ws := req.GetWorkspaceId()
	userID, err := gmailPerson(ctx, ws)
	if err != nil {
		return nil, err
	}
	if err := s.requireGmail(ctx, ws, userID); err != nil {
		return nil, err
	}
	var ask gmail.Ask
	switch offered := s.deps.Cfg.Foundry.Gmail.Sends(ws); {
	case req.GetSend() && !offered:
		return nil, foundryPrecondition(ws, "FOUNDRY_GMAIL_SEND_DISABLED", "Foundry doesn't send email in this workspace yet")
	case offered:
		held, err := s.deps.DB.GetFoundryGmailAccount(ctx, ws, userID)
		switch {
		case errors.Is(err, foundrystore.ErrNotFound):
			ask.Send = req.GetSend()
		case err != nil:
			return nil, status.Errorf(codes.Internal, "read your Gmail sign-in: %v", err)
		case req.GetSend() || held.Sends:
			ask = gmail.Ask{Send: true, Subject: held.GoogleSub}
		}
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, status.Errorf(codes.Internal, "make the sign-in's state: %v", err)
	}
	state, verifier := base64.RawURLEncoding.EncodeToString(raw), oauth2.GenerateVerifier()
	if err := s.deps.DB.CreateFoundryGmailState(ctx, &model.GmailState{StateHash: hashToken(state), WorkspaceID: ws, UserID: userID, Verifier: verifier},
		gmailStateTTL); err != nil {
		return nil, status.Errorf(codes.Internal, "record the sign-in's state: %v", err)
	}
	return &foundryv1.StartFoundryGmailResponse{AuthorizeUrl: s.deps.Gmail.AuthorizeURL(state, verifier, ask)}, nil
}

// gmailDeclined is the refusal for Google's error in place of a code. A
// Google administrator who blocks the app, or an app kept to its own
// organization, is told apart from the person cancelling: they can't fix it.
func gmailDeclined(workspaceID, code string) error {
	switch code {
	case "admin_policy_enforced", "org_internal":
		return foundryPrecondition(workspaceID, "FOUNDRY_GMAIL_BLOCKED_BY_ADMIN",
			"your Google administrator doesn't let Helix Foundry read Gmail: ask them to allow it, then connect again")
	}
	return foundryPrecondition(workspaceID, "FOUNDRY_GMAIL_CANCELLED", "your Gmail wasn't connected: signing in to Google was cancelled")
}

// FinishFoundryGmail finishes the caller's sign-in with what Google returned
// to the site. It spends the state, which must be the caller's sign-in to this
// workspace, asks again that they may sign in (requireGmail), and exchanges
// the code; the Google account is the id token's Google signed, and nothing
// is trusted, looked up or revoked without one. The refresh token is kept
// sealed under the row's id. Signing in to another Google account is refused
// while the sign-in they have is live, and replaces it and its threads once
// Google ended it; a grant not kept is revoked (revokeGmail). Someone removed
// from the workspace meanwhile keeps none.
func (s *Service) FinishFoundryGmail(ctx context.Context, req *foundryv1.FinishFoundryGmailRequest) (*foundryv1.FoundryGmailResponse, error) {
	ws := req.GetWorkspaceId()
	userID, err := gmailPerson(ctx, ws)
	if err != nil {
		return nil, err
	}
	state := req.GetState()
	var code, declined string
	switch answer := req.GetAnswer().(type) {
	case *foundryv1.FinishFoundryGmailRequest_Code:
		code = answer.Code
	case *foundryv1.FinishFoundryGmailRequest_Error:
		declined = answer.Error
	}
	if code == "" && !slackErrorPattern.MatchString(declined) || len(code) > maxGmailArg || state == "" || len(state) > maxGmailArg {
		return nil, status.Errorf(codes.InvalidArgument,
			"state and a code, or Google's error code, are what Google returned, at most %d characters", maxGmailArg)
	}
	started, err := s.deps.DB.SpendFoundryGmailState(ctx, ws, userID, hashToken(state))
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, foundryPrecondition(ws, "FOUNDRY_GMAIL_CONNECT_EXPIRED",
			"this sign-in expired or was finished already: connect your Gmail again from Connectors › Gmail")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "read the sign-in's state: %v", err)
	case declined != "":
		log.From(ctx).Info("foundry gmail sign-in declined", "workspace_id", ws, "error", declined)
		return nil, gmailDeclined(ws, declined)
	}
	if err := s.requireGmail(ctx, ws, userID); err != nil {
		return nil, err
	}
	grant, err := s.deps.Gmail.Exchange(ctx, code, started.Verifier)
	switch {
	case gmail.IsKind(err, gmail.KindUnavailable), gmail.IsKind(err, gmail.KindRateLimited):
		log.From(ctx).Warn("exchange a Gmail sign-in's code", "workspace_id", ws, "err", err)
		return nil, status.Error(codes.Unavailable, "Google couldn't be reached to finish the sign-in; connect your Gmail again")
	case err != nil:
		log.From(ctx).Warn("exchange a Gmail sign-in's code", "workspace_id", ws, "err", err)
		return nil, foundryPrecondition(ws, "FOUNDRY_GMAIL_REFUSED", "Google refused the sign-in: connect your Gmail again")
	}
	kept := false
	defer func() {
		if !kept {
			s.revokeGmail(ctx, grant.Subject, grant.Token())
		}
	}()
	switch {
	case !grant.ReadsMail:
		return nil, foundryPrecondition(ws, "FOUNDRY_GMAIL_SCOPES",
			"Google wasn't allowed to let Founder read your mail: connect your Gmail again and tick reading it")
	case grant.RefreshToken == "":
		return nil, foundryPrecondition(ws, "FOUNDRY_GMAIL_REFUSED", "Google gave no sign-in Foundry can keep: connect your Gmail again")
	}
	// Google may have taken a while: someone removed meanwhile keeps none.
	if err := s.requireGmailMember(ctx, ws, userID); err != nil {
		return nil, err
	}
	_, replaced, err := s.deps.DB.ConnectFoundryGmail(ctx, model.GmailConnection{NewID: id.New(), WorkspaceID: ws, UserID: userID,
		GoogleSub: grant.Subject, Address: grant.Address, Sends: grant.SendsMail}, func(id string) (model.GmailLive, error) {
		sealed, keyID, err := s.deps.ConnectorKeys.Seal([]byte(grant.RefreshToken), model.GmailTokenContext(id))
		return model.GmailLive{Sealed: sealed, KeyID: keyID}, err
	})
	switch {
	case errors.Is(err, foundrystore.ErrGmailOtherAccount):
		return nil, foundryPrecondition(ws, "FOUNDRY_GMAIL_OTHER_ACCOUNT",
			"another Google account is connected, and the chats that read its mail go with it. Disconnect the first one first")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "keep your Gmail sign-in: %v", err)
	}
	kept = true
	if replaced != nil {
		s.revokeGmailAccount(ctx, replaced)
	}
	// Their removal deletes the sign-in it finds, and may have found none
	// between that answer and the write: asked again, whether or not the
	// caller still waits. A failure to ask leaves it: every read asks too.
	after := context.WithoutCancel(ctx)
	if err := s.requireGmailMember(after, ws, userID); status.Code(err) == codes.PermissionDenied {
		switch removed, gone := s.deps.DB.RemoveFoundryGmailAccount(after, ws, userID); {
		case gone == nil:
			s.revokeGmailAccount(after, removed)
		case !errors.Is(gone, foundrystore.ErrNotFound):
			return nil, status.Errorf(codes.Internal, "remove a former member's Gmail sign-in: %v", gone)
		}
		return nil, err
	}
	log.From(ctx).Info("foundry gmail connected", "workspace_id", ws, "replaced_another", replaced != nil)
	return s.gmailResponse(ctx, ws, userID)
}

// DeleteFoundryGmail removes the caller's sign-in and the threads that read
// mail through it, then asks Google to revoke it (revokeGmail): in that
// order, so nothing that happens to the sign-in while Google answers (a turn
// Google refuses, a new sign-in) keeps either, and a sign-in made since keeps
// its grant. Anyone signed in may remove their own, wherever foundry.gmail is.
func (s *Service) DeleteFoundryGmail(ctx context.Context, req *foundryv1.DeleteFoundryGmailRequest) (*foundryv1.FoundryGmailResponse, error) {
	ws := req.GetWorkspaceId()
	userID, err := gmailPerson(ctx, ws)
	if err != nil {
		return nil, err
	}
	removed, err := s.deps.DB.RemoveFoundryGmailAccount(ctx, ws, userID)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Error(codes.NotFound, "you haven't connected your Gmail")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "remove your Gmail sign-in: %v", err)
	}
	s.revokeGmailAccount(ctx, removed)
	log.From(ctx).Info("foundry gmail disconnected", "workspace_id", ws)
	return s.gmailResponse(ctx, ws, userID)
}

// revokeGmailAccount asks Google to revoke a sign-in that was removed. One
// Google ended has no token left. What it can't open is logged.
func (s *Service) revokeGmailAccount(ctx context.Context, a *model.GmailAccount) {
	live, ok := a.Status.(model.GmailLive)
	if !ok {
		return
	}
	if s.deps.ConnectorKeys == nil {
		log.From(ctx).Warn("no connector keyring to open a Gmail token for revoking", "workspace_id", a.WorkspaceID)
		return
	}
	token, err := s.deps.ConnectorKeys.Open(live.Sealed, live.KeyID, model.GmailTokenContext(a.ID))
	if err != nil {
		log.From(ctx).Warn("open a Gmail token for revoking", "workspace_id", a.WorkspaceID, "err", err)
		return
	}
	s.revokeGmail(ctx, a.GoogleSub, string(token))
}

// revokeGmail asks Google to revoke a token of the Google account subject that
// Foundry doesn't keep, best effort. Google then ends every token Foundry
// holds for that account, so it is asked only when no sign-in kept, in any
// workspace, needs one; any doubt leaves the token live at Google, the lesser
// harm.
func (s *Service) revokeGmail(ctx context.Context, subject, token string) {
	ctx = context.WithoutCancel(ctx)
	switch others, err := s.deps.DB.CountFoundryGmailSub(ctx, subject); {
	case err != nil:
		log.From(ctx).Warn("whether another sign-in needs a Gmail grant couldn't be read; it isn't revoked", "err", err)
		return
	case others > 0:
		return
	}
	if err := s.deps.Gmail.Revoke(ctx, token); err != nil {
		log.From(ctx).Warn("revoke a Gmail grant", "err", err)
	}
}
