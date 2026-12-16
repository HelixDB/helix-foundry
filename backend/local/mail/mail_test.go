package mail

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"errors"
	"io"
	"math/big"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/ports"
)

// A local.mail the install can send with, and each way one can't.
func TestValidate(t *testing.T) {
	ok := Config{Host: "smtp.acme.com", From: "Foundry <foundry@acme.com>", To: "ada@acme.com"}
	for name, c := range map[string]struct {
		cfg  Config
		team bool
		pass bool
	}{
		"off":                  {Config{}, false, false},
		"standalone":           {ok, false, false},
		"implicit TLS":         {with(ok, func(c *Config) { c.TLS, c.Port = ImplicitTLS, 2465 }), false, false},
		"a relay in plaintext": {with(ok, func(c *Config) { c.TLS = NoTLS }), false, false},
		"signed in":            {with(ok, func(c *Config) { c.Username = "foundry" }), false, true},
		"team":                 {with(ok, func(c *Config) { c.To = "" }), true, false},
	} {
		if err := c.cfg.Validate(c.team, c.pass); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, c := range map[string]struct {
		cfg  Config
		team bool
		pass bool
		want string
	}{
		"no host":                   {with(ok, func(c *Config) { c.Host = "" }), false, false, "local.mail.host"},
		"a host with a port":        {with(ok, func(c *Config) { c.Host = "smtp.acme.com:587" }), false, false, "local.mail.host"},
		"a host with a line":        {with(ok, func(c *Config) { c.Host = "smtp.acme.com\r\n" }), false, false, "local.mail.host"},
		"a port":                    {with(ok, func(c *Config) { c.Port = 70000 }), false, false, "local.mail.port"},
		"a mode":                    {with(ok, func(c *Config) { c.TLS = "ssl" }), false, false, "local.mail.tls"},
		"no from":                   {with(ok, func(c *Config) { c.From = "" }), false, false, "local.mail.from"},
		"a from with a header":      {with(ok, func(c *Config) { c.From = "foundry@acme.com\r\nBcc: eve@evil.com" }), false, false, "local.mail.from"},
		"a from of no ASCII":        {with(ok, func(c *Config) { c.From = "fóundry@acme.com" }), false, false, "ASCII"},
		"no owner":                  {with(ok, func(c *Config) { c.To = "" }), false, false, "local.mail.to is required"},
		"an owner with a name":      {with(ok, func(c *Config) { c.To = "Ada <ada@acme.com>" }), false, false, "local.mail.to"},
		"an owner with a header":    {with(ok, func(c *Config) { c.To = "ada@acme.com\nBcc: eve@evil.com" }), false, false, "local.mail.to"},
		"a team's owner":            {ok, true, false, "a team install emails each member"},
		"a password in plaintext":   {with(ok, func(c *Config) { c.TLS, c.Username = NoTLS, "foundry" }), false, true, "needs TLS"},
		"a username, no password":   {with(ok, func(c *Config) { c.Username = "foundry" }), false, false, "needs a password"},
		"an encoded name with a line": {with(ok, func(c *Config) { c.From = "=?utf-8?q?A=0D=0AB?= <foundry@acme.com>" }), false, false,
			"control character"},
		"set, but no host or other": {Config{Port: 587}, false, false, "local.mail.host"},
	} {
		if err := c.cfg.Validate(c.team, c.pass); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	if (Config{Host: "smtp.acme.com"}).Addr() != "smtp.acme.com:587" || (Config{Host: "h", TLS: ImplicitTLS}).Addr() != "h:465" ||
		(Config{Host: "h", TLS: NoTLS}).Addr() != "h:25" || (Config{Host: "h", Port: 2525}).Addr() != "h:2525" {
		t.Fatal("the usual ports")
	}
	if _, err := New(Config{}, false, nil); err == nil {
		t.Fatal("a sender with no host")
	}
}

func with(c Config, change func(*Config)) Config {
	change(&c)
	return c
}

var email = ports.Email{
	Subject: "Billing is ready — ask it",
	Text:    "Hi Ada,\n\nBilling is ready.\n\n.\n\nFoundry\n",
	HTML:    "<p>Hi Ada,</p>\n<p>Billing is <b>ready</b>, " + strings.Repeat("long ", 30) + "</p>\n",
}

// A message is its headers, MIME-encoded where they aren't ASCII, then the
// text and the HTML as alternatives, each quoted-printable in UTF-8, every
// line ending CRLF. A subject, name or address that would add a header is
// refused.
func TestMessage(t *testing.T) {
	from, _ := parseFrom("Fóundry <foundry@acme.com>")
	to, _ := parseBare("ada@acme.com")
	date := time.Date(2026, time.December, 16, 9, 0, 0, 0, time.UTC)
	raw, err := message(from, to, email, date, messageID(from.Address))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(bytes.ReplaceAll(raw, []byte("\r\n"), nil), []byte("\n")) {
		t.Fatal("a line ends LF alone")
	}
	m, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	var dec mime.WordDecoder
	subject, _ := dec.DecodeHeader(m.Header.Get("Subject"))
	fromHeader, _ := m.Header.AddressList("From")
	if subject != email.Subject || m.Header.Get("Subject") == email.Subject || len(fromHeader) != 1 || fromHeader[0].Name != "Fóundry" ||
		fromHeader[0].Address != "foundry@acme.com" || m.Header.Get("To") != "<ada@acme.com>" || m.Header.Get("MIME-Version") != "1.0" {
		t.Fatalf("headers = %v", m.Header)
	}
	if d, err := m.Header.Date(); err != nil || !d.Equal(date) {
		t.Fatalf("date %v, %v", d, err)
	}
	if !regexp.MustCompile(`^<[0-9a-f]{32}@acme\.com>$`).MatchString(m.Header.Get("Message-ID")) {
		t.Fatalf("Message-ID %q", m.Header.Get("Message-ID"))
	}
	kind, params, err := mime.ParseMediaType(m.Header.Get("Content-Type"))
	if err != nil || kind != "multipart/alternative" {
		t.Fatalf("content type %q", m.Header.Get("Content-Type"))
	}
	parts := multipart.NewReader(m.Body, params["boundary"])
	for _, want := range []struct{ kind, body string }{{"text/plain; charset=utf-8", email.Text}, {"text/html; charset=utf-8", email.HTML}} {
		p, err := parts.NextRawPart()
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(quotedprintable.NewReader(p))
		if p.Header.Get("Content-Type") != want.kind || p.Header.Get("Content-Transfer-Encoding") != "quoted-printable" ||
			strings.ReplaceAll(string(body), "\r\n", "\n") != want.body {
			t.Fatalf("part %s: %q", p.Header.Get("Content-Type"), body)
		}
	}
	if _, err := parts.NextPart(); !errors.Is(err, io.EOF) {
		t.Fatalf("a third part: %v", err)
	}

	// Text alone is one part.
	raw, err = message(from, to, ports.Email{Subject: "Plain", Text: "Hi\n"}, date, "<1@acme.com>")
	if m, _ = mail.ReadMessage(bytes.NewReader(raw)); err != nil || !strings.HasPrefix(m.Header.Get("Content-Type"), "text/plain") {
		t.Fatalf("text alone: %v", err)
	}

	for name, e := range map[string]ports.Email{
		"a subject that adds a header": {Subject: "Ready\r\nBcc: eve@evil.com", Text: "x"},
		"a subject with LF alone":      {Subject: "Ready\nBcc: eve@evil.com", Text: "x"},
		"a subject with CR alone":      {Subject: "Ready\rBcc: eve@evil.com", Text: "x"},
		"no subject":                   {Subject: " ", Text: "x"},
	} {
		if _, err := message(from, to, e, date, "<1@acme.com>"); err == nil {
			t.Errorf("%s: sent", name)
		}
	}
	if _, err := message(&mail.Address{Name: "Foundry\r\nBcc: eve@evil.com", Address: "foundry@acme.com"}, to, email, date, "<1@acme.com>"); err == nil {
		t.Error("a name that adds a header")
	}
	for _, bad := range []string{"ada@acme.com\r\nBcc: eve@evil.com", "ada@acme.com\n", "Ada <ada@acme.com>", "ada", "ádá@acme.com", "ada@acme.com, eve@evil.com"} {
		if _, err := parseBare(bad); err == nil {
			t.Errorf("recipient %q", bad)
		}
	}
}

// fakeServer is an SMTP server in this process: it offers what it is told
// to (STARTTLS, AUTH's mechanisms), takes TLS with its own certificate, and
// records each session's commands and messages.
type fakeServer struct {
	ln       net.Listener
	cert     tls.Certificate
	startTLS bool
	auth     string
	implicit bool
	// password is the one AUTH takes.
	password string

	mu       sync.Mutex
	commands []string
	messages []string
	// tlsAt is the command index at which TLS began, -1 before.
	tlsAt int
}

func newServer(t *testing.T, implicit bool) (*fakeServer, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "smtp.test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
	parsed, _ := x509.ParseCertificate(der)
	roots := x509.NewCertPool()
	roots.AddCert(parsed)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if implicit {
		ln = tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{cert}})
	}
	s := &fakeServer{ln: ln, cert: cert, implicit: implicit, password: "s3cret", tlsAt: -1}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(conn)
		}
	}()
	return s, roots
}

