package gmail

import (
	"cmp"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// The Gmail scopes asked for: scopeRead reads mail and changes nothing;
// scopeSend, asked for once someone wants to send (Ask), manages drafts and
// sends.
const (
	scopeRead = "https://www.googleapis.com/auth/gmail.readonly"
	scopeSend = "https://www.googleapis.com/auth/gmail.compose"
)

// Ask is what a sign-in asks Google for beside reading mail.
type Ask struct {
	// Send is saving drafts and sending as them.
	Send bool
	// Subject is the Google account already signed in, whose page it is
	// asked on; "" for any. Google's id of it, so no address is in a URL.
	Subject string
}

func (c *Client) oauth() *oauth2.Config {
	return &oauth2.Config{ClientID: c.id, ClientSecret: c.secret, RedirectURL: c.redirectURI,
		Endpoint: oauth2.Endpoint{AuthURL: c.endpoints.Auth, TokenURL: c.endpoints.Token, AuthStyle: oauth2.AuthStyleInParams},
		Scopes:   []string{oidc.ScopeOpenID, "email", scopeRead}}
}

// AuthorizeURL is Google's page asking the person to let Foundry read their
// Gmail, and send as them when ask says so, for state and the PKCE verifier
// Finish needs. It always asks (prompt=consent), since Google gives a refresh
// token only then, and for these scopes alone, together: a refresh token
// holds what was asked with it.
func (c *Client) AuthorizeURL(state, verifier string, ask Ask) string {
	config := c.oauth()
	if ask.Send {
		config.Scopes = append(config.Scopes, scopeSend)
	}
	options := []oauth2.AuthCodeOption{oauth2.AccessTypeOffline, oauth2.S256ChallengeOption(verifier),
		oauth2.SetAuthURLParam("prompt", "consent"), oauth2.SetAuthURLParam("include_granted_scopes", "false")}
	if ask.Subject != "" {
		options = append(options, oauth2.SetAuthURLParam("login_hint", ask.Subject))
	}
	return config.AuthCodeURL(state, options...)
}

// Grant is what a person let Foundry do, told by an id token Google signed
// for this client.
type Grant struct {
	// Subject is Google's id of the account, and Address its verified email.
	Subject string
	Address string
	// RefreshToken reads their mail until it is revoked; "" when Google gave
	// none, and nothing can be kept.
	RefreshToken string
	// ReadsMail and SendsMail are that they granted each Gmail scope, which
	// Google lets a person untick one by one.
	ReadsMail, SendsMail bool
	// access revokes a grant that came without a refresh token.
	access string
}

// Exchange spends a sign-in's code. An error means there is no account to
// trust: nothing may be stored, looked up or revoked for it.
func (c *Client) Exchange(ctx context.Context, code, verifier string) (Grant, error) {
	ctx, cancel := c.bounded(ctx)
	defer cancel()
	client := oidc.ClientContext(ctx, c.http)
	tok, err := c.oauth().Exchange(client, code, oauth2.VerifierOption(verifier))
	if err != nil {
		return Grant{}, tokenError(err)
	}
	raw, ok := tok.Extra("id_token").(string)
	if !ok || raw == "" {
		return Grant{}, Error{Kind: KindMalformed}
	}
	certs := &certsFetch{next: c.http.Transport}
	keys := oidc.NewRemoteKeySet(oidc.ClientContext(ctx, &http.Client{Transport: certs, CheckRedirect: c.http.CheckRedirect}), c.endpoints.Certs)
	idt, err := oidc.NewVerifier(c.endpoints.Issuer, keys, &oidc.Config{ClientID: c.id}).Verify(client, raw)
	switch {
	case err != nil && certs.failed.Load():
		return Grant{}, Error{Kind: KindUnavailable}
	case err != nil:
		return Grant{}, Error{Kind: KindRejected}
	}
	var claims struct {
		Email    string `json:"email"`
		Verified bool   `json:"email_verified"`
	}
	if err := idt.Claims(&claims); err != nil || idt.Subject == "" || claims.Email == "" || !claims.Verified {
		return Grant{}, Error{Kind: KindRejected}
	}
	scope, _ := tok.Extra("scope").(string)
	granted := strings.Fields(scope)
	return Grant{Subject: idt.Subject, Address: claims.Email, RefreshToken: tok.RefreshToken,
		ReadsMail: slices.Contains(granted, scopeRead), SendsMail: slices.Contains(granted, scopeSend), access: tok.AccessToken}, nil
}

// certsFetch is the HTTP that fetches the keys Google signs id tokens with,
// and remembers that it failed: an id token no key could be read for is
// Google being away, which the verifier's error says only in words.
type certsFetch struct {
	next   http.RoundTripper
	failed atomic.Bool
}

func (f *certsFetch) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := cmp.Or(f.next, http.DefaultTransport).RoundTrip(req)
	f.failed.Store(err != nil || resp.StatusCode != http.StatusOK)
	return resp, err
}

