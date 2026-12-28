// Package mail sends a standalone or team install's emails over SMTP
// (local.mail), through a server its owner runs or pays for: Foundry's
// emails about the work a person asked it to tell them of (a first draft's,
// an agent's runs). It is off unless local.mail.host is set.
//
// Every connection is encrypted, STARTTLS (the default) or TLS from the
// first byte, and the server's certificate checked, unless local.mail.tls
// is none: that alone sends in plaintext, and then never a password. A
// message is written from parts that can't add a header: every header value
// and address is refused if it holds a CR, LF or other control character,
// and the subject and names are MIME-encoded.
package mail

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/helixdb/helix-foundry/backend/host/ports"
)

// TLS is how a connection to the server is encrypted (local.mail.tls).
type TLS string

const (
	// StartTLS connects in plaintext and upgrades with STARTTLS before
	// anything else is said, refusing a server that doesn't offer it. Port
	// 587 by default.
	StartTLS TLS = "starttls"
	// ImplicitTLS is TLS from the first byte (SMTPS). Port 465 by default.
	ImplicitTLS TLS = "tls"
	// NoTLS sends in plaintext: the explicit opt-in for a relay on a network
	// the owner trusts, and never with a password. Port 25 by default.
	NoTLS TLS = "none"
)

// defaultPort is each mode's usual port.
var defaultPort = map[TLS]int{StartTLS: 587, ImplicitTLS: 465, NoTLS: 25}

// Config is local.mail: the SMTP server, who the emails are from and, on a
// standalone install, the owner's address. It holds no password, so none
// can be set in foundry.yaml or the environment: the Sender reads it at
// each send from local.secrets_dir's smtp-password (local/.env's
// FOUNDRY_SMTP_PASSWORD, which init-secrets writes there) or
// local.aws_secrets.smtp_password.
type Config struct {
	// Host is the SMTP server's name, which its certificate must hold. Empty
	// turns mail off.
	Host string `koanf:"host"`
	// Port is the server's port; 0 is the mode's usual one.
	Port int `koanf:"port"`
	// Username signs in (AUTH PLAIN, else LOGIN) with the password the
	// Sender reads, over TLS only. No username signs in as no one.
	Username string `koanf:"username"`
	// From is who the emails are from: an address, with a name or not
	// ("Foundry <foundry@acme.com>").
	From string `koanf:"from"`
	// To is where a standalone install emails its owner, who has no address
	// of their own (owner@localhost). A team install emails each member at
	// the address their identity provider verified, so it takes none.
	To string `koanf:"to"`
	// TLS is the connection's encryption; empty is StartTLS.
	TLS TLS `koanf:"tls"`
}

// Set reports whether any of local.mail is: then all of it must hold
// (Validate).
func (c Config) Set() bool { return c != Config{} }

// Enabled reports whether the install sends mail: local.mail.host is set.
func (c Config) Enabled() bool { return c.Host != "" }

// Mode is the connection's encryption, StartTLS unless set.
func (c Config) Mode() TLS {
	if c.TLS == "" {
		return StartTLS
	}
	return c.TLS
}

// Addr is the server's host and port.
func (c Config) Addr() string {
	port := c.Port
	if port == 0 {
		port = defaultPort[c.Mode()]
	}
	return net.JoinHostPort(c.Host, strconv.Itoa(port))
}

