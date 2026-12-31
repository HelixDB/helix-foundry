package api

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	foundryagent "github.com/helixdb/helix-foundry/backend/agent"
	"github.com/helixdb/helix-foundry/backend/gmail"
	"github.com/helixdb/helix-foundry/backend/gmail/gmaildraft"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// The emails Founder drafts for a person (agent's toolMailDraft), which only
// they read, send or close, from Foundry's site: no key, agent, turn or
// automation, theirs too (onSite), and no owner. What one says goes back to
// that person and to Google (gmail_send.go), and to no log, event or error.

// gmailDraftCall is a person's call about a draft of theirs.
type gmailDraftCall struct {
	userID  string
	row     *model.GmailDraft
	account *model.GmailAccount
}

// errGmailDraftNotFound is a draft that isn't the caller's to see.
var errGmailDraftNotFound = status.Error(codes.NotFound, "email draft not found")

// gmailDraft is the caller's draft id with the sign-in it goes by:
// PERMISSION_DENIED for anyone but a member on Foundry's site, NOT_FOUND for
// another's, and for one in a thread they may not read now (agentThread). It
// asks nothing of foundry.gmail: what was drafted while it was on can be read
// and closed after.
func (s *Service) gmailDraft(ctx context.Context, workspaceID, id string) (gmailDraftCall, error) {
	userID, err := gmailPerson(ctx, workspaceID)
	switch {
	case err != nil:
		return gmailDraftCall{}, err
	case !onSite(ctx, workspaceID):
		return gmailDraftCall{}, status.Error(codes.PermissionDenied, "an email Founder drafted is its person's alone, on Foundry's site")
	}
	if err := s.requireGmailMember(ctx, workspaceID, userID); err != nil {
		return gmailDraftCall{}, err
	}
	call := gmailDraftCall{userID: userID}
	if call.row, err = s.deps.DB.GetFoundryGmailDraft(ctx, workspaceID, userID, id); errors.Is(err, foundrystore.ErrNotFound) {
		return gmailDraftCall{}, errGmailDraftNotFound
	} else if err != nil {
		return gmailDraftCall{}, status.Errorf(codes.Internal, "read the email draft: %v", err)
	}
	if _, err := s.agentThread(ctx, workspaceID, model.AgentPerson{UserID: userID}, call.row.ThreadID); status.Code(err) == codes.NotFound {
		return gmailDraftCall{}, errGmailDraftNotFound
	} else if err != nil {
		return gmailDraftCall{}, err
	}
	call.account, err = s.deps.DB.GetFoundryGmailAccount(ctx, workspaceID, userID)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound) || err == nil && call.account.ID != call.row.AccountID:
		return gmailDraftCall{}, errGmailDraftNotFound // it goes with its sign-in
	case err != nil:
		return gmailDraftCall{}, status.Errorf(codes.Internal, "read your Gmail sign-in: %v", err)
	case s.deps.ConnectorKeys == nil:
		return gmailDraftCall{}, status.Error(codes.Unavailable, "Foundry can't open an email draft here: it has no connector keyring")
	}
	return call, nil
}

// GetFoundryGmailDraft answers the caller's draft, once a Send of it whose end
// was lost is settled (settleGmailSend).
func (s *Service) GetFoundryGmailDraft(ctx context.Context, req *foundryv1.GetFoundryGmailDraftRequest) (*foundryv1.FoundryGmailDraftResponse, error) {
	call, err := s.gmailDraft(ctx, req.GetWorkspaceId(), req.GetId())
	if err != nil {
		return nil, err
	}
	if call.row.Status == model.GmailDraftSending && time.Since(*call.row.SendingAt) > model.GmailSendLost {
		s.settleGmailSend(ctx, call)
		return s.gmailDraftNow(ctx, call)
	}
	return s.gmailDraftResponse(ctx, call)
}

