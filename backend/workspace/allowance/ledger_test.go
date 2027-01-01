package allowance_test

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"github.com/pressly/goose/v3"

	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/host/local"
	"github.com/helixdb/helix-foundry/backend/host/local/directory/migrations"
	"github.com/helixdb/helix-foundry/backend/host/ports/plan"
	"github.com/helixdb/helix-foundry/backend/store"
	foundrymigrations "github.com/helixdb/helix-foundry/backend/store/migrations"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
	"github.com/helixdb/helix-foundry/backend/workspace/allowance"
)

// realLedger is the store on a database of its own on HELIX_TEST_ROOT_DSN,
// and the workspace in it; without that server the test skips.
func realLedger(t *testing.T) (store.Store, string) {
	t.Helper()
	rootDSN := os.Getenv("HELIX_TEST_ROOT_DSN")
	if rootDSN == "" {
		t.Skip("HELIX_TEST_ROOT_DSN is not set")
	}
	const schema = "foundry_allowance_test"
	root, err := sql.Open("mysql", rootDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = root.Exec("DROP DATABASE IF EXISTS " + schema)
		_ = root.Close()
	})
	for _, stmt := range []string{"DROP DATABASE IF EXISTS " + schema, "CREATE DATABASE " + schema} {
		if _, err := root.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	db, err := sql.Open("mysql", rootDSN+schema+"?parseTime=true&clientFoundRows=true")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	host, err := migrations.Provider(db)
	if err != nil {
		t.Fatal(err)
	}
	foundry, err := goose.NewProvider(goose.DialectMySQL, db, foundrymigrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []*goose.Provider{host, foundry} {
		if _, err := p.Up(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	workspace := strings.Repeat("0", 25) + "W"
	if _, err := db.Exec(`INSERT INTO workspaces (id, slug, display_name, region) VALUES (?, 'acme', 'Acme', 'local')`, workspace); err != nil {
		t.Fatal(err)
	}
	return store.NewMySQL(db, local.Workspaces{}), workspace
}

// held is the plan the workspace holds.
type held struct{ status plan.Status }

func (h *held) Status(context.Context, string) (plan.Status, error) { return h.status, nil }

// Two processes share one ledger: what either admits holds in both, what a
// cancelled run spent is kept, and an upgrade lets both go on at once.
func TestMetersShareTheLedger(t *testing.T) {
	db, workspace := realLedger(t)
	period := plan.Paid{Start: time.Now().Add(-time.Hour), End: time.Now().Add(time.Hour)}
	b := config.Billing{Plans: config.DefaultPlans(), AllowanceFrom: period.Start}
	b.Plans[1].AutumnPlanID, b.Plans[2].AutumnPlanID = "foundry-pro", "foundry-max"
	b.Plans[1].AIAllowanceUSD, b.Plans[2].AIAllowanceUSD = 10, 50
	catalog, err := plan.NewCatalog(b.Plans)
	if err != nil {
		t.Fatal(err)
	}
	h := &held{status: plan.Status{Plan: catalog.Get("pro"), State: period}}
	one, two := allowance.NewMeter(b, db, ai.NewPlans(h)), allowance.NewMeter(b, db, ai.NewPlans(h))
	open := func(m *allowance.Meter, subject string, hold int64, partial bool) allowance.Opened {
		t.Helper()
		opened, err := m.Open(t.Context(), allowance.Run{WorkspaceID: workspace, SubjectID: strings.Repeat("0", 25) + subject,
			Work: model.AIWorkLoad, Payer: model.AIPayerHelix, HoldMicros: hold, Partial: partial})
		if err != nil {
			t.Fatal(err)
		}
		return opened
	}
	// A load may spend what is free and holds half of it, so neither load
	// keeps the workspace's other work out.
	first := open(one, "1", 20_000_000, true).(allowance.Admitted)
	second := open(two, "2", 20_000_000, true).(allowance.Admitted)
	if first.GrantMicros != 10_000_000 || second.GrantMicros != 5_000_000 {
		t.Fatalf("granted %d and %d of 10 dollars", first.GrantMicros, second.GrantMicros)
	}
	question := open(two, "6", 3_000_000, false).(allowance.Admitted)
	if opened := open(one, "3", 1, false); opened != (allowance.Held{}) {
		t.Fatalf("all held: %+v", opened)
	}
	first.Record(t.Context(), 6_000_000)
	// Both runs are cancelled: their contexts are over as they close.
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	for run, usd := range map[*allowance.Spend]int64{first.Spend: 0, second.Spend: 4_000_000, question.Spend: 0} {
		run.Close(cancelled, usd)
	}
	s, err := two.Status(t.Context(), workspace)
	if err != nil || s.SpentMicros != 10_000_000 || s.ByWork[model.AIWorkLoad] != 10_000_000 || s.UsedUp == nil {
		t.Fatalf("Status = %+v, %v", s, err)
	}
	if opened, ok := open(one, "3", 1, false).(allowance.UsedUp); !ok || opened.Upgrade != "Max" {
		t.Fatalf("used up: %+v", opened)
	}
	h.status.Plan = catalog.Get("max")
	for name, m := range map[string]*allowance.Meter{"4": one, "5": two} {
		if opened, ok := open(m, name, 1, false).(allowance.Admitted); !ok {
			t.Fatalf("upgraded: %+v", opened)
		}
	}
}
