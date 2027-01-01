package migrations

import (
	"testing"

	"github.com/pressly/goose/v3"
)

// foundryAISpend is the ledger of what AI work costs.
const foundryAISpend = 20270210900000

// A subject has one attempt that holds at each kind of work and any number
// that are over; nothing is negative; and the migration goes down and up again
// cleanly.
func TestFoundryAISpendMigration(t *testing.T) {
	db := isolatedTestDB(t)
	if err := setup(db); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpTo(db, ".", foundryAISpend); err != nil {
		t.Fatal(err)
	}
	insert := `INSERT INTO foundry_ai_spend (id, workspace_id, work, subject_id, payer, hold_micros, hold_until, usd_micros)
VALUES (?, 'w', ?, 's', 'helix', ?, NOW(6), ?)`
	for _, c := range []struct {
		what, id, work string
		hold, usd      int
		refused        bool
	}{
		{"an attempt", "1", "draft", 5, 0, false},
		{"another of the same work", "2", "draft", 5, 0, true},
		{"one of another work", "3", "draft_title", 5, 0, false},
		{"one that is over", "4", "draft", 0, 9, false},
		{"another that is over", "5", "draft", 0, 9, false},
		{"a negative hold", "6", "load", -1, 0, true},
		{"a negative spend", "7", "load", 0, -1, true},
	} {
		if _, err := db.Exec(insert, c.id, c.work, c.hold, c.usd); (err != nil) != c.refused {
			t.Fatalf("%s: refused %v, want %v", c.what, err, c.refused)
		}
	}
	// An attempt that ends makes room for the subject's next.
	if _, err := db.Exec(`UPDATE foundry_ai_spend SET hold_micros=0 WHERE id='1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(insert, "2", "draft", 5, 0); err != nil {
		t.Fatalf("the next attempt: %v", err)
	}
	if err := goose.DownTo(db, ".", foundryAISpend-1); err != nil {
		t.Fatal(err)
	}
	var tables int
	if err := db.QueryRow(`SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='foundry_ai_spend'`).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 0 {
		t.Fatal("the table is there after down")
	}
	if err := goose.UpTo(db, ".", foundryAISpend); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