// CloseFoundryGmailDraft ends the caller's draft for good, unsent, keeping
// their version of it when the call brings one.
func (s *Service) CloseFoundryGmailDraft(ctx context.Context, req *foundryv1.CloseFoundryGmailDraftRequest) (*foundryv1.FoundryGmailDraftResponse, error) {
	call, err := s.gmailDraft(ctx, req.GetWorkspaceId(), req.GetId())
	if err != nil {
		return nil, err
	}
	_, err = s.deps.DB.CloseFoundryGmailDraft(ctx, call.row.WorkspaceID, call.userID, call.row.ID, func(held *model.GmailDraft) (model.GmailSealed, error) {
		d, err := gmaildraft.Open(s.deps.ConnectorKeys, held)
		if err != nil {
			return model.GmailSealed{}, err
		}
		if req.GetEmail() != nil {
			if held.Revision != int(req.GetRevision()) {
				return model.GmailSealed{}, foundryPrecondition(held.WorkspaceID, "FOUNDRY_GMAIL_DRAFT_CHANGED", "the email changed since you read it: read it again, then press Done")
			}
			email, err := d.Given(gmailEmail(req.GetEmail()))
			if err != nil {
				return model.GmailSealed{}, status.Error(codes.InvalidArgument, err.Error())
			}
			d, _ = d.Took(email)
		}
		return d.Leaves(held).Done().Seal(s.deps.ConnectorKeys, held.ID)
	})
	switch _, refusal := status.FromError(err); {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, errGmailDraftNotFound
	case err != nil && refusal:
		return nil, err
	case err != nil && !errors.Is(err, foundrystore.ErrConflict): // being sent, or over
		return nil, status.Errorf(codes.Internal, "close the email draft: %v", err)
	}
	return s.gmailDraftNow(ctx, call)
}

// maxGmailDraftEdits is how many drafts a message may bring: every open one.
const maxGmailDraftEdits = model.GmailDraftsOpen

// gmailDraftEdits is what a message brings of its thread's open drafts, as
// their person left them on the page: from them alone, on Foundry's site, in
// a message to a thread. The store folds each in with the message.
func (s *Service) gmailDraftEdits(ctx context.Context, req *foundryv1.SendFoundryAgentMessageRequest) ([]model.GmailDraftEdit, error) {
	if len(req.GetGmailDrafts()) == 0 {
		return nil, nil
	}
	_, isText := req.GetInput().(*foundryv1.SendFoundryAgentMessageRequest_Text)
	switch {
	case !onSite(ctx, req.GetWorkspaceId()):
		return nil, status.Error(codes.PermissionDenied, "an email Founder drafted is its person's alone, on Foundry's site")
	case !isText || req.GetThreadId() == "" || req.GetReadOnly() || req.GetSlackUserId() != "" ||
		req.GetSurface() != foundryv1.FoundryAgentSurface_FOUNDRY_AGENT_SURFACE_UNSPECIFIED:
		return nil, status.Error(codes.InvalidArgument, "gmail_drafts comes with the text of a message to a thread, on Foundry's site")
	case len(req.GetGmailDrafts()) > maxGmailDraftEdits:
		return nil, status.Errorf(codes.InvalidArgument, "a message brings at most %d drafts", maxGmailDraftEdits)
	case s.deps.ConnectorKeys == nil:
		return nil, status.Error(codes.Unavailable, "Foundry can't open an email draft here: it has no connector keyring")
	}
	edits := make([]model.GmailDraftEdit, 0, len(req.GetGmailDrafts()))
	for _, brought := range req.GetGmailDrafts() {
		if brought.GetId() == "" || brought.GetEmail() == nil || slices.ContainsFunc(edits, func(e model.GmailDraftEdit) bool { return e.ID == brought.GetId() }) {
			return nil, status.Error(codes.InvalidArgument, "each of gmail_drafts names a draft of its own, with its email")
		}
		edits = append(edits, model.GmailDraftEdit{ID: brought.GetId(), Revision: int(brought.GetRevision()),
			Email: func(held *model.GmailDraft) (model.GmailSealed, bool, error) {
				d, err := gmaildraft.Open(s.deps.ConnectorKeys, held)
				if err != nil {
					return model.GmailSealed{}, false, err
				}
				email, err := d.Given(gmailEmail(brought.GetEmail()))
				if err != nil {
					return model.GmailSealed{}, false, err
				}
				d, changed := d.Took(email)
				if changed {
					d = d.Leaves(held)
				}
				d.Steer = brought.GetSteer()
				sealed, err := d.Seal(s.deps.ConnectorKeys, held.ID)
				return sealed, changed, err
			}})
	}
	return edits, nil
}

func gmailEmail(e *foundryv1.FoundryGmailEmail) gmaildraft.Email {
	return gmaildraft.Email{To: e.GetTo(), CC: e.GetCc(), Subject: e.GetSubject(), Body: e.GetBody()}
}

func gmailEmailToProto(e gmaildraft.Email) *foundryv1.FoundryGmailEmail {
	return &foundryv1.FoundryGmailEmail{To: e.To, Cc: e.CC, Subject: e.Subject, Body: e.Body}
}

