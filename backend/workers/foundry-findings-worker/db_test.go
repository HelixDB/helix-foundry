package foundryfindingsworker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	gomysql "github.com/go-sql-driver/mysql"
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/findings/swarm"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/migrations"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// These tests run the worker on the real store, where its contract is the point: the lease a claim takes and a purge takes
// back, what a publish refuses when the load moved, and a finding's life through the store's own transitions. They need
// MySQL (HELIX_TEST_ROOT_DSN, as the store's tests do) and are skipped without it.

const dbSchema = "foundry_findings_worker_test"

var testDB *sql.DB

func TestMain(m *testing.M) {
	if root := os.Getenv("HELIX_TEST_ROOT_DSN"); root != "" {
		db, err := openSchema(root)
		if err != nil {
			fmt.Fprintf(os.Stderr, "integration tests: %v\n", err)
			os.Exit(1)
		}
		testDB = db
	}
	code := m.Run()
	if testDB != nil {
		_ = testDB.Close()
	}
	os.Exit(code)
}

func openSchema(rootDSN string) (*sql.DB, error) {
	root, err := sql.Open("mysql", rootDSN)
	if err != nil {
		return nil, err
	}
	for _, stmt := range []string{"DROP DATABASE IF EXISTS " + dbSchema, "CREATE DATABASE " + dbSchema} {
		if _, err := root.Exec(stmt); err != nil {
			_ = root.Close()
			return nil, fmt.Errorf("%s: %w", stmt, err)
		}
	}
	_ = root.Close()
	cfg, err := gomysql.ParseDSN(rootDSN + dbSchema + "?parseTime=true&multiStatements=true")
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		return nil, err
	}
	goose.SetBaseFS(migrations.FS)
	if err := goose.SetDialect("mysql"); err != nil {
		return nil, err
	}
	if err := goose.Up(db, "."); err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}
	if _, err := db.Exec(`CREATE TABLE workspaces (id CHAR(26) NOT NULL PRIMARY KEY, status VARCHAR(16) NOT NULL DEFAULT 'active', deleted_at DATETIME(6) NULL)`); err != nil {
		return nil, err
	}
	return db, nil
}

type host struct{}

func (host) Table() string { return "workspaces" }

func (host) Lock(ctx context.Context, q store.Executor, id string) error {
	var locked string
	err := q.QueryRowContext(ctx, `SELECT id FROM workspaces WHERE id=? AND deleted_at IS NULL FOR UPDATE`, id).Scan(&locked)
	if errors.Is(err, sql.ErrNoRows) {
		return store.ErrNotFound
	}
	return err
}

func (host) Deleting(ctx context.Context, q store.Executor, id string) (bool, error) {
	var deleting bool
	err := q.QueryRowContext(ctx, `SELECT deleted_at IS NOT NULL OR status IN ('deleting', 'deleted') FROM workspaces WHERE id=?`, id).Scan(&deleting)
	if errors.Is(err, sql.ErrNoRows) {
		return false, store.ErrNotFound
	}
	return deleting, err
}

func id26(tag string) string {
	if len(tag) > 26 {
		return tag[:26]
	}
	return tag + strings.Repeat("0", 26-len(tag))
}

// dbWorld is an ontology of the real store with a current load, and a runner on the real store whose reads are the fake's.
type dbWorld struct {
	t    *testing.T
	db   store.Store
	fx   *fixture
	ws   string
	ont  string
	load string
	toml string
}

func newDBWorld(t *testing.T, tag string) *dbWorld { return newDBWorldOn(t, tag, testTOML) }

