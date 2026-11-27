// Package helixgateway sends queries to Helix databases through their
// gateway, as a control plane does: with the gateway's provisioner key and,
// for a tenant database, its tenant header.
package helixgateway

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"
)

// NewHTTPClient calls gateways directly: no proxy from the environment, and
// redirects are returned rather than followed.
func NewHTTPClient(timeout time.Duration) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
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
	// RetryAfter is how long a gateway that turned the query away asks the
	// caller to wait (Retry-After, in seconds); zero when it named none.
	RetryAfter time.Duration
}

// PriorityHeader marks a query as background work. The hosted gateway
// admits it only above a reserve and does not meter it, and honours the
// header only from Foundry's broker key.
const PriorityHeader = "X-Helix-Priority"

// Priority says whose work a query is: a person's waiting on its answer
// (Interactive) or Foundry's own, which gives way to people (Background).
// Every Query names one; there is no default.
type Priority interface{ priority() }

type interactive struct{}

type background struct{}

func (interactive) priority() {}
func (background) priority()  {}

var (
	// Interactive is a person's request; it is sent as it is.
	Interactive Priority = interactive{}
	// Background is Foundry's own work. Hosted, it carries PriorityHeader;
	// on a keyless client it waits its turn at the client's Pacer.
	Background Priority = background{}
)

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
	// Pacer paces a Keyless client's Background queries; nil is the
	// process's, LocalPacer. A client with a key sends the header instead
	// and the gateway paces.
	Pacer *Pacer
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
//
// priority is required. Background adds PriorityHeader (hosted) or, on a
// Keyless client, waits for its turn at the Pacer first, and for as long as
// a person's query to the tenant is in flight; ctx ends the wait. Interactive
// never carries the header, whatever extra holds.
func (c *Client) Query(ctx context.Context, endpoint, tenantID string, body []byte, extra http.Header, priority Priority) (Response, error) {
	if (c.ProvisionerKey == "" && !c.Keyless) || c.HTTP == nil || c.MaxResponseBytes <= 0 {
		return Response{}, fmt.Errorf("helixgateway: no provisioner key, HTTP client or response limit")
	}
	if priority == nil {
		return Response{}, fmt.Errorf("helixgateway: no priority")
	}
	if c.Keyless {
		pacer := cmp.Or(c.Pacer, LocalPacer)
		release, err := pacer.Acquire(ctx, tenantID, priority)
		if err != nil {
			return Response{}, err
		}
		defer release()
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
	req.Header.Del(PriorityHeader)
	if _, isBackground := priority.(background); isBackground && !c.Keyless {
		req.Header.Set(PriorityHeader, "background")
	}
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
	defer func() { _ = resp.Body.Close() }() // best-effort: read whole below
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
	out := Response{StatusCode: resp.StatusCode, ContentType: resp.Header.Get("Content-Type"), Body: data}
	if secs, err := strconv.ParseUint(resp.Header.Get("Retry-After"), 10, 32); err == nil {
		out.RetryAfter = time.Duration(secs) * time.Second
	}
	return out, nil
}
