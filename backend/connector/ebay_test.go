package connector

import (
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func ebayFake(t *testing.T, pages func(path, offset string) (int, string)) (Kind, Source) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	input := regexp.MustCompile(`^sig1=(\("x-ebay-signature-key" "@method" "@path" "@authority"\);created=\d+)$`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/identity/v1/oauth2/token" {
			id, secret, ok := r.BasicAuth()
			if !ok || id != "app" || secret != "synthetic-secret" || r.FormValue("refresh_token") != "synthetic-refresh" {
				t.Error("not a refresh exchange with the app's keys")
			}
			fmt.Fprint(w, `{"access_token":"synthetic","token_type":"Bearer","expires_in":7200}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer synthetic" || r.Header.Get("X-EBAY-C-MARKETPLACE-ID") != "EBAY_DE" {
			t.Error("missing authorization or marketplace")
		}
		if strings.HasPrefix(r.URL.Path, "/sell/finances/") {
			m := input.FindStringSubmatch(r.Header.Get("Signature-Input"))
			signature, err := base64.StdEncoding.DecodeString(strings.Trim(strings.TrimPrefix(r.Header.Get("Signature"), "sig1="), ":"))
			if m == nil || err != nil || !ed25519.Verify(public, []byte("\"x-ebay-signature-key\": synthetic-jwe\n\"@method\": GET\n\"@path\": "+
				r.URL.Path+"\n\"@authority\": "+r.Host+"\n\"@signature-params\": "+m[1]), signature) {
				w.WriteHeader(http.StatusForbidden)
				return
			}
		}
		status, body := pages(r.URL.Path, r.URL.Query().Get("offset"))
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	secret, err := json.Marshal(map[string]string{"client_secret": "synthetic-secret", "refresh_token": "synthetic-refresh",
		"signing_key_jwe": "synthetic-jwe", "signing_key_private": base64.StdEncoding.EncodeToString(der)})
	if err != nil {
		t.Fatal(err)
	}
	return &ebayKind{api: srv.URL, finances: srv.URL, http: srv.Client()},
		Source{Secret: string(secret), Settings: json.RawMessage(`{"client_id":"app","marketplace_id":"EBAY_DE"}`)}
}

func TestEbaySignsAndPages(t *testing.T) {
	k, src := ebayFake(t, func(path, offset string) (int, string) {
		if path != "/sell/finances/v1/payout" {
			return http.StatusNoContent, ""
		}
		return http.StatusOK, `{"total":2,"payouts":[{"payoutId":"p` + offset + `","amount":{"value":"1.50","currency":"EUR"}}]}`
	})
	if _, err := k.Prepare(src); err != nil {
		t.Fatal(err)
	}
	if _, err := k.Discover(t.Context(), src); err != nil {
		t.Fatal(err)
	}
	var sink rowSink
	if _, err := k.Sync(t.Context(), src, Table{Name: "payouts"}, &sink); err != nil {
		t.Fatal(err)
	}
	if len(sink.rows) < 2 || sink.rows[0]["payout_id"] != "p0" || sink.rows[1]["payout_id"] != "p1" || sink.rows[0]["amount_value"] != "1.50" {
		t.Fatalf("rows = %v", sink.rows)
	}
}

func TestEbayLeavesOutGiftMessages(t *testing.T) {
	k, src := ebayFake(t, func(string, string) (int, string) {
		return http.StatusOK, `{"total":1,"orders":[{"orderId":"o","buyer":{"username":"x"},"lineItems":[{"sku":"s","giftDetails":{"message":"m"}}]}]}`
	})
	var sink rowSink
	if _, err := k.Sync(t.Context(), src, Table{Name: "orders"}, &sink); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(sink.rows[0]); strings.Contains(got, "giftDetails") || strings.Contains(got, "username") {
		t.Fatal(got)
	}
}

func TestEbayRefusesBrokenAnswers(t *testing.T) {
	for name, answer := range map[string]struct {
		status int
		body   string
	}{
		"short list": {http.StatusOK, `{"total":5}`},
		"no total":   {http.StatusOK, `{}`},
		"no key":     {http.StatusOK, `{"total":1,"transactions":[{}]}`},
		"forbidden":  {http.StatusForbidden, ""},
	} {
		t.Run(name, func(t *testing.T) {
			k, src := ebayFake(t, func(string, string) (int, string) { return answer.status, answer.body })
			_, err := k.Sync(t.Context(), src, Table{Name: "transactions"}, &rowSink{})
			var auth *AuthError
			if err == nil || (name == "forbidden") != errors.As(err, &auth) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}
