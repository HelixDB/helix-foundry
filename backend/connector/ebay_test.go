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
	"strconv"
	"strings"
	"testing"
	"time"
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
		if r.URL.Path == "/commerce/identity/v1/user/" {
			fmt.Fprint(w, `{"userId":"ada","username":"ada-shop"}`)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/sell/finances/") {
			m := input.FindStringSubmatch(r.Header.Get("Signature-Input"))
			signature, err := base64.StdEncoding.DecodeString(strings.Trim(strings.TrimPrefix(r.Header.Get("Signature"), "sig1="), ":"))
			if len(r.Header.Values("Signature")) == 0 {
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprint(w, `{"errors":[{"errorId":215001,"message":"Missing x-ebay-signature-key header"}]}`)
				return
			}
			if m == nil || err != nil || !ed25519.Verify(public, []byte("\"x-ebay-signature-key\": synthetic-jwe\n\"@method\": GET\n\"@path\": "+
				r.URL.Path+"\n\"@authority\": "+r.Host+"\n\"@signature-params\": "+m[1]), signature) {
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprint(w, `{"errors":[{"errorId":215120,"message":"Signature validation failed"}]}`)
				return
			}
		}
		// eBay sorts payouts on request, never transactions.
		want := map[string]string{"/sell/finances/v1/payout": "payoutDate"}[r.URL.Path]
		if got := r.URL.Query().Get("sort"); got != want {
			t.Errorf("%s sort = %q, want %q", r.URL.Path, got, want)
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

// ebayPayouts is the page at offset of a list of total payouts.
func ebayPayouts(total int, offset string) string {
	from, _ := strconv.Atoi(offset)
	var rows []string
	for i := from; i < min(from+200, total); i++ {
		rows = append(rows, fmt.Sprintf(`{"payoutId":"p%d","amount":{"value":"1.50","currency":"EUR"}}`, i))
	}
	return fmt.Sprintf(`{"total":%d,"payouts":[%s]}`, total, strings.Join(rows, ","))
}

func TestEbaySignsAndPages(t *testing.T) {
	k, src := ebayFake(t, func(path, offset string) (int, string) {
		if path != "/sell/finances/v1/payout" {
			return http.StatusNoContent, ""
		}
		return http.StatusOK, ebayPayouts(201, offset)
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
	if len(sink.rows) != 201 || sink.rows[0]["payout_id"] != "p0" || sink.rows[200]["payout_id"] != "p200" || sink.rows[0]["amount_value"] != "1.50" {
		t.Fatalf("rows = %v", sink.rows)
	}
}

func TestEbayLeavesOutGiftMessages(t *testing.T) {
	k, src := ebayFake(t, func(string, string) (int, string) {
		return http.StatusOK, `{"total":1,"orders":[{"orderId":"o","buyer":{"username":"x"},"lineItems":[{"sku":"s","giftDetails":{"message":"m"},"itemLocation":{"postalCode":"1"}}]}]}`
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
		"null total": {http.StatusOK, `{"total":null}`},
		"repeated":   {http.StatusOK, `{"total":2,"transactions":[{"transactionId":"t","transactionType":"SALE","bookingEntry":"CREDIT"}]}`},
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

// eBay asks only EU and UK sellers to sign, and refuses them unsigned.
func TestEbaySigningKey(t *testing.T) {
	k, src := ebayFake(t, func(string, string) (int, string) { return http.StatusNoContent, "" })
	var secret map[string]string
	if err := json.Unmarshal([]byte(src.Secret), &secret); err != nil {
		t.Fatal(err)
	}
	with := func(jwe, private string) Source {
		sealed, err := json.Marshal(map[string]string{"client_secret": secret["client_secret"], "refresh_token": secret["refresh_token"],
			"signing_key_jwe": jwe, "signing_key_private": private})
		if err != nil {
			t.Fatal(err)
		}
		return Source{Secret: string(sealed), Settings: src.Settings}
	}
	_, other, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(other)
	if err != nil {
		t.Fatal(err)
	}
	unsigned := with("", "")
	if _, err := k.Prepare(unsigned); err != nil {
		t.Fatalf("no signing key: %v", err)
	}
	var auth *AuthError
	if _, err := k.Discover(t.Context(), unsigned); !errors.As(err, &auth) || !strings.Contains(err.Error(), "requires a signing key") {
		t.Fatalf("an EU seller unsigned: %v", err)
	}
	if _, err := k.Discover(t.Context(), with("synthetic-jwe", base64.StdEncoding.EncodeToString(der))); !errors.As(err, &auth) || !strings.Contains(err.Error(), "215120") {
		t.Fatalf("another key's signature: %v", err)
	}
	for _, half := range []Source{with("synthetic-jwe", ""), with("", secret["signing_key_private"]), with("synthetic-jwe", "nonsense")} {
		if _, err := k.Prepare(half); err == nil || !strings.Contains(err.Error(), "together") {
			t.Fatalf("half a signing key: %v", err)
		}
	}

	// A seller eBay asks no signature of is read without one.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/identity/v1/oauth2/token" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"access_token":"synthetic","token_type":"Bearer","expires_in":7200}`)
			return
		}
		if r.Header.Get("Signature")+r.Header.Get("Signature-Input")+r.Header.Get("x-ebay-signature-key") != "" {
			t.Errorf("signed %s without a key", r.URL.Path)
		}
		if r.URL.Path == "/commerce/identity/v1/user/" {
			fmt.Fprint(w, `{"userId":"ada"}`)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	if _, err := (&ebayKind{api: server.URL, finances: server.URL, http: server.Client()}).Discover(t.Context(), unsigned); err != nil {
		t.Fatalf("a seller outside the EU and the UK: %v", err)
	}
}

// A history start before what eBay keeps is read, and kept from, a day
// inside its retention.
func TestEbayRetention(t *testing.T) {
	k, src := ebayFake(t, func(string, string) (int, string) { return http.StatusNoContent, "" })
	src.Settings = json.RawMessage(`{"client_id":"app","marketplace_id":"EBAY_DE","history_start":"2015-01-01"}`)
	for name, want := range map[string]struct {
		years int
		dated string
	}{"transactions": {5, "transaction_date"}, "payouts": {5, "payout_date"}, "orders": {2, "creation_date"}} {
		var sink rowSink
		if _, err := k.Sync(t.Context(), src, Table{Name: name}, &sink); err != nil {
			t.Fatal(err)
		}
		if got := "before " + time.Now().UTC().AddDate(-want.years, 0, 2).Format(time.DateOnly) + " " + want.dated; sink.window != got {
			t.Errorf("%s keeps the rows %q, want %q", name, sink.window, got)
		}
		// One eBay still serves keeps none before it.
		served := src
		served.Settings = json.RawMessage(fmt.Sprintf(`{"client_id":"app","marketplace_id":"EBAY_DE","history_start":%q}`,
			time.Now().UTC().AddDate(0, 0, -30).Format(time.DateOnly)))
		var later rowSink
		if _, err := k.Sync(t.Context(), served, Table{Name: name}, &later); err != nil || later.unwritten {
			t.Errorf("%s from a first day eBay serves keeps the rows %q: %v", name, later.window, err)
		}
	}
}

// The form's one-line field runs a PEM key's lines together.
func TestEbayReadsAPEMKey(t *testing.T) {
	_, src := ebayFake(t, func(string, string) (int, string) { return http.StatusNoContent, "" })
	var secret map[string]string
	if err := json.Unmarshal([]byte(src.Secret), &secret); err != nil {
		t.Fatal(err)
	}
	key := secret["signing_key_private"]
	for _, sep := range []string{"", "\n", "\r\n", `\n`} {
		secret["signing_key_private"] = "-----BEGIN PRIVATE KEY-----" + sep + key + sep + "-----END PRIVATE KEY-----" + sep
		sealed, err := json.Marshal(secret)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ebayCredentials(string(sealed)); err != nil {
			t.Errorf("lines ended by %q: %v", sep, err)
		}
	}
}

// A row added between two offset pages repeats one and hides another, and an
// empty later page is not the end: the window is read again.
func TestEbayRereadsAShiftedList(t *testing.T) {
	for name, second := range map[string]string{
		"repeated": `{"total":201,"payouts":[{"payoutId":"p0"}]}`,
		"emptied":  "",
		"short":    `{"total":201,"payouts":[{"payoutId":"p0"}]}`,
		"swapped":  `{"total":201,"payouts":[{"payoutId":"late"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			k, src := ebayFake(t, func(_, offset string) (int, string) {
				calls++
				if calls == 2 {
					if second == "" {
						return http.StatusNoContent, ""
					}
					return http.StatusOK, second
				}
				return http.StatusOK, ebayPayouts(201, offset)
			})
			src.Settings = json.RawMessage(`{"client_id":"app","marketplace_id":"EBAY_DE","history_start":"` + time.Now().UTC().Format(time.DateOnly) + `"}`)
			var sink rowSink
			if _, err := k.Sync(t.Context(), src, Table{Name: "payouts"}, &sink); err != nil {
				t.Fatal(err)
			}
			if len(sink.rows) != 201 || sink.rows[0]["payout_id"] != "p0" || sink.rows[200]["payout_id"] != "p200" {
				t.Fatalf("rows = %v", sink.rows)
			}
		})
	}
}
