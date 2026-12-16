package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/helixdb/helix-foundry/backend/local"
	localmail "github.com/helixdb/helix-foundry/backend/local/mail"
	"github.com/helixdb/helix-foundry/backend/ports"
)

// mailCheckWait bounds the check of the SMTP server as the install starts.
const mailCheckWait = time.Minute

// newMail is the install's mail (ports.Mail) and its SMTP sender, or nil
// for both without local.mail.host: no email is sent and the
// foundry-notify-worker doesn't run. Its password is local.mail.password
// (local.secrets_dir's smtp-password, filled by load), else
// local.aws_secrets.smtp_password's, read now, which must have a value, and
// again at every send, so a rotated one is used at once.
func newMail(ctx context.Context, cfg *Config, dir local.Directory) (ports.Mail, *localmail.Sender, error) {
	m := cfg.Local.Mail
	if !m.Enabled() {
		return nil, nil, nil
	}
	var password func(context.Context) (string, error)
	switch id := cfg.Local.AWSSecrets.SMTPPassword; {
	case m.Username == "":
	case m.Password != "":
		password = func(context.Context) (string, error) { return m.Password, nil }
	case id != "":
		password = func(ctx context.Context) (string, error) {
			secrets, err := newAWSSecrets(ctx, cfg.AWS.Region)
			if err != nil {
				return "", err
			}
			return secrets.Get(ctx, id)
		}
		readCtx, cancel := context.WithTimeout(ctx, awsSecretsTimeout)
		defer cancel()
		switch v, err := password(readCtx); {
		case err != nil:
			return nil, nil, fmt.Errorf("local.aws_secrets.smtp_password: %w", err)
		case v == "":
			return nil, nil, errors.New("local.aws_secrets.smtp_password has no value yet: put the SMTP server's password there")
		}
	}
	sender, err := localmail.New(m, cfg.Local.Team.Enabled, password)
	if err != nil {
		return nil, nil, err
	}
	return local.Mail{SMTP: sender, Directory: dir, Team: cfg.Local.Team.Enabled, Owner: m.To}, sender, nil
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
