package connector

import (
	"context"
	"errors"
	"strings"
	"sync"
)

// Renewal is a signed-in connector's token through one read (Source.Renew):
// the newest token the read holds, and how it is replaced once a provider
// rejects it. Every client of the read shares one, so a client made after
// a renewal starts with the fresh token, and one still holding the token
// rejected takes the fresh one without asking the broker again. Safe for
// concurrent use; a renewal holds the others back until it ends.
type Renewal struct {
	mu    sync.Mutex
	token string
	vend  func(context.Context) (string, error)
}

// errNoFreshToken is a renewal whose broker gave no token, or the one
// rejected again.
var errNoFreshToken = errors.New("the broker gave no fresh token")

// NewRenewal is a read's Renewal, starting at token; vend asks the host's
// broker for a fresh one.
func NewRenewal(token string, vend func(context.Context) (string, error)) *Renewal {
	return &Renewal{token: strings.TrimSpace(token), vend: vend}
}

// Token is the newest token the read holds, trimmed.
func (r *Renewal) Token() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.token
}

// Renew is the token to read with in place of rejected: the newest the
// read holds when another client renewed it since, else a fresh one from
// the broker, which becomes the newest. It fails with the broker's error,
// and when the broker gives no token or the one rejected, which no
// provider takes again.
func (r *Renewal) Renew(ctx context.Context, rejected string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rejected = strings.TrimSpace(rejected); r.token != rejected {
		return r.token, nil
	}
	token, err := r.vend(ctx)
	if err != nil {
		return "", err
	}
	if token = strings.TrimSpace(token); token == "" || token == rejected {
		return "", errNoFreshToken
	}
	r.token = token
	return token, nil
}
