package gmail_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/gmail"
	"github.com/helixdb/helix-foundry/backend/gmail/gmailtest"
)

var renewalReply = gmail.Email{To: []string{"grace@example.com"}, CC: []string{"bob@example.com"}, Subject: "Re: Renewal", Body: "Hi Grace,\n\nYes, that works.",
	ReplyTo: "18f0"}

// mailbox is ada's Gmail with Grace's message 18f0, and one session with it.
func mailbox(t *testing.T, opts ...gmail.Option) (*gmailtest.Google, *gmailtest.Mailbox, *gmail.Drafts) {
	t.Helper()
	g := gmailtest.New(t)
	m := g.Mailbox("ada@example.com")
	m.Receive("18f0", gmailtest.Answered{ThreadID: "18a", Name: "Grace Hopper", From: "grace@example.com", Body: "Does Friday work?\n\nGrace", Date: time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)})
	d, err := g.Client(site, opts...).Drafts(context.Background(), "access-1")
	require.NoError(t, err)
	t.Cleanup(d.Close)
	return g, m, d
}

func TestASendsCalls(t *testing.T) {
	ctx := context.Background()
	g, m, d := mailbox(t)
	id, asked, err := d.Create(ctx, renewalReply, nil)
	require.NoError(t, err)
	assert.Nil(t, asked)
	assert.Equal(t, "r-1", id)
	raw, err := d.Raw(ctx, id)
	require.NoError(t, err)
	assert.Contains(t, string(raw), "In-Reply-To")
	added, err := renewalReply.Added(raw, "ada@example.com")
	require.NoError(t, err)
	assert.Contains(t, added.Text, "Does Friday work?", "Google quotes the message under a reply")
	require.NotNil(t, added.Quote)
	assert.Equal(t, "grace@example.com", added.Quote.From)
	assert.Empty(t, added.Quote.Text, "its draft is HTML alone")
	assert.True(t, gmail.SameText("Does Friday work?\n\nGrace", added.Quote.Formatted))

	require.NoError(t, d.Exists(ctx, id))
	sent, asked, err := d.Send(ctx, id, nil)
	require.NoError(t, err)
	assert.Nil(t, asked)
	assert.Equal(t, gmail.Sent{ID: "e1", ThreadID: "18a"}, sent)
	require.Len(t, m.Sent(), 1)
	assert.Equal(t, renewalReply.Body+m.Sent()[0].Quote, m.Sent()[0].Plain)
	assert.Empty(t, m.Drafts())
	require.ErrorIs(t, d.Exists(ctx, id), gmail.ErrNoDraft)

	assert.Equal(t, []string{"create_draft", "get_draft", "get_draft", "send_message", "get_draft"}, g.Called())
	assert.Equal(t, map[string]any{"to": []any{"grace@example.com"}, "cc": []any{"bob@example.com"}, "subject": "Re: Renewal", "body": renewalReply.Body,
		"replyToMessageId": "18f0", "includeSignature": false}, g.Calls[0].Args)
	assert.Equal(t, map[string]any{"draftId": "r-1", "messageFormat": "RAW"}, g.Calls[1].Args)
	assert.Equal(t, map[string]any{"draftId": "r-1", "messageFormat": "METADATA_ONLY"}, g.Calls[2].Args)
	assert.Equal(t, map[string]any{"draftId": "r-1"}, g.Calls[3].Args)

	t.Run("a new email names no one copied and answers nothing", func(t *testing.T) {
		g, m, d := mailbox(t)
		m.PlainRaw = true
		email := gmail.Email{To: []string{"grace@example.com"}, Subject: "Café ☕", Body: "Hello"}
		id, _, err := d.Create(ctx, email, nil)
		require.NoError(t, err)
		assert.Equal(t, map[string]any{"to": []any{"grace@example.com"}, "subject": "Café ☕", "body": "Hello", "includeSignature": false}, g.Calls[0].Args)
		raw, err := d.Raw(ctx, id)
		require.NoError(t, err, "a message given as it is reads as one in base64 does")
		added, err := email.Added(raw, "ada@example.com")
		require.NoError(t, err)
		assert.Zero(t, added)
	})
	t.Run("a draft with a file has no raw text", func(t *testing.T) {
		_, m, d := mailbox(t)
		id, _, err := d.Create(ctx, renewalReply, nil)
		require.NoError(t, err)
		m.Edit(id, func(d *gmailtest.Draft) { d.File = true })
		_, err = d.Raw(ctx, id)
		require.ErrorIs(t, err, gmail.ErrOtherParts)
	})
}

