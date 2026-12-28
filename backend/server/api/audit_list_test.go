package api

import (
	"context"
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

// auditListStore answers every read of the log with page, or err, and
// keeps the queries it was asked.
type auditListStore struct {
	foundrystore.Unimplemented
	queries []audit.Query
	page    audit.Page
	err     error
}

func (s *auditListStore) ListFoundryAuditEvents(_ context.Context, q audit.Query) (audit.Page, error) {
	s.queries = append(s.queries, q)
	return s.page, s.err
}

// auditListService is a Service over a fresh auditListStore, selling the
// test catalog through plans (nil: a deployment that sells none).
func auditListService(plans ports.Plans) (*Service, *auditListStore) {
	store := &auditListStore{}
	return &Service{deps: &runtimeDeps{DB: store, Plans: plans, Catalog: testCatalog()}}, store
}

// auditNow is the tests' now.
var auditNow = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

// auditFilters is a request setting every filter.
func auditFilters() *foundryv1.ListFoundryAuditEventsRequest {
	return &foundryv1.ListFoundryAuditEventsRequest{
		WorkspaceId:   "ws-1",
		ActorKind:     auditActorKinds.proto(audit.ActorKindUser),
		ActorId:       "user-1",
		Source:        auditSources.proto(audit.SourceApp),
		Area:          auditAreas.proto(audit.AreaAccess),
		Action:        auditActions.proto(audit.ActionTeamCreated),
		ResourceType:  auditResourceTypes.proto(audit.ResourceTypeTeam),
		ResourceId:    "team-1",
		StartTime:     timestamppb.New(auditNow.Add(-48 * time.Hour)),
		EndTime:       timestamppb.New(auditNow.Add(-time.Hour)),
		Query:         "  sched  ",
		QueryActorIds: []string{"user-2", "key-1", "user-2"},
	}
}

// Every filter of the request reaches the query: enums by name, dates as
// id bounds, the text trimmed and expanded to the actions and workers it
// names, the site's actor ids sorted and once each.
func TestAuditQueryOfMapsEveryFilter(t *testing.T) {
	q, _, err := auditQueryOf(auditFilters(), auditList)
	if err != nil {
		t.Fatal(err)
	}
	want := audit.Query{
		WorkspaceID: "ws-1", ActorKind: audit.ActorKindUser, ActorID: "user-1", Source: audit.SourceApp,
		Area: audit.AreaAccess, Action: audit.ActionTeamCreated, ResourceType: audit.ResourceTypeTeam, ResourceID: "team-1",
		Floor: id.Floor(auditNow.Add(-48 * time.Hour)), Ceil: id.Floor(auditNow.Add(-time.Hour)),
		Text: "sched", TextActions: audit.MatchActions("sched"), TextActorIDs: []string{"key-1", "user-2", "scheduler"},
		Limit: auditListPageSize, Window: audit.DefaultWindow,
	}
	if q.WorkspaceID != want.WorkspaceID || q.ActorKind != want.ActorKind || q.ActorID != want.ActorID || q.Source != want.Source ||
		q.Area != want.Area || q.Action != want.Action || q.ResourceType != want.ResourceType || q.ResourceID != want.ResourceID ||
		q.Floor != want.Floor || q.Ceil != want.Ceil || q.Text != want.Text || !slices.Equal(q.TextActions, want.TextActions) ||
		!slices.Equal(q.TextActorIDs, want.TextActorIDs) || q.Limit != want.Limit || q.Window != want.Window || q.Before != "" {
		t.Fatalf("got  %+v\nwant %+v", q, want)
	}

	// No filter is every event, a page at a time.
	q, _, err = auditQueryOf(&foundryv1.ListFoundryAuditEventsRequest{WorkspaceId: "ws-1"}, auditList)
	if err != nil {
		t.Fatal(err)
	}
	if q.ActorKind != audit.ActorKindUnspecified || q.Floor != "" || q.Ceil != "" || q.Text != "" || q.TextActions != nil || q.TextActorIDs != nil {
		t.Fatalf("%+v", q)
	}

	// Text alone matches actions by their words.
	q, _, err = auditQueryOf(&foundryv1.ListFoundryAuditEventsRequest{WorkspaceId: "ws-1", Query: "created a team"}, auditList)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(q.TextActions, audit.ActionTeamCreated) || len(q.TextActorIDs) != 0 {
		t.Fatalf("%+v", q)
	}
}

// The site's resolved actors come first: matched workers take only the
// room 50 ids leave.
func TestAuditQueryOfWorkersFillRoomLeft(t *testing.T) {
	ids := make([]string, audit.MaxTextActorIDs)
	for i := range ids {
		ids[i] = "user-" + strings.Repeat("x", i+1)
	}
	q, _, err := auditQueryOf(&foundryv1.ListFoundryAuditEventsRequest{WorkspaceId: "ws-1", Query: "scheduler", QueryActorIds: ids}, auditList)
	if err != nil {
		t.Fatal(err)
	}
	if len(q.TextActorIDs) != audit.MaxTextActorIDs || slices.Contains(q.TextActorIDs, "scheduler") {
		t.Fatalf("%v", q.TextActorIDs)
	}
	// A worker the site already sent is there once.
	q, _, err = auditQueryOf(&foundryv1.ListFoundryAuditEventsRequest{WorkspaceId: "ws-1", Query: "scheduler",
		QueryActorIds: []string{"scheduler"}}, auditList)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(q.TextActorIDs, []string{"scheduler"}) {
		t.Fatalf("%v", q.TextActorIDs)
	}
}

// A list reads 50 a page unless asked for fewer, at most 100; an export
// 1,000, at most 1,000; a negative size is refused.
func TestAuditPageSize(t *testing.T) {
	for _, c := range []struct {
		listing    auditListing
		size, want int
	}{
		{auditList, 0, 50}, {auditList, 20, 20}, {auditList, 100, 100}, {auditList, 101, 100}, {auditList, 5000, 100},
		{auditExport, 0, 1000}, {auditExport, 20, 20}, {auditExport, 1000, 1000}, {auditExport, 5000, 1000},
	} {
		q, _, err := auditQueryOf(&foundryv1.ListFoundryAuditEventsRequest{WorkspaceId: "ws-1", PageSize: int32(c.size)}, c.listing)
		if err != nil || q.Limit != c.want {
			t.Errorf("listing %d, size %d: limit %d, %v; want %d", c.listing, c.size, q.Limit, err, c.want)
		}
	}
	for _, listing := range []auditListing{auditList, auditExport} {
		if _, _, err := auditQueryOf(&foundryv1.ListFoundryAuditEventsRequest{WorkspaceId: "ws-1", PageSize: -1}, listing); status.Code(err) != codes.InvalidArgument {
			t.Errorf("listing %d: %v", listing, err)
		}
	}
	defer func() {
		if recover() == nil {
			t.Fatal("a listing outside the set reads")
		}
	}()
	_, _, _ = auditQueryOf(&foundryv1.ListFoundryAuditEventsRequest{WorkspaceId: "ws-1"}, auditListing(0))
}

// A request the log can't read is INVALID_ARGUMENT, before anything is
// read.
func TestAuditQueryOfRefuses(t *testing.T) {
	cases := map[string]func(r *foundryv1.ListFoundryAuditEventsRequest){
		"no workspace":                   func(r *foundryv1.ListFoundryAuditEventsRequest) { r.WorkspaceId = "" },
		"an actor id without its kind":   func(r *foundryv1.ListFoundryAuditEventsRequest) { r.ActorKind = 0 },
		"a resource id without its type": func(r *foundryv1.ListFoundryAuditEventsRequest) { r.ResourceType = 0 },
		"an unknown actor kind":          func(r *foundryv1.ListFoundryAuditEventsRequest) { r.ActorKind = 99 },
		"an unknown source":              func(r *foundryv1.ListFoundryAuditEventsRequest) { r.Source = 99 },
		"an unknown area":                func(r *foundryv1.ListFoundryAuditEventsRequest) { r.Area = 99 },
		"an unknown action":              func(r *foundryv1.ListFoundryAuditEventsRequest) { r.Action = 9999 },
		"an unknown resource type":       func(r *foundryv1.ListFoundryAuditEventsRequest) { r.ResourceType = 99 },
		"start at end":                   func(r *foundryv1.ListFoundryAuditEventsRequest) { r.StartTime = r.EndTime },
		"start after end": func(r *foundryv1.ListFoundryAuditEventsRequest) {
			r.StartTime, r.EndTime = r.EndTime, r.StartTime
		},
		"start and end in one millisecond": func(r *foundryv1.ListFoundryAuditEventsRequest) {
			r.StartTime, r.EndTime = timestamppb.New(auditNow), timestamppb.New(auditNow.Add(time.Microsecond))
		},
		"an invalid start": func(r *foundryv1.ListFoundryAuditEventsRequest) {
			r.StartTime = &timestamppb.Timestamp{Seconds: 1, Nanos: -1}
		},
		"an invalid end": func(r *foundryv1.ListFoundryAuditEventsRequest) {
			r.EndTime = &timestamppb.Timestamp{Seconds: 1, Nanos: 2e9}
		},
		"one character of text":  func(r *foundryv1.ListFoundryAuditEventsRequest) { r.Query = " é " },
		"101 characters of text": func(r *foundryv1.ListFoundryAuditEventsRequest) { r.Query = strings.Repeat("é", 101) },
		"actor ids without text": func(r *foundryv1.ListFoundryAuditEventsRequest) { r.Query = "   " },
		"51 actor ids": func(r *foundryv1.ListFoundryAuditEventsRequest) {
			r.QueryActorIds = make([]string, audit.MaxTextActorIDs+1)
			for i := range r.QueryActorIds {
				r.QueryActorIds[i] = "user"
			}
		},
		"an empty actor id":         func(r *foundryv1.ListFoundryAuditEventsRequest) { r.QueryActorIds = []string{"user-2", ""} },
		"a token that isn't base64": func(r *foundryv1.ListFoundryAuditEventsRequest) { r.PageToken = "%%%" },
		"a token that isn't JSON": func(r *foundryv1.ListFoundryAuditEventsRequest) {
			r.PageToken = base64.RawURLEncoding.EncodeToString([]byte("next"))
		},
		"a token of another layout": func(r *foundryv1.ListFoundryAuditEventsRequest) {
			r.PageToken = rawAuditToken(`{"v":2,"before":"` + id.Floor(auditNow) + `","f":"` + filterHex(r) + `"}`)
		},
		"a token below no ULID": func(r *foundryv1.ListFoundryAuditEventsRequest) {
			r.PageToken = rawAuditToken(`{"v":1,"before":"next","f":"` + filterHex(r) + `"}`)
		},
		"a token whose filter isn't hex": func(r *foundryv1.ListFoundryAuditEventsRequest) {
			r.PageToken = rawAuditToken(`{"v":1,"before":"` + id.Floor(auditNow) + `","f":"zz"}`)
		},
		"a token with a short filter": func(r *foundryv1.ListFoundryAuditEventsRequest) {
			r.PageToken = rawAuditToken(`{"v":1,"before":"` + id.Floor(auditNow) + `","f":"` + filterHex(r)[:14] + `"}`)
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			req := auditFilters()
			change(req)
			for _, listing := range []auditListing{auditList, auditExport} {
				s, store := auditListService(&stubFoundryPlans{status: held("pro")})
				if _, err := s.auditPage(context.Background(), req, listing, auditNow); status.Code(err) != codes.InvalidArgument {
					t.Fatalf("listing %d: %v", listing, err)
				}
				if len(store.queries) != 0 {
					t.Fatal("a refused request read the log")
				}
			}
		})
	}
}

