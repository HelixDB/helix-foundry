// Package local runs Foundry on one machine: a standalone install, with one
// owner and one HelixDB, and no billing. It implements the ports Foundry
// needs of its host (package ports) over the install's directory (package
// directory), and its front end: the owner's site token, scoped service
// credentials for agents, and the API's methods the install serves.
//
// What a standalone install has:
//
//   - one owner, who signs in with the site token the Foundry site shares
//     with the install (Authenticator), and may do everything the install
//     serves in every workspace they make;
//   - one HelixDB, at local.helix_url, every database is queried at;
//   - one plan, sold to nobody: Plans and PlanReader are nil, so every
//     workspace is on the catalog's first plan, for good;
//   - no rate-limit boosts (Boosts is nil), no People enrichment, and no
//     door for event sources' senders (their send tokens are refused).
//
// A team install (local.team.enabled, a customer's own cloud) is the same
// install with people: they sign in with the customer's identity provider
// (package signin) into its one workspace, each call is theirs by their
// session (SessionPrefix) and is checked against what their role may do
// (permissions, hosted Helix's), and the site token signs people in rather
// than being anyone. It talks to no Helix: no Slack relay, and no helpers
// running Founder on someone's own machine.
package local

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/pressly/goose/v3"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/host/local/directory"
	directorymigrations "github.com/helixdb/helix-foundry/backend/host/local/directory/migrations"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/store"
	foundrymigrations "github.com/helixdb/helix-foundry/backend/store/migrations"
)

// Migrate applies the directory's migrations, then Foundry's (which keep
// goose's default version table, goose_db_version, as a hosted deployment's
// do). Each set records its own versions, so a re-run applies only what is
// new. Canceling ctx stops between migrations, not within one.
func Migrate(ctx context.Context, db *sql.DB) error {
	dir, err := directorymigrations.Provider(db)
	if err != nil {
		return err
	}
	if err := migrateUp(ctx, dir); err != nil {
		return fmt.Errorf("directory migrations: %w", err)
	}
	foundry, err := goose.NewProvider(goose.DialectMySQL, db, foundrymigrations.FS)
	if err != nil {
		return fmt.Errorf("foundry migrations: %w", err)
	}
	if err := migrateUp(ctx, foundry); err != nil {
		return fmt.Errorf("foundry migrations: %w", err)
	}
	return nil
}

// migrateUp applies p's pending migrations one at a time. MySQL finishes a
// schema change its client gave up on, so a running migration must not be
// canceled: it would change the schema without being recorded, and fail on
// every later run.
func migrateUp(ctx context.Context, p *goose.Provider) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		_, err := p.UpByOne(context.WithoutCancel(ctx))
		if errors.Is(err, goose.ErrNoNextVersion) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// Workspaces is the directory's workspaces table as Foundry's store reads
// and locks it (store.Workspaces).
type Workspaces struct{}

var _ store.Workspaces = Workspaces{}

func (Workspaces) Table() string { return "workspaces" }

// Lock locks a workspace's row in q's transaction unless it is deleted.
func (Workspaces) Lock(ctx context.Context, q store.Executor, id string) error {
	var locked string
	err := q.QueryRowContext(ctx, `SELECT id FROM workspaces WHERE id = ? AND deleted_at IS NULL FOR UPDATE`, id).Scan(&locked)
	if errors.Is(err, sql.ErrNoRows) {
		return store.ErrNotFound
	}
	return err
}

// Deleting reports whether a workspace is deleted or being deleted.
func (Workspaces) Deleting(ctx context.Context, q store.Executor, id string) (bool, error) {
	var deleting bool
	err := q.QueryRowContext(ctx, `SELECT deleted_at IS NOT NULL OR status IN (?, ?) FROM workspaces WHERE id = ?`,
		directory.StatusDeleting, directory.StatusDeleted, id).Scan(&deleting)
	if errors.Is(err, sql.ErrNoRows) {
		return false, store.ErrNotFound
	}
	return deleting, err
}

// Stopped is never true: an install sells no plan, so none ends.
func (Workspaces) Stopped(string) string { return "FALSE" }