var gmailDraftStatuses = map[model.GmailDraftStatus]foundryv1.FoundryGmailDraftStatus{
	model.GmailDraftOpen:    foundryv1.FoundryGmailDraftStatus_FOUNDRY_GMAIL_DRAFT_STATUS_OPEN,
	model.GmailDraftSending: foundryv1.FoundryGmailDraftStatus_FOUNDRY_GMAIL_DRAFT_STATUS_SENDING,
	model.GmailDraftAsking:  foundryv1.FoundryGmailDraftStatus_FOUNDRY_GMAIL_DRAFT_STATUS_ASKING,
	model.GmailDraftSent:    foundryv1.FoundryGmailDraftStatus_FOUNDRY_GMAIL_DRAFT_STATUS_SENT,
	model.GmailDraftDone:    foundryv1.FoundryGmailDraftStatus_FOUNDRY_GMAIL_DRAFT_STATUS_DONE,
}

var gmailDraftRefusals = map[model.GmailRefusal]foundryv1.FoundryGmailDraftRefusal{
	"":                          foundryv1.FoundryGmailDraftRefusal_FOUNDRY_GMAIL_DRAFT_REFUSAL_UNSPECIFIED,
	model.GmailRefusalDenied:    foundryv1.FoundryGmailDraftRefusal_FOUNDRY_GMAIL_DRAFT_REFUSAL_DENIED,
	model.GmailRefusalBlocked:   foundryv1.FoundryGmailDraftRefusal_FOUNDRY_GMAIL_DRAFT_REFUSAL_BLOCKED,
	model.GmailRefusalLimit:     foundryv1.FoundryGmailDraftRefusal_FOUNDRY_GMAIL_DRAFT_REFUSAL_LIMIT,
	model.GmailRefusalRefused:   foundryv1.FoundryGmailDraftRefusal_FOUNDRY_GMAIL_DRAFT_REFUSAL_REFUSED,
	model.GmailRefusalAway:      foundryv1.FoundryGmailDraftRefusal_FOUNDRY_GMAIL_DRAFT_REFUSAL_AWAY,
	model.GmailRefusalBelow:     foundryv1.FoundryGmailDraftRefusal_FOUNDRY_GMAIL_DRAFT_REFUSAL_BELOW,
	model.GmailRefusalLarge:     foundryv1.FoundryGmailDraftRefusal_FOUNDRY_GMAIL_DRAFT_REFUSAL_LARGE,
	model.GmailRefusalDiffers:   foundryv1.FoundryGmailDraftRefusal_FOUNDRY_GMAIL_DRAFT_REFUSAL_DIFFERS,
	model.GmailRefusalSender:    foundryv1.FoundryGmailDraftRefusal_FOUNDRY_GMAIL_DRAFT_REFUSAL_SENDER,
	model.GmailRefusalGone:      foundryv1.FoundryGmailDraftRefusal_FOUNDRY_GMAIL_DRAFT_REFUSAL_GONE,
	model.GmailRefusalSignedOut: foundryv1.FoundryGmailDraftRefusal_FOUNDRY_GMAIL_DRAFT_REFUSAL_SIGNED_OUT,
	model.GmailRefusalApproval:  foundryv1.FoundryGmailDraftRefusal_FOUNDRY_GMAIL_DRAFT_REFUSAL_APPROVAL,
	// Its copy shows as copies.
	model.GmailRefusalAwayCopied: foundryv1.FoundryGmailDraftRefusal_FOUNDRY_GMAIL_DRAFT_REFUSAL_AWAY,
}

var gmailDraftLines = map[gmaildraft.LineKind]foundryv1.FoundryGmailDraftLineKind{
	gmaildraft.LineSameName:    foundryv1.FoundryGmailDraftLineKind_FOUNDRY_GMAIL_DRAFT_LINE_KIND_SAME_NAME,
	gmaildraft.LineOutsider:    foundryv1.FoundryGmailDraftLineKind_FOUNDRY_GMAIL_DRAFT_LINE_KIND_OUTSIDER,
	gmaildraft.LineFound:       foundryv1.FoundryGmailDraftLineKind_FOUNDRY_GMAIL_DRAFT_LINE_KIND_FOUND,
	gmaildraft.LineNewInThread: foundryv1.FoundryGmailDraftLineKind_FOUNDRY_GMAIL_DRAFT_LINE_KIND_NEW_IN_THREAD,
	gmaildraft.LineFirstTime:   foundryv1.FoundryGmailDraftLineKind_FOUNDRY_GMAIL_DRAFT_LINE_KIND_FIRST_TIME,
	gmaildraft.LineOtherReads:  foundryv1.FoundryGmailDraftLineKind_FOUNDRY_GMAIL_DRAFT_LINE_KIND_OTHER_READS,
	gmaildraft.LineLink:        foundryv1.FoundryGmailDraftLineKind_FOUNDRY_GMAIL_DRAFT_LINE_KIND_LINK,
	gmaildraft.LineMaybeSent:   foundryv1.FoundryGmailDraftLineKind_FOUNDRY_GMAIL_DRAFT_LINE_KIND_MAYBE_SENT,
}

