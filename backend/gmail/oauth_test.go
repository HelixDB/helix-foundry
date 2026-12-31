package gmail_test

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	"github.com/helixdb/helix-foundry/backend/gmail"
	"github.com/helixdb/helix-foundry/backend/gmail/gmailtest"
)

const (
	site = "https://foundry.example.com/"
	// secretText is what Google's answers hold in these tests: no error may.
	secretText = "canary-body-5d1f"
)

var ada = gmailtest.Account{Subject: "sub-ada", Address: "ada@example.com"}

func TestAuthorizeURL(t *testing.T) {
	c := gmail.New(gmailtest.ClientID, gmailtest.ClientSecret, site)
	verifier := oauth2.GenerateVerifier()
	u, err := url.Parse(c.AuthorizeURL("the-state", verifier, gmail.Ask{}))
	require.NoError(t, err)
	assert.Equal(t, "accounts.google.com", u.Host)
	assert.Equal(t, url.Values{
		"client_id": {gmailtest.ClientID}, "redirect_uri": {"https://foundry.example.com/gmail/connected"}, "response_type": {"code"},
		"scope": {"openid email " + gmailtest.ScopeRead}, "state": {"the-state"}, "access_type": {"offline"}, "prompt": {"consent"},
		"include_granted_scopes": {"false"}, "code_challenge": {oauth2.S256ChallengeFromVerifier(verifier)}, "code_challenge_method": {"S256"},
	}, u.Query())
	assert.NotContains(t, u.String(), gmailtest.ClientSecret)

	u, err = url.Parse(c.AuthorizeURL("the-state", verifier, gmail.Ask{Send: true, Subject: "sub-ada"}))
	require.NoError(t, err)
	assert.Equal(t, "openid email "+gmailtest.ScopeRead+" "+gmailtest.ScopeSend, u.Query().Get("scope"), "both, since a refresh token holds what it was asked with")
	assert.Equal(t, "sub-ada", u.Query().Get("login_hint"), "Google's id of the account: no address in a URL")
	assert.Equal(t, "false", u.Query().Get("include_granted_scopes"))
}