// newDBWorldOn is a world whose version is ontologyTOML.
func newDBWorldOn(t *testing.T, tag, ontologyTOML string) *dbWorld {
	t.Helper()
	if testDB == nil {
		t.Skip("HELIX_TEST_ROOT_DSN is not set: no MySQL to test the store contract on")
	}
	ctx := context.Background()
	db := store.NewMySQL(testDB, host{})
	w := &dbWorld{t: t, toml: ontologyTOML, db: db, ws: id26("WS-" + tag), ont: id26("ON-" + tag), load: id26("LD-" + tag)}
	_, err := testDB.Exec(`INSERT IGNORE INTO workspaces (id) VALUES (?)`, w.ws)
	require.NoError(t, err)
	o := &model.FoundryOntology{ID: w.ont, WorkspaceID: w.ws, Name: "Ontology " + tag, ProjectID: id26("PR-" + tag), TenantID: id26("TN-" + tag), ClientToken: "ont-" + tag}
	require.NoError(t, db.CreateFoundryOntology(ctx, o))
	require.NoError(t, db.CreateFoundryDocumentSet(ctx, &model.FoundryDocumentSet{ID: "FG" + w.ont[2:], WorkspaceID: w.ws, Name: "General " + tag}, 1000))
	w.loaded(tag, "v1")

	fx := breaksFixture(t)
	fx.r.db = db
	fx.r.workerID = "worker-" + tag
	w.fx = fx
	return w
}

// loaded writes a version and makes its load the ontology's current one.
func (w *dbWorld) loaded(tag, version string) {
	w.t.Helper()
	ctx := context.Background()
	def, _ := json.Marshal(map[string]string{"format": "agent_bundle", "ontology_toml": w.toml})
	vid := id26("VR-" + tag + version)
	require.NoError(w.t, w.db.CreateOntologyVersion(ctx, &model.OntologyVersion{ID: vid, WorkspaceID: w.ws, OntologyID: w.ont, Format: model.OntologyFormatAgentBundle,
		Source: model.OntologySourceGenerated, Definition: def, DocumentSetIDs: &[]string{"FG" + w.ont[2:]}}))
	loadID := id26("LD-" + tag + version)
	tokenText := "load-" + loadID
	require.NoError(w.t, w.db.CreateFoundryLoad(ctx, &model.FoundryGraphJob{ID: loadID, WorkspaceID: w.ws, OntologyID: w.ont, VersionID: vid, LoadID: loadID,
		Kind: model.FoundryGraphJobLoad, Phase: model.FoundryGraphJobProvisioning, ClientToken: &tokenText}))
	job, err := w.db.ClaimFoundryGraphJob(ctx, "loader", time.Minute)
	require.NoError(w.t, err)
	require.NotNil(w.t, job)
	_, err = w.db.FinishFoundryGraphJob(ctx, job.ID, "loader", model.FoundryGraphJobOutcome{Status: model.FoundryGraphJobSucceeded, IngestDone: true,
		Next: model.FoundryGraphNext{ExtractID: id26("X-" + loadID), DeleteID: id26("D-" + loadID), ResendID: id26("R-" + loadID), RetainLoads: 5,
			Budget: model.FoundryGraphBudget{Since: time.Unix(0, 0), CapMicros: 1 << 62}}})
	require.NoError(w.t, err)
	w.load = loadID
}

// claim makes the ontology's run due and claims it.
func (w *dbWorld) claim(reason model.FoundryFindingsReason) *model.FoundryFindingsClaim {
	w.t.Helper()
	_, err := testDB.Exec(`UPDATE foundry_finding_owed SET due_at=NOW(6) - INTERVAL 1 SECOND WHERE ontology_id=?`, w.ont)
	require.NoError(w.t, err)
	_, err = testDB.Exec(`UPDATE foundry_finding_owed SET due_at=NOW(6) + INTERVAL 1 DAY WHERE ontology_id<>? AND lease_owner IS NULL`, w.ont)
	require.NoError(w.t, err)
	claim, err := w.fx.r.db.ClaimFoundryFindingRun(context.Background(), w.fx.r.workerID, id26("RUN-"+fmt.Sprint(time.Now().UnixNano())), time.Minute)
	require.NoError(w.t, err)
	require.NotNil(w.t, claim, "a run is due")
	require.Equal(w.t, w.ont, claim.Run.OntologyID)
	return claim
}

// point makes the fake engine read this world's load.
func (w *dbWorld) point() {
	w.fx.r.now = func() time.Time { return time.Now().UTC() }
	w.fx.r.cfg = config.FindingsConfig{Enabled: true, Agent: config.FindingsAgentConfig{Enabled: true, MonthlyUSD: 10}}
}