// gmailDraftNow answers call's draft as the store has it now.
func (s *Service) gmailDraftNow(ctx context.Context, call gmailDraftCall) (*foundryv1.FoundryGmailDraftResponse, error) {
	var err error
	call.row, err = s.deps.DB.GetFoundryGmailDraft(ctx, call.row.WorkspaceID, call.userID, call.row.ID)
	if err == nil {
		call.account, err = s.deps.DB.GetFoundryGmailAccount(ctx, call.row.WorkspaceID, call.userID)
	}
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, errGmailDraftNotFound // its chat or its sign-in was deleted meanwhile
	case err != nil:
		return nil, status.Errorf(codes.Internal, "read the email draft: %v", err)
	}
	return s.gmailDraftResponse(ctx, call)
}

// gmailDraftResponse is call's draft as its person is shown it.
func (s *Service) gmailDraftResponse(ctx context.Context, call gmailDraftCall) (*foundryv1.FoundryGmailDraftResponse, error) {
	row, account := call.row, call.account
	d, err := gmaildraft.Open(s.deps.ConnectorKeys, row)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "%v", err)
	}
	unsent := row.Status == model.GmailDraftOpen || row.Status == model.GmailDraftAsking
	out := &foundryv1.FoundryGmailDraft{Id: row.ID, ThreadId: row.ThreadID, TurnId: row.TurnID, Status: gmailDraftStatuses[row.Status], Revision: int32(row.Revision),
		Email: gmailEmailToProto(d.Email), Reply: d.Reply(), Below: d.Below, Why: d.Why, Refusal: gmailDraftRefusals[row.Refusal],
		Copies:  d.Copies || row.Refusal == model.GmailRefusalAwayCopied || unsent && row.GoogleID != "",
		Address: account.Address, DraftsUrl: gmail.DraftsLink(account.Address), SentUrl: gmail.SentLink(account.Address), UpdatedAt: timestamppb.New(row.UpdatedAt)}
	if d.SentThreadID != "" {
		out.ThreadUrl = gmail.ThreadLink(account.Address, d.SentThreadID)
	}
	if row.SendingAt != nil {
		out.UpdatedAt = timestamppb.New(*row.SendingAt)
	}
	if d.Before != nil {
		out.Before = gmailEmailToProto(*d.Before)
	}
	_, live := account.Status.(model.GmailLive)
	switch {
	case s.gmailSendRefusal(row.WorkspaceID) != nil:
		out.Sending = foundryv1.FoundryGmailSending_FOUNDRY_GMAIL_SENDING_OFF
	case !live:
		out.Sending = foundryv1.FoundryGmailSending_FOUNDRY_GMAIL_SENDING_NEEDS_SIGN_IN
	case !account.Sends:
		out.Sending = foundryv1.FoundryGmailSending_FOUNDRY_GMAIL_SENDING_NEEDS_PERMISSION
	default:
		out.Sending = foundryv1.FoundryGmailSending_FOUNDRY_GMAIL_SENDING_READY
	}
	if row.Question != nil {
		asked, err := s.openGmailDraftQuestion(row)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "%v", err)
		}
		out.Question = &foundryv1.FoundryGmailDraftQuestion{Id: asked.ID, Tool: string(asked.Call), Message: asked.Question.Message, Title: asked.Question.Title}
		for _, c := range asked.Question.Choices {
			out.Question.Choices = append(out.Question.Choices, &foundryv1.FoundryAgentGmailChoice{Value: c.Value, Label: c.Label})
		}
	}
	if !unsent {
		return &foundryv1.FoundryGmailDraftResponse{Draft: out}, nil
	}
	for _, p := range d.People {
		out.People = append(out.People, &foundryv1.FoundryGmailPerson{Address: p.Address, Name: p.Name})
	}
	chat, err := s.gmailDraftChat(ctx, row, d)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read what the chat did: %v", err)
	}
	for _, l := range d.Lines(account.Address, chat) {
		out.Lines = append(out.Lines, &foundryv1.FoundryGmailDraftLine{Kind: gmailDraftLines[l.Kind], Text: l.Text, Warning: l.Warning, Address: l.Address, Host: l.Host})
	}
	return &foundryv1.FoundryGmailDraftResponse{Draft: out}, nil
}