func TestExchange(t *testing.T) {
	exchange := func(t *testing.T, account gmailtest.Account) (gmail.Grant, error) {
		g := gmailtest.New(t)
		c := g.Client(site)
		verifier := oauth2.GenerateVerifier()
		_, code := g.Approve(c.AuthorizeURL("s", verifier, gmail.Ask{}), account)
		return c.Exchange(context.Background(), code, verifier)
	}
	t.Run("a person who allowed it", func(t *testing.T) {
		got, err := exchange(t, ada)
		require.NoError(t, err)
		assert.Equal(t, "sub-ada", got.Subject)
		assert.Equal(t, "ada@example.com", got.Address)
		assert.True(t, got.ReadsMail)
		assert.Contains(t, got.RefreshToken, "refresh-sub-ada")
		assert.Equal(t, got.RefreshToken, got.Token(), "revoked by its refresh token")
	})
	t.Run("the Gmail scope unticked", func(t *testing.T) {
		account := ada
		account.Scope = "openid email"
		got, err := exchange(t, account)
		require.NoError(t, err, "the account is known, so its grant can be revoked")
		assert.False(t, got.ReadsMail)
	})
	t.Run("sending, granted and unticked", func(t *testing.T) {
		account := ada
		account.Scope = "openid email " + gmailtest.ScopeRead + " " + gmailtest.ScopeSend
		got, err := exchange(t, account)
		require.NoError(t, err)
		assert.True(t, got.ReadsMail && got.SendsMail)
		account.Scope = "openid email " + gmailtest.ScopeRead
		got, err = exchange(t, account)
		require.NoError(t, err)
		assert.True(t, got.ReadsMail)
		assert.False(t, got.SendsMail)
		account.Scope = "openid email " + gmailtest.ScopeSend
		got, err = exchange(t, account)
		require.NoError(t, err)
		assert.False(t, got.ReadsMail)
	})
	t.Run("a scope that only starts alike", func(t *testing.T) {
		account := ada
		account.Scope = gmailtest.ScopeRead + ".other"
		got, err := exchange(t, account)
		require.NoError(t, err)
		assert.False(t, got.ReadsMail)
	})
	t.Run("no refresh token", func(t *testing.T) {
		account := ada
		account.NoRefreshToken = true
		got, err := exchange(t, account)
		require.NoError(t, err)
		assert.Empty(t, got.RefreshToken)
		assert.Equal(t, "access-sub-ada", got.Token(), "still revocable")
	})
	for name, change := range map[string]func(*gmailtest.Account){
		"another client's id token": func(a *gmailtest.Account) { a.Claims = map[string]any{"aud": "someone-else"} },
		"another issuer's":          func(a *gmailtest.Account) { a.Claims = map[string]any{"iss": "https://accounts.example.com"} },
		"an expired one":            func(a *gmailtest.Account) { a.Claims = map[string]any{"exp": time.Now().Add(-time.Hour).Unix()} },
		"an address not verified":   func(a *gmailtest.Account) { a.Unverified = true },
		"no address":                func(a *gmailtest.Account) { a.Address = "" },
		"no subject":                func(a *gmailtest.Account) { a.Claims = map[string]any{"sub": ""} },
		"no id token":               func(a *gmailtest.Account) { a.NoIDToken = true },
	} {
		t.Run(name, func(t *testing.T) {
			account := ada
			change(&account)
			got, err := exchange(t, account)
			var refused gmail.Error
			require.ErrorAs(t, err, &refused)
			assert.Zero(t, got, "nothing of it is trusted")
			assert.NotContains(t, err.Error(), "ada")
		})
	}
	// An id token no key could be read for is Google being away, not a
	// sign-in it refused: the person may try again.
	for name, away := range map[string]func(*gmailtest.Google, *gmail.Endpoints){
		"Google's keys down":        func(g *gmailtest.Google, _ *gmail.Endpoints) { g.CertsStatus = http.StatusServiceUnavailable },
		"Google's keys unreachable": func(_ *gmailtest.Google, e *gmail.Endpoints) { e.Certs = "http://127.0.0.1:1/certs" },
	} {
		t.Run(name, func(t *testing.T) {
			g := gmailtest.New(t)
			e := gmail.Endpoints{Auth: g.URL + "/auth", Token: g.URL + "/token", Issuer: g.URL, Certs: g.URL + "/certs"}
			away(g, &e)
			c := g.Client(site, gmail.WithEndpoints(e))
			verifier := oauth2.GenerateVerifier()
			_, code := g.Approve(c.AuthorizeURL("s", verifier, gmail.Ask{}), ada)
			got, err := c.Exchange(context.Background(), code, verifier)
			assert.True(t, gmail.IsKind(err, gmail.KindUnavailable), "%v", err)
			assert.Zero(t, got)
		})
	}
	t.Run("a code spent, or another verifier's", func(t *testing.T) {
		g := gmailtest.New(t)
		c := g.Client(site)
		verifier := oauth2.GenerateVerifier()
		_, code := g.Approve(c.AuthorizeURL("s", verifier, gmail.Ask{}), ada)
		_, err := c.Exchange(context.Background(), code, oauth2.GenerateVerifier())
		assert.True(t, gmail.IsKind(err, gmail.KindGrantEnded), "%v", err)
		_, err = c.Exchange(context.Background(), code, verifier)
		assert.True(t, gmail.IsKind(err, gmail.KindGrantEnded), "%v", err)
	})
}

