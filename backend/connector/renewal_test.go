package connector

import (
	"context"
	"errors"
	"testing"
)

func TestRenewal(t *testing.T) {
	ctx := context.Background()
	vended := 0
	fresh := []string{" token-2\n", "token-3"}
	r := NewRenewal(" token-1 ", func(context.Context) (string, error) {
		vended++
		return fresh[vended-1], nil
	})
	if r.Token() != "token-1" {
		t.Fatalf("token = %q", r.Token())
	}

	// The first client rejected asks the broker; the newest is the fresh one.
	if token, err := r.Renew(ctx, "token-1"); err != nil || token != "token-2" || r.Token() != "token-2" || vended != 1 {
		t.Fatalf("Renew = %q, %v; token = %q, vended %d", token, err, r.Token(), vended)
	}
	// A client still holding the token rejected takes the fresh one, and the
	// broker isn't asked again.
	if token, err := r.Renew(ctx, "token-1"); err != nil || token != "token-2" || vended != 1 {
		t.Fatalf("Renew = %q, %v; vended %d", token, err, vended)
	}
	// The fresh token rejected in turn is renewed again.
	if token, err := r.Renew(ctx, " token-2"); err != nil || token != "token-3" || vended != 2 {
		t.Fatalf("Renew = %q, %v; vended %d", token, err, vended)
	}

	broker := errors.New("broker unavailable")
	for name, c := range map[string]struct {
		token string
		err   error
		want  error
	}{
		"the broker fails":      {err: broker, want: broker},
		"the broker gives none": {token: " ", want: errNoFreshToken},
		"the same token again":  {token: "token-3", want: errNoFreshToken},
	} {
		r := NewRenewal("token-3", func(context.Context) (string, error) { return c.token, c.err })
		if token, err := r.Renew(ctx, "token-3"); !errors.Is(err, c.want) || token != "" || r.Token() != "token-3" {
			t.Fatalf("%s: Renew = %q, %v; token = %q", name, token, err, r.Token())
		}
	}
}
