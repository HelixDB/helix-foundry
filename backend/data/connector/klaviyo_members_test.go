package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/time/rate"
)

// klaviyoMembersServer answers groups lists or segments of pages pages of
// size members each, every page after latency, and counts the pages it is
// asked for at once. Until together are, it holds them back.
type klaviyoMembersServer struct {
	groups, pages, size int
	together            int64
	latency             time.Duration
	gone                string // the path whose group is gone, from gonePage on
	gonePage            int
	url                 string
	now, most           atomic.Int64
	met                 chan struct{}
	meet                sync.Once
}

func (s *klaviyoMembersServer) start(tb testing.TB) *klaviyoKind {
	tb.Helper()
	if s.met = make(chan struct{}); s.together == 0 {
		close(s.met)
	}
	server := httptest.NewServer(s)
	tb.Cleanup(server.Close)
	s.url = server.URL
	k, err := NewCatalog(Endpoints{Klaviyo: s.url}, Guard{AllowPrivate: true}, S3Options{}, EventsOptions{}).Kind("klaviyo")
	if err != nil {
		tb.Fatal(err)
	}
	return k.(*klaviyoKind)
}

func (s *klaviyoMembersServer) ids() []string {
	ids := make([]string, s.groups)
	for i := range ids {
		ids[i] = fmt.Sprintf("G%02d", i)
	}
	return ids
}

func (s *klaviyoMembersServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	page := klaviyoPage{Data: []klaviyoResource{}}
	at, _ := strconv.Atoi(r.URL.Query().Get("page[cursor]"))
	switch group, members := strings.CutSuffix(r.URL.Path, "/profiles"); {
	case r.URL.Path == s.gone && at >= s.gonePage:
		w.WriteHeader(http.StatusNotFound)
		return
	case members:
		n := s.now.Add(1)
		defer s.now.Add(-1)
		for most := s.most.Load(); n > most && !s.most.CompareAndSwap(most, n); most = s.most.Load() {
		}
		if s.together > 0 && n >= s.together {
			// One too many has this long to show.
			s.meet.Do(func() { time.AfterFunc(200*time.Millisecond, func() { close(s.met) }) })
		}
		select {
		case <-s.met:
		case <-r.Context().Done(): // the read gave up waiting
			return
		}
		time.Sleep(s.latency)
		for i := range s.size {
			page.Data = append(page.Data, klaviyoResource{Type: "profile", ID: fmt.Sprintf("P%d", at*s.size+i),
				Attributes: map[string]any{"joined_group_at": "2026-01-01T00:00:00+00:00"}})
		}
		if at+1 < s.pages {
			page.Links.Next = fmt.Sprintf("%s%s/profiles?page[cursor]=%d", s.url, group, at+1)
		}
	default:
		for _, id := range s.ids() {
			page.Data = append(page.Data, klaviyoResource{Type: "list", ID: id, Attributes: map[string]any{"name": id}})
		}
	}
	_, _ = w.Write(encodeJSON(page))
}

func (s *klaviyoMembersServer) source() Source {
	settings, _ := json.Marshal(KlaviyoSettings{SegmentIDs: s.ids()})
	return klaviyoSource(string(settings))
}

// TestKlaviyoMembersAtOnce: the members of eight lists or segments are read
// at once, never of more, and every row is written. The server answers no
// page before eight are asked for, so a read of fewer at once runs out of
// time.
func TestKlaviyoMembersAtOnce(t *testing.T) {
	klaviyoNoPace(t)
	for table, column := range map[string]string{"list_members": "list_id", "segment_members": "segment_id"} {
		t.Run(table, func(t *testing.T) {
			s := &klaviyoMembersServer{groups: 17, pages: 3, size: 2, latency: 5 * time.Millisecond, together: 8}
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			sink := &rowSink{}
			if _, err := s.start(t).Sync(ctx, s.source(), Table{Name: table}, sink); err != nil {
				t.Fatalf("%d at once: %v", s.most.Load(), err)
			}
			if most := s.most.Load(); most != 8 {
				t.Errorf("%d groups read at once, want 8", most)
			}
			var want []string
			for _, id := range s.ids() {
				for i := range s.pages * s.size {
					want = append(want, fmt.Sprintf("%s/P%d", id, i))
				}
			}
			got := klaviyoIDsOf(sink.rows, column, "profile_id")
			slices.Sort(got)
			if slices.Sort(want); !slices.Equal(got, want) {
				t.Errorf("rows = %v, want %v", got, want)
			}
		})
	}
}

// TestKlaviyoMembersOfAGroupThatIsGone: a list or segment that is gone, at
// its first page or a later one, fails its table, whatever is read beside
// it: the members of the pages before would pass for all of them.
func TestKlaviyoMembersOfAGroupThatIsGone(t *testing.T) {
	klaviyoNoPace(t)
	for table, c := range map[string]struct{ path, why string }{
		"list_members":    {"/api/lists/G02/profiles", "Klaviyo has nothing at /api/lists/G02/profiles"},
		"segment_members": {"/api/segments/G02/profiles", "Klaviyo has no segment G02; choose segments this account has"},
	} {
		for page := range 2 {
			s := &klaviyoMembersServer{groups: 5, pages: 3, size: 2, latency: 5 * time.Millisecond, gone: c.path, gonePage: page}
			_, err := s.start(t).Sync(t.Context(), s.source(), Table{Name: table}, &rowSink{})
			var refusal *RefusedError
			if !errors.As(err, &refusal) || refusal.Message != c.why {
				t.Errorf("%s, page %d: err = %v, want %q", table, page, err, c.why)
			}
		}
	}
}

// BenchmarkKlaviyoSegmentMembers reads 24 segments of 5 full pages at a
// tenth of Klaviyo's time: 59 ms a page for 590, at ten times the pace.
func BenchmarkKlaviyoSegmentMembers(b *testing.B) {
	saved := klaviyoPaces
	b.Cleanup(func() { klaviyoPaces = saved })
	klaviyoPaces[klaviyoObjectCalls] *= 10
	klaviyoPaces[klaviyoAccountCalls] = rate.Inf
	s := &klaviyoMembersServer{groups: 24, pages: 5, size: 100, latency: 59 * time.Millisecond}
	k, src := s.start(b), s.source()
	for b.Loop() {
		sink := &rowSink{}
		if _, err := k.Sync(context.Background(), src, Table{Name: "segment_members"}, sink); err != nil || len(sink.rows) != 24*5*100 {
			b.Fatalf("%d rows, %v", len(sink.rows), err)
		}
	}
	b.ReportMetric(float64(b.N*24*5*100)/b.Elapsed().Seconds(), "rows/s")
}
