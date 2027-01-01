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
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/time/rate"
)

// klaviyoMembersServer answers groups lists or segments of pages pages of
// size members each, every page after latency, and counts the pages it is
// asked for at once.
type klaviyoMembersServer struct {
	groups, pages, size int
	latency             time.Duration
	gone                string // the path whose group was deleted
	url                 string
	now, most           atomic.Int64
}

func (s *klaviyoMembersServer) start(tb testing.TB) *klaviyoKind {
	tb.Helper()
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
	switch group, members := strings.CutSuffix(r.URL.Path, "/profiles"); {
	case r.URL.Path == s.gone:
		w.WriteHeader(http.StatusNotFound)
		return
	case members:
		n := s.now.Add(1)
		defer s.now.Add(-1)
		for most := s.most.Load(); n > most && !s.most.CompareAndSwap(most, n); most = s.most.Load() {
		}
		time.Sleep(s.latency)
		at, _ := strconv.Atoi(r.URL.Query().Get("page[cursor]"))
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

// TestKlaviyoMembersAtOnce: lists' and segments' members are read
// klaviyoGroupsAtOnce groups at once, never more, and every row is written.
func TestKlaviyoMembersAtOnce(t *testing.T) {
	klaviyoNoPace(t)
	for table, column := range map[string]string{"list_members": "list_id", "segment_members": "segment_id"} {
		t.Run(table, func(t *testing.T) {
			s := &klaviyoMembersServer{groups: 2*klaviyoGroupsAtOnce + 1, pages: 3, size: 2, latency: 20 * time.Millisecond}
			sink := &rowSink{}
			if _, err := s.start(t).Sync(context.Background(), s.source(), Table{Name: table}, sink); err != nil {
				t.Fatal(err)
			}
			if most := s.most.Load(); most != klaviyoGroupsAtOnce {
				t.Errorf("%d groups read at once, want %d", most, klaviyoGroupsAtOnce)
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

// TestKlaviyoMembersOfAGroupThatIsGone: a list deleted while the lists are
// read is skipped; a chosen segment that is gone fails the table in its own
// words, whatever the reads beside it ended with.
func TestKlaviyoMembersOfAGroupThatIsGone(t *testing.T) {
	klaviyoNoPace(t)
	read := func(table, gone string) ([]map[string]any, error) {
		s := &klaviyoMembersServer{groups: 5, pages: 3, size: 2, latency: 5 * time.Millisecond, gone: gone}
		sink := &rowSink{}
		_, err := s.start(t).Sync(context.Background(), s.source(), Table{Name: table}, sink)
		return sink.rows, err
	}
	rows, err := read("list_members", "/api/lists/G02/profiles")
	if err != nil || len(rows) != 4*3*2 || slices.ContainsFunc(rows, func(row map[string]any) bool { return row["list_id"] == "G02" }) {
		t.Errorf("%d rows, %v; want the other lists' 24", len(rows), err)
	}
	var refusal *RefusedError
	if _, err := read("segment_members", "/api/segments/G02/profiles"); !errors.As(err, &refusal) ||
		refusal.Message != "Klaviyo has no segment G02; choose segments this account has" {
		t.Errorf("err = %v", err)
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
