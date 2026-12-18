// Package helixgateway sends queries to Helix databases through their
// gateway, as a control plane does: with the gateway's provisioner key and,
// for a tenant database, its tenant header.
package helixgateway

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// The idle connections NewHTTPClient keeps. A worker sends every query to
// one host (hosted, the gateway; on an install, its HelixDB), and Go's
// default keeps 2 idle a host: with more in flight, every connection past
// the second is closed once its query ends and the next query dials a new
// one, and each closed connection holds its local port for a minute
// (TIME_WAIT), until the client has none left ("connect: cannot assign
// requested address"). So it keeps as many as its workers send at once: the
// graph worker's jobs at once (foundry.graph.concurrency, 3 on an install)
// times the documents each Extract works on at once (documents_in_flight,
// 12), or the ask worker's questions (4) times the reads each runs at once
// (the engine's 8), with room to spare. A connection idle for
// idleConnTimeout is closed: sooner than the minute a load balancer commonly
// closes one after, so a query rarely takes a connection the server is
// closing.
const (
	maxIdleConnsPerHost = 64
	maxIdleConns        = 2 * maxIdleConnsPerHost
	idleConnTimeout     = 30 * time.Second
)

// NewHTTPClient calls gateways directly: no proxy from the environment, and
// redirects are returned rather than followed. It keeps maxIdleConnsPerHost
// connections idle a host, so queries in parallel reuse them; Client.Query
// reads every answer whole, which a connection must be to be reused.
func NewHTTPClient(timeout time.Duration) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.MaxIdleConns = maxIdleConns
	transport.MaxIdleConnsPerHost = maxIdleConnsPerHost
	transport.IdleConnTimeout = idleConnTimeout
	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// Doer sends HTTP requests; *http.Client is one.
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// ErrResponseTooLarge is a gateway response past the client's limit.
var ErrResponseTooLarge = errors.New("helixgateway: the response exceeds the limit")

// Response is a gateway's answer to a query, read whole.
type Response struct {
	StatusCode  int
	ContentType string
	Body        []byte
}

// Client sends queries to databases as the control plane: with the gateway
// provisioner key and, for a tenant, its tenant header.
type Client struct {
	HTTP Doer
	// ProvisionerKey is the gateway's bearer token. A client without one
	// refuses to send, unless it is Keyless.
	ProvisionerKey string
	// Keyless sends no Authorization when there is no ProvisionerKey, for a
	// HelixDB that checks no key (a standalone install's).
	Keyless bool
	// MaxResponseBytes caps a response; a larger one is ErrResponseTooLarge.
	MaxResponseBytes int64
}

// Version is this build's Foundry version, set at link time with
// -ldflags "-X github.com/helixdb/helix-foundry/backend/pkg/helixgateway.Version=0.1.4".
// A local build is "dev".
var Version = "dev"

// UserAgent names Foundry to the HelixDB it queries, whose anonymous
// telemetry records it so Foundry's queries can be told from others'.
func UserAgent() string { return "helix-foundry/" + Version }

// Query POSTs body to endpoint for tenantID (none for a dedicated cluster),
// adding extra headers, such as x-helix-require-writer, before its own.
func (c *Client) Query(ctx context.Context, endpoint, tenantID string, body []byte, extra http.Header) (Response, error) {
	if (c.ProvisionerKey == "" && !c.Keyless) || c.HTTP == nil || c.MaxResponseBytes <= 0 {
		return Response{}, fmt.Errorf("helixgateway: no provisioner key, HTTP client or response limit")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return Response{}, err
	}
	for name, values := range extra {
		for _, v := range values {
			req.Header.Add(name, v)
		}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", UserAgent())
	req.Header.Del("Authorization")
	if c.ProvisionerKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.ProvisionerKey)
	}
	if tenantID != "" {
		req.Header.Set("X-Helix-Tenant-ID", tenantID)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return Response{}, err
	}
	// Read to its end below, an answer leaves its connection to be reused;
	// one refused as too large is closed unread rather than drained.
	defer func() { _ = resp.Body.Close() }()
	if resp.ContentLength > c.MaxResponseBytes {
		return Response{}, ErrResponseTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, c.MaxResponseBytes+1))
	if err != nil {
		return Response{}, err
	}
	if int64(len(data)) > c.MaxResponseBytes {
		return Response{}, ErrResponseTooLarge
	}
	return Response{StatusCode: resp.StatusCode, ContentType: resp.Header.Get("Content-Type"), Body: data}, nil
}
