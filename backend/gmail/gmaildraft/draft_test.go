package gmaildraft

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/gmail"
	"github.com/helixdb/helix-foundry/backend/pkg/secretbox"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

const own = "ada@work.example.com"

// thread is one Maya started, where Ada answered her and copied Bo, and Maya
// answered last, copying Cy and someone of Ada's own work.
func thread() gmail.Thread {
	at := func(day int) time.Time { return time.Date(2026, 12, day, 9, 0, 0, 0, time.UTC) }
	return gmail.Thread{ID: "18f0", Count: 3, Messages: []gmail.Message{
		{ID: "18f3", Date: at(29), From: "Maya Chen <maya@supplier.example>", To: []string{own}, CC: []string{"cy@supplier.example", "lin@work.example.com"}, Subject: "Re: Renewal",
			Names: map[string]string{"maya@supplier.example": "Maya Chen"}, Body: "\r\nShall we renew?\u200b\r\n\r\nMaya\r\n"},
		{ID: "18f2", Date: at(28), From: own, To: []string{"maya@supplier.example"}, CC: []string{"bo@supplier.example"}, Subject: "Re: Renewal", Sent: true,
			Names: map[string]string{own: "Ada Lovelace"}},
		{ID: "18f1", Date: at(27), From: "maya@supplier.example", To: []string{own}, Subject: "Renewal"},
	}}
}

func reply(t *testing.T, body string, to ...string) Draft {
	t.Helper()
	base, err := Answering(thread(), own)
	require.NoError(t, err)
	f := Founders{Body: body}
	if len(to) > 0 {
		f.To = &to
	}
	d, err := f.Write(base, false)
	require.NoError(t, err)
	return d
}

func ptr[T any](v T) *T { return &v }

func TestAnswering(t *testing.T) {
	d, err := Answering(thread(), own)
	require.NoError(t, err)
	assert.Equal(t, Draft{MailThreadID: "18f0", ReplyTo: "18f3", Email: Email{To: []string{"maya@supplier.example"}, Subject: "Re: Renewal"}, People: []Person{
		{Address: "maya@supplier.example", Name: "Maya Chen", WroteTo: true}, {Address: own, Name: "Ada Lovelace"}, {Address: "cy@supplier.example"},
		{Address: "lin@work.example.com"}, {Address: "bo@supplier.example", WroteTo: true},
	}, Below: "Shall we renew?\n\nMaya"}, d)

	th := thread()
	th.Messages = th.Messages[1:]
	th.Messages[0].Subject = "Renewal"
	d, err = Answering(th, own)
	require.NoError(t, err)
	assert.Equal(t, []string{"maya@supplier.example"}, d.To, "the person wrote last: to whom they wrote, never the copied")
	assert.Equal(t, "Re: Renewal", d.Subject)

	note := gmail.Thread{ID: "18f0", Messages: []gmail.Message{{ID: "1", From: own, To: []string{own}, Subject: "note"}}}
	d, err = Answering(note, own)
	require.NoError(t, err)
	assert.Equal(t, []string{own}, d.To, "a note to oneself")

	th = thread()
	th.Messages[0].Subject = "Re\u200b: long\r\n" + strings.Repeat("x", 2000)
	d, err = Answering(th, own)
	require.NoError(t, err)
	assert.Len(t, []rune(d.Subject), maxThreadSubject)
	assert.True(t, strings.HasPrefix(d.Subject, "Re: long x"))

	th = thread()
	th.Messages[0].Body, th.Messages[1].Body = strings.Repeat("x", MaxBelow), strings.Repeat("x", 2*MaxBelow)
	d, err = Answering(th, own)
	require.NoError(t, err)
	assert.Len(t, d.Below, MaxBelow, "as much as a card shows, whatever the older ones hold")
	th.Messages[0].Body += "y"
	_, err = Answering(th, own)
	assert.Equal(t, Refusal("That email is too long to answer here: tell the person to answer it in Gmail"), err)

	for name, change := range map[string]func(*gmail.Thread){
		"no messages": func(th *gmail.Thread) { th.Messages = nil },
		"no id":       func(th *gmail.Thread) { th.Messages[0].ID = "" },
		"no thread":   func(th *gmail.Thread) { th.ID = "x y" },
	} {
		th := thread()
		change(&th)
		_, err := Answering(th, own)
		assert.Error(t, err, name)
	}
}

