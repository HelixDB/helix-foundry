package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	jose "github.com/go-jose/go-jose/v4"

	"github.com/helixdb/helix-foundry/backend/host/local"
	"github.com/helixdb/helix-foundry/backend/host/local/directory"
	"github.com/helixdb/helix-foundry/backend/store"
)

// idp is an OpenID provider in memory, for a team install's sign-in: it
// signs the next person in as claims.
type idp struct {
	*httptest.Server
	key *rsa.PrivateKey

	mu     sync.Mutex
	nonces map[string]string
	claims map[string]any
}

func newIDP(t *testing.T, clientID, secret string) *idp {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &idp{key: key, nonces: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"issuer": p.URL, "authorization_endpoint": p.URL + "/authorize",
			"token_endpoint": p.URL + "/token", "jwks_uri": p.URL + "/jwks", "id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "k", Algorithm: "RS256", Use: "sig"}}})
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		id, pass, ok := r.BasicAuth()
		if !ok {
			id, pass = r.Form.Get("client_id"), r.Form.Get("client_secret")
		}
		p.mu.Lock()
		nonce, found := p.nonces[r.Form.Get("code")]
		claims := p.claims
		p.mu.Unlock()
		if id != clientID || pass != secret || !found {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		body := map[string]any{"iss": p.URL, "aud": clientID, "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "nonce": nonce}
		for k, v := range claims {
			body[k] = v
		}
		signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", "k"))
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		payload, _ := json.Marshal(body)
		obj, _ := signer.Sign(payload)
		raw, _ := obj.CompactSerialize()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "token_type": "Bearer", "id_token": raw})
	})
	p.Server = httptest.NewServer(mux)
	t.Cleanup(p.Close)
	return p
}

// signIn signs a person in through the install's routes as the site does,
// and returns their session token.
func (p *idp) signIn(t *testing.T, rest string, claims map[string]any) string {
	t.Helper()
	verifier := strings.Repeat("v", 43)
	sum := sha256.Sum256([]byte(verifier))
	var start struct{ AuthorizationURL string }
	if code := call(t, "POST", rest+"/v1/team/sign-in:start", siteToken, map[string]string{"redirectUri": "https://foundry.acme.com/login/callback",
		"state": "s", "nonce": "n", "codeChallenge": base64.RawURLEncoding.EncodeToString(sum[:])}, &start); code != http.StatusOK {
		t.Fatalf("start = %d", code)
	}
	u, err := url.Parse(start.AuthorizationURL)
	if err != nil || !strings.HasPrefix(start.AuthorizationURL, p.URL) {
		t.Fatalf("authorization URL %q", start.AuthorizationURL)
	}
	p.mu.Lock()
	code := "code-" + claims["sub"].(string)
	p.nonces[code] = u.Query().Get("nonce")
	p.claims = claims
	p.mu.Unlock()
	var session struct{ SessionToken string }
	if status := call(t, "POST", rest+"/v1/team/sign-in:finish", siteToken, map[string]string{"code": code, "codeVerifier": verifier,
		"redirectUri": "https://foundry.acme.com/login/callback", "nonce": "n"}, &session); status != http.StatusOK {
		t.Fatalf("finish = %d", status)
	}
	return session.SessionToken
}

