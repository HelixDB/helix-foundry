package gmail

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// An email goes by a draft in its person's Gmail: made (Create), read back
// whole (Raw) and sent as it is (Send). It is the one way that ties a reply
// to its thread for the people it goes to, and a draft can go only once,
// since sending deletes it. No call here is ever tried twice.

var (
	// ErrNoDraft is Gmail having no such draft: it was sent, or deleted.
	ErrNoDraft = errors.New("gmail: no such draft")
	// ErrOtherParts is a draft that holds more than a body, a file say, which
	// Google doesn't give as it is.
	ErrOtherParts = errors.New("gmail: the draft holds more than a body")
	// ErrNotKnown is a send whose answer was lost: the email may have gone,
	// or may still.
	ErrNotKnown = errors.New("gmail: not known whether the email was sent")
)

// Email is what a person sends: plain addresses, a subject and plain text.
type Email struct {
	To, CC        []string
	Subject, Body string
	// ReplyTo is the id of the message it answers; "" for a new email.
	ReplyTo string
}

// An email prints as what it is, never what it says.
func (Email) String() string   { return "gmail email" }
func (Email) GoString() string { return "gmail email" }

// Tool is one of Google's tools a Send calls, which may each ask the person
// first: a closed set.
type Tool string

const (
	ToolCreateDraft Tool = "create_draft"
	ToolSendMessage Tool = "send_message"
)

// Sent is an email Google took: a bounce arrives in the person's inbox.
type Sent struct{ ID, ThreadID string }

// Drafts is one session with Google's Gmail tools as an access token's
// person, for one Send. Each of its calls has the client's timeout of its
// own, within the caller's context.
type Drafts struct {
	client  *Client
	session *mcp.ClientSession
	wire    *guard
}

// Drafts opens a session, which the caller closes.
func (c *Client) Drafts(ctx context.Context, accessToken string) (*Drafts, error) {
	ctx, cancel := c.bounded(ctx)
	defer cancel()
	session, wire, err := c.connect(ctx, accessToken)
	if err != nil {
		return nil, err
	}
	return &Drafts{client: c, session: session, wire: wire}, nil
}

// Close ends the session.
func (d *Drafts) Close() { _ = d.session.Close() }

// draftIDPattern is a draft's id: Google's are like r-8213945012.
var draftIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// Create saves e as a new draft and returns its id; or, as every call here
// that takes an answer, what Google asks the person first. A reply's draft
// also holds the message it answers, quoted.
func (d *Drafts) Create(ctx context.Context, e Email, answer *Answer) (string, *Question, error) {
	args := map[string]any{"to": e.To, "subject": e.Subject, "body": e.Body, "includeSignature": false}
	if len(e.CC) > 0 {
		args["cc"] = e.CC
	}
	if e.ReplyTo != "" {
		args["replyToMessageId"] = e.ReplyTo
	}
	var made wireDraft
	question, err := d.call(ctx, ToolCreateDraft, args, answer, &made)
	switch {
	case err != nil || question != nil:
		return "", question, err
	case !draftIDPattern.MatchString(made.ID):
		return "", nil, Error{Kind: KindMalformed}
	}
	return made.ID, nil, nil
}

// Raw is the draft id whole, as the MIME message Gmail holds: a reply's, as it
// was made, is HTML alone, whose plain text Gmail writes as it sends it.
func (d *Drafts) Raw(ctx context.Context, id string) ([]byte, error) {
	var got wireDraft
	if err := d.get(ctx, id, formatRaw, &got); err != nil {
		return nil, err
	}
	if strings.Contains(got.Raw, ":") {
		// No base64 holds a colon, and every message's headers do.
		return []byte(got.Raw), nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(strings.NewReplacer("+", "-", "/", "_").Replace(got.Raw), "="))
	if err != nil || len(raw) == 0 {
		return nil, Error{Kind: KindMalformed}
	}
	return raw, nil
}

// Exists reads whether Gmail still has the draft id: nil, or ErrNoDraft.
// Sending a draft deletes it, so this is how a send whose answer was lost is
// settled. Any other error says nothing of the draft.
func (d *Drafts) Exists(ctx context.Context, id string) error {
	return d.get(ctx, id, "METADATA_ONLY", &wireDraft{})
}

