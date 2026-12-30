package connector

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/time/rate"
)

// get sends one authenticated GET and returns the status and up to 1 MiB of body.
func get(ctx context.Context, client *http.Client, url string, header http.Header) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header = header
	res, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	return res.StatusCode, body, err
}

// postJSON sends one authenticated JSON POST and returns the status and up to 1 MiB of body.
func postJSON(ctx context.Context, client *http.Client, url string, header http.Header, body any) (int, []byte, error) {
	buf, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(buf))
	if err != nil {
		return 0, nil, err
	}
	req.Header = header.Clone()
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	out, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	return res.StatusCode, out, err
}

// maxPageBytes bounds one list page; a PostHog page of 10,000 events is the largest.
const maxPageBytes = 64 << 20

// maxRetries is how many times fetch retries a rate limit, server error or
// dropped connection.
const maxRetries = 6

// maxRetryWait is the longest one retry sleeps. A rate limit that asks for
// longer is not slept through, which would hold the sync's attempt and its
// worker idle: fetch hands the answer back at once, the kind refuses it
// with when the limit lifts (rateLimitOf), and the sync worker tries again
// then. Kinds with retry loops of their own stop at longWait.
const maxRetryWait = 2 * time.Minute

// retryBackoff is the wait before retry attempt+1 of an answer that asked
// for retryAfter: all of it, in seconds or until an HTTP date (Attio's). A
// date has whole seconds, and the clocks differ, so it waits at least the
// doubling from 250ms, which spreads the retries over 15s, longer than a
// window of Attio's limits (10s), however soon the date. An answer that asks
// for no time waits half the doubling and a random part of the rest (equal
// jitter): connectors refused together don't retry together, and the six
// retries still span 7.9s to 15.75s, about 12s on average, against a short
// window such as HubSpot's 10 seconds. Tests replace it.
var retryBackoff = func(attempt int, retryAfter string) time.Duration {
	doubling := 250 * time.Millisecond << attempt
	if seconds, err := strconv.Atoi(retryAfter); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	if at, err := http.ParseTime(retryAfter); err == nil {
		return max(time.Until(at), doubling)
	}
	return doubling/2 + rand.N(doubling/2+1)
}

// asked is the wait a Retry-After asks for, in seconds or until an HTTP
// date; zero for none, a date passed, or one that can't be read.
func asked(retryAfter string) time.Duration {
	if seconds, err := strconv.Atoi(retryAfter); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	if at, err := http.ParseTime(retryAfter); err == nil {
		return max(time.Until(at), 0)
	}
	return 0
}

// interactiveRetryWait bounds the rate limit waits of a call a person waits
// on (Interactive): none is slept that ends later than this after the call
// began, well inside the 60s the site waits for an answer.
const interactiveRetryWait = 20 * time.Second

// interactiveKey holds, in an Interactive call's context, the time its
// rate limit waits must end by.
type interactiveKey struct{}

// Interactive marks ctx as a call a person waits on, such as a connector's
// Test, create, update or sign-in. A rate limit whose wait would end more
// than interactiveRetryWait from now is handed back at once rather than
// slept, so the kind refuses it saying when to try again (rateLimitOf)
// before the site gives up on the answer; a sync, unmarked, waits up to
// maxRetryWait. A context marked already keeps its earlier bound.
func Interactive(ctx context.Context) context.Context {
	if _, marked := ctx.Value(interactiveKey{}).(time.Time); marked {
		return ctx
	}
	return context.WithValue(ctx, interactiveKey{}, time.Now().Add(interactiveRetryWait))
}

// longWait says a Retry-After asks for longer than a retry sleeps: past
// maxRetryWait, or, in an Interactive call, past its bound. A retry loop
// hands its answer back rather than sleep through it.
func longWait(ctx context.Context, retryAfter string) bool {
	wait := asked(retryAfter)
	if by, marked := ctx.Value(interactiveKey{}).(time.Time); marked && wait > 0 && time.Now().Add(wait).After(by) {
		return true
	}
	return wait > maxRetryWait
}

