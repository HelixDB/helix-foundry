package api

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/oklog/ulid/v2"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

// The audit log's reads: page sizes, the free-text bounds, how far back a
// plan that limits history reads, and how close to now an export reads.
const (
	auditListPageSize    = 50
	auditListMaxPageSize = 100
	auditExportPageSize  = audit.MaxLimit
	auditQueryMinRunes   = 2
	auditQueryMaxRunes   = 100
	// auditFreeHistory is how far back a workspace on a plan no one sold
	// (Free) reads its log. Its rows are kept for the full retention, so an
	// upgrade shows them all.
	auditFreeHistory = 30 * 24 * time.Hour
	// auditExportLag keeps an export behind now, so an event whose
	// transaction commits late (its id is minted before the commit) is in
	// the next export rather than missing from this one.
	auditExportLag = time.Minute
	// auditPageTokenVersion is the page token's layout.
	auditPageTokenVersion = 1
)

// auditListing is which of the log's reads a call is.
type auditListing uint8

const (
	// auditList is the Settings page's: 50 a page, at most 100.
	auditList auditListing = iota + 1
	// auditExport is a download's: 1,000 a page, behind now by
	// auditExportLag, and refused on Free.
	auditExport
)

// ListFoundryAuditEvents reads a page of the workspace's audit log, newest
// first, as the request filters it. On Free it reads the last 30 days
// (history_starts_at), on every page.
func (s *Service) ListFoundryAuditEvents(ctx context.Context, req *foundryv1.ListFoundryAuditEventsRequest) (*foundryv1.ListFoundryAuditEventsResponse, error) {
	return s.auditPage(ctx, req, auditList, time.Now())
}

// ExportFoundryAuditEvents reads a page of the workspace's audit log for a
// download: the same filter, up to 1,000 a page, never later than a minute
// ago. FAILED_PRECONDITION with reason FOUNDRY_PRO_REQUIRED on Free.
func (s *Service) ExportFoundryAuditEvents(ctx context.Context, req *foundryv1.ListFoundryAuditEventsRequest) (*foundryv1.ListFoundryAuditEventsResponse, error) {
	return s.auditPage(ctx, req, auditExport, time.Now())
}

// auditPage reads the page req asks for as listing reads it, at now: the
// request's filter as a query, clamped by the workspace's plan (and, for an
// export, by auditExportLag), from its page token on.
func (s *Service) auditPage(ctx context.Context, req *foundryv1.ListFoundryAuditEventsRequest, listing auditListing, now time.Time) (*foundryv1.ListFoundryAuditEventsResponse, error) {
	q, filter, err := auditQueryOf(req, listing)
	if err != nil {
		return nil, err
	}
	plan, err := s.workspacePlan(ctx, q.WorkspaceID)
	if err != nil {
		return nil, err // Unavailable: a plan that can't be read reads nothing (fails closed)
	}
	// A deployment that sells no plan (Plans nil: local and team builds)
	// reads every workspace as Free and limits none of them.
	limited := s.deps.Plans != nil && !plan.Sold()
	resp := &foundryv1.ListFoundryAuditEventsResponse{}
	if limited {
		if listing == auditExport {
			return nil, billingPrecondition(q.WorkspaceID, "FOUNDRY_PRO_REQUIRED", "Exporting the audit log needs Foundry Pro")
		}
		start := now.Add(-auditFreeHistory)
		resp.HistoryStartsAt = timestamppb.New(start)
		q.Floor = max(q.Floor, id.Floor(start)) // on every page, so no token reads further back
	}
	if listing == auditExport {
		end := id.Floor(now.Add(-auditExportLag))
		if q.Ceil == "" || q.Ceil > end {
			q.Ceil = end
		}
	}
	if q.Ceil != "" && q.Floor >= q.Ceil {
		return resp, nil // the plan or the lag leaves the request's dates nothing
	}
	page, err := s.deps.DB.ListFoundryAuditEvents(ctx, q)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read the audit log: %v", err)
	}
	resp.Events = make([]*foundryv1.FoundryAuditEvent, 0, len(page.Events))
	for _, ev := range page.Events {
		resp.Events = append(resp.Events, auditEventToProto(ev))
	}
	if page.Next != "" {
		resp.NextPageToken = encodeAuditPageToken(page.Next, filter)
	}
	if page.ScannedTo != "" {
		resp.ScannedTo = timestamppb.New(audit.Time(page.ScannedTo))
	}
	return resp, nil
}

