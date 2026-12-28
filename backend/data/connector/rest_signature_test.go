package connector

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The example of https://sellerapi.kaufland.com/?page=rest-api.
func TestRESTSignatureMatchesPublishedExample(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "https://sellerapi.kaufland.com/v2/units/", nil)
	s := restSignature{"Shop-Client-Key", "Shop-Timestamp", "Shop-Signature"}
	s.sign(req, nil, "client:a7d0cb1da1ddbc86c96ee5fedd341b7d8ebfbb2f5c83cfe0909f4e57f05dd403", time.Unix(1411055926, 0))
	if got := req.Header.Get("Shop-Signature"); got != "da0b65f51c0716c1d3fa658b7eaf710583630a762a98c9af8e9b392bd9df2e2a" {
		t.Fatalf("signature = %s", got)
	}
}

// A report's POST body is part of what is signed.
func TestRESTSignedPost(t *testing.T) {
	var server *httptest.Server
	server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mac := hmac.New(sha256.New, []byte("synthetic-secret"))
		mac.Write([]byte("POST\n" + server.URL + r.URL.RequestURI() + "\n" + string(body) + "\n" + r.Header.Get("X-Time")))
		if len(body) == 0 || r.Header.Get("X-Sign") != hex.EncodeToString(mac.Sum(nil)) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `[{"id":1}]`)
	}))
	defer server.Close()
	kind := &restKind{http: server.Client()}
	src := Source{Secret: "client:synthetic-secret", Settings: json.RawMessage(`{"url":"` + server.URL +
		`","auth":"hmac_sha256","signature":{"key_header":"X-Key","timestamp_header":"X-Time","signature_header":"X-Sign"},"root":{"name":"rows","path":"/rows","method":"REPORT_POST","body":{"report":"all"},"key":["id"]}}`)}
	var err error
	if src.Settings, err = kind.Prepare(src); err != nil {
		t.Fatal(err)
	}
	if _, err = kind.Discover(t.Context(), src); err != nil {
		t.Fatal(err)
	}
	src.Secret = "client:"
	if _, err := kind.Prepare(src); err == nil {
		t.Error("an empty signing secret was taken")
	}
}

// A read signs the URL it asks for, query included, and never sends the
// secret.
func TestRESTSignedRead(t *testing.T) {
	var server *httptest.Server
	server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mac := hmac.New(sha256.New, []byte("synthetic-secret"))
		mac.Write([]byte("GET\n" + server.URL + r.URL.RequestURI() + "\n\n" + r.Header.Get("X-Time")))
		if r.Header.Get("X-Key") != "client" || r.Header.Get("X-Sign") != hex.EncodeToString(mac.Sum(nil)) || r.Header.Get("Authorization") != "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `[{"id":1}]`)
	}))
	defer server.Close()
	kind := &restKind{http: server.Client()}
	src := Source{Secret: "client:synthetic-secret", Settings: json.RawMessage(`{"url":"` + server.URL +
		`","auth":"hmac_sha256","signature":{"key_header":"X-Key","timestamp_header":"X-Time","signature_header":"X-Sign"},"root":{"name":"rows","path":"/rows","query":{"storefront":"de"},"key":["id"]}}`)}
	var err error
	if src.Settings, err = kind.Prepare(src); err != nil {
		t.Fatal(err)
	}
	if _, err = kind.Discover(t.Context(), src); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"authorization", "X-Sign", "bad header"} {
		src.Settings = json.RawMessage(strings.Replace(string(src.Settings), `"X-Key"`, `"`+bad+`"`, 1))
		if _, err := kind.Prepare(src); err == nil {
			t.Errorf("header %q was taken", bad)
		}
		src.Settings = json.RawMessage(strings.Replace(string(src.Settings), `"`+bad+`"`, `"X-Key"`, 1))
	}
}
