package migrations

import (
	"testing"

	"github.com/pressly/goose/v3"
)

// foundryPlanEmails lets an email tell of a workspace's trial.
const foundryPlanEmails = 20270210800100

// Every email keeps its row. The kinds of a trial's emails are taken from the
// migration on, once a subject each; the Down takes theirs with it, leaves the
// rest and refuses the kinds again, where Vitess renamed the CHECKs too, and
// it goes up again. A kind Foundry doesn't send is refused throughout.
func TestFoundryPlanEmailsMigration(t *testing.T) {
	for _, vitess := range []bool{true, false} {
		t.Run(map[bool]string{true: "vitess names", false: "mysql names"}[vitess], func(t *testing.T) {
			db := isolatedTestDB(t)
			if err := setup(db); err != nil {
				t.Fatal(err)
			}
			if err := goose.UpTo(db, ".", foundryPlanEmails-1); err != nil {
				t.Fatal(err)
			}
			queue := func(id, kind, subject string) error {
				_, err := db.Exec(`INSERT INTO foundry_notifications (id, kind, subject_id, workspace_id, user_id) VALUES (?, ?, ?, 'w', 'u')`, id, kind, subject)
				return err
			}
			count := func() (n int) {
				t.Helper()
				if err := db.QueryRow(`SELECT COUNT(*) FROM foundry_notifications`).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			older := []string{"sample_follow_up", "automation_run", "automation_paused"}
			trial := []string{"trial_launch", "trial_ending", "trial_ended"}
			for _, kind := range older {
				if err := queue(kind, kind, "s1"); err != nil {
					t.Fatalf("%s before the migration: %v", kind, err)
				}
			}
			if vitess {
				vitessChecks(t, db, "foundry_notifications")
			}
			for range 2 {
				for _, kind := range trial {
					if err := queue(kind, kind, "s1"); err == nil {
						t.Fatalf("%s before the migration", kind)
					}
				}
				if err := goose.UpTo(db, ".", foundryPlanEmails); err != nil {
					t.Fatalf("up: %v", err)
				}
				if n := count(); n != len(older) {
					t.Fatalf("after up: %d emails, want %d", n, len(older))
				}
				for _, kind := range trial {
					if err := queue(kind, kind, "s1"); err != nil {
						t.Fatalf("%s: %v", kind, err)
					}
					if err := queue(kind+"-again", kind, "s1"); err == nil {
						t.Fatalf("%s twice of one subject", kind)
					}
				}
				if err := queue("later", older[0], "s2"); err != nil {
					t.Fatalf("an older kind after the migration: %v", err)
				}
				if err := queue("bad", "newsletter", "s1"); err == nil {
					t.Fatal("the kind CHECK went with it")
				}
				if err := goose.DownTo(db, ".", foundryPlanEmails-1); err != nil {
					t.Fatalf("down: %v", err)
				}
				if n := count(); n != len(older)+1 {
					t.Fatalf("after down: %d emails, want %d", n, len(older)+1)
				}
				if _, err := db.Exec(`DELETE FROM foundry_notifications WHERE id = 'later'`); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
