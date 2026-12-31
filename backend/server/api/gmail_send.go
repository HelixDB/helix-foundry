package api

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/gmail"
	"github.com/helixdb/helix-foundry/backend/gmail/gmaildraft"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// A person's Send of an email Founder drafted: a draft made in their own
// Gmail, read back whole, held to what their card showed and sent, as them,
// once. The row is sending from before Google is first asked until the end is
// known. When it isn't (an answer lost, a process gone), the draft tells:
// sending it deletes it, so while it is there nothing went, and it can go
// only once (settleGmailSend).

// gmailEndTimeout bounds the write that ends a Send, whose own time may be up.
const gmailEndTimeout = 5 * time.Second

// errGmailCleaned is an email cleaning would change: nothing is sent.
var errGmailCleaned = errors.New("the email held characters that don't show")

// SendFoundryGmailDraft sends the caller's draft, or gives Google their
// answer to its question, and answers the draft as it then stands. The Send
// goes on if the caller leaves, for model.GmailSendFor at most.
func (s *Service) SendFoundryGmailDraft(ctx context.Context, req *foundryv1.SendFoundryGmailDraftRequest) (*foundryv1.FoundryGmailDraftResponse, error) {
	call, err := s.gmailDraft(ctx, req.GetWorkspaceId(), req.GetId())
	if err != nil {
		return nil, err
	}
	ws := call.row.WorkspaceID
	if req.GetEmail() == nil && req.GetAnswer() == nil {
		return nil, status.Error(codes.InvalidArgument, "email or answer is required")
	}
	if call.row.Status != model.GmailDraftOpen && call.row.Status != model.GmailDraftAsking {
		return s.gmailDraftResponse(ctx, call)
	}
	if err := s.gmailSendRefusal(ws); err != nil {
		return nil, err
	}
	if _, live := call.account.Status.(model.GmailLive); !live {
		return nil, foundryPrecondition(ws, "FOUNDRY_GMAIL_NEEDS_SIGN_IN", "Google ended your sign-in: sign in again to send this")
	} else if !call.account.Sends {
		return nil, foundryPrecondition(ws, "FOUNDRY_GMAIL_NEEDS_SENDING", "Google hasn't let Foundry send email as you yet")
	}
	send := gmailSend{s: s, account: call.account}
	var cleaned gmaildraft.Email
	_, send.row, err = s.deps.DB.StartFoundryGmailSend(ctx, ws, call.userID, call.row.ID, func(held *model.GmailDraft) (model.GmailSealed, bool, error) {
		if held.Revision != int(req.GetRevision()) {
			return model.GmailSealed{}, false, foundryPrecondition(ws, "FOUNDRY_GMAIL_DRAFT_CHANGED", "the email changed since you read it: read it again, then press Send")
		}
		d, err := gmaildraft.Open(s.deps.ConnectorKeys, held)
		if err != nil {
			return model.GmailSealed{}, false, err
		}
		if answer := req.GetAnswer(); answer != nil {
			send.asked, send.answer, err = s.gmailDraftAnswer(held, answer)
			send.d = d
			return held.Email, false, err
		}
		given := gmailEmail(req.GetEmail())
		if d.Reply() && given.Subject != d.Subject {
			return model.GmailSealed{}, false, status.Error(codes.InvalidArgument, "a reply keeps its thread's subject")
		}
		email, err := d.Given(given)
		switch {
		case err != nil:
			return model.GmailSealed{}, false, status.Error(codes.InvalidArgument, err.Error())
		case !sameGmailEmail(given, email):
			cleaned = email
			return model.GmailSealed{}, false, errGmailCleaned
		}
		if err := email.Sendable(); err != nil {
			return model.GmailSealed{}, false, status.Error(codes.InvalidArgument, err.Error())
		}
		d, changed := d.Took(email)
		if changed || held.Refusal == model.GmailRefusalAwayCopied {
			d = d.Leaves(held)
		}
		send.d = d
		sealed, err := d.Seal(s.deps.ConnectorKeys, held.ID)
		return sealed, changed, err
	})
	switch _, refusal := status.FromError(err); {
	case errors.Is(err, errGmailCleaned):
		out, err := s.gmailDraftNow(ctx, call)
		if err != nil {
			return nil, err
		}
		out.Draft.Email, out.Draft.Refusal = gmailEmailToProto(cleaned), foundryv1.FoundryGmailDraftRefusal_FOUNDRY_GMAIL_DRAFT_REFUSAL_CLEANED
		return out, nil
	case errors.Is(err, foundrystore.ErrConflict):
		return s.gmailDraftNow(ctx, call) // another press has it
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, errGmailDraftNotFound
	case err != nil && refusal:
		return nil, err
	case err != nil:
		return nil, status.Errorf(codes.Internal, "start sending the email: %v", err)
	}
	after := context.WithoutCancel(ctx)
	sending, cancel := context.WithTimeout(after, model.GmailSendFor)
	defer cancel()
	s.endGmailSend(after, send.row, send.run(sending))
	return s.gmailDraftNow(after, call)
}

