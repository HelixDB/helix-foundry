package main

import (
	"context"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/host/local"
	"github.com/helixdb/helix-foundry/backend/host/local/awssecrets"
	localmail "github.com/helixdb/helix-foundry/backend/host/local/mail"
)

// mailEnvironment is what local/compose.yaml passes from local/.env's
// FOUNDRY_SMTP_*.
func mailEnvironment(t *testing.T) {
	t.Setenv("HELIX_LOCAL__MAIL__HOST", "smtp.acme.com")
	t.Setenv("HELIX_LOCAL__MAIL__PORT", "2587")
	t.Setenv("HELIX_LOCAL__MAIL__FROM", "Foundry <foundry@acme.com>")
	t.Setenv("HELIX_LOCAL__MAIL__TO", "ada@acme.com")
	t.Setenv("HELIX_LOCAL__MAIL__TLS", "starttls")
}

// Mail is off unless local.mail.host is set; set, the install emails, its
// links on its own site, and its emails' worker validates with it.
func TestMailConfig(t *testing.T) {
	secrets(t)
	off, err := load("foundry.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if f := off.foundry(); f.Host.SendsMail() || f.Host.LocalMail || off.Local.Mail.Set() {
		t.Fatalf("mail is on by default: %+v", off.Local.Mail)
	}
	if m, s, err := newMail(context.Background(), off, nil); m != nil || s != nil || err != nil {
		t.Fatalf("off: %v, %v, %v", m, s, err)
	}

	mailEnvironment(t)
	cfg, err := load("foundry.yaml")
	if err != nil {
		t.Fatal(err)
	}
	want := localmail.Config{Host: "smtp.acme.com", Port: 2587, From: "Foundry <foundry@acme.com>", To: "ada@acme.com", TLS: localmail.StartTLS}
	if cfg.Local.Mail != want {
		t.Fatalf("mail = %+v", cfg.Local.Mail)
	}
	f := cfg.foundry()
	if !f.Host.SendsMail() || f.Foundry.Notify.SiteURL != "http://localhost:3000" {
		t.Fatalf("host %+v, site_url %q", f.Host, f.Foundry.Notify.SiteURL)
	}
	mailer, sender, err := newMail(context.Background(), cfg, nil)
	if err != nil || sender == nil {
		t.Fatal(err)
	}
	if m, ok := mailer.(local.Mail); !ok || m.Owner != "ada@acme.com" || m.Team {
		t.Fatalf("mail = %#v", mailer)
	}

	for name, c := range map[string]struct {
		env  map[string]string
		want string
	}{
		"no from":                 {map[string]string{"HELIX_LOCAL__MAIL__FROM": ""}, "local.mail.from"},
		"no owner":                {map[string]string{"HELIX_LOCAL__MAIL__TO": ""}, "local.mail.to is required"},
		"a mode":                  {map[string]string{"HELIX_LOCAL__MAIL__TLS": "ssl"}, "local.mail.tls"},
		"a username, no password": {map[string]string{"HELIX_LOCAL__MAIL__USERNAME": "foundry"}, "needs a password"},
		"a username in the clear": {map[string]string{"HELIX_LOCAL__MAIL__USERNAME": "foundry", "HELIX_LOCAL__MAIL__TLS": "none"},
			"needs TLS"},
		// local.mail has no password: one in the environment (or foundry.yaml)
		// is refused rather than dropped unread.
		"a password in the environment": {map[string]string{"HELIX_LOCAL__MAIL__USERNAME": "foundry", "HELIX_LOCAL__MAIL__PASSWORD": "pw"},
			"never read"},
		"no host, but the rest": {map[string]string{"HELIX_LOCAL__MAIL__HOST": ""}, "local.mail.host"},
		"a site the links can't use": {map[string]string{"HELIX_LOCAL__SITE_ORIGIN": "http://127.0.0.1:3000"},
			"foundry.notify.site_url"},
	} {
		t.Run(name, func(t *testing.T) {
			for k, v := range c.env {
				t.Setenv(k, v)
			}
			if _, err := load("foundry.yaml"); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
}

// A team install emails each member at their verified address, so it takes
// no owner's; its password may be in Secrets Manager, read as it starts,
// which must have a value, and at every send.
func TestTeamMail(t *testing.T) {
	fake := &fakeSecretsManager{values: map[string]string{}}
	prior := newAWSSecrets
	newAWSSecrets = func(context.Context, string) (awssecrets.Secrets, error) { return awssecrets.Secrets{API: fake}, nil }
	t.Cleanup(func() { newAWSSecrets = prior })

	teamEnvironment(t)
	mailEnvironment(t)
	if _, err := load("foundry.yaml"); err == nil || !strings.Contains(err.Error(), "a team install emails each member") {
		t.Fatalf("a team install with an owner's address: %v", err)
	}
	t.Setenv("HELIX_LOCAL__MAIL__TO", "")
	t.Setenv("HELIX_LOCAL__MAIL__USERNAME", "foundry")
	if _, err := load("foundry.yaml"); err == nil || !strings.Contains(err.Error(), "needs a password") {
		t.Fatalf("a username, no password: %v", err)
	}
	t.Setenv("HELIX_LOCAL__AWS_SECRETS__SMTP_PASSWORD", "foundry/acme/smtp-password")
	cfg, err := load("foundry.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Local.mailPasswordFile != "" || !cfg.foundry().Host.SendsMail() || cfg.foundry().Foundry.Notify.SiteURL != "https://foundry.acme.com" {
		t.Fatalf("cfg = %+v", cfg.Local.Mail)
	}
	if _, _, err := newMail(context.Background(), cfg, nil); err == nil || !strings.Contains(err.Error(), "no value yet") {
		t.Fatalf("an empty secret: %v", err)
	}
	fake.values["foundry/acme/smtp-password"] = "from-the-customer"
	mailer, sender, err := newMail(context.Background(), cfg, nil)
	if err != nil || sender == nil {
		t.Fatal(err)
	}
	if m := mailer.(local.Mail); !m.Team || m.Owner != "" {
		t.Fatalf("mail = %#v", m)
	}
}
