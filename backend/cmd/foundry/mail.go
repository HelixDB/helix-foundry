package main

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/helixdb/helix-foundry/backend/host/local"
	localmail "github.com/helixdb/helix-foundry/backend/host/local/mail"
	"github.com/helixdb/helix-foundry/backend/host/ports"
)

// mailCheckWait bounds the check of the SMTP server as the install starts.
const mailCheckWait = time.Minute

// newMail is the install's mail (ports.Mail) and its SMTP sender, or nil
// for both without local.mail.host: no email is sent and the
// foundry-notify-worker doesn't run. Its password is local.secrets_dir's
// smtp-password (which load found holding one), else
// local.aws_secrets.smtp_password's, read now, which must have a value;
// either is read again at every send, so a rotated one is used at once.
func newMail(ctx context.Context, cfg *Config, dir local.Directory) (ports.Mail, *localmail.Sender, error) {
	m := cfg.Local.Mail
	if !m.Enabled() {
		return nil, nil, nil
	}
	password, err := mailPassword(ctx, cfg)
	if err != nil {
		return nil, nil, err
	}
	sender, err := localmail.New(m, cfg.Local.Team.Enabled, password)
	if err != nil {
		return nil, nil, err
	}
	return local.Mail{SMTP: sender, Directory: dir, Team: cfg.Local.Team.Enabled, Owner: m.To}, sender, nil
}

// mailPassword is what reads local.mail's password at each send, nil
// without a username: its file in local.secrets_dir, else the cloud's
// smtp_password (local.aws_secrets's or local.azure_key_vault's), which it
// reads once now and refuses while it has no value.
func mailPassword(ctx context.Context, cfg *Config) (func(context.Context) (string, error), error) {
	secrets := cfg.cloudSecrets()
	switch id := secrets.smtpPassword; {
	case cfg.Local.Mail.Username == "":
		return nil, nil
	case cfg.Local.mailPasswordFile != "":
		path := cfg.Local.mailPasswordFile
		return func(context.Context) (string, error) { return readSecretFile(path) }, nil
	case id != "":
		password := func(ctx context.Context) (string, error) {
			store, err := secrets.open(ctx)
			if err != nil {
				return "", err
			}
			return store.Get(ctx, id)
		}
		readCtx, cancel := context.WithTimeout(ctx, cloudSecretsTimeout)
		defer cancel()
		switch v, err := password(readCtx); {
		case err != nil:
			return nil, fmt.Errorf("%s.smtp_password: %w", secrets.at, err)
		case v == "":
			return nil, fmt.Errorf("%s.smtp_password has no value yet: put the SMTP server's password there", secrets.at)
		}
		return password, nil
	}
	return nil, nil
}

// checkMail connects to the SMTP server once, as a send would, and logs
// what it found: the install starts whatever it finds, and each email is
// tried again as the server comes back.
func checkMail(ctx context.Context, sender *localmail.Sender, addr string, logger *slog.Logger) {
	checkCtx, cancel := context.WithTimeout(ctx, mailCheckWait)
	defer cancel()
	if err := sender.Check(checkCtx); err != nil {
		if ctx.Err() == nil {
			logger.Error("mail: can't reach the SMTP server; emails wait and are tried again", "server", addr, "err", err)
		}
		return
	}
	logger.Info("mail: the SMTP server takes this install's emails", "server", addr)
}
