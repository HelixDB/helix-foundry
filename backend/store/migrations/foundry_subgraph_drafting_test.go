package migrations

import (
	"database/sql"
	"testing"

	"github.com/pressly/goose/v3"
)

// foundrySubgraphDrafting adds subgraph plans, their steps' columns, subgraph
// reviews and the plan_advice research kind, after foundryQuestionScope.
const foundrySubgraphDrafting = 20270120000000

// A generation and a research from before keep what they held: the
// generation is no plan's step and spent nothing it kept (0), and a research
// row still reads. After it a plan holds one live row per ontology, a
// generation names its plan and proposal, a review one row per ontology and
// digest, and the research CHECK takes plan_advice beside research and goal
// while still refusing any other kind and keeping its other CHECKs. The Down
// takes advice's rows with it, puts the old CHECK back and drops the rest,
// on a host that names its CHECKs as Vitess does too, and it goes up again.
func TestFoundrySubgraphDraftingMigration(t *testing.T) {
	for _, vitess := range []bool{true, false} {
		t.Run(map[bool]string{true: "vitess names", false: "mysql names"}[vitess], func(t *testing.T) {
			db := isolatedTestDB(t)
			if err := setup(db); err != nil {
				t.Fatal(err)
			}
			if err := goose.UpTo(db, ".", foundrySubgraphDrafting-1); err != nil {
				t.Fatal(err)
			}
			exec := func(query string, args ...any) error {
				_, err := db.Exec(query, args...)
				return err
			}
			mustExec := func(query string, args ...any) {
				t.Helper()
				if err := exec(query, args...); err != nil {
					t.Fatalf("%s: %v", query, err)
				}
			}
			const generation = `INSERT INTO foundry_ontology_generations (id, workspace_id, ontology_id, status, input) VALUES (?, 'ws1', 'o1', 'succeeded', '{"tables":[]}')`
			mustExec(generation, "g-before")
			mustExec(`INSERT INTO foundry_company_research (id, workspace_id, user_id, kind, domain) VALUES ('r-before', 'ws1', 'u1', 'goal', 'acme.com')`)
			if err := exec(`INSERT INTO foundry_company_research (id, workspace_id, user_id, kind, domain) VALUES ('r-early', 'ws1', 'u1', 'plan_advice', '')`); err == nil {
				t.Fatal("plan_advice was a kind before the migration")
			}
			if vitess {
				// The research table's CHECKs as a Vitess host names them.
				mustExec(`ALTER TABLE foundry_company_research
  DROP CHECK foundry_company_research_kind_chk,
  DROP CHECK foundry_company_research_result_chk,
  DROP CHECK foundry_company_research_spend_chk,
  ADD CONSTRAINT foundry_company_research_kind_chk_5z0d1kqv0b8r2m3n4p5q6r7s8 CHECK (kind IN ('research', 'goal')),
  ADD CONSTRAINT foundry_company_research_result_c_9a8b7c6d5e4f3g2h1j0k9l8m7 CHECK (kind = 'research' OR result IS NULL),
  ADD CONSTRAINT foundry_company_research_spend_ch_1q2w3e4r5t6y7u8i9o0p1a2s3 CHECK (usd_micros >= 0)`)
			}
			if err := goose.UpTo(db, ".", foundrySubgraphDrafting); err != nil {
				t.Fatalf("up: %v", err)
			}

			var planID, proposal sql.NullString
			var spent int64
			if err := db.QueryRow(`SELECT plan_id, proposal, spent_usd_micros FROM foundry_ontology_generations WHERE id='g-before'`).
				Scan(&planID, &proposal, &spent); err != nil {
				t.Fatal(err)
			}
			if planID.Valid || proposal.Valid || spent != 0 {
				t.Fatalf("a generation from before reads plan %v, proposal %v, spent %d", planID, proposal, spent)
			}
			mustExec(`UPDATE foundry_ontology_generations SET plan_id='p1', proposal='{"status":"done"}', spent_usd_micros=spent_usd_micros+40 WHERE id='g-before'`)

			const plan = `INSERT INTO foundry_ontology_plans (id, workspace_id, ontology_id, state, live_key, plan, created_by_user_id)
VALUES (?, 'ws1', 'o1', ?, ?, '{"entries":[]}', 'u1')`
			mustExec(plan, "p1", "proposed", "o1")
			if err := exec(plan, "p2", "running", "o1"); err == nil {
				t.Fatal("an ontology held two live plans")
			}
			mustExec(plan, "p3", "cancelled", nil)
			mustExec(plan, "p4", "done", nil)
			var revision, reviewAfterFirst, pause, loadWhenDone int
			if err := db.QueryRow(`SELECT revision, review_after_first, pause_requested, load_when_done FROM foundry_ontology_plans WHERE id='p1'`).
				Scan(&revision, &reviewAfterFirst, &pause, &loadWhenDone); err != nil {
				t.Fatal(err)
			}
			if revision != 0 || reviewAfterFirst != 1 || pause != 0 || loadWhenDone != 0 {
				t.Fatalf("a plan's defaults: revision %d, review %d, pause %d, load %d", revision, reviewAfterFirst, pause, loadWhenDone)
			}
			if err := exec(`UPDATE foundry_ontology_plans SET plan='{"entries":' WHERE id='p1'`); err == nil {
				t.Fatal("a plan took what isn't JSON")
			}

			const review = `INSERT INTO foundry_ontology_subgraph_reviews (ontology_id, digest, workspace_id, name_at, version_id, verified_by_user_id)
VALUES ('o1', ?, 'ws1', ?, 'v1', 'u1')`
			mustExec(review, "sha256:aa", "core")
			if err := exec(review, "sha256:aa", "sales"); err == nil {
				t.Fatal("a digest was verified twice in one ontology")
			}
			mustExec(review, "sha256:AA", "core")

			if err := exec(`INSERT INTO foundry_company_research (id, workspace_id, user_id, kind, domain, usd_micros) VALUES ('r-advice', 'ws1', 'u1', 'plan_advice', '', 30)`); err != nil {
				t.Fatalf("plan_advice: %v", err)
			}
			for _, bad := range []string{
				`INSERT INTO foundry_company_research (id, workspace_id, user_id, kind, domain) VALUES ('r-bad', 'ws1', 'u1', 'audit', '')`,
				`INSERT INTO foundry_company_research (id, workspace_id, user_id, kind, domain, result) VALUES ('r-bad', 'ws1', 'u1', 'plan_advice', '', '{}')`,
				`INSERT INTO foundry_company_research (id, workspace_id, user_id, kind, domain, usd_micros) VALUES ('r-bad', 'ws1', 'u1', 'plan_advice', '', -1)`,
			} {
				if err := exec(bad); err == nil {
					t.Fatalf("a CHECK let through %s", bad)
				}
			}

			if err := goose.DownTo(db, ".", foundrySubgraphDrafting-1); err != nil {
				t.Fatalf("down: %v", err)
			}
			var research, advice, tables, columns int
			if err := db.QueryRow(`SELECT
  (SELECT COUNT(*) FROM foundry_company_research),
  (SELECT COUNT(*) FROM foundry_company_research WHERE kind='plan_advice'),
  (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE()
     AND table_name IN ('foundry_ontology_plans', 'foundry_ontology_subgraph_reviews')),
  (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='foundry_ontology_generations'
     AND column_name IN ('plan_id', 'proposal', 'spent_usd_micros'))`).Scan(&research, &advice, &tables, &columns); err != nil {
				t.Fatal(err)
			}
			if research != 1 || advice != 0 || tables != 0 || columns != 0 {
				t.Fatalf("after down: %d research rows (want 1), %d advice, %d tables, %d columns", research, advice, tables, columns)
			}
			if err := exec(`INSERT INTO foundry_company_research (id, workspace_id, user_id, kind, domain) VALUES ('r-late', 'ws1', 'u1', 'plan_advice', '')`); err == nil {
				t.Fatal("plan_advice is still a kind after down")
			}
			if err := exec(`INSERT INTO foundry_company_research (id, workspace_id, user_id, kind, domain, usd_micros) VALUES ('r-late', 'ws1', 'u1', 'goal', 'acme.com', -1)`); err == nil {
				t.Fatal("down dropped the spend CHECK")
			}
			if err := goose.UpTo(db, ".", foundrySubgraphDrafting); err != nil {
				t.Fatalf("up again: %v", err)
			}
		})
	}
}
