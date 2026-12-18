package helixgateway

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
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
		resp, err := c.Query(context.Background(), "https://gw.example/v2/query", "tenant-1", []byte(`{"q":1}`), extra)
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
		if _, err := c.Query(context.Background(), "http://helix:8080/v2/query", "", []byte(`{}`), extra); err != nil {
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
		if _, err := c.Query(context.Background(), "https://gw.example/v2/query", "", []byte(`{}`), nil); err != nil {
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
				_, err := c.Query(context.Background(), "https://gw.example/v2/query", "t", nil, nil)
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
		if _, err := c.Query(context.Background(), "http://helix:8080/v2/query", "tenant-1", []byte(`{}`), extra); err != nil {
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
			if _, err := c.Query(context.Background(), "https://gw.example/v2/query", "t", nil, nil); err == nil {
				t.Fatalf("%s: sent", name)
			}
		}
	})

	t.Run("returns the transport's error", func(t *testing.T) {
		c := Client{HTTP: &doer{err: errors.New("dial")}, ProvisionerKey: "k", MaxResponseBytes: 1}
		if _, err := c.Query(context.Background(), "https://gw.example/v2/query", "t", nil, nil); err == nil || err.Error() != "dial" {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestNewHTTPClient(t *testing.T) {
	t.Parallel()
	// connections sends queries from parallel goroutines through client to a
	// server that answers each after 2 ms, and returns how many connections
	// the server took: with each answer read whole (Query), a client that
	// keeps enough idle opens about one per goroutine, whatever the count.
	connections := func(t *testing.T, client *http.Client, parallel, each int) int64 {
		t.Helper()
		var opened atomic.Int64
		ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			time.Sleep(2 * time.Millisecond)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
		}))
		ts.Config.ConnState = func(_ net.Conn, state http.ConnState) {
			if state == http.StateNew {
				opened.Add(1)
			}
		}
		ts.Start()
		t.Cleanup(ts.Close)
		t.Cleanup(client.CloseIdleConnections)
		c := Client{HTTP: client, Keyless: true, MaxResponseBytes: 1 << 10}
		var wg sync.WaitGroup
		errs := make(chan error, parallel)
		for range parallel {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range each {
					resp, err := c.Query(context.Background(), ts.URL+"/v2/query", "tenant-1", []byte(`{}`), nil)
					if err == nil && resp.StatusCode != http.StatusOK {
						err = errors.New(resp.ContentType)
					}
					if err != nil {
						errs <- err
						return
					}
				}
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}
		return opened.Load()
	}
	const parallel, each = 16, 125

	t.Run("reuses its connections under parallel queries", func(t *testing.T) {
		// A dial a released connection overtakes is kept idle too, so a few
		// more than one per goroutine may open; never one per query.
		opened := connections(t, NewHTTPClient(10*time.Second, parallel), parallel, each)
		t.Logf("%d queries from %d goroutines opened %d connections", parallel*each, parallel, opened)
		if opened > 2*parallel {
			t.Fatalf("%d queries from %d goroutines opened %d connections, want at most %d", parallel*each, parallel, opened, 2*parallel)
		}
	})

	// Go's default of 2 idle a host closes the others as their queries end,
	// so the count grows with the queries: what ran an install out of local
	// ports. The test above would see it.
	t.Run("with Go's 2 idle a host, opens one for most queries", func(t *testing.T) {
		client := NewHTTPClient(10*time.Second, parallel)
		client.Transport.(*http.Transport).MaxIdleConnsPerHost = 2
		opened := connections(t, client, parallel, each)
		t.Logf("%d queries from %d goroutines opened %d connections with 2 idle a host", parallel*each, parallel, opened)
		if opened <= 2*parallel {
			t.Fatalf("%d queries from %d goroutines opened only %d connections with 2 idle a host", parallel*each, parallel, opened)
		}
	})

	t.Run("calls the gateway directly and returns redirects", func(t *testing.T) {
		client := NewHTTPClient(time.Minute, 0)
		transport := client.Transport.(*http.Transport)
		if transport.Proxy != nil || client.Timeout != time.Minute || transport.IdleConnTimeout != idleConnTimeout {
			t.Fatalf("proxy set %v, timeout %v, idle for %v", transport.Proxy != nil, client.Timeout, transport.IdleConnTimeout)
		}
		if err := client.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
			t.Fatalf("redirect = %v", err)
		}
	})

	// It keeps half again as many idle as its caller sends at once, and
	// never fewer than the floor.
	t.Run("keeps idle what its caller sends at once", func(t *testing.T) {
		for inFlight, want := range map[int]int{0: minIdleConnsPerHost, 36: minIdleConnsPerHost, 42: minIdleConnsPerHost, 43: 64, 48: 72, 100: 150} {
			transport := NewHTTPClient(time.Minute, inFlight).Transport.(*http.Transport)
			if transport.MaxIdleConnsPerHost != want || transport.MaxIdleConns != 2*want {
				t.Fatalf("%d in flight: idle %d a host, %d in all; want %d, %d", inFlight, transport.MaxIdleConnsPerHost, transport.MaxIdleConns, want, 2*want)
			}
		}
	})
}