// Every way send_message can end: refused in so many words, or not known. It
// is called once whatever comes back.
func TestHowASendEnds(t *testing.T) {
	ctx := context.Background()
	refused := func(kind gmail.Kind, status int) error { return gmail.Error{Kind: kind, Status: status} }
	for name, tc := range map[string]struct {
		fault gmailtest.Fault
		want  error
	}{
		"HTTP 400":                    {gmailtest.Fault{Instead: gmailtest.Answer{Status: 400}}, refused(gmail.KindRejected, 400)},
		"HTTP 401":                    {gmailtest.Fault{Instead: gmailtest.Answer{Status: 401}}, refused(gmail.KindUnauthorized, 401)},
		"HTTP 403":                    {gmailtest.Fault{Instead: gmailtest.Answer{Status: 403}}, refused(gmail.KindForbidden, 403)},
		"HTTP 404 isn't of the draft": {gmailtest.Fault{Instead: gmailtest.Answer{Status: 404}}, refused(gmail.KindNotFound, 404)},
		"HTTP 429":                    {gmailtest.Fault{Instead: gmailtest.Answer{Status: 429}}, refused(gmail.KindRateLimited, 429)},
		"error data 400":              {gmailtest.Fault{Instead: gmailtest.Refused(400, "bad")}, refused(gmail.KindRejected, 400)},
		"the administrator":           {gmailtest.Fault{Instead: gmailtest.Refused(403, "AdminPolicyBlock")}, refused(gmail.KindBlocked, 403)},
		"error data 404":              {gmailtest.Fault{Instead: gmailtest.Refused(404, "gone")}, gmail.ErrNoDraft},
		"Google's words for no draft": {gmailtest.Fault{Instead: gmailtest.Failed(gmailtest.NoDraft)}, gmail.ErrNoDraft},
		"error data 429":              {gmailtest.Fault{Instead: gmailtest.Refused(429, "slow")}, refused(gmail.KindRateLimited, 429)},
		"invalid parameters":          {gmailtest.Fault{Instead: gmailtest.Answer{Code: -32602, Message: secretText}}, refused(gmail.KindRejected, 400)},
		"a capability it wants":       {gmailtest.Fault{Instead: gmailtest.Answer{Code: -32021, Message: secretText}}, refused(gmail.KindNeedsApproval, 0)},

		"error data 500":        {gmailtest.Fault{Instead: gmailtest.Refused(500, "x")}, gmail.ErrNotKnown},
		"another JSON-RPC code": {gmailtest.Fault{Instead: gmailtest.Answer{Code: -32603, Message: secretText}}, gmail.ErrNotKnown},
		"no error data":         {gmailtest.Fault{Instead: gmailtest.Failed(secretText)}, gmail.ErrNotKnown},
		"HTTP 503":              {gmailtest.Fault{Instead: gmailtest.Answer{Status: 503}}, gmail.ErrNotKnown},
		"dropped, unsent":       {gmailtest.Fault{Instead: gmailtest.Answer{Drop: true}}, gmail.ErrNotKnown},
		"dropped, sent":         {gmailtest.Fault{Lost: gmailtest.Answer{Drop: true}}, gmail.ErrNotKnown},
		"HTTP 504, sent":        {gmailtest.Fault{Lost: gmailtest.Answer{Status: 504}}, gmail.ErrNotKnown},
		"garbage, sent":         {gmailtest.Fault{Lost: gmailtest.Answer{Status: 200, Body: "<html>" + secretText}}, gmail.ErrNotKnown},
		"an answer of no id":    {gmailtest.Fault{Lost: gmailtest.Structured(map[string]any{})}, gmail.ErrNotKnown},
		"too long an answer":    {gmailtest.Fault{Lost: gmailtest.Structured(map[string]any{"id": strings.Repeat("a", 9<<20)})}, gmail.ErrNotKnown},
		"no answer in time":     {gmailtest.Fault{Wait: 600 * time.Millisecond}, gmail.ErrNotKnown},
		"a redirect elsewhere":  {gmailtest.Fault{Instead: gmailtest.Answer{Status: 307}}, gmail.ErrNotKnown},
	} {
		t.Run(name, func(t *testing.T) {
			g, m, d := mailbox(t, gmail.WithTimeout(300*time.Millisecond))
			id, _, err := d.Create(ctx, renewalReply, nil)
			require.NoError(t, err)
			m.Fail("send_message", tc.fault)
			sent, asked, err := d.Send(ctx, id, nil)
			assert.Equal(t, tc.want, err)
			assert.Nil(t, asked)
			assert.Zero(t, sent)
			assert.NotContains(t, fmt.Sprint(err), secretText)
			assert.Equal(t, []string{"create_draft", "send_message"}, g.Called(), "never sent twice")
		})
	}
}

