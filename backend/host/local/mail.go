package local

import (
	"context"
	"errors"
	"strings"

	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/store"
)

// Sender sends one email to one address; *mail.Sender is it.
type Sender interface {
	Send(ctx context.Context, to ports.Recipient, e ports.Email) error
}

// Mail is the install's mail (ports.Mail), sent through its SMTP server
// (local.mail, package local/mail). A standalone install's one person is its
// owner, whose own address is owner@localhost: they are emailed at Owner
// (local.mail.to). A team install emails a member at the email their
// identity provider verified when they signed in; a removed member, or one
// who never signed in, has none.
type Mail struct {
	SMTP      Sender
	Directory Directory
	Team      bool
	// Owner is where a standalone install emails its owner.
	Owner string
}

var _ ports.Mail = Mail{}

// Recipient is where to email userID; store.ErrNotFound for anyone the
// install doesn't email.
func (m Mail) Recipient(ctx context.Context, userID string) (ports.Recipient, error) {
	if userID == "" {
		return ports.Recipient{}, store.ErrNotFound
	}
	u, err := m.Directory.User(ctx, userID)
	if err != nil {
		return ports.Recipient{}, err
	}
	if m.Team {
		if u.Issuer == "" || u.RemovedAt != nil || u.Email == "" {
			return ports.Recipient{}, store.ErrNotFound
		}
		first, _, _ := strings.Cut(strings.TrimSpace(u.DisplayName), " ")
		return ports.Recipient{Email: u.Email, FirstName: first}, nil
	}
	owner, err := m.Directory.Owner(ctx)
	if err != nil {
		return ports.Recipient{}, err
	}
	if owner.ID != u.ID || m.Owner == "" {
		return ports.Recipient{}, store.ErrNotFound
	}
	return ports.Recipient{Email: m.Owner}, nil
}

// Send sends e to to through the install's server.
func (m Mail) Send(ctx context.Context, to ports.Recipient, e ports.Email) error {
	if m.SMTP == nil {
		return errors.New("the install sends no mail")
	}
	return m.SMTP.Send(ctx, to, e)
}
