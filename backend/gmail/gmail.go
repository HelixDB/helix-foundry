// Package gmail is Foundry's client of Google for one person's own Gmail:
// their sign-in to Foundry's OAuth client (oauth.go) and Google's Gmail MCP
// server, which searches and reads their threads (read.go) and saves, checks
// and sends an email they pressed Send on (draft.go, mime.go). Founder's
// worker is given the first two alone (agent.Mail).
//
// Everything Google answers may hold mail or a token, so no error here
// carries any of it: an Error is a Kind and an HTTP status, and the text of
// every OAuth and MCP error, and of every response, is dropped where it is
// read. The package logs nothing.
package gmail

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Endpoints are Google's addresses. GoogleEndpoints are the only ones
// outside tests.
type Endpoints struct {
	// Auth is the consent page, Token exchanges codes and refresh tokens,
	// Revoke ends a grant.
	Auth, Token, Revoke string
	// Issuer signs the id tokens with the keys Certs lists.
	Issuer, Certs string
	// MCP is Google's Gmail MCP server. Never /mcp/v1self, which leaves out
	// what an administrator wants approved without saying so.
	MCP string
}

// GoogleEndpoints are Google's own.
func GoogleEndpoints() Endpoints {
	return Endpoints{
		Auth: "https://accounts.google.com/o/oauth2/v2/auth", Token: "https://oauth2.googleapis.com/token",
		Revoke: "https://oauth2.googleapis.com/revoke",
		Issuer: "https://accounts.google.com", Certs: "https://www.googleapis.com/oauth2/v3/certs",
		MCP: "https://gmailmcp.googleapis.com/mcp/v1",
	}
}

const (
	// callTimeout bounds one call to Google: a token request, or a session
	// with the MCP server.
	callTimeout = 20 * time.Second
	// maxResponseBytes bounds one response: a thread has no size limit.
	maxResponseBytes = 8 << 20
)

// Client is Foundry's OAuth client at Google (foundry.gmail).
type Client struct {
	id, secret  string
	redirectURI string
	endpoints   Endpoints
	http        *http.Client
	timeout     time.Duration
}

// Option changes a Client for a test.
type Option func(*Client)

// WithEndpoints points a Client at a stand-in for Google.
func WithEndpoints(e Endpoints) Option { return func(c *Client) { c.endpoints = e } }

// WithTimeout changes how long one call may take.
func WithTimeout(d time.Duration) Option { return func(c *Client) { c.timeout = d } }

// New is the OAuth client id, whose sign-ins return to siteURL's
// /gmail/connected.
func New(id, secret, siteURL string, opts ...Option) *Client {
	c := &Client{id: id, secret: secret, redirectURI: strings.TrimRight(siteURL, "/") + "/gmail/connected", endpoints: GoogleEndpoints(), timeout: callTimeout,
		// A redirect would carry a token to another host.
		http: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// Kind is what went wrong with a call to Google: a closed set.
type Kind uint8

const (
	// KindUnavailable: Google wasn't reached, didn't answer in time, or
	// answered with a server error.
	KindUnavailable Kind = iota
	// KindGrantEnded: Google refused the refresh token for good
	// (invalid_grant): revoked, expired, or its account's password changed.
	KindGrantEnded
	// KindUnauthorized: Google refused the access token, or Foundry's client
	// or sign-in a token.
	KindUnauthorized
	// KindForbidden: the account may not read mail this way.
	KindForbidden
	// KindNeedsApproval: Google wants the person to approve the read, and
	// didn't ask it in a form Foundry can show (Question).
	KindNeedsApproval
	// KindBlocked: the account's administrator blocks the read.
	KindBlocked
	// KindRateLimited: Google's limit on reading mail is reached.
	KindRateLimited
	// KindNotFound: Gmail has no such thread.
	KindNotFound
	// KindTooLarge: the answer is over maxResponseBytes.
	KindTooLarge
	// KindRejected: Google refused the read asked for itself, or gave an id
	// token that isn't to be trusted.
	KindRejected
	// KindMalformed: the answer isn't one this package reads. Never "no mail".
	KindMalformed
	kindCount
)

var kindNames = [...]string{
	KindUnavailable: "unavailable", KindGrantEnded: "grant ended", KindUnauthorized: "unauthorized", KindForbidden: "forbidden",
	KindNeedsApproval: "needs approval", KindBlocked: "blocked by the administrator", KindRateLimited: "rate limited", KindNotFound: "not found",
	KindTooLarge: "too large", KindRejected: "rejected", KindMalformed: "malformed answer",
}

// Every kind has a name: the table is as long as the set.
var _ = [1]struct{}{}[len(kindNames)-int(kindCount)]

func (k Kind) String() string {
	if k >= kindCount {
		return "unknown"
	}
	return kindNames[k]
}

// Error is why a call to Google failed: its kind, and the HTTP status Google
// answered with, 0 for none. It holds nothing Google said.
type Error struct {
	Kind   Kind
	Status int
}

func (e Error) Error() string {
	if e.Status == 0 {
		return "gmail: " + e.Kind.String()
	}
	return fmt.Sprintf("gmail: %s (HTTP %d)", e.Kind, e.Status)
}

// IsKind reports whether err is an Error of kind.
func IsKind(err error, kind Kind) bool {
	var e Error
	return errors.As(err, &e) && e.Kind == kind
}

// ofStatus is the error of an HTTP status.
func ofStatus(status int) Error {
	kind := KindRejected
	switch {
	case status == 0 || status >= 500:
		kind = KindUnavailable
	case status == http.StatusUnauthorized:
		kind = KindUnauthorized
	case status == http.StatusForbidden:
		kind = KindForbidden
	case status == http.StatusTooManyRequests:
		kind = KindRateLimited
	case status == http.StatusNotFound:
		kind = KindNotFound
	}
	return Error{Kind: kind, Status: status}
}

// bounded is ctx for one call to Google.
func (c *Client) bounded(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, c.timeout)
}
