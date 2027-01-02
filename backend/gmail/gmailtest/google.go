// Package gmailtest is Google in memory, for tests: its OAuth and OpenID
// Connect endpoints and its Gmail MCP server, answering what a test says.
package gmailtest

import (
	"cmp"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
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

// The Gmail scopes Foundry asks for.
const (
	ScopeRead = "https://www.googleapis.com/auth/gmail.readonly"
	ScopeSend = "https://www.googleapis.com/auth/gmail.compose"
)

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
	// tokens by the account's subject, revoked the tokens revoked, and states
	// the calls whose questions aren't answered yet, by their state.
	codes   map[string]approval
	states  map[string]string
	refresh map[string]string
	revoked []string
	// scopes are what each account granted at its last sign-in, by subject.
	scopes map[string]string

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
	// Protocol, when set, is the only MCP version the server speaks: one
	// below AskingProtocol has no server/discover, and can't ask.
	Protocol string
	// NotifyStatus answers every notification, a call given up on among them,
	// when set.
	NotifyStatus int
	// Tool answers a call of the Gmail MCP server's tool: a tools/call
	// result, an Answer, or Asks.
	Tool func(name string, args map[string]any) any
	// Calls are the tools called, in order.
	Calls []Call
	// Bearers are the Authorization headers the MCP server was sent.
	Bearers []string
}

// AskingProtocol is the MCP version Google asks its person in.
const AskingProtocol = "2026-07-28"

// Call is one tool call, with what it answered a question with: State, and
// each response's action and content.
type Call struct {
	Name      string
	Args      map[string]any
	State     string
	Responses map[string]Response
}

// Response is a person's answer to one of a call's questions.
type Response struct {
	Action  string         `json:"action"`
	Content map[string]any `json:"content"`
}

// Asks is a call Google asks its person about first, as it does before
// outside mail is read: Then answers the same call made again with a choice
// that allows it, and Denied one that refuses, UserDenied unless set. The
// question's state is bound to the call's exact arguments: any other call
// that carries it is asked again.
type Asks struct {
	Message, Title string
	// Choices are values and labels, in turn; SearchChoices when empty.
	Choices []string
	// Then is a result, or a func() any that does the work it answers with.
	Then   any
	Denied any
	// OnAlways, when set, runs once an "always" choice was taken.
	OnAlways func()
}

// SearchChoices are what Google offers for a search, and ThreadChoices for a
// thread.
var (
	SearchChoices = []string{"ALLOW_ONCE", "Allow once", "ALLOW_TOOL_ALWAYS", "Always allow this tool", gmail.DenyOnce, "Don't allow"}
	ThreadChoices = []string{"ALLOW_ONCE", "Allow once", "ALLOW_RESOURCE_ALWAYS", "Always allow for this email", "ALLOW_TOOL_ALWAYS", "Always allow this tool",
		gmail.DenyOnce, "Don't allow"}
	// SendChoices are those for a send.
	SendChoices = []string{"ALLOW_ONCE", "Allow once", "ALLOW_AUDIENCE_ALWAYS", "Always allow for this recipient", "ALLOW_TOOL_ALWAYS", "Always allow this tool",
		gmail.DenyOnce, "Don't allow"}
)

// approvalChoice is Google's name of its one request, and of its one field.
const approvalChoice = "approval_choice"

// UserDenied is a call its person refused.
func UserDenied() map[string]any {
	return map[string]any{"isError": true, "content": []any{map[string]any{"type": "text", "text": "Action canceled."}},
		"_meta": map[string]any{"google.com/error": map[string]any{"code": 403, "details": []any{map[string]any{"reason": "UserDeniedAction"}}}}}
}

// Question is a call's result that asks its person: a form of one field,
// whose choices are values and labels, in turn.
func Question(message, title, state string, choices ...string) map[string]any {
	var values, labels []string
	for i := 0; i+1 < len(choices); i += 2 {
		values, labels = append(values, choices[i]), append(labels, choices[i+1])
	}
	return map[string]any{"resultType": "input_required", "requestState": state, "inputRequests": map[string]any{approvalChoice: map[string]any{
		"method": "elicitation/create", "params": map[string]any{"mode": "form", "message": message, "requestedSchema": map[string]any{
			"type": "object", "required": []string{approvalChoice}, "properties": map[string]any{approvalChoice: map[string]any{
				"type": "string", "title": title, "enum": values, "enumNames": labels}}}}}}}
}