func (w *dbWorld) rows(query string, args ...any) int {
	w.t.Helper()
	var n int
	require.NoError(w.t, testDB.QueryRow(query, args...).Scan(&n))
	return n
}

// A full run on the real store claims, measures, publishes and ends: the finding is a row, its proof a row, the measures stored, the run published.
func TestRunOnTheRealStore(t *testing.T) {
	w := newDBWorld(t, "RUN")
	w.point()
	claim := w.claim(model.FoundryFindingsFull)
	w.fx.r.run(context.Background(), claim)

	var status, agent, reason string
	require.NoError(t, testDB.QueryRow(`SELECT status, COALESCE(agent, ''), COALESCE(agent_reason, '') FROM foundry_finding_runs WHERE id=?`, claim.Run.ID).Scan(&status, &agent, &reason))
	assert.Equal(t, "published", status)
	assert.Equal(t, "skipped", agent, "a workspace turns the model half on; until then it is skipped, not paused")
	assert.Equal(t, reasonSwitchedOff, reason)
	assert.Equal(t, 1, w.rows(`SELECT COUNT(*) FROM foundry_findings WHERE ontology_id=? AND kind='insight' AND family='breaks' AND status='new'`, w.ont))
	assert.Equal(t, 1, w.rows(`SELECT COUNT(*) FROM foundry_finding_proofs WHERE ontology_id=?`, w.ont))
	assert.Equal(t, 2, w.rows(`SELECT COUNT(*) FROM foundry_finding_measures WHERE ontology_id=?`, w.ont))
	assert.Positive(t, w.rows(`SELECT COUNT(*) FROM foundry_finding_series WHERE ontology_id=?`, w.ont))
	assert.Equal(t, 0, w.rows(`SELECT COUNT(*) FROM foundry_finding_runs WHERE ontology_id=? AND active_key IS NOT NULL`, w.ont), "the run no longer leases the ontology")

	// the run owes the ontology its next one, since the load is active
	owed, err := w.db.FoundryFindingsOwed(context.Background(), w.ont)
	require.NoError(t, err)
	assert.False(t, owed.Leased)

	// A second run on the same load state finds the same finding and does not open it again.
	// The owner turns the model half on; with no provider it is paused, with its reason, and the run still publishes.
	require.NoError(t, w.db.SetFoundryFindingsSettings(context.Background(), &model.FoundryFindingsSettings{WorkspaceID: w.ws, Enabled: true, AgentEnabled: true}))
	claim2 := w.claim(model.FoundryFindingsFull)
	w.fx.r.run(context.Background(), claim2)
	assert.Equal(t, 1, w.rows(`SELECT COUNT(*) FROM foundry_findings WHERE ontology_id=?`, w.ont))
	var first, last string
	require.NoError(t, testDB.QueryRow(`SELECT first_run_id, last_run_id FROM foundry_findings WHERE ontology_id=?`, w.ont).Scan(&first, &last))
	assert.Equal(t, claim.Run.ID, first, "opened by the first run")
	assert.Equal(t, claim2.Run.ID, last)
	require.NoError(t, testDB.QueryRow(`SELECT status, COALESCE(agent, ''), COALESCE(agent_reason, '') FROM foundry_finding_runs WHERE id=?`, claim2.Run.ID).Scan(&status, &agent, &reason))
	assert.Equal(t, "published", status)
	assert.Equal(t, "skipped", agent)
	assert.Equal(t, reasonNoSignals, reason, "nothing new to ask a model about")
}

