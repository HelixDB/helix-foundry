package migrations

import (
	"strings"
	"testing"

	"github.com/pressly/goose/v3"
)

// connectorPauseReasonText lets a connector keep a pause reason of any length.
const connectorPauseReasonText = 20270211000000

// A reason past 255 characters is refused before it and kept whole after it;
// down keeps what fits, by characters, and up again loses nothing more.
func TestConnectorPauseReasonTextMigration(t *testing.T) {
	db := isolatedTestDB(t)
	if err := setup(db); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpTo(db, ".", connectorPauseReasonText-1); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO connectors (id, workspace_id, kind, name, config, secret_ciphertext, secret_key_id, secret_hint, schedule_paused)
VALUES ('c1', 'w1', 'stripe', 'Stripe', '{}', 's', 'k1', 'h', 'rejected')`); err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("é", 400)
	pause := func() error {
		_, err := db.Exec(`UPDATE connectors SET schedule_paused=? WHERE id='c1'`, long)
		return err
	}
	check := func(want string) {
		t.Helper()
		var got string
		if err := db.QueryRow(`SELECT schedule_paused FROM connectors WHERE id='c1'`).Scan(&got); err != nil || got != want {
			t.Fatalf("reason = %d bytes, %v; want %d", len(got), err, len(want))
		}
	}
	if err := pause(); err == nil {
		t.Fatal("a long reason was stored before the migration")
	}
	if err := goose.UpTo(db, ".", connectorPauseReasonText); err != nil {
		t.Fatal(err)
	}
	check("rejected")
	if err := pause(); err != nil {
		t.Fatal(err)
	}
	check(long)
	if err := goose.DownTo(db, ".", connectorPauseReasonText-1); err != nil {
		t.Fatal(err)
	}
	check(strings.Repeat("é", 255))
	if err := goose.UpTo(db, ".", connectorPauseReasonText); err != nil {
		t.Fatal(err)
	}
	check(strings.Repeat("é", 255))
}