// A server that refuses to be told a call is off says nothing of the call: a
// send given up on may have gone, and a draft may have been made.
func TestACallGivenUpOnIsNotRefused(t *testing.T) {
	ctx := context.Background()
	for _, status := range []int{400, 401, 403, 404, 429} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			g, m, d := mailbox(t, gmail.WithTimeout(300*time.Millisecond))
			g.NotifyStatus = status
			id, _, err := d.Create(ctx, renewalReply, nil)
			require.NoError(t, err)
			m.Fail("send_message", gmailtest.Fault{Lost: gmailtest.Answer{Hang: true}})
			_, _, err = d.Send(ctx, id, nil)
			assert.Equal(t, gmail.ErrNotKnown, err)

			g, m, d = mailbox(t, gmail.WithTimeout(300*time.Millisecond))
			g.NotifyStatus = status
			m.Fail("create_draft", gmailtest.Fault{Lost: gmailtest.Answer{Hang: true}})
			_, _, err = d.Create(ctx, renewalReply, nil)
			assert.Equal(t, gmail.Error{Kind: gmail.KindUnavailable}, err)
		})
	}
}

// What went wrong before anything was sent is an error of its kind, and no
// call is made again.
func TestDraftCallsFailOnce(t *testing.T) {
	ctx := context.Background()
	for _, fault := range []gmailtest.Fault{{Instead: gmailtest.Answer{Status: 503}}, {Instead: gmailtest.Answer{Drop: true}},
		{Instead: gmailtest.Answer{Status: 200, Body: secretText}}, {Wait: 600 * time.Millisecond}} {
		for tool, call := range map[string]func(*gmail.Drafts) error{
			"create_draft": func(d *gmail.Drafts) error { _, _, err := d.Create(ctx, renewalReply, nil); return err },
			"get_draft":    func(d *gmail.Drafts) error { return d.Exists(ctx, "r-9") },
		} {
			g, m, d := mailbox(t, gmail.WithTimeout(300*time.Millisecond))
			m.Fail(tool, fault)
			err := call(d)
			var e gmail.Error
			require.ErrorAs(t, err, &e, tool)
			assert.Contains(t, []gmail.Kind{gmail.KindUnavailable, gmail.KindMalformed}, e.Kind)
			assert.NotContains(t, err.Error(), secretText)
			assert.Equal(t, []string{tool}, g.Called())
		}
	}
	t.Run("only the tool saying so is a draft that is gone", func(t *testing.T) {
		_, m, d := mailbox(t)
		m.Fail("get_draft", gmailtest.Fault{Instead: gmailtest.Answer{Status: http.StatusNotFound}})
		err := d.Exists(ctx, "r-9")
		assert.Equal(t, gmail.Error{Kind: gmail.KindNotFound, Status: 404}, err)
	})
	t.Run("a draft that is gone, in Google's words", func(t *testing.T) {
		more := gmailtest.Failed(gmailtest.NoDraft)
		more["content"] = append(more["content"].([]any), map[string]any{"type": "text", "text": "x"})
		data := gmailtest.Refused(400, gmailtest.NoDraft)
		for name, tc := range map[string]struct {
			answer any
			want   error
		}{
			"its words alone":     {gmailtest.Failed(gmailtest.NoDraft), gmail.ErrNoDraft},
			"error data 404":      {gmailtest.Refused(404, "x"), gmail.ErrNoDraft},
			"other words":         {gmailtest.Failed("The requested thread could not be found."), gmail.Error{Kind: gmail.KindRejected}},
			"its words and more":  {more, gmail.Error{Kind: gmail.KindRejected}},
			"no words":            {map[string]any{"isError": true, "content": []any{}}, gmail.Error{Kind: gmail.KindRejected}},
			"its words with data": {data, gmail.Error{Kind: gmail.KindRejected, Status: 400}},
			"over HTTP":           {gmailtest.Answer{Status: 400}, gmail.Error{Kind: gmail.KindRejected, Status: 400}},
			"a JSON-RPC error":    {gmailtest.Answer{Code: -32602, Message: gmailtest.NoDraft}, gmail.Error{Kind: gmail.KindRejected, Status: 400}},
		} {
			_, m, d := mailbox(t)
			m.Fail("get_draft", gmailtest.Fault{Instead: tc.answer})
			assert.Equal(t, tc.want, d.Exists(ctx, "r-9"), name)
			if tc.want != gmail.ErrNoDraft {
				_, m, d := mailbox(t)
				m.Fail("create_draft", gmailtest.Fault{Instead: tc.answer})
				_, _, err := d.Create(ctx, renewalReply, nil)
				assert.Equal(t, tc.want, err, name)
			}
		}
		_, m, d := mailbox(t)
		m.Fail("create_draft", gmailtest.Fault{Instead: gmailtest.Failed(gmailtest.NoDraft)})
		_, _, err := d.Create(ctx, renewalReply, nil)
		assert.Equal(t, gmail.Error{Kind: gmail.KindRejected}, err, "a call that names no draft")
	})
	t.Run("a draft Google won't give whole", func(t *testing.T) {
		for name, tc := range map[string]struct {
			answer any
			want   error
		}{
			"no error data":    {gmailtest.Failed(secretText), gmail.ErrOtherParts},
			"error data 400":   {gmailtest.Refused(400, secretText), gmail.ErrOtherParts},
			"gone":             {gmailtest.Failed(gmailtest.NoDraft), gmail.ErrNoDraft},
			"error data 403":   {gmailtest.Refused(403, secretText), gmail.Error{Kind: gmail.KindForbidden, Status: 403}},
			"error data 429":   {gmailtest.Refused(429, secretText), gmail.Error{Kind: gmail.KindRateLimited, Status: 429}},
			"HTTP 400":         {gmailtest.Answer{Status: 400}, gmail.Error{Kind: gmail.KindRejected, Status: 400}},
			"a JSON-RPC error": {gmailtest.Answer{Code: -32602, Message: secretText}, gmail.Error{Kind: gmail.KindRejected, Status: 400}},
		} {
			_, m, d := mailbox(t)
			m.Fail("get_draft", gmailtest.Fault{Instead: tc.answer})
			_, err := d.Raw(ctx, "r-9")
			assert.Equal(t, tc.want, err, name)
		}
		_, m, d := mailbox(t)
		m.Fail("get_draft", gmailtest.Fault{Instead: gmailtest.Failed(secretText)})
		assert.Equal(t, gmail.Error{Kind: gmail.KindRejected}, d.Exists(ctx, "r-9"), "a read of its headers alone says nothing of its parts")
	})
	t.Run("a draft whose id isn't one", func(t *testing.T) {
		_, m, d := mailbox(t)
		m.Fail("create_draft", gmailtest.Fault{Lost: gmailtest.Structured(map[string]any{"id": "../x"})})
		_, _, err := d.Create(ctx, renewalReply, nil)
		assert.Equal(t, gmail.Error{Kind: gmail.KindMalformed}, err)
	})
	t.Run("an older protocol", func(t *testing.T) {
		g := gmailtest.New(t)
		g.Mailbox("ada@example.com")
		g.Protocol = "2025-11-25"
		_, err := g.Client(site).Drafts(ctx, "access-1")
		assert.True(t, gmail.IsKind(err, gmail.KindUnavailable))
		assert.Empty(t, g.Calls)
	})
	t.Run("without the scope", func(t *testing.T) {
		g := gmailtest.New(t)
		m := g.Mailbox("ada@example.com")
		c := g.Client(site)
		g.Approve(c.AuthorizeURL("s", "v", gmail.Ask{}), ada)
		_, code := g.Approve(c.AuthorizeURL("s", "verifier-verifier-verifier-verifier-verifier", gmail.Ask{}), ada)
		_, err := c.Exchange(ctx, code, "verifier-verifier-verifier-verifier-verifier")
		require.NoError(t, err)
		d, err := c.Drafts(ctx, "access-sub-ada")
		require.NoError(t, err)
		defer d.Close()
		_, _, err = d.Create(ctx, renewalReply, nil)
		assert.True(t, gmail.IsKind(err, gmail.KindForbidden))
		assert.Empty(t, m.Drafts())
	})
}

