package gmail

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// maxPages bounds the pages one search follows: Google may answer a short or
// empty page while more follow.
const maxPages = 3

// Query is a search in Gmail's own syntax for at most Limit threads.
type Query struct {
	Query string
	Limit int
}

// Found is what a search answers. More is that Gmail has more, whether or
// not Threads holds any.
type Found struct {
	Threads []Thread
	More    bool
	Omitted Omitted
}

// Thread is a conversation: every message when read (Read), newest first,
// and its newest alone in a search's answer.
type Thread struct {
	ID string
	// Count is how many messages it holds.
	Count    int
	Messages []Message
	// Omitted is what Google kept back of a thread read whole.
	Omitted Omitted
}

// Omitted counts what Google said it kept back, by its reason (SPAM,
// CONFIDENTIAL…). A lower bound: none doesn't mean nothing was.
type Omitted map[string]int

// Message is one email. Everything in it but Date is what someone wrote.
type Message struct {
	// ID is Gmail's, "" when it isn't one: what a reply answers.
	ID string
	// Date is when it was sent; zero when Google's isn't a time.
	Date    time.Time
	From    string
	To      []string
	CC      []string
	Subject string
	Snippet string
	// Names are the display names its headers give, by address in lower case.
	Names map[string]string
	// Sent is Google's label on what the account itself sent. A From line
	// anyone can write says nothing of it.
	Sent bool
	// Body is its plain text, only in a thread read whole.
	Body        string
	Attachments []Attachment
}

// Attachment is a file's name and media type, never its bytes.
type Attachment struct {
	Name string
	Type string
}

// The MCP server's own shapes (tools_list/search_threads and get_thread in
// its reference). Fields it adds are ignored.
type (
	wireFound struct {
		Threads        []wireThread `json:"threads"`
		NextPageToken  string       `json:"nextPageToken"`
		OmittedContent wireOmitted  `json:"omittedContent"`
	}
	wireThread struct {
		ID             string        `json:"id"`
		Messages       []wireMessage `json:"messages"`
		MessageCount   int           `json:"messageCount"`
		OmittedContent wireOmitted   `json:"omittedContent"`
	}
	wireMessage struct {
		ID           string   `json:"id"`
		LabelIDs     []string `json:"labelIds"`
		Date         string   `json:"date"`
		Sender       string   `json:"sender"`
		ToRecipients []string `json:"toRecipients"`
		CCRecipients []string `json:"ccRecipients"`
		Subject      string   `json:"subject"`
		Snippet      string   `json:"snippet"`
		Body         string   `json:"plaintextBody"`
		Attachments  []struct {
			Filename string `json:"filename"`
			MimeType string `json:"mimeType"`
		} `json:"attachments"`
		AddressDisplayNames []struct {
			EmailAddress string `json:"emailAddress"`
			DisplayName  string `json:"displayName"`
		} `json:"addressDisplayNames"`
	}
	wireOmitted struct {
		Counts []struct {
			Reason string `json:"reason"`
			Count  int    `json:"omittedCount"`
		} `json:"omittedReasonCounts"`
	}
)