// Send sends the draft id as it is, once. ErrNotKnown unless Google took it,
// asked, or refused it in so many words.
func (d *Drafts) Send(ctx context.Context, id string, answer *Answer) (Sent, *Question, error) {
	var sent struct {
		ID       string `json:"id"`
		ThreadID string `json:"threadId"`
	}
	question, err := d.call(ctx, ToolSendMessage, map[string]any{argDraft: id}, answer, &sent)
	var e Error
	switch {
	case question != nil:
		return Sent{}, question, nil
	case errors.As(err, &e):
		// Google refused these before it sent anything; after any other
		// failure the email may have gone.
		if e.Kind == KindNeedsApproval || slices.Contains([]int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound,
			http.StatusTooManyRequests}, e.Status) {
			return Sent{}, nil, e
		}
		return Sent{}, nil, ErrNotKnown
	case err != nil:
		return Sent{}, nil, err
	case !IsThreadID(sent.ID):
		return Sent{}, nil, ErrNotKnown
	}
	if !IsThreadID(sent.ThreadID) {
		sent.ThreadID = ""
	}
	return Sent{ID: sent.ID, ThreadID: sent.ThreadID}, nil, nil
}

// wireDraft is what of Google's Draft is read.
type wireDraft struct {
	ID  string `json:"id"`
	Raw string `json:"raw"`
}

// argDraft is the argument that names a draft, argFormat how one is read, and
// formatRaw that it is read whole.
const (
	argDraft  = "draftId"
	argFormat = "messageFormat"
	formatRaw = "RAW"
)

// get reads the draft id in format. A question here is one no one can
// answer: the read is Foundry's own check.
func (d *Drafts) get(ctx context.Context, id, format string, out *wireDraft) error {
	question, err := d.call(ctx, "get_draft", map[string]any{argDraft: id, argFormat: format}, nil, out)
	if question != nil {
		return Error{Kind: KindNeedsApproval}
	}
	return err
}

// noDraft is all Google says of a draft that was sent, or never was: the
// tool's own error, with this text and no error data.
const noDraft = "The requested draft could not be found."

// refusal is a tool's own refusal of the call args made, by Google's error
// data. It alone says of a draft that there is none (ErrNoDraft) or that it
// can't be given whole (ErrOtherParts): an HTTP 404 may be of the server's
// session. No refusal but noDraft is read by its words, which Google may
// change: they are all that tells a draft that went from one still there, so
// without them a send whose answer was lost could never be settled.
func refusal(res *mcp.CallToolResult, args map[string]any) error {
	err := toolError(res)
	if _, names := args[argDraft]; !names {
		return err
	}
	gone := err.Kind == KindNotFound
	if _, data := res.Meta[errorData]; !data && len(res.Content) == 1 {
		text, ok := res.Content[0].(*mcp.TextContent)
		gone = ok && text.Text == noDraft
	}
	switch {
	case gone:
		return ErrNoDraft
	case args[argFormat] == formatRaw && err.Kind == KindRejected && (err.Status == 0 || err.Status == http.StatusBadRequest):
		return ErrOtherParts
	}
	return err
}

// call calls one tool, once, as a caller does. A question for a call that
// carries the person's answer is KindNeedsApproval: the tool never ran, and
// Google won't take the answer it was given. Google naming the call's
// parameters invalid counts as an HTTP 400.
func (d *Drafts) call(ctx context.Context, tool Tool, args map[string]any, answer *Answer, out any) (*Question, error) {
	ctx, cancel := d.client.bounded(ctx)
	defer cancel()
	d.wire.forget()
	res, err := callTool(ctx, d.session, string(tool), args, answer)
	var refused *jsonrpc.Error
	switch {
	case answer != nil && answer.Denies():
		return nil, ErrDenied
	case errors.As(err, &refused) && refused.Code == jsonrpc.CodeInvalidParams && d.wire.status.Load() == 0 && ctx.Err() == nil:
		return nil, Error{Kind: KindRejected, Status: http.StatusBadRequest}
	case err != nil:
		return nil, d.wire.classify(err)
	case res.NeedsInput() && answer != nil:
		return nil, Error{Kind: KindNeedsApproval}
	case res.NeedsInput():
		return questionOf(res)
	case res.IsError:
		return nil, refusal(res, args)
	}
	return nil, decode(res, out)
}