// Validate refuses a local.mail the install can't send with: nothing set
// is mail off, anything set needs the server and who the emails are from;
// a standalone install (team false) needs the owner's address, which a
// team install refuses; a username needs TLS; and hasPassword says a
// password is there for it, here or elsewhere (local.aws_secrets).
//
//	Config{Host: "smtp.acme.com", From: "foundry@acme.com", To: "ada@acme.com"}.Validate(false, false) // nil
func (c Config) Validate(team, hasPassword bool) error {
	if !c.Set() {
		return nil
	}
	if _, ok := defaultPort[c.Mode()]; !ok {
		return fmt.Errorf("local.mail.tls is starttls, tls or none, got %q", c.TLS)
	}
	switch {
	case strings.TrimSpace(c.Host) == "" || c.Host != strings.TrimSpace(c.Host) || strings.ContainsAny(c.Host, "/:@ ") || hasControl(c.Host):
		return fmt.Errorf("local.mail.host must be the SMTP server's name, got %q", c.Host)
	case c.Port < 0 || c.Port > 65535:
		return fmt.Errorf("local.mail.port is a port, 1 to 65535 (0 for the mode's usual one), got %d", c.Port)
	case c.Username != "" && c.Mode() == NoTLS:
		return errors.New("local.mail.username needs TLS: with local.mail.tls none a password would go in plaintext")
	case c.Username != "" && !hasPassword:
		return errors.New("local.mail.username needs a password: FOUNDRY_SMTP_PASSWORD (local.secrets_dir's smtp-password) or local.aws_secrets.smtp_password")
	case hasControl(c.Username):
		return errors.New("local.mail.username holds a control character")
	}
	if _, err := parseFrom(c.From); err != nil {
		return fmt.Errorf("local.mail.from: %w", err)
	}
	switch {
	case team && c.To != "":
		return errors.New("local.mail.to is a standalone install's: a team install emails each member at the address their identity provider verified")
	case !team && c.To == "":
		return errors.New("local.mail.to is required: the owner's address, as a standalone install's owner has none (owner@localhost)")
	case !team:
		if _, err := parseBare(c.To); err != nil {
			return fmt.Errorf("local.mail.to: %w", err)
		}
	}
	return nil
}

// sendTimeout bounds a send whose context has no deadline.
const sendTimeout = time.Minute

// Sender sends emails through the configured server.
type Sender struct {
	cfg  Config
	from *mail.Address
	// password is read at every send that signs in, so a rotated one is
	// used at once.
	password func(context.Context) (string, error)
	// roots are the certificates the server's must chain to: nil is the
	// system's. Tests set their own.
	roots *x509.CertPool
	now   func() time.Time
}

// New is a Sender for cfg, valid for a standalone install or a team's
// (Validate), whose password (when cfg has a username) password reads.
func New(cfg Config, team bool, password func(context.Context) (string, error)) (*Sender, error) {
	if !cfg.Enabled() {
		return nil, errors.New("local.mail.host is not set: the install sends no mail")
	}
	if err := cfg.Validate(team, password != nil); err != nil {
		return nil, err
	}
	from, err := parseFrom(cfg.From)
	if err != nil {
		return nil, err
	}
	return &Sender{cfg: cfg, from: from, password: password, now: time.Now}, nil
}

// Send sends e to to.Email. An email with a subscription topic is refused:
// an install has no list to leave one, so it sends only what a person asked
// for. An error may be retried; the server has not taken the email.
func (s *Sender) Send(ctx context.Context, to ports.Recipient, e ports.Email) error {
	if e.Topic != "" {
		return fmt.Errorf("this install sends no subscription email (topic %q): no one could unsubscribe from it", e.Topic)
	}
	rcpt, err := parseBare(to.Email)
	if err != nil {
		return fmt.Errorf("the recipient: %w", err)
	}
	msg, err := message(s.from, rcpt, e, s.now(), messageID(s.from.Address))
	if err != nil {
		return err
	}
	return s.session(ctx, func(c *smtp.Client) error {
		if err := c.Mail(s.from.Address); err != nil {
			return fmt.Errorf("MAIL FROM: %w", err)
		}
		if err := c.Rcpt(rcpt.Address); err != nil {
			return fmt.Errorf("RCPT TO: %w", err)
		}
		w, err := c.Data()
		if err != nil {
			return fmt.Errorf("DATA: %w", err)
		}
		if _, err := w.Write(msg); err != nil {
			_ = w.Close()
			return fmt.Errorf("DATA: %w", err)
		}
		if err := w.Close(); err != nil {
			return fmt.Errorf("DATA: %w", err)
		}
		return nil
	})
}

// Check connects to the server, encrypts and signs in as a send would, and
// leaves, sending nothing: what the install logs as it starts.
func (s *Sender) Check(ctx context.Context) error {
	return s.session(ctx, func(*smtp.Client) error { return nil })
}