func (s *fakeServer) port() int { return s.ln.Addr().(*net.TCPAddr).Port }

func (s *fakeServer) record(cmd string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.commands = append(s.commands, cmd)
	return len(s.commands) - 1
}

func (s *fakeServer) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	r, w := bufio.NewReader(conn), conn
	secure := s.implicit
	say := func(line string) { _, _ = io.WriteString(w, line+"\r\n") }
	say("220 smtp.test ready")
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		verb := strings.ToUpper(strings.Fields(line + " x")[0])
		i := s.record(line)
		switch verb {
		case "EHLO":
			say("250-smtp.test")
			if s.startTLS && !secure {
				say("250-STARTTLS")
			}
			if s.auth != "" {
				say("250-AUTH " + s.auth)
			}
			say("250 8BITMIME")
		case "STARTTLS":
			say("220 go ahead")
			tc := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{s.cert}})
			if tc.Handshake() != nil {
				return
			}
			s.mu.Lock()
			s.tlsAt = i
			s.mu.Unlock()
			conn, r, w, secure = tc, bufio.NewReader(tc), tc, true
		case "AUTH":
			fields := strings.Fields(line)
			ok := false
			switch strings.ToUpper(fields[1]) {
			case "PLAIN":
				b, _ := base64.StdEncoding.DecodeString(fields[2])
				ok = string(b) == "\x00foundry\x00"+s.password
			case "LOGIN":
				say("334 " + base64.StdEncoding.EncodeToString([]byte("Username:")))
				u, _ := r.ReadString('\n')
				say("334 " + base64.StdEncoding.EncodeToString([]byte("Password:")))
				p, _ := r.ReadString('\n')
				ub, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(u))
				pb, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(p))
				ok = string(ub) == "foundry" && string(pb) == s.password
			}
			if ok {
				say("235 signed in")
			} else {
				say("535 no")
			}
		case "MAIL", "RCPT", "RSET", "NOOP":
			say("250 ok")
		case "DATA":
			say("354 go on")
			var msg strings.Builder
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				msg.WriteString(strings.TrimPrefix(l, "."))
			}
			s.mu.Lock()
			s.messages = append(s.messages, msg.String())
			s.mu.Unlock()
			say("250 queued")
		case "QUIT":
			say("221 bye")
			return
		default:
			say("502 what")
		}
	}
}