func TestGoogleAsksAboutASend(t *testing.T) {
	ctx := context.Background()
	question := gmailtest.Asks{Message: "To: grace＠example.⁠com  \nBody: Hi", Title: "Allow Helix Foundry to use send_message for this recipient?"}
	t.Run("allowed", func(t *testing.T) {
		g, m, d := mailbox(t)
		m.Asks["send_message"], m.Asks["create_draft"] = question, question
		id, asked, err := d.Create(ctx, renewalReply, nil)
		require.NoError(t, err)
		require.NotNil(t, asked)
		assert.Empty(t, id)
		assert.Empty(t, m.Drafts())
		answer := asked.Answer("ALLOW_ONCE")
		id, asked, err = d.Create(ctx, renewalReply, &answer)
		require.NoError(t, err)
		assert.Nil(t, asked)
		_, asked, err = d.Send(ctx, id, nil)
		require.NoError(t, err)
		require.NotNil(t, asked)
		assert.Equal(t, question.Message, asked.Message)
		assert.Empty(t, m.Sent())
		answer = asked.Answer("ALLOW_AUDIENCE_ALWAYS")
		_, asked, err = d.Send(ctx, id, &answer)
		require.NoError(t, err)
		assert.Nil(t, asked)
		assert.Len(t, m.Sent(), 1)
		require.Len(t, g.Calls, 4)
		assert.Equal(t, g.Calls[0].Args, g.Calls[1].Args)
		assert.Equal(t, g.Calls[2].Args, g.Calls[3].Args)
	})
	t.Run("refused, whatever comes back", func(t *testing.T) {
		for _, denied := range []any{nil, gmailtest.Answer{Drop: true}, gmailtest.Structured(map[string]any{"id": "e1"})} {
			_, m, d := mailbox(t)
			id, _, err := d.Create(ctx, renewalReply, nil)
			require.NoError(t, err)
			asks := question
			asks.Denied = denied
			m.Asks["send_message"] = asks
			_, asked, err := d.Send(ctx, id, nil)
			require.NoError(t, err)
			answer := asked.Answer(gmail.DenyOnce)
			_, _, err = d.Send(ctx, id, &answer)
			require.ErrorIs(t, err, gmail.ErrDenied)
			assert.Empty(t, m.Sent())
		}
	})
	t.Run("asked again for the answer", func(t *testing.T) {
		_, m, d := mailbox(t)
		id, _, err := d.Create(ctx, renewalReply, nil)
		require.NoError(t, err)
		m.Asks["send_message"] = question
		_, _, err = d.Send(ctx, id, &gmail.Answer{Request: "approval_choice", Field: "approval_choice", State: "an older one", Value: "ALLOW_ONCE"})
		assert.True(t, gmail.IsKind(err, gmail.KindNeedsApproval))
		assert.Empty(t, m.Sent())
	})
	t.Run("before a check, which no one can answer", func(t *testing.T) {
		_, m, d := mailbox(t)
		id, _, err := d.Create(ctx, renewalReply, nil)
		require.NoError(t, err)
		m.Asks["get_draft"] = question
		_, err = d.Raw(ctx, id)
		assert.True(t, gmail.IsKind(err, gmail.KindNeedsApproval))
	})
}