// gmailDraftAnswer is the person's answer to what Google asks about held now.
func (s *Service) gmailDraftAnswer(held *model.GmailDraft, given *foundryv1.FoundryGmailDraftAnswer) (gmail.Tool, *gmail.Answer, error) {
	closed := foundryPrecondition(held.WorkspaceID, "FOUNDRY_GMAIL_QUESTION_CLOSED", "that question of Google's is no longer open: read the email again")
	if held.Question == nil || !time.Now().Before(held.Question.Until) {
		return "", nil, closed
	}
	asked, err := s.openGmailDraftQuestion(held)
	switch {
	case err != nil:
		return "", nil, err
	case asked.ID != given.GetQuestionId():
		return "", nil, closed
	case !slices.ContainsFunc(asked.Question.Choices, func(c gmail.Choice) bool { return c.Value == given.GetValue() }):
		return "", nil, status.Error(codes.InvalidArgument, "value is one of the question's choices")
	}
	answer := asked.Question.Answer(given.GetValue())
	return asked.Call, &answer, nil
}

// gmailSend is one Send: row is the draft it holds and d what that says, whole,
// and answer the person's to the question Google asked of the call asked.
type gmailSend struct {
	s       *Service
	row     *model.GmailDraft
	account *model.GmailAccount
	d       gmaildraft.Draft
	asked   gmail.Tool
	answer  *gmail.Answer
}

// gmailSendEnd is how a Send ended, not yet sealed: d is what the draft keeps,
// and at most one of question, refusal and sent is set. All unset, no one
// knows, and the draft stays sending.
type gmailSendEnd struct {
	d        gmaildraft.Draft
	sent     bool
	call     gmail.Tool
	question *gmail.Question
	refusal  model.GmailRefusal
	forget   bool
}

// answerTo is the person's answer when it is tool's: no other call gets it.
func (g gmailSend) answerTo(tool gmail.Tool) *gmail.Answer {
	if g.asked != tool {
		return nil
	}
	return g.answer
}

