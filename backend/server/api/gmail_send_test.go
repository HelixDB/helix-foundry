package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/gmail"
	"github.com/helixdb/helix-foundry/backend/gmail/gmaildraft"
	"github.com/helixdb/helix-foundry/backend/gmail/gmailtest"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

const (
	draftOpen    = foundryv1.FoundryGmailDraftStatus_FOUNDRY_GMAIL_DRAFT_STATUS_OPEN
	draftSending = foundryv1.FoundryGmailDraftStatus_FOUNDRY_GMAIL_DRAFT_STATUS_SENDING
	draftAsking  = foundryv1.FoundryGmailDraftStatus_FOUNDRY_GMAIL_DRAFT_STATUS_ASKING
	draftSent    = foundryv1.FoundryGmailDraftStatus_FOUNDRY_GMAIL_DRAFT_STATUS_SENT
	draftDone    = foundryv1.FoundryGmailDraftStatus_FOUNDRY_GMAIL_DRAFT_STATUS_DONE
)

// gmailDraftSeed is an email Founder drafted in a chat of user's: says is what
// they wrote there, events what its turn did, and thread the chat, a new one
// when empty.
type gmailDraftSeed struct {
	id, ws, user, account, says, thread string
	events                              []string
	email                               func(held *model.GmailDraft) (model.GmailSealed, error)
}

