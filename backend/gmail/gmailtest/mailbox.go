package gmailtest

import (
	"encoding/base64"
	"fmt"
	"html"
	"maps"
	"mime"
	"mime/quotedprintable"
	"slices"
	"strings"
	"sync"
	"time"
)

// Mailbox is one Gmail account's drafts and sent mail behind Google's tools,
// as its MCP server's reference describes them. Set its fields before the
// call they change.
type Mailbox struct {
	google *Google

	mu       sync.Mutex
	messages map[string]Answered
	drafts   map[string]Draft
	sent     []Draft
	next     int
	faults   map[string][]Fault

	// Address is the account's, and From, when set, what its emails are from.
	Address, From string
	// KeepsQuote has update_draft keep the message quoted under a reply.
	KeepsQuote bool
	// PlainRaw gives a RAW draft as it is, not in base64.
	PlainRaw bool
	// Asks are the tools whose every call asks its person first, until they
	// choose an "always"; what each answers with is the mailbox's.
	Asks map[string]Asks
	// Tool answers every tool the mailbox hasn't.
	Tool func(name string, args map[string]any) any
}

// Answered is a message a draft may answer.
type Answered struct {
	ThreadID, From, Body string
	Date                 time.Time
}

// Draft is an email the mailbox holds, or sent.
type Draft struct {
	ID, From          string
	To, CC, BCC       []string
	Subject           string
	Plain, HTML       string
	ReplyTo, ThreadID string
	Quote             string
	File              bool
}

// Fault is what one call of a tool does in place of answering: Instead of
// doing its work it answers Instead; or it does it, and answers Lost. Wait is
// how long either takes to come.
type Fault struct {
	Instead, Lost any
	Wait          time.Duration
}

// Mailbox puts a mailbox for address behind g's tools.
func (g *Google) Mailbox(address string) *Mailbox {
	m := &Mailbox{google: g, Address: address, messages: map[string]Answered{}, drafts: map[string]Draft{}, faults: map[string][]Fault{}, Asks: map[string]Asks{}}
	g.Tool = m.tool
	return m
}

// Receive puts a message a reply can answer in the mailbox.
func (m *Mailbox) Receive(id string, a Answered) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.messages[id] = a
}

// Fail has the next calls of tool each go wrong, in order.
func (m *Mailbox) Fail(tool string, faults ...Fault) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.faults[tool] = append(m.faults[tool], faults...)
}

// Sent is what went, in order.
func (m *Mailbox) Sent() []Draft {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.sent)
}

// Drafts are the drafts it holds, by id.
func (m *Mailbox) Drafts() map[string]Draft {
	m.mu.Lock()
	defer m.mu.Unlock()
	return maps.Clone(m.drafts)
}

// Edit is the person changing a draft in Gmail.
func (m *Mailbox) Edit(id string, change func(*Draft)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.drafts[id]
	change(&d)
	m.drafts[id] = d
}

// Delete is the person deleting a draft in Gmail.
func (m *Mailbox) Delete(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.drafts, id)
}

// Deliver is a send of the draft id landing now, whatever its call was
// answered; false when the draft is gone.
func (m *Mailbox) Deliver(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.drafts[id]
	if ok {
		delete(m.drafts, id)
		m.sent = append(m.sent, d)
	}
	return ok
}

// Refused is a tool's own refusal with Google's error data.
func Refused(code int, reason string) map[string]any {
	return map[string]any{"isError": true, "content": []any{map[string]any{"type": "text", "text": reason}},
		"_meta": map[string]any{"google.com/error": map[string]any{"code": code, "details": []any{map[string]any{"reason": reason}}}}}
}

func (m *Mailbox) tool(name string, args map[string]any) any {
	work := map[string]func(map[string]any) any{"create_draft": m.create, "update_draft": m.update, "get_draft": m.get, "send_message": m.send}[name]
	if work == nil {
		if m.Tool == nil {
			return Answer{Code: -32602, Message: "unknown tool"}
		}
		return m.Tool(name, args)
	}
	do := func() any {
		m.mu.Lock()
		var fault Fault
		if queued := m.faults[name]; len(queued) > 0 {
			fault, m.faults[name] = queued[0], queued[1:]
		}
		var result any
		if result = fault.Instead; result == nil {
			result = work(args)
			if fault.Lost != nil {
				result = fault.Lost
			}
		}
		m.mu.Unlock()
		time.Sleep(fault.Wait)
		return result
	}
	m.mu.Lock()
	asks, ok := m.Asks[name]
	m.mu.Unlock()
	if !ok {
		return do()
	}
	if len(asks.Choices) == 0 {
		asks.Choices = SendChoices
	}
	asks.Then, asks.OnAlways = do, func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		delete(m.Asks, name)
	}
	return asks
}

// allowed reports whether the last request's account granted sending.
func (m *Mailbox) allowed() bool {
	m.google.mu.Lock()
	bearer := m.google.Bearers[len(m.google.Bearers)-1]
	m.google.mu.Unlock()
	return m.google.granted(bearer, ScopeSend)
}

