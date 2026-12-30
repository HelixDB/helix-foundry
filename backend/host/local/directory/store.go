// Package directory is a standalone Foundry install's directory: its one
// owner, the workspaces they make, and the projects and databases (tenants)
// ontologies load into, on tables of its own (package migrations). Service
// serves them as helix.foundry.directory.v1.DirectoryService, the routes the
// Foundry site calls of a hosted control plane, with the same JSON.
//
// The owner is a member, and the owner, of every workspace: nobody else
// signs in to a standalone install.
package directory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	gomysql "github.com/go-sql-driver/mysql"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/store"
)

// OwnerEmail is the owner's address. A standalone install sends no mail.
const OwnerEmail = "owner@localhost"

// ownerName is the name the owner is shown by.
const ownerName = "Owner"

// The statuses of a workspace or database row. Foundry's store treats a
// workspace that is deleting or deleted as gone (store.Workspaces).
const (
	StatusActive   = "active"
	StatusDeleting = "deleting"
	StatusDeleted  = "deleted"
)

// User is a row of users: the owner, or on a team install a person who
// signed in with the identity provider (Issuer and Subject set).
type User struct {
	ID          string
	Email       string
	DisplayName string
	// Role is a team member's role; a standalone install doesn't read it.
	Role      Role
	Issuer    string
	Subject   string
	CreatedAt time.Time
	UpdatedAt time.Time
	// RemovedAt is when a team member was removed: they can't sign in.
	RemovedAt *time.Time
}

// Workspace is a row of workspaces.
type Workspace struct {
	ID          string
	Slug        string
	DisplayName string
	Region      string
	Status      string
	CreatedAt   time.Time
	UpdatedAt   time.Time
	DeletedAt   *time.Time
}

// Live reports whether the workspace is neither deleted nor being deleted.
func (w Workspace) Live() bool {
	return w.DeletedAt == nil && w.Status != StatusDeleting && w.Status != StatusDeleted
}

// Project is a row of projects.
type Project struct {
	ID          string
	WorkspaceID string
	Slug        string
	DisplayName string
	CreatedAt   time.Time
	UpdatedAt   time.Time
	DeletedAt   *time.Time
}

// Tenant is a row of tenants: a database on the install's HelixDB.
type Tenant struct {
	ID          string
	WorkspaceID string
	ProjectID   string
	Name        string
	Slug        string
	Status      string
	CreatedAt   time.Time
	UpdatedAt   time.Time
	DeletedAt   *time.Time
}

// Deleted reports whether the database's deletion was recorded.
func (t Tenant) Deleted() bool { return t.DeletedAt != nil || t.Status == StatusDeleted }

// Store is the directory's tables. Its lookups return store.ErrNotFound for
// a row that is absent.
type Store struct{ db *sql.DB }

// NewStore is the directory on db, migrated (package migrations).
func NewStore(db *sql.DB) *Store { return &Store{db: db} }