// rawAuditToken is a page token holding js.
func rawAuditToken(js string) string { return base64.RawURLEncoding.EncodeToString([]byte(js)) }

// filterHex is the filter hash of r as a token carries it.
func filterHex(r *foundryv1.ListFoundryAuditEventsRequest) string {
	r = proto.Clone(r).(*foundryv1.ListFoundryAuditEventsRequest)
	r.PageToken = ""
	_, filter, err := auditQueryOf(r, auditList)
	if err != nil {
		panic(err)
	}
	token, err := base64.RawURLEncoding.DecodeString(encodeAuditPageToken(id.Floor(auditNow), filter))
	if err != nil {
		panic(err)
	}
	_, f, _ := strings.Cut(string(token), `"f":"`)
	return strings.TrimSuffix(f, `"}`)
}

// A full page's token reads the next page below its last event, with the
// same filter however it is written; a token is refused with another
// filter, and a page that stopped at its window says how far it searched.
func TestAuditPageToken(t *testing.T) {
	s, store := auditListService(&stubFoundryPlans{status: held("pro")})
	next := id.Floor(auditNow.Add(-3 * time.Hour))
	store.page = audit.Page{Events: []audit.Event{{ID: id.Floor(auditNow.Add(-2 * time.Hour)), Action: audit.ActionTeamCreated,
		Actor: audit.User{ID: "user-1", Source: audit.UserApp}, Resource: audit.Resource{Type: audit.ResourceTypeTeam, ID: "team-1"}}},
		Next: next}
	ctx := context.Background()
	resp, err := s.auditPage(ctx, auditFilters(), auditList, auditNow)
	if err != nil {
		t.Fatal(err)
	}
	if resp.GetNextPageToken() == "" || resp.GetScannedTo() != nil || len(resp.GetEvents()) != 1 {
		t.Fatalf("%v", resp)
	}

	// The same filter, its actor ids in another order, its text spaced
	// otherwise, and another page size: the token's next page.
	same := auditFilters()
	same.QueryActorIds, same.Query, same.PageSize, same.PageToken = []string{"key-1", "user-2"}, "sched", 10, resp.GetNextPageToken()
	if _, err := s.auditPage(ctx, same, auditList, auditNow); err != nil {
		t.Fatal(err)
	}
	if got := store.queries[len(store.queries)-1]; got.Before != next || got.Limit != 10 {
		t.Fatalf("%+v", got)
	}
	// An export of the same filter goes on from a list's token: the
	// token keeps the filter, not the listing.
	if _, err := s.auditPage(ctx, same, auditExport, auditNow); err != nil {
		t.Fatal(err)
	}

	// Each filter changed refuses the token.
	for name, change := range map[string]func(r *foundryv1.ListFoundryAuditEventsRequest){
		"actor kind": func(r *foundryv1.ListFoundryAuditEventsRequest) {
			r.ActorKind = auditActorKinds.proto(audit.ActorKindAgentKey)
		},
		"actor":  func(r *foundryv1.ListFoundryAuditEventsRequest) { r.ActorId = "user-9" },
		"source": func(r *foundryv1.ListFoundryAuditEventsRequest) { r.Source = auditSources.proto(audit.SourceMCP) },
		"area":   func(r *foundryv1.ListFoundryAuditEventsRequest) { r.Area = auditAreas.proto(audit.AreaSlack) },
		"action": func(r *foundryv1.ListFoundryAuditEventsRequest) {
			r.Action = auditActions.proto(audit.ActionTeamDeleted)
		},
		"resource type": func(r *foundryv1.ListFoundryAuditEventsRequest) {
			r.ResourceType = auditResourceTypes.proto(audit.ResourceTypeMember)
		},
		"resource":  func(r *foundryv1.ListFoundryAuditEventsRequest) { r.ResourceId = "team-2" },
		"start":     func(r *foundryv1.ListFoundryAuditEventsRequest) { r.StartTime = nil },
		"end":       func(r *foundryv1.ListFoundryAuditEventsRequest) { r.EndTime = timestamppb.New(auditNow) },
		"text":      func(r *foundryv1.ListFoundryAuditEventsRequest) { r.Query = "scheduled" },
		"actor ids": func(r *foundryv1.ListFoundryAuditEventsRequest) { r.QueryActorIds = []string{"key-1"} },
	} {
		other := auditFilters()
		change(other)
		other.PageToken = resp.GetNextPageToken()
		if _, err := s.auditPage(ctx, other, auditList, auditNow); status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s changed: %v", name, err)
		}
	}

	// A page that stopped at its window: how far it searched, and a token
	// that searches on from there.
	store.page = audit.Page{Next: next, ScannedTo: next}
	resp, err = s.auditPage(ctx, auditFilters(), auditList, auditNow)
	if err != nil {
		t.Fatal(err)
	}
	if !resp.GetScannedTo().AsTime().Equal(audit.Time(next)) || resp.GetNextPageToken() == "" || len(resp.GetEvents()) != 0 {
		t.Fatalf("%v", resp)
	}
	// The last page has no token.
	store.page = audit.Page{}
	if resp, err = s.auditPage(ctx, auditFilters(), auditList, auditNow); err != nil || resp.GetNextPageToken() != "" || resp.GetEvents() == nil {
		t.Fatalf("%v, %v", resp, err)
	}
}