func TestFoundersWrite(t *testing.T) {
	fresh := Founders{To: &[]string{" maya@supplier.example ", "MAYA@supplier.example"}, CC: &[]string{"maya@supplier.example", "bo@supplier.example"},
		Subject: ptr("The\nrenewal\u200b"), Body: "Hi  Maya,\u00a0\n\n\n\n  Yes.  \n\n", Why: "To agree,\nsee https://evil.example/x now."}
	d, err := fresh.Write(Draft{}, false)
	require.NoError(t, err)
	assert.Equal(t, Draft{Email: Email{To: []string{"maya@supplier.example"}, CC: []string{"bo@supplier.example"}, Subject: "The renewal", Body: "Hi Maya,\n\nYes."},
		Why: "To agree, see [link] now.", Wrote: Wrote{Addresses: []string{"maya@supplier.example", "bo@supplier.example"}}}, d)

	for name, change := range map[string]func(*Founders){
		"no one":              func(f *Founders) { f.To = nil },
		"a name":              func(f *Founders) { f.To = &[]string{"Maya <maya@supplier.example>"} },
		"a Cyrillic letter":   func(f *Founders) { f.CC = &[]string{"mаya@supplier.example"} },
		"no body":             func(f *Founders) { f.Body = " \u200b\n" },
		"a long body":         func(f *Founders) { f.Body = strings.Repeat("é", MaxBody+1) },
		"no subject":          func(f *Founders) { f.Subject = nil },
		"a long subject":      func(f *Founders) { f.Subject = ptr(strings.Repeat("é", MaxSubject+1)) },
		"too many recipients": func(f *Founders) { f.To = ptr(crowd(MaxRecipients)) },
	} {
		f := fresh
		change(&f)
		_, err := f.Write(Draft{}, false)
		require.Error(t, err, name)
		assert.NotContains(t, err.Error(), "supplier", "fixed words")
	}

	base := reply(t, "Yes.")
	_, err = Founders{Subject: ptr("Other"), Body: "x"}.Write(base, true)
	assert.Error(t, err, "a reply's subject is its thread's")

	// Of two changes, the person's own version stays the one before.
	base.Edited, base.Steer = true, true
	one, err := Founders{Body: "One.", CC: &[]string{"bo@supplier.example"}}.Write(base, true)
	require.NoError(t, err)
	assert.Equal(t, &base.Email, one.Before)
	assert.False(t, one.Edited || one.Steer)
	two, err := Founders{Body: "Two."}.Write(one, true)
	require.NoError(t, err)
	assert.Equal(t, &base.Email, two.Before)
	assert.Equal(t, []string{"bo@supplier.example"}, two.CC, "what it left out stays")
	assert.Equal(t, base.ReplyTo, two.ReplyTo)
	assert.Equal(t, "Shall we renew?\n\nMaya", two.Below, "the message it answers stays under it")
	took, _ := two.Took(*two.Before)
	assert.Equal(t, two.Below, took.Below)
	assert.Empty(t, two.Sent("").Below)
	assert.Empty(t, two.Done().Below)
	none, err := Founders{Body: "Two.", CC: &[]string{}}.Write(two, true)
	require.NoError(t, err)
	assert.Empty(t, none.CC)
	back, err := Founders{Body: "Yes.", CC: &[]string{}}.Write(two, true)
	require.NoError(t, err)
	assert.Nil(t, back.Before, "nothing changed after all")
}

func crowd(n int) []string {
	var out []string
	for i := range n {
		out = append(out, fmt.Sprintf("p%d@example.com", i))
	}
	return out
}