// A team install end to end: people sign in through the identity provider,
// each call is theirs by their session and checked against their role, and
// the site token calls nothing as anyone.
func TestTeamFront(t *testing.T) {
	rootDSN := os.Getenv("HELIX_TEST_ROOT_DSN")
	if rootDSN == "" {
		t.Skip("no test MySQL: set HELIX_TEST_ROOT_DSN")
	}
	const schema = "foundry_cmd_team_test"
	root, err := sql.Open("mysql", rootDSN)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{"DROP DATABASE IF EXISTS " + schema, "CREATE DATABASE " + schema} {
		if _, err := root.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	db, err := openDB(ctx, rootDSN+schema)
	if err != nil {
		t.Fatal(err)
	}
	if err := local.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}

	provider := newIDP(t, "0oa123", "client-secret")
	teamEnvironment(t)
	t.Setenv("HELIX_LOCAL__AWS_SECRETS__OIDC_CLIENT_SECRET", "")
	t.Setenv("HELIX_LOCAL__AWS_SECRETS__DB", "")
	t.Setenv("HELIX_LOCAL__TEAM__OIDC__CLIENT_SECRET", "client-secret")
	t.Setenv("HELIX_LOCAL__TEAM__OIDC__ISSUER", provider.URL)
	cfg, err := load("foundry.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Local.Listen.REST, cfg.Local.Listen.GRPC = freeAddr(t), freeAddr(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	dir := directory.NewStore(db)
	directorySvc := directory.NewService(dir, "http://127.0.0.1:1", http.DefaultClient)
	directorySvc.EnableTeam(cfg.teamPolicy(), cfg.Local.Team.WorkspaceName)
	ws, err := directorySvc.SeedWorkspace(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f, err := newFront(ctx, cfg, logger, newProbes(db.PingContext, logger), directorySvc, dir, store.NewMySQL(db, local.Workspaces{}),
		aws.Config{Region: "us-east-2"}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = f.Start(ctx); close(done) }()
	t.Cleanup(func() {
		_ = f.Stop(context.Background())
		cancel()
		<-done
		_ = db.Close()
		_, _ = root.Exec("DROP DATABASE IF EXISTS " + schema)
		_ = root.Close()
	})
	rest := "http://" + cfg.Local.Listen.REST

	// The site token signs people in, and is no one.
	if code := call(t, "GET", rest+"/v1/whoami", siteToken, nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("whoami with the site token: %d", code)
	}
	if code := call(t, "POST", rest+"/v1/team/sign-in:start", "wrong", map[string]string{}, nil); code != http.StatusUnauthorized {
		t.Fatalf("sign-in without the site token: %d", code)
	}

	ada := provider.signIn(t, rest, map[string]any{"sub": "1", "email": "ada@acme.com", "email_verified": true, "name": "Ada"})
	bob := provider.signIn(t, rest, map[string]any{"sub": "2", "email": "bob@acme.com", "email_verified": true, "name": "Bob"})
	var me struct {
		User       struct{ Email string }
		Workspaces []struct{ WorkspaceID, Role string }
	}
	if code := call(t, "GET", rest+"/v1/whoami", bob, nil, &me); code != http.StatusOK || me.User.Email != "bob@acme.com" ||
		len(me.Workspaces) != 1 || me.Workspaces[0].Role != "WORKSPACE_ROLE_MEMBER" || me.Workspaces[0].WorkspaceID != ws.GetId() {
		t.Fatalf("bob's whoami = %d %+v", code, me)
	}
	members := rest + "/v1/workspaces/" + ws.GetId() + "/members"
	var list struct {
		Members []struct {
			ID   string
			Role string
			User struct{ Email string }
		}
	}
	if code := call(t, "GET", members, bob, nil, &list); code != http.StatusOK || len(list.Members) != 2 || list.Members[0].Role != "WORKSPACE_ROLE_OWNER" {
		t.Fatalf("members = %d %+v", code, list)
	}
	invite := map[string]string{"email": "carol@acme.com", "role": "WORKSPACE_ROLE_ADMIN"}
	if code := call(t, "POST", members+":invite", bob, invite, nil); code != http.StatusForbidden {
		t.Fatalf("a member invited: %d", code)
	}
	if code := call(t, "POST", members+":invite", ada, invite, nil); code != http.StatusOK {
		t.Fatalf("the owner's invite: %d", code)
	}
	bobID := list.Members[1].ID
	var updated struct{ Member struct{ Role string } }
	if code := call(t, "PATCH", members+"/"+bobID, ada, map[string]string{"role": "WORKSPACE_ROLE_ADMIN"}, &updated); code != http.StatusOK ||
		updated.Member.Role != "WORKSPACE_ROLE_ADMIN" {
		t.Fatalf("make bob an admin = %d %+v", code, updated)
	}
	// Now an admin, Bob may invite.
	if code := call(t, "POST", members+":invite", bob, map[string]string{"email": "dan@acme.com", "role": "WORKSPACE_ROLE_MEMBER"}, nil); code != http.StatusOK {
		t.Fatalf("an admin's invite: %d", code)
	}
	// Signing out ends Bob's session.
	req, _ := http.NewRequest("POST", rest+"/v1/team/sign-out", nil)
	req.Header.Set("Authorization", "Bearer "+siteToken)
	req.Header.Set("X-Foundry-Session", bob)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("sign-out = %v, %v", resp, err)
	}
	_ = resp.Body.Close()
	if code := call(t, "GET", rest+"/v1/whoami", bob, nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("a signed-out session: %d", code)
	}
	// And the MCP takes no person's session.
	if code := call(t, "POST", rest+"/mcp", ada, map[string]any{}, nil); code != http.StatusUnauthorized && code != http.StatusForbidden {
		t.Fatalf("mcp with a session: %d", code)
	}
}
