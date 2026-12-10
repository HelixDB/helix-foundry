package connector

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestOwnRetryLoopsStopAtLongWaits: a kind with a retry loop of its own
// hands back a rate limit that asks for longer than a retry sleeps.
func TestOwnRetryLoopsStopAtLongWaits(t *testing.T) {
	f := &m365Fake{}
	k := m365At(t, f)
	m365Tenant(f)
	waits := recordWaits(t)
	calls := 0
	f.routes["/groups"] = func(*http.Request) m365Reply {
		calls++
		return m365Reply{status: http.StatusTooManyRequests, header: map[string]string{"Retry-After": "600"}}
	}
	_, err := k.Discover(context.Background(), m365Source(false))
	if !strings.Contains(m365Refusal(err), "Microsoft Graph is throttling this app; try again after ") || calls != 1 || len(*waits) != 0 {
		t.Fatalf("err = %v after %d calls, waits %v", err, calls, *waits)
	}
	liftsIn(t, err, 10*time.Minute)
}
