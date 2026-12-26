// Package gmailtest is Google in memory, for tests: its OAuth and OpenID
// Connect endpoints and its Gmail MCP server, answering what a test says.
package gmailtest

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"

	"github.com/helixdb/helix-foundry/backend/gmail"
)

// The OAuth client Google knows.
const (
	ClientID     = "foundry-client.apps.example.com"
	ClientSecret = "client-secret"
)

// ScopeRead is the Gmail scope Foundry asks for.
const ScopeRead = "https://www.googleapis.com/auth/gmail.readonly"

// Account is a Google account that approves a sign-in.
type Account struct {
	Subject, Address string
	// Unverified is an address Google hasn't seen verified.
	Unverified bool
	// Scope is what they granted; "" is everything asked for.
	Scope string
	// NoRefreshToken gives none.
	NoRefreshToken bool
	// Claims replace the id token's own; NoIDToken leaves it out.
	Claims    map[string]any
	NoIDToken bool
}

// Google is one Google. Set its fields before the call they answer.
type Google struct {
	*httptest.Server
	t   testing.TB
	key *rsa.PrivateKey

	mu sync.Mutex
	// codes are the approvals not yet exchanged, refresh the live refresh
	// tokens by the account's subject, and revoked the tokens revoked.
	codes   map[string]approval
	refresh map[string]string
	revoked []string

	// TokenStatus and TokenBody answer every token request, when set.
	TokenStatus int
	TokenBody   string
	// CertsStatus answers every request for the keys id tokens are signed
	// with, when set.
	CertsStatus int
	// RevokeStatus answers every revocation; 0 is 200. OnRevoke, when set,
	// runs before each is answered.
	RevokeStatus int
	OnRevoke     func()
	// Tool answers a call of the Gmail MCP server's tool: a tools/call
	// result, or an Answer.
	Tool func(name string, args map[string]any) any
	// Calls are the tools called, in order.
	Calls []Call
	// Bearers are the Authorization headers the MCP server was sent.
	Bearers []string
}

// Call is one tool call.
type Call struct {
	Name string
	Args map[string]any
}

// Answer is an HTTP answer of the MCP server's own, or, with Code, a
// JSON-RPC error.
type Answer struct {
	Status  int
	Body    string
	Code    int
	Message string
}

type approval struct {
	account             Account
	challenge, redirect string
}

// New starts a Google that t's end stops.
func New(t testing.TB) *Google {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	g := &Google{t: t, key: key, codes: map[string]approval{}, refresh: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /certs", func(w http.ResponseWriter, _ *http.Request) {
		if g.CertsStatus != 0 {
			w.WriteHeader(g.CertsStatus)
			return
		}
		answer(w, http.StatusOK, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "k1", Algorithm: "RS256", Use: "sig"}}})
	})
	mux.HandleFunc("POST /token", g.token)
	mux.HandleFunc("POST /revoke", g.revoke)
	mux.HandleFunc("/mcp", g.mcp)
	g.Server = httptest.NewServer(mux)
	t.Cleanup(g.Close)
	return g
}

// Client is Foundry's client of g, whose sign-ins return to siteURL.
func (g *Google) Client(siteURL string, opts ...gmail.Option) *gmail.Client {
	return gmail.New(ClientID, ClientSecret, siteURL, append([]gmail.Option{gmail.WithEndpoints(gmail.Endpoints{
		Auth: g.URL + "/auth", Token: g.URL + "/token", Revoke: g.URL + "/revoke", Issuer: g.URL, Certs: g.URL + "/certs", MCP: g.URL + "/mcp",
	})}, opts...)...)
}

// Approve is account approving the sign-in at authorizeURL: the state and the
// code the browser brings back.
func (g *Google) Approve(authorizeURL string, account Account) (state, code string) {
	g.t.Helper()
	u, err := url.Parse(authorizeURL)
	if err != nil {
		g.t.Fatal(err)
	}
	q := u.Query()
	if account.Scope == "" {
		account.Scope = q.Get("scope")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	code = "code-" + rand.Text()
	g.codes[code] = approval{account: account, challenge: q.Get("code_challenge"), redirect: q.Get("redirect_uri")}
	return q.Get("state"), code
}

// Revoked are the tokens revoked, in order.
func (g *Google) Revoked() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.revoked...)
}

// RefreshToken is the live refresh token of the account subject.
func (g *Google) RefreshToken(subject string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.refresh[subject]
}

// Grant gives subject a refresh token, as a sign-in does.
func (g *Google) Grant(subject string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refresh[subject] = "refresh-" + subject + "-" + rand.Text()
	return g.refresh[subject]
}

// End ends subject's grant, as a revocation at Google does.
func (g *Google) End(subject string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.refresh, subject)
}