func (s *fakeServer) sent() ([]string, []string, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.commands), slices.Clone(s.messages), s.tlsAt
}

func sender(t *testing.T, cfg Config, roots *x509.CertPool, password string) *Sender {
	t.Helper()
	var read func(context.Context) (string, error)
	if cfg.Username != "" {
		read = func(context.Context) (string, error) { return password, nil }
	}
	s, err := New(cfg, false, read)
	if err != nil {
		t.Fatal(err)
	}
	s.roots = roots
	return s
}

func base(port int) Config {
	return Config{Host: "127.0.0.1", Port: port, From: "Foundry <foundry@acme.com>", To: "ada@acme.com"}
}

var ada = ports.Recipient{Email: "ada@acme.com", FirstName: "Ada"}

// STARTTLS comes first: AUTH and the message only over TLS, the message
// as message writes it, dot-stuffed and whole.
func TestSendOverSTARTTLS(t *testing.T) {
	for _, mechanism := range []string{"PLAIN LOGIN", "LOGIN XOAUTH2"} {
		srv, roots := newServer(t, false)
		srv.startTLS, srv.auth = true, mechanism
		cfg := base(srv.port())
		cfg.Username = "foundry"
		if err := sender(t, cfg, roots, "s3cret").Send(context.Background(), ada, email); err != nil {
			t.Fatalf("%s: %v", mechanism, err)
		}
		commands, messages, tlsAt := srv.sent()
		auth := indexOf(commands, "AUTH")
		if tlsAt < 0 || auth < tlsAt || indexOf(commands, "MAIL FROM:<foundry@acme.com>") < auth ||
			indexOf(commands, "RCPT TO:<ada@acme.com>") < 0 || len(messages) != 1 {
			t.Fatalf("%s: commands %q (TLS at %d), %d messages", mechanism, commands, tlsAt, len(messages))
		}
		m, err := mail.ReadMessage(strings.NewReader(messages[0]))
		if err != nil || m.Header.Get("To") != "<ada@acme.com>" {
			t.Fatalf("%s: %v %v", mechanism, err, m)
		}
	}
}