// Search finds threads as the access token's person, each with its newest
// message only. It follows short pages, at most maxPages.
//
// A Question in place of what it found is Google's for the person: the same
// search, made again with their answer, goes on from it. Only the first page
// asks one. Where Google asks before a later page, or an answered search,
// which is never sent twice, loses one, what was found stands, and More.
func (c *Client) Search(ctx context.Context, accessToken string, q Query, answer *Answer) (Found, *Question, error) {
	var out Found
	var asked *Question
	err := c.session(ctx, accessToken, func(ctx context.Context, call caller) error {
		out, asked = Found{}, nil
		page := ""
		for n := range maxPages {
			args := map[string]any{"query": q.Query, "pageSize": q.Limit - len(out.Threads), "includeTrash": false, "view": "THREAD_VIEW_SUMMARY"}
			if page != "" {
				args["pageToken"] = page
			}
			var found wireFound
			var first *Answer
			if n == 0 {
				first = answer
			}
			question, err := call(ctx, "search_threads", args, first, &found)
			switch {
			case n > 0 && (question != nil || err != nil && answer != nil):
				return nil // More already says what is missing.
			case err != nil:
				return err
			case question != nil:
				asked = question
				return nil
			}
			for _, t := range found.Threads {
				out.Threads = append(out.Threads, t.thread())
			}
			out.Omitted = out.Omitted.with(found.OmittedContent)
			page = found.NextPageToken
			out.More = page != ""
			if page == "" || len(out.Threads) >= q.Limit {
				break
			}
		}
		if len(out.Threads) > q.Limit {
			out.Threads, out.More = out.Threads[:q.Limit], true
		}
		return nil
	})
	if err != nil {
		return Found{}, nil, err
	}
	return out, asked, nil
}

// Read reads the thread id whole as the access token's person, newest
// message first; or, as Search does, returns what Google asks them first.
func (c *Client) Read(ctx context.Context, accessToken, id string, answer *Answer) (Thread, *Question, error) {
	var out Thread
	var asked *Question
	err := c.session(ctx, accessToken, func(ctx context.Context, call caller) error {
		var t wireThread
		var err error
		if asked, err = call(ctx, "get_thread", map[string]any{"threadId": id, "messageFormat": "PLAIN_TEXT"}, answer, &t); err != nil || asked != nil {
			return err
		}
		if t.ID == "" {
			return Error{Kind: KindMalformed}
		}
		out = t.thread()
		return nil
	})
	if err != nil {
		return Thread{}, nil, err
	}
	return out, asked, nil
}

func (t wireThread) thread() Thread {
	out := Thread{ID: t.ID, Count: max(t.MessageCount, len(t.Messages)), Omitted: Omitted(nil).with(t.OmittedContent)}
	for _, m := range t.Messages {
		date, err := time.Parse(time.RFC3339, m.Date)
		if err != nil {
			date = time.Time{}
		}
		msg := Message{Date: date, From: m.Sender, To: m.ToRecipients, CC: m.CCRecipients, Subject: m.Subject, Snippet: m.Snippet, Body: m.Body,
			Sent: slices.Contains(m.LabelIDs, "SENT")}
		if IsThreadID(m.ID) {
			msg.ID = m.ID
		}
		for _, n := range m.AddressDisplayNames {
			if n.EmailAddress == "" || n.DisplayName == "" {
				continue
			}
			if msg.Names == nil {
				msg.Names = map[string]string{}
			}
			msg.Names[strings.ToLower(n.EmailAddress)] = n.DisplayName
		}
		for _, a := range m.Attachments {
			msg.Attachments = append(msg.Attachments, Attachment{Name: a.Filename, Type: a.MimeType})
		}
		out.Messages = append(out.Messages, msg)
	}
	slices.Reverse(out.Messages)
	slices.SortStableFunc(out.Messages, func(a, b Message) int { return b.Date.Compare(a.Date) })
	return out
}

// omissionPattern is a reason as Google names one; any other counts as OTHER.
var omissionPattern = regexp.MustCompile(`^[A-Z_]{1,40}$`)

func (o Omitted) with(w wireOmitted) Omitted {
	for _, c := range w.Counts {
		if c.Count <= 0 {
			continue
		}
		reason := c.Reason
		if !omissionPattern.MatchString(reason) {
			reason = "OTHER"
		}
		if o == nil {
			o = Omitted{}
		}
		o[reason] += c.Count
	}
	return o
}

// caller calls one tool of the server, with the person's answer to what
// Google asked of the same call (nil for none), and reads what it answers
// into out; or returns what Google asks them first, reading nothing. A call
// that refuses is ErrDenied, whatever comes back.
type caller func(ctx context.Context, tool string, args map[string]any, answer *Answer, out any) (*Question, error)

