package local

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/host/local/directory"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/store"
)

// sends records what it is given to send.
type sends struct {
	to []ports.Recipient
}

func (s *sends) Send(_ context.Context, to ports.Recipient, _ ports.Email) error {
	s.to = append(s.to, to)
	return nil
}

// A standalone install emails its owner at local.mail.to and no one else; a
// team install emails a member who signed in at the address their identity
// provider verified, and no one removed or never signed in.
func TestMailRecipients(t *testing.T) {
	ctx := context.Background()
	owner := directory.User{ID: "u-owner", Email: directory.OwnerEmail, DisplayName: "Owner"}
	removed := time.Now()
	dir := &fakeDirectory{owner: &owner, users: map[string]directory.User{
		"u-owner":   owner,
		"u-ada":     {ID: "u-ada", Email: "ada@acme.com", DisplayName: "Ada Lovelace", Issuer: "https://acme.okta.com", Subject: "00u1", Role: directory.RoleMember},
		"u-grace":   {ID: "u-grace", Email: "grace@acme.com", Issuer: "https://acme.okta.com", Subject: "00u2", Role: directory.RoleMember},
		"u-removed": {ID: "u-removed", Email: "bob@acme.com", Issuer: "https://acme.okta.com", Subject: "00u3", RemovedAt: &removed},
	}}

	standalone := Mail{Directory: dir, Owner: "me@example.com"}
	if to, err := standalone.Recipient(ctx, "u-owner"); err != nil || to != (ports.Recipient{Email: "me@example.com"}) {
		t.Fatalf("the owner: %+v, %v", to, err)
	}
	for _, id := range []string{"u-ada", "", "u-missing"} {
		if _, err := standalone.Recipient(ctx, id); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("%q on a standalone install: %v", id, err)
		}
	}

	team := Mail{Directory: dir, Team: true}
	if to, err := team.Recipient(ctx, "u-ada"); err != nil || to != (ports.Recipient{Email: "ada@acme.com", FirstName: "Ada"}) {
		t.Fatalf("ada: %+v, %v", to, err)
	}
	if to, err := team.Recipient(ctx, "u-grace"); err != nil || to != (ports.Recipient{Email: "grace@acme.com"}) {
		t.Fatalf("grace, of no name: %+v, %v", to, err)
	}
	for _, id := range []string{"u-removed", "u-owner", "u-missing"} {
		if _, err := team.Recipient(ctx, id); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("%q on a team install: %v", id, err)
		}
	}

	dir.err = errors.New("connection reset")
	if _, err := team.Recipient(ctx, "u-ada"); err == nil || errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a failed read is retried, not skipped: %v", err)
	}

	sender := &sends{}
	if err := (Mail{SMTP: sender}).Send(ctx, ports.Recipient{Email: "a@b.c"}, ports.Email{}); err != nil || len(sender.to) != 1 {
		t.Fatalf("send: %v", err)
	}
	if err := (Mail{}).Send(ctx, ports.Recipient{Email: "a@b.c"}, ports.Email{}); err == nil {
		t.Fatal("sent with no server")
	}
}
