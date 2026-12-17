package prodsample

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"

	"github.com/helixdb/helix-foundry/backend/evals/founderrouting"
	"github.com/helixdb/helix-foundry/backend/evals/suggestions"
	"github.com/helixdb/helix-foundry/backend/evals/titles"
	"github.com/helixdb/helix-foundry/backend/local"
)

// world is a migrated database with people inside and outside Helix, their
// Founder chats, questions and ontologies (one the sample company's, twice).
func world(t *testing.T) *sql.DB {
	t.Helper()
	rootDSN := os.Getenv("HELIX_TEST_ROOT_DSN")
	if rootDSN == "" {
		t.Skip("no test MySQL: set HELIX_TEST_ROOT_DSN")
	}
	const schema = "foundry_prodsample_test"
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
	db, err := sql.Open("mysql", rootDSN+schema+"?parseTime=true")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	if err := local.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	bundle := func(types ...string) string {
		var toml strings.Builder
		for _, ty := range types {
			toml.WriteString("[types." + ty + "]\ndescription = \"A " + strings.ToLower(ty) + ".\"\n")
		}
		toml.WriteString("[links.billed_to]\nfrom = \"" + types[1] + "\"\nto = \"" + types[0] + "\"\n")
		raw, _ := json.Marshal(map[string]any{"ontology_toml": toml.String()})
		return string(raw)
	}
	sample := bundle("Customer", "Invoice", "Contract")
	// Another sample company's draft: the same version, stored with other ids.
	sampleAgain := strings.Replace(sample, "{", `{"draft_id":"other",`, 1)
	stmts := []struct {
		q    string
		args []any
	}{
		// The hosted host's members table, which a local install lacks.
		{`CREATE TABLE IF NOT EXISTS workspace_members (id CHAR(26) PRIMARY KEY, workspace_id CHAR(26) NOT NULL,
			user_id CHAR(26) NOT NULL, role VARCHAR(16) NOT NULL, deleted_at DATETIME(6) NULL)`, nil},
		// Hosted's users are soft-deleted; a local install's aren't.
		{`ALTER TABLE users ADD COLUMN deleted_at DATETIME(6) NULL`, nil},
		{`INSERT INTO users (id, email, display_name, deleted_at) VALUES ('UA', 'ada@acme.test', 'A', NULL), ('UB', 'bo@globex.test', 'B', NULL),
			('UG', 'gil@globex.test', 'G', NULL), ('US', 'sam@Helix-DB.com', 'S', NULL), ('UT', 'qa@testmail.helix-db.com', 'T', NULL),
			('UD', 'gone@acme.test', 'D', '2026-12-02')`, nil},
		{`INSERT INTO workspace_members (id, workspace_id, user_id, role) VALUES ('M1', 'WA', 'UA', 'owner'),
			('M2', 'WB', 'UB', 'admin'), ('M3', 'WB', 'UG', 'member'), ('M4', 'WS', 'US', 'owner'), ('M5', 'WS', 'UT', 'owner'),
			('M6', 'WA', 'UD', 'member')`, nil},
		{`INSERT INTO foundry_restricted_members (workspace_id, user_id) VALUES ('WB', 'UG')`, nil},
		{`INSERT INTO foundry_ontologies (id, workspace_id, name, project_id, tenant_id, current_version_id, client_token, created_by_user_id, live_key)
			VALUES ('OA', 'WA', 'Customer contracts', 'P1', 'T1', 'VA', 'ca', 'UA', 1),
			       ('OSA', 'WA', ?, 'P1', 'T2', 'VSA', 'csa', 'UA', 1),
			       ('OSB', 'WB', ?, 'P2', 'T3', 'VSB', 'csb', 'UB', 1),
			       ('OS', 'WS', 'Staff graph', 'P3', 'T4', 'VS', 'cs', 'US', 1)`, []any{SampleOntologyName, SampleOntologyName}},
		{`INSERT INTO foundry_ontologies (id, workspace_id, name, project_id, tenant_id, current_version_id, client_token, created_by_user_id, live_key, deleted_at)
			VALUES ('OX', 'WA', 'Deleted graph', 'P1', 'T5', NULL, 'cx', 'UA', NULL, '2026-12-02')`, nil},
		{`INSERT INTO foundry_ontology_versions (id, workspace_id, ontology_id, version, format, definition, source) VALUES
			('VA', 'WA', 'OA', 1, 'agent_bundle', ?, 'generated'), ('VSA', 'WA', 'OSA', 1, 'agent_bundle', ?, 'generated'),
			('VSB', 'WB', 'OSB', 1, 'agent_bundle', ?, 'generated'), ('VS', 'WS', 'OS', 1, 'agent_bundle', ?, 'generated')`,
			[]any{bundle("Account", "Ticket"), sample, sampleAgain, bundle("Lead", "Deal")}},
		{`INSERT INTO foundry_agent_threads (id, workspace_id, user_id, kind, title) VALUES
			('TA1', 'WA', 'UA', 'chat', 'Overdue invoices'), ('TA2', 'WA', 'UA', 'chat', 'Renewals'),
			('TA3', 'WA', 'UA', 'chat', 'hi'), ('TA4', 'WA', 'UA', 'chat', 'Pipeline'), ('TA5', 'WA', 'UA', 'automation', 'Run'),
			('TB1', 'WB', 'UB', 'chat', 'Churn'), ('TG1', 'WB', 'UG', 'chat', 'Tickets'), ('TS1', 'WS', 'US', 'chat', 'Staff'),
			('TT1', 'WS', 'UT', 'chat', 'QA'), ('TD1', 'WA', 'UD', 'chat', 'Gone user'), ('TSL', 'WA', 'UA', 'chat', 'Slack')`, nil},
		{`INSERT INTO foundry_agent_threads (id, workspace_id, user_id, kind, title, deleted_at) VALUES
			('TDEL', 'WA', 'UA', 'chat', 'Deleted', '2026-12-02')`, nil},
	}
	turn := func(id, ws, thread, user, kind, input, page string, at time.Time) struct {
		q    string
		args []any
	} {
		var pc any
		if page != "" {
			pc = page
		}
		return struct {
			q    string
			args []any
		}{`INSERT INTO foundry_agent_turns (id, workspace_id, thread_id, user_id, runtime, kind, input, status, max_usd_micros, page_context, created_at, finished_at, surface)
			VALUES (?, ?, ?, ?, 'api', ?, ?, 'done', 1, ?, ?, ?, IF(? = 'TSL', 'slack', 'site'))`, []any{id, ws, thread, user, kind, input, pc, at, at, thread}}
	}
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	stmts = append(stmts,
		turn("X1", "WA", "TA1", "UA", "message", "Which customers have overdue invoices right now?", "", t0),
		turn("X2", "WA", "TA1", "UA", "message", "And which of them renewed?", "", t0.Add(time.Minute)),
		turn("X3", "WA", "TA2", "UA", "message", "Show me renewals due this quarter by account", `{"time_zone":"Europe/London"}`, t0),
		turn("X4", "WA", "TA3", "UA", "message", "hi", "", t0),
		turn("X5", "WA", "TA4", "UA", "message", "Build a dashboard of pipeline deals by stage", `{"dashboard_id":"GONE","time_zone":"UTC"}`, t0),
		turn("X6", "WA", "TA5", "UA", "message", "Automation instruction", "", t0),
		turn("X7", "WB", "TB1", "UB", "message", "Welche Kunden haben gekündigt und wie viele sind es?", `{"ontology_id":"OSB","review_card_id":"x"}`, t0),
		turn("X8", "WB", "TG1", "UG", "message", "How many open tickets do accounts have?", "", t0),
		turn("X9", "WS", "TS1", "US", "message", "Staff testing message about invoices", "", t0),
		turn("XOLD", "WA", "TA1", "UA", "message", "older", `{"ontology_id":"OA","time_zone":"Europe/London"}`, t0.Add(-time.Minute)),
		turn("XT", "WS", "TT1", "UT", "message", "Subdomain staff testing invoices", "", t0),
		turn("XD", "WA", "TD1", "UD", "message", "Deleted user asking about invoices", "", t0),
		turn("XSL", "WA", "TSL", "UA", "message", "Asked in Slack about overdue invoices", "", t0),
		turn("XDEL", "WA", "TDEL", "UA", "message", "Deleted chat about invoices", "", t0),
	)
	q := func(id, ws, ont, user, text, origin string) struct {
		q    string
		args []any
	} {
		return struct {
			q    string
			args []any
		}{`INSERT INTO foundry_questions (id, workspace_id, ontology_id, load_id, version_id, thread_id, question, status, max_usd_micros, asked_by_user_id, origin, created_at, finished_at)
			VALUES (?, ?, ?, 'L', 'V', ?, ?, 'answered', 1, NULLIF(?, ''), ?, ?, ?)`, []any{id, ws, ont, id, text, user, origin, t0, t0}}
	}
	stmts = append(stmts,
		q("QA1", "WA", "OA", "UA", "How many contracts renew in March?", "web"),
		q("QA2", "WA", "OSA", "UA", "Which customers are overdue?", "founder"),
		q("QB1", "WB", "OSB", "UB", "Top accounts by revenue", "mcp"),
		q("QS1", "WS", "OS", "US", "Staff question", "web"),
		q("QK1", "WB", "OSB", "", "A key's question", "mcp"),
		q("QK2", "WS", "OS", "", "A key's question in Helix's workspace", "mcp"),
		q("QX1", "WA", "OX", "UA", "Asked of a deleted ontology", "web"),
	)
	for _, s := range stmts {
		if _, err := db.ExecContext(ctx, s.q, s.args...); err != nil {
			t.Fatalf("%s: %v", strings.Fields(s.q)[0:3], err)
		}
	}
	return db
}