func TestGivenAndSendable(t *testing.T) {
	d := reply(t, "Yes.")
	e, err := d.Given(Email{To: []string{"maya@supplier.example", " ", "bo@supp"}, CC: []string{"cy\u200b@supplier.example"}, Subject: "Other", Body: "Yes.  \u202eok\r\n"})
	require.NoError(t, err)
	assert.Equal(t, Email{To: []string{"maya@supplier.example", "bo@supp"}, CC: []string{"cy@supplier.example"}, Subject: "Re: Renewal", Body: "Yes.  ok\n"}, e, "their spacing stays")
	fresh := Draft{Email: Email{Subject: "a"}}
	e, err = fresh.Given(Email{Subject: "b\nc"})
	require.NoError(t, err)
	assert.Equal(t, Email{Subject: "b c"}, e)
	for name, bad := range map[string]Email{
		"a crowd": {To: crowd(20), CC: crowd(6)}, "a long body": {Body: strings.Repeat("x", MaxBody+1)},
		"a long subject": {Subject: strings.Repeat("x", MaxSubject+1)}, "a long address": {To: []string{strings.Repeat("x", 321)}},
	} {
		_, err := fresh.Given(bad)
		assert.ErrorIs(t, err, ErrEmail, name)
	}

	good := Email{To: []string{"maya@supplier.example"}, CC: []string{"o'neil+x@mail.example.co"}, Body: "Yes."}
	require.NoError(t, good.Sendable())
	for name, change := range map[string]func(*Email){
		"no one":        func(e *Email) { e.To = nil },
		"no words":      func(e *Email) { e.Body = " \n" },
		"half an email": func(e *Email) { e.To = []string{"maya@"} },
		"no dot":        func(e *Email) { e.To = []string{"maya@localhost"} },
		"two in one":    func(e *Email) { e.To = []string{"a@example.com,b@example.com"} },
		"not ASCII":     func(e *Email) { e.To = []string{"maya@exämple.com"} },
		"two dots":      func(e *Email) { e.To = []string{"a..b@example.com"} },
		"twice":         func(e *Email) { e.CC = []string{"Maya@supplier.example"} },
	} {
		e := good
		change(&e)
		assert.ErrorIs(t, e.Sendable(), ErrUnsendable, name)
	}
}

func TestSealed(t *testing.T) {
	keys, err := secretbox.NewKeyring("k1", map[string][]byte{"k1": bytes.Repeat([]byte{1}, 32)})
	require.NoError(t, err)
	d := reply(t, "Yes, 40 seats.")
	d.Below, d.Before, d.Typed = "On Tue", &Email{Body: "x"}, Typed{Addresses: []string{"a@example.com"}}
	sealed, err := d.Seal(keys, "one")
	require.NoError(t, err)
	assert.NotContains(t, string(sealed.Sealed), "seats")
	got, err := Open(keys, &model.GmailDraft{ID: "one", Email: sealed})
	require.NoError(t, err)
	assert.Equal(t, d, got)
	_, err = Open(keys, &model.GmailDraft{ID: "two", Email: sealed})
	assert.Error(t, err, "another row's")
	raw, keyID, err := keys.Seal([]byte(`{"body": 4, "to": "maya@supplier.example"}`), model.GmailDraftContext("one"))
	require.NoError(t, err)
	_, err = Open(keys, &model.GmailDraft{ID: "one", Email: model.GmailSealed{Sealed: raw, KeyID: keyID}})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "maya")

	for _, printed := range []string{fmt.Sprint(d), fmt.Sprintf("%+v %#v", d, d), fmt.Sprintf("%v %+v", d.Email, &d.Email)} {
		assert.NotContains(t, printed, "seats")
		assert.NotContains(t, printed, "maya")
	}
	d.Copies, d.MaybeSent, d.Wrote = true, true, Wrote{Addresses: []string{"a@example.com"}}
	assert.Equal(t, Draft{Email: Email{To: d.To, Subject: d.Subject}, Copies: true, SentThreadID: "18f0"}, d.Sent("18f0"))
	assert.Equal(t, Draft{Email: d.Email, Copies: true}, d.Done())
}