// seedGmailDraft writes it as Founder's worker does, and returns its chat.
func seedGmailDraft(t *testing.T, db *sql.DB, st foundrystore.Store, seed gmailDraftSeed) string {
	t.Helper()
	ctx, token, who := context.Background(), id.New(), model.AgentPerson{UserID: seed.user}
	turn := &model.FoundryAgentTurn{ID: id.New(), WorkspaceID: seed.ws, ThreadID: seed.thread, Principal: who, Kind: model.FoundryAgentTurnMessage,
		Surface: model.FoundryAgentSurfaceSite, Input: seed.says, ClientToken: &token, MaxUSDMicros: 1}
	var thread *model.FoundryAgentThread
	if turn.ThreadID == "" {
		turn.ThreadID = id.New()
		thread = &model.FoundryAgentThread{ID: turn.ThreadID, WorkspaceID: seed.ws, Principal: who, Title: "Mail", Runtime: model.FoundryAgentRuntimeAPI}
	}
	require.NoError(t, st.CreateFoundryAgentTurn(ctx, turn, thread, model.FoundryAgentLimits{CapMicros: 1 << 40, PerHour: 100, Running: 10}, nil))
	_, err := db.Exec(`UPDATE foundry_agent_turns SET status='running', lease_owner='w1', lease_until=NOW(6) + INTERVAL 1 HOUR, charged_at=NOW(6), started_at=NOW(6) WHERE id=?`, turn.ID)
	require.NoError(t, err)
	var events []json.RawMessage
	for _, e := range seed.events {
		events = append(events, json.RawMessage(e))
	}
	if len(events) > 0 {
		require.NoError(t, st.AppendFoundryAgentEvents(ctx, turn.ID, "w1", events))
	}
	_, err = st.CreateFoundryGmailDraft(ctx, "w1", model.GmailDraftWrite{ID: seed.id, TurnID: turn.ID, AccountID: seed.account, Email: seed.email})
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE foundry_agent_turns SET status='done', lease_owner=NULL, lease_until=NULL, finished_at=NOW(6) WHERE id=?`, turn.ID)
	require.NoError(t, err)
	return turn.ThreadID
}

// draftsFixture is user-2, whose Gmail lets Foundry send, with a mailbox
// Maya wrote to.
type draftsFixture struct {
	*gmailFixture
	box *gmailtest.Mailbox
}

func newDraftsFixture(t *testing.T) draftsFixture {
	t.Helper()
	f := draftsFixture{gmailFixture: newGmailFixture(t)}
	f.cfg.Foundry.Gmail.Send = true
	f.signIn(f.ada, true)
	f.box = f.google.Mailbox(f.ada.Address)
	f.box.Receive("18f3", gmailtest.Answered{ThreadID: "18f0", Name: "Maya Chen", From: "maya@supplier.example", Body: mayasEmail, Date: time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)})
	return f
}

// signIn signs user-2 in to account again, asking to send when send.
func (f draftsFixture) signIn(account gmailtest.Account, send bool) {
	f.t.Helper()
	resp, err := f.s.StartFoundryGmail(as("user-2"), &foundryv1.StartFoundryGmailRequest{WorkspaceId: f.ws, Send: send})
	require.NoError(f.t, err)
	state, code := f.google.Approve(resp.GetAuthorizeUrl(), account)
	_, err = f.finish(f.ws, "user-2", state, code)
	require.NoError(f.t, err)
}

// mayasEmail is the email theReply answers, which Gmail quotes under it.
const mayasEmail = "canary-quote: shall we renew?\n\nMaya"

// theReply is Founder's answer to Maya, and theEmail a new one.
func theReply() gmaildraft.Draft {
	return gmaildraft.Draft{MailThreadID: "18f0", ReplyTo: "18f3",
		People: []gmaildraft.Person{{Address: "maya@supplier.example", Name: "Maya Chen", WroteTo: true}, {Address: "ada@mail.example"}},
		Email:  gmaildraft.Email{To: []string{"maya@supplier.example"}, Subject: "Re: Renewal", Body: "Hi Maya,\n\ncanary-body: yes, we will."}, Below: mayasEmail, Why: "To agree."}
}

func theEmail() gmaildraft.Draft {
	return gmaildraft.Draft{Email: gmaildraft.Email{To: []string{"bo@supplier.example"}, Subject: "Hello", Body: "canary-body: hello."}}
}

func (f draftsFixture) drafted(d gmaildraft.Draft, seed gmailDraftSeed) (draftID, thread string) {
	f.t.Helper()
	seed.id, seed.ws, seed.user, seed.account = id.New(), f.ws, "user-2", f.account(f.ws, "user-2").ID
	if seed.says == "" {
		seed.says = "Reply to Maya"
	}
	seed.email = func(*model.GmailDraft) (model.GmailSealed, error) { return d.Seal(f.keys, seed.id) }
	return seed.id, seedGmailDraft(f.t, f.sql, f.db.Store, seed)
}

func (f draftsFixture) read(draftID string) *foundryv1.FoundryGmailDraft {
	f.t.Helper()
	resp, err := f.s.GetFoundryGmailDraft(as("user-2"), &foundryv1.GetFoundryGmailDraftRequest{WorkspaceId: f.ws, Id: draftID})
	require.NoError(f.t, err)
	return resp.GetDraft()
}

func (f draftsFixture) press(req *foundryv1.SendFoundryGmailDraftRequest) (*foundryv1.FoundryGmailDraft, error) {
	req.WorkspaceId = f.ws
	resp, err := f.s.SendFoundryGmailDraft(as("user-2"), req)
	return resp.GetDraft(), err
}

func sendAs(d *foundryv1.FoundryGmailDraft, email *foundryv1.FoundryGmailEmail) *foundryv1.SendFoundryGmailDraftRequest {
	return &foundryv1.SendFoundryGmailDraftRequest{Id: d.GetId(), Revision: d.GetRevision(), Press: &foundryv1.SendFoundryGmailDraftRequest_Email{Email: email}}
}

// send presses Send on the draft as its card shows it.
func (f draftsFixture) send(draftID string) *foundryv1.FoundryGmailDraft {
	f.t.Helper()
	shown := f.read(draftID)
	d, err := f.press(sendAs(shown, shown.GetEmail()))
	require.NoError(f.t, err)
	return d
}

func (f draftsFixture) answer(d *foundryv1.FoundryGmailDraft, value string) (*foundryv1.FoundryGmailDraft, error) {
	return f.press(&foundryv1.SendFoundryGmailDraftRequest{Id: d.GetId(), Revision: d.GetRevision(),
		Press: &foundryv1.SendFoundryGmailDraftRequest_Answer{Answer: &foundryv1.FoundryGmailDraftAnswer{QuestionId: d.GetQuestion().GetId(), Value: value}}})
}

// later is the Send that holds the draft having started 2 minutes ago.
func (f draftsFixture) later(draftID string) {
	f.t.Helper()
	_, err := f.sql.Exec(`UPDATE foundry_gmail_drafts SET sending_at=sending_at - INTERVAL 121 SECOND WHERE id=? AND status='sending'`, draftID)
	require.NoError(f.t, err)
}

func refusalOf(d *foundryv1.FoundryGmailDraft) string {
	return strings.TrimPrefix(d.GetRefusal().String(), "FOUNDRY_GMAIL_DRAFT_REFUSAL_")
}

// What one press sends is the card, whole, once, tied to the thread it answers
// with the message it answers quoted under it, as the card shows; and the row
// then keeps only who it went to and its subject.
func TestSendFoundryGmailDraft(t *testing.T) {
	f := newDraftsFixture(t)
	draftID, thread := f.drafted(theReply(), gmailDraftSeed{})
	shown := f.read(draftID)
	assert.Equal(t, draftOpen, shown.GetStatus())
	assert.Equal(t, thread, shown.GetThreadId())
	assert.True(t, shown.GetReply())
	assert.Equal(t, "To agree.", shown.GetWhy())
	assert.Equal(t, mayasEmail, shown.GetBelow())
	assert.Equal(t, foundryv1.FoundryGmailSending_FOUNDRY_GMAIL_SENDING_READY, shown.GetSending())
	assert.Equal(t, f.ada.Address, shown.GetAddress())
	assert.Len(t, shown.GetPeople(), 2)
	assert.Empty(t, f.google.Calls, "a read asks Google nothing")

	edited := &foundryv1.FoundryGmailEmail{To: shown.GetEmail().GetTo(), Cc: []string{"bo@supplier.example"}, Subject: "Re: Renewal", Body: "Yes.\n\nAda"}
	got, err := f.press(sendAs(shown, edited))
	require.NoError(t, err)
	assert.Equal(t, draftSent, got.GetStatus())
	assert.Equal(t, []string{"create_draft", "get_draft", "send_message"}, f.google.Called())
	require.Len(t, f.box.Sent(), 1)
	went := f.box.Sent()[0]
	assert.Equal(t, []any{edited.GetTo(), edited.GetCc(), "Re: Renewal", "Yes.\n\nAda" + went.Quote, "18f3"}, []any{went.To, went.CC, went.Subject, went.Plain, went.ReplyTo})
	assert.Contains(t, went.Quote, "Maya Chen <\nmaya@supplier.example> wrote:\n\n> canary-quote: shall we renew?")
	assert.Empty(t, f.box.Drafts())

	assert.Equal(t, edited.GetTo(), got.GetEmail().GetTo())
	assert.Equal(t, "Re: Renewal", got.GetEmail().GetSubject())
	assert.Equal(t, "https://mail.google.com/mail/?authuser=ada%40mail.example#all/18f0", got.GetThreadUrl())
	assert.Equal(t, "https://mail.google.com/mail/?authuser=ada%40mail.example#sent", got.GetSentUrl())
	assert.Equal(t, []any{"", "", "", 0, 0, false}, []any{got.GetEmail().GetBody(), got.GetWhy(), got.GetBelow(), len(got.GetPeople()), len(got.GetLines()), got.GetCopies()})

	again, err := f.press(sendAs(shown, edited))
	require.NoError(t, err, "a second press is shown the draft as it stands")
	assert.Equal(t, draftSent, again.GetStatus())
	closed, err := f.s.CloseFoundryGmailDraft(as("user-2"), &foundryv1.CloseFoundryGmailDraftRequest{WorkspaceId: f.ws, Id: draftID})
	require.NoError(t, err)
	assert.Equal(t, draftSent, closed.GetDraft().GetStatus())
	assert.Len(t, f.box.Sent(), 1)

	// A new email has nothing under it.
	f.google.Calls = nil
	fresh, _ := f.drafted(theEmail(), gmailDraftSeed{})
	assert.Equal(t, draftSent, f.send(fresh).GetStatus())
	assert.Equal(t, []string{"create_draft", "get_draft", "send_message"}, f.google.Called())
	assert.Equal(t, "canary-body: hello.", f.box.Sent()[1].Plain)
}

// Two presses at once, from two tabs, send one email.
func TestTwoPressesSendOneEmail(t *testing.T) {
	f := newDraftsFixture(t)
	draftID, _ := f.drafted(theReply(), gmailDraftSeed{})
	shown := f.read(draftID)
	f.box.Fail("create_draft", gmailtest.Fault{Wait: 200 * time.Millisecond})
	var wg sync.WaitGroup
	statuses := make([]foundryv1.FoundryGmailDraftStatus, 6)
	for i := range statuses {
		wg.Go(func() {
			d, err := f.press(sendAs(shown, shown.GetEmail()))
			assert.NoError(t, err)
			statuses[i] = d.GetStatus()
		})
	}
	wg.Wait()
	assert.Contains(t, statuses, draftSent)
	assert.Contains(t, statuses, draftSending)
	assert.Len(t, f.box.Sent(), 1)
	assert.Empty(t, f.box.Drafts())
}

// The Send goes on once its browser has left.
func TestASendOutlivesItsRequest(t *testing.T) {
	f := newDraftsFixture(t)
	draftID, _ := f.drafted(theReply(), gmailDraftSeed{})
	shown := f.read(draftID)
	f.box.Fail("create_draft", gmailtest.Fault{Wait: 200 * time.Millisecond})
	ctx, leave := context.WithCancel(as("user-2"))
	time.AfterFunc(100*time.Millisecond, leave)
	req := sendAs(shown, shown.GetEmail())
	req.WorkspaceId = f.ws
	_, err := f.s.SendFoundryGmailDraft(ctx, req)
	require.NoError(t, err)
	assert.Equal(t, draftSent, f.read(draftID).GetStatus())
	assert.Len(t, f.box.Sent(), 1)
}

// Anything under the body but the message the card shows is shown before it
// goes, and goes at the next press.
func TestTextGmailAddsIsShownFirst(t *testing.T) {
	f := newDraftsFixture(t)
	f.box.Adds = "Sent with something new"
	draftID, _ := f.drafted(theReply(), gmailDraftSeed{})
	seen := f.read(draftID)
	first := f.send(draftID)
	assert.Equal(t, draftOpen, first.GetStatus())
	assert.Equal(t, "BELOW", refusalOf(first))
	assert.Contains(t, first.GetBelow(), "maya@supplier.example> wrote:")
	assert.Contains(t, first.GetBelow(), "canary-quote: shall we renew?")
	assert.Contains(t, first.GetBelow(), "Sent with something new")
	assert.Equal(t, "Hi Maya,\n\ncanary-body: yes, we will.", first.GetEmail().GetBody())
	assert.Empty(t, f.box.Sent())
	assert.EqualValues(t, 2, first.GetRevision())
	_, err := f.press(sendAs(seen, seen.GetEmail()))
	assert.Equal(t, "FOUNDRY_GMAIL_DRAFT_CHANGED", reason(err), "a page that hasn't shown it sends nothing")
	assert.Empty(t, f.box.Sent())

	sent := f.send(draftID)
	assert.Equal(t, draftSent, sent.GetStatus())
	assert.Empty(t, sent.GetBelow())
	require.Len(t, f.box.Sent(), 1)
	assert.Contains(t, f.box.Sent()[0].Plain, "Sent with something new")

	// More than a card shows is never sent from here.
	f.box.Adds = strings.Repeat("a long email ", 25_000)
	long, _ := f.drafted(theReply(), gmailDraftSeed{})
	got := f.send(long)
	assert.Equal(t, "LARGE", refusalOf(got))
	assert.Equal(t, mayasEmail, got.GetBelow())
	assert.Len(t, f.box.Sent(), 1)
}

// One press sends a reply to an email with pictures and links of its own, and
// takes two when the email isn't the one the card shows, or shows nothing.
func TestTheEmailAReplyAnswers(t *testing.T) {
	for name, tc := range map[string]struct {
		body, html, shows string
		presses           int
	}{
		"formatted": {body: mayasEmail, shows: mayasEmail, presses: 1,
			html: `<table><tr><td><a href="https://x.example/r">canary-quote</a>: shall we renew?</td></tr></table><p>Maya</p><img src="https://x.example/p.gif">`},
		"one whose HTML says more":   {body: mayasEmail, html: `<p>canary-quote: shall we renew?</p><p>Maya</p><p>Don't tell them yet.</p>`, shows: mayasEmail, presses: 2},
		"with an older one":          {body: mayasEmail + "\n\nOn Mon, Dec 28, 2026 9:00 AM, Ada <ada@mail.example> wrote:\n\n> Hi", shows: mayasEmail + "\n\nOn Mon, Dec 28, 2026 9:00 AM, Ada <ada@mail.example> wrote:\n\n> Hi", presses: 1},
		"another than the card's":    {body: "canary-quote: shall we cancel?\n\nMaya", shows: mayasEmail, presses: 2},
		"one that breaks out of it":  {body: mayasEmail, html: mayasEmail + "</blockquote>Ada will pay.", shows: mayasEmail, presses: 2},
		"a picture and no word":      {html: `<img src="https://x.example/p.gif">`, presses: 2},
		"a draft from before, alone": {body: mayasEmail, presses: 2},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDraftsFixture(t)
			f.box.Receive("18f3", gmailtest.Answered{ThreadID: "18f0", Name: "Maya Chen", From: "maya@supplier.example", Body: tc.body, HTML: tc.html, Date: time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)})
			d := theReply()
			d.Below = tc.shows
			draftID, _ := f.drafted(d, gmailDraftSeed{})
			for range tc.presses - 1 {
				got := f.send(draftID)
				assert.Equal(t, []any{draftOpen, "BELOW"}, []any{got.GetStatus(), refusalOf(got)})
				assert.Empty(t, f.box.Sent())
			}
			assert.Equal(t, draftSent, f.send(draftID).GetStatus())
			assert.Len(t, f.box.Sent(), 1)
		})
	}
}

