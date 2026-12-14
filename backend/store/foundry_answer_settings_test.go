package store_test

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

func TestFoundryAnswerSettings(t *testing.T) {
	ctx := context.Background()
	workspaceID, other := id26("ANSW"), id26("ANSW-other")

	t.Run("reads the defaults until someone changes them", func(t *testing.T) {
		db := newTestStore(t)
		settings, err := db.GetFoundryAnswerSettings(ctx, workspaceID)
		require.NoError(t, err)
		assert.Equal(t, model.FoundryAnswerSettings{WorkspaceID: workspaceID}, settings)
		assert.True(t, settings.Style.IsDefault())
	})

	t.Run("writes the whole setting, each workspace its own", func(t *testing.T) {
		db := newTestStore(t)
		style, err := model.NewAnswerStyle("pt-br", model.AnswerShort, strings.Repeat("é", model.MaxAnswerInstruction))
		require.NoError(t, err)
		require.NoError(t, db.SetFoundryAnswerSettings(ctx, model.FoundryAnswerSettings{
			WorkspaceID: workspaceID, Style: style, CompactWidgets: true, UpdatedByUserID: "user-ada",
		}))
		got, err := db.GetFoundryAnswerSettings(ctx, workspaceID)
		require.NoError(t, err)
		require.NotNil(t, got.UpdatedAt)
		assert.Equal(t, style, got.Style, "300 characters of two bytes each are kept whole")
		assert.True(t, got.CompactWidgets)
		assert.Equal(t, "user-ada", got.UpdatedByUserID)

		untouched, err := db.GetFoundryAnswerSettings(ctx, other)
		require.NoError(t, err)
		assert.Equal(t, model.FoundryAnswerSettings{WorkspaceID: other}, untouched, "another workspace keeps the defaults")

		// The next write replaces every field, back to the defaults too.
		detailed, err := model.NewAnswerStyle("", model.AnswerDetailed, "")
		require.NoError(t, err)
		require.NoError(t, db.SetFoundryAnswerSettings(ctx, model.FoundryAnswerSettings{
			WorkspaceID: workspaceID, Style: detailed, UpdatedByUserID: "user-alan",
		}))
		got, err = db.GetFoundryAnswerSettings(ctx, workspaceID)
		require.NoError(t, err)
		assert.Equal(t, detailed, got.Style)
		assert.False(t, got.CompactWidgets)
		assert.Equal(t, "user-alan", got.UpdatedByUserID)
		require.NoError(t, db.SetFoundryAnswerSettings(ctx, model.FoundryAnswerSettings{WorkspaceID: workspaceID, UpdatedByUserID: "user-alan"}))
		got, err = db.GetFoundryAnswerSettings(ctx, workspaceID)
		require.NoError(t, err)
		assert.True(t, got.Style.IsDefault())
		assert.NotNil(t, got.UpdatedAt, "a row of defaults still says who set it")
	})

	t.Run("refuses a write without its workspace or its author", func(t *testing.T) {
		db := newTestStore(t)
		assert.Error(t, db.SetFoundryAnswerSettings(ctx, model.FoundryAnswerSettings{WorkspaceID: workspaceID}))
		assert.Error(t, db.SetFoundryAnswerSettings(ctx, model.FoundryAnswerSettings{UpdatedByUserID: "user-ada"}))
	})

	t.Run("refuses a stored length it doesn't know", func(t *testing.T) {
		db := newTestStore(t)
		_, err := testDB.Exec(`INSERT INTO foundry_answer_settings (workspace_id, answer_length, updated_by_user_id) VALUES (?, 'brief', 'u1')`, workspaceID)
		require.NoError(t, err)
		_, err = db.GetFoundryAnswerSettings(ctx, workspaceID)
		assert.ErrorContains(t, err, `"brief"`)
	})
}
