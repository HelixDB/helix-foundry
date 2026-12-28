package signin

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"

	"github.com/helixdb/helix-foundry/backend/host/local"
	"github.com/helixdb/helix-foundry/backend/host/local/directory"
)

const (
	siteToken = "site-token-0123456789abcdefghijklmnop"
	clientID  = "foundry-app"
	secret    = "client-secret"
	origin    = "https://foundry.acme.com"
	redirect  = origin + "/login/callback"
)

// provider is an OpenID provider in memory: it issues a code for an
// authorization it is handed, and trades it, with its PKCE verifier and
// the app's secret, for an ID token of claims.
type provider struct {
	*httptest.Server
	key *rsa.PrivateKey

	mu     sync.Mutex
	codes  map[string]grant
	claims map[string]any
	// secret is the app's secret as the provider holds it now.
	secret string
}

type grant struct{ challenge, nonce, redirect string }

func newProvider(t *testing.T) *provider {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &provider{key: key, codes: map[string]grant{}, secret: secret}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": p.URL, "authorization_endpoint": p.URL + "/authorize", "token_endpoint": p.URL + "/token",
			"jwks_uri": p.URL + "/jwks", "id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "k1", Algorithm: "RS256", Use: "sig"}}})
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		id, pass, ok := r.BasicAuth()
		if !ok {
			id, pass = r.Form.Get("client_id"), r.Form.Get("client_secret")
		}
		p.mu.Lock()
		if id != clientID || pass != p.secret {
			// A refused client spends no code (RFC 6749 §5.2).
			p.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":"invalid_client"}`)
			return
		}
		g, found := p.codes[r.Form.Get("code")]
		delete(p.codes, r.Form.Get("code"))
		claims := p.claims
		p.mu.Unlock()
		sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		if !found || g.redirect != r.Form.Get("redirect_uri") ||
			base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
			return
		}
		body := map[string]any{"iss": p.URL, "aud": clientID, "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "nonce": g.nonce}
		for k, v := range claims {
			body[k] = v
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "token_type": "Bearer", "expires_in": 3600, "id_token": p.sign(t, body)})
	})
	p.Server = httptest.NewServer(mux)
	t.Cleanup(p.Close)
	return p
}

