package helixgateway

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"
)

// doer records the request it is sent and answers with response.
type doer struct {
	got      *http.Request
	body     []byte
	response *http.Response
	err      error
}

func (d *doer) Do(req *http.Request) (*http.Response, error) {
	d.got = req
	d.body, _ = io.ReadAll(req.Body)
	return d.response, d.err
}

func answer(code int, body string, length int64) *http.Response {
	return &http.Response{
		StatusCode: code, ContentLength: length, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(bytes.NewReader([]byte(body))),
	}
}

func TestClientQuery(t *testing.T) {
	// The control plane's key and the tenant replace whatever the caller sent; extra headers ride along.
	t.Run("sends the provisioner key, the tenant and the extra headers", func(t *testing.T) {
		d := &doer{response: answer(200, `{"ok":true}`, -1)}
		c := Client{HTTP: d, ProvisionerKey: "key", MaxResponseBytes: 64}
		extra := http.Header{"X-Helix-Require-Writer": {"true"}, "Authorization": {"Bearer theirs"}}
		resp, err := c.Query(context.Background(), "https://gw.example/v2/query", "tenant-1", []byte(`{"q":1}`), extra, Interactive)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != 200 || string(resp.Body) != `{"ok":true}` || resp.ContentType != "application/json" {
			t.Fatalf("response = %+v", resp)
		}
		h := d.got.Header
		if h.Get("Authorization") != "Bearer key" || len(h.Values("Authorization")) != 1 {
			t.Fatalf("authorization = %q", h.Values("Authorization"))
		}
		if h.Get("X-Helix-Tenant-ID") != "tenant-1" || h.Get("X-Helix-Require-Writer") != "true" {
			t.Fatalf("headers = %v", h)
		}
		if d.got.Method != http.MethodPost || string(d.body) != `{"q":1}` {
			t.Fatalf("request = %s %s", d.got.Method, d.body)
		}
	})

	// HelixDB's telemetry tells Foundry's queries apart by the user agent, which a caller cannot replace.
	t.Run("names Foundry and its version in the user agent", func(t *testing.T) {
		d := &doer{response: answer(200, `{}`, 2)}
		c := Client{HTTP: d, Keyless: true, MaxResponseBytes: 64}
		extra := http.Header{"User-Agent": {"theirs/1"}}
		if _, err := c.Query(context.Background(), "http://helix:8080/v2/query", "", []byte(`{}`), extra, Interactive); err != nil {
			t.Fatal(err)
		}
		if got := d.got.Header.Values("User-Agent"); len(got) != 1 || got[0] != "helix-foundry/dev" {
			t.Fatalf("user agent = %q", got)
		}
	})

	// A dedicated cluster's database has no tenant header.
	t.Run("sends no tenant header without a tenant", func(t *testing.T) {
		d := &doer{response: answer(200, `{}`, 2)}
		c := Client{HTTP: d, ProvisionerKey: "key", MaxResponseBytes: 64}
		if _, err := c.Query(context.Background(), "https://gw.example/v2/query", "", []byte(`{}`), nil, Interactive); err != nil {
			t.Fatal(err)
		}
		if _, ok := d.got.Header["X-Helix-Tenant-Id"]; ok {
			t.Fatalf("tenant header sent: %v", d.got.Header)
		}
	})

	// A response past the cap is refused whether or not it declared its length.
	t.Run("refuses a response past the limit", func(t *testing.T) {
		for name, length := range map[string]int64{"declared": 10, "streamed": -1} {
			t.Run(name, func(t *testing.T) {
				d := &doer{response: answer(200, `0123456789`, length)}
				c := Client{HTTP: d, ProvisionerKey: "key", MaxResponseBytes: 9}
				_, err := c.Query(context.Background(), "https://gw.example/v2/query", "t", nil, nil, Interactive)
				if !errors.Is(err, ErrResponseTooLarge) {
					t.Fatalf("err = %v", err)
				}
			})
		}
	})

	// A HelixDB that checks no key gets no Authorization, not even the caller's.
	t.Run("sends no authorization when keyless", func(t *testing.T) {
		d := &doer{response: answer(200, `{}`, 2)}
		c := Client{HTTP: d, Keyless: true, MaxResponseBytes: 64}
		extra := http.Header{"Authorization": {"Bearer theirs"}}
		if _, err := c.Query(context.Background(), "http://helix:8080/v2/query", "tenant-1", []byte(`{}`), extra, Interactive); err != nil {
			t.Fatal(err)
		}
		if got := d.got.Header.Values("Authorization"); len(got) != 0 {
			t.Fatalf("authorization = %q", got)
		}
		if d.got.Header.Get("X-Helix-Tenant-ID") != "tenant-1" {
			t.Fatalf("headers = %v", d.got.Header)
		}
	})

	// Without a key (unless keyless), a client or a limit nothing is sent.
	t.Run("refuses to send unconfigured", func(t *testing.T) {
		for name, c := range map[string]Client{
			"no key":    {HTTP: &doer{}, MaxResponseBytes: 1},
			"no client": {ProvisionerKey: "k", MaxResponseBytes: 1},
			"no limit":  {HTTP: &doer{}, ProvisionerKey: "k"},
		} {
			if _, err := c.Query(context.Background(), "https://gw.example/v2/query", "t", nil, nil, Interactive); err == nil {
				t.Fatalf("%s: sent", name)
			}
		}
	})

	t.Run("returns the transport's error", func(t *testing.T) {
		c := Client{HTTP: &doer{err: errors.New("dial")}, ProvisionerKey: "k", MaxResponseBytes: 1}
		if _, err := c.Query(context.Background(), "https://gw.example/v2/query", "t", nil, nil, Interactive); err == nil || err.Error() != "dial" {
			t.Fatalf("err = %v", err)
		}
	})
}

