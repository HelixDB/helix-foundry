// Package signin signs people in to a team install with the customer's own
// identity provider, over OpenID Connect, and hands the Foundry site their
// sessions. The site runs the browser's side (state, nonce and the PKCE
// verifier in its login cookie); this package holds the client secret,
// trades the code, checks the ID token and records the session. Its three
// routes take only the site's own token:
//
//	POST /v1/team/sign-in:start   {redirectUri, state, nonce, codeChallenge} -> {authorizationUrl}
//	POST /v1/team/sign-in:finish  {code, codeVerifier, redirectUri, nonce}   -> {sessionToken, expiresAt, user}
//	POST /v1/team/sign-out        X-Foundry-Session: hxs_...                 -> 204
//
// Errors are {"code", "message"}: invalid_request (400), unauthenticated
// (401, the site token), exchange_failed (401), not_allowed (403),
// not_configured (412) and internal (500).
package signin

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
	"golang.org/x/sync/singleflight"

	"github.com/helixdb/helix-foundry/backend/host/local"
	"github.com/helixdb/helix-foundry/backend/host/local/directory"
)

// The routes, as the REST listener registers them.
const (
	StartRoute   = "POST /v1/team/sign-in:start"
	FinishRoute  = "POST /v1/team/sign-in:finish"
	SignOutRoute = "POST /v1/team/sign-out"
)

// SessionHeader carries the session sign-out ends.
const SessionHeader = "X-Foundry-Session"

// DefaultScopes are asked for when the configuration names none.
var DefaultScopes = []string{oidc.ScopeOpenID, "email", "profile"}

// Store is what sign-in writes; *directory.Store is it.
type Store interface {
	SignIn(ctx context.Context, who directory.Identity, policy directory.TeamPolicy) (directory.User, error)
	CreateSession(ctx context.Context, userID, tokenHash string, now, expiresAt time.Time) error
	DeleteSession(ctx context.Context, tokenHash string) error
}

var _ Store = (*directory.Store)(nil)

// Config is a team install's sign-in.
type Config struct {
	// Issuer and ClientID are the identity provider's, as the customer set
	// up the Foundry app there.
	Issuer   string
	ClientID string
	// ClientSecret reads the app's secret; "" with no error while it isn't
	// there yet (sign-in then answers not_configured, and asks again next
	// time). Once read it is kept until the identity provider refuses it as
	// invalid_client, when it is read again (a rotated secret).
	ClientSecret func(ctx context.Context) (string, error)
	// SecretName says where the secret goes, for not_configured's message.
	SecretName string
	Scopes     []string
	// SiteOrigin is the site's origin: every redirect URI is on it.
	SiteOrigin string
	// SiteToken is the only bearer the routes take.
	SiteToken string
	// SessionMax is how long a session lasts at most.
	SessionMax time.Duration
	Policy     directory.TeamPolicy
	Store      Store
	// HTTPClient reaches the identity provider; nil is http.DefaultClient.
	HTTPClient *http.Client
	Now        func() time.Time
	Logger     *slog.Logger
}

// Handler serves the sign-in routes.
type Handler struct {
	cfg    Config
	origin *url.URL
	token  [sha256.Size]byte

	// mu guards provider and secret, never held while either is fetched:
	// fetches share one call each (fetches), so a slow one keeps no other
	// sign-in waiting on the lock.
	mu       sync.Mutex
	provider *oidc.Provider
	secret   string
	fetches  singleflight.Group
}

// fetchTimeout bounds a fetch of the secret or the provider's configuration,
// which runs apart from the request that started it (others share it).
const fetchTimeout = 30 * time.Second

