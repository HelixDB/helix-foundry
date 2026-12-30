package connector

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

// hanging is f's kind, whose queries time out after timeout, and in which
// the first times queries for order_attribution's January rows (Linear All)
// are never answered: within the body when within is "body", else at all.
func (f *fakeWhale) hanging(t *testing.T, times int32, within string, timeout time.Duration) *tripleWhaleKind {
	t.Helper()
	k := f.kind(t)
	k.http.Timeout = timeout
	left := new(atomic.Int32)
	left.Store(times)
	done := make(chan struct{})
	t.Cleanup(func() { close(done) }) // before the server's Close, which waits for its handlers
	f.before = func(w http.ResponseWriter, r whaleRequest) bool {
		if r.control() || r.report() != "Linear All" || r.Period.EndDate != "2026-01-31" || left.Add(-1) < 0 {
			return false
		}
		if within == "body" {
			_, _ = io.WriteString(w, `{"success":true,"data":[`)
			w.(http.Flusher).Flush()
		}
		<-done
		return true
	}
	return k
}

func (f *fakeWhale) asked() []whaleRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

func whaleThreeMonths() *fakeWhale {
	f := &fakeWhale{rows: map[string][]string{}}
	for _, day := range []string{"2025-11-05", "2025-12-05", "2026-01-05"} {
		f.rows[""] = append(f.rows[""], whaleSpend(day, "search", "a", "1"))
		f.rows["Linear All"] = append(f.rows["Linear All"], whaleTouch(day, "o1", "a", "1", "1"))
	}
	return f
}

// A query that times out once is sent again by itself: no window read before
// it is asked for twice, and no row is lost or doubled.
func TestTripleWhaleSlowQuery(t *testing.T) {
	for _, within := range []string{"headers", "body"} {
		t.Run(within, func(t *testing.T) {
			f := whaleThreeMonths()
			spend, attribution, err := f.hanging(t, 1, within, 500*time.Millisecond).testRead(whaleSource("2025-11-01"))
			if err != nil || len(spend) != 3 || len(attribution) != 3 {
				t.Fatalf("%d spend and %d attribution rows, want 3 of each: %v", len(spend), len(attribution), err)
			}
			// Three months of five reports, two queries each, and the one again.
			asked := f.asked()
			n := len(asked)
			if n != 31 || asked[n-1] != asked[n-2] {
				t.Fatalf("%d requests, want 31, the last one twice: %+v", n, asked)
			}
			for i, r := range asked[:n-1] {
				if slices.Contains(asked[:i], r) {
					t.Errorf("asked again for %+v", r)
				}
			}
		})
	}
}

func TestTripleWhaleTimeoutLimits(t *testing.T) {
	const unread = "Helix could not read Triple Whale's order_attribution report (Linear All) for 2026-01-31; Helix will retry"
	asked := func(f *fakeWhale) (n int) {
		for _, r := range f.asked() {
			if !r.control() && r.report() == "Linear All" {
				n++
			}
		}
		return n
	}
	t.Run("its queries outlast the shared client's 30 seconds", func(t *testing.T) {
		k := kindOf(t, NewCatalog(Endpoints{}, Guard{}, S3Options{}, EventsOptions{}), "triple_whale").(*tripleWhaleKind)
		if k.http.Timeout != 2*time.Minute || k.http.CheckRedirect == nil {
			t.Fatalf("timeout %v, redirects followed %v", k.http.Timeout, k.http.CheckRedirect == nil)
		}
	})
	t.Run("one that never answers is sent twice, and nothing is written", func(t *testing.T) {
		f := whaleThreeMonths()
		spend, attribution, err := f.hanging(t, 100, "headers", 200*time.Millisecond).testRead(whaleSource("2026-01-31"))
		var refusal *RefusedError
		if !errors.As(err, &refusal) || refusal.Message != unread || asked(f) != 2 || len(spend)+len(attribution) != 0 {
			t.Fatalf("asked %d times, %d rows, %v", asked(f), len(spend)+len(attribution), err)
		}
	})
	t.Run("a cancel during the wait to send it again is returned", func(t *testing.T) {
		f := whaleThreeMonths()
		k := f.hanging(t, 100, "headers", 200*time.Millisecond)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		retryBackoff = func(int, string) time.Duration { cancel(); return time.Hour }
		c := k.client(whaleSource(""), TripleWhaleSettings{})
		if _, err := c.query(ctx, "report", "2026-01-31", "2026-01-31", tripleWhaleReports[4].page(0)); !errors.Is(err, context.Canceled) || asked(f) != 1 {
			t.Fatalf("asked %d times, %v", asked(f), err)
		}
	})
	t.Run("the sync's own end sends nothing again", func(t *testing.T) {
		f := whaleThreeMonths()
		k := f.hanging(t, 100, "headers", time.Hour)
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		c := k.client(whaleSource(""), TripleWhaleSettings{})
		if _, err := c.query(ctx, "report", "2026-01-31", "2026-01-31", tripleWhaleReports[4].page(0)); !errors.Is(err, context.DeadlineExceeded) || asked(f) != 1 {
			t.Fatalf("asked %d times, %v", asked(f), err)
		}
	})
	t.Run("a waiting person gets the short timeout and no second try", func(t *testing.T) {
		saved := tripleWhaleInteractiveTimeout
		tripleWhaleInteractiveTimeout = 200 * time.Millisecond
		t.Cleanup(func() { tripleWhaleInteractiveTimeout = saved })
		f := whaleThreeMonths()
		k := f.hanging(t, 100, "headers", 5*time.Second)
		var refusal *RefusedError
		c := k.client(whaleSource(""), TripleWhaleSettings{})
		began := time.Now()
		_, err := c.query(Interactive(context.Background()), "report", "2026-01-31", "2026-01-31", tripleWhaleReports[4].page(0))
		if !errors.As(err, &refusal) || asked(f) != 1 || time.Since(began) >= 5*time.Second || k.http.Timeout != 5*time.Second {
			t.Fatalf("asked %d times in %v, %v", asked(f), time.Since(began), err)
		}
	})
}