// SeedOwner writes the owner's row unless it is there already: every start
// runs it.
func (s *Store) SeedOwner(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO users (id, email, display_name) VALUES (?, ?, ?)
ON DUPLICATE KEY UPDATE id = id`, id.New(), OwnerEmail, ownerName)
	if err != nil {
		return fmt.Errorf("seed owner: %w", err)
	}
	return nil
}

const userColumns = `id, email, display_name, role, COALESCE(issuer, ''), COALESCE(subject, ''), created_at, updated_at, removed_at`

func scanUser(row scanner) (User, error) {
	var u User
	var role string
	var removed sql.NullTime
	err := row.Scan(&u.ID, &u.Email, &u.DisplayName, &role, &u.Issuer, &u.Subject, &u.CreatedAt, &u.UpdatedAt, &removed)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, store.ErrNotFound
	}
	u.Role = Role(role)
	if removed.Valid {
		u.RemovedAt = &removed.Time
	}
	return u, err
}

// Owner is the owner's row.
func (s *Store) Owner(ctx context.Context) (User, error) {
	return scanUser(s.db.QueryRowContext(ctx, `SELECT `+userColumns+` FROM users WHERE email = ?`, OwnerEmail))
}

// User is the user with id.
func (s *Store) User(ctx context.Context, id string) (User, error) {
	return scanUser(s.db.QueryRowContext(ctx, `SELECT `+userColumns+` FROM users WHERE id = ?`, id))
}

const workspaceColumns = `id, slug, display_name, region, status, created_at, updated_at, deleted_at`

type scanner interface{ Scan(dest ...any) error }

func scanWorkspace(row scanner) (Workspace, error) {
	var w Workspace
	var deleted sql.NullTime
	err := row.Scan(&w.ID, &w.Slug, &w.DisplayName, &w.Region, &w.Status, &w.CreatedAt, &w.UpdatedAt, &deleted)
	if errors.Is(err, sql.ErrNoRows) {
		return Workspace{}, store.ErrNotFound
	}
	if deleted.Valid {
		w.DeletedAt = &deleted.Time
	}
	return w, err
}

// Workspace is the workspace with id, deleted or not.
func (s *Store) Workspace(ctx context.Context, id string) (Workspace, error) {
	return scanWorkspace(s.db.QueryRowContext(ctx, `SELECT `+workspaceColumns+` FROM workspaces WHERE id = ?`, id))
}

// ListWorkspaces lists up to limit live workspaces, newest first, after the
// one with id after (none: from the newest).
func (s *Store) ListWorkspaces(ctx context.Context, after string, limit int) ([]Workspace, error) {
	return list(ctx, s.db, scanWorkspace, "workspaces", workspaceColumns,
		`deleted_at IS NULL AND status NOT IN ('deleting', 'deleted')`, after, limit)
}

// AnyWorkspace reports whether the install has a workspace, deleted or not.
func (s *Store) AnyWorkspace(ctx context.Context) (bool, error) {
	var has bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM workspaces)`).Scan(&has)
	return has, err
}

// CreateWorkspace inserts w, active: store.ErrConflict when its slug is taken.
func (s *Store) CreateWorkspace(ctx context.Context, w Workspace) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO workspaces (id, slug, display_name, region, status) VALUES (?, ?, ?, ?, ?)`,
		w.ID, w.Slug, w.DisplayName, w.Region, StatusActive)
	if isDuplicate(err) {
		return store.ErrConflict
	}
	return err
}

// ErrWorkspaceDeleted refuses deleting a workspace that is deleted already.
var ErrWorkspaceDeleted = errors.New("directory: the workspace is deleted")

// DeleteGuard is what the store asks of Foundry as it marks a workspace
// deleting and deleted, in the transaction that holds the workspace's row.
type DeleteGuard interface {
	// Holds refuses, with a FailedPrecondition status, while the workspace
	// holds what must go before it (tenants are its databases' ids).
	Holds(ctx context.Context, tx *sql.Tx, workspaceID string, tenants []string) error
	// Stop stops Foundry's work for the workspace as it is marked deleting,
	// or refuses with a FailedPrecondition status.
	Stop(ctx context.Context, tx *sql.Tx, workspaceID string) error
}

// refused reports whether err is a guard's refusal.
func refused(err error) bool { return status.Code(err) == codes.FailedPrecondition }

// StartDeletingWorkspace marks the live workspace with id deleting, under
// its row's lock, once guard holds nothing back and has stopped Foundry's
// work for it (a refusal leaves it live). Foundry treats a workspace being
// deleted as gone (store.Workspaces). One being deleted already, a delete
// that stopped halfway, is checked again: guard's refusal makes it live
// again, so what holds it back can be deleted, and otherwise it goes on as
// it is. It returns the ids of the workspace's databases: store.ErrNotFound
// when it is absent, ErrWorkspaceDeleted when it is deleted.
func (s *Store) StartDeletingWorkspace(ctx context.Context, id string, guard DeleteGuard) ([]string, error) {
	var tenants []string
	var refusal error
	err := inTx(ctx, s.db, func(tx *sql.Tx) error {
		w, err := scanWorkspace(tx.QueryRowContext(ctx, `SELECT `+workspaceColumns+` FROM workspaces WHERE id = ? FOR UPDATE`, id))
		switch {
		case err != nil:
			return err
		case w.DeletedAt != nil || w.Status == StatusDeleted:
			return ErrWorkspaceDeleted
		}
		if tenants, err = workspaceTenants(ctx, tx, id); err != nil {
			return err
		}
		if err := guard.Holds(ctx, tx, id, tenants); err != nil {
			if w.Status == StatusDeleting && refused(err) {
				refusal = err
				return reviveWorkspace(ctx, tx, id)
			}
			return err
		}
		if w.Status == StatusDeleting {
			return nil
		}
		if err := guard.Stop(ctx, tx, id); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE workspaces SET status = ? WHERE id = ?`, StatusDeleting, id)
		return err
	})
	if err == nil {
		err = refusal
	}
	return tenants, err
}

