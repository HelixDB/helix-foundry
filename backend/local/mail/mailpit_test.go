package mail

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net"
	"net/http"
	"net/smtp"
	"os"
	"strconv"
	"strings"
	"testing"
)

// mailpitAPI calls a Mailpit's API at api, decoding its answer into out.
func mailpitAPI(t *testing.T, api, method, path string, out any) {
	t.Helper()
	req, err := http.NewRequest(method, api+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("mailpit %s %s: %s", method, path, res.Status)
	}
	if out != nil {
		if err := json.NewDecoder(res.Body).Decode(out); err != nil {
			t.Fatal(err)
		}
	}
}

// serverCert is the certificate addr's server shows after STARTTLS, read
// without checking it: what the test then trusts, and nothing else.
func serverCert(t *testing.T, addr, host string) *x509.Certificate {
	t.Helper()
	c, err := smtp.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	// #nosec G402 -- only to read the certificate the test then pins.
	if err := c.StartTLS(&tls.Config{ServerName: host, InsecureSkipVerify: true}); err != nil {
		t.Fatal(err)
	}
	state, ok := c.TLSConnectionState()
	if !ok || len(state.PeerCertificates) == 0 {
		t.Fatal("no certificate after STARTTLS")
	}
	return state.PeerCertificates[0]
}

// Against a real server (Mailpit, compose.test.yaml's mailpit-tls), an email
// goes over STARTTLS, its certificate checked, signed in with the password
// the Sender reads: it arrives once, as written. An untrusted certificate,
// a wrong password and plaintext are refused, and send nothing. Runs only
// with FOUNDRY_TEST_SMTP_STARTTLS (its SMTP address, localhost:port, the
// name its certificate holds) and FOUNDRY_TEST_MAILPIT_STARTTLS (its API).
func TestSendThroughMailpitOverSTARTTLS(t *testing.T) {
	addr, api := os.Getenv("FOUNDRY_TEST_SMTP_STARTTLS"), strings.TrimRight(os.Getenv("FOUNDRY_TEST_MAILPIT_STARTTLS"), "/")
	if addr == "" || api == "" {
		t.Skip("FOUNDRY_TEST_SMTP_STARTTLS and FOUNDRY_TEST_MAILPIT_STARTTLS name a Mailpit with STARTTLS and AUTH")
	}
	host, portText, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(serverCert(t, addr, host))
	cfg := Config{Host: host, Port: port, Username: "foundry", From: "Foundry <foundry@acme.example>", To: "ada@acme.example"}
	mailpitAPI(t, api, http.MethodDelete, "/api/v1/messages", nil)

	// Refused: the system's roots don't hold the server's certificate, the
	// password is wrong, and in plaintext the server takes nothing.
	if err := sender(t, cfg, nil, "secret").Send(context.Background(), ada, email); err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Fatalf("an untrusted certificate: %v", err)
	}
	if err := sender(t, cfg, roots, "wrong").Send(context.Background(), ada, email); err == nil || !strings.Contains(err.Error(), "sign in") {
		t.Fatalf("a wrong password: %v", err)
	}
	plain := cfg
	plain.Username, plain.TLS = "", NoTLS
	if err := sender(t, plain, nil, "").Send(context.Background(), ada, email); err == nil {
		t.Fatal("sent in plaintext to a server that requires STARTTLS and AUTH")
	}

	s := sender(t, cfg, roots, "secret")
	if err := s.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := s.Send(context.Background(), ada, email); err != nil {
		t.Fatal(err)
	}
	var list struct {
		Total    int
		Messages []struct {
			ID      string
			Subject string
			From    struct{ Address, Name string }
			To      []struct{ Address string }
		}
	}
	mailpitAPI(t, api, http.MethodGet, "/api/v1/messages", &list)
	if list.Total != 1 || len(list.Messages) != 1 {
		t.Fatalf("Mailpit holds %d emails, want 1: %+v", list.Total, list.Messages)
	}
	m := list.Messages[0]
	if m.Subject != email.Subject || m.From.Address != "foundry@acme.example" || m.From.Name != "Foundry" ||
		len(m.To) != 1 || m.To[0].Address != ada.Email {
		t.Fatalf("email %+v", m)
	}
	var body struct{ Text, HTML string }
	mailpitAPI(t, api, http.MethodGet, "/api/v1/message/"+m.ID, &body)
	if strings.TrimSpace(strings.ReplaceAll(body.Text, "\r\n", "\n")) != strings.TrimSpace(email.Text) || !strings.Contains(body.HTML, "<b>ready</b>") {
		t.Fatalf("email body:\n%s\n%s", body.Text, body.HTML)
	}
}
