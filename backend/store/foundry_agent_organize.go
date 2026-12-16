package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// How a person keeps their Founder threads: pins, groups, settle marks and
// the auto-settle setting
// (migrations/20261231070000_foundry_agent_thread_organize.sql). Every row
// is a person's own in one workspace; none of it is a thread's activity, so
// nothing here moves a thread's updated_at.

// ErrNoSuchThreadGroup is a group id that isn't one of the person's groups
// in the workspace.
var ErrNoSuchThreadGroup = errors.New("store: not one of the person's thread groups")

const foundryAgentThreadGroupColumns = `id, workspace_id, user_id, name, created_at`

// GetFoundryAgentThreadKeeping returns how the person keeps their threads in
// the workspace: their groups, in the order made, and their auto-settle
// setting, nil while they never chose one.
func (s *mysqlDB) GetFoundryAgentThreadKeeping(ctx context.Context, workspaceID, userID string) (model.FoundryAgentThreadKeeping, error) {
	groups, err := s.listFoundryAgentThreadGroups(ctx, workspaceID, userID, "")
	if err != nil {
		return model.FoundryAgentThreadKeeping{}, err
	}
	var raw string
	switch err := s.db.QueryRowContext(ctx, `SELECT auto_settle FROM foundry_agent_thread_settings WHERE workspace_id=? AND user_id=?`,
		workspaceID, userID).Scan(&raw); {
	case errors.Is(err, sql.ErrNoRows):
		return model.FoundryAgentThreadKeeping{Groups: groups}, nil
	case err != nil:
		return model.FoundryAgentThreadKeeping{}, err
	}
	setting, err := model.ParseFoundryThreadAutoSettle(raw)
	if err != nil {
		return model.FoundryAgentThreadKeeping{}, fmt.Errorf("read %s's thread settings in %s: %w", userID, workspaceID, err)
	}
	return model.FoundryAgentThreadKeeping{Groups: groups, AutoSettle: &setting}, nil
}

// listFoundryAgentThreadGroups returns the person's groups in the
// workspace, in the order made, with lock appended to the read (" FOR
// UPDATE" inside a transaction). A person has at most
// model.FoundryThreadGroupsMax of them.
func (s *mysqlDB) listFoundryAgentThreadGroups(ctx context.Context, workspaceID, userID, lock string) ([]*model.FoundryAgentThreadGroup, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+foundryAgentThreadGroupColumns+` FROM foundry_agent_thread_groups
WHERE workspace_id=? AND user_id=? ORDER BY created_at, id`+lock, workspaceID, userID)
	if err != nil {
		return nil, err
	}
	return scanAll(rows, scanFoundryAgentThreadGroup)
}

// UpdateFoundryAgentThread makes the person's change on their live chat
// (model.FoundryAgentThreadChange.Apply, at the database's time) and returns
// the thread as GetFoundryAgentThread reads it. ErrNotFound when the thread
// isn't the person's live chat (another's, a bot's, an automation's, deleted
// or absent); ErrNoSuchThreadGroup when the change names a group that isn't
// one of the person's in the workspace. The group, when named, is locked
// before the thread, as DeleteFoundryAgentThreadGroup locks it, so a thread
// never joins a group a delete took away.
func (s *mysqlDB) UpdateFoundryAgentThread(ctx context.Context, workspaceID, userID, id string, change model.FoundryAgentThreadChange) (
	*model.FoundryAgentThread, error) {
	err := s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		if change.GroupID != nil && *change.GroupID != "" {
			switch _, err := tx.lockFoundryAgentThreadGroup(ctx, workspaceID, userID, *change.GroupID, " FOR SHARE"); {
			case errors.Is(err, ErrNotFound):
				return ErrNoSuchThreadGroup
			case err != nil:
				return err
			}
		}
		thread, err := scanFoundryAgentThread(tx.db.QueryRowContext(ctx, "SELECT "+foundryAgentThreadColumns+`
FROM foundry_agent_threads WHERE id=? AND workspace_id=? AND user_id=? AND principal_kind='user' AND kind='chat' AND deleted_at IS NULL FOR UPDATE`,
			id, workspaceID, userID))
		if err != nil {
			return err
		}
		var now time.Time
		if err := tx.db.QueryRowContext(ctx, `SELECT NOW(6)`).Scan(&now); err != nil {
			return err
		}
		change.Apply(thread, now)
		var group, mark, marked any
		if thread.GroupID != "" {
			group = thread.GroupID
		}
		if thread.Mark != nil {
			mark, marked = string(thread.Mark.Settle), thread.Mark.At
		}
		_, err = tx.db.ExecContext(ctx, `UPDATE foundry_agent_threads SET pinned_at=?, group_id=?, settle_mark=?, settle_marked_at=? WHERE id=?`,
			thread.PinnedAt, group, mark, marked, id)
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.GetFoundryAgentThread(ctx, workspaceID, id)
}