// AccessToken exchanges a refresh token for an access token, which is used
// for one read or one Send and never kept. KindGrantEnded when Google refuses the
// refresh token for good.
func (c *Client) AccessToken(ctx context.Context, refreshToken string) (string, error) {
	tok, err := c.refresh(ctx, refreshToken)
	if err != nil {
		return "", err
	}
	return tok.AccessToken, nil
}

// ErrReadsOnly is a sign-in Google says may read and not send.
var ErrReadsOnly = errors.New("gmail: the sign-in may only read")

// SendToken is AccessToken for a Send: ErrReadsOnly when what Google says the
// token may do, as it does at each refresh, holds no sending.
func (c *Client) SendToken(ctx context.Context, refreshToken string) (string, error) {
	tok, err := c.refresh(ctx, refreshToken)
	if err != nil {
		return "", err
	}
	if scope, _ := tok.Extra("scope").(string); scope != "" && !slices.Contains(strings.Fields(scope), scopeSend) {
		return "", ErrReadsOnly
	}
	return tok.AccessToken, nil
}

func (c *Client) refresh(ctx context.Context, refreshToken string) (*oauth2.Token, error) {
	ctx, cancel := c.bounded(ctx)
	defer cancel()
	tok, err := c.oauth().TokenSource(oidc.ClientContext(ctx, c.http), &oauth2.Token{RefreshToken: refreshToken}).Token()
	if err != nil {
		return nil, tokenError(err)
	}
	return tok, nil
}

// tokenError classifies a token request's failure, dropping what Google
// answered. A refusal of any kind but these is of Foundry's client or its
// sign-in (KindUnauthorized), never of a search or a read, which Google
// wasn't asked for yet.
func tokenError(err error) Error {
	var refused *oauth2.RetrieveError
	if !errors.As(err, &refused) || refused.Response == nil {
		return Error{Kind: KindUnavailable}
	}
	if refused.ErrorCode == "invalid_grant" {
		return Error{Kind: KindGrantEnded, Status: refused.Response.StatusCode}
	}
	if e := ofStatus(refused.Response.StatusCode); e.Kind == KindUnavailable || e.Kind == KindRateLimited {
		return e
	}
	return Error{Kind: KindUnauthorized, Status: refused.Response.StatusCode}
}

// Revoke ends the person's whole grant to Foundry at Google: every token
// this client holds for that Google account, in any workspace. The caller
// makes sure no other sign-in needs it. A token Google no longer knows is
// revoked already.
func (c *Client) Revoke(ctx context.Context, token string) error {
	ctx, cancel := c.bounded(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoints.Revoke, strings.NewReader(url.Values{"token": {token}}.Encode()))
	if err != nil {
		return Error{Kind: KindRejected}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.http.Do(req)
	if err != nil {
		return Error{Kind: KindUnavailable}
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	// Google answers 400 invalid_token for one it no longer knows.
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusBadRequest {
		return ofStatus(resp.StatusCode)
	}
	return nil
}

// Token is what revokes g: its refresh token, or the access token of a
// grant that came without one.
func (g Grant) Token() string {
	if g.RefreshToken != "" {
		return g.RefreshToken
	}
	return g.access
}