// session runs use in one MCP session as the access token's person, closed
// after it, and once more when Google was away for a moment (502, 503, 504);
// never once it sent a person's answer, which Google may have taken.
func (c *Client) session(ctx context.Context, accessToken string, use func(context.Context, caller) error) error {
	answered, err := c.attempt(ctx, accessToken, use)
	var e Error
	if !answered && errors.As(err, &e) && slices.Contains([]int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout}, e.Status) && ctx.Err() == nil {
		_, err = c.attempt(ctx, accessToken, use)
	}
	return err
}

// attempt is one session, and whether it sent a person's answer.
func (c *Client) attempt(ctx context.Context, accessToken string, use func(context.Context, caller) error) (answered bool, err error) {
	ctx, cancel := c.bounded(ctx)
	defer cancel()
	session, wire, err := c.connect(ctx, accessToken)
	if err != nil {
		return false, err
	}
	defer func() { _ = session.Close() }()
	err = use(ctx, func(ctx context.Context, tool string, args map[string]any, answer *Answer, out any) (*Question, error) {
		answered = answered || answer != nil
		res, err := callTool(ctx, session, tool, args, answer)
		switch {
		case answer != nil && answer.Denies():
			return nil, ErrDenied
		case err != nil:
			return nil, wire.classify(err)
		case res.NeedsInput():
			return questionOf(res)
		case res.IsError:
			return nil, toolError(res)
		}
		return nil, decode(res, out)
	})
	return answered, err
}

// connect opens one MCP session as the access token's person, in a version
// Google can ask its person in, which the caller closes; and its HTTP.
func (c *Client) connect(ctx context.Context, accessToken string) (*mcp.ClientSession, *guard, error) {
	wire := &guard{token: accessToken, endpoint: c.endpoints.MCP, next: c.http.Transport}
	silent := slog.New(slog.DiscardHandler)
	// Google asks its person only a client that says it can show a form, and
	// names it in the question. The SDK is kept from answering by itself.
	client := mcp.NewClient(&mcp.Implementation{Name: "Helix Foundry", Version: "1.0.0"}, &mcp.ClientOptions{Logger: silent,
		Capabilities:   &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{Form: &mcp.FormElicitationCapabilities{}}},
		MultiRoundTrip: &mcp.MultiRoundTripOptions{Disabled: true}})
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: c.endpoints.MCP, HTTPClient: &http.Client{Transport: wire, CheckRedirect: c.http.CheckRedirect},
		DisableStandaloneSSE: true, MaxRetries: -1}, nil)
	if err != nil {
		return nil, nil, wire.classify(err)
	}
	if session.InitializeResult().ProtocolVersion < askingProtocol {
		_ = session.Close()
		// The SDK falls back to an older version when discovering the server
		// fails, a moment's outage too: as one, tried once more by a read.
		return nil, nil, Error{Kind: KindUnavailable, Status: http.StatusServiceUnavailable}
	}
	return session, wire, nil
}

// callTool calls one tool of the server, once, with the person's answer to
// what Google asked of the same call; nil for none.
func callTool(ctx context.Context, session *mcp.ClientSession, tool string, args map[string]any, answer *Answer) (*mcp.CallToolResult, error) {
	params := &mcp.CallToolParams{Name: tool, Arguments: args}
	if answer != nil {
		params.InputResponses, params.RequestState = answer.params(), answer.State
	}
	return session.CallTool(ctx, params)
}

// decode reads a tool's answer: its structured content, else its text, which
// must be a JSON object; {} is an answer with nothing in it.
func decode(res *mcp.CallToolResult, out any) error {
	raw := []byte(nil)
	if res.StructuredContent != nil {
		var err error
		if raw, err = json.Marshal(res.StructuredContent); err != nil {
			return Error{Kind: KindMalformed}
		}
	} else if len(res.Content) == 1 {
		if text, ok := res.Content[0].(*mcp.TextContent); ok {
			raw = []byte(text.Text)
		}
	}
	if raw = bytes.TrimSpace(raw); len(raw) == 0 || raw[0] != '{' || json.Unmarshal(raw, out) != nil {
		return Error{Kind: KindMalformed}
	}
	return nil
}

