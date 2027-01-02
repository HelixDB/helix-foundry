// Package gmaildraft is the email Founder drafts for a person: what one
// holds, sealed, in foundry_gmail_drafts, how the person's and Founder's
// versions of it follow each other, what no text of it may hide (Clean), and
// what its card points out before the person sends it (Draft.Lines).
package gmaildraft

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/helixdb/helix-foundry/backend/gmail"
	"github.com/helixdb/helix-foundry/backend/pkg/secretbox"
	"github.com/helixdb/helix-foundry/backend/pkg/weblink"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

const (
	// MaxRecipients bounds To and Cc together, MaxSubject the subject of a
	// new email (a reply's is its thread's), MaxBody the body and maxWhy
	// Founder's words on it, in characters.
	MaxRecipients = 25
	MaxSubject    = 200
	MaxBody       = 10_000
	maxWhy        = 300
	// MaxBelow is the most text under the body that a card shows, in bytes.
	MaxBelow = 256 << 10
	// maxThreadSubject and maxTyped cut what a reply's thread and a field
	// being typed in may hold.
	maxThreadSubject = 900
	maxTyped         = 320
	maxPeople        = 200
	// maxWrote is how many addresses and links Founder wrote are kept, the
	// newest.
	maxWrote = 1000
)

// Email is what the person sends.
type Email struct {
	To      []string `json:"to"`
	CC      []string `json:"cc,omitempty"`
	Subject string   `json:"subject"`
	Body    string   `json:"body"`
}

// An email, and a draft, print as what they are, never what they say.
func (Email) String() string   { return "gmail email" }
func (Email) GoString() string { return "gmail email" }
func (Draft) String() string   { return "gmail draft" }
func (Draft) GoString() string { return "gmail draft" }

func (e Email) equal(o Email) bool {
	return slices.Equal(e.To, o.To) && slices.Equal(e.CC, o.CC) && e.Subject == o.Subject && e.Body == o.Body
}

// recipients are its addresses, To's then Cc's.
func (e Email) recipients() []string { return slices.Concat(e.To, e.CC) }

// Person is someone in the thread a reply answers.
type Person struct {
	Address string `json:"address"`
	Name    string `json:"name,omitempty"`
	// WroteTo is that the person themselves wrote to them in the thread, by
	// Google's own label on what they sent.
	WroteTo bool `json:"wrote_to,omitempty"`
}

// Typed are the addresses and links the person wrote themselves, in lower
// case: whole ones only.
type Typed struct {
	Addresses []string `json:"addresses,omitempty"`
	Hosts     []string `json:"hosts,omitempty"`
}

// Wrote are the addresses and links of every version Founder wrote: an older
// one a page still shows may bring one back, which is no more its person's
// than it was.
type Wrote struct {
	Addresses []string `json:"addresses,omitempty"`
	// Links are whole: a web address of the host alone, or an email address.
	Links []string `json:"links,omitempty"`
}

// and is w with the version e.
func (w Wrote) and(e Email) Wrote {
	out := Wrote{Addresses: slices.Clone(w.Addresses), Links: slices.Clone(w.Links)}
	for _, a := range e.recipients() {
		if !contains(out.Addresses, a) {
			out.Addresses = append(out.Addresses, a)
		}
	}
	for _, match := range weblink.Pattern.FindAllString(e.Body, -1) {
		var links []string
		// Lines tells an address of someone here from a link.
		if a := addresses.FindString(match); a != "" && !strings.Contains(match, "://") {
			links = append(links, strings.TrimRight(a, "."))
		} else {
			for _, h := range hosts(match) {
				links = append(links, "https://"+h)
			}
		}
		for _, l := range links {
			if !contains(out.Links, l) {
				out.Links = append(out.Links, l)
			}
		}
	}
	out.Addresses, out.Links = out.Addresses[max(0, len(out.Addresses)-maxWrote):], out.Links[max(0, len(out.Links)-maxWrote):]
	return out
}

// version is w as one version of an email that holds it all.
func (w Wrote) version() Email { return Email{To: w.Addresses, Body: strings.Join(w.Links, " ")} }