// Every reason a provider is excluded is a sentence the page shows: the run's row holds each whole.
func TestExcludedReasonsOnTheRealStore(t *testing.T) {
	paused := model.FoundryFindingsAgentPaused
	for tag, excluded := range map[string]swarm.Excluded{"EXA": swarm.ExcludedAssistant, "EXO": swarm.ExcludedOllama, "EXS": swarm.ExcludedSlots} {
		w := newDBWorld(t, tag)
		w.point()
		claim := w.claim(model.FoundryFindingsFull)
		want := reasonExcluded + excluded.Error()
		_, err := w.db.FinishFoundryFindingRun(context.Background(), w.fx.r.workerID, claim.Run.ID,
			model.FoundryFindingsRunEnd{Status: model.FoundryFindingsPublished, Agent: &paused, AgentReason: want})
		require.NoError(t, err, want)
		var reason string
		require.NoError(t, testDB.QueryRow(`SELECT agent_reason FROM foundry_finding_runs WHERE id=?`, claim.Run.ID).Scan(&reason))
		assert.Equal(t, want, reason)
	}
}

// A new load becoming current while a run reads it ends the run and publishes nothing of the old one.
func TestLoadChangesMidRunOnTheRealStore(t *testing.T) {
	w := newDBWorld(t, "MOVE")
	w.point()
	claim := w.claim(model.FoundryFindingsFull)
	inner := w.fx.read.answerFn
	var moved bool
	w.fx.read.answerFn = func(item string) (string, bool) {
		if !moved && strings.HasPrefix(item, `{"measures":`) {
			moved = true
			w.loaded("MOVE", "v2") // a refresh becomes current while the catalogue is read
		}
		return inner(item)
	}
	w.fx.r.run(context.Background(), claim)
	var status string
	require.NoError(t, testDB.QueryRow(`SELECT status FROM foundry_finding_runs WHERE id=?`, claim.Run.ID).Scan(&status))
	assert.Equal(t, "incomplete", status)
	assert.Equal(t, 0, w.rows(`SELECT COUNT(*) FROM foundry_findings WHERE ontology_id=?`, w.ont), "nothing of the old load is published")
	assert.Equal(t, 0, w.rows(`SELECT COUNT(*) FROM foundry_finding_measures WHERE ontology_id=?`, w.ont))
}

// An enrichment purge takes the lease over: the run's publish is refused and the run is stale, with no finding.
func TestLeaseTakenOnTheRealStore(t *testing.T) {
	w := newDBWorld(t, "LEASE")
	w.point()
	claim := w.claim(model.FoundryFindingsFull)
	inner := w.fx.read.answerFn
	w.fx.read.answerFn = func(item string) (string, bool) {
		if strings.HasPrefix(item, `{"measures":`) {
			_, err := testDB.Exec(`UPDATE foundry_finding_runs SET status='stale', active_key=NULL, lease_owner=NULL, lease_until=NULL, finished_at=NOW(6) WHERE id=?`, claim.Run.ID)
			require.NoError(t, err)
		}
		return inner(item)
	}
	w.fx.r.run(context.Background(), claim)
	var status string
	require.NoError(t, testDB.QueryRow(`SELECT status FROM foundry_finding_runs WHERE id=?`, claim.Run.ID).Scan(&status))
	assert.Equal(t, "stale", status, "the run stays as the purge left it")
	assert.Equal(t, 0, w.rows(`SELECT COUNT(*) FROM foundry_findings WHERE ontology_id=?`, w.ont))
	assert.Equal(t, 0, w.rows(`SELECT COUNT(*) FROM foundry_finding_measures WHERE ontology_id=?`, w.ont), "what the run read is not written back")
}