// rateLimitResets are headers that say when a rate limit lifts, each beside
// the one that says what is left of it; a reset counts while that is 0 or
// unsaid. GitHub's is epoch seconds, Linear's epoch milliseconds and
// Cal.com's seconds from now, told apart by size.
var rateLimitResets = [...]struct{ reset, remaining string }{
	{"X-Ratelimit-Reset", "X-Ratelimit-Remaining"},                                     // GitHub
	{"X-Ratelimit-Requests-Reset", "X-Ratelimit-Requests-Remaining"},                   // Linear
	{"X-Ratelimit-Complexity-Reset", "X-Ratelimit-Complexity-Remaining"},               // Linear
	{"X-Ratelimit-Endpoint-Requests-Reset", "X-Ratelimit-Endpoint-Requests-Remaining"}, // Linear
	{"X-Ratelimit-Reset-Default", "X-Ratelimit-Remaining-Default"},                     // Cal.com
}

// spent says header names a rate limit with nothing left.
func spent(header http.Header) bool {
	return slices.ContainsFunc(rateLimitResets[:], func(r struct{ reset, remaining string }) bool {
		return header.Get(r.remaining) == "0"
	})
}

// resetWait is how long from now until the last spent rate limit header
// names lifts; zero for none, or one already lifted.
func resetWait(header http.Header, now time.Time) time.Duration {
	var wait time.Duration
	for _, r := range rateLimitResets {
		if left := header.Get(r.remaining); left != "" && left != "0" {
			continue
		}
		v, err := strconv.ParseInt(strings.TrimSpace(header.Get(r.reset)), 10, 64)
		if err != nil || v <= 0 {
			continue
		}
		at := now.Add(time.Duration(v) * time.Second)
		switch {
		case v >= 1e12:
			at = time.UnixMilli(v)
		case v >= 1e9:
			at = time.Unix(v, 0)
		}
		wait = max(wait, at.Sub(now))
	}
	return wait
}

// RateLimitError is a provider's rate limit that lifts at Until. It rides in
// the RefusedError that words the limit, so the sync worker tries again once
// it has lifted rather than while it holds.
type RateLimitError struct{ Until time.Time }

func (e *RateLimitError) Error() string {
	return "rate limited until " + e.Until.UTC().Format(time.RFC3339)
}

// rateLimitOf is when the rate limit an answer's header names lifts, from
// its Retry-After or its spent limits' resets, as a *RateLimitError for a
// refusal to carry; nil when it names no time.
func rateLimitOf(header http.Header) error {
	now := time.Now()
	wait := max(asked(header.Get("Retry-After")), resetWait(header, now))
	if wait <= 0 {
		return nil
	}
	return &RateLimitError{Until: now.Add(wait)}
}

// replayable says req is safe to send again after a server error or a
// dropped connection, as net/http's Transport judges a request it may
// resend: a GET, HEAD, OPTIONS or TRACE (and a PUT or DELETE, idempotent
// too), or one with an Idempotency-Key header, such as readOnly sets.
func replayable(req *http.Request) bool {
	switch req.Method {
	case "", http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace, http.MethodPut, http.MethodDelete:
		return true
	}
	_, keyed := req.Header["Idempotency-Key"]
	_, xKeyed := req.Header["X-Idempotency-Key"]
	return keyed || xKeyed
}

// readOnly marks req, a POST that only reads (a query, a search, a token
// exchange), as safe for fetch to send again (replayable): an
// Idempotency-Key with no value, which net/http reads the same way and never
// sends. Call it once req's header is set.
func readOnly(req *http.Request) {
	req.Header["Idempotency-Key"] = nil
}

// dropped says err is a connection lost once made, over HTTP/1 or HTTP/2,
// where a peer may also reset the one stream or say it is going away. A host
// that doesn't resolve or refuses, a certificate that doesn't check, a
// private address and a timeout are not.
func dropped(err error) bool {
	var reset http2.StreamError
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) ||
		errors.As(err, &reset) ||
		// net/http exports no type for this one.
		strings.Contains(err.Error(), "http2: server sent GOAWAY and closed the connection")
}