// Draft is what an email Founder drafted holds, as its row seals it.
type Draft struct {
	// MailThreadID and ReplyTo are the thread and the message a reply
	// answers, and People who is in that thread, the account's own address
	// too; empty for a new email.
	MailThreadID string   `json:"mail_thread_id,omitempty"`
	ReplyTo      string   `json:"reply_to,omitempty"`
	People       []Person `json:"people,omitempty"`
	Email
	// Below is the text the card shows under the body: of a reply, the
	// message it answers, which Gmail quotes there, until a Send finds Gmail
	// puts something else there, then all of that.
	Below string `json:"below,omitempty"`
	// Why is Founder's word on it.
	Why string `json:"why,omitempty"`
	// Typed is what the person added on the card.
	Typed Typed `json:"typed,omitzero"`
	// Wrote is what Founder ever wrote in it.
	Wrote Wrote `json:"wrote,omitzero"`
	// Before is the last version the person had, only while Founder has
	// changed it since.
	Before *Email `json:"before,omitempty"`
	// Edited is that the person changed what Founder last wrote, and Steer
	// that their last message is about this draft: both for Founder.
	Edited bool `json:"edited,omitempty"`
	Steer  bool `json:"steer,omitempty"`
	// Copies is that an older draft of it stayed in their Gmail.
	Copies bool `json:"copies,omitempty"`
	// MaybeSent is that a version of it was gone from their Gmail when Foundry
	// looked: it was sent, or they deleted it.
	MaybeSent bool `json:"maybe_sent,omitempty"`
	// SentThreadID is the thread it was sent in, "" when only the draft's
	// absence from their Gmail says it was.
	SentThreadID string `json:"sent_thread_id,omitempty"`
}

// Seal seals d for the row id.
func (d Draft) Seal(keys *secretbox.Keyring, id string) (model.GmailSealed, error) {
	raw, err := json.Marshal(d)
	if err != nil {
		return model.GmailSealed{}, err
	}
	sealed, keyID, err := keys.Seal(raw, model.GmailDraftContext(id))
	if err != nil {
		return model.GmailSealed{}, fmt.Errorf("seal an email draft: %w", err)
	}
	return model.GmailSealed{Sealed: sealed, KeyID: keyID}, nil
}

// Open opens what the row holds.
func Open(keys *secretbox.Keyring, row *model.GmailDraft) (Draft, error) {
	raw, err := keys.Open(row.Email.Sealed, row.Email.KeyID, model.GmailDraftContext(row.ID))
	if err != nil {
		return Draft{}, fmt.Errorf("open email draft %s: %w", row.ID, err)
	}
	var d Draft
	if json.Unmarshal(raw, &d) != nil {
		// The decoder's error may quote it.
		return Draft{}, fmt.Errorf("email draft %s can't be read", row.ID)
	}
	return d, nil
}

// Refusal is why Founder's own words can't be a draft: fixed ones, for the
// model, which hold nothing of the email.
type Refusal string

func (r Refusal) Error() string { return string(r) }

// Leaves is d once its email changes or is given up: a draft of it row has in
// the person's Gmail, or may have, stays there, where Foundry can't delete it.
func (d Draft) Leaves(row *model.GmailDraft) Draft {
	d.Copies = d.Copies || row.GoogleID != "" || row.Refusal == model.GmailRefusalAwayCopied
	return d
}

// Reply reports whether d answers a message.
func (d Draft) Reply() bool { return d.ReplyTo != "" }

// Google is d's email as Google is given it.
func (d Draft) Google() gmail.Email {
	return gmail.Email{To: d.To, CC: d.CC, Subject: d.Subject, Body: d.Body, ReplyTo: d.ReplyTo}
}

// Answering is a reply to the newest message of thread, read whole as the
// account own, with no words yet: to who wrote it, or, when that was the
// person, to whom they wrote. An error is a Refusal.
func Answering(thread gmail.Thread, own string) (Draft, error) {
	if len(thread.Messages) == 0 || thread.Messages[0].ID == "" || !gmail.IsThreadID(thread.ID) {
		return Draft{}, Refusal("That thread can't be answered here: tell the person to answer it in Gmail")
	}
	newest := thread.Messages[0]
	d := Draft{MailThreadID: thread.ID, ReplyTo: newest.ID, Below: strings.TrimSpace(Clean(newest.Body))}
	if len(d.Below) > MaxBelow {
		return Draft{}, Refusal("That email is too long to answer here: tell the person to answer it in Gmail")
	}
	wrote := newest.Sent || strings.EqualFold(address(newest.From), own)
	to := []string{newest.From}
	if wrote {
		to = newest.To
	}
	for _, person := range to {
		if a := address(person); a != "" && !contains(d.To, a) && len(d.To) < MaxRecipients && (!strings.EqualFold(a, own) || len(to) == 1) {
			d.To = append(d.To, a)
		}
	}
	d.Subject = cutTo(Clean(oneLine(newest.Subject)), maxThreadSubject)
	if !strings.HasPrefix(strings.ToLower(d.Subject), "re:") {
		d.Subject = strings.TrimSpace("Re: " + d.Subject)
	}
	for _, m := range thread.Messages {
		for _, person := range slices.Concat([]string{m.From}, m.To, m.CC) {
			a := address(person)
			if a == "" {
				continue
			}
			i := slices.IndexFunc(d.People, func(p Person) bool { return strings.EqualFold(p.Address, a) })
			if i < 0 {
				if len(d.People) == maxPeople {
					continue
				}
				i, d.People = len(d.People), append(d.People, Person{Address: a})
			}
			if d.People[i].Name == "" {
				name := m.Names[strings.ToLower(a)]
				if parsed, err := mail.ParseAddress(person); name == "" && err == nil {
					name = parsed.Name
				}
				d.People[i].Name = cutTo(Clean(oneLine(name)), MaxSubject)
			}
			d.People[i].WroteTo = d.People[i].WroteTo || m.Sent && !strings.EqualFold(address(m.From), a)
		}
	}
	return d, nil
}

