package graphproxy

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/pkg/helixgateway"
)

// limited is a rate limit refusal that asks for retryAfter.
func limited(retryAfter time.Duration) helixgateway.Response {
	r := rateLimited
	r.RetryAfter = retryAfter
	return r
}

func registerLane(t *testing.T, p *ReadProxy, ctx context.Context, lane Lane, recheck func(context.Context) error) string {
	t.Helper()
	token, err := p.Register(ctx, Binding{OntologyID: "ont-1", TenantID: "tenant-1", Endpoint: "https://gw.example/v2/query"}, lane, recheck)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func TestReadProxyLanes(t *testing.T) {
	ctx := context.Background()

	// A call's lane, not the agent, says whose work its queries are.
	t.Run("sends each call's queries with its lane's priority", func(t *testing.T) {
		g := &gateway{answer: ok}
		p := serveReadOnly(t, g, 0)
		for _, lane := range []Lane{Interactive, Background} {
			resp := postRead(t, p.URL(), registerLane(t, p, ctx, lane, nil), []byte(readQueryBody), nil)
			if resp.StatusCode != 200 {
				t.Fatalf("status %d", resp.StatusCode)
			}
		}
		sent := g.sent()
		if len(sent) != 2 || sent[0].priority != helixgateway.Interactive || sent[1].priority != helixgateway.Background {
			t.Fatalf("sent = %+v", sent)
		}
		for _, q := range sent {
			if len(q.extra.Values(helixgateway.PriorityHeader)) != 0 {
				t.Fatalf("the proxy forwarded a priority header: %v", q.extra)
			}
		}
	})

	t.Run("the job proxy's queries are a person's", func(t *testing.T) {
		g := &gateway{answer: ok}
		p := serve(t, g)
		if resp := post(t, p, QueryPath, p.Token(), []byte(`{"request_type":"write"}`), nil); resp.StatusCode != 200 {
			t.Fatalf("status %d", resp.StatusCode)
		}
		if sent := g.sent(); len(sent) != 1 || sent[0].priority != helixgateway.Interactive {
			t.Fatalf("sent = %+v", sent)
		}
	})

	// An agent that names its own priority, or asks for what could write, is refused
	// on every lane, and nothing reaches the gateway.
	t.Run("refuses the agent's priority header, a write and await-durable on either lane", func(t *testing.T) {
		g := &gateway{answer: ok}
		p := serveReadOnly(t, g, 0)
		for name, lane := range map[string]Lane{"interactive": Interactive, "background": Background} {
			token := registerLane(t, p, ctx, lane, nil)
			for what, tc := range map[string]struct {
				headers map[string]string
				body    string
				want    int
			}{
				"a background priority":   {map[string]string{"X-Helix-Priority": "background"}, readQueryBody, http.StatusBadRequest},
				"an interactive one":      {map[string]string{"x-helix-priority": "interactive"}, readQueryBody, http.StatusBadRequest},
				"a write":                 {nil, `{"request_type":"write","query":{}}`, http.StatusForbidden},
				"await-durable":           {map[string]string{"X-Helix-Await-Durable": "true"}, readQueryBody, http.StatusBadRequest},
				"a write with a priority": {map[string]string{"X-Helix-Priority": "background"}, `{"request_type":"write"}`, http.StatusBadRequest},
			} {
				if resp := postRead(t, p.URL(), token, []byte(tc.body), tc.headers); resp.StatusCode != tc.want {
					t.Fatalf("%s lane, %s: status %d, want %d", name, what, resp.StatusCode, tc.want)
				}
			}
		}
		if sent := g.sent(); len(sent) != 0 {
			t.Fatalf("forwarded %d refused requests: %+v", len(sent), sent)
		}
	})

	t.Run("a call needs a lane", func(t *testing.T) {
		p := serveReadOnly(t, &gateway{answer: ok}, 0)
		if _, err := p.Register(ctx, Binding{OntologyID: "ont-1", TenantID: "tenant-1"}, nil, nil); err == nil {
			t.Fatal("registered with no lane")
		}
	})

	// People first: a background read the gateway rate limited waits at least
	// as long as it asks, and goes again, however long that takes, while its
	// call lives; an interactive one is sent again for admissionWait only.
	t.Run("sends a rate limited background read again after Retry-After", func(t *testing.T) {
		g := &gateway{answers: []helixgateway.Response{limited(80 * time.Millisecond), limited(80 * time.Millisecond)}, answer: ok}
		p := serveReadOnly(t, g, 0) // admissionWait 0: only the lane's rule can resend
		start := time.Now()
		resp := postRead(t, p.URL(), registerLane(t, p, ctx, Background, nil), []byte(readQueryBody), nil)
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 || string(body) != `{"ok":1}` || len(g.sent()) != 3 {
			t.Fatalf("response = %d %s after %d queries", resp.StatusCode, body, len(g.sent()))
		}
		if took := time.Since(start); took < 150*time.Millisecond {
			t.Fatalf("resent after %s, before Retry-After twice", took)
		}
	})

	t.Run("relays a rate limited interactive read once its admission wait passes", func(t *testing.T) {
		g := &gateway{answer: limited(time.Minute)}
		p := serveReadOnly(t, g, 0)
		start := time.Now()
		resp := postRead(t, p.URL(), registerLane(t, p, ctx, Interactive, nil), []byte(readQueryBody), nil)
		if resp.StatusCode != http.StatusTooManyRequests || len(g.sent()) != 1 || time.Since(start) > 5*time.Second {
			t.Fatalf("status %d after %d queries in %s", resp.StatusCode, len(g.sent()), time.Since(start))
		}
	})

	t.Run("a background read stops being sent again with its call", func(t *testing.T) {
		g := &gateway{answer: limited(10 * time.Millisecond)}
		p := serveReadOnly(t, g, 0)
		callCtx, endCall := context.WithTimeout(ctx, 700*time.Millisecond)
		defer endCall()
		token := registerLane(t, p, callCtx, Background, nil)
		start := time.Now()
		resp := postRead(t, p.URL(), token, []byte(readQueryBody), nil)
		_ = resp
		if took := time.Since(start); took > 5*time.Second {
			t.Fatalf("still resending after %s", took)
		}
		sent := len(g.sent())
		time.Sleep(100 * time.Millisecond)
		if after := len(g.sent()); after != sent || sent < 2 {
			t.Fatalf("%d queries, then %d after the call ended", sent, after)
		}
		p.mu.Lock()
		left := len(p.calls)
		p.mu.Unlock()
		if left != 0 {
			t.Fatalf("%d calls still registered", left)
		}
	})

	// A database paused while a background read waits on its Retry-After
	// refuses the read at its next resend, and nothing more is sent.
	t.Run("a paused database ends a background read's resends", func(t *testing.T) {
		g := &gateway{answer: limited(30 * time.Millisecond)}
		p := serveReadOnly(t, g, 0)
		now := time.Now()
		p.now = func() time.Time { return now }
		paused := false
		token := registerLane(t, p, ctx, Background, func(context.Context) error {
			if paused {
				return status.Error(codes.FailedPrecondition, "queries are paused")
			}
			return nil
		})
		g.onQuery = func() {
			if len(g.sent()) == 2 {
				paused = true
				now = now.Add(RecheckEvery)
			}
		}
		resp := postRead(t, p.URL(), token, []byte(readQueryBody), nil)
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(body), "paused") || len(g.sent()) != 2 {
			t.Fatalf("response = %d %s after %d queries", resp.StatusCode, body, len(g.sent()))
		}
	})

	// A database the gateway has not taken on yet answers 503 rate_limit_unavailable
	// to every lane, which is sent again for admissionWait and then relayed, so
	// a worker can tell a starting database from a busy one.
	t.Run("relays a starting database's refusal on either lane", func(t *testing.T) {
		for name, lane := range map[string]Lane{"interactive": Interactive, "background": Background} {
			unavailable := noLimit
			unavailable.RetryAfter = time.Minute
			g := &gateway{answer: unavailable}
			p := serveReadOnly(t, g, 0)
			resp := postRead(t, p.URL(), registerLane(t, p, ctx, lane, nil), []byte(readQueryBody), nil)
			body, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(body), unknownTenant) || len(g.sent()) != 1 {
				t.Fatalf("%s: response = %d %s after %d queries", name, resp.StatusCode, body, len(g.sent()))
			}
		}
		g := &gateway{answers: []helixgateway.Response{noLimit}, answer: ok}
		p := serveReadOnly(t, g, time.Minute)
		if resp := postRead(t, p.URL(), registerLane(t, p, ctx, Background, nil), []byte(readQueryBody), nil); resp.StatusCode != 200 || len(g.sent()) != 2 {
			t.Fatalf("status %d after %d queries: a database that starts is read once it does", resp.StatusCode, len(g.sent()))
		}
	})
}