// CreateFoundryAgentThreadGroup creates g (its ID derived from the create's
// client token, so a retry names the same row) under the workspace's lock,
// and returns the group stored: the one with g.ID when the person has it
// already, whatever its name now. ErrLimitExceeded when the person has limit
// groups in the workspace; ErrConflict when one of them has g.Name whatever
// its case. The caller checks the name (model.FoundryAgentThreadGroup.Name).
func (s *mysqlDB) CreateFoundryAgentThreadGroup(ctx context.Context, g *model.FoundryAgentThreadGroup, limit int) (*model.FoundryAgentThreadGroup, error) {
	var out *model.FoundryAgentThreadGroup
	err := s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		if err := tx.workspaces.Lock(ctx, tx.db, g.WorkspaceID); err != nil {
			return err
		}
		groups, err := tx.listFoundryAgentThreadGroups(ctx, g.WorkspaceID, g.UserID, "")
		if err != nil {
			return err
		}
		for _, have := range groups {
			if have.ID == g.ID {
				out = have
				return nil
			}
		}
		if len(groups) >= limit {
			return ErrLimitExceeded
		}
		if threadGroupNameTaken(groups, g.Name, "") {
			return ErrConflict
		}
		if _, err := tx.db.ExecContext(ctx, `INSERT INTO foundry_agent_thread_groups (id, workspace_id, user_id, name) VALUES (?, ?, ?, ?)`,
			g.ID, g.WorkspaceID, g.UserID, g.Name); err != nil {
			return err
		}
		out, err = tx.lockFoundryAgentThreadGroup(ctx, g.WorkspaceID, g.UserID, g.ID, "")
		return err
	})
	return out, err
}

// RenameFoundryAgentThreadGroup renames the person's group under the
// workspace's lock, as a create checks names: ErrNotFound when it isn't
// theirs, ErrConflict when another of their groups has the name whatever
// its case (its own name, in any case, is no conflict).
func (s *mysqlDB) RenameFoundryAgentThreadGroup(ctx context.Context, workspaceID, userID, id, name string) (*model.FoundryAgentThreadGroup, error) {
	var out *model.FoundryAgentThreadGroup
	err := s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		if err := tx.workspaces.Lock(ctx, tx.db, workspaceID); err != nil {
			return err
		}
		groups, err := tx.listFoundryAgentThreadGroups(ctx, workspaceID, userID, " FOR UPDATE")
		if err != nil {
			return err
		}
		for _, g := range groups {
			if g.ID == id {
				out = g
			}
		}
		switch {
		case out == nil:
			return ErrNotFound
		case threadGroupNameTaken(groups, name, id):
			return ErrConflict
		}
		out.Name = name
		_, err = tx.db.ExecContext(ctx, `UPDATE foundry_agent_thread_groups SET name=? WHERE id=?`, name, id)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// DeleteFoundryAgentThreadGroup deletes the person's group and takes every
// thread of theirs out of it, deleted ones included, in one transaction:
// ErrNotFound when it isn't theirs.
func (s *mysqlDB) DeleteFoundryAgentThreadGroup(ctx context.Context, workspaceID, userID, id string) error {
	return s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		if _, err := tx.lockFoundryAgentThreadGroup(ctx, workspaceID, userID, id, " FOR UPDATE"); err != nil {
			return err
		}
		if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_agent_threads SET group_id=NULL WHERE workspace_id=? AND user_id=? AND group_id=?`,
			workspaceID, userID, id); err != nil {
			return err
		}
		_, err := tx.db.ExecContext(ctx, `DELETE FROM foundry_agent_thread_groups WHERE id=?`, id)
		return err
	})
}

// SetFoundryAgentThreadAutoSettle stores the person's auto-settle setting
// in the workspace.
func (s *mysqlDB) SetFoundryAgentThreadAutoSettle(ctx context.Context, workspaceID, userID string, setting model.FoundryThreadAutoSettle) error {
	if _, err := model.ParseFoundryThreadAutoSettle(string(setting)); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO foundry_agent_thread_settings (workspace_id, user_id, auto_settle, updated_at)
VALUES (?, ?, ?, NOW(6))
ON DUPLICATE KEY UPDATE auto_settle=VALUES(auto_settle), updated_at=VALUES(updated_at)`, workspaceID, userID, string(setting))
	return err
}

// lockFoundryAgentThreadGroup reads the person's group with lock appended
// (" FOR SHARE", " FOR UPDATE", or "" for none): ErrNotFound when it isn't
// theirs.
func (s *mysqlDB) lockFoundryAgentThreadGroup(ctx context.Context, workspaceID, userID, id, lock string) (*model.FoundryAgentThreadGroup, error) {
	return scanFoundryAgentThreadGroup(s.db.QueryRowContext(ctx, "SELECT "+foundryAgentThreadGroupColumns+`
FROM foundry_agent_thread_groups WHERE id=? AND workspace_id=? AND user_id=?`+lock, id, workspaceID, userID))
}

// threadGroupNameTaken reports whether a group but except has name,
// whatever its case.
func threadGroupNameTaken(groups []*model.FoundryAgentThreadGroup, name, except string) bool {
	for _, g := range groups {
		if g.ID != except && strings.EqualFold(g.Name, name) {
			return true
		}
	}
	return false
}

func scanFoundryAgentThreadGroup(scanner rowScanner) (*model.FoundryAgentThreadGroup, error) {
	var g model.FoundryAgentThreadGroup
	if err := scanner.Scan(&g.ID, &g.WorkspaceID, &g.UserID, &g.Name, &g.CreatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &g, nil
}