// FoundryWorkspaces is Foundry's side of deleting a standalone install's
// workspace (directory.WorkspaceData), over Foundry's store on the same
// database, as a hosted control plane's delete runs it.
type FoundryWorkspaces struct{ Store store.Store }

var _ directory.WorkspaceData = FoundryWorkspaces{}

// Holds refuses deleting a workspace that holds an ontology, or a deleted
// one still deleting what its loads wrote: every ontology loads into the
// install's one HelixDB, so its data goes only with its own delete.
func (f FoundryWorkspaces) Holds(ctx context.Context, tx *sql.Tx, workspaceID string, tenants []string) error {
	st := store.InTx(tx, Workspaces{})
	live, _, err := st.ListFoundryOntologies(ctx, workspaceID, "", 1)
	if err != nil {
		return fmt.Errorf("list ontologies: %w", err)
	}
	if len(live) > 0 {
		return status.Errorf(codes.FailedPrecondition,
			"the workspace has ontologies, such as %q: delete them first, which deletes what their loads wrote to the database", live[0].Name)
	}
	for _, tenant := range tenants {
		_, err := st.GetFoundryOntologyByTenant(ctx, tenant)
		switch {
		case err == nil:
			return status.Error(codes.FailedPrecondition,
				"the workspace's deleted ontologies are still deleting what their loads wrote to the database (any delete that failed is tried again now): delete it once they're done")
		case !errors.Is(err, store.ErrNotFound):
			return fmt.Errorf("read database %s's ontology: %w", tenant, err)
		}
	}
	return nil
}

// Stop refuses deleting a workspace with a sync of a connector queued or
// running, as deleting a connector does. Otherwise it stops the
// workspace's Foundry work (store.CancelWorkspaceFoundryWork) and ends its
// Slack (store.PurgeFoundrySlack: its installs, relayed ones too, and its
// relay links are revoked), in tx.
func (f FoundryWorkspaces) Stop(ctx context.Context, tx *sql.Tx, workspaceID string) error {
	st := store.InTx(tx, Workspaces{})
	connectors, err := st.ListConnectors(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("list connectors: %w", err)
	}
	for _, c := range connectors {
		_, err := st.GetActiveConnectorSync(ctx, workspaceID, c.ID)
		switch {
		case err == nil:
			return status.Errorf(codes.FailedPrecondition,
				"a sync of the workspace's connector %q is queued or running: delete it once the sync ends", c.Name)
		case !errors.Is(err, store.ErrNotFound):
			return fmt.Errorf("read connector %s's sync: %w", c.ID, err)
		}
	}
	if err := st.CancelWorkspaceFoundryWork(ctx, workspaceID); err != nil {
		return err
	}
	return st.PurgeFoundrySlack(ctx, workspaceID)
}

// Empty deletes the workspace's connectors with the tables and documents
// their syncs wrote (store.DeleteWorkspaceConnectors): directory.ErrSyncLive
// while a sync of one is live.
func (f FoundryWorkspaces) Empty(ctx context.Context, workspaceID string) error {
	err := f.Store.DeleteWorkspaceConnectors(ctx, workspaceID)
	if errors.Is(err, store.ErrConflict) {
		return directory.ErrSyncLive
	}
	return err
}

// Release retries the deletes that failed for good of the deleted
// ontologies still holding tenants (store.ResumeFoundryOntologyDrain), as
// binding such a database to a new ontology does: nothing else retries
// them, so a load whose data couldn't be deleted would hold the workspace
// for ever.
func (f FoundryWorkspaces) Release(ctx context.Context, tenants []string) error {
	for _, tenant := range tenants {
		holder, err := f.Store.GetFoundryOntologyByTenant(ctx, tenant)
		switch {
		case errors.Is(err, store.ErrNotFound):
			continue
		case err != nil:
			return fmt.Errorf("read database %s's ontology: %w", tenant, err)
		case holder.DeletedAt == nil:
			continue
		}
		if err := f.Store.ResumeFoundryOntologyDrain(ctx, holder.WorkspaceID, holder.ID, id.New()); err != nil && !errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("retry deleting ontology %s: %w", holder.ID, err)
		}
	}
	return nil
}