// errorData is where a tool's own refusal holds Google's error data, if any.
const errorData = "google.com/error"

// toolError classifies a tool's own refusal by its error data, never by its
// words.
func toolError(res *mcp.CallToolResult) Error {
	raw, err := json.Marshal(res.Meta[errorData])
	if err != nil {
		return Error{Kind: KindRejected}
	}
	var meta struct {
		Code    int `json:"code"`
		Details []struct {
			Reason string `json:"reason"`
		} `json:"details"`
	}
	if json.Unmarshal(raw, &meta) != nil || meta.Code == 0 {
		return Error{Kind: KindRejected}
	}
	for _, d := range meta.Details {
		if d.Reason == "AdminPolicyBlock" {
			return Error{Kind: KindBlocked, Status: meta.Code}
		}
	}
	return ofStatus(meta.Code)
}

// guard is one session's HTTP: it sends the person's access token to the MCP
// server alone, bounds each response, and remembers why the session failed,
// which the SDK's errors say only in words that may quote a body.
type guard struct {
	token    string
	endpoint string
	next     http.RoundTripper
	// status is the last response's status when it was an error, else 0.
	status   atomic.Int64
	tooLarge atomic.Bool
	// unreached is that a request got no response.
	unreached atomic.Bool
}

// forget forgets how the last call failed: a session of several calls tells
// each one's failure from the one before.
func (g *guard) forget() {
	g.status.Store(0)
	g.tooLarge.Store(false)
	g.unreached.Store(false)
}

// closeTimeout bounds ending a session, which no one waits on.
const closeTimeout = 2 * time.Second

func (g *guard) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.String() != g.endpoint {
		return nil, Error{Kind: KindRejected}
	}
	if req.Method == http.MethodDelete {
		ctx, cancel := context.WithTimeout(req.Context(), closeTimeout)
		defer cancel()
		req = req.WithContext(ctx)
	}
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+g.token)
	next := g.next
	if next == nil {
		next = http.DefaultTransport
	}
	resp, err := next.RoundTrip(req)
	if err != nil {
		g.unreached.Store(true)
		return nil, Error{Kind: KindUnavailable}
	}
	if resp.StatusCode >= http.StatusBadRequest {
		g.status.Store(int64(resp.StatusCode))
	} else {
		g.status.Store(0)
	}
	resp.Body = &boundedBody{ReadCloser: resp.Body, left: maxResponseBytes, guard: g}
	return resp, nil
}

// classify is why the SDK failed, without its words.
func (g *guard) classify(err error) Error {
	var refused *jsonrpc.Error
	status := int(g.status.Load())
	switch {
	// The SDK then tells the server the call is off, whose answer to that is
	// the status by now: it says nothing of the call.
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return Error{Kind: KindUnavailable}
	case g.tooLarge.Load():
		return Error{Kind: KindTooLarge}
	case g.unreached.Load():
		return Error{Kind: KindUnavailable}
	case errors.As(err, &refused) && refused.Code == mcp.CodeMissingRequiredClientCapabilities:
		return Error{Kind: KindNeedsApproval, Status: status}
	case status != 0:
		return ofStatus(status)
	case refused != nil:
		return Error{Kind: KindRejected}
	}
	var own Error
	if errors.As(err, &own) {
		return own
	}
	return Error{Kind: KindMalformed}
}

// boundedBody is a response's body, which fails past left bytes.
type boundedBody struct {
	io.ReadCloser
	left  int64
	guard *guard
}

func (b *boundedBody) Read(p []byte) (int, error) {
	if b.left <= 0 {
		b.guard.tooLarge.Store(true)
		return 0, Error{Kind: KindTooLarge}
	}
	n, err := b.ReadCloser.Read(p[:min(int64(len(p)), b.left)])
	b.left -= int64(n)
	return n, err
}