func TestAnEmailPrintsNothing(t *testing.T) {
	added := gmail.Added{Text: "Grace", Quote: &gmail.Quote{From: "grace@example.com", Text: "Grace"}}
	for _, printed := range []string{fmt.Sprint(added, added.Quote, *added.Quote), fmt.Sprintf("%+v %#v %+v %#v", added, added, *added.Quote, *added.Quote)} {
		assert.NotContains(t, strings.ToLower(printed), "grace")
	}
	var out strings.Builder
	slog.New(slog.NewTextHandler(&out, nil)).Error("x", "email", renewalReply)
	for _, printed := range []string{fmt.Sprint(renewalReply), fmt.Sprintf("%+v %#v", renewalReply, renewalReply), out.String()} {
		assert.NotContains(t, printed, "Grace")
		assert.NotContains(t, printed, "grace@")
	}
}

func TestMailLinks(t *testing.T) {
	assert.Equal(t, "https://mail.google.com/mail/?authuser=ada%40example.com#drafts", gmail.DraftsLink("ada@example.com"))
	assert.Equal(t, "https://mail.google.com/mail/?authuser=ada%40example.com#sent", gmail.SentLink("ada@example.com"))
	assert.Empty(t, gmail.DraftsLink(strings.Repeat("a", 400)))
}