func indexOf(commands []string, prefix string) int {
	for i, c := range commands {
		if strings.HasPrefix(c, prefix) {
			return i
		}
	}
	return -1
}

// A server that offers no STARTTLS, a certificate the install doesn't
// trust, a wrong password and a server offering neither PLAIN nor LOGIN
// each fail before any message is sent.
func TestSendRefuses(t *testing.T) {
	srv, roots := newServer(t, false)
	if err := sender(t, base(srv.port()), roots, "").Send(context.Background(), ada, email); err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Fatalf("no STARTTLS: %v", err)
	}
	srv.startTLS = true
	if err := sender(t, base(srv.port()), nil, "").Send(context.Background(), ada, email); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("an untrusted certificate: %v", err)
	}
	cfg := base(srv.port())
	cfg.Username = "foundry"
	srv.auth = "PLAIN"
	if err := sender(t, cfg, roots, "wrong").Send(context.Background(), ada, email); err == nil || !strings.Contains(err.Error(), "sign in") {
		t.Fatalf("a wrong password: %v", err)
	}
	if err := sender(t, cfg, roots, "").Send(context.Background(), ada, email); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("an empty password: %v", err)
	}
	srv.auth = "XOAUTH2"
	if err := sender(t, cfg, roots, "s3cret").Send(context.Background(), ada, email); err == nil || !strings.Contains(err.Error(), "PLAIN or LOGIN") {
		t.Fatalf("no PLAIN or LOGIN: %v", err)
	}
	srv.auth = ""
	if err := sender(t, cfg, roots, "s3cret").Send(context.Background(), ada, email); err == nil || !strings.Contains(err.Error(), "no AUTH") {
		t.Fatalf("no AUTH: %v", err)
	}
	if _, messages, _ := srv.sent(); len(messages) != 0 {
		t.Fatalf("sent %d", len(messages))
	}
	// Nothing reaches the server for an email it would never send.
	s := sender(t, base(srv.port()), roots, "")
	for name, c := range map[string]struct {
		to ports.Recipient
		e  ports.Email
	}{
		"a topic":          {ada, ports.Email{Subject: "Tips", Text: "x", Topic: ports.TopicFoundryTips}},
		"a header":         {ports.Recipient{Email: "ada@acme.com\r\nBcc: eve@evil.com"}, email},
		"a subject header": {ada, ports.Email{Subject: "Hi\r\nBcc: eve@evil.com", Text: "x"}},
	} {
		before, _, _ := srv.sent()
		if err := s.Send(context.Background(), c.to, c.e); err == nil {
			t.Errorf("%s: sent", name)
		}
		if after, _, _ := srv.sent(); len(after) != len(before) {
			t.Errorf("%s: talked to the server", name)
		}
	}
}

// TLS from the first byte, and plaintext only when asked for.
func TestSendImplicitTLSAndPlaintext(t *testing.T) {
	srv, roots := newServer(t, true)
	srv.auth = "PLAIN"
	cfg := base(srv.port())
	cfg.TLS, cfg.Username = ImplicitTLS, "foundry"
	if err := sender(t, cfg, roots, "s3cret").Send(context.Background(), ada, email); err != nil {
		t.Fatal(err)
	}
	if err := sender(t, cfg, roots, "s3cret").Check(context.Background()); err != nil {
		t.Fatalf("check: %v", err)
	}
	if _, messages, _ := srv.sent(); len(messages) != 1 {
		t.Fatalf("sent %d (the check sends none)", len(messages))
	}

	plain, _ := newServer(t, false)
	cfg = base(plain.port())
	cfg.TLS = NoTLS
	if err := sender(t, cfg, nil, "").Send(context.Background(), ada, email); err != nil {
		t.Fatal(err)
	}
	if commands, messages, tlsAt := plain.sent(); tlsAt != -1 || len(messages) != 1 || indexOf(commands, "AUTH") >= 0 {
		t.Fatalf("plaintext: %q", commands)
	}
}

// A send waits no longer than its context: a server that never greets is
// given up on.
func TestSendTimesOut(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = c.Close() })
		}
	}()
	cfg := base(ln.Addr().(*net.TCPAddr).Port)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := sender(t, cfg, nil, "").Send(ctx, ada, email); err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("err %v after %s", err, time.Since(start))
	}
}
