package connector

import (
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/time/rate"
)

// limitServer answers every request with answer, counting them, and keeps
// each request's method and Idempotency-Key as sent.
type limitServer struct {
	mu    sync.Mutex
	calls int
	keys  []string
	url   string
}

func newLimitServer(t *testing.T, answer func(call int, w http.ResponseWriter)) *limitServer {
	t.Helper()
	s := &limitServer{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.calls++
		call := s.calls
		_, keyed := r.Header["Idempotency-Key"]
		s.keys = append(s.keys, fmt.Sprintf("%s %v", r.Method, keyed))
		s.mu.Unlock()
		answer(call, w)
	}))
	t.Cleanup(server.Close)
	s.url = server.URL
	return s
}

// count is calls, for a request that failed: no answer orders its handler before the read.
func (s *limitServer) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// recordWaits makes retries wait no time and records the Retry-After each asked retryBackoff for.
func recordWaits(t *testing.T) *[]string {
	t.Helper()
	saved := retryBackoff
	var waits []string
	retryBackoff = func(_ int, retryAfter string) time.Duration {
		waits = append(waits, retryAfter)
		return 0
	}
	t.Cleanup(func() { retryBackoff = saved })
	return &waits
}

// limitedOnce answers the first request with status and header, the rest 200.
func limitedOnce(status int, header map[string]string) func(int, http.ResponseWriter) {
	return func(call int, w http.ResponseWriter) {
		if call == 1 {
			for k, v := range header {
				w.Header().Set(k, v)
			}
			w.WriteHeader(status)
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}
}

func limitGet(t *testing.T, ctx context.Context, s *limitServer, least time.Duration) int {
	t.Helper()
	status, _, _, err := fetchLimited(ctx, http.DefaultClient, least, nil, func() (*http.Request, error) {
		return http.NewRequest(http.MethodGet, s.url, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	return status
}

// secondsNear says waits holds one wait of want seconds, give or take one.
func secondsNear(waits []string, want int) bool {
	if len(waits) != 1 {
		return false
	}
	got, err := strconv.Atoi(waits[0])
	return err == nil && got >= want-1 && got <= want+1
}

// TestFetchWaitsRateLimits waits what a rate limit asks for: Retry-After,
// else when its spent limit resets, in full, and hands back an answer that
// asks for longer than one retry sleeps.
func TestFetchWaitsRateLimits(t *testing.T) {
	t.Run("hands back a Retry-After longer than a retry sleeps", func(t *testing.T) {
		waits := recordWaits(t)
		s := newLimitServer(t, func(_ int, w http.ResponseWriter) {
			w.Header().Set("Retry-After", "600")
			w.WriteHeader(http.StatusTooManyRequests)
		})
		if status := limitGet(t, context.Background(), s, 0); status != http.StatusTooManyRequests || s.calls != 1 || len(*waits) != 0 {
			t.Fatalf("status %d after %d calls, waits %v; want the 429 at once", status, s.calls, *waits)
		}
	})
	t.Run("hands back a Retry-After date an hour away", func(t *testing.T) {
		recordWaits(t)
		s := newLimitServer(t, func(_ int, w http.ResponseWriter) {
			w.Header().Set("Retry-After", time.Now().Add(time.Hour).UTC().Format(http.TimeFormat))
			w.WriteHeader(http.StatusTooManyRequests)
		})
		if status := limitGet(t, context.Background(), s, 0); status != http.StatusTooManyRequests || s.calls != 1 {
			t.Fatalf("status %d after %d calls", status, s.calls)
		}
	})
	// GitHub's primary limit: a 403 with nothing left, which lifts at an epoch second.
	t.Run("waits until GitHub's spent limit resets", func(t *testing.T) {
		waits := recordWaits(t)
		s := newLimitServer(t, limitedOnce(http.StatusForbidden, map[string]string{
			"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": strconv.FormatInt(time.Now().Add(30*time.Second).Unix(), 10)}))
		if status := limitGet(t, context.Background(), s, 0); status != http.StatusOK || s.calls != 2 || !secondsNear(*waits, 30) {
			t.Fatalf("status %d after %d calls, waits %v; want a retry after 30s", status, s.calls, *waits)
		}
	})
	t.Run("hands back a spent limit that resets in an hour", func(t *testing.T) {
		recordWaits(t)
		s := newLimitServer(t, func(_ int, w http.ResponseWriter) {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
		})
		if status := limitGet(t, context.Background(), s, 0); status != http.StatusForbidden || s.calls != 1 {
			t.Fatalf("status %d after %d calls", status, s.calls)
		}
	})
	// Linear's resets are epoch milliseconds; the spent window decides.
	t.Run("waits until Linear's spent window resets", func(t *testing.T) {
		waits := recordWaits(t)
		now := time.Now()
		s := newLimitServer(t, limitedOnce(http.StatusTooManyRequests, map[string]string{
			"X-RateLimit-Requests-Remaining": "40", "X-RateLimit-Requests-Reset": strconv.FormatInt(now.Add(time.Hour).UnixMilli(), 10),
			"X-RateLimit-Complexity-Remaining": "0", "X-RateLimit-Complexity-Reset": strconv.FormatInt(now.Add(45*time.Second).UnixMilli(), 10)}))
		if status := limitGet(t, context.Background(), s, 0); status != http.StatusOK || s.calls != 2 || !secondsNear(*waits, 45) {
			t.Fatalf("status %d after %d calls, waits %v; want a retry after 45s", status, s.calls, *waits)
		}
	})
	// Cal.com blocks a key for a minute and says so in seconds from now.
	t.Run("waits out Cal.com's block", func(t *testing.T) {
		waits := recordWaits(t)
		s := newLimitServer(t, limitedOnce(http.StatusTooManyRequests, map[string]string{
			"X-RateLimit-Remaining-Default": "0", "X-RateLimit-Reset-Default": "60"}))
		if status := limitGet(t, context.Background(), s, 0); status != http.StatusOK || s.calls != 2 || !slices.Equal(*waits, []string{"60"}) {
			t.Fatalf("status %d after %d calls, waits %v; want a retry after 60s", status, s.calls, *waits)
		}
	})
	t.Run("Retry-After wins over a reset", func(t *testing.T) {
		waits := recordWaits(t)
		s := newLimitServer(t, limitedOnce(http.StatusTooManyRequests, map[string]string{
			"Retry-After": "5", "X-RateLimit-Remaining": "0", "X-RateLimit-Reset": strconv.FormatInt(time.Now().Add(time.Minute).Unix(), 10)}))
		if status := limitGet(t, context.Background(), s, 0); status != http.StatusOK || !slices.Equal(*waits, []string{"5"}) {
			t.Fatalf("status %d, waits %v", status, *waits)
		}
	})
	t.Run("a limit that names no time waits least", func(t *testing.T) {
		waits := recordWaits(t)
		s := newLimitServer(t, limitedOnce(http.StatusTooManyRequests, nil))
		if status := limitGet(t, context.Background(), s, time.Minute); status != http.StatusOK || !slices.Equal(*waits, []string{"60"}) {
			t.Fatalf("status %d, waits %v; want a minute", status, *waits)
		}
	})
	t.Run("a limit that names no time, without least, doubles", func(t *testing.T) {
		waits := recordWaits(t)
		s := newLimitServer(t, limitedOnce(http.StatusTooManyRequests, nil))
		if status := limitGet(t, context.Background(), s, 0); status != http.StatusOK || !slices.Equal(*waits, []string{""}) {
			t.Fatalf("status %d, waits %v", status, *waits)
		}
	})
	// A 403 with requests left is a refusal, not a limit.
	t.Run("a 403 with requests left is no limit", func(t *testing.T) {
		recordWaits(t)
		s := newLimitServer(t, limitedOnce(http.StatusForbidden, map[string]string{
			"X-RateLimit-Remaining": "12", "X-RateLimit-Reset": strconv.FormatInt(time.Now().Add(time.Minute).Unix(), 10)}))
		if status := limitGet(t, context.Background(), s, 0); status != http.StatusForbidden || s.calls != 1 {
			t.Fatalf("status %d after %d calls", status, s.calls)
		}
	})
}

// TestInteractiveCallsWaitBriefly: a call a person waits on (a Test, a
// create, a sign-in) sleeps no rate limit's wait that ends past its bound,
// and hands the answer back for its kind to refuse saying when to try
// again; a sync sleeps the same wait.
func TestInteractiveCallsWaitBriefly(t *testing.T) {
	retryAfter := func(seconds string) func(int, http.ResponseWriter) {
		return limitedOnce(http.StatusTooManyRequests, map[string]string{"Retry-After": seconds})
	}
	// bound is an Interactive context whose waits must end within d.
	bound := func(d time.Duration) context.Context {
		return context.WithValue(context.Background(), interactiveKey{}, time.Now().Add(d))
	}
	t.Run("sleeps a short Retry-After", func(t *testing.T) {
		waits := recordWaits(t)
		s := newLimitServer(t, retryAfter("5"))
		if status := limitGet(t, Interactive(context.Background()), s, 0); status != http.StatusOK || !slices.Equal(*waits, []string{"5"}) {
			t.Fatalf("status %d, waits %v; want a retry after 5s", status, *waits)
		}
	})
	t.Run("hands back a Retry-After past its bound", func(t *testing.T) {
		waits := recordWaits(t)
		s := newLimitServer(t, retryAfter("30"))
		if status := limitGet(t, Interactive(context.Background()), s, 0); status != http.StatusTooManyRequests || s.calls != 1 || len(*waits) != 0 {
			t.Fatalf("status %d after %d calls, waits %v; want the 429 at once", status, s.calls, *waits)
		}
	})
	t.Run("a sync sleeps the same Retry-After", func(t *testing.T) {
		waits := recordWaits(t)
		s := newLimitServer(t, retryAfter("30"))
		if status := limitGet(t, context.Background(), s, 0); status != http.StatusOK || !slices.Equal(*waits, []string{"30"}) {
			t.Fatalf("status %d, waits %v; want a retry after 30s", status, *waits)
		}
	})
	t.Run("hands back a least wait past its bound", func(t *testing.T) {
		waits := recordWaits(t)
		s := newLimitServer(t, limitedOnce(http.StatusTooManyRequests, nil))
		if status := limitGet(t, Interactive(context.Background()), s, time.Minute); status != http.StatusTooManyRequests || len(*waits) != 0 {
			t.Fatalf("status %d, waits %v; want the 429 at once", status, *waits)
		}
	})
	// The bound runs from the call's start, so waits add up to it at most.
	t.Run("the bound is what is left of the call's time", func(t *testing.T) {
		waits := recordWaits(t)
		s := newLimitServer(t, retryAfter("5"))
		if status := limitGet(t, bound(3*time.Second), s, 0); status != http.StatusTooManyRequests || len(*waits) != 0 {
			t.Fatalf("status %d, waits %v; want the 429 at once", status, *waits)
		}
	})
	t.Run("a marked context keeps its earlier bound", func(t *testing.T) {
		ctx := bound(time.Second)
		if Interactive(ctx) != ctx {
			t.Fatal("Interactive marked a marked context again")
		}
	})
	// A wait that names no time is the doubling's, seconds at most.
	t.Run("still retries an outage past its bound", func(t *testing.T) {
		recordWaits(t)
		s := newLimitServer(t, limitedOnce(http.StatusBadGateway, nil))
		if status := limitGet(t, bound(-time.Second), s, 0); status != http.StatusOK || s.calls != 2 {
			t.Fatalf("status %d after %d calls", status, s.calls)
		}
	})
}

// TestFetchRetriesServerErrorsSafely resends after a server error only a
// request that may be sent twice: a POST may have started what it asks for.
func TestFetchRetriesServerErrorsSafely(t *testing.T) {
	post := func(t *testing.T, s *limitServer, mark bool) int {
		t.Helper()
		status, _, err := fetch(context.Background(), http.DefaultClient, func() (*http.Request, error) {
			req, err := http.NewRequest(http.MethodPost, s.url, strings.NewReader(`{}`))
			if err == nil {
				req.Header = http.Header{"Content-Type": {"application/json"}}
				if mark {
					readOnly(req)
				}
			}
			return req, err
		})
		if err != nil {
			t.Fatal(err)
		}
		return status
	}
	t.Run("a GET", func(t *testing.T) {
		recordWaits(t)
		s := newLimitServer(t, limitedOnce(http.StatusBadGateway, nil))
		if status := limitGet(t, context.Background(), s, 0); status != http.StatusOK || s.calls != 2 {
			t.Fatalf("status %d after %d calls", status, s.calls)
		}
	})
	t.Run("not a POST", func(t *testing.T) {
		recordWaits(t)
		s := newLimitServer(t, limitedOnce(http.StatusBadGateway, nil))
		if status := post(t, s, false); status != http.StatusBadGateway || s.calls != 1 {
			t.Fatalf("status %d after %d calls; want the 502 at once", status, s.calls)
		}
	})
	// The mark is net/http's: an Idempotency-Key without a value, never sent.
	t.Run("a POST that only reads, unmarked on the wire", func(t *testing.T) {
		recordWaits(t)
		s := newLimitServer(t, limitedOnce(http.StatusServiceUnavailable, nil))
		if status := post(t, s, true); status != http.StatusOK || !slices.Equal(s.keys, []string{"POST false", "POST false"}) {
			t.Fatalf("status %d, requests %v", status, s.keys)
		}
	})
	// A rate limit refused the request before any work.
	t.Run("a rate limit of a POST", func(t *testing.T) {
		recordWaits(t)
		s := newLimitServer(t, limitedOnce(http.StatusTooManyRequests, nil))
		if status := post(t, s, false); status != http.StatusOK || s.calls != 2 {
			t.Fatalf("status %d after %d calls", status, s.calls)
		}
	})
	t.Run("not a 501", func(t *testing.T) {
		recordWaits(t)
		s := newLimitServer(t, limitedOnce(http.StatusNotImplemented, nil))
		if status := limitGet(t, context.Background(), s, 0); status != http.StatusNotImplemented || s.calls != 1 {
			t.Fatalf("status %d after %d calls", status, s.calls)
		}
	})
}

func TestRateLimitOf(t *testing.T) {
	until := func(header http.Header) time.Duration {
		var limit *RateLimitError
		if err := rateLimitOf(header); !errors.As(err, &limit) {
			return 0
		}
		return time.Until(limit.Until)
	}
	reset := strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)
	for name, c := range map[string]struct {
		header      http.Header
		least, most time.Duration
	}{
		"Retry-After":            {http.Header{"Retry-After": {"120"}}, 119 * time.Second, 120 * time.Second},
		"a spent limit's reset":  {http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {reset}}, 59 * time.Minute, time.Hour},
		"a reset with some left": {http.Header{"X-Ratelimit-Remaining": {"3"}, "X-Ratelimit-Reset": {reset}}, 0, 0},
		"nothing":                {http.Header{}, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			if got := until(c.header); got < c.least || got > c.most {
				t.Fatalf("lifts in %v, want %v to %v", got, c.least, c.most)
			}
		})
	}
	if err := rateLimitOf(http.Header{}); err != nil {
		t.Fatalf("rateLimitOf(none) = %#v, want a nil error", err)
	}
}

// liftsIn checks err refuses a rate limit that lifts in about want, which
// the sync worker waits for.
func liftsIn(t *testing.T, err error, want time.Duration) {
	t.Helper()
	var refusedErr *RefusedError
	var limit *RateLimitError
	if !errors.As(err, &refusedErr) || !errors.As(err, &limit) {
		t.Fatalf("err = %v, want a refused rate limit", err)
	}
	if got := time.Until(limit.Until); got < want-2*time.Second || got > want+time.Second {
		t.Fatalf("lifts in %v, want %v", got, want)
	}
}

// pacedSince checks three requests' arrivals at the fake server against a
// limiter that lets one go each interval and started no sooner than start. A
// busy machine can delay an arrival, so the gap between two can be shorter than
// the interval. But request i goes no sooner than i intervals after start, and
// never arrives before it goes.
func pacedSince(t *testing.T, start time.Time, at []time.Time, interval time.Duration) {
	t.Helper()
	if len(at) != 3 {
		t.Fatalf("requests = %d, want 3", len(at))
	}
	for i, arrived := range at {
		if since, least := arrived.Sub(start), time.Duration(i)*interval-5*time.Millisecond; since < least {
			t.Fatalf("request %d came %s after the start, want at least %s", i, since, least)
		}
	}
}

// TestRefusedRateLimitsSayWhenTheyLift: a rate limit too long to wait out
// is refused at once, carrying when it lifts for the sync worker.
func TestRefusedRateLimitsSayWhenTheyLift(t *testing.T) {
	lifts := liftsIn
	t.Run("GitHub's spent limit", func(t *testing.T) {
		s := newLimitServer(t, func(_ int, w http.ResponseWriter) {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
		})
		_, err := kindOf(t, catalogFor(s.url), "github").Discover(context.Background(), githubSource(t, `{"repos":["acme/api"]}`))
		lifts(t, err, time.Hour)
		if s.calls != 1 {
			t.Fatalf("%d calls while limited, want 1", s.calls)
		}
	})
	// GitHub asks for a minute's wait when a limit names no time.
	t.Run("GitHub's limit without a time waits a minute", func(t *testing.T) {
		waits := recordWaits(t)
		s := newLimitServer(t, func(call int, w http.ResponseWriter) {
			if call == 1 {
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			_, _ = w.Write([]byte(`{"id":1,"full_name":"acme/api"}`))
		})
		_, _ = kindOf(t, catalogFor(s.url), "github").Discover(context.Background(), githubSource(t, `{"repos":["acme/api"]}`))
		if len(*waits) == 0 || (*waits)[0] != "60" {
			t.Fatalf("waits = %v, want a minute first", *waits)
		}
	})
	// GitHub's secondary limit may be a 403 that says so only in its body.
	t.Run("GitHub's secondary limit as a 403 waits a minute", func(t *testing.T) {
		waits := recordWaits(t)
		s := newLimitServer(t, func(call int, w http.ResponseWriter) {
			if call == 1 {
				w.Header().Set("X-RateLimit-Remaining", "4800")
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`))
				return
			}
			_, _ = w.Write([]byte(`{"id":1,"full_name":"acme/api"}`))
		})
		_, _ = kindOf(t, catalogFor(s.url), "github").Discover(context.Background(), githubSource(t, `{"repos":["acme/api"]}`))
		if len(*waits) == 0 || (*waits)[0] != "60" || s.calls < 2 {
			t.Fatalf("waits = %v after %d calls, want a minute first, then the request again", *waits, s.calls)
		}
	})
	// A Test hands a limit back at once rather than wait a minute.
	for name, answer := range map[string]func(w http.ResponseWriter){
		"a 429": func(w http.ResponseWriter) { w.WriteHeader(http.StatusTooManyRequests) },
		"a secondary 403": func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"You have exceeded a secondary rate limit."}`))
		},
	} {
		t.Run("a Test refuses GitHub's limit without a time, as "+name, func(t *testing.T) {
			waits := recordWaits(t)
			s := newLimitServer(t, func(_ int, w http.ResponseWriter) { answer(w) })
			_, err := kindOf(t, catalogFor(s.url), "github").Discover(Interactive(context.Background()), githubSource(t, `{"repos":["acme/api"]}`))
			lifts(t, err, time.Minute)
			if s.calls != 1 || len(*waits) != 0 {
				t.Fatalf("%d calls, waits %v; want one call and no wait", s.calls, *waits)
			}
		})
	}
	t.Run("Linear's limit", func(t *testing.T) {
		s := newLimitServer(t, func(_ int, w http.ResponseWriter) {
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"errors":[{"message":"Rate limit exceeded","extensions":{"code":"RATELIMITED"}}]}`))
		})
		_, err := kindOf(t, catalogFor(s.url), "linear").Sync(context.Background(), Source{Secret: linearTestKey}, Table{Name: "teams"}, &rowSink{})
		lifts(t, err, time.Hour)
		if s.calls != 1 {
			t.Fatalf("%d calls while limited, want 1", s.calls)
		}
	})
	// Kinds that word a spent limit in their refusal of the answer still say when it lifts.
	for _, c := range []struct {
		kind     string
		discover func(t *testing.T, url string) error
	}{
		{"hubspot", func(t *testing.T, url string) error {
			_, err := hsKind(t, url).Discover(context.Background(), hsSource())
			return err
		}},
		{"attio", func(t *testing.T, url string) error {
			k := kindOf(t, NewCatalog(Endpoints{Attio: url}, Guard{}, S3Options{}, EventsOptions{}), "attio")
			_, err := k.Discover(context.Background(), attioTestSource(true))
			return err
		}},
		{"databuddy", func(t *testing.T, url string) error {
			k := kindOf(t, NewCatalog(Endpoints{Databuddy: url}, Guard{}, S3Options{}, EventsOptions{}), "databuddy")
			_, err := k.Discover(context.Background(), databuddySource(`{}`))
			return err
		}},
	} {
		t.Run(c.kind+"'s limit", func(t *testing.T) {
			s := newLimitServer(t, func(_ int, w http.ResponseWriter) {
				w.Header().Set("Retry-After", "600")
				w.WriteHeader(http.StatusTooManyRequests)
			})
			lifts(t, c.discover(t, s.url), 10*time.Minute)
			if s.calls != 1 {
				t.Fatalf("%d calls while limited, want 1", s.calls)
			}
		})
	}
	t.Run("Cal.com's block", func(t *testing.T) {
		waits := recordWaits(t)
		calcomNoPacing(t)
		s := newLimitServer(t, func(_ int, w http.ResponseWriter) {
			w.Header().Set("X-RateLimit-Remaining-Default", "0")
			w.Header().Set("X-RateLimit-Reset-Default", "60")
			w.WriteHeader(http.StatusTooManyRequests)
		})
		_, err := calcomSync(t, s.url, "schedules")
		lifts(t, err, time.Minute)
		if len(*waits) != maxRetries || (*waits)[0] != "60" {
			t.Fatalf("waits = %v, want each retry to wait the block", *waits)
		}
	})
}

// dropOnce drops the first request's connection, before the answer or
// halfway through its body, and answers the rest 200.
func dropOnce(halfway bool) func(int, http.ResponseWriter) {
	return func(call int, w http.ResponseWriter) {
		if call > 1 {
			_, _ = w.Write([]byte(`{}`))
			return
		}
		if halfway {
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte(`{"half":`))
			_ = http.NewResponseController(w).Flush()
		}
		panic(http.ErrAbortHandler)
	}
}

// TestFetchRetriesDroppedConnections sends a request whose connection
// dropped again, as after a 503, unless sending it twice could write twice.
func TestFetchRetriesDroppedConnections(t *testing.T) {
	// A connection per request: net/http itself resends one lost on a reused connection.
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	for name, halfway := range map[string]bool{"before the answer": false, "halfway through the body": true} {
		t.Run(name, func(t *testing.T) {
			waits := recordWaits(t)
			s := newLimitServer(t, dropOnce(halfway))
			status, body, err := fetchGet(context.Background(), client, s.url, nil, nil)
			if err != nil || status != http.StatusOK || string(body) != "{}" || s.count() != 2 || len(*waits) != 1 {
				t.Fatalf("status %d, body %q, err %v after %d calls, waits %v; want 200 on the second", status, body, err, s.count(), *waits)
			}
		})
		t.Run(name+", a POST that may write", func(t *testing.T) {
			recordWaits(t)
			s := newLimitServer(t, dropOnce(halfway))
			_, _, err := fetch(context.Background(), client, func() (*http.Request, error) {
				return http.NewRequest(http.MethodPost, s.url, nil)
			})
			if err == nil || s.count() != 1 {
				t.Fatalf("err %v after %d calls; want the drop after one", err, s.count())
			}
		})
	}
	t.Run("gives up after maxRetries", func(t *testing.T) {
		recordWaits(t)
		s := newLimitServer(t, func(int, http.ResponseWriter) { panic(http.ErrAbortHandler) })
		if _, _, err := fetchGet(context.Background(), client, s.url, nil, nil); err == nil || s.count() != maxRetries+1 {
			t.Fatalf("err %v after %d calls; want the drop after %d", err, s.count(), maxRetries+1)
		}
	})
	t.Run("a cancelled call returns at once", func(t *testing.T) {
		waits := recordWaits(t)
		ctx, cancel := context.WithCancel(context.Background())
		s := newLimitServer(t, func(int, http.ResponseWriter) {
			cancel()
			panic(http.ErrAbortHandler)
		})
		if _, _, err := fetchGet(ctx, client, s.url, nil, nil); err == nil || s.count() != 1 || len(*waits) != 0 {
			t.Fatalf("err %v after %d calls, waits %v; want an error at once", err, s.count(), *waits)
		}
	})
	t.Run("a private address returns at once", func(t *testing.T) {
		waits := recordWaits(t)
		s := newLimitServer(t, dropOnce(false))
		guarded := &http.Client{Transport: &http.Transport{DialContext: Guard{}.DialContext}}
		if _, _, err := fetchGet(context.Background(), guarded, s.url, nil, nil); !errors.Is(err, ErrPrivateAddress) || len(*waits) != 0 {
			t.Fatalf("err %v, waits %v; want ErrPrivateAddress at once", err, *waits)
		}
	})
	for name, drop := range map[string]func(*httptest.Server, http.ResponseWriter){
		"resets the stream":    func(*httptest.Server, http.ResponseWriter) { panic(http.ErrAbortHandler) },
		"loses the connection": func(server *httptest.Server, _ http.ResponseWriter) { server.CloseClientConnections() },
		"goes away": func(server *httptest.Server, w http.ResponseWriter) {
			w.Header().Set("Connection", "close") // sends GOAWAY
			_ = http.NewResponseController(w).Flush()
			server.CloseClientConnections()
		},
	} {
		t.Run("HTTP/2 "+name, func(t *testing.T) {
			waits := recordWaits(t)
			var calls atomic.Int32
			var server *httptest.Server
			server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.ProtoMajor != 2 {
					t.Errorf("served over %s, want HTTP/2", r.Proto)
				}
				if calls.Add(1) == 1 {
					drop(server, w)
					return
				}
				_, _ = w.Write([]byte(`{}`))
			}))
			server.EnableHTTP2 = true
			server.StartTLS()
			t.Cleanup(server.Close)
			status, body, err := fetchGet(context.Background(), server.Client(), server.URL, nil, nil)
			if err != nil || status != http.StatusOK || string(body) != "{}" || calls.Load() != 2 || len(*waits) != 1 {
				t.Fatalf("status %d, body %q, err %v after %d calls, waits %v; want 200 on the second", status, body, err, calls.Load(), *waits)
			}
		})
	}
}

// TestOwnLoopsRetryDroppedConnections holds the kinds whose requests don't
// go through fetch to its rule: a read whose connection dropped is sent
// again, and a request that starts work isn't.
func TestOwnLoopsRetryDroppedConnections(t *testing.T) {
	amazonNoPace(t)
	type call func(ctx context.Context, client *http.Client, url string) error
	meta := func(method, path string) call {
		return func(ctx context.Context, client *http.Client, url string) error {
			c := &metaAdsClient{k: &metaAdsKind{base: url, http: client}, pace: rate.NewLimiter(rate.Inf, 1)}
			_, err := c.do(ctx, method, path, nil)
			return err
		}
	}
	shopify := func(query string) call {
		return func(ctx context.Context, client *http.Client, url string) error {
			c := &shopifyClient{k: &shopifyKind{http: client}, base: url, warned: &atomic.Bool{}}
			return c.graphql(ctx, query, nil, nil)
		}
	}
	amazon := func(op, method string) call {
		return func(ctx context.Context, client *http.Client, url string) error {
			c := &amazonClient{k: &amazonSellerKind{http: client}, base: url, acct: &amazonAccount{token: "token",
				tokenUntil: time.Now().Add(time.Hour), limits: map[string]*rate.Limiter{}}}
			_, _, err := c.do(ctx, op, method, "/", nil, nil)
			return err
		}
	}
	signedIn := &entraApp{token: &oauth2.Token{AccessToken: "token", Expiry: time.Now().Add(time.Hour)}}
	// Slack's calls wait their method's interval, but the first.
	saved := slackIntervals
	slackIntervals = map[string]time.Duration{"users.list": 0}
	t.Cleanup(func() { slackIntervals = saved })
	for _, kind := range []struct {
		name  string
		read  call
		write call // nil for a kind that only reads
		// partial is the status of the answer that breaks off: a 200 of
		// Google Ads' is passed on as it streams, so its loop reads no other.
		partial int
		retries int
	}{
		{name: "sevdesk", partial: http.StatusOK, retries: sevdeskServerRetries, read: func(ctx context.Context, client *http.Client, url string) error {
			c := &sevdeskClient{base: url, http: client, pace: rate.NewLimiter(rate.Inf, 1), serverRetries: sevdeskServerRetries}
			_, _, err := c.get(ctx, "/Invoice", nil)
			return err
		}},
		{name: "google_ads", partial: http.StatusInternalServerError, retries: maxRetries, read: func(ctx context.Context, client *http.Client, url string) error {
			c := &googleAdsClient{kind: &googleAdsKind{base: url, http: client}, token: &oauth2.Token{AccessToken: "token", Expiry: time.Now().Add(time.Hour)}}
			res, err := c.call(ctx, http.MethodPost, "/customers/1/googleAds:searchStream", map[string]string{"query": "SELECT customer.id FROM customer"}, "1")
			if err == nil {
				res.Body.Close()
			}
			return err
		}},
		{name: "meta_ads", partial: http.StatusOK, retries: maxRetries, read: meta(http.MethodGet, "/me"), write: meta(http.MethodPost, "/act_1/insights")},
		{name: "shopify", partial: http.StatusOK, retries: maxRetries, read: shopify("query Probe { shop { id } }"), write: shopify("mutation Run { bulkOperationRunQuery { bulkOperation { id } } }")},
		{name: "hubspot", partial: http.StatusOK, retries: maxRetries, read: func(ctx context.Context, client *http.Client, url string) error {
			c := &hubspotClient{k: &hubspotKind{base: url, http: client}, pace: rate.NewLimiter(rate.Inf, 1), searchPace: rate.NewLimiter(rate.Inf, 1)}
			_, _, err := c.do(ctx, http.MethodPost, "/crm/objects/contacts/search", nil, map[string]any{"limit": 1})
			return err
		}},
		{name: "dealhub", partial: http.StatusOK, retries: dealhubServerRetries, read: func(ctx context.Context, client *http.Client, url string) error {
			c := &dealhubClient{base: url, http: client, pace: rate.NewLimiter(rate.Inf, 1)}
			_, _, err := c.get(ctx, "/quotes", nil, maxPageBytes)
			return err
		}},
		{name: "amazon_seller", partial: http.StatusOK, retries: maxRetries, read: amazon("getMarketplaceParticipations", http.MethodGet), write: amazon("createReport", http.MethodPost)},
		{name: "google", partial: http.StatusOK, retries: maxRetries, read: func(ctx context.Context, client *http.Client, url string) error {
			c := &googleClient{k: &googleKind{base: url, http: client}, signIn: true, vended: "token", pace: rate.NewLimiter(rate.Inf, 1)}
			_, _, err := c.get(ctx, client, googleDrive, googleDrive.probe)
			return err
		}},
		{name: "microsoft365", partial: http.StatusOK, retries: maxRetries, read: func(ctx context.Context, client *http.Client, url string) error {
			c := &m365Client{k: &m365Kind{graph: url, http: client}, app: signedIn, pace: rate.NewLimiter(rate.Inf, 1)}
			_, _, _, err := c.do(ctx, http.MethodPost, "/$batch", []byte(`{}`))
			return err
		}},
		{name: "powerbi", partial: http.StatusOK, retries: maxRetries, read: func(ctx context.Context, client *http.Client, url string) error {
			c := &powerbiClient{k: &powerbiKind{api: url, http: client}, app: signedIn, queries: rate.NewLimiter(rate.Inf, 1)}
			_, _, err := c.do(ctx, http.MethodPost, "/groups/1/datasets/1/executeQueries", []byte(`{}`))
			return err
		}},
		{name: "notion", partial: http.StatusOK, retries: maxRetries, read: func(ctx context.Context, client *http.Client, url string) error {
			c := &notionClient{k: &notionKind{base: url, http: client}, pace: rate.NewLimiter(rate.Inf, 1), queries: rate.NewLimiter(rate.Inf, 1)}
			_, _, err := c.do(ctx, "/v1/search", nil, map[string]any{"page_size": 100})
			return err
		}},
		{name: "apollo", partial: http.StatusOK, retries: maxRetries, read: func(ctx context.Context, client *http.Client, url string) error {
			c := &apolloClient{base: url, http: client, minuteSpent: map[string]bool{}}
			_, _, _, err := c.do(ctx, http.MethodPost, "/api/v1/contacts/search", nil, nil)
			return err
		}},
		{name: "slack's app", partial: http.StatusOK, retries: maxRetries, read: func(ctx context.Context, client *http.Client, url string) error {
			_, _, _, err := (&slackKind{}).appClient(&SlackApp{Caller: slackHTTPCaller{client, url}}).send(ctx, "users.list", nil)
			if err != nil {
				return refused(err, "could not reach Slack; try again") // as call words it
			}
			return nil
		}},
	} {
		// A connection per request: net/http itself resends one lost on a reused connection.
		client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
		always := func(int, http.ResponseWriter) { panic(http.ErrAbortHandler) }
		t.Run(kind.name+" before the answer", func(t *testing.T) {
			waits := recordWaits(t)
			s := newLimitServer(t, dropOnce(false))
			if err := kind.read(context.Background(), client, s.url); err != nil || s.count() != 2 || len(*waits) != 1 {
				t.Fatalf("err %v after %d calls, waits %v; want an answer on the second", err, s.count(), *waits)
			}
		})
		t.Run(kind.name+" halfway through the body", func(t *testing.T) {
			waits := recordWaits(t)
			half := dropOnce(true)
			s := newLimitServer(t, func(call int, w http.ResponseWriter) {
				if call == 1 && kind.partial != http.StatusOK {
					w.Header().Set("Content-Length", "100")
					w.WriteHeader(kind.partial)
				}
				half(call, w)
			})
			if err := kind.read(context.Background(), client, s.url); err != nil || s.count() != 2 || len(*waits) != 1 {
				t.Fatalf("err %v after %d calls, waits %v; want an answer on the second", err, s.count(), *waits)
			}
		})
		t.Run(kind.name+" gives up", func(t *testing.T) {
			recordWaits(t)
			s := newLimitServer(t, always)
			var refusal *RefusedError
			if err := kind.read(context.Background(), client, s.url); !errors.As(err, &refusal) || s.count() != kind.retries+1 {
				t.Fatalf("err %v after %d calls; want a refusal after %d", err, s.count(), kind.retries+1)
			}
		})
		t.Run(kind.name+" stops when cancelled during the wait", func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			saved := retryBackoff
			t.Cleanup(func() { retryBackoff = saved })
			retryBackoff = func(int, string) time.Duration { cancel(); return time.Hour }
			s := newLimitServer(t, always)
			if err := kind.read(ctx, client, s.url); !errors.Is(err, context.Canceled) || s.count() != 1 {
				t.Fatalf("err %v after %d calls; want the cancellation after one", err, s.count())
			}
		})
		t.Run(kind.name+" refuses a private address at once", func(t *testing.T) {
			waits := recordWaits(t)
			s := newLimitServer(t, always)
			if err := kind.read(context.Background(), Guard{}.HTTPClient(), s.url); !errors.Is(err, ErrPrivateAddress) || len(*waits) != 0 {
				t.Fatalf("err %v, waits %v; want ErrPrivateAddress at once", err, *waits)
			}
		})
		if kind.write == nil {
			continue
		}
		for when, halfway := range map[string]bool{"before the answer": false, "halfway through the body": true} {
			t.Run(kind.name+" doesn't start work twice, dropped "+when, func(t *testing.T) {
				recordWaits(t)
				s := newLimitServer(t, dropOnce(halfway))
				if err := kind.write(context.Background(), client, s.url); err == nil || s.count() != 1 {
					t.Fatalf("err %v after %d calls; want the drop after one", err, s.count())
				}
			})
		}
	}
}

// slackHTTPCaller sends an install's calls to url.
type slackHTTPCaller struct {
	client *http.Client
	url    string
}

func (c slackHTTPCaller) Call(ctx context.Context, _ string, _ url.Values) (int, http.Header, []byte, error) {
	status, body, err := get(ctx, c.client, c.url, nil)
	return status, nil, body, err
}

// droppingTransport loses the connection of the first request to each path:
// before the answer, or halfway through its body.
type droppingTransport struct {
	next    http.RoundTripper
	halfway bool

	mu   sync.Mutex
	lost map[string]bool
}

func (d *droppingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	d.mu.Lock()
	first := !d.lost[req.URL.Path]
	d.lost[req.URL.Path] = true
	d.mu.Unlock()
	if first && !d.halfway {
		return nil, io.EOF
	}
	res, err := d.next.RoundTrip(req)
	if err != nil || !first {
		return res, err
	}
	body, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil {
		return nil, err
	}
	res.Body = io.NopCloser(io.MultiReader(bytes.NewReader(body[:len(body)/2]), iotest.ErrReader(io.ErrUnexpectedEOF)))
	return res, nil
}

// droppingCaller is droppingTransport for an install's calls.
type droppingCaller struct {
	SlackCaller
	lost map[string]bool
}

func (d droppingCaller) Call(ctx context.Context, method string, query url.Values) (int, http.Header, []byte, error) {
	if !d.lost[method] {
		d.lost[method] = true
		return 0, nil, nil, io.ErrUnexpectedEOF
	}
	return d.SlackCaller.Call(ctx, method, query)
}

// TestDroppedConnectionsRepeatNoRow reads each kind that has a request loop
// of its own once over a sound network and once over one that drops the
// first request to every path: both reads write the same rows, each once.
func TestDroppedConnectionsRepeatNoRow(t *testing.T) {
	noBackoff(t)
	ctx := context.Background()
	rowsOf := func(sinks map[string]*rowSink, err error) (int, string, error) {
		n, names := 0, slices.Sorted(maps.Keys(sinks))
		var all strings.Builder
		for _, name := range names {
			n += len(sinks[name].rows)
			fmt.Fprintf(&all, "%s: %v\n", name, sinks[name].rows)
		}
		return n, all.String(), err
	}
	// each reads tables of a kind one at a time.
	each := func(k Kind, src Source, tables ...string) (int, string, error) {
		sinks := map[string]*rowSink{}
		for _, name := range tables {
			sinks[name] = &rowSink{}
			if _, err := k.Sync(ctx, src, Table{Name: name}, sinks[name]); err != nil {
				return 0, "", err
			}
		}
		return rowsOf(sinks, nil)
	}
	orders := newAmazonFake(t).orders // the same times in every read
	for _, kind := range []struct {
		name string
		// whole is a kind that passes an answer's rows on as they stream,
		// so a drop halfway fails the read.
		whole bool
		// read reads the kind's test account through wrap's clients.
		read func(t *testing.T, wrap func(*http.Client) *http.Client) (int, string, error)
	}{
		{name: "google", read: func(t *testing.T, wrap func(*http.Client) *http.Client) (int, string, error) {
			k := googleAt(t, &googleWorkspace{routes: googleRoutes(t, 90)})
			k.http = wrap(k.http)
			return each(k, googleSource(), "users", "files", "calendars")
		}},
		{name: "microsoft365", read: func(t *testing.T, wrap func(*http.Client) *http.Client) (int, string, error) {
			f := &m365Fake{}
			k := m365At(t, f)
			m365Tenant(f)
			k.http, k.files = wrap(k.http), wrap(k.files)
			docs := &googleDocs{}
			n, rows, err := rowsOf(m365Sync(t, k, m365Source(true), docs, "users", "groups", "group_members", "drives", "files"))
			return n, rows + fmt.Sprint(docs.puts), err
		}},
		{name: "powerbi", read: func(t *testing.T, wrap func(*http.Client) *http.Client) (int, string, error) {
			_, k := newPowerBIFake(t)
			k.http = wrap(k.http)
			w := &pbiRows{}
			_, err := k.Sync(ctx, powerbiSource(), powerbiDiscovered(t, k, "sales_ops__11111111.Orders"), w)
			return len(w.rows), fmt.Sprint(w.rows), err
		}},
		{name: "notion", read: func(t *testing.T, wrap func(*http.Client) *http.Client) (int, string, error) {
			k := notionAt(t, notionShared(t, []string{notionTestPage("pg_1", "Roadmap", "2026-01-06T10:00:00.000Z", notionWorkspace)}, nil,
				notionRoutes{"/v1/users": notionUsers(t)}))
			k.http = wrap(k.http)
			return each(k, Source{Secret: notionTestSecret}, "users", "pages")
		}},
		{name: "apollo", read: func(t *testing.T, wrap func(*http.Client) *http.Client) (int, string, error) {
			_, k := apolloTeamFake(t)
			k.http = wrap(k.http)
			tables, err := apolloSyncAll(t, k)
			n := 0
			for _, rows := range tables {
				n += len(rows)
			}
			return n, fmt.Sprint(tables), err
		}},
		{name: "slack's app", whole: true, read: func(t *testing.T, wrap func(*http.Client) *http.Client) (int, string, error) {
			a := newSlackAppTest(t, newSlackParityWorkspace().routes())
			if wrap(&http.Client{}).Transport != nil {
				a.src.SlackApp.Caller = droppingCaller{a.src.SlackApp.Caller, map[string]bool{}}
			}
			return rowsOf(a.read(t, []Table{{Name: "users"}, {Name: "channels"}}, noDocuments{}), nil)
		}},
		{name: "amazon_seller's documents", whole: true, read: func(t *testing.T, wrap func(*http.Client) *http.Client) (int, string, error) {
			amazonNoPace(t)
			f := newAmazonFake(t)
			f.orders = orders
			k := f.kind()
			k.files = wrap(k.files)
			return each(k, amazonTestSource(k, t, ""), "order_items")
		}},
		{name: "microsoft_ads' reports", read: func(t *testing.T, wrap func(*http.Client) *http.Client) (int, string, error) {
			day := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -5)
			files := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				z := zip.NewWriter(w)
				csv, _ := z.Create("campaign.csv")
				fmt.Fprintln(csv, "CampaignName,CampaignId,TimePeriod,AccountId,CurrencyCode,Spend,Impressions,Clicks,ConversionsQualified,AllConversionsQualified")
				fmt.Fprintf(csv, "Brand,400,%s,202,EUR,1.5,42,7,--,3\n", day.Format(time.DateOnly))
				_ = z.Close()
			}))
			t.Cleanup(files.Close)
			k, src := microsoftAdsAnswers(t, nil, nil, func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintf(w, `{"ReportRequestStatus":{"Status":"Success","ReportDownloadUrl":%q}}`, files.URL+"/report.zip?sig=x")
			})
			k.files = wrap(files.Client())
			sink := &rowSink{}
			c, err := k.client(src)
			if err != nil {
				return 0, "", err
			}
			err = c.read(ctx, day, day, sink.Write)
			return len(sink.rows), fmt.Sprint(sink.rows), err
		}},
	} {
		sound, want, err := kind.read(t, func(c *http.Client) *http.Client { return c })
		if err != nil || sound == 0 {
			t.Fatalf("%s: %d rows, %v", kind.name, sound, err)
		}
		for when, halfway := range map[string]bool{"before the answer": false, "halfway through the body": true} {
			if halfway && kind.whole {
				continue
			}
			t.Run(kind.name+" dropped "+when, func(t *testing.T) {
				n, got, err := kind.read(t, func(c *http.Client) *http.Client {
					dropping := *c
					dropping.Transport = &droppingTransport{next: cmp.Or[http.RoundTripper](c.Transport, http.DefaultTransport), halfway: halfway, lost: map[string]bool{}}
					return &dropping
				})
				if err != nil || got != want {
					t.Fatalf("%d rows, %v:\n%s\nwant %d:\n%s", n, err, got, sound, want)
				}
			})
		}
	}
}