// New is the sign-in of cfg.
func New(cfg Config) (*Handler, error) {
	switch {
	case cfg.Issuer == "" || cfg.ClientID == "":
		return nil, errors.New("signin: the issuer and client id are required")
	case cfg.ClientSecret == nil || cfg.Store == nil:
		return nil, errors.New("signin: the client secret's source and the store are required")
	case len(cfg.SiteToken) < local.MinSiteToken:
		return nil, errors.New("signin: the site token must be at least 32 bytes")
	case cfg.SessionMax <= 0:
		return nil, errors.New("signin: sessions must last some time")
	}
	origin, err := url.Parse(cfg.SiteOrigin)
	if err != nil || origin.Scheme == "" || origin.Host == "" {
		return nil, fmt.Errorf("signin: the site origin %q is no origin", cfg.SiteOrigin)
	}
	if len(cfg.Scopes) == 0 {
		cfg.Scopes = DefaultScopes
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = http.DefaultClient
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &Handler{cfg: cfg, origin: origin, token: sha256.Sum256([]byte(cfg.SiteToken))}, nil
}

// Register adds the routes to a mux of the REST listener.
func (h *Handler) Register(register func(pattern string, handler http.Handler)) {
	register(StartRoute, http.HandlerFunc(h.start))
	register(FinishRoute, http.HandlerFunc(h.finish))
	register(SignOutRoute, http.HandlerFunc(h.signOut))
}

// failure is an answer's error.
type failure struct {
	status  int
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (f *failure) Error() string { return f.Code + ": " + f.Message }

func fail(status int, code, message string) *failure {
	return &failure{status: status, Code: code, Message: message}
}

var errInternal = fail(http.StatusInternalServerError, "internal", "sign-in failed; try again")

func write(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeFailure(w http.ResponseWriter, err error) {
	var f *failure
	if !errors.As(err, &f) {
		f = errInternal
	}
	write(w, f.status, f)
}

// authorized reports whether r bears the site token, and nothing else.
func (h *Handler) authorized(r *http.Request) bool {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return false
	}
	bearer, ok := strings.CutPrefix(values[0], "Bearer ")
	if !ok {
		return false
	}
	got := sha256.Sum256([]byte(strings.TrimSpace(bearer)))
	return subtle.ConstantTimeCompare(got[:], h.token[:]) == 1
}

// decode reads r's JSON body into v, at most 16 KiB.
func decode(r *http.Request, v any) error {
	if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 16<<10)).Decode(v); err != nil {
		return fail(http.StatusBadRequest, "invalid_request", "the body must be JSON")
	}
	return nil
}

// setup is the provider and the client secret, each read once and kept:
// not_configured while the secret isn't there, and an error while the
// provider can't be read (asked again next time). Each is fetched outside
// the lock, one fetch at a time however many sign-ins wait for it.
func (h *Handler) setup(ctx context.Context) (*oidc.Provider, string, error) {
	h.mu.Lock()
	p, secret := h.provider, h.secret
	h.mu.Unlock()
	if secret == "" {
		v, err, _ := h.fetches.Do("secret", func() (any, error) { return h.readSecret(ctx) })
		if err != nil {
			return nil, "", err
		}
		secret = v.(string)
	}
	if p == nil {
		v, err, _ := h.fetches.Do("provider", func() (any, error) { return h.readProvider(ctx) })
		if err != nil {
			return nil, "", err
		}
		p = v.(*oidc.Provider)
	}
	return p, secret, nil
}

// readSecret reads the client secret and keeps it.
func (h *Handler) readSecret(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fetchTimeout)
	defer cancel()
	secret, err := h.cfg.ClientSecret(ctx)
	if err != nil {
		h.cfg.Logger.Error("signin: read the client secret", "err", err)
		return "", errInternal
	}
	if secret = strings.TrimSpace(secret); secret == "" {
		where := "the install's OIDC client secret"
		if h.cfg.SecretName != "" {
			where = h.cfg.SecretName
		}
		return "", fail(http.StatusPreconditionFailed, "not_configured",
			"Sign-in isn't set up yet: put the identity provider's client secret in "+where+".")
	}
	h.mu.Lock()
	h.secret = secret
	h.mu.Unlock()
	return secret, nil
}

// readProvider reads the identity provider's configuration and keeps it.
func (h *Handler) readProvider(ctx context.Context) (*oidc.Provider, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fetchTimeout)
	defer cancel()
	p, err := oidc.NewProvider(oidc.ClientContext(ctx, h.cfg.HTTPClient), h.cfg.Issuer)
	if err != nil {
		h.cfg.Logger.Error("signin: read the identity provider's configuration", "issuer", h.cfg.Issuer, "err", err)
		return nil, fail(http.StatusBadGateway, "provider_unavailable", "The identity provider didn't answer; try again.")
	}
	h.mu.Lock()
	h.provider = p
	h.mu.Unlock()
	return p, nil
}

// forgetSecret drops the kept secret if it is still secret, so the next
// setup reads it again.
func (h *Handler) forgetSecret(secret string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.secret == secret {
		h.secret = ""
	}
}

// invalidClient reports whether err is the token endpoint refusing the
// client's credentials (RFC 6749 §5.2), as it does once the secret rotated.
func invalidClient(err error) bool {
	var re *oauth2.RetrieveError
	return errors.As(err, &re) && re.ErrorCode == "invalid_client"
}

func (h *Handler) oauth(p *oidc.Provider, secret, redirectURI string) *oauth2.Config {
	return &oauth2.Config{ClientID: h.cfg.ClientID, ClientSecret: secret, Endpoint: p.Endpoint(), RedirectURL: redirectURI, Scopes: h.cfg.Scopes}
}

// redirect checks a redirect URI is on the site's origin.
func (h *Handler) redirect(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != h.origin.Scheme || u.Host != h.origin.Host || u.User != nil || u.Fragment != "" || u.Path == "" {
		return fail(http.StatusBadRequest, "invalid_request", "redirectUri must be on the site's origin")
	}
	return nil
}