// resend waits retryBackoff and returns nil when req, which failed with err
// on attempt, is to be sent again: its connection dropped, it may be sent
// again (replayable) and maxRetries aren't spent. Else it returns err, or
// ctx's error once ctx ends during the wait.
func resend(ctx context.Context, req *http.Request, attempt int, err error) error {
	if ctx.Err() != nil || !dropped(err) || !replayable(req) || attempt >= maxRetries {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(retryBackoff(attempt, "")):
		return nil
	}
}

// fetch sends the request build makes, retrying rate limits, server errors
// and dropped connections (fetchLimited). It returns the final status and body.
func fetch(ctx context.Context, client *http.Client, build func() (*http.Request, error)) (int, []byte, error) {
	status, _, body, err := fetchWithHeader(ctx, client, build)
	return status, body, err
}

// fetchGet is fetch of one GET of target with query, under a copy of header.
func fetchGet(ctx context.Context, client *http.Client, target string, query url.Values, header http.Header) (int, []byte, error) {
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	return fetch(ctx, client, func() (*http.Request, error) {
		req, err := http.NewRequest(http.MethodGet, target, nil)
		if err == nil {
			req.Header = header.Clone()
		}
		return req, err
	})
}

// fetchWithHeader is fetch that also returns the final response's header.
func fetchWithHeader(ctx context.Context, client *http.Client, build func() (*http.Request, error)) (int, http.Header, []byte, error) {
	return fetchLimited(ctx, client, 0, nil, build)
}

// fetchLimited is fetchWithHeader for a kind whose rate limits may name no
// time, which it waits at least least for (GitHub asks for a minute), and
// may be a 403 that says so only in its body, which forbidden reads (nil
// for none).
//
// A rate limit is a 429, or a 403 that says it is one: with Retry-After or
// a spent limit (GitHub's primary), or a body forbidden says is one
// (GitHub's secondary limit, which may name no time). It waits all of the
// Retry-After, else until the spent limits reset (rateLimitResets), else
// least, else retryBackoff's doubling; a wait past maxRetryWait, or past an
// Interactive call's bound, isn't slept, and the answer comes back as it is.
// A server error or a dropped connection (dropped) is retried only for a
// request that may be sent again (replayable), since a POST that writes or
// starts work could do it twice; 501 and 505 never change.
func fetchLimited(ctx context.Context, client *http.Client, least time.Duration, forbidden func(body []byte) bool,
	build func() (*http.Request, error)) (int, http.Header, []byte, error) {
	return fetchLimitedGated(ctx, client, least, forbidden, build, nil)
}

// gate admits an attempt and receives its rate-limit wait on release.
// A serial admission keeps the turn across retries.
func fetchLimitedGated(ctx context.Context, client *http.Client, least time.Duration, forbidden func(body []byte) bool,
	build func() (*http.Request, error), gate func(context.Context) (func(time.Duration), bool, error)) (int, http.Header, []byte, error) {
	gated := gate != nil
	var finalWait time.Duration
	for attempt := 0; ; attempt++ {
		var release func(time.Duration)
		if gate != nil {
			done, serial, err := gate(ctx)
			if err != nil {
				return 0, nil, nil, err
			}
			if serial {
				defer func() { done(finalWait) }()
				gate = nil
			} else {
				release = done
			}
		}
		req, err := build()
		if err != nil {
			if release != nil {
				release(0)
			}
			return 0, nil, nil, err
		}
		res, err := client.Do(req.WithContext(ctx))
		var body []byte
		if err == nil {
			body, err = io.ReadAll(io.LimitReader(res.Body, maxPageBytes))
			res.Body.Close()
			// A 429 stands, with its wait, though its body breaks off.
			if res.StatusCode == http.StatusTooManyRequests && ctx.Err() == nil {
				err = nil
			}
		}
		if err != nil {
			if release != nil {
				release(0)
			}
			if err = resend(ctx, req, attempt, err); err == nil {
				continue
			}
			return 0, nil, nil, err
		}
		status, retryAfter := res.StatusCode, res.Header.Get("Retry-After")
		limited := status == http.StatusTooManyRequests ||
			status == http.StatusForbidden && (retryAfter != "" || spent(res.Header) || forbidden != nil && forbidden(body))
		outage := status >= 500 && status != http.StatusNotImplemented && status != http.StatusHTTPVersionNotSupported &&
			replayable(req)
		if limited && asked(retryAfter) == 0 {
			if wait := max(resetWait(res.Header, time.Now()), least); wait > 0 {
				retryAfter = strconv.FormatInt(int64((wait+time.Second-1)/time.Second), 10)
			}
		}
		handBack := !limited && !outage || attempt >= maxRetries || longWait(ctx, retryAfter)
		// The gate also needs the wait of a rate limit handed back.
		var wait time.Duration
		if !handBack || limited && gated {
			wait = retryBackoff(attempt, retryAfter)
		}
		if release != nil {
			if limited {
				release(wait)
			} else {
				release(0)
			}
		}
		if handBack {
			finalWait = wait
			return status, res.Header, body, nil
		}
		select {
		case <-ctx.Done():
			return 0, nil, nil, ctx.Err()
		case <-time.After(wait):
		}
	}
}

