package local

import (
	"context"
	"errors"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/host/local/directory"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/store"
)

// Directory is what the ports read of the install's directory;
// *directory.Store is it.
type Directory interface {
	AuthenticateServiceCredential(ctx context.Context, token string) (directory.ServiceCredential, error)
	Owner(ctx context.Context) (directory.User, error)
	User(ctx context.Context, id string) (directory.User, error)
	Workspace(ctx context.Context, id string) (directory.Workspace, error)
	Project(ctx context.Context, id string) (directory.Project, error)
	Tenant(ctx context.Context, id string) (directory.Tenant, error)
	TenantsByID(ctx context.Context, ids []string) ([]directory.Tenant, error)
}

var _ Directory = (*directory.Store)(nil)

// Databases are the install's databases (ports.Databases), every one on
// the HelixDB at HelixURL.
type Databases struct {
	Directory Directory
	// HelixURL is the HelixDB's origin, such as http://helix:8080.
	HelixURL string
}

var _ ports.Databases = Databases{}

func (d Databases) Get(ctx context.Context, tenantID string) (ports.Database, error) {
	t, err := d.Directory.Tenant(ctx, tenantID)
	if err != nil {
		return ports.Database{}, err
	}
	return database(t), nil
}

// queryLimit is the rate an install gives every database's readers. No
// gateway stands before its HelixDB, and the directory's reads have no limit
// of their own, so this only keeps one open page from asking of the machine
// more than it can read at once: the rate of the largest hosted plan.
var queryLimit = ports.QueryLimit{RequestsPerSecond: 20, Burst: 40}

func (d Databases) List(ctx context.Context, tenantIDs []string) (map[string]ports.Database, error) {
	tenants, err := d.Directory.TenantsByID(ctx, tenantIDs)
	if err != nil {
		return nil, err
	}
	out := make(map[string]ports.Database, len(tenants))
	for _, t := range tenants {
		db, limit := database(t), queryLimit
		db.QueryLimit = &limit
		out[t.ID] = db
	}
	return out, nil
}

func database(t directory.Tenant) ports.Database {
	return ports.Database{
		TenantID: t.ID, WorkspaceID: t.WorkspaceID, ProjectID: t.ProjectID, Name: t.Name,
		Deleted: t.DeletedAt != nil, Retired: t.Status == directory.StatusDeleted,
	}
}

// Live is the database unless it is absent or deleted (NotFound) or its
// project is deleted (FailedPrecondition). A standalone install never
// pauses a database's queries.
func (d Databases) Live(ctx context.Context, tenantID string) (ports.Database, error) {
	db, err := d.Get(ctx, tenantID)
	if errors.Is(err, store.ErrNotFound) || err == nil && (db.Deleted || db.Retired) {
		return ports.Database{}, status.Error(codes.NotFound, "tenant not found")
	}
	if err != nil {
		return ports.Database{}, status.Errorf(codes.Internal, "get tenant: %v", err)
	}
	p, err := d.Directory.Project(ctx, db.ProjectID)
	if errors.Is(err, store.ErrNotFound) || err == nil && p.DeletedAt != nil {
		return ports.Database{}, status.Error(codes.FailedPrecondition, "the database's project is deleted")
	}
	if err != nil {
		return ports.Database{}, status.Errorf(codes.Internal, "get project: %v", err)
	}
	return db, nil
}

// Endpoint is path on the install's HelixDB, for a database that is not
// deleted.
func (d Databases) Endpoint(ctx context.Context, tenantID, path string) (string, error) {
	if path == "" || path[0] != '/' {
		return "", status.Error(codes.Internal, "invalid database route")
	}
	db, err := d.Get(ctx, tenantID)
	if errors.Is(err, store.ErrNotFound) || err == nil && (db.Deleted || db.Retired) {
		return "", status.Error(codes.NotFound, "tenant not found")
	}
	if err != nil {
		return "", status.Errorf(codes.Unavailable, "resolve database: %v", err)
	}
	return strings.TrimSuffix(d.HelixURL, "/") + path, nil
}

// GraphReader runs the API's read queries as the directory's own
// ExecuteDatabaseReadQuery does, with its checks and limits.
type GraphReader struct{ Directory *directory.Service }

var _ ports.GraphReader = GraphReader{}

func (g GraphReader) ReadQuery(ctx context.Context, tenantID string, query []byte) (int, []byte, error) {
	resp, err := g.Directory.ReadQuery(ctx, tenantID, query)
	if err != nil {
		return 0, nil, err
	}
	return resp.StatusCode, resp.Body, nil
}

// portsRole is a team role as Foundry's ports name it.
func portsRole(r directory.Role) ports.Role {
	switch r {
	case directory.RoleOwner:
		return ports.RoleOwner
	case directory.RoleAdmin:
		return ports.RoleAdmin
	case directory.RoleMember:
		return ports.RoleMember
	}
	return ports.RoleNone
}

// People is the install's one person, the owner (ports.People); on a team
// install (Team), its members by the roles they hold.
type People struct {
	Directory Directory
	Team      bool
}

var _ ports.People = People{}

// teamMember is a team install's member userID, in a live workspace.
func (p People) teamMember(ctx context.Context, workspaceID, userID string) (directory.User, bool) {
	if userID == "" {
		return directory.User{}, false
	}
	u, err := p.Directory.User(ctx, userID)
	if err != nil || u.Issuer == "" || u.RemovedAt != nil || !u.Role.Valid() {
		return directory.User{}, false
	}
	w, err := p.Directory.Workspace(ctx, workspaceID)
	return u, err == nil && w.Live()
}

// MayManageAI is true for the owner in a workspace that is live: they may
// do everything the install serves. On a team install it is true for those
// whose role may change the model provider (owners).
func (p People) MayManageAI(ctx context.Context, workspaceID, userID string) bool {
	if p.Team {
		u, ok := p.teamMember(ctx, workspaceID, userID)
		return ok && rolePermissions[u.Role][permAI]
	}
	owner, err := p.Directory.Owner(ctx)
	if err != nil || userID == "" || owner.ID != userID {
		return false
	}
	w, err := p.Directory.Workspace(ctx, workspaceID)
	return err == nil && w.Live()
}

// DisplayName is the user's name, else their email.
func (p People) DisplayName(ctx context.Context, userID string) (string, error) {
	u, err := p.Directory.User(ctx, userID)
	if err != nil {
		return "", err
	}
	if u.DisplayName != "" {
		return u.DisplayName, nil
	}
	return u.Email, nil
}

// Member is the owner's membership of a live workspace of the install,
// with the owner's email; the install has no one else.
func (p People) Member(ctx context.Context, workspaceID, userID string) (ports.Member, error) {
	if p.Team {
		// Every team member may query every project's databases, so grants
		// can't narrow what they read (RawAccess). The email is the one the
		// identity provider verified at sign-in.
		u, ok := p.teamMember(ctx, workspaceID, userID)
		if !ok {
			return ports.Member{}, nil
		}
		return ports.Member{Role: portsRole(u.Role), RawAccess: true, Email: u.Email}, nil
	}
	owner, err := p.Directory.Owner(ctx)
	if err != nil {
		return ports.Member{}, err
	}
	if w, err := p.Directory.Workspace(ctx, workspaceID); err != nil || !w.Live() || userID == "" || owner.ID != userID {
		return ports.Member{}, nil
	}
	return ports.Member{Role: ports.RoleOwner, RawAccess: true, Email: owner.Email}, nil
}