// A finding dismissed by a person stays dismissed through a run that makes it again, and reopens by Restore.
func TestDismissedFindingOnTheRealStore(t *testing.T) {
	w := newDBWorld(t, "DISM")
	w.point()
	w.fx.r.run(context.Background(), w.claim(model.FoundryFindingsFull))
	var fp string
	require.NoError(t, testDB.QueryRow(`SELECT fingerprint FROM foundry_findings WHERE ontology_id=?`, w.ont).Scan(&fp))
	_, err := w.db.DecideFoundryFinding(context.Background(), w.ont, fp, id26("USER"), findings.Dismiss{Magnitude: 0.8})
	require.NoError(t, err)

	claim := w.claim(model.FoundryFindingsFull)
	w.fx.r.run(context.Background(), claim)
	var statusNow string
	require.NoError(t, testDB.QueryRow(`SELECT status FROM foundry_findings WHERE ontology_id=? AND fingerprint=?`, w.ont, fp).Scan(&statusNow))
	assert.Equal(t, "dismissed", statusNow, "a run that makes it again at the same size does not reopen it")
	assert.Equal(t, 0, w.rows(`SELECT COUNT(*) FROM foundry_finding_proofs WHERE ontology_id=? AND fingerprint=?`, w.ont, fp), "a dismissed finding keeps no proof")

	_, err = w.db.DecideFoundryFinding(context.Background(), w.ont, fp, id26("USER"), findings.Restore{})
	require.NoError(t, err)
	require.NoError(t, testDB.QueryRow(`SELECT status FROM foundry_findings WHERE ontology_id=? AND fingerprint=?`, w.ont, fp).Scan(&statusNow))
	assert.Equal(t, "new", statusNow)
}

// A hunt's leads are capped at 20 new a run by the store, whatever the worker sends.
func TestLeadCapOnTheRealStore(t *testing.T) {
	w := newDBWorldOn(t, "CAP", huntTOML)
	w.point()
	huntWorld := &world{}
	for i := 0; i < 40; i++ {
		huntWorld.companies = append(huntWorld.companies, company{id: fmt.Sprintf("c%02d", i), domain: fmt.Sprintf("d%02d.example", i), devtools: true,
			passed: fmt.Sprintf("2023-03-%02d", i%28+1), round: fmt.Sprintf("2025-02-%02d", i%28+1)})
	}
	goal := &model.FoundryGoal{ID: id26("GL-CAP"), WorkspaceID: w.ws, OntologyID: w.ont, Text: "Find missed deals",
		Kind: model.GoalHunt{CriteriaJSON: json.RawMessage(vcCriteria()), Rev: 1}}
	require.NoError(t, w.db.CreateFoundryGoal(context.Background(), goal))
	prev := w.fx.read.answerFn
	w.fx.read.answerFn = func(item string) (string, bool) {
		if a, ok := huntWorld.answer(item); ok {
			return a, true
		}
		return prev(item)
	}
	for _, table := range []string{"companies", "deals", "rounds"} {
		_, err := testDB.Exec(`INSERT INTO foundry_load_sources (load_id, connector_id, table_name, s3_key, sync_id, change_seq, synced_at) VALUES (?, 'c1', ?, 'k', 's', 1, ?)`,
			w.load, table, time.Now().UTC().Add(-time.Hour))
		require.NoError(t, err)
	}
	w.fx.planOverride = fmt.Sprintf(`{"kind":"measures","measures":[],"preds":[],"fills":{"Company":[%q],"Deal":[%q],"FundingRound":[%q]},"ends":{},"left_out":0,"refused":[]}`,
		ontologyagent.TableSourceID("c1", "companies"), ontologyagent.TableSourceID("c1", "deals"), ontologyagent.TableSourceID("c1", "rounds"))
	_, err := testDB.Exec(`UPDATE foundry_goals SET hunt_due_at=NOW(6) - INTERVAL 1 MINUTE, h1_due_at=NOW(6) - INTERVAL 1 MINUTE WHERE id=?`, goal.ID)
	require.NoError(t, err)
	claim := w.claim(model.FoundryFindingsHunt)
	// without the sources of a real load the gate cannot tell the absence of a deal: use the first alternative's leads only
	w.fx.r.run(context.Background(), claim)
	var cov string
	_ = testDB.QueryRow(`SELECT COALESCE(CAST(coverage AS CHAR), '') FROM foundry_finding_runs WHERE id=?`, claim.Run.ID).Scan(&cov)
	assert.Contains(t, cov, `"published": 20`)
	n := w.rows(`SELECT COUNT(*) FROM foundry_findings WHERE ontology_id=? AND kind='lead' AND goal_id=?`, w.ont, goal.ID)
	assert.Equal(t, findings.NewLeadsPerRun, n, "twenty new leads a goal a run, whatever fit")
}