// run asks Google for each step in turn and stops at the first that doesn't
// end well. Nothing here is tried twice.
func (g gmailSend) run(ctx context.Context) gmailSendEnd {
	token, err := g.s.gmailToken(ctx, g.account, g.s.deps.Gmail.SendToken)
	if err != nil {
		return g.refused(err)
	}
	drafts, err := g.s.deps.Gmail.Drafts(ctx, token)
	if err != nil {
		return g.refused(err)
	}
	defer drafts.Close()
	googleID := g.row.GoogleID
	if googleID == "" {
		var question *gmail.Question
		googleID, question, err = drafts.Create(ctx, g.d.Google(), g.answerTo(gmail.ToolCreateDraft))
		switch {
		case question != nil:
			return gmailSendEnd{d: g.d, call: gmail.ToolCreateDraft, question: question}
		case err != nil:
			end := g.refused(err)
			if end.refusal == model.GmailRefusalAway {
				end.refusal = model.GmailRefusalAwayCopied // it may have been made
			}
			return end
		}
		// Before anything else: were the email to go with its draft unknown,
		// no one could tell that it did.
		if err := g.s.deps.DB.KeepFoundryGmailDraftID(ctx, g.row.ID, *g.row.SendingAt, googleID); err != nil {
			log.From(ctx).Warn("keep the id of an email's draft; it isn't sent", "draft", g.row.ID, "err", err)
			return gmailSendEnd{d: g.d, refusal: model.GmailRefusalAwayCopied}
		}
	}
	// Google quotes the message a reply answers under it. The body alone,
	// written again, drops that. An answered send_message has it behind it.
	if g.d.Reply() && g.asked != gmail.ToolSendMessage {
		question, err := drafts.SetBody(ctx, googleID, g.d.Body, g.answerTo(gmail.ToolUpdateDraft))
		switch {
		case question != nil:
			return gmailSendEnd{d: g.d, call: gmail.ToolUpdateDraft, question: question}
		case err != nil:
			return g.refused(err)
		}
	}
	// What would go, against what the card showed.
	raw, err := drafts.Raw(ctx, googleID)
	if err != nil {
		return g.refused(err)
	}
	added, err := g.d.Google().Added(raw, g.account.Address)
	if err != nil {
		return g.refused(err)
	}
	if added = gmaildraft.Clean(added); added != "" && !gmail.SameText(added, g.d.Below) {
		if len(added) > gmaildraft.MaxBelow {
			return gmailSendEnd{d: g.d, refusal: model.GmailRefusalLarge}
		}
		g.d.Below = added
		return gmailSendEnd{d: g.d, refusal: model.GmailRefusalBelow}
	}
	sent, question, err := drafts.Send(ctx, googleID, g.answerTo(gmail.ToolSendMessage))
	switch {
	case question != nil:
		return gmailSendEnd{d: g.d, call: gmail.ToolSendMessage, question: question}
	case errors.Is(err, gmail.ErrNotKnown):
		// Gone, it was sent. There, it may yet go: GetFoundryGmailDraft
		// asks again once it can't.
		if errors.Is(g.s.gmailDraftExists(ctx, token, googleID), gmail.ErrNoDraft) {
			return gmailSendEnd{d: g.d.Sent(""), sent: true}
		}
		return gmailSendEnd{}
	case err != nil:
		return g.refused(err)
	}
	return gmailSendEnd{d: g.d.Sent(sent.ThreadID), sent: true}
}

// refused is a step's failure, before anything went, as the draft keeps it.
func (g gmailSend) refused(err error) gmailSendEnd {
	end := gmailSendEnd{d: g.d, refusal: model.GmailRefusalAway}
	switch {
	case errors.Is(err, gmail.ErrDenied):
		end.refusal = model.GmailRefusalDenied
	case errors.Is(err, gmail.ErrNoDraft):
		end.refusal, end.forget, end.d.MaybeSent = model.GmailRefusalGone, true, true
	case errors.Is(err, gmail.ErrDiffers), errors.Is(err, gmail.ErrOtherParts):
		end.refusal, end.forget, end.d.Copies = model.GmailRefusalDiffers, true, true
	case errors.Is(err, gmail.ErrSender):
		end.refusal, end.forget, end.d.Copies = model.GmailRefusalSender, true, true
	case gmail.IsKind(err, gmail.KindGrantEnded):
		end.refusal = model.GmailRefusalSignedOut
	case gmail.IsKind(err, gmail.KindBlocked), gmail.IsKind(err, gmail.KindForbidden):
		end.refusal = model.GmailRefusalBlocked
	case gmail.IsKind(err, gmail.KindRateLimited):
		end.refusal = model.GmailRefusalLimit
	case gmail.IsKind(err, gmail.KindRejected), gmail.IsKind(err, gmail.KindNotFound):
		end.refusal = model.GmailRefusalRefused
	case gmail.IsKind(err, gmail.KindNeedsApproval), errors.Is(err, gmail.ErrReadsOnly):
		end.refusal = model.GmailRefusalApproval
	}
	return end
}