// auditQueryOf is req as the store's query for listing, without the plan's
// or the export's clamps, and the hash of its filter, which its page token
// must carry. INVALID_ARGUMENT for a request the API refuses.
func auditQueryOf(req *foundryv1.ListFoundryAuditEventsRequest, listing auditListing) (audit.Query, uint64, error) {
	q, filter, err := auditRequestQuery(req, listing)
	if err != nil {
		return audit.Query{}, 0, status.Error(codes.InvalidArgument, err.Error())
	}
	// Every rule of the query's is one of the request's, checked above: a
	// query the store would refuse is this code's bug, never the caller's.
	if err := q.Validate(); err != nil {
		return audit.Query{}, 0, status.Errorf(codes.Internal, "an audit request read as an invalid query: %v", err)
	}
	return q, filter, nil
}

// auditRequestQuery is auditQueryOf without the query's own check; its
// error is the request's.
func auditRequestQuery(req *foundryv1.ListFoundryAuditEventsRequest, listing auditListing) (audit.Query, uint64, error) {
	q := audit.Query{WorkspaceID: req.GetWorkspaceId(), Window: audit.DefaultWindow}
	if q.WorkspaceID == "" {
		return audit.Query{}, 0, errors.New("workspace_id is required")
	}
	var size, most int
	switch listing {
	case auditList:
		size, most = auditListPageSize, auditListMaxPageSize
	case auditExport:
		size, most = auditExportPageSize, auditExportPageSize
	default:
		panic(fmt.Sprintf("api: audit listing %d", listing))
	}
	switch n := int(req.GetPageSize()); {
	case n < 0:
		return audit.Query{}, 0, fmt.Errorf("page_size %d is negative", n)
	case n > 0:
		size = min(n, most)
	}
	q.Limit = size

	var errs []error
	enum := func(field string, p int32, known bool) {
		if p != 0 && !known {
			errs = append(errs, fmt.Errorf("%s %d is not one this release knows", field, p))
		}
	}
	q.ActorKind = auditActorKinds.from(req.GetActorKind())
	enum("actor_kind", int32(req.GetActorKind()), q.ActorKind.Valid())
	q.Source = auditSources.from(req.GetSource())
	enum("source", int32(req.GetSource()), q.Source.Valid())
	q.Area = auditAreas.from(req.GetArea())
	enum("area", int32(req.GetArea()), q.Area.Valid())
	q.Action = auditActions.from(req.GetAction())
	enum("action", int32(req.GetAction()), q.Action.Valid())
	q.ResourceType = auditResourceTypes.from(req.GetResourceType())
	enum("resource_type", int32(req.GetResourceType()), q.ResourceType.Valid())

	q.ActorID, q.ResourceID = req.GetActorId(), req.GetResourceId()
	if q.ActorID != "" && req.GetActorKind() == 0 {
		errs = append(errs, errors.New("actor_id needs actor_kind"))
	}
	if q.ResourceID != "" && req.GetResourceType() == 0 {
		errs = append(errs, errors.New("resource_id needs resource_type"))
	}

	// Dates are bounds on the events' ids, to the millisecond: at or after
	// start_time, before end_time.
	for _, b := range []struct {
		field string
		ts    *timestamppb.Timestamp
		bound *string
	}{{"start_time", req.GetStartTime(), &q.Floor}, {"end_time", req.GetEndTime(), &q.Ceil}} {
		if b.ts == nil {
			continue
		}
		if err := b.ts.CheckValid(); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", b.field, err))
			continue
		}
		*b.bound = id.Floor(b.ts.AsTime())
	}
	if q.Floor != "" && q.Ceil != "" && q.Floor >= q.Ceil {
		errs = append(errs, errors.New("start_time must be before end_time, to the millisecond"))
	}

	q.Text = strings.TrimSpace(req.GetQuery())
	ids := slices.Clone(req.GetQueryActorIds())
	switch n := utf8.RuneCountInString(q.Text); {
	case q.Text == "" && len(ids) > 0:
		errs = append(errs, errors.New("query_actor_ids needs query"))
	case q.Text != "" && (n < auditQueryMinRunes || n > auditQueryMaxRunes):
		errs = append(errs, fmt.Errorf("query is %d characters (%d to %d)", n, auditQueryMinRunes, auditQueryMaxRunes))
	}
	if len(ids) > audit.MaxTextActorIDs {
		errs = append(errs, fmt.Errorf("%d query_actor_ids (at most %d)", len(ids), audit.MaxTextActorIDs))
	}
	if slices.Contains(ids, "") {
		errs = append(errs, errors.New("query_actor_ids holds an empty id"))
	}
	if err := errors.Join(errs...); err != nil {
		return audit.Query{}, 0, err
	}
	slices.Sort(ids)
	q.TextActorIDs = slices.Compact(ids)
	filter := auditFilterHash(q)

	if q.Text != "" {
		q.TextActions = audit.MatchActions(q.Text)
		// A system actor's id is its worker's key, which text matches as
		// it matches actions. The site's resolved ids come first; the
		// workers fill what room the query's actor ids have left.
		for _, w := range audit.MatchWorkers(q.Text) {
			if len(q.TextActorIDs) < audit.MaxTextActorIDs && !slices.Contains(q.TextActorIDs, w.Key()) {
				q.TextActorIDs = append(q.TextActorIDs, w.Key())
			}
		}
	}

	if token := req.GetPageToken(); token != "" {
		before, err := decodeAuditPageToken(token, filter)
		if err != nil {
			return audit.Query{}, 0, err
		}
		q.Before = before
	}
	return q, filter, nil
}