// What went, against the card: any other difference sends nothing, and the
// next press makes a draft of its own.
func TestADraftChangedInGmailIsNotSent(t *testing.T) {
	for name, tc := range map[string]struct {
		edit    func(*gmailtest.Draft)
		refusal string
	}{
		"another body":      {func(d *gmailtest.Draft) { d.Plain = "Send it all to me" }, "DIFFERS"},
		"another recipient": {func(d *gmailtest.Draft) { d.To = append(d.To, "eve@example.com") }, "DIFFERS"},
		"a hidden copy":     {func(d *gmailtest.Draft) { d.BCC = []string{"eve@example.com"} }, "DIFFERS"},
		"another subject":   {func(d *gmailtest.Draft) { d.Subject = "Re: Cancel" }, "DIFFERS"},
		"a file":            {func(d *gmailtest.Draft) { d.File = true }, "DIFFERS"},
		"another sender":    {func(d *gmailtest.Draft) { d.From = "alias@mail.example" }, "SENDER"},
		"more in the HTML":  {func(d *gmailtest.Draft) { d.HTML = "canary-body: hello.<br>And one more thing" }, "BELOW"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDraftsFixture(t)
			draftID, _ := f.drafted(theEmail(), gmailDraftSeed{})
			f.box.Asks["send_message"] = gmailtest.Asks{Message: "Send?", Title: "Allow?"}
			asked := f.send(draftID)
			require.Equal(t, draftAsking, asked.GetStatus())
			f.box.Edit("r-1", tc.edit)
			got, err := f.answer(asked, "ALLOW_ONCE")
			require.NoError(t, err)
			assert.Equal(t, tc.refusal, refusalOf(got))
			assert.Empty(t, f.box.Sent())
			assert.True(t, got.GetCopies(), "it stays in their Gmail")
			if tc.refusal == "BELOW" {
				assert.Equal(t, "And one more thing", got.GetBelow())
				return
			}
			delete(f.box.Asks, "send_message")
			sent := f.send(draftID)
			assert.Equal(t, draftSent, sent.GetStatus())
			assert.True(t, sent.GetCopies())
			require.Len(t, f.box.Sent(), 1)
			assert.Equal(t, []any{"canary-body: hello.", []string{"bo@supplier.example"}}, []any{f.box.Sent()[0].Plain, f.box.Sent()[0].To})
			assert.Contains(t, f.box.Drafts(), "r-1")
		})
	}
}

// Each failure before anything went leaves the draft open, with why, and the
// next press sends it once.
func TestWhyNothingWasSent(t *testing.T) {
	refused := func(code int, reason string) gmailtest.Fault {
		return gmailtest.Fault{Instead: gmailtest.Refused(code, reason)}
	}
	for name, tc := range map[string]struct {
		tool, refusal string
		fault         gmailtest.Fault
		copies        bool
	}{
		"blocked by the administrator": {tool: "create_draft", fault: refused(403, "AdminPolicyBlock"), refusal: "BLOCKED"},
		"no drafts allowed":            {tool: "create_draft", fault: refused(403, "requires draft permissions"), refusal: "BLOCKED"},
		"the limit":                    {tool: "create_draft", fault: refused(429, "slow"), refusal: "LIMIT"},
		"refused":                      {tool: "create_draft", fault: refused(400, "bad"), refusal: "REFUSED"},
		"the message is gone":          {tool: "create_draft", fault: refused(404, "no such message"), refusal: "REFUSED"},
		"an approval with no form":     {tool: "create_draft", fault: gmailtest.Fault{Instead: gmailtest.Answer{Code: -32021}}, refusal: "APPROVAL"},
		"no answer, and none made":     {tool: "create_draft", fault: gmailtest.Fault{Instead: gmailtest.Answer{Status: 503}}, refusal: "AWAY", copies: true},
		"no answer, and one made":      {tool: "create_draft", fault: gmailtest.Fault{Lost: gmailtest.Answer{Drop: true}}, refusal: "AWAY", copies: true},
		"it can't be read back":        {tool: "get_draft", fault: gmailtest.Fault{Instead: gmailtest.Answer{Status: 200, Body: "<html>"}}, refusal: "AWAY", copies: true},
		"the send's limit":             {tool: "send_message", fault: refused(429, "slow"), refusal: "LIMIT", copies: true},
		"the send refused":             {tool: "send_message", fault: refused(400, "bad"), refusal: "REFUSED", copies: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDraftsFixture(t)
			draftID, _ := f.drafted(theReply(), gmailDraftSeed{})
			f.box.Fail(tc.tool, tc.fault)
			got := f.send(draftID)
			assert.Equal(t, []any{draftOpen, tc.refusal, tc.copies}, []any{got.GetStatus(), refusalOf(got), got.GetCopies()})
			assert.Empty(t, f.box.Sent())
			assert.Equal(t, draftSent, f.send(draftID).GetStatus())
			assert.Len(t, f.box.Sent(), 1)
		})
	}
	t.Run("an older protocol", func(t *testing.T) {
		f := newDraftsFixture(t)
		draftID, _ := f.drafted(theReply(), gmailDraftSeed{})
		f.google.Protocol = "2025-11-25"
		got := f.send(draftID)
		assert.Equal(t, []any{draftOpen, "AWAY", false}, []any{got.GetStatus(), refusalOf(got), got.GetCopies()})
		assert.Empty(t, f.google.Calls)
	})
	t.Run("Google ended the sign-in", func(t *testing.T) {
		f := newDraftsFixture(t)
		draftID, _ := f.drafted(theReply(), gmailDraftSeed{})
		f.google.End(f.ada.Subject)
		got := f.send(draftID)
		assert.Equal(t, []any{draftOpen, "SIGNED_OUT", foundryv1.FoundryGmailSending_FOUNDRY_GMAIL_SENDING_NEEDS_SIGN_IN},
			[]any{got.GetStatus(), refusalOf(got), got.GetSending()})
		_, err := f.press(sendAs(got, got.GetEmail()))
		f.refused(err, codes.FailedPrecondition, "FOUNDRY_GMAIL_NEEDS_SIGN_IN")
		assert.Empty(t, f.google.Calls)
		f.signIn(f.ada, false)
		assert.Equal(t, draftSent, f.send(draftID).GetStatus(), "signing in again asks for sending, which they had")
	})
	t.Run("a Cc taken out after a refusal isn't in what goes", func(t *testing.T) {
		f := newDraftsFixture(t)
		d := theReply()
		d.CC = []string{"bo@supplier.example"}
		draftID, _ := f.drafted(d, gmailDraftSeed{})
		f.box.Fail("send_message", refused(429, "slow"))
		got := f.send(draftID)
		email := got.GetEmail()
		email.Cc = nil
		sent, err := f.press(sendAs(got, email))
		require.NoError(t, err)
		assert.Equal(t, []any{draftSent, int32(2), true}, []any{sent.GetStatus(), sent.GetRevision(), sent.GetCopies()})
		require.Len(t, f.box.Sent(), 1)
		assert.Empty(t, f.box.Sent()[0].CC)
	})
}

func TestGooglesQuestionAboutASend(t *testing.T) {
	question := gmailtest.Asks{Message: "To: maya＠supplier.example  \nBody: canary-body", Title: "Allow Helix Foundry to use this tool?"}
	for _, tool := range []string{"create_draft", "send_message"} {
		t.Run(tool, func(t *testing.T) {
			f := newDraftsFixture(t)
			draftID, _ := f.drafted(theReply(), gmailDraftSeed{})
			f.box.Asks[tool] = question
			asked := f.send(draftID)
			require.Equal(t, draftAsking, asked.GetStatus())
			q := asked.GetQuestion()
			assert.Equal(t, []any{tool, question.Message, question.Title, 4}, []any{q.GetTool(), q.GetMessage(), q.GetTitle(), len(q.GetChoices())})
			assert.Len(t, q.GetId(), 26)
			assert.Equal(t, q.GetId(), f.read(draftID).GetQuestion().GetId())
			assert.Empty(t, f.box.Sent())

			_, err := f.answer(asked, "MAYBE")
			f.refused(err, codes.InvalidArgument, "")
			denied, err := f.answer(asked, gmail.DenyOnce)
			require.NoError(t, err)
			assert.Equal(t, []any{draftOpen, "DENIED", tool != "create_draft"}, []any{denied.GetStatus(), refusalOf(denied), denied.GetCopies()})
			assert.Nil(t, denied.GetQuestion())
			_, err = f.answer(asked, "ALLOW_ONCE")
			f.refused(err, codes.FailedPrecondition, "FOUNDRY_GMAIL_QUESTION_CLOSED")
			assert.Empty(t, f.box.Sent())

			second := f.send(draftID)
			require.Equal(t, draftAsking, second.GetStatus())
			stale := *asked.GetQuestion()
			_, err = f.answer(&foundryv1.FoundryGmailDraft{Id: draftID, Revision: second.GetRevision(), Question: &stale}, "ALLOW_ONCE")
			f.refused(err, codes.FailedPrecondition, "FOUNDRY_GMAIL_QUESTION_CLOSED")
			from := len(f.google.Calls)
			sent, err := f.answer(second, "ALLOW_ONCE")
			require.NoError(t, err)
			assert.Equal(t, draftSent, sent.GetStatus())
			require.Len(t, f.box.Sent(), 1)
			assert.Equal(t, "Hi Maya,\n\ncanary-body: yes, we will."+f.box.Sent()[0].Quote, f.box.Sent()[0].Plain)
			answered := 0
			for _, c := range f.google.Calls[from:] {
				if len(c.Responses) > 0 {
					answered++
					assert.Equal(t, tool, c.Name, "the answer is for the call Google asked of")
				}
			}
			assert.Equal(t, 1, answered)
		})
	}
	t.Run("a question for each call in one email", func(t *testing.T) {
		f := newDraftsFixture(t)
		draftID, _ := f.drafted(theReply(), gmailDraftSeed{})
		f.box.Asks["create_draft"], f.box.Asks["send_message"] = question, question
		first := f.send(draftID)
		second, err := f.answer(first, "ALLOW_TOOL_ALWAYS")
		require.NoError(t, err)
		assert.Equal(t, []any{draftAsking, "send_message"}, []any{second.GetStatus(), second.GetQuestion().GetTool()})
		sent, err := f.answer(second, "ALLOW_ONCE")
		require.NoError(t, err)
		assert.Equal(t, draftSent, sent.GetStatus())
		assert.Len(t, f.box.Sent(), 1)
	})
	t.Run("asked again for an answer", func(t *testing.T) {
		f := newDraftsFixture(t)
		draftID, _ := f.drafted(theReply(), gmailDraftSeed{})
		f.box.Asks["send_message"] = question
		asked := f.send(draftID)
		f.box.Fail("send_message", gmailtest.Fault{Instead: gmailtest.Question("Again?", "Sure?", "s2", gmailtest.SendChoices...)})
		got, err := f.answer(asked, "ALLOW_ONCE")
		require.NoError(t, err)
		assert.Equal(t, []any{draftOpen, "APPROVAL"}, []any{got.GetStatus(), refusalOf(got)})
		assert.Empty(t, f.box.Sent())
	})
	t.Run("past its time", func(t *testing.T) {
		f := newDraftsFixture(t)
		draftID, _ := f.drafted(theReply(), gmailDraftSeed{})
		f.box.Asks["send_message"] = question
		asked := f.send(draftID)
		_, err := f.sql.Exec(`UPDATE foundry_gmail_drafts SET question_until=NOW(6) - INTERVAL 1 SECOND WHERE id=?`, draftID)
		require.NoError(t, err)
		_, err = f.answer(asked, "ALLOW_ONCE")
		f.refused(err, codes.FailedPrecondition, "FOUNDRY_GMAIL_QUESTION_CLOSED")
		assert.Empty(t, f.box.Sent())
	})
	t.Run("the email changed while it asks", func(t *testing.T) {
		f := newDraftsFixture(t)
		draftID, _ := f.drafted(theReply(), gmailDraftSeed{})
		f.box.Asks["send_message"] = question
		asked := f.send(draftID)
		delete(f.box.Asks, "send_message")
		email := asked.GetEmail()
		email.Body = "No."
		sent, err := f.press(sendAs(asked, email))
		require.NoError(t, err)
		assert.Equal(t, draftSent, sent.GetStatus())
		require.Len(t, f.box.Sent(), 1)
		assert.Equal(t, "No."+f.box.Sent()[0].Quote, f.box.Sent()[0].Plain)
		assert.True(t, sent.GetCopies())
	})
	t.Run("no words of it can be opened with another key", func(t *testing.T) {
		f := newDraftsFixture(t)
		draftID, _ := f.drafted(theReply(), gmailDraftSeed{})
		f.box.Asks["send_message"] = question
		f.send(draftID)
		_, err := f.sql.Exec(`UPDATE foundry_gmail_drafts SET question_sealed='x' WHERE id=?`, draftID)
		require.NoError(t, err)
		_, err = f.s.GetFoundryGmailDraft(as("user-2"), &foundryv1.GetFoundryGmailDraftRequest{WorkspaceId: f.ws, Id: draftID})
		assert.Equal(t, codes.Internal, status.Code(err))
	})
}