// Free reads the last 30 days, on every page, and says so; its export is
// refused. Pro, and a deployment that sells no plan, read everything. A
// plan that can't be read refuses the read.
func TestAuditPlanGate(t *testing.T) {
	ctx := context.Background()
	history := auditNow.Add(-auditFreeHistory)
	t.Run("Free is clamped to 30 days", func(t *testing.T) {
		s, store := auditListService(&stubFoundryPlans{})
		store.page = audit.Page{Next: id.Floor(history.Add(time.Hour))}
		req := auditFilters()
		req.StartTime, req.EndTime = timestamppb.New(auditNow.Add(-60*24*time.Hour)), nil
		resp, err := s.auditPage(ctx, req, auditList, auditNow)
		if err != nil {
			t.Fatal(err)
		}
		if !resp.GetHistoryStartsAt().AsTime().Equal(history) || store.queries[0].Floor != id.Floor(history) {
			t.Fatalf("%v, %+v", resp, store.queries[0])
		}
		// Its next page is clamped again.
		req.PageToken = resp.GetNextPageToken()
		if _, err := s.auditPage(ctx, req, auditList, auditNow.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		if store.queries[1].Floor != id.Floor(history.Add(time.Hour)) || store.queries[1].Before == "" {
			t.Fatalf("%+v", store.queries[1])
		}
		// A later start stays the request's.
		req.PageToken, req.StartTime = "", timestamppb.New(auditNow.Add(-5*24*time.Hour))
		if _, err := s.auditPage(ctx, req, auditList, auditNow); err != nil {
			t.Fatal(err)
		}
		if store.queries[2].Floor != id.Floor(auditNow.Add(-5*24*time.Hour)) {
			t.Fatalf("%+v", store.queries[2])
		}
	})
	t.Run("Free asking only before its history reads nothing", func(t *testing.T) {
		s, store := auditListService(&stubFoundryPlans{})
		req := auditFilters()
		req.StartTime, req.EndTime = timestamppb.New(auditNow.Add(-60*24*time.Hour)), timestamppb.New(auditNow.Add(-40*24*time.Hour))
		resp, err := s.auditPage(ctx, req, auditList, auditNow)
		if err != nil || len(store.queries) != 0 || len(resp.GetEvents()) != 0 || resp.GetNextPageToken() != "" ||
			!resp.GetHistoryStartsAt().AsTime().Equal(history) {
			t.Fatalf("%v, %v, %d reads", resp, err, len(store.queries))
		}
	})
	t.Run("Free export is refused", func(t *testing.T) {
		s, store := auditListService(&stubFoundryPlans{})
		_, err := s.ExportFoundryAuditEvents(ctx, auditFilters())
		if status.Code(err) != codes.FailedPrecondition || reason(err) != "FOUNDRY_PRO_REQUIRED" || len(store.queries) != 0 {
			t.Fatalf("%v, %d reads", err, len(store.queries))
		}
	})
	for name, plans := range map[string]ports.Plans{"Pro": &stubFoundryPlans{status: held("pro")}, "Max": &stubFoundryPlans{status: held("max")}, "no plans sold": nil} {
		t.Run(name+" reads everything", func(t *testing.T) {
			s, store := auditListService(plans)
			req := &foundryv1.ListFoundryAuditEventsRequest{WorkspaceId: "ws-1"}
			resp, err := s.auditPage(ctx, req, auditList, auditNow)
			if err != nil || resp.GetHistoryStartsAt() != nil || store.queries[0].Floor != "" || store.queries[0].Ceil != "" {
				t.Fatalf("%v, %v, %+v", resp, err, store.queries)
			}
			// Its export reads up to a minute ago.
			if _, err := s.auditPage(ctx, req, auditExport, auditNow); err != nil {
				t.Fatal(err)
			}
			if q := store.queries[1]; q.Floor != "" || q.Ceil != id.Floor(auditNow.Add(-auditExportLag)) || q.Limit != auditExportPageSize {
				t.Fatalf("%+v", q)
			}
		})
	}
	t.Run("a plan that can't be read", func(t *testing.T) {
		for _, listing := range []auditListing{auditList, auditExport} {
			s, store := auditListService(&stubFoundryPlans{err: errors.New("autumn is down")})
			if _, err := s.auditPage(ctx, auditFilters(), listing, auditNow); status.Code(err) != codes.Unavailable || len(store.queries) != 0 {
				t.Fatalf("listing %d: %v, %d reads", listing, err, len(store.queries))
			}
		}
	})
}

// An export never reads the last minute: an earlier end stays the
// request's, a later one is clamped, and a range inside the last minute
// reads nothing.
func TestAuditExportLag(t *testing.T) {
	ctx := context.Background()
	lag := id.Floor(auditNow.Add(-auditExportLag))
	for _, c := range []struct {
		name       string
		start, end time.Time
		ceil       string
		reads      bool
	}{
		{"an earlier end", time.Time{}, auditNow.Add(-time.Hour), id.Floor(auditNow.Add(-time.Hour)), true},
		{"a later end", time.Time{}, auditNow.Add(time.Hour), lag, true},
		{"the last minute", auditNow.Add(-30 * time.Second), auditNow.Add(time.Hour), "", false},
	} {
		s, store := auditListService(&stubFoundryPlans{status: held("pro")})
		req := &foundryv1.ListFoundryAuditEventsRequest{WorkspaceId: "ws-1", EndTime: timestamppb.New(c.end)}
		if !c.start.IsZero() {
			req.StartTime = timestamppb.New(c.start)
		}
		resp, err := s.auditPage(ctx, req, auditExport, auditNow)
		if err != nil || (len(store.queries) == 1) != c.reads {
			t.Fatalf("%s: %v, %v, %d reads", c.name, resp, err, len(store.queries))
		}
		if c.reads && store.queries[0].Ceil != c.ceil {
			t.Fatalf("%s: %+v", c.name, store.queries[0])
		}
	}
}

// The RPCs read at the time they're called.
func TestAuditRPCsReadNow(t *testing.T) {
	ctx := context.Background()
	s, store := auditListService(&stubFoundryPlans{})
	before := time.Now()
	resp, err := s.ListFoundryAuditEvents(ctx, &foundryv1.ListFoundryAuditEventsRequest{WorkspaceId: "ws-1"})
	if err != nil {
		t.Fatal(err)
	}
	if start := resp.GetHistoryStartsAt().AsTime(); start.Before(before.Add(-auditFreeHistory)) || start.After(time.Now().Add(-auditFreeHistory)) {
		t.Fatalf("history starts at %v", start)
	}
	if len(store.queries) != 1 {
		t.Fatalf("the list read %d times", len(store.queries))
	}
	s, store = auditListService(&stubFoundryPlans{status: held("pro")})
	if _, err := s.ExportFoundryAuditEvents(ctx, &foundryv1.ListFoundryAuditEventsRequest{WorkspaceId: "ws-1"}); err != nil {
		t.Fatal(err)
	}
	if ceil := audit.Time(store.queries[0].Ceil); ceil.Before(before.Add(-auditExportLag).Truncate(time.Millisecond)) ||
		ceil.After(time.Now().Add(-auditExportLag)) {
		t.Fatalf("export ends at %v", ceil)
	}
}

// A store that fails is INTERNAL.
func TestAuditListStoreFailure(t *testing.T) {
	s, store := auditListService(nil)
	store.err = errors.New("the table is gone")
	if _, err := s.ListFoundryAuditEvents(context.Background(), &foundryv1.ListFoundryAuditEventsRequest{WorkspaceId: "ws-1"}); status.Code(err) != codes.Internal {
		t.Fatal(err)
	}
}

// Each actor shows its kind, id, source, the person it acted for and its
// run; an action or worker this release doesn't know shows as
// UNSPECIFIED; the details and the id's time come through.
func TestAuditEventToProto(t *testing.T) {
	at := time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)
	base := audit.Event{WorkspaceID: "ws-1", ID: id.Floor(at), Action: audit.ActionTeamCreated,
		Resource: audit.Resource{Type: audit.ResourceTypeTeam, ID: "team-1", Name: "Ops"}, OntologyID: "ont-1",
		Details: audit.Details{Fields: map[string]string{"count": "3"}, Changed: []string{"name"}, Count: 3, IDs: []string{"a", "b"}}}
	for _, c := range []struct {
		actor audit.Actor
		want  *foundryv1.FoundryAuditActor
	}{
		{audit.User{ID: "user-1", Source: audit.UserFounder},
			&foundryv1.FoundryAuditActor{Kind: auditActorKinds.proto(audit.ActorKindUser), Id: "user-1", Source: auditSources.proto(audit.SourceFounder)}},
		{audit.AgentKey{ID: "key-1", Source: audit.KeyAPI},
			&foundryv1.FoundryAuditActor{Kind: auditActorKinds.proto(audit.ActorKindAgentKey), Id: "key-1", Source: auditSources.proto(audit.SourceAPI)}},
		{audit.Automation{ID: "auto-1", RunID: "run-1", OwnerUserID: "user-1"},
			&foundryv1.FoundryAuditActor{Kind: auditActorKinds.proto(audit.ActorKindAutomation), Id: "auto-1",
				Source: auditSources.proto(audit.SourceAutomation), OnBehalfOfUserId: "user-1", AutomationRunId: "run-1"}},
		{audit.System{Worker: audit.WorkerGraph, OnBehalfOf: "user-2"},
			&foundryv1.FoundryAuditActor{Kind: auditActorKinds.proto(audit.ActorKindSystem), Id: "graph",
				Source: auditSources.proto(audit.SourceWorker), OnBehalfOfUserId: "user-2"}},
		{audit.System{Worker: audit.WorkerScheduler},
			&foundryv1.FoundryAuditActor{Kind: auditActorKinds.proto(audit.ActorKindSystem), Id: "scheduler", Source: auditSources.proto(audit.SourceWorker)}},
		{audit.System{}, // a newer release's worker
			&foundryv1.FoundryAuditActor{Kind: auditActorKinds.proto(audit.ActorKindSystem), Source: auditSources.proto(audit.SourceWorker)}},
	} {
		ev := base
		ev.Actor = c.actor
		got := auditEventToProto(ev)
		if !proto.Equal(got.GetActor(), c.want) {
			t.Errorf("%T: %v, want %v", c.actor, got.GetActor(), c.want)
		}
	}

	ev := base
	ev.Actor = audit.User{ID: "user-1", Source: audit.UserApp}
	want := &foundryv1.FoundryAuditEvent{
		Id: base.ID, Time: timestamppb.New(at), Action: auditActions.proto(audit.ActionTeamCreated), Area: auditAreas.proto(audit.AreaAccess),
		Actor:    &foundryv1.FoundryAuditActor{Kind: auditActorKinds.proto(audit.ActorKindUser), Id: "user-1", Source: auditSources.proto(audit.SourceApp)},
		Resource: &foundryv1.FoundryAuditResource{Type: auditResourceTypes.proto(audit.ResourceTypeTeam), Id: "team-1", Name: "Ops", OntologyId: "ont-1"},
		Fields:   map[string]string{"count": "3"}, Changed: []string{"name"}, Count: 3, Ids: []string{"a", "b"},
	}
	if got := auditEventToProto(ev); !proto.Equal(got, want) {
		t.Fatalf("%v\nwant %v", got, want)
	}

	// An action and resource type of a newer release.
	ev.Action, ev.Resource.Type = audit.ActionUnspecified, audit.ResourceTypeUnspecified
	got := auditEventToProto(ev)
	if got.GetAction() != 0 || got.GetArea() != 0 || got.GetResource().GetType() != 0 || got.GetResource().GetId() != "team-1" {
		t.Fatalf("%v", got)
	}
}