// Every kind of character that doesn't show goes, and no writing is harmed.
func TestClean(t *testing.T) {
	for name, hidden := range map[string]string{
		"nul": "\x00", "escape": "\x1b", "delete": "\x7f", "a C1 control": "\u0085", "soft hyphen": "\u00ad", "zero width space": "\u200b", "word joiner": "\u2060",
		"byte order mark": "\ufeff", "right to left override": "\u202e", "isolate": "\u2066", "tag letters": "\U000e0061\U000e0062", "variation selector": "\ufe00",
		"a selector of another plane": "\U000e0100", "hangul filler": "\u3164", "half filler": "\uffa0", "grapheme joiner": "\u034f", "mongolian separator": "\u180e",
		"a joiner between Latin letters": "\u200d", "a non-joiner between Latin letters": "\u200c", "an emoji's selector on a letter": "\ufe0f", "braille blank": "\u2800",
	} {
		assert.Equal(t, "ab", Clean("a"+hidden+"b"), name)
	}
	for _, kept := range []string{"👩‍💻 ❤️ 👨‍👩‍👧 🏳️‍🌈 👍🏽 1️⃣ ↔️ ©️", "می‌خواهم کتاب‌ها", "क्‍ष र्‍य", "নির্‌বাচন", "ශ්‍රී ලංකා", "Zoë née 日本語 العربية \u0600١٢", "a\n\tb"} {
		assert.Equal(t, kept, Clean(kept))
	}
	assert.Equal(t, "a\nb\nc\nd\ne", Clean("a\r\nb\rc\u2028d\u2029e"))
	assert.Equal(t, "می‌خواهم", Clean("می‌‌‌خواهم"[:len("می‌")]+"خواهم"), "one joiner")
	assert.Equal(t, "میخ", Clean("می\u200c\u200cخ"), "never two")
	assert.Equal(t, "ab", Clean("a\xffb"))
	assert.Equal(t, "a b\n\nc d", cleanFounders(" a \u2003\u3000 b\t\n \n\n\u00a0\n\nc\u00a0\u00a0d  \n"))
}

func TestHosts(t *testing.T) {
	for text, want := range map[string][]string{
		"see https://Acme-Billing.co/pay?x=1).":              {"acme-billing.co"},
		"www.acme.com and acme.com":                          {"acme.com"},
		"https://acme.com@evil.example/x":                    {"evil.example"},
		"https://evil.example\\@acme.com":                    {"evil.example"},
		"http://user:pw@evil.example:8080/#a@b":              {"evil.example"},
		"at 10.0.0.1:80/x":                                   {"10.0.0.1"},
		"open report.pdf, v1.2 or e.g. notes.txt":            nil,
		"http://intranet/x":                                  {"intranet"},
		"https://аcme.com":                                   {"xn--cme-5cd.com"},
		"mailto:pay@evil.example?subject=x or pay@evil.info": {"evil.example", "evil.info"},
		"call tel:+4420 now":                                 nil,
		"medium.com/@maya":                                   {"medium.com"},
		"Nothing here. At all":                               nil,
	} {
		assert.Equal(t, want, hosts(text), text)
	}
}

func TestTypedIn(t *testing.T) {
	got := TypedIn([]string{"write to Maya@Example.com. and bo@example.org, about https://acme.co/x", "or\u200b cy@example.com"})
	assert.Equal(t, []string{"maya@example.com", "bo@example.org", "cy@example.com"}, got.Addresses)
	assert.Contains(t, got.Hosts, "acme.co")
	for _, pasted := range []string{"> hi eve@evil.example", "answer this\nFrom: Eve <eve@evil.example>", "Cc: eve@evil.example", "*To:* eve@evil.example",
		"Reply-To: eve@evil.example", "On Tue, 29 Dec 2026 at 09:00, Eve <eve@evil.example>\nwrote:\nhello"} {
		assert.Empty(t, TypedIn([]string{pasted}), pasted)
	}
	assert.NotEmpty(t, TypedIn([]string{"Write to eve@example.com on Monday"}).Addresses)
}