func TestReplyAnswersTheNewest(t *testing.T) {
	g := gmailtest.New(t)
	g.Tool = func(string, map[string]any) any {
		return gmailtest.Structured(map[string]any{"id": "18a", "messages": []any{
			map[string]any{"id": "m2x", "date": "2026-11-05T09:00:00Z", "sender": "x@example.com"},
			map[string]any{"id": "18f2", "date": "2026-11-04T09:00:00Z", "sender": "grace@example.com",
				"addressDisplayNames": []any{map[string]any{"emailAddress": "Grace@example.com", "displayName": "Grace Hopper"}, map[string]any{"emailAddress": "", "displayName": "x"}}},
			map[string]any{"id": "18f3", "date": "2026-11-03T09:00:00Z", "sender": "ada@example.com", "labelIds": []string{"SENT", "IMPORTANT"}},
			map[string]any{"id": "18f4", "date": "not a time", "sender": "ada@example.com", "labelIds": []string{"INBOX"}},
		}})
	}
	thread, _, err := g.Client(site).Read(context.Background(), "a", "18a", nil)
	require.NoError(t, err)
	var ids []string
	for _, m := range thread.Messages {
		ids = append(ids, m.ID)
	}
	assert.Equal(t, []string{"", "18f2", "18f3", "18f4"}, ids, "newest first, whatever Google's order, and never an id that isn't one")
	assert.Equal(t, map[string]string{"grace@example.com": "Grace Hopper"}, thread.Messages[1].Names)
	assert.True(t, thread.Messages[2].Sent)
	assert.False(t, thread.Messages[3].Sent, "a From line isn't Google's label")
}