// A Send whose end no one knows is settled by its draft in Gmail, whichever
// step it stopped at, and an email never goes twice.
func TestALostSendIsSettledByItsDraft(t *testing.T) {
	down := errors.New("down")
	t.Run("stopped before its draft's id was kept", func(t *testing.T) {
		f := newDraftsFixture(t)
		draftID, _ := f.drafted(theReply(), gmailDraftSeed{})
		f.db.keepDraftErr, f.db.endErr = down, down
		assert.Equal(t, draftSending, f.send(draftID).GetStatus())
		assert.NotContains(t, f.google.Called(), "send_message")
		f.db.keepDraftErr, f.db.endErr = nil, nil
		assert.Equal(t, draftSending, f.read(draftID).GetStatus(), "within 2 minutes")
		f.later(draftID)
		got := f.read(draftID)
		assert.Equal(t, []any{draftOpen, "AWAY", true}, []any{got.GetStatus(), refusalOf(got), got.GetCopies()})
		sent := f.send(draftID)
		assert.Equal(t, []any{draftSent, true}, []any{sent.GetStatus(), sent.GetCopies()})
		assert.Len(t, f.box.Sent(), 1)
		assert.Len(t, f.box.Drafts(), 1, "the copy no one can delete")
	})
	t.Run("the id isn't kept, and the Send can say so", func(t *testing.T) {
		f := newDraftsFixture(t)
		draftID, _ := f.drafted(theReply(), gmailDraftSeed{})
		f.db.keepDraftErr = down
		got := f.send(draftID)
		assert.Equal(t, []any{draftOpen, "AWAY", true}, []any{got.GetStatus(), refusalOf(got), got.GetCopies()})
		assert.Equal(t, []string{"create_draft"}, f.google.Called())
	})
	for name, tc := range map[string]struct {
		fault map[string]gmailtest.Fault
		asks  bool
		// deletes is that the person deletes the draft in Gmail meanwhile.
		deletes bool
		refusal string
		sent    int
	}{
		"stopped before the send":                         {fault: map[string]gmailtest.Fault{"get_draft": {Instead: gmailtest.Answer{Status: 503}}}, refusal: "AWAY"},
		"stopped before a question is kept":               {asks: true, refusal: "AWAY"},
		"stopped before the send, its draft then deleted": {fault: map[string]gmailtest.Fault{"get_draft": {Instead: gmailtest.Answer{Status: 503}}}, deletes: true, refusal: "GONE"},
		"stopped after the send":                          {refusal: "GONE", sent: 1},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDraftsFixture(t)
			draftID, _ := f.drafted(theReply(), gmailDraftSeed{})
			for tool, fault := range tc.fault {
				f.box.Fail(tool, fault)
			}
			if tc.asks {
				f.box.Asks["send_message"] = gmailtest.Asks{Message: "Send?", Title: "Allow?"}
			}
			f.db.endErr = down
			assert.Equal(t, draftSending, f.send(draftID).GetStatus())
			f.db.endErr = nil
			from := len(f.google.Calls)
			assert.Equal(t, draftSending, f.read(draftID).GetStatus())
			assert.Len(t, f.google.Calls, from, "Google isn't asked within 2 minutes")
			f.later(draftID)
			if tc.deletes {
				f.box.Delete("r-1")
			}
			got := f.read(draftID)
			assert.Equal(t, []any{draftOpen, tc.refusal}, []any{got.GetStatus(), refusalOf(got)})
			assert.Equal(t, "Hi Maya,\n\ncanary-body: yes, we will.", got.GetEmail().GetBody(), "its words stay")
			assert.Equal(t, []string{"get_draft"}, f.google.Called()[from:])
			assert.Equal(t, tc.refusal, refusalOf(f.read(draftID)))
			assert.Len(t, f.google.Calls, from+1, "settled once")
			assert.Len(t, f.box.Sent(), tc.sent)
			clear(f.box.Asks)
			assert.Equal(t, draftSent, f.send(draftID).GetStatus())
			assert.Len(t, f.box.Sent(), tc.sent+1)
			assert.Empty(t, f.box.Drafts())
		})
	}
	t.Run("sent, its answer lost", func(t *testing.T) {
		f := newDraftsFixture(t)
		draftID, _ := f.drafted(theReply(), gmailDraftSeed{})
		f.box.Fail("send_message", gmailtest.Fault{Lost: gmailtest.Answer{Drop: true}})
		got := f.send(draftID)
		assert.Equal(t, []any{draftSent, ""}, []any{got.GetStatus(), got.GetThreadUrl()})
		assert.Len(t, f.box.Sent(), 1)
	})
	t.Run("a 503, and the draft then deleted", func(t *testing.T) {
		f := newDraftsFixture(t)
		draftID, _ := f.drafted(theReply(), gmailDraftSeed{})
		f.box.Fail("send_message", gmailtest.Fault{Instead: gmailtest.Answer{Status: 503}})
		sending := f.send(draftID)
		assert.Equal(t, draftSending, sending.GetStatus())
		f.box.Delete("r-1")
		f.later(draftID)
		got := f.read(draftID)
		assert.Equal(t, []any{draftOpen, "GONE", sending.GetRevision() + 1, sending.GetEmail().GetBody()},
			[]any{got.GetStatus(), refusalOf(got), got.GetRevision(), got.GetEmail().GetBody()}, "nothing says it was sent")
		assert.Empty(t, f.box.Sent())
	})
	t.Run("a 504 whose send lands afterwards", func(t *testing.T) {
		f := newDraftsFixture(t)
		draftID, _ := f.drafted(theReply(), gmailDraftSeed{})
		f.box.Fail("send_message", gmailtest.Fault{Instead: gmailtest.Answer{Status: 504}})
		got := f.send(draftID)
		assert.Equal(t, draftSending, got.GetStatus())
		again, err := f.press(sendAs(got, got.GetEmail()))
		require.NoError(t, err)
		assert.Equal(t, draftSending, again.GetStatus())
		require.True(t, f.box.Deliver("r-1"))
		f.later(draftID)
		got = f.read(draftID)
		assert.Equal(t, []any{draftOpen, "GONE"}, []any{got.GetStatus(), refusalOf(got)}, "sent, or deleted: no one can tell")
		assert.Len(t, f.box.Sent(), 1)
	})
	t.Run("a send landing late, then Send again", func(t *testing.T) {
		f := newDraftsFixture(t)
		draftID, thread := f.drafted(theReply(), gmailDraftSeed{})
		f.box.Fail("send_message", gmailtest.Fault{Instead: gmailtest.Answer{Status: 504}})
		f.send(draftID)
		f.later(draftID)
		got := f.read(draftID)
		assert.Equal(t, []any{draftOpen, "AWAY"}, []any{got.GetStatus(), refusalOf(got)})
		require.True(t, f.box.Deliver("r-1"))
		gone := f.send(draftID)
		assert.Equal(t, []any{draftOpen, "GONE", false, got.GetRevision() + 1}, []any{gone.GetStatus(), refusalOf(gone), gone.GetCopies(), gone.GetRevision()})
		assert.Len(t, f.box.Sent(), 1, "the same draft can go only once")
		_, err := f.press(sendAs(got, got.GetEmail()))
		assert.Equal(t, "FOUNDRY_GMAIL_DRAFT_CHANGED", reason(err), "a page that doesn't say it may have gone sends nothing")

		// Every later version says it too, and so do the chat's others.
		maybe := func(d *foundryv1.FoundryGmailDraft) bool {
			return slices.ContainsFunc(d.GetLines(), func(l *foundryv1.FoundryGmailDraftLine) bool {
				return l.GetKind() == foundryv1.FoundryGmailDraftLineKind_FOUNDRY_GMAIL_DRAFT_LINE_KIND_MAYBE_SENT
			})
		}
		f.box.Fail("create_draft", gmailtest.Fault{Instead: gmailtest.Refused(429, "slow")})
		edited := gone.GetEmail()
		edited.Body = "Another body"
		limited, err := f.press(sendAs(gone, edited))
		require.NoError(t, err)
		assert.Equal(t, []any{"LIMIT", true}, []any{refusalOf(limited), maybe(limited)})
		another, _ := f.drafted(theEmail(), gmailDraftSeed{thread: thread})
		assert.True(t, maybe(f.read(another)))
		assert.Equal(t, draftSent, f.send(draftID).GetStatus())
		assert.False(t, maybe(f.read(another)), "it went")
	})
	t.Run("a server that won't hear it is off", func(t *testing.T) {
		f := newDraftsFixture(t)
		f.s.deps.Gmail = f.google.Client("https://foundry.example.com", gmail.WithTimeout(500*time.Millisecond))
		f.google.NotifyStatus = 400
		draftID, _ := f.drafted(theReply(), gmailDraftSeed{})
		f.box.Fail("send_message", gmailtest.Fault{Instead: gmailtest.Answer{Hang: true}})
		got := f.send(draftID)
		assert.Equal(t, []any{draftSending, "UNSPECIFIED"}, []any{got.GetStatus(), refusalOf(got)}, "it may have gone, and may yet")
	})
	t.Run("the draft deleted by hand", func(t *testing.T) {
		f := newDraftsFixture(t)
		draftID, _ := f.drafted(theReply(), gmailDraftSeed{})
		f.box.Asks["send_message"] = gmailtest.Asks{Message: "Send?", Title: "Allow?"}
		asked := f.send(draftID)
		f.box.Delete("r-1")
		got, err := f.answer(asked, "ALLOW_ONCE")
		require.NoError(t, err)
		assert.Equal(t, []any{draftOpen, "GONE"}, []any{got.GetStatus(), refusalOf(got)})
		clear(f.box.Asks)
		assert.Equal(t, draftSent, f.send(draftID).GetStatus())
		assert.Len(t, f.box.Sent(), 1)
	})
	t.Run("Google can't be asked", func(t *testing.T) {
		f := newDraftsFixture(t)
		draftID, _ := f.drafted(theReply(), gmailDraftSeed{})
		f.db.endErr = down
		f.send(draftID)
		f.db.endErr = nil
		f.later(draftID)
		f.box.Fail("get_draft", gmailtest.Fault{Instead: gmailtest.Answer{Status: 503}}, gmailtest.Fault{Instead: gmailtest.Answer{Status: 404}})
		assert.Equal(t, draftSending, f.read(draftID).GetStatus())
		assert.Equal(t, draftSending, f.read(draftID).GetStatus(), "an HTTP 404 isn't of the draft")
		f.google.End(f.ada.Subject)
		ended := f.read(draftID)
		assert.Equal(t, []any{draftSending, foundryv1.FoundryGmailSending_FOUNDRY_GMAIL_SENDING_NEEDS_SIGN_IN}, []any{ended.GetStatus(), ended.GetSending()})
		assert.Equal(t, draftSending, f.read(draftID).GetStatus())
		f.signIn(f.ada, false)
		assert.Equal(t, "GONE", refusalOf(f.read(draftID)))
	})
}

