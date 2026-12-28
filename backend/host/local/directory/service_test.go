package directory_test

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/helixdb/helix-foundry/backend/host/local/directory"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	directoryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/directory/v1"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
)

func wantCode(t *testing.T, err error, want codes.Code, contains string) {
	t.Helper()
	if status.Code(err) != want || !strings.Contains(status.Convert(err).Message(), contains) {
		t.Fatalf("err = %v, want %s containing %q", err, want, contains)
	}
}

func newService(st *directory.Store, helixURL string) *directory.Service {
	return directory.NewService(st, helixURL, http.DefaultClient)
}

func createWorkspace(t *testing.T, ctx context.Context, svc *directory.Service, slug string) *directoryv1.Workspace {
	t.Helper()
	w, err := svc.CreateWorkspace(ctx, &directoryv1.CreateWorkspaceRequest{Slug: slug, Region: directory.Region})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func TestSeedOwnerIsIdempotent(t *testing.T) {
	st := needDB(t)
	first, err := st.Owner(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SeedOwner(context.Background()); err != nil {
		t.Fatal(err)
	}
	again, err := st.Owner(context.Background())
	if err != nil || again.ID != first.ID || again.Email != directory.OwnerEmail || again.DisplayName != "Owner" {
		t.Fatalf("owner = %+v, %v; first %+v", again, err, first)
	}
}

// A new install's first start makes "My workspace", as the owner would; no
// later start makes another, nor one again once the install has had any.
func TestSeedWorkspace(t *testing.T) {
	st := needDB(t)
	svc := newService(st, "")
	ctx := context.Background()
	seeded, err := svc.SeedWorkspace(ctx)
	if err != nil || seeded == nil {
		t.Fatalf("first start: %v, %v", seeded, err)
	}
	if seeded.GetSlug() != directory.FirstWorkspaceSlug || seeded.GetDisplayName() != "My workspace" || seeded.GetRegion() != directory.Region ||
		seeded.GetStatus() != directoryv1.ResourceStatus_RESOURCE_STATUS_ACTIVE {
		t.Fatalf("seeded = %v", seeded)
	}
	again, err := svc.SeedWorkspace(ctx)
	if err != nil || again != nil {
		t.Fatalf("second start: %v, %v", again, err)
	}
	// The owner sees it as any workspace they made.
	me, err := svc.Whoami(asOwner(t, st), &directoryv1.WhoamiRequest{})
	if err != nil || len(me.GetWorkspaces()) != 1 || me.GetWorkspaces()[0].GetWorkspaceId() != seeded.GetId() ||
		me.GetWorkspaces()[0].GetRole() != directoryv1.WorkspaceRole_WORKSPACE_ROLE_OWNER {
		t.Fatalf("whoami = %v, %v", me, err)
	}

	// An install that already has workspaces, or had one, gets none.
	for name, prepare := range map[string]func(t *testing.T){
		"one of the owner's": func(t *testing.T) { createWorkspace(t, ctx, svc, "acme") },
		"a deleted one": func(t *testing.T) {
			w := createWorkspace(t, ctx, svc, "gone")
			if _, err := testDB.Exec(`UPDATE workspaces SET status = 'deleted', deleted_at = NOW(6) WHERE id = ?`, w.GetId()); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			st := needDB(t)
			svc = newService(st, "")
			prepare(t)
			if seeded, err := svc.SeedWorkspace(ctx); err != nil || seeded != nil {
				t.Fatalf("seeded %v, %v", seeded, err)
			}
			var n int
			if err := testDB.QueryRow(`SELECT COUNT(*) FROM workspaces WHERE slug = ?`, directory.FirstWorkspaceSlug).Scan(&n); err != nil || n != 0 {
				t.Fatalf("%d seeded, %v", n, err)
			}
		})
	}
}

func TestWhoami(t *testing.T) {
	st := needDB(t)
	svc := newService(st, "")
	ctx := asOwner(t, st)

	got, err := svc.Whoami(ctx, &directoryv1.WhoamiRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if got.GetUser().GetEmail() != directory.OwnerEmail || got.GetUser().GetDisplayName() != "Owner" || len(got.GetWorkspaces()) != 0 || got.GetSendsEmail() {
		t.Fatalf("whoami = %v", got)
	}
	// It says the install emails once its owner set up SMTP.
	svc.EnableMail()
	if got, err := svc.Whoami(ctx, &directoryv1.WhoamiRequest{}); err != nil || !got.GetSendsEmail() {
		t.Fatalf("with mail, whoami = %v, %v", got, err)
	}

	// Every live workspace is one of the owner's, as its owner.
	a, b := createWorkspace(t, ctx, svc, "acme"), createWorkspace(t, ctx, svc, "globex")
	if _, err := testDB.Exec(`UPDATE workspaces SET deleted_at = NOW(6) WHERE id = ?`, b.GetId()); err != nil {
		t.Fatal(err)
	}
	got, err = svc.Whoami(ctx, &directoryv1.WhoamiRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.GetWorkspaces()) != 1 {
		t.Fatalf("memberships = %v", got.GetWorkspaces())
	}
	m := got.GetWorkspaces()[0]
	if m.GetWorkspaceId() != a.GetId() || m.GetRole() != directoryv1.WorkspaceRole_WORKSPACE_ROLE_OWNER || m.GetUser().GetId() != got.GetUser().GetId() {
		t.Fatalf("membership = %v", m)
	}

	// No caller, or one that is no user, is not signed in.
	_, err = svc.Whoami(context.Background(), &directoryv1.WhoamiRequest{})
	wantCode(t, err, codes.Unauthenticated, "")
	_, err = svc.Whoami(ports.WithActor(context.Background(), ports.Actor{Source: ports.SourceUser, UserID: "nobody"}), &directoryv1.WhoamiRequest{})
	wantCode(t, err, codes.Unauthenticated, "identity no longer exists")
}

func TestCreateWorkspace(t *testing.T) {
	st := needDB(t)
	svc := newService(st, "")
	ctx := asOwner(t, st)

	w, err := svc.CreateWorkspace(ctx, &directoryv1.CreateWorkspaceRequest{Slug: "  Acme ", Region: "local", DisplayName: proto.String(" Acme Inc ")})
	if err != nil {
		t.Fatal(err)
	}
	if w.GetSlug() != "acme" || w.GetDisplayName() != "Acme Inc" || w.GetRegion() != "local" ||
		w.GetStatus() != directoryv1.ResourceStatus_RESOURCE_STATUS_ACTIVE || w.GetTimestamps().GetCreatedAt() == nil {
		t.Fatalf("workspace = %v", w)
	}
	// Without a display name it is named by its slug.
	if w := createWorkspace(t, ctx, svc, "initech"); w.GetDisplayName() != "initech" {
		t.Fatalf("display name = %q", w.GetDisplayName())
	}

	for name, tc := range map[string]struct {
		req  *directoryv1.CreateWorkspaceRequest
		code codes.Code
		msg  string
	}{
		"taken slug":     {&directoryv1.CreateWorkspaceRequest{Slug: "ACME", Region: "local"}, codes.AlreadyExists, `"acme" already exists`},
		"no slug":        {&directoryv1.CreateWorkspaceRequest{Region: "local"}, codes.InvalidArgument, "slug: is required"},
		"reserved slug":  {&directoryv1.CreateWorkspaceRequest{Slug: "login", Region: "local"}, codes.InvalidArgument, "is reserved"},
		"bad slug":       {&directoryv1.CreateWorkspaceRequest{Slug: "-acme", Region: "local"}, codes.InvalidArgument, "must start with"},
		"long slug":      {&directoryv1.CreateWorkspaceRequest{Slug: strings.Repeat("a", 65), Region: "local"}, codes.InvalidArgument, "at most 64"},
		"empty name":     {&directoryv1.CreateWorkspaceRequest{Slug: "x", Region: "local", DisplayName: proto.String(" ")}, codes.InvalidArgument, "display_name: is required"},
		"long name":      {&directoryv1.CreateWorkspaceRequest{Slug: "x", Region: "local", DisplayName: proto.String(strings.Repeat("é", 256))}, codes.InvalidArgument, "at most 255"},
		"no region":      {&directoryv1.CreateWorkspaceRequest{Slug: "x"}, codes.InvalidArgument, "region is required"},
		"another region": {&directoryv1.CreateWorkspaceRequest{Slug: "x", Region: "us-east-1"}, codes.InvalidArgument, `region "us-east-1" is not enabled`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := svc.CreateWorkspace(ctx, tc.req)
			wantCode(t, err, tc.code, tc.msg)
		})
	}
}

func TestGetWorkspace(t *testing.T) {
	st := needDB(t)
	svc := newService(st, "")
	ctx := asOwner(t, st)
	w := createWorkspace(t, ctx, svc, "acme")

	got, err := svc.GetWorkspace(ctx, &directoryv1.GetWorkspaceRequest{Id: w.GetId()})
	if err != nil || !proto.Equal(got, w) {
		t.Fatalf("get = %v, %v; want %v", got, err, w)
	}
	_, err = svc.GetWorkspace(ctx, &directoryv1.GetWorkspaceRequest{Id: "01J00000000000000000000000"})
	wantCode(t, err, codes.NotFound, "workspace not found")
	_, err = svc.GetWorkspace(ctx, &directoryv1.GetWorkspaceRequest{})
	wantCode(t, err, codes.InvalidArgument, "id is required")
}

// fakeData is Foundry's side of a delete: it records what it is asked,
// refuses while refuse (Holds) or stopErr (Stop) is set, refuses Holds at
// the holdsAt'th time it is asked if set, and finds a sync live the first
// busy times it is asked to empty a workspace.
type fakeData struct {
	refuse  error
	stopErr error
	holdsAt int
	busy    int
	held    int
	stopped map[string]bool
	tenants map[string][]string
	emptied []string
	// released is each Release's tenants.
	released [][]string
	// emptying, if set, runs as Empty is asked.
	emptying func()
}

func (f *fakeData) Holds(_ context.Context, tx *sql.Tx, workspaceID string, tenants []string) error {
	if tx == nil {
		return errors.New("no transaction")
	}
	f.held++
	if f.refuse != nil {
		return f.refuse
	}
	if f.held == f.holdsAt {
		return status.Error(codes.FailedPrecondition, "an ontology was made meanwhile")
	}
	if f.tenants == nil {
		f.tenants = map[string][]string{}
	}
	f.tenants[workspaceID] = tenants
	return nil
}

func (f *fakeData) Stop(_ context.Context, tx *sql.Tx, workspaceID string) error {
	if tx == nil {
		return errors.New("no transaction")
	}
	if f.stopErr != nil {
		return f.stopErr
	}
	if f.stopped == nil {
		f.stopped = map[string]bool{}
	}
	f.stopped[workspaceID] = true
	return nil
}

func (f *fakeData) Empty(_ context.Context, workspaceID string) error {
	f.emptied = append(f.emptied, workspaceID)
	if f.emptying != nil {
		f.emptying()
	}
	if f.busy > 0 {
		f.busy--
		return directory.ErrSyncLive
	}
	return nil
}

func (f *fakeData) Release(_ context.Context, tenants []string) error {
	f.released = append(f.released, tenants)
	return nil
}

func rowOf(t *testing.T, id string) (status, slug string, deleted bool) {
	t.Helper()
	if err := testDB.QueryRow(`SELECT status, slug, deleted_at IS NOT NULL FROM workspaces WHERE id = ?`, id).Scan(&status, &slug, &deleted); err != nil {
		t.Fatal(err)
	}
	return status, slug, deleted
}

// Deleting a workspace ends it for good, as a hosted delete does, and
// leaves the install's other workspaces as they were.
func TestDeleteWorkspace(t *testing.T) {
	defer directory.SetEmptyWait(time.Millisecond)()
	st := needDB(t)
	svc := newService(st, "")
	ctx := asOwner(t, st)
	test, kept := createWorkspace(t, ctx, svc, "connector-test"), createWorkspace(t, ctx, svc, "acme")

	// Without Foundry's side, an install deletes nothing.
	_, err := svc.DeleteWorkspace(ctx, &directoryv1.DeleteWorkspaceRequest{Id: test.GetId()})
	wantCode(t, err, codes.Unimplemented, "doesn't delete workspaces")

	data := &fakeData{}
	svc.EnableDeletes(data)
	project, err := st.CreateProject(ctx, test.GetId(), "default", "Default")
	if err != nil {
		t.Fatal(err)
	}
	tenant, err := st.CreateTenant(ctx, project, "sales", "sales")
	if err != nil {
		t.Fatal(err)
	}
	owner, err := st.Owner(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, testKey, err := st.CreateServiceCredential(ctx, test.GetId(), "test agent", owner.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, keptKey, err := st.CreateServiceCredential(ctx, kept.GetId(), "kept agent", owner.ID, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Foundry's refusal is the caller's, once what holds the workspace's
	// databases is released, and changes nothing.
	data.refuse = status.Error(codes.FailedPrecondition, "the workspace has ontologies")
	_, err = svc.DeleteWorkspace(ctx, &directoryv1.DeleteWorkspaceRequest{Id: test.GetId()})
	wantCode(t, err, codes.FailedPrecondition, "the workspace has ontologies")
	if status, _, deleted := rowOf(t, test.GetId()); status != directory.StatusActive || deleted || len(data.emptied) != 0 || len(data.stopped) != 0 {
		t.Fatalf("refused: %s, deleted %v, emptied %v, stopped %v", status, deleted, data.emptied, data.stopped)
	}
	if len(data.released) != 1 || len(data.released[0]) != 1 || data.released[0][0] != tenant.ID {
		t.Fatalf("released %v", data.released)
	}
	data.refuse = nil
	data.stopErr = status.Error(codes.FailedPrecondition, "a sync is queued or running")
	_, err = svc.DeleteWorkspace(ctx, &directoryv1.DeleteWorkspaceRequest{Id: test.GetId()})
	wantCode(t, err, codes.FailedPrecondition, "a sync is queued or running")
	if status, _, _ := rowOf(t, test.GetId()); status != directory.StatusActive || len(data.emptied) != 0 {
		t.Fatalf("stop refused: %s, emptied %v", status, data.emptied)
	}
	data.stopErr = nil
	data.refuse = errors.New("the database went away")
	_, err = svc.DeleteWorkspace(ctx, &directoryv1.DeleteWorkspaceRequest{Id: test.GetId()})
	wantCode(t, err, codes.Internal, "the database went away")
	if len(data.released) != 2 {
		t.Fatalf("an error that is no refusal released %v", data.released)
	}
	data.refuse = nil

	// A sync that started as it was marked deleting is waited for.
	data.busy = 2
	got, err := svc.DeleteWorkspace(ctx, &directoryv1.DeleteWorkspaceRequest{Id: test.GetId()})
	if err != nil {
		t.Fatal(err)
	}
	if got.GetId() != test.GetId() || got.GetSlug() != "connector-test" || got.GetStatus() != directoryv1.ResourceStatus_RESOURCE_STATUS_DELETED ||
		got.GetTimestamps().GetDeletedAt() == nil {
		t.Fatalf("deleted = %v", got)
	}
	if tenants := data.tenants[test.GetId()]; !data.stopped[test.GetId()] || len(tenants) != 1 || tenants[0] != tenant.ID {
		t.Fatalf("stopped %v, with databases %v", data.stopped, data.tenants)
	}
	// Its project and database are deleted with it, and give their slugs
	// back.
	if got, err := st.Tenant(ctx, tenant.ID); err != nil || !got.Deleted() || got.Slug != "~"+tenant.ID {
		t.Fatalf("tenant = %+v, %v", got, err)
	}
	if got, err := st.Project(ctx, project.ID); err != nil || got.DeletedAt == nil || got.Slug != "~"+project.ID {
		t.Fatalf("project = %+v, %v", got, err)
	}
	if len(data.emptied) != 3 {
		t.Fatalf("emptied %v", data.emptied)
	}
	// Its row is deleted as Foundry's store reads it (store.Workspaces),
	// and gives its slug back.
	if status, slug, deleted := rowOf(t, test.GetId()); status != directory.StatusDeleted || !deleted || slug != "~"+test.GetId() {
		t.Fatalf("row = %s, %s, deleted %v", status, slug, deleted)
	}
	// It is gone from every read, and its agents' keys sign in no more.
	_, err = svc.GetWorkspace(ctx, &directoryv1.GetWorkspaceRequest{Id: test.GetId()})
	wantCode(t, err, codes.NotFound, "workspace not found")
	list, err := svc.ListWorkspaces(ctx, &directoryv1.ListWorkspacesRequest{})
	if err != nil || len(list.GetWorkspaces()) != 1 || list.GetWorkspaces()[0].GetId() != kept.GetId() {
		t.Fatalf("list = %v, %v", list, err)
	}
	me, err := svc.Whoami(ctx, &directoryv1.WhoamiRequest{})
	if err != nil || len(me.GetWorkspaces()) != 1 || me.GetWorkspaces()[0].GetWorkspaceId() != kept.GetId() {
		t.Fatalf("whoami = %v, %v", me, err)
	}
	if _, err := st.AuthenticateServiceCredential(ctx, testKey); !errors.Is(err, foundrystore.ErrNotFound) {
		t.Fatalf("the deleted workspace's key = %v", err)
	}
	// The other workspace, and its key, are as they were.
	if again, err := svc.GetWorkspace(ctx, &directoryv1.GetWorkspaceRequest{Id: kept.GetId()}); err != nil || !proto.Equal(again, kept) {
		t.Fatalf("kept = %v, %v; want %v", again, err, kept)
	}
	if c, err := st.AuthenticateServiceCredential(ctx, keptKey); err != nil || c.WorkspaceID != kept.GetId() {
		t.Fatalf("the kept workspace's key = %v, %v", c, err)
	}
	// Its slug is free for a new workspace, which is another.
	if again := createWorkspace(t, ctx, svc, "connector-test"); again.GetId() == test.GetId() {
		t.Fatal("a new workspace took the deleted one's id")
	}

	_, err = svc.DeleteWorkspace(ctx, &directoryv1.DeleteWorkspaceRequest{Id: test.GetId()})
	wantCode(t, err, codes.FailedPrecondition, "is already deleted")
	_, err = svc.DeleteWorkspace(ctx, &directoryv1.DeleteWorkspaceRequest{Id: "01J00000000000000000000000"})
	wantCode(t, err, codes.NotFound, "workspace not found")
	_, err = svc.DeleteWorkspace(ctx, &directoryv1.DeleteWorkspaceRequest{})
	wantCode(t, err, codes.InvalidArgument, "id is required")
}

// A sync still running after the waits leaves the workspace being deleted,
// and the next delete goes on from there, without stopping it again.
func TestDeleteWorkspaceGoesOn(t *testing.T) {
	defer directory.SetEmptyWait(time.Millisecond)()
	st := needDB(t)
	svc := newService(st, "")
	ctx := asOwner(t, st)
	w := createWorkspace(t, ctx, svc, "acme")
	data := &fakeData{busy: 5}
	svc.EnableDeletes(data)

	_, err := svc.DeleteWorkspace(ctx, &directoryv1.DeleteWorkspaceRequest{Id: w.GetId()})
	wantCode(t, err, codes.Aborted, "delete it again once the sync ends")
	if status, slug, deleted := rowOf(t, w.GetId()); status != directory.StatusDeleting || deleted || slug != "acme" {
		t.Fatalf("row = %s, %s, deleted %v", status, slug, deleted)
	}
	if len(data.emptied) != 5 {
		t.Fatalf("emptied %d times", len(data.emptied))
	}
	_, err = svc.GetWorkspace(ctx, &directoryv1.GetWorkspaceRequest{Id: w.GetId()})
	if err != nil {
		t.Fatalf("a workspace being deleted is still read: %v", err)
	}

	// What holds it back is checked again on the next delete: a refusal
	// makes it live again, so what holds it can be deleted first.
	data.refuse = status.Error(codes.FailedPrecondition, "the workspace has ontologies")
	_, err = svc.DeleteWorkspace(ctx, &directoryv1.DeleteWorkspaceRequest{Id: w.GetId()})
	wantCode(t, err, codes.FailedPrecondition, "the workspace has ontologies")
	if status, _, deleted := rowOf(t, w.GetId()); status != directory.StatusActive || deleted || len(data.emptied) != 5 {
		t.Fatalf("refused again: %s, deleted %v, emptied %d times", status, deleted, len(data.emptied))
	}
	data.refuse, data.busy = nil, 5
	_, err = svc.DeleteWorkspace(ctx, &directoryv1.DeleteWorkspaceRequest{Id: w.GetId()})
	wantCode(t, err, codes.Aborted, "delete it again once the sync ends")

	data.stopped = nil
	data.stopErr = errors.New("stop isn't asked twice")
	got, err := svc.DeleteWorkspace(ctx, &directoryv1.DeleteWorkspaceRequest{Id: w.GetId()})
	if err != nil || got.GetStatus() != directoryv1.ResourceStatus_RESOURCE_STATUS_DELETED {
		t.Fatalf("deleted = %v, %v", got, err)
	}
	if status, _, deleted := rowOf(t, w.GetId()); status != directory.StatusDeleted || !deleted {
		t.Fatalf("row = %s, deleted %v", status, deleted)
	}

	// A call that ends while it waits for the sync ends there, the
	// workspace left being deleted for the next.
	other := createWorkspace(t, ctx, svc, "globex")
	cancelled, cancel := context.WithCancel(ctx)
	defer cancel()
	data.stopErr, data.busy, data.emptied, data.emptying = nil, 5, nil, cancel
	_, err = svc.DeleteWorkspace(cancelled, &directoryv1.DeleteWorkspaceRequest{Id: other.GetId()})
	if status.Code(err) != codes.Canceled || len(data.emptied) != 1 {
		t.Fatalf("cancelled = %v, emptied %d times", err, len(data.emptied))
	}
	if status, _, deleted := rowOf(t, other.GetId()); status != directory.StatusDeleting || deleted {
		t.Fatalf("row = %s, deleted %v", status, deleted)
	}
}

// What was made in the workspace while its delete went on (a call that
// passed its check just before the workspace was marked deleting) is found
// as the delete ends: the workspace is live again, not deleted with it.
func TestDeleteWorkspaceChecksAgainAtTheEnd(t *testing.T) {
	st := needDB(t)
	svc := newService(st, "")
	ctx := asOwner(t, st)
	w := createWorkspace(t, ctx, svc, "acme")
	project, err := st.CreateProject(ctx, w.GetId(), "default", "Default")
	if err != nil {
		t.Fatal(err)
	}
	tenant, err := st.CreateTenant(ctx, project, "sales", "sales")
	if err != nil {
		t.Fatal(err)
	}
	data := &fakeData{holdsAt: 2}
	svc.EnableDeletes(data)
	_, err = svc.DeleteWorkspace(ctx, &directoryv1.DeleteWorkspaceRequest{Id: w.GetId()})
	wantCode(t, err, codes.FailedPrecondition, "an ontology was made meanwhile")
	if status, slug, deleted := rowOf(t, w.GetId()); status != directory.StatusActive || deleted || slug != "acme" || len(data.emptied) != 1 {
		t.Fatalf("row = %s, %s, deleted %v, emptied %v", status, slug, deleted, data.emptied)
	}
	if len(data.released) != 1 || len(data.released[0]) != 1 || data.released[0][0] != tenant.ID {
		t.Fatalf("released %v", data.released)
	}
	if got, err := st.Tenant(ctx, tenant.ID); err != nil || got.Deleted() || got.Slug != "sales" {
		t.Fatalf("tenant = %+v, %v", got, err)
	}
	// Once it is gone, the delete is done.
	if got, err := svc.DeleteWorkspace(ctx, &directoryv1.DeleteWorkspaceRequest{Id: w.GetId()}); err != nil ||
		got.GetStatus() != directoryv1.ResourceStatus_RESOURCE_STATUS_DELETED {
		t.Fatalf("deleted = %v, %v", got, err)
	}
}

// A team install has one workspace, which it never deletes.
func TestTeamInstallDeletesNoWorkspace(t *testing.T) {
	st := needDB(t)
	svc := newService(st, "")
	ctx := asOwner(t, st)
	w := createWorkspace(t, ctx, svc, "acme")
	svc.EnableDeletes(&fakeData{})
	svc.EnableTeam(directory.TeamPolicy{}, "Acme")
	_, err := svc.DeleteWorkspace(ctx, &directoryv1.DeleteWorkspaceRequest{Id: w.GetId()})
	wantCode(t, err, codes.FailedPrecondition, "this install has one workspace")
	if got, err := st.Workspace(ctx, w.GetId()); err != nil || !got.Live() {
		t.Fatalf("workspace = %v, %v", got, err)
	}
}

func TestListWorkspacesPages(t *testing.T) {
	st := needDB(t)
	svc := newService(st, "")
	ctx := asOwner(t, st)
	var made []string
	for _, slug := range []string{"a", "b", "c"} {
		made = append(made, createWorkspace(t, ctx, svc, slug).GetId())
	}

	first, err := svc.ListWorkspaces(ctx, &directoryv1.ListWorkspacesRequest{Page: &directoryv1.Page{Size: 2}})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.GetWorkspaces()) != 2 || first.GetWorkspaces()[0].GetId() != made[2] || first.GetNextPageToken() == "" {
		t.Fatalf("first page = %v", first)
	}
	rest, err := svc.ListWorkspaces(ctx, &directoryv1.ListWorkspacesRequest{Page: &directoryv1.Page{Size: 2, Token: first.GetNextPageToken()}})
	if err != nil {
		t.Fatal(err)
	}
	if len(rest.GetWorkspaces()) != 1 || rest.GetWorkspaces()[0].GetId() != made[0] || rest.GetNextPageToken() != "" {
		t.Fatalf("last page = %v", rest)
	}
	// A size past 200 is the default page, which holds them all.
	all, err := svc.ListWorkspaces(ctx, &directoryv1.ListWorkspacesRequest{Page: &directoryv1.Page{Size: 1000}})
	if err != nil || len(all.GetWorkspaces()) != 3 {
		t.Fatalf("all = %v, %v", all, err)
	}
	_, err = svc.ListWorkspaces(ctx, &directoryv1.ListWorkspacesRequest{Page: &directoryv1.Page{Token: "not-a-token"}})
	wantCode(t, err, codes.InvalidArgument, "invalid page token")
}

func TestProjects(t *testing.T) {
	st := needDB(t)
	svc := newService(st, "")
	ctx := asOwner(t, st)
	ws := createWorkspace(t, ctx, svc, "acme").GetId()
	other := createWorkspace(t, ctx, svc, "globex").GetId()

	create := func(slug, name string) *directoryv1.Project {
		t.Helper()
		p, err := svc.CreateProject(ctx, &directoryv1.CreateProjectRequest{WorkspaceId: ws, Slug: slug, DisplayName: name})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	// A slug the workspace has gets the next free suffix, and its name too.
	crm := create("crm", "CRM")
	crm2 := create("crm", "CRM")
	crm3 := create("CRM", "CRM")
	for p, want := range map[*directoryv1.Project][2]string{crm: {"crm", "CRM"}, crm2: {"crm-2", "CRM 2"}, crm3: {"CRM-3", "CRM 3"}} {
		if p.GetSlug() != want[0] || p.GetDisplayName() != want[1] || p.GetWorkspaceId() != ws {
			t.Fatalf("project = %v, want %v", p, want)
		}
	}
	// Another workspace's slugs are its own; no name is the slug.
	if p, err := svc.CreateProject(ctx, &directoryv1.CreateProjectRequest{WorkspaceId: other, Slug: "crm"}); err != nil || p.GetSlug() != "crm" || p.GetDisplayName() != "crm" {
		t.Fatalf("other = %v, %v", p, err)
	}
	// A suffix keeps the slug within its length.
	long := create(strings.Repeat("s", 64), "Long")
	if again := create(strings.Repeat("s", 64), "Long"); len(again.GetSlug()) != 64 || again.GetSlug() == long.GetSlug() {
		t.Fatalf("suffixed slug = %q", again.GetSlug())
	}

	list, err := svc.ListProjects(ctx, &directoryv1.ListProjectsRequest{WorkspaceId: ws})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.GetProjects()) != 5 || list.GetProjects()[2].GetId() != crm3.GetId() {
		t.Fatalf("projects = %v", list)
	}
	// A deleted project is not listed.
	if _, err := testDB.Exec(`UPDATE projects SET deleted_at = NOW(6) WHERE id = ?`, crm.GetId()); err != nil {
		t.Fatal(err)
	}
	if list, err := svc.ListProjects(ctx, &directoryv1.ListProjectsRequest{WorkspaceId: ws}); err != nil || len(list.GetProjects()) != 4 {
		t.Fatalf("projects after delete = %v, %v", list, err)
	}

	_, err = svc.CreateProject(ctx, &directoryv1.CreateProjectRequest{WorkspaceId: "01J00000000000000000000000", Slug: "x"})
	wantCode(t, err, codes.NotFound, "workspace not found")
	_, err = svc.CreateProject(ctx, &directoryv1.CreateProjectRequest{WorkspaceId: ws})
	wantCode(t, err, codes.InvalidArgument, "slug is required")
	_, err = svc.CreateProject(ctx, &directoryv1.CreateProjectRequest{Slug: "x"})
	wantCode(t, err, codes.InvalidArgument, "workspace_id is required")
	_, err = svc.ListProjects(ctx, &directoryv1.ListProjectsRequest{})
	wantCode(t, err, codes.InvalidArgument, "workspace_id is required")
}

func TestTenants(t *testing.T) {
	st := needDB(t)
	svc := newService(st, "")
	ctx := asOwner(t, st)
	ws := createWorkspace(t, ctx, svc, "acme").GetId()
	project, err := svc.CreateProject(ctx, &directoryv1.CreateProjectRequest{WorkspaceId: ws, Slug: "crm", DisplayName: "CRM"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := svc.CreateProject(ctx, &directoryv1.CreateProjectRequest{WorkspaceId: ws, Slug: "ops", DisplayName: "Ops"})
	if err != nil {
		t.Fatal(err)
	}

	made, err := svc.CreateTenant(ctx, &directoryv1.CreateTenantRequest{ProjectId: project.GetId(), Name: " Shop ", Slug: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	tn := made.GetTenant()
	if tn.GetName() != "Shop" || tn.GetSlug() != "shop" || tn.GetWorkspaceId() != ws || tn.GetProjectId() != project.GetId() ||
		tn.GetStatus() != directoryv1.ResourceStatus_RESOURCE_STATUS_ACTIVE || tn.GetQueryState() != directoryv1.TenantQueryState_TENANT_QUERY_STATE_ENABLED {
		t.Fatalf("tenant = %v", tn)
	}
	// A slug is the install's: another project cannot take it.
	_, err = svc.CreateTenant(ctx, &directoryv1.CreateTenantRequest{ProjectId: other.GetId(), Name: "Shop", Slug: "shop"})
	wantCode(t, err, codes.AlreadyExists, `"shop" already exists`)

	second, err := svc.CreateTenant(ctx, &directoryv1.CreateTenantRequest{ProjectId: project.GetId(), Name: "Billing", Slug: "billing"})
	if err != nil {
		t.Fatal(err)
	}
	// Deleted databases are listed too, newest first.
	if _, err := testDB.Exec(`UPDATE tenants SET deleted_at = NOW(6), status = 'deleted' WHERE id = ?`, tn.GetId()); err != nil {
		t.Fatal(err)
	}
	list, err := svc.ListTenants(ctx, &directoryv1.ListTenantsRequest{ProjectId: project.GetId()})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.GetTenants()) != 2 || list.GetTenants()[0].GetId() != second.GetTenant().GetId() ||
		list.GetTenants()[1].GetStatus() != directoryv1.ResourceStatus_RESOURCE_STATUS_DELETED || list.GetTenants()[1].GetTimestamps().GetDeletedAt() == nil {
		t.Fatalf("tenants = %v", list)
	}

	for name, tc := range map[string]struct {
		req  *directoryv1.CreateTenantRequest
		code codes.Code
		msg  string
	}{
		"no project":      {&directoryv1.CreateTenantRequest{Name: "n", Slug: "s"}, codes.InvalidArgument, "project_id is required"},
		"no name":         {&directoryv1.CreateTenantRequest{ProjectId: project.GetId(), Slug: "s"}, codes.InvalidArgument, "name is required"},
		"no slug":         {&directoryv1.CreateTenantRequest{ProjectId: project.GetId(), Name: "n"}, codes.InvalidArgument, "slug is required"},
		"long name":       {&directoryv1.CreateTenantRequest{ProjectId: project.GetId(), Name: strings.Repeat("n", 129), Slug: "s"}, codes.InvalidArgument, "at most 128"},
		"long slug":       {&directoryv1.CreateTenantRequest{ProjectId: project.GetId(), Name: "n", Slug: strings.Repeat("s", 65)}, codes.InvalidArgument, "at most 64"},
		"unknown project": {&directoryv1.CreateTenantRequest{ProjectId: "01J00000000000000000000000", Name: "n", Slug: "s"}, codes.NotFound, "project not found"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := svc.CreateTenant(ctx, tc.req)
			wantCode(t, err, tc.code, tc.msg)
		})
	}

	// Neither a deleted project nor a deleted workspace takes a database.
	if _, err := testDB.Exec(`UPDATE projects SET deleted_at = NOW(6) WHERE id = ?`, other.GetId()); err != nil {
		t.Fatal(err)
	}
	_, err = svc.CreateTenant(ctx, &directoryv1.CreateTenantRequest{ProjectId: other.GetId(), Name: "n", Slug: "s"})
	wantCode(t, err, codes.FailedPrecondition, "project is deleted")
	if _, err := testDB.Exec(`UPDATE workspaces SET status = 'deleting' WHERE id = ?`, ws); err != nil {
		t.Fatal(err)
	}
	_, err = svc.CreateTenant(ctx, &directoryv1.CreateTenantRequest{ProjectId: project.GetId(), Name: "n", Slug: "s"})
	wantCode(t, err, codes.FailedPrecondition, "workspace is deleted")

	_, err = svc.ListTenants(ctx, &directoryv1.ListTenantsRequest{})
	wantCode(t, err, codes.InvalidArgument, "project_id is required")
}

func TestExecuteDatabaseReadQuery(t *testing.T) {
	st := needDB(t)
	var got *http.Request
	var gotBody string
	helix := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		if strings.Contains(gotBody, "huge") {
			_, _ = w.Write([]byte(strings.Repeat("x", directory.MaxQueryResponseBytes+1)))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write([]byte(`{"rows":[]}`))
	}))
	defer helix.Close()
	svc := newService(st, helix.URL+"/")
	ctx := asOwner(t, st)
	ws := createWorkspace(t, ctx, svc, "acme").GetId()
	project, err := svc.CreateProject(ctx, &directoryv1.CreateProjectRequest{WorkspaceId: ws, Slug: "crm"})
	if err != nil {
		t.Fatal(err)
	}
	made, err := svc.CreateTenant(ctx, &directoryv1.CreateTenantRequest{ProjectId: project.GetId(), Name: "Shop", Slug: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	tenant := made.GetTenant().GetId()
	query := func(tenantID, body string) (*directoryv1.ExecuteDatabaseReadQueryResponse, error) {
		return svc.ExecuteDatabaseReadQuery(ctx, &directoryv1.ExecuteDatabaseReadQueryRequest{
			Database: &directoryv1.DatabaseReference{TenantId: tenantID}, QueryJson: []byte(body),
		})
	}

	// The database's answer comes back as it gave it; the request goes to
	// /v2/query for the tenant, with no key.
	read := `{"request_type":"read","query":{"q":1}}`
	resp, err := query(tenant, read)
	if err != nil {
		t.Fatal(err)
	}
	if resp.GetStatusCode() != http.StatusTeapot || string(resp.GetResponseJson()) != `{"rows":[]}` || resp.GetContentType() != "application/json" {
		t.Fatalf("response = %v", resp)
	}
	if got.URL.Path != "/v2/query" || got.Header.Get("X-Helix-Tenant-ID") != tenant || got.Header.Get("Authorization") != "" ||
		gotBody != `{"query":{"q":1},"request_type":"read"}` {
		t.Fatalf("request = %s %v %q", got.URL, got.Header, gotBody)
	}

	_, err = svc.ExecuteDatabaseReadQuery(ctx, &directoryv1.ExecuteDatabaseReadQueryRequest{})
	wantCode(t, err, codes.InvalidArgument, "database is required")
	_, err = query("", read)
	wantCode(t, err, codes.InvalidArgument, "variant is required")
	_, err = query(tenant, `{"request_type":"read"}`)
	wantCode(t, err, codes.InvalidArgument, "valid v3 query request")
	// A write hidden behind a duplicate, another case or the camelCase alias
	// never reaches the database.
	for _, write := range []string{
		`{"request_type":"write","query":{}}`,
		`{"request_type":"write","Request_Type":"read","query":{}}`,
		`{"request_type":"read","requestType":"write","query":{}}`,
		`{"request_type":["read"],"query":{}}`,
	} {
		_, err = query(tenant, write)
		wantCode(t, err, codes.InvalidArgument, `must be "read"`)
	}
	_, err = query(tenant, `{"request_type":"read","request_type":"write","query":{}}`)
	wantCode(t, err, codes.InvalidArgument, `must be "read"`)
	if _, err = query(tenant, `{"request_type":"write","request_type":"read","query":{}}`); err != nil {
		t.Fatal(err)
	}
	if gotBody != `{"query":{},"request_type":"read"}` {
		t.Fatalf("forwarded %q, want the checked request alone", gotBody)
	}
	_, err = query(tenant, `{"request_type":"read","query":"`+strings.Repeat("x", directory.MaxQueryRequestBytes)+`"}`)
	wantCode(t, err, codes.ResourceExhausted, "request exceeds")
	_, err = query(tenant, `{"request_type":"read","query":"huge"}`)
	wantCode(t, err, codes.ResourceExhausted, "response exceeds")
	_, err = query("01J00000000000000000000000", read)
	wantCode(t, err, codes.NotFound, "tenant not found")

	if _, err := testDB.Exec(`UPDATE tenants SET deleted_at = NOW(6) WHERE id = ?`, tenant); err != nil {
		t.Fatal(err)
	}
	_, err = query(tenant, read)
	wantCode(t, err, codes.FailedPrecondition, "is deleted")

	// A database that does not answer is Unavailable, and says no more.
	if _, err := testDB.Exec(`UPDATE tenants SET deleted_at = NULL WHERE id = ?`, tenant); err != nil {
		t.Fatal(err)
	}
	helix.Close()
	_, err = query(tenant, read)
	wantCode(t, err, codes.Unavailable, "database query broker is unavailable")
}
