package local

import (
	"context"
	"database/sql"
	"io/fs"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"

	directorymigrations "github.com/helixdb/helix-foundry/backend/host/local/directory/migrations"
	foundrymigrations "github.com/helixdb/helix-foundry/backend/store/migrations"
)

// A stop while a migration waits on a table lets it finish and be recorded,
// starts no later one, and the next Migrate applies the rest.
func TestMigrateStoppedDuringAMigration(t *testing.T) {
	foundry := func(db *sql.DB) (*goose.Provider, error) {
		return goose.NewProvider(goose.DialectMySQL, db, fs.FS(foundrymigrations.FS))
	}
	for _, tc := range []struct {
		name      string
		provider  func(*sql.DB) (*goose.Provider, error)
		table     string // the migration's ALTER TABLE waits for this one
		version   int64
		versions  string // the version table of version
		laterFrom string // the version table holding the next migration
		later     int64
	}{
		{"directory", directorymigrations.Provider, "users", 7, directorymigrations.Table, "goose_db_version", 20261017000000},
		{"foundry", foundry, "foundry_documents", 20261208000000, "goose_db_version", "goose_db_version", 20261209000000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := freshDB(t)
			ctx := context.Background()
			// The directory's set comes first, so Foundry's case needs all of it.
			if tc.name == "foundry" {
				dir, err := directorymigrations.Provider(db)
				require.NoError(t, err)
				_, err = dir.Up(ctx)
				require.NoError(t, err)
			}
			p, err := tc.provider(db)
			require.NoError(t, err)
			sources := p.ListSources()
			for i, s := range sources {
				if s.Version == tc.version {
					_, err = p.UpTo(ctx, sources[i-1].Version)
					require.NoError(t, err)
				}
			}

			// A read transaction holds the table's metadata lock.
			reader, err := db.BeginTx(ctx, nil)
			require.NoError(t, err)
			defer func() { _ = reader.Rollback() }()
			var n int
			require.NoError(t, reader.QueryRow("SELECT COUNT(*) FROM "+tc.table).Scan(&n))

			stop, cancel := context.WithCancel(ctx)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- Migrate(stop, db) }()
			require.Eventually(t, func() bool {
				var waiting int
				err := db.QueryRow(`SELECT COUNT(*) FROM information_schema.processlist
					WHERE db = DATABASE() AND state = 'Waiting for table metadata lock' AND info LIKE 'ALTER TABLE%'`).Scan(&waiting)
				return err == nil && waiting == 1
			}, 30*time.Second, 50*time.Millisecond, "the migration never waited")
			cancel()
			select {
			case err := <-done:
				t.Fatalf("Migrate left its running migration: %v", err)
			case <-time.After(time.Second):
			}
			require.NoError(t, reader.Rollback())
			require.ErrorIs(t, <-done, context.Canceled)

			applied := func(table string, version int64) bool {
				var n int
				require.NoError(t, db.QueryRow("SELECT COUNT(*) FROM "+table+" WHERE version_id = ? AND is_applied", version).Scan(&n))
				return n == 1
			}
			require.True(t, applied(tc.versions, tc.version), "the running migration is not recorded")
			if tc.name == "directory" {
				var tables int
				require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM information_schema.tables
					WHERE table_schema = DATABASE() AND table_name = ?`, tc.laterFrom).Scan(&tables))
				require.Zero(t, tables, "Foundry's migrations started")
			} else {
				require.False(t, applied(tc.laterFrom, tc.later), "a later migration ran")
			}

			require.NoError(t, Migrate(ctx, db))
			require.True(t, applied(tc.laterFrom, tc.later))
		})
	}
}

// A context canceled before the first migration applies none.
func TestMigrateCanceledBefore(t *testing.T) {
	db := freshDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, Migrate(ctx, db), context.Canceled)
	var tables int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE()`).Scan(&tables))
	require.Zero(t, tables)
}