// probeAll calls probe for every path concurrently and returns the paths that
// were readable. The first refusal (a rejected key, an outage) wins.
func probeAll(ctx context.Context, paths []string, probe func(context.Context, string) (bool, error)) (map[string]bool, error) {
	var (
		mu       sync.Mutex
		wg       sync.WaitGroup
		readable = map[string]bool{}
		firstErr error
	)
	for _, path := range paths {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := probe(ctx, path)
			mu.Lock()
			defer mu.Unlock()
			if err != nil && firstErr == nil {
				firstErr = err
			}
			readable[path] = ok
		}()
	}
	wg.Wait()
	return readable, firstErr
}

// referencedBy builds foreign keys from each table's reference columns. A
// column names the table whose key it is; the first table with that key wins.
func referencedBy(objects []saasTable, columns map[string][]string) map[string][]ForeignKey {
	owner := map[string]string{}
	for _, o := range objects {
		if _, taken := owner[o.key]; !taken {
			owner[o.key] = o.name
		}
	}
	out := map[string][]ForeignKey{}
	for _, o := range objects {
		for _, column := range columns[o.name] {
			table, ok := owner[column]
			if !ok {
				panic(fmt.Sprintf("connector: %s.%s references no table", o.name, column))
			}
			out[o.name] = append(out[o.name], ForeignKey{Column: column, ReferencedTable: table, ReferencedColumn: column})
		}
	}
	return out
}

// emptySettings accepts a kind with no settings: absent, null or an empty object.
func emptySettings(raw json.RawMessage) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || len(fields) != 0 {
		return invalid("this connector takes no settings besides its key")
	}
	return nil
}

// keyPaces holds one limiter per credential, by the credential's hash, for a
// kind whose provider limits each key or token on its own. A limiter is
// shared by every read of its credential in this process; a credential used
// elsewhere at the same time can still spend the limit, and a 429 then
// refuses the read. A limiter back at its full burst remembers nothing, so
// the next new credential drops it and only those in use stay.
type keyPaces struct {
	mu sync.Mutex
	by map[[sha256.Size]byte]*rate.Limiter
}

// of is credential's limiter, made at limit and burst when it has none.
func (p *keyPaces) of(credential string, limit rate.Limit, burst int) *rate.Limiter {
	id := sha256.Sum256([]byte(credential))
	p.mu.Lock()
	defer p.mu.Unlock()
	if l, ok := p.by[id]; ok {
		return l
	}
	for other, l := range p.by {
		if l.Tokens() >= float64(l.Burst()) {
			delete(p.by, other)
		}
	}
	if p.by == nil {
		p.by = map[[sha256.Size]byte]*rate.Limiter{}
	}
	l := rate.NewLimiter(limit, burst)
	p.by[id] = l
	return l
}