func (g *Google) token(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.TokenStatus != 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(g.TokenStatus)
		_, _ = w.Write([]byte(g.TokenBody))
		return
	}
	if r.Form.Get("client_id") != ClientID || r.Form.Get("client_secret") != ClientSecret {
		answer(w, http.StatusUnauthorized, map[string]any{"error": "invalid_client"})
		return
	}
	refused := func() { answer(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant"}) }
	if r.Form.Get("grant_type") == "refresh_token" {
		for subject, held := range g.refresh {
			if held == r.Form.Get("refresh_token") {
				answer(w, http.StatusOK, map[string]any{"access_token": "access-" + subject, "token_type": "Bearer", "expires_in": 3599})
				return
			}
		}
		refused()
		return
	}
	a, ok := g.codes[r.Form.Get("code")]
	delete(g.codes, r.Form.Get("code"))
	sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
	if !ok || a.redirect != r.Form.Get("redirect_uri") || a.challenge != base64.RawURLEncoding.EncodeToString(sum[:]) {
		refused()
		return
	}
	out := map[string]any{"access_token": "access-" + a.account.Subject, "token_type": "Bearer", "expires_in": 3599, "scope": a.account.Scope}
	if !a.account.NoRefreshToken {
		g.refresh[a.account.Subject] = "refresh-" + a.account.Subject + "-" + rand.Text()
		out["refresh_token"] = g.refresh[a.account.Subject]
	}
	if !a.account.NoIDToken {
		now := time.Now()
		claims := map[string]any{"iss": g.URL, "aud": ClientID, "sub": a.account.Subject, "email": a.account.Address, "email_verified": !a.account.Unverified,
			"iat": now.Unix(), "exp": now.Add(time.Hour).Unix()}
		for k, v := range a.account.Claims {
			claims[k] = v
		}
		out["id_token"] = g.sign(claims)
	}
	answer(w, http.StatusOK, out)
}

func (g *Google) sign(claims map[string]any) string {
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: g.key}, (&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", "k1"))
	if err != nil {
		g.t.Error(err)
		return ""
	}
	payload, _ := json.Marshal(claims)
	signed, err := signer.Sign(payload)
	if err != nil {
		g.t.Error(err)
		return ""
	}
	raw, _ := signed.CompactSerialize()
	return raw
}

// revoke ends the whole grant of the token's account, as Google does.
func (g *Google) revoke(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	if g.OnRevoke != nil {
		g.OnRevoke()
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	token := r.Form.Get("token")
	g.revoked = append(g.revoked, token)
	if g.RevokeStatus != 0 {
		w.WriteHeader(g.RevokeStatus)
		return
	}
	for subject, held := range g.refresh {
		if held == token || "access-"+subject == token {
			delete(g.refresh, subject)
			w.WriteHeader(http.StatusOK)
			return
		}
	}
	answer(w, http.StatusBadRequest, map[string]any{"error": "invalid_token"})
}

// mcp is the Gmail MCP server over Streamable HTTP, answering in JSON.
func (g *Google) mcp(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			ProtocolVersion string         `json:"protocolVersion"`
			Name            string         `json:"name"`
			Arguments       map[string]any `json:"arguments"`
		} `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	reply := func(result any) {
		answer(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
	}
	refuse := func(code int, message string) {
		answer(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": code, "message": message}})
	}
	g.mu.Lock()
	g.Bearers = append(g.Bearers, r.Header.Get("Authorization"))
	tool := g.Tool
	if req.Method == "tools/call" {
		g.Calls = append(g.Calls, Call{Name: req.Params.Name, Args: req.Params.Arguments})
	}
	g.mu.Unlock()
	switch {
	case len(req.ID) == 0:
		w.WriteHeader(http.StatusAccepted)
	case req.Method == "initialize":
		reply(map[string]any{"protocolVersion": req.Params.ProtocolVersion, "capabilities": map[string]any{"tools": map[string]any{}},
			"serverInfo": map[string]any{"name": "gmail", "version": "1"}})
	case req.Method == "tools/call" && tool != nil:
		result := tool(req.Params.Name, req.Params.Arguments)
		own, ok := result.(Answer)
		switch {
		case !ok:
			reply(result)
		case own.Code != 0:
			refuse(own.Code, own.Message)
		default:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(own.Status)
			_, _ = w.Write([]byte(own.Body))
		}
	default:
		refuse(-32601, "no such method")
	}
}

// Text is a tool's result as one JSON text block.
func Text(v any) map[string]any {
	raw, _ := json.Marshal(v)
	return map[string]any{"content": []any{map[string]any{"type": "text", "text": string(raw)}}}
}

// Structured is a tool's result as structured content.
func Structured(v any) map[string]any {
	return map[string]any{"content": []any{}, "structuredContent": v}
}

func answer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