func options() Options {
	return Options{Since: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Limit: 100, PerWorkspace: 10, Seed: "s",
		ExcludeDomains: []string{"helix-db.com"}}
}

func idsOf(cases []Case, rows []Row) []string {
	var out []string
	for _, c := range cases {
		out = append(out, c.ID)
	}
	for _, r := range rows {
		out = append(out, r.ID)
	}
	slices.Sort(out)
	return out
}

func TestTitlesFromADatabase(t *testing.T) {
	db := world(t)
	set, err := Titles(context.Background(), db, options())
	if err != nil {
		t.Fatal(err)
	}
	// Staff and an agent's run are left out; a chat counts by its first message.
	want := []string{"prod-titles-ta1", "prod-titles-ta2", "prod-titles-ta3", "prod-titles-ta4", "prod-titles-tb1", "prod-titles-tg1"}
	if got := idsOf(set.Cases, set.ToLabel); !slices.Equal(got, want) {
		t.Fatalf("ids %v", got)
	}
	for _, r := range set.ToLabel {
		var in titles.In
		if err := json.Unmarshal(r.Input, &in); err != nil {
			t.Fatal(err)
		}
		if r.ID == "prod-titles-ta1" && in.Message != "older" {
			t.Errorf("ta1 is its first message, got %q", in.Message)
		}
	}
	for _, c := range set.Cases {
		if c.ID == "prod-titles-ta1" {
			t.Errorf("ta1's first message %q tells no language", c.Prompt)
		}
		if !slices.Contains(c.Tags, "gold:constructed") {
			t.Errorf("%s tags %v", c.ID, c.Tags)
		}
	}
	// Every case loads in the titles eval.
	raw, _ := json.Marshal(set.Cases)
	if _, err := titles.Eval.Load(raw); err != nil {
		t.Fatal(err)
	}
	// "hi" tells no language: a person labels it, with production's title beside it.
	i := slices.IndexFunc(set.ToLabel, func(r Row) bool { return r.ID == "prod-titles-ta3" })
	if i < 0 || set.ToLabel[i].Context["production_title"] != "hi" {
		t.Errorf("to label %+v", set.ToLabel)
	}
	o := options()
	o.PerWorkspace = 1
	capped, err := Titles(context.Background(), db, o)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(capped.Cases) + len(capped.ToLabel); n != 2 {
		t.Errorf("one a workspace picked %d", n)
	}
}