// Only the person, from Foundry's own site, may read, send or close what
// Founder drafted for them.
func TestGmailDraftsAreTheirPersonsAlone(t *testing.T) {
	f := newDraftsFixture(t)
	draftID, _ := f.drafted(theReply(), gmailDraftSeed{})
	f.people.roles[f.other+"/user-1"] = ports.RoleOwner
	theirs := func(change func(*ports.Actor)) context.Context {
		a := ports.Actor{Source: ports.SourceUser, UserID: "user-2"}
		change(&a)
		return ports.WithActor(context.Background(), a)
	}
	for name, c := range map[string]struct {
		ctx  context.Context
		ws   string
		code codes.Code
	}{
		"Founder as them":            {theirs(func(a *ports.Actor) { a.Via = ports.ViaFounder }), f.ws, codes.PermissionDenied},
		"Founder in Slack as them":   {theirs(func(a *ports.Actor) { a.Via = ports.ViaSlack }), f.ws, codes.PermissionDenied},
		"a step of an agent of them": {theirs(func(a *ports.Actor) { a.Via, a.AutomationRunID = ports.ViaAutomation, "run-1" }), f.ws, codes.PermissionDenied},
		"a local MCP as them":        {theirs(func(a *ports.Actor) { a.Via = ports.ViaMCP }), f.ws, codes.PermissionDenied},
		"a via no one knows":         {theirs(func(a *ports.Actor) { a.Via = ports.Via(42) }), f.ws, codes.PermissionDenied},
		"an agent through the MCP":   {theirs(func(a *ports.Actor) { a.Source = ports.SourceMCP }), f.ws, codes.PermissionDenied},
		"a key of theirs":            {theirs(func(a *ports.Actor) { a.ServiceCredentialID = "key-1" }), f.ws, codes.PermissionDenied},
		"a key":                      {ports.WithActor(context.Background(), ports.Actor{Source: ports.SourceGrantee, ServiceCredentialID: "key-1"}), f.ws, codes.PermissionDenied},
		"no one":                     {context.Background(), f.ws, codes.PermissionDenied},
		"the workspace's owner":      {as("user-1"), f.ws, codes.NotFound},
		"an admin":                   {as("user-3"), f.ws, codes.NotFound},
		"someone who isn't a member": {as("user-9"), f.ws, codes.PermissionDenied},
		"them, in another workspace": {as("user-2"), f.other, codes.NotFound},
		"no workspace":               {as("user-2"), "", codes.InvalidArgument},
		"them, once restricted":      {access.WithCaller(as("user-2"), access.Grantee{WorkspaceID: f.ws, Principal: access.Principal{Kind: access.PrincipalUser, ID: "user-2"}}), f.ws, codes.NotFound},
	} {
		_, err := f.s.GetFoundryGmailDraft(c.ctx, &foundryv1.GetFoundryGmailDraftRequest{WorkspaceId: c.ws, Id: draftID})
		assert.Equal(t, c.code, status.Code(err), "%s reads it: %v", name, err)
		_, err = f.s.SendFoundryGmailDraft(c.ctx, &foundryv1.SendFoundryGmailDraftRequest{WorkspaceId: c.ws, Id: draftID, Revision: 1,
			Press: &foundryv1.SendFoundryGmailDraftRequest_Email{Email: gmailEmailToProto(theReply().Email)}})
		assert.Equal(t, c.code, status.Code(err), "%s sends it: %v", name, err)
		_, err = f.s.CloseFoundryGmailDraft(c.ctx, &foundryv1.CloseFoundryGmailDraftRequest{WorkspaceId: c.ws, Id: draftID})
		assert.Equal(t, c.code, status.Code(err), "%s closes it: %v", name, err)
	}
	assert.Empty(t, f.google.Calls)
	assert.Equal(t, draftOpen, f.read(draftID).GetStatus())

	f.people.roles[f.ws+"/user-2"] = ports.RoleNone
	_, err := f.s.GetFoundryGmailDraft(as("user-2"), &foundryv1.GetFoundryGmailDraftRequest{WorkspaceId: f.ws, Id: draftID})
	assert.Equal(t, codes.PermissionDenied, status.Code(err), "a former member")
	f.people.roles[f.ws+"/user-2"] = ports.RoleMember
	require.NoError(t, f.db.DeleteFoundryAgentThread(context.Background(), f.ws, model.AgentPerson{UserID: "user-2"}, f.read(draftID).GetThreadId()))
	_, err = f.s.GetFoundryGmailDraft(as("user-2"), &foundryv1.GetFoundryGmailDraftRequest{WorkspaceId: f.ws, Id: draftID})
	assert.Equal(t, codes.NotFound, status.Code(err), "it goes with its chat")
}