// answerWith is answer with headers.
func answerWith(code int, body string, header http.Header) *http.Response {
	r := answer(code, body, -1)
	for k, v := range header {
		r.Header[k] = v
	}
	return r
}

// The priority header marks Foundry's own work to the hosted gateway, and
// only that: a person's query never carries it, whatever a caller passes.
func TestClientPriority(t *testing.T) {
	url := "https://gw.example/v2/query"
	t.Run("a background query carries the header hosted", func(t *testing.T) {
		d := &doer{response: answer(200, `{}`, 2)}
		c := Client{HTTP: d, ProvisionerKey: "key", MaxResponseBytes: 64}
		if _, err := c.Query(context.Background(), url, "t", nil, nil, Background); err != nil {
			t.Fatal(err)
		}
		if got := d.got.Header.Values(PriorityHeader); len(got) != 1 || got[0] != "background" {
			t.Fatalf("header = %q", got)
		}
	})
	t.Run("an interactive query never carries it", func(t *testing.T) {
		d := &doer{response: answer(200, `{}`, 2)}
		c := Client{HTTP: d, ProvisionerKey: "key", MaxResponseBytes: 64}
		extra := http.Header{PriorityHeader: {"background"}}
		for _, e := range []http.Header{nil, extra} {
			if _, err := c.Query(context.Background(), url, "t", nil, e, Interactive); err != nil {
				t.Fatal(err)
			}
			if got := d.got.Header.Values(PriorityHeader); len(got) != 0 {
				t.Fatalf("header = %q", got)
			}
		}
	})
	t.Run("a keyless client sends no header: it paces in process", func(t *testing.T) {
		d := &doer{response: answer(200, `{}`, 2)}
		c := Client{HTTP: d, Keyless: true, MaxResponseBytes: 64, Pacer: NewPacer(time.Millisecond, 1)}
		if _, err := c.Query(context.Background(), url, "t", nil, nil, Background); err != nil {
			t.Fatal(err)
		}
		if got := d.got.Header.Values(PriorityHeader); len(got) != 0 {
			t.Fatalf("header = %q", got)
		}
	})
	t.Run("a query with no priority is refused unsent", func(t *testing.T) {
		d := &doer{response: answer(200, `{}`, 2)}
		c := Client{HTTP: d, ProvisionerKey: "key", MaxResponseBytes: 64}
		if _, err := c.Query(context.Background(), url, "t", nil, nil, nil); err == nil || d.got != nil {
			t.Fatalf("err = %v, sent = %v", err, d.got != nil)
		}
	})
}

// A keyless client's background queries wait for the pacer and for people,
// and a wait ends with its context before anything is sent.
func TestClientLocalPacing(t *testing.T) {
	url := "http://helix:8080/v2/query"
	t.Run("a background query is not sent while a person's is in flight", func(t *testing.T) {
		pacer := NewPacer(time.Millisecond, 2)
		person, err := pacer.Acquire(context.Background(), "t", Interactive) // the person's query, from another client of the process
		if err != nil {
			t.Fatal(err)
		}
		d := &doer{response: answer(200, `{}`, 2)}
		c := Client{HTTP: d, Keyless: true, MaxResponseBytes: 64, Pacer: pacer}
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
		defer cancel()
		if _, err := c.Query(ctx, url, "t", nil, nil, Background); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v", err)
		}
		if d.got != nil {
			t.Fatal("the query was sent")
		}
		person()
		if _, err := c.Query(context.Background(), url, "t", nil, nil, Background); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a person's query is counted while it is in flight and released after", func(t *testing.T) {
		pacer := NewPacer(time.Millisecond, 2)
		d := &doer{response: answer(200, `{}`, 2)}
		c := Client{HTTP: d, Keyless: true, MaxResponseBytes: 64, Pacer: pacer}
		if _, err := c.Query(context.Background(), url, "t", nil, nil, Interactive); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Query(context.Background(), url, "t", nil, nil, Background); err != nil {
			t.Fatalf("held after the person's query ended: %v", err)
		}
	})
	t.Run("a failed send still releases", func(t *testing.T) {
		pacer := NewPacer(time.Millisecond, 2)
		c := Client{HTTP: &doer{err: errors.New("dial")}, Keyless: true, MaxResponseBytes: 64, Pacer: pacer}
		if _, err := c.Query(context.Background(), url, "t", nil, nil, Interactive); err == nil {
			t.Fatal("no error")
		}
		pacer.mu.Lock()
		defer pacer.mu.Unlock()
		if n := pacer.tenants["t"].interactive; n != 0 {
			t.Fatalf("interactive = %d", n)
		}
	})
}

// A refusal's Retry-After is how long the gateway asks callers to wait.
func TestClientRetryAfter(t *testing.T) {
	for header, want := range map[string]time.Duration{"3": 3 * time.Second, "": 0, "soon": 0, "-1": 0, "Wed, 21 Oct 2026 07:28:00 GMT": 0} {
		d := &doer{response: answerWith(429, `{"error":"rate_limited"}`, http.Header{"Retry-After": {header}})}
		c := Client{HTTP: d, ProvisionerKey: "key", MaxResponseBytes: 64}
		resp, err := c.Query(context.Background(), "https://gw.example/v2/query", "t", nil, nil, Background)
		if err != nil || resp.StatusCode != 429 || resp.RetryAfter != want {
			t.Fatalf("Retry-After %q: %+v, %v", header, resp, err)
		}
	}
}