// Shows reports whether the card shows what a draft of d in the person's
// Gmail holds under the body: nothing, the very text below it, or Gmail's
// quote of the message below it, under a line that names someone in the
// thread. The quote has that message's pictures and links too, which its text
// below may not, but the same words; of a message with no text the card shows
// nothing at all. Its plain text, when the draft has one, is the text below.
func (d Draft) Shows(added gmail.Added) bool {
	if text := Clean(added.Text); strings.TrimSpace(text) == "" || gmail.SameText(text, d.Below) {
		return true
	}
	q := added.Quote
	return q != nil && d.Below != "" && (q.Text == "" || gmail.SameText(Clean(q.Text), d.Below)) && (q.Formatted == "" && q.Text != "" || gmail.SameWords(d.Below, Clean(q.Formatted))) &&
		slices.ContainsFunc(d.People, func(p Person) bool { return strings.EqualFold(p.Address, q.From) })
}

// Founders is an email as Founder writes it: a field nil is one it left out.
type Founders struct {
	To, CC  *[]string
	Subject *string
	Body    string
	Why     string
}

// Write is base with what Founder wrote in it, cleaned; what it left out stays.
// Of a draft held already, the version the person had is kept as Before,
// through every change until they answer. An error is a Refusal.
func (f Founders) Write(base Draft, held bool) (Draft, error) {
	out := base
	if f.Subject != nil {
		if base.Reply() {
			return Draft{}, Refusal("A reply keeps its thread's subject: leave subject out")
		}
		out.Subject = cleanFounders(oneLine(*f.Subject))
	}
	for _, field := range []struct {
		given *[]string
		into  *[]string
	}{{f.To, &out.To}, {f.CC, &out.CC}} {
		if field.given == nil {
			continue
		}
		var list []string
		for _, a := range *field.given {
			a = strings.TrimSpace(a)
			if !IsAddress(a) {
				return Draft{}, Refusal("to and cc hold plain email addresses, such as maya@example.com, and nothing else")
			}
			if !contains(list, a) {
				list = append(list, a)
			}
		}
		*field.into = list
	}
	// In To and Cc both, an address is in To.
	out.CC = slices.DeleteFunc(slices.Clone(out.CC), func(a string) bool { return contains(out.To, a) })
	out.Body, out.Why = cleanFounders(f.Body), why(f.Why)
	switch {
	case len(out.To) == 0:
		return Draft{}, Refusal("Say who it goes to, in to")
	case len(out.recipients()) > MaxRecipients:
		return Draft{}, Refusal(fmt.Sprintf("An email goes to at most %d addresses in all", MaxRecipients))
	case out.Body == "":
		return Draft{}, Refusal("body holds the email's words")
	case utf8.RuneCountInString(out.Body) > MaxBody:
		return Draft{}, Refusal(fmt.Sprintf("body is at most %d characters", MaxBody))
	case !out.Reply() && (out.Subject == "" || utf8.RuneCountInString(out.Subject) > MaxSubject):
		return Draft{}, Refusal(fmt.Sprintf("A new email has a subject of 1 to %d characters", MaxSubject))
	}
	if held && base.Before == nil {
		before := base.Email
		out.Before = &before
	}
	if out.Before != nil && out.Before.equal(out.Email) {
		out.Before = nil
	}
	out.Edited, out.Steer, out.Wrote = false, false, base.Wrote.and(out.Email)
	return out, nil
}

// why is Founder's word on its draft: one line, without a link.
func why(s string) string {
	return cutTo(strings.TrimSpace(weblink.Pattern.ReplaceAllString(cleanFounders(oneLine(s)), "[link]")), maxWhy)
}

// ErrEmail is a person's version of an email no page of Foundry's sends.
var ErrEmail = errors.New("an email has at most 25 recipients, a subject of one line and 200 characters and a body of 10,000")

// ErrUnsendable is an email that can't go as it is.
var ErrUnsendable = errors.New("an email needs a body and plain addresses in To and Cc, each of them once")

