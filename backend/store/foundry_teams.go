package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/helixdb/helix-foundry/backend/access"
	"github.com/helixdb/helix-foundry/backend/audit"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// SetFoundryMemberRestricted restricts the member to what grants give, or
// lifts it; either is a no-op when it already holds. ErrConflict means they
// hold grants (source or subgraph), their own or a team's, which keep them
// restricted: the workspace's lock, which grants and team changes take too,
// keeps a grant from arriving between that check and the lift. The call's
// audit event is staged in the same transaction.
func (s *mysqlDB) SetFoundryMemberRestricted(ctx context.Context, workspaceID, userID string, restricted bool, byUserID *string) error {
	return s.inTx(ctx, func(tx *mysqlDB) error {
		if restricted {
			if _, err := tx.db.ExecContext(ctx, `INSERT IGNORE INTO foundry_restricted_members (workspace_id, user_id, created_by_user_id)
VALUES (?, ?, ?)`, workspaceID, userID, byUserID); err != nil {
				return err
			}
			return tx.stageAudit(ctx, audit.Ref{})
		}
		if err := tx.workspaces.Lock(ctx, tx.db, workspaceID); err != nil {
			return err
		}
		holds, err := tx.holdsFoundryGrant(ctx, workspaceID, `(principal_kind=? AND principal_id=?) OR
 (principal_kind=? AND principal_id IN (SELECT team_id FROM foundry_team_members WHERE workspace_id=? AND user_id=?))`,
			access.PrincipalUser.String(), userID, access.PrincipalTeam.String(), workspaceID, userID)
		if err != nil {
			return err
		}
		if holds {
			return ErrConflict
		}
		if _, err := tx.db.ExecContext(ctx, `DELETE FROM foundry_restricted_members WHERE workspace_id=? AND user_id=?`, workspaceID, userID); err != nil {
			return err
		}
		return tx.stageAudit(ctx, audit.Ref{})
	})
}

// IsFoundryMemberRestricted reports whether the member is restricted.
func (s *mysqlDB) IsFoundryMemberRestricted(ctx context.Context, workspaceID, userID string) (bool, error) {
	var restricted bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM foundry_restricted_members WHERE workspace_id=? AND user_id=?)`,
		workspaceID, userID).Scan(&restricted)
	return restricted, err
}

// ListFoundryRestrictedMembers returns the workspace's restricted members.
func (s *mysqlDB) ListFoundryRestrictedMembers(ctx context.Context, workspaceID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT user_id FROM foundry_restricted_members WHERE workspace_id=? ORDER BY created_at, user_id`, workspaceID)
	if err != nil {
		return nil, err
	}
	return scanStrings(rows)
}

// CreateFoundryTeam makes team with its members, staging the call's audit
// event, which names the team. ErrConflict means the workspace has a team
// of its name.
func (s *mysqlDB) CreateFoundryTeam(ctx context.Context, team *model.FoundryTeam) error {
	return s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		if _, err := tx.db.ExecContext(ctx, `INSERT INTO foundry_teams (id, workspace_id, name, created_by_user_id) VALUES (?, ?, ?, ?)`,
			team.ID, team.WorkspaceID, team.Name, team.CreatedByUserID); err != nil {
			if isDuplicateKey(err) {
				return ErrConflict
			}
			return err
		}
		if err := tx.setFoundryTeamMembers(ctx, team.WorkspaceID, team.ID, team.MemberUserIDs); err != nil {
			return err
		}
		return tx.stageAudit(ctx, audit.Ref{ID: team.ID, Name: team.Name})
	})
}