// field checks a value the site makes is there and not overlong.
func field(name, v string, max int) error {
	if v == "" || len(v) > max {
		return fail(http.StatusBadRequest, "invalid_request", name+" is required")
	}
	return nil
}

type startRequest struct {
	RedirectURI   string `json:"redirectUri"`
	State         string `json:"state"`
	Nonce         string `json:"nonce"`
	CodeChallenge string `json:"codeChallenge"`
}

func (h *Handler) start(w http.ResponseWriter, r *http.Request) {
	if !h.authorized(r) {
		writeFailure(w, fail(http.StatusUnauthorized, "unauthenticated", "the site's token is required"))
		return
	}
	var req startRequest
	if err := decode(r, &req); err != nil {
		writeFailure(w, err)
		return
	}
	for _, err := range []error{
		h.redirect(req.RedirectURI), field("state", req.State, 512), field("nonce", req.Nonce, 512),
		field("codeChallenge", req.CodeChallenge, 128),
	} {
		if err != nil {
			writeFailure(w, err)
			return
		}
	}
	p, secret, err := h.setup(r.Context())
	if err != nil {
		writeFailure(w, err)
		return
	}
	authURL := h.oauth(p, secret, req.RedirectURI).AuthCodeURL(req.State, oidc.Nonce(req.Nonce),
		oauth2.SetAuthURLParam("code_challenge", req.CodeChallenge), oauth2.SetAuthURLParam("code_challenge_method", "S256"))
	write(w, http.StatusOK, map[string]string{"authorizationUrl": authURL})
}

type finishRequest struct {
	Code         string `json:"code"`
	CodeVerifier string `json:"codeVerifier"`
	RedirectURI  string `json:"redirectUri"`
	Nonce        string `json:"nonce"`
}

// User is the person signed in, as the site shows them.
type User struct {
	ID          string `json:"id"`
	Email       string `json:"email"`
	DisplayName string `json:"displayName"`
}

// Session is finish's answer.
type Session struct {
	SessionToken string `json:"sessionToken"`
	ExpiresAt    string `json:"expiresAt"`
	User         User   `json:"user"`
}

func (h *Handler) finish(w http.ResponseWriter, r *http.Request) {
	if !h.authorized(r) {
		writeFailure(w, fail(http.StatusUnauthorized, "unauthenticated", "the site's token is required"))
		return
	}
	var req finishRequest
	if err := decode(r, &req); err != nil {
		writeFailure(w, err)
		return
	}
	for _, err := range []error{
		h.redirect(req.RedirectURI), field("code", req.Code, 4096), field("codeVerifier", req.CodeVerifier, 128),
		field("nonce", req.Nonce, 512),
	} {
		if err != nil {
			writeFailure(w, err)
			return
		}
	}
	session, err := h.signIn(r.Context(), req)
	if err != nil {
		writeFailure(w, err)
		return
	}
	write(w, http.StatusOK, session)
}

// signIn trades the code, checks the ID token, records the person and makes
// their session.
func (h *Handler) signIn(ctx context.Context, req finishRequest) (Session, error) {
	p, secret, err := h.setup(ctx)
	if err != nil {
		return Session{}, err
	}
	client := oidc.ClientContext(ctx, h.cfg.HTTPClient)
	tok, err := h.oauth(p, secret, req.RedirectURI).Exchange(client, req.Code, oauth2.VerifierOption(req.CodeVerifier))
	if invalidClient(err) {
		// The secret was rotated: read it again, and trade the code once more
		// with a new one (a refused client spends no code).
		h.forgetSecret(secret)
		var again string
		if p, again, err = h.setup(ctx); err != nil {
			return Session{}, err
		}
		if again == secret {
			h.cfg.Logger.Error("signin: the identity provider refused the client secret")
			return Session{}, fail(http.StatusUnauthorized, "exchange_failed",
				"The identity provider refused this Foundry's client secret; ask your admin to check it.")
		}
		tok, err = h.oauth(p, again, req.RedirectURI).Exchange(client, req.Code, oauth2.VerifierOption(req.CodeVerifier))
	}
	ctx = client
	if err != nil {
		h.cfg.Logger.Warn("signin: the identity provider refused the code", "err", err)
		return Session{}, fail(http.StatusUnauthorized, "exchange_failed", "The identity provider didn't accept this sign-in; sign in again.")
	}
	raw, _ := tok.Extra("id_token").(string)
	if raw == "" {
		return Session{}, fail(http.StatusUnauthorized, "exchange_failed", "The identity provider sent no ID token; check the app asks for openid.")
	}
	idt, err := p.Verifier(&oidc.Config{ClientID: h.cfg.ClientID, Now: h.cfg.Now}).Verify(ctx, raw)
	if err != nil {
		h.cfg.Logger.Warn("signin: the ID token didn't verify", "err", err)
		return Session{}, fail(http.StatusUnauthorized, "exchange_failed", "The identity provider's ID token didn't check out; sign in again.")
	}
	if subtle.ConstantTimeCompare([]byte(idt.Nonce), []byte(req.Nonce)) != 1 {
		return Session{}, fail(http.StatusUnauthorized, "exchange_failed", "This sign-in was started elsewhere; sign in again.")
	}
	who, err := identityOf(idt)
	if err != nil {
		return Session{}, err
	}
	u, err := h.cfg.Store.SignIn(ctx, who, h.cfg.Policy)
	var refused *directory.NotAllowedError
	if errors.As(err, &refused) {
		return Session{}, fail(http.StatusForbidden, "not_allowed", upper(refused.Reason)+".")
	}
	if err != nil {
		h.cfg.Logger.Error("signin: record the sign-in", "err", err)
		return Session{}, errInternal
	}
	token, err := newToken()
	if err != nil {
		return Session{}, errInternal
	}
	now := h.cfg.Now()
	expires := now.Add(h.cfg.SessionMax)
	if err := h.cfg.Store.CreateSession(ctx, u.ID, local.HashSession(token), now, expires); err != nil {
		h.cfg.Logger.Error("signin: record the session", "err", err)
		return Session{}, errInternal
	}
	return Session{SessionToken: token, ExpiresAt: expires.UTC().Format(time.RFC3339),
		User: User{ID: u.ID, Email: u.Email, DisplayName: u.DisplayName}}, nil
}

