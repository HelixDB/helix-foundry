package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/helixdb/helix-foundry/backend/host/ports"
	directoryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/directory/v1"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

// auditStore keeps the events written to it as the table does: once by id
// (a repeat sets the resource, ontology and details again, as the store's
// upsert does), refusing an invalid one; appendErr fails
// every write. It reads the names a call's event reads before it.
type auditStore struct {
	foundrystore.Unimplemented
	mu        sync.Mutex
	events    []audit.Event
	appendErr error
	// names are resources' names by type key and id.
	names map[string]string
}

func (s *auditStore) AppendFoundryAuditEvent(_ context.Context, ev audit.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.appendErr != nil {
		return s.appendErr
	}
	if err := ev.Validate(); err != nil {
		return err
	}
	for i, e := range s.events {
		if e.WorkspaceID == ev.WorkspaceID && e.ID == ev.ID {
			s.events[i].Resource.ID, s.events[i].Resource.Name = ev.Resource.ID, ev.Resource.Name
			s.events[i].OntologyID, s.events[i].Details = ev.OntologyID, ev.Details
			return nil
		}
	}
	s.events = append(s.events, ev)
	return nil
}

func (s *auditStore) written() []audit.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]audit.Event(nil), s.events...)
}

func (s *auditStore) name(kind audit.ResourceType, id string) (string, error) {
	if n, ok := s.names[kind.Key()+"/"+id]; ok {
		return n, nil
	}
	return "", foundrystore.ErrNotFound
}

func (s *auditStore) GetConnector(_ context.Context, workspaceID, id string) (*foundrymodel.Connector, error) {
	n, err := s.name(audit.ResourceTypeConnector, id)
	return &foundrymodel.Connector{ID: id, WorkspaceID: workspaceID, Name: n}, err
}

func (s *auditStore) GetFoundryDocumentSet(_ context.Context, workspaceID, id string) (*foundrymodel.FoundryDocumentSet, error) {
	n, err := s.name(audit.ResourceTypeDocumentSet, id)
	return &foundrymodel.FoundryDocumentSet{ID: id, WorkspaceID: workspaceID, Name: n}, err
}

func (s *auditStore) GetFoundryWorkflow(_ context.Context, ontologyID, id string) (*foundrymodel.FoundryWorkflow, error) {
	n, err := s.name(audit.ResourceTypeWorkflow, id)
	return &foundrymodel.FoundryWorkflow{ID: id, WorkspaceID: "ws-1", OntologyID: ontologyID, Name: n}, err
}

func (s *auditStore) GetFoundryDashboard(_ context.Context, workspaceID, id string) (*foundrymodel.FoundryDashboard, error) {
	n, err := s.name(audit.ResourceTypeDashboard, id)
	return &foundrymodel.FoundryDashboard{ID: id, WorkspaceID: workspaceID, Name: n}, err
}

func (s *auditStore) GetFoundryAutomation(_ context.Context, workspaceID, id string) (*foundrymodel.FoundryAutomation, error) {
	n, err := s.name(audit.ResourceTypeAutomation, id)
	return &foundrymodel.FoundryAutomation{ID: id, WorkspaceID: workspaceID, Name: n}, err
}

func (s *auditStore) ListFoundryTeams(_ context.Context, workspaceID string) ([]foundrymodel.FoundryTeam, error) {
	if workspaceID == "ws-broken" {
		return nil, errors.New("down")
	}
	return []foundrymodel.FoundryTeam{{ID: "team-1", WorkspaceID: workspaceID, Name: "Ops"}}, nil
}

// auditService is a Service over a fresh auditStore, and a call's context
// for a person on the site whose log goes to the buffer.
func auditService() (*Service, *auditStore, context.Context, *bytes.Buffer) {
	store := &auditStore{names: map[string]string{}}
	var buf bytes.Buffer
	ctx := log.Into(context.Background(), slog.New(slog.NewJSONHandler(&buf, nil)))
	ctx = ports.WithActor(ctx, ports.Actor{Source: ports.SourceUser, UserID: "user-1"})
	return &Service{deps: &runtimeDeps{DB: store}}, store, ctx, &buf
}

