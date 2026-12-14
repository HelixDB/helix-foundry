package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// GetFoundryAnswerSettings returns the workspace's answer settings: with no
// row, the defaults, as no owner or admin ever changed them.
func (s *mysqlDB) GetFoundryAnswerSettings(ctx context.Context, workspaceID string) (model.FoundryAnswerSettings, error) {
	out := model.FoundryAnswerSettings{WorkspaceID: workspaceID}
	var length string
	var updatedAt time.Time
	err := s.db.QueryRowContext(ctx, `SELECT language, answer_length, instruction, compact_widgets, updated_by_user_id, updated_at
FROM foundry_answer_settings WHERE workspace_id=?`, workspaceID).
		Scan(&out.Style.Language, &length, &out.Style.Instruction, &out.CompactWidgets, &out.UpdatedByUserID, &updatedAt)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return out, nil
	case err != nil:
		return model.FoundryAnswerSettings{}, err
	}
	var ok bool
	if out.Style.Length, ok = model.ParseAnswerLength(length); !ok {
		return model.FoundryAnswerSettings{}, fmt.Errorf("workspace %s's answer length %q is none Foundry knows", workspaceID, length)
	}
	out.UpdatedAt = &updatedAt
	return out, nil
}

// SetFoundryAnswerSettings writes the whole of the workspace's answer
// settings, as settings.UpdatedByUserID changed them, now. The style is
// model.NewAnswerStyle's: the store keeps it as given.
func (s *mysqlDB) SetFoundryAnswerSettings(ctx context.Context, settings model.FoundryAnswerSettings) error {
	if settings.WorkspaceID == "" || settings.UpdatedByUserID == "" {
		return fmt.Errorf("foundry answer settings need a workspace and the person who changes them")
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO foundry_answer_settings
  (workspace_id, language, answer_length, instruction, compact_widgets, updated_by_user_id, updated_at)
VALUES (?, ?, ?, ?, ?, ?, NOW(6))
ON DUPLICATE KEY UPDATE language=VALUES(language), answer_length=VALUES(answer_length), instruction=VALUES(instruction),
  compact_widgets=VALUES(compact_widgets), updated_by_user_id=VALUES(updated_by_user_id), updated_at=VALUES(updated_at)`,
		settings.WorkspaceID, settings.Style.Language, settings.Style.Length.String(), settings.Style.Instruction, settings.CompactWidgets,
		settings.UpdatedByUserID)
	return err
}