func (m *Mailbox) create(args map[string]any) any {
	if !m.allowed() {
		return Refused(403, "requires draft permissions")
	}
	m.next++
	d := Draft{ID: fmt.Sprintf("r-%d", m.next), From: m.From, To: texts(args["to"]), CC: texts(args["cc"]), BCC: texts(args["bcc"])}
	if d.From == "" {
		d.From = m.Address
	}
	d.Subject, _ = args["subject"].(string)
	d.Plain, _ = args["body"].(string)
	if id, _ := args["replyToMessageId"].(string); id != "" {
		answered, ok := m.messages[id]
		if !ok {
			return Refused(404, "no such message")
		}
		d.ReplyTo, d.ThreadID = id, answered.ThreadID
		wrote := "On " + answered.Date.Format("Mon, Jan 2, 2006 at 3:04 PM") + " " + answered.From + " wrote:"
		d.Quote = "\n\n" + wrote + "\n> " + strings.ReplaceAll(answered.Body, "\n", "\n> ")
		d.HTML = `<div dir="ltr">` + asHTML(d.Plain) + `</div><br><div class="gmail_quote"><div class="gmail_attr">` + asHTML(wrote) +
			`<br></div><blockquote class="gmail_quote">` + asHTML(answered.Body) + `</blockquote></div>`
		d.Plain += d.Quote
	}
	m.drafts[d.ID] = d
	return Structured(map[string]any{"id": d.ID, "threadId": d.ThreadID, "viewUrl": "https://mail.example.com/" + d.ID})
}

// update merges, as Google's does: a field left out or empty stays, a body
// clears the HTML, and files go.
func (m *Mailbox) update(args map[string]any) any {
	id, _ := args["draftId"].(string)
	d, ok := m.drafts[id]
	switch {
	case !m.allowed():
		return Refused(403, "requires draft permissions")
	case !ok:
		return Refused(404, "no such draft")
	}
	for field, into := range map[string]*[]string{"to": &d.To, "cc": &d.CC, "bcc": &d.BCC} {
		if given := texts(args[field]); len(given) > 0 {
			*into = given
		}
	}
	if subject, _ := args["subject"].(string); subject != "" {
		d.Subject = subject
	}
	if body, _ := args["body"].(string); body != "" && !m.KeepsQuote {
		d.Plain, d.HTML = body, ""
	}
	d.File = false
	m.drafts[id] = d
	return Structured(map[string]any{"id": d.ID, "threadId": d.ThreadID})
}

func (m *Mailbox) get(args map[string]any) any {
	id, _ := args["draftId"].(string)
	d, ok := m.drafts[id]
	if !ok {
		return Refused(404, "no such draft")
	}
	out := map[string]any{"id": d.ID, "threadId": d.ThreadID, "sender": d.From, "toRecipients": d.To, "ccRecipients": d.CC, "bccRecipients": d.BCC}
	switch args["messageFormat"] {
	case "METADATA_ONLY":
	case "RAW":
		if d.File {
			return Refused(400, "INVALID_ARGUMENT")
		}
		raw := d.MIME()
		if !m.PlainRaw {
			raw = base64.URLEncoding.EncodeToString([]byte(raw))
		}
		out = map[string]any{"id": d.ID, "raw": raw}
	default:
		out["subject"], out["plaintextBody"] = d.Subject, d.Plain
	}
	return Structured(out)
}

// send sends a draft as it is, which deletes it.
func (m *Mailbox) send(args map[string]any) any {
	id, _ := args["draftId"].(string)
	d, ok := m.drafts[id]
	switch {
	case !m.allowed():
		return Refused(403, "requires draft send permissions")
	case len(args) != 1 || !ok:
		return Refused(404, "no such draft")
	}
	delete(m.drafts, id)
	m.sent = append(m.sent, d)
	thread := d.ThreadID
	if thread == "" {
		thread = fmt.Sprintf("f%x", len(m.sent))
	}
	return Structured(map[string]any{"id": fmt.Sprintf("e%x", len(m.sent)), "threadId": thread, "labelIds": []string{"SENT"}, "viewUrl": "https://mail.example.com/sent"})
}

// MIME is the draft as the message that would go.
func (d Draft) MIME() string {
	var b strings.Builder
	header := func(name, value string) {
		if value != "" {
			b.WriteString(name + ": " + value + "\r\n")
		}
	}
	header("MIME-Version", "1.0")
	header("From", "The Person <"+d.From+">")
	header("To", strings.Join(d.To, ",\r\n "))
	header("Cc", strings.Join(d.CC, ", "))
	header("Bcc", strings.Join(d.BCC, ", "))
	header("Subject", mime.QEncoding.Encode("utf-8", d.Subject))
	if d.ReplyTo != "" {
		header("In-Reply-To", "<"+d.ReplyTo+"@mail.example.com>")
		header("References", "<"+d.ReplyTo+"@mail.example.com>")
	}
	part := func(mediaType, text string) {
		b.WriteString("Content-Type: " + mediaType + "; charset=\"UTF-8\"\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")
		w := quotedprintable.NewWriter(&b)
		_, _ = w.Write([]byte(strings.ReplaceAll(text, "\n", "\r\n")))
		_ = w.Close()
		b.WriteString("\r\n")
	}
	if d.HTML == "" {
		part("text/plain", d.Plain)
		return b.String()
	}
	b.WriteString("Content-Type: multipart/alternative; boundary=\"b0\"\r\n\r\n--b0\r\n")
	part("text/plain", d.Plain)
	b.WriteString("--b0\r\n")
	part("text/html", d.HTML)
	b.WriteString("--b0--\r\n")
	return b.String()
}

func asHTML(text string) string { return strings.ReplaceAll(html.EscapeString(text), "\n", "<br>") }

func texts(v any) []string {
	var out []string
	list, _ := v.([]any)
	for _, item := range list {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