// Answer is an HTTP answer of the MCP server's own, or, with Code, a
// JSON-RPC error, or, with Drop, a connection closed without one, or, with
// Hang, one that begins and never goes on until its client leaves.
type Answer struct {
	Drop    bool
	Hang    bool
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
	g := &Google{t: t, key: key, codes: map[string]approval{}, states: map[string]string{}, refresh: map[string]string{},
		scopes: map[string]string{}}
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
	g.refresh[subject], g.scopes[subject] = "refresh-"+subject+"-"+rand.Text(), ScopeRead+" "+ScopeSend
	return g.refresh[subject]
}

// granted reports whether the account of an MCP request's bearer let Foundry
// do what scope allows. A bearer no sign-in gave may do anything.
func (g *Google) granted(bearer, scope string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	scopes, known := g.scopes[strings.TrimPrefix(bearer, "Bearer access-")]
	return !known || slices.Contains(strings.Fields(scopes), scope)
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
				answer(w, http.StatusOK, map[string]any{"access_token": "access-" + subject, "token_type": "Bearer", "expires_in": 3599, "scope": g.scopes[subject]})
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
	g.scopes[a.account.Subject] = a.account.Scope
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
			Meta            map[string]json.RawMessage `json:"_meta"`
			ProtocolVersion string                     `json:"protocolVersion"`
			Name            string                     `json:"name"`
			Arguments       map[string]any             `json:"arguments"`
			RequestState    string                     `json:"requestState"`
			InputResponses  map[string]Response        `json:"inputResponses"`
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
	tool, protocol := g.Tool, cmp.Or(g.Protocol, AskingProtocol)
	if req.Method == "tools/call" {
		g.Calls = append(g.Calls, Call{Name: req.Params.Name, Args: req.Params.Arguments, State: req.Params.RequestState, Responses: req.Params.InputResponses})
	}
	g.mu.Unlock()
	switch {
	case len(req.ID) == 0:
		w.WriteHeader(cmp.Or(g.NotifyStatus, http.StatusAccepted))
	case req.Method == "server/discover" && protocol >= AskingProtocol:
		reply(map[string]any{"resultType": "complete", "supportedVersions": []string{protocol}, "capabilities": map[string]any{"tools": map[string]any{}},
			"ttlMs": 0, "cacheScope": "private"})
	case req.Method == "initialize" && protocol < AskingProtocol:
		reply(map[string]any{"protocolVersion": protocol, "capabilities": map[string]any{"tools": map[string]any{}},
			"serverInfo": map[string]any{"name": "gmail", "version": "1"}})
	case req.Method == "tools/call" && tool != nil:
		result := tool(req.Params.Name, req.Params.Arguments)
		if asks, ok := result.(Asks); ok {
			var caps struct {
				Elicitation struct {
					Form *struct{} `json:"form"`
				} `json:"elicitation"`
			}
			if raw := req.Params.Meta["io.modelcontextprotocol/clientCapabilities"]; json.Unmarshal(raw, &caps) != nil || caps.Elicitation.Form == nil {
				refuse(-32021, "missing required client capability")
				return
			}
			result = g.asked(asks, req.Params.Name, req.Params.Arguments, req.Params.RequestState, req.Params.InputResponses[approvalChoice])
		}
		own, ok := result.(Answer)
		switch {
		case own.Drop:
			panic(http.ErrAbortHandler)
		case own.Hang:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_ = http.NewResponseController(w).Flush()
			<-r.Context().Done()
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

// asked is what a call Google asks its person about gets: the question,
// again too for a state of another call's, one already answered, or a choice
// it didn't offer; else what the answer leads to.
func (g *Google) asked(a Asks, name string, args map[string]any, state string, given Response) any {
	if len(a.Choices) == 0 {
		a.Choices = SearchChoices
	}
	raw, _ := json.Marshal(args)
	call := name + string(raw)
	choice, _ := given.Content[approvalChoice].(string)
	at := slices.Index(a.Choices, choice)
	g.mu.Lock()
	taken := state != "" && g.states[state] == call && given.Action == "accept" && at >= 0 && at%2 == 0
	fresh := "state-" + rand.Text()
	if taken {
		delete(g.states, state)
	} else {
		g.states[fresh] = call
	}
	g.mu.Unlock()
	if taken {
		if strings.HasSuffix(choice, "_ALWAYS") && a.OnAlways != nil {
			a.OnAlways()
		}
		switch {
		case choice != gmail.DenyOnce:
			if do, ok := a.Then.(func() any); ok {
				return do()
			}
			return a.Then
		case a.Denied != nil:
			return a.Denied
		}
		return UserDenied()
	}
	return Question(a.Message, a.Title, fresh, a.Choices...)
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

// Called are the names of the tools called so far, in order, also while a
// call its client gave up on is still being answered.
func (g *Google) Called() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := []string{}
	for _, c := range g.Calls {
		out = append(out, c.Name)
	}
	return out
}