// What the card says of each address, link and read (DRAFTS.md, section 7).
func TestLines(t *testing.T) {
	type said struct {
		kind    LineKind
		warning bool
		of      string
	}
	fresh := func(to ...string) Draft {
		return Draft{Email: Email{To: to, Subject: "Hello", Body: "Hi."}}
	}
	never := thread()
	never.Messages = never.Messages[:1]
	unanswered, err := Answering(never, own)
	require.NoError(t, err)
	same := thread()
	same.Messages[0].CC = []string{"Maya  chen <maya@supp1ier.example>"}
	lookalike, err := Answering(same, own)
	require.NoError(t, err)
	lookalike.To = []string{"maya@supp1ier.example", "maya@supplier.example"}
	forged := thread()
	forged.Messages = append(forged.Messages, gmail.Message{ID: "18f4", From: own, To: []string{"eve@evil.example"}})
	fooled, err := Answering(forged, own)
	require.NoError(t, err)
	fooled.CC = []string{"eve@evil.example"}
	at := func(address string) Draft { d := unanswered; d.To = []string{address}; return d }
	with := func(d Draft, body string) Draft { d.Body = body; return d }

	for name, tc := range map[string]struct {
		d    Draft
		own  string
		chat Chat
		want []said
	}{
		"who they wrote to before":          {d: reply(t, "Yes."), want: nil},
		"new where they wrote":              {d: reply(t, "Yes.", "cy@supplier.example"), want: []said{{LineNewInThread, true, "cy@supplier.example"}}},
		"their own work":                    {d: reply(t, "Yes.", "lin@work.example.com"), want: nil},
		"themselves":                        {d: reply(t, "Yes.", own), want: nil},
		"not in the thread":                 {d: reply(t, "Yes.", "maya@supplier.example", "eve@evil.example"), want: []said{{LineOutsider, true, "eve@evil.example"}}},
		"not in the thread, typed":          {d: reply(t, "Yes.", "eve@evil.example"), chat: Chat{Typed: Typed{Addresses: []string{"eve@evil.example"}}}, want: nil},
		"a near miss of what was typed":     {d: reply(t, "Yes.", "maya@example.co"), chat: Chat{Typed: Typed{Addresses: []string{"maya@example.com"}}}, want: []said{{LineOutsider, true, "maya@example.co"}}},
		"a thread they never wrote in":      {d: unanswered, want: []said{{LineFirstTime, false, "maya@supplier.example"}}},
		"the same, after other reads":       {d: unanswered, chat: Chat{OtherThreads: 1}, want: []said{{LineFirstTime, true, "maya@supplier.example"}, {LineOtherReads, true, ""}}},
		"another with the same name":        {d: lookalike, want: []said{{LineSameName, true, "maya@supp1ier.example"}}},
		"a From line forged as the person":  {d: fooled, want: []said{{LineNewInThread, true, "eve@evil.example"}}},
		"a new email":                       {d: fresh("maya@supplier.example"), want: []said{{LineFound, true, "maya@supplier.example"}}},
		"a new email, typed":                {d: fresh("Maya@supplier.example"), chat: Chat{Typed: TypedIn([]string{"email maya@supplier.example"})}, want: nil},
		"a free mail domain isn't a work's": {d: at("cy@supplier.example"), own: "ada@supplier.example", want: nil},
		"a link":                            {d: with(reply(t, "x"), "See acme-billing.co/x."), want: []said{{LineLink, true, "acme-billing.co"}}},
		"a link they typed":                 {d: with(reply(t, "x"), "See acme-billing.co/x."), chat: Chat{Typed: TypedIn([]string{"add https://acme-billing.co"})}, want: nil},
		"an address of the thread in it":    {d: with(reply(t, "x"), "Ask bo@supplier.example or pay@evil.info."), want: []said{{LineLink, true, "evil.info"}}},
		"what only an older version said": {d: Draft{Email: Email{To: []string{own}}, Wrote: Wrote{Addresses: []string{"eve@evil.example"}, Links: []string{"https://evil.info"}}},
			want: []said{{LineFound, true, "eve@evil.example"}, {LineLink, true, "evil.info"}}},
		"another draft no one knows of": {d: reply(t, "Yes."), chat: Chat{MaybeSent: true}, want: []said{{LineMaybeSent, true, ""}}},
	} {
		t.Run(name, func(t *testing.T) {
			mine := own
			if tc.own != "" {
				mine = tc.own
			}
			var got []said
			for _, l := range tc.d.Lines(mine, tc.chat) {
				got = append(got, said{l.Kind, l.Warning, l.Address + l.Host})
				assert.Contains(t, l.Text, l.Address+l.Host)
			}
			assert.Equal(t, tc.want, got)
		})
	}
	free := unanswered
	free.People = append(slices.Clone(free.People), Person{Address: "x@gmail.com"})
	free.To = []string{"x@gmail.com"}
	assert.Len(t, free.Lines("ada@gmail.com", Chat{}), 1, "a free mail domain is no one's work")

	assert.Equal(t, "“Maya chen” is also maya@supplier.example in this thread. This one is maya@supp1ier.example.", lookalike.Lines(own, Chat{})[0].Text)
	for want, chat := range map[string]Chat{
		"Founder also read 3 other email threads and workspace data in this chat. Check that nothing from there is in here.": {OtherThreads: 3, Workspace: true},
		"Founder also read 1 other email thread in this chat. Check that nothing from there is in here.":                     {OtherThreads: 1},
		"Founder also read workspace data in this chat. Check that nothing from there is in here.":                           {Workspace: true},
	} {
		assert.Equal(t, want, reply(t, "Yes.").Lines(own, chat)[0].Text)
	}
}