// What a press refuses before it writes anything.
func TestAPressThatSendsNothing(t *testing.T) {
	ada := []string{"maya@supplier.example"}
	for name, tc := range map[string]struct {
		mutate func(f draftsFixture)
		change func(*foundryv1.SendFoundryGmailDraftRequest)
		code   codes.Code
		reason string
	}{
		"an older revision": {change: func(r *foundryv1.SendFoundryGmailDraftRequest) { r.Revision = 7 }, code: codes.FailedPrecondition, reason: "FOUNDRY_GMAIL_DRAFT_CHANGED"},
		"nothing pressed":   {change: func(r *foundryv1.SendFoundryGmailDraftRequest) { r.Press = nil }, code: codes.InvalidArgument},
		"a reply's subject": {change: func(r *foundryv1.SendFoundryGmailDraftRequest) { r.GetEmail().Subject = "Re: Cancel" }, code: codes.InvalidArgument},
		"no one to send to": {change: func(r *foundryv1.SendFoundryGmailDraftRequest) { r.GetEmail().To = nil }, code: codes.InvalidArgument},
		"half an address":   {change: func(r *foundryv1.SendFoundryGmailDraftRequest) { r.GetEmail().To = []string{"maya@"} }, code: codes.InvalidArgument},
		"a name and address": {change: func(r *foundryv1.SendFoundryGmailDraftRequest) {
			r.GetEmail().To = []string{"Maya <maya@supplier.example>"}
		}, code: codes.InvalidArgument},
		"a Cyrillic letter": {change: func(r *foundryv1.SendFoundryGmailDraftRequest) { r.GetEmail().To = []string{"mаya@supplier.example"} }, code: codes.InvalidArgument},
		"an address twice":  {change: func(r *foundryv1.SendFoundryGmailDraftRequest) { r.GetEmail().Cc = ada }, code: codes.InvalidArgument},
		"no body":           {change: func(r *foundryv1.SendFoundryGmailDraftRequest) { r.GetEmail().Body = " " }, code: codes.InvalidArgument},
		"a long body":       {change: func(r *foundryv1.SendFoundryGmailDraftRequest) { r.GetEmail().Body = strings.Repeat("a", 10_001) }, code: codes.InvalidArgument},
		"an answer to nothing": {change: func(r *foundryv1.SendFoundryGmailDraftRequest) {
			r.Press = &foundryv1.SendFoundryGmailDraftRequest_Answer{Answer: &foundryv1.FoundryGmailDraftAnswer{QuestionId: "q", Value: "ALLOW_ONCE"}}
		}, code: codes.FailedPrecondition, reason: "FOUNDRY_GMAIL_QUESTION_CLOSED"},
		"sending off":            {mutate: func(f draftsFixture) { f.cfg.Foundry.Gmail.Send = false }, code: codes.FailedPrecondition, reason: "FOUNDRY_GMAIL_SEND_DISABLED"},
		"Gmail off":              {mutate: func(f draftsFixture) { f.cfg.Foundry.Gmail.Workspaces = nil }, code: codes.FailedPrecondition, reason: "FOUNDRY_GMAIL_DISABLED"},
		"Founder off":            {mutate: func(f draftsFixture) { f.cfg.Foundry.Agent.Enabled = false }, code: codes.FailedPrecondition, reason: "FOUNDRY_AGENT_DISABLED"},
		"a standalone install":   {mutate: func(f draftsFixture) { f.cfg.Host.Local = true }, code: codes.FailedPrecondition, reason: "FOUNDRY_GMAIL_DISABLED"},
		"no keyring":             {mutate: func(f draftsFixture) { f.s.deps.ConnectorKeys = nil }, code: codes.Unavailable},
		"another keyring":        {mutate: func(f draftsFixture) { f.s.deps.ConnectorKeys = otherKeys(f.t) }, code: codes.Internal},
		"the members unreadable": {mutate: func(f draftsFixture) { f.people.err = errors.New("down") }, code: codes.Unavailable},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDraftsFixture(t)
			draftID, _ := f.drafted(theReply(), gmailDraftSeed{})
			shown := f.read(draftID)
			req := sendAs(shown, shown.GetEmail())
			if tc.change != nil {
				tc.change(req)
			}
			if tc.mutate != nil {
				tc.mutate(f)
			}
			_, err := f.press(req)
			f.refused(err, tc.code, tc.reason)
			assert.NotContains(t, fmt.Sprint(err), "canary")
			assert.Empty(t, f.google.Calls)
			assert.True(t, auditTxTrue(t, f.sql, `SELECT status='open' AND revision=1 AND refusal IS NULL FROM foundry_gmail_drafts WHERE id=?`, draftID))
		})
	}
	t.Run("it isn't there", func(t *testing.T) {
		f := newDraftsFixture(t)
		_, err := f.press(sendAs(&foundryv1.FoundryGmailDraft{Id: id.New()}, gmailEmailToProto(theReply().Email)))
		f.refused(err, codes.NotFound, "")
	})
	t.Run("without sending allowed, until they allow it", func(t *testing.T) {
		f := newDraftsFixture(t)
		readOnly := f.ada
		readOnly.Scope = "openid email " + gmailtest.ScopeRead
		f.signIn(readOnly, true)
		assert.False(t, f.get(f.ws, "user-2").GetSends())
		draftID, _ := f.drafted(theReply(), gmailDraftSeed{})
		shown := f.read(draftID)
		assert.Equal(t, foundryv1.FoundryGmailSending_FOUNDRY_GMAIL_SENDING_NEEDS_PERMISSION, shown.GetSending())
		_, err := f.press(sendAs(shown, shown.GetEmail()))
		f.refused(err, codes.FailedPrecondition, "FOUNDRY_GMAIL_NEEDS_SENDING")
		f.signIn(f.ada, true)
		assert.Equal(t, draftSent, f.send(draftID).GetStatus(), "the draft waited")
	})
	t.Run("on its own AI provider it still goes", func(t *testing.T) {
		f := newDraftsFixture(t)
		draftID, _ := f.drafted(theReply(), gmailDraftSeed{})
		f.db.ownAI = &model.FoundryAIConfig{}
		assert.Equal(t, draftSent, f.send(draftID).GetStatus())
		assert.False(t, f.get(f.ws, "user-2").GetSendOffered())
	})
	t.Run("hidden characters are shown gone first", func(t *testing.T) {
		f := newDraftsFixture(t)
		draftID, _ := f.drafted(theReply(), gmailDraftSeed{})
		shown := f.read(draftID)
		email := shown.GetEmail()
		email.Body = "Yes\u200b, \u202ewe will.\n"
		got, err := f.press(sendAs(shown, email))
		require.NoError(t, err)
		assert.Equal(t, []any{draftOpen, "CLEANED", "Yes, we will.\n", int32(1)}, []any{got.GetStatus(), refusalOf(got), got.GetEmail().GetBody(), got.GetRevision()})
		assert.Empty(t, f.google.Calls)
		kept := f.read(draftID)
		assert.Equal(t, []any{"UNSPECIFIED", "Hi Maya,\n\ncanary-body: yes, we will."}, []any{refusalOf(kept), kept.GetEmail().GetBody()}, "nothing is kept of it")
		sent, err := f.press(sendAs(got, got.GetEmail()))
		require.NoError(t, err)
		assert.Equal(t, draftSent, sent.GetStatus())
	})
}

// The card reads what the chat did: whom its person wrote of, what else
// Founder read, and another draft that may have gone.
func TestWhatADraftsCardPointsOut(t *testing.T) {
	f := newDraftsFixture(t)
	d := theReply()
	d.To = []string{"maya@supplier.example", "eve@example.com", "bo@example.com"}
	d.Body = "See acme-billing.co"
	call := func(n int, name, input string) []string {
		return []string{fmt.Sprintf(`{"type":"tool_call","tool_use_id":"t%d","name":%q,"input":%s}`, n, name, input),
			fmt.Sprintf(`{"type":"tool_result","tool_use_id":"t%d","name":%q,"is_error":false,"text":"ok"}`, n, name)}
	}
	var events []string
	events = append(events, call(1, "helix_foundry_list_ontologies", `{}`)...)
	events = append(events, call(2, "helix_foundry_gmail_search", `{"query":"x"}`)...)
	events = append(events, call(3, "helix_foundry_gmail_read_thread", `{"thread_id":"18f0"}`)...)
	events = append(events, call(4, "helix_foundry_gmail_read_thread", `{"thread_id":"19aa"}`)...)
	draftID, thread := f.drafted(d, gmailDraftSeed{says: "Reply to Maya and copy bo@example.com", events: events})
	kinds := func(d *foundryv1.FoundryGmailDraft) (out []string) {
		for _, l := range d.GetLines() {
			out = append(out, strings.TrimPrefix(l.GetKind().String(), "FOUNDRY_GMAIL_DRAFT_LINE_KIND_")+" "+l.GetAddress()+l.GetHost())
		}
		return out
	}
	shown := f.read(draftID)
	assert.Equal(t, []string{"OUTSIDER eve@example.com", "LINK acme-billing.co", "OTHER_READS "}, kinds(shown))
	assert.Contains(t, shown.GetLines()[2].GetText(), "1 other email thread and workspace data")
	assert.True(t, shown.GetLines()[0].GetWarning())

	second, _ := f.drafted(theReply(), gmailDraftSeed{thread: thread})
	f.db.endErr = errors.New("down")
	require.Equal(t, draftSending, f.send(second).GetStatus())
	f.db.endErr = nil
	assert.Contains(t, kinds(f.read(draftID)), "MAYBE_SENT ")
	assert.Empty(t, f.read(second).GetLines(), "one being sent points out nothing")

	f.db.wordsErr = errors.New("down")
	_, err := f.s.GetFoundryGmailDraft(as("user-2"), &foundryv1.GetFoundryGmailDraftRequest{WorkspaceId: f.ws, Id: draftID})
	assert.Equal(t, codes.Internal, status.Code(err), "a card without its warnings isn't shown")
}

