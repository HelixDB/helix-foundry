package migrations

import (
	"testing"

	"github.com/pressly/goose/v3"
)

// foundryAuditEvents creates foundry_audit_events.
const foundryAuditEvents = 20261231020000

// The audit log's table goes up and down cleanly; it takes each actor kind
// with the sources the audit package gives it, refuses any other pairing,
// an empty actor or resource id, and an automation's row without its run
// or owner; a repeat of an event's id changes nothing (the store's
// INSERT ... ON DUPLICATE KEY UPDATE id=id), and ids order by byte.
func TestFoundryAuditEventsMigration(t *testing.T) {
	db := isolatedTestDB(t)
	if err := setup(db); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpTo(db, ".", foundryAuditEvents); err != nil {
		t.Fatal(err)
	}
	const run = "01JF000000000000000000000R"
	insert := func(id, kind, actor, source string, behalf, runID any, resourceID string) error {
		_, err := db.Exec(`INSERT INTO foundry_audit_events
  (workspace_id, id, action, area, actor_kind, actor_id, source, on_behalf_of_user_id, automation_run_id, resource_type, resource_id, resource_name, details)
VALUES ('01JF0000000000000000000WS1', ?, 'connector_created', 'connectors', ?, ?, ?, ?, ?, 'connector', ?, 'Shop', '{"count":1}')
ON DUPLICATE KEY UPDATE id=id`, id, kind, actor, source, behalf, runID, resourceID)
		return err
	}
	n := 0
	next := func() string {
		n++
		return "01JF00000000000000000000" + string(rune('A'+n/10)) + string(rune('0'+n%10))
	}
	for _, kept := range []struct {
		kind, source string
		behalf, run  any
	}{
		{"user", "app", nil, nil}, {"user", "mcp", nil, nil}, {"user", "founder", nil, nil}, {"user", "slack", nil, nil},
		{"agent_key", "mcp", nil, nil}, {"agent_key", "api", nil, nil}, {"agent_key", "founder", nil, nil}, {"agent_key", "slack", nil, nil},
		{"automation", "automation", "user-1", run},
		{"system", "worker", nil, nil}, {"system", "worker", "user-1", nil},
	} {
		if err := insert(next(), kept.kind, "actor-1", kept.source, kept.behalf, kept.run, "conn-1"); err != nil {
			t.Fatalf("%s via %s: %v", kept.kind, kept.source, err)
		}
	}
	for name, refused := range map[string]struct {
		kind, actor, source string
		behalf, run         any
		resource            string
	}{
		"a user via the API":         {"user", "u", "api", nil, nil, "r"},
		"a user via an automation":   {"user", "u", "automation", nil, nil, "r"},
		"a user for someone":         {"user", "u", "app", "user-2", nil, "r"},
		"a user's run":               {"user", "u", "app", nil, run, "r"},
		"a key from the app":         {"agent_key", "k", "app", nil, nil, "r"},
		"a key for someone":          {"agent_key", "k", "api", "user-2", nil, "r"},
		"a key's run":                {"agent_key", "k", "api", nil, run, "r"},
		"an automation with no run":  {"automation", "a", "automation", "user-1", nil, "r"},
		"an automation for no one":   {"automation", "a", "automation", nil, run, "r"},
		"an automation via the app":  {"automation", "a", "app", "user-1", run, "r"},
		"a system actor via the app": {"system", "graph", "app", nil, nil, "r"},
		"a system actor's run":       {"system", "graph", "worker", nil, run, "r"},
		"an unknown kind":            {"robot", "x", "worker", nil, nil, "r"},
		"no actor id":                {"user", "", "app", nil, nil, "r"},
		"no resource id":             {"user", "u", "app", nil, nil, ""},
		"a source in another case":   {"user", "u", "APP", nil, nil, "r"},
	} {
		if err := insert(next(), refused.kind, refused.actor, refused.source, refused.behalf, refused.run, refused.resource); err == nil {
			t.Errorf("%s was stored", name)
		}
	}
	first := next()
	if err := insert(first, "user", "user-1", "app", nil, nil, "conn-1"); err != nil {
		t.Fatal(err)
	}
	if err := insert(first, "user", "user-2", "mcp", nil, nil, "conn-2"); err != nil {
		t.Fatalf("a repeat of an id: %v", err)
	}
	var actor, resource string
	if err := db.QueryRow(`SELECT actor_id, resource_id FROM foundry_audit_events WHERE id = ?`, first).Scan(&actor, &resource); err != nil {
		t.Fatal(err)
	}
	if actor != "user-1" || resource != "conn-1" {
		t.Fatalf("a repeat changed the row to %s on %s", actor, resource)
	}
	var lower int
	if err := db.QueryRow(`SELECT COUNT(*) FROM foundry_audit_events WHERE id < '01JF00000000000000000000a0'`).Scan(&lower); err != nil {
		t.Fatal(err)
	}
	if lower != 12 {
		t.Fatalf("%d ids sort below a lower-case one: ids compare by byte", lower)
	}
	if err := goose.DownTo(db, ".", foundryAuditEvents-1); err != nil {
		t.Fatalf("down: %v", err)
	}
	if err := goose.UpTo(db, ".", foundryAuditEvents); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
