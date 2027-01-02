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
	// Adds is text put after the message quoted under a reply, as no Gmail
	// does today.
	Adds string
	// PlainRaw gives a RAW draft as it is, not in base64.
	PlainRaw bool
	// Asks are the tools whose every call asks its person first, until they
	// choose an "always"; what each answers with is the mailbox's.
	Asks map[string]Asks
	// Tool answers every tool the mailbox hasn't.
	Tool func(name string, args map[string]any) any
}

// Answered is a message a draft may answer: HTML is it as it was formatted,
// its Body's when empty.
type Answered struct {
	ThreadID, Name, From, Body, HTML string
	Date                             time.Time
}

// Draft is an email the mailbox holds, or sent.
type Draft struct {
	ID, From          string
	To, CC, BCC       []string
	Subject           string
	Plain, HTML       string
	ReplyTo, ThreadID string
	// HTMLAlone is a reply's draft as Google makes it: without its plain
	// text, which Google writes as the draft changes or goes.
	HTMLAlone bool
	// Quote is the end of Plain that quotes the message a reply answers.
	Quote string
	File  bool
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

// Edit is the person changing a draft in Gmail, which then writes both parts.
func (m *Mailbox) Edit(id string, change func(*Draft)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.drafts[id]
	d.HTMLAlone = false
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
		d.HTMLAlone = false
		m.sent = append(m.sent, d)
	}
	return ok
}

// NoDraft is all Google answers a call that names a draft it sent, or never
// had.
const NoDraft = "The requested draft could not be found."

// Failed is a tool's own refusal with text alone: none of Google's error data.
func Failed(text string) map[string]any {
	return map[string]any{"isError": true, "content": []any{map[string]any{"type": "text", "text": text}}}
}

// Refused is a tool's own refusal with Google's error data.
func Refused(code int, reason string) map[string]any {
	return map[string]any{"isError": true, "content": []any{map[string]any{"type": "text", "text": reason}},
		"_meta": map[string]any{"google.com/error": map[string]any{"code": code, "details": []any{map[string]any{"reason": reason}}}}}
}

func (m *Mailbox) tool(name string, args map[string]any) any {
	work := map[string]func(map[string]any) any{"create_draft": m.create, "get_draft": m.get, "send_message": m.send}[name]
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
		d.quote(answered, m.Adds)
	}
	m.drafts[d.ID] = d
	return Structured(map[string]any{"id": d.ID, "threadId": d.ThreadID, "viewUrl": "https://mail.example.com/" + d.ID})
}

// quote puts the message a under d's text, then adds, as Google writes it.
func (d *Draft) quote(a Answered, adds string) {
	line, body := "On "+a.Date.Format("Mon, Jan 02, 2006 3:04 PM")+", "+a.Name+" ", a.HTML
	if body == "" {
		body = `<div dir="ltr">` + asHTML(a.Body) + `</div>`
	}
	d.HTMLAlone = true
	d.HTML = `<html><body><div dir="auto">` + asHTML(d.Plain) + `</div></body></html><br><div class="gmail_extra"><div>` + asHTML(line) +
		`&lt;` + a.From + `&gt; wrote:<br><blockquote class="gmail_quote" style="margin:0 0 0 .8ex;border-left:1px #ccc solid;padding-left:1ex">` +
		body + `</blockquote></div></div>` + asHTML(adds)
	d.Quote = "\n\n" + line + "<\n" + a.From + "> wrote:\n\n> " + strings.ReplaceAll(a.Body, "\n", "\n> ") + "\n>"
	if adds != "" {
		d.Quote += "\n\n" + adds
	}
	d.Plain += d.Quote
}

func (m *Mailbox) get(args map[string]any) any {
	id, _ := args["draftId"].(string)
	d, ok := m.drafts[id]
	if !ok {
		return Failed(NoDraft)
	}
	out := map[string]any{"id": d.ID, "threadId": d.ThreadID, "sender": d.From, "toRecipients": d.To, "ccRecipients": d.CC, "bccRecipients": d.BCC}
	switch args["messageFormat"] {
	case "METADATA_ONLY":
	case "RAW":
		if d.File {
			return Failed("The draft can't be read in this format.")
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
	case len(args) != 1:
		return Refused(400, "INVALID_ARGUMENT")
	case !ok:
		return Failed(NoDraft)
	}
	delete(m.drafts, id)
	d.HTMLAlone = false
	m.sent = append(m.sent, d)
	thread := d.ThreadID
	if thread == "" {
		thread = fmt.Sprintf("f%x", len(m.sent))
	}
	return Structured(map[string]any{"id": fmt.Sprintf("e%x", len(m.sent)), "threadId": thread, "labelIds": []string{"SENT"}, "viewUrl": "https://mail.example.com/sent"})
}

// MIME is the draft as Google gives it, whole.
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
	switch {
	case d.HTMLAlone:
		b.WriteString("Content-Type: multipart/mixed; boundary=\"b0\"\r\n\r\n--b0\r\n")
		part("text/html", d.HTML)
		b.WriteString("--b0--\r\n")
		return b.String()
	case d.HTML == "":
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
