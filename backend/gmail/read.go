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
	// Date is when it was sent; zero when Google's isn't a time.
	Date    time.Time
	From    string
	To      []string
	CC      []string
	Subject string
	Snippet string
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
func (c *Client) Search(ctx context.Context, accessToken string, q Query) (Found, error) {
	var out Found
	err := c.session(ctx, accessToken, func(ctx context.Context, call caller) error {
		out = Found{}
		page := ""
		for range maxPages {
			args := map[string]any{"query": q.Query, "pageSize": q.Limit - len(out.Threads), "includeTrash": false, "view": "THREAD_VIEW_SUMMARY"}
			if page != "" {
				args["pageToken"] = page
			}
			var found wireFound
			if err := call(ctx, "search_threads", args, &found); err != nil {
				return err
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
		return Found{}, err
	}
	return out, nil
}

// Read reads the thread id whole as the access token's person, newest
// message first.
func (c *Client) Read(ctx context.Context, accessToken, id string) (Thread, error) {
	var out Thread
	err := c.session(ctx, accessToken, func(ctx context.Context, call caller) error {
		var t wireThread
		if err := call(ctx, "get_thread", map[string]any{"threadId": id, "messageFormat": "PLAIN_TEXT"}, &t); err != nil {
			return err
		}
		if t.ID == "" {
			return Error{Kind: KindMalformed}
		}
		out = t.thread()
		return nil
	})
	if err != nil {
		return Thread{}, err
	}
	return out, nil
}

func (t wireThread) thread() Thread {
	out := Thread{ID: t.ID, Count: max(t.MessageCount, len(t.Messages)), Omitted: Omitted(nil).with(t.OmittedContent)}
	for _, m := range t.Messages {
		date, err := time.Parse(time.RFC3339, m.Date)
		if err != nil {
			date = time.Time{}
		}
		msg := Message{Date: date, From: m.Sender, To: m.ToRecipients, CC: m.CCRecipients, Subject: m.Subject, Snippet: m.Snippet, Body: m.Body}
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

// caller calls one tool of the server and reads its answer into out.
type caller func(ctx context.Context, tool string, args map[string]any, out any) error

// session runs use in one MCP session as the access token's person, closed
// after it, and once more when Google was away for a moment (502, 503, 504).
func (c *Client) session(ctx context.Context, accessToken string, use func(context.Context, caller) error) error {
	err := c.attempt(ctx, accessToken, use)
	var e Error
	if errors.As(err, &e) && slices.Contains([]int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout}, e.Status) && ctx.Err() == nil {
		err = c.attempt(ctx, accessToken, use)
	}
	return err
}

func (c *Client) attempt(ctx context.Context, accessToken string, use func(context.Context, caller) error) error {
	ctx, cancel := c.bounded(ctx)
	defer cancel()
	wire := &guard{token: accessToken, endpoint: c.endpoints.MCP, next: c.http.Transport}
	silent := slog.New(slog.DiscardHandler)
	// No capability at all: Foundry can't show a person Google's approval
	// form, so a read that needs one is refused (KindNeedsApproval).
	client := mcp.NewClient(&mcp.Implementation{Name: "helix-foundry", Version: "1.0.0"},
		&mcp.ClientOptions{Logger: silent, Capabilities: &mcp.ClientCapabilities{}})
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: c.endpoints.MCP, HTTPClient: &http.Client{Transport: wire, CheckRedirect: c.http.CheckRedirect},
		DisableStandaloneSSE: true, MaxRetries: -1}, nil)
	if err != nil {
		return wire.classify(err)
	}
	defer func() { _ = session.Close() }()
	return use(ctx, func(ctx context.Context, tool string, args map[string]any, out any) error {
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			return wire.classify(err)
		}
		if res.IsError {
			return toolError(res)
		}
		return decode(res, out)
	})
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

// toolError classifies a tool's own refusal by the error metadata Google
// attaches, never by its words.
func toolError(res *mcp.CallToolResult) Error {
	raw, err := json.Marshal(res.Meta["google.com/error"])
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
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return Error{Kind: KindUnavailable}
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