// session connects, encrypts and signs in, runs do, then quits. ctx (or
// sendTimeout, without a deadline) bounds all of it.
func (s *Sender) session(ctx context.Context, do func(*smtp.Client) error) error {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, sendTimeout)
		defer cancel()
	}
	password := ""
	if s.cfg.Username != "" {
		var err error
		if password, err = s.password(ctx); err != nil {
			return fmt.Errorf("read the SMTP password: %w", err)
		}
		if password == "" {
			return errors.New("the SMTP password is empty")
		}
	}
	tlsCfg := &tls.Config{ServerName: s.cfg.Host, RootCAs: s.roots, MinVersion: tls.VersionTLS12}
	var conn net.Conn
	var err error
	if s.cfg.Mode() == ImplicitTLS {
		conn, err = (&tls.Dialer{Config: tlsCfg}).DialContext(ctx, "tcp", s.cfg.Addr())
	} else {
		conn, err = (&net.Dialer{}).DialContext(ctx, "tcp", s.cfg.Addr())
	}
	if err != nil {
		return fmt.Errorf("connect to %s: %w", s.cfg.Addr(), err)
	}
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)
	// A context cancelled early cuts the connection, and so the session.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	c, err := smtp.NewClient(conn, s.cfg.Host)
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("greeting from %s: %w", s.cfg.Addr(), err)
	}
	defer func() { _ = c.Close() }()
	if s.cfg.Mode() == StartTLS {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return fmt.Errorf("%s offers no STARTTLS: set local.mail.tls to tls for TLS from the first byte (usually port 465)", s.cfg.Addr())
		}
		if err := c.StartTLS(tlsCfg); err != nil {
			return fmt.Errorf("STARTTLS: %w", err)
		}
	}
	if s.cfg.Username != "" {
		ok, mechanisms := c.Extension("AUTH")
		if !ok {
			return fmt.Errorf("%s offers no AUTH, but local.mail.username is set", s.cfg.Addr())
		}
		auth, err := authFor(mechanisms, s.cfg.Username, password, s.cfg.Host)
		if err != nil {
			return err
		}
		if err := c.Auth(auth); err != nil {
			return fmt.Errorf("sign in to %s: %w", s.cfg.Addr(), err)
		}
	}
	if err := do(c); err != nil {
		return err
	}
	if err := c.Quit(); err != nil {
		return fmt.Errorf("QUIT: %w", err)
	}
	return nil
}

// authFor is PLAIN where the server offers it, else LOGIN (Microsoft 365
// offers no PLAIN); either goes over TLS only, which net/smtp checks for
// PLAIN and loginAuth for LOGIN.
func authFor(mechanisms, username, password, host string) (smtp.Auth, error) {
	offered := strings.Fields(strings.ToUpper(mechanisms))
	switch {
	case slices.Contains(offered, "PLAIN"):
		return smtp.PlainAuth("", username, password, host), nil
	case slices.Contains(offered, "LOGIN"):
		return loginAuth{username: username, password: password}, nil
	}
	return nil, fmt.Errorf("the server signs in only with %s; Foundry signs in with PLAIN or LOGIN", mechanisms)
}

// loginAuth is AUTH LOGIN: the username, then the password, each when the
// server asks for it.
type loginAuth struct{ username, password string }

func (a loginAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if !server.TLS {
		return "", nil, errors.New("unencrypted connection")
	}
	return "LOGIN", nil, nil
}

func (a loginAuth) Next(fromServer []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	switch strings.ToLower(strings.TrimSpace(string(fromServer))) {
	case "username:", "username":
		return []byte(a.username), nil
	case "password:", "password":
		return []byte(a.password), nil
	}
	return nil, fmt.Errorf("unexpected LOGIN challenge %q", fromServer)
}

// hasControl reports whether s holds a control character: CR and LF would
// end a header line and start another.
func hasControl(s string) bool {
	return strings.IndexFunc(s, unicode.IsControl) >= 0
}

// checkAddress refuses an address that isn't plain ASCII with no control
// character or space: it goes into the envelope and a header as it is.
func checkAddress(addr string) error {
	for _, r := range addr {
		if r > unicode.MaxASCII || unicode.IsControl(r) || r == ' ' {
			return fmt.Errorf("%q must be an ASCII address with no space or control character", addr)
		}
	}
	return nil
}