// FinishDeletingWorkspace ends the delete of the workspace with id, being
// deleted, once guard holds nothing back (a refusal makes it live again):
// status deleted and deleted_at now, as a hosted control plane's delete
// ends, its projects and databases deleted with it, and their slugs given
// back for new ones to take. Their rows stay. It returns the workspace,
// deleted, as it was named, and the ids of its databases:
// store.ErrNotFound when it is absent, ErrWorkspaceDeleted when it is
// deleted already or not being deleted.
func (s *Store) FinishDeletingWorkspace(ctx context.Context, id string, guard DeleteGuard) (Workspace, []string, error) {
	var w Workspace
	var tenants []string
	var refusal error
	err := inTx(ctx, s.db, func(tx *sql.Tx) error {
		var err error
		w, err = scanWorkspace(tx.QueryRowContext(ctx, `SELECT `+workspaceColumns+` FROM workspaces WHERE id = ? FOR UPDATE`, id))
		if err != nil {
			return err
		}
		if w.DeletedAt != nil || w.Status != StatusDeleting {
			return ErrWorkspaceDeleted
		}
		if tenants, err = workspaceTenants(ctx, tx, id); err != nil {
			return err
		}
		// Something made while the delete went on (a call that passed its
		// check before the workspace was marked deleting) holds it back.
		if err := guard.Holds(ctx, tx, id, tenants); err != nil {
			if refused(err) {
				refusal = err
				return reviveWorkspace(ctx, tx, id)
			}
			return err
		}
		// A deleted row's slug is "~" and its id, which no live workspace's
		// can be (validSlug), so its own is free to reuse.
		for _, stmt := range []string{
			`UPDATE workspaces SET status = 'deleted', deleted_at = CURRENT_TIMESTAMP(6), slug = CONCAT('~', id) WHERE id = ?`,
			`UPDATE projects SET deleted_at = COALESCE(deleted_at, CURRENT_TIMESTAMP(6)), slug = CONCAT('~', id)
WHERE workspace_id = ?`,
			`UPDATE tenants SET status = 'deleted', deleted_at = COALESCE(deleted_at, CURRENT_TIMESTAMP(6)), slug = CONCAT('~', id)
WHERE workspace_id = ?`,
		} {
			if _, err := tx.ExecContext(ctx, stmt, id); err != nil {
				return err
			}
		}
		return tx.QueryRowContext(ctx, `SELECT updated_at, deleted_at FROM workspaces WHERE id = ?`, id).Scan(&w.UpdatedAt, &w.DeletedAt)
	})
	switch {
	case err != nil:
		return Workspace{}, nil, err
	case refusal != nil:
		return Workspace{}, tenants, refusal
	}
	w.Status = StatusDeleted
	return w, tenants, nil
}

// reviveWorkspace makes a workspace being deleted live again, in tx.
func reviveWorkspace(ctx context.Context, tx *sql.Tx, id string) error {
	_, err := tx.ExecContext(ctx, `UPDATE workspaces SET status = ? WHERE id = ? AND status = ?`, StatusActive, id, StatusDeleting)
	return err
}