// UpdateFoundryTeam renames the team and replaces its members, staging the
// call's audit event. ErrNotFound means the workspace has no such team,
// ErrConflict that another has the name.
func (s *mysqlDB) UpdateFoundryTeam(ctx context.Context, workspaceID, teamID, name string, memberUserIDs []string) error {
	return s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		if err := tx.workspaces.Lock(ctx, tx.db, workspaceID); err != nil {
			return err
		}
		var id string
		err := tx.db.QueryRowContext(ctx, `SELECT id FROM foundry_teams WHERE id=? AND workspace_id=? FOR UPDATE`, teamID, workspaceID).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_teams SET name=? WHERE id=?`, name, teamID); err != nil {
			if isDuplicateKey(err) {
				return ErrConflict
			}
			return err
		}
		if err := tx.setFoundryTeamMembers(ctx, workspaceID, teamID, memberUserIDs); err != nil {
			return err
		}
		if err := tx.stageAudit(ctx, audit.Ref{}); err != nil {
			return err
		}
		holds, err := tx.holdsFoundryGrant(ctx, workspaceID, `principal_kind=? AND principal_id=?`, access.PrincipalTeam.String(), teamID)
		if err != nil {
			return err
		}
		if !holds {
			return nil
		}
		return tx.restrictFoundryTeamMembers(ctx, workspaceID, teamID, nil)
	})
}

// restrictFoundryTeamMembers restricts a team's members, its grants being all
// they read. A restriction applies only while its holder's role is member, so
// an owner or admin on the team is confined only if they stop being one.
func (s *mysqlDB) restrictFoundryTeamMembers(ctx context.Context, workspaceID, teamID string, byUserID *string) error {
	rows, err := s.db.QueryContext(ctx, `SELECT user_id FROM foundry_team_members WHERE team_id=? AND workspace_id=?`, teamID, workspaceID)
	if err != nil {
		return err
	}
	members, err := scanStrings(rows)
	if err != nil || len(members) == 0 {
		return err
	}
	args := make([]any, 0, 3*len(members))
	for _, userID := range members {
		args = append(args, workspaceID, userID, byUserID)
	}
	_, err = s.db.ExecContext(ctx, `INSERT IGNORE INTO foundry_restricted_members (workspace_id, user_id, created_by_user_id) VALUES `+
		strings.TrimSuffix(strings.Repeat("(?, ?, ?), ", len(members)), ", "), args...)
	return err
}

// setFoundryTeamMembers replaces a team's members.
func (s *mysqlDB) setFoundryTeamMembers(ctx context.Context, workspaceID, teamID string, userIDs []string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM foundry_team_members WHERE team_id=?`, teamID); err != nil {
		return err
	}
	if len(userIDs) == 0 {
		return nil
	}
	args := make([]any, 0, 3*len(userIDs))
	for _, u := range userIDs {
		args = append(args, teamID, workspaceID, u)
	}
	_, err := s.db.ExecContext(ctx, `INSERT IGNORE INTO foundry_team_members (team_id, workspace_id, user_id) VALUES `+
		strings.TrimSuffix(strings.Repeat("(?, ?, ?), ", len(userIDs)), ", "), args...)
	return err
}

// DeleteFoundryTeam deletes the team, its members and its grants, staging
// the call's audit event; ErrNotFound means the workspace has no such team.
func (s *mysqlDB) DeleteFoundryTeam(ctx context.Context, workspaceID, teamID string) error {
	return s.inTx(ctx, func(tx *mysqlDB) error {
		if err := execOrNotFound(ctx, tx.db, `DELETE FROM foundry_teams WHERE id=? AND workspace_id=?`, teamID, workspaceID); err != nil {
			return err
		}
		if err := tx.dropFoundryTeamRows(ctx, workspaceID, teamID); err != nil {
			return err
		}
		return tx.stageAudit(ctx, audit.Ref{})
	})
}

// dropFoundryTeamRows deletes a deleted team's members, whom it left out and
// its grants.
func (s *mysqlDB) dropFoundryTeamRows(ctx context.Context, workspaceID, teamID string) error {
	for _, q := range []string{`DELETE FROM foundry_team_members WHERE team_id=?`, `DELETE FROM foundry_team_left_out WHERE team_id=?`} {
		if _, err := s.db.ExecContext(ctx, q, teamID); err != nil {
			return err
		}
	}
	return s.DeleteFoundryAccessPrincipal(ctx, workspaceID, access.Principal{Kind: access.PrincipalTeam, ID: teamID})
}

