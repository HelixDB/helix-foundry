package connector

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// The credential buys a token on the same origin, which the reads carry. A
// revoked token is replaced once, and a rotating refresh token is refused.
func TestRESTOAuth2(t *testing.T) {
	for _, tc := range []struct {
		name, token, secret, answer string
		tokens                      int
		auth                        bool
	}{
		{"client credentials", `"grant":"client_credentials","scope":"orders"`, "app:synthetic",
			`{"access_token":"t%d","expires_in":1800}`, 2, false},
		{"refresh token", `"grant":"refresh_token","client_auth":"basic"`, "app:syn+thetic:v^1.1#a:b",
			`{"access_token":"t%d","expires_in":7200}`, 2, false},
		{"rotating refresh token", `"grant":"refresh_token"`, "app:synthetic:pasted-rt",
			`{"access_token":"t%d","refresh_token":"replaced-rt"}`, 1, true},
		{"refresh token given back", `"grant":"refresh_token"`, "app:synthetic:pasted-rt",
			`{"access_token":"t%d","refresh_token":"pasted-rt"}`, 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tokens := 0
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/token" {
					tokens++
					user, password, basic := r.BasicAuth()
					if basic {
						password, _ = url.QueryUnescape(password)
					} else {
						user, password = r.PostFormValue("client_id"), r.PostFormValue("client_secret")
					}
					if r.Method != http.MethodPost || user != "app" || password != strings.Split(tc.secret, ":")[1] {
						t.Error("unexpected token request")
					}
					grant, scope, asBasic := "refresh_token", "", strings.Contains(tc.token, `"client_auth":"basic"`)
					if strings.Contains(tc.token, "client_credentials") {
						grant, scope = "client_credentials", "orders"
					}
					if r.PostFormValue("grant_type") != grant || r.PostFormValue("scope") != scope || basic != asBasic {
						t.Errorf("token request: grant %q, scope %q, basic %t", r.PostFormValue("grant_type"), r.PostFormValue("scope"), basic)
					}
					if parts := strings.SplitN(tc.secret, ":", 3); len(parts) == 3 && r.PostFormValue("refresh_token") != parts[2] {
						t.Error("unexpected refresh token")
					}
					_, _ = io.WriteString(w, strings.Replace(tc.answer, "%d", string(rune('0'+tokens)), 1))
					return
				}
				// The first token is revoked before the read.
				if r.Header.Get("Authorization") != "Bearer t2" {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				_, _ = io.WriteString(w, `[{"id":1}]`)
			}))
			defer server.Close()
			kind := &restKind{http: server.Client()}
			src := Source{Secret: tc.secret, Settings: json.RawMessage(`{"url":"` + server.URL +
				`","auth":"oauth2","token":{"path":"/token",` + tc.token + `},"root":{"name":"rows","path":"/rows","key":["id"]}}`)}
			var err error
			if src.Settings, err = kind.Prepare(src); err != nil {
				t.Fatal(err)
			}
			_, err = kind.Discover(t.Context(), src)
			var auth *AuthError
			if errors.As(err, &auth) != tc.auth || (err != nil) != tc.auth || tokens != tc.tokens {
				t.Fatalf("tokens = %d, err = %v", tokens, err)
			}
			if err == nil {
				return
			}
			// The pasted token is spent by then, and no token is shown.
			for _, want := range []string{"has now been used", "get a new one", "never share one"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("err = %v, want %q", err, want)
				}
			}
			for _, secret := range []string{"pasted-rt", "replaced-rt", "synthetic", "t1"} {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("err shows a credential: %v", err)
				}
			}
		})
	}
}

// Django OAuth Toolkit's token path ends in a slash, and is asked with it.
func TestRESTOAuth2TokenPathKeepsItsSlash(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/o/token/":
			_, _ = io.WriteString(w, `{"access_token":"t"}`)
		case "/rows":
			_, _ = io.WriteString(w, `[{"id":1}]`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	kind := &restKind{http: server.Client()}
	src := Source{Secret: "a:b", Settings: json.RawMessage(`{"url":"` + server.URL +
		`","auth":"oauth2","token":{"path":"/o/token/","grant":"client_credentials"},"root":{"name":"rows","path":"/rows","key":["id"]}}`)}
	var err error
	if src.Settings, err = kind.Prepare(src); err != nil {
		t.Fatal(err)
	}
	if _, err := kind.Discover(t.Context(), src); err != nil {
		t.Fatal(err)
	}
}

func TestRESTOAuth2RefusesDefinitions(t *testing.T) {
	kind := &restKind{}
	for _, tc := range []struct{ auth, secret string }{
		{`"auth":"oauth2"`, "a:b"},
		{`"auth":"bearer","token":{"path":"/t","grant":"client_credentials"}`, "a"},
		{`"auth":"oauth2","token":{"path":"https://elsewhere.example/t","grant":"client_credentials"}`, "a:b"},
		{`"auth":"oauth2","token":{"path":"/../t","grant":"client_credentials"}`, "a:b"},
		{`"auth":"oauth2","token":{"path":"/","grant":"client_credentials"}`, "a:b"},
		{`"auth":"oauth2","token":{"path":"/t//","grant":"client_credentials"}`, "a:b"},
		{`"auth":"oauth2","token":{"path":"/o//t","grant":"client_credentials"}`, "a:b"},
		{`"auth":"oauth2","token":{"path":"/../","grant":"client_credentials"}`, "a:b"},
		{`"auth":"oauth2","token":{"path":"/t","grant":"password"}`, "a:b"},
		{`"auth":"oauth2","token":{"path":"/t","grant":"refresh_token"}`, "a:b"},
	} {
		src := Source{Secret: tc.secret, Settings: json.RawMessage(`{"url":"https://rows.example",` + tc.auth + `,"root":{"name":"rows","path":"/rows","key":["id"]}}`)}
		if _, err := kind.Prepare(src); err == nil {
			t.Errorf("%s was taken", tc.auth)
		}
	}
}

// A limited token endpoint is waited for, not taken as a rejected credential.
func TestRESTOAuth2TokenRateLimit(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "300")
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	kind := &restKind{http: server.Client()}
	src := Source{Secret: "a:b", Settings: json.RawMessage(`{"url":"` + server.URL +
		`","auth":"oauth2","token":{"path":"/token","grant":"client_credentials"},"root":{"name":"rows","path":"/rows","key":["id"]}}`)}
	_, err := kind.Discover(t.Context(), src)
	var limit *RateLimitError
	var auth *AuthError
	if !errors.As(err, &limit) || errors.As(err, &auth) {
		t.Fatalf("err = %v", err)
	}
}