// parseFrom reads From: an address, with a name or not. The name is
// checked as decoded, as ParseAddress decodes an RFC 2047 encoded-word
// (=?utf-8?q?A=0D=0AB?=): one holding a CR or LF would be refused at every
// send, so it is refused here, as the install starts.
func parseFrom(raw string) (*mail.Address, error) {
	if hasControl(raw) {
		return nil, errors.New("holds a control character")
	}
	a, err := mail.ParseAddress(raw)
	if err != nil {
		return nil, fmt.Errorf("%q is not an address: %w", raw, err)
	}
	if hasControl(a.Name) {
		return nil, fmt.Errorf("%q has a name holding a control character", raw)
	}
	if err := checkAddress(a.Address); err != nil {
		return nil, err
	}
	return a, nil
}

// parseBare reads an address alone, with no name.
func parseBare(raw string) (*mail.Address, error) {
	if hasControl(raw) {
		return nil, errors.New("holds a control character")
	}
	a, err := mail.ParseAddress(raw)
	if err != nil || a.Name != "" || a.Address != raw {
		return nil, fmt.Errorf("%q is not an email address", raw)
	}
	if err := checkAddress(a.Address); err != nil {
		return nil, err
	}
	return a, nil
}

// randomHex is n random bytes in hex.
func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// messageID is a new Message-ID at the sender's domain.
func messageID(from string) string {
	return "<" + randomHex(16) + "@" + from[strings.LastIndexByte(from, '@')+1:] + ">"
}

// message is e from from to to, sent at date with id as its Message-ID: the
// text and, when e has it, the HTML as multipart/alternative, each
// quoted-printable in UTF-8, with every line ending CRLF. A subject with a
// control character is refused; one with other than ASCII is MIME-encoded.
func message(from, to *mail.Address, e ports.Email, date time.Time, id string) ([]byte, error) {
	if hasControl(e.Subject) {
		return nil, errors.New("the subject holds a control character")
	}
	if strings.TrimSpace(e.Subject) == "" {
		return nil, errors.New("the email has no subject")
	}
	for _, v := range []string{from.Name, to.Name, id} {
		if hasControl(v) {
			return nil, errors.New("a header holds a control character")
		}
	}
	var b bytes.Buffer
	header := func(name, value string) { b.WriteString(name + ": " + value + "\r\n") }
	header("From", from.String())
	header("To", to.String())
	header("Subject", mime.QEncoding.Encode("utf-8", e.Subject))
	header("Date", date.Format(time.RFC1123Z))
	header("Message-ID", id)
	header("MIME-Version", "1.0")
	if e.HTML == "" {
		header("Content-Type", "text/plain; charset=utf-8")
		header("Content-Transfer-Encoding", "quoted-printable")
		b.WriteString("\r\n")
		if err := quoted(&b, e.Text); err != nil {
			return nil, err
		}
		return b.Bytes(), nil
	}
	// "=_" appears in no quoted-printable body, so no part can end early.
	boundary := "=_" + randomHex(16)
	header("Content-Type", mime.FormatMediaType("multipart/alternative", map[string]string{"boundary": boundary}))
	b.WriteString("\r\n")
	for _, part := range []struct{ kind, body string }{{"text/plain", e.Text}, {"text/html", e.HTML}} {
		b.WriteString("--" + boundary + "\r\n")
		b.WriteString("Content-Type: " + part.kind + "; charset=utf-8\r\n")
		b.WriteString("Content-Transfer-Encoding: quoted-printable\r\n\r\n")
		if err := quoted(&b, part.body); err != nil {
			return nil, err
		}
		b.WriteString("\r\n")
	}
	b.WriteString("--" + boundary + "--\r\n")
	return b.Bytes(), nil
}

// quoted writes body to b quoted-printable, its line endings CRLF.
func quoted(b *bytes.Buffer, body string) error {
	w := quotedprintable.NewWriter(b)
	if _, err := w.Write([]byte(body)); err != nil {
		return err
	}
	return w.Close()
}