// auditFilterHash is the 64-bit FNV-1a of q's filter: everything but its
// page (Before, Limit, Window) and what the text expands to, with its dates
// as id bounds and its actor ids sorted, so two requests that filter alike
// hash alike. A page token carries it, so a token is never read with
// another filter.
func auditFilterHash(q audit.Query) uint64 {
	h := fnv.New64a()
	// Every string is quoted and every set value numbered: the encoding is
	// unambiguous, and stable across releases (enum values never change).
	_, _ = fmt.Fprintf(h, "%d|%q|%d|%d|%d|%d|%q|%q|%q|%q|%q",
		q.ActorKind, q.ActorID, q.Source, q.Area, q.Action, q.ResourceType, q.ResourceID,
		q.Floor, q.Ceil, q.Text, q.TextActorIDs)
	return h.Sum64()
}

// auditPageToken is a page token's JSON, base64url without padding: the id
// the next page reads below, and the hash of the filter it was read with.
type auditPageToken struct {
	V      int    `json:"v"`
	Before string `json:"before"`
	Filter string `json:"f"`
}

// encodeAuditPageToken is the token of the page below before, for filter.
func encodeAuditPageToken(before string, filter uint64) string {
	raw, err := json.Marshal(auditPageToken{V: auditPageTokenVersion, Before: before,
		Filter: hex.EncodeToString(binary.BigEndian.AppendUint64(nil, filter))})
	if err != nil {
		panic(err) // two strings and an int always encode
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

// decodeAuditPageToken is the id token reads below, when it is a token of
// this layout read with filter.
func decodeAuditPageToken(token string, filter uint64) (string, error) {
	bad := errors.New("page_token is not a page of this audit log's filter")
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return "", bad
	}
	var t auditPageToken
	if json.Unmarshal(raw, &t) != nil || t.V != auditPageTokenVersion {
		return "", bad
	}
	if _, err := ulid.ParseStrict(t.Before); err != nil {
		return "", bad
	}
	if f, err := hex.DecodeString(t.Filter); err != nil || len(f) != 8 || binary.BigEndian.Uint64(f) != filter {
		return "", bad
	}
	return t.Before, nil
}

// auditEventToProto is ev as the API shows it. An action, resource type or
// worker this release doesn't know shows as UNSPECIFIED (a worker's key as
// an empty id), never hidden.
func auditEventToProto(ev audit.Event) *foundryv1.FoundryAuditEvent {
	kind, actorID, source, behalf, run := audit.Columns(ev.Actor)
	actor := &foundryv1.FoundryAuditActor{Kind: auditActorKinds.proto(kind), Id: actorID, Source: auditSources.proto(source)}
	if behalf != nil {
		actor.OnBehalfOfUserId = *behalf
	}
	if run != nil {
		actor.AutomationRunId = *run
	}
	return &foundryv1.FoundryAuditEvent{
		Id:     ev.ID,
		Time:   timestamppb.New(audit.Time(ev.ID)),
		Action: auditActions.proto(ev.Action),
		Area:   auditAreas.proto(ev.Action.Area()),
		Actor:  actor,
		Resource: &foundryv1.FoundryAuditResource{
			Type: auditResourceTypes.proto(ev.Resource.Type), Id: ev.Resource.ID, Name: ev.Resource.Name, OntologyId: ev.OntologyID,
		},
		Fields:  ev.Details.Fields,
		Changed: ev.Details.Changed,
		Count:   int32(min(ev.Details.Count, math.MaxInt32)), //nolint:gosec // clamped to int32's range
		Ids:     ev.Details.IDs,
	}
}