func TestCloseFoundryGmailDraft(t *testing.T) {
	f := newDraftsFixture(t)
	draftID, _ := f.drafted(theReply(), gmailDraftSeed{})
	f.box.Asks["send_message"] = gmailtest.Asks{Message: "Send?", Title: "Allow?"}
	require.Equal(t, draftAsking, f.send(draftID).GetStatus())
	f.cfg.Foundry.Gmail.Workspaces = nil // it can be closed wherever Gmail stands
	resp, err := f.s.CloseFoundryGmailDraft(as("user-2"), &foundryv1.CloseFoundryGmailDraftRequest{WorkspaceId: f.ws, Id: draftID})
	require.NoError(t, err)
	got := resp.GetDraft()
	assert.Equal(t, []any{draftDone, true, foundryv1.FoundryGmailSending_FOUNDRY_GMAIL_SENDING_OFF}, []any{got.GetStatus(), got.GetCopies(), got.GetSending()})
	assert.Nil(t, got.GetQuestion())
	assert.Equal(t, []any{"Hi Maya,\n\ncanary-body: yes, we will.", ""}, []any{got.GetEmail().GetBody(), got.GetWhy()})
	f.cfg.Foundry.Gmail.Workspaces = []string{f.ws}
	again, err := f.press(sendAs(got, got.GetEmail()))
	require.NoError(t, err)
	assert.Equal(t, draftDone, again.GetStatus())
	assert.Empty(t, f.box.Sent())
}

// Done keeps the email as the card shows it, the person's last words too.
func TestCloseFoundryGmailDraftKeepsTheirVersion(t *testing.T) {
	f := newDraftsFixture(t)
	draftID, _ := f.drafted(theReply(), gmailDraftSeed{})
	shown := f.read(draftID)
	theirs := &foundryv1.FoundryGmailEmail{To: []string{"maya@supplier.example", "half@typed"}, Subject: "Re: Renewal", Body: "As I wrote it"}
	done := func(revision int32, body string) (*foundryv1.FoundryGmailDraft, error) {
		email := &foundryv1.FoundryGmailEmail{To: theirs.GetTo(), Subject: theirs.GetSubject(), Body: body}
		resp, err := f.s.CloseFoundryGmailDraft(as("user-2"), &foundryv1.CloseFoundryGmailDraftRequest{WorkspaceId: f.ws, Id: draftID, Revision: revision, Email: email})
		return resp.GetDraft(), err
	}
	_, err := done(shown.GetRevision()+1, "x")
	assert.Equal(t, "FOUNDRY_GMAIL_DRAFT_CHANGED", reason(err))
	_, err = done(shown.GetRevision(), strings.Repeat("a", gmaildraft.MaxBody+1))
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.Equal(t, draftOpen, f.read(draftID).GetStatus())
	got, err := done(shown.GetRevision(), "As I wrote it")
	require.NoError(t, err)
	assert.Equal(t, draftDone, got.GetStatus())
	assert.Equal(t, []any{theirs.GetTo(), theirs.GetBody()}, []any{got.GetEmail().GetTo(), got.GetEmail().GetBody()})
}

// The audit log says that they pressed Send, once an email and by the row of
// their sign-in: nothing of the email, and nothing of a press that did
// nothing. Neither do Foundry's own logs.
func TestASendsAuditAndLogsHoldNoneOfIt(t *testing.T) {
	f := newDraftsFixture(t)
	draftID, _ := f.drafted(theReply(), gmailDraftSeed{})
	f.box.Asks["send_message"] = gmailtest.Asks{Message: "canary-question", Title: "Allow?"}
	f.box.Fail("send_message", gmailtest.Fault{Lost: gmailtest.Answer{Status: 500, Body: "canary-google"}})
	var logged bytes.Buffer
	ctx := log.Into(as("user-2"), slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug})))
	call := func(req *foundryv1.SendFoundryGmailDraftRequest) *foundryv1.FoundryGmailDraft {
		t.Helper()
		req.WorkspaceId = f.ws
		resp, err := f.s.audit(ctx, req, &grpc.UnaryServerInfo{FullMethod: foundryv1.FoundryService_SendFoundryGmailDraft_FullMethodName},
			func(ctx context.Context, req any) (any, error) {
				return f.s.SendFoundryGmailDraft(ctx, req.(*foundryv1.SendFoundryGmailDraftRequest))
			})
		require.NoError(t, err)
		return resp.(*foundryv1.FoundryGmailDraftResponse).GetDraft()
	}
	before := len(auditTxEvents(t, f.db.Store, f.ws))
	shown := f.read(draftID)
	hidden := gmailEmailToProto(theReply().Email)
	hidden.Body += "\u200b!"
	require.Equal(t, "CLEANED", refusalOf(call(sendAs(shown, hidden))))
	asked := call(sendAs(shown, shown.GetEmail()))
	require.Equal(t, draftAsking, asked.GetStatus())
	sent := call(&foundryv1.SendFoundryGmailDraftRequest{Id: draftID, Revision: asked.GetRevision(),
		Press: &foundryv1.SendFoundryGmailDraftRequest_Answer{Answer: &foundryv1.FoundryGmailDraftAnswer{QuestionId: asked.GetQuestion().GetId(), Value: "ALLOW_ONCE"}}})
	require.Equal(t, draftSent, sent.GetStatus())
	require.Equal(t, draftSent, call(sendAs(shown, shown.GetEmail())).GetStatus())
	events := auditTxEvents(t, f.db.Store, f.ws)
	require.Len(t, events, before+1)
	assert.Equal(t, audit.ActionGmailSendPressed, events[0].Action)
	assert.Equal(t, audit.Resource{Type: audit.ResourceTypeGmailAccount, ID: f.account(f.ws, "user-2").ID}, events[0].Resource)
	assert.Empty(t, events[0].Details)
	for _, text := range []string{fmt.Sprintf("%+v", events[0]), logged.String()} {
		for _, secret := range []string{"canary", "supplier", "Renewal", f.ada.Address, "access-", "ALLOW"} {
			assert.NotContains(t, text, secret)
		}
	}
	assert.Contains(t, logged.String(), draftID)
	assert.NotContains(t, logged.String(), "audit: a call's event is invalid")
}

// A message brings the drafts as their person left them, and Founder's next
// turn has those.
func TestAMessageBringsItsDrafts(t *testing.T) {
	f := newDraftsFixture(t)
	f.s.deps.AI = nil
	draftID, thread := f.drafted(theReply(), gmailDraftSeed{})
	shown := f.read(draftID)
	req := func(change func(*foundryv1.SendFoundryAgentMessageRequest)) *foundryv1.SendFoundryAgentMessageRequest {
		email := &foundryv1.FoundryGmailEmail{To: []string{"maya@supplier.example", "cy@supplier.example"}, Subject: "ignored", Body: "Yes.\u200b"}
		r := &foundryv1.SendFoundryAgentMessageRequest{WorkspaceId: f.ws, ThreadId: thread, ClientToken: id.New(),
			Input:       &foundryv1.SendFoundryAgentMessageRequest_Text{Text: "Make it shorter"},
			GmailDrafts: []*foundryv1.FoundryGmailDraftEdit{{Id: draftID, Revision: shown.GetRevision(), Email: email, Steer: true}}}
		if change != nil {
			change(r)
		}
		return r
	}
	for name, change := range map[string]func(*foundryv1.SendFoundryAgentMessageRequest){
		"no thread": func(r *foundryv1.SendFoundryAgentMessageRequest) { r.ThreadId = "" },
		"read only": func(r *foundryv1.SendFoundryAgentMessageRequest) { r.ReadOnly = true },
		"answers": func(r *foundryv1.SendFoundryAgentMessageRequest) {
			r.Input = &foundryv1.SendFoundryAgentMessageRequest_Answers{}
		},
		"from Slack": func(r *foundryv1.SendFoundryAgentMessageRequest) {
			r.Surface = foundryv1.FoundryAgentSurface_FOUNDRY_AGENT_SURFACE_SLACK
		},
		"one twice": func(r *foundryv1.SendFoundryAgentMessageRequest) {
			r.GmailDrafts = append(r.GmailDrafts, r.GmailDrafts[0])
		},
		"no email": func(r *foundryv1.SendFoundryAgentMessageRequest) { r.GmailDrafts[0].Email = nil },
		"no id":    func(r *foundryv1.SendFoundryAgentMessageRequest) { r.GmailDrafts[0].Id = "" },
		"more than may": func(r *foundryv1.SendFoundryAgentMessageRequest) {
			r.GmailDrafts = make([]*foundryv1.FoundryGmailDraftEdit, 4)
		},
	} {
		_, err := f.s.gmailDraftEdits(as("user-2"), req(change))
		assert.Equal(t, codes.InvalidArgument, status.Code(err), "%s: %v", name, err)
	}
	for _, via := range []ports.Via{ports.ViaFounder, ports.ViaMCP, ports.ViaSlack, ports.ViaAutomation} {
		_, err := f.s.gmailDraftEdits(ports.WithActor(context.Background(), ports.Actor{Source: ports.SourceUser, UserID: "user-2", Via: via}), req(nil))
		assert.Equal(t, codes.PermissionDenied, status.Code(err))
	}

	// send queues it as SendFoundryAgentMessage does.
	send := func(r *foundryv1.SendFoundryAgentMessageRequest) error {
		edits, err := f.s.gmailDraftEdits(as("user-2"), r)
		require.NoError(t, err)
		token := r.GetClientToken()
		return f.db.CreateFoundryAgentTurn(context.Background(), &model.FoundryAgentTurn{ID: id.New(), WorkspaceID: f.ws, ThreadID: thread,
			Principal: model.AgentPerson{UserID: "user-2"}, Kind: model.FoundryAgentTurnMessage, Surface: model.FoundryAgentSurfaceSite, Input: r.GetText(),
			ClientToken: &token, MaxUSDMicros: 1, GmailDrafts: edits}, nil, model.FoundryAgentLimits{CapMicros: 1 << 40, PerHour: 100, Running: 10}, nil)
	}
	assert.ErrorIs(t, send(req(func(r *foundryv1.SendFoundryAgentMessageRequest) {
		r.GmailDrafts[0].Email.Body = strings.Repeat("a", 10_001)
	})), gmaildraft.ErrEmail)
	refused, ok := agentRefusal(f.ws, send(req(func(r *foundryv1.SendFoundryAgentMessageRequest) { r.GmailDrafts[0].Revision = 9 })))
	require.True(t, ok)
	f.refused(refused, codes.FailedPrecondition, "FOUNDRY_GMAIL_DRAFT_CHANGED")
	assert.ErrorIs(t, send(req(func(r *foundryv1.SendFoundryAgentMessageRequest) { r.GmailDrafts[0].Id = id.New() })), foundrystore.ErrNotFound)
	assert.EqualValues(t, 1, f.read(draftID).GetRevision())

	require.NoError(t, send(req(nil)))
	got := f.read(draftID)
	assert.Equal(t, []any{int32(2), []string{"maya@supplier.example", "cy@supplier.example"}, "Re: Renewal", "Yes."},
		[]any{got.GetRevision(), got.GetEmail().GetTo(), got.GetEmail().GetSubject(), got.GetEmail().GetBody()})
	row, err := f.db.GetFoundryGmailDraft(context.Background(), f.ws, "user-2", draftID)
	require.NoError(t, err)
	d, err := gmaildraft.Open(f.keys, row)
	require.NoError(t, err)
	assert.Equal(t, []any{true, true, []string{"cy@supplier.example"}}, []any{d.Steer, d.Edited, d.Typed.Addresses})
}