// workspaceTenants returns the ids of a workspace's databases, deleted ones
// too, in tx.
func workspaceTenants(ctx context.Context, tx *sql.Tx, id string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM tenants WHERE workspace_id = ? ORDER BY id`, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var tenants []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		tenants = append(tenants, t)
	}
	return tenants, rows.Err()
}

const projectColumns = `id, workspace_id, slug, display_name, created_at, updated_at, deleted_at`

func scanProject(row scanner) (Project, error) {
	var p Project
	var deleted sql.NullTime
	err := row.Scan(&p.ID, &p.WorkspaceID, &p.Slug, &p.DisplayName, &p.CreatedAt, &p.UpdatedAt, &deleted)
	if errors.Is(err, sql.ErrNoRows) {
		return Project{}, store.ErrNotFound
	}
	if deleted.Valid {
		p.DeletedAt = &deleted.Time
	}
	return p, err
}

// Project is the project with id, deleted or not.
func (s *Store) Project(ctx context.Context, id string) (Project, error) {
	return scanProject(s.db.QueryRowContext(ctx, `SELECT `+projectColumns+` FROM projects WHERE id = ?`, id))
}

// ListProjects lists up to limit of a workspace's live projects, newest
// first, after the one with id after.
func (s *Store) ListProjects(ctx context.Context, workspaceID, after string, limit int) ([]Project, error) {
	return list(ctx, s.db, scanProject, "projects", projectColumns, `workspace_id = ? AND deleted_at IS NULL`, after, limit, workspaceID)
}

// MaxSlug is the longest slug a workspace, project or database takes.
const MaxSlug = 64

// CreateProject inserts a project of a live workspace with slug and name,
// unless the workspace has one with that slug: then with the next free
// numeric suffix on both, "crm-2" and "CRM 2". It holds the workspace's row
// while it chooses, so two creations never pick the same suffix. A workspace
// that is absent or not live is NotFound.
func (s *Store) CreateProject(ctx context.Context, workspaceID, slug, name string) (Project, error) {
	var created string
	err := inTx(ctx, s.db, func(tx *sql.Tx) error {
		var live bool
		err := tx.QueryRowContext(ctx, `SELECT deleted_at IS NULL AND status NOT IN ('deleting', 'deleted')
FROM workspaces WHERE id = ? FOR UPDATE`, workspaceID).Scan(&live)
		if errors.Is(err, sql.ErrNoRows) || err == nil && !live {
			return status.Error(codes.NotFound, "workspace not found")
		}
		if err != nil {
			return fmt.Errorf("lock workspace: %w", err)
		}
		rows, err := tx.QueryContext(ctx, `SELECT slug FROM projects WHERE workspace_id = ?`, workspaceID)
		if err != nil {
			return fmt.Errorf("list project slugs: %w", err)
		}
		taken := map[string]bool{}
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				_ = rows.Close()
				return err
			}
			taken[strings.ToLower(s)] = true
		}
		if err := rows.Close(); err != nil {
			return err
		}
		candidateSlug, candidateName := slug, name
		for n := 2; taken[strings.ToLower(candidateSlug)]; n++ {
			suffix := strconv.Itoa(n)
			candidateSlug = strings.TrimRight(truncate(slug, MaxSlug-len(suffix)-1), "-_") + "-" + suffix
			candidateName = name + " " + suffix
		}
		created = id.New()
		_, err = tx.ExecContext(ctx, `INSERT INTO projects (id, workspace_id, slug, display_name) VALUES (?, ?, ?, ?)`,
			created, workspaceID, candidateSlug, candidateName)
		return err
	})
	if err != nil {
		return Project{}, err
	}
	return s.Project(ctx, created)
}

const tenantColumns = `id, workspace_id, project_id, name, slug, status, created_at, updated_at, deleted_at`

func scanTenant(row scanner) (Tenant, error) {
	var t Tenant
	var deleted sql.NullTime
	err := row.Scan(&t.ID, &t.WorkspaceID, &t.ProjectID, &t.Name, &t.Slug, &t.Status, &t.CreatedAt, &t.UpdatedAt, &deleted)
	if errors.Is(err, sql.ErrNoRows) {
		return Tenant{}, store.ErrNotFound
	}
	if deleted.Valid {
		t.DeletedAt = &deleted.Time
	}
	return t, err
}

// Tenant is the database with id, deleted or not.
func (s *Store) Tenant(ctx context.Context, id string) (Tenant, error) {
	return scanTenant(s.db.QueryRowContext(ctx, `SELECT `+tenantColumns+` FROM tenants WHERE id = ?`, id))
}

// TenantsByID returns those of the databases there are, deleted ones too;
// naming none reads nothing.
func (s *Store) TenantsByID(ctx context.Context, ids []string) ([]Tenant, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	return list(ctx, s.db, scanTenant, "tenants", tenantColumns, `id IN (?`+strings.Repeat(", ?", len(ids)-1)+`)`, "", len(ids), args...)
}

// ListTenants lists up to limit of a project's databases, deleted ones too,
// newest first, after the one with id after.
func (s *Store) ListTenants(ctx context.Context, projectID, after string, limit int) ([]Tenant, error) {
	return list(ctx, s.db, scanTenant, "tenants", tenantColumns, `project_id = ?`, after, limit, projectID)
}

// CreateTenant inserts an active database named name with slug in a
// project. It holds the project's workspace's row while it checks both are
// live, so neither is deleted under it: a workspace or project that is not
// is FailedPrecondition, and a slug that is taken store.ErrConflict.
func (s *Store) CreateTenant(ctx context.Context, project Project, name, slug string) (Tenant, error) {
	created := id.New()
	err := inTx(ctx, s.db, func(tx *sql.Tx) error {
		var live bool
		err := tx.QueryRowContext(ctx, `SELECT deleted_at IS NULL AND status NOT IN ('deleting', 'deleted')
FROM workspaces WHERE id = ? FOR UPDATE`, project.WorkspaceID).Scan(&live)
		if errors.Is(err, sql.ErrNoRows) || err == nil && !live {
			return status.Error(codes.FailedPrecondition, "workspace is deleted")
		}
		if err != nil {
			return fmt.Errorf("lock workspace: %w", err)
		}
		var projectLive bool
		err = tx.QueryRowContext(ctx, `SELECT deleted_at IS NULL FROM projects WHERE id = ? FOR UPDATE`, project.ID).Scan(&projectLive)
		if errors.Is(err, sql.ErrNoRows) || err == nil && !projectLive {
			return status.Error(codes.FailedPrecondition, "project is deleted")
		}
		if err != nil {
			return fmt.Errorf("lock project: %w", err)
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO tenants (id, workspace_id, project_id, name, slug, status) VALUES (?, ?, ?, ?, ?, ?)`,
			created, project.WorkspaceID, project.ID, name, slug, StatusActive)
		if isDuplicate(err) {
			return store.ErrConflict
		}
		return err
	})
	if err != nil {
		return Tenant{}, err
	}
	return s.Tenant(ctx, created)
}

// list reads up to limit rows of table where where holds, newest first,
// after the row with id after (none: from the newest). Rows created in the
// same microsecond are ordered by id.
func list[T any](ctx context.Context, db *sql.DB, scan func(scanner) (T, error), table, columns, where, after string, limit int,
	args ...any) ([]T, error) {
	query := `SELECT ` + columns + ` FROM ` + table + ` WHERE ` + where
	if after != "" {
		query += ` AND (created_at, id) < (SELECT created_at, id FROM ` + table + ` WHERE id = ?)`
		args = append(args, after)
	}
	rows, err := db.QueryContext(ctx, query+` ORDER BY created_at DESC, id DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []T
	for rows.Next() {
		row, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// inTx runs fn in a transaction, committing when it returns nil.
func inTx(ctx context.Context, db *sql.DB, fn func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func isDuplicate(err error) bool {
	var me *gomysql.MySQLError
	return errors.As(err, &me) && me.Number == 1062
}

// truncate cuts s to at most n bytes; slugs are ASCII.
func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