func TestTokenFailuresNameNoAnswer(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		body   string
		kind   gmail.Kind
	}{
		"revoked":           {http.StatusBadRequest, `{"error":"invalid_grant","error_description":"` + secretText + `"}`, gmail.KindGrantEnded},
		"another refusal":   {http.StatusBadRequest, `{"error":"invalid_request","error_description":"` + secretText + `"}`, gmail.KindUnauthorized},
		"a forbidden one":   {http.StatusForbidden, secretText, gmail.KindUnauthorized},
		"none there":        {http.StatusNotFound, secretText, gmail.KindUnauthorized},
		"the client itself": {http.StatusUnauthorized, `{"error":"invalid_client","error_description":"` + secretText + `"}`, gmail.KindUnauthorized},
		"down":              {http.StatusServiceUnavailable, secretText, gmail.KindUnavailable},
		"busy":              {http.StatusTooManyRequests, secretText, gmail.KindRateLimited},
		"not JSON":          {http.StatusOK, secretText, gmail.KindUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			g := gmailtest.New(t)
			g.TokenStatus, g.TokenBody = c.status, c.body
			_, err := g.Client(site).AccessToken(context.Background(), "refresh-secret")
			assert.True(t, gmail.IsKind(err, c.kind), "%v", err)
			assert.NotContains(t, err.Error(), secretText)
			assert.NotContains(t, err.Error(), "refresh-secret")
		})
	}
	t.Run("unreachable", func(t *testing.T) {
		g := gmailtest.New(t)
		c := g.Client(site)
		g.Close()
		_, err := c.AccessToken(context.Background(), "refresh-secret")
		assert.True(t, gmail.IsKind(err, gmail.KindUnavailable), "%v", err)
	})
}

// Google says at each refresh what the token may do: one that may only read
// is no token for a Send, and is one for a read.
func TestSendToken(t *testing.T) {
	g := gmailtest.New(t)
	c := g.Client(site)
	ctx := context.Background()
	token, err := c.SendToken(ctx, g.Grant("sub-ada"))
	require.NoError(t, err)
	assert.Equal(t, "access-sub-ada", token)
	verifier := oauth2.GenerateVerifier()
	_, code := g.Approve(c.AuthorizeURL("s", verifier, gmail.Ask{}), ada)
	_, err = c.Exchange(ctx, code, verifier)
	require.NoError(t, err)
	_, err = c.SendToken(ctx, g.RefreshToken("sub-ada"))
	require.ErrorIs(t, err, gmail.ErrReadsOnly)
	token, err = c.AccessToken(ctx, g.RefreshToken("sub-ada"))
	require.NoError(t, err)
	assert.Equal(t, "access-sub-ada", token)

	// OAuth lets the scope go unsaid when it is what was asked for.
	g.TokenStatus, g.TokenBody = 200, `{"access_token": "a", "token_type": "Bearer"}`
	_, err = c.SendToken(ctx, "r")
	require.NoError(t, err)
	g.TokenStatus, g.TokenBody = 400, `{"error": "invalid_grant"}`
	_, err = c.SendToken(ctx, "r")
	assert.True(t, gmail.IsKind(err, gmail.KindGrantEnded))
}

func TestRevoke(t *testing.T) {
	g := gmailtest.New(t)
	c := g.Client(site)
	token := g.Grant("sub-ada")
	access, err := c.AccessToken(context.Background(), token)
	require.NoError(t, err)
	assert.Equal(t, "access-sub-ada", access)
	require.NoError(t, c.Revoke(context.Background(), token))
	assert.Equal(t, []string{token}, g.Revoked())
	_, err = c.AccessToken(context.Background(), token)
	assert.True(t, gmail.IsKind(err, gmail.KindGrantEnded))
	require.NoError(t, c.Revoke(context.Background(), token), "revoked already")
	g.RevokeStatus = http.StatusServiceUnavailable
	assert.True(t, gmail.IsKind(c.Revoke(context.Background(), token), gmail.KindUnavailable))
	g.Close()
	assert.True(t, gmail.IsKind(c.Revoke(context.Background(), token), gmail.KindUnavailable))
}