// claims are what sign-in reads of an ID token.
type claims struct {
	Email         string          `json:"email"`
	EmailVerified json.RawMessage `json:"email_verified"`
	// EmailDomainOwnerVerified is Entra's optional claim xms_edov: the
	// email's domain is one the tenant verified. Entra sends no
	// email_verified, and its email claim is an attribute admins set.
	EmailDomainOwnerVerified json.RawMessage `json:"xms_edov"`
	Name                     string          `json:"name"`
	GivenName                string          `json:"given_name"`
	FamilyName               string          `json:"family_name"`
}

// truthy reports whether a claim is true: JSON true, or the string "true"
// (some providers send booleans as strings).
func truthy(raw json.RawMessage) bool {
	v := strings.TrimSpace(string(raw))
	return v == "true" || v == `"true"`
}

// identityOf is who idt names: its email, only when the identity provider
// says it verified it (email_verified, or Entra's xms_edov), since owner
// emails and invitations give roles by email; and their name. No other
// claim stands for the email: preferred_username (Entra's UPN, say) is no
// address anyone verified.
func identityOf(idt *oidc.IDToken) (directory.Identity, error) {
	var c claims
	if err := idt.Claims(&c); err != nil {
		return directory.Identity{}, fail(http.StatusUnauthorized, "exchange_failed", "The identity provider's ID token didn't check out; sign in again.")
	}
	email := strings.TrimSpace(c.Email)
	if email == "" {
		return directory.Identity{}, fail(http.StatusForbidden, "not_allowed",
			"Your identity provider didn't send an email address; ask your admin to add the email claim.")
	}
	if !truthy(c.EmailVerified) && !truthy(c.EmailDomainOwnerVerified) {
		return directory.Identity{}, fail(http.StatusForbidden, "not_allowed",
			"Your identity provider didn't say "+email+" is verified; ask your admin to send email_verified "+
				"(on Microsoft Entra, add the optional claim xms_edov to the app's ID token).")
	}
	name := strings.TrimSpace(c.Name)
	if name == "" {
		name = strings.TrimSpace(c.GivenName + " " + c.FamilyName)
	}
	return directory.Identity{Issuer: idt.Issuer, Subject: idt.Subject, Email: email, Name: name}, nil
}

func (h *Handler) signOut(w http.ResponseWriter, r *http.Request) {
	if !h.authorized(r) {
		writeFailure(w, fail(http.StatusUnauthorized, "unauthenticated", "the site's token is required"))
		return
	}
	if token := strings.TrimSpace(r.Header.Get(SessionHeader)); strings.HasPrefix(token, local.SessionPrefix) {
		if err := h.cfg.Store.DeleteSession(r.Context(), local.HashSession(token)); err != nil {
			h.cfg.Logger.Error("signin: end a session", "err", err)
			writeFailure(w, errInternal)
			return
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// newToken is a session token: SessionPrefix and 32 random bytes.
func newToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return local.SessionPrefix + base64.RawURLEncoding.EncodeToString(b), nil
}

// upper is s with its first letter capitalised.
func upper(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
