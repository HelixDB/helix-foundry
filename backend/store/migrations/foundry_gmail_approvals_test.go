package migrations

import (
	"testing"

	"github.com/pressly/goose/v3"
)

// foundryGmailApprovals keeps what Google asks a person before a read.
const foundryGmailApprovals = 20270210500000

// A turn has one row, unanswered at first; and the migration goes down and up
// again cleanly.
func TestFoundryGmailApprovalsMigration(t *testing.T) {
	db := isolatedTestDB(t)
	if err := setup(db); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpTo(db, ".", foundryGmailApprovals); err != nil {
		t.Fatal(err)
	}
	insert := `INSERT INTO foundry_gmail_approvals (turn_id, sealed, key_id, expires_at) VALUES ('turn1', 'sealed', 'k1', NOW(6))`
	if _, err := db.Exec(insert); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(insert); err == nil {
		t.Fatal("a second row of one turn was stored")
	}
	var unanswered bool
	if err := db.QueryRow(`SELECT choices IS NULL FROM foundry_gmail_approvals WHERE turn_id='turn1'`).Scan(&unanswered); err != nil || !unanswered {
		t.Fatalf("a new row is answered: %v, %v", unanswered, err)
	}
	if err := goose.DownTo(db, ".", foundryGmailApprovals-1); err != nil {
		t.Fatal(err)
	}
	var approvals, others int
	if err := db.QueryRow(`SELECT SUM(table_name='foundry_gmail_approvals'), SUM(table_name<>'foundry_gmail_approvals')
FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name LIKE 'foundry_gmail%'`).Scan(&approvals, &others); err != nil {
		t.Fatal(err)
	}
	if approvals != 0 || others != 2 {
		t.Fatalf("after down: %d of its table, %d of the sign-ins' (want 0 and 2)", approvals, others)
	}
	if err := goose.UpTo(db, ".", foundryGmailApprovals); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