// gmailDraftChat is what the chat of row, which holds d, did, which its card
// points out: what its person typed, what else Founder read, and whether a
// draft of it may have been sent.
func (s *Service) gmailDraftChat(ctx context.Context, row *model.GmailDraft, d gmaildraft.Draft) (gmaildraft.Chat, error) {
	words, err := s.deps.DB.ListFoundryAgentPersonWords(ctx, row.ThreadID)
	if err != nil {
		return gmaildraft.Chat{}, err
	}
	calls, err := s.deps.DB.ListFoundryAgentToolCalls(ctx, row.ThreadID)
	if err != nil {
		return gmaildraft.Chat{}, err
	}
	others, err := s.deps.DB.ListFoundryGmailDrafts(ctx, row.ThreadID)
	if err != nil {
		return gmaildraft.Chat{}, err
	}
	chat := gmaildraft.Chat{Typed: gmaildraft.TypedIn(words), MaybeSent: d.MaybeSent}
	for _, o := range others {
		switch {
		case chat.MaybeSent || o.ID == row.ID || o.Status == model.GmailDraftSent || o.Status == model.GmailDraftDone:
		case o.Status == model.GmailDraftSending:
			chat.MaybeSent = true
		default:
			other, err := gmaildraft.Open(s.deps.ConnectorKeys, o)
			if err != nil {
				return gmaildraft.Chat{}, err
			}
			chat.MaybeSent = other.MaybeSent
		}
	}
	chat.OtherThreads, chat.Workspace = foundryagent.DraftChat(calls, d.MailThreadID)
	return chat, nil
}

// gmailSendRefusal is why no one may send an email from workspaceID now; nil
// when its people may. A workspace on its own AI provider still sends what was
// drafted before: no model is given anything.
func (s *Service) gmailSendRefusal(workspaceID string) error {
	cfg := s.deps.Cfg
	switch {
	case cfg.Host.Local || !cfg.Foundry.Gmail.Offered(workspaceID):
		return foundryPrecondition(workspaceID, "FOUNDRY_GMAIL_DISABLED", "Founder doesn't read Gmail in this workspace now")
	case !cfg.Foundry.Agent.Enabled:
		return foundryPrecondition(workspaceID, "FOUNDRY_AGENT_DISABLED", "Founder isn't available here now")
	case !cfg.Foundry.Gmail.Sends(workspaceID):
		return foundryPrecondition(workspaceID, "FOUNDRY_GMAIL_SEND_DISABLED", "Foundry doesn't send email in this workspace now")
	}
	return nil
}

// gmailDraftQuestion is a question of Google's about a draft, as its row
// seals it: an id of its own, and the call Google asked it of.
type gmailDraftQuestion struct {
	ID       string         `json:"id"`
	Call     gmail.Tool     `json:"call"`
	Question gmail.Question `json:"question"`
}

func (s *Service) openGmailDraftQuestion(row *model.GmailDraft) (gmailDraftQuestion, error) {
	raw, err := s.deps.ConnectorKeys.Open(row.Question.Sealed, row.Question.KeyID, model.GmailDraftQuestionContext(row.ID))
	if err != nil {
		return gmailDraftQuestion{}, errors.New("what Google asked about the email can't be opened")
	}
	var q gmailDraftQuestion
	if json.Unmarshal(raw, &q) != nil {
		return gmailDraftQuestion{}, errors.New("what Google asked about the email can't be read")
	}
	return q, nil
}

// sameGmailEmail reports whether cleaning changed nothing a person would see
// of what they sent: the ends of a field and blank addresses aside.
func sameGmailEmail(sent, cleaned gmaildraft.Email) bool {
	trimmed := func(list []string) []string {
		var out []string
		for _, a := range list {
			if a = strings.TrimSpace(a); a != "" {
				out = append(out, a)
			}
		}
		return out
	}
	lines := func(s string) string { return strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n")) }
	return slices.Equal(trimmed(sent.To), cleaned.To) && slices.Equal(trimmed(sent.CC), cleaned.CC) &&
		lines(sent.Subject) == lines(cleaned.Subject) && lines(sent.Body) == lines(cleaned.Body)
}