// endGmailSend writes how the Send that holds row ended. What can't be
// written stays sending, and is settled as a Send whose end was lost.
func (s *Service) endGmailSend(ctx context.Context, row *model.GmailDraft, end gmailSendEnd) {
	logger := log.From(ctx).With("workspace_id", row.WorkspaceID, "draft", row.ID)
	if !end.sent && end.question == nil && end.refusal == "" {
		logger.Warn("not known whether an email was sent; its draft in Gmail will tell")
		return
	}
	ctx, cancel := context.WithTimeout(ctx, gmailEndTimeout)
	defer cancel()
	err := func() error {
		email, err := end.d.Seal(s.deps.ConnectorKeys, row.ID)
		if err != nil {
			return err
		}
		var write model.GmailSendEnd
		switch {
		case end.sent:
			write = model.GmailSendDone{Email: email}
		case end.question != nil:
			raw, err := json.Marshal(gmailDraftQuestion{ID: id.New(), Call: end.call, Question: *end.question})
			if err != nil {
				return err
			}
			sealed, keyID, err := s.deps.ConnectorKeys.Seal(raw, model.GmailDraftQuestionContext(row.ID))
			if err != nil {
				return err
			}
			write = model.GmailSendAsks{Email: email, Question: model.GmailSealed{Sealed: sealed, KeyID: keyID}}
		default:
			write = model.GmailSendNothing{Email: email, Refusal: end.refusal, Forget: end.forget}
		}
		return s.deps.DB.EndFoundryGmailSend(ctx, row.ID, *row.SendingAt, write)
	}()
	switch {
	case errors.Is(err, foundrystore.ErrNotFound): // settled by another call, or its chat deleted
	case err != nil:
		logger.Warn("record how sending an email ended", "err", err)
	default:
		logger.Info("an email's send ended", "sent", end.sent, "asked", end.question != nil, "refusal", string(end.refusal))
	}
}

// settleGmailSend ends a Send whose own end was lost, model.GmailSendLost
// after it started, when nothing of it can still go: its draft gone from
// Gmail, it was sent; there, or never known to be made, it wasn't. When
// Google can't be asked, it stays for the next read.
func (s *Service) settleGmailSend(ctx context.Context, call gmailDraftCall) {
	d, err := gmaildraft.Open(s.deps.ConnectorKeys, call.row)
	if err != nil {
		log.From(ctx).Warn("settle an email's send", "err", err)
		return
	}
	end := gmailSendEnd{d: d, refusal: model.GmailRefusalAwayCopied}
	if call.row.GoogleID != "" {
		if _, live := call.account.Status.(model.GmailLive); !live {
			return
		}
		token, err := s.gmailToken(ctx, call.account, s.deps.Gmail.AccessToken)
		if err == nil {
			err = s.gmailDraftExists(ctx, token, call.row.GoogleID)
		}
		switch {
		case errors.Is(err, gmail.ErrNoDraft):
			end = gmailSendEnd{d: d.Sent(""), sent: true}
		case err != nil:
			log.From(ctx).Warn("Google couldn't say whether an email was sent", "draft", call.row.ID, "err", err)
			return
		default:
			end.refusal = model.GmailRefusalAway
		}
	}
	s.endGmailSend(context.WithoutCancel(ctx), call.row, end)
}

// gmailDraftExists asks, in a session of its own, whether the draft googleID
// is still in the Gmail token opens: gmail.ErrNoDraft when it isn't.
func (s *Service) gmailDraftExists(ctx context.Context, token, googleID string) error {
	drafts, err := s.deps.Gmail.Drafts(ctx, token)
	if err != nil {
		return err
	}
	defer drafts.Close()
	return drafts.Exists(ctx, googleID)
}

// gmailToken is a fresh access token of a's, which is live, as exchange gives
// it for a's refresh token. One Google refuses for good ends the sign-in, and
// one that may only read ends its sending.
func (s *Service) gmailToken(ctx context.Context, a *model.GmailAccount, exchange func(ctx context.Context, refreshToken string) (string, error)) (string, error) {
	live, ok := a.Status.(model.GmailLive)
	if !ok {
		return "", gmail.Error{Kind: gmail.KindGrantEnded}
	}
	refresh, err := s.deps.ConnectorKeys.Open(live.Sealed, live.KeyID, model.GmailTokenContext(a.ID))
	if err != nil {
		return "", err
	}
	token, err := exchange(ctx, string(refresh))
	var ended error
	switch {
	case gmail.IsKind(err, gmail.KindGrantEnded):
		ended = s.deps.DB.EndFoundryGmailAccount(ctx, a)
	case errors.Is(err, gmail.ErrReadsOnly):
		ended = s.deps.DB.EndFoundryGmailSending(ctx, a)
	}
	if ended != nil && !errors.Is(ended, foundrystore.ErrNotFound) {
		log.From(ctx).Warn("record what a Gmail sign-in may no longer do", "workspace_id", a.WorkspaceID, "err", ended)
	}
	return token, err
}