// Given is the person's version of d's email, cleaned, as they left the
// card's fields: an address may be half typed, and anything empty.
func (d Draft) Given(e Email) (Email, error) {
	out := Email{Subject: Clean(oneLine(e.Subject)), Body: Clean(e.Body)}
	for _, field := range []struct {
		given []string
		into  *[]string
	}{{e.To, &out.To}, {e.CC, &out.CC}} {
		for _, a := range field.given {
			if a = strings.TrimSpace(Clean(oneLine(a))); utf8.RuneCountInString(a) > maxTyped {
				return Email{}, ErrEmail
			} else if a != "" {
				*field.into = append(*field.into, a)
			}
		}
	}
	switch {
	case len(out.recipients()) > MaxRecipients, utf8.RuneCountInString(out.Body) > MaxBody,
		!d.Reply() && utf8.RuneCountInString(out.Subject) > MaxSubject:
		return Email{}, ErrEmail
	case d.Reply():
		// The card doesn't offer it.
		out.Subject = d.Subject
	}
	return out, nil
}

// Sendable checks that e can go: as ErrUnsendable says.
func (e Email) Sendable() error {
	all := e.recipients()
	for i, a := range all {
		if !IsAddress(a) || contains(all[:i], a) {
			return ErrUnsendable
		}
	}
	if len(e.To) == 0 || strings.TrimSpace(e.Body) == "" {
		return ErrUnsendable
	}
	return nil
}

// Took is d once its person sent e, their version of it, with a message or a
// Send, and whether the email itself changed. What they added themselves is
// theirs from then on: the addresses and links that are in neither d, nor the
// version Founder changed, nor any it wrote.
func (d Draft) Took(e Email) (Draft, bool) {
	out, changed := d, !d.equal(e)
	ours := []Email{d.Email, d.Wrote.version()}
	if d.Before != nil {
		ours = append(ours, *d.Before)
	}
	var known Typed
	for _, o := range ours {
		known.Addresses = append(known.Addresses, o.recipients()...)
		known.Hosts = append(known.Hosts, hosts(o.Body)...)
	}
	out.Typed = Typed{Addresses: slices.Clone(d.Typed.Addresses), Hosts: slices.Clone(d.Typed.Hosts)}
	for _, a := range e.recipients() {
		if a = strings.ToLower(a); IsAddress(a) && !contains(known.Addresses, a) && !contains(out.Typed.Addresses, a) {
			out.Typed.Addresses = append(out.Typed.Addresses, a)
		}
	}
	for _, h := range hosts(e.Body) {
		if !slices.Contains(known.Hosts, h) && !slices.Contains(out.Typed.Hosts, h) {
			out.Typed.Hosts = append(out.Typed.Hosts, h)
		}
	}
	out.Email, out.Before, out.Edited = e, nil, d.Edited || changed
	return out, changed
}

// Sent is what d keeps once it was sent: who it went to, its subject and,
// when Google said, its thread.
func (d Draft) Sent(threadID string) Draft {
	return Draft{Email: Email{To: d.To, CC: d.CC, Subject: d.Subject}, Copies: d.Copies, SentThreadID: threadID}
}

// Done is what d keeps once its person is done with it unsent: the email.
func (d Draft) Done() Draft {
	return Draft{Email: d.Email, Copies: d.Copies}
}

// addressPattern is a plain address anyone could be sent an email at.
var addressPattern = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+/=?^_`{|}~-]+(?:\\.[A-Za-z0-9!#$%&'*+/=?^_`{|}~-]+)*@(?:[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?\\.)+(?:[A-Za-z]{2,63}|[Xx][Nn]--[A-Za-z0-9-]{1,59})$")

// IsAddress reports whether s is a plain email address, in ASCII.
func IsAddress(s string) bool {
	local, _, _ := strings.Cut(s, "@")
	return len(s) <= 254 && len(local) <= 64 && addressPattern.MatchString(s)
}

// address is the plain address of a header's person, "" for none that can be
// written to.
func address(person string) string {
	person = strings.TrimSpace(person)
	if parsed, err := mail.ParseAddress(person); err == nil {
		person = parsed.Address
	}
	if !IsAddress(person) {
		return ""
	}
	return person
}

// contains reports whether list holds the address a, case aside.
func contains(list []string, a string) bool {
	return slices.ContainsFunc(list, func(o string) bool { return strings.EqualFold(o, a) })
}

// cutTo is s in at most most characters, with an ellipsis when cut.
func cutTo(s string, most int) string {
	if utf8.RuneCountInString(s) <= most {
		return s
	}
	return strings.TrimSpace(string([]rune(s)[:most-1])) + "…"
}