// ListFoundryTeams returns the workspace's teams by name, each with its
// members, and a synced team with its directory group and whom it leaves out.
func (s *mysqlDB) ListFoundryTeams(ctx context.Context, workspaceID string) ([]model.FoundryTeam, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT t.id, t.name, t.created_by_user_id, t.created_at, t.directory_id, t.directory_group_id,
 t.directory_provider, m.user_id FROM foundry_teams t
LEFT JOIN foundry_team_members m ON m.team_id = t.id
WHERE t.workspace_id=? ORDER BY t.name, t.id, m.user_id`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.FoundryTeam
	for rows.Next() {
		var t model.FoundryTeam
		var by, directory, group, provider, member sql.NullString
		if err := rows.Scan(&t.ID, &t.Name, &by, &t.CreatedAt, &directory, &group, &provider, &member); err != nil {
			return nil, err
		}
		if n := len(out); n == 0 || out[n-1].ID != t.ID {
			t.WorkspaceID = workspaceID
			if by.Valid {
				t.CreatedByUserID = &by.String
			}
			if group.Valid {
				t.Directory = &model.FoundryTeamDirectory{DirectoryID: directory.String, GroupID: group.String, Provider: provider.String}
			}
			out = append(out, t)
		}
		if member.Valid {
			last := &out[len(out)-1]
			last.MemberUserIDs = append(last.MemberUserIDs, member.String)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	leftOut, err := s.db.QueryContext(ctx, `SELECT team_id, user_id FROM foundry_team_left_out WHERE workspace_id=? ORDER BY team_id, user_id`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer leftOut.Close()
	byID := make(map[string]*model.FoundryTeam, len(out))
	for i := range out {
		byID[out[i].ID] = &out[i]
	}
	for leftOut.Next() {
		var teamID, userID string
		if err := leftOut.Scan(&teamID, &userID); err != nil {
			return nil, err
		}
		if t := byID[teamID]; t != nil && t.Directory != nil {
			t.Directory.LeftOutUserIDs = append(t.Directory.LeftOutUserIDs, userID)
		}
	}
	return out, leftOut.Err()
}

// FoundryTeamsOf returns the teams the member belongs to.
func (s *mysqlDB) FoundryTeamsOf(ctx context.Context, workspaceID, userID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT team_id FROM foundry_team_members WHERE workspace_id=? AND user_id=? ORDER BY team_id`, workspaceID, userID)
	if err != nil {
		return nil, err
	}
	return scanStrings(rows)
}

// RemoveFoundryAccessMember takes what grants gave a member who left the
// workspace: their own grants, source and subgraph, and their teams, and
// deletes the Gmail sign-in Founder read as them, with the threads that read
// it out of sight and their turns cancelled (removeFoundryGmailAccount;
// SweepFoundryGmail then erases them). Their restriction stays, so one let
// back in is still restricted. The host calls it when it removes a member,
// in its own transaction or not.
func (s *mysqlDB) RemoveFoundryAccessMember(ctx context.Context, workspaceID, userID string) error {
	for _, q := range []string{`DELETE FROM foundry_team_members WHERE workspace_id=? AND user_id=?`,
		`DELETE FROM foundry_team_left_out WHERE workspace_id=? AND user_id=?`,
		`DELETE FROM foundry_gmail_states WHERE workspace_id=? AND user_id=?`} {
		if _, err := s.db.ExecContext(ctx, q, workspaceID, userID); err != nil {
			return err
		}
	}
	if err := s.inTx(ctx, func(tx *mysqlDB) error {
		_, err := tx.removeFoundryGmailAccount(ctx, workspaceID, userID)
		return err
	}); err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	for _, table := range []string{"foundry_access_grants", "foundry_access_subgraph_grants"} {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM `+table+` WHERE workspace_id=? AND principal_kind='user' AND principal_id=?`,
			workspaceID, userID); err != nil {
			return err
		}
	}
	return nil
}