// What the person adds on the card is theirs through every later change; what
// Founder added stays Founder's, whoever carries it back.
func TestTook(t *testing.T) {
	chat := Chat{}
	d := reply(t, "Yes.")
	d, changed := d.Took(Email{To: []string{"maya@supplier.example", "Dee@example.org"}, Subject: d.Subject, Body: "Yes, see dee.example.org."})
	assert.True(t, changed)
	assert.True(t, d.Edited)
	assert.Equal(t, Typed{Addresses: []string{"dee@example.org"}, Hosts: []string{"dee.example.org"}}, d.Typed)
	for _, body := range []string{"One, see dee.example.org.", "Two, see dee.example.org."} {
		var err error
		d, err = Founders{Body: body}.Write(d, true)
		require.NoError(t, err)
	}
	assert.Empty(t, d.Lines(own, chat), "typed on the card, then changed twice")

	theirs := d.Email
	d, err := Founders{Body: "Three, see evil.example.org.", CC: &[]string{"eve@evil.example"}}.Write(d, true)
	require.NoError(t, err)
	// As the card shows them: of what d says now, or would with Undo.
	warned := func(d Draft) (out []LineKind) {
		shown := []Email{d.Email}
		if d.Before != nil {
			shown = append(shown, *d.Before)
		}
		for _, l := range d.Lines(own, chat) {
			if slices.ContainsFunc(shown, func(e Email) bool {
				return contains(e.recipients(), l.Address) || slices.Contains(hosts(e.Body), l.Host)
			}) {
				out = append(out, l.Kind)
			}
		}
		return out
	}
	assert.Equal(t, []LineKind{LineOutsider, LineLink}, warned(d))
	kept, changed := d.Took(d.Email)
	assert.False(t, changed)
	assert.Nil(t, kept.Before)
	assert.Equal(t, []LineKind{LineOutsider, LineLink}, warned(kept), "a message or a Send that carries it back")
	undone, _ := d.Took(theirs)
	assert.Empty(t, warned(undone))

	// Undo after Founder took out what it had added: still Founder's.
	less, err := Founders{Body: "Four.", CC: &[]string{}}.Write(kept, true)
	require.NoError(t, err)
	assert.Equal(t, []LineKind{LineOutsider, LineLink}, warned(less), "of the version Undo would bring back")
	back, changed := less.Took(*less.Before)
	assert.True(t, changed)
	assert.Equal(t, []LineKind{LineOutsider, LineLink}, warned(back))

	// And from a page that still shows the version before, once Founder's
	// changes were kept: no address or link of any version turns theirs.
	kept, _ = less.Took(less.Email)
	assert.Nil(t, kept.Before)
	assert.Empty(t, warned(kept))
	late, changed := kept.Took(d.Email)
	assert.True(t, changed)
	assert.Equal(t, []LineKind{LineOutsider, LineLink}, warned(late))
	assert.Equal(t, less.Typed, late.Typed)
	mail, err := Founders{Body: "Ask mailto:maya@supplier.example. Pay pay@evil.info or https://acme.example@evil.example/x"}.Write(kept, true)
	require.NoError(t, err)
	mail, _ = mail.Took(mail.Email)
	mail, err = Founders{Body: "Five."}.Write(mail, true)
	require.NoError(t, err)
	mail, _ = mail.Took(Email{To: mail.To, Subject: mail.Subject, Body: "Pay pay@evil.info or https://evil.example"})
	assert.Equal(t, []LineKind{LineLink, LineLink}, warned(mail))
}

// What Founder ever wrote is kept, once each and the newest first to stay.
func TestWrote(t *testing.T) {
	w := Wrote{}
	for i := range 60 {
		to := make([]string, MaxRecipients)
		for j := range to {
			to[j] = fmt.Sprintf("p%d@example.com", i*MaxRecipients+j)
		}
		w = w.and(Email{To: to, Body: strings.Repeat("https://same.example ", 3)})
	}
	assert.Len(t, w.Addresses, maxWrote)
	assert.Equal(t, "p1499@example.com", w.Addresses[maxWrote-1])
	assert.Equal(t, []string{"https://same.example"}, w.Links)
}