func TestFounderRoutingFromADatabase(t *testing.T) {
	db := world(t)
	set, err := FounderRouting(context.Background(), db, options())
	if err != nil {
		t.Fatal(err)
	}
	if len(set.Cases) != 0 {
		t.Fatalf("routing gold is a person's: %d cases", len(set.Cases))
	}
	by := map[string]Row{}
	for _, r := range set.ToLabel {
		by[r.ID] = r
	}
	in := func(id string) founderrouting.In {
		var in founderrouting.In
		if err := json.Unmarshal(by[id].Input, &in); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		return in
	}
	// A chat's first message is the case, with its own page.
	if got := in("prod-founder-routing-ta1"); got.Message != "older" || got.Asker != founderrouting.Owner || got.Page == nil ||
		got.Page.OntologyName != "Customer contracts" || got.Page.TimeZone != "Europe/London" {
		t.Errorf("ta1 %+v %+v", got, got.Page)
	}
	if got := in("prod-founder-routing-tb1"); got.Asker != founderrouting.Admin || got.Page.OntologyName != SampleOntologyName ||
		!slices.Contains(by["prod-founder-routing-tb1"].Tags, "sample") || !slices.Contains(by["prod-founder-routing-tb1"].Tags, "review-card-dropped") {
		t.Errorf("tb1 %+v %v", got, by["prod-founder-routing-tb1"].Tags)
	}
	if got := in("prod-founder-routing-tg1"); got.Asker != founderrouting.Grantee {
		t.Errorf("tg1 asker %q", got.Asker)
	}
	if tags := by["prod-founder-routing-ta4"].Tags; !slices.Contains(tags, "dashboard-gone") {
		t.Errorf("ta4 tags %v", tags)
	}
	if tags := by["prod-founder-routing-ta2"].Tags; !slices.Contains(tags, "no-page") {
		t.Errorf("ta2 tags %v", tags)
	}
	// Staff (and a subdomain's), a deleted user, a Slack chat and a deleted chat.
	for _, id := range []string{"ts1", "tt1", "td1", "tsl", "tdel"} {
		if _, ok := by["prod-founder-routing-"+id]; ok {
			t.Errorf("%s sampled", id)
		}
	}
}