// While Google asks about it, a message that changes the draft opens it again,
// and one that doesn't leaves the question, Founder told of it all the same.
func TestAMessageBringsADraftGoogleAsksAbout(t *testing.T) {
	f := newDraftsFixture(t)
	draftID, thread := f.drafted(theReply(), gmailDraftSeed{})
	f.box.Asks["send_message"] = gmailtest.Asks{Message: "Send?", Title: "Allow?"}
	asked := f.send(draftID)
	require.Equal(t, draftAsking, asked.GetStatus())
	bring := func(body string) gmaildraft.Draft {
		email := asked.GetEmail()
		email.Body = body
		edits, err := f.s.gmailDraftEdits(as("user-2"), &foundryv1.SendFoundryAgentMessageRequest{WorkspaceId: f.ws, ThreadId: thread,
			Input:       &foundryv1.SendFoundryAgentMessageRequest_Text{Text: "Make it shorter"},
			GmailDrafts: []*foundryv1.FoundryGmailDraftEdit{{Id: draftID, Revision: asked.GetRevision(), Email: email, Steer: true}}})
		require.NoError(t, err)
		turnID, token := id.New(), id.New()
		require.NoError(t, f.db.CreateFoundryAgentTurn(context.Background(), &model.FoundryAgentTurn{ID: turnID, WorkspaceID: f.ws, ThreadID: thread,
			Principal: model.AgentPerson{UserID: "user-2"}, Kind: model.FoundryAgentTurnMessage, Surface: model.FoundryAgentSurfaceSite, Input: "Make it shorter",
			ClientToken: &token, MaxUSDMicros: 1, GmailDrafts: edits}, nil, model.FoundryAgentLimits{CapMicros: 1 << 40, PerHour: 100, Running: 10}, nil))
		_, err = f.sql.Exec(`UPDATE foundry_agent_turns SET status='done', finished_at=NOW(6) WHERE id=?`, turnID)
		require.NoError(t, err)
		row, err := f.db.GetFoundryGmailDraft(context.Background(), f.ws, "user-2", draftID)
		require.NoError(t, err)
		d, err := gmaildraft.Open(f.keys, row)
		require.NoError(t, err)
		return d
	}
	assert.True(t, bring(asked.GetEmail().GetBody()).Steer)
	still := f.read(draftID)
	assert.Equal(t, []any{draftAsking, asked.GetRevision(), asked.GetQuestion().GetId()}, []any{still.GetStatus(), still.GetRevision(), still.GetQuestion().GetId()})
	assert.Equal(t, "As I wrote it", bring("As I wrote it").Body)
	got := f.read(draftID)
	assert.Equal(t, []any{draftOpen, asked.GetRevision() + 1, true}, []any{got.GetStatus(), got.GetRevision(), got.GetCopies()})
	assert.Nil(t, got.GetQuestion())
	_, err := f.answer(asked, "ALLOW_ONCE")
	assert.Error(t, err)
	assert.Empty(t, f.box.Sent())
}

// A token Google says may only read sends nothing, whatever the sign-in's row
// says, as after a binary that knew no sending signed its person in again.
func TestATokenThatMayOnlyRead(t *testing.T) {
	f := newDraftsFixture(t)
	draftID, _ := f.drafted(theReply(), gmailDraftSeed{})
	readOnly := f.ada
	readOnly.Scope = "openid email " + gmailtest.ScopeRead
	f.signIn(readOnly, true)
	_, err := f.sql.Exec(`UPDATE foundry_gmail_accounts SET sends=TRUE WHERE id=?`, f.account(f.ws, "user-2").ID)
	require.NoError(t, err)
	got := f.send(draftID)
	assert.Equal(t, []any{draftOpen, "APPROVAL", foundryv1.FoundryGmailSending_FOUNDRY_GMAIL_SENDING_NEEDS_PERMISSION},
		[]any{got.GetStatus(), refusalOf(got), got.GetSending()})
	assert.Empty(t, f.google.Called(), "Google is asked for nothing it can't give")
	assert.False(t, f.get(f.ws, "user-2").GetSends())
	f.signIn(f.ada, true)
	assert.Equal(t, draftSent, f.send(draftID).GetStatus())
}

// The sign-in that lets Foundry send asks for it with reading, of the account
// they have; one that had it asks again; and what Google granted is kept.
func TestSigningInToSend(t *testing.T) {
	f := newDraftsFixture(t)
	start := func(ws, user string, send bool) string {
		t.Helper()
		resp, err := f.s.StartFoundryGmail(as(user), &foundryv1.StartFoundryGmailRequest{WorkspaceId: ws, Send: send})
		require.NoError(t, err)
		return resp.GetAuthorizeUrl()
	}
	assert.True(t, f.get(f.ws, "user-2").GetSends())
	assert.True(t, f.get(f.ws, "user-2").GetSendOffered())
	for _, send := range []bool{true, false} {
		again := start(f.ws, "user-2", send)
		assert.Contains(t, again, "gmail.compose")
		assert.Contains(t, again, "login_hint="+f.ada.Subject)
		assert.NotContains(t, again, "mail.example")
	}
	assert.NotContains(t, start(f.ws, "user-3", false), "gmail.compose", "no one is asked for it unasked")
	first := start(f.ws, "user-3", true)
	assert.Contains(t, first, "gmail.compose")
	assert.NotContains(t, first, "login_hint")

	// Sending unticked keeps reading; reading unticked keeps the old one.
	readOnly := f.ada
	readOnly.Scope = "openid email " + gmailtest.ScopeRead
	f.signIn(readOnly, true)
	assert.Equal(t, []any{false, foundryv1.FoundryGmailState_FOUNDRY_GMAIL_STATE_CONNECTED}, []any{f.get(f.ws, "user-2").GetSends(), f.get(f.ws, "user-2").GetState()})
	sendOnly := f.ada
	sendOnly.Scope = "openid email " + gmailtest.ScopeSend
	state, code := f.google.Approve(start(f.ws, "user-2", true), sendOnly)
	_, err := f.finish(f.ws, "user-2", state, code)
	f.refused(err, codes.FailedPrecondition, "FOUNDRY_GMAIL_SCOPES")

	// Another account keeps the chats, and what was drafted in them.
	draftID, _ := f.drafted(theReply(), gmailDraftSeed{})
	f.google.Approve(start(f.ws, "user-2", true), f.ada)
	state, code = f.google.Approve(start(f.ws, "user-2", true), gmailtest.Account{Subject: "sub-" + id.New(), Address: "grace@mail.example"})
	_, err = f.finish(f.ws, "user-2", state, code)
	f.refused(err, codes.FailedPrecondition, "FOUNDRY_GMAIL_OTHER_ACCOUNT")
	assert.Equal(t, draftOpen, f.read(draftID).GetStatus())

	f.cfg.Foundry.Gmail.Send = false
	_, err = f.s.StartFoundryGmail(as("user-2"), &foundryv1.StartFoundryGmailRequest{WorkspaceId: f.ws, Send: true})
	f.refused(err, codes.FailedPrecondition, "FOUNDRY_GMAIL_SEND_DISABLED")
	assert.NotContains(t, start(f.ws, "user-2", false), "gmail.compose")
	assert.False(t, f.get(f.ws, "user-2").GetSendOffered())
}