// call runs method's req through the hook, its handler answering resp, or
// err; handler, when set, runs first with the handler's context.
func call(s *Service, ctx context.Context, method string, req, resp proto.Message, err error, handler func(context.Context)) (any, error) {
	return s.audit(ctx, req, &grpc.UnaryServerInfo{FullMethod: method}, func(ctx context.Context, _ any) (any, error) {
		if handler != nil {
			handler(ctx)
		}
		if err != nil {
			return nil, err
		}
		return resp, nil
	})
}

// A successful call writes one event, built from its request and
// response; a failed one writes none.
func TestAuditRecordsSuccessOnly(t *testing.T) {
	s, store, ctx, _ := auditService()
	method := foundryv1.FoundryService_CreateFoundryWorkflow_FullMethodName
	req := &foundryv1.CreateFoundryWorkflowRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", Name: "Churn", Description: "secret plans"}
	if _, err := call(s, ctx, method, req, nil, errors.New("refused"), nil); err == nil {
		t.Fatal("the handler's error is lost")
	}
	if got := store.written(); len(got) != 0 {
		t.Fatalf("a failed call wrote %+v", got)
	}
	resp := &foundryv1.FoundryWorkflowResponse{Workflow: &foundryv1.FoundryWorkflow{Id: "wf-1", Name: "Churn"}}
	got, err := call(s, ctx, method, req, resp, nil, nil)
	if err != nil || got != resp {
		t.Fatalf("%v, %v", got, err)
	}
	events := store.written()
	if len(events) != 1 {
		t.Fatalf("%+v", events)
	}
	ev := events[0]
	if ev.WorkspaceID != "ws-1" || ev.Action != audit.ActionWorkflowCreated || ev.Resource != (audit.Resource{Type: audit.ResourceTypeWorkflow, ID: "wf-1", Name: "Churn"}) ||
		ev.OntologyID != "ont-1" || ev.Actor != (audit.User{ID: "user-1", Source: audit.UserApp}) || !ev.Details.Empty() {
		t.Fatalf("%+v", ev)
	}
	if strings.Contains(auditEventJSON(ev), "secret plans") {
		t.Fatal("the event keeps the description")
	}
	if at := audit.Time(ev.ID); time.Since(at) > time.Minute || time.Until(at) > time.Second {
		t.Fatalf("the event's id is of %v", at)
	}
}

// A delete names what it deleted by the name it had before; a name that
// can't be read leaves none, counted.
func TestAuditNameBefore(t *testing.T) {
	s, store, ctx, _ := auditService()
	store.names["dashboard/dash-1"] = "Revenue"
	method := foundryv1.FoundryService_DeleteFoundryDashboard_FullMethodName
	var during string
	_, err := call(s, ctx, method, &foundryv1.DeleteFoundryDashboardRequest{WorkspaceId: "ws-1", Id: "dash-1"}, &emptypb.Empty{}, nil,
		func(context.Context) {
			// The name is read before the handler deletes it.
			during = store.names["dashboard/dash-1"]
			delete(store.names, "dashboard/dash-1")
		})
	if err != nil || during != "Revenue" {
		t.Fatal(err)
	}
	misses := testutil.ToFloat64(auditNameMisses.WithLabelValues("dashboard"))
	if _, err := call(s, ctx, method, &foundryv1.DeleteFoundryDashboardRequest{WorkspaceId: "ws-1", Id: "dash-2"}, &emptypb.Empty{}, nil, nil); err != nil {
		t.Fatal(err)
	}
	events := store.written()
	if len(events) != 2 || events[0].Resource.Name != "Revenue" || events[1].Resource.Name != "" || events[1].Resource.ID != "dash-2" {
		t.Fatalf("%+v", events)
	}
	if testutil.ToFloat64(auditNameMisses.WithLabelValues("dashboard")) != misses+1 {
		t.Fatal("the miss isn't counted")
	}
}