func TestSuggestionsFromADatabase(t *testing.T) {
	db := world(t)
	set, err := Suggestions(context.Background(), db, options())
	if err != nil {
		t.Fatal(err)
	}
	// The sample company's two versions read the same: one case; staff's none.
	if got := idsOf(set.Cases, set.ToLabel); len(got) != 2 || got[0] != "prod-suggestions-va" {
		t.Fatalf("ids %v", got)
	}
	if set.Skipped["same_version"] != 1 {
		t.Errorf("skipped %v", set.Skipped)
	}
	raw, _ := json.Marshal(set.Cases)
	if _, err := suggestions.Eval.Load(raw); err != nil {
		t.Fatal(err)
	}
	var in suggestions.In
	_ = json.Unmarshal(set.Cases[0].Input, &in)
	if in.Ontology != "Customer contracts" || len(in.Types) != 2 || len(in.Links) != 1 {
		t.Errorf("input %+v", in)
	}
}

func TestAskQuestionsFromADatabase(t *testing.T) {
	db := world(t)
	set, err := AskQuestions(context.Background(), db, options())
	if err != nil {
		t.Fatal(err)
	}
	by := map[string][]string{}
	for _, r := range set.ToLabel {
		by[r.ID] = r.Tags
	}
	// Staff, a key of Helix's workspace and a deleted ontology are left out.
	if len(by) != 4 || by["prod-ask-qs1"] != nil || by["prod-ask-qk2"] != nil || by["prod-ask-qx1"] != nil {
		t.Fatalf("rows %v", by)
	}
	if !slices.Contains(by["prod-ask-qa2"], "sample") || !slices.Contains(by["prod-ask-qa1"], "own-data") ||
		!slices.Contains(by["prod-ask-qb1"], "origin:mcp") || !slices.Contains(by["prod-ask-qk1"], "asker:key") {
		t.Errorf("tags %v", by)
	}
}

// A sample reads in a read-only transaction: a write inside one fails.
func TestReadOnlyRefusesWrites(t *testing.T) {
	db := world(t)
	err := readOnly(context.Background(), db, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO users (id, email, display_name) VALUES ('UX', 'x@x.test', 'X')`)
		return err
	})
	if err == nil {
		t.Fatal("a write went through")
	}
}