func (p *provider) sign(t *testing.T, claims map[string]any) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: p.key}, (&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", "k1"))
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(claims)
	obj, err := signer.Sign(payload)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := obj.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// authorize is the person approving the sign-in at the provider: the code
// the browser brings back for an authorization URL.
func (p *provider) authorize(t *testing.T, authURL string, claims map[string]any) string {
	t.Helper()
	u, err := url.Parse(authURL)
	if err != nil || !strings.HasPrefix(authURL, p.URL+"/authorize?") {
		t.Fatalf("authorization URL %q", authURL)
	}
	q := u.Query()
	if q.Get("client_id") != clientID || q.Get("code_challenge_method") != "S256" || q.Get("response_type") != "code" ||
		!strings.Contains(q.Get("scope"), "openid") {
		t.Fatalf("authorization query %v", q)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.claims = claims
	code := "code-" + q.Get("state")
	p.codes[code] = grant{challenge: q.Get("code_challenge"), nonce: q.Get("nonce"), redirect: q.Get("redirect_uri")}
	return code
}

// fakeStore signs anyone in whom deny doesn't name, and keeps sessions.
type fakeStore struct {
	mu       sync.Mutex
	who      []directory.Identity
	sessions map[string]time.Time
	deny     string
}

func (f *fakeStore) SignIn(_ context.Context, who directory.Identity, _ directory.TeamPolicy) (directory.User, error) {
	if who.Email == f.deny {
		return directory.User{}, &directory.NotAllowedError{Reason: "you were removed from this Foundry"}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.who = append(f.who, who)
	return directory.User{ID: "u-" + who.Subject, Email: who.Email, DisplayName: who.Name}, nil
}

func (f *fakeStore) CreateSession(_ context.Context, _, hash string, _, expires time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessions[hash] = expires
	return nil
}

func (f *fakeStore) DeleteSession(_ context.Context, hash string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.sessions, hash)
	return nil
}

type harness struct {
	t     *testing.T
	p     *provider
	store *fakeStore
	mux   *http.ServeMux
	// secret is the client secret as Secrets Manager holds it now.
	secret string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{t: t, p: newProvider(t), store: &fakeStore{sessions: map[string]time.Time{}}, mux: http.NewServeMux(), secret: secret}
	handler, err := New(Config{
		Issuer: h.p.URL, ClientID: clientID, SecretName: "foundry/acme/oidc-client-secret",
		ClientSecret: func(context.Context) (string, error) { return h.secret, nil },
		SiteOrigin:   origin, SiteToken: siteToken, SessionMax: 7 * 24 * time.Hour, Store: h.store,
		HTTPClient: h.p.Client(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	handler.Register(func(pattern string, hh http.Handler) { h.mux.Handle(pattern, hh) })
	return h
}

// post calls a route as the site does, and decodes its answer.
func (h *harness) post(path, bearer string, body any, headers ...string) (int, map[string]any) {
	h.t.Helper()
	raw, _ := json.Marshal(body)
	r := httptest.NewRequest("POST", path, bytes.NewReader(raw))
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	h.mux.ServeHTTP(w, r)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

// verifier is a PKCE verifier and its S256 challenge.
func verifier(seed string) (string, string) {
	v := strings.Repeat(seed, 43/len(seed)+1)[:43]
	sum := sha256.Sum256([]byte(v))
	return v, base64.RawURLEncoding.EncodeToString(sum[:])
}

// signIn runs a whole sign-in, as the site and the person would.
func (h *harness) signIn(claims map[string]any) (int, map[string]any) {
	h.t.Helper()
	v, challenge := verifier("abc")
	status, start := h.post("/v1/team/sign-in:start", siteToken, map[string]string{
		"redirectUri": redirect, "state": "st1", "nonce": "n1", "codeChallenge": challenge,
	})
	if status != http.StatusOK {
		h.t.Fatalf("start = %d %v", status, start)
	}
	code := h.p.authorize(h.t, start["authorizationUrl"].(string), claims)
	return h.post("/v1/team/sign-in:finish", siteToken, map[string]string{
		"code": code, "codeVerifier": v, "redirectUri": redirect, "nonce": "n1",
	})
}

func TestSignIn(t *testing.T) {
	h := newHarness(t)
	status, out := h.signIn(map[string]any{"sub": "00u1", "email": "Ada@acme.com", "email_verified": true, "name": "Ada Lovelace"})
	if status != http.StatusOK {
		t.Fatalf("finish = %d %v", status, out)
	}
	token, _ := out["sessionToken"].(string)
	user, _ := out["user"].(map[string]any)
	if !strings.HasPrefix(token, local.SessionPrefix) || len(token) != len(local.SessionPrefix)+43 || user["id"] != "u-00u1" ||
		user["email"] != "Ada@acme.com" || user["displayName"] != "Ada Lovelace" {
		t.Fatalf("finish = %v", out)
	}
	expires, err := time.Parse(time.RFC3339, out["expiresAt"].(string))
	if err != nil || expires.Before(time.Now().Add(7*24*time.Hour-time.Minute)) {
		t.Fatalf("expiresAt = %v, %v", out["expiresAt"], err)
	}
	if _, ok := h.store.sessions[local.HashSession(token)]; !ok {
		t.Fatal("no session was recorded")
	}
	if who := h.store.who[0]; who.Issuer != h.p.URL || who.Subject != "00u1" {
		t.Fatalf("signed in %+v", who)
	}

	// Sign-out ends it.
	if status, _ := h.post("/v1/team/sign-out", siteToken, nil, SessionHeader, token); status != http.StatusNoContent {
		t.Fatalf("sign-out = %d", status)
	}
	if len(h.store.sessions) != 0 {
		t.Fatal("the session stayed")
	}
}

// Owner emails and invitations give roles by email, so only an email the
// identity provider verified signs anyone in: email_verified true (or
// "true"), or Entra's xms_edov, as Entra sends no email_verified. No other
// claim stands for the email.
func TestSignInNeedsAVerifiedEmail(t *testing.T) {
	h := newHarness(t)
	for name, claims := range map[string]map[string]any{
		"unsaid":             {"sub": "u1", "email": "bob@acme.com"},
		"false":              {"sub": "u2", "email": "bob@acme.com", "email_verified": false},
		"edov false":         {"sub": "u3", "email": "bob@acme.com", "xms_edov": false},
		"preferred username": {"sub": "u4", "preferred_username": "bob@acme.com"},
	} {
		if status, out := h.signIn(claims); status != http.StatusForbidden || out["code"] != "not_allowed" {
			t.Errorf("%s: %d %v", name, status, out)
		}
	}
	status, out := h.signIn(map[string]any{"sub": "u1", "email": "bob@acme.com"})
	if msg, _ := out["message"].(string); status != http.StatusForbidden || !strings.Contains(msg, "xms_edov") {
		t.Errorf("unsaid: %d %v", status, out)
	}
	if len(h.store.who) != 0 {
		t.Fatalf("signed in %+v", h.store.who)
	}

	for name, claims := range map[string]map[string]any{
		"verified":      {"sub": "okta-1", "email": "bob@acme.com", "email_verified": true},
		"as a string":   {"sub": "okta-2", "email": "bob@acme.com", "email_verified": "true"},
		"entra's edov":  {"sub": "entra-1", "email": "bob@acme.com", "xms_edov": true, "given_name": "Bob", "family_name": "Smith"},
		"edov a string": {"sub": "entra-2", "email": "bob@acme.com", "xms_edov": "true"},
	} {
		if status, out := h.signIn(claims); status != http.StatusOK {
			t.Errorf("%s: %d %v", name, status, out)
		}
	}
	if who := h.store.who; len(who) != 4 {
		t.Fatalf("signed in %+v", who)
	}
	for _, who := range h.store.who {
		if who.Subject == "entra-1" && who.Name != "Bob Smith" {
			t.Fatalf("entra-1 = %+v", who)
		}
	}
}

// A rotated client secret is read again when the identity provider refuses
// the one kept, without a restart; a secret still refused says so.
func TestRotatedSecret(t *testing.T) {
	h := newHarness(t)
	verified := func(sub string) map[string]any {
		return map[string]any{"sub": sub, "email": sub + "@acme.com", "email_verified": true}
	}
	if status, out := h.signIn(verified("ada")); status != http.StatusOK {
		t.Fatalf("first = %d %v", status, out)
	}
	h.p.mu.Lock()
	h.p.secret = "rotated"
	h.p.mu.Unlock()
	h.secret = "rotated"
	if status, out := h.signIn(verified("bob")); status != http.StatusOK {
		t.Fatalf("after the rotation = %d %v", status, out)
	}
	// Rotated at the provider, not yet in Secrets Manager.
	h.p.mu.Lock()
	h.p.secret = "rotated-again"
	h.p.mu.Unlock()
	status, out := h.signIn(verified("cat"))
	if msg, _ := out["message"].(string); status != http.StatusUnauthorized || out["code"] != "exchange_failed" || !strings.Contains(msg, "client secret") {
		t.Fatalf("a refused secret = %d %v", status, out)
	}
	h.secret = "rotated-again"
	if status, out := h.signIn(verified("cat")); status != http.StatusOK {
		t.Fatalf("once Secrets Manager has it = %d %v", status, out)
	}
}

func TestSignInRefusals(t *testing.T) {
	h := newHarness(t)
	v, challenge := verifier("xyz")

	// Only the site calls the routes.
	for _, bearer := range []string{"", "wrong", local.SessionPrefix + "x"} {
		if status, out := h.post("/v1/team/sign-in:start", bearer, map[string]string{}); status != http.StatusUnauthorized || out["code"] != "unauthenticated" {
			t.Errorf("bearer %q: %d %v", bearer, status, out)
		}
	}
	// A redirect off the site's origin, and missing fields.
	for _, body := range []map[string]string{
		{"redirectUri": "https://evil.example/login/callback", "state": "s", "nonce": "n", "codeChallenge": challenge},
		{"redirectUri": "http://foundry.acme.com/login/callback", "state": "s", "nonce": "n", "codeChallenge": challenge},
		{"redirectUri": redirect, "state": "", "nonce": "n", "codeChallenge": challenge},
	} {
		if status, out := h.post("/v1/team/sign-in:start", siteToken, body); status != http.StatusBadRequest || out["code"] != "invalid_request" {
			t.Errorf("%v: %d %v", body, status, out)
		}
	}

	// An unverified email, and a person the install refuses.
	if status, out := h.signIn(map[string]any{"sub": "u2", "email": "eve@acme.com", "email_verified": "false"}); status != http.StatusForbidden ||
		out["code"] != "not_allowed" {
		t.Errorf("unverified: %d %v", status, out)
	}
	h.store.deny = "cat@acme.com"
	if status, out := h.signIn(map[string]any{"sub": "u3", "email": "cat@acme.com", "email_verified": true}); status != http.StatusForbidden ||
		out["message"] != "You were removed from this Foundry." {
		t.Errorf("removed: %d %v", status, out)
	}
	if status, out := h.signIn(map[string]any{"sub": "u4"}); status != http.StatusForbidden || out["code"] != "not_allowed" {
		t.Errorf("no email: %d %v", status, out)
	}

	// A code with another verifier, or another nonce, is refused.
	_, start := h.post("/v1/team/sign-in:start", siteToken, map[string]string{"redirectUri": redirect, "state": "s2", "nonce": "n2", "codeChallenge": challenge})
	code := h.p.authorize(t, start["authorizationUrl"].(string), map[string]any{"sub": "u5", "email": "dan@acme.com"})
	other, _ := verifier("qqq")
	if status, out := h.post("/v1/team/sign-in:finish", siteToken, map[string]string{"code": code, "codeVerifier": other, "redirectUri": redirect, "nonce": "n2"}); status != http.StatusUnauthorized || out["code"] != "exchange_failed" {
		t.Errorf("another verifier: %d %v", status, out)
	}
	_, start = h.post("/v1/team/sign-in:start", siteToken, map[string]string{"redirectUri": redirect, "state": "s3", "nonce": "n3", "codeChallenge": challenge})
	code = h.p.authorize(t, start["authorizationUrl"].(string), map[string]any{"sub": "u6", "email": "dan@acme.com"})
	if status, out := h.post("/v1/team/sign-in:finish", siteToken, map[string]string{"code": code, "codeVerifier": v, "redirectUri": redirect, "nonce": "other"}); status != http.StatusUnauthorized || out["code"] != "exchange_failed" {
		t.Errorf("another nonce: %d %v", status, out)
	}
	if len(h.store.sessions) != 0 {
		t.Fatalf("a refused sign-in made a session: %v", h.store.sessions)
	}
}

// Until the client secret is in Secrets Manager, sign-in says where to put
// it; once it is, sign-in works without a restart.
func TestNotConfigured(t *testing.T) {
	h := newHarness(t)
	h.secret = ""
	_, challenge := verifier("abc")
	body := map[string]string{"redirectUri": redirect, "state": "s", "nonce": "n", "codeChallenge": challenge}
	status, out := h.post("/v1/team/sign-in:start", siteToken, body)
	if status != http.StatusPreconditionFailed || out["code"] != "not_configured" || !strings.Contains(out["message"].(string), "foundry/acme/oidc-client-secret") {
		t.Fatalf("start = %d %v", status, out)
	}
	h.secret = secret
	if status, out := h.signIn(map[string]any{"sub": "u1", "email": "ada@acme.com", "email_verified": true}); status != http.StatusOK {
		t.Fatalf("after the secret arrived: %d %v", status, out)
	}
}

func TestNewRefusesAnIncompleteConfig(t *testing.T) {
	good := Config{Issuer: "https://idp", ClientID: "c", ClientSecret: func(context.Context) (string, error) { return "", nil },
		SiteOrigin: origin, SiteToken: siteToken, SessionMax: time.Hour, Store: &fakeStore{}}
	if _, err := New(good); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*Config){
		"no issuer":      func(c *Config) { c.Issuer = "" },
		"no secret":      func(c *Config) { c.ClientSecret = nil },
		"a short token":  func(c *Config) { c.SiteToken = "short" },
		"no origin":      func(c *Config) { c.SiteOrigin = "foundry" },
		"no session max": func(c *Config) { c.SessionMax = 0 },
	} {
		c := good
		mutate(&c)
		if _, err := New(c); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