// Each type whose name is read before a call reads it by its own getter,
// in the call's workspace; a resource gone, or of another workspace, has
// none.
func TestAuditNameReaders(t *testing.T) {
	s, store, ctx, _ := auditService()
	for _, kind := range []audit.ResourceType{audit.ResourceTypeConnector, audit.ResourceTypeDocumentSet, audit.ResourceTypeWorkflow,
		audit.ResourceTypeDashboard, audit.ResourceTypeAutomation} {
		store.names[kind.Key()+"/x-1"] = "Named " + kind.Key()
	}
	for kind := range auditNameBefore {
		ev := audit.Event{WorkspaceID: "ws-1", OntologyID: "ont-1", Resource: audit.Resource{Type: kind, ID: "x-1"}}
		want := "Named " + kind.Key()
		if kind == audit.ResourceTypeTeam {
			ev.Resource.ID, want = "team-1", "Ops"
		}
		if got := s.auditNameOf(ctx, ev); got != want {
			t.Errorf("%s: %q", kind.Key(), got)
		}
		ev.Resource.ID = "gone"
		if got := s.auditNameOf(ctx, ev); got != "" {
			t.Errorf("%s gone: %q", kind.Key(), got)
		}
	}
	for name, ev := range map[string]audit.Event{
		"another workspace's workflow": {WorkspaceID: "ws-2", Resource: audit.Resource{Type: audit.ResourceTypeWorkflow, ID: "x-1"}},
		"teams unreadable":             {WorkspaceID: "ws-broken", Resource: audit.Resource{Type: audit.ResourceTypeTeam, ID: "team-1"}},
		"no workspace":                 {Resource: audit.Resource{Type: audit.ResourceTypeConnector, ID: "x-1"}},
		"no id":                        {WorkspaceID: "ws-1", Resource: audit.Resource{Type: audit.ResourceTypeConnector}},
		"a type without a reader":      {WorkspaceID: "ws-1", Resource: audit.Resource{Type: audit.ResourceTypeLoad, ID: "x-1"}},
	} {
		if got := s.auditNameOf(ctx, ev); got != "" {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// A batch of settled reviews is one event, counting its items.
func TestAuditBatchIsOneEvent(t *testing.T) {
	s, store, ctx, _ := auditService()
	req := &foundryv1.BatchSettleFoundryReviewsRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", LoadId: "load-1", ExpectOpen: true,
		Items: make([]*foundryv1.FoundryReviewSettleItem, 7)}
	if _, err := call(s, ctx, foundryv1.FoundryService_BatchSettleFoundryReviews_FullMethodName, req,
		&foundryv1.BatchSettleFoundryReviewsResponse{}, nil, nil); err != nil {
		t.Fatal(err)
	}
	events := store.written()
	if len(events) != 1 || events[0].Details.Count != 7 || events[0].Details.Fields["expect_open"] != "true" ||
		events[0].Resource != (audit.Resource{Type: audit.ResourceTypeLoad, ID: "load-1"}) {
		t.Fatalf("%+v", events)
	}
}

// An export is recorded at its first page, with its filter, and never at
// a later one.
func TestAuditExportFirstPageOnly(t *testing.T) {
	s, store, ctx, _ := auditService()
	method := foundryv1.FoundryService_ExportFoundryAuditEvents_FullMethodName
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	req := &foundryv1.ListFoundryAuditEventsRequest{WorkspaceId: "ws-1", Area: foundryv1.FoundryAuditArea_FOUNDRY_AUDIT_AREA_ACCESS,
		StartTime: timestamppb.New(start), Query: "ada", ActorId: "user-2"}
	for _, token := range []string{"", "next", "later"} {
		req.PageToken = token
		if _, err := call(s, ctx, method, req, &foundryv1.ListFoundryAuditEventsResponse{}, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	events := store.written()
	if len(events) != 1 {
		t.Fatalf("%+v", events)
	}
	want := map[string]string{"area": "FOUNDRY_AUDIT_AREA_ACCESS", "start_time": "2026-11-01T00:00:00Z"}
	if f := events[0].Details.Fields; len(f) != len(want) || f["area"] != want["area"] || f["start_time"] != want["start_time"] {
		t.Fatalf("%+v", events[0].Details)
	}
	if events[0].Action != audit.ActionAuditLogExported || events[0].Resource.ID != "ws-1" {
		t.Fatalf("%+v", events[0])
	}
}

// A write that fails leaves the call successful, counted, and the event in
// the error log.
func TestAuditAppendFailure(t *testing.T) {
	s, store, ctx, buf := auditService()
	store.appendErr = errors.New("the table is gone")
	before := testutil.ToFloat64(auditWrites.WithLabelValues(auditPathAfter, auditOutcomeFailed))
	resp := &foundryv1.FoundryQuestionResponse{Question: &foundryv1.FoundryQuestion{Id: "q-1", Question: "Who churned?"}}
	got, err := call(s, ctx, foundryv1.FoundryService_AskFoundryQuestion_FullMethodName,
		&foundryv1.AskFoundryQuestionRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", LoadId: "load-1", Question: "Who churned?"}, resp, nil, nil)
	if err != nil || got != resp {
		t.Fatalf("%v, %v", got, err)
	}
	if testutil.ToFloat64(auditWrites.WithLabelValues(auditPathAfter, auditOutcomeFailed)) != before+1 {
		t.Fatal("the failure isn't counted")
	}
	var line struct {
		Level string `json:"level"`
		Event string `json:"event"`
		Err   string `json:"err"`
	}
	if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
		t.Fatalf("%v: %s", err, buf)
	}
	var row map[string]any
	if err := json.Unmarshal([]byte(line.Event), &row); err != nil {
		t.Fatal(err)
	}
	if line.Level != "ERROR" || line.Err != "the table is gone" || row["action"] != "question_asked" || row["resource_id"] != "q-1" ||
		row["actor_kind"] != "user" || row["source"] != "app" || row["workspace_id"] != "ws-1" || row["id"] == "" {
		t.Fatalf("%s", buf)
	}
	if strings.Contains(buf.String(), "Who churned") {
		t.Fatal("the log holds the question")
	}
}

// An event that breaks its limits is counted and logged, and nothing is
// written: here a create whose response names no id.
func TestAuditInvalidEvent(t *testing.T) {
	s, store, ctx, buf := auditService()
	method := foundryv1.FoundryService_CreateFoundryDashboard_FullMethodName
	before := testutil.ToFloat64(auditInvalid.WithLabelValues(method))
	if _, err := call(s, ctx, method, &foundryv1.CreateFoundryDashboardRequest{WorkspaceId: "ws-1", Name: "Ops"},
		&foundryv1.FoundryDashboardResponse{}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if len(store.written()) != 0 || testutil.ToFloat64(auditInvalid.WithLabelValues(method)) != before+1 ||
		!strings.Contains(buf.String(), "dashboard_created") {
		t.Fatalf("%+v; %s", store.written(), buf)
	}
}

// A caller the log can't name goes on unrecorded, counted; the call is
// never refused.
func TestAuditUnattributed(t *testing.T) {
	s, store, _, _ := auditService()
	method := foundryv1.FoundryService_CreateFoundryDocumentSet_FullMethodName
	before := testutil.ToFloat64(auditUnattributed.WithLabelValues(method))
	ctx := ports.WithActor(context.Background(), ports.Actor{Source: ports.SourceEventSource, EventSourceTokenID: "tok", WorkspaceID: "ws-1"})
	var pending bool
	if _, err := call(s, ctx, method, &foundryv1.CreateFoundryDocumentSetRequest{WorkspaceId: "ws-1", Name: "Notes"},
		&foundryv1.FoundryDocumentSetResponse{Set: &foundryv1.FoundryDocumentSet{Id: "set-1"}}, nil,
		func(ctx context.Context) { _, pending = audit.PendingFrom(ctx) }); err != nil {
		t.Fatal(err)
	}
	if len(store.written()) != 0 || pending || testutil.ToFloat64(auditUnattributed.WithLabelValues(method)) != before+1 {
		t.Fatalf("%+v", store.written())
	}
}

// A call never inherits another call's pending event: a skipped method's
// handler, and an afterSuccess entry's, see none, even when the context
// they were called with carried one.
func TestAuditNoInheritedPending(t *testing.T) {
	s, _, ctx, _ := auditService()
	outer := audit.NewPending(audit.Event{WorkspaceID: "ws-1", Action: audit.ActionTeamCreated}, audit.FillID)
	ctx = audit.WithPending(ctx, outer)
	for _, method := range []string{foundryv1.FoundryService_ListConnectors_FullMethodName, foundryv1.FoundryService_CreateFoundryDocumentSet_FullMethodName,
		"/helix.foundry.v1.FoundryService/NotInTheCatalog"} {
		var pending bool
		if _, err := call(s, ctx, method, &foundryv1.CreateFoundryDocumentSetRequest{WorkspaceId: "ws-1"},
			&foundryv1.FoundryDocumentSetResponse{Set: &foundryv1.FoundryDocumentSet{Id: "set-1"}}, nil,
			func(ctx context.Context) { _, pending = audit.PendingFrom(ctx) }); err != nil {
			t.Fatal(err)
		}
		if pending {
			t.Errorf("%s inherits a pending event", method)
		}
	}
	// A request that isn't a proto message passes through.
	got, err := s.audit(ctx, "not a message", &grpc.UnaryServerInfo{FullMethod: foundryv1.FoundryService_CreateFoundryDocumentSet_FullMethodName},
		func(ctx context.Context, req any) (any, error) {
			if _, ok := audit.PendingFrom(ctx); ok {
				t.Error("a pending event on a non-message call")
			}
			return req, nil
		})
	if err != nil || got != "not a message" {
		t.Fatal(got, err)
	}
}

// An inTx entry's handler sees its pending event, which the store stages
// in its transaction and the hook writes again under the same id: one
// event, counted as a transaction's write. One the store didn't stage is
// counted, and still written when it holds what it needs.
func TestAuditInTx(t *testing.T) {
	s, store, ctx, _ := auditService()
	method := foundryv1.FoundryService_CreateFoundryTeam_FullMethodName
	tx := testutil.ToFloat64(auditWrites.WithLabelValues(auditPathTx, auditOutcomeOK))
	req := &foundryv1.CreateFoundryTeamRequest{WorkspaceId: "ws-1", Name: "Ops", MemberUserIds: []string{"u1", "u2"}}
	var staged audit.Event
	if _, err := call(s, ctx, method, req, &foundryv1.FoundryTeamResponse{Team: &foundryv1.FoundryTeam{Id: "team-other", Name: "Other"}}, nil,
		func(ctx context.Context) {
			p, ok := audit.PendingFrom(ctx)
			if !ok {
				t.Fatal("no pending event in the transaction")
			}
			ev, err := p.Stage(audit.Ref{ID: "team-1", Name: "Ops"})
			if err != nil {
				t.Fatal(err)
			}
			staged = ev
			if err := store.AppendFoundryAuditEvent(ctx, ev); err != nil {
				t.Fatal(err)
			}
		}); err != nil {
		t.Fatal(err)
	}
	events := store.written()
	if len(events) != 1 || events[0].ID != staged.ID || events[0].Resource != (audit.Resource{Type: audit.ResourceTypeTeam, ID: "team-1", Name: "Ops"}) ||
		events[0].Details.Count != 2 {
		t.Fatalf("%+v", events)
	}
	if testutil.ToFloat64(auditWrites.WithLabelValues(auditPathTx, auditOutcomeOK)) != tx+1 {
		t.Fatal("the staged write isn't counted")
	}

	// A call that changed nothing stages nothing: counted, and recorded
	// after success when its event holds what it needs.
	revoke := foundryv1.FoundryService_RevokeFoundryEventSourceToken_FullMethodName
	unstaged := testutil.ToFloat64(auditTxUnstaged.WithLabelValues(revoke))
	if _, err := call(s, ctx, revoke, &foundryv1.RevokeFoundryEventSourceTokenRequest{WorkspaceId: "ws-1", ConnectorId: "conn-1", Id: "tok-1"},
		&foundryv1.FoundryEventSourceTokenResponse{}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if testutil.ToFloat64(auditTxUnstaged.WithLabelValues(revoke)) != unstaged+1 {
		t.Fatal("the unstaged call isn't counted")
	}
	if events := store.written(); len(events) != 2 || events[1].Resource.ID != "tok-1" || events[1].Details.Fields["connector_id"] != "conn-1" {
		t.Fatalf("%+v", events)
	}

	// One whose store supplies its id and didn't stage it can't be
	// written: counted as invalid.
	invalid := testutil.ToFloat64(auditInvalid.WithLabelValues(method))
	if _, err := call(s, ctx, method, req, &foundryv1.FoundryTeamResponse{}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if len(store.written()) != 2 || testutil.ToFloat64(auditInvalid.WithLabelValues(method)) != invalid+1 {
		t.Fatalf("%+v", store.written())
	}
}

// A Slack install's workspace is the store's: it stages the workspace and,
// as the resource is the workspace, its id.
func TestAuditSlackInstallStagesItsWorkspace(t *testing.T) {
	s, store, ctx, _ := auditService()
	if _, err := call(s, ctx, foundryv1.FoundryService_FinishFoundrySlackInstall_FullMethodName,
		&foundryv1.FinishFoundrySlackInstallRequest{State: "state-secret", Answer: &foundryv1.FinishFoundrySlackInstallRequest_Code{Code: "code-secret"}},
		&foundryv1.FoundrySlackResponse{Slack: &foundryv1.FoundrySlack{WorkspaceId: "ws-9"}}, nil,
		func(ctx context.Context) {
			p, _ := audit.PendingFrom(ctx)
			if _, err := p.Stage(audit.Ref{WorkspaceID: "ws-1", ID: "ws-1"}); err != nil {
				t.Fatal(err)
			}
		}); err != nil {
		t.Fatal(err)
	}
	events := store.written()
	if len(events) != 1 || events[0].WorkspaceID != "ws-1" || events[0].Resource.ID != "ws-1" {
		t.Fatalf("%+v", events)
	}
	if raw := auditEventJSON(events[0]); strings.Contains(raw, "secret") {
		t.Fatalf("the event keeps the request's secrets: %s", raw)
	}
}

// A response that would change what the store staged is refused: the
// staged row is the event.
func TestAuditResponseCantChangeStaged(t *testing.T) {
	s, store, ctx, buf := auditService()
	// A Slack install's resource is its workspace: a store that staged
	// another id is refused when the hook finishes the event.
	method := foundryv1.FoundryService_FinishFoundrySlackInstall_FullMethodName
	invalid := testutil.ToFloat64(auditInvalid.WithLabelValues(method))
	if _, err := call(s, ctx, method, &foundryv1.FinishFoundrySlackInstallRequest{State: "s"}, &foundryv1.FoundrySlackResponse{}, nil,
		func(ctx context.Context) {
			p, _ := audit.PendingFrom(ctx)
			if _, err := p.Stage(audit.Ref{WorkspaceID: "ws-1", ID: "something-else"}); err != nil {
				t.Fatal(err)
			}
		}); err != nil {
		t.Fatal(err)
	}
	if len(store.written()) != 0 || testutil.ToFloat64(auditInvalid.WithLabelValues(method)) != invalid+1 || !strings.Contains(buf.String(), "slack_installed") {
		t.Fatalf("%+v; %s", store.written(), buf)
	}
}

// fakeDirectory answers CreateProject.
type fakeDirectory struct {
	directoryv1.UnimplementedDirectoryServiceServer
}

func (fakeDirectory) CreateProject(_ context.Context, req *directoryv1.CreateProjectRequest) (*directoryv1.Project, error) {
	return &directoryv1.Project{Id: "proj-1", WorkspaceId: req.GetWorkspaceId(), DisplayName: req.GetDisplayName()}, nil
}

// Audited records a service a host registers itself, such as a local
// install's directory, through the same hook.
func TestAudited(t *testing.T) {
	s, store, ctx, _ := auditService()
	desc := s.Audited(&directoryv1.DirectoryService_ServiceDesc)
	var handler func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error)
	for _, m := range desc.Methods {
		if m.MethodName == "CreateProject" {
			handler = m.Handler
		}
	}
	dec := func(v any) error {
		proto.Merge(v.(proto.Message), &directoryv1.CreateProjectRequest{WorkspaceId: "ws-1", Slug: "prod", DisplayName: "Production"})
		return nil
	}
	if _, err := handler(fakeDirectory{}, ctx, dec, nil); err != nil {
		t.Fatal(err)
	}
	events := store.written()
	if len(events) != 1 || events[0].Action != audit.ActionProjectCreated ||
		events[0].Resource != (audit.Resource{Type: audit.ResourceTypeProject, ID: "proj-1", Name: "Production"}) {
		t.Fatalf("%+v", events)
	}
}

// A workspace's creation is recorded in the workspace it created, a
// database's in its own: their requests name none.
func TestAuditWorkspaceFromResponse(t *testing.T) {
	s, store, ctx, _ := auditService()
	if _, err := call(s, ctx, directoryv1.DirectoryService_CreateWorkspace_FullMethodName, &directoryv1.CreateWorkspaceRequest{Slug: "acme"},
		&directoryv1.Workspace{Id: "ws-new", DisplayName: "Acme", Region: "eu"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := call(s, ctx, directoryv1.DirectoryService_CreateTenant_FullMethodName, &directoryv1.CreateTenantRequest{ProjectId: "proj-1", Name: "sales"},
		&directoryv1.CreateTenantResponse{Tenant: &directoryv1.Tenant{Id: "ten-1", WorkspaceId: "ws-new", ProjectId: "proj-1", Name: "sales"}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	events := store.written()
	if len(events) != 2 || events[0].WorkspaceID != "ws-new" || events[0].Resource != (audit.Resource{Type: audit.ResourceTypeWorkspace, ID: "ws-new", Name: "Acme"}) ||
		events[0].Details.Fields["region"] != "eu" || events[1].WorkspaceID != "ws-new" || events[1].Details.Fields["tenant.project_id"] != "proj-1" {
		t.Fatalf("%+v", events)
	}
}

// What an event keeps of each kind of field: strings, bools, numbers,
// enums by name (an unknown one by number), Timestamps in RFC 3339 and a
// oneof's member by name; nothing for an unset optional, an empty string,
// an enum's zero or an unset hop; and which fields a request set.
func TestAuditKeptValues(t *testing.T) {
	label := (&foundryv1.FoundryReviewLabel{}).ProtoReflect().Descriptor().Fields()
	for _, tc := range []struct {
		field string
		value protoreflect.Value
		want  string
	}{
		{"confidence", protoreflect.ValueOfFloat64(0.25), "0.25"},
		{"claim_section", protoreflect.ValueOfUint32(7), "7"},
	} {
		if got, ok := leafText(label.ByName(protoreflect.Name(tc.field)), tc.value); !ok || got != tc.want {
			t.Errorf("%s: %q, %v", tc.field, got, ok)
		}
	}
	area := (&foundryv1.ListFoundryAuditEventsRequest{}).ProtoReflect().Descriptor().Fields().ByName("area")
	if got, ok := leafText(area, protoreflect.ValueOfEnum(999)); !ok || got != "999" {
		t.Errorf("an unknown enum: %q, %v", got, ok)
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("bytes kept")
			}
		}()
		leafText((&directoryv1.ExecuteDatabaseReadQueryRequest{}).ProtoReflect().Descriptor().Fields().ByName("query_json"), protoreflect.ValueOfBytes(nil))
	}()

	e := auditRecorded[foundryv1.FoundryService_UpdateConnector_FullMethodName]
	e, err := e.resolved(foundryv1.FoundryService_UpdateConnector_FullMethodName)
	if err != nil {
		t.Fatal(err)
	}
	name, every := "Stripe EU", int64(0)
	ev := e.event(audit.User{ID: "u", Source: audit.UserApp}, (&foundryv1.UpdateConnectorRequest{WorkspaceId: "ws-1", Id: "conn-1", Name: &name,
		SyncEverySeconds: &every, Config: &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Stripe{Stripe: &foundryv1.StripeConnectorConfig{}}}}).ProtoReflect())
	if ev.Resource.Name != "Stripe EU" || ev.Details.Fields["config.kind"] != "stripe" || ev.Details.Fields["sync_every_seconds"] != "0" ||
		strings.Join(ev.Details.Changed, ",") != "name,config,sync_every_seconds" {
		t.Fatalf("%+v", ev)
	}
	ev = e.event(audit.User{ID: "u", Source: audit.UserApp}, (&foundryv1.UpdateConnectorRequest{WorkspaceId: "ws-1", Id: "conn-1"}).ProtoReflect())
	if ev.Resource.Name != "" || len(ev.Details.Fields) != 0 || len(ev.Details.Changed) != 0 {
		t.Fatalf("%+v", ev)
	}

	// An unset hop keeps nothing; a response's paths read nothing from the
	// request; a count's unset hop counts nothing.
	p := rs("plan.tier")
	if err := p.resolve(nil, (&foundryv1.FoundryPlanResponse{}).ProtoReflect().Descriptor(), useKeep); err != nil {
		t.Fatal(err)
	}
	if _, ok := p.text(response, (&foundryv1.FoundryPlanResponse{}).ProtoReflect()); ok {
		t.Fatal("an unset hop keeps a value")
	}
	if _, ok := p.text(request, (&foundryv1.FoundryPlanResponse{}).ProtoReflect()); ok {
		t.Fatal("a response's path reads the request")
	}
	c := rs("load.jobs")
	if err := c.resolve(nil, (&foundryv1.FoundryLoadResponse{}).ProtoReflect().Descriptor(), useCount); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.count(response, (&foundryv1.FoundryLoadResponse{}).ProtoReflect()); ok {
		t.Fatal("an unset hop counts")
	}
	if _, ok := c.count(request, (&foundryv1.FoundryLoadResponse{}).ProtoReflect()); ok {
		t.Fatal("a response's count reads the request")
	}
	if n, ok := c.count(response, (&foundryv1.FoundryLoadResponse{Load: &foundryv1.FoundryLoad{Jobs: make([]*foundryv1.FoundryGraphJob, 3)}}).ProtoReflect()); !ok || n != 3 {
		t.Fatalf("%d, %v", n, ok)
	}
}

// The error log's copy of an event without an actor still says what it
// was.
func TestAuditEventJSONWithoutActor(t *testing.T) {
	raw := auditEventJSON(audit.Event{WorkspaceID: "ws-1", ID: "id", Action: audit.ActionTeamCreated,
		Resource: audit.Resource{Type: audit.ResourceTypeTeam, ID: "team-1"}})
	if !strings.Contains(raw, `"action":"team_created"`) || strings.Contains(raw, "actor_kind") {
		t.Fatal(raw)
	}
}
